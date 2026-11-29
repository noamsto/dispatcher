// Package adopt is `crew adopt`: re-attaching the caller to a crew that is
// already on disk after a restart lost CREW_ID (#29), and releasing the
// `dispatched` labels a crew that died mid-claim left behind (#73).
//
// stdout is a machine channel: callers run `CREW_ID=$(crew adopt <id> $PPID)`,
// so it carries the bare id alone and every message the run has to say — kept
// claim, released label, refusal — goes to stderr.
//
// The pid file and `$dir/pidfile.log` are shared with the bash arms that still
// write them (`register`, `deregister`) and with the readers in crews and
// dispatch, so the line format and the append protocol are contracts, not
// internals: `_pidfile_log`, `_bus_append` and `_owner_pid` have Go copies here
// or in internal/crews.
package adopt

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/ascii"
	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/claimindex"
	"github.com/noamsto/dispatcher/crew/internal/clock"
	"github.com/noamsto/dispatcher/crew/internal/crews"
	"github.com/noamsto/dispatcher/crew/internal/filekind"
	"github.com/noamsto/dispatcher/crew/internal/gh"
	"github.com/noamsto/dispatcher/crew/internal/git"
	"github.com/noamsto/dispatcher/crew/internal/jqrun"
	"github.com/noamsto/dispatcher/crew/internal/jsonval"
	"github.com/noamsto/dispatcher/crew/internal/proc"
	"github.com/noamsto/dispatcher/crew/internal/roster"
	"github.com/noamsto/dispatcher/crew/internal/tmux"
)

const usage = "crew: adopt [--force | --reattach] <id> [pid]"

const exitFailure = 1

// claimsProgram is the arm's claim fold. See the file for the one patch a jq
// program needs before jqrun can run it.
//
//go:embed claims.jq
var claimsProgram string

// Options is everything Run reads beyond the bus: the pid probes, the clock the
// log line stamps, the commands the arm shells out to, and the process identity
// the log line records.
type Options struct {
	// Proc answers whether the recorded dispatcher is alive, whether it is
	// this process's ancestor, the owner-pid walk and the parent's command line.
	Proc proc.Table
	// Clock.Now is the clock the pidfile.log line stamps.
	Clock clock.Clock
	// Gh runs gh. Listing uses Combined, as the arm's `$(gh … 2>&1)`, because
	// the text it captures is what its failure line prints.
	Gh gh.Client
	// Git runs `git worktree list --porcelain` once per branch as the arm does.
	// A failed git is the arm's empty `$(…)`: no worktree, not an error.
	Git git.Client
	// Tmux answers the two reads that decide whether a worktree is occupied:
	// the window list and the caller's own window. `_occupants` also reads the
	// pane list, but those rows fill only the advisory `engine`/`panes` fields
	// of the JSON it prints, and adopt asks just whether that array is empty.
	Tmux tmux.Client
	// Getenv reads TMUX_PANE.
	Getenv func(string) string
	// PID, PPID and Pwd are `$$`, `$PPID` and `$PWD` of the arm. crew.sh execs
	// this binary, so the Go process keeps the arm's pid and its parent is the
	// caller's shell — the same three fields bash writes.
	PID  int
	PPID int
	Pwd  string
}

// claim is one issue this crew claimed, with every branch any crew claimed it
// on: field one of a fold row is the issue as text, field two this crew's
// branch and the rest the other branches — the arm's `crow` array.
type claim struct {
	issue    string
	branch   string
	branches []string
}

// Request is the parsed argv of `crew adopt [--force | --reattach] <id> [pid]`.
type Request struct {
	ID       string
	PID      string
	Force    bool
	Reattach bool
}

// refuseNotHome is adopt's layout-2 gate: a crew visiting this host, or homed
// in another repo, is adopted where it lives. It returns 0 for a crew homed here.
func refuseNotHome(paths bus.Paths, id string, stderr io.Writer) int {
	m, err := bus.ReadMeta(paths.State, id)
	if err != nil {
		say(stderr, "crew: %v\n", err)
		return exitFailure
	}
	if m.Visiting {
		say(stderr, "crew: crew %s is visiting this host (home %s) — adopt it there\n", id, m.HomeHost)
		return exitFailure
	}
	if !crews.HomedHere(paths, m) {
		home := "no repo"
		if m.HomeRepo != nil {
			home = *m.HomeRepo
		}
		say(stderr, "crew: crew %s is homed in %s, not here\n", id, home)
		return exitFailure
	}
	return 0
}

