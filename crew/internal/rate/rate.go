// Package rate is `crew rate`: the per-repo sweep that folds this repo's crew
// bus into the global ratings store, the `--report` rollup of that store, and
// the `--sweep-all` loop that sweeps every repo on the machine. The package owns
// the mode-combination refusals; the command line itself is main's kong grammar.
//
// The folds are the original jq programs from adapters/core/crew.sh
// (records.jq, plan.jq, view.jq, actions.jq, threads.jq, dedupe.jq, merge.jq,
// report.jq), run through gojq, so they stay one shared source with the arm
// they replace. The store reads fold every failure to `[]` in silence (`jq -s`
// under `2>/dev/null || true`, then `rows="${rows:-[]}"`), which is why a
// missing, empty or unparseable store renders the header alone: "no data yet"
// stays visibly distinct from "command did nothing".
package rate

import (
	"bytes"
	"context"
	_ "embed"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/clock"
	"github.com/noamsto/dispatcher/crew/internal/engines"
	"github.com/noamsto/dispatcher/crew/internal/gh"
	"github.com/noamsto/dispatcher/crew/internal/git"
	"github.com/noamsto/dispatcher/crew/internal/jqrun"
	"github.com/noamsto/dispatcher/crew/internal/style"
)

//go:embed report.jq
var program string

//go:embed dedupe.jq
var dedupeProgram string

const (
	// Usage is the line an agent reads when it hands rate flags it cannot run;
	// it is the arm's own, kept verbatim.
	Usage       = "crew: rate takes --report, --json, --pooled, --advise <engine> <tier>, and --sweep-all/--root"
	exitType    = 5
	exitFailure = 1
)

// Options is everything rate reads beyond the bus, the store and the checkout.
type Options struct {
	// StorePath overrides the XDG ratings store location (tests).
	StorePath string
	// Git runs the arm's git queries, each as `git -C <dir> …`. The arm reads
	// them inside `$(... 2>/dev/null || true)`, so a failure is empty output.
	Git git.Client
	// Getenv reads DISPATCH_CONFIG_BIN and the XDG variables (tests).
	Getenv func(string) string
	// Clock.Now is the sweep's clock; the folds freeze jq's `now` from it.
	Clock clock.Clock
	// Gh runs the arm's gh calls, each `$(gh … 2>/dev/null)`; the call sites
	// also treat empty stdout as failure.
	Gh gh.Client
	// Forged reports whether forged is installed: the review-threads read uses
	// pr view --json reviewThreads, else the GraphQL query. Nil takes
	// gh.ForgedInstalled.
	Forged func() bool
	// Run executes the dispatch-config resolver given as argv, capturing stdout
	// and dropping stderr.
	Run func(args ...string) (string, error)
	// SweepRepo sweeps one discovered repo, given its bus and checkout. It
	// defaults to the repo-keyed sweep; tests replace it to pin the --sweep-all
	// loop's lines and exit status without a store, gh or a lock.
	SweepRepo func(paths bus.Paths, workdir string, stderr io.Writer) int
	// ClassCheck runs after a successful default-mode sweep with the deduped
	// store rows; nil skips it. --sweep-all never calls it: it sweeps other
	// repos' buses, where a promotion announcement could go unseen.
	ClassCheck func(rows []any, stderr io.Writer)
	// ClassReport returns the lines appended to the text --report; nil adds none.
	ClassReport func(rows []any) []string
	// TrialReport returns the lines appended to the text --report after
	// ClassReport's; nil adds none.
	TrialReport func(rows []any) []string
	// RouteReport returns the lines appended to the text --report after
	// TrialReport's; nil adds none.
	RouteReport func(rows []any) []string
	// CrewRepos is the git common dir of each repo the named crew worked in, for
	// `--report --crew`; nil is no repos.
	CrewRepos func(crew string) ([]string, error)
	// Style colours the text --report and --advise; the zero Style leaves them
	// byte-identical.
	Style style.Style
}

// withDefaults fills the seams a caller left nil.
func (o Options) withDefaults() Options {
	if o.Git == nil {
		o.Git = git.Exec{}
	}
	if o.Gh == nil {
		o.Gh = gh.Exec{}
	}
	if o.Forged == nil {
		o.Forged = gh.ForgedInstalled
	}
	if o.Getenv == nil {
		o.Getenv = os.Getenv
	}
	if o.Clock.Now == nil {
		o.Clock.Now = time.Now
	}
	if o.Run == nil {
		o.Run = func(args ...string) (string, error) {
			if len(args) == 0 {
				return "", fmt.Errorf("no command")
			}
			cmd := exec.Command(args[0], args[1:]...)
			cmd.Stderr = io.Discard
			out, err := cmd.Output()
			// Every arm call site is `$(cmd 2>/dev/null)`: command substitution
			// drops the trailing newlines, and `originSlug`/the URL prefix checks
			// read that text as the value.
			return strings.TrimRight(string(out), "\n"), err
		}
	}
	return o
}

