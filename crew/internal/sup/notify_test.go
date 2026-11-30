package sup

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/proc/proctest"
	"github.com/noamsto/dispatcher/crew/internal/sup/event"
	"github.com/noamsto/dispatcher/crew/internal/sup/transcript"
)

type postedRow struct {
	state, detail, source string
	restamp               bool
}

// fakePoster is the worker's own status rows: the supervisor's (source sup)
// and any the worker posts itself.
type fakePoster struct {
	mu  sync.Mutex
	log []postedRow
}

func (*fakePoster) Exited(context.Context) error { return nil }

func (p *fakePoster) Status(_ context.Context, state, detail string, restamp bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.log = append(p.log, postedRow{state, detail, supSource, restamp})
	return nil
}

func (p *fakePoster) NewestOwn(context.Context) (string, string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.log) == 0 {
		return "", ""
	}
	last := p.log[len(p.log)-1]
	return last.state, last.source
}

func (p *fakePoster) workerPosts(state string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.log = append(p.log, postedRow{state: state})
}

// posted is the supervisor's rows only.
func (p *fakePoster) posted() []postedRow {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []postedRow
	for _, r := range p.log {
		if r.source == supSource {
			out = append(out, r)
		}
	}
	return out
}

type notifyFixture struct {
	n     *notifier
	p     *fakePoster
	table *escalations
	t0    time.Time
	now   time.Time
}

func newNotifyFixture(t *testing.T) *notifyFixture {
	t.Helper()
	x := &notifyFixture{p: &fakePoster{}, table: newEscalations(), t0: time.Unix(1_700_000_000, 0)}
	x.now = x.t0
	x.n = newNotifier("worker:feat/x#s1", x.p, x.table, &transcript.Scrubber{}, 0, func(string, map[string]any) {})
	if x.n == nil {
		t.Fatal("no notifier for a lead")
	}
	x.n.now = func() time.Time { return x.now }
	return x
}

func (x *notifyFixture) add(id string, req *event.Request, after time.Duration) {
	x.table.mu.Lock()
	defer x.table.mu.Unlock()
	x.table.table[id] = &escEntry{Escalation: Escalation{
		ID: id, Req: req, Class: req.Class, Issued: x.t0.Add(after), State: EscPending,
	}}
}

func (x *notifyFixture) settle(id string, st EscState) {
	x.table.mu.Lock()
	defer x.table.mu.Unlock()
	x.table.table[id].State = st
}

