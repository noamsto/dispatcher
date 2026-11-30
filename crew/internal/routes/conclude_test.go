package routes

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/classes"
)

const hourMS = 3_600_000.0

// ratedRun is a ratings row for a committed run: merged by default.
func ratedRun(token string, mod func(row map[string]any)) map[string]any {
	row := map[string]any{
		"engine": "claude", "tier": "standard", "owns_pr": true, "pr_state": "MERGED",
		"terminal_state": "done", "rework_count": float64(0), "cost_proxy": hourMS,
		"trial": map[string]any{"token": token},
	}
	if mod != nil {
		mod(row)
	}
	return row
}

// committed adds n committed runs of arm to t, with distinct valid tokens.
func committed(t *Trial, arm string, n int) (tokens []string) {
	for i := range n {
		tok := fmt.Sprintf("r-%x%07x", len(arm), i)
		tokens = append(tokens, tok)
		t.Committed = append(t.Committed, Assignment{Token: tok, Branch: "b-" + tok, Arm: arm, Draw: "0.12345", TS: 1})
	}
	return tokens
}

// armRows is one ratings row per token.
func armRows(tokens []string, mod func(row map[string]any)) []any {
	var rows []any
	for _, tok := range tokens {
		rows = append(rows, ratedRun(tok, mod))
	}
	return rows
}

func burn(hours float64) func(map[string]any) {
	return func(row map[string]any) { row["cost_proxy"] = hours * hourMS }
}

func (f *fixture) conclude(rows []any) string {
	f.t.Helper()
	var stderr bytes.Buffer
	Conclude(rows, f.env, &stderr)
	return stderr.String()
}

func (f *fixture) trialState(id string) string {
	f.t.Helper()
	for _, tr := range f.load().Trials {
		if tr.ID == id {
			return tr.State
		}
	}
	f.t.Fatalf("no trial %s", id)
	return ""
}

const trialCohortSpec = "plan=provided,spec_clean=true"

// cheapWins seeds a trial where cheap merges as often at a quarter of the burn.
func (f *fixture) cheapWins(n int) (Trial, []any) {
	t := trialFor("t-1", trialCohortSpec)
	t.StartedTS = f.env.Now().UnixMilli()
	cheap, std := committed(&t, "cheap", n), committed(&t, "standard", n)
	f.seed(t)
	return t, append(armRows(cheap, burn(1)), armRows(std, burn(4))...)
}

func TestConcludeWritesARoute(t *testing.T) {
	f := newFixture(t)
	_, rows := f.cheapWins(5)
	if got := f.conclude(rows); got != "" {
		t.Errorf("stderr = %q", got)
	}
	st := f.load()
	if st.Trials[0].State != Concluded {
		t.Errorf("state = %s", st.Trials[0].State)
	}
	r := st.Routes["claude/standard/"+trialCohortSpec]
	if r.Default != "cheap" || r.Trial != "t-1" || r.suspended() || r.Stale {
		t.Fatalf("route = %+v", r)
	}
	if len(r.History) != 1 || r.History[0].From != "standard" || r.History[0].To != "cheap" || r.History[0].By != "auto" ||
		!strings.HasPrefix(r.History[0].Why, "trial t-1: runs 5 vs 5, merge 100% ≥ 100%") {
		t.Errorf("history = %+v", r.History)
	}
	if b := r.Baseline; b == nil || b.Source != "trial" || b.LoserMerge != 1 || b.WinnerRework != 0 {
		t.Errorf("baseline = %+v", r.Baseline)
	}
	var kinds []string
	for _, row := range f.busRows() {
		kinds = append(kinds, row["kind"].(string))
		if body, _ := row["body"].(string); !strings.HasPrefix(body, "route claude standard "+trialCohortSpec+": standard → cheap (auto)") {
			t.Errorf("body = %q", body)
		}
	}
	if strings.Join(kinds, ",") != "msg,decision" {
		t.Errorf("bus kinds = %v", kinds)
	}
	if got := f.conclude(rows); got != "" || len(f.busRows()) != 2 {
		t.Errorf("second sweep: stderr %q, bus rows %d", got, len(f.busRows()))
	}
}

