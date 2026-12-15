package sup

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/sup/event"
	"github.com/noamsto/dispatcher/crew/internal/sup/peer"
	"github.com/noamsto/dispatcher/crew/internal/sup/transcript"
	"github.com/noamsto/dispatcher/crew/internal/sup/turnerr"
	"github.com/noamsto/dispatcher/crew/internal/supctl"
)

func TestScrubbedDetail(t *testing.T) {
	const prefix = "sk-ant-"
	body := strings.Repeat("a", 20)
	reason := "credit exhausted " + prefix + body
	scrubbed := scrubText(&transcript.Scrubber{}, reason)
	if strings.Contains(scrubbed, prefix) || strings.Contains(scrubbed, body) {
		t.Fatal("scrubText left the token shape in the reason")
	}
	got := turnerr.Detail("claude", turnerr.Action{
		Kind:   turnerr.Quota,
		Class:  "credit",
		Reason: scrubbed,
	})
	if strings.Contains(got, prefix) || strings.Contains(got, body) {
		t.Fatal("detail still contains the token shape")
	}
	const want = "quota: claude credit:"
	if !strings.HasPrefix(got, want) {
		t.Fatalf("detail = %q, want prefix %q", got, want)
	}
}

// faultNow is the clock TestFaultUnit passes to the actor.
var faultNow = time.Unix(1_700_000_000, 0)

// wantContinue is nudge.ContinueLine. The sup tests cannot import nudge:
// nudge/arm.go already imports sup.
const wantContinue = "continue from where you stopped; if a command's result is missing, re-run it"

// faultRec is the test double for the timer factory and the send, hold, and
// clear funcs. The factory is not called at construction.
type faultRec struct {
	mu      sync.Mutex
	durs    []time.Duration
	chans   []chan time.Time
	cancels int
	sent    []string
	holds   []string
	clears  int
	detail  string
	sendErr error // send fails with it when set
}

func (r *faultRec) factory(d time.Duration) (<-chan time.Time, func()) {
	ch := make(chan time.Time)
	r.mu.Lock()
	r.durs = append(r.durs, d)
	r.chans = append(r.chans, ch)
	r.mu.Unlock()
	return ch, func() {
		r.mu.Lock()
		r.cancels++
		r.mu.Unlock()
	}
}

func (r *faultRec) send(text string) error {
	r.mu.Lock()
	r.sent = append(r.sent, text)
	err := r.sendErr
	r.mu.Unlock()
	return err
}

func (r *faultRec) hold(detail string) {
	r.mu.Lock()
	r.holds = append(r.holds, detail)
	r.detail = detail
	r.mu.Unlock()
}

func (r *faultRec) clear() {
	r.mu.Lock()
	r.clears++
	r.detail = ""
	r.mu.Unlock()
}

func (r *faultRec) current() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.detail
}

func (r *faultRec) durations() []time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]time.Duration(nil), r.durs...)
}

func (r *faultRec) timerCh(i int) chan time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.chans[i]
}

func (r *faultRec) sentTexts() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.sent...)
}

func (r *faultRec) holdDetails() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.holds...)
}

func (r *faultRec) cancelCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cancels
}

func (r *faultRec) clearCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.clears
}

func (r *faultRec) setDetail(d string) {
	r.mu.Lock()
	r.detail = d
	r.mu.Unlock()
}

func newFaultUnit(t *testing.T) (*faultActor, *faultRec) {
	t.Helper()
	rec := &faultRec{}
	a := newFaultActor(
		"claude",
		func() time.Time { return faultNow },
		rec.factory,
		rec.send,
		rec.hold,
		rec.clear,
		rec.current,
	)
	t.Cleanup(func() {
		a.mu.Lock()
		a.cancelTimerLocked()
		a.mu.Unlock()
	})
	return a, rec
}

