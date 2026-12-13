// Package verify is `crew verify`: it runs a task's runnable acceptance items
// and records each result on the bus, and Gate reads those records back for the
// pr_open gate.
package verify

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/bus"
)

// RunID is the id of the row that closes a run, written after the post-run
// tree check.
const RunID = "_run"

// Cap is how many failing runs a branch, across its sessions, may record before
// verify refuses and the dispatcher has to answer.
const Cap = 5

// Body is a verify row's body. Exit is nil for a timeout and on the RunID row.
type Body struct {
	Run     int64  `json:"run"`
	Head    string `json:"head"`
	TaskSHA string `json:"task_sha"`
	ID      string `json:"id"`
	Cmd     string `json:"cmd"`
	Expect  string `json:"expect"`
	Result  string `json:"result"`
	Exit    *int   `json:"exit"`
	MS      int64  `json:"ms"`
	Tail    string `json:"tail,omitempty"`
}

// row is a verify row as written; field order is the key order.
type row struct {
	TS     int64    `json:"ts"`
	CrewID string   `json:"crew_id"`
	From   string   `json:"from"`
	To     string   `json:"to"`
	Kind   bus.Kind `json:"kind"`
	Body   Body     `json:"body"`
}

// BranchOf is the branch of a worker session id: "worker:<b>" or
// "worker:<b>#s…" gives <b>. A branch with an empty, "." or ".." component is
// refused, since it names a path under the crew dir.
func BranchOf(from string) (string, bool) {
	b, ok := strings.CutPrefix(from, "worker:")
	if !ok {
		return "", false
	}
	if i := strings.LastIndex(b, "#s"); i >= 0 {
		b = b[:i]
	}
	for _, part := range strings.Split(b, "/") {
		if part == "" || part == "." || part == ".." {
			return "", false
		}
	}
	return b, true
}

// TaskPath is the trusted copy of a branch's task doc, written by dispatch
// outside the worktree.
func TaskPath(repoDir, branch string) string { return repoDir + "/tasks/" + branch }

// ReadTask reads the trusted task doc; ok=false when there is none. Anything
// but a regular file there is an error, never followed.
func ReadTask(repoDir, branch string) (string, bool, error) {
	path := TaskPath(repoDir, branch)
	st, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if !st.Mode().IsRegular() {
		return "", false, fmt.Errorf("%s is not a regular file", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", false, err
	}
	return string(data), true, nil
}

// event is the part of a log row the folds read.
type event struct {
	CrewID string          `json:"crew_id"`
	From   string          `json:"from"`
	To     string          `json:"to"`
	Kind   bus.Kind        `json:"kind"`
	Body   json.RawMessage `json:"body"`
}

// verifyRow is one decoded verify row.
type verifyRow struct {
	From string
	Body Body
}

// readRows decodes lines in log order; a line that is not a row object is
// skipped, so one torn line hides nothing after it.
func readRows(lines []string) []event {
	out := make([]event, 0, len(lines))
	for _, l := range lines {
		var ev event
		if json.Unmarshal([]byte(l), &ev) != nil {
			continue
		}
		out = append(out, ev)
	}
	return out
}

func asVerify(ev event, crew string) (verifyRow, bool) {
	if ev.Kind != bus.KindVerify || ev.CrewID != crew {
		return verifyRow{}, false
	}
	var b Body
	if json.Unmarshal(ev.Body, &b) != nil {
		return verifyRow{}, false
	}
	return verifyRow{From: ev.From, Body: b}, true
}

// ofBranch reports whether from is a session of branch b: exactly
// "worker:<b>" or "worker:<b>#s…", never a branch that merely starts with b.
func ofBranch(from, b string) bool {
	return from == "worker:"+b || strings.HasPrefix(from, "worker:"+b+"#s")
}

// latestRun is the rows of the branch's run with the highest run stamp, in log
// order; nil when the branch has none.
func latestRun(lines []string, crew, branch string) []Body {
	var rows []Body
	var latest int64
	for _, ev := range readRows(lines) {
		r, ok := asVerify(ev, crew)
		if !ok || !ofBranch(r.From, branch) {
			continue
		}
		switch {
		case rows == nil || r.Body.Run > latest:
			rows, latest = []Body{r.Body}, r.Body.Run
		case r.Body.Run == latest:
			rows = append(rows, r.Body)
		}
	}
	return rows
}

// failingRuns counts the distinct runs of any session of branch holding a
// non-pass row, since the latest msg dispatcher:<crew> sent to a session of it.
func failingRuns(lines []string, crew, branch string) int {
	failing := map[int64]bool{}
	for _, ev := range readRows(lines) {
		if ev.Kind == bus.KindMsg && ev.CrewID == crew && ev.From == "dispatcher:"+crew && ofBranch(ev.To, branch) {
			failing = map[int64]bool{}
			continue
		}
		r, ok := asVerify(ev, crew)
		if !ok || !ofBranch(r.From, branch) || r.Body.Result == "pass" {
			continue
		}
		failing[r.Body.Run] = true
	}
	return len(failing)
}
