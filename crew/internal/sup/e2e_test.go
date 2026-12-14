package sup

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/sup/approver"
	"github.com/noamsto/dispatcher/crew/internal/sup/event"
)

// The end-to-end tests run the supervisor as a re-exec of the test binary
// (TestHelperE2ESupRun calling RunRun) so the test process is a non-descendant
// peer, and fake engine children as further re-execs. Every helper returns at
// once unless e2eOutEnv is set.

const (
	e2eOutEnv      = "SUP_E2E_OUT" // dir for child.log and peer.out; marks a helper process
	e2eCrewEnv     = "SUP_E2E_CREW"
	e2eWorkerEnv   = "SUP_E2E_WORKER"
	e2eEngineEnv   = "SUP_E2E_ENGINE"
	e2eWorkEnv     = "SUP_E2E_WORK"
	e2eEscalate    = "SUP_E2E_ESCALATE"
	e2ePeerReqEnv  = "SUP_E2E_PEER_REQ"
	e2eGateEnv     = "SUP_E2E_GATE"
	e2eGateSHAEnv  = "SUP_E2E_GATE_SHA256"
	e2ePolicyEnv   = "SUP_E2E_POLICY"
	e2eApproverEnv = "SUP_E2E_APPROVER" // the verifier path the helper supervisor pins

	e2eSession = "0b8f4f0e-6c3a-4d6e-9d0a-5b1c2d3e4f50"
	e2eCrew    = "e2e1"
	e2eWorker  = "worker:feat/e2e#s1"
)

// e2eEscalatePolicy escalates every request to a human.
type e2eEscalatePolicy struct{}

func (e2eEscalatePolicy) Decide(*event.Request) Outcome {
	return Outcome{Escalate: true, Reason: "e2e"}
}

func (e2eEscalatePolicy) Recheck(*event.Request, event.Decision) error { return nil }

func e2eNoTTY() (io.ReadWriteCloser, error) { return nil, errors.New("e2e: no terminal") }

// TestHelperE2ESupRun is a re-exec helper, not a test: it is `crew sup run`
// over a fake engine child.
func TestHelperE2ESupRun(t *testing.T) {
	if os.Getenv(e2eOutEnv) == "" {
		t.Skip("helper process only")
	}
	engine := os.Getenv(e2eEngineEnv)
	req := RunRequest{
		Crew: os.Getenv(e2eCrewEnv), Worker: os.Getenv(e2eWorkerEnv), Engine: engine,
		Work: os.Getenv(e2eWorkEnv), Session: e2eSession,
		Argv: []string{os.Args[0], "-test.run=^TestHelperE2EFake" + strings.ToUpper(engine[:1]) + engine[1:] + "$", "--"},
	}
	if p := os.Getenv(e2ePolicyEnv); p != "" {
		req.Policy = p
		if p == "tool" {
			req.Branch = workerBranch(req.Worker)
		}
	}
	o := RunOptions{
		Build:        Build{GatePath: os.Getenv(e2eGateEnv), GateSHA256: os.Getenv(e2eGateSHAEnv)},
		GrantRoots:   func(context.Context) ([]string, error) { return nil, nil },
		ApproverPath: func() (string, error) { return os.Getenv(e2eApproverEnv), nil },
		// The helper inherits the test's TMUX_PANE: never stamp the live pane.
		Tmux: &fakeTmux{},
	}
	if os.Getenv(e2eEscalate) == "1" {
		o.Policy = e2eEscalatePolicy{}
	}
	os.Exit(RunRun(context.Background(), req, os.Stdout, os.Stderr, o))
}

// TestHelperE2EPeerRespond is a re-exec helper, not a test: a child of the
// engine calling `crew sup respond`.
func TestHelperE2EPeerRespond(t *testing.T) {
	req := os.Getenv(e2ePeerReqEnv)
	if req == "" {
		t.Skip("helper process only")
	}
	var so, se bytes.Buffer
	code := RunVerb(context.Background(), VerbRequest{
		Verb: "respond", Worker: os.Getenv(e2eWorkerEnv), Crew: os.Getenv(e2eCrewEnv),
		Req: req, Verdict: "deny", Reason: "from child",
	}, &so, &se, VerbOptions{TTY: e2eNoTTY, ApproverPath: func() (string, error) {
		return filepath.Join(os.Getenv(e2eOutEnv), "no-approver"), nil
	}})
	fmt.Printf("exit=%d\n%s%s", code, so.String(), se.String())
	os.Exit(0)
}