func enqueueFault(t *testing.T, a *faultActor, ev event.Event) {
	t.Helper()
	before := a.handledCount()
	a.enqueue(ev)
	eventually(t, "fault handled", func() bool {
		return a.handledCount() > before
	})
}

func waitFaultFire(t *testing.T, a *faultActor, ch chan time.Time) {
	t.Helper()
	before := a.handledCount()
	ch <- time.Time{}
	eventually(t, "timer fire handled", func() bool {
		return a.handledCount() > before
	})
}

// timerIdle reports whether a non-blocking send takes the default. A send that
// finds the timer goroutine still receiving returns false; the value is then
// in the channel and that goroutine will enqueue a fire.
func timerIdle(ch chan time.Time) bool {
	select {
	case ch <- time.Time{}:
		return false
	default:
		return true
	}
}

func retry429(delay time.Duration, reset time.Time) event.Event {
	return event.Event{
		Kind: event.KindRetry,
		Fault: &event.Fault{
			Status: 429,
			Delay:  delay,
			Reset:  reset,
		},
	}
}

func boomEnd(isError bool) event.Event {
	ev := event.Event{Kind: event.KindTurnEnd, IsError: isError, Text: "boom"}
	if isError {
		ev.Fault = &event.Fault{Act: true, Text: "boom"}
	}
	return ev
}

