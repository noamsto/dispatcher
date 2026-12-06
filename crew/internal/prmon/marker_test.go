package prmon_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/prmon"
)

func TestMarkerRoundTrip(t *testing.T) {
	state := t.TempDir()
	if prmon.CrewMerged(state, "O/R", 7) {
		t.Fatal("marker present before it was written")
	}
	if err := prmon.MarkCrewMerge(state, "O/R", 7); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(state, "prmon", "merged", "o", "r", "7")); err != nil {
		t.Errorf("marker not at the lowercased path: %v", err)
	}
	if !prmon.CrewMerged(state, "o/r", 7) {
		t.Error("CrewMerged = false after MarkCrewMerge")
	}
	if prmon.CrewMerged(state, "o/r", 8) || prmon.CrewMerged(state, "o/other", 7) {
		t.Error("marker leaks to another PR")
	}
	prmon.UnmarkCrewMerge(state, "o/r", 7)
	if prmon.CrewMerged(state, "o/r", 7) {
		t.Error("marker still present after UnmarkCrewMerge")
	}
	prmon.UnmarkCrewMerge(state, "o/r", 7)
}

func TestConsumeCrewMerge(t *testing.T) {
	state := t.TempDir()
	if prmon.ConsumeCrewMerge(state, "o/r", 7) {
		t.Fatal("consumed a marker that was never written")
	}
	if err := prmon.MarkCrewMerge(state, "o/r", 7); err != nil {
		t.Fatal(err)
	}
	if !prmon.ConsumeCrewMerge(state, "o/r", 7) {
		t.Fatal("ConsumeCrewMerge = false with a marker present")
	}
	if prmon.CrewMerged(state, "o/r", 7) || prmon.ConsumeCrewMerge(state, "o/r", 7) {
		t.Error("marker survived a consume")
	}
}

func TestMarkerRefusesInvalidInput(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(root, "state")
	if err := os.Mkdir(state, 0o755); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, state, repo string
		n                 int
	}{
		{"traversal owner", state, "../x/y", 1},
		{"traversal name", state, "x/..", 1},
		{"dot owner", state, "./y", 1},
		{"three parts", state, "a/b/c", 1},
		{"one part", state, "ab", 1},
		{"empty repo", state, "", 1},
		{"empty owner", state, "/r", 1},
		{"space", state, "a b/c", 1},
		{"zero n", state, "o/r", 0},
		{"negative n", state, "o/r", -1},
		{"empty state", "", "o/r", 1},
		{"relative state", "state", "o/r", 1},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			if err := prmon.MarkCrewMerge(tt.state, tt.repo, tt.n); err == nil {
				t.Error("MarkCrewMerge accepted it")
			}
			if prmon.CrewMerged(tt.state, tt.repo, tt.n) || prmon.ConsumeCrewMerge(tt.state, tt.repo, tt.n) {
				t.Error("a read helper reported a marker")
			}
			prmon.UnmarkCrewMerge(tt.state, tt.repo, tt.n)
		})
	}
	var found []string
	err := filepath.WalkDir(root, func(p string, _ os.DirEntry, err error) error {
		if err == nil && p != root && p != state {
			found = append(found, p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 0 {
		t.Errorf("refused calls wrote %v", found)
	}
}
