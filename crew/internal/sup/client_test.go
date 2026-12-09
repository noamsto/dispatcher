package sup

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/sup/approver"
	"github.com/noamsto/dispatcher/crew/internal/sup/capability"
)

const clientWorker = "worker:feat/x#s1"

// fakeSup is a control-socket server answering each request line with handle.
type fakeSup struct {
	mu    sync.Mutex
	calls []Request
}

func (f *fakeSup) count(verb string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.calls {
		if r.Verb == verb {
			n++
		}
	}
	return n
}

func (f *fakeSup) last(verb string) Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out Request
	for _, r := range f.calls {
		if r.Verb == verb {
			out = r
		}
	}
	return out
}

type clientFixture struct {
	repo, dir, sock string
	sup             *fakeSup
}

// newClientFixture lays out a layout-1 crew c1 in a fresh repo with a sup dir,
// sup.json and a unix socket served by handle.
func newClientFixture(t *testing.T, handle func(Request) Reply) *clientFixture {
	t.Helper()
	home, _ := isolate(t)

	repo := filepath.Join(home, "repo")
	if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	paths, err := bus.Locate(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	crew, err := paths.Crew("c1")
	if err != nil {
		t.Fatal(err)
	}
	key, err := WorkerKey(clientWorker)
	if err != nil {
		t.Fatal(err)
	}
	dir := SupDir(crew.Dir, key)
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := PrepareDir(dir); err != nil {
		t.Fatal(err)
	}
	sock, err := SocketPath(crew.Dir, key)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	if err := os.Chmod(sock, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteSupJSON(dir, SupJSON{PID: os.Getpid(), Start: "x", Socket: sock}); err != nil {
		t.Fatal(err)
	}
	f := &clientFixture{repo: repo, dir: dir, sock: sock, sup: &fakeSup{}}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				line, err := bufio.NewReader(c).ReadBytes('\n')
				if err != nil {
					return
				}
				var req Request
				if json.Unmarshal(line, &req) != nil {
					return
				}
				f.sup.mu.Lock()
				f.sup.calls = append(f.sup.calls, req)
				f.sup.mu.Unlock()
				rep := handle(req)
				if rep.V == 0 {
					rep.V = ProtocolV
				}
				b, _ := json.Marshal(rep)
				_, _ = c.Write(append(b, '\n'))
			}()
		}
	}()
	return f
}

func (f *clientFixture) verb(t *testing.T, req VerbRequest, o VerbOptions) (code int, stdout, stderr string) {
	t.Helper()
	if req.Worker == "" {
		req.Worker = clientWorker
	}
	req.Crew = "c1"
	o.Getwd = func() (string, error) { return f.repo, nil }
	if o.ApproverPath == nil {
		o.ApproverPath = approverAt(filepath.Join(f.repo, "no-approver"))
	}
	var so, se bytes.Buffer
	code = RunVerb(context.Background(), req, &so, &se, o)
	return code, so.String(), se.String()
}

const shownDigest = "d1g3st"

// showHandler serves a held permission request pinned to approver fingerprint
// fp and applies a respond only when its approval verifies against key.
func showHandler(fp string, key ed25519.PublicKey, applied *bool) func(Request) Reply {
	return func(r Request) Reply {
		switch r.Verb {
		case "show":
			return Reply{OK: true, Show: &Show{Class: "permission", Tool: "Bash", Input: json.RawMessage(`{"command":"ls"}`), EngineID: "r1", Digest: shownDigest, Approver: fp}}
		case "respond":
			if r.Approval == "" {
				return Reply{Error: "unconfirmed"}
			}
			if !approver.Verify(key, r.Req, shownDigest, r.Verdict, r.Approval) {
				return Reply{Error: "bad approval"}
			}
			*applied = true
			return Reply{OK: true, Applied: r.Verdict}
		}
		return Reply{OK: true}
	}
}

const testPassphrase = "correct horse battery staple"

// testVerifierFor derives the shared verifier once: a full-strength KDF run
// per test would dominate the package's time.
var testVerifierFor = sync.OnceValues(func() (approver.Verifier, error) {
	v, _, err := approver.New([]byte(testPassphrase), approver.MinIterations, rand.Reader)
	return v, err
})

