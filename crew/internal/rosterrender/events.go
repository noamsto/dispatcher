package rosterrender

import (
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/bus"
)

// eventTimes is the last bus event, in log order, of each kind that drives a
// one-shot animation, per branch, in real-clock ms; 0 is none.
type eventTimes struct {
	launch, msgIn, msgOut                        float64
	phase, blocked, prOpen, failed, done, merged float64
}

// branchEvents folds the crew's launches (dispatch, resume), the messages
// between a worker and the dispatcher, a worker's status changes and its PR's
// merge into the time of the last row of each kind per branch. The last row
// wins, not the greatest stamp, so one row with a future or non-finite ts cannot
// silence its kind for as long as it stays in the log. Messages and statuses to
// or from a role pane, metrics, retro or review are not a worker's own traffic
// and are left out.
func branchEvents(evs []bus.Event, crew string) map[string]eventTimes {
	out := map[string]eventTimes{}
	last := map[string][2]string{}
	for _, ev := range evs {
		doc, ok := ev.Doc.(map[string]any)
		if !ok || ev.CrewID != crew {
			continue
		}
		ts := number(doc["ts"])
		body, _ := doc["body"].(map[string]any)
		switch ev.Kind {
		case bus.KindDispatch, bus.KindResume:
			if ev.Branch != "" {
				e := out[ev.Branch]
				e.launch = ts
				out[ev.Branch] = e
			}
		case bus.KindMsg:
			if branch, ok := workerAddr(ev.To); ok && strings.HasPrefix(ev.From, "dispatcher:") {
				e := out[branch]
				e.msgIn = ts
				out[branch] = e
			} else if branch, ok := workerAddr(ev.From); ok && strings.HasPrefix(ev.To, "dispatcher:") {
				e := out[branch]
				e.msgOut = ts
				out[branch] = e
			}
		case bus.KindStatus:
			branch, ok := workerAddr(ev.From)
			if !ok || !strings.HasPrefix(ev.To, "dispatcher:") {
				continue
			}
			state, _ := body["state"].(string)
			detail, _ := body["detail"].(string)
			prev, seen := last[branch]
			cur := [2]string{state, detail}
			last[branch] = cur
			e := out[branch]
			switch state {
			case "blocked":
				if restamp, _ := body["restamp"].(bool); !restamp {
					e.blocked = ts
				}
			case "pr_open":
				e.prOpen = ts
			case "failed", "exited":
				e.failed = ts
			case "done", "reaped", "migrated":
				e.done = ts
			default:
				if !seen || prev != cur {
					e.phase = ts
				}
			}
			out[branch] = e
		case bus.KindPREvent:
			if event, _ := body["event"].(string); event != "merged" {
				continue
			}
			worker, _ := body["worker"].(string)
			if branch, ok := workerAddr(worker); ok {
				e := out[branch]
				e.merged = ts
				out[branch] = e
			}
		// No animation: listed so the exhaustive linter sees every kind handled.
		case bus.KindWindow, bus.KindNudge, bus.KindNudgeWait, bus.KindReap, bus.KindRelease, bus.KindClaim, bus.KindReclaim, bus.KindVerify:
		}
	}
	return out
}

// workerAddr is the branch of a `worker:<branch>#<session>` address; the
// session is whatever follows the last `#`.
func workerAddr(addr string) (string, bool) {
	rest, ok := strings.CutPrefix(addr, "worker:")
	if !ok {
		return "", false
	}
	if i := strings.LastIndex(rest, "#"); i >= 0 {
		rest = rest[:i]
	}
	return rest, rest != ""
}
