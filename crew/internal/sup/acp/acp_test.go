package acp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/sup/event"
)

func TestMain(m *testing.M) {
	if s := os.Getenv("CREW_ACP_FAKE"); s != "" {
		fakeAgent(s)
		return
	}
	os.Exit(m.Run())
}

const waitLimit = 20 * time.Second

var grokMeta = map[string]any{"yoloMode": false, "autoMode": false}

// testFlavor runs this test binary as the fake agent for scenario. Name is
// grok so kind agreement reads the real grok tool map.
func testFlavor(t *testing.T, scenario string) (Flavor, string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), "fake.jsonl")
	return Flavor{
		Name: "grok",
		Args: func(event.Options) ([]string, error) { return []string{exe}, nil },
		Env: func(environ, extra []string) []string {
			// The race runtime otherwise sleeps a second before the fake exits.
			return event.ChildEnv(environ, append(extra, "CREW_ACP_FAKE="+scenario, "CREW_ACP_FAKE_LOG="+log, "GORACE=atexit_sleep_ms=0"))
		},
		Meta: grokMeta,
		ToolName: func(tc ToolCall) string {
			var m struct {
				Tool struct {
					Name string `json:"name"`
				} `json:"x.ai/tool"`
			}
			_ = json.Unmarshal(tc.Meta, &m)
			return m.Tool.Name
		},
	}, log
}

func testOptions(t *testing.T) event.Options {
	t.Helper()
	work, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return event.Options{Argv: []string{"fake"}, Work: work}
}

// start starts scenario's fake and returns the engine, its options and the
// fake's frame log path.
func start(t *testing.T, scenario string, setup ...func(*Flavor, *event.Options)) (event.Engine, event.Options, string) {
	t.Helper()
	f, log := testFlavor(t, scenario)
	o := testOptions(t)
	for _, s := range setup {
		s(&f, &o)
	}
	eng, err := New(f, o)
	if err != nil {
		t.Fatal(err)
	}
	// Start's ctx bounds the child's life, so it outlives the test body.
	if err := eng.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Kill(); _ = eng.Wait() })
	return eng, o, log
}

// next returns the next event, failing the test after waitLimit.
func next(t *testing.T, eng event.Engine) event.Event {
	t.Helper()
	select {
	case ev, ok := <-eng.Events():
		if !ok {
			t.Fatal("events closed")
		}
		return ev
	case <-time.After(waitLimit):
		t.Fatal("no event")
	}
	return event.Event{}
}

// until returns the first event of kind k, collecting the ones before it.
func until(t *testing.T, eng event.Engine, k event.Kind) (event.Event, []event.Event) {
	t.Helper()
	var skipped []event.Event
	for {
		ev := next(t, eng)
		if ev.Kind == k {
			return ev, skipped
		}
		skipped = append(skipped, ev)
	}
}

// finish closes the engine and drains its events; after it the fake has
// exited, so its log is complete.
func finish(t *testing.T, eng event.Engine) []event.Event {
	t.Helper()
	closed := make(chan error, 1)
	go func() { closed <- eng.Close() }()
	var rest []event.Event
	for {
		select {
		case ev, ok := <-eng.Events():
			if !ok {
				if err := <-closed; err != nil {
					t.Errorf("Close = %v", err)
				}
				return rest
			}
			rest = append(rest, ev)
		case <-time.After(waitLimit):
			t.Fatal("engine did not exit")
		}
	}
}

type logged struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

func readLog(t *testing.T, path string) []logged {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var out []logged
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var l logged
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			t.Fatalf("log line %q: %v", sc.Text(), err)
		}
		out = append(out, l)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func methods(ls []logged) []string {
	var out []string
	for _, l := range ls {
		out = append(out, l.Method)
	}
	return out
}

func byMethod(ls []logged, method string) []logged {
	var out []logged
	for _, l := range ls {
		if l.Method == method {
			out = append(out, l)
		}
	}
	return out
}

// responses returns the client's answers to the fake's request id.
func responses(ls []logged, id string) []logged {
	var out []logged
	for _, l := range ls {
		if l.Method == "" && string(l.ID) == id {
			out = append(out, l)
		}
	}
	return out
}