func TestFaultUnit(t *testing.T) {
	t.Run("delay then one continue", func(t *testing.T) {
		a, rec := newFaultUnit(t)
		enqueueFault(t, a, retry429(2*time.Second, time.Time{}))
		enqueueFault(t, a, boomEnd(true))
		durs := rec.durations()
		if len(durs) != 1 || durs[0] != 2*time.Second {
			t.Fatalf("durations = %v, want [%s]", durs, 2*time.Second)
		}
		ch := rec.timerCh(0)
		waitFaultFire(t, a, ch)
		if got := rec.sentTexts(); !slices.Equal(got, []string{wantContinue}) {
			t.Fatalf("sent = %#v, want [%q]", got, wantContinue)
		}
		enqueueFault(t, a, boomEnd(true))
		if durs := rec.durations(); len(durs) != 1 {
			t.Fatalf("durations = %v, want one call", durs)
		}
		if !timerIdle(ch) {
			t.Fatal("non-blocking send did not take the default")
		}
		if got := rec.sentTexts(); !slices.Equal(got, []string{wantContinue}) {
			t.Fatalf("sent = %#v, want [%q]", got, wantContinue)
		}
		if holds := rec.holdDetails(); len(holds) != 0 {
			t.Fatalf("hold called: %#v", holds)
		}
	})

	t.Run("default backoff", func(t *testing.T) {
		a, rec := newFaultUnit(t)
		enqueueFault(t, a, retry429(0, time.Time{}))
		enqueueFault(t, a, boomEnd(true))
		durs := rec.durations()
		if len(durs) != 1 || durs[0] != turnerr.DefaultBackoff {
			t.Fatalf("durations = %v, want [%s]", durs, turnerr.DefaultBackoff)
		}
	})

	t.Run("reset wait", func(t *testing.T) {
		a, rec := newFaultUnit(t)
		enqueueFault(t, a, retry429(0, faultNow.Add(time.Minute)))
		enqueueFault(t, a, boomEnd(true))
		durs := rec.durations()
		if len(durs) != 1 || durs[0] != time.Minute {
			t.Fatalf("durations = %v, want [%s]", durs, time.Minute)
		}
	})

	t.Run("success drops the fault", func(t *testing.T) {
		a, rec := newFaultUnit(t)
		enqueueFault(t, a, retry429(2*time.Second, time.Time{}))
		enqueueFault(t, a, boomEnd(false))
		if durs := rec.durations(); len(durs) != 0 {
			t.Fatalf("durations = %v, want none", durs)
		}
		if got := rec.sentTexts(); len(got) != 0 {
			t.Fatalf("sent = %#v, want none", got)
		}
		if holds := rec.holdDetails(); len(holds) != 0 {
			t.Fatalf("hold called: %#v", holds)
		}
	})

	t.Run("rejected rate limit cancels", func(t *testing.T) {
		a, rec := newFaultUnit(t)
		enqueueFault(t, a, retry429(2*time.Second, time.Time{}))
		enqueueFault(t, a, boomEnd(true))
		if durs := rec.durations(); len(durs) != 1 || durs[0] != 2*time.Second {
			t.Fatalf("durations = %v, want one 2s arm", durs)
		}
		ch := rec.timerCh(0)
		enqueueFault(t, a, event.Event{
			Kind: event.KindRetry,
			Fault: &event.Fault{
				Act:      true,
				RateType: "five_hour",
				Text:     "rejected",
			},
		})
		if durs := rec.durations(); len(durs) != 1 {
			t.Fatalf("durations = %v, want one call", durs)
		}
		if rec.cancelCount() != 1 {
			t.Fatalf("cancels = %d, want 1", rec.cancelCount())
		}
		holds := rec.holdDetails()
		if len(holds) != 1 || !strings.HasPrefix(holds[0], "quota: claude five_hour:") {
			t.Fatalf("holds = %#v, want one quota five_hour detail", holds)
		}
		if got := rec.sentTexts(); len(got) != 0 {
			t.Fatalf("sent = %#v, want none", got)
		}
		eventually(t, "timer receiver left", func() bool { return timerIdle(ch) })
	})

	t.Run("episodes already 3", func(t *testing.T) {
		a, rec := newFaultUnit(t)
		a.mu.Lock()
		a.episodes = 3
		a.mu.Unlock()
		enqueueFault(t, a, retry429(2*time.Second, time.Time{}))
		enqueueFault(t, a, boomEnd(true))
		holds := rec.holdDetails()
		if len(holds) != 1 || !strings.HasPrefix(holds[0], "quota: claude rate_limit:") {
			t.Fatalf("holds = %#v, want one quota rate_limit detail", holds)
		}
		if durs := rec.durations(); len(durs) != 0 {
			t.Fatalf("durations = %v, want none", durs)
		}
		if got := rec.sentTexts(); len(got) != 0 {
			t.Fatalf("sent = %#v, want none", got)
		}
	})

	t.Run("unauthorized holds auth", func(t *testing.T) {
		a, rec := newFaultUnit(t)
		enqueueFault(t, a, event.Event{
			Kind:    event.KindTurnEnd,
			IsError: true,
			Text:    "unauthorized",
			Fault:   &event.Fault{Act: true, Text: "unauthorized"},
		})
		holds := rec.holdDetails()
		if len(holds) != 1 || !strings.HasPrefix(holds[0], "auth: claude:") {
			t.Fatalf("holds = %#v, want one auth detail", holds)
		}
		if durs := rec.durations(); len(durs) != 0 {
			t.Fatalf("durations = %v, want none", durs)
		}
	})

	t.Run("cli clears an auth hold", func(t *testing.T) {
		a, rec := newFaultUnit(t)
		enqueueFault(t, a, event.Event{
			Kind:    event.KindTurnEnd,
			IsError: true,
			Text:    "unauthorized",
			Fault:   &event.Fault{Act: true, Text: "unauthorized"},
		})
		if !strings.HasPrefix(rec.current(), "auth:") {
			t.Fatalf("detail = %q, want an auth hold", rec.current())
		}
		bus, _ := a.allowSend("bus")
		child, _ := a.allowSend("child")
		if bus || child {
			t.Fatal("bus and child sent while an auth hold was set")
		}
		if rec.clearCount() != 0 {
			t.Fatalf("clears = %d, want 0", rec.clearCount())
		}
		if ok, _ := a.allowSend("cli"); !ok {
			t.Fatal("cli did not clear the auth hold")
		}
		if rec.clearCount() != 1 {
			t.Fatalf("clears = %d, want 1", rec.clearCount())
		}
		if ok, _ := a.allowSend("bus"); !ok {
			t.Fatal("bus did not send after the hold was cleared")
		}
	})

	t.Run("quotaAuthHeld", func(t *testing.T) {
		a, rec := newFaultUnit(t)
		for _, tc := range []struct {
			detail string
			want   bool
		}{
			{detail: "", want: false},
			{detail: "quota: claude five_hour: rejected", want: true},
			{detail: "auth: claude: unauthorized", want: true},
			{detail: "takeover: pause failed", want: false},
			{detail: "paused: resume failed", want: false},
			{detail: "question: x", want: false},
		} {
			rec.setDetail(tc.detail)
			if got := a.quotaAuthHeld(); got != tc.want {
				t.Errorf("quotaAuthHeld(%q) = %v, want %v", tc.detail, got, tc.want)
			}
		}
	})

	t.Run("class token is scrubbed", func(t *testing.T) {
		const prefix = "sk-ant-"
		body := strings.Repeat("a", 20)
		a, rec := newFaultUnit(t)
		enqueueFault(t, a, event.Event{
			Kind: event.KindRetry,
			Fault: &event.Fault{
				Act:      true,
				RateType: prefix + body,
				Text:     "rejected",
			},
		})
		holds := rec.holdDetails()
		if len(holds) != 1 {
			t.Fatalf("holds = %#v, want one", holds)
		}
		if strings.Contains(holds[0], prefix) || strings.Contains(holds[0], body) {
			t.Fatalf("hold %q still has the token", holds[0])
		}
	})
}

