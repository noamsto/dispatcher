package routes

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/classes"
	"github.com/noamsto/dispatcher/crew/internal/lock"
)

const driftKey = "claude/standard/" + routeCohort

// routedRun is a rated run stamped with key, merged or closed, newest first by i.
func (f *fixture) routedRun(i int, merged bool, rework float64, repo, key string) map[string]any {
	state := "CLOSED"
	if merged {
		state = "MERGED"
	}
	row := map[string]any{
		"engine": "claude", "tier": "standard", "model": "m", "owns_pr": true, "pr_state": state,
		"rework_count": rework, "t0_ms": float64(f.env.Now().UnixMilli() - int64(i)*1000),
		"route": map[string]any{"rule": key},
	}
	if repo != "" {
		row["repo"] = repo
	}
	return row
}

// routedRuns is n runs of driftKey, the first mergedCount merged.
func (f *fixture) routedRuns(n, mergedCount int, rework float64) []any {
	var rows []any
	for i := range n {
		rows = append(rows, f.routedRun(i, i < mergedCount, rework, "", driftKey))
	}
	return rows
}

func (f *fixture) saveRoutes(st State) {
	f.t.Helper()
	if err := os.MkdirAll(classes.DataDir(f.env.Getenv), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := Save(StatePath(f.env.Getenv), st); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) drift(rows []any) string {
	f.t.Helper()
	var stderr bytes.Buffer
	Drift(rows, f.env, &stderr)
	return stderr.String()
}

func trialRoute(baseline Baseline) Route {
	return Route{Entry: classes.Entry{Default: "cheap"}, Trial: "t-1", Baseline: &baseline}
}

func TestDriftSuspendsTrialRouteBelowLoserMerge(t *testing.T) {
	f := newFixture(t)
	f.saveRoutes(State{Routes: map[string]Route{driftKey: trialRoute(Baseline{Source: "trial", LoserMerge: 1, WinnerRework: 0.2})}})

	if got := f.drift(f.routedRuns(5, 4, 0.2)); got != "" {
		t.Errorf("stderr = %q", got)
	}
	r := f.load().Routes[driftKey]
	if !r.suspended() {
		t.Fatalf("route not suspended: %+v", r)
	}
	var why struct {
		Why string `json:"why"`
	}
	if err := json.Unmarshal(r.Suspended, &why); err != nil || !strings.HasPrefix(why.Why, "merge 80% over the last 5 runs, below the trial baseline's 100%") {
		t.Errorf("suspended = %s", r.Suspended)
	}
	kinds := map[string]bool{}
	for _, row := range f.busRows() {
		kinds[row["kind"].(string)] = true
		if body, _ := row["body"].(string); !strings.HasPrefix(body, "route claude standard "+routeCohort+": suspended: merge 80%") || !strings.HasSuffix(body, "undo: crew route revert claude standard "+routeCohort) {
			t.Errorf("body = %q", body)
		}
	}
	if !kinds["msg"] || !kinds["decision"] {
		t.Errorf("bus kinds = %v, want msg and decision", kinds)
	}
}

func TestDriftSuspendsAdviseRouteOnReworkAboveMultiple(t *testing.T) {
	f := newFixture(t)
	r := Route{Entry: classes.Entry{Default: "cheap"}, Baseline: &Baseline{Source: "advise", LoserMerge: 1, WinnerRework: 0.2}}
	f.saveRoutes(State{Routes: map[string]Route{driftKey: r}})

	f.drift(f.routedRuns(5, 5, 0.5))
	if got := f.load().Routes[driftKey]; !got.suspended() {
		t.Fatalf("mean rework 0.5 over baseline 0.2 should suspend: %+v", got)
	}
}

func TestDriftHoldsBelowTheReworkMultiple(t *testing.T) {
	f := newFixture(t)
	r := Route{Entry: classes.Entry{Default: "cheap"}, Baseline: &Baseline{Source: "advise", LoserMerge: 0, WinnerRework: 0.2}}
	f.saveRoutes(State{Routes: map[string]Route{driftKey: r}})

	f.drift(f.routedRuns(5, 5, 0.25))
	if got := f.load().Routes[driftKey]; got.suspended() {
		t.Fatalf("mean rework 0.25 is under 1.5× baseline 0.2 and should hold: %+v", got)
	}
}

func TestDriftWithoutBaselineNeverSuspends(t *testing.T) {
	f := newFixture(t)
	f.saveRoutes(State{Routes: map[string]Route{driftKey: {Entry: classes.Entry{Default: "cheap"}}}})

	if got := f.drift(f.routedRuns(5, 0, 9)); got != "" {
		t.Errorf("stderr = %q", got)
	}
	if got := f.load().Routes[driftKey]; got.suspended() {
		t.Errorf("route without baseline suspended: %+v", got)
	}
	if rows := f.busRows(); len(rows) != 0 {
		t.Errorf("bus rows = %v, want none", rows)
	}
}

func TestDriftIgnoresRunsBeforeTheRoutesSince(t *testing.T) {
	f := newFixture(t)
	r := trialRoute(Baseline{Source: "trial", LoserMerge: 1})
	r.Since = f.env.Now().UnixMilli() + 1 // a re-promote after the bad runs
	f.saveRoutes(State{Routes: map[string]Route{driftKey: r}})

	f.drift(f.routedRuns(5, 0, 0))
	if got := f.load().Routes[driftKey]; got.suspended() {
		t.Errorf("runs from before the route's since judged it: %+v", got)
	}
}

func TestDriftNeedsAFullWindow(t *testing.T) {
	f := newFixture(t)
	f.saveRoutes(State{Routes: map[string]Route{driftKey: trialRoute(Baseline{Source: "trial", LoserMerge: 1})}})

	f.drift(f.routedRuns(4, 0, 0))
	if got := f.load().Routes[driftKey]; got.suspended() {
		t.Errorf("four runs should not judge drift: %+v", got)
	}
}

func TestDriftHealthyRouteHolds(t *testing.T) {
	f := newFixture(t)
	f.saveRoutes(State{Routes: map[string]Route{driftKey: trialRoute(Baseline{Source: "trial", LoserMerge: 0.8, WinnerRework: 0.5})}})

	f.drift(f.routedRuns(5, 4, 0.5))
	if got := f.load().Routes[driftKey]; got.suspended() {
		t.Errorf("route at its baseline suspended: %+v", got)
	}
}

func TestDriftGlobalRouteIgnoresRunsAnsweredByRepoRoute(t *testing.T) {
	f := newFixture(t)
	f.saveRoutes(State{
		Routes:     map[string]Route{driftKey: trialRoute(Baseline{Source: "trial", LoserMerge: 1})},
		RepoRoutes: map[string]map[string]Route{"o/r": {driftKey: trialRoute(Baseline{Source: "trial", LoserMerge: 1})}},
	})
	var rows []any
	for i := range 5 {
		rows = append(rows, f.routedRun(i, false, 0, "O/R", driftKey)) // the sweep keeps the origin's case
	}

	f.drift(rows)
	st := f.load()
	if st.Routes[driftKey].suspended() {
		t.Errorf("global route judged on the repo route's runs: %+v", st.Routes[driftKey])
	}
	if !st.RepoRoutes["o/r"][driftKey].suspended() {
		t.Errorf("repo route did not drift on its own runs: %+v", st.RepoRoutes["o/r"][driftKey])
	}
}

func TestMarkStaleWhenTheBeatenClassMoves(t *testing.T) {
	f := newFixture(t)
	f.saveRoutes(State{Routes: map[string]Route{driftKey: {Entry: classes.Entry{Default: "cheap"}, Baseline: &Baseline{Source: "advise"}}}})
	MarkStale(f.env, &bytes.Buffer{}) // the first check only records the defaults it sees
	f.setClassDefault("claude", "standard", "premium")

	var stderr bytes.Buffer
	MarkStale(f.env, &stderr)
	if r := f.load().Routes[driftKey]; !r.Stale {
		t.Fatalf("route not marked stale when its tier class moved: %+v", r)
	}
	found := false
	for _, row := range f.busRows() {
		body, _ := row["body"].(string)
		if strings.Contains(body, "stale: @standard was promoted since this route replaced it; re-trial: crew trial start claude standard --cohort "+routeCohort+" --arms cheap,standard") {
			found = true
		}
	}
	if !found {
		t.Errorf("no re-trial proposal in bus rows %v", f.busRows())
	}
}

func TestMarkStaleRetriesAfterBusyLock(t *testing.T) {
	f := newFixture(t)
	f.saveRoutes(State{Routes: map[string]Route{driftKey: {Entry: classes.Entry{Default: "cheap"}, Baseline: &Baseline{Source: "advise"}}}})
	MarkStale(f.env, &bytes.Buffer{})
	f.setClassDefault("claude", "standard", "premium")

	f.holdLock()
	var stderr bytes.Buffer
	MarkStale(f.env, &stderr)
	if r := f.load().Routes[driftKey]; r.Stale || !strings.Contains(stderr.String(), "busy") {
		t.Fatalf("busy lock: stale = %v, stderr = %q", r.Stale, stderr.String())
	}

	lock.Release(filepath.Join(classes.DataDir(f.env.Getenv), classes.LockName))
	MarkStale(f.env, &bytes.Buffer{})
	if r := f.load().Routes[driftKey]; !r.Stale {
		t.Errorf("the lost mark was not retried after the lock freed: %+v", r)
	}
}

func TestMarkStaleSkipsUnusableClassState(t *testing.T) {
	f := newFixture(t)
	f.saveRoutes(State{Routes: map[string]Route{driftKey: {Entry: classes.Entry{Default: "cheap"}, Baseline: &Baseline{Source: "advise"}}}})
	MarkStale(f.env, &bytes.Buffer{})
	f.setClassDefault("claude", "standard", "premium")
	if err := os.WriteFile(classes.StatePath(f.env.Getenv), []byte(`{nope`), 0o644); err != nil {
		t.Fatal(err)
	}

	var stderr bytes.Buffer
	MarkStale(f.env, &stderr)
	if r := f.load().Routes[driftKey]; r.Stale || !strings.Contains(stderr.String(), "unusable") {
		t.Errorf("corrupt class-state marked the route stale = %v, stderr = %q", r.Stale, stderr.String())
	}
}

func TestMarkStaleIgnoresTheWinningClass(t *testing.T) {
	f := newFixture(t)
	tr := trialFor("t-1", routeCohort)
	f.saveRoutes(State{Trials: []Trial{tr}, Routes: map[string]Route{driftKey: {Entry: classes.Entry{Default: "cheap"}, Trial: "t-1"}}})
	MarkStale(f.env, &bytes.Buffer{})
	f.setClassDefault("claude", "cheap", "premium")

	MarkStale(f.env, &bytes.Buffer{})
	if r := f.load().Routes[driftKey]; r.Stale {
		t.Errorf("a promotion of the winning class marked the route stale: %+v", r)
	}
}

func TestMarkStaleTrialRouteBeatenByItsLoser(t *testing.T) {
	f := newFixture(t)
	tr := trialFor("t-1", routeCohort)
	f.saveRoutes(State{Trials: []Trial{tr}, Routes: map[string]Route{driftKey: {Entry: classes.Entry{Default: "cheap"}, Trial: "t-1"}}})
	MarkStale(f.env, &bytes.Buffer{})
	f.setClassDefault("claude", "standard", "premium")

	MarkStale(f.env, &bytes.Buffer{})
	if r := f.load().Routes[driftKey]; !r.Stale {
		t.Errorf("a promotion of the beaten arm did not mark the trial route stale: %+v", r)
	}
}

func TestRouteReportShowsSuspendedStaleAndBaselineSource(t *testing.T) {
	f := newFixture(t)
	stale := Route{Entry: classes.Entry{Default: "cheap"}, Baseline: &Baseline{Source: "advise", LoserMerge: 1, WinnerRework: 0.5}, Stale: true}
	suspended := trialRoute(Baseline{Source: "trial", LoserMerge: 1, WinnerRework: 0.2})
	suspended.Suspended = json.RawMessage(`{"ts":1,"why":"merge 60% over the last 5 runs"}`)
	f.saveRoutes(State{
		Routes: map[string]Route{
			"claude/standard/plan=provided":   suspended,
			"claude/standard/plan=required":   stale,
			"claude/standard/spec_clean=true": {Entry: classes.Entry{Default: "cheap"}},
		},
	})

	got := strings.Join(RouteReportLines(f.env), "\n")
	for _, want := range []string{
		"claude standard plan=provided: @cheap, baseline trial: merge 100%, rework 0.2; suspended: merge 60% over the last 5 runs",
		"claude standard plan=required: @cheap, baseline advise: merge 100%, rework 0.5; stale: re-trial proposed",
		"claude standard spec_clean=true: @cheap, no baseline, drift off",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("report lacks %q:\n%s", want, got)
		}
	}
}

