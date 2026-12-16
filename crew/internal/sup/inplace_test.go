package sup

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeTUI exits when Stop ends it, or at once with autoExit.
type fakeTUI struct {
	exit     chan int
	rc       int
	autoExit bool
	stopped  bool // what Stop reports

	mu     sync.Mutex
	exited bool
	killed bool // Stop called while the TUI still ran
}

func (f *fakeTUI) Wait() int {
	rc := f.rc
	if !f.autoExit {
		rc = <-f.exit
	}
	f.mu.Lock()
	f.exited = true
	f.mu.Unlock()
	return rc
}

func (f *fakeTUI) Stop() bool {
	f.mu.Lock()
	if !f.exited {
		f.killed = true
	}
	f.mu.Unlock()
	if !f.autoExit && f.stopped {
		select {
		case f.exit <- f.rc:
		default:
		}
	}
	return f.stopped
}

func (f *fakeTUI) wasKilled() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.killed
}

// ctlFx drives an inPlace with a fake supervisor, tmux and clock.
type ctlFx struct {
	t    *testing.T
	c    *inPlace
	view *e2eBuf
	tick chan time.Time

	mu       sync.Mutex
	reqs     []Request
	status   Reply
	pauseErr string // refuses the next take-over pause with this error
	pauseSID string
	viewers  int
	watchErr error
	activity time.Time
	idle     bool
	now      time.Time
	lineErr  error
	pending  []func(*ctlFx) // applied at the next watch, the first read of a tick
	watches  int
	tui      *fakeTUI
	startErr error
	started  chan string
}

func newCtlFx(t *testing.T) *ctlFx {
	t.Helper()
	fx := &ctlFx{
		t: t, view: &e2eBuf{}, tick: make(chan time.Time),
		status:  Reply{OK: true, State: stateRunning, Turn: "idle"},
		viewers: 1, idle: true, now: time.Unix(1_000_000, 0),
		tui:     &fakeTUI{exit: make(chan int, 1), stopped: true},
		started: make(chan string, 4),
	}
	fx.activity = fx.now
	fx.c = &inPlace{
		worker: "worker:b",
		call:   fx.call,
		sid:    func() (string, error) { return takeoverSID, nil },
		line: func(sid string) (string, error) {
			fx.mu.Lock()
			defer fx.mu.Unlock()
			return "/launch/" + sid, fx.lineErr
		},
		window: func() string { return "s:w" },
		watch: func() (int, time.Time, error) {
			fx.mu.Lock()
			defer fx.mu.Unlock()
			for _, f := range fx.pending {
				f(fx)
			}
			fx.pending = nil
			fx.watches++
			return fx.viewers, fx.activity, fx.watchErr
		},
		idleFrame: func() bool {
			fx.mu.Lock()
			defer fx.mu.Unlock()
			return fx.idle
		},
		start: func(script string) (tuiProc, error) {
			fx.mu.Lock()
			err := fx.startErr
			fx.mu.Unlock()
			fx.started <- script
			if err != nil {
				return nil, err
			}
			return fx.tui, nil
		},
		term:   nopTerm{},
		view:   &peekView{w: fx.view},
		ticker: func(time.Duration) (<-chan time.Time, func()) { return fx.tick, func() {} },
		grace:  inPlaceGrace, quiet: inPlaceQuiet, tick: inPlaceTick,
	}
	return fx
}

func (fx *ctlFx) call(r Request) (Reply, error) {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	fx.reqs = append(fx.reqs, r)
	switch r.Verb {
	case "status":
		return fx.status, nil
	case "pause":
		if r.AfterTakeover != "" {
			return Reply{OK: true, State: statePaused}, nil
		}
		if e := fx.pauseErr; e != "" {
			fx.pauseErr = ""
			return Reply{Error: e}, nil
		}
		sid := fx.pauseSID
		if sid == "" {
			sid = takeoverSID
		}
		return Reply{OK: true, State: stateTakeover, Token: "0123456789abcdef", SessionID: sid}, nil
	case "resume":
		return Reply{OK: true, State: stateRunning}, nil
	}
	return Reply{Error: "unknown"}, nil
}

