package budgetcap

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSetLoadOverwriteAndOff(t *testing.T) {
	p := filepath.Join(t.TempDir(), "d", "caps.json")
	now := time.Unix(1000, 0)
	pace := 10
	if err := Set(p, "cursor", "40", &pace, "me", now); err != nil {
		t.Fatal(err)
	}
	caps, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	c := caps["cursor"]
	if c.Pct == nil || *c.Pct != 40 || *c.Pace != 10 || c.By != "me" || c.At != 1000 {
		t.Fatalf("cap %+v", c)
	}
	if err := Set(p, "cursor", "off", nil, "me", now); err != nil {
		t.Fatal(err)
	}
	caps, _ = Load(p)
	if caps["cursor"].Pct != nil || len(caps) != 1 {
		t.Errorf("off should store an explicit null: %+v", caps)
	}
}

func TestListMergesStaticBelowStored(t *testing.T) {
	p := filepath.Join(t.TempDir(), "caps.json")
	if err := Set(p, "cursor", "30", nil, "me", time.Unix(0, 0)); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := List(&b, p, map[string]int{"cursor": 80, "pi": 70}); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	if strings.Contains(out, "80%") || !strings.Contains(out, "pi: 70% (settings budgetCeilingPct)") || !strings.Contains(out, "cursor: 30%") {
		t.Errorf("list %q", out)
	}
}

func TestLoadRejectsCorruptFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "caps.json")
	if err := Set(p, "pi", "50", nil, "me", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := writeRaw(p, "{nope"); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p); err == nil {
		t.Error("corrupt file loaded")
	}
	if err := Set(p, "pi", "50", nil, "me", time.Now()); err == nil {
		t.Error("set over a corrupt file succeeded")
	}
}

func writeRaw(p, s string) error { return os.WriteFile(p, []byte(s), 0o644) }