func Run(ctx context.Context, req Request, paths bus.Paths, stdout, stderr io.Writer, o Options) int {
	o = o.withDefaults()

	if req.Reattach && req.Force {
		say(stderr, "crew: adopt: --reattach never takes --force\n")
		say(stderr, "%s\n", usage)
		return exitFailure
	}
	if req.Reattach && (req.ID == "" || req.PID == "") {
		say(stderr, "%s\n", usage)
		return exitFailure
	}
	if req.Reattach {
		return reattach(ctx, req, paths, stderr, o)
	}

	id := req.ID
	if id == "" {
		say(stderr, "%s\n", usage)
		return exitFailure
	}
	// The same charset bus.ValidCrewID gates every other writer of a crew id
	// with: an unsanitized id reaches file paths and jq arguments downstream.
	bc, err := paths.Crew(id)
	if bus.IsRefusal(err) {
		say(stderr, "crew: %v\n", err)
		return exitFailure
	}
	if err != nil {
		say(stderr, "crew: invalid crew id — expected only letters, digits, '.', '_' and '-'\n")
		return exitFailure
	}
	if bc.Layout == 2 {
		if code := refuseNotHome(paths, id, stderr); code != 0 {
			return code
		}
	}

	// The pid to record. `${2:-…}` falls back to the owner walk on an empty
	// second arg as well as a missing one, and whatever text results is written
	// verbatim — the arm never checks it names a real process.
	pidText := req.PID
	if pidText == "" {
		pidText = strconv.Itoa(proc.OwnerPID(o.Proc, o.PPID))
	}

	cdir := bc.Dir
	pidfile := cdir + "/pid"

	// A crew is known from the directory, or from the bus when a restart took
	// the directory with it: the id still has to appear in the log to be
	// adopted rather than invented.
	if !filekind.IsDir(cdir) && !loggedCrew(paths, id) {
		say(stderr, "crew: no crew '%s' in this repo — run 'crew crews' to list them, or 'crew new' to start one\n", id)
		return exitFailure
	}

	epid, _ := crews.PidFileText(pidfile)
	live := false
	if a := crews.PidAlive(o.Proc, o.Clock.Now(), pidfile, epid); a != nil && *a {
		live = true
	}

	if !req.Force && live {
		// A live owner that is this process's ancestor is the idempotent case:
		// `dispatch` adopts the crew it just made on every retry. Liveness
		// already proved the text is a positive integer, so the parse cannot fail.
		n, _ := strconv.Atoi(epid)
		if !proc.IsAncestor(o.Proc, n) {
			o.pidfileLog(bc.State, "adopt", "refused", id, epid, pidText)
			say(stderr, "crew: crew '%s' still has a live dispatcher — 'crew new' starts your own; '--force' overrides if that process is a stale pid reuse\n", id)
			return exitFailure
		}
	}

	if err := os.MkdirAll(cdir, 0o755); err != nil {
		say(stderr, "crew: adopt: %v\n", err)
		return exitFailure
	}
	if err := crews.WritePidStart(o.Proc, pidfile, pidText); err != nil {
		say(stderr, "crew: adopt: %v\n", err)
		return exitFailure
	}
	if err := os.WriteFile(pidfile, []byte(pidText+"\n"), 0o644); err != nil {
		_ = os.Remove(crews.PidStartFile(pidfile))
		say(stderr, "crew: adopt: %v\n", err)
		return exitFailure
	}
	// Plain adopt is an explicit takeover by a dispatcher in this repo, so the
	// crew becomes home here whatever it was before.
	if err := crews.WriteHome(paths, bc); err != nil {
		say(stderr, "crew: adopt: %v\n", err)
		return exitFailure
	}
	outcome := "ok"
	if req.Force && live {
		outcome = "forced"
	}
	o.pidfileLog(bc.State, "adopt", outcome, id, epid, pidText)

	// The pane travels with the pid: a stale pane file would keep naming the
	// previous dispatcher's pane, and readers tolerate its absence.
	panefile := cdir + "/pane"
	if pane := o.Getenv("TMUX_PANE"); pane != "" {
		if err := os.WriteFile(panefile, []byte(pane+"\n"), 0o644); err != nil {
			say(stderr, "crew: adopt: %v\n", err)
			return exitFailure
		}
	} else if err := os.Remove(panefile); err != nil && !errors.Is(err, fs.ErrNotExist) {
		say(stderr, "crew: adopt: %v\n", err)
		return exitFailure
	}
	// The engine travels with the pid too: the dash reads it to show a parked
	// pi/codex/cursor dispatcher as parked.
	enginefile := cdir + "/engine"
	if engine := o.Getenv("CREW_ENGINE"); engine != "" {
		if err := os.WriteFile(enginefile, []byte(engine+"\n"), 0o644); err != nil {
			say(stderr, "crew: adopt: %v\n", err)
			return exitFailure
		}
	} else if err := os.Remove(enginefile); err != nil && !errors.Is(err, fs.ErrNotExist) {
		say(stderr, "crew: adopt: %v\n", err)
		return exitFailure
	}

	// A crew adopted over a dead dispatcher picks up the labels its owner
	// claimed and never released; one adopted from a live ancestor changes
	// nothing about who owns the work, so it releases nothing.
	if !live {
		o.releaseClaims(ctx, paths, id, stderr)
	}

	say(stdout, "%s\n", id)
	return 0
}