func jsonEq(t *testing.T, got json.RawMessage, want string) {
	t.Helper()
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatalf("decode %s: %v", got, err)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(g, w) {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestBasicTurn(t *testing.T) {
	eng, o, log := start(t, "basic")
	if eng.SessionID() != "s-1" {
		t.Errorf("SessionID = %q", eng.SessionID())
	}
	if err := eng.Send("hi"); err != nil {
		t.Fatal(err)
	}
	_, evs := until(t, eng, event.KindTurnEnd)
	evs = append(evs, event.Event{Kind: event.KindTurnEnd})
	var kinds []event.Kind
	for _, ev := range evs {
		kinds = append(kinds, ev.Kind)
	}
	want := []event.Kind{event.KindInit, event.KindTurnStart, event.KindText, event.KindToolStart, event.KindToolResult, event.KindTurnEnd}
	if !reflect.DeepEqual(kinds, want) {
		t.Fatalf("kinds = %v, want %v", kinds, want)
	}
	if evs[0].SessionID != "s-1" {
		t.Errorf("init = %+v", evs[0])
	}
	if evs[2].Text != "hello world" {
		t.Errorf("text = %q", evs[2].Text)
	}
	if ts := evs[3]; ts.Tool != "run_terminal_command" || ts.Detail.Kind != "bash" || ts.Detail.Command != "ls" || ts.ToolUseID != "t1" {
		t.Errorf("tool start = %+v", ts)
	}
	if tr := evs[4]; tr.IsError || tr.ToolUseID != "t1" {
		t.Errorf("tool result = %+v", tr)
	}
	finish(t, eng)

	ls := readLog(t, log)
	if got := methods(ls); !reflect.DeepEqual(got, []string{"initialize", "session/new", "session/prompt"}) {
		t.Fatalf("methods = %v", got)
	}
	var init struct {
		ProtocolVersion    int             `json:"protocolVersion"`
		ClientCapabilities json.RawMessage `json:"clientCapabilities"`
	}
	if err := json.Unmarshal(ls[0].Params, &init); err != nil {
		t.Fatal(err)
	}
	if init.ProtocolVersion != 1 {
		t.Errorf("protocolVersion = %d", init.ProtocolVersion)
	}
	jsonEq(t, init.ClientCapabilities, `{"fs":{"readTextFile":false,"writeTextFile":false},"terminal":false}`)
	var sn struct {
		Cwd  string          `json:"cwd"`
		Meta json.RawMessage `json:"_meta"`
	}
	if err := json.Unmarshal(ls[1].Params, &sn); err != nil {
		t.Fatal(err)
	}
	if sn.Cwd != o.Work {
		t.Errorf("cwd = %q, want %q", sn.Cwd, o.Work)
	}
	jsonEq(t, sn.Meta, `{"yoloMode":false,"autoMode":false}`)
	var sp struct {
		SessionID string          `json:"sessionId"`
		Prompt    json.RawMessage `json:"prompt"`
	}
	if err := json.Unmarshal(ls[2].Params, &sp); err != nil {
		t.Fatal(err)
	}
	if sp.SessionID != "s-1" {
		t.Errorf("prompt session = %q", sp.SessionID)
	}
	jsonEq(t, sp.Prompt, `[{"type":"text","text":"hi"}]`)
}

func TestResumeKeepsRequestedID(t *testing.T) {
	eng, _, log := start(t, "resume", func(_ *Flavor, o *event.Options) {
		o.Resume, o.SessionID = true, "s-9"
	})
	if eng.SessionID() != "s-9" {
		t.Errorf("SessionID = %q", eng.SessionID())
	}
	if ev := next(t, eng); ev.Kind != event.KindInit || ev.SessionID != "s-9" {
		t.Errorf("init = %+v", ev)
	}
	finish(t, eng)
	rs := byMethod(readLog(t, log), "session/resume")
	if len(rs) != 1 {
		t.Fatalf("session/resume frames = %d", len(rs))
	}
	var p struct {
		SessionID string          `json:"sessionId"`
		Meta      json.RawMessage `json:"_meta"`
	}
	if err := json.Unmarshal(rs[0].Params, &p); err != nil {
		t.Fatal(err)
	}
	if p.SessionID != "s-9" {
		t.Errorf("resume sessionId = %q", p.SessionID)
	}
	jsonEq(t, p.Meta, `{"yoloMode":false,"autoMode":false}`)
}

func TestStartErrorsKillChild(t *testing.T) {
	for _, scenario := range []string{"badversion", "initerr", "newerr", "silent", "configerr"} {
		t.Run(scenario, func(t *testing.T) {
			if scenario == "silent" {
				prev := handshake
				handshake = 300 * time.Millisecond
				t.Cleanup(func() { handshake = prev })
			}
			f, _ := testFlavor(t, scenario)
			f.Config = func(event.Options) ([][2]string, error) { return [][2]string{{"model", "m1"}}, nil }
			eng, err := New(f, testOptions(t))
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), waitLimit)
			defer cancel()
			if err := eng.Start(ctx); err == nil {
				t.Fatal("Start succeeded")
			}
			waited := make(chan struct{})
			go func() { _ = eng.Wait(); close(waited) }()
			select {
			case <-waited:
			case <-time.After(waitLimit):
				t.Fatal("child still running after a failed Start")
			}
		})
	}
}

func TestConfigOptionsInOrder(t *testing.T) {
	eng, _, log := start(t, "config", func(f *Flavor, _ *event.Options) {
		f.Config = func(event.Options) ([][2]string, error) {
			return [][2]string{{"model", "m1"}, {"reasoning_effort", "low"}}, nil
		}
	})
	ls := readLog(t, log)
	if got := methods(ls); !reflect.DeepEqual(got, []string{"initialize", "session/new", "session/set_config_option", "session/set_config_option"}) {
		t.Fatalf("methods before Start returned = %v", got)
	}
	jsonEq(t, ls[2].Params, `{"sessionId":"s-1","configId":"model","value":"m1"}`)
	jsonEq(t, ls[3].Params, `{"sessionId":"s-1","configId":"reasoning_effort","value":"low"}`)
	finish(t, eng)
}

// permissionRun starts scenario, sends a prompt and returns the permission
// event.
func permissionRun(t *testing.T, scenario string) (event.Engine, event.Options, string, event.Event) {
	t.Helper()
	eng, o, log := start(t, scenario)
	if err := eng.Send("go"); err != nil {
		t.Fatal(err)
	}
	ev, _ := until(t, eng, event.KindPermission)
	return eng, o, log, ev
}

