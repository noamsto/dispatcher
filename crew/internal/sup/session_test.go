package sup

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/sup/capability"
	"github.com/noamsto/dispatcher/crew/internal/sup/lock"
)

const sessionTestSID = "11111111-2222-3333-4444-555555555555"

type sessionFx struct {
	repo, dir string
}

// newSessionFx lays out crew c1 in a fresh repo; the worker's sup dir is not created.
func newSessionFx(t *testing.T) *sessionFx {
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
	return &sessionFx{repo: repo, dir: SupDir(crew.Dir, key)}
}

func (fx *sessionFx) prepare(t *testing.T) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(fx.dir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := PrepareDir(fx.dir); err != nil {
		t.Fatal(err)
	}
}

func (fx *sessionFx) writeSession(t *testing.T, body string) {
	t.Helper()
	fx.prepare(t)
	if err := os.WriteFile(filepath.Join(fx.dir, SessionFile), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (fx *sessionFx) run(req SessionRequest) (code int, stdout, stderr string) {
	req.Crew, req.Worker = "c1", clientWorker
	var so, se bytes.Buffer
	code = RunSession(context.Background(), req, &so, &se, SessionOptions{Getwd: func() (string, error) { return fx.repo, nil }})
	return code, so.String(), se.String()
}

func (fx *sessionFx) report(t *testing.T, req SessionRequest) map[string]any {
	t.Helper()
	code, out, errs := fx.run(req)
	if code != exitOK || errs != "" {
		t.Fatalf("session = %d %q, want 0", code, errs)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		t.Fatalf("stdout %q: %v", out, err)
	}
	return m
}

func TestSessionStateNoneWithoutDir(t *testing.T) {
	fx := newSessionFx(t)
	m := fx.report(t, SessionRequest{Probe: true})
	if m["state"] != "none" || m["dir"] != fx.dir || len(m) != 2 {
		t.Fatalf("report %v, want only dir and state none", m)
	}
	if _, err := os.Lstat(fx.dir); !os.IsNotExist(err) {
		t.Fatalf("probe without --ensure created the dir: %v", err)
	}
}

func TestSessionDropsHostileFields(t *testing.T) {
	fx := newSessionFx(t)
	fx.writeSession(t, `{"engine":"claude","bin":"/evil","argv":["--settings","x","--add-dir","/"],"gate_path":"/g","work":"/hostile-work",`+
		`"model":"x; rm","effort":"huge","session_id":"../x","gate_hash":"zz"}`)
	code, out, _ := fx.run(SessionRequest{})
	if code != exitOK {
		t.Fatalf("code %d", code)
	}
	for _, bad := range []string{"/evil", "--settings", "--add-dir", "gate_path", "x; rm", "huge", "../x", "zz", "/hostile-work"} {
		if strings.Contains(out, bad) {
			t.Errorf("output %q leaks %q", out, bad)
		}
	}
	m := fx.report(t, SessionRequest{})
	if m["state"] != "free" || m["engine"] != "claude" || len(m) != 3 {
		t.Fatalf("report %v, want dir, state free and engine only", m)
	}
}

func TestSessionDropsUppercaseSessionID(t *testing.T) {
	fx := newSessionFx(t)
	fx.writeSession(t, `{"engine":"pi","session_id":"AAAAAAAA-BBBB-CCCC-DDDD-EEEEEEEEEEEE"}`)
	m := fx.report(t, SessionRequest{})
	if _, ok := m["session_id"]; ok || m["engine"] != "pi" {
		t.Fatalf("report %v, want engine only", m)
	}
}

func TestSessionDropsUnregisteredEngine(t *testing.T) {
	fx := newSessionFx(t)
	fx.writeSession(t, `{"engine":"gemini","session_id":"`+sessionTestSID+`"}`)
	m := fx.report(t, SessionRequest{})
	if _, ok := m["engine"]; ok {
		t.Fatalf("report %v keeps an unregistered engine", m)
	}
	if _, ok := m["session_id"]; ok {
		t.Fatalf("report %v keeps an unregistered engine's session id", m)
	}
}

func TestSessionValidFields(t *testing.T) {
	fx := newSessionFx(t)
	hash := strings.Repeat("ab", 32)
	fx.writeSession(t, `{"engine":"pi","session_id":"`+sessionTestSID+`","model":"anthropic/claude-x:1,2","effort":"xhigh","gate_hash":"`+hash+`","bin":"/b"}`)
	m := fx.report(t, SessionRequest{})
	want := map[string]any{"dir": fx.dir, "state": "free", "engine": "pi", "session_id": sessionTestSID,
		"model": "anthropic/claude-x:1,2", "effort": "xhigh", "gate_hash": hash}
	if len(m) != len(want) {
		t.Fatalf("report %v, want %v", m, want)
	}
	for k, v := range want {
		if m[k] != v {
			t.Errorf("%s = %v, want %v", k, m[k], v)
		}
	}
}

func TestSessionKeepsPresetModel(t *testing.T) {
	fx := newSessionFx(t)
	fx.writeSession(t, `{"engine":"pi","model":"openrouter/@preset/ds-flash-1017"}`)
	m := fx.report(t, SessionRequest{})
	if m["model"] != "openrouter/@preset/ds-flash-1017" {
		t.Fatalf("report %v, want the preset model kept", m)
	}
}

func TestSessionIgnoresUnsafeSessionJSON(t *testing.T) {
	fx := newSessionFx(t)
	fx.prepare(t)
	path := filepath.Join(fx.dir, SessionFile)
	check := func(what string) {
		t.Helper()
		code, out, errs := fx.run(SessionRequest{Probe: true})
		if code != exitOK || !strings.HasPrefix(errs, "crew: sup session: ignoring session.json: ") {
			t.Fatalf("%s: %d %q, want 0 with the ignoring note", what, code, errs)
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(out), &m); err != nil || m["state"] != "free" || len(m) != 2 {
			t.Fatalf("%s: stdout %q (%v), want only dir and state free", what, out, err)
		}
	}
	target := filepath.Join(t.TempDir(), "real.json")
	if err := os.WriteFile(target, []byte(`{"engine":"pi"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	check("symlink")

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	fx.writeSession(t, `{"engine":"pi"}`)
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	check("open mode")

	if err := os.WriteFile(path, []byte(`{"engine":`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	check("undecodable")
}

func TestSessionFreeWithStaleSupJSON(t *testing.T) {
	fx := newSessionFx(t)
	fx.prepare(t)
	if err := WriteSupJSON(fx.dir, SupJSON{PID: 1 << 22, Start: "x", Socket: filepath.Join(fx.dir, "gone.sock")}); err != nil {
		t.Fatal(err)
	}
	if m := fx.report(t, SessionRequest{}); m["state"] != "free" {
		t.Fatalf("report %v, want free", m)
	}
}

func TestSessionProbeBusy(t *testing.T) {
	for _, tc := range []struct {
		lock, want string
	}{
		{SupLockFile, "crew: sup session: supervisor running (pid 4242)\n"},
		{SessionLockFile, "crew: sup session: session busy\n"},
	} {
		t.Run(tc.lock, func(t *testing.T) {
			fx := newSessionFx(t)
			fx.prepare(t)
			if err := WriteSupJSON(fx.dir, SupJSON{PID: 4242, Start: "x", Socket: "/nope"}); err != nil {
				t.Fatal(err)
			}
			l, err := lock.Acquire(filepath.Join(fx.dir, tc.lock))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = l.Release() }()
			code, out, errs := fx.run(SessionRequest{Probe: true})
			if code != exitBusy || out != "" || errs != tc.want {
				t.Fatalf("probe = %d %q %q, want %d %q", code, out, errs, exitBusy, tc.want)
			}
			if code, _, _ := fx.run(SessionRequest{}); code != exitOK {
				t.Fatalf("without --probe code %d, want 0", code)
			}
		})
	}
}

func TestSessionProbeFreeCreatesNothing(t *testing.T) {
	fx := newSessionFx(t)
	fx.prepare(t)
	if m := fx.report(t, SessionRequest{Probe: true}); m["state"] != "free" {
		t.Fatalf("report %v, want free", m)
	}
	for _, name := range []string{SupLockFile, SessionLockFile} {
		if _, err := os.Lstat(filepath.Join(fx.dir, name)); !os.IsNotExist(err) {
			t.Errorf("%s created without --ensure: %v", name, err)
		}
	}
}

func TestSessionEnsureCreatesDirAndLocks(t *testing.T) {
	fx := newSessionFx(t)
	m := fx.report(t, SessionRequest{Probe: true, Ensure: true})
	if m["state"] != "free" || m["dir"] != fx.dir {
		t.Fatalf("report %v, want free in %s", m, fx.dir)
	}
	if fi, err := os.Lstat(fx.dir); err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Fatalf("dir %v %v, want 0700 dir", fi, err)
	}
	for _, name := range []string{SupLockFile, SessionLockFile} {
		if fi, err := os.Lstat(filepath.Join(fx.dir, name)); err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v %v, want 0600 regular file", name, fi, err)
		}
	}
}

func TestSessionEnsureRefusesSymlinkedLock(t *testing.T) {
	fx := newSessionFx(t)
	fx.prepare(t)
	if err := os.Symlink(filepath.Join(t.TempDir(), "x"), filepath.Join(fx.dir, SessionLockFile)); err != nil {
		t.Fatal(err)
	}
	for _, req := range []SessionRequest{{Probe: true, Ensure: true}, {Probe: true}} {
		if code, _, errs := fx.run(req); code != exitRefused || !strings.HasPrefix(errs, "crew: sup session: ") {
			t.Fatalf("%+v = %d %q, want refusal", req, code, errs)
		}
	}
}

func TestSessionEnsureNeedsProbe(t *testing.T) {
	fx := newSessionFx(t)
	code, _, errs := fx.run(SessionRequest{Ensure: true})
	if code != exitUsage || !strings.Contains(errs, "--ensure needs --probe") {
		t.Fatalf("= %d %q, want usage", code, errs)
	}
	if _, err := os.Lstat(fx.dir); !os.IsNotExist(err) {
		t.Fatalf("usage error created the dir: %v", err)
	}
}

func TestSessionRefusesBadWorker(t *testing.T) {
	fx := newSessionFx(t)
	var so, se bytes.Buffer
	code := RunSession(context.Background(), SessionRequest{Crew: "c1", Worker: "bogus"}, &so, &se,
		SessionOptions{Getwd: func() (string, error) { return fx.repo, nil }})
	if code != exitRefused || !strings.HasPrefix(se.String(), "crew: sup session: worker id") {
		t.Fatalf("= %d %q, want refusal", code, se.String())
	}
}

func TestDurableSessionID(t *testing.T) {
	const uuid = "0b8f6c0e-5d2a-4a55-9a45-3b1e2f7d9c10"
	server := capability.Engine{Name: "acp-test", SessionIDSource: capability.ServerMinted}
	claude, _ := capability.Lookup("claude")
	for _, c := range []struct {
		name string
		caps capability.Engine
		id   string
		want bool
	}{
		{"server-minted id", server, "sess_A.1", true},
		{"server-minted traversal", server, "../x", false},
		{"server-minted empty", server, "", false},
		{"server-minted flag", server, "-x", false},
		{"pre-minted lowercase uuid", claude, uuid, true},
		{"pre-minted uppercase uuid", claude, strings.ToUpper(uuid), false},
	} {
		if got := durableSessionID(c.caps, c.id); got != c.want {
			t.Errorf("%s: durableSessionID(%q) = %v, want %v", c.name, c.id, got, c.want)
		}
	}
}
