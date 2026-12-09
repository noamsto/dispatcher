package rosterrender

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/clock"
	"github.com/noamsto/dispatcher/crew/internal/git"
	"github.com/noamsto/dispatcher/crew/internal/git/gittest"
	"github.com/noamsto/dispatcher/crew/internal/proc/proctest"
	"github.com/noamsto/dispatcher/crew/internal/tmux/tmuxtest"
	"github.com/noamsto/dispatcher/crew/internal/wake"
)

// loop is a daemon run driven by fakes: the clock is a file the fake sleep
// advances (so the quiet window and the rebuild backstop are the suite's, while
// the poll stays instant), and every side effect is a recorded call.
type loop struct {
	t     *testing.T
	paths bus.Paths
	opts  Options

	// crew is which crew this renderer draws; every fixture speaks of c1.
	crew string

	mu       sync.Mutex
	hops     []hop
	slept    int
	panes    string
	clockNow int64
	exited   chan int

	// The --once reads the bats fixtures drove through stub_bin: the branches
	// stamped on a tmux window, the pane pid the ancestry check walks from, what
	// `aeye --help` prints, and the aeye and spawn calls the run left behind.
	windows    string
	panePID    string
	aeyeHelp   string
	publishErr error
	publishes  []string
	spawns     [][]string
	spawnEnv   []string
	spawnLog   string
	spawnErr   error
}

type hop struct {
	path      string
	argv, env []string
}

func newLoop(t *testing.T) *loop {
	t.Helper()
	dir := t.TempDir()
	p := bus.Paths{Common: dir, Dir: dir + "/crew", Log: dir + "/crew/events.jsonl"}
	if err := os.MkdirAll(p.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	l := &loop{t: t, paths: p, crew: "c1", clockNow: 1_791_360_000, exited: make(chan int, 1), windows: "feat/1-a"}
	clockFile := filepath.Join(dir, "clock")
	if err := os.WriteFile(clockFile, []byte("1791360000\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	l.opts = Options{
		Clock:  clock.Clock{Now: func() time.Time { return time.Unix(l.wallNow(), 0) }, CrewClock: clockFile},
		Stderr: &bytes.Buffer{},
		Probes: Probes{
			Tmux: &tmuxtest.Fake{Func: func(args []string) (string, error) {
				// The fixtures' one branch is on a window, keeping its row live.
				if args[0] == "list-windows" {
					return l.windowBranches(), nil
				}
				if args[0] == "list-panes" && args[3] == rolePaneFormat {
					return l.rolePanes(), nil
				}
				if args[0] == "display-message" {
					return l.panePIDRead(), nil
				}
				return "", tmuxtest.ErrNoServer
			}},
			AeyeHelp: func(context.Context) (string, error) {
				return l.aeyeHelpRead(), nil
			},
			AeyePublish: func(_ context.Context, file, pane string, open bool) error {
				return l.recordPublish(file, pane, open)
			},
			InstalledCrew: func(string) string { return "" },
			SpawnDetached: func(argv, env []string, logPath string) error {
				l.recordSpawn(argv, env, logPath)
				return l.spawnErr
			},
			Exec: func(path string, argv, env []string) error {
				l.mu.Lock()
				l.hops = append(l.hops, hop{path: path, argv: argv, env: env})
				l.mu.Unlock()
				return nil
			},
			Sleep: l.sleep,
		},
		Proc: &proctest.Table{},
		// `crew roster`'s own read: no worktrees.
		Git:       &gittest.Fake{Func: func(string, []string) (string, error) { return "", nil }},
		RosterDir: filepath.Join(dir, "d2"),
		PID:       os.Getpid(),
	}
	return l
}

func (l *loop) wallNow() int64 { return 1_791_360_000 }
func (l *loop) rolePanes() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.panes
}

func (l *loop) windowBranches() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.windows
}

// panePIDRead is `tmux display-message -p -t <pane> '#{pane_pid}'`. An unset
// panePID is a tmux with no such pane, which is how the arm reads a target it
// cannot place.
func (l *loop) panePIDRead() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.panePID
}

func (l *loop) aeyeHelpRead() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.aeyeHelp
}

// recordPublish logs the call the way the bats stub logged argv, so a test
// compares the same line the fixture compared, and returns the publish's status.
func (l *loop) recordPublish(file, pane string, open bool) error {
	line := "aeye publish-diagram " + file + " --pane " + pane
	if open {
		line += " --open"
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.publishes = append(l.publishes, line)
	return l.publishErr
}

func (l *loop) recordSpawn(argv, env []string, logPath string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.spawns = append(l.spawns, argv)
	l.spawnEnv = env
	l.spawnLog = logPath
}

// publishLog is the stub log the fixtures asserted against: one aeye call per line.
func (l *loop) publishLog() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.publishes) == 0 {
		return ""
	}
	return strings.Join(l.publishes, "\n") + "\n"
}

// diagramPath is the file this crew's renderer owns, whether or not it exists yet.
func (l *loop) diagramPath() string {
	return target(l.paths.Common, l.crew, l.opts.RosterDir, l.opts.Clock.Now)
}

// published is $CREW_ROSTER_DIR's file for this crew, read back as written.
func (l *loop) published() string {
	l.t.Helper()
	got, err := os.ReadFile(l.diagramPath())
	if err != nil {
		l.t.Fatal(err)
	}
	return string(got)
}

// drawn is the change record: the svg text last drawn.
func (l *loop) drawn() string {
	l.t.Helper()
	got, err := os.ReadFile(filepath.Join(l.cdir(), fileDrawn))
	if err != nil {
		l.t.Fatal(err)
	}
	return string(got)
}

