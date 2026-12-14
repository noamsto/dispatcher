// Package merge is `crew merge <N>`: a squash-merge that first proves the PR's
// head is green, the base is not red, and the worker's acceptance ledger still
// validates, and no directive of the dispatcher's is still undelivered to the
// worker — so a dispatcher never merges on a worker's report alone.
package merge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/noamsto/dispatcher/crew/internal/acceptance"
	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/gh"
	"github.com/noamsto/dispatcher/crew/internal/git"
	"github.com/noamsto/dispatcher/crew/internal/invisible"
	"github.com/noamsto/dispatcher/crew/internal/ledger"
	"github.com/noamsto/dispatcher/crew/internal/marks"
	"github.com/noamsto/dispatcher/crew/internal/policy"
	"github.com/noamsto/dispatcher/crew/internal/prmon"
	"github.com/noamsto/dispatcher/crew/internal/reply"
	"github.com/noamsto/dispatcher/crew/internal/required"
	"github.com/noamsto/dispatcher/crew/internal/rereview"
	"github.com/noamsto/dispatcher/crew/internal/sender"
	"github.com/noamsto/dispatcher/crew/internal/sessions"
	"github.com/noamsto/dispatcher/crew/internal/status"
	"github.com/noamsto/dispatcher/crew/internal/unread"
	"github.com/noamsto/dispatcher/crew/internal/verify"
)

// Usage is the one-line signature.
const Usage = "usage: crew merge <N> [--dry-run] [--allow-no-ci] [--no-ledger] [--no-wait] [--waive-check LABEL=EVIDENCE]... [--crew ID] [--policy NAME] [--repo PATH]"

const exitFailure = 1

// Options is everything Run reads beyond the bus.
type Options struct {
	GH  gh.Client
	Git git.Client
	// Dir is where git runs, so the worktree list resolves the same repo.
	Dir string
	// Reply posts the release to the merged PR's worker.
	Reply reply.Options
	// Policy resolves the grant --policy names; nil refuses every name.
	Policy func(name string) (policy.Grant, error)
	// Mergeable paces the re-reads of a mergeable state GitHub is still computing;
	// the zero value refuses on the first UNKNOWN.
	Mergeable MergeableWait
	// CrewID is the caller's own crew, which a waiver is recorded under when
	// --crew is absent; nil means none.
	CrewID func() string
}

// MergeableWait re-reads an UNKNOWN mergeable state every Every, up to Bound.
// Watch wakes the wait when GitHub recomputes mergeability; nil takes the real
// forged watch, and a wake is only a hint: the state is always re-read. After
// is the fallback timer; nil takes time.After, and it is the only wake when
// forged is absent or its stream ends.
type MergeableWait struct {
	Every, Bound time.Duration
	Watch        Watch
	After        func(time.Duration) <-chan time.Time
}

// Watch starts the wake source for one PR. The channel receives a hint per
// event and is never closed (nil: no wake source); stop ends the source and
// waits for it.
type Watch func(ctx context.Context, repo, pr string) (events <-chan struct{}, stop func())

// Request is the parsed command line.
type Request struct {
	PR                                  string
	DryRun, AllowNoCI, NoLedger, NoWait bool
	Crew                                string
	Policy                              string
	// WaiveChecks are the raw `label=evidence` arguments of --waive-check.
	WaiveChecks []string
}

type pr struct {
	State       string  `json:"state"`
	IsDraft     bool    `json:"isDraft"`
	Mergeable   string  `json:"mergeable"`
	HeadRefOid  string  `json:"headRefOid"`
	BaseRefName string  `json:"baseRefName"`
	URL         string  `json:"url"`
	Rollup      []check `json:"statusCheckRollup"`
}