// set queues f for the next watch call. A loop reads watch first on every
// tick, so a tick still being handled never sees half of a change.
func (fx *ctlFx) set(f func(fx *ctlFx)) {
	fx.mu.Lock()
	fx.pending = append(fx.pending, f)
	fx.mu.Unlock()
}

// verbs lists the requests sent so far other than status.
func (fx *ctlFx) verbs() []Request {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	var out []Request
	for _, r := range fx.reqs {
		if r.Verb != "status" {
			out = append(out, r)
		}
	}
	return out
}

func (fx *ctlFx) pauses() []Request {
	var out []Request
	for _, r := range fx.verbs() {
		if r.Verb == "pause" && r.AfterTakeover == "" {
			out = append(out, r)
		}
	}
	return out
}

func (fx *ctlFx) resumes() []Request {
	var out []Request
	for _, r := range fx.verbs() {
		if r.Verb == "resume" {
			out = append(out, r)
		}
	}
	return out
}

// step advances the clock by d and hands one tick to the running loop. The
// tick channel is unbuffered, so the next step also waits for this tick's
// handling to finish.
func (fx *ctlFx) step(d time.Duration) {
	fx.t.Helper()
	fx.mu.Lock()
	fx.now = fx.now.Add(d)
	now, watched := fx.now, fx.watches
	fx.mu.Unlock()
	select {
	case fx.tick <- now:
	case <-time.After(2 * time.Second):
		fx.t.Fatalf("no loop took the tick; view:\n%s", fx.view.String())
	}
	// Changes queued after this land on the next tick, not this one.
	eventually(fx.t, "the tick's watch", func() bool {
		fx.mu.Lock()
		defer fx.mu.Unlock()
		return fx.watches > watched
	})
}

func (fx *ctlFx) waitStarted() string {
	fx.t.Helper()
	select {
	case s := <-fx.started:
		return s
	case <-time.After(2 * time.Second):
		fx.t.Fatalf("TUI not started; view:\n%s", fx.view.String())
	}
	return ""
}

func (fx *ctlFx) mode() paneMode {
	fx.c.mu.Lock()
	defer fx.c.mu.Unlock()
	return fx.c.mode
}

func (fx *ctlFx) waitMode(m paneMode) {
	fx.t.Helper()
	eventually(fx.t, "pane mode", func() bool { return fx.mode() == m })
}

// startTUI takes over on an idle turn and waits for the TUI to own the pane.
func (fx *ctlFx) startTUI() {
	fx.t.Helper()
	fx.c.key([]byte("x"))
	fx.waitStarted()
	fx.waitMode(modeTUI)
}

func TestInPlaceKeyOnIdleTurnTakesOverAtOnce(t *testing.T) {
	fx := newCtlFx(t)
	fx.c.key([]byte("x"))
	if s := fx.waitStarted(); s != "/launch/"+takeoverSID {
		t.Fatalf("script = %q", s)
	}
	p := fx.pauses()
	if len(p) != 1 || !p[0].Takeover || !p[0].InPlace || !p[0].Idle || p[0].Window != "s:w" {
		t.Fatalf("pauses = %+v", p)
	}
	fx.waitMode(modeTUI)
	fx.c.key([]byte("y"))
	if n := len(fx.pauses()); n != 1 {
		t.Fatalf("a key while the TUI runs paused again: %d", n)
	}
}

func TestInPlaceKeyInUnwatchedPaneIgnored(t *testing.T) {
	fx := newCtlFx(t)
	fx.set(func(fx *ctlFx) { fx.viewers = 0 })
	fx.c.key([]byte("x"))
	time.Sleep(20 * time.Millisecond)
	if v := fx.verbs(); len(v) != 0 || fx.mode() != modePeek {
		t.Fatalf("requests %+v, mode %d", v, fx.mode())
	}
	if !strings.Contains(fx.view.String(), "key ignored") {
		t.Fatalf("view:\n%s", fx.view.String())
	}
}

