package reap

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/filekind"
	"github.com/noamsto/dispatcher/crew/internal/frame"
	"github.com/noamsto/dispatcher/crew/internal/gh"
	"github.com/noamsto/dispatcher/crew/internal/git"
	"github.com/noamsto/dispatcher/crew/internal/gitguard"
	"github.com/noamsto/dispatcher/crew/internal/lock"
	"github.com/noamsto/dispatcher/crew/internal/roster"
	"github.com/noamsto/dispatcher/crew/internal/wtgit"
)

// Options is what `crew reap` needs beyond its arguments and streams.
type Options struct {
	Probes Probes
	// PID owns the reap and ratings-sweep locks.
	PID int
	// Self is this binary, run as `reap-autosweep` for the async ratings sweep.
	Self string
	// RateRun is the in-process `crew rate` sweep.
	RateRun func(args []string, paths bus.Paths, cwd string, stdout, stderr io.Writer) int
	// FleetReap reaps one discovered repo, given its bus and checkout; nil
	// runs Run. Tests replace it to pin --fleet's loop without tmux, gh or a lock.
	FleetReap func(ctx context.Context, req Request, paths bus.Paths, cwd string, stdout, stderr io.Writer) int
	// RemoteProbe reports whether host answers a remote read for crew, run from
	// the repo checkout dir. Nil, or a refusal before any ssh, is unknown and
	// keeps the row: only a host that provably cannot answer is unreachable.
	RemoteProbe func(ctx context.Context, dir, host, crew string) bool
}

// run is one `crew reap`: the arm's flags and globals, shared by the candidate
// loop, `_reap_remove` and the --discard block.
type run struct {
	flags
	paths bus.Paths
	// trusted is the directory the process changed into (`_wt_trusted_cwd`);
	// every cwd-discovered git, gh and gtrash runs from it. reapCwd is the
	// caller's own cwd, which still decides "it is the current worktree".
	trusted, reapCwd string
	// repo is `reap_repo`: origin's owner/name for a github.com origin, else "".
	repo           string
	p              Probes
	o              Options
	stdout, stderr io.Writer
	// live is the livePanesFormat rows read once before the candidate loop.
	live string
	// keeps is non-nil under --json.
	keeps *keepLog
	// The --discard state `_reap_remove` re-checks against: the saved patch
	// ("" when there was nothing to save), the status and the scratch-index
	// tree it was saved from.
	discardPatch, discardSt, discardTree string
	clean                                *cleaner
	// docs is the bus, read once for the stale and ghost passes; staleRecs is
	// each branch's newest stale row once this run posted one; staleNow marks
	// the branches this pass found stale.
	docs      []map[string]any
	staleRecs map[string]staleRec
	staleNow  map[string]bool
	// l2Seen is each branch's first layout-2 owner any read this run saw; the
	// gate refuses a branch whose claim has since vanished or changed crew.
	l2Seen map[string]string
}

// Run is crew.sh's `reap)` arm: reclaim the window and worktree of workers
// whose PR has landed (or whose claimed issues closed). No crew filter: the
// workers worth reaping are the ones from earlier dispatcher sessions. The PR,
// not elapsed time, is the gate — a worker sits in `done` for as long as its PR
// takes to merge, and a time-based sweep would delete live work.
//
// Run changes the process's working directory to the trusted cwd, as the arm
// `cd`'d.
func Run(ctx context.Context, req Request, paths bus.Paths, cwd string, stdout, stderr io.Writer, o Options) int {
	r := &run{flags: newFlags(req), paths: paths, reapCwd: cwd, p: o.Probes, o: o, stdout: stdout, stderr: stderr, clean: &cleaner{}}
	if req.JSON {
		r.keeps = req.keeps
		r.stdout = io.Discard
		if r.keeps == nil {
			r.keeps = &keepLog{}
			defer r.keeps.write(stdout)
		}
	}
	// Never run reap's git from a worker's worktree (#633).
	dir, err := wtgit.TrustedCwd(paths.Common, cwd, stderr)
	if err == nil {
		err = os.Chdir(dir)
	}
	if err != nil {
		if !errors.Is(err, gitguard.ErrRefused) {
			_, _ = fmt.Fprintf(stderr, "crew: reap: %v\n", err)
		}
		return 1
	}
	r.trusted = dir
	// Resolved once, after the cwd is trusted: bus pr_urls are checked against it.
	r.repo = originGitHubRepo(ctx, r.p.Git)
	crews, crewErr := bus.RepoCrewRows(paths)
	r.noteSeen(crews.Crews)
	// An unreadable crew log counts as rows, so the fold reports it.
	if st, err := os.Stat(paths.Log); (err != nil || !st.Mode().IsRegular()) && crewErr == nil && len(crews.Events) == 0 {
		if r.discard != "" {
			return r.refuse("latest status is none")
		}
		return 0
	}

	stop := r.clean.notify()
	defer stop()
	defer r.clean.cleanup()

	if code := r.autosweep(); code != 0 {
		return code
	}
	if code, done := r.lockReap(); done {
		return code
	}
	if r.discard != "" {
		return r.discardBranch(ctx)
	}
	if code := r.idleRelease(ctx); code != 0 {
		return code
	}
	if !gh.Installed(ctx, r.p.Gh) {
		r.note("needs gh")
		return 0
	}
	if code := r.orphans(ctx); code != 0 {
		return code
	}
	r.gonePane(ctx)
	r.retireRemote(ctx)
	rows, err := r.latest("")
	if err != nil {
		return r.foldFailed(err)
	}
	if len(rows) == 0 {
		r.note("nothing done to reap")
		return 0
	}
	// Panes running an engine, to tell "finished worker" from "someone is in
	// there right now". Path-keyed like roster: lazytmux rewrites window names.
	r.live = r.p.tmuxOut(ctx, "list-panes", "-a", "-F", livePanesFormat)
	reaped := 0
	for _, row := range rows {
		if row.branch == "" {
			continue
		}
		retired, code := r.retireGhost(ctx, row)
		if code != 0 {
			return code
		}
		if retired {
			reaped++
			continue
		}
		removed, code := r.consider(ctx, row)
		if code != 0 {
			return code
		}
		if removed {
			reaped++
			continue
		}
		r.clearStale(row)
	}
	if !r.dry && reaped == 0 {
		r.note("nothing reclaimed")
	}
	return 0
}

