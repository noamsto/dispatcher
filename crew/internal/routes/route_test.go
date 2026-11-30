package routes

import (
	"strings"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/classes"
)

const routeCohort = "plan=provided,spec_clean=true"

// tierModel is the model the claude standard tier class resolves to today.
func (f *fixture) tierModel() string {
	f.t.Helper()
	s, err := f.env.LoadSettings()
	if err != nil {
		f.t.Fatal(err)
	}
	models, err := armModels(f.env, s, "claude", []string{"standard"})
	if err != nil {
		f.t.Fatal(err)
	}
	return models["standard"]
}

// tierRows is n merged recent runs of the tier class model.
func (f *fixture) tierRows(n int, rework float64) []any {
	var rows []any
	for range n {
		rows = append(rows, map[string]any{
			"engine": "claude", "tier": "standard", "model": f.tierModel(), "owns_pr": true, "pr_state": "MERGED",
			"rework_count": rework, "t0_ms": float64(f.env.Now().UnixMilli() - dayMS),
		})
	}
	return rows
}

func TestPromoteWritesAnOwnerForcedRoute(t *testing.T) {
	f := newFixture(t)
	if err := Promote("claude", "standard", "spec_clean=true,plan=provided", "cheap", "", f.tierRows(6, 0.5), f.env); err != nil {
		t.Fatal(err)
	}
	r := f.load().Routes["claude/standard/"+routeCohort]
	if r.Default != "cheap" || r.Trial != "" || r.suspended() || len(r.History) != 1 {
		t.Fatalf("route = %+v", r)
	}
	if c := r.History[0]; c.From != "standard" || c.To != "cheap" || c.By != "promote" {
		t.Errorf("change = %+v", c)
	}
	if b := r.Baseline; b == nil || b.Source != "advise" || b.LoserMerge != 1 || b.WinnerRework != 0.5 {
		t.Errorf("baseline = %+v", r.Baseline)
	}
	var kinds []string
	for _, row := range f.busRows() {
		kinds = append(kinds, row["kind"].(string))
		if body, _ := row["body"].(string); !strings.HasPrefix(body, "route claude standard "+routeCohort+": standard → cheap (promote); baseline from ") {
			t.Errorf("body = %q", body)
		}
	}
	if strings.Join(kinds, ",") != "msg,decision" {
		t.Errorf("bus kinds = %v", kinds)
	}
}

func TestPromoteBaselineNeedsFiveRecentRuns(t *testing.T) {
	f := newFixture(t)
	rows := f.tierRows(4, 0)
	old := f.tierRows(3, 0)
	for _, r := range old {
		r.(map[string]any)["t0_ms"] = float64(f.env.Now().UnixMilli() - 61*dayMS)
	}
	if err := Promote("claude", "standard", routeCohort, "cheap", "", append(rows, old...), f.env); err != nil {
		t.Fatal(err)
	}
	if r := f.load().Routes["claude/standard/"+routeCohort]; r.Baseline != nil {
		t.Errorf("baseline = %+v, want none", r.Baseline)
	}
	if body, _ := f.busRows()[0]["body"].(string); !strings.Contains(body, "no baseline: fewer than 5 rated runs") {
		t.Errorf("body = %q", body)
	}
}

func TestPromoteBaselineNamesUnmeasuredRework(t *testing.T) {
	f := newFixture(t)
	rows := f.tierRows(6, 0)
	for _, r := range rows {
		delete(r.(map[string]any), "rework_count")
	}
	if err := Promote("claude", "standard", routeCohort, "cheap", "", rows, f.env); err != nil {
		t.Fatal(err)
	}
	if body, _ := f.busRows()[0]["body"].(string); !strings.Contains(body, "no baseline: rework is unmeasured") {
		t.Errorf("body = %q", body)
	}
}

