package pi

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/sup/event"
)

func TestMain(m *testing.M) {
	switch os.Getenv("CREW_PI_FAKE") {
	case "1":
		fakeChild()
		return
	case "exit3":
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(3)
	case "bigerr":
		_, _ = os.Stderr.WriteString(strings.Repeat("x", 9<<20) + "\nafter-long-line\n")
		fmt.Println(`{"type":"agent_start"}`)
		return
	}
	os.Exit(m.Run())
}

// fakeChild speaks just enough pi RPC for the round-trip test.
func fakeChild() {
	out := json.NewEncoder(os.Stdout)
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	read := func() map[string]any {
		if !sc.Scan() {
			os.Exit(0)
		}
		var m map[string]any
		_ = json.Unmarshal(sc.Bytes(), &m)
		return m
	}
	for {
		m := read()
		switch m["type"] {
		case "get_state":
			_ = out.Encode(map[string]any{"type": "response", "command": "get_state", "success": true, "data": map[string]any{"sessionId": "fake-sess"}})
		case "prompt":
			_ = out.Encode(map[string]any{"type": "agent_start"})
			_ = out.Encode(map[string]any{"type": "extension_ui_request", "id": "p1", "method": "select",
				"title":   `hsup-permission {"tool":"bash","input":{"command":"touch x"},"cwd":"/w"}`,
				"options": []string{"allow", "deny"}})
			r := read()
			text := fmt.Sprint(r["value"])
			if r["value"] == "deny" {
				_ = out.Encode(map[string]any{"type": "extension_ui_request", "id": "p2", "method": "input", "title": "hsup-deny-reason"})
				text += ":" + fmt.Sprint(read()["value"])
			}
			_ = out.Encode(map[string]any{"type": "message_end", "message": map[string]any{"role": "assistant", "content": []map[string]any{{"type": "text", "text": text}}}})
			_ = out.Encode(map[string]any{"type": "agent_settled", "aborted": false})
		case "steer":
			// A non-gate confirm: the supervisor must cancel it and report it.
			_ = out.Encode(map[string]any{"type": "extension_ui_request", "id": "c1", "method": "confirm", "title": "Sure?"})
			r := read()
			_ = out.Encode(map[string]any{"type": "message_end", "message": map[string]any{"role": "assistant", "content": []map[string]any{{"type": "text", "text": fmt.Sprint("cancelled=", r["cancelled"])}}}})
			_ = out.Encode(map[string]any{"type": "agent_settled", "aborted": false})
		}
	}
}

func decodeFile(t *testing.T, name string) []event.Event {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var d decoder
	var evs []event.Event
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		evs = append(evs, d.decode(sc.Bytes(), time.Unix(0, 0)).events...)
	}
	return evs
}

func kinds(evs []event.Event) []event.Kind {
	var k []event.Kind
	for _, e := range evs {
		k = append(k, e.Kind)
	}
	return k
}

func TestDecodeRun(t *testing.T) {
	evs := decodeFile(t, "run.jsonl")
	want := []event.Kind{event.KindInit, event.KindTurnStart, event.KindText, event.KindToolStart, event.KindToolResult, event.KindTurnEnd}
	if !reflect.DeepEqual(kinds(evs), want) {
		t.Fatalf("kinds = %v, want %v", kinds(evs), want)
	}
	if evs[0].SessionID != "sess-1" {
		t.Errorf("session id = %q", evs[0].SessionID)
	}
	if evs[2].Text != "Hello" {
		t.Errorf("text = %q", evs[2].Text)
	}
	if evs[3].Detail.Kind != "bash" || evs[3].Detail.Command != "ls -la" || evs[3].ToolUseID != "c1" {
		t.Errorf("tool start = %+v", evs[3])
	}
	if evs[4].Text != "out" || evs[4].IsError {
		t.Errorf("tool result = %+v", evs[4])
	}
}

