package sup

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/sup/approver"
	"github.com/noamsto/dispatcher/crew/internal/sup/event"
	"github.com/noamsto/dispatcher/crew/internal/sup/liveness"
	"github.com/noamsto/dispatcher/crew/internal/sup/transcript"
)

type policyFunc func(*event.Request) Outcome

func (p policyFunc) Decide(q *event.Request) Outcome            { return p(q) }
func (policyFunc) Recheck(*event.Request, event.Decision) error { return nil }

var escalateAll = policyFunc(func(*event.Request) Outcome {
	return Outcome{Escalate: true, Reason: "test escalates"}
})

type runFixture struct {
	r       *Run
	f       *fakeEngine
	journal string
}

func startRun(t *testing.T, p Policy, setup func(*Run, *fakeEngine)) runFixture {
	t.Helper()
	isolate(t)
	dir := t.TempDir()
	j, err := OpenJournal(dir, "worker:x", &transcript.Scrubber{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	f := newFake(event.Options{SessionID: "sess-1"})
	r := &Run{Engine: f, Policy: p, Journal: j}
	if setup != nil {
		setup(r, f)
	}
	if err := r.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = r.Shutdown(time.Second)
		_ = j.Close()
	})
	return runFixture{r: r, f: f, journal: filepath.Join(dir, JournalFile)}
}

func (x runFixture) rows(t *testing.T, kind string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, m := range readRows(t, x.journal) {
		if m["kind"] == kind {
			out = append(out, m)
		}
	}
	return out
}

// escalated sends "ask" and returns the issued escalation once it is pending.
func (x runFixture) escalated(t *testing.T, n int) Escalation {
	t.Helper()
	if err := x.r.Send("ask"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "escalation", func() bool { return len(x.r.Pending()) == n })
	return x.r.Pending()[n-1]
}

