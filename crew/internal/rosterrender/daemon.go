package rosterrender

import (
	"context"
	"math"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/noamsto/dispatcher/buswatch"
	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/lock"
	"github.com/noamsto/dispatcher/crew/internal/tmuxcards"
	"github.com/noamsto/dispatcher/crew/internal/wake"
)

// rebuildBackstop is the arm's `-ge 60`: even a bus that never changes, and a crew
// whose every part is idle, gets one redraw a minute, so a diagram cannot sit
// stale on a quiet host.
const rebuildBackstop = 60

// minRedrawSleep floors the sleep to an expiry redraw that is nearly due.
const minRedrawSleep = 50 * time.Millisecond

// maxSleepInterval is the longest --interval, in seconds, that survives the trip
// to a time.Duration: past it, seconds times a billion wraps past MaxInt64.
const maxSleepInterval = int64(math.MaxInt64 / int64(time.Second))

// daemon is the arm's loop: one renderer per crew by lock, one redraw per change
// of a signature the bus cannot hide, a crew with nothing live retired after its
// quiet window, and the whole process replaced in place when a newer `crew` is
// installed.
func (o Options) daemon(ctx context.Context, paths bus.Paths, cdir string, c call, daemonArgs []string) int {
	ld := filepath.Join(cdir, "roster-render.lock.d")
	owner := strconv.Itoa(o.PID)

	// Acquired before the signal handler is armed, like the arm's `trap` after
	// the lock acquire: a start refused because another renderer holds the lock
	// has nothing to clean up.
	if !lock.Acquire(ld, owner) {
		return exitOK
	}
	// The owner check is the lock package's: a renderer whose crew dir was
	// deleted and re-created does not remove the new owner's record.
	defer lock.Release(ld)
	// Deferred after the lock release, so it runs first: the diagram leaves the
	// carousel with the crew it showed. A deregistered crew has no lock left at all,
	// and only a different renderer's pid means the diagram is someone else's now.
	// A cards-only daemon drew nothing, so it has nothing to retire.
	if !c.cardsOnly {
		diagram := target(paths.Common, c.crew, o.RosterDir, o.Clock.Now)
		defer func() {
			if h := lock.Holder(ld); h == owner || h == "" {
				retire(diagram)
			}
		}()
	}

	// The arm's `trap 'exit 0' INT TERM`, armed only now so a refused start stays a
	// silent no-op rather than a signal-driven exit.
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// The build this process is running, resolved once — the arm's
	// `_rr_self=$(readlink -f "$0")` before the loop. It must not be re-resolved per
	// tick: CREW_SELF names the entry, and the entry is the very symlink a switch
	// repoints, so resolving it again would follow the new build and read as "no hop
	// needed" forever.
	running := selfBuild(o.Self)

	// rr_live starts at 1, not 0: a renderer must not read its own crew as drained
	// before its first pass has said anything about it.
	var (
		live      int64 = 1
		sig             = ""
		lastBuild int64 = 0
		idleSince int64
		idleSet   = false
		// redrawAt is the real-clock ms at which the last one-shot drawn ends: one
		// more pass then, so the effect leaves the diagram on a silent bus.
		redrawAt int64
	)

	cards := tmuxcards.NewWriter()

	// A bus append ends the poll sleep early; a crew the bus cannot resolve
	// keeps the plain interval.
	var w *buswatch.Waker
	if bc, err := paths.Crew(c.crew); err == nil {
		w = wake.NewWaker(bc.Log)
		defer func() { _ = w.Close() }()
	}

	for {
		// Losing the lock — `crew deregister` removed the crew dir — ends the loop.
		if lock.Holder(ld) != owner {
			return exitOK
		}
		now := o.clockSec()
		panes := o.rolePanes(ctx)
		roles := roleRows(panes, paths.Dir, c.crew)
		orient := resolveOrientation(ctx, o, cdir, c.orient)
		newSig := loopSig(busSize(paths, c.crew), cdir, roles) +
			joinedSig(o.sources(ctx, paths, c.crew)[1:], panes, c.crew) +
			"|" + orient.String()
		due := redrawAt > 0 && o.Clock.RealMS() >= redrawAt
		if newSig != sig || now-lastBuild >= rebuildBackstop || due {
			// A failed pass keeps the last live count rather than reading as
			// drained: one malformed line must not retire the renderer.
			var (
				got, at int64
				fold    *busFold
				err     error
			)
			if c.cardsOnly {
				got, fold, err = o.cardsPass(ctx, paths, c.crew, roles)
			} else {
				got, at, fold, err = passOrient(ctx, o, paths, cdir, c.crew, c.noOpen, roles, orient, true)
			}
			if err == nil {
				live, redrawAt = got, at
				if err := o.stampCards(ctx, cdir, c.crew, fold, float64(o.wallSec()), cards); err != nil {
					say(o.Stderr, "crew: roster-render: window cards: %v\n", err)
				}
			} else {
				say(o.Stderr, "crew: roster-render: %v\n", err)
				if due {
					// Due again at once would spin on a bus that stays unreadable.
					redrawAt = o.Clock.RealMS() + c.interval*1000
				}
			}
			sig = newSig
			lastBuild = now
		}

		if live == 0 {
			if !idleSet {
				idleSince, idleSet = now, true
			}
			if now-idleSince >= c.quiet {
				return exitOK
			}
		} else {
			idleSet = false
		}

		// The arm's `trap 'exit 0' INT TERM` fired between commands, so a renderer
		// signalled during a pass never reached its exec; checking here rather than
		// waiting for the sleep keeps that.
		if ctx.Err() != nil {
			return exitOK
		}
		if err := o.hop(running, idleSet, daemonArgs); err != nil {
			// The arm's `exec` under `set -e`: a build that cannot be started takes
			// the daemon down rather than spinning on it.
			say(o.Stderr, "crew: roster-render: %v\n", err)
			return exitFailure
		}

		d := time.Duration(c.interval) * time.Second
		if redrawAt > 0 {
			d = min(d, max(time.Duration(redrawAt-o.Clock.RealMS())*time.Millisecond, minRedrawSleep))
		}
		if w == nil {
			if o.Probes.Sleep(ctx, d) != nil {
				return exitOK
			}
			continue
		}
		// A wake is not an exit: the loop runs its next pass.
		if _, err := wake.Wait(ctx, w, func(ctx context.Context) error { return o.Probes.Sleep(ctx, d) }); err != nil {
			return exitOK
		}
	}
}

