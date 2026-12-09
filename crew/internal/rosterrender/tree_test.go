package rosterrender

import (
	"slices"
	"strconv"
	"testing"
)

func TestModeChoice(t *testing.T) {
	cases := []struct {
		name string
		f    treeFixture
		want treeMode
	}{
		{"one repo, three workers", treeFixtures[0], modeTree},
		{"one repo, ten workers and queued tasks", treeFixtures[1], modeTree},
		{"two repos", treeFixtures[2], modeRepos},
		{"12 workers in one repo", manyWorkers(12), modeTree},
		{"13 workers in one repo", manyWorkers(13), modeRepos},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got, _ := tc.f.build(); got.mode != tc.want {
				t.Errorf("mode = %v, want %v", got.mode, tc.want)
			}
		})
	}
}

func TestModeCountsTheRepoOfAQueuedTask(t *testing.T) {
	tr, _ := buildTree([]planet{worker("a", "working")}, nil,
		[]queuedTask{{id: "q", label: "7", repo: "elsewhere"}}, newSlotState(), legend{}, fixtureNow)
	if tr.mode != modeRepos {
		t.Error("a task of another repo does not make the roster multi-repo")
	}
}

func TestStackedWorkersHangUnderTheirBase(t *testing.T) {
	base := worker("feat/1-base", "pr_open")
	base.prURL = "https://github.com/o/r/pull/9"
	kid := worker("feat/2-kid", "working")
	kid.base = base.branch
	loop1, loop2 := worker("l1", "working"), worker("l2", "working")
	loop1.base, loop2.base = "l2", "l1"
	tr, _ := buildTree([]planet{kid, base, loop1, loop2}, nil, nil, newSlotState(), legend{}, fixtureNow)
	if len(tr.groups) != 1 {
		t.Fatalf("%d groups", len(tr.groups))
	}
	var roots []string
	for _, r := range tr.groups[0].roots {
		roots = append(roots, r.p.branch)
		if r.p.branch == "feat/1-base" && (len(r.kids) != 1 || r.kids[0].on != "on #9") {
			t.Errorf("base kids = %+v", r.kids)
		}
	}
	if len(roots) != 2 || !slices.Contains(roots, "feat/1-base") {
		t.Errorf("roots = %v, want the base and one of the cycle (a base cycle must not drop a worker)", roots)
	}
	if got := len(tr.workers()); got != 4 {
		t.Errorf("workers() = %d, want 4", got)
	}
}

func TestBuildTreeCapsAndCounts(t *testing.T) {
	var ps []planet
	for i := range maxPlanets + 5 {
		ps = append(ps, worker("feat/"+strconv.Itoa(i)+"-w", "working"))
	}
	var holds []queuedHold
	for i := range maxHolds + 3 {
		holds = append(holds, queuedHold{id: "h" + strconv.Itoa(i), label: "x"})
	}
	tr, next := buildTree(ps, holds, nil, newSlotState(), legend{done: 4}, fixtureNow)
	if tr.hidden != 5 || len(next.Order) != maxPlanets {
		t.Errorf("hidden = %d, drawn = %d", tr.hidden, len(next.Order))
	}
	if tr.more != 3 || len(tr.waiting) != maxHolds {
		t.Errorf("more = %d, waiting = %d", tr.more, len(tr.waiting))
	}
	if tr.folded != 4 {
		t.Errorf("folded = %d, want 4", tr.folded)
	}
}

func TestGlowSameSecond(t *testing.T) {
	const now = 1791360000.0
	inSecond := worker("feat/1-in", "working")
	inSecond.ts = now*1000 + 400
	future := worker("feat/2-future", "working")
	future.ts = (now + 1) * 1000
	tr, _ := buildTree([]planet{inSecond, future}, nil, nil, newSlotState(), legend{}, now)
	glow := map[string]bool{}
	for _, n := range tr.workers() {
		glow[n.p.branch] = n.glow
	}
	if !glow["feat/1-in"] {
		t.Error("a worker active 400 ms into the current wall second does not glow")
	}
	if glow["feat/2-future"] {
		t.Error("a worker a whole second in the future glows")
	}
}