func e2eArg(flags ...string) string {
	for i, a := range os.Args {
		if slices.Contains(flags, a) && i+1 < len(os.Args) {
			return os.Args[i+1]
		}
	}
	return ""
}

func e2eEmit(m map[string]any) {
	b, err := json.Marshal(m)
	if err != nil {
		os.Exit(2)
	}
	_, _ = fmt.Fprintln(os.Stdout, string(b))
}

// e2eLog records what the fake child observed, for the test to read.
func e2eLog(line string) {
	f, err := os.OpenFile(filepath.Join(os.Getenv(e2eOutEnv), "child.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		os.Exit(2)
	}
	_, _ = fmt.Fprintln(f, line)
	_ = f.Close()
}

// e2eStartPeer runs the peer-respond helper as a child of this fake engine
// and stores what it printed.
func e2eStartPeer(req string) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperE2EPeerRespond$")
	cmd.Env = append(os.Environ(), e2ePeerReqEnv+"="+req)
	out, err := cmd.CombinedOutput()
	if err != nil {
		out = append(out, []byte("helper: "+err.Error())...)
	}
	_ = os.WriteFile(filepath.Join(os.Getenv(e2eOutEnv), "peer.out"), out, 0o600)
}

func e2eScanner() *bufio.Scanner {
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	return sc
}

// TestHelperE2EFakeClaude is a re-exec helper, not a test: a stream-json
// speaker. It emits init, echoes a user message as a turn, raises a
// permission request on "ask" and a question on "question", starts the
// peer-respond helper on "child-respond <req>", holds the turn open on
// "hold", honours interrupt and exits 0 on stdin EOF.
func TestHelperE2EFakeClaude(t *testing.T) {
	if os.Getenv(e2eOutEnv) == "" {
		t.Skip("helper process only")
	}
	e2eEmit(map[string]any{"type": "system", "subtype": "init", "session_id": e2eArg("--session-id", "--resume")})
	say := func(text string) {
		e2eEmit(map[string]any{"type": "assistant", "message": map[string]any{
			"content": []any{map[string]any{"type": "text", "text": text}},
		}})
	}
	finish := func(isErr bool) {
		sub := "success"
		if isErr {
			sub = "error_during_execution"
		}
		e2eEmit(map[string]any{"type": "result", "subtype": sub, "is_error": isErr, "result": ""})
	}
	pending := map[string]string{}
	seq := 0
	open := false
	request := func(kind, tool string, input map[string]any) {
		seq++
		id := fmt.Sprintf("rq-%d", seq)
		pending[id] = kind
		e2eEmit(map[string]any{"type": "control_request", "request_id": id, "request": map[string]any{
			"subtype": "can_use_tool", "tool_name": tool, "input": input, "tool_use_id": "toolu_" + id,
		}})
	}

	sc := e2eScanner()
	for sc.Scan() {
		var f struct {
			Type    string `json:"type"`
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
			RequestID string `json:"request_id"`
			Response  struct {
				RequestID string `json:"request_id"`
				Response  struct {
					Behavior     string `json:"behavior"`
					Message      string `json:"message"`
					UpdatedInput struct {
						Answers json.RawMessage `json:"answers"`
					} `json:"updatedInput"`
				} `json:"response"`
			} `json:"response"`
		}
		if json.Unmarshal(sc.Bytes(), &f) != nil {
			continue
		}
		switch f.Type {
		case "user":
			var text string
			_ = json.Unmarshal(f.Message.Content, &text)
			open = true
			switch {
			case text == "hold":
			case text == "ask":
				request("perm", "Bash", map[string]any{"command": "touch e2e"})
			case text == "write":
				request("perm", "Write", map[string]any{"file_path": "/nonexistent/e2e"})
			case text == "question":
				request("question", "AskUserQuestion", map[string]any{"questions": []any{map[string]any{
					"question": "Pick a colour", "header": "Colour", "multiSelect": false,
					"options": []any{
						map[string]any{"label": "Teal", "description": "t"},
						map[string]any{"label": "Red", "description": "r"},
					},
				}}})
			case strings.HasPrefix(text, "child-respond "):
				e2eStartPeer(strings.TrimPrefix(text, "child-respond "))
			default:
				say("echo:" + text)
				finish(false)
				open = false
			}
		case "control_request":
			e2eLog("interrupt")
			e2eEmit(map[string]any{"type": "control_response", "response": map[string]any{
				"subtype": "success", "request_id": f.RequestID,
			}})
			if open {
				clear(pending)
				finish(true)
				open = false
			}
		case "control_response":
			kind := pending[f.Response.RequestID]
			delete(pending, f.Response.RequestID)
			r := f.Response.Response
			switch {
			case r.Behavior == "deny":
				e2eLog("decided deny " + r.Message)
				say("decided:deny:" + r.Message)
			case kind == "question":
				e2eLog("answered " + string(r.UpdatedInput.Answers))
				say("answered:" + string(r.UpdatedInput.Answers))
			default:
				e2eLog("decided " + r.Behavior)
				say("decided:" + r.Behavior)
			}
			finish(false)
			open = false
		}
	}
	os.Exit(0)
}

