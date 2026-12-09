package sup

import (
	"strings"
	"sync"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/sup/event"
	"github.com/noamsto/dispatcher/crew/internal/sup/transcript"
	"github.com/noamsto/dispatcher/crew/internal/sup/turnerr"
)

// continueLine is nudge.ContinueLine. This package cannot import nudge:
// nudge/arm.go already imports sup.
const continueLine = "continue from where you stopped; if a command's result is missing, re-run it"

// faultWork is one item on the actor queue. A fire is the retry timer; its
// gen is the arm that queued it.
type faultWork struct {
	ev   event.Event
	fire bool
	gen  uint64
}

// faultActor classifies on one goroutine. enqueue and the timer callback only
// push; they do not classify. allowSend and quotaAuthHeld share mu and do not
// wait on kick.
type faultActor struct {
	mu       sync.Mutex
	kick     chan struct{}
	q        []faultWork
	handled  int
	episodes int

	remembered *event.Fault
	acted      bool
	timerGen   uint64
	stopTimer  func()

	engine     string
	now        func() time.Time
	timer      func(time.Duration) (<-chan time.Time, func())
	send       func(string)
	hold       func(string)
	clear      func()
	holdDetail func() string
	scrub      *transcript.Scrubber
}

// testFault, when set, sees each actor before its loop starts.
var testFault func(*faultActor)

func newFaultActor(
	engine string,
	now func() time.Time,
	timer func(time.Duration) (<-chan time.Time, func()),
	send func(string),
	hold func(string),
	clear func(),
	holdDetail func() string,
) *faultActor {
	a := &faultActor{
		kick:       make(chan struct{}, 1),
		engine:     engine,
		now:        now,
		timer:      timer,
		send:       send,
		hold:       hold,
		clear:      clear,
		holdDetail: holdDetail,
		scrub:      &transcript.Scrubber{},
	}
	if testFault != nil {
		testFault(a)
	}
	go a.loop()
	return a
}

// loop is the only goroutine that classifies. kick is buffered like notifier.kick
// so a push never blocks on it.
func (a *faultActor) loop() {
	for range a.kick {
		a.drain()
	}
}

func (a *faultActor) drain() {
	for {
		a.mu.Lock()
		if len(a.q) == 0 {
			a.mu.Unlock()
			return
		}
		w := a.q[0]
		a.q[0] = faultWork{}
		a.q = a.q[1:]
		// send re-enters enqueue: Run.Send emits KindTurnEnd and the tap
		// queues it. Decide under mu, and send only after releasing it.
		send := a.handleLocked(w)
		a.mu.Unlock()
		if send {
			a.send(continueLine)
		}
		a.mu.Lock()
		a.handled++
		a.mu.Unlock()
	}
}

func (a *faultActor) handledCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.handled
}

func (a *faultActor) wake() {
	select {
	case a.kick <- struct{}{}:
	default:
	}
}

func (a *faultActor) push(w faultWork) {
	a.mu.Lock()
	a.q = append(a.q, w)
	a.mu.Unlock()
	a.wake()
}

// enqueue queues ev and returns. It does not classify.
func (a *faultActor) enqueue(ev event.Event) {
	a.push(faultWork{ev: ev})
}

func (a *faultActor) enqueueFire(gen uint64) {
	a.push(faultWork{fire: true, gen: gen})
}

// allowSend reports whether an external send may proceed. cli clears a quota
// or auth hold first. bus and child do not, and do not send while one is set.
func (a *faultActor) allowSend(origin string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.heldLocked() {
		if origin != "cli" {
			return false
		}
		a.clear()
		a.episodes = 0
		a.remembered = nil
		a.cancelTimerLocked()
		return true
	}
	a.remembered = nil
	a.cancelTimerLocked()
	return true
}

// quotaAuthHeld reports whether the current hold detail is a quota or auth hold.
func (a *faultActor) quotaAuthHeld() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.heldLocked()
}

func (a *faultActor) heldLocked() bool {
	d := a.holdDetail()
	return strings.HasPrefix(d, "quota:") || strings.HasPrefix(d, "auth:")
}

func (a *faultActor) handleLocked(w faultWork) bool {
	if w.fire {
		return a.onFireLocked(w.gen)
	}
	switch w.ev.Kind {
	case event.KindRetry:
		a.onRetryLocked(w.ev)
	case event.KindTurnEnd:
		a.onTurnEndLocked(w.ev)
	case event.KindInit, event.KindTurnStart, event.KindText,
		event.KindToolStart, event.KindToolResult, event.KindPermission,
		event.KindError, event.KindExit, event.KindUnknownRequest:
	}
	return false
}

