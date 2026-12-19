package data

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func readTestdata(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatalf("reading testdata/%s: %v", name, err)
	}
	return b
}

func baseConfig() Config {
	return Config{
		Crew:              []string{"crew"},
		DispatchConfigBin: "dispatch-config",
		RefreshBudget:     "refresh-budget",
		Git:               "git",
		Now:               1790000000,
	}
}

// allOKRunner returns a FakeRunner whose five JSON sources all succeed with
// the captured contract fixtures, and whose `crews` call reports no live
// crew (empty roster).
func allOKRunner(t *testing.T) *FakeRunner {
	t.Helper()
	return &FakeRunner{
		Responses: map[string]FakeResponse{
			"dispatch-config --show-origin":  {Stdout: readTestdata(t, "settings_show_origin.json")},
			"dispatch-config --layers":       {Stdout: readTestdata(t, "settings_layers.json")},
			"refresh-budget --report --json": {Stdout: readTestdata(t, "budget_report.json")},
			"crew retro --report --json":     {Stdout: []byte("")},
			"crew rate --report --json":      {Stdout: readTestdata(t, "rate_report.json")},
			"crew crews":                     {Stdout: []byte("crew_id\tlast_event_s\tfirst_event_s\tworkers\tpid\talive\n")},
		},
	}
}

// stubRosterLive copies each "crew roster <id> --peers" response onto
// "crew roster --live <id>". Peer rows and a live key are removed from a
// parsed array. An error or unparseable body is copied unchanged. A Wait is
// not copied, and an existing --live key is left alone.
func stubRosterLive(r *FakeRunner) {
	type liveStub struct {
		key  string
		resp FakeResponse
	}
	var add []liveStub
	for key, resp := range r.Responses {
		id, ok := rosterPeersID(key)
		if !ok {
			continue
		}
		liveKey := "crew roster --live " + id
		if _, exists := r.Responses[liveKey]; exists {
			continue
		}
		resp.Wait = nil
		if resp.Err == nil {
			resp.Stdout = rosterLiveStdout(resp.Stdout)
		}
		add = append(add, liveStub{liveKey, resp})
	}
	for _, s := range add {
		r.Responses[s.key] = s.resp
	}
}

func rosterPeersID(key string) (string, bool) {
	const prefix = "crew roster "
	const suffix = " --peers"
	if !strings.HasPrefix(key, prefix) || !strings.HasSuffix(key, suffix) {
		return "", false
	}
	id := strings.TrimSuffix(strings.TrimPrefix(key, prefix), suffix)
	if id == "" || strings.Contains(id, " ") {
		return "", false
	}
	return id, true
}

func rosterLiveStdout(stdout []byte) []byte {
	var rows []map[string]any
	if err := json.Unmarshal(stdout, &rows); err != nil {
		return stdout
	}
	kept := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		if peer, _ := row["peer"].(bool); peer {
			continue
		}
		delete(row, "live")
		kept = append(kept, row)
	}
	out, err := json.Marshal(kept)
	if err != nil {
		return stdout
	}
	return out
}

func TestCollectAllSourcesOK(t *testing.T) {
	r := allOKRunner(t)
	snap := Collect(context.Background(), r, baseConfig())

	if snap.Now != 1790000000 {
		t.Errorf("Now = %d, want 1790000000", snap.Now)
	}
	if snap.Settings.Error != nil {
		t.Errorf("Settings.Error = %v, want nil", *snap.Settings.Error)
	}
	if len(snap.Settings.Rows) == 0 {
		t.Errorf("expected settings rows, got none")
	}
	if snap.Budget.Error != nil {
		t.Errorf("Budget.Error = %v, want nil", *snap.Budget.Error)
	}
	if snap.Budget.Report == nil || snap.Budget.Report.Engines["claude"] == nil {
		t.Errorf("expected a claude budget engine")
	}
	if snap.Runs.RetroError != nil {
		t.Errorf("RetroError = %v, want nil", *snap.Runs.RetroError)
	}
	if snap.Runs.Retro == nil || len(snap.Runs.Retro.Rows) != 0 {
		t.Errorf("expected the empty retro report for empty stdout, got %+v", snap.Runs.Retro)
	}
	if snap.Runs.RatingsError != nil {
		t.Errorf("RatingsError = %v, want nil", *snap.Runs.RatingsError)
	}
	if len(snap.Runs.Ratings) == 0 {
		t.Errorf("expected pass-through ratings JSON")
	}
	if snap.Roster.Error != nil {
		t.Errorf("Roster.Error = %v, want nil", *snap.Roster.Error)
	}
	if len(snap.Roster.Crews) != 0 {
		t.Errorf("expected no live crews, got %d", len(snap.Roster.Crews))
	}
}

// TestEachSourceDegradesAlone checks that a failing source degrades only its
// own pane; every other pane still collects normally.
func TestEachSourceDegradesAlone(t *testing.T) {
	cases := []struct {
		name string
		key  string
	}{
		{"settings", "dispatch-config --show-origin"},
		{"budget", "refresh-budget --report --json"},
		{"retro", "crew retro --report --json"},
		{"ratings", "crew rate --report --json"},
		{"roster", "crew crews"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := allOKRunner(t)
			r.Responses[tc.key] = FakeResponse{Stderr: []byte("boom\n"), Err: FakeExitError{Code: 1}}
			snap := Collect(context.Background(), r, baseConfig())

			switch tc.name {
			case "settings":
				if snap.Settings.Error == nil || *snap.Settings.Error != "boom" {
					t.Errorf("Settings.Error = %v, want \"boom\"", snap.Settings.Error)
				}
				if snap.Budget.Error != nil || snap.Runs.RetroError != nil || snap.Roster.Error != nil {
					t.Errorf("a settings failure must not degrade other panes: %+v", snap)
				}
			case "budget":
				if snap.Budget.Error == nil || *snap.Budget.Error != "boom" {
					t.Errorf("Budget.Error = %v, want \"boom\"", snap.Budget.Error)
				}
				if snap.Settings.Error != nil || snap.Runs.RetroError != nil || snap.Roster.Error != nil {
					t.Errorf("a budget failure must not degrade other panes: %+v", snap)
				}
			case "retro":
				if snap.Runs.RetroError == nil || *snap.Runs.RetroError != "boom" {
					t.Errorf("RetroError = %v, want \"boom\"", snap.Runs.RetroError)
				}
				if snap.Settings.Error != nil || snap.Budget.Error != nil || snap.Roster.Error != nil {
					t.Errorf("a retro failure must not degrade other panes: %+v", snap)
				}
			case "ratings":
				if snap.Runs.RatingsError == nil || *snap.Runs.RatingsError != "boom" {
					t.Errorf("RatingsError = %v, want \"boom\"", snap.Runs.RatingsError)
				}
				if snap.Settings.Error != nil || snap.Budget.Error != nil || snap.Roster.Error != nil {
					t.Errorf("a ratings failure must not degrade other panes: %+v", snap)
				}
			case "roster":
				if snap.Roster.Error == nil || *snap.Roster.Error != "boom" {
					t.Errorf("Roster.Error = %v, want \"boom\"", snap.Roster.Error)
				}
				if snap.Settings.Error != nil || snap.Budget.Error != nil || snap.Runs.RetroError != nil {
					t.Errorf("a roster failure must not degrade other panes: %+v", snap)
				}
			}
		})
	}
}

func TestSourceFailureWithNoStderrReportsExitCode(t *testing.T) {
	r := allOKRunner(t)
	r.Responses["dispatch-config --show-origin"] = FakeResponse{Err: FakeExitError{Code: 3}}
	snap := Collect(context.Background(), r, baseConfig())
	if snap.Settings.Error == nil || *snap.Settings.Error != "exit 3" {
		t.Errorf("Settings.Error = %v, want \"exit 3\"", snap.Settings.Error)
	}
}

func TestRetroEmptyStdoutIsEmptyReportNotFailure(t *testing.T) {
	r := allOKRunner(t) // already stubs retro with empty stdout, rc 0
	snap := Collect(context.Background(), r, baseConfig())
	if snap.Runs.RetroError != nil {
		t.Fatalf("RetroError = %v, want nil", *snap.Runs.RetroError)
	}
	if snap.Runs.Retro == nil {
		t.Fatal("expected the empty retro report, got nil")
	}
	want := `{"tags":[],"unknown":[],"rows":[]}`
	got, _ := json.Marshal(snap.Runs.Retro)
	if string(got) != want {
		t.Errorf("empty retro report = %s, want %s", got, want)
	}
}