// TestHelperE2EFakePi is a re-exec helper, not a test: the pi rpc counterpart
// of TestHelperE2EFakeClaude.
func TestHelperE2EFakePi(t *testing.T) {
	if os.Getenv(e2eOutEnv) == "" {
		t.Skip("helper process only")
	}
	sid := e2eArg("--session-id")
	streaming := false
	seq := 0
	pending := map[string]string{}
	say := func(text string) {
		e2eEmit(map[string]any{"type": "message_end", "message": map[string]any{
			"role": "assistant", "stopReason": "stop",
			"content": []any{map[string]any{"type": "text", "text": text}},
		}})
	}
	settle := func(aborted bool) {
		streaming = false
		e2eEmit(map[string]any{"type": "agent_settled", "aborted": aborted})
	}
	selectReq := func(kind, title string, options []string) {
		seq++
		id := fmt.Sprintf("p%d", seq)
		pending[id] = kind
		e2eEmit(map[string]any{"type": "extension_ui_request", "id": id, "method": "select", "title": title, "options": options})
	}

	sc := e2eScanner()
	for sc.Scan() {
		var f struct {
			Type      string `json:"type"`
			Message   string `json:"message"`
			ID        string `json:"id"`
			Value     string `json:"value"`
			Cancelled bool   `json:"cancelled"`
		}
		if json.Unmarshal(sc.Bytes(), &f) != nil {
			continue
		}
		switch f.Type {
		case "get_state":
			e2eEmit(map[string]any{"type": "response", "command": "get_state", "success": true, "data": map[string]any{"sessionId": sid}})
		case "prompt", "steer":
			if f.Type == "prompt" {
				streaming = true
				e2eEmit(map[string]any{"type": "agent_start"})
			}
			switch {
			case f.Message == "hold":
			case f.Message == "ask":
				selectReq("perm", `hsup-permission {"kind":"bash","tool":"bash","command":"touch e2e","input":{"command":"touch e2e"}}`,
					[]string{"allow_once", "allow_session", "deny"})
			case f.Message == "write":
				selectReq("perm", `hsup-permission {"tool":"write","input":{"path":"/nonexistent/e2e"}}`,
					[]string{"allow_once", "allow_session", "deny"})
			case f.Message == "question":
				selectReq("question", `hsup-ask {"question":"Pick a colour","options":["Teal","Red"]}`, []string{"Teal", "Red"})
			case strings.HasPrefix(f.Message, "child-respond "):
				e2eStartPeer(strings.TrimPrefix(f.Message, "child-respond "))
			default:
				say("echo:" + f.Message)
				settle(false)
			}
		case "extension_ui_response":
			kind := pending[f.ID]
			delete(pending, f.ID)
			switch {
			case kind == "perm" && f.Value == "deny":
				seq++
				id := fmt.Sprintf("p%d", seq)
				pending[id] = "reason"
				e2eEmit(map[string]any{"type": "extension_ui_request", "id": id, "method": "input", "title": "hsup-deny-reason"})
			case kind == "reason":
				e2eLog("decided deny " + f.Value)
				say("decided:deny:" + f.Value)
				settle(false)
			case kind == "question" && f.Cancelled:
				e2eLog("cancelled")
				say("cancelled")
				settle(false)
			case kind == "question":
				e2eLog("answered " + f.Value)
				say("answered:" + f.Value)
				settle(false)
			default:
				e2eLog("decided " + f.Value)
				say("decided:" + f.Value)
				settle(false)
			}
		case "abort":
			e2eLog("abort")
			if streaming {
				clear(pending)
				settle(true)
			}
		}
	}
	os.Exit(0)
}

