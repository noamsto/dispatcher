package reap

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/remote"
)

// remoteLeft is the detail a retirement records.
const remoteLeft = "host unreachable; remote worktree left"

// retireRemote retires a remote worker whose host cannot answer once its
// branch's PR has landed, so the roster stops showing finished work as live.
// The retirement is a branch-level `reap` row, which drops the branch from the
// crew's remote workers until a later remote dispatch; the remote tree and bus
// are never touched. An open PR, no PR or a host that answers keeps the row.
// Without a RemoteProbe, nothing is retired.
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
			if state == "" || !r.closedAfter(ctx, pr, remote.Millis(w.TS)) {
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
				_, _ = fmt.Fprintf(r.stderr, "crew reap: could not record the retirement of %s: %v\n", w.Branch, err)
				continue
			}
			r.say("retired " + w.Branch + " (PR " + state + "; " + remoteLeft + ")")
		}
	}
}

// closedAfter is true when the PR closed after the dispatch at ts (ms): a
// branch name reused for new remote work whose only PR is an old landed one
// must not retire the live worker. An unreadable time keeps the row.
func (r *run) closedAfter(ctx context.Context, pr string, ts int64) bool {
	out, err := r.p.Gh.Run(ctx, "pr", "view", pr, "--json", "closedAt", "--jq", ".closedAt")
	if err != nil {
		return false
	}
	closed, err := time.Parse(time.RFC3339, strings.TrimSpace(out))
	return err == nil && closed.UnixMilli() > ts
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