// say reports an outcome, always.
func (r *run) say(msg string) { _, _ = fmt.Fprintf(r.stdout, "crew reap: %s\n", msg) }

// note is kept-worker bookkeeping, silenced under --quiet so the dispatch call
// site stays silent unless something actually happened.
func (r *run) note(msg string) {
	if !r.quiet {
		r.say(msg)
	}
}

// refuse is a --discard refusal; the arm exits 1.
func (r *run) refuse(why string) int {
	_, _ = fmt.Fprintf(r.stderr, "crew reap: refusing --discard %s — %s\n", r.discard, why)
	return 1
}

// foldFailed is the port doc's fold rule for the candidate fold: one
// `crew: reap: <log>: …` line, 2 unreadable or 5 corrupt.
func (r *run) foldFailed(err error) int {
	msg, code := bus.JQFailure(err)
	if errors.Is(err, bus.ErrNoLog) {
		msg, code = "No such file or directory", 2
	}
	log := r.paths.Log
	var decode *bus.DecodeError
	var open *bus.OpenError
	switch {
	case errors.As(err, &decode):
		log = decode.Path
	case errors.As(err, &open):
		log = open.Path
	}
	_, _ = fmt.Fprintf(r.stderr, "crew: reap: %s: %s\n", log, msg)
	return code
}

// guardOK reports a direct gitguard call the way `crew-go git-guard` did for
// the arm: a refusal has printed its reason, any other error (an unreadable
// baseline) is printed here. Either way the guard did not pass.
func (r *run) guardOK(err error) bool {
	if err == nil {
		return true
	}
	if !errors.Is(err, gitguard.ErrRefused) {
		_, _ = fmt.Fprintf(r.stderr, "refusing git: %v\n", err)
	}
	return false
}

// worktreePath is `git worktree list --porcelain | awk …` from the trusted
// cwd. A failed git is the arm's `set -e` abort: its status comes back
// non-zero.
func (r *run) worktreePath(ctx context.Context, branch string) (string, int) {
	out, err := r.p.Git.Run(ctx, "", "worktree", "list", "--porcelain")
	if err != nil {
		r.gitStderr(err)
		return "", shellStatus(err)
	}
	return roster.WorktreePath(out, branch), 0
}

// gitStderr passes a failed git's captured stderr to the reap's.
func (r *run) gitStderr(err error) {
	if ge := (*git.ExitError)(nil); errors.As(err, &ge) {
		_, _ = io.WriteString(r.stderr, ge.Stderr)
	}
}

// shellStatus is the shell's `$?` for a finished command: 127 when it never
// started.
func shellStatus(err error) int {
	if err == nil {
		return 0
	}
	var ee interface{ ExitCode() int }
	if errors.As(err, &ee) {
		if code := ee.ExitCode(); code > 0 {
			return code
		}
		return 1
	}
	return 127
}