// start is `crew roster-render --crew c1 …`: the whole run, flag check to diagram
// on disk, with the caller's flags. Run moves the process to the bus's repo dir,
// so the test's own cwd comes back when it is done.
func (l *loop) start(req Request) (int, string) {
	l.t.Helper()
	// Best effort: the test that reaps the worktree it was launched from leaves this
	// chdir with nothing to go back to, and restores the cwd itself.
	if wd, err := os.Getwd(); err == nil {
		l.t.Cleanup(func() { _ = os.Chdir(wd) })
	}
	req.Crew = l.crew
	code := Run(context.Background(), req, l.paths, l.opts)
	return code, l.opts.Stderr.(*bytes.Buffer).String()
}

// once is start with --once: one render, then the process is done.
func (l *loop) once(req Request) (int, string) {
	l.t.Helper()
	req.Once = true
	return l.start(req)
}

func (l *loop) tick(seconds int64) {
	l.mu.Lock()
	l.clockNow += seconds
	n := l.clockNow
	l.mu.Unlock()
	_ = os.WriteFile(l.opts.Clock.CrewClock, []byte(strconv.FormatInt(n, 10)+"\n"), 0o644)
}

// seed writes one dispatched worker, optionally with a status, so the model has a
// row without a real bus reader.
func (l *loop) seed(t *testing.T, events ...string) {
	t.Helper()
	if len(events) == 0 {
		events = []string{`{"ts":1791360000000,"crew_id":"c1","kind":"dispatch","branch":"feat/1-a","session":"s1","worker_id":"worker:feat/1-a#s1","engine":"claude","model":"sonnet","tier":"standard","title":"Alpha","name":"sage","color":"green","tmux":"colour28"}`}
	}
	events = l.crewed(events)
	f, err := os.Create(l.paths.Log)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		if _, err := f.WriteString(e + "\n"); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// ceiling is how many ticks a loop may take before the test calls it a hang.
const ceiling = 60

// sleep stands in for the wall-clock poll: it advances the virtual clock so the
// quiet window and the rebuild backstop move, and cancels at the ceiling rather
// than hanging the test if the loop never ends on its own.
func (l *loop) sleep(ctx context.Context, _ time.Duration) error {
	l.mu.Lock()
	l.slept++
	n := l.slept
	l.mu.Unlock()
	l.tick(1)
	if n >= ceiling {
		return context.Canceled
	}
	return ctx.Err()
}

// run drives the loop to its own exit, or to the ceiling. A code of exitOK means
// the daemon decided to stop; the tick count says whether that was the decision
// under test or the ceiling.
func (l *loop) run(quiet string) int {
	l.t.Helper()
	return l.runCtx(context.Background(), quiet)
}

// runCtx is run with the caller's context, for the tests that drive a signal.
func (l *loop) runCtx(ctx context.Context, quiet string) int {
	l.t.Helper()
	c, msg, code := check(Request{Crew: "c1", Quiet: quiet})
	if msg != "" {
		l.t.Fatalf("parse: %s (%d)", msg, code)
	}
	cdir := l.paths.CrewDir("c1")
	if err := os.MkdirAll(cdir, 0o755); err != nil {
		l.t.Fatal(err)
	}
	daemon := []string{"--crew", "c1", "--interval", c.intervalText, "--quiet", c.quietText}
	return l.opts.daemon(ctx, l.paths, cdir, c, daemon)
}

func (l *loop) hitCeiling() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.slept >= ceiling
}

func (l *loop) cdir() string { return l.paths.CrewDir(l.crew) }

