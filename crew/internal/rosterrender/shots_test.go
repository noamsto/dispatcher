package rosterrender

import (
	"strconv"
	"testing"
)

const shotNowMS = fixtureNow * 1000

// shotWorker rests in the class the events imply: a done or failed event
// plays only on a card that resolved to done.
func shotWorker(branch string, ev eventTimes) planet {
	state := "working"
	if ev.done > 0 || ev.failed > 0 {
		state = "done"
	}
	p := crewWorker(branch, branch, state, agoMs(30))
	p.ev = ev
	return p
}

func shotsOf(t tree) map[string][]shot {
	out := map[string][]shot{}
	for _, n := range t.workers() {
		if len(n.shots) > 0 {
			out[n.p.branch] = n.shots
		}
	}
	return out
}

func TestMarkShotsWindow(t *testing.T) {
	tests := []struct {
		name string
		ev   eventTimes
		want []shot
	}{
		{"launch live", eventTimes{launch: shotNowMS - 400}, []shot{{shotLaunch, 0.4}}},
		{"exactly the window", eventTimes{launch: shotNowMS - 1800}, nil},
		{"in the future", eventTimes{launch: shotNowMS + 100}, nil},
		{"phase", eventTimes{phase: shotNowMS - 300}, []shot{{shotPhase, 0.3}}},
		{"blocked", eventTimes{blocked: shotNowMS - 300}, []shot{{shotBlocked, 0.3}}},
		{"prOpen", eventTimes{prOpen: shotNowMS - 300}, []shot{{shotPROpen, 0.3}}},
		{"failed", eventTimes{failed: shotNowMS - 300}, []shot{{shotFailed, 0.3}}},
		{"done", eventTimes{done: shotNowMS - 300}, []shot{{shotDone, 0.3}}},
		{"merged", eventTimes{merged: shotNowMS - 300}, []shot{{shotMerged, 0.3}}},
		{"phase at the window", eventTimes{phase: shotNowMS - 1800}, nil},
		{"done in the future", eventTimes{done: shotNowMS + 100}, nil},
		{"msgIn and msgOut", eventTimes{msgIn: shotNowMS - 200, msgOut: shotNowMS - 600}, []shot{{shotMsgIn, 0.2}, {shotMsgOut, 0.6}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tr, _ := buildFixture([]planet{shotWorker("feat/1-a", tc.ev)}, nil, nil)
			markShots(&tr, shotNowMS)
			got := shotsOf(tr)["feat/1-a"]
			if len(got) != len(tc.want) {
				t.Fatalf("shots = %v, want %v", got, tc.want)
			}
			for _, w := range tc.want {
				found := false
				for _, g := range got {
					found = found || (g.kind == w.kind && g.age > w.age-eps && g.age < w.age+eps)
				}
				if !found {
					t.Errorf("shots = %v, missing %v", got, w)
				}
			}
		})
	}
}

func TestMarkShotsCap(t *testing.T) {
	var ps []planet
	for i := range 9 {
		ps = append(ps, shotWorker("feat/"+strconv.Itoa(i+1)+"-w", eventTimes{msgIn: shotNowMS - 1000 + float64(i)*10}))
	}
	tr, _ := buildFixture(ps, nil, nil)
	markShots(&tr, shotNowMS)
	got := shotsOf(tr)
	if len(got) != maxAnimated {
		t.Fatalf("marked %d nodes, want %d", len(got), maxAnimated)
	}
	if _, ok := got["feat/1-w"]; ok {
		t.Error("the oldest event was kept, want it left out")
	}
}

func TestMarkShotsCapTiesByBranch(t *testing.T) {
	var ps []planet
	for i := range 9 {
		ps = append(ps, shotWorker("feat/"+strconv.Itoa(i+1)+"-w", eventTimes{msgIn: shotNowMS - 500}))
	}
	tr, _ := buildFixture(ps, nil, nil)
	markShots(&tr, shotNowMS)
	got := shotsOf(tr)
	if _, ok := got["feat/9-w"]; ok || len(got) != maxAnimated {
		t.Errorf("marked %v, want the first eight branches", got)
	}
}

func TestMarkShotsSkipsStale(t *testing.T) {
	p := shotWorker("feat/1-a", eventTimes{launch: shotNowMS - 400})
	p.stale = true
	tr, _ := buildFixture([]planet{p}, nil, nil)
	if at := markShots(&tr, shotNowMS); at != 0 || len(shotsOf(tr)) != 0 {
		t.Errorf("stale worker marked: %v, redrawAt %d", shotsOf(tr), at)
	}
}

func TestMarkShotsRedrawAt(t *testing.T) {
	tr, _ := buildFixture([]planet{shotWorker("feat/1-a", eventTimes{launch: shotNowMS - 1000, msgIn: shotNowMS - 1500})}, nil, nil)
	if got, want := markShots(&tr, shotNowMS), int64(shotNowMS-1000+1800); got != want {
		t.Errorf("redrawAt = %d, want %d", got, want)
	}

	tr, _ = buildFixture([]planet{shotWorker("feat/1-a", eventTimes{launch: shotNowMS - 5000})}, nil, nil)
	if got := markShots(&tr, shotNowMS); got != 0 {
		t.Errorf("redrawAt = %d with no live event, want 0", got)
	}

	var ps []planet
	for i := range 9 {
		ps = append(ps, shotWorker("feat/"+strconv.Itoa(i+1)+"-w", eventTimes{msgIn: shotNowMS - 1700 + float64(i)*100}))
	}
	tr, _ = buildFixture(ps, nil, nil)
	if got, want := markShots(&tr, shotNowMS), int64(shotNowMS-900+1800); got != want {
		t.Errorf("redrawAt = %d, want %d", got, want)
	}
}