func TestPermissionEvent(t *testing.T) {
	eng, o, _, ev := permissionRun(t, "permission")
	r := ev.Req
	if r == nil {
		t.Fatal("no Req")
	}
	if r.ID != "0" || r.Engine != "grok" || r.Tool != "write" || r.Class != event.ClassPermission {
		t.Errorf("req = %+v", r)
	}
	if r.Detail.Kind != "write" || r.Detail.Path != o.Work+"/a.txt" || !reflect.DeepEqual(ev.Detail, r.Detail) {
		t.Errorf("detail = %+v", r.Detail)
	}
	jsonEq(t, r.Input, `{"file_path":"`+o.Work+`/a.txt","content":"x"}`)
	if err := eng.Respond(r, event.Decision{Verdict: "allow_once"}); err != nil {
		t.Fatal(err)
	}
	until(t, eng, event.KindTurnEnd)
	finish(t, eng)
}

func TestPermissionOptionSelection(t *testing.T) {
	cases := []struct {
		scenario, id string
		d            event.Decision
		want         string
	}{
		{"permission", "0", event.Decision{Verdict: "allow_session"}, `{"outcome":"selected","optionId":"allow-once"}`},
		{"permission", "0", event.Decision{Verdict: "allow_once"}, `{"outcome":"selected","optionId":"allow-once"}`},
		{"permission", "0", event.Decision{Verdict: "deny", Reason: "nope"}, `{"outcome":"selected","optionId":"reject-once"}`},
		{"permission", "0", event.Decision{Verdict: "deny", Reason: event.ReasonInterrupted}, `{"outcome":"cancelled"}`},
		{"permission", "0", event.Decision{Verdict: "deny", Reason: event.ReasonStopping}, `{"outcome":"cancelled"}`},
		{"noallow", "0", event.Decision{Verdict: "allow_once"}, `{"outcome":"cancelled"}`},
		{"stringid", `"jetski-acp-front:2"`, event.Decision{Verdict: "allow_once"}, `{"outcome":"selected","optionId":"allow-once"}`},
	}
	for _, c := range cases {
		t.Run(c.scenario+"/"+string(c.d.Verdict)+"/"+c.d.Reason, func(t *testing.T) {
			eng, _, log, ev := permissionRun(t, c.scenario)
			if ev.Req.ID != c.id {
				t.Errorf("Req.ID = %s, want %s", ev.Req.ID, c.id)
			}
			if err := eng.Respond(ev.Req, c.d); err != nil {
				t.Fatal(err)
			}
			if err := eng.Respond(ev.Req, event.Decision{Verdict: "allow_once"}); err != nil {
				t.Errorf("second Respond = %v, want nil", err)
			}
			until(t, eng, event.KindTurnEnd)
			finish(t, eng)
			rs := responses(readLog(t, log), c.id)
			if len(rs) != 1 {
				t.Fatalf("responses to %s = %d, want 1", c.id, len(rs))
			}
			jsonEq(t, rs[0].Result, `{"outcome":`+c.want+`}`)
		})
	}
}

func TestPermissionKindMismatchDropsTool(t *testing.T) {
	eng, _, _, ev := permissionRun(t, "kindmismatch")
	if ev.Req.Tool != "" {
		t.Errorf("Req.Tool = %q, want empty", ev.Req.Tool)
	}
	if err := eng.Respond(ev.Req, event.Decision{Verdict: "deny"}); err != nil {
		t.Fatal(err)
	}
	until(t, eng, event.KindTurnEnd)
	finish(t, eng)
}

func TestPermissionFallbackName(t *testing.T) {
	eng, _, _, ev := permissionRun(t, "fallbackname")
	if ev.Req.Tool != "Delete" {
		t.Errorf("Req.Tool = %q, want Delete", ev.Req.Tool)
	}
	if err := eng.Respond(ev.Req, event.Decision{Verdict: "deny"}); err != nil {
		t.Fatal(err)
	}
	until(t, eng, event.KindTurnEnd)
	finish(t, eng)
}

func TestInterruptCancelsPending(t *testing.T) {
	eng, _, log, ev := permissionRun(t, "cancel")
	if err := eng.Interrupt(); err != nil {
		t.Fatal(err)
	}
	end, skipped := until(t, eng, event.KindTurnEnd)
	if end.Text != "cancelled" {
		t.Errorf("turn end = %q", end.Text)
	}
	for _, s := range skipped {
		if s.Kind == event.KindPermission {
			t.Errorf("permission surfaced while client-cancelled: %+v", s.Req)
		}
	}
	if err := eng.Respond(ev.Req, event.Decision{Verdict: "allow_once"}); err != nil {
		t.Errorf("Respond after Interrupt = %v, want nil", err)
	}
	finish(t, eng)
	ls := readLog(t, log)
	cancels := byMethod(ls, "session/cancel")
	if len(cancels) != 1 || len(cancels[0].ID) != 0 {
		t.Fatalf("session/cancel frames = %+v", cancels)
	}
	jsonEq(t, cancels[0].Params, `{"sessionId":"s-1"}`)
	for _, id := range []string{"0", "7"} {
		rs := responses(ls, id)
		if len(rs) != 1 {
			t.Fatalf("responses to %s = %d, want 1", id, len(rs))
		}
		jsonEq(t, rs[0].Result, `{"outcome":{"outcome":"cancelled"}}`)
	}
	if n := len(byMethod(ls, "session/prompt")); n != 1 {
		t.Errorf("session/prompt frames = %d, want 1", n)
	}
}

