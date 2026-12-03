package remote

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/resolve"
)

// Worker is a branch whose newest dispatch row in a crew is remote:true: where
// it runs, and the codename and ts the row records.
type Worker struct {
	Host, Branch, Name string
	TS                 any
}

// RemoteWorkers is crew's remote workers, sorted by host then branch. A reap
// row (it carries no crew_id) drops its branch until a later remote dispatch.
func RemoteWorkers(rows []bus.Event, crew string) []Worker {
	newest := map[string]Worker{}
	for _, e := range rows {
		if e.Kind == bus.KindReap {
			delete(newest, e.Branch)
			continue
		}
		doc, ok := dispatchRow(e, crew)
		if !ok {
			continue
		}
		name, _ := doc["name"].(string)
		if host, remote := isRemote(doc); remote && host != "" {
			newest[e.Branch] = Worker{Host: host, Branch: e.Branch, Name: name, TS: doc["ts"]}
		} else {
			delete(newest, e.Branch)
		}
	}
	workers := make([]Worker, 0, len(newest))
	for _, w := range newest {
		workers = append(workers, w)
	}
	slices.SortFunc(workers, func(a, b Worker) int {
		return cmp.Or(strings.Compare(a.Host, b.Host), strings.Compare(a.Branch, b.Branch))
	})
	return workers
}

// HostLayouts is the layout each remote host of crew was dispatched under: the
// newest remote:true dispatch row of the crew per host decides, 2 only for a
// crew_layout that is the JSON number 2.
func HostLayouts(rows []bus.Event, crew string) map[string]int {
	layouts := map[string]int{}
	for _, e := range rows {
		doc, ok := dispatchRow(e, crew)
		if !ok {
			continue
		}
		host, remote := isRemote(doc)
		if !remote || host == "" {
			continue
		}
		layouts[host] = 1
		if doc["crew_layout"] == json.Number("2") {
			layouts[host] = 2
		}
	}
	return layouts
}

// ActiveHosts is HostLayouts limited to the hosts that still have a remote
// session worth following: one not retired. A session is retired once its
// newest status is reaped or migrated, or a newer dispatch row (or a reap row)
// moved its branch off the host; a session with no status at all is not.
//
// A remote worker's status lands on its host's bus, not on rows, so seen is
// the retiring statuses a relay observed there: SeenKey(host, worker id) to the
// local ts of such a status, and SeenKey(host, branch) likewise. A dispatch row
// naming a worker_id is retired by a retiring status of that worker, or of a
// later session of the branch on the host (a remote resume posts no dispatch
// row here; session ids are s<epoch>-<pid>, so a later one has a later epoch,
// when the clocks agree) observed after the row. A late status of an earlier
// session leaves it be. A row
// naming none is retired by the branch key when that is newer than the row. A
// reap row that only records a migration to the session's own host, and a local
// status row of another session, leave a session be.
func ActiveHosts(rows []bus.Event, crew string, seen map[string]int64) map[string]int {
	type session struct {
		host     string
		workerID string
		ts       int64
		retired  bool
	}
	sessions := map[string]*session{}
	for _, e := range rows {
		switch {
		case e.Kind == bus.KindReap:
			doc, _ := e.Doc.(map[string]any)
			if s := sessions[e.Branch]; s != nil && doc["migrated_to"] == s.host {
				continue
			}
			delete(sessions, e.Branch)
		case e.Kind == bus.KindDispatch:
			doc, ok := dispatchRow(e, crew)
			if !ok {
				continue
			}
			if host, remote := isRemote(doc); remote && host != "" {
				id, _ := doc["worker_id"].(string)
				sessions[e.Branch] = &session{host: host, workerID: id, ts: Millis(doc["ts"])}
			} else {
				delete(sessions, e.Branch)
			}
		case e.Kind == bus.KindStatus && e.CrewID == crew:
			if s := sessions[WorkerBranch(e.From)]; s != nil && strings.HasPrefix(e.From, "worker:") && (s.workerID == "" || s.workerID == e.From) {
				s.retired = Retiring(StatusState(e.Doc))
			}
		}
	}
	active := map[string]bool{}
	for branch, s := range sessions {
		switch {
		case s.retired:
		case s.workerID != "":
			if !retiredByWorker(seen, s.host, branch, s.workerID, s.ts) {
				active[s.host] = true
			}
		case seen[SeenKey(s.host, branch)] <= s.ts:
			active[s.host] = true
		}
	}
	layouts := HostLayouts(rows, crew)
	for host := range layouts {
		if !active[host] {
			delete(layouts, host)
		}
	}
	return layouts
}