func approverAt(path string) func() (string, error) {
	return func() (string, error) { return path, nil }
}

// writeApprover writes the shared verifier into a fresh dir and returns its path.
func writeApprover(t *testing.T) (string, approver.Verifier) {
	t.Helper()
	v, err := testVerifierFor()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "crew", "approver")
	if err := approver.Write(path, v, false); err != nil {
		t.Fatal(err)
	}
	return path, v
}

type fakeTTY struct {
	in  io.Reader
	out bytes.Buffer
}

func (f *fakeTTY) Read(p []byte) (int, error)  { return f.in.Read(p) }
func (f *fakeTTY) Write(p []byte) (int, error) { return f.out.Write(p) }
func (f *fakeTTY) Close() error                { return nil }

func ttyOf(f *fakeTTY) TTYOpener { return func() (io.ReadWriteCloser, error) { return f, nil } }

func respondAllow(digest string) VerbRequest {
	return VerbRequest{Verb: "respond", Req: "r1", Verdict: "allow_once", Digest: digest}
}

func TestClientRefusesOpenSocketMode(t *testing.T) {
	f := newClientFixture(t, func(Request) Reply { return Reply{OK: true} })
	if err := os.Chmod(f.sock, 0o666); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := f.verb(t, VerbRequest{Verb: "status"}, VerbOptions{})
	if code != 1 || !strings.Contains(stderr, "open to group or others") {
		t.Fatalf("code %d stderr %q", code, stderr)
	}
	if n := f.sup.count("status"); n != 0 {
		t.Fatalf("socket was called %d times", n)
	}
}

func TestClientRefusesOpenSocketDirMode(t *testing.T) {
	f := newClientFixture(t, func(Request) Reply { return Reply{OK: true} })
	if err := os.Chmod(filepath.Dir(f.sock), 0o755); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := f.verb(t, VerbRequest{Verb: "status"}, VerbOptions{})
	if code != 1 || !strings.Contains(stderr, "want 0700") {
		t.Fatalf("code %d stderr %q", code, stderr)
	}
	if n := f.sup.count("status"); n != 0 {
		t.Fatalf("socket was called %d times", n)
	}
}

func TestClientRefusesForeignOwner(t *testing.T) {
	f := newClientFixture(t, func(Request) Reply { return Reply{OK: true} })
	old := currentUID
	currentUID = func() int { return os.Getuid() + 1 }
	t.Cleanup(func() { currentUID = old })
	code, _, stderr := f.verb(t, VerbRequest{Verb: "status"}, VerbOptions{})
	if code != 1 || !strings.Contains(stderr, "not owned by uid") {
		t.Fatalf("code %d stderr %q", code, stderr)
	}
	if n := f.sup.count("status"); n != 0 {
		t.Fatalf("socket was called %d times", n)
	}
}

func TestClientNoSupervisor(t *testing.T) {
	f := newClientFixture(t, func(Request) Reply { return Reply{OK: true} })
	if err := os.Remove(filepath.Join(f.dir, SupFile)); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := f.verb(t, VerbRequest{Verb: "status"}, VerbOptions{})
	if code != 1 || !strings.Contains(stderr, "no supervisor running") {
		t.Fatalf("code %d stderr %q", code, stderr)
	}
}

func TestClientRefusesReplyV2(t *testing.T) {
	f := newClientFixture(t, func(Request) Reply { return Reply{V: 2, OK: true} })
	code, _, stderr := f.verb(t, VerbRequest{Verb: "status"}, VerbOptions{})
	if code != 1 || !strings.Contains(stderr, "protocol v2") {
		t.Fatalf("code %d stderr %q", code, stderr)
	}
}

func TestClientCallStampsVersion(t *testing.T) {
	f := newClientFixture(t, func(Request) Reply { return Reply{OK: true, State: "idle"} })
	rep, err := Call(context.Background(), f.sock, Request{Verb: "status"})
	if err != nil || !rep.OK || rep.State != "idle" {
		t.Fatalf("reply %+v err %v", rep, err)
	}
	if got := f.sup.last("status").V; got != ProtocolV {
		t.Fatalf("sent v%d", got)
	}
}

