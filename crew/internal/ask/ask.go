// Package ask is `crew ask`: post a blocked question to the dispatcher, wait one
// window for its reply, and keep the cycle count the worker protocol used to
// hand-run. A timeout exits 75 with nothing on stdout; the caller runs the same
// command again, and the count in the crew's state dir carries the budget.
package ask

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/await"
	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/clock"
	"github.com/noamsto/dispatcher/crew/internal/sender"
	"github.com/noamsto/dispatcher/crew/internal/status"
)

const (
	// CycleBudget is how many timed-out windows a question may spend before the
	// worker is failed.
	CycleBudget = 24

	// ExitRetry is a window that closed without a reply: run the same command again.
	ExitRetry = 75
	// ExitExhausted is a spent budget: `failed` is posted and the loop is over.
	ExitExhausted = 76

	usageMsg     = "crew: ask <agent> <question> [--permission] [--timeout S] [--interval S]"
	noCrewMsg    = "crew: CREW_ID unset and no WORKER_TASK.md crew_id"
	timeoutUsage = "crew: --timeout needs a non-negative integer (seconds)"
)

var timeoutRe = regexp.MustCompile(`\A[0-9]{1,9}\z`)

// Request is the typed ask call. Timeout and Interval are the flag values; ""
// is await's default.
type Request struct {
	Agent, Question, Timeout, Interval string
	Permission                         bool
}

// Options is what Run reads beyond the bus. Status carries the sender probes
// and clock the row posts need; its CrewID is set from CrewID here.
type Options struct {
	CrewID func() string
	Flush  func() error
	Clock  clock.Clock
	Hosts  *sender.OverseerHosts
	Status status.Options
}

// state is one question's cycle count. The question and flag identify it: a
// different question starts over, the same one continues.
type state struct {
	Agent      string `json:"agent"`
	Question   string `json:"question"`
	Permission bool   `json:"permission"`
	Cycles     int    `json:"cycles"`
}

// countWriter tells whether await printed a reply: its empty stdout is its only
// timeout marker.
type countWriter struct {
	w io.Writer
	n int
}

func (c *countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += n
	return n, err
}

// dropAwaitEnd hides await's own timeout line: ask prints its own, with the cycle.
type dropAwaitEnd struct{ w io.Writer }

func (d dropAwaitEnd) Write(p []byte) (int, error) {
	if strings.HasPrefix(string(p), "crew: await ended after") {
		return len(p), nil
	}
	return d.w.Write(p)
}

// stillBlocked is whether the agent's latest status row is blocked: a reply
// taken outside ask and a working re-stamp end the question even when the state
// file survives. Watchdog rows are skipped: they are not the worker's own state.
func stillBlocked(log, crew, agent string) bool {
	events, _ := bus.ReadEventsTolerant(log)
	blocked := false
	for _, ev := range events {
		m, ok := ev.Doc.(map[string]any)
		if !ok || ev.CrewID != crew || ev.Kind != bus.KindStatus || m["from"] != agent {
			continue
		}
		body, _ := m["body"].(map[string]any)
		if body["source"] == "watchdog" {
			continue
		}
		blocked = body["state"] == "blocked"
	}
	return blocked
}

func say(w io.Writer, format string, args ...any) { _, _ = fmt.Fprintf(w, format, args...) }