// check is a CheckRun (name, status, conclusion) or a StatusContext (context,
// state) from the rollup.
type check struct {
	Typename   string `json:"__typename"`
	Name       string `json:"name"`
	Context    string `json:"context"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	State      string `json:"state"`
	DetailsURL string `json:"detailsUrl"`
}

func (c check) label() string {
	if c.Name != "" {
		return c.Name
	}
	return c.Context
}

// result is the check's outcome: pending, or the conclusion in upper case.
func (c check) result() (outcome string, pending bool) {
	if c.Typename == "StatusContext" || c.Context != "" {
		s := strings.ToUpper(c.State)
		return s, s == "PENDING" || s == "EXPECTED" || s == ""
	}
	if !strings.EqualFold(c.Status, "COMPLETED") {
		return "", true
	}
	return strings.ToUpper(c.Conclusion), false
}

// redConclusions are the completed conclusions that make a base red; a
// cancelled run is usually a superseded one.
var redConclusions = map[string]bool{"failure": true, "timed_out": true, "startup_failure": true, "action_required": true}

type statusRow struct {
	CrewID string `json:"crew_id"`
	From   string `json:"from"`
	Kind   string `json:"kind"`
	Body   struct {
		State  string `json:"state"`
		Detail string `json:"detail"`
		PRURL  string `json:"pr_url"`
	} `json:"body"`
}

// Run is the command: the checks in order, the first failure refusing.
func Run(ctx context.Context, req Request, paths bus.Paths, stdout, stderr io.Writer, o Options) int {
	n, err := strconv.Atoi(req.PR)
	if err != nil || n <= 0 {
		say(stderr, "crew: merge: %s\n", Usage)
		return exitFailure
	}
	// Before the sender check, so a worker or role is told it never waives
	// rather than getting the generic sender refusal.
	waivers, reason := checkWaivers(req, o)
	if reason != "" {
		say(stderr, "crew: merge: refusing --waive-check — %s\n", reason)
		return exitFailure
	}
	// First, so a refused session never reaches GitHub, --dry-run included.
	if reason := sender.Check(ctx, "dispatcher:"+req.Crew, req.Crew, o.Reply.Sender); reason != "" {
		say(stderr, "crew: merge: refusing sender 'dispatcher:%s' — %s\n", req.Crew, reason)
		return exitFailure
	}
	refuse := func(format string, args ...any) int {
		say(stderr, "crew: merge: refusing PR %d — %s\n", n, fmt.Sprintf(format, args...))
		return exitFailure
	}
	log := paths.Log
	if req.Crew != "" {
		c, err := paths.Crew(req.Crew)
		if bus.IsRefusal(err) {
			say(stderr, "crew: %v\n", err)
			return exitFailure
		}
		if err != nil {
			say(stderr, "crew: merge: invalid crew id %s\n", req.Crew)
			return exitFailure
		}
		log = c.Log
	}
	var provenance string
	var grant policy.Grant
	if req.Policy != "" {
		if req.NoLedger || req.AllowNoCI {
			return refuse("--policy never waives a gate: drop --no-ledger/--allow-no-ci, or merge on the human's own approval")
		}
		g, err := loadPolicy(req.Policy, o)
		if err != nil {
			return refuse("standing policy '%s' is not in force: %s", plain(req.Policy), plain(err.Error()))
		}
		grant = g
		provenance = plain(grant.Provenance)
	}
	var report []string
	var opened *statusRow
	pass := func(format string, args ...any) { report = append(report, fmt.Sprintf(format, args...)) }
	if provenance != "" {
		pass("policy: %s", provenance)
	}

	p, code := viewPR(ctx, req.PR, !req.NoWait, o, refuse)
	if code != 0 {
		return code
	}
	switch {
	case p.State != "OPEN":
		return refuse("PR is %s, not OPEN; nothing to merge", strings.ToLower(p.State))
	case p.IsDraft:
		return refuse("PR is a draft; mark it ready for review first")
	case p.Mergeable == "UNKNOWN":
		return refuse("GitHub is still computing mergeability; retry")
	case p.Mergeable != "MERGEABLE":
		return refuse("PR is %s; have the worker rebase and resolve conflicts", strings.ToLower(p.Mergeable))
	}
	pass("pr: open, ready, mergeable")
	if grant.Preset {
		if code := checkEscalated(ctx, req.PR, o, refuse, pass); code != 0 {
			return code
		}
	}

	if len(p.Rollup) == 0 && !req.AllowNoCI {
		return refuse("head has no checks; pass --allow-no-ci if this repo has no CI")
	}
	used, code := headChecks(ctx, p, waivers, o, refuse, pass)
	if code != 0 {
		return code
	}
	if len(p.Rollup) == 0 {
		pass("head checks: none (--allow-no-ci)")
	}

	out, err := o.GH.Run(ctx, "api", "--paginate", "repos/{owner}/{repo}/commits/"+p.BaseRefName+"/check-runs?per_page=100",
		"--jq", `.check_runs[] | [.name, .status, .conclusion, .details_url] | @tsv`)
	if err != nil {
		if code, limited := refuseRateLimit(ctx, err, o, refuse); limited {
			return code
		}
		return refuse("could not read %s's check runs: %v", p.BaseRefName, err)
	}
	var ignored int
	for line := range strings.SplitSeq(out, "\n") {
		if line == "" {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) != 4 {
			return refuse("unreadable check runs of %s: %q", p.BaseRefName, line)
		}
		if !strings.EqualFold(f[1], "completed") || !redConclusions[strings.ToLower(f[2])] {
			continue
		}
		// Only `failure` is classified: a workflow file that fails to start never
		// gets a runner either, and that base really is broken.
		if strings.EqualFold(f[2], "failure") {
			never, err := neverStarted(ctx, o.GH, f[3])
			if code, limited := refuseRateLimit(ctx, err, o, refuse); limited {
				return code
			}
			if never {
				ignored++
				continue
			}
		}
		return refuse("base %s is red (%s: %s); fix the base before merging", p.BaseRefName, f[0], f[2])
	}
	if ignored > 0 {
		suffix := "s"
		if ignored == 1 {
			suffix = ""
		}
		pass("base %s: not red (%d check run%s never started — ignored)", p.BaseRefName, ignored, suffix)
	} else {
		pass("base %s: not red", p.BaseRefName)
	}

	data, err := os.ReadFile(log)
	if err != nil && !os.IsNotExist(err) {
		return refuse("could not read the bus: %v", err)
	}
	var lines []string
	if len(data) > 0 {
		lines = strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	}
	events := bus.EventsFromLines(lines)

	if req.NoLedger {
		pass("ledger: skipped (--no-ledger)")
	} else {
		var code int
		if opened, code = checkLedger(ctx, req, grant.Preset, p.URL, p.HeadRefOid, lines, paths, o, refuse, pass); code != 0 {
			return code
		}
	}

	if code := checkUnread(lines, events, req, p.URL, paths, refuse, pass); code != 0 {
		return code
	}
	if grant.Preset {
		if code := checkReopened(lines, events, *opened, p.URL, refuse, pass); code != 0 {
			return code
		}
	}

	var audit waiverAudit
	if len(used) > 0 {
		// Resolved on --dry-run too, so a passing dry run cannot hit the no-crew
		// refusal for real.
		if audit, code = prepareWaiverRows(req, p, lines, used, paths, o, refuse); code != 0 {
			return code
		}
	}

	if req.DryRun {
		say(stdout, "ok: all checks passed\n")
		for _, l := range report {
			say(stdout, "  %s\n", l)
		}
		return 0
	}
	if len(audit.lines) > 0 {
		if err := os.MkdirAll(filepath.Dir(audit.log), 0o755); err != nil {
			return refuse("could not record the waiver of %s on the bus: %v; not merging", plain(used[0].label), err)
		}
		for i, line := range audit.lines {
			if err := bus.Append(audit.log, line); err != nil {
				code := refuse("could not record the waiver of %s on the bus: %v; not merging", plain(used[i].label), err)
				voidWaivers(audit, i, stderr, o)
				return code
			}
		}
	}
	repo, marked := prRepo(p.URL)
	marked = marked && paths.State != ""
	if marked {
		if err := prmon.MarkCrewMerge(paths.State, repo, n); err != nil {
			say(stderr, "crew: merge: warning: could not record crew merge: %v\n", err)
		}
	}
	merged, err := o.GH.Combined(ctx, "pr", "merge", req.PR, "--squash", "--match-head-commit", p.HeadRefOid)
	if merged != "" {
		say(stdout, "%s\n", merged)
	}
	if err != nil {
		if marked {
			prmon.UnmarkCrewMerge(paths.State, repo, n)
		}
		code := refuse("gh pr merge failed: %v", err)
		voidWaivers(audit, len(audit.lines), stderr, o)
		return code
	}
	if provenance != "" {
		say(stdout, "merged under standing policy %s\n", provenance)
	}
	for _, w := range used {
		say(stdout, "waived check: %s (%s)%s\n", plain(w.label), plain(w.evidence), w.suffix())
	}
	if opened != nil {
		release(ctx, n, req.Policy, used, *opened, paths, stdout, stderr, o)
	}
	return 0
}

var prURLRe = regexp.MustCompile(`^https://github\.com/([^/]+)/([^/]+)/pull/[0-9]+$`)

// prRepo is the owner/name a PR URL belongs to; ok is false for any other URL.
func prRepo(prURL string) (repo string, ok bool) {
	m := prURLRe.FindStringSubmatch(prURL)
	if m == nil {
		return "", false
	}
	return m[1] + "/" + m[2], true
}

// waiver is one --waive-check; state is set once it waived an entry: "pending"
// or "never_started".
type waiver struct{ label, evidence, state string }

// suffix marks a waived runner-less failure in the report and stdout lines.
func (w waiver) suffix() string {
	if w.state == "never_started" {
		return " — failed without ever getting a runner"
	}
	return ""
}

// waiverMax caps a label or evidence so a check_waiver row stays far under
// bus.LineMax.
const waiverMax = 1024

// checkWaivers parses --waive-check and applies the refusals that need no
// GitHub call; reason is "" when the waivers (possibly none) may proceed.
func checkWaivers(req Request, o Options) ([]waiver, string) {
	if len(req.WaiveChecks) == 0 {
		return nil, ""
	}
	if getenv := o.Reply.Sender.Getenv; getenv != nil && (getenv("CREW_WORKER_ID") != "" || getenv("CREW_ROLE_ID") != "") {
		return nil, "CREW_WORKER_ID or CREW_ROLE_ID is set; workers and roles never waive a check"
	}
	waivers, reason := parseWaivers(req.WaiveChecks)
	if reason != "" {
		return nil, reason
	}
	if req.Policy != "" {
		return nil, "--policy never waives a gate: drop --waive-check, or merge without --policy on the human's own approval"
	}
	return waivers, ""
}

// parseWaivers splits each `label=evidence` at its first '=', so evidence may
// hold '=' and a label never can.
func parseWaivers(raw []string) ([]waiver, string) {
	var out []waiver
	for _, s := range raw {
		label, evidence, ok := strings.Cut(s, "=")
		if !ok {
			return nil, fmt.Sprintf("'%s' is not LABEL=EVIDENCE", plain(s))
		}
		evidence = strings.TrimSpace(evidence)
		switch {
		case label == "":
			return nil, fmt.Sprintf("empty label in '%s'", plain(s))
		case evidence == "":
			return nil, fmt.Sprintf("empty evidence for '%s'", plain(label))
		case len(label) > waiverMax || len(evidence) > waiverMax:
			return nil, fmt.Sprintf("the waiver of '%s' is over %d bytes; point the evidence at a log path instead", plain(label), waiverMax)
		case strings.ContainsFunc(label+evidence, unicode.IsControl):
			return nil, fmt.Sprintf("the waiver of '%s' contains a control character", plain(label))
		case slices.ContainsFunc(out, func(w waiver) bool { return w.label == label }):
			return nil, fmt.Sprintf("check '%s' given twice", plain(label))
		}
		out = append(out, waiver{label: label, evidence: evidence})
	}
	return out, ""
}

// headChecks is the head-checks gate: every rollup entry finished green, except
// a pending or never-started one a waiver names, or one the base does not
// require (a pending one, or a failure whose job never got a runner). used is
// the waivers that waived at least one entry, in the order given.
func headChecks(ctx context.Context, p pr, waivers []waiver, o Options, refuse func(string, ...any) int, pass func(string, ...any)) ([]waiver, int) {
	var labels []string
	for _, c := range p.Rollup {
		if !slices.Contains(labels, c.label()) {
			labels = append(labels, c.label())
		}
	}
	byLabel := map[string]waiver{}
	for _, w := range waivers {
		if !slices.Contains(labels, w.label) {
			shown := make([]string, len(labels))
			for i, l := range labels {
				shown[i] = plain(l)
			}
			return nil, refuse("no check '%s' on head %s to waive; head checks: %s", plain(w.label), p.HeadRefOid, strings.Join(shown, ", "))
		}
		byLabel[w.label] = w
	}
	isGreen := func(outcome string) bool { return outcome == "SUCCESS" || outcome == "NEUTRAL" || outcome == "SKIPPED" }
	nonGreen := map[string]int{}
	for _, c := range p.Rollup {
		if outcome, _ := c.result(); !isGreen(outcome) {
			nonGreen[c.label()]++
		}
	}
	for _, w := range waivers {
		if n := nonGreen[w.label]; n > 1 {
			return nil, refuse("check '%s' matches %d non-green entries on head %s; a waiver names exactly one check", plain(w.label), n, p.HeadRefOid)
		}
	}
	waived := map[string]string{}
	var (
		set    required.Set
		setErr error
		looked bool
		note   string
	)
	// Memoised: the post-loop check for required checks missing from the head
	// always calls it, so every head pays for the read once.
	requiredSet := func() (required.Set, error) {
		if !looked {
			set, setErr = required.Contexts(ctx, o.GH, "{owner}/{repo}", p.BaseRefName)
			looked = true
		}
		return set, setErr
	}
	for _, c := range p.Rollup {
		outcome, pending := c.result()
		note = ""
		green := isGreen(outcome)
		w, ok := byLabel[c.label()]
		if !ok {
			if pending || outcome == "FAILURE" && c.Typename != "StatusContext" && c.Context == "" {
				set, err := requiredSet()
				if code, limited := refuseRateLimit(ctx, err, o, refuse); limited {
					return nil, code
				}
				if err == nil && !set[c.label()] {
					skipped := "still running"
					if !pending {
						never, nerr := neverStarted(ctx, o.GH, c.DetailsURL)
						if code, limited := refuseRateLimit(ctx, nerr, o, refuse); limited {
							return nil, code
						}
						if !never {
							return nil, refuse("head check %s is %s; fix it or wait for a green re-run", c.label(), strings.ToLower(outcome))
						}
						skipped = "never started"
					}
					pass("head check %s: %s, not required by %s — not waited for", c.label(), skipped, p.BaseRefName)
					continue
				}
				if err != nil {
					note = fmt.Sprintf(" (required checks of %s could not be read: %v; treating every check as required)", p.BaseRefName, err)
				}
			}
			switch {
			case pending:
				return nil, refuse("checks still running (%s); retry when they finish%s", c.label(), note)
			case !green:
				return nil, refuse("head check %s is %s; fix it or wait for a green re-run%s", c.label(), strings.ToLower(outcome), note)
			}
			pass("head check %s: %s", c.label(), strings.ToLower(outcome))
			continue
		}
		label, evidence := plain(w.label), plain(w.evidence)
		if green {
			pass("head check %s: %s (waiver not needed)", label, strings.ToLower(outcome))
			continue
		}
		w.state = "pending"
		if !pending {
			never := false
			if outcome == "FAILURE" && c.Typename != "StatusContext" && c.Context == "" {
				var err error
				never, err = neverStarted(ctx, o.GH, c.DetailsURL)
				if code, limited := refuseRateLimit(ctx, err, o, refuse); limited {
					return nil, code
				}
				if err != nil {
					return nil, refuse("could not tell whether head check %s ever started: %v", label, err)
				}
			}
			if !never {
				return nil, refuse("head check %s finished %s; a finished check is never waivable — fix it or wait for a green re-run", label, strings.ToLower(outcome))
			}
			w.state = "never_started"
		}
		waived[w.label] = w.state
		pass("would waive check: %s (%s)%s", label, evidence, w.suffix())
	}
	// A required check GitHub has not created yet is not satisfied: a summary
	// job that only appears once the rest finish would otherwise be skipped,
	// and GitHub would then refuse the merge.
	set, err := requiredSet()
	if code, limited := refuseRateLimit(ctx, err, o, refuse); limited {
		return nil, code
	}
	switch {
	case errors.Is(err, required.ErrNoneRequired):
		// Neither source names a required check: nothing to verify.
	case err != nil:
		return nil, refuse("required checks of %s could not be read: %v; cannot tell whether a required check has not reported yet", p.BaseRefName, err)
	default:
		have := map[string]bool{}
		for _, c := range p.Rollup {
			have[c.label()] = true
		}
		var missing []string
		for name := range set {
			if !have[name] {
				missing = append(missing, name)
			}
		}
		slices.Sort(missing)
		for _, name := range missing {
			return nil, refuse("required check %s has not reported on head %s yet; retry when it does", name, p.HeadRefOid)
		}
	}
	var used []waiver
	for _, w := range waivers {
		if state := waived[w.label]; state != "" {
			w.state = state
			used = append(used, w)
		}
	}
	return used, 0
}

// waiverRow is a check_waiver bus row; the field order is the JSON order. It
// has no `to`, so it never wakes a dispatcher.
type waiverRow struct {
	TS       int64  `json:"ts"`
	CrewID   string `json:"crew_id"`
	From     string `json:"from"`
	Kind     string `json:"kind"`
	GHRepo   string `json:"gh_repo"`
	PR       int    `json:"pr"`
	PRURL    string `json:"pr_url"`
	Head     string `json:"head"`
	Check    string `json:"check"`
	Evidence string `json:"evidence"`
	State    string `json:"state"`
	Void     bool   `json:"void,omitempty"`
}

func (r waiverRow) encode() string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	// A struct of strings, ints and bools into a buffer cannot fail to encode.
	_ = enc.Encode(r)
	return strings.TrimSuffix(b.String(), "\n")
}