func TestRunVerbStatusPrintsReply(t *testing.T) {
	f := newClientFixture(t, func(Request) Reply {
		return Reply{
			OK: true, State: "idle", Engine: "claude", JournalDropped: 2, JournalError: "journal: disk full",
			Pending: []Pending{{Req: "r1", Class: "permission", Tool: "Bash", AgeS: 3}},
		}
	})
	code, stdout, _ := f.verb(t, VerbRequest{Verb: "status"}, VerbOptions{})
	if code != 0 || !strings.Contains(stdout, "state: idle") || !strings.Contains(stdout, "pending: r1 permission Bash") ||
		!strings.Contains(stdout, "journal_dropped: 2\n") || !strings.Contains(stdout, "journal_error: journal: disk full\n") {
		t.Fatalf("code %d stdout %q", code, stdout)
	}
}

func TestRunVerbServerRefusalExitsOne(t *testing.T) {
	f := newClientFixture(t, func(Request) Reply { return Reply{Error: "peer refused: descendant"} })
	code, _, stderr := f.verb(t, VerbRequest{Verb: "stop"}, VerbOptions{})
	if code != 1 || !strings.Contains(stderr, "peer refused: descendant") {
		t.Fatalf("code %d stderr %q", code, stderr)
	}
}

func TestRunVerbUsage(t *testing.T) {
	for name, req := range map[string]VerbRequest{
		"unknown verb":      {Verb: "bogus", Worker: clientWorker},
		"no worker":         {Verb: "status", Worker: ""},
		"send no text":      {Verb: "send", Worker: clientWorker},
		"show no req":       {Verb: "show", Worker: clientWorker},
		"respond no req":    {Verb: "respond", Worker: clientWorker, Verdict: "deny"},
		"bad verdict":       {Verb: "respond", Worker: clientWorker, Req: "r1", Verdict: "maybe"},
		"unconfirmed alone": {Verb: "pause", Worker: clientWorker, Unconfirmed: true},
	} {
		var se bytes.Buffer
		if code := RunVerb(context.Background(), req, io.Discard, &se, VerbOptions{}); code != 64 {
			t.Errorf("%s: code %d stderr %q", name, code, se.String())
		}
	}
}

func TestRunVerbSendWireFields(t *testing.T) {
	f := newClientFixture(t, func(Request) Reply { return Reply{OK: true, Delivered: "ok", Origin: "cli"} })
	code, stdout, _ := f.verb(t, VerbRequest{Verb: "send", Text: "hi", Wait: true}, VerbOptions{})
	got := f.sup.last("send")
	if code != 0 || got.Text != "hi" || !got.Wait || !strings.Contains(stdout, "origin: cli") {
		t.Fatalf("code %d wire %+v stdout %q", code, got, stdout)
	}
}

func TestAllowSignedApprovalApplied(t *testing.T) {
	var applied bool
	path, v := writeApprover(t)
	f := newClientFixture(t, showHandler(approver.Fingerprint(v.Key), v.Key, &applied))
	tty := &fakeTTY{in: strings.NewReader(testPassphrase + "\n")}
	code, stdout, stderr := f.verb(t, respondAllow(shownDigest), VerbOptions{TTY: ttyOf(tty), ApproverPath: approverAt(path)})
	if code != 0 || !applied || !strings.Contains(stdout, "applied: allow_once") {
		t.Fatalf("code %d applied %v stdout %q stderr %q", code, applied, stdout, stderr)
	}
	got := f.sup.last("respond")
	if !approver.Verify(v.Key, "r1", shownDigest, "allow_once", got.Approval) {
		t.Fatalf("respond approval %q does not verify against the verifier key", got.Approval)
	}
	shown := tty.out.String()
	if !strings.Contains(shown, `{"command":"ls"}`) || !strings.Contains(shown, shownDigest) || !strings.HasSuffix(shown, "passphrase to allow_once: ") {
		t.Fatalf("tty did not show input, digest and the passphrase prompt: %q", shown)
	}
	if strings.Contains(shown, testPassphrase) || strings.Contains(shown, "redacted below") {
		t.Fatalf("tty echoed the passphrase or warned of redactions when none were made: %q", shown)
	}
}

