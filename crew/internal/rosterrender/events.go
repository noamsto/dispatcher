package rosterrender

import (
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/bus"
)

// eventTimes is the latest bus event of each kind that drives a one-shot
// animation, per branch, in real-clock ms; 0 is none.
type eventTimes struct {
	launch, msgIn, msgOut float64
}

// branchEvents folds the crew's launches (dispatch, resume) and the messages
// between a worker and the dispatcher into the latest time of each kind per
// branch. Messages to or from a role pane, metrics, retro or review are not a
// worker's own traffic and are left out.
func branchEvents(evs []bus.Event, crew string) map[string]eventTimes {
	out := map[string]eventTimes{}
	for _, ev := range evs {
		doc, ok := ev.Doc.(map[string]any)
		if !ok || ev.CrewID != crew {
			continue
		}
		ts := number(doc["ts"])
		if ev.Kind == bus.KindDispatch || ev.Kind == bus.KindResume {
			if ev.Branch != "" {
				e := out[ev.Branch]
				e.launch = max(e.launch, ts)
				out[ev.Branch] = e
			}
			continue
		}
		if ev.Kind != bus.KindMsg {
			continue
		}
		if branch, ok := workerAddr(ev.To); ok && strings.HasPrefix(ev.From, "dispatcher:") {
			e := out[branch]
			e.msgIn = max(e.msgIn, ts)
			out[branch] = e
		} else if branch, ok := workerAddr(ev.From); ok && strings.HasPrefix(ev.To, "dispatcher:") {
			e := out[branch]
			e.msgOut = max(e.msgOut, ts)
			out[branch] = e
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
