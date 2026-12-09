package claude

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
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/sup/event"
)

const fakeEnv = "HSUP_FAKE_CLAUDE_CHILD"

func TestMain(m *testing.M) {
	switch os.Getenv(fakeEnv) {
	case "1":
		fakeChild()
		return
	case "elicit":
		fakeElicitChild()
		return
	case "eof0":
		_, _ = io.Copy(io.Discard, os.Stdin)
		return
	case "noread":
		time.Sleep(time.Hour)
		return
	case "bigerr":
		_, _ = os.Stderr.WriteString(strings.Repeat("x", 9<<20) + "\nafter-long-line\n")
		fmt.Println(`{"type":"result","subtype":"success","result":"after stderr"}`)
		return
	}
	os.Exit(m.Run())
}

// fakeChild speaks just enough stream-json: user frame in, init + tool_use +
// can_use_tool out, control_response in, tool_result + result out, then EOF.
func fakeChild() {
	in := bufio.NewReader(os.Stdin)
	if _, err := in.ReadString('\n'); err != nil {
		os.Exit(2)
	}
	out := func(s string) { fmt.Println(s) }
	out(`{"type":"system","subtype":"init","session_id":"sess-fake"}`)
	out(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_f","name":"Bash","input":{"command":"touch f.txt"}}]}}`)
	out(`{"type":"control_request","request_id":"rq-1","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"touch f.txt"},"tool_use_id":"toolu_f"}}`)
	line, err := in.ReadString('\n')
	if err != nil {
		os.Exit(3)
	}
	var resp struct {
		Response struct {
			RequestID string `json:"request_id"`
			Response  struct {
				Behavior string `json:"behavior"`
			} `json:"response"`
		} `json:"response"`
	}
	if json.Unmarshal([]byte(line), &resp) != nil || resp.Response.RequestID != "rq-1" {
		os.Exit(4)
	}
	out(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_f","content":"ok"}]}}`)
	out(`{"type":"result","subtype":"success","result":"behavior=` + resp.Response.Response.Behavior + `"}`)
	for {
		if _, err := in.ReadString('\n'); err != nil {
			return
		}
	}
}

// fakeElicitChild sends an elicitation control_request and reports the reply it gets.
func fakeElicitChild() {
	in := bufio.NewReader(os.Stdin)
	if _, err := in.ReadString('\n'); err != nil {
		os.Exit(2)
	}
	fmt.Println(`{"type":"control_request","request_id":"el-1","request":{"subtype":"elicitation","message":"?"}}`)
	line, err := in.ReadString('\n')
	if err != nil {
		os.Exit(3)
	}
	var resp struct {
		Response struct {
			Subtype   string `json:"subtype"`
			RequestID string `json:"request_id"`
			Error     string `json:"error"`
		} `json:"response"`
	}
	if json.Unmarshal([]byte(line), &resp) != nil {
		os.Exit(4)
	}
	r := resp.Response
	fmt.Printf(`{"type":"result","subtype":"success","result":"%s|%s|%s"}`+"\n", r.Subtype, r.RequestID, r.Error)
}

type frameRecorder struct {
	mu     sync.Mutex
	list   []string
	frames []string
}

func (f *frameRecorder) Log(dir string, frame json.RawMessage) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.list = append(f.list, dir)
	f.frames = append(f.frames, string(frame))
}

func (f *frameRecorder) dirs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.list)
}

// logged returns the frames logged under dir.
func (f *frameRecorder) logged(dir string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for i, d := range f.list {
		if d == dir {
			out = append(out, f.frames[i])
		}
	}
	return out
}

func decodeFile(t *testing.T, name string) []event.Event {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	evs, err := Decode([]byte(strings.TrimSpace(string(data))), time.Unix(0, 0))
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return evs
}

func one(t *testing.T, evs []event.Event, k event.Kind) {
	t.Helper()
	if len(evs) != 1 || evs[0].Kind != k {
		t.Fatalf("want one %s, got %+v", k, evs)
	}
}