func TestTTYWarnsOfRedactedSpans(t *testing.T) {
	var applied bool
	path, v := writeApprover(t)
	fp := approver.Fingerprint(v.Key)
	f := newClientFixture(t, func(r Request) Reply {
		if r.Verb == "show" {
			return Reply{OK: true, Show: &Show{Class: "permission", Tool: "Bash", Input: json.RawMessage(`{"command":"curl -H 'Authorization: Bearer [redacted]'"}`),
				EngineID: "r1", Digest: shownDigest, Redacted: 1, Approver: fp}}
		}
		return showHandler(fp, v.Key, &applied)(r)
	})
	tty := &fakeTTY{in: strings.NewReader("")}
	f.verb(t, respondAllow(shownDigest), VerbOptions{TTY: ttyOf(tty), ApproverPath: approverAt(path)})
	shown := tty.out.String()
	warn := strings.Index(shown, "1 secret-shaped span(s) are redacted below")
	if warn < 0 || warn > strings.Index(shown, "input:") {
		t.Fatalf("tty did not warn of the redacted span before the input: %q", shown)
	}
}

func TestAllowRefusedLocally(t *testing.T) {
	path, v := writeApprover(t)
	fp := approver.Fingerprint(v.Key)
	open := func() (io.ReadWriteCloser, error) { return nil, errors.New("no tty") }
	cases := map[string]struct {
		pinned string
		path   string
		tty    TTYOpener
		want   []string
	}{
		"missing verifier":   {fp, filepath.Join(t.TempDir(), "nope"), ttyOf(&fakeTTY{in: strings.NewReader(testPassphrase + "\n")}), []string{"no human confirmation", "no approver key at", "run crew sup approver init on this host"}},
		"fingerprint":        {"0123456789abcdef", path, ttyOf(&fakeTTY{in: strings.NewReader(testPassphrase + "\n")}), []string{"approver key mismatch: supervisor pinned 0123456789abcdef, " + path + " holds " + fp}},
		"supervisor, no key": {"", path, ttyOf(&fakeTTY{in: strings.NewReader(testPassphrase + "\n")}), []string{"this supervisor started without an approver key; take over the worker to approve in its TUI"}},
		"tty open error":     {fp, path, open, []string{"no human confirmation", "no terminal"}},
		"empty input":        {fp, path, ttyOf(&fakeTTY{in: strings.NewReader("")}), []string{"no human confirmation"}},
		"blank line":         {fp, path, ttyOf(&fakeTTY{in: strings.NewReader("\n")}), []string{"no human confirmation"}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			var applied bool
			f := newClientFixture(t, showHandler(c.pinned, v.Key, &applied))
			code, _, stderr := f.verb(t, respondAllow(shownDigest), VerbOptions{TTY: c.tty, ApproverPath: approverAt(c.path)})
			if code != 1 || applied || f.sup.count("respond") != 0 {
				t.Fatalf("code %d applied %v respond %d stderr %q", code, applied, f.sup.count("respond"), stderr)
			}
			for _, w := range c.want {
				if !strings.Contains(stderr, w) {
					t.Errorf("stderr %q lacks %q", stderr, w)
				}
			}
		})
	}
}

func TestAllowWrongPassphraseRefusedLocally(t *testing.T) {
	var applied bool
	path, v := writeApprover(t)
	f := newClientFixture(t, showHandler(approver.Fingerprint(v.Key), v.Key, &applied))
	tty := &fakeTTY{in: strings.NewReader("not the right passphrase\n")}
	code, _, stderr := f.verb(t, respondAllow(shownDigest), VerbOptions{TTY: ttyOf(tty), ApproverPath: approverAt(path)})
	if code != 1 || !strings.Contains(stderr, "no human confirmation: wrong passphrase") {
		t.Fatalf("code %d stderr %q", code, stderr)
	}
	if n := f.sup.count("respond"); n != 0 {
		t.Fatalf("respond called %d times", n)
	}
}