func TestMarkShotsEmptyTree(t *testing.T) {
	var tr tree
	if got := markShots(&tr, shotNowMS); got != 0 {
		t.Errorf("redrawAt = %d, want 0", got)
	}
}

func TestMarkShotsCapAcrossKinds(t *testing.T) {
	var ps []planet
	for i := range maxAnimated + 2 {
		ps = append(ps, shotWorker("feat/"+strconv.Itoa(i+1)+"-w", eventTimes{blocked: shotNowMS - 1000 + float64(i)*10}))
	}
	tr, _ := buildFixture(ps, nil, nil)
	markShots(&tr, shotNowMS)
	got := shotsOf(tr)
	if len(got) != maxAnimated {
		t.Fatalf("marked %d nodes, want %d", len(got), maxAnimated)
	}
	for _, b := range []string{"feat/1-w", "feat/2-w"} {
		if _, ok := got[b]; ok {
			t.Errorf("%s kept, want the two oldest left out", b)
		}
	}
}

func TestMarkShotsSameTargetGroups(t *testing.T) {
	tests := []struct {
		name string
		ev   eventTimes
		want []shotKind
	}{
		{"done after launch", eventTimes{launch: shotNowMS - 1000, done: shotNowMS - 500}, []shotKind{shotDone}},
		{"launch after done (resume)", eventTimes{done: shotNowMS - 1000, launch: shotNowMS - 500}, []shotKind{shotLaunch}},
		{"failed after launch", eventTimes{launch: shotNowMS - 1000, failed: shotNowMS - 500}, []shotKind{shotFailed}},
		{"launch after failed", eventTimes{failed: shotNowMS - 1000, launch: shotNowMS - 500}, []shotKind{shotLaunch}},
		{"done after failed", eventTimes{failed: shotNowMS - 1000, done: shotNowMS - 500}, []shotKind{shotDone}},
		{"merged after prOpen", eventTimes{prOpen: shotNowMS - 1000, merged: shotNowMS - 500}, []shotKind{shotMerged}},
		{"prOpen after merged", eventTimes{merged: shotNowMS - 1000, prOpen: shotNowMS - 500}, []shotKind{shotPROpen}},
		{"launch, failed, prOpen", eventTimes{launch: shotNowMS - 1500, failed: shotNowMS - 1000, prOpen: shotNowMS - 500}, []shotKind{shotFailed, shotPROpen}},
		{"different groups both play", eventTimes{done: shotNowMS - 1000, merged: shotNowMS - 500, phase: shotNowMS - 700}, []shotKind{shotDone, shotMerged, shotPhase}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tr, _ := buildFixture([]planet{shotWorker("feat/1-a", tc.ev)}, nil, nil)
			markShots(&tr, shotNowMS)
			got := shotsOf(tr)["feat/1-a"]
			if len(got) != len(tc.want) {
				t.Fatalf("shots = %v, want kinds %v", got, tc.want)
			}
			for _, k := range tc.want {
				if _, ok := shotAge(got, k); !ok {
					t.Errorf("shots = %v, missing kind %v", got, k)
				}
			}
		})
	}
}

func TestMarkShotsGroupLoserDoesNotTakeCapSlot(t *testing.T) {
	var ps []planet
	ps = append(ps, shotWorker("feat/0-a", eventTimes{launch: shotNowMS - 1700, done: shotNowMS - 100}))
	for i := range maxAnimated - 1 {
		ps = append(ps, shotWorker("feat/"+strconv.Itoa(i+1)+"-w", eventTimes{msgIn: shotNowMS - 1000 + float64(i)*10}))
	}
	tr, _ := buildFixture(ps, nil, nil)
	markShots(&tr, shotNowMS)
	if got := shotsOf(tr); len(got) != maxAnimated {
		t.Errorf("marked %d nodes, want %d", len(got), maxAnimated)
	}
}

func TestMarkShotsRedrawAtKinds(t *testing.T) {
	ev := eventTimes{launch: shotNowMS - 1700, done: shotNowMS - 900, phase: shotNowMS - 1200, merged: shotNowMS - 300}
	tr, _ := buildFixture([]planet{shotWorker("feat/1-a", ev)}, nil, nil)
	if got, want := markShots(&tr, shotNowMS), int64(shotNowMS-300+1800); got != want {
		t.Errorf("redrawAt = %d, want %d", got, want)
	}
}

func TestMarkShotsDoneAndFailedNeedADoneClass(t *testing.T) {
	for _, tc := range []struct {
		name string
		ev   eventTimes
	}{
		{"failed", eventTimes{failed: shotNowMS - 300}},
		{"done", eventTimes{done: shotNowMS - 300}},
		{"failed over a launch", eventTimes{launch: shotNowMS - 900, failed: shotNowMS - 300}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := crewWorker("feat/1-a", "feat/1-a", "working", agoMs(30))
			p.ev = tc.ev
			tr, _ := buildFixture([]planet{p}, nil, nil)
			markShots(&tr, shotNowMS)
			for _, s := range shotsOf(tr)["feat/1-a"] {
				if s.kind == shotFailed || s.kind == shotDone {
					t.Errorf("a working card plays %v", s)
				}
			}
			if tc.ev.launch > 0 && len(shotsOf(tr)["feat/1-a"]) != 1 {
				t.Errorf("shots = %v, want the launch alone", shotsOf(tr))
			}
		})
	}
}
