package rosterrender

import (
	"reflect"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/bus"
)

func msgRow(ts int64, crew, from, to string) string {
	return busDoc(map[string]any{"ts": ts, "crew_id": crew, "kind": "msg", "from": from, "to": to, "body": "hi"})
}

func branchEventsOf(lines ...string) map[string]eventTimes {
	return branchEvents(bus.EventsFromLines(lines), "c1")
}

func TestBranchEventsLatestPerKind(t *testing.T) {
	got := branchEventsOf(
		busDoc(map[string]any{"ts": 3000, "crew_id": "c1", "kind": "resume", "branch": "feat/1-a", "session": "s9"}),
		busDoc(map[string]any{"ts": 1000, "crew_id": "c1", "kind": "dispatch", "branch": "feat/1-a", "session": "s1"}),
		busDoc(map[string]any{"ts": 2000, "crew_id": "c1", "kind": "dispatch", "branch": "feat/1-a", "session": "s2"}),
		msgRow(7000, "c1", "worker:feat/1-a#s9", "dispatcher:c1"),
		msgRow(5000, "c1", "dispatcher:c1", "worker:feat/1-a#s9"),
		msgRow(6000, "c1", "dispatcher:c1", "worker:feat/1-a#s9"),
		msgRow(4000, "c1", "worker:feat/1-a#s9", "dispatcher:c1"),
	)
	want := map[string]eventTimes{"feat/1-a": {launch: 3000, msgIn: 6000, msgOut: 7000}}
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
