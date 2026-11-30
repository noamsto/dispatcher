package supctl

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/proc"
)

// InboxLine is the line typed into a lead's pane, or sent to its supervisor,
// to make it read its inbox. The lead's own shell expands the variable, so
// nothing bus- or branch-derived is ever typed.
const InboxLine = `crew inbox "$CREW_WORKER_ID"`

// statusTimeout bounds a status call so a wedged supervisor cannot stall a sweep.
var statusTimeout = 3 * time.Second

// LiveStamp reports whether a pane's @crew_sup stamp names the supervisor
// running in that pane: an absolute path to a sup.json this user owns, whose
// pid is alive with the recorded start token and is a child of panePID. A
// stamp copied onto another pane, or left behind by a dead supervisor, is not live.
func LiveStamp(stamp string, panePID int, t proc.Table) (SupJSON, bool) {
	if panePID <= 1 || !filepath.IsAbs(stamp) || filepath.Base(stamp) != SupFile {
		return SupJSON{}, false
	}
	sj, ok := LiveWorker(filepath.Dir(stamp), t)
	if !ok {
		return SupJSON{}, false
	}
	if parent, ok := t.Parent(sj.PID); !ok || parent != panePID {
		return SupJSON{}, false
	}
	return sj, true
}

// LiveWorker reports whether the supervisor recorded in dir's sup.json is
// still the process that wrote it: alive, with the same start token.
func LiveWorker(dir string, t proc.Table) (SupJSON, bool) {
	sj, err := ReadSupJSON(dir, os.Getuid())
	if err != nil || !t.Alive(sj.PID) {
		return SupJSON{}, false
	}
	if start, ok := t.Start(sj.PID); !ok || start == "" || start != sj.Start {
		return SupJSON{}, false
	}
	return sj, true
}

// Status asks the supervisor under dir for its status.
func Status(ctx context.Context, dir string) (Reply, error) {
	sock, err := SocketOf(dir, os.Getuid())
	if err != nil {
		return Reply{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, statusTimeout)
	defer cancel()
	return Call(ctx, sock, Request{Verb: "status"})
}

// Idle reports a status reply from a supervisor whose engine is between turns
// with no escalation open.
func Idle(r Reply) bool {
	return r.OK && r.State == "running" && r.Turn == "idle" && len(r.Pending) == 0
}
