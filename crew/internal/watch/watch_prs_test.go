package watch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/gh"
	"github.com/noamsto/dispatcher/crew/internal/gh/ghtest"
	"github.com/noamsto/dispatcher/crew/internal/invisible"
	"github.com/noamsto/dispatcher/crew/internal/prmon"
)

const (
	prClone  = "/clones/o"
	prWorker = "worker:feat/x#s1"
	prSince  = "100"
)

type nopSub struct{ hints chan struct{} }

func (nopSub) TakeHints() []prmon.ID    { return nil }
func (nopSub) Update([]prmon.Target)    {}
func (s nopSub) Hints() <-chan struct{} { return s.hints }
func (nopSub) Close()                   {}

// prAnswer is the scripted `pr view 7` answer; set swaps it mid-park.
type prAnswer struct {
	mu     sync.Mutex
	out    string
	fail   bool
	served int
}

func (a *prAnswer) set(out string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.out = out
}

func (a *prAnswer) answer(args []string) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.fail {
		return "", errors.New("HTTP 502: bad gateway")
	}
	a.served++
	return a.out, nil
}

func (a *prAnswer) servedCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.served
}

func prJSON(state, mergeable, rollup string) string {
	return `{"state":"` + state + `","mergeable":"` + mergeable + `","headRefOid":"h1","headRefName":"feat/x","baseRefName":"main",` +
		`"statusCheckRollup":` + rollup + `,"reviews":[],"reviewDecision":""}`
}

const (
	redRollup     = `[{"__typename":"CheckRun","name":"lint","status":"COMPLETED","conclusion":"FAILURE"}]`
	pendingRollup = `[{"__typename":"CheckRun","name":"lint","status":"IN_PROGRESS","conclusion":""}]`
)

func prFixture(t *testing.T) bus.Paths {
	t.Helper()
	dir := t.TempDir()
	p := bus.Paths{Common: dir, Dir: dir + "/crew", Log: dir + "/crew/events.jsonl", State: dir + "/state"}
	writeLog(t, p,
		`{"ts":1,"crew_id":"c1","kind":"dispatch","branch":"feat/x","worker_id":"`+prWorker+`","repo":"`+prClone+`"}`,
		`{"ts":2,"crew_id":"c1","from":"`+prWorker+`","to":"dispatcher:c1","kind":"status","body":{"state":"pr_open","pr_url":"https://github.com/o/n/pull/7"}}`,
	)
	return p
}

type prPark struct {
	fake               *ghtest.Fake
	scanTick, pollTick chan time.Time
}

func newPRPark(a *prAnswer) *prPark {
	return &prPark{
		fake:     &ghtest.Fake{Func: a.answer},
		scanTick: make(chan time.Time),
		pollTick: make(chan time.Time),
	}
}

func (pp *prPark) run(t *testing.T, p bus.Paths, req Request) (string, string, int) {
	t.Helper()
	o := Options{
		CrewID: func() string { return "c1" },
		Sleep: func(string, io.Writer) error {
			time.Sleep(20 * time.Millisecond)
			return nil
		},
		PRs: PRFollow{
			GH: pp.fake,
			Origin: func(common string) string {
				if common == prClone {
					return "git@github.com:o/n.git"
				}
				return ""
			},
			Subscribe:  func(context.Context) prmon.Subscriber { return nopSub{hints: make(chan struct{})} },
			ScanTick:   pp.scanTick,
			PollTick:   pp.pollTick,
			RetryEvery: 10 * time.Millisecond,
		},
	}
	o.Clock.Now = time.Now
	if req.Timeout == "" {
		req.Timeout = "2"
	}
	if req.Interval == "" {
		req.Interval = "1"
	}
	var out, errB bytes.Buffer
	code := Run(req, p, &out, &errB, o)
	return out.String(), errB.String(), code
}

func (pp *prPark) views() int {
	n := 0
	for _, c := range pp.fake.Calls() {
		if strings.HasPrefix(c, "pr view 7 ") {
			n++
		}
	}
	return n
}