func TestFaultTap(t *testing.T) {
	var mu sync.Mutex
	var calls int
	h := newHarness(t, func(c *Config) {
		c.Engine = "claude"
		c.faultTimer = func(time.Duration) (<-chan time.Time, func()) {
			mu.Lock()
			calls++
			mu.Unlock()
			return make(chan time.Time), func() {}
		}
	})
	h.start(t)
	h.fake(0).emit(event.Event{
		Kind: event.KindRetry,
		Fault: &event.Fault{
			Act:      true,
			RateType: "five_hour",
			Text:     "rejected",
		},
	})
	eventually(t, "blocked quota row", func() bool {
		n := 0
		for _, row := range h.poster.statuses() {
			if strings.HasPrefix(row, "blocked quota: claude five_hour:") {
				n++
			}
		}
		return n == 1
	})
	if got := h.fake(0).sentTexts(); len(got) != 0 {
		t.Fatalf("sent = %#v, want none", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 0 {
		t.Fatalf("faultTimer calls = %d, want 0", calls)
	}
}

func emitFiveHour(h *supHarness) {
	h.fake(0).emit(event.Event{
		Kind: event.KindRetry,
		Fault: &event.Fault{
			Act:      true,
			RateType: "five_hour",
			Text:     "rejected",
		},
	})
}

func waitFiveHour(t *testing.T, h *supHarness) {
	t.Helper()
	eventually(t, "blocked quota row", func() bool {
		return strings.HasPrefix(h.newestStatus(), "blocked quota: claude five_hour:")
	})
}

func TestFaultDeliver(t *testing.T) {
	x := startDeliver(t, nil)
	emitFiveHour(x.h)
	waitFiveHour(t, x.h)
	x.unread(0, 5_000)
	x.at(DefaultUnread)
	x.fire()
	if slices.Contains(x.h.fake(0).sentTexts(), supctl.InboxLine) {
		t.Fatalf("sent %#v, want no inbox line under the quota hold", x.h.fake(0).sentTexts())
	}
	if !strings.HasPrefix(x.h.newestStatus(), "blocked quota: claude five_hour:") {
		t.Fatalf("newest status = %q, want the quota row to remain", x.h.newestStatus())
	}
	for _, row := range x.h.rows(t, "error") {
		text, _ := row["text"].(string)
		if strings.HasPrefix(text, "deliver:") {
			t.Fatalf("error row %q", text)
		}
	}
	x.h.ok(t, Request{Verb: "send", Text: "hold"})
	if got := x.h.fake(0).sentTexts(); !slices.Equal(got, []string{"hold"}) {
		t.Fatalf("sent = %#v, want [hold]", got)
	}
	if got := x.h.newestStatus(); got != "working sup: resumed" {
		t.Fatalf("newest status = %q, want working sup: resumed", got)
	}
	x.fire()
	if !slices.Contains(x.h.fake(0).sentTexts(), supctl.InboxLine) {
		t.Fatalf("sent = %#v, want the inbox line once the hold is cleared", x.h.fake(0).sentTexts())
	}
}

func TestFaultOriginChild(t *testing.T) {
	h := newHarness(t, func(c *Config) {
		c.Engine = "claude"
		c.Proc = descendantTable()
	})
	h.start(t)
	emitFiveHour(h)
	waitFiveHour(t, h)
	if rep := h.ok(t, Request{Verb: "send", Text: "hold"}); rep.Origin != "child" {
		t.Fatalf("origin = %q, want child", rep.Origin)
	}
	if slices.Contains(h.fake(0).sentTexts(), "hold") {
		t.Fatalf("sent %#v, want no hold text while the quota hold is set", h.fake(0).sentTexts())
	}
	if !strings.HasPrefix(h.newestStatus(), "blocked quota:") {
		t.Fatalf("newest status = %q, want the quota hold to remain", h.newestStatus())
	}
}

func TestFaultPlaceErrorDuringHold(t *testing.T) {
	ready := make(chan *server, 1)
	testServer = func(s *server) { ready <- s }
	t.Cleanup(func() { testServer = nil })
	h := newHarness(t, func(c *Config) {
		c.Engine = "claude"
	})
	h.start(t)
	var srv *server
	select {
	case srv = <-ready:
	default:
		t.Fatal("server was not constructed")
	}
	emitFiveHour(h)
	waitFiveHour(t, h)
	const prompt = "start-changed-prompt"
	rep := srv.send(Request{Text: prompt}, peer.Placement{
		Err:        errors.New("start changed"),
		Descendant: false,
	})
	if rep.OK || !strings.Contains(rep.Error, "quota or auth hold") {
		t.Fatalf("reply = %+v, want a quota or auth refusal", rep)
	}
	if slices.Contains(h.fake(0).sentTexts(), prompt) {
		t.Fatalf("sent %#v, want no place-error prompt", h.fake(0).sentTexts())
	}
}

// faultClock is the harness timer factory. Each call records the duration and
// the unbuffered channel it returned.
type faultClock struct {
	mu    sync.Mutex
	durs  []time.Duration
	chans []chan time.Time
}

func (c *faultClock) factory(d time.Duration) (<-chan time.Time, func()) {
	ch := make(chan time.Time)
	c.mu.Lock()
	c.durs = append(c.durs, d)
	c.chans = append(c.chans, ch)
	c.mu.Unlock()
	return ch, func() {}
}

func (c *faultClock) durations() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]time.Duration(nil), c.durs...)
}

