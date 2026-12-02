package rate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func (a *advisorSweep) rewrite(t *testing.T, p string, lines ...string) {
	t.Helper()
	b := ""
	for _, l := range lines {
		b += l + "\n"
	}
	if err := os.WriteFile(p, []byte(b), 0o644); err != nil {
		t.Fatal(err)
	}
}

func lead(in int) map[string]float64 {
	return map[string]float64{"token_input": float64(in), "token_output": 0, "token_cache_read": 0, "token_cache_write": 0}
}

// TestSweepSkipsReParsingFinalRun: a terminal run whose totals are stored under
// the current definition is not read again, so rewriting its transcript moves
// nothing and appends no row.
func TestSweepSkipsReParsingFinalRun(t *testing.T) {
	a := newAdvisorSweep(t)
	a.dispatchSession("b", 1000, "claude", "sid-1")
	a.status("worker:b", 61000, "done")
	p := a.transcript("sid-1", claudeAssistant("m1", stamp(2000), 100, 0, 0, 0))
	a.sweep()
	requireTokens(t, a.row("b"), lead(100))
	a.sweep() // the second sweep stores the (now final) row if it moved at all
	before := len(a.rows())

	a.rewrite(t, p, claudeAssistant("m1", stamp(2000), 999, 0, 0, 0))
	a.sweep()
	requireTokens(t, a.row("b"), lead(100))
	if after := len(a.rows()); after != before {
		t.Errorf("sweep appended %d rows for a final run", after-before)
	}
}

func TestSweepReParsesRunThatIsNotTerminal(t *testing.T) {
	a := newAdvisorSweep(t)
	a.dispatchSession("b", 1000, "claude", "sid-1")
	a.status("worker:b", 61000, "working")
	p := a.transcript("sid-1", claudeAssistant("m1", stamp(2000), 100, 0, 0, 0))
	a.sweep()
	requireTokens(t, a.row("b"), lead(100))

	a.rewrite(t, p, claudeAssistant("m1", stamp(2000), 999, 0, 0, 0))
	a.sweep()
	requireTokens(t, a.row("b"), lead(999))
}

// TestSweepMeasuresGapOnTheSweepARunBecomesTerminal: a run swept while open has
// no raw clock, so it measures nothing bounded; the sweep after `done` must
// still measure (window changed) rather than freeze the open-window totals.
func TestSweepMeasuresGapOnTheSweepARunBecomesTerminal(t *testing.T) {
	a := newAdvisorSweep(t)
	t0 := int64(1000)
	end := t0 + 46*hourMs/10
	a.dispatchSession("b", t0, "claude", "sid-1")
	a.status("worker:b", end-minuteMs, "pr_open")
	a.transcript("sid-1",
		claudeAssistant("m1", stamp(t0), 100, 0, 0, 0),
		claudeAssistant("m2", stamp(end-hourMs), 1, 0, 0, 0),
		claudeAssistant("m3", stamp(end+hourMs), 5000, 0, 0, 0), // after done
	)
	a.sweep()
	if v := advNum(t, a.row("b"), "dead_gap_ms"); v != 0 {
		t.Fatalf("setup: dead_gap_ms = %v while open, want 0", v)
	}

	a.status("worker:b", end, "done")
	a.sweep()
	row := a.row("b")
	if advNum(t, row, "dead_gap_ms") <= 0 {
		t.Errorf("dead_gap_ms = %v, want the gap measured once the run is terminal (row %v)", row["dead_gap_ms"], row)
	}
	requireTokens(t, row, lead(101))
}

func TestSweepReParsesWhenTheWindowGrowsAfterFinality(t *testing.T) {
	a := newAdvisorSweep(t)
	a.dispatchSession("b", 1000, "claude", "sid-1")
	a.status("worker:b", 61000, "done")
	a.transcript("sid-1",
		claudeAssistant("m1", stamp(2000), 100, 0, 0, 0),
		claudeAssistant("m2", stamp(100000), 7, 0, 0, 0),
	)
	a.sweep()
	requireTokens(t, a.row("b"), lead(100))

	a.status("worker:b", 121000, "done")
	a.sweep()
	requireTokens(t, a.row("b"), lead(107))
}

// TestSweepBackfillsRowsStoredBeforeSubagentsWereCounted: a terminal row with
// lead-only totals and no token_src is re-measured once, then final.
func TestSweepBackfillsRowsStoredBeforeSubagentsWereCounted(t *testing.T) {
	a := newAdvisorSweep(t)
	a.dispatchSession("b", 1000, "claude", "sid-1")
	a.status("worker:b", 61000, "done")
	a.transcript("sid-1", claudeAssistant("m1", stamp(2000), 100, 0, 0, 0))
	a.claudeSubagentTranscript(t, "sid-1", "agent-1", claudeAssistant("s1", stamp(2500), 5, 0, 0, 0))
	a.sweep()
	requireTokens(t, a.row("b"), lead(105))

	row := a.row("b")
	delete(row, "token_src")
	row["token_input"] = float64(100)
	a.replaceStore(t, row)
	before := len(a.rows())
	a.sweep()
	got := a.row("b")
	requireTokens(t, got, lead(105))
	if got["token_src"] != "lead+sub" {
		t.Errorf("token_src = %v, want lead+sub", got["token_src"])
	}
	if n := len(a.rows()); n != before+1 {
		t.Errorf("backfill appended %d rows, want 1", n-before)
	}
	a.sweep()
	if n := len(a.rows()); n != before+1 {
		t.Errorf("a final run appended %d more rows", n-before-1)
	}
}

