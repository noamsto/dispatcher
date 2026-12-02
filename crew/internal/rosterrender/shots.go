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
)

// shot is one live one-shot animation on a card.
type shot struct {
	kind shotKind
	age  float64 // seconds since the event, 0 <= age < oneShotSeconds
}

const oneShotSeconds = 1.8

// markShots sets node.shots on the drawn workers and returns the real-clock ms
// at which the last marked one-shot ends, 0 when none is marked. Like
// markMotion it skips stale workers and keeps the newest maxAnimated events,
// ties by branch, repo and kind.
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
		for _, e := range []struct {
			kind shotKind
			ts   float64
		}{{shotLaunch, n.p.ev.launch}, {shotMsgIn, n.p.ev.msgIn}, {shotMsgOut, n.p.ev.msgOut}} {
			if age := (nowMS - e.ts) / 1000; e.ts > 0 && age >= 0 && age < oneShotSeconds {
				live = append(live, candidate{n, e.kind, e.ts})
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
