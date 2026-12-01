package rate

import (
	"os"
	"testing"
)

const (
	minuteMs = int64(60 * 1000)
	hourMs   = int64(60 * minuteMs)
)

// TestSweepSubtractsLongDeadGap: a 4.6 h host-off gap with no bus event and
// no transcript activity between the endpoints leaves no billable wall clock.
func TestSweepSubtractsLongDeadGap(t *testing.T) {
	a := newAdvisorSweep(t)
	t0 := int64(1000)
	end := t0 + 46*hourMs/10 // 4.6 h
	a.dispatchSession("b", t0, "claude", "sid-1")
	a.status("worker:b", end, "done")
	a.transcript("sid-1",
		claudeAssistant("m1", stamp(t0), 0, 0, 0, 0),
		claudeAssistant("m2", stamp(end), 0, 0, 0, 0),
	)
	a.sweep()

	row := a.row("b")
	if got := advNum(t, row, "wall_clock_raw_ms"); got != 16560000 {
		t.Errorf("wall_clock_raw_ms = %v, want 16560000", got)
	}
	if got := advNum(t, row, "dead_gap_ms"); got != 16560000 {
		t.Errorf("dead_gap_ms = %v, want 16560000", got)
	}
	if got := advNum(t, row, "wall_clock_ms"); got != 0 {
		t.Errorf("wall_clock_ms = %v, want 0", got)
	}
	if got := advNum(t, row, "cost_proxy"); got != 0 {
		t.Errorf("cost_proxy = %v, want 0", got)
	}
}

func TestSweepKeepsShortGap(t *testing.T) {
	a := newAdvisorSweep(t)
	t0 := int64(1000)
	end := t0 + 29*minuteMs
	a.dispatchSession("b", t0, "claude", "sid-1")
	a.status("worker:b", end, "done")
	a.transcript("sid-1",
		claudeAssistant("m1", stamp(t0), 0, 0, 0, 0),
		claudeAssistant("m2", stamp(end), 0, 0, 0, 0),
	)
	a.sweep()

	row := a.row("b")
	if got := advNum(t, row, "dead_gap_ms"); got != 0 {
		t.Errorf("dead_gap_ms = %v, want 0", got)
	}
	if got := advNum(t, row, "wall_clock_ms"); got != 1740000 {
		t.Errorf("wall_clock_ms = %v, want 1740000", got)
	}
	if got := advNum(t, row, "cost_proxy"); got != 3480000 {
		t.Errorf("cost_proxy = %v, want 3480000", got)
	}
}

// TestSweepKeepsGapWithTranscriptActivity: a 40 min span is not dead when a
// transcript line splits it into two 20 min segments.
func TestSweepKeepsGapWithTranscriptActivity(t *testing.T) {
	a := newAdvisorSweep(t)
	t0 := int64(1000)
	mid := t0 + 20*minuteMs
	end := t0 + 40*minuteMs
	a.dispatchSession("b", t0, "claude", "sid-1")
	a.status("worker:b", end, "done")
	a.transcript("sid-1",
		claudeAssistant("m1", stamp(t0), 0, 0, 0, 0),
		claudeAssistant("m2", stamp(mid), 0, 0, 0, 0),
		claudeAssistant("m3", stamp(end), 0, 0, 0, 0),
	)
	a.sweep()

	row := a.row("b")
	if got := advNum(t, row, "dead_gap_ms"); got != 0 {
		t.Errorf("dead_gap_ms = %v, want 0", got)
	}
	if got, want := advNum(t, row, "wall_clock_ms"), advNum(t, row, "wall_clock_raw_ms"); got != want {
		t.Errorf("wall_clock_ms = %v, want raw %v", got, want)
	}
}