// moveToRepo points the loop at another bus — the two clones that share a
// directory name, which is the one thing their renderers cannot tell apart.
func (l *loop) moveToRepo(t *testing.T, common string) {
	t.Helper()
	l.paths = bus.Paths{Common: common, Dir: common + "/crew", Log: common + "/crew/events.jsonl"}
	if err := os.MkdirAll(l.paths.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
}

func (l *loop) lockOwner() string { return record(l.cdir(), "roster-render.lock.d/pid") }

// TestDaemonFollowsTheInstalledEntryNotItsOwnStart is the floating-identity bug:
// CREW_SELF names the entry, and the entry is the symlink a switch repoints, so
// the running build is resolved once. A daemon that re-resolved it would follow
// the entry with its eyes shut and never hop.
func TestDaemonFollowsTheInstalledEntryNotItsOwnStart(t *testing.T) {
	l := newLoop(t)
	l.seed(t)
	self := filepath.Join(t.TempDir(), "crew")
	if err := os.WriteFile(self, []byte("#!/usr/bin/env bash\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	entry := filepath.Join(t.TempDir(), "entry")
	if err := os.MkdirAll(entry, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(entry, "crew")
	// The entry points at the running build, then a switch repoints it.
	if err := os.Symlink(self, link); err != nil {
		t.Fatal(err)
	}
	l.opts.Self = self
	l.opts.Path = entry
	l.opts.Probes.InstalledCrew = func(string) string { return InstalledCrew(entry) }

	// Unchanged: no hop, however many passes.
	if err := l.opts.hop(realPath(self), false, nil); err != nil {
		t.Fatalf("an unchanged installed entry made the daemon re-exec: %v", err)
	}
	newer := self + ".newer"
	if err := os.WriteFile(newer, []byte("#!/usr/bin/env bash\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(newer, link); err != nil {
		t.Fatal(err)
	}
	if err := l.opts.hop(realPath(self), false, nil); err != nil {
		t.Fatalf("a repointed entry did not make the daemon re-exec: %v", err)
	}
	if err := l.opts.hop(realPath(self), true, nil); err != nil {
		t.Errorf("a draining crew was upgraded: %v", err)
	}
	// And the hop hands the new build the daemon's own argv, --no-open included.
	if err := l.opts.hop(realPath(self), false, []string{"--crew", "c1", "--interval", "1", "--quiet", "30", "--no-open"}); err != nil {
		t.Fatalf("the entry moving again did not make the daemon re-exec: %v", err)
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.hops) != 2 {
		t.Fatalf("hops = %d, want the two", len(l.hops))
	}
	got := l.hops[0]
	if got.path != mustReal(t, newer) {
		t.Errorf("exec'd %q, want %q", got.path, newer)
	}
	if strings.Join(got.argv, " ") != mustReal(t, newer)+" roster-render" {
		t.Errorf("argv = %v", got.argv)
	}
	// The build hop replaces the process rather than starting another one, which is
	// how the daemon keeps the pid that owns the crew's lock.
	if len(l.spawns) != 0 {
		t.Errorf("the daemon started a child instead of exec'ing: %v", l.spawns)
	}
	want := mustReal(t, newer) + " roster-render --crew c1 --interval 1 --quiet 30 --no-open"
	if argv := strings.Join(l.hops[1].argv, " "); argv != want {
		t.Errorf("argv = %q, want %q", argv, want)
	}
}

// TestTheBuildHopCarriesTheFlagsTheCrewWasGiven is the arm's `exec "$_rr_self"
// roster-render "${rr_daemon_args[@]}": the new build is handed the argv the
// running daemon was started with, --no-open included, so the renderer that comes
// back after a deploy still leaves the operator's carousel alone. It drives Run
// rather than calling hop directly, which is where those args are built.
func TestTheBuildHopCarriesTheFlagsTheCrewWasGiven(t *testing.T) {
	l := newLoop(t)
	l.seed(t)
	self := t.TempDir() + "/crew"
	newer := t.TempDir() + "/crew-newer"
	for _, p := range []string{self, newer} {
		if err := os.WriteFile(p, []byte("#!/usr/bin/env bash\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	l.opts.Self = self
	l.opts.Probes.InstalledCrew = func(string) string { return mustReal(t, newer) }

	// A live crew, so the loop is in no hurry to leave and hops on every pass.
	// --legend is still accepted but has no effect, so the hop drops it.
	if code, stderr := l.start(Request{Quiet: "5", NoOpen: true, Legend: "full"}); code != exitOK || !l.hitCeiling() {
		t.Fatalf("exit=%d live=%v stderr=%s", code, l.hitCeiling(), stderr)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.hops) == 0 {
		t.Fatal("a newer installed entry never made the daemon re-exec")
	}
	want := mustReal(t, newer) + " roster-render --crew c1 --interval 2 --quiet 5 --no-open"
	if got := strings.Join(l.hops[0].argv, " "); got != want {
		t.Errorf("the build it exec'd ran %q, want %q", got, want)
	}
}

// TestDaemonHopNamesTheEntryItNowRuns is the convergence the bash arm got from
// `CREW_SELF="$0" exec` (#821). Entered as a store path — what `dispatch`'s PATH
// prefix resolves `crew` to, and the one case InstalledCrew deliberately skips —
// the daemon hops to the installed entry, and the process it exec'd must name
// that entry as its own: inherit the store path instead and every pass reads the
// old build, so the hop repeats forever.
func TestDaemonHopNamesTheEntryItNowRuns(t *testing.T) {
	l := newLoop(t)
	l.seed(t)
	entered := filepath.Join(t.TempDir(), "crew")
	if err := os.WriteFile(entered, []byte("#!/usr/bin/env bash\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	installed := filepath.Join(t.TempDir(), "crew")
	if err := os.WriteFile(installed, []byte("#!/usr/bin/env bash\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	want := mustReal(t, installed)
	l.opts.Probes.InstalledCrew = func(string) string { return want }

	if err := l.opts.hop(realPath(entered), false, nil); err != nil {
		t.Fatalf("an installed entry other than the running build did not hop: %v", err)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.hops) != 1 {
		t.Fatalf("hops = %d, want 1", len(l.hops))
	}
	n := 0
	for _, kv := range l.hops[0].env {
		if strings.HasPrefix(kv, "CREW_SELF=") {
			n++
			if got := strings.TrimPrefix(kv, "CREW_SELF="); got != want {
				t.Errorf("CREW_SELF = %q, want the entry it now runs (%q)", got, want)
			}
		}
	}
	if n != 1 {
		t.Errorf("%d CREW_SELF entries in the hopped env, want exactly 1", n)
	}

	// The hopped process reads its own build off that value, so the next pass
	// agrees with the installed entry and stays put.
	if err := l.opts.hop(realPath(want), false, nil); err != nil {
		t.Fatalf("the hopped build re-exec'd again: %v", err)
	}
	if len(l.hops) != 1 {
		t.Fatalf("hops = %d, want the one hop", len(l.hops))
	}
}

func mustReal(t *testing.T, p string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// TestDaemonRestoresItsStartPathOnEveryHop is the arm's `PATH=… exec`: a hop
// carries one wrapper prefix, never N.
func TestDaemonRestoresItsStartPathOnEveryHop(t *testing.T) {
	env := envFor("/start/path", "")
	var path, start string
	for _, kv := range env {
		switch {
		case strings.HasPrefix(kv, "PATH="):
			path = strings.TrimPrefix(kv, "PATH=")
		case strings.HasPrefix(kv, "CREW_RR_START_PATH="):
			start = strings.TrimPrefix(kv, "CREW_RR_START_PATH=")
		}
	}
	if path != "/start/path" || start != "/start/path" {
		t.Errorf("PATH=%q CREW_RR_START_PATH=%q", path, start)
	}
	n := 0
	for _, kv := range env {
		if strings.HasPrefix(kv, "PATH=") || strings.HasPrefix(kv, "CREW_RR_START_PATH=") {
			n++
		}
	}
	if n != 2 {
		t.Errorf("the inherited copies survived: %d entries", n)
	}
}

// TestDaemonExitsAfterTheQuietWindow is the drained crew's retirement, and that a
// crew with something live never reaches it.
func TestDaemonExitsAfterTheQuietWindow(t *testing.T) {
	t.Run("drained", func(t *testing.T) {
		l := newLoop(t)
		// An empty bus has no row to be live: this is the drained crew.
		if err := os.WriteFile(l.paths.Log, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		code := l.run("5")
		if code != exitOK {
			t.Errorf("code = %d", code)
		}
		if l.slept < 5 || l.slept > 8 {
			t.Errorf("exited after %d ticks, want the 5s window and no more", l.slept)
		}
		if _, err := os.Stat(l.diagramPath()); !os.IsNotExist(err) {
			t.Errorf("the drained crew's diagram outlived its renderer (%v)", err)
		}
	})
	t.Run("live crew outlasts it", func(t *testing.T) {
		l := newLoop(t)
		l.seed(t)
		l.panes = l.cdir() + "\tc1\tfeat/1-a\tspec-critic\tidle\t\n"
		// The only way out of this loop is the ceiling: a live crew never
		// reaches the quiet window.
		l.run("5")
		if !l.hitCeiling() {
			t.Errorf("a live crew retired itself after %d ticks", l.slept)
		}
	})
	t.Run("a crew waiting on a hold outlasts it", func(t *testing.T) {
		l := newLoop(t)
		// Nothing is working, but someone is waiting: the holds count towards the
		// live number, so the renderer that draws the wait stays up.
		l.seed(t, holdEvent("h-1", 1791374400, "feat/5-e", "r-5", "claude", "codex", "Echo task"))
		l.run("5")
		if !l.hitCeiling() {
			t.Errorf("a crew with an outstanding hold retired itself after %d ticks", l.slept)
		}
	})
	t.Run("a draining crew is left to exit, not upgraded", func(t *testing.T) {
		// The arm's `[[ -n $rr_idle_since ]] || _rr_swap_build`: a crew already
		// draining into its window is on its way out, so the entry moving under it
		// starts no new build — it exits on the window instead.
		l := newLoop(t)
		self := t.TempDir() + "/crew"
		newer := t.TempDir() + "/crew-newer"
		for _, p := range []string{self, newer} {
			if err := os.WriteFile(p, []byte("#!/usr/bin/env bash\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		l.opts.Self = self
		l.opts.Probes.InstalledCrew = func(string) string { return mustReal(t, newer) }

		if code := l.run("5"); code != exitOK {
			t.Errorf("code = %d", code)
		}
		if l.slept < 5 || l.slept > 8 {
			t.Errorf("exited after %d ticks, want the 5s window and no more", l.slept)
		}
		l.mu.Lock()
		defer l.mu.Unlock()
		if len(l.hops) != 0 {
			t.Errorf("a draining crew started a new build: %d hops", len(l.hops))
		}
	})
}

// TestOnceRenderKeepsItsDiagram: a --once render has no renderer to retire, so the
// diagram it drew stays in the carousel.
func TestOnceRenderKeepsItsDiagram(t *testing.T) {
	l := newLoop(t)
	l.seed(t)
	if code, stderr := l.once(Request{}); code != exitOK {
		t.Fatalf("code = %d, stderr %q", code, stderr)
	}
	if _, err := os.Stat(l.diagramPath()); err != nil {
		t.Errorf("a --once render removed its diagram: %v", err)
	}
}

// TestDaemonKeepsTheLastLiveCountWhenAPassFails: one malformed line must not read
// as a drained crew and retire the renderer. The bus turns unparseable after the
// first pass, and the daemon stays up through the whole quiet window.
func TestDaemonKeepsTheLastLiveCountWhenAPassFails(t *testing.T) {
	l := newLoop(t)
	l.seed(t)
	first := l.sleep
	l.opts.Probes.Sleep = func(ctx context.Context, d time.Duration) error {
		if l.slept == 1 {
			// The bus turns unparseable after the first pass.
			if err := os.WriteFile(l.paths.Log, []byte("{not json\n"), 0o644); err != nil {
				t.Error(err)
			}
		}
		return first(ctx, d)
	}
	l.run("5")
	if !l.hitCeiling() {
		t.Errorf("a malformed bus retired the renderer after %d ticks", l.slept)
	}
	// The arm let jq's read error reach the terminal; a renderer that redraws
	// nothing in silence is indistinguishable from a healthy one drawing a stale
	// diagram.
	if errOut := l.opts.Stderr.(*bytes.Buffer).String(); !strings.Contains(errOut, "events.jsonl") {
		t.Errorf("a failed pass was swallowed; stderr was %q", errOut)
	}
}

// TestASignalAtTheHopBoundaryExits: the arm's `trap 'exit 0' INT TERM` fired
// between commands, so a renderer killed during a pass never reached its exec. A
// Go daemon must not exec the newly installed build back to life either.
func TestASignalAtTheHopBoundaryExits(t *testing.T) {
	l := newLoop(t)
	l.seed(t)
	l.panes = "|role:br:reviewer|idle"
	l.opts.Probes.InstalledCrew = func(string) string { return "/nix/store/zzzznew-crew/bin/crew" }

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// The lock is taken before the signal handler is armed, so a cancelled context
	// still runs its first pass and then stops at the hop rather than execing past it.
	if code := l.runCtx(ctx, "5"); code != exitOK {
		t.Errorf("exit code = %d, want %d", code, exitOK)
	}
	if got := l.hops; len(got) != 0 {
		t.Errorf("a cancelled daemon re-execed anyway: %+v", got)
	}
}

// TestDaemonRefusesASecondCopySilently: the incumbent keeps the lock, and the
// newcomer's pane record above it already retargeted the running renderer.
func TestDaemonRefusesASecondCopySilently(t *testing.T) {
	l := newLoop(t)
	l.seed(t)
	cdir := l.cdir()
	if err := os.MkdirAll(filepath.Join(cdir, "roster-render.lock.d"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A live pid: a dead one is a stale lock, which the helper reclaims.
	incumbent := strconv.Itoa(os.Getppid())
	if err := os.WriteFile(filepath.Join(cdir, "roster-render.lock.d/pid"), []byte(incumbent+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	l.opts.Stderr = &stderr
	if code := l.run(""); code != exitOK {
		t.Errorf("code = %d", code)
	}
	if stderr.Len() != 0 {
		t.Errorf("a refused start was noisy: %q", stderr.String())
	}
	if l.lockOwner() != incumbent {
		t.Errorf("the newcomer took the incumbent's lock: %q", l.lockOwner())
	}
}

// TestDaemonExitsWhenItLosesTheLock: `crew deregister` removes the crew dir under
// a running renderer, and the loop notices at the top of its next pass.
func TestDaemonExitsWhenItLosesTheLock(t *testing.T) {
	l := newLoop(t)
	l.seed(t)
	first := l.sleep
	l.opts.Probes.Sleep = func(ctx context.Context, d time.Duration) error {
		if l.slept == 2 {
			if err := os.RemoveAll(filepath.Join(l.cdir(), "roster-render.lock.d")); err != nil {
				t.Error(err)
			}
		}
		return first(ctx, d)
	}
	if code := l.run("600"); code != exitOK {
		t.Errorf("code = %d", code)
	}
	if l.slept > 3 {
		t.Errorf("kept running after losing the lock: %d ticks", l.slept)
	}
	if _, err := os.Stat(l.diagramPath()); !os.IsNotExist(err) {
		t.Errorf("a deregistered crew's diagram outlived its renderer (%v)", err)
	}
}

// TestDaemonReleasesOnlyItsOwnLock: the old bash `_lock_release` was an
// unconditional rm -rf, so a renderer whose lock was reclaimed must not delete
// the new owner's.
func TestDaemonReleasesOnlyItsOwnLock(t *testing.T) {
	l := newLoop(t)
	l.seed(t)
	first := l.sleep
	l.opts.Probes.Sleep = func(ctx context.Context, d time.Duration) error {
		if l.slept == 1 {
			if err := os.WriteFile(filepath.Join(l.cdir(), "roster-render.lock.d/pid"), []byte("4242\n"), 0o644); err != nil {
				t.Error(err)
			}
		}
		return first(ctx, d)
	}
	if code := l.run("600"); code != exitOK {
		t.Errorf("code = %d", code)
	}
	if got := l.lockOwner(); got != "4242" {
		t.Errorf("the new owner's lock was removed: %q", got)
	}
	if _, err := os.Stat(l.diagramPath()); err != nil {
		t.Errorf("the renderer that lost its lock removed the new owner's diagram: %v", err)
	}
}

// TestPassWritesOnlyWhenTheDiagramChanges is the arm's `cmp -s` gate, which is what
// keeps the aeye carousel from re-rendering an identical frame every interval.
// crewFiles is every file the pass writes, each with its stat.
func (l *loop) crewFiles(t *testing.T) map[string]os.FileInfo {
	t.Helper()
	out := map[string]os.FileInfo{}
	for _, path := range []string{l.diagramPath(), filepath.Join(l.cdir(), fileDrawn), filepath.Join(l.cdir(), fileSlots)} {
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		out[path] = st
	}
	return out
}

func TestPassWritesOnlyWhenTheDiagramChanges(t *testing.T) {
	l := newLoop(t)
	l.seed(t)
	cdir := l.cdir()
	if err := os.MkdirAll(cdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := pass(context.Background(), l.opts, l.paths, cdir, "c1", true, nil); err != nil {
		t.Fatal(err)
	}
	first, before := l.published(), l.crewFiles(t)
	if l.drawn() != first {
		t.Errorf("the change record is not the drawn svg")
	}
	if _, err := pass(context.Background(), l.opts, l.paths, cdir, "c1", true, nil); err != nil {
		t.Fatal(err)
	}
	// put replaces a file by rename, so a rewrite of the same bytes is a new file.
	for path, st := range l.crewFiles(t) {
		if !os.SameFile(st, before[path]) {
			t.Errorf("an unchanged bus rewrote %s", path)
		}
	}
}

// A bus append ends the poll wait and the daemon keeps running: it does a second
// pass instead of reading the shortened wait as its exit.
func TestAppendWakesTheDaemonWithoutEndingIt(t *testing.T) {
	l := newLoop(t)
	if !wake.Available(l.paths.Log) {
		t.Skip("fsnotify watch refused")
	}
	l.seed(t)
	l.panes = l.cdir() + "\tc1\tfeat/1-a\tspec-critic\tidle\t\n"
	var calls int
	l.opts.Probes.Sleep = func(ctx context.Context, _ time.Duration) error {
		calls++
		if calls > 1 {
			return context.Canceled
		}
		go func() {
			time.Sleep(100 * time.Millisecond)
			f, err := os.OpenFile(l.paths.Log, os.O_APPEND|os.O_WRONLY, 0o644)
			if err != nil {
				t.Error(err)
				return
			}
			defer func() { _ = f.Close() }()
			if _, err := f.WriteString(strings.Join(l.crewed([]string{`{"ts":1791360001000,"kind":"msg"}`}), "\n") + "\n"); err != nil {
				t.Error(err)
			}
		}()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
			return nil
		}
	}
	start := time.Now()
	l.run("5")
	if calls != 2 {
		t.Errorf("sleep calls = %d, want a second pass after the wake", calls)
	}
	if time.Since(start) > 4*time.Second {
		t.Errorf("the wait ran its full bound: %v", time.Since(start))
	}
}

// TestDaemonOutsideARepoLivesAcrossBusChanges is the layout-2 crew registered
// outside any repo: its worktree read refuses with `not a git repository`, and
// the daemon must still live across a bus change and keep drawing.
func TestDaemonOutsideARepoLivesAcrossBusChanges(t *testing.T) {
	l := newLoop(t)
	state := t.TempDir()
	if err := bus.CreateMeta(state, bus.Meta{ID: "c1", Created: 1, HomeHost: "h", CreatedBy: "register"}); err != nil {
		t.Fatal(err)
	}
	l.paths = bus.StatePaths(state)
	cdir := bus.StoreDir(state, "c1")
	log := filepath.Join(cdir, "events.jsonl")
	if !wake.Available(log) {
		t.Skip("fsnotify watch refused")
	}

	l.opts.Git = &gittest.Fake{Func: func(string, []string) (string, error) {
		return "", &git.ExitError{Code: 128, Stderr: "fatal: not a git repository\n"}
	}}

	// A dispatched worker and the exited row whose fold walks the worktrees.
	rows := []string{
		dispatchEvent("feat/1-a", 1791360000000, "sage", "green", "colour28", "Alpha task", "standard", "claude", "sonnet"),
		statusEvent("worker:feat/1-a#s1", 1791360060000, "exited", "", "", ""),
	}
	if err := os.WriteFile(log, []byte(strings.Join(rows, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// The first poll appends one more bus row and waits for the wake; the second
	// ends the run, so a renderer that lives past the change finishes its start.
	var calls int
	l.opts.Probes.Sleep = func(ctx context.Context, _ time.Duration) error {
		calls++
		if calls > 1 {
			return context.Canceled
		}
		f, err := os.OpenFile(log, os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			t.Error(err)
			return context.Canceled
		}
		if _, err := f.WriteString(statusEvent("role:feat/1-a:reviewer", 1791360120000, "working", "", "", "") + "\n"); err != nil {
			t.Error(err)
		}
		_ = f.Close()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
			return nil
		}
	}

	_, stderr := l.start(Request{Quiet: "5", NoOpen: true})

	if got := record(cdir, fileDrawn); got == "" {
		t.Errorf("an unanchored crew drew no diagram: %s", strings.TrimSpace(stderr))
	}
	if strings.Contains(stderr, "roster-render:") {
		t.Errorf("the daemon reported an error outside a repo: %s", strings.TrimSpace(stderr))
	}
}

func TestDetachPreservesOrientationFlag(t *testing.T) {
	l := newLoop(t)
	l.seed(t)
	self := filepath.Join(t.TempDir(), "crew")
	if err := os.WriteFile(self, []byte("#!/usr/bin/env bash\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	l.opts.Self = self

	code, stderr := l.start(Request{Detach: true, Orientation: "landscape"})
	if code != exitOK {
		t.Fatalf("code = %d, stderr %q", code, stderr)
	}
	if len(l.spawns) != 1 {
		t.Fatalf("%d children, want 1", len(l.spawns))
	}
	want := strings.Join([]string{self, "roster-render", "--crew", "c1", "--interval", "2", "--quiet", "1800", "--orientation", "landscape"}, " ")
	if got := strings.Join(l.spawns[0], " "); got != want {
		t.Errorf("spawned %q, want %q", got, want)
	}
}

func TestDaemonRedrawsWhenAeyePaneOrientationChanges(t *testing.T) {
	l := newLoop(t)
	l.seed(t)
	l.ownPane(400)
	var (
		mu       sync.Mutex
		paneRows = "aeye|52|62|16|32\n"
		draws    []string
	)
	baseTmux := l.opts.Probes.Tmux
	l.opts.Probes.Tmux = &tmuxtest.Fake{Func: func(args []string) (string, error) {
		if len(args) >= 4 && args[0] == "list-panes" && args[1] == "-t" && args[2] == "%7" {
			mu.Lock()
			defer mu.Unlock()
			return paneRows, nil
		}
		return baseTmux.Run(context.Background(), args...)
	}}
	firstSleep := l.sleep
	l.opts.Probes.Sleep = func(ctx context.Context, d time.Duration) error {
		draws = append(draws, l.drawn())
		if len(draws) == 1 {
			mu.Lock()
			paneRows = "aeye|160|30|16|32\n"
			mu.Unlock()
			return firstSleep(ctx, d)
		}
		return context.Canceled
	}
	if code, stderr := l.start(Request{Pane: "%7", Quiet: "600", NoOpen: true}); code != exitOK {
		t.Fatalf("code = %d, stderr %q", code, stderr)
	}
	if len(draws) != 2 {
		t.Fatalf("passes = %d, want 2", len(draws))
	}
	if !strings.Contains(draws[0], `viewBox="0 0 760 `) {
		t.Errorf("first tick was not portrait 760px canvas:\n%s", draws[0][:min(len(draws[0]), 200)])
	}
	if !strings.Contains(draws[1], `viewBox="0 0 1120 `) {
		t.Errorf("second tick did not redraw as landscape 1120px canvas:\n%s", draws[1][:min(len(draws[1]), 200)])
	}
}

// TestCardsOnlyDaemonStampsTheCardAndDrawsNothing is the card writer a visiting
// crew's host runs: the window card of a worker whose window is stamped for the
// crew is set from the bus, while no diagram is drawn, recorded, published or
// retired.
func TestCardsOnlyDaemonStampsTheCardAndDrawsNothing(t *testing.T) {
	l := newLoop(t)
	state := t.TempDir()
	if err := bus.CreateMeta(state, bus.Meta{ID: "c1", Created: 1, HomeHost: "h", CreatedBy: "register"}); err != nil {
		t.Fatal(err)
	}
	l.paths = bus.StatePaths(state)
	cdir := bus.StoreDir(state, "c1")
	rows := []string{
		dispatchEvent("feat/a", 1791360000000, "sage", "green", "colour28", "Alpha task", "standard", "claude", "sonnet"),
		statusEvent("worker:feat/a#s1", 1791360060000, "working", "execute", "", ""),
	}
	if err := os.WriteFile(filepath.Join(cdir, "events.jsonl"), []byte(strings.Join(rows, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A recorded pane, so a full renderer would publish beside it.
	if err := os.WriteFile(filepath.Join(cdir, "pane"), []byte("%7\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A diagram already on the carousel: a cards-only exit must leave it alone.
	diagram := l.diagramPath()
	if err := os.MkdirAll(filepath.Dir(diagram), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(diagram, []byte("kept"), 0o644); err != nil {
		t.Fatal(err)
	}

	tm := &tmuxtest.Fake{Func: cardTmux}
	l.opts.Probes.Tmux = tm
	l.opts.Probes.Sleep = func(context.Context, time.Duration) error { return context.Canceled }

	if code, stderr := l.start(Request{Quiet: "5", CardsOnly: true}); code != exitOK {
		t.Fatalf("exit=%d stderr=%s", code, stderr)
	}

	got := strings.Join(setOptionCalls(tm.Calls()), "\n")
	for _, want := range []string{
		"set-option -w -t @5 @crew_model_short sonnet",
		"set-option -w -t @5 @crew_tier std",
		"set-option -w -t @5 @crew_phase execute",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if raw, err := os.ReadFile(diagram); err != nil || string(raw) != "kept" {
		t.Errorf("the carousel's diagram = %q, %v; a cards-only daemon drew or retired it", raw, err)
	}
	for _, f := range []string{fileDrawn, fileSlots, filePublished, fileOpened} {
		if _, err := os.Stat(filepath.Join(cdir, f)); err == nil {
			t.Errorf("a cards-only daemon recorded %s", f)
		}
	}
	if log := l.publishLog(); log != "" {
		t.Errorf("a cards-only daemon published: %s", log)
	}
}

// TestCardsOnlyArgvSurvivesTheDetachAndTheHop pins that every restart of the
// daemon keeps it cards-only.
func TestCardsOnlyArgvSurvivesTheDetachAndTheHop(t *testing.T) {
	l := newLoop(t)
	l.seed(t)
	self := filepath.Join(t.TempDir(), "crew")
	if err := os.WriteFile(self, []byte("#!/usr/bin/env bash\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	l.opts.Self = self
	if code, stderr := l.start(Request{Detach: true, CardsOnly: true}); code != exitOK {
		t.Fatalf("code = %d, stderr %q", code, stderr)
	}
	if len(l.spawns) != 1 || !strings.HasSuffix(strings.Join(l.spawns[0], " "), "roster-render --crew c1 --interval 2 --quiet 1800 --cards-only") {
		t.Fatalf("spawns = %v", l.spawns)
	}

	newer := filepath.Join(t.TempDir(), "crew-newer")
	if err := os.WriteFile(newer, []byte("#!/usr/bin/env bash\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	l.opts.Probes.InstalledCrew = func(string) string { return mustReal(t, newer) }
	if code, stderr := l.start(Request{Quiet: "5", CardsOnly: true}); code != exitOK {
		t.Fatalf("code = %d, stderr %q", code, stderr)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.hops) == 0 {
		t.Fatal("no hop")
	}
	want := mustReal(t, newer) + " roster-render --crew c1 --interval 2 --quiet 5 --cards-only"
	if got := strings.Join(l.hops[0].argv, " "); got != want {
		t.Errorf("hop argv = %q, want %q", got, want)
	}
}

// seedReply is a bus whose launch is long over and whose worker replied
// agoMS before atMS: the reply is the only live one-shot.
func (l *loop) seedReply(t *testing.T, atMS, agoMS int64) {
	t.Helper()
	l.seed(t,
		dispatchEvent("feat/1-a", atMS-10_000, "sage", "green", "colour28", "Alpha", "standard", "claude", "sonnet"),
		msgRow(atMS-agoMS, "c1", "worker:feat/1-a#s1", "dispatcher:c1"))
}

func TestPassReturnsWhenTheLastOneShotEnds(t *testing.T) {
	l := newLoop(t)
	atMS := l.wallNow() * 1000
	l.seedReply(t, atMS, 300)
	cdir := l.cdir()
	if err := os.MkdirAll(cdir, 0o755); err != nil {
		t.Fatal(err)
	}
	_, redrawAt, _, err := passOrient(context.Background(), l.opts, l.paths, cdir, "c1", true, nil, orientAuto, true)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(l.published(), `begin="-0.3s"`) {
		t.Errorf("the reply is not animating in %s", l.published())
	}
	if want := atMS - 300 + 1800; redrawAt != want {
		t.Errorf("redrawAt = %d, want %d", redrawAt, want)
	}

	if err := os.RemoveAll(cdir); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cdir, 0o755); err != nil {
		t.Fatal(err)
	}
	_, redrawAt, _, err = passOrient(context.Background(), l.opts, l.paths, cdir, "c1", true, nil, orientAuto, false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(l.published(), "begin=") || redrawAt != 0 {
		t.Errorf("shots=false animated or asked for a redraw at %d", redrawAt)
	}
}

func ptr[T any](v T) *T { return &v }

func TestPassRetriesAFailedExpiryWrite(t *testing.T) {
	blocks := []struct {
		name  string
		block func(t *testing.T, target string)
	}{
		{"target is a directory", func(t *testing.T, target string) {
			if err := os.MkdirAll(target, 0o755); err != nil {
				t.Fatal(err)
			}
		}},
		{"parent is a file", func(t *testing.T, target string) {
			if err := os.WriteFile(filepath.Dir(target), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}},
	}
	drawns := []struct {
		name  string
		drawn *string
		retry bool
	}{
		{"drawn holds a one-shot", ptr(`<svg><animate begin="-0.4s"/></svg>`), true},
		{"drawn holds no one-shot", ptr(`<svg><animate begin="0s"/></svg>`), false},
		{"nothing drawn", nil, false},
	}
	for _, b := range blocks {
		for _, d := range drawns {
			t.Run(b.name+"/"+d.name, func(t *testing.T) {
				l := newLoop(t)
				atMS := l.wallNow() * 1000
				l.seedReply(t, atMS, 60_000)
				if err := os.MkdirAll(l.cdir(), 0o755); err != nil {
					t.Fatal(err)
				}
				if d.drawn != nil {
					if err := os.WriteFile(filepath.Join(l.cdir(), fileDrawn), []byte(*d.drawn), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				b.block(t, l.diagramPath())
				_, redrawAt, _, err := passOrient(context.Background(), l.opts, l.paths, l.cdir(), "c1", true, nil, orientAuto, true)
				if err != nil {
					t.Fatal(err)
				}
				if d.retry && redrawAt <= atMS {
					t.Errorf("redrawAt = %d, want a retry after %d", redrawAt, atMS)
				}
				if !d.retry && redrawAt != 0 {
					t.Errorf("redrawAt = %d, want no retry", redrawAt)
				}
			})
		}
	}
}

func TestOnceEmitsNoOneShot(t *testing.T) {
	l := newLoop(t)
	l.seedReply(t, l.wallNow()*1000, 300)
	if code, errOut := l.once(Request{}); code != exitOK {
		t.Fatalf("code %d: %s", code, errOut)
	}
	if strings.Contains(l.published(), "begin=") {
		t.Errorf("--once drew a one-shot: %s", l.published())
	}
}

// msLoop runs the loop on one millisecond clock that the sleep probe advances by
// the duration it is given. Without a CREW_CLOCK file the virtual and the real
// reads are the same clock, so the bus rows and the daemon's timers agree. The
// shared harness cannot do this: its seed dispatch is stamped at its fixed clock
// and would expire at once on an advancing one.
type msLoop struct {
	*loop
	ms     atomic.Int64
	sleeps []time.Duration
	// seen is the diagram as drawn at each sleep, with the clock then.
	seen []msSeen
}

type msSeen struct {
	at  int64
	svg string
}

// msLoopFor stops the run 59 s in, inside the 60 s backstop; onSleep sees the
// number of sleeps so far, this one included.
func msLoopFor(t *testing.T, onSleep func(m *msLoop, n int)) *msLoop {
	t.Helper()
	m := &msLoop{loop: newLoop(t)}
	m.ms.Store(m.wallNow() * 1000)
	m.opts.Clock = clock.Clock{Now: func() time.Time { return time.UnixMilli(m.ms.Load()) }}
	m.opts.Probes.Sleep = func(ctx context.Context, d time.Duration) error {
		m.sleeps = append(m.sleeps, d)
		if svg, err := os.ReadFile(m.diagramPath()); err == nil {
			m.seen = append(m.seen, msSeen{m.ms.Load(), string(svg)})
		}
		if onSleep != nil {
			onSleep(m, len(m.sleeps))
		}
		m.ms.Add(d.Milliseconds())
		if m.ms.Load() >= m.wallNow()*1000+59_000 || len(m.sleeps) > 200 {
			return context.Canceled
		}
		return ctx.Err()
	}
	return m
}

func TestDaemonRedrawsWhenTheOneShotEnds(t *testing.T) {
	m := msLoopFor(t, nil)
	start := m.ms.Load()
	m.seedReply(t, start, 0)
	m.run("1800")

	if len(m.sleeps) == 0 || m.sleeps[0] > 1800*time.Millisecond {
		t.Fatalf("sleeps %v, want the first at most 1.8 s", m.sleeps)
	}
	var writes []msSeen
	for _, s := range m.seen {
		if len(writes) == 0 || writes[len(writes)-1].svg != s.svg {
			writes = append(writes, s)
		}
	}
	if len(writes) != 2 {
		t.Fatalf("%d distinct diagrams over the quiet bus, want the effect and its end", len(writes))
	}
	if !strings.Contains(writes[0].svg, "begin=") {
		t.Errorf("the first diagram has no one-shot: %s", writes[0].svg)
	}
	if strings.Contains(writes[1].svg, "begin=") {
		t.Errorf("the second diagram still has a one-shot")
	}
	if writes[1].at < start+1800 {
		t.Errorf("the second diagram was seen at +%d ms, before the effect ends", writes[1].at-start)
	}
}

func TestDaemonRetriesAFailedExpiryRedraw(t *testing.T) {
	m := msLoopFor(t, func(m *msLoop, n int) {
		if n != 1 {
			return
		}
		// The bus turns unparseable before the expiry pass.
		if err := os.WriteFile(m.paths.Log, []byte("{not json\n"), 0o644); err != nil {
			t.Error(err)
		}
	})
	m.seedReply(t, m.ms.Load(), 0)
	m.run("1800")

	if len(m.sleeps) < 3 {
		t.Fatalf("sleeps %v, want the loop to keep retrying", m.sleeps)
	}
	for _, d := range m.sleeps[1:] {
		if d != 2*time.Second {
			t.Errorf("sleeps %v, want one interval after the first", m.sleeps)
			break
		}
	}
	if len(m.sleeps) > 40 {
		t.Errorf("%d sleeps in 59 s: the loop spins", len(m.sleeps))
	}
}