func TestConcludeRepoTrialWritesRepoRoute(t *testing.T) {
	f := newFixture(t)
	tr, rows := f.cheapWins(5)
	slug := "o/r"
	tr.Repo = &slug
	f.seed(tr)
	f.conclude(rows)
	st := f.load()
	if len(st.Routes) != 0 || st.RepoRoutes["o/r"]["claude/standard/"+trialCohortSpec].Default != "cheap" {
		t.Errorf("routes = %+v, repo_routes = %+v", st.Routes, st.RepoRoutes)
	}
}

func TestConcludeWaitsForSettledRuns(t *testing.T) {
	f := newFixture(t)
	_, rows := f.cheapWins(4)
	if got := f.conclude(rows); got != "" || f.trialState("t-1") != Active || len(f.busRows()) != 0 {
		t.Errorf("4 per arm: stderr %q, state %s", got, f.trialState("t-1"))
	}
}

func TestConcludeIgnoresUncommittedTokens(t *testing.T) {
	f := newFixture(t)
	_, rows := f.cheapWins(5)
	for _, r := range rows {
		r.(map[string]any)["trial"] = map[string]any{"token": "r-ffffffff"}
	}
	f.conclude(rows)
	if f.trialState("t-1") != Active {
		t.Errorf("state = %s, want active: no committed token has a row", f.trialState("t-1"))
	}
}

func TestConcludeEvaluatesThenWaitsOutOpenPRs(t *testing.T) {
	f := newFixture(t)
	tr := trialFor("t-1", trialCohortSpec)
	tr.StartedTS = f.env.Now().UnixMilli()
	cheap, std := committed(&tr, "cheap", 6), committed(&tr, "standard", 5)
	f.seed(tr)
	rows := append(armRows(cheap, burn(1)), armRows(std, burn(4))...)
	open := rows[5].(map[string]any)
	open["pr_state"] = "OPEN"
	f.conclude(rows)
	if f.trialState("t-1") != Evaluating {
		t.Fatalf("state = %s, want evaluating", f.trialState("t-1"))
	}
	if n := len(f.busRows()); n != 2 {
		t.Errorf("bus rows = %d", n)
	}
	f.conclude(rows)
	if n := len(f.busRows()); n != 2 {
		t.Errorf("evaluating again re-announced: bus rows = %d", n)
	}
	open["pr_state"] = "MERGED"
	f.conclude(rows)
	if f.trialState("t-1") != Concluded || f.load().Routes["claude/standard/"+trialCohortSpec].Default != "cheap" {
		t.Errorf("state = %s, routes = %+v", f.trialState("t-1"), f.load().Routes)
	}
}

func TestConcludeMaxDaysCountsUnsettledAsFailures(t *testing.T) {
	f := newFixture(t)
	tr := trialFor("t-1", trialCohortSpec)
	tr.StartedTS = f.env.Now().UnixMilli() - 61*dayMS
	cheap, std := committed(&tr, "cheap", 6), committed(&tr, "standard", 5)
	f.seed(tr)
	rows := append(armRows(cheap, burn(1)), armRows(std, burn(1))...)
	rows[5].(map[string]any)["terminal_state"] = "working"
	rows[5].(map[string]any)["owns_pr"] = false
	rows[5].(map[string]any)["pr_state"] = nil
	f.conclude(rows)
	// cheap's sixth run is a failure: merge 5/6 < 100%, so standard wins, and its
	// route equals the tier class.
	r := f.load().Routes["claude/standard/"+trialCohortSpec]
	if f.trialState("t-1") != Concluded || r.Default != "standard" {
		t.Errorf("state = %s, route = %+v", f.trialState("t-1"), r)
	}
}