type batch struct {
	Cursor json.Number      `json:"cursor"`
	Events []map[string]any `json:"events"`
}

func prEvents(t *testing.T, out string) (batch, []map[string]any) {
	t.Helper()
	var b batch
	if err := json.Unmarshal([]byte(out), &b); err != nil {
		t.Fatalf("stdout %q: %v", out, err)
	}
	var evs []map[string]any
	for _, e := range b.Events {
		if e["kind"] == "pr_event" {
			evs = append(evs, e)
		}
	}
	return b, evs
}

func onePREvent(t *testing.T, out, event string) (batch, map[string]any) {
	t.Helper()
	b, evs := prEvents(t, out)
	if len(evs) != 1 {
		t.Fatalf("want one pr_event, got %d: %s", len(evs), out)
	}
	body, _ := evs[0]["body"].(map[string]any)
	if body["event"] != event {
		t.Fatalf("event = %v, want %s: %s", body["event"], event, out)
	}
	return b, body
}

func wantExpiry(t *testing.T, out, errOut string, code int) {
	t.Helper()
	if code != 0 || out != "" || !strings.Contains(errOut, "watch park ended") {
		t.Fatalf("want expiry; code %d stdout %q stderr %q", code, out, errOut)
	}
}

func TestPRFollowFailedCheckWakesOnce(t *testing.T) {
	p := prFixture(t)
	a := &prAnswer{out: prJSON("OPEN", "MERGEABLE", redRollup)}
	out, errOut, code := newPRPark(a).run(t, p, Request{Since: since(prSince)})
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	b, body := onePREvent(t, out, "check_failed")
	if body["branch"] != "feat/x" || body["worker"] != prWorker || !strings.Contains(body["detail"].(string), "lint") {
		t.Fatalf("body %v", body)
	}

	out, errOut, code = newPRPark(a).run(t, p, Request{Since: since(b.Cursor.String())})
	wantExpiry(t, out, errOut, code)
}

func TestPRFollowConflictWakes(t *testing.T) {
	p := prFixture(t)
	a := &prAnswer{out: prJSON("OPEN", "CONFLICTING", "[]")}
	out, errOut, code := newPRPark(a).run(t, p, Request{Since: since(prSince)})
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if _, body := onePREvent(t, out, "conflict"); body["detail"] != "conflicts with main" {
		t.Fatalf("detail %v", body["detail"])
	}
}

func TestPRFollowMergeWakesAndStops(t *testing.T) {
	p := prFixture(t)
	a := &prAnswer{out: prJSON("OPEN", "MERGEABLE", pendingRollup)}
	pp := newPRPark(a)
	done := make(chan struct{})
	defer close(done)
	go func() {
		for a.servedCount() == 0 {
			select {
			case <-done:
				return
			case <-time.After(5 * time.Millisecond):
			}
		}
		a.set(prJSON("MERGED", "UNKNOWN", pendingRollup))
		select {
		case pp.pollTick <- time.Now():
		case <-done:
		}
	}()
	out, errOut, code := pp.run(t, p, Request{Since: since(prSince)})
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	b, _ := onePREvent(t, out, "merged")

	pp2 := newPRPark(a)
	out, errOut, code = pp2.run(t, p, Request{Since: since(b.Cursor.String())})
	wantExpiry(t, out, errOut, code)
	if n := pp2.views(); n != 0 {
		t.Fatalf("merged PR read %d times after it turned terminal", n)
	}
}

func TestPRFollowPendingDoesNotWake(t *testing.T) {
	p := prFixture(t)
	a := &prAnswer{out: prJSON("OPEN", "MERGEABLE", pendingRollup)}
	out, errOut, code := newPRPark(a).run(t, p, Request{Since: since(prSince)})
	wantExpiry(t, out, errOut, code)
}

