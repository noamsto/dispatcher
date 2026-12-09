package rosterrender

import (
	"reflect"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/bus"
)

func msgRow(ts int64, crew, from, to string) string {
	return busDoc(map[string]any{"ts": ts, "crew_id": crew, "kind": "msg", "from": from, "to": to, "body": "hi"})
}

func statusRow(ts int64, from, to, state, detail string, restamp bool) string {
	body := map[string]any{"state": state, "detail": detail}
	if restamp {
		body["restamp"] = true
	}
	return busDoc(map[string]any{"ts": ts, "crew_id": "c1", "from": from, "to": to, "kind": "status", "body": body})
}

func workerStatus(ts int64, state, detail string) string {
	return statusRow(ts, "worker:feat/1-a#s1", "dispatcher:c1", state, detail, false)
}

func prEventRow(ts int64, crew, event, worker string) string {
	return busDoc(map[string]any{"ts": ts, "crew_id": crew, "from": "pr-monitor:o/n#1", "to": "dispatcher:" + crew, "kind": "pr_event",
		"body": map[string]any{"event": event, "pr": 1, "worker": worker}})
}

func branchEventsOf(lines ...string) map[string]eventTimes {
	return branchEvents(bus.EventsFromLines(lines), "c1")
}

func TestBranchEventsLastRowPerKind(t *testing.T) {
	got := branchEventsOf(
		busDoc(map[string]any{"ts": 3000, "crew_id": "c1", "kind": "resume", "branch": "feat/1-a", "session": "s9"}),
		busDoc(map[string]any{"ts": 1000, "crew_id": "c1", "kind": "dispatch", "branch": "feat/1-a", "session": "s1"}),
		busDoc(map[string]any{"ts": 2000, "crew_id": "c1", "kind": "dispatch", "branch": "feat/1-a", "session": "s2"}),
		msgRow(7000, "c1", "worker:feat/1-a#s9", "dispatcher:c1"),
		msgRow(5000, "c1", "dispatcher:c1", "worker:feat/1-a#s9"),
		msgRow(6000, "c1", "dispatcher:c1", "worker:feat/1-a#s9"),
		msgRow(4000, "c1", "worker:feat/1-a#s9", "dispatcher:c1"),
	)
	want := map[string]eventTimes{"feat/1-a": {launch: 2000, msgIn: 6000, msgOut: 4000}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("events = %+v, want %+v", got, want)
	}
}

func TestBranchEventsIgnores(t *testing.T) {
	got := branchEventsOf(
		busDoc(map[string]any{"ts": 1000, "crew_id": "c2", "kind": "dispatch", "branch": "feat/1-a"}),
		msgRow(1000, "c2", "dispatcher:c2", "worker:feat/1-a#s9"),
		msgRow(1000, "c1", "worker:feat/1-a#s9", "metrics:c1"),
		msgRow(1000, "c1", "worker:feat/1-a#s9", "retro:c1"),
		msgRow(1000, "c1", "worker:feat/1-a#s9", "review:c1"),
		busDoc(map[string]any{"ts": 1000, "crew_id": "c1", "kind": "nudge", "from": "dispatcher:c1", "to": "worker:feat/1-a#s9"}),
		msgRow(1000, "c1", "role:feat/1-a:reviewer", "dispatcher:c1"),
		`[1,2,3]`,
	)
	if len(got) != 0 {
		t.Fatalf("events = %+v, want none", got)
	}
}

func TestModelCarriesEvents(t *testing.T) {
	p, _ := modelFixture(t,
		`{"ts":1791360000000,"crew_id":"c1","kind":"dispatch","branch":"feat/1-a","session":"s1","worker_id":"worker:feat/1-a#s1","engine":"claude","model":"sonnet","tier":"standard","title":"Alpha","name":"sage","color":"green","tmux":"colour28"}`,
		`{"ts":1791360100000,"crew_id":"c1","from":"dispatcher:c1","to":"worker:feat/1-a#s1","kind":"msg","body":"go"}`)
	m, _, err := model(t.Context(), p, "c1", 1791360300, nil, emptyRoster, emptyLive)
	if err != nil {
		t.Fatal(err)
	}
	events, _ := m["events"].(map[string]any)
	ev, _ := events["feat/1-a"].(map[string]any)
	if number(ev["launch"]) != 1791360000000 || number(ev["msg_in"]) != 1791360100000 {
		t.Fatalf("events = %v", events)
	}
	if _, ok := ev["msg_out"]; ok {
		t.Errorf("a zero field is written: %v", ev)
	}
}

func TestBuildPlanetsReadsEvents(t *testing.T) {
	m := planetModel(planetRow("feat/1-a", "working"))
	m["events"] = map[string]any{"feat/1-a": map[string]any{"launch": 1000.0, "msg_in": 2000.0, "msg_out": 3000.0}}
	ps, _ := buildPlanets(m, planetNow)
	if len(ps) != 1 {
		t.Fatalf("planets = %d", len(ps))
	}
	if want := (eventTimes{launch: 1000, msgIn: 2000, msgOut: 3000}); ps[0].ev != want {
		t.Errorf("ev = %+v, want %+v", ps[0].ev, want)
	}
}