// originGitHubRepo is `_origin_github_repo`: `_origin_repo` only for a
// github.com origin — the slug drops the host, and pr_urls are only ever
// github.com.
func originGitHubRepo(ctx context.Context, g git.Client) string {
	url, _ := g.Run(ctx, "", "config", "--get", "remote.origin.url")
	if !strings.HasPrefix(url, "https://github.com/") && !strings.HasPrefix(url, "git@github.com:") {
		return ""
	}
	return git.RepoSlug(url)
}

// lockReap takes `reap.lock.d`: two reaps racing a removal on one tree strand
// it. dispatch waits (it reads branch state right after its reap); the stream
// passes --no-wait. done means the arm exits with code here.
func (r *run) lockReap() (code int, done bool) {
	if r.json {
		return 0, false
	}
	ld := r.paths.Dir + "/reap.lock.d"
	owner := strconv.Itoa(r.o.PID)
	for waited := 0; !lock.Acquire(ld, owner); waited++ {
		// A skipped --discard would read as done, its state neither saved nor reclaimed.
		if r.nowait {
			if r.discard != "" {
				return r.refuse("another reap is running"), true
			}
			r.note("another reap is running — skipped")
			return 0, true
		}
		if waited >= 120 {
			if r.discard != "" {
				return r.refuse("another reap is still running after 120s"), true
			}
			r.note("another reap is still running after 120s — skipped")
			return 0, true
		}
		r.p.Sleep(time.Second)
	}
	r.clean.hold(ld)
	return 0, false
}

// idleRelease kills the WINDOW of a session that reached a terminal state more
// than --idle seconds ago and still sits there; the worktree stays, because a
// worker legitimately sits in `done` for as long as its PR takes to merge
// (#17). A release row that cannot be written aborts the reap, as the arm's
// `set -e` did.
func (r *run) idleRelease(ctx context.Context) int {
	grace := r.grace()
	d := Deps{Paths: r.paths, Say: r.say, Note: r.note, P: r.p, Check: func(b, wt string, ws []string) (string, bool) {
		return r.l2Check(ctx, b, wt, ws)
	}}
	for _, row := range r.idleRows() {
		if row[0] == "" {
			continue
		}
		crew := row[4]
		d.Keep = func(branch, why string) { r.record(crew, branch, why) }
		ts, _ := strconv.ParseFloat(row[3], 64)
		if _, err := ReleaseWindows(ctx, d, row[0], row[1], row[2], int64(ts), grace, r.dry); err != nil {
			_, _ = fmt.Fprintf(r.stderr, "crew: reap: %v\n", err)
			return 1
		}
	}
	return 0
}

// orphans reports windows stamped for this bus whose worktree is gone. Once the
// branch's PR has landed the window is closed too: `gh pr merge --delete-branch`
// removes the worktree itself, and both of reap's kill paths key on the
// worktree, so nothing else would ever reach such a window.
func (r *run) orphans(ctx context.Context) int {
	self := r.selfWindow(ctx)
	rows := r.p.tmuxOut(ctx, "list-windows", "-a", "-F", "#{window_id}\t#{@crew_branch}\t#{@crew_dir}")
	for line := range strings.SplitSeq(rows, "\n") {
		f := fields(line, 3)
		wid, branch, dir := f[0], f[1], f[2]
		if wid == "" || branch == "" || dir != r.paths.Dir {
			continue
		}
		wt, code := r.worktreePath(ctx, branch)
		if code != 0 {
			return code
		}
		if wt != "" && filekind.IsDir(wt) {
			continue
		}
		url, state, why := r.landedPRWhy(ctx, branch)
		num := url[strings.LastIndex(url, "/")+1:]
		// orphanInUse sleeps a release gap per window, so it runs only once the
		// cheap checks say the window is a candidate.
		if state == "" {
			r.keepOrphan(wid, branch, why)
			continue
		}
		if wid == self {
			r.keepOrphan(wid, branch, "this is reap's own window")
			continue
		}
		if why, used := r.orphanInUse(ctx, wid); used {
			r.keepOrphan(wid, branch, why)
			continue
		}
		if why, ok := r.l2Windows(ctx, branch, []string{wid}); !ok {
			r.note("window " + wid + " is stamped " + branch + " but layout-2 window not validated: " + why + " — not killed")
			continue
		}
		what := branch + ", PR #" + num + " " + state + ", worktree already gone"
		if r.dry {
			r.note("would close window " + wid + " (" + what + ")")
			continue
		}
		_, _ = r.p.Tmux.Run(ctx, "kill-window", "-t", wid)
		r.note("closed window " + wid + " (" + what + ")")
	}
	return 0
}

// keepOrphan notes an orphan window reap leaves open, and the guard that fired.
func (r *run) keepOrphan(wid, branch, why string) {
	r.note("window " + wid + " is stamped " + branch + " but its worktree is gone — not killed (" + why + ")")
}