func (c *faultClock) calls() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.durs)
}

func (c *faultClock) ch(i int) chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.chans[i]
}

// faultHarness is a running supervisor whose fault timer is faultClock.
// The actor is the one Serve constructed.
type faultHarness struct {
	h     *supHarness
	actor *faultActor
	clock *faultClock
}

func startFaultHarness(t *testing.T) *faultHarness {
	t.Helper()
	clock := &faultClock{}
	ready := make(chan *faultActor, 1)
	testFault = func(a *faultActor) { ready <- a }
	t.Cleanup(func() { testFault = nil })
	h := newHarness(t, func(c *Config) {
		c.Engine = "claude"
		c.faultTimer = clock.factory
	})
	h.start(t)
	var actor *faultActor
	select {
	case actor = <-ready:
	default:
		t.Fatal("fault actor was not constructed")
	}
	fx := &faultHarness{h: h, actor: actor, clock: clock}
	eventually(t, "init handled", func() bool { return fx.settled(1) })
	return fx
}

// settled reports that the engine channel and the actor queue are empty and
// at least n events have been handled. Call it only from eventually.
func (fx *faultHarness) settled(n int) bool {
	if len(fx.h.fake(0).events) != 0 {
		return false
	}
	fx.actor.mu.Lock()
	defer fx.actor.mu.Unlock()
	return fx.actor.handled >= n && len(fx.actor.q) == 0
}

