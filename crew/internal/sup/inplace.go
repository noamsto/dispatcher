package sup

import (
	"bytes"
	"errors"
	"fmt"
	"sync"
	"time"
)

const (
	// inPlaceGrace is how long nobody may show the window before an idle TUI
	// is handed back, and before an armed take-over is dropped.
	inPlaceGrace = 30 * time.Second
	// inPlaceQuiet is how long the TUI must print nothing to count as idle:
	// both engines' TUIs redraw a spinner and timer while a turn or tool runs.
	inPlaceQuiet = 10 * time.Second
	inPlaceTick  = time.Second

	paneKeyCancel = 'q'
)

type paneMode int

const (
	modePeek  paneMode = iota
	modeArmed          // a take-over waits for the running turn to end
	modeBusy           // a take-over or hand-back is under way
	modeTUI            // the engine's TUI owns the pane
)

// tuiProc is the engine's TUI running in the pane.
type tuiProc interface {
	// Wait blocks until the TUI's launcher exits and returns its status.
	Wait() int
	// Stop returns true at once when the TUI's process group is gone, else
	// hangs it up, then TERM, then KILL, and reports whether it went.
	Stop() bool
}

// paneTerm hands the pane's terminal to a TUI and takes it back.
type paneTerm interface {
	release() // stop reading keys and restore the terminal's own modes
	reclaim() // take the foreground back, reset what the TUI left, read keys again
}

// inPlace is the pane's take-over. The first key in a watched pane takes the
// session over in this same pane: at once when no turn runs, else after the
// turn ends (C-t forces it, q cancels). The session goes back to headless when
// the TUI exits, or once nobody has shown the window for grace and the TUI
// has been quiet for quiet.
type inPlace struct {
	worker string
	dir    func() (string, error) // the supervisor dir
	call   func(Request) (Reply, error)
	sid    func() (string, error)           // session.json's session id
	line   func(sid string) (string, error) // the launch script for sid
	window func() string                    // the hold row's window label
	// watch reports how many tmux clients show the window and when its pane
	// last printed.
	watch func() (viewers int, activity time.Time, err error)
	// idleFrame reports whether the pane shows the engine's idle composer
	// with no prompt, dialog or unsent draft on screen.
	idleFrame func() bool
	start     func(script string) (tuiProc, error)
	term      paneTerm
	view      *peekView
	ticker    func(time.Duration) (<-chan time.Time, func()) // ticks carry the time the loops judge by
	grace     time.Duration
	quiet     time.Duration
	tick      time.Duration

	mu   sync.Mutex
	mode paneMode
	gen  int // bumped whenever an armed wait ends
}

// key handles bytes typed into the pane. Nothing typed reaches the engine.
func (c *inPlace) key(b []byte) {
	c.mu.Lock()
	mode, gen := c.mode, c.gen
	c.mu.Unlock()
	switch mode {
	case modeArmed:
		if !c.watched() {
			return
		}
		switch {
		case bytes.IndexByte(b, paneCtrlT) >= 0:
			if c.claim(modeArmed, gen) {
				go c.takeOver(true, gen)
			}
		case bytes.IndexByte(b, paneKeyCancel) >= 0:
			c.disarm(gen, "take-over cancelled")
		}
	case modePeek:
		if !c.watched() {
			return
		}
		if c.claim(modePeek, gen) {
			go c.request()
		}
	case modeBusy, modeTUI:
	}
}

// watched reports whether a tmux client shows this window. A key in a window
// nobody shows is no human's: the engine can send-keys into its own
// supervisor's pane. A failed check counts as nobody; outside tmux no
// send-keys exists.
func (c *inPlace) watched() bool {
	viewers, _, err := c.watch()
	if errors.Is(err, errNoPane) || err == nil && viewers > 0 {
		return true
	}
	c.view.say("key ignored: no tmux client shows this window")
	return false
}

// claim moves from mode (in generation gen) to busy, once.
func (c *inPlace) claim(from paneMode, gen int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.mode != from || c.gen != gen {
		return false
	}
	c.mode = modeBusy
	if from == modeArmed {
		c.gen++
	}
	return true
}