// selfWindow is the window this reap is running in, or "" outside tmux. Killing
// it would take the fold down with it, so it is never a target.
func (r *run) selfWindow(ctx context.Context) string {
	pane := os.Getenv("TMUX_PANE")
	if pane == "" {
		return ""
	}
	return r.p.tmuxOut(ctx, "display-message", "-p", "-t", pane, "#{window_id}")
}

// orphanPR is the orphan pass's PR check: the branch's own PR, found the way
// reclaim finds it (`findPR`, gh's `pr list --head`) and read the way `prGate`
// reads it. Anything but MERGED or CLOSED comes back stateless, so the caller
// keeps the window. Unlike `prGate` it checks no head oid: that one guards a
// worktree, and here only a window is destroyed. `findPR` takes gh's first
// non-fork row, so a branch name reused for new work whose only PR is an old
// merged one reads as landed.
func (r *run) orphanPR(ctx context.Context, branch string) (num, state string) {
	url, state := r.landedPR(ctx, branch)
	if state == "" {
		return "", ""
	}
	return url[strings.LastIndex(url, "/")+1:], state
}

// landedPR is orphanPR's check, returning the PR's url rather than its number.
func (r *run) landedPR(ctx context.Context, branch string) (url, state string) {
	url, state, _ = r.landedPRWhy(ctx, branch)
	return url, state
}

// landedPRWhy is landedPR with the reason a stateless answer is stateless.
func (r *run) landedPRWhy(ctx context.Context, branch string) (url, state, why string) {
	c := &candidate{latestRow: latestRow{branch: branch}, pr: "-"}
	if !r.findPR(ctx, c) {
		return "", "", c.why
	}
	if c.pr == "-" {
		return "", "", "no PR found"
	}
	if !prURLInRepo(c.pr, r.repo) {
		home := r.repo
		if home == "" {
			home = "no home repo"
		}
		return "", "", "PR " + c.pr + " is not in this repo (" + home + ")"
	}
	state, _ = r.p.Gh.Run(ctx, "pr", "view", c.pr, "--json", "state", "--jq", ".state")
	switch state {
	case "MERGED", "CLOSED":
	case "":
		return "", "", "could not read the PR state"
	default:
		return "", "", "PR is " + state + ", not MERGED or CLOSED"
	}
	return c.pr, state, ""
}

// markerBuried reports a window whose panes are all claude frames that fail the
// ordinary idle check only for want of a visible finished-turn marker: idle
// compaction buried it, so recent output there is no sign of a person. Any other
// pane (another engine, a shell split, a marker still showing, or any other
// reason the frame is not idle) leaves the grace in force.
func (r *run) markerBuried(ctx context.Context, occ Occupant, panes string) bool {
	total := 0
	for row := range strings.SplitSeq(panes, "\n") {
		if fields(row, 5)[0] == occ.Window {
			total++
		}
	}
	if len(occ.Panes) == 0 || total != len(occ.Panes) {
		return false
	}
	for _, pc := range occ.Panes {
		if pc.Stamp != "" || strings.TrimSuffix(strings.TrimPrefix(pc.Command, "."), "-wrapped") != "claude" {
			return false
		}
		plain, colored := capture(ctx, r.p, pc.Pane, false), capture(ctx, r.p, pc.Pane, true)
		if why, idle := frame.PaneIdleReason(plain, colored, false); idle || why != frame.NoMarkerReason {
			return false
		}
	}
	return true
}

// orphanInUse reports, with the guard that fired, whether a person is evidently
// using a window that has no worktree: the active window of an attached client,
// an engine pane that is not provably idle, or output within the grace. Callers
// have a MERGED or CLOSED PR, which stands in for the finished-turn marker idle
// compaction buries (`markerBuried`): compaction output alone refreshes the
// window's activity, so only there is the grace waived. `humanPresent`'s
// transcript check is the one release guard missing: it is keyed on the worktree
// path, which is gone here.
func (r *run) orphanInUse(ctx context.Context, wid string) (string, bool) {
	// A zero grace leaves only the attached-client check.
	if why, ok := windowsInUse(ctx, r.p, []string{wid}, 0); ok {
		return why, true
	}
	panes := r.p.tmuxOut(ctx, "list-panes", "-a", "-F", occupantPanesFormat)
	occ := windowOccupant(panes, wid, "")
	if why, busy := framesBusy(ctx, r.p, []Occupant{occ}, true); busy {
		return "pane busy: " + why, true
	}
	if r.markerBuried(ctx, occ, panes) {
		return "", false
	}
	if why, ok := windowsInUse(ctx, r.p, []string{wid}, r.grace()); ok {
		return "output within the grace: " + why, true
	}
	return "", false
}
