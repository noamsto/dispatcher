package routes

import (
	"slices"
	"strings"
	"testing"
)

// tokenRow is a ratings row for token with mod applied; the run does not own a
// PR, so its settlement is its terminal state or its window's end.
func tokenRow(token string, mod func(row map[string]any)) map[string]any {
	return ratedRun(token, func(row map[string]any) {
		row["owns_pr"] = false
		row["pr_state"] = nil
		if mod != nil {
			mod(row)
		}
	})
}

func TestTallyCountsEachSettlement(t *testing.T) {
	tr := trialFor("t-1", trialCohortSpec)
	cheap := committed(&tr, "cheap", 4)
	std := committed(&tr, "standard", 1)
	rows := []any{
		ratedRun(cheap[0], nil),
		tokenRow(cheap[1], func(r map[string]any) { r["terminal_state"] = "failed" }),
		tokenRow(cheap[2], func(r map[string]any) { r["window_end_ms"] = float64(1) }),
		// cheap[3] has no row yet: still running.
		ratedRun(std[0], nil),
	}

	got := Tally(tr, rows, 0)
	want := []ArmTally{
		{Arm: "cheap", Model: "haiku-1", Committed: 4, Settled: 3, Merged: 1, Superseded: 1},
		{Arm: "standard", Model: "sonnet-1", Committed: 1, Settled: 1, Merged: 1},
	}
	for i := range want {
		if got[i].Arm != want[i].Arm || got[i].Model != want[i].Model || got[i].Committed != want[i].Committed ||
			got[i].Settled != want[i].Settled || got[i].Merged != want[i].Merged || got[i].Superseded != want[i].Superseded {
			t.Errorf("arm %d = %+v, want %+v", i, got[i], want[i])
		}
	}
	if len(got[0].Fails) != 0 {
		t.Errorf("fails with a running run = %v, want none", got[0].Fails)
	}
}

func TestTallyNamesTheGuardrailOnceNothingIsRunning(t *testing.T) {
	tr := trialFor("t-1", trialCohortSpec)
	tr.PerArm = 2
	cheap := committed(&tr, "cheap", 2)
	std := committed(&tr, "standard", 2)
	rows := []any{
		ratedRun(cheap[0], nil), tokenRow(cheap[1], func(r map[string]any) { r["terminal_state"] = "failed" }),
		ratedRun(std[0], nil), ratedRun(std[1], nil),
	}
	got := Tally(tr, rows, 0)
	if len(got[0].Fails) == 0 || !slices.ContainsFunc(got[0].Fails, func(s string) bool { return strings.HasPrefix(s, "merge") }) {
		t.Errorf("cheap fails = %v, want the merge guardrail", got[0].Fails)
	}
	if len(got[1].Fails) != 0 {
		t.Errorf("standard fails = %v, want none", got[1].Fails)
	}
}

func TestTallyLineNamesArmModelAndFails(t *testing.T) {
	a := ArmTally{Arm: "cheap", Model: "haiku-1", Committed: 3, Settled: 2, Merged: 1, Superseded: 0, Fails: []string{"merge 50% < incumbent 100%"}}
	want := "cheap haiku-1: committed 3, settled 2, merged 1, superseded 0; fails merge 50% < incumbent 100%"
	if got := a.Line(); got != want {
		t.Errorf("Line() = %q, want %q", got, want)
	}
}

func TestReportLinesWithoutTrialsIsNil(t *testing.T) {
	f := newFixture(t)
	if got := ReportLines(nil, f.env); got != nil {
		t.Errorf("ReportLines = %q, want nil", got)
	}
}

func TestReportLinesShowsAnActiveTrial(t *testing.T) {
	f := newFixture(t)
	_, rows := f.cheapWins(5)
	got := ReportLines(rows, f.env)
	if len(got) != 4 || got[0] != "Routing trials:" {
		t.Fatalf("ReportLines = %q", got)
	}
	if !strings.HasPrefix(got[1], "  t-1 claude standard cohort plan=provided,spec_clean=true, active") {
		t.Errorf("trial line = %q", got[1])
	}
	if want := "    cheap haiku-1: committed 5, settled 5, merged 5, superseded 0"; got[2] != want {
		t.Errorf("cheap line = %q, want %q", got[2], want)
	}
}

func TestTallyWithholdsGuardrailsBeforeThePerArmRuns(t *testing.T) {
	tr := trialFor("t-1", trialCohortSpec)
	cheap := committed(&tr, "cheap", 2)
	std := committed(&tr, "standard", 2)
	rows := []any{ratedRun(cheap[0], nil), ratedRun(std[0], nil), ratedRun(std[1], nil)}
	for _, a := range Tally(tr, rows, 0) {
		if len(a.Fails) != 0 {
			t.Errorf("%s fails = %v before per_arm settled runs, want none", a.Arm, a.Fails)
		}
	}
	for _, a := range Tally(tr, nil, 0) {
		if len(a.Fails) != 0 {
			t.Errorf("%s fails with no runs = %v, want none", a.Arm, a.Fails)
		}
	}
}

func TestTallyCountsOnlyUnmergedRedispatchAsSuperseded(t *testing.T) {
	tr := trialFor("t-1", trialCohortSpec)
	cheap := committed(&tr, "cheap", 1)
	rows := []any{ratedRun(cheap[0], func(r map[string]any) { r["window_end_ms"] = float64(5) })}
	if got := Tally(tr, rows, 0)[0]; got.Merged != 1 || got.Superseded != 0 {
		t.Errorf("PR-owning re-dispatched run = merged %d superseded %d, want merged 1 superseded 0", got.Merged, got.Superseded)
	}
}