func TestPromoteRefusals(t *testing.T) {
	f := newFixture(t)
	key := "claude/standard/plan=provided"
	if err := Save(StatePath(f.env.Getenv), State{Routes: map[string]Route{key: {Entry: classes.Entry{Default: "cheap"}}}}); err != nil {
		t.Fatal(err)
	}
	before := f.bytes(StatePath(f.env.Getenv))
	for name, c := range map[string]struct {
		engine, tier, cohort, class string
		want                        string
	}{
		"engine":    {"codex", "standard", routeCohort, "cheap", "claude-only"},
		"tier deep": {"claude", "deep", routeCohort, "premium", "standard and trivial tiers only"},
		"tier":      {"claude", "bogus", routeCohort, "cheap", "no tier bogus"},
		"cohort":    {"claude", "standard", "bogus=1", "cheap", "unknown key"},
		"conflict":  {"claude", "standard", "spec_clean=true", "standard", "conflicting routes: claude/standard/spec_clean=true overlaps existing route " + key},
	} {
		err := Promote(c.engine, c.tier, c.cohort, c.class, "", nil, f.env)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", name, err, c.want)
		}
	}
	if f.bytes(StatePath(f.env.Getenv)) != before || len(f.busRows()) != 0 {
		t.Error("a refused promote changed state or announced")
	}

	// A class the settings exclude is refused on a tier routing covers; it gets
	// its own fixture so the narrowed admits do not reach the cases above.
	t.Run("class", func(t *testing.T) {
		f := newFixture(t)
		f.withSettings(tierAdmits("standard", "premium"))
		err := Promote("claude", "standard", routeCohort, "cheap", "", nil, f.env)
		if err == nil || !strings.Contains(err.Error(), "not admitted") {
			t.Errorf("err = %v, want %q", err, "not admitted")
		}
		if got := f.bytes(StatePath(f.env.Getenv)); got != "" {
			t.Errorf("route-state written despite refusal: %q", got)
		}
		if n := len(f.busRows()); n != 0 {
			t.Errorf("bus rows = %d, want 0", n)
		}
	})
	if err := Promote("claude", "standard", "plan=provided,spec_clean=true", "standard", "", nil, f.env); err != nil {
		t.Errorf("a more specific route conflicts: %v", err)
	}
}

func TestPromoteClearsVetoAndSuspension(t *testing.T) {
	f := newFixture(t)
	key := "claude/standard/" + routeCohort
	route := Route{Entry: classes.Entry{Default: "standard", Vetoed: []string{"cheap"}}, Suspended: []byte(`{"why":"drift"}`), Stale: true, Baseline: &Baseline{Source: "trial"}}
	if err := Save(StatePath(f.env.Getenv), State{Routes: map[string]Route{key: route}}); err != nil {
		t.Fatal(err)
	}
	if err := Promote("claude", "standard", routeCohort, "cheap", "", nil, f.env); err != nil {
		t.Fatal(err)
	}
	r := f.load().Routes[key]
	if r.Default != "cheap" || r.suspended() || r.Stale || r.IsVetoed("cheap") || r.Baseline != nil || r.History[0].From != "standard" {
		t.Errorf("route = %+v", r)
	}
}

func TestPromoteRevertRestoredDefaultIsNotVetoed(t *testing.T) {
	f := newFixture(t)
	key := "claude/standard/" + routeCohort
	tr, rows := f.cheapWins(5)
	for _, class := range []string{"cheap", "standard", "cheap"} {
		if err := Promote("claude", "standard", routeCohort, class, "", nil, f.env); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := Revert("claude", "standard", routeCohort, "", f.env); err != nil {
			t.Fatal(err)
		}
	}
	if r := f.load().Routes[key]; r.Default != "cheap" || r.IsVetoed("cheap") {
		t.Fatalf("after two reverts: %+v, want cheap as default and not vetoed", r)
	}
	if got := f.conclude(rows); strings.Contains(got, "vetoed") || f.trialState(tr.ID) != Concluded {
		t.Errorf("conclude = %q, trial = %s, want a later cheap win applied", got, f.trialState(tr.ID))
	}
}

func TestRevertToTierClassUnvetoesIt(t *testing.T) {
	f := newFixture(t)
	key := "claude/standard/" + routeCohort
	for _, class := range []string{"cheap", "standard"} {
		if err := Promote("claude", "standard", routeCohort, class, "", nil, f.env); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := Revert("claude", "standard", routeCohort, "", f.env); err != nil {
			t.Fatal(err)
		}
	}
	if r := f.load().Routes[key]; r.Default != "" || r.IsVetoed("standard") || !r.IsVetoed("cheap") {
		t.Errorf("route = %+v, want the tier class standard unvetoed", r)
	}
}

func TestPromoteToCurrentDefaultClearsVeto(t *testing.T) {
	f := newFixture(t)
	key := "claude/standard/" + routeCohort
	route := Route{Entry: classes.Entry{Default: "cheap", Vetoed: []string{"cheap"}}}
	if err := Save(StatePath(f.env.Getenv), State{Routes: map[string]Route{key: route}}); err != nil {
		t.Fatal(err)
	}
	if err := Promote("claude", "standard", routeCohort, "cheap", "", nil, f.env); err != nil {
		t.Fatal(err)
	}
	r := f.load().Routes[key]
	if r.IsVetoed("cheap") || r.Default != "cheap" || len(r.History) != 0 {
		t.Errorf("route = %+v, want cheap unvetoed with no history entry", r)
	}
}

