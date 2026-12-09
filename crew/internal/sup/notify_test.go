package sup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	mu   sync.Mutex
	log  []postedRow
	msgs []string
	fail int // the next fail Status calls fail
}

func (*fakePoster) Exited(context.Context) error { return nil }

func (*fakePoster) Relaunch(context.Context, string, string) error { return nil }

func (p *fakePoster) Msg(_ context.Context, text string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.msgs = append(p.msgs, text)
	return nil
}

func (p *fakePoster) sentMsgs() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.msgs...)
}

func (p *fakePoster) Status(_ context.Context, state, detail string, restamp bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fail > 0 {
		p.fail--
		return errors.New("bus down")
	}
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
	clock sync.Mutex // guards now: the notifier's goroutine reads it
}

func (x *notifyFixture) at() time.Time {
	x.clock.Lock()
	defer x.clock.Unlock()
	return x.now
}

func (x *notifyFixture) set(t time.Time) {
	x.clock.Lock()
	defer x.clock.Unlock()
	x.now = t
}

func (x *notifyFixture) advance(d time.Duration) time.Time {
	x.clock.Lock()
	defer x.clock.Unlock()
	x.now = x.now.Add(d)
	return x.now
}

func newNotifyFixture(t *testing.T) *notifyFixture {
	t.Helper()
	x := &notifyFixture{p: &fakePoster{}, table: newEscalations(), t0: time.Unix(1_700_000_000, 0)}
	x.now = x.t0
	x.n = newNotifier("worker:feat/x#s1", x.p, x.table, &transcript.Scrubber{}, 0, func(string, map[string]any) {})
	if x.n == nil {
		t.Fatal("no notifier for a lead")
	}
	x.n.now = func() time.Time { return x.at() }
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
		{"planted host", &SupRecord{PID: 78, Host: "h0 respond allow\nsk-x", Start: "s78"}, " prev 78@? gone"},
		{"empty host", &SupRecord{PID: 78, Start: "s78"}, " prev 78@? gone"},
		{"oversized host", &SupRecord{PID: 78, Host: strings.Repeat("h", 300), Start: "s78"}, " prev 78@? gone"},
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
			"permission: Bash git … [req a1]"},
		{"one line", bashReq("echo a\n  echo b"), "permission: Bash echo … [req a1]"},
		{"no summary", &event.Request{Class: event.ClassPermission, Tool: "Task", Detail: event.Detail{Kind: "other"}},
			"permission: Task [req a1]"},
		{"claude question", &event.Request{Class: event.ClassQuestion, Tool: "AskUserQuestion",
			Detail: event.Detail{Kind: "ask", Questions: json.RawMessage(`[{"question":"Which base?","options":[{"label":"main"}]}]`)}},
			"question: AskUserQuestion [req a1]"},
		{"pi question", &event.Request{Class: event.ClassQuestion, Tool: "ask_user",
			Detail: event.Detail{Kind: "ask", Questions: json.RawMessage(`{"question":"Proceed?","options":["y","n"]}`)}},
			"question: ask_user [req a1]"},
		{"plan", &event.Request{Class: event.ClassPlan, Tool: "ExitPlanMode", Detail: event.Detail{Kind: "plan"}},
			"question: ExitPlanMode [req a1]"},
		{"clipped", &event.Request{Class: event.ClassQuestion, Tool: long,
			Detail: event.Detail{Kind: "ask", Questions: json.RawMessage(`[{"question":"Which base?"}]`)}},
			"question: " + strings.Repeat("é", 160-len("question:  [req a1]")-1) + "… [req a1]"},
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