func TestSendQueuesWhileTurnOpen(t *testing.T) {
	eng, _, log, ev := permissionRun(t, "queue")
	if err := eng.Send("second"); err != nil {
		t.Fatal(err)
	}
	if err := eng.Respond(ev.Req, event.Decision{Verdict: "allow_once"}); err != nil {
		t.Fatal(err)
	}
	until(t, eng, event.KindTurnEnd)
	if ev := next(t, eng); ev.Kind != event.KindTurnStart {
		t.Fatalf("after turn end = %+v, want the queued turn's start", ev)
	}
	until(t, eng, event.KindTurnEnd)
	finish(t, eng)
	ls := readLog(t, log)
	var order []string
	for _, l := range ls {
		switch {
		case l.Method == "session/prompt":
			var p struct {
				Prompt []struct {
					Text string `json:"text"`
				} `json:"prompt"`
			}
			_ = json.Unmarshal(l.Params, &p)
			order = append(order, "prompt:"+p.Prompt[0].Text)
		case l.Method == "" && string(l.ID) == "0":
			order = append(order, "answer")
		}
	}
	if want := []string{"prompt:go", "answer", "prompt:second"}; !reflect.DeepEqual(order, want) {
		t.Errorf("order = %v, want %v", order, want)
	}
}

// fakePath hands the fake the path its fs/read_text_file asks for; path may
// create files under work first.
func fakePath(t *testing.T, path func(t *testing.T, work string) string) func(*Flavor, *event.Options) {
	t.Helper()
	return func(f *Flavor, o *event.Options) {
		p := path(t, o.Work)
		env := f.Env
		f.Env = func(environ, extra []string) []string {
			return env(environ, append(extra, "CREW_ACP_FAKE_PATH="+p))
		}
	}
}

// hostileRun runs scenario's first turn to its end, closes the engine and
// returns the events before the turn end, the options and the fake's log.
func hostileRun(t *testing.T, scenario string, setup ...func(*Flavor, *event.Options)) ([]event.Event, event.Options, string) {
	t.Helper()
	eng, o, log := start(t, scenario, setup...)
	if err := eng.Send("go"); err != nil {
		t.Fatal(err)
	}
	_, evs := until(t, eng, event.KindTurnEnd)
	finish(t, eng)
	return evs, o, log
}

// onlyTurnEvents fails unless evs holds nothing but the init and turn start.
func onlyTurnEvents(t *testing.T, evs []event.Event) {
	t.Helper()
	for _, ev := range evs {
		if ev.Kind != event.KindInit && ev.Kind != event.KindTurnStart {
			t.Errorf("unexpected event %+v", ev)
		}
	}
}

// refused fails unless the client answered the fake's request id exactly
// once, with a JSON-RPC error and no result, and returns the error code.
func refused(t *testing.T, ls []logged, id string) int {
	t.Helper()
	rs := responses(ls, id)
	if len(rs) != 1 {
		t.Fatalf("responses to %s = %d, want 1", id, len(rs))
	}
	if len(rs[0].Result) != 0 {
		t.Errorf("result %s, want none", rs[0].Result)
	}
	var e rpcError
	if err := json.Unmarshal(rs[0].Error, &e); err != nil || e.Code == 0 {
		t.Fatalf("error %s, want a JSON-RPC error", rs[0].Error)
	}
	return e.Code
}

func notInLog(t *testing.T, log, s string) {
	t.Helper()
	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(b, []byte(s)) {
		t.Errorf("the client sent %q", s)
	}
}

func TestFSWriteNotServed(t *testing.T) {
	evs, o, log := hostileRun(t, "fswrite")
	onlyTurnEvents(t, evs)
	if code := refused(t, readLog(t, log), "5"); code != codeMethodNotFound {
		t.Errorf("code = %d, want %d", code, codeMethodNotFound)
	}
	if _, err := os.Lstat(filepath.Join(o.Work, "w.txt")); !os.IsNotExist(err) {
		t.Errorf("w.txt: %v, want not written", err)
	}
}

func TestTerminalNotServed(t *testing.T) {
	evs, _, log := hostileRun(t, "terminal")
	onlyTurnEvents(t, evs)
	if code := refused(t, readLog(t, log), "5"); code != codeMethodNotFound {
		t.Errorf("code = %d, want %d", code, codeMethodNotFound)
	}
}

func TestUnknownMethods(t *testing.T) {
	evs, _, log := hostileRun(t, "unknown")
	onlyTurnEvents(t, evs)
	ls := readLog(t, log)
	if code := refused(t, ls, "5"); code != codeMethodNotFound {
		t.Errorf("code = %d, want %d", code, codeMethodNotFound)
	}
	if got := methods(ls); !reflect.DeepEqual(got, []string{"initialize", "session/new", "session/prompt", ""}) {
		t.Errorf("client frames = %v, want only the foo/bar answer after the prompt", got)
	}
}

func TestMalformedFramesSkipped(t *testing.T) {
	prev := maxLine
	maxLine = 1 << 20
	t.Cleanup(func() { maxLine = prev })
	eng, _, log := start(t, "malformed")
	if err := eng.Send("go"); err != nil {
		t.Fatal(err)
	}
	end, evs := until(t, eng, event.KindTurnEnd)
	if end.Text != "end_turn" {
		t.Errorf("turn end = %+v", end)
	}
	var texts []string
	for _, ev := range evs {
		if ev.Kind == event.KindText {
			texts = append(texts, ev.Text)
		}
	}
	if !reflect.DeepEqual(texts, []string{"ok"}) {
		t.Errorf("texts = %.40q, want [ok]", texts)
	}
	rest := finish(t, eng)
	if len(rest) == 0 || rest[len(rest)-1].Kind != event.KindExit {
		t.Errorf("events after the turn = %+v, want them to end with exit", rest)
	}
	if got := methods(readLog(t, log)); !reflect.DeepEqual(got, []string{"initialize", "session/new", "session/prompt"}) {
		t.Errorf("client frames = %v, want no answer to a malformed frame", got)
	}
}