// waiverAudit is the check_waiver rows of the used waivers, in their order,
// encoded in lines, and the log they go to.
type waiverAudit struct {
	log   string
	rows  []waiverRow
	lines []string
}

// prepareWaiverRows resolves the crew the waivers are recorded under (--crew,
// else the caller's crew, else the PR's pr_open crew) and encodes their rows.
func prepareWaiverRows(req Request, p pr, lines []string, used []waiver, paths bus.Paths, o Options, refuse func(string, ...any) int) (waiverAudit, int) {
	crew := req.Crew
	if crew == "" && o.CrewID != nil {
		crew = o.CrewID()
	}
	if crew == "" {
		if row := newestPROpen(lines, p.URL, req.Crew); row != nil {
			crew = row.CrewID
		}
	}
	if crew == "" {
		return waiverAudit{}, refuse("no crew to attribute the --waive-check waiver to; pass --crew")
	}
	c, err := paths.Crew(crew)
	if bus.IsRefusal(err) {
		return waiverAudit{}, refuse("%v", err)
	}
	if err != nil {
		return waiverAudit{}, refuse("invalid crew id %s", plain(crew))
	}
	n, _ := strconv.Atoi(req.PR)
	audit := waiverAudit{log: c.Log}
	for _, w := range used {
		row := waiverRow{
			TS: o.Reply.Clock.RealMS(), CrewID: crew, From: "dispatcher:" + crew, Kind: "check_waiver",
			GHRepo: ghRepo(p.URL), PR: n, PRURL: p.URL, Head: p.HeadRefOid, Check: w.label, Evidence: w.evidence, State: w.state,
		}
		line := row.encode()
		if len(line) > bus.LineMax {
			return waiverAudit{}, refuse("the waiver row of %s is over %d bytes", plain(w.label), bus.LineMax)
		}
		audit.rows = append(audit.rows, row)
		audit.lines = append(audit.lines, line)
	}
	return audit, 0
}