// A command reaches the bus as its first plain word only: the row wakes the
// dispatcher, which reads the full request through `crew sup show`.
func TestNotifyBashRowKeepsFirstWord(t *testing.T) {
	for _, c := range []struct {
		cmd, want string
		secrets   []string
	}{
		{`export DB_PASSWORD="hunter2" && make`, "Bash export …", []string{"hunter2", "DB_PASSWORD"}},
		{`TOKEN='abc def' run`, "Bash …", []string{"abc", "def"}},
		{"docker login --password hunter2", "Bash docker …", []string{"hunter2", "login"}},
		{"gh api --token tok3n9 repos/x", "Bash gh …", []string{"tok3n9"}},
		{"aws configure set aws_secret_access_key AKSECRET9", "Bash aws …", []string{"AKSECRET9"}},
		{"sshpass -p Sekr1t ssh host", "Bash sshpass …", []string{"Sekr1t"}},
		{"redis-cli -a Sekr1t ping", "Bash redis-cli …", []string{"Sekr1t"}},
		{`mysql -p"Sekr1t" db`, "Bash mysql …", []string{"Sekr1t"}},
		{"mysql -u root -pSekr1t db", "Bash mysql …", []string{"Sekr1t"}},
		{"curl -d " + fmt.Sprintf(`'{"%s":"%s"}'`, "password", fakePW) + " https://x", "Bash curl …", []string{fakePW}},
		{"curl -u " + "admin:" + fakePW + " https://x", "Bash curl …", []string{fakePW}},
		{"psql postgres://app:" + fakePW + "@db/app", "Bash psql …", []string{fakePW}},
		{"curl -H Authorization: Basic " + fakeBasic + " https://x", "Bash curl …", []string{fakeBasic}},
		{"curl -H 'x-api-key: abc123' https://api.example.com", "Bash curl …", []string{"abc123"}},
		{"curl 'https://api.example.com/v1?api_key=abc123&q=1'", "Bash curl …", []string{"abc123"}},
		{"PGPASSWORD=Sekr1t psql -h db", "Bash …", []string{"Sekr1t"}},
		{"echo hunter2 | sudo -S x", "Bash echo …", []string{"hunter2"}},
		{"./deploy.sh Sekr1t", "Bash ./deploy.sh …", []string{"Sekr1t"}},
		{"git push --force origin HEAD", "Bash git …", []string{"push"}},
		{"go test ./internal/sup/...", "Bash go …", nil},
		{"git status", "Bash git …", []string{"status"}},
		{"echo a\n  echo b", "Bash echo …", nil},
		{"ls", "Bash ls", nil},
		{"", "Bash", nil},
		{" \n\t", "Bash", nil},
	} {
		x := newNotifyFixture(t)
		x.add("a1", bashReq(c.cmd), 0)
		x.n.update(t.Context())
		rows := x.p.posted()
		if len(rows) != 1 {
			t.Fatalf("%q: posted %+v", c.cmd, rows)
		}
		for _, s := range c.secrets {
			if strings.Contains(rows[0].detail, s) {
				t.Errorf("%q: detail %q leaks %q", c.cmd, rows[0].detail, s)
			}
		}
		if want := "permission: " + c.want + " [req a1]"; rows[0].detail != want {
			t.Errorf("%q: detail %q, want %q", c.cmd, rows[0].detail, want)
		}
	}
}

func TestNotifyToolRowSummary(t *testing.T) {
	perm := func(tool string, d event.Detail) *event.Request {
		return &event.Request{Class: event.ClassPermission, Tool: tool, Detail: d}
	}
	for _, c := range []struct {
		name string
		req  *event.Request
		want string
	}{
		{"write path", perm("Write", event.Detail{Kind: "write", Path: "/work/src/main.go"}), "Write /work/src/main.go"},
		{"read path", perm("read", event.Detail{Kind: "read", Path: "docs/a b.md"}), "read docs/a b.md"},
		{"secret path", perm("Edit", event.Detail{Kind: "write", Path: "/tmp/sk-ant-api03-" + strings.Repeat("A", 40)}), "Edit"},
		{"email path", perm("Read", event.Detail{Kind: "read", Path: "/srv/ops@example.com/notes"}), "Read"},
		{"fetch host", perm("WebFetch", event.Detail{Kind: "web", URL: "https://admin:" + fakePW + "@api.example.com:8443/v1?token=tok3n9",
			Domain: "api.example.com"}), "WebFetch api.example.com"},
		{"search", perm("WebSearch", event.Detail{Kind: "web"}), "WebSearch"},
		{"mcp", perm("mcp__github__create_issue", event.Detail{Kind: "mcp", Server: "github"}), "mcp__github__create_issue"},
		{"other", perm("Task", event.Detail{Kind: "other"}), "Task"},
	} {
		x := newNotifyFixture(t)
		x.add("a1", c.req, 0)
		x.n.update(t.Context())
		x.wantRows(t, blocked("permission: "+c.want+" [req a1]"))
		if d := x.p.posted()[0].detail; strings.Contains(d, "Sekr1t") || strings.Contains(d, "tok3n9") || strings.Contains(d, "admin") {
			t.Errorf("%s: detail %q leaks", c.name, d)
		}
	}
}