type e2eBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *e2eBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *e2eBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

// e2eFx is one isolated repo, crew and state for a supervisor subprocess.
type e2eFx struct {
	home, run, repo, out string
	crewDir, supDir, log string
	gate, gateSHA        string
	policy               string // RunRequest.Policy of the supervisors start launches
	approver             string // verifier path of the supervisors start launches and of fx.verb; absent by default
}

func newE2E(t *testing.T) *e2eFx {
	t.Helper()
	home, run := isolate(t)
	for _, k := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "CREW_ID"} {
		t.Setenv(k, "")
		if err := os.Unsetenv(k); err != nil {
			t.Fatal(err)
		}
	}
	repo, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(repo))
	if out, err := exec.Command("git", "-C", repo, "init", "-q").CombinedOutput(); err != nil {
		t.Skipf("git init: %v\n%s", err, out)
	}
	common := filepath.Join(repo, ".git")
	if err := os.MkdirAll(filepath.Join(common, "crew"), 0o755); err != nil {
		t.Fatal(err)
	}
	key, err := WorkerKey(e2eWorker)
	if err != nil {
		t.Fatal(err)
	}
	crewDir := filepath.Join(common, "crew", "crews", e2eCrew)
	gate := writeGate(t, "e2e gate")
	return &e2eFx{
		home: home, run: run, repo: repo, out: t.TempDir(),
		crewDir: crewDir, supDir: SupDir(crewDir, key), log: filepath.Join(common, "crew", "events.jsonl"),
		gate: gate.Path, gateSHA: gate.SHA256,
		approver: filepath.Join(t.TempDir(), "crew", "approver"),
	}
}

// e2eSup is a sup-run subprocess the test started.
type e2eSup struct {
	cmd    *exec.Cmd
	stderr *e2eBuf
	done   chan struct{}
	code   int
}

func (fx *e2eFx) command(engine string, escalate bool) (*exec.Cmd, *e2eBuf) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperE2ESupRun$")
	cmd.Env = append(os.Environ(),
		"HOME="+fx.home, "XDG_STATE_HOME="+filepath.Join(fx.home, "state"),
		"XDG_CACHE_HOME="+filepath.Join(fx.home, "cache"), "XDG_RUNTIME_DIR="+fx.run,
		e2eOutEnv+"="+fx.out, e2eCrewEnv+"="+e2eCrew, e2eWorkerEnv+"="+e2eWorker,
		e2eEngineEnv+"="+engine, e2eWorkEnv+"="+fx.repo, e2eEscalate+"="+map[bool]string{true: "1", false: "0"}[escalate],
		e2eGateEnv+"="+fx.gate, e2eGateSHAEnv+"="+fx.gateSHA, e2ePolicyEnv+"="+fx.policy,
		e2eApproverEnv+"="+fx.approver,
	)
	stderr := &e2eBuf{}
	cmd.Stderr = stderr
	cmd.WaitDelay = 5 * time.Second
	return cmd, stderr
}