func permCheck(id, tool string, d event.Detail, useID string) func(*testing.T, []event.Event) {
	return func(t *testing.T, evs []event.Event) {
		t.Helper()
		one(t, evs, event.KindPermission)
		r := evs[0].Req
		if r == nil || r.ID != id || r.Tool != tool || evs[0].ToolUseID != useID {
			t.Fatalf("req %+v ev %+v", r, evs[0])
		}
		if !reflect.DeepEqual(r.Detail, d) || !reflect.DeepEqual(evs[0].Detail, d) {
			t.Errorf("detail %+v want %+v", r.Detail, d)
		}
	}
}

func TestDecode(t *testing.T) {
	tests := []struct {
		file  string
		check func(t *testing.T, evs []event.Event)
	}{
		{"init", func(t *testing.T, evs []event.Event) {
			one(t, evs, event.KindInit)
			if evs[0].SessionID != "11111111-2222-3333-4444-555555555555" {
				t.Errorf("session %q", evs[0].SessionID)
			}
		}},
		{"assistant_text", func(t *testing.T, evs []event.Event) {
			if len(evs) != 2 || evs[0].Kind != event.KindText || evs[0].Text != "Running it now." {
				t.Fatalf("text: %+v", evs)
			}
			ts := evs[1]
			if ts.Kind != event.KindToolStart || ts.Tool != "Bash" || ts.ToolUseID != "toolu_01" ||
				ts.Detail.Kind != "bash" || ts.Detail.Command != "touch made-by-probe.txt" {
				t.Errorf("tool_start: %+v", ts)
			}
		}},
		{"tool_result_ok", func(t *testing.T, evs []event.Event) {
			one(t, evs, event.KindToolResult)
			if evs[0].Text != "done" || evs[0].IsError || evs[0].ToolUseID != "toolu_01" {
				t.Errorf("%+v", evs[0])
			}
		}},
		{"tool_result_err", func(t *testing.T, evs []event.Event) {
			one(t, evs, event.KindToolResult)
			if evs[0].Text != "policy: no file creation" || !evs[0].IsError {
				t.Errorf("%+v", evs[0])
			}
		}},
		{"perm_bash", permCheck("req-1", "Bash", event.Detail{Kind: "bash", Command: "touch made-by-probe.txt"}, "toolu_01")},
		{"perm_write", permCheck("req-2", "Write", event.Detail{Kind: "write", Path: "/outside/w.txt"}, "toolu_02")},
		{"perm_read", permCheck("req-3", "Read", event.Detail{Kind: "read", Path: "/outside/secret-free.txt"}, "toolu_03")},
		{"perm_mcp", permCheck("req-4", "mcp__echo__echo", event.Detail{Kind: "mcp", Server: "echo"}, "toolu_04")},
		{"perm_web", permCheck("req-5", "WebFetch", event.Detail{Kind: "web", URL: "https://example.com/a?b=1", Domain: "example.com"}, "toolu_05")},
		{"hook_callback", func(t *testing.T, evs []event.Event) {
			one(t, evs, event.KindUnknownRequest)
			if evs[0].Req != nil || !strings.Contains(evs[0].Text, "hook_callback") {
				t.Errorf("%+v", evs[0])
			}
		}},
		{"perm_plan", permCheck("req-7", "ExitPlanMode", event.Detail{Kind: "plan"}, "toolu_07")},
		{"perm_ask", func(t *testing.T, evs []event.Event) {
			one(t, evs, event.KindPermission)
			d := evs[0].Detail
			if d.Kind != "ask" || !slices.Equal(d.Options, []string{"red", "blue"}) || !strings.Contains(string(d.Questions), "Pick a colour") {
				t.Errorf("%+v", d)
			}
		}},
		{"api_retry", func(t *testing.T, evs []event.Event) {
			one(t, evs, event.KindRetry)
			if !strings.Contains(evs[0].Text, "429") {
				t.Errorf("text %q", evs[0].Text)
			}
			f := evs[0].Fault
			if f == nil || f.Status != 429 || f.Delay != time.Second || !strings.Contains(f.Text, "rate_limit") || f.Act {
				t.Errorf("fault %+v", f)
			}
		}},
		{"rate_limit_allowed", func(t *testing.T, evs []event.Event) {
			if len(evs) != 0 {
				t.Errorf("want ignored, got %+v", evs)
			}
		}},
		{"rate_limit_rejected", func(t *testing.T, evs []event.Event) {
			one(t, evs, event.KindRetry)
			f := evs[0].Fault
			wantReset := time.Unix(1790000000, 0).UTC()
			if f == nil || !f.Act || f.RateType != "five_hour" || !f.Reset.Equal(wantReset) || f.Text != "rejected" {
				t.Errorf("fault %+v", f)
			}
		}},
		{"result_ok", func(t *testing.T, evs []event.Event) {
			one(t, evs, event.KindTurnEnd)
			if evs[0].IsError || evs[0].Text != "all done" || evs[0].Fault != nil {
				t.Errorf("%+v", evs[0])
			}
		}},
		{"result_err", func(t *testing.T, evs []event.Event) {
			one(t, evs, event.KindTurnEnd)
			f := evs[0].Fault
			if !evs[0].IsError || f == nil || !f.Act || f.Text != "boom" {
				t.Errorf("ev %+v fault %+v", evs[0], f)
			}
		}},
		{"control_response", func(t *testing.T, evs []event.Event) {
			if len(evs) != 0 {
				t.Errorf("want log-only, got %+v", evs)
			}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.file, func(t *testing.T) { tc.check(t, decodeFile(t, tc.file)) })
	}
}

func TestRateLimitResetZero(t *testing.T) {
	line := []byte(`{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","rateLimitType":"five_hour","resetsAt":0}}`)
	evs, err := Decode(line, time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	one(t, evs, event.KindRetry)
	f := evs[0].Fault
	if f == nil || !f.Reset.IsZero() {
		t.Fatalf("Reset = %v, want zero", f.Reset)
	}
}

func TestArgs(t *testing.T) {
	owned := []string{"-p", "--print", "--input-format", "--output-format", "--verbose", "--permission-prompt-tool",
		"--session-id", "--resume", "-r", "--continue", "-c"}
	tail := []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
		"--permission-prompt-tool", "stdio"}
	tests := []struct {
		name string
		opts event.Options
		want []string
	}{
		{"new", event.Options{Argv: []string{"claude", "--model", "haiku"}, SessionID: "abc"},
			append(append([]string{"claude", "--model", "haiku"}, tail...), "--session-id", "abc")},
		{"resume", event.Options{Argv: []string{"claude"}, SessionID: "abc", Resume: true},
			append(append([]string{"claude"}, tail...), "--resume", "abc")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Args(tc.opts)
			if err != nil || !slices.Equal(got, tc.want) {
				t.Errorf("got  %v, %v\nwant %v", got, err, tc.want)
			}
		})
	}
	for _, f := range owned {
		for _, argv := range [][]string{{"claude", f, "v"}, {"claude", f + "=v"}} {
			t.Run("refuse "+strings.Join(argv[1:], " "), func(t *testing.T) {
				if _, err := Args(event.Options{Argv: argv, SessionID: "abc"}); !errors.Is(err, event.ErrOwnedFlag) || !strings.Contains(err.Error(), f) {
					t.Errorf("err %v, want ErrOwnedFlag naming %s", err, f)
				}
			})
		}
	}
	if _, err := Args(event.Options{SessionID: "abc"}); err == nil {
		t.Error("want error for empty Argv")
	}
}

