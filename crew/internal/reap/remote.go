package reap

import (
	"context"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/remote"
)

// remoteLeft is what a retirement records about the remote side it never touched.
const remoteLeft = "host unreachable; remote worktree left"

// retireRemote retires a remote worker whose host cannot answer once its
// branch's PR has landed: no remote status or remote reap will ever arrive, so
// the roster would show finished work as live forever. The retirement is the
// branch-level `reap` row, which drops the branch from the crew's remote
// workers (and stops following it) until a later remote dispatch. The remote
// tree and bus are never touched: the host's own reap cleans its side when it
// returns. An open PR, no PR or a host that answers keeps the row. Without a
// RemoteProbe, reachability is unknown and nothing is retired.
func (r *run) retireRemote(ctx context.Context) {
	if r.o.RemoteProbe == nil || r.json {
		return
	}
	events, err := r.repoEvents()
	if err != nil {
		return
	}
	reachable := map[string]bool{}
	for _, crew := range remoteCrews(events) {
		for _, w := range remote.RemoteWorkers(events, crew) {
			pr, state := r.landedPR(ctx, w.Branch)
			if state == "" {
				continue
			}
			up, probed := reachable[w.Host]
			if !probed {
				up = r.o.RemoteProbe(ctx, r.trusted, w.Host, crew)
				reachable[w.Host] = up
			}
			if up {
				continue
			}
			if r.dry {
				r.note("would retire " + w.Branch + " (PR " + state + "; " + remoteLeft + ")")
				continue
			}
			row := reapRowJSON{
				TS:      r.p.Clock.Now().UnixMilli(),
				Kind:    "reap",
				CrewID:  crew,
				Branch:  w.Branch,
				Repo:    repoTag(r.paths.Common),
				PR:      pr,
				PRState: state,
				Detail:  remoteLeft,
			}
			if err := r.p.Append(rowLog(r.paths, crew), rowLine(row)); err != nil {
				continue
			}
			r.say("retired " + w.Branch + " (PR " + state + "; " + remoteLeft + ")")
		}
	}
}

// remoteCrews is the distinct crews, in first-seen order, with a remote dispatch row.
func remoteCrews(events []bus.Event) []string {
	var crews []string
	seen := map[string]bool{}
	for _, e := range events {
		if e.Kind != bus.KindDispatch || e.CrewID == "" || seen[e.CrewID] {
			continue
		}
		doc, _ := e.Doc.(map[string]any)
		if doc["remote"] != true {
			continue
		}
		seen[e.CrewID] = true
		crews = append(crews, e.CrewID)
	}
	return crews
}
