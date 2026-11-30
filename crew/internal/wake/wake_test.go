package wake

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/clock"
)

func TestBadIntervalSurvivesBufferedEvent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	if err := os.WriteFile(path, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	w := NewWaker(path)
	defer func() { _ = w.Close() }()
	if !w.Active() {
		t.Skip("fsnotify watch refused")
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("{}\n")
	_ = f.Close()
	time.Sleep(200 * time.Millisecond)

	var stderr bytes.Buffer
	err = Sleeper(w, clock.Clock{Now: time.Now})("not-an-interval", &stderr)
	if err == nil || stderr.Len() == 0 {
		t.Fatalf("err %v stderr %q: the rejection was hidden", err, stderr.String())
	}
}

func TestValidIntervalSleepsOnQuietLog(t *testing.T) {
	w := NewWaker(filepath.Join(t.TempDir(), "events.jsonl"))
	defer func() { _ = w.Close() }()
	var stderr bytes.Buffer
	if err := Sleeper(w, clock.Clock{Now: time.Now})("0.2", &stderr); err != nil {
		t.Fatal(err)
	}
}