func TestDecodePermissions(t *testing.T) {
	evs := decodeFile(t, "permission.jsonl")
	// u2 (deny reason) and u3 (notify) are not surfaced.
	want := []event.Kind{event.KindPermission, event.KindPermission, event.KindPermission, event.KindUnknownRequest}
	if !reflect.DeepEqual(kinds(evs), want) {
		t.Fatalf("kinds = %v, want %v", kinds(evs), want)
	}
	perm, ask, plan, other := evs[0], evs[1], evs[2], evs[3]
	if perm.Req.ID != "u1" || perm.Req.Class != event.ClassPermission || perm.Detail.Kind != "bash" || perm.Detail.Command != "touch x" || perm.Tool != "bash" {
		t.Errorf("permission = %+v", perm)
	}
	if string(perm.Req.Input) != `{"command":"touch x"}` {
		t.Errorf("input = %s", perm.Req.Input)
	}
	if ask.Req.Class != event.ClassQuestion || ask.Detail.Kind != "ask" || !reflect.DeepEqual(ask.Detail.Options, []string{"red", "blue"}) {
		t.Errorf("ask = %+v", ask)
	}
	if plan.Req.Class != event.ClassPlan || plan.Detail.Kind != "plan" || len(plan.Detail.Options) != 3 {
		t.Errorf("plan = %+v", plan)
	}
	if other.Req != nil || other.Tool != "confirm" {
		t.Errorf("other = %+v", other)
	}
}

func TestDecodeErrors(t *testing.T) {
	evs := decodeFile(t, "error.jsonl")
	want := []event.Kind{event.KindRetry, event.KindError, event.KindError, event.KindError}
	if !reflect.DeepEqual(kinds(evs), want) {
		t.Fatalf("kinds = %v", kinds(evs))
	}
	if evs[0].Text != "529 overloaded" || evs[1].Text != "529 overloaded" || evs[2].Text != "boom" {
		t.Errorf("texts = %q %q %q", evs[0].Text, evs[1].Text, evs[2].Text)
	}
	if !strings.Contains(evs[3].Text, "bad") {
		t.Errorf("response error = %q", evs[3].Text)
	}
}

func TestNonSelectGateTitleIsUnknown(t *testing.T) {
	evs := decodeLines(t, `{"type":"extension_ui_request","id":"x","method":"input","title":"hsup-permission {}"}`)
	if !reflect.DeepEqual(kinds(evs), []event.Kind{event.KindUnknownRequest}) {
		t.Fatalf("kinds = %v", kinds(evs))
	}
}

func TestPlanSelectMapsDecisions(t *testing.T) {
	evs := decodeFile(t, "permission.jsonl")
	plan := evs[2].Req
	if plan.Class != event.ClassPlan {
		t.Fatalf("class = %q", plan.Class)
	}
	cases := []struct {
		name string
		d    event.Decision
		want string
	}{
		{"allow_once approves", event.Decision{Verdict: "allow_once"}, "Execute the plan (track progress)"},
		{"deny stays", event.Decision{Verdict: "deny"}, "Stay in plan mode"},
		{"answer maps as deny", event.Decision{Verdict: "answer", Answers: map[string]string{"option": "Execute the plan (track progress)"}}, "Stay in plan mode"},
		{"allow_session maps as deny", event.Decision{Verdict: "allow_session"}, "Stay in plan mode"},
	}
	for _, c := range cases {
		if got := responseFields(plan, c.d); !reflect.DeepEqual(got, map[string]any{"value": c.want}) {
			t.Errorf("%s: got %v want %q", c.name, got, c.want)
		}
	}
}

func TestDecodeGatePermission(t *testing.T) {
	evs := decodeFile(t, "gate-permission.jsonl")
	if len(evs) != 2 {
		t.Fatalf("got %d events, want 2", len(evs))
	}
	w := evs[0]
	if w.Tool != "write" || w.Detail.Kind != "write" || w.Detail.Path != "/x/y" || string(w.Req.Input) != `{"path":"/x/y","content":"z"}` {
		t.Errorf("write = %+v input %s", w, w.Req.Input)
	}
	// The gate's claimed classification is ignored.
	c := evs[1]
	if c.Tool != "write" || c.Detail.Kind != "write" || c.Detail.Path != "/x/real" {
		t.Errorf("claimed = %+v", c)
	}
}