func TestInPlaceKeyIgnoredWhenWatchFails(t *testing.T) {
	fx := newCtlFx(t)
	fx.set(func(fx *ctlFx) { fx.watchErr = errors.New("tmux timed out") })
	fx.c.key([]byte("x"))
	time.Sleep(20 * time.Millisecond)
	if v := fx.verbs(); len(v) != 0 || fx.mode() != modePeek {
		t.Fatalf("requests %+v, mode %d", v, fx.mode())
	}
}

func TestInPlaceKeyOutsideTmuxTakesOver(t *testing.T) {
	fx := newCtlFx(t)
	fx.set(func(fx *ctlFx) { fx.watchErr = errNoPane })
	fx.c.key([]byte("x"))
	fx.waitStarted()
}

func TestInPlaceArmedKeysInUnwatchedPaneIgnored(t *testing.T) {
	fx := newCtlFx(t)
	fx.set(func(fx *ctlFx) { fx.status.Turn = "active" })
	fx.c.key([]byte("x"))
	fx.waitMode(modeArmed)
	fx.set(func(fx *ctlFx) { fx.viewers = 0 })
	fx.c.key([]byte{paneCtrlT})
	fx.c.key([]byte("q"))
	time.Sleep(20 * time.Millisecond)
	if p := fx.pauses(); len(p) != 0 || fx.mode() != modeArmed {
		t.Fatalf("pauses %+v, mode %d", p, fx.mode())
	}
}

func TestInPlacePausedWorkerRefused(t *testing.T) {
	fx := newCtlFx(t)
	fx.set(func(fx *ctlFx) { fx.status.State = statePaused })
	fx.c.key([]byte("x"))
	eventually(t, "refusal", func() bool {
		return strings.Contains(fx.view.String(), "the worker is paused; crew sup resume worker:b first")
	})
	fx.waitMode(modePeek)
	if v := fx.verbs(); len(v) != 0 {
		t.Fatalf("requests %+v, want none", v)
	}
}

func TestInPlaceWaitsForTheTurnToEnd(t *testing.T) {
	fx := newCtlFx(t)
	fx.set(func(fx *ctlFx) { fx.status.Turn = "active" })
	fx.c.key([]byte("x"))
	fx.waitMode(modeArmed)
	if !strings.Contains(fx.view.String(), "taking over after this turn") {
		t.Fatalf("view:\n%s", fx.view.String())
	}
	for range 5 {
		fx.step(time.Second)
	}
	if p := fx.pauses(); len(p) != 0 {
		t.Fatalf("paused mid-turn: %+v", p)
	}
	fx.set(func(fx *ctlFx) { fx.status.Turn = "idle" })
	fx.step(time.Second)
	fx.waitStarted()
	if p := fx.pauses(); len(p) != 1 || !p[0].Idle {
		t.Fatalf("pauses = %+v, want one Idle pause", p)
	}
}

func TestInPlaceForceKeyInterrupts(t *testing.T) {
	fx := newCtlFx(t)
	fx.set(func(fx *ctlFx) { fx.status.Turn = "active" })
	fx.c.key([]byte("x"))
	fx.waitMode(modeArmed)
	fx.c.key([]byte{paneCtrlT})
	fx.waitStarted()
	if p := fx.pauses(); len(p) != 1 || p[0].Idle {
		t.Fatalf("pauses = %+v, want one forced pause", p)
	}
}

func TestInPlaceCancelKey(t *testing.T) {
	fx := newCtlFx(t)
	fx.set(func(fx *ctlFx) { fx.status.Turn = "active" })
	fx.c.key([]byte("x"))
	fx.waitMode(modeArmed)
	fx.c.key([]byte("q"))
	fx.waitMode(modePeek)
	fx.set(func(fx *ctlFx) { fx.status.Turn = "idle" })
	// The armed loop may take one last tick and see itself cancelled.
	select {
	case fx.tick <- time.Unix(2_000_000, 0):
	case <-time.After(50 * time.Millisecond):
	}
	time.Sleep(20 * time.Millisecond)
	if p := fx.pauses(); len(p) != 0 {
		t.Fatalf("pauses = %+v", p)
	}
}