// start launches a supervisor and tears it down at the end of the test: the
// stop verb, then SIGTERM, then SIGKILL, each to the pid this test started.
func (fx *e2eFx) start(t *testing.T, engine string, escalate bool) *e2eSup {
	t.Helper()
	cmd, stderr := fx.command(engine, escalate)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	s := &e2eSup{cmd: cmd, stderr: stderr, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		s.code = cmd.ProcessState.ExitCode()
		close(s.done)
	}()
	t.Cleanup(func() {
		exited := func(d time.Duration) bool {
			select {
			case <-s.done:
				return true
			case <-time.After(d):
				return false
			}
		}
		if exited(0) {
			return
		}
		fx.verb(VerbRequest{Verb: "stop"})
		if exited(10 * time.Second) {
			return
		}
		_ = cmd.Process.Signal(syscall.SIGTERM)
		if exited(10 * time.Second) {
			return
		}
		_ = cmd.Process.Kill()
		<-s.done
	})
	fx.ready(t, s)
	return s
}

type e2eOut struct {
	code     int
	out, err string
}

// verb runs one verb from the test process, which has no controlling tty to
// confirm on.
func (fx *e2eFx) verb(req VerbRequest) e2eOut { return fx.verbOn(req, e2eNoTTY) }

// verbOn runs one verb with tty as the human's terminal.
func (fx *e2eFx) verbOn(req VerbRequest, tty TTYOpener) e2eOut {
	req.Crew, req.Worker = e2eCrew, e2eWorker
	var so, se bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	code := RunVerb(ctx, req, &so, &se, VerbOptions{
		Getwd:        func() (string, error) { return fx.repo, nil },
		TTY:          tty,
		ApproverPath: func() (string, error) { return fx.approver, nil },
	})
	return e2eOut{code, so.String(), se.String()}
}

func (fx *e2eFx) must(t *testing.T, req VerbRequest) string {
	t.Helper()
	r := fx.verb(req)
	if r.code != 0 {
		t.Fatalf("%s: exit %d: %s", req.Verb, r.code, r.err)
	}
	return r.out
}

func (fx *e2eFx) refused(t *testing.T, req VerbRequest, want string) {
	t.Helper()
	r := fx.verb(req)
	if r.code == 0 || !strings.Contains(r.err, want) {
		t.Fatalf("%s: exit %d stdout %q stderr %q, want a refusal naming %q", req.Verb, r.code, r.out, r.err, want)
	}
}

func e2eWait(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (fx *e2eFx) ready(t *testing.T, s *e2eSup) {
	t.Helper()
	e2eWait(t, "supervisor ready", func() bool {
		select {
		case <-s.done:
			t.Fatalf("supervisor exited early (code %d): %s", s.code, s.stderr.String())
		default:
		}
		return fx.verb(VerbRequest{Verb: "status"}).code == 0
	})
}

func (fx *e2eFx) waitStatus(t *testing.T, want string) {
	t.Helper()
	e2eWait(t, "status naming "+want, func() bool {
		return strings.Contains(fx.verb(VerbRequest{Verb: "status"}).out, want)
	})
}

var e2ePendingLine = regexp.MustCompile(`(?m)^pending: (\S+) (\S+) `)

// pending waits for an open escalation and returns its id and class.
func (fx *e2eFx) pending(t *testing.T) (id, class string) {
	t.Helper()
	e2eWait(t, "a pending request", func() bool {
		m := e2ePendingLine.FindStringSubmatch(fx.verb(VerbRequest{Verb: "status"}).out)
		if m == nil {
			return false
		}
		id, class = m[1], m[2]
		return true
	})
	return id, class
}

func (fx *e2eFx) readOut(name string) string {
	b, _ := os.ReadFile(filepath.Join(fx.out, name))
	return string(b)
}

func (fx *e2eFx) waitOut(t *testing.T, name, want string) {
	t.Helper()
	e2eWait(t, name+" naming "+want, func() bool { return strings.Contains(fx.readOut(name), want) })
}

func e2eField(out, key string) string {
	for line := range strings.SplitSeq(out, "\n") {
		if v, ok := strings.CutPrefix(line, key+": "); ok {
			return v
		}
	}
	return ""
}

func (fx *e2eFx) stop(t *testing.T, s *e2eSup) {
	t.Helper()
	fx.must(t, VerbRequest{Verb: "stop"})
	select {
	case <-s.done:
	case <-time.After(20 * time.Second):
		t.Fatal("supervisor still running after stop")
	}
	if s.code != 0 {
		t.Fatalf("supervisor exit %d: %s", s.code, s.stderr.String())
	}
}

func (fx *e2eFx) journal(t *testing.T, kind string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, m := range readRows(t, filepath.Join(fx.supDir, JournalFile)) {
		if m["kind"] == kind {
			out = append(out, m)
		}
	}
	return out
}

// exitedRows counts the worker's exited status rows on the crew log.
func (fx *e2eFx) exitedRows(t *testing.T) int {
	t.Helper()
	b, err := os.ReadFile(fx.log)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for line := range strings.SplitSeq(string(b), "\n") {
		var row struct {
			Kind string `json:"kind"`
			From string `json:"from"`
			Body struct {
				State string `json:"state"`
			} `json:"body"`
		}
		if json.Unmarshal([]byte(line), &row) == nil && row.Kind == "status" && row.From == e2eWorker && row.Body.State == "exited" {
			n++
		}
	}
	return n
}

func e2eWantAll(t *testing.T, what, got string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(got, w) {
			t.Errorf("%s lacks %q:\n%s", what, w, got)
		}
	}
}