// voidWaivers appends a void copy of the first n rows of audit, already on the
// bus, once a later append or `gh pr merge` has failed. The refusal stands
// either way, so a failed append only warns.
func voidWaivers(audit waiverAudit, n int, stderr io.Writer, o Options) {
	for _, row := range audit.rows[:n] {
		row.TS, row.Void = o.Reply.Clock.RealMS(), true
		if err := bus.Append(audit.log, row.encode()); err != nil {
			say(stderr, "crew: merge: could not void the check_waiver row of %s: %v\n", plain(row.Check), err)
		}
	}
}

// ghRepo is the owner/repo of a PR URL's path, on any host; "" when the URL
// does not parse.
func ghRepo(prURL string) string {
	u, err := url.Parse(prURL)
	if err != nil {
		return ""
	}
	seg := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(seg) < 2 {
		return ""
	}
	return seg[0] + "/" + seg[1]
}

// viewPR reads the PR. An open PR whose mergeable state is still UNKNOWN is
// re-read every w.Every until it settles or w.Bound has passed; wait false (or
// a zero Every) reads it once.
func viewPR(ctx context.Context, number string, wait bool, o Options, refuse func(string, ...any) int) (pr, int) {
	p, code := readPR(ctx, number, o, refuse)
	w := o.Mergeable
	if !wait || w.Every <= 0 {
		return p, code
	}
	if code != 0 || p.State != "OPEN" || p.IsDraft || p.Mergeable != "UNKNOWN" {
		return p, code
	}
	after := w.After
	if after == nil {
		after = time.After
	}
	watch := w.Watch
	if watch == nil {
		watch = startMergeableWatch
	}
	repo := ""
	if o.Git != nil {
		if url, err := o.Git.Run(ctx, o.Dir, "config", "--get", "remote.origin.url"); err == nil {
			repo = git.RepoSlug(url)
		}
	}
	events, stop := watch(ctx, repo, number)
	defer stop()
	for waited := w.Every; code == 0 && p.State == "OPEN" && !p.IsDraft && p.Mergeable == "UNKNOWN" && waited <= w.Bound; waited += w.Every {
		select {
		case <-events:
		case <-after(w.Every):
		case <-ctx.Done():
			return p, code
		}
		p, code = readPR(ctx, number, o, refuse)
	}
	return p, code
}