// TestRetroReportWithoutRowsField checks that an older crew build whose
// retro --report --json carries no "rows" field does not panic and folds to
// zero rows, not an error.
func TestRetroReportWithoutRowsField(t *testing.T) {
	r := allOKRunner(t)
	r.Responses["crew retro --report --json"] = FakeResponse{Stdout: []byte(`{"tags":[],"unknown":[]}`)}
	snap := Collect(context.Background(), r, baseConfig())
	if snap.Runs.RetroError != nil {
		t.Fatalf("RetroError = %v, want nil", *snap.Runs.RetroError)
	}
	if snap.Runs.Retro == nil || len(snap.Runs.Retro.Rows) != 0 {
		t.Errorf("expected zero rows, got %+v", snap.Runs.Retro)
	}
}

func TestCollectRetroRows(t *testing.T) {
	r := allOKRunner(t)
	r.Responses["crew retro --report --json"] = FakeResponse{Stdout: readTestdata(t, "retro_rows.json")}
	snap := Collect(context.Background(), r, baseConfig())
	if snap.Runs.RetroError != nil {
		t.Fatalf("RetroError = %v, want nil", *snap.Runs.RetroError)
	}
	if len(snap.Runs.Retro.Rows) != 2 {
		t.Fatalf("expected 2 rows, got %d", len(snap.Runs.Retro.Rows))
	}
	run := snap.Runs.Retro.Rows[0]
	if run.Kind != "run" || run.Crew == nil || *run.Crew != "c1" || run.Branch != "feat/x" {
		t.Errorf("unexpected run row: %+v", run)
	}
	if len(run.Notes) != 1 || run.Notes[0].Tag != "gate_thrash" {
		t.Errorf("unexpected run notes: %+v", run.Notes)
	}
}

func TestSnapshotJSONRoundTripsCapturedContract(t *testing.T) {
	r := allOKRunner(t)
	// This fixture's own retro/settings testdata was captured with an empty
	// bus (no events.jsonl), so `crews` alive-only listing is empty too —
	// exactly the scenario the captured snapshot.json fixture describes.
	snap := Collect(context.Background(), r, baseConfig())

	got, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	var gotAny, wantAny map[string]any
	if err := json.Unmarshal(got, &gotAny); err != nil {
		t.Fatalf("unmarshal got: %v", err)
	}
	want := readCapturedSnapshot(t)
	if err := json.Unmarshal(want, &wantAny); err != nil {
		t.Fatalf("unmarshal want: %v", err)
	}
	for _, key := range []string{"now", "settings", "budget", "roster"} {
		if !jsonEqual(t, gotAny[key], wantAny[key]) {
			t.Errorf("snapshot[%q] mismatch:\ngot:  %#v\nwant: %#v", key, gotAny[key], wantAny[key])
		}
	}
}

func readCapturedSnapshot(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("../once/testdata/snapshot.json")
	if err != nil {
		t.Fatalf("reading captured snapshot.json: %v", err)
	}
	return b
}

// TestSettingsLayersUnmarshalFailureWarns checks that a --layers response
// that is valid JSON but fails to unmarshal into Layers is not dropped
// silently — it appends a "layers: <err>" warning instead.
func TestSettingsLayersUnmarshalFailureWarns(t *testing.T) {
	r := allOKRunner(t)
	r.Responses["dispatch-config --layers"] = FakeResponse{Stdout: []byte(`{"base": 123}`)}
	snap := Collect(context.Background(), r, baseConfig())
	if snap.Settings.Error != nil {
		t.Fatalf("Settings.Error = %v, want nil", *snap.Settings.Error)
	}
	if snap.Settings.Layers != nil {
		t.Errorf("Layers = %+v, want nil on unmarshal failure", snap.Settings.Layers)
	}
	var found bool
	for _, w := range snap.Settings.Warnings {
		if strings.HasPrefix(w, "layers: ") {
			found = true
		}
	}
	if !found {
		t.Errorf("Warnings = %v, want a \"layers: ...\" warning", snap.Settings.Warnings)
	}
}

// TestRosterPerCrewFailureSetsError checks that `crew crews` reporting one
// alive crew, but `crew roster <id>` itself failing, surfaces as
// RosterCrew.Error, not an empty (indistinguishable-from-idle) worker list.
func TestRosterPerCrewFailureSetsError(t *testing.T) {
	r := allOKRunner(t)
	r.Responses["crew crews"] = FakeResponse{
		Stdout: []byte("crew_id\tlast_event_s\tfirst_event_s\tworkers\tpid\talive\nc1\t0\t0\t0\t1\tyes\n"),
	}
	r.Responses["crew roster c1 --peers"] = FakeResponse{Stderr: []byte("boom\n"), Err: FakeExitError{Code: 1}}
	r.Responses["crew hold list --crew c1 --json"] = FakeResponse{Stdout: []byte("[]")}
	stubRosterLive(r)
	snap := Collect(context.Background(), r, baseConfig())

	if len(snap.Roster.Crews) != 1 {
		t.Fatalf("expected 1 crew, got %d", len(snap.Roster.Crews))
	}
	c := snap.Roster.Crews[0]
	if c.WorkersError == nil || *c.WorkersError != "boom" {
		t.Errorf("Crew.WorkersError = %v, want \"boom\"", c.WorkersError)
	}
	if len(c.Workers) != 0 {
		t.Errorf("Workers = %+v, want empty on a roster failure", c.Workers)
	}
}

// TestRosterPerCrewUnparseableJSONSetsError checks the "unparseable JSON"
// case: rc 0 but a body that isn't a JSON array.
func TestRosterPerCrewUnparseableJSONSetsError(t *testing.T) {
	r := allOKRunner(t)
	r.Responses["crew crews"] = FakeResponse{
		Stdout: []byte("crew_id\tlast_event_s\tfirst_event_s\tworkers\tpid\talive\nc1\t0\t0\t0\t1\tyes\n"),
	}
	r.Responses["crew roster c1 --peers"] = FakeResponse{Stdout: []byte("not json")}
	r.Responses["crew hold list --crew c1 --json"] = FakeResponse{Stdout: []byte("[]")}
	stubRosterLive(r)
	snap := Collect(context.Background(), r, baseConfig())

	if len(snap.Roster.Crews) != 1 {
		t.Fatalf("expected 1 crew, got %d", len(snap.Roster.Crews))
	}
	if snap.Roster.Crews[0].WorkersError == nil {
		t.Errorf("expected Crew.WorkersError to be set for unparseable roster JSON")
	}
}

// TestRosterHoldsFailureIsIndependentOfWorkers covers the split of
// RosterCrew.Error into WorkersError/HoldsError: a `crew roster <id>`
// success alongside a `crew hold list` failure must not blank out the
// workers that did load, and must not be reported as a WorkersError.
func TestRosterHoldsFailureIsIndependentOfWorkers(t *testing.T) {
	r := allOKRunner(t)
	r.Responses["crew crews"] = FakeResponse{
		Stdout: []byte("crew_id\tlast_event_s\tfirst_event_s\tworkers\tpid\talive\nc1\t0\t0\t0\t1\tyes\n"),
	}
	r.Responses["crew roster c1 --peers"] = FakeResponse{Stdout: []byte(`[{"name":"w1"},{"name":"w2"}]`)}
	r.Responses["crew hold list --crew c1 --json"] = FakeResponse{Stderr: []byte("hold boom\n"), Err: FakeExitError{Code: 1}}
	stubRosterLive(r)
	snap := Collect(context.Background(), r, baseConfig())

	if len(snap.Roster.Crews) != 1 {
		t.Fatalf("expected 1 crew, got %d", len(snap.Roster.Crews))
	}
	c := snap.Roster.Crews[0]
	if c.WorkersError != nil {
		t.Errorf("WorkersError = %v, want nil", *c.WorkersError)
	}
	if c.HoldsError == nil || *c.HoldsError != "hold boom" {
		t.Errorf("HoldsError = %v, want \"hold boom\"", c.HoldsError)
	}
	if len(c.Workers) != 2 {
		t.Errorf("Workers len = %d, want 2", len(c.Workers))
	}
}