// hop is the build hop: when the installed `crew` is a different build than this
// process, replace this one with it, PATH restored to the value this daemon
// started with so a hop carries one wrapper prefix rather than growing it. Both
// directions count — the entry is what is followed, so a rollback is taken as
// readily as an upgrade — and a crew already draining is left to exit on its quiet
// window, since the hop would restart that window in the new build.
//
// A successful call never returns, so any error is the failure to start the other
// build. `idleSince` is whether the crew is already draining, which is the arm's
// one reason to stay on the running build.
func (o Options) hop(running string, idleSince bool, daemonArgs []string) error {
	if idleSince {
		return nil
	}
	want := o.Probes.InstalledCrew(o.Path)
	if want == "" || want == running {
		return nil
	}
	return o.Probes.Exec(want, append([]string{want, "roster-render"}, daemonArgs...),
		envFor(o.StartPath, want))
}

// retire removes the diagram a renderer drew once it exits, so the carousel does not
// keep a roster for a crew nothing renders any more. Only a regular file goes: a
// symlink planted at the name is not this renderer's to delete.
func retire(diagram string) {
	if st, err := os.Lstat(diagram); err == nil && st.Mode().IsRegular() {
		_ = os.Remove(diagram)
	}
}

// selfBuild is the build this process was started as: the script path the
// delegation exported as CREW_SELF, resolved the way the arm resolved
// `readlink -f "$0"`. A worker entered directly, with no script in front of it,
// is its own binary.
func selfBuild(self string) string {
	if self != "" {
		return realPath(self)
	}
	if exe, err := os.Executable(); err == nil {
		return realPath(exe)
	}
	return ""
}

// envFor is the inherited environment with PATH restored, CREW_RR_START_PATH
// pinned, so a hop never inherits the wrapper prefix it just skipped, and
// CREW_SELF naming the entry the new process runs.
//
// `selfBuild` reads CREW_SELF to say which build it is running, so a hop that
// inherited the previous entry would still read as the old build, hop again on
// the next pass, and never converge. An empty self leaves the inherited value
// alone, which is what a child of the same build needs.
func envFor(startPath, self string) []string {
	env := os.Environ()
	out := make([]string, 0, len(env)+2)
	for _, kv := range env {
		if strings.HasPrefix(kv, "CREW_RR_START_PATH=") || strings.HasPrefix(kv, "PATH=") ||
			(self != "" && strings.HasPrefix(kv, "CREW_SELF=")) {
			continue
		}
		out = append(out, kv)
	}
	out = append(out, "PATH="+startPath, "CREW_RR_START_PATH="+startPath)
	if self != "" {
		out = append(out, "CREW_SELF="+self)
	}
	return out
}

// realPath is `readlink -f`, and "" for anything that does not resolve — the empty
// path first of all.
func realPath(path string) string {
	if path == "" {
		return ""
	}
	r, err := filepath.EvalSymlinks(path)
	if err != nil {
		return ""
	}
	return r
}