func (c *inPlace) setMode(m paneMode) {
	c.mu.Lock()
	c.mode = m
	c.mu.Unlock()
}

func (c *inPlace) disarm(gen int, why string) {
	c.mu.Lock()
	ok := c.mode == modeArmed && c.gen == gen
	if ok {
		c.mode = modePeek
		c.gen++
	}
	c.mu.Unlock()
	if ok {
		c.view.say("%s", why)
	}
}

func (c *inPlace) request() {
	st, err := c.call(Request{Verb: "status"})
	switch {
	case err != nil:
		c.view.say("take-over: %v", err)
	case !st.OK:
		c.view.say("take-over: %s", st.Error)
	case st.State == stateRunning && st.Turn != "idle":
		c.mu.Lock()
		c.mode = modeArmed
		gen := c.gen
		c.mu.Unlock()
		c.view.say("taking over after this turn — C-t: now (interrupts the turn), q: cancel")
		go c.armed(gen)
		return
	case st.State == statePaused:
		// The hand-back resumes, which would undo a deliberate pause.
		c.view.say("take-over: the worker is paused; crew sup resume %s first, or crew sup takeover %s", c.worker, c.worker)
	case st.State == stateRunning:
		// A turn that starts between status and pause re-arms.
		if gen := c.currentGen(); c.takeOver(false, gen) {
			c.view.say("taking over after this turn — C-t: now (interrupts the turn), q: cancel")
			go c.armed(gen)
		}
		return
	default:
		c.view.say("take-over: worker is %s", st.State)
	}
	c.setMode(modePeek)
}

func (c *inPlace) currentGen() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.gen
}

// armed waits for the running turn to end, then takes over. It gives up when
// nobody has shown the window for grace.
func (c *inPlace) armed(gen int) {
	tick, stop := c.ticker(c.tick)
	defer stop()
	var away time.Time
	for now := range tick {
		c.mu.Lock()
		live := c.mode == modeArmed && c.gen == gen
		c.mu.Unlock()
		if !live {
			return
		}
		if viewers, _, err := c.watch(); err == nil && viewers == 0 {
			if away.IsZero() {
				away = now
			}
			if now.Sub(away) >= c.grace {
				c.disarm(gen, "take-over cancelled: nobody showed this window before the turn ended")
				return
			}
		} else {
			away = time.Time{}
		}
		st, err := c.call(Request{Verb: "status"})
		if err != nil || !st.OK || st.State != stateRunning || st.Turn != "idle" {
			continue
		}
		if !c.claim(modeArmed, gen) {
			return
		}
		if !c.takeOver(false, gen+1) {
			return
		}
		gen++
	}
}

// takeOver pauses the worker and runs the TUI in the pane until it is handed
// back. A non-forced pause refused because a turn started again re-arms and
// returns true; every other path ends in peek and returns false.
func (c *inPlace) takeOver(force bool, gen int) bool {
	sid, err := c.sid()
	var script string
	if err == nil {
		script, err = c.line(sid)
	}
	if err != nil {
		// Nothing is paused yet: the turn runs on.
		c.view.say("take-over refused: %v; the worker keeps running", err)
		c.setMode(modePeek)
		return false
	}
	rep, err := c.call(Request{Verb: "pause", Takeover: true, InPlace: true, Idle: !force, Window: c.window()})
	switch {
	case err != nil:
		c.view.say("take-over: %v; check crew sup status %s", err, c.worker)
		c.setMode(modePeek)
		return false
	case !rep.OK && !force && rep.Error == refusedTurnOpen:
		c.mu.Lock()
		c.mode, c.gen = modeArmed, gen
		c.mu.Unlock()
		return true
	case !rep.OK:
		c.view.say("take-over refused: %s", rep.Error)
		c.setMode(modePeek)
		return false
	case !takeoverToken.MatchString(rep.Token):
		c.view.say("take-over: supervisor sent no usable token; check crew sup status %s", c.worker)
		c.setMode(modePeek)
		return false
	}
	token := rep.Token
	if rep.SessionID != "" && rep.SessionID != sid {
		if script, err = c.line(rep.SessionID); err != nil {
			c.resume(token, fmt.Sprintf("launch script: %v", err))
			return false
		}
	}
	c.view.say("taking over in this pane; quit the TUI, or leave this window for %s while it is idle, to hand back", c.grace)
	c.term.release()
	c.view.mute(true)
	p, err := c.start(script)
	if err != nil {
		c.term.reclaim()
		c.view.mute(false)
		c.resume(token, fmt.Sprintf("the TUI did not start: %v", err))
		return false
	}
	c.setMode(modeTUI)
	rc, confirmed, why := c.supervise(p)
	c.term.reclaim()
	c.view.mute(false)
	if !confirmed || why == "" && rc == exitLockHeld {
		c.stayPaused(token, !confirmed)
		return false
	}
	switch {
	case why != "":
	case rc != 0:
		why = fmt.Sprintf("the TUI exited with status %d", rc)
	default:
		why = "the TUI exited"
	}
	c.resume(token, why)
	return false
}

