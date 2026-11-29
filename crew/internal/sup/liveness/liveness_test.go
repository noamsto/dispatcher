package liveness

import (
	"sync"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/sup/event"
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func TestMonitor(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1000, 0)}
	m := &Monitor{Clock: clk.Now, Silence: 10 * time.Second}

	want := func(s Status) {
		t.Helper()
		if got := m.Status(); got != s {
			t.Fatalf("status = %s, want %s", got, s)
		}
	}
	want(StatusIdle)
	clk.Advance(time.Hour)
	want(StatusIdle) // no open turn: silence is not staleness

	m.Observe(event.Event{Kind: event.KindTurnStart})
	want(StatusActive)
	clk.Advance(9 * time.Second)
	want(StatusActive)
	m.Observe(event.Event{Kind: event.KindText}) // activity resets the window
	clk.Advance(9 * time.Second)
	want(StatusActive)
	clk.Advance(time.Second)
	want(StatusStale)

	m.Observe(event.Event{Kind: event.KindTurnEnd})
	want(StatusIdle)

	m.Begin()
	clk.Advance(10 * time.Second)
	want(StatusStale)

	m.Observe(event.Event{Kind: event.KindExit})
	want(StatusExited)
}

func TestMonitorZeroSilenceNeverStale(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1, 0)}
	m := &Monitor{Clock: clk.Now}
	m.Begin()
	clk.Advance(24 * time.Hour)
	if got := m.Status(); got != StatusActive {
		t.Fatalf("status = %s, want active", got)
	}
}

func TestOpenToolNeverStale(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1000, 0)}
	m := &Monitor{Clock: clk.Now, Silence: 10 * time.Second}
	m.Observe(event.Event{Kind: event.KindTurnStart})
	m.Observe(event.Event{Kind: event.KindToolStart, ToolUseID: "a"})
	m.Observe(event.Event{Kind: event.KindToolStart, ToolUseID: "b"})
	clk.Advance(time.Hour)
	if got := m.Status(); got != StatusActive {
		t.Fatalf("open tool: status = %s, want active", got)
	}
	m.Observe(event.Event{Kind: event.KindToolResult, ToolUseID: "a"})
	clk.Advance(time.Hour)
	if got := m.Status(); got != StatusActive {
		t.Fatalf("one tool still open: status = %s, want active", got)
	}
	m.Observe(event.Event{Kind: event.KindToolResult, ToolUseID: "b"})
	clk.Advance(10 * time.Second)
	if got := m.Status(); got != StatusStale {
		t.Fatalf("all tools closed: status = %s, want stale", got)
	}
}

func TestPendingNeverStale(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1000, 0)}
	m := &Monitor{Clock: clk.Now, Silence: 10 * time.Second}
	m.Observe(event.Event{Kind: event.KindTurnStart})
	m.SetPending(1)
	clk.Advance(time.Hour)
	if got := m.Status(); got != StatusActive {
		t.Fatalf("pending: status = %s, want active", got)
	}
	m.SetPending(0)
	clk.Advance(10 * time.Second)
	if got := m.Status(); got != StatusStale {
		t.Fatalf("pending cleared: status = %s, want stale", got)
	}
}

func TestTurnEndClearsOpenTools(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1000, 0)}
	m := &Monitor{Clock: clk.Now, Silence: 10 * time.Second}
	m.Observe(event.Event{Kind: event.KindTurnStart})
	m.Observe(event.Event{Kind: event.KindToolStart, ToolUseID: "a"})
	m.Observe(event.Event{Kind: event.KindTurnEnd})
	m.Begin()
	clk.Advance(10 * time.Second)
	if got := m.Status(); got != StatusStale {
		t.Fatalf("status = %s, want stale", got)
	}
}