// loggedCrew is the arm's `jq -r 'select(.crew_id == $id)' | head -1`: any row
// naming the id, from the readable prefix of the log. A torn tail is what
// ReadEventsTolerant is for.
func loggedCrew(paths bus.Paths, id string) bool {
	c, err := paths.Crew(id)
	if err != nil {
		return false
	}
	events, _ := bus.ReadEventsTolerant(c.Log)
	for _, ev := range events {
		if ev.CrewID == id {
			return true
		}
	}
	return false
}

// releaseClaims is the arm's claim release: for each issue this crew claimed
// while it was dispatched, drop the `dispatched` label unless the branch is
// still occupied or heads an open PR.
func (o Options) releaseClaims(ctx context.Context, paths bus.Paths, id string, stderr io.Writer) {
	claims := claimRows(paths, id)
	if len(claims) == 0 {
		return
	}
	heads, err := o.Gh.Combined(gh.Live(ctx), "pr", "list", "--state", "open", "--limit", "500",
		"--json", "headRefName", "--jq", ".[].headRefName")
	if err != nil {
		// The arm's `2>&1`: gh's own message is captured, not printed, so this
		// line is the only place it reaches the terminal.
		say(stderr, "crew adopt: could not list open PRs (%s) — leaving the recorded claims in place\n", heads)
		return
	}
	for _, c := range claims {
		if c.issue == "" {
			continue
		}
		// `gh issue edit` takes a number, and the bus is caller-writable, so a
		// malformed issue is reported and skipped rather than passed as an argv
		// word. The well-formed rows beside it still release.
		if !ascii.IsDigits(c.issue) {
			say(stderr, "crew adopt: skipping a claim row whose issue is not a number (%s)\n", c.issue)
			continue
		}
		if held := o.held(ctx, c, heads); held != "" {
			say(stderr, "%s\n", held)
			continue
		}
		if _, err := o.Gh.Run(ctx, "issue", "edit", c.issue, "--remove-label", "dispatched"); err == nil {
			say(stderr, "crew adopt: released the dispatched label on #%s (%s)\n", c.issue, c.branch)
			if err := claimindex.Release(ctx, o.Git, paths.Common, o.Getenv, c.issue, id, o.Clock.Now()); err != nil {
				say(stderr, "crew adopt: could not record the release of #%s in the claim index: %v\n", c.issue, err)
			}
			continue
		}
		say(stderr, "crew adopt: could not remove the dispatched label from #%s (%s)\n", c.issue, c.branch)
	}
}

// held is the arm's per-claim gate, answered with the line it prints to keep
// the claim, or "" when the label can go. Every branch the issue was claimed on
// is checked, not only this crew's: two crews working the same issue on two
// branches must not have the label pulled out from under the live one.
func (o Options) held(ctx context.Context, c claim, heads string) string {
	for _, cb := range c.branches {
		wt := roster.WorktreePath(git.Output(ctx, o.Git, "", "worktree", "list", "--porcelain"), cb)
		if wt != "" && filekind.IsDir(wt) && o.occupied(ctx, wt) {
			return fmt.Sprintf("crew adopt: keeping #%s — a worker still occupies %s", c.issue, cb)
		}
		if hasLine(heads, cb) {
			return fmt.Sprintf("crew adopt: keeping #%s — %s heads an open PR", c.issue, cb)
		}
	}
	return ""
}