// startMergeableWatch runs `forged watch -R repo --pr pr --event
// mergeable.changed` as a child; any output line is a wake hint. With no
// forged, or once the stream ends, it stays silent and the timer carries the
// wait.
func startMergeableWatch(ctx context.Context, repo, pr string) (<-chan struct{}, func()) {
	events := make(chan struct{}, 1)
	noop := func() {}
	if _, err := exec.LookPath("forged"); err != nil {
		return events, noop
	}
	ctx, cancel := context.WithCancel(ctx)
	args := []string{"watch"}
	if repo != "" {
		args = append(args, "-R", repo)
	}
	args = append(args, "--pr", pr, "--event", "mergeable.changed")
	cmd := exec.CommandContext(ctx, "forged", args...)
	cmd.WaitDelay = 2 * time.Second
	pipe, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		cancel()
		return events, noop
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		sc := bufio.NewScanner(pipe)
		for sc.Scan() {
			select {
			case events <- struct{}{}:
			default:
			}
		}
		// A broken stream is silent, like an absent forged: the timer carries on.
		_ = sc.Err()
		_ = cmd.Wait()
	}()
	return events, func() {
		cancel()
		<-done
	}
}

func readPR(ctx context.Context, number string, o Options, refuse func(string, ...any) int) (pr, int) {
	out, err := o.GH.Run(ctx, "pr", "view", number, "--json", "state,isDraft,mergeable,headRefOid,baseRefName,url,statusCheckRollup")
	if err != nil {
		if code, limited := refuseRateLimit(ctx, err, o, refuse); limited {
			return pr{}, code
		}
		return pr{}, refuse("gh pr view failed: %v", err)
	}
	var p pr
	if err := json.Unmarshal([]byte(out), &p); err != nil {
		return pr{}, refuse("unreadable gh pr view output: %v", err)
	}
	return p, 0
}