func TestConcludeInconclusive(t *testing.T) {
	t.Run("max days with too few settled runs", func(t *testing.T) {
		f := newFixture(t)
		tr, rows := f.cheapWins(4)
		tr.StartedTS = f.env.Now().UnixMilli() - 61*dayMS
		f.seed(tr)
		f.conclude(rows)
		if f.trialState("t-1") != Inconclusive || len(f.load().Routes) != 0 {
			t.Errorf("state = %s, routes = %+v", f.trialState("t-1"), f.load().Routes)
		}
		if body, _ := f.busRows()[0]["body"].(string); !strings.Contains(body, "inconclusive at max-days: settled runs cheap 4, standard 4, each arm needs 5") {
			t.Errorf("body = %q", body)
		}
	})
	t.Run("neither arm passes", func(t *testing.T) {
		f := newFixture(t)
		tr, rows := f.cheapWins(5)
		for _, r := range rows[:5] {
			r.(map[string]any)["rework_count"] = float64(1)
		}
		f.seed(tr)
		f.conclude(rows)
		if f.trialState("t-1") != Inconclusive || len(f.load().Routes) != 0 {
			t.Errorf("state = %s, routes = %+v", f.trialState("t-1"), f.load().Routes)
		}
		if body, _ := f.busRows()[0]["body"].(string); !strings.Contains(body, "neither arm passes the guardrails") {
			t.Errorf("body = %q", body)
		}
	})
}

func (f *fixture) withSettings(edit func(cfg map[string]any)) {
	f.t.Helper()
	raw, err := f.env.Settings()
	if err != nil {
		f.t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		f.t.Fatal(err)
	}
	edit(doc["classes"].(map[string]any)["claude"].(map[string]any))
	out, _ := json.Marshal(doc)
	f.env.Settings = func() ([]byte, error) { return out, nil }
}

func TestConcludeProposesWhenAutoRoutingIsOff(t *testing.T) {
	for name, edit := range map[string]func(cfg map[string]any){
		"engine": func(cfg map[string]any) { cfg["autoRoute"] = false },
		"tier": func(cfg map[string]any) {
			cfg["autoRoute"] = true
			cfg["tiers"].(map[string]any)["standard"].(map[string]any)["autoRoute"] = false
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.withSettings(edit)
			_, rows := f.cheapWins(5)
			got := f.conclude(rows)
			want := "crew rate: route claude standard " + trialCohortSpec + ": cheap won trial t-1; auto-routing is off — crew route promote claude standard " + trialCohortSpec + " cheap\n"
			if got != want {
				t.Errorf("stderr = %q, want %q", got, want)
			}
			if f.trialState("t-1") != Concluded || len(f.load().Routes) != 0 {
				t.Errorf("state = %s, routes = %+v", f.trialState("t-1"), f.load().Routes)
			}
		})
	}
}

func TestConcludeProposesACostlierWinner(t *testing.T) {
	f := newFixture(t)
	tr := trialFor("t-1", trialCohortSpec)
	tr.Arms = []string{"standard", "premium"}
	tr.StartedTS = f.env.Now().UnixMilli()
	std, prem := committed(&tr, "standard", 5), committed(&tr, "premium", 5)
	f.seed(tr)
	rows := append(armRows(std, burn(4)), armRows(prem, burn(4))...)
	for _, r := range rows[:5] {
		r.(map[string]any)["rework_count"] = float64(2)
	}
	got := f.conclude(rows)
	if !strings.Contains(got, "premium won trial t-1; it costs more than the tier class standard — crew route promote claude standard "+trialCohortSpec+" premium") {
		t.Errorf("stderr = %q", got)
	}
	if f.trialState("t-1") != Concluded || len(f.load().Routes) != 0 {
		t.Errorf("state = %s, routes = %+v", f.trialState("t-1"), f.load().Routes)
	}
}