// retiredByWorker is whether seen holds a retiring status on host of workerID
// itself or of a later session of branch, observed after the dispatch row.
func retiredByWorker(seen map[string]int64, host, branch, workerID string, dispatchTS int64) bool {
	if _, ok := seen[SeenKey(host, workerID)]; ok {
		return true
	}
	epoch := SessionEpoch(workerID)
	if epoch < 0 {
		return false
	}
	prefix := host + "\x00worker:" + branch + "#"
	for key := range seen {
		if strings.HasPrefix(key, prefix) && SessionEpoch(key) >= epoch && seen[key] > dispatchTS {
			return true
		}
	}
	return false
}

// SessionEpoch is the start time in a session id, the `s<epoch>-<pid>` after
// the last # of a worker id (or a key ending in one); -1 for any other shape.
func SessionEpoch(id string) int64 {
	i := strings.LastIndex(id, "#s")
	if i < 0 {
		return -1
	}
	epoch, _, ok := strings.Cut(id[i+2:], "-")
	if !ok {
		return -1
	}
	n, err := strconv.ParseInt(epoch, 10, 64)
	if err != nil {
		return -1
	}
	return n
}

// SeenKey is the key of a retiring status a relay observed on host for branch.
func SeenKey(host, branch string) string { return host + "\x00" + branch }

// Retiring is a status state after which its session needs no following.
func Retiring(state string) bool { return state == "reaped" || state == "migrated" }

// StatusState is the body.state of a status row's doc, "" for any other shape.
func StatusState(doc any) string {
	obj, _ := doc.(map[string]any)
	body, _ := obj["body"].(map[string]any)
	state, _ := body["state"].(string)
	return state
}

// WorkerBranch is the branch in a worker's from, `worker:<branch>#<session>`.
func WorkerBranch(from string) string {
	b := strings.TrimPrefix(from, "worker:")
	if i := strings.LastIndex(b, "#"); i >= 0 {
		b = b[:i]
	}
	return b
}

// Millis is a row's ts as milliseconds, 0 when it is missing or not a number.
func Millis(v any) int64 {
	n, ok := v.(json.Number)
	if !ok {
		return 0
	}
	if i, err := n.Int64(); err == nil {
		return i
	}
	f, _ := n.Float64()
	return int64(f)
}

// ResolveTarget is the remote half of the two-sided target resolution nudge and
// where share: rows are the local bus (resolve.Rows), and the target is looked
// up as `crew resolve-target` would, keeping only the workers whose newest
// dispatch row is remote:true. localBranch is the branch the caller's own tmux
// windows matched the target to, "" for none.
//
// Exactly one side matching picks that side: a remote match returns its host
// and branch, and no match returns "" for both, which leaves the local path to
// answer, errors included. Both sides matching is refused. A pane id names a
// pane on whichever host the caller is on, so it never routes.
func ResolveTarget(rows []any, target, crew, localBranch string) (host, branch string, err error) {
	if isPaneID(target) {
		return "", "", nil
	}
	var remote []resolve.Row
	for _, r := range resolve.Resolve(rows, target, crew) {
		if r.Remote {
			remote = append(remote, r)
		}
	}
	switch {
	case len(remote) == 0:
		return "", "", nil
	case localBranch != "":
		return "", "", fmt.Errorf("ambiguous target '%s' — matches a local worker (%s) and a remote one on %s (%s); pass a branch",
			target, localBranch, remote[0].Host, remote[0].Branch)
	case len(remote) > 1:
		matches := make([]string, len(remote))
		for i, r := range remote {
			matches[i] = fmt.Sprintf("%s (%s)", r.Branch, r.Host)
		}
		return "", "", fmt.Errorf("ambiguous target '%s' — matches remote workers: %s; pass a branch", target, strings.Join(matches, ", "))
	}
	return remote[0].Host, remote[0].Branch, nil
}

// isPaneID is `%` and a digit, the shape tmux gives a pane.
func isPaneID(target string) bool {
	return len(target) >= 2 && target[0] == '%' && target[1] >= '0' && target[1] <= '9'
}