func (x *notifyFixture) wantRows(t *testing.T, want ...postedRow) {
	t.Helper()
	got := x.p.posted()
	if len(got) != len(want) {
		t.Fatalf("posted %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("row %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func bashReq(cmd string) *event.Request {
	b, _ := json.Marshal(map[string]string{"command": cmd})
	return &event.Request{ID: "e1", Engine: "claude", Class: event.ClassPermission, Tool: "Bash",
		Detail: event.Detail{Kind: "bash", Command: cmd}, Input: b}
}

func blocked(detail string) postedRow { return postedRow{"blocked", detail, supSource, false} }

func TestNotifyStartRow(t *testing.T) {
	x := newNotifyFixture(t)
	x.n.start(t.Context(), "claude", "sess-1", 4242, "h1", "")
	x.n.start(t.Context(), "pi", "sess-2", 4243, "h1", " prev 4242@h1 ended")
	x.wantRows(t,
		postedRow{"working", "sup: start claude sess-1 pid 4242@h1", supSource, false},
		postedRow{"working", "sup: start pi sess-2 pid 4243@h1 prev 4242@h1 ended", supSource, false},
	)
}

func TestNotifyPrevSupervisor(t *testing.T) {
	table := proctest.New(nil, nil)
	table.Procs[77] = proctest.Proc{Start: "s77"}
	for _, c := range []struct {
		name string
		rec  *SupRecord
		want string
	}{
		{"no session.json", nil, ""},
		{"ended", &SupRecord{PID: 77, Host: "h0", Start: "s77", Ended: true}, " prev 77@h0 ended"},
		{"dead pid", &SupRecord{PID: 78, Host: "h0", Start: "s78"}, " prev 78@h0 gone"},
		{"pid reused", &SupRecord{PID: 77, Host: "h0", Start: "old"}, " prev 77@h0 gone"},
		{"still alive", &SupRecord{PID: 77, Host: "h0", Start: "s77"}, ""},
	} {
		dir := t.TempDir()
		if c.rec != nil {
			if err := WriteSession(dir, Session{Engine: "claude", Sup: *c.rec}); err != nil {
				t.Fatal(err)
			}
		}
		if got := prevSupervisor(dir, table); got != c.want {
			t.Errorf("%s: prevSupervisor = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestNotifyEscalationDetail(t *testing.T) {
	long := strings.Repeat("é", 300)
	for _, c := range []struct {
		name string
		req  *event.Request
		want string
	}{
		{"permission", bashReq("git push --force origin HEAD"),
			"permission: Bash git push --force origin HEAD [req a1]"},
		{"one line", bashReq("echo a\n  echo b"), "permission: Bash echo a echo b [req a1]"},
		{"no summary", &event.Request{Class: event.ClassPermission, Tool: "Task", Detail: event.Detail{Kind: "other"}},
			"permission: Task [req a1]"},
		{"claude question", &event.Request{Class: event.ClassQuestion, Tool: "AskUserQuestion",
			Detail: event.Detail{Kind: "ask", Questions: json.RawMessage(`[{"question":"Which base?","options":[{"label":"main"}]}]`)}},
			"question: Which base? [req a1]"},
		{"pi question", &event.Request{Class: event.ClassQuestion, Tool: "ask_user",
			Detail: event.Detail{Kind: "ask", Questions: json.RawMessage(`{"question":"Proceed?","options":["y","n"]}`)}},
			"question: Proceed? [req a1]"},
		{"plan", &event.Request{Class: event.ClassPlan, Tool: "ExitPlanMode", Detail: event.Detail{Kind: "plan"}},
			"question: ExitPlanMode [req a1]"},
		{"clipped", bashReq(long), "permission: Bash " + strings.Repeat("é", 160-len("permission: Bash  [req a1]")-1) + "… [req a1]"},
	} {
		x := newNotifyFixture(t)
		x.add("a1", c.req, 0)
		x.n.update(t.Context())
		x.wantRows(t, blocked(c.want))
		if n := utf8.RuneCountInString(x.p.posted()[0].detail); n > detailMax {
			t.Errorf("%s: detail is %d runes", c.name, n)
		}
	}
}

func TestNotifyScrubsSecrets(t *testing.T) {
	x := newNotifyFixture(t)
	secret := "sk-ant-api03-" + strings.Repeat("A", 40)
	x.add("a1", bashReq("curl -H 'x-api-key: "+secret+"' https://api.example.com"), 0)
	x.n.update(t.Context())
	rows := x.p.posted()
	if len(rows) != 1 || strings.Contains(rows[0].detail, "sk-ant") || !strings.HasSuffix(rows[0].detail, " [req a1]") {
		t.Fatalf("posted %+v", rows)
	}
}

func TestNotifyPendingCycleAndClear(t *testing.T) {
	x := newNotifyFixture(t)
	ctx := t.Context()
	x.add("b2", bashReq("make b"), time.Second)
	x.add("a1", bashReq("make a"), 0)
	x.n.update(ctx)
	x.wantRows(t, blocked("permission: Bash make a [req a1] (+1 pending)"))

	// Nothing changed: no second row.
	x.n.update(ctx)
	x.wantRows(t, blocked("permission: Bash make a [req a1] (+1 pending)"))

	x.now = x.t0.Add(300 * time.Second)
	x.n.restamp(ctx)
	x.now = x.t0.Add(100 * time.Hour)
	x.n.restamp(ctx)
	rows := x.p.posted()
	if len(rows) != 3 ||
		rows[1] != (postedRow{"blocked", "permission: Bash make a [req a1] (+1 pending) (cycle 1 of 24)", supSource, true}) ||
		rows[2] != (postedRow{"blocked", "permission: Bash make a [req a1] (+1 pending) (cycle 24 of 24)", supSource, true}) {
		t.Fatalf("restamp rows %+v", rows)
	}

	x.settle("a1", EscAnswered)
	x.n.update(ctx)
	if got := x.p.posted()[3]; got != blocked("permission: Bash make b [req b2]") {
		t.Fatalf("after settling the oldest: %+v", got)
	}

	x.settle("b2", EscExpired)
	x.n.update(ctx)
	if got := x.p.posted(); len(got) != 5 || got[4] != (postedRow{"working", "", supSource, false}) {
		t.Fatalf("after the last expired: %+v", got)
	}

	// The worker's own newest row is no longer sup's blocked: nothing more.
	x.n.update(ctx)
	if got := x.p.posted(); len(got) != 5 {
		t.Fatalf("working posted twice: %+v", got)
	}
}

func TestNotifyKeepsWorkerBlocked(t *testing.T) {
	x := newNotifyFixture(t)
	x.add("a1", bashReq("make a"), 0)
	x.n.update(t.Context())
	x.p.workerPosts("blocked")
	x.settle("a1", EscAnswered)
	x.n.update(t.Context())
	x.wantRows(t, blocked("permission: Bash make a [req a1]"))
}

func TestNotifyClipKeepsSuffixes(t *testing.T) {
	x := newNotifyFixture(t)
	x.add("a1", bashReq(strings.Repeat("x", 300)), 0)
	x.add("b2", bashReq("y"), time.Second)
	x.now = x.t0.Add(600 * time.Second)
	x.n.restamp(t.Context())
	d := x.p.posted()[0].detail
	if utf8.RuneCountInString(d) != detailMax || !strings.HasSuffix(d, "… [req a1] (+1 pending) (cycle 2 of 24)") {
		t.Fatalf("detail %q (%d runes)", d, utf8.RuneCountInString(d))
	}
}

func TestNotifyOnlyLeads(t *testing.T) {
	p := &fakePoster{}
	sc := &transcript.Scrubber{}
	for _, w := range []string{"role:feat/x:critic"} {
		if n := newNotifier(w, p, newEscalations(), sc, 0, nil); n != nil {
			t.Fatalf("%s: got a notifier", w)
		}
	}
	if n := newNotifier("worker:feat/x", nil, newEscalations(), sc, 0, nil); n != nil {
		t.Fatal("got a notifier without a poster")
	}
	var n *notifier
	n.changed()
	n.start(t.Context(), "claude", "s", 1, "h", "")
	n.run(t.Context())
}

// fakeTicker hands the notifier a channel the test fires, recording each
// start and stop.
type fakeTicker struct {
	mu      sync.Mutex
	c       chan time.Time
	every   time.Duration
	running bool
	starts  int
}

func (f *fakeTicker) start(d time.Duration) (<-chan time.Time, func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.every, f.running = d, true
	f.starts++
	return f.c, func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.running = false
	}
}

func (f *fakeTicker) state() (bool, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.running, f.starts
}

func TestNotifyLoopRestampsWhileOpen(t *testing.T) {
	x := newNotifyFixture(t)
	ft := &fakeTicker{c: make(chan time.Time)}
	x.n.ticker = ft.start
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		x.n.run(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()
	nposted := func(n int) func() bool { return func() bool { return len(x.p.posted()) == n } }

	x.add("a1", bashReq("make a"), 0)
	x.n.changed()
	eventually(t, "blocked row", nposted(1))
	eventually(t, "ticker started", func() bool { r, _ := ft.state(); return r })
	if ft.every != DefaultRestamp {
		t.Fatalf("ticker every %s", ft.every)
	}

	x.now = x.t0.Add(DefaultRestamp)
	ft.c <- x.now
	eventually(t, "restamp row", nposted(2))
	if r := x.p.posted()[1]; !r.restamp || !strings.HasSuffix(r.detail, " (cycle 1 of 24)") {
		t.Fatalf("restamp %+v", r)
	}

	x.settle("a1", EscAnswered)
	x.n.changed()
	eventually(t, "working row", nposted(3))
	eventually(t, "ticker stopped", func() bool { r, _ := ft.state(); return !r })
	if _, starts := ft.state(); starts != 1 {
		t.Fatalf("ticker started %d times", starts)
	}
}

// TestRunOnChange: the hook runs after escalate, settle and expire, with the
// table unlocked (Pending inside it would deadlock otherwise).
func TestRunOnChange(t *testing.T) {
	var mu sync.Mutex
	var seen []int
	x := startRun(t, escalateAll, func(r *Run, _ *fakeEngine) {
		r.Budget = time.Hour
		r.OnChange = func() {
			n := len(r.Pending())
			mu.Lock()
			seen = append(seen, n)
			mu.Unlock()
		}
	})
	got := func() []int {
		mu.Lock()
		defer mu.Unlock()
		return append([]int(nil), seen...)
	}
	e := x.escalated(t, 1)
	eventually(t, "hook after escalate", func() bool { return len(got()) == 1 })
	if _, err := x.r.Settle(e.ID, event.Decision{Verdict: "deny"}); err != nil {
		t.Fatal(err)
	}
	x.escalated(t, 1)
	eventually(t, "hook after settle and escalate", func() bool { return len(got()) == 3 })
	x.r.ExpireAll(ReasonStopping)
	if len(got()) != 4 {
		t.Fatalf("no hook after expire: %v", got())
	}
	if s := got(); s[0] != 1 || s[1] != 0 || s[2] != 1 || s[3] != 0 {
		t.Fatalf("pending seen by the hook = %v", s)
	}
}

func TestServerPostsEscalationRows(t *testing.T) {
	h := startEscalating(t, nil)
	id := h.raise(t, bashReq("git push --force origin HEAD"))
	want := "permission: Bash git push --force origin HEAD [req " + id + "]"
	eventually(t, "blocked row", func() bool { return slices.Equal(h.poster.statuses(), []string{"blocked " + want}) })
	h.ok(t, h.allow(t, id))
	eventually(t, "working row", func() bool {
		return slices.Equal(h.poster.statuses(), []string{"blocked " + want, "working "})
	})
}

func TestServerTeardownPostsNoWorking(t *testing.T) {
	h := startEscalating(t, nil)
	id := h.raise(t, bashReq("make a"))
	want := []string{"blocked permission: Bash make a [req " + id + "]"}
	eventually(t, "blocked row", func() bool { return slices.Equal(h.poster.statuses(), want) })
	h.cancel()
	if err := h.wait(t); err != nil {
		t.Fatal(err)
	}
	if got := h.poster.statuses(); !slices.Equal(got, want) || h.poster.count() != 1 {
		t.Fatalf("rows after teardown %v, exited %d", got, h.poster.count())
	}
}

func TestServerRolePostsNothing(t *testing.T) {
	h := newHarness(t, func(c *Config) {
		c.Policy = escalateAll
		c.Worker = "role:feat/x:critic"
	})
	h.start(t)
	h.raise(t, bashReq("make a"))
	h.cancel()
	if err := h.wait(t); err != nil {
		t.Fatal(err)
	}
	if got := h.poster.statuses(); len(got) != 0 {
		t.Fatalf("role posted %v", got)
	}
}

func TestBusPosterStatusRow(t *testing.T) {
	log := filepath.Join(t.TempDir(), "events.jsonl")
	p := busPoster{log: log, crew: "c1", worker: clientWorker}
	if st, src := p.NewestOwn(t.Context()); st != "" || src != "" {
		t.Fatalf("empty log newest = %q %q", st, src)
	}
	if err := p.Status(t.Context(), "blocked", "permission: Bash x [req a1]", true); err != nil {
		t.Fatal(err)
	}
	if err := p.Status(t.Context(), "working", "", false); err != nil {
		t.Fatal(err)
	}
	rows := readLogRows(t, log)
	if len(rows) != 2 {
		t.Fatalf("rows %v", rows)
	}
	r := rows[0]
	body, _ := r["body"].(map[string]any)
	if r["crew_id"] != "c1" || r["from"] != clientWorker || r["to"] != "dispatcher:c1" || r["kind"] != "status" ||
		r["ts"] == nil || len(r) != 6 || len(body) != 4 || body["state"] != "blocked" ||
		body["detail"] != "permission: Bash x [req a1]" || body["source"] != "sup" || body["restamp"] != true {
		t.Fatalf("row %v", r)
	}
	if body, _ := rows[1]["body"].(map[string]any); len(body) != 2 || body["state"] != "working" || body["source"] != "sup" {
		t.Fatalf("working row %v", rows[1])
	}
	if st, src := p.NewestOwn(t.Context()); st != "working" || src != "sup" {
		t.Fatalf("newest = %q %q", st, src)
	}
	b, _ := json.Marshal(map[string]any{"ts": 1, "crew_id": "c1", "from": clientWorker, "to": "dispatcher:c1",
		"kind": "status", "body": map[string]any{"state": "blocked"}})
	other, _ := json.Marshal(map[string]any{"ts": 2, "crew_id": "c1", "from": "worker:other", "to": "dispatcher:c1",
		"kind": "status", "body": map[string]any{"state": "done", "source": "sup"}})
	for _, l := range [][]byte{b, other} {
		if err := bus.Append(log, string(l)); err != nil {
			t.Fatal(err)
		}
	}
	if st, src := p.NewestOwn(t.Context()); st != "blocked" || src != "" {
		t.Fatalf("newest after the worker's own row = %q %q", st, src)
	}
}