func TestRunTurnCollectsText(t *testing.T) {
	x := startRun(t, nil, nil)
	mark := x.r.Mark()
	end, err := x.r.Turn("hi", 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if end.Kind != event.KindTurnEnd {
		t.Fatalf("got %s", end.Kind)
	}
	if got := x.r.TextSince(mark); got != "echo:hi" {
		t.Fatalf("text = %q", got)
	}
}

func TestRunJournalsEvents(t *testing.T) {
	x := startRun(t, nil, nil)
	x.f.setSession("sess-2")
	if _, err := x.r.Turn("weird", 2*time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err := x.r.Turn(strings.Repeat("y", 3*clipBytes), 2*time.Second); err != nil {
		t.Fatal(err)
	}
	unknown := x.rows(t, "unknown_request")
	if len(unknown) != 1 || unknown[0]["text"] != "hook_callback" || unknown[0]["session"] != "sess-2" {
		t.Fatalf("unknown_request rows = %v", unknown)
	}
	if n := len(x.rows(t, "turn_start")); n != 2 {
		t.Fatalf("turn_start rows = %d, want 2", n)
	}
	text := x.rows(t, "text")
	if len(text) != 1 || !strings.HasSuffix(text[0]["text"].(string), "[clipped]") ||
		len(text[0]["text"].(string)) > clipBytes+32 {
		t.Fatalf("text row not clipped: %d bytes", len(text[0]["text"].(string)))
	}
}

func TestDefaultDenyJournalled(t *testing.T) {
	x := startRun(t, DenyAll{}, nil)
	if _, err := x.r.Turn("ask", 2*time.Second); err != nil {
		t.Fatal(err)
	}
	got := x.f.decisions()
	if len(got) != 1 {
		t.Fatalf("engine got %d decisions, want 1: %+v", len(got), got)
	}
	if got[0].Verdict != "deny" {
		t.Fatalf("default deny: got verdict %s, want deny", got[0].Verdict)
	}
	if got[0].Reason != DefaultDenyReason {
		t.Fatalf("reason = %q, want %q", got[0].Reason, DefaultDenyReason)
	}
	rows := x.rows(t, "decision")
	if len(rows) != 1 {
		t.Fatalf("decision rows = %d, want 1: %v", len(rows), rows)
	}
	row := rows[0]
	if row["verdict"] != "deny" || row["reason"] != DefaultDenyReason || row["source"] != "policy" ||
		row["engine_id"] != "r1" || row["class"] != "permission" || row["tool"] != "Bash" {
		t.Fatalf("decision row = %v", row)
	}
	if len(x.rows(t, "escalate")) != 0 || len(x.r.Pending()) != 0 {
		t.Fatal("DenyAll escalated")
	}
}

func TestNilPolicyDenies(t *testing.T) {
	x := startRun(t, nil, nil)
	if _, err := x.r.Turn("ask", 2*time.Second); err != nil {
		t.Fatal(err)
	}
	if got := x.f.decisions(); len(got) != 1 || got[0].Verdict != "deny" || got[0].Reason != DefaultDenyReason {
		t.Fatalf("responded = %+v", got)
	}
}

func TestEscalateIssuesID(t *testing.T) {
	mon := &liveness.Monitor{Silence: time.Nanosecond}
	x := startRun(t, escalateAll, func(r *Run, _ *fakeEngine) { r.Mon = mon })
	e := x.escalated(t, 1)
	if !regexp.MustCompile(`^[0-9a-f]{8}$`).MatchString(e.ID) || e.ID == e.Req.ID {
		t.Fatalf("issued id %q (engine id %q)", e.ID, e.Req.ID)
	}
	if e.Class != event.ClassPermission || e.State != EscPending || e.Reason != "test escalates" || e.Issued.IsZero() {
		t.Fatalf("escalation = %+v", e)
	}
	if got, ok := x.r.Lookup(e.ID); !ok || got.Req.ID != "r1" {
		t.Fatalf("Lookup(%s) = %+v, %v", e.ID, got, ok)
	}
	if _, ok := x.r.Lookup("00000000"); ok {
		t.Fatal("Lookup found an id never issued")
	}
	rows := x.rows(t, "escalate")
	if len(rows) != 1 {
		t.Fatalf("escalate rows = %v", rows)
	}
	row := rows[0]
	in, _ := row["input"].(map[string]any)
	if row["req"] != e.ID || row["engine_id"] != "r1" || row["class"] != "permission" || row["tool"] != "Bash" ||
		row["reason"] != "test escalates" || in["command"] != "touch x" {
		t.Fatalf("escalate row = %v", row)
	}
	if len(x.f.decisions()) != 0 || len(x.rows(t, "decision")) != 0 {
		t.Fatal("escalated request answered")
	}
	if st := mon.Status(); st != liveness.StatusActive {
		t.Fatalf("liveness with a pending escalation = %s, want active", st)
	}
	if _, err := x.r.Settle(e.ID, event.Decision{Verdict: "deny", Reason: "no"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "stale after settle", func() bool { return mon.Status() == liveness.StatusStale })
}

func TestEscalationSettleOnce(t *testing.T) {
	x := startRun(t, escalateAll, nil)
	e := x.escalated(t, 1)
	got, err := x.r.Settle(e.ID, event.Decision{Verdict: "answer", Answers: map[string]string{"q": "a"}})
	if err != nil {
		t.Fatal(err)
	}
	if got.State != EscAnswered || got.Verdict != "answer" || got.Settled.IsZero() {
		t.Fatalf("settled = %+v", got)
	}
	if d := x.f.decisions(); len(d) != 1 || d[0].Verdict != "answer" || d[0].Answers["q"] != "a" {
		t.Fatalf("engine got %+v", d)
	}
	_, err = x.r.Settle(e.ID, event.Decision{Verdict: "allow_once"})
	var se *SettledError
	if !errors.As(err, &se) || se.State != EscAnswered || se.Verdict != "answer" || !se.At.Equal(got.Settled) {
		t.Fatalf("second settle err = %v", err)
	}
	if !strings.Contains(err.Error(), "already answered (answer at ") {
		t.Fatalf("second settle text = %q", err)
	}
	if len(x.f.decisions()) != 1 {
		t.Fatal("second settle reached the engine")
	}
	if _, err := x.r.Settle("deadbeef", event.Decision{Verdict: "deny"}); !errors.Is(err, ErrUnknownRequest) {
		t.Fatalf("unknown id err = %v", err)
	}
	if len(x.r.Pending()) != 0 {
		t.Fatal("settled request still pending")
	}
	if l, _ := x.r.Lookup(e.ID); l.State != EscAnswered {
		t.Fatalf("settled id not kept: %+v", l)
	}
}

func TestEscalationExpiry(t *testing.T) {
	x := startRun(t, escalateAll, func(r *Run, _ *fakeEngine) { r.Budget = 50 * time.Millisecond })
	if err := x.r.Send("ask"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "expiry", func() bool { return len(x.f.decisions()) == 1 })
	if d := x.f.decisions()[0]; d.Verdict != "deny" || d.Reason != ReasonBudget {
		t.Fatalf("engine got %+v", d)
	}
	rows := x.rows(t, "expired")
	if len(rows) != 1 || rows[0]["reason"] != ReasonBudget || rows[0]["verdict"] != "deny" || rows[0]["engine_id"] != "r1" {
		t.Fatalf("expired rows = %v", rows)
	}
	id, _ := rows[0]["req"].(string)
	_, err := x.r.Settle(id, event.Decision{Verdict: "deny", Reason: "late"})
	var se *SettledError
	if !errors.As(err, &se) || se.State != EscExpired || se.Verdict != "deny" || !strings.HasPrefix(err.Error(), "expired") {
		t.Fatalf("settle after expiry err = %v", err)
	}
	if len(x.r.Pending()) != 0 {
		t.Fatal("expired request still pending")
	}
}

// TestClosedEntryDropsRun: the shared table outlives a Run, so a settled or
// expired entry must not keep its Run (events, engine) or budget timer alive.
func TestClosedEntryDropsRun(t *testing.T) {
	x := startRun(t, escalateAll, nil)
	released := func(id string) bool {
		x.r.Table.mu.Lock()
		defer x.r.Table.mu.Unlock()
		e := x.r.Table.table[id]
		return e.run == nil && e.timer == nil
	}
	settled := x.escalated(t, 1)
	if _, err := x.r.Settle(settled.ID, event.Decision{Verdict: "deny", Reason: "no"}); err != nil {
		t.Fatal(err)
	}
	if !released(settled.ID) {
		t.Fatal("settled entry still holds its run")
	}
	expired := x.escalated(t, 1)
	x.r.ExpireAll(ReasonPaused)
	if !released(expired.ID) {
		t.Fatal("expired entry still holds its run")
	}
}

func TestExpireAll(t *testing.T) {
	x := startRun(t, escalateAll, nil)
	a := x.escalated(t, 1)
	b := x.escalated(t, 2)
	if a.ID == b.ID {
		t.Fatalf("ids collide: %s", a.ID)
	}
	x.r.ExpireAll(ReasonPaused)
	x.r.ExpireAll(ReasonStopping)
	d := x.f.decisions()
	if len(d) != 2 || d[0].Reason != ReasonPaused || d[1].Reason != ReasonPaused {
		t.Fatalf("engine got %+v", d)
	}
	if rows := x.rows(t, "expired"); len(rows) != 2 {
		t.Fatalf("expired rows = %v", rows)
	}
	for _, id := range []string{a.ID, b.ID} {
		if l, _ := x.r.Lookup(id); l.State != EscExpired || l.SettleReason != ReasonPaused {
			t.Fatalf("%s = %+v", id, l)
		}
	}
	if len(x.r.Pending()) != 0 {
		t.Fatal("pending after ExpireAll")
	}
}

func TestRunInterruptExpiresFirst(t *testing.T) {
	x := startRun(t, escalateAll, nil)
	e := x.escalated(t, 1)
	if err := x.r.Interrupt(); err != nil {
		t.Fatal(err)
	}
	if l, _ := x.r.Lookup(e.ID); l.State != EscExpired || l.SettleReason != ReasonInterrupted {
		t.Fatalf("after interrupt = %+v", l)
	}
	x.f.mu.Lock()
	n := x.f.interrupt
	x.f.mu.Unlock()
	if n != 1 {
		t.Fatalf("engine interrupts = %d", n)
	}
}

func TestExpireOnChildExit(t *testing.T) {
	x := startRun(t, escalateAll, nil)
	e := x.escalated(t, 1)
	if err := x.f.Close(); err != nil {
		t.Fatal(err)
	}
	<-x.r.Done()
	l, _ := x.r.Lookup(e.ID)
	if l.State != EscExpired || l.Verdict != "deny" {
		t.Fatalf("after child exit = %+v", l)
	}
	rows := x.rows(t, "expired")
	if len(rows) != 1 || rows[0]["reason"] != ReasonChildGone {
		t.Fatalf("expired rows = %v", rows)
	}
}

func TestFallbackDenyOnRespondError(t *testing.T) {
	allow := policyFunc(func(*event.Request) Outcome { return Outcome{Verdict: "allow_once"} })
	x := startRun(t, allow, func(_ *Run, f *fakeEngine) { f.failRespond = 1 })
	if _, err := x.r.Turn("ask", 2*time.Second); err != nil {
		t.Fatalf("child left waiting: %v", err)
	}
	got := x.f.decisions()
	if len(got) != 2 || got[0].Verdict != "allow_once" || got[1].Verdict != "deny" ||
		got[1].Reason != "supervisor error: respond broke" {
		t.Fatalf("responded = %+v", got)
	}
	rows := x.rows(t, "decision")
	if len(rows) != 2 || rows[0]["source"] != "policy" || rows[1]["source"] != "fallback" || rows[1]["verdict"] != "deny" {
		t.Fatalf("decision rows = %v", rows)
	}
	var logged bool
	for _, ev := range x.r.Events() {
		if ev.Kind == event.KindError && strings.Contains(ev.Text, "respond broke") {
			logged = true
		}
	}
	if !logged {
		t.Fatal("first Respond failure not recorded")
	}
}

func TestFallbackDenyOnSettleError(t *testing.T) {
	x := startRun(t, escalateAll, nil)
	e := x.escalated(t, 1)
	x.f.mu.Lock()
	x.f.failRespond = 1
	x.f.mu.Unlock()
	got, err := x.r.Settle(e.ID, event.Decision{Verdict: "allow_once"})
	if err == nil {
		t.Fatal("failed respond reported success")
	}
	if got.Verdict != "deny" || !strings.HasPrefix(got.SettleReason, "supervisor error: ") {
		t.Fatalf("recorded = %+v, want the fallback deny", got)
	}
	if d := x.f.decisions(); len(d) != 2 || d[1].Verdict != "deny" {
		t.Fatalf("engine got %+v", d)
	}
	rows := x.rows(t, "decision")
	if len(rows) != 1 || rows[0]["source"] != "fallback" || rows[0]["req"] != e.ID {
		t.Fatalf("decision rows = %v", rows)
	}
	_, err = x.r.Settle(e.ID, event.Decision{Verdict: "allow_once"})
	var se *SettledError
	if !errors.As(err, &se) || se.Verdict != "deny" {
		t.Fatalf("second settle err = %v", err)
	}
}

func TestRunPumpNotBlockedByDecision(t *testing.T) {
	release := make(chan struct{})
	slow := policyFunc(func(*event.Request) Outcome {
		<-release
		return Outcome{Verdict: "deny", Reason: "slow"}
	})
	x := startRun(t, slow, nil)
	if err := x.r.Send("ask"); err != nil {
		t.Fatal(err)
	}
	mark := x.r.Mark()
	if _, err := x.r.Turn("later", 2*time.Second); err != nil {
		t.Fatalf("pump blocked by a pending decision: %v", err)
	}
	if got := x.r.TextSince(mark); got != "echo:later" {
		t.Fatalf("text = %q", got)
	}
	close(release)
	eventually(t, "slow decision", func() bool { return len(x.f.decisions()) == 1 })
}

func TestRunPumpNotBlockedByEscalation(t *testing.T) {
	x := startRun(t, escalateAll, nil)
	e := x.escalated(t, 1)
	mark := x.r.Mark()
	if _, err := x.r.Turn("later", 2*time.Second); err != nil {
		t.Fatalf("pump blocked by a pending escalation: %v", err)
	}
	if got := x.r.TextSince(mark); got != "echo:later" {
		t.Fatalf("text = %q", got)
	}
	if l, _ := x.r.Lookup(e.ID); l.State != EscPending {
		t.Fatalf("escalation = %+v", l)
	}
}

func TestRunWaitForTimeoutAndExit(t *testing.T) {
	x := startRun(t, nil, nil)
	_, err := x.r.WaitFor(func(e event.Event) bool { return e.Kind == event.KindRetry }, 50*time.Millisecond)
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("err = %v, want ErrTimeout", err)
	}
	if err := x.r.Shutdown(time.Second); err != nil {
		t.Fatal(err)
	}
	_, err = x.r.WaitFor(func(e event.Event) bool { return e.Kind == event.KindRetry }, time.Second)
	if !errors.Is(err, ErrExited) {
		t.Fatalf("err = %v, want ErrExited", err)
	}
}

func TestRunWaitForSeesExitEvent(t *testing.T) {
	x := startRun(t, nil, nil)
	go func() { _ = x.f.Close() }()
	ev, err := x.r.WaitKind(event.KindExit, 2*time.Second)
	if err != nil || ev.Kind != event.KindExit {
		t.Fatalf("ev=%+v err=%v", ev, err)
	}
}

func TestRunShutdown(t *testing.T) {
	boom := errors.New("exit status 1")
	x := startRun(t, escalateAll, func(_ *Run, f *fakeEngine) { f.closeErr = boom })
	e := x.escalated(t, 1)
	if err := x.r.Shutdown(time.Second); !errors.Is(err, boom) {
		t.Fatalf("shutdown err = %v, want the close error", err)
	}
	if l, _ := x.r.Lookup(e.ID); l.State != EscExpired || l.SettleReason != ReasonStopping {
		t.Fatalf("after shutdown = %+v", l)
	}

	y := startRun(t, nil, nil)
	y.f.setStuck(true)
	err := y.r.Shutdown(20 * time.Millisecond)
	y.f.setStuck(false)
	if err == nil || !strings.Contains(err.Error(), "event stream still open") {
		t.Fatalf("stuck shutdown err = %v", err)
	}
}

func TestSharedTableAcrossRuns(t *testing.T) {
	table := newEscalations()
	share := func(r *Run, _ *fakeEngine) { r.Table = table }
	x := startRun(t, escalateAll, share)
	old := x.escalated(t, 1)
	if err := x.f.Close(); err != nil {
		t.Fatal(err)
	}
	<-x.r.Done()

	y := startRun(t, escalateAll, share)
	if l, ok := y.r.Lookup(old.ID); !ok || l.State != EscExpired {
		t.Fatalf("run 2 lookup of run 1 id = %+v, %v", l, ok)
	}
	_, err := y.r.Settle(old.ID, event.Decision{Verdict: "allow_once"})
	var se *SettledError
	if !errors.As(err, &se) || se.State != EscExpired || !strings.HasPrefix(err.Error(), "expired (at ") {
		t.Fatalf("run 2 settle of run 1 id err = %v", err)
	}

	cur := y.escalated(t, 1)
	if cur.ID == old.ID {
		t.Fatalf("id reused across runs: %s", cur.ID)
	}
	x.r.ExpireAll(ReasonStopping)
	if l, _ := y.r.Lookup(cur.ID); l.State != EscPending {
		t.Fatalf("run 1 ExpireAll touched run 2's entry: %+v", l)
	}
	if p := y.r.Pending(); len(p) != 1 || p[0].ID != cur.ID {
		t.Fatalf("run 2 pending = %+v", p)
	}
	if len(y.f.decisions()) != 0 {
		t.Fatalf("run 2 engine answered by run 1 ExpireAll: %v", y.f.decisions())
	}
	if _, err := y.r.Settle(cur.ID, event.Decision{Verdict: "deny", Reason: "no"}); err != nil {
		t.Fatal(err)
	}
	if d := y.f.decisions(); len(d) != 1 || d[0].Reason != "no" {
		t.Fatalf("run 2 engine got %+v", d)
	}
}

func TestRunEventsDropRawAndEventsSince(t *testing.T) {
	x := startRun(t, nil, nil)
	if _, err := x.r.Turn("one", 2*time.Second); err != nil {
		t.Fatal(err)
	}
	mark := x.r.Mark()
	x.f.emit(event.Event{Kind: event.KindText, Text: "raw", Raw: json.RawMessage(`{"big":"frame"}`)})
	eventually(t, "raw event", func() bool { return x.r.Mark() == mark+1 })
	for _, ev := range x.r.Events() {
		if ev.Raw != nil {
			t.Fatalf("event kept Raw: %+v", ev)
		}
	}
	tail := x.r.EventsSince(mark)
	if len(tail) != 1 || tail[0].Text != "raw" {
		t.Fatalf("EventsSince(mark) = %+v", tail)
	}
	if got := x.r.EventsSince(0); len(got) != mark+1 {
		t.Fatalf("EventsSince(0) = %d events, want %d", len(got), mark+1)
	}
	if got := x.r.EventsSince(mark + 5); len(got) != 0 {
		t.Fatalf("EventsSince past the end = %+v", got)
	}
}

// orderPolicy logs Observe and Decide calls in the order they happen.
type orderPolicy struct {
	mu  sync.Mutex
	log []string
}

func (p *orderPolicy) note(s string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.log = append(p.log, s)
}

func (p *orderPolicy) Observe(ev event.Event) { p.note("observe:" + string(ev.Kind)) }

func (p *orderPolicy) Decide(*event.Request) Outcome {
	p.note("decide")
	return Outcome{Verdict: "deny", Reason: "test"}
}

func (*orderPolicy) Recheck(*event.Request, event.Decision) error { return nil }

func TestObserverSeesEventsBeforeDecide(t *testing.T) {
	p := &orderPolicy{}
	x := startRun(t, p, nil)
	x.f.emit(
		event.Event{Kind: event.KindToolResult, ToolUseID: "t1"},
		event.Event{Kind: event.KindPermission, Req: &event.Request{
			ID: "r1", Engine: "fake", Class: event.ClassPermission, Tool: "Bash",
			Input: []byte(`{"command":"touch x"}`),
		}},
	)
	eventually(t, "decision", func() bool { return len(x.f.decisions()) == 1 })
	p.mu.Lock()
	defer p.mu.Unlock()
	idx := func(s string) int { return slices.Index(p.log, s) }
	if r, perm, d := idx("observe:tool_result"), idx("observe:permission"), idx("decide"); r < 0 || r > perm || perm > d {
		t.Fatalf("call order = %v, want tool_result, permission, decide", p.log)
	}
}

// testVerifier is an approver verifier over a fresh key. Load only parses, so
// the minimum iteration count costs no KDF run.
func testVerifier(t *testing.T) approver.Verifier {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return approver.Verifier{Iterations: approver.MinIterations, Salt: make([]byte, 16), Key: pub}
}

// runApprover runs RunRun in this process over a fake claude child, with the
// approver verifier at path, and returns what start would.
func runApprover(t *testing.T, fx *e2eFx, path string) *e2eSup {
	t.Helper()
	t.Setenv(e2eOutEnv, fx.out)
	req := RunRequest{
		Crew: e2eCrew, Worker: e2eWorker, Engine: "claude", Work: fx.repo, Session: e2eSession,
		Argv: []string{os.Args[0], "-test.run=^TestHelperE2EFakeClaude$", "--"},
	}
	o := RunOptions{
		ApproverPath: func() (string, error) { return path, nil },
		GrantRoots:   func(context.Context) ([]string, error) { return nil, nil },
		Tmux:         &fakeTmux{},
	}
	ctx, cancel := context.WithCancel(t.Context())
	s := &e2eSup{stderr: &e2eBuf{}, done: make(chan struct{})}
	go func() {
		s.code = RunRun(ctx, req, io.Discard, s.stderr, o)
		close(s.done)
	}()
	t.Cleanup(func() {
		cancel()
		<-s.done
	})
	fx.ready(t, s)
	return s
}

func TestRunRunPinsApprover(t *testing.T) {
	fx := newE2E(t)
	path := filepath.Join(t.TempDir(), "crew", "approver")
	v := testVerifier(t)
	if err := approver.Write(path, v, false); err != nil {
		t.Fatal(err)
	}
	s := runApprover(t, fx, path)

	want := approver.Fingerprint(v.Key)
	if got := e2eField(fx.must(t, VerbRequest{Verb: "status"}), "approver"); got != want {
		t.Fatalf("status approver %q, want %q", got, want)
	}
	if err := approver.Write(path, testVerifier(t), true); err != nil {
		t.Fatal(err)
	}
	if got := e2eField(fx.must(t, VerbRequest{Verb: "status"}), "approver"); got != want {
		t.Fatalf("status approver %q after the file was rewritten, want the pinned %q", got, want)
	}
	rows := fx.journal(t, "approver")
	if len(rows) != 1 || rows[0]["fingerprint"] != want {
		t.Fatalf("approver rows %v, want one naming %s", rows, want)
	}
	fx.stop(t, s)
}

func TestRunRunWithoutApprover(t *testing.T) {
	fx := newE2E(t)
	path := filepath.Join(t.TempDir(), "approver")
	s := runApprover(t, fx, path)

	if got := e2eField(fx.must(t, VerbRequest{Verb: "status"}), "approver"); got != "none" {
		t.Fatalf("status approver %q, want none", got)
	}
	rows := fx.journal(t, "approver")
	// The journal scrubs the user name, which a worker TMPDIR path contains, so
	// match the unique tail of the path instead of the whole of it.
	tail := filepath.Join(filepath.Base(filepath.Dir(path)), "approver")
	if len(rows) != 1 || rows[0]["fingerprint"] != "none" || !strings.Contains(rows[0]["why"].(string), tail) {
		t.Fatalf("approver rows %v, want one with fingerprint none naming %s", rows, path)
	}
	if want := "crew: sup run: no approver key ("; !strings.Contains(s.stderr.String(), want) ||
		!strings.Contains(s.stderr.String(), "); allows need a take-over\n") {
		t.Fatalf("stderr %q lacks the no-approver note", s.stderr.String())
	}
	fx.stop(t, s)
}

func TestPrintReplyApprover(t *testing.T) {
	for _, tt := range []struct {
		name, verb, want string
		r                Reply
	}{
		{"status pinned", "status", "approver: abc\n", Reply{Approver: "abc"}},
		{"status none", "status", "approver: none\n", Reply{}},
		{"show pinned", "show", "approver: abc\n", Reply{Show: &Show{Approver: "abc"}}},
		{"show none", "show", "approver: none\n", Reply{Show: &Show{}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var b strings.Builder
			printReply(&b, tt.verb, tt.r)
			if !strings.Contains(b.String(), tt.want) {
				t.Fatalf("printReply = %q, want %q", b.String(), tt.want)
			}
		})
	}
}