func TestTTYDigestMismatchNeverOpensTerminal(t *testing.T) {
	var applied bool
	f := newClientFixture(t, showHandler("", nil, &applied))
	opened := false
	open := func() (io.ReadWriteCloser, error) {
		opened = true
		return &fakeTTY{in: strings.NewReader("yes\n")}, nil
	}
	code, _, stderr := f.verb(t, respondAllow("other"), VerbOptions{TTY: open})
	if code != 1 || !strings.Contains(stderr, "digest mismatch") || opened || f.sup.count("respond") != 0 {
		t.Fatalf("code %d opened %v stderr %q", code, opened, stderr)
	}
}

func TestTTYDenyAndAnswerSkipConfirmation(t *testing.T) {
	var applied bool
	f := newClientFixture(t, showHandler("", nil, &applied))
	open := func() (io.ReadWriteCloser, error) { return nil, errors.New("no tty") }
	for _, verdict := range []string{"deny", "answer"} {
		req := VerbRequest{Verb: "respond", Req: "r1", Verdict: verdict, Reason: "no"}
		code, _, stderr := f.verb(t, req, VerbOptions{TTY: open})
		// The fake server refuses unconfirmed responds; the point is that the
		// client sent one without asking a human.
		if code != 1 || !strings.Contains(stderr, "unconfirmed") {
			t.Fatalf("%s: code %d stderr %q", verdict, code, stderr)
		}
	}
	if f.sup.count("show") != 0 || f.sup.count("respond") != 2 {
		t.Fatalf("show %d respond %d", f.sup.count("show"), f.sup.count("respond"))
	}
}

func TestRunRunValidation(t *testing.T) {
	isolate(t)
	dir := t.TempDir()
	ok := RunRequest{
		Crew: "c1", Worker: "worker:feat/x#s1", Engine: "claude", Work: dir,
		Session: "0b8f6c0e-5d2a-4a55-9a45-3b1e2f7d9c10", Argv: []string{"claude"},
	}
	with := func(mod func(*RunRequest)) RunRequest {
		r := ok
		mod(&r)
		return r
	}
	cases := map[string]struct {
		req  RunRequest
		code int
		want string
	}{
		"no crew":         {with(func(r *RunRequest) { r.Crew = "" }), 64, "--crew is required"},
		"no work":         {with(func(r *RunRequest) { r.Work = "" }), 64, "--work is required"},
		"bad worker":      {with(func(r *RunRequest) { r.Worker = "feat/x" }), 64, "worker id"},
		"bad engine":      {with(func(r *RunRequest) { r.Engine = "gemini" }), 64, "claude or grok or pi"},
		"bad session":     {with(func(r *RunRequest) { r.Session = "nope" }), 64, "not a UUID"},
		"missing session": {with(func(r *RunRequest) { r.Session = "" }), 64, "--session is required"},
		"empty argv":      {with(func(r *RunRequest) { r.Argv = nil }), 64, "no engine command"},
		"owned claude":    {with(func(r *RunRequest) { r.Argv = []string{"claude", "-p"} }), 1, "owned"},
		"owned pi":        {with(func(r *RunRequest) { r.Engine = "pi"; r.Argv = []string{"pi", "--mode", "rpc"} }), 1, "owned"},
		"prompt is dir":   {with(func(r *RunRequest) { r.PromptFile = dir }), 1, "not a regular file"},
		"prompt absent":   {with(func(r *RunRequest) { r.PromptFile = filepath.Join(dir, "nope") }), 1, "--prompt-file"},
	}
	for name, c := range cases {
		var se bytes.Buffer
		code := RunRun(context.Background(), c.req, io.Discard, &se, RunOptions{})
		if code != c.code || !strings.Contains(se.String(), c.want) {
			t.Errorf("%s: code %d stderr %q, want %d %q", name, code, se.String(), c.code, c.want)
		}
	}
}

