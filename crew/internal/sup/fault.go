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
	delay      time.Duration // last armed continue; a failed send re-arms it
	stopTimer  func()

	engine     string
	now        func() time.Time
	timer      func(time.Duration) (<-chan time.Time, func())
	send       func(string) error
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
	send func(string) error,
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
		// queues it. hold and clear block in the notifier for postTimeout,
		// and the tap waits on mu, so all three run after releasing it.
		send, hold, clear := a.handleLocked(w)
		a.mu.Unlock()
		if hold != "" {
			a.hold(hold)
		}
		if clear {
			a.clear()
		}
		var err error
		if send {
			err = a.send(continueLine)
		}
		a.mu.Lock()
		if send {
			if err != nil {
				a.armLocked(a.delay)
			} else {
				a.episodes++
			}
		}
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

// allowSend reports whether an external send may proceed, and the timer
// generation observed before it. cli clears a quota or auth hold first.
// bus and child do not, and do not send while one is set. With no such hold
// the remembered fault and the timer stay: a mid-turn send must not drop a
// stored 429 before turn end. finishSend cancels the timer after Send
// returns nil, and only if this generation is still current.
func (a *faultActor) allowSend(origin string) (bool, uint64) {
	a.mu.Lock()
	gen := a.timerGen
	if !a.heldLocked() {
		a.mu.Unlock()
		return true, gen
	}
	if origin != "cli" {
		a.mu.Unlock()
		return false, gen
	}
	a.episodes = 0
	a.remembered = nil
	a.cancelTimerLocked()
	a.mu.Unlock()
	a.clear()
	return true, gen
}

// finishSend cancels a continue still on gen. Send's own KindTurnEnd arms
// under a newer generation, which this leaves running. A failed Send does
// not call this, so the timer and the remembered fault stay.
func (a *faultActor) finishSend(gen uint64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.timerGen != gen {
		return
	}
	a.cancelTimerLocked()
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

func (a *faultActor) handleLocked(w faultWork) (send bool, hold string, clear bool) {
	if w.fire {
		return a.onFireLocked(w.gen), "", false
	}
	switch w.ev.Kind {
	case event.KindRetry:
		hold = a.onRetryLocked(w.ev)
	case event.KindTurnEnd:
		hold, clear = a.onTurnEndLocked(w.ev)
	case event.KindInit, event.KindTurnStart, event.KindText,
		event.KindToolStart, event.KindToolResult, event.KindPermission,
		event.KindError, event.KindExit, event.KindUnknownRequest:
	}
	return false, hold, clear
}

func (a *faultActor) onRetryLocked(ev event.Event) string {
	if ev.Fault == nil {
		return ""
	}
	if !ev.Fault.Act {
		f := *ev.Fault
		a.remembered = &f
		return ""
	}
	// This turn already took its one action. A later Act event is ignored.
	if a.acted {
		return ""
	}
	// A rejected rate-limit is decided now. Drop the remembered fault
	// without merging it, and cancel a continue armed earlier.
	a.remembered = nil
	a.cancelTimerLocked()
	return a.applyLocked(*ev.Fault)
}

func (a *faultActor) onTurnEndLocked(ev event.Event) (string, bool) {
	// Cancel only a timer armed by an earlier decision. A timer armed
	// below is a different stopTimer and survives this call.
	a.cancelTimerLocked()
	if !ev.IsError {
		a.remembered = nil
		a.acted = false
		clear := a.heldLocked()
		a.episodes = 0
		return "", clear
	}
	if a.acted {
		a.remembered = nil
		a.acted = false
		return "", false
	}
	if ev.Fault == nil || !ev.Fault.Act {
		a.remembered = nil
		return "", false
	}
	fault := mergeFault(a.remembered, *ev.Fault)
	a.remembered = nil
	hold := a.applyLocked(fault)
	// KindTurnEnd closes the turn. The next event starts a new one.
	a.acted = false
	return hold, false
}

func (a *faultActor) onFireLocked(gen uint64) bool {
	// Cancel bumps timerGen before closing done, so a fire that already
	// won the select does not send. A fire that passes these checks sends
	// after mu is released, even if gen or the hold changes in between.
	// The episode is counted only after that send returns nil.
	if gen != a.timerGen || a.heldLocked() {
		return false
	}
	return true
}

func (a *faultActor) applyLocked(fault event.Fault) string {
	now := a.now()
	action := turnerr.Classify(fault, a.episodes, now)
	switch action.Kind {
	case turnerr.Retry:
		a.acted = true
		a.armLocked(retryDelay(now, action, fault))
	case turnerr.Quota, turnerr.Auth:
		a.acted = true
		return a.holdIfFree(action)
	case turnerr.None:
	}
	return ""
}

func (a *faultActor) holdIfFree(action turnerr.Action) string {
	if a.holdDetail() != "" {
		return ""
	}
	// Class is the engine RateType and Detail copies it raw. Scrub the
	// line that will be posted, not only the reason.
	return scrubText(a.scrub, turnerr.Detail(a.engine, action))
}

// armLocked starts one continue timer. The factory is called only here.
// done is separate from the timer channel: Stop does not wake a receiver,
// and the channel stays open so a non-blocking send takes the default
// once the goroutine has left.
func (a *faultActor) armLocked(d time.Duration) {
	a.delay = d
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