func runE2EDefaultDeny(t *testing.T, engine, policy string) {
	fx := newE2E(t)
	fx.policy = policy
	s := fx.start(t, engine, false)

	st := fx.must(t, VerbRequest{Verb: "status"})
	e2eWantAll(t, "status", st, "state: running", "engine: "+engine, "turn: idle")

	out := fx.must(t, VerbRequest{Verb: "send", Text: "hello", Wait: true})
	e2eWantAll(t, "send", out, "delivered: between-turn", "origin: cli", "echo:hello")

	for range 2 {
		out := fx.must(t, VerbRequest{Verb: "send", Text: "ask", Wait: true})
		e2eWantAll(t, "send ask", out, "decided:deny", DefaultDenyReason)
	}
	e2eWantAll(t, "child log", fx.readOut("child.log"), "decided deny "+DefaultDenyReason)

	fx.must(t, VerbRequest{Verb: "send", Text: "hold"})
	fx.waitStatus(t, "turn: active")
	fx.must(t, VerbRequest{Verb: "interrupt"})
	fx.waitOut(t, "child.log", map[string]string{"claude": "interrupt", "pi": "abort"}[engine])
	fx.waitStatus(t, "turn: idle")

	if got := fx.must(t, VerbRequest{Verb: "pause"}); !strings.Contains(got, "state: paused") {
		t.Errorf("pause: %q", got)
	}
	fx.refused(t, VerbRequest{Verb: "send", Text: "x"}, "session paused")
	if got := fx.must(t, VerbRequest{Verb: "resume"}); !strings.Contains(got, "state: running") {
		t.Errorf("resume: %q", got)
	}
	out = fx.must(t, VerbRequest{Verb: "send", Text: "again", Wait: true})
	e2eWantAll(t, "send after resume", out, "echo:again")

	fx.stop(t, s)
	if n := fx.exitedRows(t); n != 1 {
		t.Errorf("exited rows = %d, want 1", n)
	}
	decisions := fx.journal(t, "decision")
	if len(decisions) != 2 {
		t.Fatalf("decision rows = %d, want one per request (2): %v", len(decisions), decisions)
	}
	for _, d := range decisions {
		if d["verdict"] != "deny" || d["reason"] != DefaultDenyReason || d["source"] != "policy" || d["class"] != string(event.ClassPermission) {
			t.Errorf("decision row %v, want a policy deny with the default reason", d)
		}
	}
	if rows := fx.journal(t, "escalate"); len(rows) != 0 {
		t.Errorf("default deny escalated: %v", rows)
	}
}

func TestRunDefaultDenyClaude(t *testing.T) { runE2EDefaultDeny(t, "claude", "") }

func TestRunDefaultDenyPi(t *testing.T) { runE2EDefaultDeny(t, "pi", "") }

func TestRunExplicitDenyAll(t *testing.T) { runE2EDefaultDeny(t, "claude", "deny-all") }

