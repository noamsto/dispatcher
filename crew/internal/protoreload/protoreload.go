// Package protoreload tells a dispatcher or super-agent session that the
// installed protocol changed since its engine started. The launcher records the
// protocol id it launched with (`protocol`); the check asks the installed
// `dispatcher --protocol-id` for the current one and, when it differs, posts one
// `protocol_changed` msg row to the crew, which the watch fold delivers like any
// other event. The record is worker-writable, so it only decides whether to
// post: the program that is run comes from Options.Entry, never from the record.
package protoreload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/bus"
)

const (
	entryEnv      = "DISPATCHER_PROTOCOL_ENTRY"
	protocolDir   = "DISPATCHER_PROTOCOL_DIR"
	queryMarker   = "--protocol-id)"
	queryTimeout  = 10 * time.Second
	queryWaitDone = 2 * time.Second
	retryAfterMS  = 300_000
)

var idPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Record is the launcher's `protocol` file.
type Record struct {
	ID     string `json:"id"`
	Agent  string `json:"agent"`
	Super  bool   `json:"super"`
	Entry  string `json:"entry"`
	Reload bool   `json:"reload"`
	Why    string `json:"why,omitempty"`
}

// seen is the watch-written `protocol.seen`: the entry target last queried and
// the id it reported ("" when the query failed, at ms, with the reason in Err).
// Pending marks an id whose event is written but not yet appended; a pass past
// retryAfterMS re-posts it.
type seen struct {
	Target  string `json:"target"`
	ID      string `json:"id"`
	Pending bool   `json:"pending,omitempty"`
	MS      int64  `json:"ms"`
	Err     string `json:"err,omitempty"`
}

// Options are the check's seams; the zero value is production.
type Options struct {
	// Entry is the installed dispatcher entry; "" reads DISPATCHER_PROTOCOL_ENTRY.
	Entry string
	// Now is the wall clock.
	Now func() time.Time
	// Resolve follows the entry's symlinks; nil is filepath.EvalSymlinks.
	Resolve func(string) (string, error)
	// Query runs the entry's --protocol-id and returns the id; nil execs it.
	Query func(entry, agent string, super bool) (string, error)
}

// busRow is the posted row; the field order is the log's.
type busRow struct {
	TS     int64  `json:"ts"`
	CrewID string `json:"crew_id"`
	From   string `json:"from"`
	To     string `json:"to"`
	Kind   string `json:"kind"`
	Body   string `json:"body"`
}

type changed struct {
	Event string `json:"event"`
	Was   string `json:"was"`
	Now   string `json:"now"`
}

// Check posts a protocol_changed row to log when the installed protocol id
// differs from the one dir's record launched with and from the last one
// announced. since is the caller's cursor: the row is stamped past it so the
// fold admits it. It reports whether a row was posted.
func Check(dir, log, crew string, since int64, o Options) bool {
	data, err := os.ReadFile(filepath.Join(dir, "protocol"))
	if err != nil {
		return false
	}
	var rec Record
	if json.Unmarshal(data, &rec) != nil || !rec.Reload ||
		!slices.Contains([]string{"claude", "pi"}, rec.Agent) || !idPattern.MatchString(rec.ID) {
		return false
	}
	entry := o.Entry
	if entry == "" {
		entry = os.Getenv(entryEnv)
	}
	if entry == "" {
		return false
	}
	resolve := o.Resolve
	if resolve == nil {
		resolve = filepath.EvalSymlinks
	}
	target, err := resolve(entry)
	if err != nil {
		return false
	}
	now := time.Now
	if o.Now != nil {
		now = o.Now
	}
	nowMS := now().UnixMilli()
	seenPath := filepath.Join(dir, "protocol.seen")
	last := readSeen(seenPath)
	// A pending entry younger than the window is a concurrent pass's post in flight.
	stalePending := last.Pending && nowMS-last.MS >= retryAfterMS
	if target == last.Target && !stalePending && (last.ID != "" || nowMS-last.MS < retryAfterMS) {
		return false
	}
	query := o.Query
	if query == nil {
		query = execQuery
	}
	id, err := queryID(target, entry, rec, query)
	if err != nil {
		writeSeen(dir, seenPath, seen{Target: target, MS: nowMS, Err: err.Error()})
		return false
	}
	if id == rec.ID || (id == last.ID && !last.Pending) {
		writeSeen(dir, seenPath, seen{Target: target, ID: id, MS: nowMS})
		return false
	}
	// Record the id before posting: a crash between the two leaves a pending
	// entry that a later pass past the window posts again.
	if !writeSeen(dir, seenPath, seen{Target: target, ID: id, Pending: true, MS: nowMS}) {
		return false
	}
	body, _ := json.Marshal(changed{Event: "protocol_changed", Was: rec.ID, Now: id})
	line := bus.FitLine(func(text string) string {
		b, _ := json.Marshal(busRow{
			TS: max(nowMS, since+1), CrewID: crew, From: "crew:protocol",
			To: "dispatcher:" + crew, Kind: "msg", Body: text,
		})
		return string(b)
	}, string(body))
	if err := bus.Append(log, line); err != nil {
		writeSeen(dir, seenPath, seen{Target: target, MS: nowMS, Err: "append: " + err.Error()})
		return false
	}
	writeSeen(dir, seenPath, seen{Target: target, ID: id, MS: nowMS})
	return true
}

// queryID refuses an entry that predates --protocol-id before running it: an
// older dispatcher would treat the flag as a launch.
func queryID(target, entry string, rec Record, query func(string, string, bool) (string, error)) (string, error) {
	script, err := os.ReadFile(target)
	if err != nil {
		return "", err
	}
	if !bytes.Contains(script, []byte(queryMarker)) {
		return "", errors.New("entry has no --protocol-id")
	}
	return query(entry, rec.Agent, rec.Super)
}

// execQuery runs `entry --protocol-id --agent A [--super]` with the session's
// exported protocol dir removed, so only the installed one answers. The bounded
// context and WaitDelay keep a hung child from blocking a watch pass.
func execQuery(entry, agent string, super bool) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), queryTimeout)
	defer cancel()
	args := []string{"--protocol-id", "--agent", agent}
	if super {
		args = append(args, "--super")
	}
	cmd := exec.CommandContext(ctx, entry, args...)
	cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool {
		return strings.HasPrefix(kv, protocolDir+"=")
	})
	cmd.WaitDelay = queryWaitDone
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	line, _, _ := strings.Cut(string(out), "\n")
	id, _, _ := strings.Cut(line, "\t")
	if !idPattern.MatchString(id) {
		return "", errors.New("malformed protocol id")
	}
	return id, nil
}

func readSeen(path string) seen {
	var s seen
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &s)
	}
	return s
}

// writeSeen reports whether the record landed. Callers that post depend on it;
// a lost clear after a post re-posts once the pending entry ages out, and
// elsewhere a lost write only costs one repeated query.
func writeSeen(dir, path string, s seen) bool {
	b, _ := json.Marshal(s)
	tmp, err := os.CreateTemp(dir, ".protocol.seen.")
	if err != nil {
		return false
	}
	_, werr := tmp.Write(append(b, '\n'))
	if cerr := tmp.Close(); werr != nil || cerr != nil || os.Rename(tmp.Name(), path) != nil {
		_ = os.Remove(tmp.Name())
		return false
	}
	return true
}
