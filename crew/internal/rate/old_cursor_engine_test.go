package rate

import "testing"

// TestOldCursorEngineRow pins that a historical dispatch with engine "cursor"
// rates as grok: the stored rating row uses the canonical id.
func TestOldCursorEngineRow(t *testing.T) {
	f := newSweepFixture(t)
	f.dispatchAs("old-cursor", 1000, "cursor", "kimi-k3-high", "deep", "high")
	f.status("worker:old-cursor", 1500, "done")
	f.sweep()
	row := f.only()
	if got := row["engine"]; got != "grok" {
		t.Errorf("rated engine = %v, want grok", got)
	}
}