func TestRosterQueuedDecodes(t *testing.T) {
	r := allOKRunner(t)
	r.Responses["crew crews"] = FakeResponse{
		Stdout: []byte("crew_id\tlast_event_s\tfirst_event_s\tworkers\tpid\talive\nc1\t0\t0\t0\t1\tyes\n"),
	}
	r.Responses["crew roster c1 --peers"] = FakeResponse{Stdout: []byte("[]")}
	r.Responses["crew hold list --crew c1 --json"] = FakeResponse{Stdout: []byte("[]")}
	stubRosterLive(r)
	r.Responses["crew queue list --crew c1 --json"] = FakeResponse{Stdout: []byte(
		`[{"id":"q-1","task":{"ref":"o/r#12","branch":null,"title":"fix it"},"after":["w1"]}]`)}
	snap := Collect(context.Background(), r, baseConfig())

	c := snap.Roster.Crews[0]
	if c.QueuedError != nil {
		t.Fatalf("QueuedError = %v, want nil", *c.QueuedError)
	}
	if len(c.Queued) != 1 {
		t.Fatalf("Queued len = %d, want 1", len(c.Queued))
	}
	q := c.Queued[0]
	if q.ID != "q-1" || q.Task.Title != "fix it" || q.Task.Ref == nil || *q.Task.Ref != "o/r#12" || len(q.After) != 1 || q.After[0] != "w1" {
		t.Errorf("Queued[0] = %+v", q)
	}
}

func TestRosterQueuedFailureIsIndependent(t *testing.T) {
	r := allOKRunner(t)
	r.Responses["crew crews"] = FakeResponse{
		Stdout: []byte("crew_id\tlast_event_s\tfirst_event_s\tworkers\tpid\talive\nc1\t0\t0\t0\t1\tyes\n"),
	}
	r.Responses["crew roster c1 --peers"] = FakeResponse{Stdout: []byte(`[{"name":"w1"}]`)}
	r.Responses["crew hold list --crew c1 --json"] = FakeResponse{Stdout: []byte(`[{"id":"h1"}]`)}
	r.Responses["crew queue list --crew c1 --json"] = FakeResponse{Stderr: []byte("queue boom\n"), Err: FakeExitError{Code: 1}}
	stubRosterLive(r)
	snap := Collect(context.Background(), r, baseConfig())

	c := snap.Roster.Crews[0]
	if c.QueuedError == nil || *c.QueuedError != "queue boom" {
		t.Errorf("QueuedError = %v, want \"queue boom\"", c.QueuedError)
	}
	if c.Queued == nil || len(c.Queued) != 0 {
		t.Errorf("Queued = %#v, want empty non-nil", c.Queued)
	}
	if len(c.Workers) != 1 || len(c.Holds) != 1 {
		t.Errorf("Workers/Holds = %d/%d, want 1/1", len(c.Workers), len(c.Holds))
	}
}

// TestRatingsWrongShapeSetsError checks that `rate --report --json` exiting
// 0 with valid-but-wrong-shape JSON (an object instead of the documented
// array) does not silently render as "no runs swept".
func TestRatingsWrongShapeSetsError(t *testing.T) {
	r := allOKRunner(t)
	r.Responses["crew rate --report --json"] = FakeResponse{Stdout: []byte(`{"groups":[]}`)}
	snap := Collect(context.Background(), r, baseConfig())

	if snap.Runs.RatingsError == nil {
		t.Fatal("expected RatingsError to be set for wrong-shape ratings JSON")
	}
	if !strings.HasPrefix(*snap.Runs.RatingsError, "unparseable crew rate output:") {
		t.Errorf("RatingsError = %q, want prefix \"unparseable crew rate output:\"", *snap.Runs.RatingsError)
	}
	if len(snap.Runs.RatingsGroups) != 0 {
		t.Errorf("RatingsGroups = %+v, want empty on a decode failure", snap.Runs.RatingsGroups)
	}
}

// barrierRunner holds every call until n calls have arrived, so Collect only
// finishes before the context deadline if its sources really overlap.
type barrierRunner struct {
	inner *FakeRunner
	n     int

	mu      sync.Mutex
	arrived int
	all     chan struct{}
}

func newBarrierRunner(inner *FakeRunner, n int) *barrierRunner {
	return &barrierRunner{inner: inner, n: n, all: make(chan struct{})}
}

func (b *barrierRunner) Run(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
	return b.RunIn(ctx, "", name, args...)
}