// say writes to a stream whose failure is reported elsewhere (the exit status,
// or nowhere, for stderr) — main.go's helper, same reason.
func say(w io.Writer, format string, args ...any) { _, _ = fmt.Fprintf(w, format, args...) }

// Request is one parse of `crew rate`'s command line.
type Request struct {
	Report   bool
	JSON     bool
	Pooled   bool
	SweepAll bool
	Roots    []string
	// Advise renders the ranked model advice for Args, which must be exactly
	// the engine and the tier.
	Advise bool
	Args   []string
	// Crew scopes --report to the repos the named layout-2 crew dispatched into.
	Crew string
	// Cohort adds the cohort grouping level to --report; with --advise it asks
	// for the CohortFilter's rows only.
	Cohort       bool
	CohortFilter string
}

// refusal is the mode-combination check, in the arm's order: --root without
// --sweep-all before the modes are read, then each mode refuses the flags it
// cannot use. It is the whole line to print; empty is no refusal.
func (r Request) refusal() string {
	switch {
	case r.Crew != "" && (!r.Report || r.Pooled || r.SweepAll || r.Advise):
		return "crew: rate --crew takes only --report [--json]"
	case len(r.Roots) > 0 && !r.SweepAll:
		return "crew: rate --root needs --sweep-all"
	case r.Advise:
		if r.SweepAll || r.Report || r.Pooled || len(r.Args) != 2 || slices.ContainsFunc(r.Args, invalidToken) {
			return Usage
		}
		if r.Cohort {
			if r.CohortFilter == "" {
				return "crew: rate --cohort needs k=v,... under --advise"
			}
			_, why := parseCohortFilter(r.CohortFilter)
			return why
		}
		return ""
	case r.Cohort && (!r.Report || r.SweepAll || r.CohortFilter != ""):
		return Usage
	case r.CohortFilter != "":
		return Usage
	case r.SweepAll && (r.Report || r.JSON || r.Pooled):
		return Usage
	case (r.JSON || r.Pooled) && !r.Report:
		return Usage
	}
	return ""
}

// Run is `crew rate`: no flags sweeps this repo, `--report` renders the store,
// `--sweep-all` sweeps every repo it can find, and anything else is refused with
// one line. jq's exit status is mirrored (0, or 5 when a fold fails on a row it
// cannot use), its error wording is not.
func Run(req Request, paths bus.Paths, cwd string, stdout, stderr io.Writer, o Options) int {
	o = o.withDefaults()
	if why := req.refusal(); why != "" {
		say(stderr, "%s\n", why)
		return exitFailure
	}
	if req.SweepAll {
		// The loop reads the repos it discovers, never the caller's own, which is
		// why main.go may hand Run the zero paths.
		return sweepAll(req.Roots, stdout, stderr, o)
	}
	if req.Advise {
		return advise(req, cwd, stdout, stderr, o)
	}
	if req.Report {
		return report(req, cwd, stdout, stderr, o)
	}
	code := runSweep(paths, cwd, stderr, o)
	if code == 0 && o.ClassCheck != nil {
		rows, err := readFoldedStore(storePath(o.StorePath, o.Getenv))
		if err != nil {
			say(stderr, "crew rate: class/route check skipped: %v\n", err)
			return code
		}
		o.ClassCheck(rows, stderr)
	}
	return code
}