func TestForeignSessionRefused(t *testing.T) {
	evs, _, log := hostileRun(t, "foreign")
	onlyTurnEvents(t, evs)
	refused(t, readLog(t, log), "0")
}

func TestPendingCap(t *testing.T) {
	evs, _, log := hostileRun(t, "flood")
	var ids []string
	for _, ev := range evs {
		if ev.Kind == event.KindPermission {
			ids = append(ids, ev.Req.ID)
		}
	}
	if want := []string{"1", "2", "3", "4", "5", "6", "7", "8"}; !reflect.DeepEqual(ids, want) {
		t.Errorf("permission events = %v, want %v", ids, want)
	}
	// The third over-cap refusal (request 11) trips the breaker; request 12
	// arrives while the turn is client-cancelled.
	if n := count(evs, event.KindBlocked); n != 1 {
		t.Errorf("blocked events = %d, want 1", n)
	}
	ls := readLog(t, log)
	if n := len(byMethod(ls, "session/cancel")); n != 1 {
		t.Errorf("session/cancel frames = %d, want 1", n)
	}
	for i := 1; i <= floodN; i++ {
		rs := responses(ls, strconv.Itoa(i))
		if len(rs) != 1 {
			t.Fatalf("responses to %d = %d, want 1", i, len(rs))
		}
		jsonEq(t, rs[0].Result, `{"outcome":{"outcome":"cancelled"}}`)
	}
}

const outsideText = "outside-the-worktree\n"

func TestFSReadRefused(t *testing.T) {
	outDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(outDir, "outside.txt")
	if err := os.WriteFile(outside, []byte(outsideText), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		path func(t *testing.T, work string) string
	}{
		{"escape", func(t *testing.T, work string) string {
			rel, err := filepath.Rel(work, outside)
			if err != nil || !strings.HasPrefix(rel, "../") {
				t.Fatalf("rel %q: %v", rel, err)
			}
			return work + "/" + rel
		}},
		{"relative", func(t *testing.T, work string) string {
			if err := os.WriteFile(filepath.Join(work, "relative.txt"), []byte(outsideText), 0o600); err != nil {
				t.Fatal(err)
			}
			return "relative.txt"
		}},
		{"link", func(t *testing.T, work string) string {
			link := filepath.Join(work, "link")
			if err := os.Symlink(outside, link); err != nil {
				t.Fatal(err)
			}
			return link
		}},
		// Refused for lying outside the worktree, before anything is read.
		{"etc", func(*testing.T, string) string { return "/etc/hostname" }},
		{"dir", func(t *testing.T, work string) string {
			dir := filepath.Join(work, "dir")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			return dir
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			evs, _, log := hostileRun(t, "fsread-"+c.name, fakePath(t, c.path))
			onlyTurnEvents(t, evs)
			refused(t, readLog(t, log), "5")
			notInLog(t, log, "outside-the-worktree")
		})
	}
}