func (b *barrierRunner) RunIn(ctx context.Context, dir, name string, args ...string) ([]byte, []byte, error) {
	b.mu.Lock()
	b.arrived++
	if b.arrived == b.n {
		close(b.all)
	}
	b.mu.Unlock()
	select {
	case <-b.all:
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
	return b.inner.RunIn(ctx, dir, name, args...)
}

// TestCollectRunsSourcesConcurrently: dispatch-config's two calls,
// refresh-budget, retro, rate and `crew crews` are six calls that must all
// be in flight at once.
func TestCollectRunsSourcesConcurrently(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	snap := Collect(ctx, newBarrierRunner(allOKRunner(t), 6), baseConfig())

	if ctx.Err() != nil {
		t.Fatal("Collect did not finish before the deadline: sources ran serially")
	}
	if snap.Settings.Error != nil || len(snap.Settings.Rows) == 0 || snap.Settings.Layers == nil {
		t.Errorf("settings not populated: %+v", snap.Settings)
	}
	if snap.Budget.Error != nil || snap.Budget.Report == nil {
		t.Errorf("budget not populated: %+v", snap.Budget)
	}
	if snap.Runs.RetroError != nil || snap.Runs.Retro == nil {
		t.Errorf("retro not populated: %+v", snap.Runs)
	}
	if snap.Runs.RatingsError != nil || len(snap.Runs.RatingsGroups) == 0 {
		t.Errorf("ratings not populated: %+v", snap.Runs)
	}
	if snap.Roster.Error != nil {
		t.Errorf("roster errored: %v", *snap.Roster.Error)
	}
}

// TestCollectRosterRunsCrewsConcurrentlyKeepsOrder gates the first crew's
// roster call until the second crew's has started, then checks the result
// still follows `crew crews` order.
func TestCollectRosterRunsCrewsConcurrentlyKeepsOrder(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	gate := make(chan struct{})
	r := allOKRunner(t)
	r.Responses["crew crews"] = FakeResponse{
		Stdout: []byte("crew_id\tlast_event_s\tfirst_event_s\tworkers\tpid\talive\nc1\t0\t0\t0\t1\tyes\nc2\t0\t0\t0\t1\tyes\n"),
	}
	r.Responses["crew roster c1 --peers"] = FakeResponse{Stdout: []byte(`[{"name":"w1"}]`), Wait: gate}
	r.Responses["crew roster c2 --peers"] = FakeResponse{Stdout: []byte(`[{"name":"w2"}]`)}
	r.Responses["crew hold list --crew c1 --json"] = FakeResponse{Stdout: []byte("[]")}
	r.Responses["crew hold list --crew c2 --json"] = FakeResponse{Stdout: []byte("[]")}
	stubRosterLive(r)

	go func() {
		for ctx.Err() == nil {
			for _, c := range r.CallsSnapshot() {
				if fakeKey(c.Name, c.Args) == "crew roster c2 --peers" {
					close(gate)
					return
				}
			}
			time.Sleep(time.Millisecond)
		}
	}()

	sec := CollectRoster(ctx, r, baseConfig())
	if len(sec.Crews) != 2 {
		t.Fatalf("expected 2 crews, got %d", len(sec.Crews))
	}
	if sec.Crews[0].ID != "c1" || sec.Crews[1].ID != "c2" {
		t.Errorf("crew order = %s, %s; want c1, c2", sec.Crews[0].ID, sec.Crews[1].ID)
	}
	if sec.Crews[0].WorkersError != nil {
		t.Errorf("c1 WorkersError = %v, want nil (c2 never started while c1 was gated)", *sec.Crews[0].WorkersError)
	}
}

// TestCollectRosterLocalBeforeRemote checks that a local roster row is
// emitted before crew roster --peers or crew fleet status finishes.
func TestCollectRosterLocalBeforeRemote(t *testing.T) {
	peersWait := make(chan struct{})
	fleetWait := make(chan struct{})
	r := allOKRunner(t)
	r.Responses["crew crews"] = FakeResponse{Stdout: []byte(
		"crew_id\tlast_event_s\tfirst_event_s\tworkers\tpid\talive\n" +
			"c1\t0\t0\t1\t1\tyes\n" +
			"c-dead\t0\t0\t1\t\tno\n",
	)}
	r.Responses["crew crews --home"] = FakeResponse{Stdout: []byte(
		"crew_id\tlast_event_s\tfirst_event_s\tworkers\tpid\talive\n",
	)}
	// rosterCmd lists Live before the positional crew arg, so the argv key
	// is flag then id: crew roster --live c1.
	r.Responses["crew roster --live c1"] = FakeResponse{Stdout: []byte(`[{"branch":"feat/local"}]`)}
	r.Responses["crew roster c1 --peers"] = FakeResponse{Wait: peersWait}
	r.Responses["crew fleet status --json --max-age 60"] = FakeResponse{Wait: fleetWait}
	r.Responses["crew hold list --crew c1 --json"] = FakeResponse{Stdout: []byte("[]")}
	r.Responses["crew stream --crew c1 --status"] = FakeResponse{Stdout: []byte(`{"state":"alive"}`)}
	r.Responses["crew queue list --crew c1 --json"] = FakeResponse{Stdout: []byte("[]")}

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	emitted := make(chan RosterSection, 1)
	returned := make(chan RosterSection, 1)
	go func() {
		returned <- CollectRosterStream(ctx, r, baseConfig(), func(sec RosterSection) {
			emitted <- sec
		})
	}()

	var sec RosterSection
	got := false
	select {
	case sec = <-emitted:
		got = true
	case <-time.After(2 * time.Second):
	}

	var keys []string
	for _, c := range r.CallsSnapshot() {
		keys = append(keys, fakeKey(c.Name, c.Args))
	}
	hasLive := slices.Contains(keys, "crew roster --live c1")
	hasBranch := got && rosterSectionHasBranch(sec, "feat/local")
	if !hasBranch || !hasLive {
		t.Fatalf("before remote waits closed: emit delivered branch feat/local = %v, calls include %q = %v; calls = %q",
			hasBranch, "crew roster --live c1", hasLive, keys)
	}

	close(peersWait)
	close(fleetWait)
	var gotReturn RosterSection
	select {
	case gotReturn = <-returned:
	case <-time.After(2 * time.Second):
		t.Fatal("CollectRosterStream did not return after the remote waits closed")
	}
	if !rosterSectionHasBranch(gotReturn, "feat/local") {
		t.Fatalf("after waits closed, returned section missing branch feat/local: %+v", gotReturn.Crews)
	}
}

// TestCollectRosterPeersFailureKeepsLocalWorkers checks that a failed
// `crew roster <id> --peers` does not drop workers `crew roster --live`
// already returned, and does not mark that crew's workers unusable.
func TestCollectRosterPeersFailureKeepsLocalWorkers(t *testing.T) {
	r := allOKRunner(t)
	r.Responses["crew crews"] = FakeResponse{
		Stdout: []byte("crew_id\tlast_event_s\tfirst_event_s\tworkers\tpid\talive\nc1\t0\t0\t1\t1\tyes\n"),
	}
	r.Responses["crew roster --live c1"] = FakeResponse{Stdout: []byte(`[{"branch":"feat/local"}]`)}
	r.Responses["crew roster c1 --peers"] = FakeResponse{Stderr: []byte("boom\n"), Err: FakeExitError{Code: 1}}
	r.Responses["crew hold list --crew c1 --json"] = FakeResponse{Stdout: []byte("[]")}

	sec := CollectRoster(context.Background(), r, baseConfig())
	if !rosterSectionHasBranch(sec, "feat/local") {
		t.Fatalf("returned section missing branch feat/local: %+v", sec.Crews)
	}
	if len(sec.Crews) != 1 {
		t.Fatalf("crews = %d, want 1", len(sec.Crews))
	}
	if sec.Crews[0].WorkersError != nil {
		t.Errorf("WorkersError = %v, want nil", *sec.Crews[0].WorkersError)
	}
}

func rosterSectionHasBranch(sec RosterSection, branch string) bool {
	for _, crew := range sec.Crews {
		for _, w := range crew.Workers {
			if b, _ := w["branch"].(string); b == branch {
				return true
			}
		}
	}
	return false
}

func jsonEqual(t *testing.T, a, b any) bool {
	t.Helper()
	ab, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	bb, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	var an, bn any
	_ = json.Unmarshal(ab, &an)
	_ = json.Unmarshal(bb, &bn)
	return reflect.DeepEqual(an, bn)
}

func twoCrewRunner(t *testing.T) *FakeRunner {
	t.Helper()
	r := allOKRunner(t)
	r.Responses["crew crews"] = FakeResponse{
		Stdout: []byte("crew_id\tlast_event_s\tfirst_event_s\tworkers\tpid\talive\nc1\t0\t0\t0\t1\tyes\nc2\t0\t0\t0\t1\tyes\n"),
	}
	for _, id := range []string{"c1", "c2"} {
		r.Responses["crew hold list --crew "+id+" --json"] = FakeResponse{Stdout: []byte("[]")}
	}
	return r
}

func TestCollectRosterSplitsPeers(t *testing.T) {
	r := twoCrewRunner(t)
	peer := `{"name":"p","crew_id":"x","branch":"feat/p","host":"mbp","peer":true,"ts":1}`
	r.Responses["crew roster c1 --peers"] = FakeResponse{Stdout: []byte(`[{"name":"local","branch":"feat/a"},{"name":"remote","host":"halo","branch":"feat/r"},` + peer + `]`)}
	r.Responses["crew roster c2 --peers"] = FakeResponse{Stdout: []byte(`[` + peer + `]`)}
	stubRosterLive(r)

	sec := CollectRoster(context.Background(), r, baseConfig())

	c1 := sec.Crews[0]
	if len(c1.Workers) != 2 || c1.Workers[0]["name"] != "local" || c1.Workers[1]["name"] != "remote" {
		t.Errorf("c1 Workers = %+v, want local and host rows only", c1.Workers)
	}
	if len(sec.Crews[1].Workers) != 0 {
		t.Errorf("c2 Workers = %+v, want none", sec.Crews[1].Workers)
	}
	if len(sec.Peers) != 1 || sec.Peers[0]["name"] != "p" {
		t.Errorf("Peers = %+v, want the peer row once", sec.Peers)
	}
}

func TestCollectRosterLane(t *testing.T) {
	cases := []struct {
		name      string
		resp      FakeResponse
		wantState string
		wantErr   bool
	}{
		{"alive", FakeResponse{Stdout: []byte(`{"stream":"status","state":"alive"}` + "\n")}, "alive", false},
		{"dead", FakeResponse{Stdout: []byte(`{"stream":"status","state":"dead"}` + "\n"), Err: FakeExitError{Code: 2}}, "dead", false},
		{"garbage", FakeResponse{Stdout: []byte("nope\n"), Stderr: []byte("bad\n"), Err: FakeExitError{Code: 1}}, "unknown", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := allOKRunner(t)
			r.Responses["crew crews"] = FakeResponse{
				Stdout: []byte("crew_id\tlast_event_s\tfirst_event_s\tworkers\tpid\talive\nc1\t0\t0\t0\t1\tyes\n"),
			}
			r.Responses["crew roster c1 --peers"] = FakeResponse{Stdout: []byte("[]")}
			r.Responses["crew hold list --crew c1 --json"] = FakeResponse{Stdout: []byte("[]")}
			stubRosterLive(r)
			r.Responses["crew stream --crew c1 --status"] = tc.resp

			lane := CollectRoster(context.Background(), r, baseConfig()).Crews[0].Lane
			if lane == nil || lane.State != tc.wantState {
				t.Fatalf("Lane = %+v, want state %q", lane, tc.wantState)
			}
			if (lane.Error != nil) != tc.wantErr {
				t.Errorf("Lane.Error = %v, want set=%v", lane.Error, tc.wantErr)
			}
		})
	}
}