// checkEscalated refuses a PR whose body has an exact `## Escalated` line: the
// critics' unresolved escalations, so the design was not accepted as is. It is
// its own call so the shared readPR query stays as it is.
func checkEscalated(ctx context.Context, number string, o Options, refuse func(string, ...any) int, pass func(string, ...any)) int {
	out, err := o.GH.Run(ctx, "pr", "view", number, "--json", "body")
	if err != nil {
		if code, limited := refuseRateLimit(ctx, err, o, refuse); limited {
			return code
		}
		return refuse("could not read the PR body: %v", err)
	}
	var v struct {
		Body string `json:"body"`
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		return refuse("unreadable gh pr view body output: %v", err)
	}
	for line := range strings.SplitSeq(v.Body, "\n") {
		if strings.TrimRight(line, "\r ") == "## Escalated" {
			return refuse("PR #%s has an ## Escalated section — the owner decides", number)
		}
	}
	pass("pr body: no ## Escalated section")
	return 0
}

// checkReopened refuses when the branch's newest session, in any crew, is not
// where the pr_open row left it: a re-dispatch that has not opened this PR
// again, or a session whose latest status is past pr_open/done.
func checkReopened(lines []string, events []bus.Event, opened statusRow, url string, refuse func(string, ...any) int, pass func(string, ...any)) int {
	branch := strings.TrimPrefix(opened.From, "worker:")
	if i := strings.LastIndex(branch, "#s"); i >= 0 {
		branch = branch[:i]
	}
	docs := make([]any, len(events))
	for i, ev := range events {
		docs[i] = ev.Doc
	}
	folded, err := sessions.Fold(docs, branch, "", float64(time.Now().Unix()))
	if err != nil {
		return refuse("could not fold the sessions of %s: %s", plain(branch), plain(err.Error()))
	}
	rows, _ := folded.([]any)
	var newest map[string]any
	if len(rows) > 0 {
		newest, _ = rows[len(rows)-1].(map[string]any)
	}
	session, _ := newest["worker_id"].(string)
	state, _ := newest["state"].(string)
	if state == "" {
		state = "dispatched"
	}
	if session != opened.From {
		hint := ""
		if crew, ok := prOpenCrew(lines, url, session); ok {
			hint = fmt.Sprintf("; its pr_open is under crew %s, so merge with --crew %s or without --crew", plain(crew), plain(crew))
		}
		return refuse("%s was re-dispatched (session %s, newest status %s) — wait for its pr_open%s", plain(branch), plain(session), plain(state), hint)
	}
	if state != "pr_open" && state != "done" {
		return refuse("%s re-opened its pipeline (newest status %s) — wait for its pr_open", plain(session), plain(state))
	}
	pass("pipeline: %s is at %s", plain(session), plain(state))
	return 0
}

// prOpenCrew is the crew of session's newest pr_open for url; false when it
// posted none.
func prOpenCrew(lines []string, url, session string) (string, bool) {
	crew, found := "", false
	for _, line := range lines {
		var r statusRow
		if json.Unmarshal([]byte(line), &r) == nil && r.Kind == "status" && r.Body.State == "pr_open" && r.Body.PRURL == url && r.From == session {
			crew, found = r.CrewID, true
		}
	}
	return crew, found
}

// refuseRateLimit refuses naming the rate limit when err is one; limited is
// false for any other failure.
func refuseRateLimit(ctx context.Context, err error, o Options, refuse func(string, ...any) int) (code int, limited bool) {
	var re *gh.RunError
	if !errors.As(err, &re) || !gh.RateLimited(re.Stderr) {
		return 0, false
	}
	reset, known := gh.ResetOf(ctx, o.GH)
	return refuse("%s; wait until then before retrying", gh.RateLimitMessage(reset, known, time.Now())), true
}

// loadPolicy resolves the named grant through the injected loader, so a missing
// or refused one is never taken for in force.
func loadPolicy(name string, o Options) (policy.Grant, error) {
	if o.Policy == nil {
		return policy.Grant{}, errors.New("no policy loader")
	}
	return o.Policy(name)
}

// neverStarted reports whether the Actions job behind a failed check run never
// reached a runner, which makes its failure no evidence about the code it ran
// on. A check run that is not an Actions job, and any lookup that is not a
// clean answer, counts as started: a check is cleared only on a real answer. The
// lookup's error is returned so a rate limit can be told from the rest.
func neverStarted(ctx context.Context, c gh.Client, detailsURL string) (bool, error) {
	id := actionsJobID(detailsURL)
	if id == "" {
		return false, nil
	}
	out, err := c.Run(ctx, "api", "repos/{owner}/{repo}/actions/jobs/"+id,
		"--jq", `[.runner_name, (.steps | length)] | @tsv`)
	if err != nil {
		return false, err
	}
	// jq's @tsv leaves an empty first field for a null or empty runner_name.
	f := strings.Split(strings.TrimRight(out, "\n"), "\t")
	return len(f) == 2 && f[0] == "" && f[1] == "0", nil
}

// actionsJobID is the Actions job a check run belongs to, from its details_url
// (…/actions/runs/<run>/job/<job>). A check run posted by another app points
// elsewhere and reports "".
func actionsJobID(detailsURL string) string {
	i := strings.LastIndex(detailsURL, "/job/")
	if i < 0 || !strings.Contains(detailsURL[:i], "/actions/runs/") {
		return ""
	}
	id := detailsURL[i+len("/job/"):]
	if j := strings.IndexByte(id, '/'); j >= 0 {
		id = id[:j]
	}
	if id == "" || strings.ContainsFunc(id, func(r rune) bool { return r < '0' || r > '9' }) {
		return ""
	}
	return id
}

