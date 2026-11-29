package sup

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/sup/transcript"
)

func readRows(t *testing.T, path string) []map[string]any {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var rows []map[string]any
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("partial line %q: %v", sc.Text(), err)
		}
		rows = append(rows, m)
	}
	return rows
}

func openTestJournal(t *testing.T, capBytes int64) (*Journal, string) {
	t.Helper()
	isolate(t)
	dir := t.TempDir()
	s := &transcript.Scrubber{Paths: []transcript.PathRule{{Prefix: "/work/tree", Placeholder: "$WORK"}}}
	j, err := OpenJournal(dir, "worker:x", s, capBytes)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = j.Close() })
	return j, dir
}

func TestJournalRowShape(t *testing.T) {
	j, dir := openTestJournal(t, 0)
	if err := j.Row("decision", "sess1", "ab12cd34", map[string]any{"verdict": "deny", "kind": "forged", "t": "x"}); err != nil {
		t.Fatal(err)
	}
	if err := j.Row("start", "sess1", "", nil); err != nil {
		t.Fatal(err)
	}
	rows := readRows(t, filepath.Join(dir, JournalFile))
	if len(rows) != 2 {
		t.Fatalf("rows = %d", len(rows))
	}
	r := rows[0]
	if r["kind"] != "decision" || r["worker"] != "worker:x" || r["session"] != "sess1" || r["req"] != "ab12cd34" || r["verdict"] != "deny" {
		t.Fatalf("row = %v", r)
	}
	ts, err := time.Parse(time.RFC3339Nano, r["t"].(string))
	if err != nil || ts.Location() != time.UTC {
		t.Fatalf("t = %v (%v)", r["t"], err)
	}
	if _, ok := rows[1]["req"]; ok {
		t.Fatalf("empty req written: %v", rows[1])
	}
	fi, err := os.Stat(filepath.Join(dir, JournalFile))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v (%v)", fi.Mode(), err)
	}
}

func TestJournalScrubsWholeRow(t *testing.T) {
	j, dir := openTestJournal(t, 0)
	err := j.Row("tool_start", "s", "", map[string]any{
		"input": "run in /work/tree/sub with sk-ant-abcdef123456",
		"env":   map[string]any{"HOME": "/home/zz"},
		"auth":  map[string]any{"token": "hunter2"},
	})
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, JournalFile))
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	for _, bad := range []string{"sk-ant-abcdef", "/work/tree", "hunter2", "/home/zz"} {
		if strings.Contains(got, bad) {
			t.Fatalf("%q leaked: %s", bad, got)
		}
	}
	if !strings.Contains(got, "$WORK/sub") || !strings.Contains(got, "[redacted]") {
		t.Fatalf("scrub markers missing: %s", got)
	}
}

func TestJournalRotationKeepsOnePredecessor(t *testing.T) {
	j, dir := openTestJournal(t, 400)
	for i := range 40 {
		if err := j.Row("text", "s", "", map[string]any{"text": fmt.Sprintf("row-%02d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("files = %d, want journal + one predecessor", len(entries))
	}
	prev := readRows(t, filepath.Join(dir, JournalPrevFile))
	cur := readRows(t, filepath.Join(dir, JournalFile))
	if len(prev) == 0 || len(cur) == 0 {
		t.Fatalf("prev=%d cur=%d", len(prev), len(cur))
	}
	if cur[len(cur)-1]["text"] != "row-39" {
		t.Fatalf("newest row = %v", cur[len(cur)-1])
	}
	if prev[0]["text"] == "row-00" {
		t.Fatal("oldest predecessor not replaced")
	}
	fi, err := os.Stat(filepath.Join(dir, JournalFile))
	if err != nil || fi.Size() > 400 {
		t.Fatalf("current size = %v (%v)", fi.Size(), err)
	}
}

func TestJournalConcurrentRowsAreWholeLines(t *testing.T) {
	j, dir := openTestJournal(t, 0)
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			for i := range 50 {
				if err := j.Row("text", "s", "", map[string]any{"text": strings.Repeat("x", 200), "g": g, "i": i}); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	if rows := readRows(t, filepath.Join(dir, JournalFile)); len(rows) != 400 {
		t.Fatalf("rows = %d", len(rows))
	}
}

func TestJournalHeartbeatUntilCancel(t *testing.T) {
	j, dir := openTestJournal(t, 0)
	if err := j.Row("start", "sess9", "", nil); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { j.Heartbeat(ctx, 10*time.Millisecond); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for len(readRows(t, filepath.Join(dir, JournalFile))) < 3 {
		if time.Now().After(deadline) {
			t.Fatal("no heartbeat rows")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
	rows := readRows(t, filepath.Join(dir, JournalFile))
	if rows[1]["kind"] != "heartbeat" || rows[1]["session"] != "sess9" {
		t.Fatalf("row = %v", rows[1])
	}
	if age := j.NewestAge(); age < 0 || age > 5*time.Second {
		t.Fatalf("age = %v", age)
	}
}

func TestJournalRefusesSymlink(t *testing.T) {
	isolate(t)
	dir := t.TempDir()
	if err := os.Symlink(filepath.Join(dir, "elsewhere"), filepath.Join(dir, JournalFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenJournal(dir, "w", &transcript.Scrubber{}, 0); err == nil {
		t.Fatal("symlink journal opened")
	}
}