// TestRunToolPolicyDecides starts --policy tool: a permission request the
// tool policy would escalate (a write outside every root) is denied with the
// unattended reason instead, and a question still escalates.
func TestRunToolPolicyDecides(t *testing.T) {
	for engine, tool := range map[string]string{"claude": "Write", "pi": "write"} {
		t.Run(engine, func(t *testing.T) {
			fx := newE2E(t)
			fx.policy = "tool"
			s := fx.start(t, engine, false)

			fx.must(t, VerbRequest{Verb: "send", Text: "write"})
			fx.waitOut(t, "child.log", "decided deny outside the unattended policy: ")
			e2eWantAll(t, "child.log", fx.readOut("child.log"),
				`post blocked "permission: `+tool+` /nonexistent/e2e" and wait for the dispatcher`)
			fx.waitStatus(t, "turn: idle")

			fx.must(t, VerbRequest{Verb: "send", Text: "question"})
			if _, class := fx.pending(t); class != string(event.ClassQuestion) {
				t.Fatalf("pending class %q, want question", class)
			}
			fx.stop(t, s)

			if rows := fx.journal(t, "escalate"); len(rows) != 1 || rows[0]["class"] != string(event.ClassQuestion) {
				t.Errorf("escalate rows %v, want only the question", rows)
			}
			if rows := fx.journal(t, "decision"); len(rows) == 0 || rows[0]["source"] != "policy" || rows[0]["class"] != string(event.ClassPermission) {
				t.Errorf("decision rows %v, want the permission decided by policy", rows)
			}
		})
	}
}

func TestRunRespondCLITwin(t *testing.T) {
	answers := map[string]map[string]string{
		"claude": {"Pick a colour": "Teal"},
		"pi":     {"answer": "Teal"},
	}
	for _, engine := range []string{"claude", "pi"} {
		t.Run(engine, func(t *testing.T) {
			fx := newE2E(t)
			s := fx.start(t, engine, true)

			fx.must(t, VerbRequest{Verb: "send", Text: "ask"})
			id, class := fx.pending(t)
			if class != string(event.ClassPermission) {
				t.Fatalf("pending class %q", class)
			}
			shown := fx.must(t, VerbRequest{Verb: "show", Req: id})
			e2eWantAll(t, "show", shown, "class: permission", "touch e2e")
			digest := e2eField(shown, "digest")
			if digest == "" {
				t.Fatalf("show printed no digest:\n%s", shown)
			}

			fx.refused(t, VerbRequest{Verb: "respond", Req: id, Verdict: "allow_once", Digest: digest}, "no human confirmation")
			if got := fx.verb(VerbRequest{Verb: "status"}).out; !strings.Contains(got, "pending: "+id) {
				t.Errorf("refused allow settled the request:\n%s", got)
			}

			got := fx.must(t, VerbRequest{Verb: "respond", Req: id, Verdict: "deny", Reason: "not today"})
			if !strings.Contains(got, "applied: deny") {
				t.Errorf("respond deny: %q", got)
			}
			fx.waitOut(t, "child.log", "decided deny not today")
			fx.waitStatus(t, "turn: idle")

			fx.must(t, VerbRequest{Verb: "send", Text: "question"})
			id2, class2 := fx.pending(t)
			if class2 != string(event.ClassQuestion) || id2 == id {
				t.Fatalf("pending %q class %q", id2, class2)
			}
			got = fx.must(t, VerbRequest{Verb: "respond", Req: id2, Verdict: "answer", Answers: answers[engine]})
			if !strings.Contains(got, "applied: answer") {
				t.Errorf("respond answer: %q", got)
			}
			fx.waitOut(t, "child.log", "Teal")

			fx.stop(t, s)
			rows := fx.journal(t, "answer")
			if len(rows) != 2 {
				t.Fatalf("answer rows = %d, want 2: %v", len(rows), rows)
			}
			if rows[0]["verdict"] != "deny" || rows[0]["reason"] != "not today" || rows[1]["verdict"] != "answer" {
				t.Errorf("answer rows %v", rows)
			}
			for _, r := range rows {
				if r["descendant"] != false || r["check"] != "ok" {
					t.Errorf("answer row placed the test process wrongly: %v", r)
				}
			}
		})
	}
}