// Secret-shaped fixtures are assembled at run time so the repo's push-time
// leak scan, which reads literals, does not flag them.
const (
	fakePW    = "Sekr1t"
	fakeBasic = "dXNlcjpwYXNz"
)

// A question row names its tool only: model-written prose cannot be scrubbed
// reliably, and `crew sup show` prints the question.
func TestNotifyQuestionRowNamesToolOnly(t *testing.T) {
	for _, q := range []string{
		"Use DB_PASSWORD=hunter2 for staging?",
		"Use DB_PASSWORD = hunter2 for staging?",
		"Run docker login --password hunter2 again?",
		"Try redis-cli -a Sekr1t ping?",
		"Log in as admin:" + fakePW + " now?",
		"Connect to postgres://app:" + fakePW + "@db/app now?",
		"The password is hunter2, ok to use it?",
		`Send {"api_key":"abc123"} to prod?`,
		"Pass bearer tok3n9 along?",
	} {
		x := newNotifyFixture(t)
		b, _ := json.Marshal([]map[string]string{{"question": q}})
		x.add("a1", &event.Request{Class: event.ClassQuestion, Tool: "AskUserQuestion",
			Detail: event.Detail{Kind: "ask", Questions: b}}, 0)
		x.n.update(t.Context())
		rows := x.p.posted()
		if len(rows) != 1 {
			t.Fatalf("%q: posted %+v", q, rows)
		}
		if want := blocked("question: AskUserQuestion [req a1]"); rows[0] != want {
			t.Errorf("%q: posted %+v, want %+v", q, rows[0], want)
		}
		for _, s := range []string{"hunter2", "Sekr1t", "abc123", "tok3n9", "admin", "PASSWORD", "password"} {
			if strings.Contains(rows[0].detail, s) {
				t.Errorf("%q: detail leaks %q", q, s)
			}
		}
	}
}

