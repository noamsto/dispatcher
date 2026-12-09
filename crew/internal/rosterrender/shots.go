package rosterrender

import (
	"cmp"
	"slices"
	"strings"
)

type shotKind int

const (
	shotLaunch shotKind = iota
	shotMsgIn
	shotMsgOut
	shotPhase
	shotBlocked
	shotPROpen
	shotFailed
	shotDone
	shotMerged
)

// shotGroup names the element attribute a kind animates when two kinds cannot
// both play on it: the card opacity (launch, done, failed) and the check badge
// (prOpen, merged). Kinds with group 0 stack freely.
func shotGroup(k shotKind) int {
	switch k {
	case shotLaunch, shotDone, shotFailed:
		return 1
	case shotPROpen, shotMerged:
		return 2
	case shotMsgIn, shotMsgOut, shotPhase, shotBlocked:
		return 0
	}
	return 0
}

// shot is one live one-shot animation on a card.
type shot struct {
	kind shotKind
	age  float64 // seconds since the event, 0 <= age < oneShotSeconds
}

const oneShotSeconds = 1.8

// markShots sets node.shots on the drawn workers and returns the real-clock ms
// at which the last marked one-shot ends, 0 when none is marked. Like
// markMotion it skips stale workers and keeps the newest maxAnimated events,
// ties by branch, repo and kind. A worker's candidates that share a target
// attribute keep only the newest, before the cap.
func markShots(t *tree, nowMS float64) (redrawAt int64) {
	type candidate struct {
		n    *node
		kind shotKind
		ts   float64
	}
	var live []candidate
	for _, n := range t.workers() {
		if n.p.stale {
			continue
		}
		var mine []candidate
		for _, e := range []struct {
			kind shotKind
			ts   float64
		}{
			{shotLaunch, n.p.ev.launch}, {shotMsgIn, n.p.ev.msgIn}, {shotMsgOut, n.p.ev.msgOut},
			{shotPhase, n.p.ev.phase}, {shotBlocked, n.p.ev.blocked}, {shotPROpen, n.p.ev.prOpen},
			{shotFailed, n.p.ev.failed}, {shotDone, n.p.ev.done}, {shotMerged, n.p.ev.merged},
		} {
			// The roster fold puts a falsely exited live worker back to a live
			// class; its card does not rest dimmed, so it must not fade or flash.
			if (e.kind == shotDone || e.kind == shotFailed) && n.p.class != classDone {
				continue
			}
			if age := (nowMS - e.ts) / 1000; e.ts > 0 && age >= 0 && age < oneShotSeconds {
				mine = append(mine, candidate{n, e.kind, e.ts})
			}
		}
		newest := map[int]float64{}
		for _, c := range mine {
			if g := shotGroup(c.kind); g != 0 {
				newest[g] = max(newest[g], c.ts)
			}
		}
		for _, c := range mine {
			if g := shotGroup(c.kind); g == 0 || c.ts == newest[g] {
				live = append(live, c)
			}
		}
	}
	slices.SortFunc(live, func(x, y candidate) int {
		return cmp.Or(cmp.Compare(y.ts, x.ts), strings.Compare(x.n.p.branch, y.n.p.branch), strings.Compare(x.n.p.repo, y.n.p.repo), cmp.Compare(x.kind, y.kind))
	})
	for _, c := range live[:min(len(live), maxAnimated)] {
		c.n.shots = append(c.n.shots, shot{c.kind, (nowMS - c.ts) / 1000})
		redrawAt = max(redrawAt, int64(c.ts+oneShotSeconds*1000))
	}
	return redrawAt
}
