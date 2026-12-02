package rosterrender

import (
	"strconv"
	"testing"
)

const shotNowMS = fixtureNow * 1000

func shotWorker(branch string, ev eventTimes) planet {
	p := crewWorker(branch, branch, "working", agoMs(30))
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