func (a *advisorSweep) unreadableSubagents(t *testing.T, name string, build func(dir string)) {
	t.Helper()
	a.dispatchSession("b", 1000, "claude", "sid-1")
	a.status("worker:b", 61000, "done")
	a.transcript("sid-1", claudeAssistant("m1", stamp(2000), 100, 0, 0, 0))
	a.claudeSubagentTranscript(t, "sid-1", "agent-1", claudeAssistant("s1", stamp(2500), 5, 0, 0, 0))
	dir := filepath.Join(a.root, "-repo-slug", "sid-1", "subagents")
	build(dir)
	a.sweep()
	row := a.row("b")
	requireNoTokens(t, row)
	if _, ok := row["token_src"]; ok {
		t.Errorf("%s: token_src present with totals unknown (row %v)", name, row)
	}
}

func TestSweepUnlistableSubagentsDirLeavesTokensUnknown(t *testing.T) {
	a := newAdvisorSweep(t)
	a.unreadableSubagents(t, "unlistable", func(dir string) {
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dir, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	})
}

func TestSweepNonRegularSubagentEntryIsRefused(t *testing.T) {
	a := newAdvisorSweep(t)
	a.unreadableSubagents(t, "dir entry", func(dir string) {
		if err := os.MkdirAll(filepath.Join(dir, "agent-2.jsonl"), 0o755); err != nil {
			t.Fatal(err)
		}
	})
}

func TestSweepSymlinkedSubagentTranscriptLeavesTokensUnknown(t *testing.T) {
	a := newAdvisorSweep(t)
	a.unreadableSubagents(t, "symlink", func(dir string) {
		target := filepath.Join(t.TempDir(), "elsewhere.jsonl")
		a.rewrite(t, target, claudeAssistant("x", stamp(2600), 4000, 0, 0, 0))
		if err := os.Symlink(target, filepath.Join(dir, "agent-2.jsonl")); err != nil {
			t.Fatal(err)
		}
	})
}

// replaceStore appends row as the store's newest line for its run: the store
// folds last-wins, so this stands in for a row an older version wrote.
func (a *advisorSweep) replaceStore(t *testing.T, row map[string]any) {
	t.Helper()
	b, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(a.store, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if _, err := f.Write(append(b, '\n')); err != nil {
		t.Fatal(err)
	}
}

// TestSweepFinalRunKeepsGapAndTokens: a skipped run still carries its
// measured gap and tokens, and its cost_proxy is the fresh fold's price scaled
// by that gap (not a stale stored price).
func TestSweepFinalRunKeepsGapAndTokens(t *testing.T) {
	a := newAdvisorSweep(t)
	t0 := int64(1000)
	end := t0 + 46*hourMs/10
	a.dispatchSession("b", t0, "claude", "sid-1")
	a.status("worker:b", end, "done")
	a.transcript("sid-1",
		claudeAssistant("m1", stamp(t0), 100, 0, 0, 0),
		claudeAssistant("m2", stamp(end-hourMs), 1, 0, 0, 0),
	)
	a.sweep()
	want := a.row("b")
	if advNum(t, want, "dead_gap_ms") == 0 {
		t.Fatal("setup: no gap measured")
	}
	stale := a.row("b")
	stale["cost_proxy"] = 1.0
	a.replaceStore(t, stale)
	a.sweep()
	got := a.row("b")
	for _, k := range []string{"wall_clock_ms", "dead_gap_ms", "cost_proxy", "token_src"} {
		if got[k] != want[k] {
			t.Errorf("%s = %v, want %v", k, got[k], want[k])
		}
	}
	requireTokens(t, got, lead(101))
}

// TestSweepMergedRunWithOpenWindowIsReParsed: outcome merged with no raw clock
// has an unbounded window, so later turns still count.
func TestSweepMergedRunWithOpenWindowIsReParsed(t *testing.T) {
	a := newAdvisorSweep(t)
	a.dispatchSession("b", 1000, "claude", "sid-1")
	a.status("worker:b", 61000, "pr_open")
	p := a.transcript("sid-1", claudeAssistant("m1", stamp(2000), 100, 0, 0, 0))
	a.sweep()
	row := a.row("b")
	row["outcome"] = "merged"
	a.replaceStore(t, row)
	a.rewrite(t, p, claudeAssistant("m1", stamp(2000), 100, 0, 0, 0), claudeAssistant("m2", stamp(3000), 50, 0, 0, 0))
	a.sweep()
	requireTokens(t, a.row("b"), lead(150))
}
