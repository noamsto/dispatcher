package prmon

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/bus"
)

func TestStateRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "prmon.json")
	want := State{
		V:      1,
		Cursor: bus.OffsetCursor{Gen: "g", Off: 42},
		PRs: map[ID]*Record{
			"o/n#1": {Worker: "worker:a#s1-1", Common: "/a/.git", LastState: "OPEN", ChangesRequested: []string{"r1"}, Seen: true},
			"o/n#2": {LastState: "MERGED", Terminal: true, Seen: true},
		},
	}
	if err := Save(path, want); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Load = %+v, want %+v", got, want)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"v":1`, `"cursor":`, `"prs":`, `"last_state":"OPEN"`, `"changes_requested":["r1"]`} {
		if !strings.Contains(string(raw), key) {
			t.Errorf("file lacks %s: %s", key, raw)
		}
	}
}

func TestLoadMissingIsEmpty(t *testing.T) {
	got, err := Load(filepath.Join(t.TempDir(), "prmon.json"))
	if err != nil {
		t.Fatal(err)
	}
	if got.PRs == nil || len(got.PRs) != 0 || got.Cursor != (bus.OffsetCursor{}) {
		t.Fatalf("Load = %+v, want empty", got)
	}
}

func TestLoadRejectsBadFiles(t *testing.T) {
	many := map[string]string{}
	for i := range maxStatePRs + 1 {
		many[fmt.Sprintf(`"o/n#%d"`, i+1)] = "{}"
	}
	var b strings.Builder
	b.WriteString(`{"v":1,"prs":{`)
	sep := ""
	for k, v := range many {
		b.WriteString(sep + k + ":" + v)
		sep = ","
	}
	b.WriteString("}}")
	for name, content := range map[string]string{
		"corrupt":  "{not json",
		"version":  `{"v":2,"cursor":{"gen":"g","off":9},"prs":{"o/n#1":{}}}`,
		"no v":     `{"prs":{}}`,
		"oversize": `{"v":1,"pad":"` + strings.Repeat("x", maxStateBytes) + `"}`,
		"entries":  b.String(),
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "prmon.json")
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			got, err := Load(path)
			if err == nil {
				t.Fatal("Load err = nil")
			}
			if got.PRs == nil || len(got.PRs) != 0 || got.Cursor != (bus.OffsetCursor{}) {
				t.Fatalf("Load = %+v, want empty", got)
			}
		})
	}
}

func TestSaveLeavesNoTempFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "prmon.json")
	for range 2 {
		if err := Save(path, State{PRs: map[ID]*Record{"o/n#1": {}}}); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "prmon.json" {
		t.Fatalf("dir = %v, want only prmon.json", entries)
	}
}

func TestSaveFailureKeepsOldFileAndNoTemp(t *testing.T) {
	dir := t.TempDir()
	if err := Save(filepath.Join(dir, "missing", "prmon.json"), State{}); err == nil {
		t.Fatal("Save into a missing dir err = nil")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("dir = %v, want empty", entries)
	}
}

func TestSaveTrimsOldestTerminalPastCap(t *testing.T) {
	path := filepath.Join(t.TempDir(), "prmon.json")
	s := State{V: 1, PRs: map[ID]*Record{}}
	for i := 1; i <= maxStatePRs+50; i++ {
		s.PRs[ID(fmt.Sprintf("o/n#%d", i))] = &Record{LastState: "MERGED", Terminal: true, Seen: true}
	}
	s.PRs["o/n#1"] = &Record{LastState: "OPEN", Seen: true}
	if err := Save(path, s); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatalf("Load after trimming Save: %v", err)
	}
	if len(got.PRs) != maxStatePRs {
		t.Fatalf("entries = %d, want %d", len(got.PRs), maxStatePRs)
	}
	if got.PRs["o/n#1"] == nil {
		t.Error("open record was trimmed")
	}
	if got.PRs["o/n#2"] != nil || got.PRs[ID(fmt.Sprintf("o/n#%d", maxStatePRs+50))] == nil {
		t.Error("trim did not drop the oldest terminal records first")
	}
	if len(s.PRs) != maxStatePRs+50 {
		t.Error("Save mutated the caller's state")
	}
}

func TestSaveTrimsForSize(t *testing.T) {
	path := filepath.Join(t.TempDir(), "prmon.json")
	s := State{V: 1, PRs: map[ID]*Record{}}
	keys := make([]string, maxReviewKeys)
	for i := range keys {
		keys[i] = strings.Repeat("k", 100)
	}
	for i := 1; i <= 1000; i++ {
		s.PRs[ID(fmt.Sprintf("o/n#%d", i))] = &Record{Terminal: true, ChangesRequested: keys}
	}
	if err := Save(path, s); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err != nil {
		t.Fatalf("Load after trimming Save: %v", err)
	}
}

func TestSaveRefusesUntrimmableState(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "prmon.json")
	s := State{V: 1, PRs: map[ID]*Record{}}
	for i := 1; i <= maxStatePRs+1; i++ {
		s.PRs[ID(fmt.Sprintf("o/n#%d", i))] = &Record{LastState: "OPEN"}
	}
	if err := Save(path, s); err == nil {
		t.Fatal("Save err = nil")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("dir = %v, want empty", entries)
	}
}