func TestRespondFields(t *testing.T) {
	bash := &event.Request{ID: "x", Class: event.ClassPermission, Detail: event.Detail{Kind: "bash"}}
	ask := &event.Request{ID: "x", Class: event.ClassQuestion, Detail: event.Detail{Kind: "ask"}}
	cases := []struct {
		name string
		r    *event.Request
		d    event.Decision
		want map[string]any
	}{
		{"allow_once", bash, event.Decision{Verdict: "allow_once"}, map[string]any{"value": "allow"}},
		{"allow_session", bash, event.Decision{Verdict: "allow_session"}, map[string]any{"value": "allow"}},
		{"unknown verdict", bash, event.Decision{Verdict: "answer"}, map[string]any{"cancelled": true}},
		{"deny", bash, event.Decision{Verdict: "deny", Reason: "no"}, map[string]any{"value": "deny"}},
		{"ask", ask, event.Decision{Verdict: "answer", Answers: map[string]string{"Pick": "red"}}, map[string]any{"value": "red"}},
		{"ask unanswered", ask, event.Decision{Verdict: "deny"}, map[string]any{"cancelled": true}},
	}
	for _, c := range cases {
		if got := responseFields(c.r, c.d); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

func TestSendPromptVsSteer(t *testing.T) {
	var buf strings.Builder
	eng, err := New(event.Options{Argv: []string{"unused"}})
	if err != nil {
		t.Fatal(err)
	}
	e := eng.(*engine)
	e.stdin = nopCloser{&buf}
	if err := e.Send("one"); err != nil {
		t.Fatal(err)
	}
	e.handle([]byte(`{"type":"agent_start"}`))
	if err := e.Send("two"); err != nil {
		t.Fatal(err)
	}
	e.handle([]byte(`{"type":"agent_settled","aborted":false}`))
	if err := e.Send("three"); err != nil {
		t.Fatal(err)
	}
	var types []string
	for _, l := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		var m map[string]any
		_ = json.Unmarshal([]byte(l), &m)
		if m["type"] != "get_state" {
			types = append(types, fmt.Sprint(m["type"], ":", m["message"]))
		}
	}
	if want := []string{"prompt:one", "steer:two", "prompt:three"}; !reflect.DeepEqual(types, want) {
		t.Fatalf("got %v want %v", types, want)
	}
}

type nopCloser struct{ *strings.Builder }

func (nopCloser) Close() error { return nil }

func TestArgs(t *testing.T) {
	got, err := Args(event.Options{Argv: []string{"pi", "--model", "m"}, SessionID: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"pi", "--model", "m", "--mode", "rpc", "--session-id", "s1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v want %v", got, want)
	}
	got, err = Args(event.Options{Argv: []string{"pi"}, SessionID: "s1", Resume: true, GatePath: "/g/gate.ts"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"pi", "--mode", "rpc", "--session-id", "s1", "-e", "/g/gate.ts"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v want %v", got, want)
	}
	if _, err := Args(event.Options{}); err == nil {
		t.Error("empty Argv accepted")
	}
}

func TestArgsRefusesOwnedFlags(t *testing.T) {
	for _, f := range []string{"--mode", "--session-id", "--session", "--continue", "-c", "--resume", "-r"} {
		for _, argv := range [][]string{{"pi", f, "x"}, {"pi", f + "=x"}} {
			if _, err := Args(event.Options{Argv: argv, SessionID: "s"}); !errors.Is(err, event.ErrOwnedFlag) {
				t.Errorf("%v: err = %v, want ErrOwnedFlag", argv, err)
			}
			if _, err := New(event.Options{Argv: argv, SessionID: "s"}); !errors.Is(err, event.ErrOwnedFlag) {
				t.Errorf("New %v: err = %v, want ErrOwnedFlag", argv, err)
			}
		}
	}
}

type frameRec struct {
	mu    sync.Mutex
	dirs  []string
	notes []map[string]string
}

func (f *frameRec) Log(dir string, frame json.RawMessage) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dirs = append(f.dirs, dir)
	if dir == "note" {
		var m map[string]string
		_ = json.Unmarshal(frame, &m)
		f.notes = append(f.notes, m)
	}
}

func (f *frameRec) noted() []map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]string(nil), f.notes...)
}

func fakeOptions(t *testing.T) event.Options {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return event.Options{Argv: []string{exe}, Work: t.TempDir(), Env: []string{"CREW_PI_FAKE=1"}}
}