// exitLockHeld is the launcher's status when another process holds
// session.lock; the launcher maps a TUI's own 75 to 1.
const exitLockHeld = 75

// supervise waits for the TUI to exit, or stops it once nobody has shown the
// window for grace while it has printed nothing for quiet and shows its idle
// composer. why is set only for that hand-back. Either way the TUI's whole
// process group must be gone: the lock holder can die before the TUI, and confirmed is
// false when the group outlived the stop.
func (c *inPlace) supervise(p tuiProc) (rc int, confirmed bool, why string) {
	exited := make(chan int, 1)
	go func() { exited <- p.Wait() }()
	tick, stop := c.ticker(c.tick)
	defer stop()
	var away, now time.Time
	for {
		select {
		case rc := <-exited:
			return rc, p.Stop(), ""
		case now = <-tick:
		}
		viewers, activity, err := c.watch()
		if err != nil || viewers > 0 {
			away = time.Time{}
			continue
		}
		if away.IsZero() {
			away = now
		}
		if now.Sub(away) < c.grace || now.Sub(activity) < c.quiet || !c.idleFrame() {
			continue
		}
		why := fmt.Sprintf("nobody showed this window for %s and the TUI was idle", c.grace)
		if !p.Stop() {
			return 0, false, why
		}
		return <-exited, true, why
	}
}

// resume hands the session back to headless after a take-over.
func (c *inPlace) resume(token, why string) {
	defer c.setMode(modePeek)
	rep, err := c.call(Request{Verb: "resume", AfterTakeover: token})
	if err == nil && !rep.OK {
		err = errors.New(rep.Error)
	}
	if err != nil {
		c.view.say("%s; hand-back failed: %v", why, err)
		c.view.say("recover with: crew sup resume %s --after-takeover %s (or crew sup resume %s once paused)", c.worker, token, c.worker)
		return
	}
	c.view.say("%s; the worker is headless again — any key takes over", why)
}

// stayPaused ends the take-over paused: the TUI never took session.lock, so
// another process holds it, or (unconfirmed) a TUI process may still write
// the session. Either way no headless child may start on it.
func (c *inPlace) stayPaused(token string, unconfirmed bool) {
	defer c.setMode(modePeek)
	what, next := "the TUI could not take session.lock", "resume it with: crew sup resume "+c.worker
	if unconfirmed {
		what, next = "could not confirm the TUI exited", "make sure no engine runs on its session, then crew sup resume "+c.worker
	}
	rep, err := c.call(Request{Verb: "pause", AfterTakeover: token, Unconfirmed: unconfirmed})
	if err == nil && !rep.OK {
		err = errors.New(rep.Error)
	}
	if err != nil {
		c.view.say("%s, and the pause failed: %v; run crew sup status %s", what, err, c.worker)
		return
	}
	c.view.say("%s; the worker stays paused — %s", what, next)
}