// TestCollectRosterLaneParked: pi, codex and grok dispatchers
// park on `crew watch` instead of arming the stream lane, so their lane probe
// answers dead while the dispatcher is alive. `crew register` records the
// dispatcher's engine in <crew dir>/engine; a dead lane plus a park-lane
// engine collects as "parked". The Where=="here" probe gate is the
// dispatcher-liveness precondition: a gone dispatcher is never parked (see
// TestCollectRosterLaneGoneDispatcherNotParked), and every case the mapping
// does not claim keeps the probed state — claude dispatchers and unrecorded
// engines are unchanged.
func TestCollectRosterLaneParked(t *testing.T) {
	cases := []struct {
		name      string
		state     string // stream --status state; "" = unparseable probe
		engine    string // engine file content; "" = no engine file
		layout1   bool   // engine file under <events dir>/crews/c1, `crew where` unstubbed
		wantState string
		wantErr   bool
	}{
		{"pi dead parks", "dead", "pi", false, "parked", false},
		{"codex dead parks", "dead", "codex", false, "parked", false},
		{"grok dead parks", "dead", "grok", false, "parked", false},
		{"cursor alias dead parks", "dead", "cursor", false, "parked", false},
		{"claude dead stays dead", "dead", "claude", false, "dead", false},
		{"no engine file stays dead", "dead", "", false, "dead", false},
		{"engine value trimmed", "dead", "  pi \n", false, "parked", false},
		{"pi alive stays alive", "alive", "pi", false, "alive", false},
		{"pi stale stays stale", "stale", "pi", false, "stale", false},
		{"unknown stays unknown", "", "pi", false, "unknown", true},
		{"layout-1 crews dir parks without crew where", "dead", "pi", true, "parked", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			dir := root
			if tc.layout1 {
				dir = filepath.Join(root, "crew", "crews", "c1")
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if tc.engine != "" {
				if err := os.WriteFile(filepath.Join(dir, "engine"), []byte(tc.engine), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			r := allOKRunner(t)
			r.Responses["crew crews"] = FakeResponse{
				Stdout: []byte("crew_id\tlast_event_s\tfirst_event_s\tworkers\tpid\talive\nc1\t0\t0\t0\t1\tyes\n"),
			}
			r.Responses["crew roster c1 --peers"] = FakeResponse{Stdout: []byte("[]")}
			r.Responses["crew hold list --crew c1 --json"] = FakeResponse{Stdout: []byte("[]")}
			stubRosterLive(r)
			if tc.layout1 {
				r.Responses["git rev-parse --path-format=absolute --git-common-dir"] = FakeResponse{Stdout: []byte(root + "\n")}
			} else {
				r.Responses["crew where --dir --crew c1"] = FakeResponse{Stdout: []byte(dir + "\n")}
			}
			switch tc.state {
			case "dead":
				r.Responses["crew stream --crew c1 --status"] = FakeResponse{
					Stdout: []byte(`{"stream":"status","state":"dead","crew":"c1","pid":null,"age_s":null}` + "\n"),
					Err:    FakeExitError{Code: 2},
				}
			case "stale":
				r.Responses["crew stream --crew c1 --status"] = FakeResponse{
					Stdout: []byte(`{"stream":"status","state":"stale","crew":"c1","pid":null,"age_s":null}` + "\n"),
					Err:    FakeExitError{Code: 1},
				}
			case "":
				r.Responses["crew stream --crew c1 --status"] = FakeResponse{
					Stdout: []byte("nope\n"), Stderr: []byte("bad\n"), Err: FakeExitError{Code: 1},
				}
			default:
				r.Responses["crew stream --crew c1 --status"] = FakeResponse{
					Stdout: []byte(`{"stream":"status","state":"` + tc.state + `","crew":"c1","pid":null,"age_s":null}` + "\n"),
				}
			}

			lane := CollectRoster(context.Background(), r, baseConfig()).Crews[0].Lane
			if lane == nil || lane.State != tc.wantState {
				t.Fatalf("Lane = %+v, want state %q", lane, tc.wantState)
			}
			if (lane.Error != nil) != tc.wantErr {
				t.Errorf("Lane.Error = %v, want set=%v", lane.Error, tc.wantErr)
			}
		})
	}
}

// TestCollectRosterLaneGoneDispatcherNotParked pins the liveness half of the
// With the recorded dispatcher pid gone (crews alive=no) the
// lane is not probed at all, so a dead park-lane engine is never collected as
// parked — the crew keeps today's no-lane-here behavior, and `crew fleet
// status`'s own lane column still reports the dead lane.
func TestCollectRosterLaneGoneDispatcherNotParked(t *testing.T) {
	r := allOKRunner(t)
	r.Responses["crew crews"] = FakeResponse{
		Stdout: []byte("crew_id\tlast_event_s\tfirst_event_s\tworkers\tpid\talive\nc1\t0\t0\t0\t1\tno\n"),
	}
	r.Responses["crew roster c1 --peers"] = FakeResponse{Stdout: []byte("[]")}
	r.Responses["crew hold list --crew c1 --json"] = FakeResponse{Stdout: []byte("[]")}
	stubRosterLive(r)
	cfg := baseConfig()
	cfg.CrewID = "c1"

	sec := CollectRoster(context.Background(), r, cfg)
	if len(sec.Crews) != 1 || sec.Crews[0].ID != "c1" {
		t.Fatalf("crews = %+v, want the scoped c1 listed", sec.Crews)
	}
	if sec.Crews[0].Lane != nil {
		t.Errorf("Lane = %+v, want nil: a gone dispatcher is never parked", sec.Crews[0].Lane)
	}
}

func TestSnapshotJSONOmitsPeersAndLane(t *testing.T) {
	snap := Snapshot{Roster: RosterSection{
		Crews: []RosterCrew{{ID: "c1", Lane: &LaneStatus{State: "alive"}, Dispatcher: &DispatcherLoc{Where: "here"}}},
		Peers: []map[string]any{{"name": "p"}},
	}}
	b, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"peers"`, `"lane"`, `"dispatcher"`, `"Dispatcher"`} {
		if strings.Contains(string(b), key) {
			t.Errorf("snapshot JSON contains %s: %s", key, b)
		}
	}
}

func TestCollectRosterLeavesAgeAbsentWithoutTS(t *testing.T) {
	r := twoCrewRunner(t)
	placeholder := `{"branch":null,"name":null,"state":null,"live":null,"host":"mbp","peer":true,"peer_error":"no snapshot"}`
	r.Responses["crew roster c1 --peers"] = FakeResponse{Stdout: []byte(`[{"name":"w","branch":"feat/a","ts":1000},` + placeholder + `]`)}
	stubRosterLive(r)

	sec := CollectRoster(context.Background(), r, baseConfig())

	if _, ok := sec.Crews[0].Workers[0]["age_s"]; !ok {
		t.Errorf("worker with ts lost age_s: %+v", sec.Crews[0].Workers[0])
	}
	if len(sec.Peers) != 1 {
		t.Fatalf("Peers = %+v", sec.Peers)
	}
	if age, ok := sec.Peers[0]["age_s"]; ok {
		t.Errorf("placeholder has age_s = %v, want absent", age)
	}
}

func TestFakeRunnerRunInRecordsDir(t *testing.T) {
	fr := &FakeRunner{Responses: map[string]FakeResponse{"crew x": {}}}
	if _, _, err := fr.RunIn(context.Background(), "/r/x", "crew", "x"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := fr.Run(context.Background(), "crew", "x"); err != nil {
		t.Fatal(err)
	}
	calls := fr.CallsSnapshot()
	if len(calls) != 2 || calls[0].Dir != "/r/x" || calls[1].Dir != "" {
		t.Errorf("calls = %+v", calls)
	}
}

const foreignCrewsTSV = "crew_id\tlast_event_s\tfirst_event_s\tworkers\tpid\talive\n" +
	"c1\t0\t0\t1\t1\tyes\n" +
	"f1\t0\t0\t2\t\t\u2014\n" +
	"d1\t0\t0\t1\t\tno\n" +
	"i1\t0\t0\t0\t\tno\n"

const foreignFleet = `{"repos":[
 {"repo":"x","common":"/r/x/.git","crews":[{"crew_id":"d1","dispatcher":{"state":"dead"}}]},
 {"repo":"a","common":"/r/a/.git","crews":[{"crew_id":"f1","dispatcher":{"state":"live"}},{"crew_id":"d1","dispatcher":{"state":"closed"}}]}]}`

func foreignRunner(t *testing.T) *FakeRunner {
	t.Helper()
	r := allOKRunner(t)
	r.Responses["crew crews"] = FakeResponse{Stdout: []byte(foreignCrewsTSV)}
	r.Responses["crew crews --home"] = FakeResponse{Stdout: []byte("crew_id\tlast_event_s\tfirst_event_s\tworkers\tpid\talive\nc1\t0\t0\t1\t1\tyes\n")}
	r.Responses["crew fleet status --json --max-age 60"] = FakeResponse{Stdout: []byte(foreignFleet)}
	r.Responses["crew roster c1 --peers"] = FakeResponse{Stdout: []byte(`[{"name":"w0","branch":"feat/0"}]`)}
	r.Responses["crew roster f1 --peers"] = FakeResponse{Stdout: []byte(`[{"name":"w1","branch":"feat/1"},{"name":"w2","branch":"feat/2"}]`)}
	for _, id := range []string{"c1", "f1"} {
		r.Responses["crew hold list --crew "+id+" --json"] = FakeResponse{Stdout: []byte("[]")}
	}
	r.Responses["crew stream --crew c1 --status"] = FakeResponse{Stdout: []byte(`{"state":"alive"}`)}
	stubRosterLive(r)
	return r
}

func TestCollectRosterListsCrewWhoseDispatcherIsElsewhere(t *testing.T) {
	r := foreignRunner(t)
	sec := CollectRoster(context.Background(), r, baseConfig())

	if sec.Error != nil || len(sec.Crews) != 2 || sec.Crews[0].ID != "c1" || sec.Crews[1].ID != "f1" {
		t.Fatalf("roster = %+v", sec)
	}
	if d := sec.Crews[0].Dispatcher; d == nil || d.Where != "here" || d.Repo != nil {
		t.Errorf("c1 dispatcher = %+v", d)
	}
	f := sec.Crews[1]
	if d := f.Dispatcher; d == nil || d.Where != "elsewhere" || *d.Repo != "a" || *d.Common != "/r/a/.git" {
		t.Errorf("f1 dispatcher = %+v", d)
	}
	if len(f.Workers) != 2 || f.Lane != nil {
		t.Errorf("f1 workers = %+v lane = %+v", f.Workers, f.Lane)
	}
	for _, c := range r.CallsSnapshot() {
		if k := fakeKey(c.Name, c.Args); k == "crew stream --crew f1 --status" || strings.Contains(k, "d1") || strings.Contains(k, "i1") {
			t.Errorf("unexpected call %q", k)
		}
	}
}

// TestRosterStreamEmitsBeforeFleetStatus checks that the local --live section
// and the local --peers section are both emitted while fleet status is still
// held, and that the returned section still includes the foreign crew.
func TestRosterStreamEmitsBeforeFleetStatus(t *testing.T) {
	fleetWait := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-fleetWait:
		default:
			close(fleetWait)
		}
	})
	r := foreignRunner(t)
	r.Responses["crew fleet status --json --max-age 60"] = FakeResponse{
		Stdout: []byte(foreignFleet),
		Wait:   fleetWait,
	}

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	emitted := make(chan RosterSection, 2)
	returned := make(chan RosterSection, 1)
	go func() {
		returned <- CollectRosterStream(ctx, r, baseConfig(), func(sec RosterSection) {
			emitted <- sec
		})
	}()

	recv := func() (RosterSection, bool) {
		t.Helper()
		select {
		case sec := <-emitted:
			return sec, true
		case <-time.After(2 * time.Second):
			return RosterSection{}, false
		}
	}
	hasID := func(sec RosterSection, id string) bool {
		for _, c := range sec.Crews {
			if c.ID == id {
				return true
			}
		}
		return false
	}
	first, ok := recv()
	if !ok {
		t.Fatal("first emit did not arrive before fleet status was released")
	}
	if !hasID(first, "c1") || hasID(first, "f1") || !rosterSectionHasBranch(first, "feat/0") {
		t.Fatalf("first emit = %+v, want the local --live section", first.Crews)
	}
	second, ok := recv()
	if !ok {
		t.Fatal("second emit did not arrive before fleet status was released")
	}
	if !hasID(second, "c1") || hasID(second, "f1") || !rosterSectionHasBranch(second, "feat/0") {
		t.Fatalf("second emit = %+v, want the local --peers rows and no foreign crew", second.Crews)
	}

	close(fleetWait)
	var sec RosterSection
	select {
	case sec = <-returned:
	case <-time.After(2 * time.Second):
		t.Fatal("CollectRosterStream did not return after fleet status was released")
	}
	if sec.Error != nil || len(sec.Crews) != 2 || sec.Crews[0].ID != "c1" || sec.Crews[1].ID != "f1" {
		t.Fatalf("roster = %+v", sec)
	}
	if d := sec.Crews[0].Dispatcher; d == nil || d.Where != "here" || d.Repo != nil {
		t.Errorf("c1 dispatcher = %+v", d)
	}
	f := sec.Crews[1]
	if d := f.Dispatcher; d == nil || d.Where != "elsewhere" || *d.Repo != "a" || *d.Common != "/r/a/.git" {
		t.Errorf("f1 dispatcher = %+v", d)
	}
	if len(f.Workers) != 2 || f.Lane != nil {
		t.Errorf("f1 workers = %+v lane = %+v", f.Workers, f.Lane)
	}
}

func TestCollectRosterForeignStatusRecordsMaxAge(t *testing.T) {
	r := foreignRunner(t)
	CollectRoster(context.Background(), r, baseConfig())
	if !slices.ContainsFunc(r.CallsSnapshot(), func(c FakeCall) bool {
		return slices.Equal(c.Args, []string{"fleet", "status", "--json", "--max-age", "60"})
	}) {
		t.Errorf("no fleet status call with --max-age 60: %+v", r.CallsSnapshot())
	}
}

func TestCollectRosterForeignLookupFailureOmitsCandidates(t *testing.T) {
	for _, key := range []string{"crew crews --home", "crew fleet status --json --max-age 60"} {
		t.Run(key, func(t *testing.T) {
			r := foreignRunner(t)
			r.Responses[key] = FakeResponse{Stderr: []byte("boom\n"), Err: FakeExitError{Code: 1}}
			sec := CollectRoster(context.Background(), r, baseConfig())
			if sec.Error != nil || sec.ForeignError == nil || *sec.ForeignError != "foreign crews: boom" || len(sec.Crews) != 1 || sec.Crews[0].ID != "c1" {
				t.Errorf("roster = %+v", sec)
			}
		})
	}
}

func TestCollectRosterNoCandidatesNoExtraCalls(t *testing.T) {
	r := twoCrewRunner(t)
	r.Responses["crew roster c1 --peers"] = FakeResponse{Stdout: []byte("[]")}
	r.Responses["crew roster c2 --peers"] = FakeResponse{Stdout: []byte("[]")}
	stubRosterLive(r)
	CollectRoster(context.Background(), r, baseConfig())
	for _, c := range r.CallsSnapshot() {
		if k := fakeKey(c.Name, c.Args); strings.Contains(k, "--home") || strings.Contains(k, "fleet") {
			t.Errorf("unexpected call %q", k)
		}
	}
}

func TestCollectRosterForeignCrewHomedHereIsNotListed(t *testing.T) {
	r := foreignRunner(t)
	r.Responses["crew crews --home"] = FakeResponse{Stdout: []byte("crew_id\tlast_event_s\tfirst_event_s\tworkers\tpid\talive\nc1\t0\t0\t1\t1\tyes\nf1\t0\t0\t2\t\t\u2014\n")}
	sec := CollectRoster(context.Background(), r, baseConfig())
	if len(sec.Crews) != 1 {
		t.Errorf("crews = %+v", sec.Crews)
	}
}

func TestCollectRosterForeignLookupTimeout(t *testing.T) {
	old := fleetStatusTimeout
	fleetStatusTimeout = 20 * time.Millisecond
	t.Cleanup(func() { fleetStatusTimeout = old })
	r := foreignRunner(t)
	r.Responses["crew fleet status --json --max-age 60"] = FakeResponse{Wait: make(chan struct{})}
	sec := CollectRoster(context.Background(), r, baseConfig())
	if sec.ForeignError == nil || *sec.ForeignError != "foreign crews: timed out after 20ms" {
		t.Errorf("ForeignError = %v", sec.ForeignError)
	}
}

func TestCollectRosterForeignLookupParentCancelIsNotTimeout(t *testing.T) {
	r := foreignRunner(t)
	r.Responses["crew fleet status --json --max-age 60"] = FakeResponse{Wait: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(20*time.Millisecond, cancel)
	sec := CollectRoster(ctx, r, baseConfig())
	if sec.ForeignError == nil || strings.Contains(*sec.ForeignError, "timed out") {
		t.Errorf("ForeignError = %v, want a non-timeout message", sec.ForeignError)
	}
}

func TestCollectRosterStampSinceResolvesLayout2DirFromRoot(t *testing.T) {
	common := filepath.Join(t.TempDir(), ".git")
	if err := os.MkdirAll(filepath.Join(common, "crew", "crews", "c1"), 0o755); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "crews", "c1")
	mtime := time.Unix(1794799900, 0)
	touchPid(t, dir, mtime)

	r := foreignRunner(t)
	r.Responses["git rev-parse --path-format=absolute --git-common-dir"] = FakeResponse{Stdout: []byte(common + "\n")}
	r.Responses["crew where --dir --crew c1"] = FakeResponse{Stdout: []byte(dir + "\n")}
	sec := CollectRoster(context.Background(), r, baseConfig())

	if d := sec.Crews[0].Dispatcher; d == nil || d.Since == nil || *d.Since != mtime.Unix() {
		t.Fatalf("c1 dispatcher = %+v, want Since %d", d, mtime.Unix())
	}
	var found bool
	for _, c := range r.CallsSnapshot() {
		if fakeKey(c.Name, c.Args) != "crew where --dir --crew c1" {
			continue
		}
		found = true
		if c.Dir != "/" {
			t.Errorf("where dir = %q, want /", c.Dir)
		}
	}
	if !found {
		t.Error("crew where --dir --crew c1 was not called")
	}
}

func TestCollectRosterLayout1SkipsStampRepoWhere(t *testing.T) {
	common := filepath.Join(t.TempDir(), ".git")
	if err := os.MkdirAll(filepath.Join(common, "crew", "crews", "c1"), 0o755); err != nil {
		t.Fatal(err)
	}
	r := foreignRunner(t)
	r.Responses["git rev-parse --path-format=absolute --git-common-dir"] = FakeResponse{Stdout: []byte(common + "\n")}
	CollectRoster(context.Background(), r, baseConfig())
	for _, c := range r.CallsSnapshot() {
		if len(c.Args) > 1 && c.Args[0] == "where" && c.Args[1] == "--json" && c.Args[len(c.Args)-1] == "c1" {
			t.Errorf("crew %v called for a layout-1 crew, want none", c.Args)
		}
	}
}

func TestRunsCollectorsScopeToCrew(t *testing.T) {
	for _, tc := range []struct {
		name   string
		crewID string
		want   string
	}{
		{"scoped", "c2", " --crew c2"},
		{"unscoped", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &FakeRunner{Responses: map[string]FakeResponse{
				"crew retro --report --json" + tc.want: {Stdout: []byte(`{"tags":[],"unknown":[],"rows":[]}`)},
				"crew rate --report --json" + tc.want:  {Stdout: readTestdata(t, "rate_report.json")},
			}}
			cfg := baseConfig()
			cfg.CrewID = tc.crewID
			retro := CollectRetro(context.Background(), r, cfg)
			ratings := CollectRatings(context.Background(), r, cfg)
			if retro.RetroError != nil {
				t.Errorf("RetroError = %q, want nil", *retro.RetroError)
			}
			if ratings.RatingsError != nil {
				t.Errorf("RatingsError = %q, want nil", *ratings.RatingsError)
			}
		})
	}
}

func TestRetroRowDecodesRepo(t *testing.T) {
	r := allOKRunner(t)
	r.Responses["crew retro --report --json"] = FakeResponse{Stdout: []byte(
		`{"tags":[],"unknown":[],"rows":[{"kind":"run","repo":"proj","branch":"a"},{"kind":"dispatcher","repo":null}]}`)}
	rows := CollectRetro(context.Background(), r, baseConfig()).Retro.Rows
	if rows[0].Repo == nil || *rows[0].Repo != "proj" || rows[1].Repo != nil {
		t.Errorf("repos = %v / %v, want proj / nil", rows[0].Repo, rows[1].Repo)
	}
}

func callCount(r *FakeRunner, key string) int {
	n := 0
	for _, c := range r.CallsSnapshot() {
		if fakeKey(c.Name, c.Args) == key {
			n++
		}
	}
	return n
}

func layerFiles(t *testing.T) (base string, layers []byte) {
	t.Helper()
	dir := t.TempDir()
	base = filepath.Join(dir, "base.json")
	user := filepath.Join(dir, "user.json")
	locked := filepath.Join(dir, "locked.json")
	for _, p := range []string{base, user, locked} {
		if err := os.WriteFile(p, []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	body, err := json.Marshal(map[string]any{
		"base":   base,
		"user":   map[string]any{"path": user, "present": true},
		"locked": locked,
	})
	if err != nil {
		t.Fatal(err)
	}
	return base, body
}

func settingsRunner(t *testing.T, layers []byte) *FakeRunner {
	t.Helper()
	return &FakeRunner{Responses: map[string]FakeResponse{
		"dispatch-config --show-origin": {Stdout: readTestdata(t, "settings_show_origin.json")},
		"dispatch-config --layers":      {Stdout: layers},
	}}
}

func settingsConfig(cache *SettingsCache) Config {
	cfg := baseConfig()
	cfg.SettingsCache = cache
	return cfg
}

func TestSettingsCacheHitsWhileMtimeUnchanged(t *testing.T) {
	_, layers := layerFiles(t)
	r := settingsRunner(t, layers)
	cfg := settingsConfig(NewSettingsCache())
	ctx := context.Background()

	first := CollectSettings(ctx, r, cfg)
	if first.Error != nil {
		t.Fatalf("Error = %s", *first.Error)
	}
	if callCount(r, "dispatch-config --show-origin") != 1 || callCount(r, "dispatch-config --layers") != 1 {
		t.Fatalf("first collect calls = %+v", r.CallsSnapshot())
	}
	before := len(r.CallsSnapshot())
	second := CollectSettings(ctx, r, cfg)
	if len(r.CallsSnapshot()) != before {
		t.Fatalf("second collect added runner calls: %+v", r.CallsSnapshot()[before:])
	}
	if second.Error != nil || second.Layers == nil || second.Layers.Base == "" {
		t.Fatalf("second = %+v, want the cached section", second)
	}

	plain := settingsRunner(t, layers)
	nilCfg := baseConfig()
	CollectSettings(ctx, plain, nilCfg)
	CollectSettings(ctx, plain, nilCfg)
	if n := callCount(plain, "dispatch-config --show-origin"); n != 2 {
		t.Errorf("nil cache show-origin calls = %d, want 2", n)
	}
}

func rewriteAhead(t *testing.T, path string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, werr := f.Write([]byte("\n"))
	cerr := f.Close()
	if werr != nil {
		t.Fatal(werr)
	}
	if cerr != nil {
		t.Fatal(cerr)
	}
	stamp := time.Now().Add(time.Second)
	if err := os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatal(err)
	}
}

func TestSettingsCacheSkipsStoreWhenMtimeMoves(t *testing.T) {
	base, layers := layerFiles(t)
	r := settingsRunner(t, layers)
	cache := NewSettingsCache()
	cfg := settingsConfig(cache)
	ctx := context.Background()

	t.Cleanup(func() { observeGap = nil })
	var once sync.Once
	observeGap = func() {
		once.Do(func() { rewriteAhead(t, base) })
	}

	first := CollectSettings(ctx, r, cfg)
	if first.Error != nil || first.Layers == nil || first.Layers.Base == "" {
		t.Fatalf("first collect = %+v", first)
	}
	cache.mu.Lock()
	stored := cache.entry != nil
	cache.mu.Unlock()
	if stored {
		t.Fatal("cached settings after a layer mtime changed before store")
	}

	observeGap = nil
	before := len(r.CallsSnapshot())
	second := CollectSettings(ctx, r, cfg)
	if len(r.CallsSnapshot()) == before || callCount(r, "dispatch-config --show-origin") < 2 {
		t.Fatalf("second collect reused the cache: %+v", r.CallsSnapshot())
	}
	if second.Error != nil || second.Layers == nil {
		t.Fatalf("second = %+v", second)
	}
}

func TestSettingsCacheMissesWhenMtimeChanges(t *testing.T) {
	base, layers := layerFiles(t)
	r := settingsRunner(t, layers)
	cfg := settingsConfig(NewSettingsCache())
	ctx := context.Background()

	CollectSettings(ctx, r, cfg)
	if err := os.Chtimes(base, time.Now().Add(time.Second), time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	before := len(r.CallsSnapshot())
	CollectSettings(ctx, r, cfg)
	if callCount(r, "dispatch-config --show-origin") < 2 || len(r.CallsSnapshot()) == before {
		t.Fatalf("mtime change did not rerun dispatch-config: %+v", r.CallsSnapshot())
	}

	bad := settingsRunner(t, layers)
	bad.Responses["dispatch-config --show-origin"] = FakeResponse{
		Stderr: []byte("nope\n"),
		Err:    FakeExitError{Code: 1},
	}
	badCfg := settingsConfig(NewSettingsCache())
	CollectSettings(ctx, bad, badCfg)
	CollectSettings(ctx, bad, badCfg)
	if n := callCount(bad, "dispatch-config --show-origin"); n != 2 {
		t.Fatalf("non-zero exit was stored: show-origin calls = %d, want 2", n)
	}
}

func layout1Crew(t *testing.T) (common, id, logPath, pidPath string) {
	t.Helper()
	common = filepath.Join(t.TempDir(), ".git")
	id = "c1"
	crewDir := filepath.Join(common, "crew", "crews", id)
	if err := os.MkdirAll(crewDir, 0o755); err != nil {
		t.Fatal(err)
	}
	pidPath = filepath.Join(crewDir, "pid")
	if err := os.WriteFile(pidPath, []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	logPath = filepath.Join(common, "crew", "events.jsonl")
	if err := os.WriteFile(logPath, []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	return common, id, logPath, pidPath
}

func layout1Runner(t *testing.T, common, id string) *FakeRunner {
	t.Helper()
	tsv := "crew_id\tlast_event_s\tfirst_event_s\tworkers\tpid\talive\n" +
		id + "\t0\t0\t0\t1\tyes\n" +
		"c2\t0\t0\t0\t\tyes\n"
	return &FakeRunner{Responses: map[string]FakeResponse{
		"crew crews": {Stdout: []byte(tsv)},
		"git rev-parse --path-format=absolute --git-common-dir": {Stdout: []byte(common + "\n")},
		"crew roster --live " + id:                              {Stdout: []byte("[]")},
		"crew roster " + id + " --peers":                        {Stdout: []byte("[]")},
		"crew hold list --crew " + id + " --json":               {Stdout: []byte("[]")},
		"crew queue list --crew " + id + " --json":              {Stdout: []byte("[]")},
		"crew stream --crew " + id + " --status":                {Stdout: []byte(`{"state":"alive"}`)},
		"crew roster --live c2":                                 {Stdout: []byte("[]")},
		"crew roster c2 --peers":                                {Stdout: []byte("[]")},
		"crew hold list --crew c2 --json":                       {Stdout: []byte("[]")},
		"crew queue list --crew c2 --json":                      {Stdout: []byte("[]")},
		"crew stream --crew c2 --status":                        {Stdout: []byte(`{"state":"alive"}`)},
	}}
}

func ageCrewList(t *testing.T, c *CrewListCache) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entry == nil {
		t.Fatal("crew list cache empty")
	}
	c.entry.at = time.Now().Add(-2 * time.Second)
}

func TestCrewsCacheHitsAndMisses(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", filepath.Join(t.TempDir(), "xdg"))
	common, id, logPath, pidPath := layout1Crew(t)
	ctx := context.Background()

	plain := layout1Runner(t, common, id)
	CollectRosterStream(ctx, plain, baseConfig(), nil)
	CollectRosterStream(ctx, plain, baseConfig(), nil)
	if n := callCount(plain, "crew crews"); n != 2 {
		t.Fatalf("nil cache crew crews = %d, want 2", n)
	}

	r := layout1Runner(t, common, id)
	cache := NewCrewListCache()
	cfg := baseConfig()
	cfg.CrewList = cache
	CollectRosterStream(ctx, r, cfg, nil)
	if n := callCount(r, "crew crews"); n != 1 {
		t.Fatalf("first crew crews = %d, want 1", n)
	}
	CollectRosterStream(ctx, r, cfg, nil)
	if n := callCount(r, "crew crews"); n != 1 {
		t.Fatalf("second call added crew crews, calls = %d, want 1", n)
	}

	if err := os.Chtimes(logPath, time.Now().Add(time.Second), time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	CollectRosterStream(ctx, r, cfg, nil)
	if n := callCount(r, "crew crews"); n != 2 {
		t.Fatalf("after events log chtime, crew crews = %d, want 2", n)
	}

	if err := os.Chtimes(pidPath, time.Now().Add(time.Second), time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	CollectRosterStream(ctx, r, cfg, nil)
	if n := callCount(r, "crew crews"); n != 3 {
		t.Fatalf("after pid chtime, crew crews = %d, want 3", n)
	}

	ageCrewList(t, cache)
	CollectRosterStream(ctx, r, cfg, nil)
	if n := callCount(r, "crew crews"); n != 4 {
		t.Fatalf("stored run older than 1s, crew crews = %d, want 4", n)
	}

	bad := layout1Runner(t, common, id)
	bad.Responses["crew crews"] = FakeResponse{Stderr: []byte("boom\n"), Err: FakeExitError{Code: 1}}
	badCfg := baseConfig()
	badCfg.CrewList = NewCrewListCache()
	CollectRosterStream(ctx, bad, badCfg, nil)
	CollectRosterStream(ctx, bad, badCfg, nil)
	if n := callCount(bad, "crew crews"); n != 2 {
		t.Fatalf("non-zero crew crews was stored: calls = %d, want 2", n)
	}
}

func TestCrewListCacheSkipsStoreWhenMtimeMoves(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", filepath.Join(t.TempDir(), "xdg"))
	common, id, logPath, _ := layout1Crew(t)
	r := layout1Runner(t, common, id)
	cache := NewCrewListCache()
	cfg := baseConfig()
	cfg.CrewList = cache
	ctx := context.Background()

	t.Cleanup(func() { observeGap = nil })
	var once sync.Once
	observeGap = func() {
		once.Do(func() { rewriteAhead(t, logPath) })
	}

	first := CollectRosterStream(ctx, r, cfg, nil)
	if first.Error != nil {
		t.Fatalf("first Error = %s", *first.Error)
	}
	cache.mu.Lock()
	stored := cache.entry != nil
	cache.mu.Unlock()
	if stored {
		t.Fatal("cached crew crews after the events log changed before store")
	}

	observeGap = nil
	CollectRosterStream(ctx, r, cfg, nil)
	if n := callCount(r, "crew crews"); n != 2 {
		t.Fatalf("second collect reused the cache: crew crews = %d, want 2", n)
	}
}

func TestCollectSourcesReadsOnlyWhatTheViewNeeds(t *testing.T) {
	r := allOKRunner(t)
	snap := CollectSources(context.Background(), r, baseConfig(), true)
	if len(snap.Settings.Rows) == 0 || snap.Budget.Report == nil {
		t.Fatalf("settings rows %d, budget report %v: want both loaded", len(snap.Settings.Rows), snap.Budget.Report)
	}
	if snap.Now != baseConfig().Now {
		t.Errorf("Now = %d, want %d", snap.Now, baseConfig().Now)
	}
	for _, c := range r.CallsSnapshot() {
		if c.Name == "crew" {
			t.Errorf("ran %v: the roster, retro and ratings are not read", c)
		}
	}

	r = allOKRunner(t)
	snap = CollectSources(context.Background(), r, baseConfig(), false)
	if snap.Budget.Report != nil {
		t.Error("the settings view must not read the budget")
	}
	for _, c := range r.CallsSnapshot() {
		if c.Name == "refresh-budget" {
			t.Errorf("ran %v", c)
		}
	}
}
