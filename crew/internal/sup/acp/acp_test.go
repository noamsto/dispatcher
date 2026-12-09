package acp

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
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
