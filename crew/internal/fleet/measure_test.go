package fleet

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestBudgetEntries(t *testing.T) {
	const now = int64(1_800_000_000)
	write := func(t *testing.T, body string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "engine-budget.json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}

	t.Run("missing file", func(t *testing.T) {
		trusted, entries := BudgetEntries(filepath.Join(t.TempDir(), "absent.json"), now)
		if trusted || entries == nil || len(entries) != 0 {
			t.Fatalf("got trusted=%v entries=%v, want false and empty", trusted, entries)
		}
	})

	t.Run("too old", func(t *testing.T) {
		path := write(t, fmt.Sprintf(`{"fetched_epoch":%d,"engines":{}}`, now-7201))
		if trusted, _ := BudgetEntries(path, now); trusted {
			t.Fatal("cache older than maxBudgetAge is trusted")
		}
	})

	t.Run("too far ahead", func(t *testing.T) {
		path := write(t, fmt.Sprintf(`{"fetched_epoch":%d,"engines":{}}`, now+301))
		if trusted, _ := BudgetEntries(path, now); trusted {
			t.Fatal("cache more than maxBudgetSkew ahead is trusted")
		}
	})

	t.Run("fresh with claude entry", func(t *testing.T) {
		path := write(t, fmt.Sprintf(`{"fetched_epoch":%d,"engines":{"claude":{}}}`, now-10))
		trusted, entries := BudgetEntries(path, now)
		if !trusted {
			t.Fatal("fresh cache is not trusted")
		}
		if !entries["claude"] || entries["codex"] {
			t.Fatalf("entries = %v, want claude only", entries)
		}
	})
}
