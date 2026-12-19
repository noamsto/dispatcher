package rate

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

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

	// A pre-existing store row still written as cursor is read as grok.
	stored := mergedRow("acme/widgets", "hist-cursor", "cursor", "kimi-k3-high", "deep", "high")
	t0 := adviseNow.AddDate(0, 0, -5).UnixMilli()
	stored = strings.Replace(stored, "{", fmt.Sprintf(`{"t0_ms":%d,`, t0), 1)
	store := storeOf(stored)
	groups := decodeGroups(t, reportOut(t, store, Request{JSON: true}))
	if len(groups) != 1 || groups[0]["engine"] != "grok" {
		t.Errorf("report groups = %v, want one grok group", groups)
	}
	out, errb, code := runAdvise(t, store, Request{Advise: true, Args: []string{"grok", "deep"}})
	if code != 0 || errb != "" {
		t.Fatalf("advise grok: exit %d, stderr %q", code, errb)
	}
	if !strings.Contains(out, "kimi-k3-high") || strings.Contains(out, "no ratings yet") {
		t.Errorf("advise grok missed the historical cursor row:\n%s", out)
	}
	out, errb, code = runAdvise(t, store, Request{Advise: true, Args: []string{"cursor", "deep"}})
	if code != 0 || errb != "" {
		t.Fatalf("advise cursor: exit %d, stderr %q", code, errb)
	}
	if !strings.Contains(out, "Model advice for grok deep") || !strings.Contains(out, "kimi-k3-high") {
		t.Errorf("advise cursor did not canonicalize to grok:\n%s", out)
	}
	path := t.TempDir() + "/ratings.jsonl"
	if err := os.WriteFile(path, []byte(*store), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = readStore(path)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"engine":"cursor"`) {
		t.Errorf("ratings.jsonl was rewritten: %s", data)
	}
}
