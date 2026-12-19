package budgetcap

import (
	"os"
	"path/filepath"
	"testing"
)

// TestOldCursorCap pins that a caps file written under the old cursor key
// still supplies the grok ceiling, and that Key accepts grok.
func TestOldCursorCap(t *testing.T) {
	if _, err := Key("grok"); err != nil {
		t.Fatalf("Key(grok): %v", err)
	}
	p := filepath.Join(t.TempDir(), "caps.json")
	if err := os.WriteFile(p, []byte(`{"caps":{"cursor":{"pct":40}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	caps, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	c, ok := caps["grok"]
	if !ok || c.Pct == nil || *c.Pct != 40 {
		t.Fatalf("lookup grok from old cursor cap: ok=%v cap=%+v caps=%v", ok, c, caps)
	}
}