func TestInPlaceArmedCancelledWhenNobodyWatches(t *testing.T) {
	fx := newCtlFx(t)
	fx.set(func(fx *ctlFx) { fx.status.Turn = "active" })
	fx.c.key([]byte("x"))
	fx.waitMode(modeArmed)
	fx.set(func(fx *ctlFx) { fx.viewers = 0 })
	fx.step(time.Second)
	fx.step(inPlaceGrace)
	eventually(t, "cancel line", func() bool {
		return strings.Contains(fx.view.String(), "nobody showed this window before the turn ended")
	})
	fx.waitMode(modePeek)
}

func TestInPlaceTurnRestartedRearms(t *testing.T) {
	fx := newCtlFx(t)
	fx.set(func(fx *ctlFx) { fx.pauseErr = refusedTurnOpen })
	fx.c.key([]byte("x"))
	fx.waitMode(modeArmed)
	fx.step(time.Second)
	fx.waitStarted()
	if p := fx.pauses(); len(p) != 2 || !p[1].Idle {
		t.Fatalf("pauses = %+v, want the refused one then an Idle one", p)
	}
}

func TestInPlaceLineFailureNeverPauses(t *testing.T) {
	fx := newCtlFx(t)
	fx.set(func(fx *ctlFx) { fx.lineErr = errors.New("no stock pi") })
	fx.c.key([]byte("x"))
	eventually(t, "refusal", func() bool { return strings.Contains(fx.view.String(), "take-over refused: no stock pi") })
	if v := fx.verbs(); len(v) != 0 {
		t.Fatalf("requests %+v, want none", v)
	}
	fx.waitMode(modePeek)
}

func TestInPlaceSessionChangeRebuildsLine(t *testing.T) {
	fx := newCtlFx(t)
	fx.set(func(fx *ctlFx) { fx.pauseSID = "99999999-2222-3333-4444-555555555555" })
	fx.c.key([]byte("x"))
	if s := fx.waitStarted(); s != "/launch/99999999-2222-3333-4444-555555555555" {
		t.Fatalf("script = %q", s)
	}
}

func TestInPlaceHandsBackWhenUnwatchedAndIdle(t *testing.T) {
	fx := newCtlFx(t)
	fx.startTUI()
	fx.set(func(fx *ctlFx) { fx.viewers = 0 })
	fx.step(time.Second) // the away clock starts here
	fx.step(inPlaceGrace - 2*time.Second)
	if fx.tui.wasKilled() {
		t.Fatal("handed back before the grace period ended")
	}
	fx.step(2 * time.Second)
	fx.waitMode(modePeek)
	if !fx.tui.wasKilled() {
		t.Fatal("TUI not stopped")
	}
	if r := fx.resumes(); len(r) != 1 || r[0].AfterTakeover != "0123456789abcdef" {
		t.Fatalf("resumes = %+v", r)
	}
	if !strings.Contains(fx.view.String(), "nobody showed this window for 30s and the TUI was idle") {
		t.Fatalf("view:\n%s", fx.view.String())
	}
}

func TestInPlaceNoHandBackMidTurn(t *testing.T) {
	fx := newCtlFx(t)
	fx.startTUI()
	fx.set(func(fx *ctlFx) { fx.viewers = 0 })
	for range 20 {
		// The TUI's spinner keeps printing while its turn runs.
		fx.set(func(fx *ctlFx) { fx.activity = fx.now })
		fx.step(10 * time.Second)
	}
	if fx.tui.wasKilled() || len(fx.resumes()) != 0 {
		t.Fatal("handed back while the TUI printed")
	}
	// Quiet, but a permission dialog waits on screen: still mid-turn.
	fx.set(func(fx *ctlFx) { fx.idle = false })
	for range 10 {
		fx.step(10 * time.Second)
	}
	if fx.tui.wasKilled() || len(fx.resumes()) != 0 {
		t.Fatal("handed back with a dialog on screen")
	}
	fx.set(func(fx *ctlFx) { fx.idle = true })
	fx.step(time.Second)
	fx.waitMode(modePeek)
	if len(fx.resumes()) != 1 {
		t.Fatalf("resumes = %+v", fx.resumes())
	}
}