func TestNotifyPendingCycleAndClear(t *testing.T) {
	x := newNotifyFixture(t)
	ctx := t.Context()
	x.add("b2", bashReq("make b"), time.Second)
	x.add("a1", bashReq("make a"), 0)
	x.n.update(ctx)
	x.wantRows(t, blocked("permission: Bash make … [req a1] (+1 pending)"))

	// Nothing changed: no second row.
	x.n.update(ctx)
	x.wantRows(t, blocked("permission: Bash make … [req a1] (+1 pending)"))

	x.set(x.t0.Add(300 * time.Second))
	x.n.restamp(ctx)
	x.set(x.t0.Add(100 * time.Hour))
	x.n.restamp(ctx)
	rows := x.p.posted()
	if len(rows) != 3 ||
		rows[1] != (postedRow{"blocked", "permission: Bash make … [req a1] (+1 pending) (cycle 1 of 24)", supSource, true}) ||
		rows[2] != (postedRow{"blocked", "permission: Bash make … [req a1] (+1 pending) (cycle 24 of 24)", supSource, true}) {
		t.Fatalf("restamp rows %+v", rows)
	}

	x.settle("a1", EscAnswered)
	x.n.update(ctx)
	if got := x.p.posted()[3]; got != blocked("permission: Bash make … [req b2]") {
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
	x.wantRows(t, blocked("permission: Bash make … [req a1]"))
}

func TestNotifyClipKeepsSuffixes(t *testing.T) {
	x := newNotifyFixture(t)
	x.add("a1", bashReq(strings.Repeat("x", 300)), 0)
	x.add("b2", bashReq("y"), time.Second)
	x.set(x.t0.Add(600 * time.Second))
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

	x.set(x.t0.Add(DefaultRestamp))
	ft.c <- x.at()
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

// A failed final working post keeps the ticker running, and the next tick
// posts it: nothing else would replace the stale blocked.
func TestNotifyLoopRetriesFailedWorking(t *testing.T) {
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
	x.p.mu.Lock()
	x.p.fail = 1
	x.p.mu.Unlock()
	x.settle("a1", EscAnswered)
	x.n.changed()
	eventually(t, "working attempted", func() bool { x.p.mu.Lock(); defer x.p.mu.Unlock(); return x.p.fail == 0 })
	select {
	case ft.c <- x.at():
	case <-time.After(2 * time.Second):
		t.Fatal("the ticker stopped with the working post failed")
	}
	eventually(t, "working row", nposted(2))
	if got := x.p.posted()[1]; got != (postedRow{"working", "", supSource, false}) {
		t.Fatalf("retried row %+v", got)
	}
	eventually(t, "ticker stopped", func() bool { r, _ := ft.state(); return !r })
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
	want := "permission: Bash git … [req " + id + "]"
	eventually(t, "blocked row", func() bool { return slices.Equal(h.poster.statuses(), []string{"blocked " + want}) })
	h.ok(t, h.allow(t, id))
	eventually(t, "working row", func() bool {
		return slices.Equal(h.poster.statuses(), []string{"blocked " + want, "working "})
	})
}

func TestServerTeardownPostsNoWorking(t *testing.T) {
	h := startEscalating(t, nil)
	id := h.raise(t, bashReq("make a"))
	want := []string{"blocked permission: Bash make … [req " + id + "]"}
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

func TestBusPosterMsgRow(t *testing.T) {
	log := filepath.Join(t.TempDir(), "events.jsonl")
	p := busPoster{log: log, crew: "c1", worker: clientWorker}
	if err := p.Msg(t.Context(), "takeover: still open"); err != nil {
		t.Fatal(err)
	}
	rows := readLogRows(t, log)
	if len(rows) != 1 {
		t.Fatalf("rows %v", rows)
	}
	r := rows[0]
	if r["crew_id"] != "c1" || r["from"] != clientWorker || r["to"] != "dispatcher:c1" || r["kind"] != "msg" ||
		r["body"] != "takeover: still open" || r["ts"] == nil || len(r) != 6 {
		t.Fatalf("row %v", r)
	}
}

func TestHoldRestampAndMsg(t *testing.T) {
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
	tick := func(n int) {
		t.Helper()
		ft.c <- x.at()
		eventually(t, fmt.Sprintf("row %d", n), nposted(n))
	}

	const base = "takeover: %7 since 2026-12-01T10:00Z"
	x.n.setHold(ctx, base, "%7", true)
	x.wantRows(t, postedRow{"blocked", base, supSource, false})
	eventually(t, "ticker started", func() bool { r, _ := ft.state(); return r })
	if !x.n.update(ctx) || len(x.p.posted()) != 1 {
		t.Fatalf("update over a hold posted %+v", x.p.posted())
	}
	for k := 1; k <= restampCycles; k++ {
		tick(1 + k)
		r := x.p.posted()[k]
		if want := fmt.Sprintf("%s (cycle %d of %d)", base, k, restampCycles); r != (postedRow{"blocked", want, supSource, true}) {
			t.Fatalf("tick %d row %+v", k, r)
		}
		if msgs := x.p.sentMsgs(); k < restampCycles && len(msgs) != 0 {
			t.Fatalf("msg before cycle %d: %v", restampCycles, msgs)
		}
	}
	want := "takeover: worker:feat/x#s1 still open in %7 after ~2h; ask the human to close the TUI"
	if msgs := x.p.sentMsgs(); len(msgs) != 1 || msgs[0] != want {
		t.Fatalf("msgs %v", msgs)
	}
	tick(restampCycles + 2)
	if r := x.p.posted()[restampCycles+1]; !strings.HasSuffix(r.detail, fmt.Sprintf(" (cycle %d of %d)", restampCycles, restampCycles)) {
		t.Fatalf("restamp after cap %+v", r)
	}
	if msgs := x.p.sentMsgs(); len(msgs) != 1 {
		t.Fatalf("msg sent again: %v", msgs)
	}

	x.n.clearHold(ctx)
	n := restampCycles + 3
	if r := x.p.posted()[n-1]; r != (postedRow{"working", "sup: resumed after takeover", supSource, false}) {
		t.Fatalf("release row %+v", r)
	}
	eventually(t, "ticker stopped", func() bool { r, _ := ft.state(); return !r })

	// Refused and resume-failed holds carry no window: they never send the msg.
	x.n.setHold(ctx, "takeover: resume failed: boom", "", false)
	eventually(t, "ticker restarted", func() bool { r, _ := ft.state(); return r })
	for k := 1; k <= restampCycles+1; k++ {
		tick(n + 1 + k)
	}
	if msgs := x.p.sentMsgs(); len(msgs) != 1 {
		t.Fatalf("windowless hold sent a msg: %v", msgs)
	}
	x.n.clearHold(ctx)
	if got := x.p.posted(); got[len(got)-1] != (postedRow{"working", "sup: resumed", supSource, false}) {
		t.Fatalf("release row %+v", got[len(got)-1])
	}
	x.n.clearHold(ctx)
	if got := len(x.p.posted()); got != n+restampCycles+3 {
		t.Fatalf("clearHold without a hold posted: %d rows", got)
	}
}

func TestNotifyHoldJournal(t *testing.T) {
	type rec struct {
		kind, detail string
		at           time.Time
	}
	watch := func(x *notifyFixture) (*sync.Mutex, *[]rec) {
		var mu sync.Mutex
		rows := []rec{}
		x.n.row = func(kind string, fields map[string]any) {
			detail, _ := fields["detail"].(string)
			mu.Lock()
			rows = append(rows, rec{kind, detail, x.at()})
			mu.Unlock()
		}
		return &mu, &rows
	}
	run := func(t *testing.T, x *notifyFixture) (context.Context, func()) {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			x.n.run(ctx)
		}()
		return ctx, func() {
			cancel()
			<-done
		}
	}

	t.Run("auth", func(t *testing.T) {
		const detail = "auth: claude: expired"
		x := newNotifyFixture(t)
		mu, rows := watch(x)
		ft := &fakeTicker{c: make(chan time.Time)}
		x.n.ticker = ft.start
		ctx, stop := run(t, x)
		defer stop()

		heldAt := x.at()
		x.n.setHold(ctx, detail, "", false)
		mu.Lock()
		if len(*rows) != 1 || (*rows)[0].kind != "hold" || (*rows)[0].detail != detail {
			t.Fatalf("setHold journal %+v", *rows)
		}
		mu.Unlock()
		eventually(t, "ticker started", func() bool { r, _ := ft.state(); return r })

		end := heldAt.Add(2 * 1800 * time.Second)
		for x.at().Before(end) {
			ft.c <- x.advance(DefaultRestamp)
		}
		eventually(t, "hold within 1800s of end", func() bool {
			mu.Lock()
			defer mu.Unlock()
			for _, row := range *rows {
				if row.kind != "hold" || row.detail != detail {
					continue
				}
				if row.at.Before(end.Add(-1800*time.Second)) || row.at.After(end.Add(1800*time.Second)) {
					continue
				}
				return true
			}
			return false
		})
	})

	t.Run("takeover", func(t *testing.T) {
		x := newNotifyFixture(t)
		mu, rows := watch(x)
		ft := &fakeTicker{c: make(chan time.Time)}
		x.n.ticker = ft.start
		ctx, stop := run(t, x)
		defer stop()

		x.n.setHold(ctx, "takeover: x", "", false)
		eventually(t, "ticker started", func() bool { r, _ := ft.state(); return r })
		n := len(x.p.posted())
		ft.c <- x.advance(DefaultRestamp)
		eventually(t, "tick posted", func() bool { return len(x.p.posted()) > n })
		mu.Lock()
		defer mu.Unlock()
		for _, row := range *rows {
			if row.kind == "hold" {
				t.Fatalf("takeover journaled %+v", *rows)
			}
		}
	})
}

func TestHoldDetailClipped(t *testing.T) {
	base := strings.Repeat("x", 2*detailMax)
	for _, cycle := range []int{0, 3, restampCycles} {
		if got := holdDetail(base, cycle); utf8.RuneCountInString(got) != detailMax {
			t.Fatalf("cycle %d: %d runes", cycle, utf8.RuneCountInString(got))
		}
	}
}

func TestSetHoldIfFree(t *testing.T) {
	ctx := context.Background()
	x := newNotifyFixture(t)
	if !x.n.setHoldIfFree(ctx, "permission: grok denied 3 tool calls in a row") {
		t.Fatal("setHoldIfFree = false with no hold set")
	}
	x.wantRows(t, postedRow{"blocked", "permission: grok denied 3 tool calls in a row", supSource, false})

	y := newNotifyFixture(t)
	y.n.setHold(ctx, "quota: claude five_hour: rejected", "", false)
	if y.n.setHoldIfFree(ctx, "permission: denied") {
		t.Fatal("setHoldIfFree = true over a quota hold")
	}
	y.wantRows(t, postedRow{"blocked", "quota: claude five_hour: rejected", supSource, false})
}