func TestPRFollowGHErrorKeepsThePark(t *testing.T) {
	p := prFixture(t)
	a := &prAnswer{fail: true}
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-done:
			return
		case <-time.After(200 * time.Millisecond):
		}
		f, err := os.OpenFile(p.Log, os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return
		}
		defer func() { _ = f.Close() }()
		_, _ = f.WriteString(msg(time.Now().UnixMilli(), "worker:feat/y#s1", "dispatcher:c1") + "\n")
	}()
	out, errOut, code := newPRPark(a).run(t, p, Request{Since: since(prSince)})
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	b, evs := prEvents(t, out)
	if len(evs) != 0 || len(b.Events) != 1 || b.Events[0]["kind"] != "msg" {
		t.Fatalf("want the msg alone: %s", out)
	}
	if !strings.Contains(errOut, "crew: watch: pr monitor:") {
		t.Fatalf("stderr lacks the read error: %q", errOut)
	}
}

func TestPRFollowRateLimitPausesReads(t *testing.T) {
	p := prFixture(t)
	pp := &prPark{
		fake: &ghtest.Fake{Func: func(args []string) (string, error) {
			if args[0] == "pr" {
				return "", &gh.RunError{Err: errors.New("exit 1"), Stderr: "HTTP 403: API rate limit exceeded"}
			}
			return "", errors.New("rate_limit unavailable")
		}},
		scanTick: make(chan time.Time),
		pollTick: make(chan time.Time),
	}
	done := make(chan struct{})
	defer close(done)
	go func() {
		for range 3 {
			select {
			case pp.pollTick <- time.Now():
			case <-done:
				return
			}
		}
		select {
		case <-done:
			return
		case <-time.After(200 * time.Millisecond):
		}
		f, err := os.OpenFile(p.Log, os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return
		}
		defer func() { _ = f.Close() }()
		_, _ = f.WriteString(msg(time.Now().UnixMilli(), "worker:feat/y#s1", "dispatcher:c1") + "\n")
	}()
	out, errOut, code := pp.run(t, p, Request{Since: since(prSince)})
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	b, evs := prEvents(t, out)
	if len(evs) != 0 || len(b.Events) != 1 || b.Events[0]["kind"] != "msg" {
		t.Fatalf("want the msg alone: %s", out)
	}
	if n := strings.Count(strings.ToLower(errOut), "rate limit"); n != 1 {
		t.Fatalf("rate-limit line count = %d: %q", n, errOut)
	}
	if n := pp.views(); n != 1 {
		t.Fatalf("pr view called %d times, want 1 (later reads paused)", n)
	}
}

func TestReportLineIsOneInertLine(t *testing.T) {
	got := reportLine("a\nb\r\x1b[2J\U000E0041c")
	if strings.ContainsAny(got, "\n\r\x1b") || invisible.Has(got) {
		t.Fatalf("raw control or hidden char survived: %q", got)
	}
	if !strings.HasPrefix(got, "crew: watch: a") {
		t.Fatalf("got %q", got)
	}
}

func TestPRFollowOffSwitch(t *testing.T) {
	p := prFixture(t)
	a := &prAnswer{out: prJSON("OPEN", "MERGEABLE", redRollup)}
	pp := newPRPark(a)
	out, errOut, code := pp.run(t, p, Request{Since: since(prSince), NoPRs: true})
	wantExpiry(t, out, errOut, code)
	if n := len(pp.fake.Calls()); n != 0 {
		t.Fatalf("gh called %d times with --no-prs", n)
	}
}

func TestFollowPRs(t *testing.T) {
	env := func(parent string) func(string) string {
		return func(k string) string {
			if k == "CREW_WATCH_PARENT" {
				return parent
			}
			return ""
		}
	}
	for _, tc := range []struct {
		name   string
		req    Request
		parent string
		want   bool
	}{
		{"default", Request{}, "", true},
		{"no-prs", Request{NoPRs: true}, "", false},
		{"stream child", Request{}, "123", false},
	} {
		if got := followPRs(tc.req, env(tc.parent)); got != tc.want {
			t.Errorf("%s: followPRs = %v", tc.name, got)
		}
	}
}