func TestSessionUsage(t *testing.T) {
	server := capability.Engine{Name: "acp-test", SessionIDSource: capability.ServerMinted}
	claude, _ := capability.Lookup("claude")
	for _, c := range []struct {
		name    string
		caps    capability.Engine
		session string
		resume  bool
		want    string // "" is ok
	}{
		{"server-minted omitted", server, "", false, ""},
		{"server-minted omitted with resume", server, "", true, "--session is required"},
		{"server-minted id without resume", server, "sess_ABC.123", false, "--session needs --resume"},
		{"server-minted id with resume", server, "sess_ABC.123", true, ""},
		{"server-minted traversal", server, "../x", false, "is not a session id"},
		{"server-minted space", server, "a b", false, "is not a session id"},
		{"server-minted flag", server, "-x", false, "is not a session id"},
		{"pre-minted omitted", claude, "", false, "--session is required"},
		{"pre-minted malformed", claude, "nope", false, "not a UUID"},
		{"pre-minted uuid", claude, "0b8f6c0e-5d2a-4a55-9a45-3b1e2f7d9c10", false, ""},
	} {
		got := sessionUsage(c.caps, c.session, c.resume)
		if c.want == "" && got != "" || !strings.Contains(got, c.want) {
			t.Errorf("%s: sessionUsage = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestRunRunUnknownCrewRefused(t *testing.T) {
	isolate(t)
	repo := filepath.Join(t.TempDir(), "repo")
	if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	req := RunRequest{
		Crew: "bad id", Worker: clientWorker, Engine: "claude", Work: repo,
		Session: "0b8f6c0e-5d2a-4a55-9a45-3b1e2f7d9c10", Argv: []string{"claude"},
	}
	var se bytes.Buffer
	if code := RunRun(context.Background(), req, io.Discard, &se, RunOptions{}); code != 1 || !strings.Contains(se.String(), "invalid crew id") {
		t.Fatalf("code %d stderr %q", code, se.String())
	}
}

func readLogRows(t *testing.T, path string) []map[string]any {
	t.Helper()
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var rows []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, m)
	}
	return rows
}

func TestBusPosterWritesDispatchNotifyRow(t *testing.T) {
	log := filepath.Join(t.TempDir(), "events.jsonl")
	p := busPoster{log: log, crew: "c1", worker: clientWorker}
	if err := p.Exited(context.Background()); err != nil {
		t.Fatal(err)
	}
	rows := readLogRows(t, log)
	if len(rows) != 1 {
		t.Fatalf("rows %v", rows)
	}
	r := rows[0]
	body, _ := r["body"].(map[string]any)
	if r["crew_id"] != "c1" || r["from"] != clientWorker || r["to"] != "dispatcher:c1" || r["kind"] != "status" ||
		len(body) != 1 || body["state"] != "exited" || r["ts"] == nil || len(r) != 6 {
		t.Fatalf("row %v", r)
	}
}

func TestBusPosterSkipsWhenNewestOwnStatusTerminal(t *testing.T) {
	for state, wantRows := range map[string]int{
		"done": 3, "failed": 3, "exited": 3, "migrated": 3, "working": 4, "blocked": 4,
	} {
		log := filepath.Join(t.TempDir(), "events.jsonl")
		row := func(from, st string) string {
			b, _ := json.Marshal(map[string]any{"ts": 1, "crew_id": "c1", "from": from, "to": "dispatcher:c1", "kind": "status", "body": map[string]any{"state": st}})
			return string(b)
		}
		// An older terminal row of ours and a newer terminal row of someone else
		// must not decide; only our newest does.
		for _, l := range []string{row(clientWorker, "done"), row(clientWorker, state), row("worker:other", "done")} {
			if err := bus.Append(log, l); err != nil {
				t.Fatal(err)
			}
		}
		p := busPoster{log: log, crew: "c1", worker: clientWorker}
		if err := p.Exited(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := len(readLogRows(t, log)); got != wantRows {
			t.Errorf("newest %s: %d rows, want %d", state, got, wantRows)
		}
	}
}

func TestPrintShowRedactedCount(t *testing.T) {
	for _, n := range []int{0, 2} {
		var buf bytes.Buffer
		printReply(&buf, "show", Reply{OK: true, Show: &Show{Class: "permission", Tool: "Bash",
			Input: json.RawMessage(`{"command":"true"}`), EngineID: "r1", Digest: shownDigest, Redacted: n}})
		out := buf.String()
		line := strings.Index(out, "redacted: 2\n")
		switch {
		case n == 0 && strings.Contains(out, "redacted:"):
			t.Fatalf("printed a redacted line with no redactions: %q", out)
		case n == 2 && (line < strings.Index(out, "digest:") || line > strings.Index(out, "input:")):
			t.Fatalf("want redacted: 2 between digest and input: %q", out)
		}
	}
}