// cover emits ev and waits until that event has been handled. The actor is
// idle on entry, so the next handledCount is this event.
func (fx *faultHarness) cover(t *testing.T, ev event.Event) {
	t.Helper()
	before := fx.actor.handledCount()
	fx.h.fake(0).emit(ev)
	eventually(t, "handled "+string(ev.Kind), func() bool {
		return fx.settled(before + 1)
	})
}

func assertNoQuotaAuth(t *testing.T, h *supHarness) {
	t.Helper()
	for _, row := range h.poster.statuses() {
		if strings.HasPrefix(row, "blocked quota:") || strings.HasPrefix(row, "blocked auth:") {
			t.Fatalf("status %q", row)
		}
	}
}

func assertContinueOnly(t *testing.T, h *supHarness) {
	t.Helper()
	if got := h.fake(0).sentTexts(); !slices.Equal(got, []string{wantContinue}) {
		t.Fatalf("sent = %#v, want [%q]", got, wantContinue)
	}
}

func (fx *faultHarness) armRetry(t *testing.T) {
	t.Helper()
	before := fx.actor.handledCount()
	fx.h.fake(0).emit(retry429(2*time.Second, time.Time{}))
	fx.h.fake(0).emit(boomEnd(true))
	eventually(t, "retry armed for 2s", func() bool {
		durs := fx.clock.durations()
		return len(durs) == 1 && durs[0] == 2*time.Second && fx.settled(before+2)
	})
}

func (fx *faultHarness) fireContinue(t *testing.T) {
	t.Helper()
	// The continue send emits TurnStart, text, and a successful TurnEnd, and
	// handledCount moves only after that send returns. Those three follow the fire.
	snap := fx.actor.handledCount()
	select {
	case fx.clock.ch(0) <- time.Time{}:
	case <-time.After(2 * time.Second):
		t.Fatal("timer send blocked")
	}
	eventually(t, "continue sent", func() bool {
		if !slices.Equal(fx.h.fake(0).sentTexts(), []string{wantContinue}) {
			return false
		}
		return fx.settled(snap + 4)
	})
}

func TestFaultRetry(t *testing.T) {
	fx := startFaultHarness(t)
	fx.armRetry(t)
	fx.fireContinue(t)
	assertContinueOnly(t, fx.h)
	assertNoQuotaAuth(t, fx.h)
	fx.cover(t, boomEnd(true))
	if n := fx.clock.calls(); n != 1 {
		t.Fatalf("factory calls = %d, want 1", n)
	}
	assertContinueOnly(t, fx.h)
	assertNoQuotaAuth(t, fx.h)
}

func TestFaultSuccessDropsRetry(t *testing.T) {
	fx := startFaultHarness(t)
	fx.cover(t, retry429(2*time.Second, time.Time{}))
	fx.cover(t, event.Event{Kind: event.KindTurnEnd, IsError: false})
	if n := fx.clock.calls(); n != 0 {
		t.Fatalf("factory calls = %d, want 0", n)
	}
	if got := fx.h.fake(0).sentTexts(); len(got) != 0 {
		t.Fatalf("sent = %#v, want none", got)
	}
	assertNoQuotaAuth(t, fx.h)
}