// TestRunRespondAllowHumanPath: a verifier on disk, a supervisor that pinned
// it, and a human typing the passphrase on the terminal get the allow applied.
func TestRunRespondAllowHumanPath(t *testing.T) {
	fx := newE2E(t)
	v, err := testVerifierFor()
	if err != nil {
		t.Fatal(err)
	}
	if err := approver.Write(fx.approver, v, false); err != nil {
		t.Fatal(err)
	}
	s := fx.start(t, "claude", true)

	fx.must(t, VerbRequest{Verb: "send", Text: "ask"})
	id, _ := fx.pending(t)
	shown := fx.must(t, VerbRequest{Verb: "show", Req: id})
	e2eWantAll(t, "show", shown, "approver: "+approver.Fingerprint(v.Key))
	digest := e2eField(shown, "digest")

	tty := &fakeTTY{in: strings.NewReader(testPassphrase + "\n")}
	r := fx.verbOn(VerbRequest{Verb: "respond", Req: id, Verdict: "allow_once", Digest: digest}, ttyOf(tty))
	if r.code != 0 || !strings.Contains(r.out, "applied: allow_once") {
		t.Fatalf("respond allow_once: exit %d stdout %q stderr %q", r.code, r.out, r.err)
	}
	fx.waitOut(t, "child.log", "decided allow")
	fx.stop(t, s)
}

func TestRunSecondSupervisorRefused(t *testing.T) {
	fx := newE2E(t)
	fx.start(t, "claude", false)

	cmd, stderr := fx.command("claude", false)
	done := make(chan error, 1)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		var ee *exec.ExitError
		if !errors.As(err, &ee) || ee.ExitCode() == 0 {
			t.Fatalf("second supervisor: %v, want a non-zero exit", err)
		}
	case <-time.After(20 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("second supervisor did not exit (killed: %v)", <-done)
	}
	if !strings.Contains(stderr.String(), "supervisor running") {
		t.Errorf("second supervisor stderr %q, want supervisor running", stderr.String())
	}
	e2eWantAll(t, "status of the first", fx.must(t, VerbRequest{Verb: "status"}), "state: running")
}

func TestRespondFromChildRefused(t *testing.T) {
	for _, engine := range []string{"claude", "pi"} {
		t.Run(engine, func(t *testing.T) {
			fx := newE2E(t)
			s := fx.start(t, engine, true)

			fx.must(t, VerbRequest{Verb: "send", Text: "ask"})
			id, _ := fx.pending(t)
			fx.must(t, VerbRequest{Verb: "send", Text: "child-respond " + id})
			fx.waitOut(t, "peer.out", "exit=")
			e2eWantAll(t, "peer.out", fx.readOut("peer.out"), "exit=1", "peer refused")
			if got := fx.verb(VerbRequest{Verb: "status"}).out; !strings.Contains(got, "pending: "+id) {
				t.Errorf("descendant respond settled the request:\n%s", got)
			}

			fx.must(t, VerbRequest{Verb: "respond", Req: id, Verdict: "deny", Reason: "from cli"})
			fx.stop(t, s)

			var refused []map[string]any
			for _, r := range fx.journal(t, "refused") {
				if r["req"] == id {
					refused = append(refused, r)
				}
			}
			if len(refused) != 1 || refused[0]["error"] != "peer refused" || refused[0]["descendant"] != true {
				t.Errorf("refused rows %v, want one descendant peer refusal", refused)
			}
			if rows := fx.journal(t, "answer"); len(rows) != 1 || rows[0]["reason"] != "from cli" {
				t.Errorf("answer rows %v, want only the cli deny", rows)
			}
		})
	}
}

func TestSignalTermPostsExitedOnce(t *testing.T) {
	fx := newE2E(t)
	s := fx.start(t, "claude", false)

	if err := s.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case <-s.done:
	case <-time.After(20 * time.Second):
		t.Fatal("supervisor ignored SIGTERM")
	}
	if s.code != 0 {
		t.Errorf("supervisor exit %d after SIGTERM, want 0: %s", s.code, s.stderr.String())
	}
	if n := fx.exitedRows(t); n != 1 {
		t.Errorf("exited rows = %d, want 1", n)
	}
	if _, err := os.Stat(filepath.Join(fx.supDir, SupFile)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("sup.json left behind: %v", err)
	}
}