// release tells a worker still holding at pr_open that its PR merged, so it
// posts done instead of holding its slot for the dispatcher. The merge already
// happened, so a failed reply only warns.
func release(ctx context.Context, n int, policyName string, waived []waiver, opened statusRow, paths bus.Paths, stdout, stderr io.Writer, o Options) {
	log := paths.Log
	if c, err := paths.Crew(opened.CrewID); err == nil {
		log = c.Log
	}
	data, err := os.ReadFile(log)
	if err != nil {
		say(stderr, "crew: merge: could not release %s: %v\n", opened.From, err)
		return
	}
	var newest string
	for line := range strings.SplitSeq(string(data), "\n") {
		var r statusRow
		if json.Unmarshal([]byte(line), &r) == nil && r.Kind == "status" && r.From == opened.From {
			newest = r.Body.State
		}
	}
	if newest != "pr_open" {
		return
	}
	body := fmt.Sprintf("approved — PR #%d is merged", n)
	if policyName != "" {
		body += fmt.Sprintf(" under standing policy '%s'", policyName)
	}
	// The instruction leads: reply elides an oversized body from its tail.
	body += "; post done"
	if len(waived) > 0 {
		list := make([]string, len(waived))
		for i, w := range waived {
			list[i] = fmt.Sprintf("waived check: %s (%s)", plain(w.label), plain(w.evidence))
		}
		body += " — " + strings.Join(list, "; ")
	}
	var rerr bytes.Buffer
	if reply.Run(ctx, reply.Request{Crew: opened.CrewID, To: opened.From, Body: body}, paths, &rerr, o.Reply) != 0 {
		say(stderr, "crew: merge: PR merged, but could not release %s: %s\n", opened.From, strings.TrimSpace(rerr.String()))
		return
	}
	say(stdout, "released %s\n", opened.From)
}

// newestPROpen is the newest pr_open status row for the PR at url, from this
// crew when crew is set; nil when there is none. Each raw line is decoded on its
// own, so a corrupt line is skipped and does not hide the rows after it.
func newestPROpen(lines []string, url, crew string) *statusRow {
	var found *statusRow
	for _, line := range lines {
		var r statusRow
		if json.Unmarshal([]byte(line), &r) != nil || r.Kind != "status" || r.Body.State != "pr_open" || r.Body.PRURL != url {
			continue
		}
		if crew != "" && r.CrewID != crew {
			continue
		}
		found = &r
	}
	return found
}

// checkUnread refuses while a dispatcher msg to the PR worker's newest session
// is undelivered: the worker would be merged out from under a follow-up it never
// read. Merge only reads the marks; delivery records them.
func checkUnread(lines []string, events []bus.Event, req Request, url string, paths bus.Paths, refuse func(string, ...any) int, pass func(string, ...any)) int {
	row := newestPROpen(lines, url, req.Crew)
	if row == nil {
		pass("unread: skipped (no worker pr_open for this PR)")
		return 0
	}
	branch := strings.TrimPrefix(row.From, "worker:")
	if i := strings.LastIndex(branch, "#s"); i >= 0 {
		branch = branch[:i]
	}
	docs := make([]any, len(events))
	for i, ev := range events {
		docs[i] = ev.Doc
	}
	// Every crew: a re-dispatch of the branch may carry another crew id.
	folded, err := sessions.Fold(docs, branch, "", float64(time.Now().Unix()))
	if err != nil {
		return refuse("could not fold the sessions of %s: %s", plain(branch), plain(err.Error()))
	}
	// The pr_open session may have been replaced since; its successor is who a
	// directive now reaches.
	rows, _ := folded.([]any)
	var newest map[string]any
	if len(rows) > 0 {
		newest, _ = rows[len(rows)-1].(map[string]any)
	}
	session, _ := newest["worker_id"].(string)
	if session == "" || !bus.IsSessionID(session) {
		return refuse("the newest session of %s (%s) has no session id, so no msg can be checked for it; re-dispatch the branch (dispatch --pr %s) to clear this", plain(branch), plain(session), req.PR)
	}
	var undelivered []map[string]any
	for _, crew := range sessionCrews(events, session, row.CrewID) {
		state := paths.Dir
		if bc, err := paths.Crew(crew); err == nil {
			state = bc.State
		}
		found, err := unread.Directives(events, crew, session, marks.Read(state, crew, session))
		if err != nil {
			return refuse("could not check %s for undelivered msgs: %s", plain(session), plain(err.Error()))
		}
		undelivered = append(undelivered, found...)
	}
	if len(undelivered) == 0 {
		pass("unread: none for %s", plain(session))
		return 0
	}
	list := make([]string, len(undelivered))
	for i, m := range undelivered {
		ts, _ := json.Marshal(m["ts"])
		list[i] = fmt.Sprintf("ts %s %s", plain(string(ts)), plain(fmt.Sprintf("%q", excerpt(m["body"]))))
	}
	if terminal, _ := newest["terminal"].(bool); terminal {
		state, _ := newest["state"].(string)
		return refuse("dispatcher msg(s) to %s not yet delivered: %s; the session ended (%s) and a stopped session never reads its inbox; re-dispatch the branch (dispatch --pr %s)", plain(session), strings.Join(list, "; "), plain(state), req.PR)
	}
	return refuse("dispatcher msg(s) to %s not yet delivered: %s; let the worker read it (crew nudge %s), or re-dispatch the branch if its session ended", plain(session), strings.Join(list, "; "), plain(branch))
}

// sessionCrews are the crews a directive to session may sit under: the crew of
// its pr_open row, and the crew of each dispatch/resume row that started the
// session (a re-dispatch can carry another crew id). A plain status row never
// names one: a worker can post a status under any crew id.
func sessionCrews(events []bus.Event, session, prOpenCrew string) []string {
	crews := []string{prOpenCrew}
	for _, ev := range events {
		if ev.Kind != bus.KindDispatch && ev.Kind != bus.KindResume {
			continue
		}
		doc, _ := ev.Doc.(map[string]any)
		if id, _ := doc["worker_id"].(string); id == session && !slices.Contains(crews, ev.CrewID) {
			crews = append(crews, ev.CrewID)
		}
	}
	return crews
}