// occupied is the arm's `[ "$(_occupants "$wt")" != '[]' ]`: a crewed window
// that is neither the dispatcher's nor the caller's own, rooted at exactly this
// path.
func (o Options) occupied(ctx context.Context, wt string) bool {
	self := ""
	if pane := o.Getenv("TMUX_PANE"); pane != "" {
		self = tmux.Output(ctx, o.Tmux, "display-message", "-p", "-t", pane, "#{window_id}")
	}
	windows := tmux.Output(ctx, o.Tmux, "list-windows", "-a", "-F", "#{window_id}\t#{@crew_name}\t#{pane_current_path}")
	for _, line := range strings.Split(windows, "\n") {
		// `IFS=$'\t' read -r wid nm path`: tab is IFS whitespace, so runs of it
		// collapse and the last field keeps whatever is left of the line.
		wid, nm, path := read3(line)
		if wid == "" || wid == self || path != wt || nm == "" || nm == "dispatcher" {
			continue
		}
		return true
	}
	return false
}

// claimRows is the arm's fold: the issues whose newest claim belongs to this
// crew, each with the branches it was claimed on. `jq -s` reads the whole log
// or nothing, so an unreadable or corrupt log is no claims at all — the arm's
// `2>/dev/null || true`.
func claimRows(paths bus.Paths, id string) []claim {
	c, err := paths.Crew(id)
	if err != nil {
		return nil
	}
	events, err := bus.ReadEvents(c.Log)
	if err != nil {
		return nil
	}
	docs := make([]any, len(events))
	for i, ev := range events {
		docs[i] = ev.Doc
	}
	out, err := jqrun.RunAny(claimsProgram, docs, 0, map[string]any{"id": id})
	if err != nil {
		return nil
	}
	var adopted []claim
	rows, _ := out.([]any)
	for _, row := range rows {
		cols, _ := row.([]any)
		// The fold emits [issue, branch, others…]; anything shorter is not a row.
		if len(cols) < 2 {
			continue
		}
		c := claim{issue: jsonval.RawText(cols[0]), branch: jsonval.RawText(cols[1])}
		for _, b := range cols[1:] {
			c.branches = append(c.branches, jsonval.RawText(b))
		}
		adopted = append(adopted, c)
	}
	return adopted
}

// pidfileLog is `_pidfile_log` for this run's caller identity.
func (o Options) pidfileLog(state, action, outcome, crew, oldPID, newPID string) {
	crews.PidfileLog(state, crews.Caller{
		Now: o.Clock.Now(), PID: o.PID, PPID: o.PPID, Pwd: o.Pwd, By: o.Proc.Args(o.PPID),
	}, action, outcome, crew, oldPID, newPID)
}

func (o Options) withDefaults() Options {
	if o.Clock.Now == nil {
		o.Clock.Now = time.Now
	}
	if o.Gh == nil {
		o.Gh = gh.Exec{}
	}
	if o.Git == nil {
		o.Git = git.Exec{}
	}
	if o.Tmux == nil {
		o.Tmux = tmux.Exec{}
	}
	if o.Proc == nil {
		o.Proc = proc.OS{}
	}
	if o.Getenv == nil {
		o.Getenv = os.Getenv
	}
	if o.Pwd == "" {
		o.Pwd, _ = os.Getwd()
	}
	return o
}

// read3 is `IFS=$'\t' read -r wid nm path` over one line. Tab is IFS
// whitespace, so runs of it are one separator and the edges of the line are
// trimmed, while the last field keeps the rest of the line — a tab inside a
// path stays part of it.
func read3(line string) (wid, nm, path string) {
	wid, rest := cutTab(strings.TrimLeft(line, "\t"))
	nm, rest = cutTab(rest)
	return wid, nm, strings.TrimRight(rest, "\t")
}

// cutTab splits at the first tab and swallows the run of tabs it ended.
func cutTab(s string) (field, rest string) {
	field, rest, found := strings.Cut(s, "\t")
	if !found {
		return field, ""
	}
	return field, strings.TrimLeft(rest, "\t")
}

// hasLine is the arm's `grep -qxF` over the PR head refs: whole-line equality,
// not a substring of a longer branch name.
func hasLine(text, line string) bool {
	for _, l := range strings.Split(text, "\n") {
		if l == line {
			return true
		}
	}
	return false
}

func say(w io.Writer, format string, args ...any) { _, _ = fmt.Fprintf(w, format, args...) }