func TestFakeChildRoundTrip(t *testing.T) {
	for _, verdict := range []event.Verdict{"allow_once", "deny"} {
		t.Run(string(verdict), func(t *testing.T) {
			opts := fakeOptions(t)
			rec := &frameRec{}
			opts.Frames = rec
			eng, err := New(opts)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if err := eng.Start(ctx); err != nil {
				t.Fatal(err)
			}
			if eng.Pid() <= 0 {
				t.Errorf("pid = %d", eng.Pid())
			}
			sent := false
			var final string
			for ev := range eng.Events() {
				switch ev.Kind {
				case event.KindInit:
					if eng.SessionID() != "fake-sess" {
						t.Errorf("session = %q", eng.SessionID())
					}
					if !sent {
						sent = true
						if err := eng.Send("go"); err != nil {
							t.Fatal(err)
						}
					}
				case event.KindPermission:
					if err := eng.Respond(ev.Req, event.Decision{Verdict: verdict, Reason: "because"}); err != nil {
						t.Fatal(err)
					}
				case event.KindText:
					final = ev.Text
				case event.KindTurnEnd:
					if err := eng.Close(); err != nil {
						t.Fatal(err)
					}
				case event.KindTurnStart, event.KindToolStart, event.KindToolResult, event.KindRetry, event.KindError, event.KindExit, event.KindUnknownRequest, event.KindBlocked:
				}
			}
			want := "allow"
			if verdict == "deny" {
				want = "deny:because"
			}
			if final != want {
				t.Errorf("final text = %q, want %q", final, want)
			}
			if err := eng.Wait(); err != nil {
				t.Errorf("wait: %v", err)
			}
			rec.mu.Lock()
			defer rec.mu.Unlock()
			if !contains(rec.dirs, "in") || !contains(rec.dirs, "out") {
				t.Errorf("frame dirs = %v", rec.dirs)
			}
		})
	}
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

func TestNonGateRequestCancelled(t *testing.T) {
	eng, err := New(fakeOptions(t))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	var unknown bool
	var final string
	for ev := range eng.Events() {
		switch ev.Kind {
		case event.KindInit:
			// The fake child answers "steer" with a non-gate confirm.
			if err := eng.(*engine).write(map[string]any{"type": "steer", "message": "x"}); err != nil {
				t.Fatal(err)
			}
		case event.KindUnknownRequest:
			unknown = true
		case event.KindText:
			final = ev.Text
		case event.KindTurnEnd:
			if err := eng.Close(); err != nil {
				t.Fatal(err)
			}
		case event.KindPermission:
			t.Errorf("non-gate request surfaced as permission: %+v", ev)
		case event.KindTurnStart, event.KindToolStart, event.KindToolResult, event.KindRetry, event.KindError, event.KindExit, event.KindBlocked:
		}
	}
	if !unknown || final != "cancelled=true" {
		t.Errorf("unknown=%v final=%q", unknown, final)
	}
}

func decodeLines(t *testing.T, lines ...string) []event.Event {
	t.Helper()
	var d decoder
	var evs []event.Event
	for _, l := range lines {
		evs = append(evs, d.decode([]byte(l), time.Unix(0, 0)).events...)
	}
	return evs
}

func lastTurnEnd(t *testing.T, evs []event.Event) event.Event {
	t.Helper()
	if len(evs) == 0 || evs[len(evs)-1].Kind != event.KindTurnEnd {
		t.Fatalf("last event is not turn_end: %v", kinds(evs))
	}
	return evs[len(evs)-1]
}

func TestTurnEndError(t *testing.T) {
	start := `{"type":"agent_start"}`
	settled := `{"type":"agent_settled","aborted":false}`
	errEnd := `{"type":"message_end","message":{"role":"assistant","stopReason":"error","errorMessage":"429 rate limited","content":[]}}`
	retryFail := `{"type":"auto_retry_end","success":false,"finalError":"gave up"}`
	abortEnd := `{"type":"message_end","message":{"role":"assistant","stopReason":"aborted","content":[]}}`

	if te := lastTurnEnd(t, decodeLines(t, start, errEnd, settled)); !te.IsError || te.Text != "429 rate limited" || te.Fault == nil || !te.Fault.Act || te.Fault.Text != "429 rate limited" {
		t.Errorf("error run = %+v", te)
	}
	retryEvs := decodeLines(t, start, retryFail, settled)
	if te := lastTurnEnd(t, retryEvs); !te.IsError || te.Text != "gave up" || te.Fault == nil || !te.Fault.Act || te.Fault.Text != "gave up" {
		t.Errorf("retry-failed run = %+v", te)
	}
	var sawRetryErr bool
	for _, e := range retryEvs {
		if e.Kind != event.KindError {
			continue
		}
		sawRetryErr = true
		if e.Fault != nil {
			t.Errorf("auto_retry_end KindError fault = %+v", e.Fault)
		}
	}
	if !sawRetryErr {
		t.Error("auto_retry_end emitted no KindError")
	}
	if te := lastTurnEnd(t, decodeLines(t, start, abortEnd, `{"type":"agent_settled","aborted":true}`)); !te.IsError || te.Text != "aborted" || te.Fault != nil {
		t.Errorf("aborted run = %+v", te)
	}
	if te := lastTurnEnd(t, decodeLines(t, start, `{"type":"agent_settled","aborted":true}`)); !te.IsError || te.Fault != nil {
		t.Errorf("aborted flag only = %+v", te)
	}
	if te := lastTurnEnd(t, decodeLines(t, start, settled)); te.IsError || te.Text != "" || te.Fault != nil {
		t.Errorf("clean run = %+v", te)
	}
	// The error clears on the next agent_start.
	evs := decodeLines(t, start, errEnd, settled, start, settled)
	if te := lastTurnEnd(t, evs); te.IsError || te.Fault != nil {
		t.Errorf("run after error = %+v", te)
	}
}

// A cancelled start ctx closes stdin; a child that exits 0 on EOF must
// not surface the cancellation as a Wait error.
func TestCancelReturnsCleanExit(t *testing.T) {
	eng, err := New(fakeOptions(t))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	cancel()
	waited := make(chan error, 1)
	go func() { waited <- eng.Wait() }()
	select {
	case err := <-waited:
		if err != nil {
			t.Fatalf("Wait = %v, want nil", err)
		}
	case <-time.After(graceWait / 2):
		t.Fatal("child still running after ctx cancel")
	}
}

func startFake(t *testing.T, mode string, setup ...func(*event.Options)) event.Engine {
	t.Helper()
	opts := fakeOptions(t)
	opts.Env = []string{"CREW_PI_FAKE=" + mode}
	for _, f := range setup {
		f(&opts)
	}
	eng, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Kill(); _ = eng.Wait() })
	return eng
}