// Run is the arm. Exit 0 is a reply on stdout, ExitRetry and ExitExhausted are
// the cycle outcomes, 1 is a usage error or a failed bus write.
func Run(ctx context.Context, req Request, paths bus.Paths, stdout, stderr io.Writer, o Options) int {
	crew := o.CrewID()
	if crew == "" {
		say(stderr, "%s\n", noCrewMsg)
		return 1
	}
	cr, err := paths.Crew(crew)
	if bus.IsRefusal(err) {
		say(stderr, "crew: %v\n", err)
		return 1
	}
	if err != nil {
		say(stderr, "crew: ask: invalid crew id %s\n", crew)
		return 1
	}
	if req.Agent == "" || req.Question == "" {
		say(stderr, "%s\n", usageMsg)
		return 1
	}
	if strings.HasPrefix(req.Agent, "worker:") && !bus.IsSessionID(req.Agent) {
		say(stderr, "crew: ask: '%s' has no session suffix — pass the session id ($CREW_WORKER_ID); a branch-only worker id matches no message\n", req.Agent)
		return 1
	}
	if req.Timeout != "" && !timeoutRe.MatchString(req.Timeout) {
		say(stderr, "%s\n", timeoutUsage)
		return 1
	}

	so := o.Status
	so.CrewID = o.CrewID
	setState := func(st, detail string, restamp bool) int {
		return status.RunStatus(ctx, status.StatusRequest{From: req.Agent, State: st, Detail: detail, Restamp: restamp}, paths, stderr, so)
	}

	file := stateFile(cr.State, crew, req.Agent)
	cur, ok := load(file)
	if ok && cur.Question == req.Question && cur.Permission == req.Permission && (cur.Cycles >= CycleBudget || stillBlocked(cr.Log, crew, req.Agent)) {
		if cur.Cycles >= CycleBudget {
			say(stderr, "crew: ask: the budget of %d cycles is already spent; failed was posted\n", CycleBudget)
			return ExitExhausted
		}
	} else {
		cur = state{Agent: req.Agent, Question: req.Question, Permission: req.Permission}
		if setState("blocked", req.Question, false) != 0 {
			return 1
		}
		if status.RunMsg(ctx, status.MsgRequest{From: req.Agent, To: "dispatcher:" + crew, Body: req.Question}, paths, stderr, so) != 0 {
			return 1
		}
		if err := save(file, cur); err != nil {
			say(stderr, "crew: ask: %v\n", err)
			return 1
		}
	}

	from := ""
	if req.Permission {
		from = "dispatcher:" + crew
	}
	out := &countWriter{w: stdout}
	start := o.Clock.NowMS()
	code := await.Run(await.Request{Me: req.Agent, From: from, Timeout: req.Timeout, Interval: req.Interval}, paths, out, dropAwaitEnd{stderr}, await.Options{
		CrewID: o.CrewID,
		Flush:  o.Flush,
		Clock:  o.Clock,
		Hosts:  o.Hosts,
	})
	if code != 0 {
		return 1
	}

	if out.n > 0 {
		if err := os.Remove(file); err != nil && !errors.Is(err, os.ErrNotExist) {
			say(stderr, "crew: ask: %v\n", err)
		}
		if setState("working", "", false) != 0 {
			say(stderr, "crew: ask: reply printed but the working re-stamp failed\n")
		}
		return 0
	}

	cur.Cycles++
	if err := save(file, cur); err != nil {
		say(stderr, "crew: ask: %v\n", err)
		return 1
	}
	waited := (o.Clock.NowMS() - start) / 1000
	detail := fmt.Sprintf("%s — awaited %ds, no reply (cycle %d of %d)", req.Question, waited, cur.Cycles, CycleBudget)
	if setState("blocked", detail, true) != 0 {
		return 1
	}
	if cur.Cycles >= CycleBudget {
		if setState("failed", "blocked, no dispatcher reply", false) != 0 {
			return 1
		}
		say(stderr, "crew: ask: no reply after %d cycles — failed posted\n", CycleBudget)
		return ExitExhausted
	}
	say(stderr, "crew: ask: no reply after %ds (cycle %d of %d) — run the same command again\n", waited, cur.Cycles, CycleBudget)
	return ExitRetry
}

// stateFile keys the file by a hash so no agent id (it holds `:` and `/`) has to
// be made path-safe.
func stateFile(dir, crew, agent string) string {
	sum := sha256.Sum256([]byte(crew + "-" + agent))
	return filepath.Join(dir, "ask", hex.EncodeToString(sum[:16])+".json")
}

// load reads a state file; an unreadable or torn one is no state, so the
// question posts afresh rather than wedging the worker.
func load(file string) (state, bool) {
	data, err := os.ReadFile(file)
	if err != nil {
		return state{}, false
	}
	var s state
	if json.Unmarshal(data, &s) != nil {
		return state{}, false
	}
	return s, true
}

// save writes through a temp file and a rename so a concurrent reader never sees
// half a file.
func save(file string, s state) error {
	dir := filepath.Dir(file)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".ask-*")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	if err := errors.Join(werr, cerr); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	if err := os.Rename(tmp.Name(), file); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	return nil
}