func asJSON(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func jsonOf(t *testing.T, s string) any {
	t.Helper()
	var out any
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestRespondJSON(t *testing.T) {
	bash := &event.Request{ID: "r", Tool: "Bash", Input: json.RawMessage(`{"command":"touch a.txt"}`), Detail: event.Detail{Kind: "bash", Command: "touch a.txt"}}
	web := &event.Request{ID: "r", Tool: "WebFetch", Input: json.RawMessage(`{"url":"https://example.com/x"}`), Detail: event.Detail{Kind: "web", Domain: "example.com"}}
	mcp := &event.Request{ID: "r", Tool: "mcp__echo__echo", Input: json.RawMessage(`{"text":"hi"}`), Detail: event.Detail{Kind: "mcp", Server: "echo"}}
	ask := &event.Request{ID: "r", Tool: "AskUserQuestion", Input: json.RawMessage(`{"questions":[{"question":"Pick a colour"}]}`), Detail: event.Detail{Kind: "ask"}}
	plan := &event.Request{ID: "r", Tool: "ExitPlanMode", Input: json.RawMessage(`{"plan":"p"}`), Detail: event.Detail{Kind: "plan"}}
	src := filepath.Join(resolvedTemp(t), "src")
	if err := os.Mkdir(src, 0o755); err != nil {
		t.Fatal(err)
	}
	writeIn, err := json.Marshal(map[string]string{"file_path": src + "/a.go"})
	if err != nil {
		t.Fatal(err)
	}
	write := &event.Request{ID: "r", Tool: "Write", Input: writeIn, Detail: event.Detail{Kind: "write", Path: src + "/a.go"}}
	writeRule, err := json.Marshal("/" + src + "/**")
	if err != nil {
		t.Fatal(err)
	}
	noPath := &event.Request{ID: "r", Tool: "Edit", Input: json.RawMessage(`{}`), Detail: event.Detail{Kind: "write"}}
	noDomain := &event.Request{ID: "r", Tool: "WebFetch", Input: json.RawMessage(`{}`), Detail: event.Detail{Kind: "web"}}

	tests := []struct {
		name string
		req  *event.Request
		dec  event.Decision
		want string
	}{
		{"allow_once", bash, event.Decision{Verdict: "allow_once"},
			`{"behavior":"allow","updatedInput":{"command":"touch a.txt"}}`},
		{"allow_session bash downgrades", bash, event.Decision{Verdict: "allow_session"},
			`{"behavior":"allow","updatedInput":{"command":"touch a.txt"}}`},
		{"allow_session web", web, event.Decision{Verdict: "allow_session"},
			`{"behavior":"allow","updatedInput":{"url":"https://example.com/x"},"updatedPermissions":[{"type":"addRules","rules":[{"toolName":"WebFetch","ruleContent":"domain:example.com"}],"behavior":"allow","destination":"session"}]}`},
		{"allow_session mcp", mcp, event.Decision{Verdict: "allow_session"},
			`{"behavior":"allow","updatedInput":{"text":"hi"},"updatedPermissions":[{"type":"addRules","rules":[{"toolName":"mcp__echo__echo"}],"behavior":"allow","destination":"session"}]}`},
		{"allow_session write scoped to dir", write, event.Decision{Verdict: "allow_session"},
			`{"behavior":"allow","updatedInput":` + string(writeIn) + `,"updatedPermissions":[{"type":"addRules","rules":[{"toolName":"Write","ruleContent":` + string(writeRule) + `}],"behavior":"allow","destination":"session"}]}`},
		{"allow_session no path downgrades", noPath, event.Decision{Verdict: "allow_session"},
			`{"behavior":"allow","updatedInput":{}}`},
		{"allow_session web no domain downgrades", noDomain, event.Decision{Verdict: "allow_session"},
			`{"behavior":"allow","updatedInput":{}}`},
		{"deny", bash, event.Decision{Verdict: "deny", Reason: "policy: no"},
			`{"behavior":"deny","message":"policy: no"}`},
		{"answer", ask, event.Decision{Verdict: "answer", Answers: map[string]string{"Pick a colour": "blue"}},
			`{"behavior":"allow","updatedInput":{"questions":[{"question":"Pick a colour"}],"answers":{"Pick a colour":"blue"}}}`},
		{"plan allow", plan, event.Decision{Verdict: "allow_once"},
			`{"behavior":"allow","updatedInput":{"plan":"p"}}`},
		{"plan deny", plan, event.Decision{Verdict: "deny", Reason: "revise"},
			`{"behavior":"deny","message":"revise"}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			payload, err := PermissionResult(tc.req, tc.dec)
			if err != nil {
				t.Fatal(err)
			}
			if got, want := asJSON(t, payload), jsonOf(t, tc.want); !reflect.DeepEqual(got, want) {
				t.Errorf("got  %v\nwant %v", got, want)
			}
		})
	}
	if _, err := PermissionResult(bash, event.Decision{Verdict: "bogus"}); err == nil {
		t.Error("want error for unknown verdict")
	}
}

func TestRoundTrip(t *testing.T) {
	frames := &frameRecorder{}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	eng, err := New(event.Options{
		Argv: []string{exe}, Work: t.TempDir(), SessionID: "sess-opt", Frames: frames,
		Env: []string{fakeEnv + "=1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := eng.SessionID(); got != "sess-opt" {
		t.Errorf("pre-start session %q", got)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := eng.Send("hello"); err != nil {
		t.Fatal(err)
	}

	var kinds []event.Kind
	var last event.Event
	for ev := range eng.Events() {
		kinds = append(kinds, ev.Kind)
		last = ev
		if ev.Kind == event.KindPermission {
			if err := eng.Respond(ev.Req, event.Decision{Verdict: "allow_once"}); err != nil {
				t.Fatal(err)
			}
		}
		if ev.Kind == event.KindTurnEnd {
			if ev.Text != "behavior=allow" {
				t.Errorf("child saw %q", ev.Text)
			}
			if err := eng.Close(); err != nil {
				t.Errorf("close: %v", err)
			}
		}
	}
	want := []event.Kind{event.KindInit, event.KindToolStart, event.KindPermission, event.KindToolResult, event.KindTurnEnd, event.KindExit}
	if !slices.Equal(kinds, want) {
		t.Errorf("kinds %v want %v", kinds, want)
	}
	if last.Text != "" {
		t.Errorf("exit text %q", last.Text)
	}
	if got := eng.SessionID(); got != "sess-fake" {
		t.Errorf("session %q", got)
	}
	if got := frames.dirs(); !slices.Contains(got, "in") || !slices.Contains(got, "out") {
		t.Errorf("frame log dirs %v, want in and out", got)
	}
	if eng.Pid() == 0 {
		t.Error("Pid is 0 after start")
	}
}

func TestAllowSessionDowngradeNote(t *testing.T) {
	r := &event.Request{ID: "r", Tool: "Edit", Input: json.RawMessage(`{}`)}
	if _, note, err := permissionResult(r, event.Decision{Verdict: "allow_session"}); err != nil || note == "" {
		t.Errorf("want downgrade note, got %q err %v", note, err)
	}
	r = &event.Request{ID: "r", Tool: "Write", Detail: event.Detail{Path: resolvedTemp(t) + "/a"}}
	if _, note, err := permissionResult(r, event.Decision{Verdict: "allow_session"}); err != nil || note != "" {
		t.Errorf("want no note, got %q err %v", note, err)
	}
}

// resolvedTemp is a temp dir with its own symlinks resolved, since /tmp may be one.
func resolvedTemp(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestFileRuleScope(t *testing.T) {
	root := resolvedTemp(t)
	realDir := filepath.Join(root, "real")
	if err := os.Mkdir(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realDir, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	tests := []struct{ name, path, want string }{
		{"resolved dir, absent leaf", realDir + "/f", "/" + realDir + "/**"},
		{"symlinked parent", root + "/link/f", ""},
		{"dotdot element", realDir + "/../real/f", ""},
		{"missing dir", root + "/nope/f", ""},
		{"root dir", "/f", ""},
		{"relative", "real/f", ""},
	}
	for _, c := range []string{`\`, "*", "?", "[", "]", "{", "}"} {
		dir := filepath.Join(root, "a"+c+"b")
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		tests = append(tests, struct{ name, path, want string }{"dir with " + c, dir + "/f", ""})
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := &event.Request{Tool: "Write", Input: json.RawMessage(`{}`), Detail: event.Detail{Kind: "write", Path: tc.path}}
			got, ok := ruleContent(r)
			if got != tc.want || ok != (tc.want != "") {
				t.Errorf("ruleContent(%s) = %q,%v want %q", tc.path, got, ok, tc.want)
			}
			res, note, err := permissionResult(r, event.Decision{Verdict: "allow_session"})
			if err != nil {
				t.Fatal(err)
			}
			if _, has := res["updatedPermissions"]; has != (tc.want != "") || (note == "") != (tc.want != "") {
				t.Errorf("%s: updatedPermissions=%v note=%q", tc.path, has, note)
			}
		})
	}
}

func TestBashSessionRuleDowngrades(t *testing.T) {
	for _, cmd := range []string{"bash -c x", "sh -c x", "env x", "xargs x", "find . -exec x", "python3 x", "node x", "nix run x", "git push"} {
		t.Run(cmd, func(t *testing.T) {
			in, err := json.Marshal(map[string]string{"command": cmd})
			if err != nil {
				t.Fatal(err)
			}
			r := &event.Request{ID: "r", Tool: "Bash", Input: in, Detail: event.Detail{Kind: "bash", Command: cmd}}
			res, note, err := permissionResult(r, event.Decision{Verdict: "allow_session"})
			if err != nil {
				t.Fatal(err)
			}
			if got, want := asJSON(t, res), asJSON(t, allow(in)); !reflect.DeepEqual(got, want) {
				t.Errorf("got %v want allow once %v", got, want)
			}
			if note == "" {
				t.Error("want downgrade note")
			}
		})
	}
}

func TestSessionRulesKeptForWebAndMCP(t *testing.T) {
	tests := []struct {
		req  *event.Request
		rule string
	}{
		{&event.Request{Tool: "WebFetch", Detail: event.Detail{Kind: "web", Domain: "example.com"}},
			`{"toolName":"WebFetch","ruleContent":"domain:example.com"}`},
		{&event.Request{Tool: "WebFetch", Detail: event.Detail{Kind: "web", URL: "https://example.org/x"}},
			`{"toolName":"WebFetch","ruleContent":"domain:example.org"}`},
		{&event.Request{Tool: "mcp__x__y", Detail: event.Detail{Kind: "mcp", Server: "x"}},
			`{"toolName":"mcp__x__y"}`},
	}
	for _, tc := range tests {
		res, note, err := permissionResult(tc.req, event.Decision{Verdict: "allow_session"})
		if err != nil || note != "" {
			t.Fatalf("%s: note %q err %v", tc.req.Tool, note, err)
		}
		want := jsonOf(t, `[{"type":"addRules","rules":[`+tc.rule+`],"behavior":"allow","destination":"session"}]`)
		if got := asJSON(t, res["updatedPermissions"]); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %v want %v", tc.req.Tool, got, want)
		}
	}
}

func TestUnknownControlRequestRepliesAndSurfaces(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	eng, err := New(event.Options{Argv: []string{exe}, SessionID: "sess-x", Work: t.TempDir(), Env: []string{fakeEnv + "=elicit"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := eng.Send("hi"); err != nil {
		t.Fatal(err)
	}
	var sawErr bool
	var result string
	timeout := time.After(30 * time.Second)
loop:
	for {
		select {
		case ev, ok := <-eng.Events():
			if !ok {
				break loop
			}
			switch ev.Kind {
			case event.KindUnknownRequest:
				sawErr = ev.Text == "unsupported control_request elicitation"
			case event.KindTurnEnd:
				result = ev.Text
				_ = eng.Close()
			case event.KindInit, event.KindTurnStart, event.KindText, event.KindToolStart, event.KindToolResult, event.KindPermission, event.KindRetry, event.KindError, event.KindExit, event.KindBlocked:
			}
		case <-timeout:
			t.Fatal("child blocked: no reply to unsupported control_request")
		}
	}
	if !sawErr {
		t.Error("missing KindUnknownRequest for elicitation")
	}
	if want := "error|el-1|unsupported by crew sup"; result != want {
		t.Errorf("child saw %q, want %q", result, want)
	}
}

func TestCancelClosesChildGracefully(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	eng, err := New(event.Options{Argv: []string{exe}, SessionID: "sess-x", Work: t.TempDir(), Env: []string{fakeEnv + "=1"}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	cancel()
	// Well inside closeGrace: the child saw EOF on stdin, not SIGKILL.
	deadline := time.After(closeGrace / 2)
	for {
		select {
		case ev, ok := <-eng.Events():
			if !ok {
				t.Fatal("events closed without Exit")
			}
			if ev.Kind != event.KindExit {
				continue
			}
			// The fake exits 2 on EOF before its first frame.
			if ev.Text != "exit status 2" {
				t.Fatalf("exit %q, want the child's own EOF exit", ev.Text)
			}
			return
		case <-deadline:
			t.Fatal("child still running after ctx cancel")
		}
	}
}

func TestCancelReturnsCleanExit(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	eng, err := New(event.Options{Argv: []string{exe}, SessionID: "sess-x", Work: t.TempDir(), Env: []string{fakeEnv + "=eof0"}})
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
			t.Fatalf("Wait after cancel: %v, want nil (child exited 0 on EOF)", err)
		}
	case <-time.After(closeGrace / 2):
		t.Fatal("child still running after ctx cancel")
	}
}

func TestPermissionClass(t *testing.T) {
	for file, want := range map[string]event.Class{
		"perm_bash": event.ClassPermission, "perm_mcp": event.ClassPermission,
		"perm_ask": event.ClassQuestion, "perm_plan": event.ClassPlan,
	} {
		evs := decodeFile(t, file)
		one(t, evs, event.KindPermission)
		if got := evs[0].Req.Class; got != want {
			t.Errorf("%s: class %q want %q", file, got, want)
		}
		if len(evs[0].Req.Input) == 0 {
			t.Errorf("%s: no input bytes", file)
		}
	}
}

func TestAppliedVerdict(t *testing.T) {
	eng, err := New(event.Options{Argv: []string{"claude"}, SessionID: "s"})
	if err != nil {
		t.Fatal(err)
	}
	a, ok := eng.(interface {
		AppliedVerdict(*event.Request, event.Decision) event.Verdict
	})
	if !ok {
		t.Fatal("claude engine does not report applied verdicts")
	}
	bash := &event.Request{Tool: "Bash", Detail: event.Detail{Kind: "bash", Command: "touch x"}}
	web := &event.Request{Tool: "WebFetch", Detail: event.Detail{Kind: "web", Domain: "example.com"}}
	tests := []struct {
		req  *event.Request
		in   event.Verdict
		want event.Verdict
	}{
		{bash, "allow_session", "allow_once"},
		{web, "allow_session", "allow_session"},
		{bash, "allow_once", "allow_once"},
		{bash, "deny", "deny"},
	}
	for _, tc := range tests {
		if got := a.AppliedVerdict(tc.req, event.Decision{Verdict: tc.in}); got != tc.want {
			t.Errorf("%s %s applied %s, want %s", tc.req.Tool, tc.in, got, tc.want)
		}
	}
}

func startFake(t *testing.T, mode string, frames event.FrameLog) event.Engine {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	eng, err := New(event.Options{Argv: []string{exe}, SessionID: "sess-x", Work: t.TempDir(), Env: []string{fakeEnv + "=" + mode}, Frames: frames})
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
	eng := startFake(t, "eof0", nil)
	for fd, flag := range map[int]int{0: os.O_WRONLY, 1: os.O_RDONLY} {
		p := fmt.Sprintf("/proc/%d/fd/%d", eng.Pid(), fd)
		if f, err := os.OpenFile(p, flag, 0); err == nil {
			_ = f.Close()
			t.Errorf("reopened %s", p)
		}
	}
}

func TestCloseNotStalledByBlockedWrite(t *testing.T) {
	old := closeGrace
	closeGrace = 300 * time.Millisecond
	t.Cleanup(func() { closeGrace = old })
	frames := &frameRecorder{}
	eng := startFake(t, "noread", frames)
	go func() { _ = eng.Send(strings.Repeat("y", 4<<20)) }()
	for !slices.Contains(frames.dirs(), "out") {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	closed := make(chan struct{})
	go func() { _ = eng.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		_ = eng.Kill()
		<-closed
		t.Fatal("Close stalled behind a blocked stdin write")
	}
}

func TestLongStderrLineDoesNotWedge(t *testing.T) {
	frames := &frameRecorder{}
	eng := startFake(t, "bigerr", frames)
	var turnEnd bool
	timeout := time.After(20 * time.Second)
	for {
		select {
		case ev, ok := <-eng.Events():
			if !ok {
				if !turnEnd {
					t.Error("stdout frame after the long stderr line never arrived")
				}
				if got := frames.logged("stderr"); len(got) != 2 || !strings.HasSuffix(got[0], `[clipped]"`) || got[1] != `"after-long-line"` {
					t.Errorf("stderr frames %d (notes %q), want the clipped line then after-long-line", len(got), frames.logged("stderr_error"))
				}
				return
			}
			turnEnd = turnEnd || ev.Kind == event.KindTurnEnd
		case <-timeout:
			t.Fatal("child wedged writing a long stderr line")
		}
	}
}