func TestRouteReportIsNilWithoutRoutes(t *testing.T) {
	f := newFixture(t)
	if lines := RouteReportLines(f.env); lines != nil {
		t.Errorf("lines = %v, want nil", lines)
	}
}

// setClassDefault writes engine/class's default into class-state.
func (f *fixture) setClassDefault(engine, class, model string) {
	f.t.Helper()
	f.setClassEntry(engine, class, classes.Entry{Default: model})
}

// setClassEntry writes engine/class's entry into class-state.
func (f *fixture) setClassEntry(engine, class string, e classes.Entry) {
	f.t.Helper()
	path := classes.StatePath(f.env.Getenv)
	if err := os.MkdirAll(classes.DataDir(f.env.Getenv), 0o755); err != nil {
		f.t.Fatal(err)
	}
	doc := map[string]map[string]classes.Entry{engine: {class: e}}
	data, err := json.Marshal(doc)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func TestMarkStaleFirstCheckJudgesByClassHistory(t *testing.T) {
	for _, tc := range []struct {
		name      string
		since, ts int64
		stale     bool
	}{
		{"change after since", 1000, 2000, true},
		{"change before since", 2000, 1000, false},
		{"route without since", 0, 2000, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.saveRoutes(State{Routes: map[string]Route{driftKey: {Entry: classes.Entry{Default: "cheap"}, Baseline: &Baseline{Source: "advise"}, Since: tc.since}}})
			f.setClassEntry("claude", "standard", classes.Entry{Default: "premium", History: []classes.Change{{From: "cheap", To: "premium", TS: tc.ts, By: "promote"}}})

			MarkStale(f.env, &bytes.Buffer{})
			if r := f.load().Routes[driftKey]; r.Stale != tc.stale {
				t.Errorf("Stale = %v, want %v: %+v", r.Stale, tc.stale, r)
			}
			if !tc.stale {
				return
			}
			found := false
			for _, row := range f.busRows() {
				body, _ := row["body"].(string)
				if strings.Contains(body, "stale: @standard was promoted since this route replaced it") {
					found = true
				}
			}
			if !found {
				t.Errorf("no stale announcement in bus rows %v", f.busRows())
			}
		})
	}
}

func TestMarkStaleFailedSettingsDoesNotStopThePass(t *testing.T) {
	f := newFixture(t)
	other := "claude/standard/spec_clean=true"
	route := Route{Entry: classes.Entry{Default: "cheap"}, Baseline: &Baseline{Source: "advise"}}
	f.saveRoutes(State{Routes: map[string]Route{driftKey: route, other: route}})
	MarkStale(f.env, &bytes.Buffer{})
	f.setClassDefault("claude", "standard", "premium")

	good := f.env.Settings
	f.env.Settings = func() ([]byte, error) { return nil, errors.New("unreadable") }
	var stderr bytes.Buffer
	MarkStale(f.env, &stderr)
	if n := strings.Count(stderr.String(), "unreadable"); n != 2 {
		t.Errorf("unreadable reported %d times, want 2 (both routes attempted): %q", n, stderr.String())
	}

	f.env.Settings = good
	MarkStale(f.env, &bytes.Buffer{})
	for _, key := range []string{driftKey, other} {
		if r := f.load().Routes[key]; !r.Stale {
			t.Errorf("route %s not marked stale on the retry: %+v", key, r)
		}
	}
}