// TestSweepKeepsGapWithBusActivity: the same 40 min span with a working status
// inside. The status row carries no top-level branch, so the run's activity set
// must derive it from `from` the way records.jq's $byb does.
func TestSweepKeepsGapWithBusActivity(t *testing.T) {
	a := newAdvisorSweep(t)
	t0 := int64(1000)
	mid := t0 + 20*minuteMs
	end := t0 + 40*minuteMs
	a.dispatchSession("b", t0, "claude", "sid-1")
	a.status("worker:b#s1", mid, "working")
	a.status("worker:b", end, "done")
	a.transcript("sid-1",
		claudeAssistant("m1", stamp(t0), 0, 0, 0, 0),
		claudeAssistant("m2", stamp(end), 0, 0, 0, 0),
	)
	a.sweep()

	row := a.row("b")
	if got := advNum(t, row, "dead_gap_ms"); got != 0 {
		t.Errorf("dead_gap_ms = %v, want 0", got)
	}
	if got, want := advNum(t, row, "wall_clock_ms"), advNum(t, row, "wall_clock_raw_ms"); got != want {
		t.Errorf("wall_clock_ms = %v, want raw %v", got, want)
	}
}

// TestSweepKeepsGapWhenTranscriptVanishes: once a sweep measured a run's gap,
// removing the transcript must not revert wall_clock_ms/cost_proxy to the raw
// base and re-bill the gap.
func TestSweepKeepsGapWhenTranscriptVanishes(t *testing.T) {
	a := newAdvisorSweep(t)
	t0 := int64(1000)
	end := t0 + 46*hourMs/10 // 4.6 h
	a.dispatchSession("b", t0, "claude", "sid-1")
	a.status("worker:b", end, "done")
	p := a.transcript("sid-1",
		claudeAssistant("m1", stamp(t0), 100, 20, 30, 40),
		claudeAssistant("m2", stamp(end-hourMs), 1, 2, 3, 4),
	)
	a.sweep()
	want := a.row("b")
	if advNum(t, want, "dead_gap_ms") == 0 {
		t.Fatalf("setup: dead_gap_ms = 0, want the measured gap")
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	before := len(a.rows())
	a.sweep()
	if after := len(a.rows()); after != before {
		t.Errorf("sweep appended %d rows after the transcript vanished", after-before)
	}
	got := a.row("b")
	for _, k := range []string{"wall_clock_ms", "dead_gap_ms", "cost_proxy"} {
		if got[k] != want[k] {
			t.Errorf("%s = %v, want %v carried from the measured sweep", k, got[k], want[k])
		}
	}
	requireTokens(t, got, map[string]float64{
		"token_input": 101, "token_output": 22, "token_cache_read": 33, "token_cache_write": 44,
	})
}

// TestSweepTornTranscriptIsUnknown: a torn (invalid-JSON) line makes the whole
// read unknown, so the token totals stay absent and no dead gap is invented.
func TestSweepTornTranscriptIsUnknown(t *testing.T) {
	a := newAdvisorSweep(t)
	t0 := int64(1000)
	end := t0 + 46*hourMs/10
	a.dispatchSession("b", t0, "claude", "sid-1")
	a.status("worker:b", end, "done")
	a.transcript("sid-1",
		claudeAssistant("m1", stamp(t0), 100, 20, 30, 40),
		`{"type":"assistant","timestamp":"`+stamp(end)+`"`, // truncated
	)
	a.sweep()

	row := a.row("b")
	requireNoTokens(t, row)
	if got := advNum(t, row, "dead_gap_ms"); got != 0 {
		t.Errorf("dead_gap_ms = %v, want 0 (unknown transcript invents no gap)", got)
	}
}

// TestSweepNoSubtractionWhenTranscriptMissing: activity is unknown, so the
// conservative rule keeps the raw wall clock and never invents a dead gap.
func TestSweepNoSubtractionWhenTranscriptMissing(t *testing.T) {
	a := newAdvisorSweep(t)
	t0 := int64(1000)
	end := t0 + 46*hourMs/10
	a.dispatchSession("b", t0, "claude", "sid-1")
	a.status("worker:b", end, "done")
	a.sweep()

	row := a.row("b")
	if got := advNum(t, row, "dead_gap_ms"); got != 0 {
		t.Errorf("dead_gap_ms = %v, want 0", got)
	}
	if got := advNum(t, row, "wall_clock_raw_ms"); got != 16560000 {
		t.Errorf("wall_clock_raw_ms = %v, want 16560000", got)
	}
	if got := advNum(t, row, "wall_clock_ms"); got != 16560000 {
		t.Errorf("wall_clock_ms = %v, want 16560000", got)
	}
	requireNoTokens(t, row)
}
