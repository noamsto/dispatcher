package rosterrender

import (
	"cmp"
	"slices"
	"strings"
)

type treeMode int

const (
	// modeTree draws one tree under the dispatcher; modeRepos draws one box per
	// repo.
	modeTree treeMode = iota
	modeRepos
)

// reposAbove is the drawn-worker count past which one tree is too wide to read
// and the roster is grouped even for a single repo.
const reposAbove = 12

// glowSeconds is how long after its last activity a worker's card glows.
const glowSeconds = 60.0

// freshSeconds is how long a new pr_open or failed card flashes.
const freshSeconds = 60.0

// node is a drawn worker with the stacked workers built on its branch.
type node struct {
	p    planet
	kids []*node
	// on names the base worker of a stacked one: `on #N`.
	on                string
	flow, pulse, glow bool
	flash             bool
	shots             []shot
}

// waitNode is a queued hold or task, which has no worker yet.
type waitNode struct {
	kind            cardKind
	id, label       string
	engine, window  string // a quota hold
	repo, repoLabel string
	on              string // `after #N #M` toward the drawn workers a task waits on
}

// group is one repo's workers, roots in persisted sequence order.
type group struct {
	repo, label string
	roots       []*node
}

// tree is the whole picture before geometry. folded counts done or failed
// workers no longer drawn, hidden the workers past maxPlanets and more the
// holds and tasks past maxHolds, so the header can say what is not drawn.
type tree struct {
	counts  legend
	folded  int
	hidden  int
	more    int
	mode    treeMode
	groups  []group
	waiting []waitNode // holds first, then tasks
	now     float64    // wall seconds
}

// workers is every drawn worker in layout order: a root, then the workers
// stacked on it, group by group.
func (t tree) workers() []*node {
	var out []*node
	var walk func(n *node)
	walk = func(n *node) {
		out = append(out, n)
		for _, k := range n.kids {
			walk(k)
		}
	}
	for _, g := range t.groups {
		for _, r := range g.roots {
			walk(r)
		}
	}
	return out
}

// buildTree groups the drawn workers by repo in the persisted sequence order,
// so a redraw does not shuffle them, and hangs a stacked worker under its base.
// Repos come in the order they first appear in the persisted sequence, new ones
// after by label.
func buildTree(ps []planet, holds []queuedHold, queued []queuedTask, prev slotState, lg legend, now float64) (tree, slotState) {
	groups := map[string][]planet{}
	labels := map[string]string{}
	for _, p := range ps {
		groups[p.repo] = append(groups[p.repo], p)
		if l, ok := labels[p.repo]; !ok || p.repoLabel < l {
			labels[p.repo] = p.repoLabel
		}
	}

	t := tree{counts: lg, now: now}
	next := newSlotState()
	room := maxPlanets
	byKey := map[planetKey]planet{}
	for _, repo := range laneOrder(prev, groups, labels) {
		g := groups[repo]
		seq := sequence(repoSlots(prev, repo), g)
		seq = seq[:min(len(seq), room)]
		if len(seq) == 0 {
			continue
		}
		room -= len(seq)
		grp := group{repo: repo, label: labels[repo]}
		byBranch := map[string]*node{}
		nodes := make([]*node, 0, len(seq))
		for _, i := range seq {
			n := &node{p: g[i]}
			nodes = append(nodes, n)
			byBranch[g[i].branch] = n
			byKey[n.p.key()] = n.p
			next.Order = append(next.Order, slotEntry{Branch: g[i].branch, Class: g[i].class, Host: g[i].host, Repo: repo})
		}
		parent := map[*node]*node{}
		for _, n := range nodes {
			base := byBranch[n.p.base]
			if base == nil || base == n {
				continue
			}
			for a := base; a != nil; a = parent[a] {
				if a == n {
					base = nil
					break
				}
			}
			if base == nil {
				continue
			}
			parent[n] = base
			base.kids = append(base.kids, n)
			n.on = "on " + refLabel(base.p)
		}
		for _, n := range nodes {
			if parent[n] == nil {
				grp.roots = append(grp.roots, n)
			}
		}
		t.groups = append(t.groups, grp)
	}

	t.hidden = len(ps) - len(next.Order)
	done := 0
	for _, p := range ps {
		if p.class == classDone {
			done++
		}
	}
	t.folded = max(lg.done+lg.failed-done, 0)

	t.more = max(len(holds)+len(queued)-maxHolds, 0)
	holds = holds[:min(len(holds), maxHolds)]
	queued = queued[:min(len(queued), maxHolds-len(holds))]
	for _, h := range holds {
		t.waiting = append(t.waiting, waitNode{kind: kindHold, id: h.id, label: h.label, engine: h.engine, window: h.window})
	}
	repos := map[string]bool{}
	for k := range byKey {
		repos[k.repo] = true
	}
	for _, q := range queued {
		w := waitNode{kind: kindTask, id: q.id, label: q.label, repo: q.repo, repoLabel: q.repoLabel}
		if refs := afterRefs(byKey, q); len(refs) > 0 {
			w.on = "after " + strings.Join(refs, " ")
		}
		t.waiting = append(t.waiting, w)
		repos[q.repo] = true
	}
	if len(repos) > 1 || len(next.Order) > reposAbove {
		t.mode = modeRepos
	}

	markMotion(&t)
	return t, next
}

// markMotion sets what moves, each kind capped at maxAnimated and given to the
// newest workers first, ties by branch and repo: the flow of working workers,
// the pulse of blocked ones and the glow of those active in the last minute. A
// stale worker is not live, so it never moves, and a finished one does not
// glow. The fresh flash of a pr_open or failed card under freshSeconds old is
// not capped, since it is finite.
func markMotion(t *tree) {
	ranked := t.workers()
	slices.SortFunc(ranked, func(x, y *node) int {
		return cmp.Or(cmp.Compare(y.p.ts, x.p.ts), strings.Compare(x.p.branch, y.p.branch), strings.Compare(x.p.repo, y.p.repo))
	})
	flow, pulse, glow := 0, 0, 0
	for _, n := range ranked {
		if n.p.stale {
			continue
		}
		switch {
		case n.p.class == classWorking && flow < maxAnimated:
			n.flow = true
			flow++
		case n.p.class == classBlocked && pulse < maxAnimated:
			n.pulse = true
			pulse++
		}
		age := t.now - n.p.ts/1000
		if (n.p.class == classPROpen || n.p.state == "failed") && age >= 0 && age < freshSeconds {
			n.flash = true
		}
		if n.p.class != classDone && age >= 0 && age < glowSeconds && glow < maxAnimated {
			n.glow = true
			glow++
		}
	}
}