// TestConcludeADeepTrialWritesNoRoute: routing covers the standard and trivial
// tiers only, so a deep trial concludes with no route written and no promote
// hint, since Promote refuses the deep tier.
func TestConcludeADeepTrialWritesNoRoute(t *testing.T) {
	f := newFixture(t)
	tr := trialFor("t-1", trialCohortSpec)
	tr.Tier = "deep"
	tr.Arms = []string{"standard", "premium"}
	tr.StartedTS = f.env.Now().UnixMilli()
	std, prem := committed(&tr, "standard", 5), committed(&tr, "premium", 5)
	f.seed(tr)
	rows := append(armRows(std, burn(1)), armRows(prem, burn(4))...)
	got := f.conclude(rows)
	if !strings.Contains(got, "standard won trial t-1; deep is not routed") {
		t.Errorf("stderr = %q, want the deep refusal", got)
	}
	if !strings.Contains(got, "crew rate: route claude deep "+trialCohortSpec+": standard won trial t-1; deep is not routed") || strings.Contains(got, "crew route promote") {
		t.Errorf("stderr = %q, want the deep refusal with no promote hint", got)
	}
	if f.trialState("t-1") != Concluded || len(f.load().Routes) != 0 {
		t.Errorf("state = %s, routes = %+v", f.trialState("t-1"), f.load().Routes)
	}
}

func TestConcludeRespectsAVeto(t *testing.T) {
	f := newFixture(t)
	tr, rows := f.cheapWins(5)
	key := "claude/standard/" + trialCohortSpec
	if err := Save(StatePath(f.env.Getenv), State{Trials: []Trial{tr}, Routes: map[string]Route{key: {Entry: classes.Entry{Vetoed: []string{"cheap"}}}}}); err != nil {
		t.Fatal(err)
	}
	got := f.conclude(rows)
	if !strings.Contains(got, "the class is vetoed for this cohort") || f.load().Routes[key].Default != "" {
		t.Errorf("stderr = %q, route = %+v", got, f.load().Routes[key])
	}
}

func TestConcludeIsANoOpWithoutACrew(t *testing.T) {
	for name, set := range map[string]func(f *fixture){
		"worker":  func(f *fixture) { f.vars["CREW_WORKER_ID"] = "worker:x" },
		"no crew": func(f *fixture) { f.env.CrewID = "" },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			_, rows := f.cheapWins(5)
			before := f.bytes(StatePath(f.env.Getenv))
			set(f)
			if got := f.conclude(rows); got != "" || f.bytes(StatePath(f.env.Getenv)) != before {
				t.Errorf("stderr = %q, state changed = %v", got, f.bytes(StatePath(f.env.Getenv)) != before)
			}
		})
	}
}

