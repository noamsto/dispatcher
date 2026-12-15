package sup

import (
	"fmt"
	"sync"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/sup/event"
	"github.com/noamsto/dispatcher/crew/internal/sup/liveness"
)

const (
	// DefaultIdleAfter is how long a lead's turn may stay ended, with no
	// terminal status on the bus, before the supervisor sends idleLine.
	DefaultIdleAfter = 5 * time.Minute
	// DefaultIdleContinues is how many idleLine sends a lead gets before the
	// next idle stretch posts quietPrefix instead.
	DefaultIdleContinues = 2

	// idleLine is constant: no bus, worker or engine text ever reaches it.
	idleLine    = "Your turn ended without a terminal status. Continue the task, or post pr_open, done, blocked or failed with crew status."
	quietPrefix = "quiet:"
)

// idleActor times how long a lead's turn has been ended. A turn end arms one
// timer; an event that shows a turn running cancels it. Events that can land
// between turns (an init, an error, a retry, a blocked) leave it armed: the
// fire re-checks the turn itself.
type idleActor struct {
	after   time.Duration
	limit   int
	timer   func(time.Duration) (<-chan time.Time, func())
	fire    func()
	resumed func() // lifts the quiet: hold off the tap's goroutine

	mu        sync.Mutex
	gen       uint64
	stop      func()
	count     int
	escalated bool // a quiet: hold is up for this stretch

	fireMu sync.Mutex // one fire decides at a time
}

func newIdleActor(after time.Duration, limit int, timer func(time.Duration) (<-chan time.Time, func()),
	fire, resumed func()) *idleActor {
	return &idleActor{after: after, limit: limit, timer: timer, fire: fire, resumed: resumed}
}

func (a *idleActor) observe(ev event.Event) {
	if a == nil {
		return
	}
	switch ev.Kind {
	case event.KindTurnEnd:
		a.arm()
	case event.KindTurnStart, event.KindToolStart, event.KindToolResult, event.KindText,
		event.KindPermission:
		a.cancel()
		// However the lead resumed, its quiet: hold must not outlive it and
		// bury the status it posts next.
		if a.takeEscalated() {
			go a.resumed()
		}
	case event.KindExit:
		a.cancel()
	case event.KindInit, event.KindRetry, event.KindError, event.KindUnknownRequest, event.KindBlocked:
	}
}

func (a *idleActor) arm() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cancelLocked()
	ch, cancel := a.timer(a.after)
	done := make(chan struct{})
	var once sync.Once
	gen := a.gen
	a.stop = func() {
		cancel()
		once.Do(func() { close(done) })
	}
	go func() {
		select {
		case <-ch:
		case <-done:
			return
		}
		a.fireMu.Lock()
		defer a.fireMu.Unlock()
		a.mu.Lock()
		current := gen == a.gen
		a.mu.Unlock()
		if current {
			a.fire()
		}
	}()
}

func (a *idleActor) cancel() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cancelLocked()
}

func (a *idleActor) cancelLocked() {
	a.gen++
	if a.stop != nil {
		a.stop()
		a.stop = nil
	}
}

// next takes one continue: the number it is, or false once limit are spent.
func (a *idleActor) next() (int, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.count >= a.limit {
		return a.count, false
	}
	a.count++
	return a.count, true
}

// escalate marks the quiet: hold as up.
func (a *idleActor) escalate() {
	a.mu.Lock()
	a.escalated = true
	a.mu.Unlock()
}

// takeEscalated reports and ends an escalated stretch, restarting the count.
func (a *idleActor) takeEscalated() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.escalated {
		return false
	}
	a.escalated, a.count = false, 0
	return true
}

// reset starts a new stretch: the lead posted a terminal status, or someone
// outside it sent work.
func (a *idleActor) reset() {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.count, a.escalated = 0, false
	a.mu.Unlock()
}

// idleFire runs when a lead's turn has stayed ended for IdleAfter. It sends
// idleLine while continues remain, then holds the worker on a quiet: row. Any
// sign the lead is legitimately waiting (a live turn, crew await included, an
// open request, any hold, a retry the fault actor has armed, or a status other
// than working on the bus) leaves it alone.
func (s *server) idleFire() {
	s.mu.Lock()
	run, state, stopping := s.run, s.state, s.stopping
	s.mu.Unlock()
	// A crew await is a running tool, so the turn check covers it.
	if run == nil || stopping || state != stateRunning || run.Mon.Status() != liveness.StatusIdle ||
		len(s.table.open()) > 0 || s.faultHoldDetail() != "" || s.fault.retryArmed() {
		return
	}
	st, src := s.cfg.Poster.NewestOwn(s.childCtx)
	if st == "" {
		// The start row is always there: no row is a bus that cannot be read.
		s.row("error", map[string]any{"text": "idle: no own status row on the bus"})
		s.idle.arm()
		return
	}
	// A watchdog row is not the lead's own status; a blocked one still leaves
	// the lead owing one.
	if st != "working" && (st != "blocked" || src != "watchdog") {
		s.idle.reset()
		return
	}
	n, ok := s.idle.next()
	if !ok {
		detail := fmt.Sprintf("%s lead idle with no terminal status after %d auto-continues — read crew sup status, then crew sup send direction or re-dispatch",
			quietPrefix, n)
		// Marked first: the lead may resume before the hold's post returns.
		s.idle.escalate()
		if s.notify.setHoldIfFree(s.childCtx, detail) {
			s.row("idle_escalate", map[string]any{"continues": n})
		}
		return
	}
	s.row("idle_continue", map[string]any{"n": n})
	if s.faultSend(idleLine) == nil {
		// A continue the engine never turns into a turn still counts.
		s.idle.arm()
	}
}