// report renders the global store: no bus, and no network beyond the one local
// git probe the scoped mode makes.
func report(fl Request, cwd string, stdout, stderr io.Writer, o Options) int {
	store := storePath(o.StorePath, o.Getenv)
	list := readStore(store)

	currentRepo := ""
	repos := []any{}
	switch {
	case fl.Crew != "":
		slugs, err := crewSlugs(fl.Crew, o)
		if err != nil {
			say(stderr, "crew: rate: %v\n", err)
			return exitFailure
		}
		for _, s := range slugs {
			repos = append(repos, s)
		}
	case !fl.Pooled:
		currentRepo = currentRepoScope(o.Git, cwd)
	}
	out, err := jqrun.RunAny(program, list, 0, map[string]any{
		"want_json":      fl.JSON,
		"current_repo":   currentRepo,
		"pooled":         fl.Pooled,
		"cohort":         fl.Cohort,
		"crew":           fl.Crew != "",
		"repos":          repos,
		"split_protocol": true,
	})
	if err != nil {
		say(stderr, "crew: rate: %s: %v\n", store, err)
		return exitType
	}

	// --json is the mode's only non-string output, so the only shape jq
	// pretty-printed; the table is one string the fold already joined, which
	// `jq -r` printed plus one newline. Terminal colour is a process quirk.
	if fl.JSON {
		if err := encode(stdout, out, true); err != nil {
			say(stderr, "crew: rate: %v\n", err)
			return exitFailure
		}
		return 0
	}
	s, _ := out.(string)
	s = styleReport(o.Style, s)
	for _, section := range []func([]any) []string{o.ClassReport, o.TrialReport, o.RouteReport} {
		if section == nil {
			continue
		}
		if lines := section(list); len(lines) > 0 {
			s += "\n\n" + strings.Join(lines, "\n")
		}
	}
	say(stdout, "%s\n", s)
	return 0
}

// crewSlugs is the store label of each repo the crew worked in, the way the
// sweep labelled them, first-seen and without repeats.
func crewSlugs(crew string, o Options) ([]string, error) {
	if o.CrewRepos == nil {
		return nil, nil
	}
	commons, err := o.CrewRepos(crew)
	if err != nil {
		return nil, err
	}
	var slugs []string
	for _, common := range commons {
		dir := common
		if filepath.Base(common) == ".git" {
			dir = filepath.Dir(common)
		}
		slug := currentRepoScope(o.Git, dir)
		// A repo gone from disk answers nothing; its rows kept the directory
		// name an origin-less sweep stored.
		if slug == unknownRepo {
			slug = filepath.Base(dir)
		}
		if !slices.Contains(slugs, slug) {
			slugs = append(slugs, slug)
		}
	}
	return slugs, nil
}

// readStore is the deduped ratings store; a missing, empty or unparseable store
// is no rows.
func readStore(store string) []any {
	rows := []any{}
	if data, err := os.ReadFile(store); err == nil {
		if vals, err := decodeAll(bytes.NewReader(data)); err == nil && vals != nil {
			rows = vals
		}
	}
	deduped, err := jqrun.RunAny(dedupeProgram, rows, 0, nil)
	if err != nil {
		// A row `.run_id` cannot index (a bare number, say) failed the arm's
		// dedupe jq too, and its stderr went to /dev/null: fold to [].
		return []any{}
	}
	list, _ := deduped.([]any)
	if list == nil {
		return []any{}
	}
	canonicalStoreEngines(list)
	return list
}

// canonicalStoreEngines maps a historical ratings-store engine "cursor" onto
// grok. The file on disk is left unchanged.
func canonicalStoreEngines(rows []any) {
	for _, row := range rows {
		rec, ok := row.(map[string]any)
		if !ok {
			continue
		}
		engine, ok := rec["engine"].(string)
		if !ok {
			continue
		}
		rec["engine"] = engines.Canonical(engine)
	}
}

// ReadStore is the deduped global ratings store, as `crew rate --advise` reads it.
func ReadStore(getenv func(string) string) []any { return readStore(storePath("", getenv)) }

// ReadStoreStrict is ReadStore that reports a store which does not decode.
func ReadStoreStrict(getenv func(string) string) ([]any, error) {
	return readFoldedStore(storePath("", getenv))
}

// storePath is the arm's `${XDG_DATA_HOME:-$HOME/.local/share}/crew/
// ratings.jsonl` — the global store the sweep appends to and reap reads.
func storePath(override string, lookupEnv func(string) string) string {
	if override != "" {
		return override
	}
	if lookupEnv == nil {
		lookupEnv = os.Getenv
	}
	base := lookupEnv("XDG_DATA_HOME")
	if base == "" {
		base = lookupEnv("HOME") + "/.local/share"
	}
	return filepath.Join(base, "crew", "ratings.jsonl")
}

const unknownRepo = "unknown-repo"

// currentRepoScope is the arm's fallback chain: the origin slug, else the
// toplevel directory's basename, else "unknown-repo". Both git probes are
// local-only, so scoped mode still touches no network.
func currentRepoScope(c git.Client, cwd string) string {
	ctx := context.Background()
	if slug := git.RepoSlug(git.Output(ctx, c, "", "-C", cwd, "config", "--get", "remote.origin.url")); slug != "" {
		return slug
	}
	toplevel := git.Output(ctx, c, "", "-C", cwd, "rev-parse", "--show-toplevel")
	if toplevel == "" {
		toplevel = unknownRepo
	}
	return filepath.Base(toplevel)
}