func TestInPlaceReturnDuringGraceResetsIt(t *testing.T) {
	fx := newCtlFx(t)
	fx.startTUI()
	fx.set(func(fx *ctlFx) { fx.viewers = 0 })
	fx.step(time.Second)
	fx.step(20 * time.Second)
	fx.set(func(fx *ctlFx) { fx.viewers = 1 })
	fx.step(time.Second)
	fx.set(func(fx *ctlFx) { fx.viewers = 0 })
	fx.step(time.Second)
	fx.step(20 * time.Second)
	if fx.tui.wasKilled() {
		t.Fatal("the away clock survived the owner's return")
	}
	fx.step(10 * time.Second)
	fx.waitMode(modePeek)
	if !fx.tui.wasKilled() {
		t.Fatal("not handed back after a full grace away")
	}
}

func TestInPlaceTUIExitResumes(t *testing.T) {
	for _, c := range []struct {
		rc   int
		want string
	}{
		{0, "the TUI exited; the worker is headless again"},
		{127, "the TUI exited with status 127"},
	} {
		fx := newCtlFx(t)
		fx.tui.autoExit, fx.tui.rc = true, c.rc
		fx.c.key([]byte("x"))
		fx.waitStarted()
		eventually(t, "resume", func() bool { return len(fx.resumes()) == 1 })
		fx.waitMode(modePeek)
		if !strings.Contains(fx.view.String(), c.want) {
			t.Fatalf("rc %d: view:\n%s", c.rc, fx.view.String())
		}
	}
}

func TestInPlaceLockHeldStaysPaused(t *testing.T) {
	fx := newCtlFx(t)
	fx.tui.autoExit, fx.tui.rc = true, exitLockHeld
	fx.c.key([]byte("x"))
	fx.waitStarted()
	eventually(t, "pause after take-over", func() bool {
		for _, r := range fx.verbs() {
			if r.Verb == "pause" && r.AfterTakeover == "0123456789abcdef" && !r.Unconfirmed {
				return true
			}
		}
		return false
	})
	fx.waitMode(modePeek)
	if r := fx.resumes(); len(r) != 0 {
		t.Fatalf("resumed while another process holds session.lock: %+v", r)
	}
	if !strings.Contains(fx.view.String(), "the TUI could not take session.lock; the worker stays paused") {
		t.Fatalf("view:\n%s", fx.view.String())
	}
}

func TestInPlaceStartFailureResumes(t *testing.T) {
	fx := newCtlFx(t)
	fx.set(func(fx *ctlFx) { fx.startErr = errors.New("no flock") })
	fx.c.key([]byte("x"))
	fx.waitStarted()
	eventually(t, "resume", func() bool { return len(fx.resumes()) == 1 })
	fx.waitMode(modePeek)
	if !strings.Contains(fx.view.String(), "the TUI did not start: no flock") {
		t.Fatalf("view:\n%s", fx.view.String())
	}
}

func TestInPlaceUnconfirmedStaysPaused(t *testing.T) {
	fx := newCtlFx(t)
	fx.tui.autoExit, fx.tui.stopped = true, false
	fx.c.key([]byte("x"))
	fx.waitStarted()
	eventually(t, "unconfirmed pause", func() bool {
		for _, r := range fx.verbs() {
			if r.Verb == "pause" && r.AfterTakeover != "" && r.Unconfirmed {
				return true
			}
		}
		return false
	})
	fx.waitMode(modePeek)
	if r := fx.resumes(); len(r) != 0 {
		t.Fatalf("resumed with the TUI's group still alive: %+v", r)
	}
}