func TestConcludeReportsAnUnusableState(t *testing.T) {
	f := newFixture(t)
	f.seed()
	if err := os.WriteFile(StatePath(f.env.Getenv), []byte(`{"trials":"x"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	got := f.conclude(nil)
	if !strings.Contains(got, "route-state: trials is not an array") || !strings.Contains(got, "route conclusion skipped") {
		t.Errorf("stderr = %q", got)
	}
}

func TestSettle(t *testing.T) {
	row := func(mod func(map[string]any)) map[string]any { return ratedRun("r-00000000", mod) }
	for name, c := range map[string]struct {
		row  map[string]any
		want settlement
	}{
		"not rated yet":     {nil, unsettled},
		"merged":            {row(nil), merged},
		"closed":            {row(func(r map[string]any) { r["pr_state"] = "CLOSED" }), unmerged},
		"open PR":           {row(func(r map[string]any) { r["pr_state"] = "OPEN" }), unsettled},
		"failed without PR": {row(func(r map[string]any) { r["owns_pr"], r["pr_state"], r["terminal_state"] = false, nil, "failed" }), unmerged},
		"done without PR":   {row(func(r map[string]any) { r["owns_pr"], r["pr_state"] = false, nil }), unmerged},
		"reaped while working": {row(func(r map[string]any) {
			r["owns_pr"], r["pr_state"], r["terminal_state"], r["reaped"] = false, nil, "working", true
		}), unmerged},
		"reaped holding an open PR": {row(func(r map[string]any) { r["pr_state"], r["reaped"] = "OPEN", true }), unsettled},
		"running":                   {row(func(r map[string]any) { r["owns_pr"], r["pr_state"], r["terminal_state"] = false, nil, "working" }), unsettled},
		"superseded and silent": {row(func(r map[string]any) {
			r["owns_pr"], r["pr_state"], r["terminal_state"], r["window_end_ms"] = false, nil, "working", 5.0
		}), unmerged},
	} {
		if got := settle(c.row); got != c.want {
			t.Errorf("%s: settle = %d, want %d", name, got, c.want)
		}
	}
}

func TestConcludeRefusesWithoutRows(t *testing.T) {
	f := newFixture(t)
	tr, _ := f.cheapWins(5)
	tr.StartedTS = f.env.Now().UnixMilli() - 61*dayMS
	f.seed(tr)
	if got := f.conclude(nil); got != "" || f.trialState("t-1") != Active || len(f.busRows()) != 0 {
		t.Errorf("empty store: stderr %q, state %s", got, f.trialState("t-1"))
	}
}

// burnTrial seeds a trial of arms (in that order) whose runs all merge with
// equal rework, at the given burn per merged PR, and returns the winner.
func (f *fixture) burnTrial(arms [2]string, burns [2]float64) string {
	f.t.Helper()
	tr := trialFor("t-1", trialCohortSpec)
	tr.Arms = arms[:]
	tr.StartedTS = f.env.Now().UnixMilli()
	a, b := committed(&tr, arms[0], 5), committed(&tr, arms[1], 5)
	f.seed(tr)
	f.conclude(append(armRows(a, burn(burns[0])), armRows(b, burn(burns[1]))...))
	if f.trialState("t-1") != Concluded {
		f.t.Fatalf("state = %s, want concluded", f.trialState("t-1"))
	}
	return f.load().Routes["claude/standard/"+trialCohortSpec].Default
}

func TestConcludeBothPassPicksLowerBurn(t *testing.T) {
	for name, c := range map[string]struct {
		burns [2]float64
		want  string
	}{
		"first arm cheaper in burn":  {[2]float64{1.0, 1.2}, "cheap"},
		"second arm cheaper in burn": {[2]float64{1.2, 1.0}, "standard"},
		"equal burn, cheaper class":  {[2]float64{1.0, 1.0}, "cheap"},
	} {
		if got := newFixture(t).burnTrial([2]string{"cheap", "standard"}, c.burns); got != c.want {
			t.Errorf("%s: winner = %s, want %s", name, got, c.want)
		}
	}
	if got := newFixture(t).burnTrial([2]string{"standard", "cheap"}, [2]float64{1.0, 1.0}); got != "cheap" {
		t.Errorf("equal burn, cheaper class second: winner = %s, want cheap", got)
	}
}

func TestPromoteSameClassThenRevertLeavesTheRoute(t *testing.T) {
	f := newFixture(t)
	_, rows := f.cheapWins(5)
	f.conclude(rows)
	key := "claude/standard/" + trialCohortSpec
	if err := Promote("claude", "standard", trialCohortSpec, "cheap", "", nil, f.env); err != nil {
		t.Fatal(err)
	}
	if r := f.load().Routes[key]; r.Default != "cheap" || len(r.History) != 1 {
		t.Fatalf("after promote: %+v", r)
	}
	if err := Revert("claude", "standard", trialCohortSpec, "", f.env); err != nil {
		t.Fatal(err)
	}
	if r := f.load().Routes[key]; r.Default != "" || !r.IsVetoed("cheap") {
		t.Errorf("after revert: %+v, want no default and cheap vetoed", r)
	}
}

func TestConcludedTierClassPushesNothing(t *testing.T) {
	f := newFixture(t)
	if got := f.burnTrial([2]string{"cheap", "standard"}, [2]float64{1.2, 1.0}); got != "standard" {
		t.Fatalf("winner = %s, want standard", got)
	}
	key := "claude/standard/" + routeCohort
	if r := f.load().Routes[key]; len(r.History) != 0 {
		t.Fatalf("concluded to the tier class: %+v, want no history entry", r)
	}
	if err := Revert("claude", "standard", routeCohort, "", f.env); err == nil || !strings.Contains(err.Error(), "no route change to revert") {
		t.Fatalf("revert err = %v, want no route change to revert", err)
	}
	if r := f.load().Routes[key]; r.IsVetoed("standard") {
		t.Errorf("route = %+v, want the tier class not vetoed", r)
	}
}