// A descendant of the engine must not reach its control channel by reopening
// the engine's stdio through /proc.
func TestStdioNotReopenable(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("needs /proc")
	}
	eng := startFake(t, "1")
	for fd, flag := range map[int]int{0: os.O_WRONLY, 1: os.O_RDONLY} {
		p := fmt.Sprintf("/proc/%d/fd/%d", eng.Pid(), fd)
		if f, err := os.OpenFile(p, flag, 0); err == nil {
			_ = f.Close()
			t.Errorf("reopened %s", p)
		}
	}
}

func TestCloseReturnsChildExitError(t *testing.T) {
	eng := startFake(t, "exit3")
	closed := make(chan error, 1)
	go func() { closed <- eng.Close() }()
	select {
	case err := <-closed:
		if err == nil || err.Error() != "exit status 3" {
			t.Fatalf("Close = %v, want exit status 3", err)
		}
	case <-time.After(graceWait / 2):
		t.Fatal("Close did not return after the child exited")
	}
}

func TestLongStderrLineDoesNotWedge(t *testing.T) {
	rec := &frameRec{}
	eng := startFake(t, "bigerr", func(o *event.Options) { o.Frames = rec })
	var turnStart bool
	timeout := time.After(20 * time.Second)
	for {
		select {
		case ev, ok := <-eng.Events():
			if !ok {
				if !turnStart {
					t.Error("stdout frame after the long stderr line never arrived")
				}
				var stderr []string
				for _, n := range rec.noted() {
					if s, ok := n["stderr"]; ok {
						stderr = append(stderr, s)
					}
				}
				if len(stderr) != 2 || !strings.HasSuffix(stderr[0], "[clipped]") || stderr[1] != "after-long-line" {
					t.Errorf("stderr notes %d, want the clipped line then after-long-line", len(stderr))
				}
				return
			}
			turnStart = turnStart || ev.Kind == event.KindTurnStart
		case <-timeout:
			t.Fatal("child wedged writing a long stderr line")
		}
	}
}