// plain makes a bus-supplied string safe to print: invisible code points and
// control characters (C1 included, which json.Marshal leaves raw) become
// \u{XXXX}. json.Marshal has already escaped C0 as \u00XX, so that text is not
// escaped twice.
func plain(s string) string {
	var b strings.Builder
	for _, r := range invisible.Escape(s) {
		if unicode.IsControl(r) {
			fmt.Fprintf(&b, `\u{%04X}`, r)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// excerpt is a msg body as one line of text, cut to 80 runes.
func excerpt(body any) string {
	text, ok := body.(string)
	if !ok {
		b, _ := json.Marshal(body)
		text = string(b)
	}
	text = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(text)
	if r := []rune(text); len(r) > 80 {
		text = string(r[:80])
	}
	return text
}

// checkLedger re-runs the pr_open gate on the newest pr_open row for this PR,
// whose head is head, and returns that row.
func checkLedger(ctx context.Context, req Request, preset bool, url, head string, lines []string, paths bus.Paths, o Options, refuse func(string, ...any) int, pass func(string, ...any)) (*statusRow, int) {
	found := newestPROpen(lines, url, req.Crew)
	if found == nil {
		return nil, refuse("no pr_open ledger on this bus for %s; check --crew, or pass --no-ledger for a PR no worker opened", url)
	}

	in := ledger.Input{From: found.From, Crew: found.CrewID, Detail: found.Body.Detail, Log: lines}
	var doc doc
	var trusted bool
	branch, ok := verify.BranchOf(found.From)
	if ok {
		text, present, err := verify.ReadTask(paths.Dir, branch)
		if err != nil {
			return nil, refuse("could not read the dispatched task record of %s: %v", found.From, err)
		}
		trusted = present
		if present {
			doc = parseDoc(text)
		} else {
			var err error
			if doc, err = taskDoc(ctx, branch, paths, o); err != nil {
				return nil, refuse("could not locate the task doc of %s: %v", found.From, err)
			}
		}
	}
	if doc.unreadable {
		in.TaskDocErr = true
	}
	if preset && doc.text == "" {
		return nil, refuse("cannot read the task doc of %s, so its review gate cannot be re-checked — the owner decides", plain(found.From))
	}
	in.TaskDoc = doc.text
	if doc.kind != "" && doc.kind != "implement" {
		pass("ledger: skipped (kind %s)", doc.kind)
		return found, 0
	}
	// Only the dispatched record earns the verify exemption: a worktree doc is
	// the worker's to edit.
	if trusted {
		items := acceptance.Parse(doc.text)
		if len(acceptance.Runnable(items)) > 0 {
			if msg := verify.Gate(verify.GateInput{Lines: lines, Crew: found.CrewID, From: found.From, Head: head, Items: items}); msg != "" {
				return nil, refuse("the verify gate of %s no longer passes on the PR head: %s", found.From, msg)
			}
		}
		in.Verified = acceptance.VerifiedIDs(items)
		for _, it := range acceptance.Manual(items) {
			in.Manual = append(in.Manual, it.ID)
		}
	}
	if msg := ledger.Check(in); msg != "" {
		return nil, refuse("the ledger of %s no longer validates: %s", found.From, msg)
	}
	trustedText := ""
	if trusted {
		trustedText = doc.text
	}
	proto := status.Protocol(lines, found.CrewID, found.From, trustedText)
	if proto != "light" && (doc.tier == "standard" || doc.tier == "deep" || doc.text == "") {
		if msg := rereview.Check(lines, found.CrewID, found.From); msg != "" {
			return nil, refuse("the re-review gate of %s no longer passes: %s", found.From, msg)
		}
	}
	if preset && (doc.tier == "standard" || doc.tier == "deep") {
		posted, err := status.ReviewSeamPosted(lines, found.CrewID, found.From, doc.engine)
		if err != nil {
			return nil, refuse("the review gate of %s could not be re-checked: %s", plain(found.From), plain(err.Error()))
		}
		if !posted {
			return nil, refuse("the review gate of %s no longer passes — no live review seam on the bus (a later reviewer reject or a re-request cancelled it)", plain(found.From))
		}
	}
	pass("ledger: %s validates", found.From)
	return found, 0
}

type doc struct {
	text, kind, tier, engine string
	unreadable               bool
}

// taskDoc is the WORKER_TASK.md of the branch when its worktree still
// exists; without it only the ledger's form is checked. A git that cannot list
// worktrees is an error, so a weaker check is never taken silently.
func taskDoc(ctx context.Context, branch string, paths bus.Paths, o Options) (doc, error) {
	list, err := git.Worktrees(ctx, o.Git, o.Dir, paths.Common)
	if err != nil {
		return doc{}, err
	}
	var dir string
	for _, rec := range strings.Split(list, "\n\n") {
		var path string
		var match bool
		for line := range strings.SplitSeq(rec, "\n") {
			if v, ok := strings.CutPrefix(line, "worktree "); ok {
				path = v
			}
			if line == "branch refs/heads/"+branch {
				match = true
			}
		}
		if match {
			dir = path
			break
		}
	}
	if dir == "" {
		return doc{}, nil
	}
	path := dir + "/WORKER_TASK.md"
	if st, err := os.Stat(path); err != nil || !st.Mode().IsRegular() {
		return doc{}, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return doc{unreadable: true}, nil
	}
	return parseDoc(string(b)), nil
}

func parseDoc(text string) doc {
	return doc{text: text, kind: ledger.HeaderField(text, "kind"), tier: ledger.HeaderField(text, "tier"), engine: ledger.HeaderField(text, "engine")}
}

func say(w io.Writer, format string, args ...any) { _, _ = fmt.Fprintf(w, format, args...) }
