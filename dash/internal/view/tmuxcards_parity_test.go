package view

import (
	"fmt"
	"testing"

	"github.com/noamsto/dispatcher/dash/internal/data"
)

// TestPhaseAndAcceptanceMatchCrewCards pins the dash Overview's phase and
// acceptance to the values crew's window cards derive from the same bus rows
// (crew/internal/tmuxcards/testdata/bus.jsonl, copied to testdata here). A
// terminal worker shows no current stage on the dash, so its stage is empty.
func TestPhaseAndAcceptanceMatchCrewCards(t *testing.T) {
	scan := data.NewBusScanner("testdata/tmuxcards-bus.jsonl")
	d, err := scan.Scan(2_000_000)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		branch, state, stage, ac string
	}{
		{"feat/execute", "working", "execute", ""},
		{"feat/review", "working", "review", "5/7"},
		{"feat/prdone", "pr_open", "", "2/2"},
		{"feat/quota", "working", "execute", ""},
		{"feat/ask", "blocked", "execute", ""},
	}
	for _, tc := range tests {
		t.Run(tc.branch, func(t *testing.T) {
			key := data.WorkerKey{Crew: "c1", Branch: tc.branch}
			w := WorkerRow{Crew: "c1", Branch: tc.branch, State: tc.state, Origin: OriginLocal}
			p := phaseOf(w, d.Workers[key], d.Roles, d.Subagents[key], 2_000)
			stage := ""
			if p.Current != nil {
				stage = *p.Current
			}
			ac := ""
			if a := acceptanceOf(w, d.Workers[key]); a != nil {
				ac = fmt.Sprintf("%d/%d", a.Done, a.Total)
			}
			if stage != tc.stage || ac != tc.ac {
				t.Fatalf("stage=%q ac=%q, want stage=%q ac=%q", stage, ac, tc.stage, tc.ac)
			}
		})
	}
}