func (a *faultActor) onRetryLocked(ev event.Event) {
	if ev.Fault == nil {
		return
	}
	if !ev.Fault.Act {
		f := *ev.Fault
		a.remembered = &f
		return
	}
	// This turn already took its one action. A later Act event is ignored.
	if a.acted {
		return
	}
	// A rejected rate-limit is decided now. Drop the remembered fault
	// without merging it, and cancel a continue armed earlier.
	a.remembered = nil
	a.cancelTimerLocked()
	a.applyLocked(*ev.Fault)
}

func (a *faultActor) onTurnEndLocked(ev event.Event) {
	// Cancel only a timer armed by an earlier decision. A timer armed
	// below is a different stopTimer and survives this call.
	a.cancelTimerLocked()
	if !ev.IsError {
		a.remembered = nil
		a.acted = false
		if a.heldLocked() {
			a.clear()
		}
		a.episodes = 0
		return
	}
	if a.acted {
		a.remembered = nil
		a.acted = false
		return
	}
	if ev.Fault == nil || !ev.Fault.Act {
		a.remembered = nil
		return
	}
	fault := mergeFault(a.remembered, *ev.Fault)
	a.remembered = nil
	a.applyLocked(fault)
	// KindTurnEnd closes the turn. The next event starts a new one.
	a.acted = false
}

func (a *faultActor) onFireLocked(gen uint64) bool {
	// Cancel bumps timerGen before closing done, so a fire that already
	// won the select does not send. A fire that passes these checks sends
	// after mu is released, even if gen or the hold changes in between.
	if gen != a.timerGen || a.heldLocked() {
		return false
	}
	a.episodes++
	return true
}

func (a *faultActor) applyLocked(fault event.Fault) {
	now := a.now()
	action := turnerr.Classify(fault, a.episodes, now)
	switch action.Kind {
	case turnerr.Retry:
		a.acted = true
		a.armLocked(retryDelay(now, action, fault))
	case turnerr.Quota, turnerr.Auth:
		a.acted = true
		a.holdIfFree(action)
	case turnerr.None:
	}
}

func (a *faultActor) holdIfFree(action turnerr.Action) {
	if a.holdDetail() != "" {
		return
	}
	action.Reason = scrubText(a.scrub, action.Reason)
	a.hold(turnerr.Detail(a.engine, action))
}

// armLocked starts one continue timer. The factory is called only here.
// done is separate from the timer channel: Stop does not wake a receiver,
// and the channel stays open so a non-blocking send takes the default
// once the goroutine has left.
func (a *faultActor) armLocked(d time.Duration) {
	a.cancelTimerLocked()
	ch, cancel := a.timer(d)
	done := make(chan struct{})
	var once sync.Once
	gen := a.timerGen
	a.stopTimer = func() {
		cancel()
		once.Do(func() { close(done) })
	}
	go func() {
		select {
		case <-ch:
			a.enqueueFire(gen)
		case <-done:
		}
	}()
}

func (a *faultActor) cancelTimerLocked() {
	a.timerGen++
	stop := a.stopTimer
	a.stopTimer = nil
	if stop != nil {
		stop()
	}
}

// mergeFault folds a remembered non-Act fault into the decision. The
// decision's text wins when it is non-empty. Status, delay, reset, and rate
// type come from the remembered fault only when the decision's own are zero.
func mergeFault(remembered *event.Fault, decision event.Fault) event.Fault {
	if remembered == nil || remembered.Act {
		return decision
	}
	out := decision
	if out.Text == "" {
		out.Text = remembered.Text
	}
	if out.Status == 0 {
		out.Status = remembered.Status
	}
	if out.Delay == 0 {
		out.Delay = remembered.Delay
	}
	if out.Reset.IsZero() {
		out.Reset = remembered.Reset
	}
	if out.RateType == "" {
		out.RateType = remembered.RateType
	}
	return out
}

func retryDelay(now time.Time, action turnerr.Action, fault event.Fault) time.Duration {
	if !action.Wait.IsZero() {
		return action.Wait.Sub(now)
	}
	if fault.Delay != 0 {
		return fault.Delay
	}
	return turnerr.DefaultBackoff
}