func (fx *faultHarness) waitQuota(t *testing.T) {
	t.Helper()
	before := fx.actor.handledCount()
	fx.h.fake(0).emit(event.Event{
		Kind: event.KindRetry,
		Fault: &event.Fault{
			Act:      true,
			RateType: "five_hour",
			Text:     "rejected",
		},
	})
	eventually(t, "blocked quota row", func() bool {
		found := false
		for _, row := range fx.h.poster.statuses() {
			if strings.HasPrefix(row, "blocked quota: claude five_hour:") {
				found = true
			}
		}
		return found && fx.settled(before+1)
	})
}

func TestFaultRateLimitCancels(t *testing.T) {
	fx := startFaultHarness(t)
	fx.armRetry(t)
	fx.waitQuota(t)
	if n := fx.clock.calls(); n != 1 {
		t.Fatalf("factory calls = %d, want 1", n)
	}
	if got := fx.h.fake(0).sentTexts(); len(got) != 0 {
		t.Fatalf("sent = %#v, want none", got)
	}
}

func TestFaultResume(t *testing.T) {
	fx := startFaultHarness(t)
	fx.waitQuota(t)
	if n := fx.clock.calls(); n != 0 {
		t.Fatalf("factory calls = %d, want 0", n)
	}
	if got := fx.h.fake(0).sentTexts(); len(got) != 0 {
		t.Fatalf("sent = %#v, want none", got)
	}
	fx.cover(t, boomEnd(true))
	if n := fx.clock.calls(); n != 0 {
		t.Fatalf("factory calls = %d, want 0", n)
	}
	if got := fx.h.fake(0).sentTexts(); len(got) != 0 {
		t.Fatalf("sent = %#v, want none", got)
	}
	fx.h.fake(0).emit(event.Event{Kind: event.KindTurnEnd, IsError: false})
	eventually(t, "resumed", func() bool {
		return fx.h.newestStatus() == "working sup: resumed"
	})
}

const denyBreakText = "permission: grok denied 3 tool calls in a row; turn cancelled"

func TestDenyBreakHold(t *testing.T) {
	h := startHarness(t, func(c *Config) { c.Policy = escalateAll })
	h.ok(t, Request{Verb: "send", Text: "ask"})
	eventually(t, "pending", func() bool { return len(h.call(t, Request{Verb: "status"}).Pending) == 1 })
	h.fake(0).emit(event.Event{Kind: event.KindBlocked, Text: denyBreakText})
	eventually(t, "deny_break hold", func() bool { return h.newestStatus() == "blocked "+denyBreakText })
	if rows := h.rows(t, "deny_break"); len(rows) != 1 || rows[0]["text"] != denyBreakText {
		t.Fatalf("deny_break rows = %v", rows)
	}
	rows := h.rows(t, "expired")
	if len(rows) != 1 || rows[0]["reason"] != ReasonDenyBreak {
		t.Fatalf("expired rows = %v, want one with reason %q", rows, ReasonDenyBreak)
	}
	h.ok(t, Request{Verb: "send", Text: "continue"})
	eventually(t, "hold cleared", func() bool { return h.newestStatus() == "working sup: resumed" })
}

func TestDenyBreakHoldSurvivesDescendantSend(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.Proc = descendantTable() })
	h.start(t)
	h.fake(0).emit(event.Event{Kind: event.KindBlocked, Text: denyBreakText})
	eventually(t, "deny_break hold", func() bool { return h.newestStatus() == "blocked "+denyBreakText })
	rep := h.ok(t, Request{Verb: "send", Text: "unblock"})
	if rep.Origin != "child" || rep.Delivered != "" {
		t.Fatalf("descendant send = %+v, want OK origin child, nothing delivered", rep)
	}
	if got := h.fake(0).sentTexts(); len(got) != 0 {
		t.Fatalf("sent = %#v, want none", got)
	}
	if got := h.newestStatus(); got != "blocked "+denyBreakText {
		t.Fatalf("newest status = %q, want the hold to remain", got)
	}
}