func TestWebRuleDomainValidated(t *testing.T) {
	tests := []struct{ domain, url, want string }{
		{"*", "", ""},
		{"*.com", "", ""},
		{"a?b.com", "", ""},
		{"EXAMPLE.com", "", "domain:example.com"},
		{"", "https://*.com/x", ""},
		{"", "https://EXAMPLE.org/x", "domain:example.org"},
	}
	eng, err := New(event.Options{Argv: []string{"claude"}, SessionID: "s"})
	if err != nil {
		t.Fatal(err)
	}
	applied := eng.(interface {
		AppliedVerdict(*event.Request, event.Decision) event.Verdict
	})
	for _, tc := range tests {
		r := &event.Request{Tool: "WebFetch", Detail: event.Detail{Kind: "web", Domain: tc.domain, URL: tc.url}}
		got, ok := ruleContent(r)
		if got != tc.want || ok != (tc.want != "") {
			t.Errorf("ruleContent(%q,%q) = %q,%v want %q", tc.domain, tc.url, got, ok, tc.want)
		}
		wantV := event.Verdict("allow_once")
		if tc.want != "" {
			wantV = "allow_session"
		}
		if v := applied.AppliedVerdict(r, event.Decision{Verdict: "allow_session"}); v != wantV {
			t.Errorf("AppliedVerdict(%q,%q) = %s want %s", tc.domain, tc.url, v, wantV)
		}
	}
}