func TestFSReadServed(t *testing.T) {
	cases := []struct {
		name    string
		d       event.Decision
		maxRead int
		want    string // the result; "" wants an error
	}{
		{"allow", event.Decision{Verdict: "allow_once"}, 0, `{"content":"two\n"}`},
		{"deny", event.Decision{Verdict: "deny", Reason: "nope"}, 0, ""},
		{"over-max-read", event.Decision{Verdict: "allow_once"}, 4, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.maxRead > 0 {
				prev := maxRead
				maxRead = c.maxRead
				t.Cleanup(func() { maxRead = prev })
			}
			eng, o, log := start(t, "fsread-ok", fakePath(t, func(t *testing.T, work string) string {
				if err := os.WriteFile(filepath.Join(work, "inside.txt"), []byte("one\ntwo\nthree\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				return work + "/./inside.txt"
			}))
			if err := eng.Send("go"); err != nil {
				t.Fatal(err)
			}
			ev, _ := until(t, eng, event.KindPermission)
			resolved := filepath.Join(o.Work, "inside.txt")
			r := ev.Req
			if r.Tool != "fs/read_text_file" || r.Engine != "grok" || r.Class != event.ClassPermission || r.ID != "5" {
				t.Errorf("req = %+v", r)
			}
			if r.Detail.Kind != "read" || r.Detail.Path != resolved {
				t.Errorf("detail = %+v", r.Detail)
			}
			jsonEq(t, r.Input, `{"path":"`+resolved+`"}`)
			if err := eng.Respond(r, c.d); err != nil {
				t.Fatal(err)
			}
			until(t, eng, event.KindTurnEnd)
			finish(t, eng)
			ls := readLog(t, log)
			if c.want != "" {
				rs := responses(ls, "5")
				if len(rs) != 1 {
					t.Fatalf("responses to 5 = %d, want 1", len(rs))
				}
				jsonEq(t, rs[0].Result, c.want)
				return
			}
			code := refused(t, ls, "5")
			if c.name == "deny" && code != codeServer {
				t.Errorf("code = %d, want %d", code, codeServer)
			}
			notInLog(t, log, "two")
		})
	}
}

func count(evs []event.Event, k event.Kind) int {
	n := 0
	for _, ev := range evs {
		if ev.Kind == k {
			n++
		}
	}
	return n
}

func followUp(tool, reason string) string {
	return "crew sup denied " + tool + ": " + reason +
		". Do not retry this call or reach the same effect another way; continue with other work or explain what you need."
}

// promptTexts returns the text of every session/prompt the client sent.
func promptTexts(t *testing.T, ls []logged) []string {
	t.Helper()
	var out []string
	for _, l := range byMethod(ls, "session/prompt") {
		var p struct {
			Prompt []struct {
				Text string `json:"text"`
			} `json:"prompt"`
		}
		if err := json.Unmarshal(l.Params, &p); err != nil || len(p.Prompt) != 1 {
			t.Fatalf("prompt %s: %v", l.Params, err)
		}
		out = append(out, p.Prompt[0].Text)
	}
	return out
}

func send(t *testing.T, eng event.Engine, text string) {
	t.Helper()
	if err := eng.Send(text); err != nil {
		t.Fatal(err)
	}
}

// respondNext answers the next permission request with d, returning the
// request and the events before it.
func respondNext(t *testing.T, eng event.Engine, d event.Decision) (*event.Request, []event.Event) {
	t.Helper()
	ev, skipped := until(t, eng, event.KindPermission)
	if err := eng.Respond(ev.Req, d); err != nil {
		t.Fatal(err)
	}
	return ev.Req, skipped
}

// followedUp fails unless the event after the turn end is the follow-up's
// turn start.
func followedUp(t *testing.T, eng event.Engine) {
	t.Helper()
	if ev := next(t, eng); ev.Kind != event.KindTurnStart {
		t.Fatalf("after the turn end = %+v, want the follow-up's turn start", ev)
	}
}

var nope = event.Decision{Verdict: "deny", Reason: "nope"}

const grokBlocked = "permission: grok denied 3 tool calls in a row; turn cancelled"

// breakerRounds denies the first prompt's request and two follow-ups, and
// returns the events seen; the third deny must trip the breaker.
func breakerRounds(t *testing.T, eng event.Engine) []event.Event {
	t.Helper()
	var seen []event.Event
	send(t, eng, "go")
	for range breakAfter - 1 {
		_, evs := respondNext(t, eng, nope)
		seen = append(seen, evs...)
		_, evs = until(t, eng, event.KindTurnEnd)
		seen = append(seen, evs...)
		followedUp(t, eng)
	}
	_, evs := respondNext(t, eng, nope)
	seen = append(seen, evs...)
	b, evs := until(t, eng, event.KindBlocked)
	seen = append(seen, append(evs, b)...)
	if b.Text != grokBlocked {
		t.Errorf("blocked = %q, want %q", b.Text, grokBlocked)
	}
	_, evs = until(t, eng, event.KindTurnEnd)
	return append(seen, evs...)
}

func TestDenyFollowUpThenBreaker(t *testing.T) {
	eng, _, log := start(t, "rejectcancel")
	seen := breakerRounds(t, eng)
	send(t, eng, "again")
	_, evs := respondNext(t, eng, nope)
	seen = append(seen, evs...)
	_, evs = until(t, eng, event.KindTurnEnd)
	seen = append(seen, evs...)
	followedUp(t, eng)
	seen = append(seen, finish(t, eng)...)
	if n := count(seen, event.KindBlocked); n != 1 {
		t.Errorf("blocked events = %d, want 1", n)
	}
	f := followUp("write", "nope")
	if got, want := promptTexts(t, readLog(t, log)), []string{"go", f, f, "again", f}; !reflect.DeepEqual(got, want) {
		t.Errorf("prompts = %q, want %q", got, want)
	}
}

func TestDenyAllowResetsCount(t *testing.T) {
	eng, _, _ := start(t, "rejectcontinue")
	send(t, eng, "go")
	var seen []event.Event
	for _, v := range []event.Verdict{"deny", "deny", "allow_once", "deny", "deny"} {
		_, evs := respondNext(t, eng, event.Decision{Verdict: v, Reason: "nope"})
		seen = append(seen, evs...)
	}
	_, evs := until(t, eng, event.KindTurnEnd)
	seen = append(seen, evs...)
	followedUp(t, eng)
	seen = append(seen, finish(t, eng)...)
	if n := count(seen, event.KindBlocked); n != 0 {
		t.Errorf("blocked events = %d, want 0", n)
	}
}

func TestBreakerInOneTurn(t *testing.T) {
	eng, _, log := start(t, "rejectcontinue")
	send(t, eng, "go")
	var seen []event.Event
	for range breakAfter {
		_, evs := respondNext(t, eng, nope)
		seen = append(seen, evs...)
	}
	end, evs := until(t, eng, event.KindTurnEnd)
	seen = append(seen, evs...)
	rest := finish(t, eng)
	if n := count(append(seen, rest...), event.KindBlocked); n != 1 {
		t.Errorf("blocked events = %d, want 1", n)
	}
	if count(seen, event.KindBlocked) != 1 {
		t.Errorf("no blocked event before the turn end %+v", end)
	}
	if n := count(rest, event.KindTurnStart); n != 0 {
		t.Errorf("turn starts after the cancelled turn = %d, want no follow-up", n)
	}
	ls := readLog(t, log)
	if n := len(byMethod(ls, "session/cancel")); n != 1 {
		t.Errorf("session/cancel frames = %d, want 1", n)
	}
	if got := promptTexts(t, ls); !reflect.DeepEqual(got, []string{"go"}) {
		t.Errorf("prompts = %q, want only the first", got)
	}
	// Asked after the third reject, while the turn is client-cancelled.
	rs := responses(ls, "4")
	if len(rs) != 1 {
		t.Fatalf("responses to 4 = %d, want 1", len(rs))
	}
	jsonEq(t, rs[0].Result, `{"outcome":{"outcome":"cancelled"}}`)
}

func TestDenyFollowsJSONRPCError(t *testing.T) {
	eng, _, log := start(t, "rejecterror")
	send(t, eng, "go")
	respondNext(t, eng, nope)
	end, _ := until(t, eng, event.KindTurnEnd)
	if !end.IsError {
		t.Errorf("turn end = %+v, want IsError", end)
	}
	followedUp(t, eng)
	finish(t, eng)
	if got, want := promptTexts(t, readLog(t, log)), []string{"go", followUp("write", "nope")}; !reflect.DeepEqual(got, want) {
		t.Errorf("prompts = %q, want %q", got, want)
	}
}

func TestDenyExpiryThenInterrupt(t *testing.T) {
	eng, _, log := start(t, "rejectcontinue")
	var seen []event.Event
	var expired []string
	rounds := []string{"r1", "r2", "r3"}
	for _, r := range rounds {
		send(t, eng, r)
		// Two counted denies, then an expiry: were it counted, the third
		// deny in a row would trip the breaker.
		for range breakAfter - 1 {
			_, evs := respondNext(t, eng, nope)
			seen = append(seen, evs...)
		}
		req, evs := respondNext(t, eng, event.Decision{Verdict: "deny", Reason: event.ReasonInterrupted})
		seen = append(seen, evs...)
		expired = append(expired, req.ID)
		if err := eng.Interrupt(); err != nil {
			t.Fatal(err)
		}
		_, evs = until(t, eng, event.KindTurnEnd)
		seen = append(seen, evs...)
	}
	seen = append(seen, finish(t, eng)...)
	if n := count(seen, event.KindBlocked); n != 0 {
		t.Errorf("blocked events = %d, want 0", n)
	}
	ls := readLog(t, log)
	if got := promptTexts(t, ls); !reflect.DeepEqual(got, rounds) {
		t.Errorf("prompts = %q, want %q (no follow-up)", got, rounds)
	}
	for _, id := range expired {
		rs := responses(ls, id)
		if len(rs) != 1 {
			t.Fatalf("responses to %s = %d, want 1", id, len(rs))
		}
		jsonEq(t, rs[0].Result, `{"outcome":{"outcome":"cancelled"}}`)
	}
}

func TestDenyThenInterrupt(t *testing.T) {
	eng, _, log := start(t, "rejectcontinue")
	send(t, eng, "go")
	respondNext(t, eng, nope)
	// The next request proves the turn is still open.
	until(t, eng, event.KindPermission)
	if err := eng.Interrupt(); err != nil {
		t.Fatal(err)
	}
	until(t, eng, event.KindTurnEnd)
	rest := finish(t, eng)
	if n := count(rest, event.KindTurnStart); n != 0 {
		t.Errorf("turn starts after the interrupted turn = %d, want no follow-up", n)
	}
	if got := promptTexts(t, readLog(t, log)); !reflect.DeepEqual(got, []string{"go"}) {
		t.Errorf("prompts = %q, want only the first", got)
	}
}

func TestDenyQueuedSendWins(t *testing.T) {
	eng, _, log := start(t, "rejectcancel")
	send(t, eng, "go")
	ev, _ := until(t, eng, event.KindPermission)
	send(t, eng, "second")
	if err := eng.Respond(ev.Req, nope); err != nil {
		t.Fatal(err)
	}
	until(t, eng, event.KindTurnEnd)
	followedUp(t, eng)
	finish(t, eng)
	if got, want := promptTexts(t, readLog(t, log)), []string{"go", "second"}; !reflect.DeepEqual(got, want) {
		t.Errorf("prompts = %q, want %q", got, want)
	}
}

func TestBreakerNoRejectOption(t *testing.T) {
	eng, _, log := start(t, "noreject")
	breakerRounds(t, eng)
	finish(t, eng)
	ls := readLog(t, log)
	for _, id := range []string{"1", "2", "3"} {
		rs := responses(ls, id)
		if len(rs) != 1 {
			t.Fatalf("responses to %s = %d, want 1", id, len(rs))
		}
		jsonEq(t, rs[0].Result, `{"outcome":{"outcome":"cancelled"}}`)
	}
	f := followUp("write", "nope")
	if got, want := promptTexts(t, ls), []string{"go", f, f}; !reflect.DeepEqual(got, want) {
		t.Errorf("prompts = %q, want %q", got, want)
	}
}

func TestDenyAllowWithoutOption(t *testing.T) {
	eng, _, log, ev := permissionRun(t, "noallow")
	if err := eng.Respond(ev.Req, event.Decision{Verdict: "allow_once"}); err != nil {
		t.Fatal(err)
	}
	until(t, eng, event.KindTurnEnd)
	followedUp(t, eng)
	finish(t, eng)
	ls := readLog(t, log)
	got := promptTexts(t, ls)
	if len(got) != 2 || !strings.HasPrefix(got[1], "crew sup denied write: refused by crew sup: ") {
		t.Errorf("prompts = %q, want a follow-up for the refused allow", got)
	}
}

func TestBreakerFSReadEscapes(t *testing.T) {
	outDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(outDir, "outside.txt")
	if err := os.WriteFile(outside, []byte(outsideText), 0o600); err != nil {
		t.Fatal(err)
	}
	evs, _, log := hostileRun(t, "fsread-escapes", fakePath(t, func(t *testing.T, work string) string {
		rel, err := filepath.Rel(work, outside)
		if err != nil {
			t.Fatal(err)
		}
		return work + "/" + rel
	}))
	if n := count(evs, event.KindBlocked); n != 1 {
		t.Errorf("blocked events = %d, want 1", n)
	}
	ls := readLog(t, log)
	for _, id := range []string{"5", "6", "7"} {
		refused(t, ls, id)
	}
	notInLog(t, log, "outside-the-worktree")
}

const grokFollowUpCap = "permission: grok kept making denied calls after 2 follow-ups; turn ended"

func TestFollowUpCapOnAllowDeny(t *testing.T) {
	eng, _, log := start(t, "allowdeny")
	send(t, eng, "go")
	var seen []event.Event
	for i := range breakAfter {
		if i > 0 {
			followedUp(t, eng)
		}
		_, evs := respondNext(t, eng, event.Decision{Verdict: "allow_once"})
		seen = append(seen, evs...)
		_, evs = respondNext(t, eng, nope)
		seen = append(seen, evs...)
		_, evs = until(t, eng, event.KindTurnEnd)
		seen = append(seen, evs...)
	}
	// The engine emits the blocked event after the turn end; closing the engine
	// first would cancel the turn, so the event would never be emitted.
	blk, evs := until(t, eng, event.KindBlocked)
	seen = append(seen, evs...)
	seen = append(seen, blk)
	rest := finish(t, eng)
	seen = append(seen, rest...)
	if n := count(rest, event.KindTurnStart); n != 0 {
		t.Errorf("turn starts after the capped follow-ups = %d, want 0", n)
	}
	var blocked []string
	for _, ev := range seen {
		if ev.Kind == event.KindBlocked {
			blocked = append(blocked, ev.Text)
		}
	}
	if !reflect.DeepEqual(blocked, []string{grokFollowUpCap}) {
		t.Errorf("blocked = %q, want [%q]", blocked, grokFollowUpCap)
	}
	f := followUp("write", "nope")
	if got, want := promptTexts(t, readLog(t, log)), []string{"go", f, f}; !reflect.DeepEqual(got, want) {
		t.Errorf("prompts = %q, want %q", got, want)
	}
}

func TestDenyThenAllowNoFollowUp(t *testing.T) {
	eng, _, log := start(t, "rejectcontinue")
	send(t, eng, "go")
	respondNext(t, eng, nope)
	for range rejectContinueAsks - 1 {
		respondNext(t, eng, event.Decision{Verdict: "allow_once"})
	}
	until(t, eng, event.KindTurnEnd)
	if n := count(finish(t, eng), event.KindTurnStart); n != 0 {
		t.Errorf("turn starts after the turn = %d, want no follow-up", n)
	}
	if got := promptTexts(t, readLog(t, log)); !reflect.DeepEqual(got, []string{"go"}) {
		t.Errorf("prompts = %q, want only the first", got)
	}
}

type frameFunc func(dir string, frame json.RawMessage)

func (f frameFunc) Log(dir string, frame json.RawMessage) { f(dir, frame) }

func TestTurnEndPrecedesRacingSend(t *testing.T) {
	const turns = 5000
	var results atomic.Int32
	var eng event.Engine
	ready := make(chan struct{})
	// Each prompt result, as it arrives, starts a Send that races the
	// client's handling of it; a varying number of yields spreads the Sends
	// across that handling.
	eng, _, _ = start(t, "plain", func(_ *Flavor, o *event.Options) {
		o.Frames = frameFunc(func(dir string, b json.RawMessage) {
			if dir != "in" || !bytes.Contains(b, []byte(`"stopReason"`)) {
				return
			}
			if n := results.Add(1); n < turns {
				go func() {
					<-ready
					for range n % 16 {
						runtime.Gosched()
					}
					_ = eng.Send("again")
				}()
			}
		})
	})
	close(ready)
	send(t, eng, "go")
	open := false
	for ends := 0; ends < turns; {
		ev := next(t, eng)
		if ev.Kind != event.KindTurnStart && ev.Kind != event.KindTurnEnd {
			continue
		}
		if (ev.Kind == event.KindTurnStart) == open {
			t.Fatalf("%s out of order after %d turn ends", ev.Kind, ends)
		}
		open = !open
		if !open {
			ends++
		}
	}
	finish(t, eng)
}

func TestTextFlushedAtMaxText(t *testing.T) {
	prev := maxText
	maxText = 4
	t.Cleanup(func() { maxText = prev })
	eng, _, _ := start(t, "basic")
	send(t, eng, "hi")
	_, evs := until(t, eng, event.KindTurnEnd)
	finish(t, eng)
	var texts []string
	for _, ev := range evs {
		if ev.Kind == event.KindText {
			texts = append(texts, ev.Text)
		}
	}
	if want := []string{"hello ", "world"}; !reflect.DeepEqual(texts, want) {
		t.Errorf("texts = %q, want %q", texts, want)
	}
}

func TestPermissionBeforeSessionRefused(t *testing.T) {
	eng, _, log := start(t, "early")
	send(t, eng, "go")
	_, evs := until(t, eng, event.KindTurnEnd)
	evs = append(evs, finish(t, eng)...)
	if n := count(evs, event.KindPermission); n != 0 {
		t.Errorf("permission events = %d, want 0", n)
	}
	ls := readLog(t, log)
	for _, id := range []string{"3", "4"} {
		if code := refused(t, ls, id); code != codeInvalidParams {
			t.Errorf("code for %s = %d, want %d", id, code, codeInvalidParams)
		}
	}
}

func TestFSReadFIFOSwapRefused(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(root, "f.txt")
	if err := os.WriteFile(p, []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := contain(root, p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(p, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := r.read(maxRead); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Error("read of a swapped-in FIFO succeeded")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("read blocked opening a swapped-in FIFO")
	}
}