func TestBranchEventsStatusAndMerge(t *testing.T) {
	const w = "worker:feat/1-a#s1"
	tests := []struct {
		name string
		rows []string
		want eventTimes
	}{
		{"first status sets phase", []string{workerStatus(1000, "working", "plan")}, eventTimes{phase: 1000}},
		{"identical repeat keeps phase", []string{workerStatus(1000, "working", "execute"), workerStatus(2000, "working", "execute")}, eventTimes{phase: 1000}},
		{"changed detail moves phase", []string{workerStatus(1000, "working", "plan"), workerStatus(2000, "working", "execute")}, eventTimes{phase: 2000}},
		{"blocked after working leaves phase", []string{workerStatus(1000, "working", "plan"), workerStatus(2000, "blocked", "q")}, eventTimes{phase: 1000, blocked: 2000}},
		{"blocked", []string{workerStatus(3000, "blocked", "q")}, eventTimes{blocked: 3000}},
		{"restamp moves nothing", []string{workerStatus(3000, "blocked", "q"), statusRow(4000, w, "dispatcher:c1", "blocked", "q", true)}, eventTimes{blocked: 3000}},
		{"pr_open", []string{workerStatus(3000, "pr_open", "#1")}, eventTimes{prOpen: 3000}},
		{"failed", []string{workerStatus(3000, "failed", "x")}, eventTimes{failed: 3000}},
		{"exited", []string{workerStatus(3000, "exited", "x")}, eventTimes{failed: 3000}},
		{"done", []string{workerStatus(3000, "done", "")}, eventTimes{done: 3000}},
		{"reaped", []string{workerStatus(3000, "reaped", "")}, eventTimes{done: 3000}},
		{"migrated", []string{workerStatus(3000, "migrated", "")}, eventTimes{done: 3000}},
		{"merged", []string{prEventRow(5000, "c1", "merged", w)}, eventTimes{merged: 5000}},
		{"closed", []string{prEventRow(5000, "c1", "closed", w)}, eventTimes{}},
		{"conflict", []string{prEventRow(5000, "c1", "conflict", w)}, eventTimes{}},
		{"merged of another crew", []string{prEventRow(5000, "c2", "merged", w)}, eventTimes{}},
		{"role pane status", []string{statusRow(1000, "role:feat/1-a:reviewer", "dispatcher:c1", "working", "x", false)}, eventTimes{}},
		{"metrics sink", []string{statusRow(1000, w, "metrics:c1", "working", "x", false)}, eventTimes{}},
		{"review sink", []string{statusRow(1000, w, "review:c1", "done", "x", false)}, eventTimes{}},
		{"retro sink", []string{statusRow(1000, w, "retro:c1", "done", "x", false)}, eventTimes{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := branchEventsOf(tc.rows...)["feat/1-a"]
			if got != tc.want {
				t.Fatalf("events = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestModelCarriesStatusTimes(t *testing.T) {
	p, _ := modelFixture(t,
		`{"ts":1791360000000,"crew_id":"c1","kind":"dispatch","branch":"feat/1-a","session":"s1","worker_id":"worker:feat/1-a#s1","engine":"claude","model":"sonnet","tier":"standard","title":"Alpha","name":"sage","color":"green","tmux":"colour28"}`,
		`{"ts":1791360100000,"crew_id":"c1","from":"worker:feat/1-a#s1","to":"dispatcher:c1","kind":"status","body":{"state":"working","detail":"plan"}}`)
	m, _, err := model(t.Context(), p, "c1", 1791360300, nil, emptyRoster, live([]string{"feat/1-a"}))
	if err != nil {
		t.Fatal(err)
	}
	ps, _ := buildPlanets(m, 1791360300)
	if len(ps) != 1 || ps[0].ev.phase != 1791360100000 {
		t.Fatalf("planets = %+v", ps)
	}
}

func TestBranchEventsLastRowWinsOverAFutureStamp(t *testing.T) {
	const w = "worker:feat/1-a#s1"
	const far = 9_000_000_000_000_000
	tests := []struct {
		name string
		rows []string
		want eventTimes
	}{
		{"launch", []string{busDoc(map[string]any{"ts": far, "crew_id": "c1", "kind": "dispatch", "branch": "feat/1-a"}),
			busDoc(map[string]any{"ts": 2000, "crew_id": "c1", "kind": "resume", "branch": "feat/1-a"})}, eventTimes{launch: 2000}},
		{"msgIn", []string{msgRow(far, "c1", "dispatcher:c1", w), msgRow(2000, "c1", "dispatcher:c1", w)}, eventTimes{msgIn: 2000}},
		{"msgOut", []string{msgRow(far, "c1", w, "dispatcher:c1"), msgRow(2000, "c1", w, "dispatcher:c1")}, eventTimes{msgOut: 2000}},
		{"phase", []string{workerStatus(far, "working", "plan"), workerStatus(2000, "working", "execute")}, eventTimes{phase: 2000}},
		{"blocked", []string{workerStatus(far, "blocked", "q"), workerStatus(2000, "blocked", "r")}, eventTimes{blocked: 2000}},
		{"prOpen", []string{workerStatus(far, "pr_open", "#1"), workerStatus(2000, "pr_open", "#1")}, eventTimes{prOpen: 2000}},
		{"failed", []string{workerStatus(far, "failed", "x"), workerStatus(2000, "exited", "x")}, eventTimes{failed: 2000}},
		{"done", []string{workerStatus(far, "done", ""), workerStatus(2000, "reaped", "")}, eventTimes{done: 2000}},
		{"merged", []string{prEventRow(far, "c1", "merged", w), prEventRow(2000, "c1", "merged", w)}, eventTimes{merged: 2000}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := branchEventsOf(tc.rows...)["feat/1-a"]
			if got != tc.want {
				t.Fatalf("events = %+v, want %+v", got, tc.want)
			}
		})
	}
}
