package sup

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/sup/event"
)

// idleHarness is a claude-shaped lead (Send emits no TurnStart) whose idle
// timer is a faultClock; srv is the server Serve built.
type idleHarness struct {
	h     *supHarness
	srv   *server
	clock *faultClock
}

func startIdleHarness(t *testing.T) *idleHarness {
	t.Helper()
	clock := &faultClock{}
	ready := make(chan *server, 1)
	testServer = func(s *server) { ready <- s }
	t.Cleanup(func() { testServer = nil })
	h := newHarness(t, func(c *Config) {
		c.Engine = "claude"
		c.Policy = escalateAll
		c.idleTimer = clock.factory
		inner := c.Factory
		c.Factory = func(o event.Options) (event.Engine, error) {
			e, err := inner(o)
			if f, ok := e.(*fakeEngine); ok {
				f.noTurnStart = true
			}
			return e, err
		}
	})
	h.start(t)
	return &idleHarness{h: h, srv: <-ready, clock: clock}
}

// turn sends text from the cli and waits until its turn has ended and armed
// the idle timer.
func (ih *idleHarness) turn(t *testing.T, text string) {
	t.Helper()
	before := ih.clock.calls()
	ih.h.ok(t, Request{Verb: "send", Text: text})
	ih.waitArmed(t, before+1)
}

// waitArmed waits for n timer arms and for the run to read idle.
func (ih *idleHarness) waitArmed(t *testing.T, n int) {
	t.Helper()
	eventually(t, "idle timer armed", func() bool {
		return ih.clock.calls() >= n && ih.h.call(t, Request{Verb: "status"}).Turn == "idle"
	})
}

// fire fires the newest arm, the only one whose goroutine still listens.
func (ih *idleHarness) fire(t *testing.T) {
	t.Helper()
	select {
	case ih.clock.ch(ih.clock.calls() - 1) <- time.Time{}:
	case <-time.After(2 * time.Second):
		t.Fatal("idle timer send blocked")
	}
}

func (ih *idleHarness) idleSends() int {
	n := 0
	for _, s := range ih.h.fake(0).sentTexts() {
		if s == idleLine {
			n++
		}
	}
	return n
}

// continueOnce fires the idle timer and waits for the n-th idleLine and the
// re-arms that follow it: the echo turn's end and the post-send arm.
func (ih *idleHarness) continueOnce(t *testing.T, n int) {
	t.Helper()
	before := ih.clock.calls()
	ih.fire(t)
	eventually(t, "idle continue sent", func() bool { return ih.idleSends() == n })
	ih.waitArmed(t, before+2)
}

func TestIdleLeadGetsOneContinue(t *testing.T) {
	ih := startIdleHarness(t)
	ih.turn(t, "hi")
	if d := ih.clock.durations(); d[0] != DefaultIdleAfter {
		t.Fatalf("idle timer = %s, want %s", d[0], DefaultIdleAfter)
	}
	ih.continueOnce(t, 1)
	time.Sleep(50 * time.Millisecond)
	if n := ih.idleSends(); n != 1 {
		t.Fatalf("idle continues = %d, want exactly 1", n)
	}
	if rows := ih.h.rows(t, "idle_continue"); len(rows) != 1 {
		t.Fatalf("idle_continue rows = %v, want 1", rows)
	}
	for _, r := range ih.h.poster.statuses() {
		if strings.HasPrefix(r, "blocked ") {
			t.Fatalf("status %q after one continue", r)
		}
	}
}

func TestIdleLeadEscalatesAfterContinues(t *testing.T) {
	ih := startIdleHarness(t)
	ih.turn(t, "hi")
	ih.continueOnce(t, 1)
	ih.continueOnce(t, 2)
	ih.fire(t)
	eventually(t, "quiet: hold posted", func() bool {
		return strings.HasPrefix(ih.h.newestStatus(), "blocked quiet: lead idle with no terminal status after 2 auto-continues")
	})
	if n := ih.idleSends(); n != 2 {
		t.Fatalf("idle continues = %d, want 2", n)
	}
	if rows := ih.h.rows(t, "idle_escalate"); len(rows) != 1 {
		t.Fatalf("idle_escalate rows = %v, want 1", rows)
	}

	// A send from outside the worker lifts the hold with no TurnStart in the
	// stream, and the notifier posts the next request again.
	ih.h.ok(t, Request{Verb: "send", Text: "go on"})
	eventually(t, "quiet: hold released", func() bool { return ih.h.newestStatus() == "working sup: resumed" })
	ih.h.ok(t, Request{Verb: "send", Text: "ask"})
	eventually(t, "permission row posted", func() bool {
		return strings.HasPrefix(ih.h.newestStatus(), "blocked permission: Bash")
	})
}

// A lead that resumes by any other route (an engine-started turn, a send from
// its own tree) drops the hold before it posts its own status.
func TestIdleQuietLiftsOnResume(t *testing.T) {
	ih := startIdleHarness(t)
	ih.turn(t, "hi")
	ih.continueOnce(t, 1)
	ih.continueOnce(t, 2)
	ih.fire(t)
	eventually(t, "quiet: hold posted", func() bool { return strings.HasPrefix(ih.h.newestStatus(), "blocked quiet:") })
	ih.h.fake(0).emit(event.Event{Kind: event.KindText, Text: "back at it"})
	eventually(t, "quiet: hold released", func() bool { return ih.h.newestStatus() == "working sup: resumed" })
	before := ih.clock.calls()
	ih.h.fake(0).emit(event.Event{Kind: event.KindTurnEnd})
	ih.waitArmed(t, before+1)
	ih.continueOnce(t, 3)
}