func TestPromoteRepoScope(t *testing.T) {
	f := newFixture(t)
	if err := Promote("claude", "standard", routeCohort, "cheap", "o/r", nil, f.env); err != nil {
		t.Fatal(err)
	}
	st := f.load()
	if len(st.Routes) != 0 || st.RepoRoutes["o/r"]["claude/standard/"+routeCohort].Default != "cheap" {
		t.Errorf("routes = %+v, repo_routes = %+v", st.Routes, st.RepoRoutes)
	}
	if body, _ := f.busRows()[0]["body"].(string); !strings.Contains(body, "(repo o/r)") {
		t.Errorf("body = %q", body)
	}
}

func TestRevertPopsAndVetoes(t *testing.T) {
	f := newFixture(t)
	key := "claude/standard/" + routeCohort
	if err := Promote("claude", "standard", routeCohort, "cheap", "", nil, f.env); err != nil {
		t.Fatal(err)
	}
	if err := Promote("claude", "standard", routeCohort, "premium", "", nil, f.env); err != nil {
		t.Fatal(err)
	}
	if err := Revert("claude", "standard", routeCohort, "", f.env); err != nil {
		t.Fatal(err)
	}
	r := f.load().Routes[key]
	if r.Default != "cheap" || len(r.History) != 1 || !r.IsVetoed("premium") {
		t.Fatalf("after first revert: %+v", r)
	}
	if err := Revert("claude", "standard", routeCohort, "", f.env); err != nil {
		t.Fatal(err)
	}
	r = f.load().Routes[key]
	if r.Default != "" || len(r.History) != 0 || !r.IsVetoed("premium") || !r.IsVetoed("cheap") || r.Baseline != nil {
		t.Errorf("after second revert: %+v", r)
	}
	if err := Revert("claude", "standard", routeCohort, "", f.env); err == nil || !strings.Contains(err.Error(), "no route change to revert") {
		t.Errorf("third revert err = %v", err)
	}
	rows := f.busRows()
	if body, _ := rows[len(rows)-1]["body"].(string); !strings.Contains(body, "cheap → standard (revert); cheap vetoed for auto-routing") {
		t.Errorf("body = %q", body)
	}
}

func TestRouteWritersRefuseInWorker(t *testing.T) {
	f := newFixture(t)
	f.vars["CREW_WORKER_ID"] = "worker:x"
	if err := Promote("claude", "standard", routeCohort, "cheap", "", nil, f.env); err != errWorker {
		t.Errorf("Promote err = %v", err)
	}
	if err := Revert("claude", "standard", routeCohort, "", f.env); err != errWorker {
		t.Errorf("Revert err = %v", err)
	}
}

func TestPromoteTierClassFirstPushesNothing(t *testing.T) {
	f := newFixture(t)
	key := "claude/standard/" + routeCohort
	if err := Promote("claude", "standard", routeCohort, "standard", "", nil, f.env); err != nil {
		t.Fatal(err)
	}
	if r := f.load().Routes[key]; len(r.History) != 0 {
		t.Fatalf("after promote to the tier class: %+v, want no history entry", r)
	}
	if err := Revert("claude", "standard", routeCohort, "", f.env); err == nil || !strings.Contains(err.Error(), "no route change to revert") {
		t.Fatalf("revert err = %v, want no route change to revert", err)
	}
	if r := f.load().Routes[key]; r.IsVetoed("standard") {
		t.Errorf("route = %+v, want the tier class not vetoed", r)
	}
}

func TestRevertOfLegacyNoOpEntryDoesNotVetoTierClass(t *testing.T) {
	f := newFixture(t)
	key := "claude/standard/" + routeCohort
	route := Route{Entry: classes.Entry{Default: "standard", History: []classes.Change{{From: "standard", To: "standard", By: "promote"}}}}
	if err := Save(StatePath(f.env.Getenv), State{Routes: map[string]Route{key: route}}); err != nil {
		t.Fatal(err)
	}
	if err := Revert("claude", "standard", routeCohort, "", f.env); err != nil {
		t.Fatal(err)
	}
	if r := f.load().Routes[key]; r.IsVetoed("standard") || len(r.History) != 0 {
		t.Errorf("route = %+v, want the tier class not vetoed and the no-op entry popped", r)
	}
	if body, _ := f.busRows()[0]["body"].(string); strings.Contains(body, "vetoed") {
		t.Errorf("body = %q, want no veto note", body)
	}
}