func TestPermissionDecisionFields(t *testing.T) {
	// The recorded perm_* fixtures carry blocked_path but no decision_reason keys,
	// so the decision fields are also covered with inline frames.
	tests := []struct {
		name, file, line, reason, reasonType, blocked string
	}{
		{name: "recorded bash", file: "perm_bash", blocked: "/work/made-by-probe.txt"},
		{name: "recorded write", file: "perm_write", blocked: "/outside/w.txt"},
		{name: "recorded read keys absent", file: "perm_read"},
		{name: "other", line: `{"type":"control_request","request_id":"req-d1","request":{"subtype":"can_use_tool","tool_name":"Write","input":{"file_path":"/x"},"decision_reason":"needs review","decision_reason_type":"other","tool_use_id":"toolu_d1"}}`, reason: "needs review", reasonType: "other"},
		{name: "workingDir", line: `{"type":"control_request","request_id":"req-d2","request":{"subtype":"can_use_tool","tool_name":"Write","input":{"file_path":"/x"},"decision_reason":"outside working directory","decision_reason_type":"workingDir","blocked_path":"/x","tool_use_id":"toolu_d2"}}`, reason: "outside working directory", reasonType: "workingDir", blocked: "/x"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var evs []event.Event
			if tc.file != "" {
				evs = decodeFile(t, tc.file)
			} else {
				var err error
				evs, err = Decode([]byte(tc.line), time.Unix(0, 0))
				if err != nil {
					t.Fatal(err)
				}
			}
			one(t, evs, event.KindPermission)
			r := evs[0].Req
			if r.DecisionReason != tc.reason || r.DecisionReasonType != tc.reasonType || r.BlockedPath != tc.blocked {
				t.Errorf("reason %q type %q blocked %q; want %q %q %q", r.DecisionReason, r.DecisionReasonType, r.BlockedPath, tc.reason, tc.reasonType, tc.blocked)
			}
		})
	}
}
