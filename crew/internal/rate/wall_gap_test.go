package rate

import (
	"os"
	"path/filepath"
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

// TestSweepEmptyTranscriptIsUnknown: a present but empty transcript recognizes
// no usage, so its tokens stay absent and it must not subtract the >30 min
// bus silence either.
func TestSweepEmptyTranscriptIsUnknown(t *testing.T) {
	a := newAdvisorSweep(t)
	t0 := int64(1000)
	end := t0 + 46*hourMs/10 // 4.6 h
	a.dispatchSession("b", t0, "claude", "sid-1")
	a.status("worker:b", end, "done")
	p := a.transcript("sid-1")
	if err := os.WriteFile(p, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	a.sweep()

	row := a.row("b")
	requireNoTokens(t, row)
	if got := advNum(t, row, "dead_gap_ms"); got != 0 {
		t.Errorf("dead_gap_ms = %v, want 0 (an empty transcript invents no gap)", got)
	}
	if got, want := advNum(t, row, "wall_clock_ms"), advNum(t, row, "wall_clock_raw_ms"); got != want {
		t.Errorf("wall_clock_ms = %v, want raw %v", got, want)
	}
}

// TestSweepUsageWindowEndsAtNextDispatch: two dispatch rows on one branch share
// an engine_session; the first has no terminal status, so the fold sets its
// window_end_ms to the next dispatch's ts. Its tokens must count only the
// transcript lines before that boundary, not the later run's turns.
func TestSweepUsageWindowEndsAtNextDispatch(t *testing.T) {
	a := newAdvisorSweep(t)
	t0a := int64(1000)
	t0b := t0a + 10*minuteMs
	a.dispatchSession("b", t0a, "claude", "sid-1")
	a.dispatchSession("b", t0b, "claude", "sid-1")
	a.status("worker:b", t0b+9*minuteMs, "done")
	a.transcript("sid-1",
		claudeAssistant("mA", stamp(t0a+minuteMs), 10, 1, 2, 3),
		claudeAssistant("mB", stamp(t0b+minuteMs), 20, 2, 4, 6),
	)
	a.sweep()

	var first map[string]any
	for _, r := range a.folded() {
		if advNum(t, r, "t0_ms") == float64(t0a) {
			first = r
		}
	}
	if first == nil {
		t.Fatalf("folded rows = %v, want the first dispatch", a.folded())
	}
	requireTokens(t, first, map[string]float64{
		"token_input": 10, "token_output": 1, "token_cache_read": 2, "token_cache_write": 3,
	})
}

// TestSweepTornPiCompactionIsUnknown: a torn compaction line carries no
// "message"/"usage" marker, so only validating every line makes the whole read
// unknown and leaves the token keys absent even with a valid turn before it.
func TestSweepTornPiCompactionIsUnknown(t *testing.T) {
	a := newAdvisorSweep(t)
	piroot := t.TempDir()
	a.env["CREW_PI_SESSIONS"] = piroot
	a.dispatchSession("b", 1000, "pi", "sid-pi")
	a.status("worker:b", 61000, "done")
	piTranscript(t, piroot, "sid-pi",
		piAssistant(stamp(2000), 100, 20, 30, 40),
		`{"type":"compaction"`, // torn: invalid JSON, no marker before the tear
	)
	a.sweep()

	requireNoTokens(t, a.row("b"))
}

// TestSweepPiSymlinkSessionIgnored: a symlinked <ts>_<sid>.jsonl names a
// transcript outside the root, so the index omits the sid and the tokens stay
// absent.
func TestSweepPiSymlinkSessionIgnored(t *testing.T) {
	a := newAdvisorSweep(t)
	piroot := t.TempDir()
	a.env["CREW_PI_SESSIONS"] = piroot
	outside := t.TempDir()
	real := filepath.Join(outside, "2026-06-01T00-00-00-000Z_sid-pi.jsonl")
	if err := os.WriteFile(real, []byte(piAssistant(stamp(2000), 100, 20, 30, 40)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(piroot, "-home-noams-repo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(dir, "2026-06-01T00-00-00-000Z_sid-pi.jsonl")); err != nil {
		t.Fatal(err)
	}
	a.dispatchSession("b", 1000, "pi", "sid-pi")
	a.status("worker:b", 61000, "done")
	a.sweep()

	requireNoTokens(t, a.row("b"))
}