func TestDenyBreakKeepsQuotaHold(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.Engine = "claude" })
	h.start(t)
	emitFiveHour(h)
	waitFiveHour(t, h)
	h.fake(0).emit(event.Event{Kind: event.KindBlocked, Text: denyBreakText})
	eventually(t, "deny_break row", func() bool { return len(h.rows(t, "deny_break")) == 1 })
	if got := h.newestStatus(); !strings.HasPrefix(got, "blocked quota: claude five_hour:") {
		t.Fatalf("newest status = %q, want the quota hold to remain", got)
	}
}

func quotaReject(reset time.Time) event.Event {
	return event.Event{Kind: event.KindRetry, Fault: &event.Fault{
		Act: true, RateType: "five_hour", Text: "rejected", Reset: reset,
	}}
}

func TestFaultQuotaReset(t *testing.T) {
	t.Run("known reset arms one timer past it", func(t *testing.T) {
		a, rec := newFaultUnit(t)
		enqueueFault(t, a, quotaReject(faultNow.Add(time.Hour)))
		if durs := rec.durations(); len(durs) != 1 || durs[0] != time.Hour+quotaResetSlack {
			t.Fatalf("durations = %v, want [%s]", durs, time.Hour+quotaResetSlack)
		}
		if a.retryArmed() {
			t.Fatal("reset timer reported as a retry")
		}
		waitFaultFire(t, a, rec.timerCh(0))
		if rec.clearCount() != 1 || !slices.Equal(rec.sentTexts(), []string{wantContinue}) {
			t.Fatalf("clears = %d sent = %#v, want 1 and [%q]", rec.clearCount(), rec.sentTexts(), wantContinue)
		}
	})

	t.Run("a paused worker keeps its hold", func(t *testing.T) {
		a, rec := newFaultUnit(t)
		enqueueFault(t, a, quotaReject(faultNow.Add(time.Hour)))
		rec.mu.Lock()
		rec.sendErr = errors.New("not running")
		rec.mu.Unlock()
		waitFaultFire(t, a, rec.timerCh(0))
		if rec.clearCount() != 0 || rec.current() == "" {
			t.Fatalf("clears = %d hold = %q, want the quota hold kept", rec.clearCount(), rec.current())
		}
	})

	t.Run("no reset arms nothing", func(t *testing.T) {
		a, rec := newFaultUnit(t)
		enqueueFault(t, a, quotaReject(time.Time{}))
		if len(rec.holdDetails()) != 1 || len(rec.durations()) != 0 {
			t.Fatalf("holds = %v durations = %v, want one hold and no timer", rec.holdDetails(), rec.durations())
		}
	})

	t.Run("another hold at fire is left alone", func(t *testing.T) {
		a, rec := newFaultUnit(t)
		enqueueFault(t, a, quotaReject(faultNow.Add(time.Hour)))
		rec.setDetail("takeover: s1 since now")
		waitFaultFire(t, a, rec.timerCh(0))
		if rec.clearCount() != 0 || len(rec.sentTexts()) != 0 {
			t.Fatalf("clears = %d sent = %#v, want none", rec.clearCount(), rec.sentTexts())
		}
	})

	t.Run("a successful turn cancels it", func(t *testing.T) {
		a, rec := newFaultUnit(t)
		enqueueFault(t, a, quotaReject(faultNow.Add(time.Hour)))
		ch := rec.timerCh(0)
		enqueueFault(t, a, boomEnd(false))
		if rec.clearCount() != 1 {
			t.Fatalf("clears = %d, want the turn end's 1", rec.clearCount())
		}
		// A fire that still wins the race carries a stale generation.
		timerIdle(ch)
		time.Sleep(20 * time.Millisecond)
		if len(rec.sentTexts()) != 0 || rec.clearCount() != 1 {
			t.Fatalf("sent = %#v clears = %d, want none after the turn end's clear", rec.sentTexts(), rec.clearCount())
		}
	})
}
