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
	after time.Duration
	limit int
	timer func(time.Duration) (<-chan time.Time, func())
	fire  func()

	mu    sync.Mutex
	gen   uint64
	stop  func()
	count int

	fireMu sync.Mutex // one fire decides at a time
}

func newIdleActor(after time.Duration, limit int, timer func(time.Duration) (<-chan time.Time, func()), fire func()) *idleActor {
	return &idleActor{after: after, limit: limit, timer: timer, fire: fire}
}

func (a *idleActor) observe(ev event.Event) {
	if a == nil {
		return
	}
	switch ev.Kind {
	case event.KindTurnEnd:
		a.arm()
	case event.KindTurnStart, event.KindToolStart, event.KindToolResult, event.KindText,
		event.KindPermission, event.KindExit:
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

// reset starts a new stretch: the lead posted a terminal status, or someone
// outside it sent work.
func (a *idleActor) reset() {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.count = 0
	a.mu.Unlock()
}

// idleFire runs when a lead's turn has stayed ended for IdleAfter. It sends
// idleLine while continues remain, then holds the worker on a quiet: row. Any
// sign the lead is legitimately waiting (a live turn, a crew await, an open
// request, any hold, a retry the fault actor has armed, or a status other than
// working on the bus) leaves it alone.
func (s *server) idleFire() {
	s.mu.Lock()
	run, state, stopping := s.run, s.state, s.stopping
	s.mu.Unlock()
	if run == nil || stopping || state != stateRunning || run.Mon.Status() != liveness.StatusIdle ||
		run.AwaitOpen() || len(s.table.open()) > 0 || s.faultHoldDetail() != "" || s.fault.retryArmed() {
		return
	}
	// A watchdog row is not the lead's own status; a blocked one still leaves
	// the lead owing one.
	if st, src := s.cfg.Poster.NewestOwn(s.childCtx); st != "working" && (st != "blocked" || src != "watchdog") {
		s.idle.reset()
		return
	}
	n, ok := s.idle.next()
	if !ok {
		detail := fmt.Sprintf("%s lead idle with no terminal status after %d auto-continues — read crew sup status, then crew sup send direction or re-dispatch",
			quietPrefix, n)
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