func TestIdleOutsideSendResetsCount(t *testing.T) {
	ih := startIdleHarness(t)
	ih.turn(t, "hi")
	ih.continueOnce(t, 1)
	ih.continueOnce(t, 2)
	ih.turn(t, "direction")
	ih.continueOnce(t, 3)
}

func TestIdleLeftAlone(t *testing.T) {
	for name, setup := range map[string]func(t *testing.T, ih *idleHarness){
		"pr_open":     func(_ *testing.T, ih *idleHarness) { ih.h.poster.workerPosts("pr_open", "") },
		"done":        func(_ *testing.T, ih *idleHarness) { ih.h.poster.workerPosts("done", "") },
		"failed":      func(_ *testing.T, ih *idleHarness) { ih.h.poster.workerPosts("failed", "") },
		"own blocked": func(_ *testing.T, ih *idleHarness) { ih.h.poster.workerPosts("blocked", "") },
		"crew await": func(t *testing.T, ih *idleHarness) {
			ih.h.ok(t, Request{Verb: "send", Text: "hold"})
			ih.h.fake(0).emit(event.Event{Kind: event.KindToolStart, ToolUseID: "t1", Tool: "Bash",
				Detail: event.Detail{Kind: "bash", Command: `crew await "$CREW_WORKER_ID" --from dispatcher`}})
			eventually(t, "await open", func() bool { return ih.h.call(t, Request{Verb: "status"}).Awaiting })
		},
		"quota hold": func(_ *testing.T, ih *idleHarness) {
			ih.srv.notify.setHold(ih.srv.childCtx, "quota: claude five_hour: rejected", "", false)
		},
	} {
		t.Run(name, func(t *testing.T) {
			ih := startIdleHarness(t)
			ih.turn(t, "hi")
			setup(t, ih)
			before := slices.Clone(ih.h.poster.statuses())
			ih.srv.idleFire()
			if n := ih.idleSends(); n != 0 {
				t.Fatalf("idle continues = %d, want none", n)
			}
			if got := ih.h.poster.statuses(); !slices.Equal(got, before) {
				t.Fatalf("statuses = %q, want unchanged %q", got, before)
			}
			if rows := ih.h.rows(t, "idle_continue"); len(rows) != 0 {
				t.Fatalf("idle_continue rows = %v", rows)
			}
		})
	}
}

func TestIdleWatchdogBlockedStillContinues(t *testing.T) {
	ih := startIdleHarness(t)
	ih.turn(t, "hi")
	ih.h.poster.workerPosts("blocked", "watchdog")
	ih.continueOnce(t, 1)
}

// A quota hold whose window reset is known lifts itself at the reset and
// sends the continue line.
func TestQuotaHoldClearsAtReset(t *testing.T) {
	fx := startFaultHarness(t)
	reset := time.Now().Add(time.Hour)
	fx.cover(t, event.Event{Kind: event.KindRetry, Fault: &event.Fault{
		Act: true, RateType: "five_hour", Text: "rejected", Reset: reset,
	}})
	fx.cover(t, event.Event{Kind: event.KindTurnEnd, IsError: true, Text: "rejected"})
	eventually(t, "quota hold posted", func() bool {
		return strings.HasPrefix(fx.h.newestStatus(), "blocked quota: claude five_hour: rejected")
	})
	durs := fx.clock.durations()
	if len(durs) != 1 || durs[0] < 59*time.Minute+quotaResetSlack || durs[0] > time.Hour+quotaResetSlack {
		t.Fatalf("reset timer = %v, want ~1h + %s", durs, quotaResetSlack)
	}
	select {
	case fx.clock.ch(0) <- time.Time{}:
	case <-time.After(2 * time.Second):
		t.Fatal("reset timer send blocked")
	}
	eventually(t, "hold lifted and continue sent", func() bool {
		return slices.Contains(fx.h.fake(0).sentTexts(), wantContinue) &&
			slices.Contains(fx.h.poster.statuses(), "working sup: resumed")
	})
}

// TestIdleArmedAfterTakeoverResume: a lead handed back between turns starts
// no turn of its own, so the resume arms the idle timer.
func TestIdleArmedAfterTakeoverResume(t *testing.T) {
	ih := startIdleHarness(t)
	ih.turn(t, "hi")
	tok := ih.h.ok(t, Request{Verb: "pause", Takeover: true, InPlace: true, Idle: true, Window: "s:w"}).Token
	before := ih.clock.calls()
	ih.h.ok(t, Request{Verb: "resume", AfterTakeover: tok})
	eventually(t, "idle timer armed by the resume", func() bool { return ih.clock.calls() == before+1 })
	ih.fire(t)
	eventually(t, "idle continue sent to the resumed child", func() bool {
		return slices.Contains(ih.h.fake(1).sentTexts(), idleLine)
	})
}

// TestIdleNotArmedByPlainResume: only a take-over's hand-back arms it.
func TestIdleNotArmedByPlainResume(t *testing.T) {
	ih := startIdleHarness(t)
	ih.turn(t, "hi")
	ih.h.ok(t, Request{Verb: "pause"})
	before := ih.clock.calls()
	ih.h.ok(t, Request{Verb: "resume"})
	time.Sleep(50 * time.Millisecond)
	if n := ih.clock.calls(); n != before {
		t.Fatalf("idle timer arms = %d, want %d", n, before)
	}
}
