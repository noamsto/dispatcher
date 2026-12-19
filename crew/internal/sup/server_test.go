package sup

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/proc/proctest"
	"github.com/noamsto/dispatcher/crew/internal/sup/approver"
	"github.com/noamsto/dispatcher/crew/internal/sup/capability"
	"github.com/noamsto/dispatcher/crew/internal/sup/event"
	"github.com/noamsto/dispatcher/crew/internal/sup/lock"
	"github.com/noamsto/dispatcher/crew/internal/sup/peer"
)

const (
	testPeerPID  = 4242
	testChildPID = 5100
	holdLockEnv  = "SUP_TEST_HOLD_LOCK"
)

// TestHelperHoldLock is a re-exec helper, not a test: it holds the lock named
// by holdLockEnv until stdin closes.
func TestHelperHoldLock(t *testing.T) {
	path := os.Getenv(holdLockEnv)
	if path == "" {
		t.Skip("helper process only")
	}
	l, err := lock.Acquire(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("locked")
	_, _ = io.ReadAll(os.Stdin)
	_ = l.Release()
	os.Exit(0)
}

// holdLock holds path from another process until the returned func runs.
func holdLock(t *testing.T, path string) (release func()) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperHoldLock$")
	cmd.Env = append(os.Environ(), holdLockEnv+"="+path)
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	release = func() {
		once.Do(func() {
			_ = stdin.Close()
			kill := time.AfterFunc(5*time.Second, func() { _ = cmd.Process.Kill() })
			defer kill.Stop()
			if err := cmd.Wait(); err != nil {
				t.Errorf("lock helper: %v", err)
			}
		})
	}
	t.Cleanup(release)
	if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || line != "locked\n" {
		t.Fatalf("lock helper: %q %v", line, err)
	}
	return release
}

type testPin struct{ alive bool }

func (p testPin) Alive() bool  { return p.alive }
func (p testPin) Close() error { return nil }

// testSource is the peer every test connection presents: pid testPeerPID,
// our uid, a live pin, its own process group.
type testSource struct {
	mu      sync.Mutex
	uid     int
	pgid    int
	dead    bool
	tty     bool
	credErr error
}

func (s *testSource) Creds(*net.UnixConn) (int, int, peer.Pin, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.credErr != nil {
		return 0, 0, nil, s.credErr
	}
	return testPeerPID, s.uid, testPin{alive: !s.dead}, nil
}

func (s *testSource) RequiresPin() bool { return true }

func (s *testSource) PGID(int) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pgid, nil
}

func (s *testSource) HasTTY(int) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tty, nil
}

func (s *testSource) set(f func(*testSource)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f(s)
}

// peerTable places testPeerPID under 4000 under init, outside the
// supervisor's tree; every pid, ours included, has a start token.
func peerTable() *proctest.Table {
	return tableOf(map[int]int{testPeerPID: 4000, 4000: 1})
}

// descendantTable puts the supervisor itself on the peer's chain.
func descendantTable() *proctest.Table {
	self := os.Getpid()
	return tableOf(map[int]int{testPeerPID: self, self: 4000, 4000: 1})
}

func tableOf(links map[int]int) *proctest.Table {
	t := proctest.New(map[int]bool{1: true, os.Getpid(): true}, links)
	for pid, p := range t.Procs {
		p.Start = "s" + strconv.Itoa(pid)
		p.Comm = "crew"
		t.Procs[pid] = p
	}
	return t
}

type testPoster struct {
	mu       sync.Mutex
	n        int
	check    func()
	rows     [][2]string // state, detail
	relaunch [][2]string // stage, session id
	own      [2]string   // state, source of a row the worker posted itself
	ownAt    int         // len(rows) when own was posted; a later sup row supersedes it
}

// workerPosts records a status row the worker (or its watchdog) posted.
func (p *testPoster) workerPosts(state, source string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.own, p.ownAt = [2]string{state, source}, len(p.rows)
}

func (p *testPoster) Relaunch(_ context.Context, stage, sid string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.relaunch = append(p.relaunch, [2]string{stage, sid})
	return nil
}

func (p *testPoster) relaunches() [][2]string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.relaunch)
}

func (p *testPoster) Exited(context.Context) error {
	p.mu.Lock()
	p.n++
	check := p.check
	p.mu.Unlock()
	if check != nil {
		check()
	}
	return nil
}

func (p *testPoster) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.n
}

func (p *testPoster) Status(_ context.Context, state, detail string, _ bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.rows = append(p.rows, [2]string{state, detail})
	return nil
}

func (p *testPoster) Msg(context.Context, string) error { return nil }

// NewestOwn is the newest row this poster wrote, or the worker's own when newer.
func (p *testPoster) NewestOwn(context.Context) (string, string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.own[0] != "" && p.ownAt == len(p.rows) {
		return p.own[0], p.own[1]
	}
	if len(p.rows) == 0 {
		return "", ""
	}
	return p.rows[len(p.rows)-1][0], supSource
}

// statuses is each status row but the start row as "<state> <detail>".
func (p *testPoster) statuses() []string {
	var out []string
	for _, r := range p.all() {
		if !strings.HasPrefix(r, "working sup: start ") {
			out = append(out, r)
		}
	}
	return out
}

// starts is each `sup: start` row's detail.
func (p *testPoster) starts() []string {
	var out []string
	for _, r := range p.all() {
		if d, ok := strings.CutPrefix(r, "working sup: start "); ok {
			out = append(out, "sup: start "+d)
		}
	}
	return out
}

func (p *testPoster) all() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for _, r := range p.rows {
		out = append(out, r[0]+" "+r[1])
	}
	return out
}

type supHarness struct {
	cfg    Config
	dir    string
	sock   string
	src    *testSource
	poster *testPoster
	key    ed25519.PrivateKey // signs allows; its public half is Config.Approver

	mu    sync.Mutex
	fakes []*fakeEngine
	opts  []event.Options

	cancel context.CancelFunc
	done   chan struct{}
	err    error
}

// newHarness builds an isolated config for a fake engine; mod adjusts it
// before Serve.
func newHarness(t *testing.T, mod func(*Config)) *supHarness {
	t.Helper()
	home, _ := isolate(t)

	work := filepath.Join(home, "work")
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	h := &supHarness{
		src:    &testSource{uid: os.Getuid(), pgid: testPeerPID},
		poster: &testPoster{},
		key:    key,
		done:   make(chan struct{}),
	}
	h.cfg = Config{
		Crew:   bus.Crew{ID: "c1", Dir: filepath.Join(home, "crew")},
		Worker: "worker:feat/x#s1",
		Engine: "fake",
		Opts: event.Options{
			Argv: []string{"fake-engine", "--model", "opus", "--effort=high"},
			Work: work, SessionID: "sess-1",
		},
		Policy:    DenyAll{},
		Poster:    h.poster,
		Factory:   h.factory,
		Peers:     h.src,
		Proc:      peerTable(),
		Grace:     time.Second,
		Heartbeat: time.Hour,
		Approver:  pub,
	}
	if mod != nil {
		mod(&h.cfg)
	}
	wkey, err := WorkerKey(h.cfg.Worker)
	if err != nil {
		t.Fatal(err)
	}
	h.dir = SupDir(h.cfg.Crew.Dir, wkey)
	return h
}

// sign is the approval the human's passphrase would produce for this allow.
func (h *supHarness) sign(id, digest, verdict string) string {
	return base64.StdEncoding.EncodeToString(ed25519.Sign(h.key, approver.Message(id, digest, verdict)))
}

func (h *supHarness) factory(o event.Options) (event.Engine, error) {
	f := newFake(o)
	f.pid = testChildPID
	h.mu.Lock()
	h.fakes = append(h.fakes, f)
	h.opts = append(h.opts, o)
	h.mu.Unlock()
	return f, nil
}

func (h *supHarness) fake(i int) *fakeEngine {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.fakes[i]
}

func (h *supHarness) opt(i int) event.Options {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.opts[i]
}

func (h *supHarness) launches() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.fakes)
}

func startHarness(t *testing.T, mod func(*Config)) *supHarness {
	t.Helper()
	h := newHarness(t, mod)
	h.start(t)
	return h
}

// start runs Serve and returns once sup.json names the bound socket.
func (h *supHarness) start(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	go func() {
		h.err = h.cfg.Serve(ctx)
		close(h.done)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-h.done:
		case <-time.After(10 * time.Second):
			t.Error("Serve did not return after cancel")
		}
	})
	deadline := time.Now().Add(5 * time.Second)
	for {
		select {
		case <-h.done:
			t.Fatalf("Serve returned during start: %v", h.err)
		default:
		}
		if sj, err := ReadSupJSON(h.dir); err == nil {
			h.sock = sj.Socket
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("supervisor did not come up")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (h *supHarness) wait(t *testing.T) error {
	t.Helper()
	select {
	case <-h.done:
		return h.err
	case <-time.After(10 * time.Second):
		t.Fatal("Serve did not return")
		return nil
	}
}

func (h *supHarness) call(t *testing.T, req Request) Reply {
	t.Helper()
	if req.V == 0 {
		req.V = ProtocolV
	}
	return callSock(t, h.sock, req)
}

func callSock(t *testing.T, sock string, req Request) Reply {
	t.Helper()
	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	if err := json.NewEncoder(c).Encode(req); err != nil {
		t.Fatal(err)
	}
	var rep Reply
	if err := json.NewDecoder(c).Decode(&rep); err != nil {
		t.Fatalf("%s: %v", req.Verb, err)
	}
	if rep.V != ProtocolV {
		t.Fatalf("reply v = %d", rep.V)
	}
	return rep
}

func (h *supHarness) ok(t *testing.T, req Request) Reply {
	t.Helper()
	rep := h.call(t, req)
	if !rep.OK {
		t.Fatalf("%s refused: %s", req.Verb, rep.Error)
	}
	return rep
}

func (h *supHarness) refusedWith(t *testing.T, req Request, want string) {
	t.Helper()
	rep := h.call(t, req)
	if rep.OK || !strings.Contains(rep.Error, want) {
		t.Fatalf("%s = %+v, want refusal naming %q", req.Verb, rep, want)
	}
}

func (h *supHarness) rows(t *testing.T, kind string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, m := range readRows(t, filepath.Join(h.dir, JournalFile)) {
		if m["kind"] == kind {
			out = append(out, m)
		}
	}
	return out
}

func (h *supHarness) session(t *testing.T) Session {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(h.dir, SessionFile))
	if err != nil {
		t.Fatal(err)
	}
	var s Session
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

const forkedID = "0f0e0d0c-0b0a-4908-8706-050403020100"

// fork has engine i report id in an init, as an adapter does when the child
// forks its session, and waits until status names it.
func (h *supHarness) fork(t *testing.T, i int, id string) {
	t.Helper()
	f := h.fake(i)
	f.setSession(id)
	f.emit(event.Event{Kind: event.KindInit, SessionID: id})
	eventually(t, "session "+id, func() bool { return h.call(t, Request{Verb: "status"}).SessionID == id })
}

func wantPerm(t *testing.T, path string, perm os.FileMode) os.FileInfo {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != perm {
		t.Errorf("%s mode %v, want %v", path, fi.Mode().Perm(), perm)
	}
	return fi
}

func wantGone(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%s still present: %v", path, err)
	}
}

// wantFree takes and releases path, proving no one holds it.
func wantFree(t *testing.T, path string) {
	t.Helper()
	l, err := lock.Acquire(path)
	if err != nil {
		t.Fatalf("%s not released: %v", path, err)
	}
	_ = l.Release()
}

func TestServeStartWritesFiles(t *testing.T) {
	h := newHarness(t, func(c *Config) {
		p := filepath.Join(t.TempDir(), "prompt")
		if err := os.WriteFile(p, []byte("hello"), 0o600); err != nil {
			t.Fatal(err)
		}
		c.PromptFile = p
	})
	h.start(t)

	wantPerm(t, filepath.Dir(h.dir), 0o700)
	if fi := wantPerm(t, h.dir, 0o700); !fi.IsDir() {
		t.Fatalf("%s not a dir", h.dir)
	}
	for _, name := range []string{SupLockFile, SessionLockFile, SessionFile, SupFile, JournalFile} {
		if fi := wantPerm(t, filepath.Join(h.dir, name), 0o600); !fi.Mode().IsRegular() {
			t.Errorf("%s not regular", name)
		}
	}
	if fi := wantPerm(t, h.sock, 0o600); fi.Mode()&os.ModeSocket == 0 {
		t.Errorf("%s not a socket", h.sock)
	}

	sj, err := ReadSupJSON(h.dir)
	if err != nil {
		t.Fatal(err)
	}
	if sj.PID != os.Getpid() || sj.Start != "s"+strconv.Itoa(os.Getpid()) || sj.V != ProtocolV {
		t.Errorf("sup.json = %+v", sj)
	}
	s := h.session(t)
	if s.Engine != "fake" || s.Worker != "worker:feat/x#s1" || s.LaunchSessionID != "sess-1" ||
		s.SessionID != "sess-1" || s.Bin != "fake-engine" || s.Model != "opus" || s.Effort != "high" ||
		s.Work != h.cfg.Opts.Work || s.Sup.PID != os.Getpid() || s.Sup.Ended {
		t.Errorf("session.json = %+v", s)
	}
	eventually(t, "prompt sent", func() bool {
		f := h.fake(0)
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.sent) == 1 && f.sent[0] == "hello"
	})
	if rows := h.rows(t, "start"); len(rows) != 1 || rows[0]["engine"] != "fake" {
		t.Errorf("start rows = %v", rows)
	}
}

func TestServeChildInheritsOnlySessionLock(t *testing.T) {
	h := startHarness(t, func(c *Config) {
		c.Opts.Inherit = []*os.File{os.Stdout}
	})
	o := h.opt(0)
	if len(o.Inherit) != 1 {
		t.Fatalf("child inherits %d files, want session.lock only", len(o.Inherit))
	}
	got, err := o.Inherit[0].Stat()
	if err != nil {
		t.Fatal(err)
	}
	sess, _ := os.Stat(filepath.Join(h.dir, SessionLockFile))
	sup, _ := os.Stat(filepath.Join(h.dir, SupLockFile))
	if !os.SameFile(got, sess) || os.SameFile(got, sup) {
		t.Fatalf("inherited %s, want session.lock and never sup.lock", o.Inherit[0].Name())
	}
	if o.SessionID != "sess-1" || o.Resume || o.Work != h.cfg.Opts.Work {
		t.Fatalf("launch options = %+v", o)
	}
}

func TestServeSecondRefusedSupervisorRunning(t *testing.T) {
	h := startHarness(t, nil)
	paths := []string{filepath.Join(h.dir, SupFile), filepath.Join(h.dir, SessionFile), h.sock}
	before := map[string]os.FileInfo{}
	for _, p := range paths {
		fi, err := os.Lstat(p)
		if err != nil {
			t.Fatal(err)
		}
		before[p] = fi
	}

	second := h.cfg
	second.Factory = func(event.Options) (event.Engine, error) {
		t.Error("second supervisor launched a child")
		return nil, errors.New("no")
	}
	second.Poster = &testPoster{}
	err := second.Serve(t.Context())
	if want := fmt.Sprintf("supervisor running (pid %d)", os.Getpid()); err == nil || err.Error() != want {
		t.Fatalf("second Serve = %v, want %q", err, want)
	}
	for _, p := range paths {
		fi, err := os.Lstat(p)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if !os.SameFile(fi, before[p]) || !fi.ModTime().Equal(before[p].ModTime()) {
			t.Errorf("%s changed by the refused supervisor", p)
		}
	}
	if second.Poster.(*testPoster).count() != 0 {
		t.Error("refused supervisor posted exited")
	}
	h.ok(t, Request{Verb: "status"})
}

func TestServeSessionBusy(t *testing.T) {
	h := newHarness(t, nil)
	if err := PrepareDir(h.dir); err != nil {
		t.Fatal(err)
	}
	holdLock(t, filepath.Join(h.dir, SessionLockFile))
	err := h.cfg.Serve(t.Context())
	if err == nil || err.Error() != "session busy" {
		t.Fatalf("Serve = %v, want session busy", err)
	}
	if h.launches() != 0 {
		t.Error("child launched without session.lock")
	}
	wantGone(t, filepath.Join(h.dir, SupFile))
	wantGone(t, filepath.Join(h.dir, SessionFile))
	wantFree(t, filepath.Join(h.dir, SupLockFile))
}

func TestTeardownLeadPostsExitedOnce(t *testing.T) {
	h := newHarness(t, nil)
	// Runs on the supervisor's goroutine, so it reports with t.Error only.
	h.poster.check = func() {
		// Posted after the socket, sup.json and session.lock are gone and
		// session.json is ended, before sup.lock is closed.
		wantGone(t, h.sock)
		wantGone(t, filepath.Join(h.dir, SupFile))
		if l, err := lock.Acquire(filepath.Join(h.dir, SessionLockFile)); err != nil {
			t.Errorf("session.lock held at post: %v", err)
		} else {
			_ = l.Release()
		}
		var s Session
		b, err := os.ReadFile(filepath.Join(h.dir, SessionFile))
		if err == nil {
			err = json.Unmarshal(b, &s)
		}
		if err != nil || !s.Sup.Ended {
			t.Errorf("exited posted before session.json was ended: %+v %v", s, err)
		}
		if _, err := lock.Acquire(filepath.Join(h.dir, SupLockFile)); !errors.Is(err, lock.ErrHeld) {
			t.Errorf("sup.lock not held at post: %v", err)
		}
	}
	h.start(t)
	rep := h.ok(t, Request{Verb: "stop"})
	if rep.State != stateStopping {
		t.Errorf("stop reply = %+v", rep)
	}
	if err := h.wait(t); err != nil {
		t.Fatalf("clean stop returned %v", err)
	}
	if n := h.poster.count(); n != 1 {
		t.Fatalf("exited posted %d times, want 1", n)
	}
	wantGone(t, h.sock)
	wantGone(t, filepath.Join(h.dir, SupFile))
	if !h.session(t).Sup.Ended {
		t.Error("session.json not ended")
	}
	wantFree(t, filepath.Join(h.dir, SupLockFile))
	wantFree(t, filepath.Join(h.dir, SessionLockFile))

	var kinds []string
	for _, m := range readRows(t, filepath.Join(h.dir, JournalFile)) {
		kinds = append(kinds, m["kind"].(string))
	}
	joined := strings.Join(kinds, " ")
	if !regexp.MustCompile(`\bexit\b.*\bstop$`).MatchString(joined) {
		t.Fatalf("journal kinds %q, want exit then stop last", joined)
	}
	if stop := h.rows(t, "stop"); stop[0]["clean"] != true || stop[0]["reason"] != "stop verb" {
		t.Errorf("stop row = %v", stop[0])
	}
}

func TestTeardownRolePostsNothing(t *testing.T) {
	h := startHarness(t, func(c *Config) { c.Worker = "role:feat/x:reviewer" })
	h.ok(t, Request{Verb: "stop"})
	if err := h.wait(t); err != nil {
		t.Fatal(err)
	}
	if n := h.poster.count(); n != 0 {
		t.Fatalf("role posted exited %d times", n)
	}
}

func TestTeardownOnChildExit(t *testing.T) {
	h := startHarness(t, nil)
	if err := h.fake(0).Close(); err != nil {
		t.Fatal(err)
	}
	if err := h.wait(t); err != nil {
		t.Fatalf("Serve after child exit = %v", err)
	}
	if n := h.poster.count(); n != 1 {
		t.Fatalf("exited posted %d times, want 1", n)
	}
	wantGone(t, h.sock)
	if stop := h.rows(t, "stop"); len(stop) != 1 || stop[0]["reason"] != "child exited" {
		t.Fatalf("stop rows = %v", stop)
	}
}

func TestServeContextCancelTearsDown(t *testing.T) {
	h := startHarness(t, nil)
	h.cancel()
	if err := h.wait(t); err != nil {
		t.Fatalf("Serve after cancel = %v", err)
	}
	wantGone(t, h.sock)
	wantGone(t, filepath.Join(h.dir, SupFile))
	if !h.session(t).Sup.Ended {
		t.Error("session.json not ended")
	}
	if n := h.poster.count(); n != 1 {
		t.Fatalf("exited posted %d times, want 1", n)
	}
}

func TestTeardownStuckChildFails(t *testing.T) {
	h := startHarness(t, nil)
	f := h.fake(0)
	f.setStuck(true)
	t.Cleanup(func() {
		f.setStuck(false)
		_ = f.Close()
	})
	h.refusedWith(t, Request{Verb: "stop", GraceMS: 50}, "child not stopped")
	if err := h.wait(t); err == nil || !strings.Contains(err.Error(), "child not stopped") {
		t.Fatalf("Serve = %v, want child not stopped", err)
	}
	wantGone(t, filepath.Join(h.dir, SupFile))
	if h.session(t).Sup.Ended {
		t.Error("session.json ended after a failed stop")
	}
}

func TestVerbVersionAndUnknown(t *testing.T) {
	h := startHarness(t, nil)
	h.refusedWith(t, Request{V: 2, Verb: "status"}, "unsupported protocol version")
	h.refusedWith(t, Request{Verb: "bogus"}, `unknown verb "bogus"`)
	if rows := h.rows(t, "refused"); len(rows) != 0 {
		t.Fatalf("non-decision refusals journaled %v", rows)
	}
	h.refusedWith(t, Request{V: 2, Verb: "respond", Req: "deadbeef"}, "unsupported protocol version")
	rows := h.rows(t, "refused")
	if len(rows) != 1 || rows[0]["verb"] != "respond" || rows[0]["req"] != "deadbeef" ||
		rows[0]["error"] != "unsupported protocol version" || rows[0]["peer_pid"] != float64(testPeerPID) {
		t.Fatalf("refused rows = %v", rows)
	}
}

// wantUIDRefusedRows checks one refused row per decision verb, naming the uid.
func (h *supHarness) wantUIDRefusedRows(t *testing.T, verbs ...string) {
	t.Helper()
	rows := h.rows(t, "refused")
	if len(rows) != len(verbs) {
		t.Fatalf("refused rows = %v, want one per decision verb %v", rows, verbs)
	}
	for i, verb := range verbs {
		if rows[i]["verb"] != verb || rows[i]["error"] != "peer refused: uid" ||
			!strings.HasPrefix(rows[i]["check"].(string), "refused: ") || !strings.Contains(rows[i]["check"].(string), "uid") {
			t.Fatalf("refused row %d = %v, want %s refused for its uid", i, rows[i], verb)
		}
	}
}

func TestVerbOtherUIDRefused(t *testing.T) {
	h := startHarness(t, nil)
	h.src.set(func(s *testSource) { s.uid = os.Getuid() + 1 })
	for _, verb := range []string{"status", "send", "interrupt", "pause", "resume", "respond", "stop", "bogus"} {
		h.refusedWith(t, Request{Verb: verb, Text: "x"}, "peer refused: uid")
	}
	h.wantUIDRefusedRows(t, "resume", "respond")
	h.src.set(func(s *testSource) { s.uid = os.Getuid() })
	if rep := h.ok(t, Request{Verb: "status"}); rep.State != stateRunning {
		t.Fatalf("state after refusals = %q", rep.State)
	}
}

func TestVerbCredentialsErrorRefused(t *testing.T) {
	h := startHarness(t, nil)
	h.src.set(func(s *testSource) { s.credErr = errors.New("getsockopt broke") })
	for _, verb := range []string{"status", "send", "show", "resume", "respond", "stop"} {
		h.refusedWith(t, Request{Verb: verb, Text: "x"}, "peer refused: uid")
	}
	h.wantUIDRefusedRows(t, "show", "resume", "respond")
	h.src.set(func(s *testSource) { s.credErr = nil })
	if rep := h.ok(t, Request{Verb: "status"}); rep.State != stateRunning {
		t.Fatalf("state after refusals = %q", rep.State)
	}
}

func TestStatusReport(t *testing.T) {
	h := startHarness(t, func(c *Config) { c.Policy = escalateAll })
	rep := h.ok(t, Request{Verb: "status"})
	if rep.State != stateRunning || rep.Turn != "idle" || rep.Engine != "fake" || rep.SessionID != "sess-1" ||
		rep.Work != "$HOME/work" || rep.JournalAgeS < 0 || len(rep.Pending) != 0 {
		t.Fatalf("status = %+v", rep)
	}
	h.ok(t, Request{Verb: "send", Text: "ask"})
	eventually(t, "pending", func() bool { return len(h.call(t, Request{Verb: "status"}).Pending) == 1 })
	rep = h.ok(t, Request{Verb: "status"})
	p := rep.Pending[0]
	if !regexp.MustCompile(`^[0-9a-f]{8}$`).MatchString(p.Req) || p.Class != "permission" || p.Tool != "Bash" ||
		p.Summary != "touch x" || p.AgeS < 0 || rep.Turn != "active" {
		t.Fatalf("status = %+v", rep)
	}
}

func TestStatusApprover(t *testing.T) {
	t.Run("key", func(t *testing.T) {
		h := startHarness(t, nil)
		if got, want := h.ok(t, Request{Verb: "status"}).Approver, approver.Fingerprint(h.cfg.Approver); got != want {
			t.Fatalf("status approver = %q, want %q", got, want)
		}
	})
	t.Run("none", func(t *testing.T) {
		h := startHarness(t, func(c *Config) { c.Approver = nil })
		if got := h.ok(t, Request{Verb: "status"}).Approver; got != "" {
			t.Fatalf("status approver without a key = %q, want empty", got)
		}
	})
}

func TestServeJournalsApprover(t *testing.T) {
	t.Run("key", func(t *testing.T) {
		h := startHarness(t, nil)
		rows := h.rows(t, "approver")
		if len(rows) != 1 || rows[0]["fingerprint"] != approver.Fingerprint(h.cfg.Approver) || rows[0]["why"] != nil {
			t.Fatalf("approver rows = %v", rows)
		}
	})
	t.Run("none", func(t *testing.T) {
		h := startHarness(t, func(c *Config) { c.Approver, c.ApproverWhy = nil, "no verifier file" })
		rows := h.rows(t, "approver")
		if len(rows) != 1 || rows[0]["fingerprint"] != "none" || rows[0]["why"] != "no verifier file" {
			t.Fatalf("approver rows without a key = %v", rows)
		}
	})
}

// TestStopJournalsPeer: stop stays open to any same-uid peer, even one in the
// child's tree, but journals who stopped the worker.
func TestStopJournalsPeer(t *testing.T) {
	h := startHarness(t, func(c *Config) { c.Proc = descendantTable() })
	h.ok(t, Request{Verb: "stop"})
	if err := h.wait(t); err != nil {
		t.Fatal(err)
	}
	rows := h.rows(t, "peer")
	if len(rows) != 1 || rows[0]["verb"] != "stop" || rows[0]["peer_pid"] != float64(testPeerPID) ||
		rows[0]["descendant"] != true || rows[0]["check"] != "refused: descendant" {
		t.Fatalf("peer rows = %v", rows)
	}
}

func TestSendDeliveredAndWait(t *testing.T) {
	h := startHarness(t, nil)
	rep := h.ok(t, Request{Verb: "send", Text: "one", Wait: true})
	if rep.Text != "echo:one" || rep.Delivered != "between-turn" || rep.Origin != "cli" {
		t.Fatalf("send wait = %+v", rep)
	}
	if rep := h.ok(t, Request{Verb: "send", Text: "hold"}); rep.Delivered != "between-turn" {
		t.Fatalf("send hold = %+v", rep)
	}
	if rep := h.ok(t, Request{Verb: "send", Text: "two"}); rep.Delivered != "mid-turn" {
		t.Fatalf("send during open turn = %+v", rep)
	}
}

func TestSendOriginChild(t *testing.T) {
	for name, mod := range map[string]func(*Config, *testSource){
		"chain":       func(c *Config, _ *testSource) { c.Proc = descendantTable() },
		"pgid":        func(_ *Config, s *testSource) { s.pgid = testChildPID },
		"unplaceable": func(c *Config, _ *testSource) { c.Proc = tableOf(map[int]int{testPeerPID: 4000}) },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, nil)
			mod(&h.cfg, h.src)
			h.start(t)
			if rep := h.ok(t, Request{Verb: "send", Text: "one"}); rep.Origin != "child" {
				t.Fatalf("origin = %q, want child", rep.Origin)
			}
		})
	}
}

func TestSendRefusedWhilePausedOrTakeover(t *testing.T) {
	h := startHarness(t, nil)
	h.ok(t, Request{Verb: "pause"})
	h.refusedWith(t, Request{Verb: "send", Text: "x"}, "session paused")
	h.ok(t, Request{Verb: "resume"})
	h.ok(t, Request{Verb: "pause", Takeover: true})
	h.refusedWith(t, Request{Verb: "send", Text: "x"}, "takeover open")
}

func TestInterruptIdle(t *testing.T) {
	h := startHarness(t, nil)
	if rep := h.ok(t, Request{Verb: "interrupt"}); rep.Turn != "idle" {
		t.Fatalf("interrupt = %+v", rep)
	}
	f := h.fake(0)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.interrupt != 0 {
		t.Fatalf("idle interrupt reached the engine %d times", f.interrupt)
	}
}

func TestInterruptOpenTurnExpiresRequests(t *testing.T) {
	h := startHarness(t, func(c *Config) { c.Policy = escalateAll })
	h.ok(t, Request{Verb: "send", Text: "ask"})
	eventually(t, "pending", func() bool { return len(h.call(t, Request{Verb: "status"}).Pending) == 1 })
	if rep := h.ok(t, Request{Verb: "interrupt"}); rep.Turn != "idle" {
		t.Fatalf("interrupt = %+v", rep)
	}
	f := h.fake(0)
	f.mu.Lock()
	n := f.interrupt
	f.mu.Unlock()
	if n != 1 {
		t.Fatalf("engine interrupts = %d, want 1", n)
	}
	if rows := h.rows(t, "expired"); len(rows) != 1 || rows[0]["reason"] != ReasonInterrupted {
		t.Fatalf("expired rows = %v", rows)
	}
}

func TestPauseResume(t *testing.T) {
	h := startHarness(t, func(c *Config) { c.Policy = escalateAll })
	h.ok(t, Request{Verb: "send", Text: "ask"})
	eventually(t, "pending", func() bool { return len(h.call(t, Request{Verb: "status"}).Pending) == 1 })
	h.fork(t, 0, forkedID)

	rep := h.ok(t, Request{Verb: "pause"})
	if rep.State != statePaused || rep.SessionID != forkedID || rep.Token != "" {
		t.Fatalf("pause = %+v", rep)
	}
	if rows := h.rows(t, "expired"); len(rows) != 1 || rows[0]["reason"] != ReasonPaused {
		t.Fatalf("expired rows = %v", rows)
	}
	if s := h.session(t); s.SessionID != forkedID || s.LaunchSessionID != "sess-1" {
		t.Fatalf("session.json = %+v", s)
	}
	wantFree(t, filepath.Join(h.dir, SessionLockFile))
	if _, err := lock.Acquire(filepath.Join(h.dir, SupLockFile)); !errors.Is(err, lock.ErrHeld) {
		t.Fatalf("sup.lock released by pause: %v", err)
	}
	if st := h.ok(t, Request{Verb: "status"}); st.State != statePaused || st.Turn != "idle" {
		t.Fatalf("status = %+v", st)
	}
	h.refusedWith(t, Request{Verb: "pause"}, "already paused")
	if h.poster.count() != 0 {
		t.Fatal("pause posted exited")
	}

	rep = h.ok(t, Request{Verb: "resume"})
	if rep.State != stateRunning || rep.SessionID != forkedID {
		t.Fatalf("resume = %+v", rep)
	}
	o := h.opt(1)
	if !o.Resume || o.SessionID != forkedID || len(o.Inherit) != 1 {
		t.Fatalf("resume options = %+v", o)
	}
	if rep := h.ok(t, Request{Verb: "send", Text: "two", Wait: true}); rep.Text != "echo:two" {
		t.Fatalf("send after resume = %+v", rep)
	}
	if rows := h.rows(t, "peer"); len(rows) != 1 || rows[0]["check"] != "ok" || rows[0]["verb"] != "resume" {
		t.Fatalf("peer rows = %v", rows)
	}
	if rows := h.rows(t, "refused"); len(rows) != 0 {
		t.Fatalf("refused rows = %v", rows)
	}
}

func TestPauseTakeoverToken(t *testing.T) {
	h := startHarness(t, nil)
	rep := h.ok(t, Request{Verb: "pause", Takeover: true})
	if rep.State != stateTakeover || !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(rep.Token) {
		t.Fatalf("pause takeover = %+v", rep)
	}
	h.refusedWith(t, Request{Verb: "pause"}, "takeover open")
	h.refusedWith(t, Request{Verb: "resume"}, "takeover token mismatch")
	h.refusedWith(t, Request{Verb: "resume", AfterTakeover: "0123456789abcdef"}, "takeover token mismatch")
	if rows := h.rows(t, "refused"); len(rows) != 2 || rows[1]["error"] != "takeover token mismatch" {
		t.Fatalf("refused rows = %v", rows)
	}
	if rep := h.ok(t, Request{Verb: "resume", AfterTakeover: rep.Token}); rep.State != stateRunning {
		t.Fatalf("resume = %+v", rep)
	}
	if rows := h.rows(t, "peer"); len(rows) != 3 {
		t.Fatalf("peer rows = %d, want one per resume call", len(rows))
	}
}

func TestResumeSessionBusy(t *testing.T) {
	h := startHarness(t, nil)
	h.ok(t, Request{Verb: "pause"})
	release := holdLock(t, filepath.Join(h.dir, SessionLockFile))
	h.refusedWith(t, Request{Verb: "resume"}, "session busy")
	if rows := h.rows(t, "refused"); len(rows) != 1 || rows[0]["error"] != "session busy" {
		t.Fatalf("refused rows = %v", rows)
	}
	if h.launches() != 1 {
		t.Fatal("child relaunched without session.lock")
	}
	release()
	h.ok(t, Request{Verb: "resume"})
}

func TestResumePeerRefused(t *testing.T) {
	for name, mod := range map[string]func(*Config, *testSource){
		"descendant chain": func(c *Config, _ *testSource) { c.Proc = descendantTable() },
		"child pgid":       func(_ *Config, s *testSource) { s.pgid = testChildPID },
		"dead pin":         func(_ *Config, s *testSource) { s.dead = true },
		"unplaceable":      func(c *Config, _ *testSource) { c.Proc = tableOf(map[int]int{testPeerPID: 4000}) },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, nil)
			mod(&h.cfg, h.src)
			h.start(t)
			h.ok(t, Request{Verb: "pause"})
			h.refusedWith(t, Request{Verb: "resume"}, "peer refused")
			if st := h.ok(t, Request{Verb: "status"}); st.State != statePaused {
				t.Fatalf("state = %q after refused resume", st.State)
			}
			if h.launches() != 1 {
				t.Fatal("refused resume relaunched the child")
			}
			peerRows, refusedRows := h.rows(t, "peer"), h.rows(t, "refused")
			if len(peerRows) != 1 || !strings.HasPrefix(peerRows[0]["check"].(string), "refused") ||
				peerRows[0]["peer_pid"] != float64(testPeerPID) {
				t.Fatalf("peer rows = %v", peerRows)
			}
			if len(refusedRows) != 1 || refusedRows[0]["error"] != "peer refused" {
				t.Fatalf("refused rows = %v", refusedRows)
			}
		})
	}
}

func TestResumeNotPaused(t *testing.T) {
	h := startHarness(t, nil)
	h.refusedWith(t, Request{Verb: "resume"}, "not paused")
	if len(h.rows(t, "peer")) != 1 || len(h.rows(t, "refused")) != 1 {
		t.Fatal("resume refusal not journaled with peer and refused rows")
	}
}

func TestStopDrainWaitsForTurnEnd(t *testing.T) {
	h := startHarness(t, nil)
	h.ok(t, Request{Verb: "send", Text: "hold"})
	const delay = 150 * time.Millisecond
	go func() {
		time.Sleep(delay)
		h.fake(0).emit(event.Event{Kind: event.KindTurnEnd})
	}()
	start := time.Now()
	h.ok(t, Request{Verb: "stop", Drain: true, GraceMS: 5000})
	if el := time.Since(start); el < delay {
		t.Fatalf("drained stop returned after %v, before the turn ended", el)
	}
	if err := h.wait(t); err != nil {
		t.Fatal(err)
	}
}

// TestChildSessionIDMustBeUUID: the child's init id becomes --resume and
// session.json, so an id that is not a UUID is kept out of both.
func TestChildSessionIDMustBeUUID(t *testing.T) {
	h := startHarness(t, nil)
	const bad = "--permission-mode=x"
	f := h.fake(0)
	f.setSession(bad)
	f.emit(event.Event{Kind: event.KindInit, SessionID: bad})
	eventually(t, "rejection row", func() bool { return len(h.rows(t, "error")) == 1 })
	if rows := h.rows(t, "error"); !strings.Contains(rows[0]["text"].(string), "not a UUID") {
		t.Fatalf("error rows = %v", rows)
	}
	if s := h.session(t); s.SessionID != "sess-1" {
		t.Fatalf("session.json session = %q, want the last good id", s.SessionID)
	}
	if rep := h.ok(t, Request{Verb: "pause"}); rep.SessionID != "sess-1" {
		t.Fatalf("pause = %+v", rep)
	}
	h.ok(t, Request{Verb: "resume"})
	if o := h.opt(1); o.SessionID != "sess-1" {
		t.Fatalf("resumed on %q, want sess-1", o.SessionID)
	}
	h.fork(t, 1, forkedID)
	if s := h.session(t); s.SessionID != forkedID {
		t.Fatalf("session.json session = %q after a valid fork", s.SessionID)
	}
}

// serverMinted makes the harness engine server-minted: it launches with no
// session id and launch i reports ids[i].
func serverMinted(ids ...string) func(*Config) {
	return func(c *Config) {
		c.Caps = capability.Engine{Name: "acp-test", SessionIDSource: capability.ServerMinted}
		c.Opts.SessionID = ""
		base := c.Factory
		var n atomic.Int32
		c.Factory = func(o event.Options) (event.Engine, error) {
			eng, err := base(o)
			if err != nil {
				return nil, err
			}
			eng.(*fakeEngine).setSession(ids[n.Add(1)-1])
			return eng, nil
		}
	}
}

func TestSessionSeenServerMinted(t *testing.T) {
	h := startHarness(t, serverMinted("sess_A"))
	f := h.fake(0)
	f.setSession("sess_ABC.123")
	f.emit(event.Event{Kind: event.KindInit, SessionID: "sess_ABC.123"})
	eventually(t, "new id persisted", func() bool { return h.session(t).SessionID == "sess_ABC.123" })
	const bad = "bad id/.."
	f.setSession(bad)
	f.emit(event.Event{Kind: event.KindInit, SessionID: bad})
	eventually(t, "rejection row", func() bool { return len(h.rows(t, "error")) == 1 })
	if rows := h.rows(t, "error"); rows[0]["text"] != "child session id is not a session id, kept the last one: "+bad {
		t.Fatalf("error rows = %v", rows)
	}
	if s := h.session(t); s.SessionID != "sess_ABC.123" {
		t.Fatalf("session.json session = %q, want the last good id", s.SessionID)
	}
}

func TestStartServerMintedFillsSessionID(t *testing.T) {
	h := startHarness(t, serverMinted("sess_X"))
	if o := h.opt(0); o.SessionID != "" {
		t.Errorf("launched with session %q, want none", o.SessionID)
	}
	if s := h.session(t); s.SessionID != "sess_X" || s.LaunchSessionID != "sess_X" {
		t.Errorf("session.json session %q launch %q, want sess_X for both", s.SessionID, s.LaunchSessionID)
	}
	eventually(t, "the sup: start row", func() bool { return len(h.poster.starts()) > 0 })
	if got := h.poster.starts(); len(got) != 1 || !strings.HasPrefix(got[0], "sup: start fake sess_X pid ") {
		t.Errorf("start rows %q, want the engine-reported id", got)
	}
}

func TestStartServerMintedNoSessionIDFails(t *testing.T) {
	h := newHarness(t, serverMinted(""))
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := h.cfg.Serve(ctx)
	if err == nil || !strings.Contains(err.Error(), "session id") {
		t.Fatalf("Serve = %v, want a start error naming the missing session id", err)
	}
}

func TestStopRowErrorOnFailedCleanTeardown(t *testing.T) {
	h := startHarness(t, nil)
	// A non-empty dir where sup.json was: removing it fails after the child stopped.
	sj := filepath.Join(h.dir, SupFile)
	if err := os.Remove(sj); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(sj, "pin"), 0o700); err != nil {
		t.Fatal(err)
	}
	h.refusedWith(t, Request{Verb: "stop"}, "stop: ")
	if err := h.wait(t); err == nil {
		t.Fatal("Serve = nil after a failed removal")
	}
	stop := h.rows(t, "stop")
	if len(stop) != 1 || stop[0]["clean"] != true {
		t.Fatalf("stop rows = %v, want one clean stop", stop)
	}
	if e, _ := stop[0]["error"].(string); !strings.Contains(e, "$SUP/"+SupFile) {
		t.Fatalf("stop row error = %q, want the failed removal", e)
	}
}

// flakyListener fails its first accept, like EMFILE under fd pressure.
type flakyListener struct {
	*net.UnixListener
	failed atomic.Bool
}

func (l *flakyListener) AcceptUnix() (*net.UnixConn, error) {
	if !l.failed.Swap(true) {
		return nil, &net.OpError{Op: "accept", Net: "unix", Err: syscall.EMFILE}
	}
	return l.UnixListener.AcceptUnix()
}

func TestAcceptRetriesAfterError(t *testing.T) {
	h := startHarness(t, func(c *Config) {
		c.wrapListener = func(ln *net.UnixListener) listener { return &flakyListener{UnixListener: ln} }
	})
	h.ok(t, Request{Verb: "status"})
	rows := h.rows(t, "error")
	if len(rows) != 1 || !strings.Contains(rows[0]["text"].(string), "accept: ") {
		t.Fatalf("error rows = %v, want the failed accept", rows)
	}
}

func TestEngineFramesJournaled(t *testing.T) {
	h := startHarness(t, nil)
	h.ok(t, Request{Verb: "send", Text: "log", Wait: true})
	rows := h.rows(t, "child_log")
	if len(rows) != 1 || rows[0]["dir"] != "stderr" || rows[0]["text"] != "boom on stderr" || rows[0]["session"] != "sess-1" {
		t.Fatalf("child_log rows = %v", rows)
	}
}

func TestJournalHealthReported(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.JournalCap = 1 })
	if err := PrepareDir(h.dir); err != nil {
		t.Fatal(err)
	}
	// Every row past the first rotates, and a non-empty dir blocks the rename.
	if err := os.MkdirAll(filepath.Join(h.dir, JournalPrevFile, "pin"), 0o700); err != nil {
		t.Fatal(err)
	}
	h.start(t)
	eventually(t, "a failed rotation", func() bool { return h.call(t, Request{Verb: "status"}).JournalError != "" })
	if rep := h.ok(t, Request{Verb: "status"}); !strings.Contains(rep.JournalError, JournalPrevFile) || rep.JournalDropped != 0 {
		t.Fatalf("status journal health = %q dropped %d", rep.JournalError, rep.JournalDropped)
	}
	h.ok(t, Request{Verb: "stop"})
	if err := h.wait(t); err != nil {
		t.Fatal(err)
	}
	stop := h.rows(t, "stop")
	if e, _ := stop[0]["journal_error"].(string); len(stop) != 1 || !strings.Contains(e, JournalPrevFile) {
		t.Fatalf("stop rows = %v, want the journal error", stop)
	}
}

// TestReaperSkipsChildrenTheSupervisorWaitsOn: the reaper may wait only on
// adopted orphans, never on a child os/exec waits on itself.
func TestReaperSkipsChildrenTheSupervisorWaitsOn(t *testing.T) {
	// Stay alive until cleanup: a child that already exited is a zombie, and
	// on darwin getpgid fails for zombies, so waitsOn would treat it as one
	// the supervisor waits on.
	spawn := func(ownGroup bool) int {
		cmd := exec.Command("sleep", "60")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: ownGroup}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		})
		return cmd.Process.Pid
	}
	sameGroup, otherGroup, engine := spawn(false), spawn(true), spawn(true)
	s := &server{}
	if !s.waitsOn(sameGroup) {
		t.Error("a child in the supervisor's own group is reapable")
	}
	if s.waitsOn(otherGroup) {
		t.Error("an orphan-like child in another group is skipped")
	}
	s.run = &Run{Engine: &tap{Engine: &fakeEngine{pid: engine}}}
	if !s.waitsOn(engine) {
		t.Error("the engine child is reapable")
	}
	s.launching = true
	if !s.waitsOn(otherGroup) {
		t.Error("a child is reapable while a launch has not recorded its pid")
	}
}

func writeGate(t *testing.T, content string) GateCheck {
	t.Helper()
	p := filepath.Join(t.TempDir(), "gate.ts")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(content))
	return GateCheck{Path: p, SHA256: hex.EncodeToString(sum[:])}
}

func TestGateCheckVerify(t *testing.T) {
	ok := writeGate(t, "gate v1")
	if err := ok.Verify(); err != nil {
		t.Fatalf("matching gate: %v", err)
	}
	bad := GateCheck{Path: ok.Path, SHA256: strings.Repeat("0", 64)}
	if err := bad.Verify(); err == nil || !strings.Contains(err.Error(), ok.Path) || !strings.Contains(err.Error(), ok.SHA256) {
		t.Fatalf("mismatch error = %v, want path and both hashes", err)
	}
	for name, g := range map[string]GateCheck{
		"empty path":   {SHA256: ok.SHA256},
		"empty hash":   {Path: ok.Path},
		"missing file": {Path: ok.Path + ".gone", SHA256: ok.SHA256},
	} {
		if err := g.Verify(); err == nil {
			t.Fatalf("%s: verified", name)
		}
	}
}

func TestGateMismatchRefusesStart(t *testing.T) {
	gate := writeGate(t, "gate v1")
	gate.SHA256 = strings.Repeat("0", 64)
	h := newHarness(t, func(c *Config) { c.Gate = &gate })
	err := h.cfg.Serve(t.Context())
	if err == nil || !strings.Contains(err.Error(), "pi gate") {
		t.Fatalf("Serve = %v, want a pi gate refusal", err)
	}
	if n := len(h.fakes); n != 0 {
		t.Fatalf("engine launched %d times past a failed gate", n)
	}
}

func TestGateMismatchRefusesResume(t *testing.T) {
	gate := writeGate(t, "gate v1")
	h := startHarness(t, func(c *Config) { c.Gate = &gate })
	h.ok(t, Request{Verb: "pause"})
	if err := os.WriteFile(gate.Path, []byte("gate v2"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.refusedWith(t, Request{Verb: "resume"}, "pi gate")
	if st := h.ok(t, Request{Verb: "status"}); st.State != statePaused {
		t.Fatalf("state after refused resume = %s", st.State)
	}
}

// fakeTmux records each tmux call and fails every one with err; a
// display-message answers panePID.
type fakeTmux struct {
	mu      sync.Mutex
	calls   [][]string
	err     error
	panePID string
}

func (f *fakeTmux) Run(_ context.Context, args ...string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, args)
	if len(args) > 0 && args[0] == "display-message" {
		return f.panePID + "\n", f.err
	}
	return "", f.err
}

func (f *fakeTmux) runs() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

func TestStampPane(t *testing.T) {
	tm := &fakeTmux{panePID: "4100"}
	h := startHarness(t, func(c *Config) { c.Pane, c.Tmux, c.parentPID = "%7", tm, func() int { return 4100 } })
	want := []string{"set-option", "-p", "-t", "%7", "@crew_sup", filepath.Join(h.dir, SupFile)}
	if got := tm.runs(); len(got) != 2 || !slices.Equal(got[0], []string{"display-message", "-p", "-t", "%7", "#{pane_pid}"}) ||
		!slices.Equal(got[1], want) {
		t.Fatalf("tmux calls %q, want the pane pid read then %q", got, want)
	}
	if !filepath.IsAbs(want[5]) {
		t.Fatalf("stamp %q is not absolute", want[5])
	}
	if rows := h.rows(t, "error"); len(rows) != 0 {
		t.Fatalf("error rows %v", rows)
	}
}

func TestStampPaneFailureJournaled(t *testing.T) {
	tm := &fakeTmux{err: errors.New("no server running")}
	h := startHarness(t, func(c *Config) { c.Pane, c.Tmux = "%7", tm })
	rows := h.rows(t, "error")
	if len(rows) != 1 || rows[0]["text"] != "pane stamp: no server running" {
		t.Fatalf("error rows %v", rows)
	}
	if rep := h.ok(t, Request{Verb: "send", Text: "one", Wait: true}); rep.Text != "echo:one" {
		t.Fatalf("send after a failed stamp = %+v", rep)
	}
}

// A supervisor nested under another pane's engine inherits its TMUX_PANE; its
// stamp could never be live there, so it leaves the pane's own stamp alone.
func TestStampPaneSkipsForeignPane(t *testing.T) {
	tm := &fakeTmux{panePID: "4100"}
	h := startHarness(t, func(c *Config) { c.Pane, c.Tmux, c.parentPID = "%7", tm, func() int { return 5200 } })
	for _, call := range tm.runs() {
		if call[0] == "set-option" {
			t.Fatalf("stamped a foreign pane: %q", tm.runs())
		}
	}
	rows := h.rows(t, "error")
	if len(rows) != 1 || rows[0]["text"] != "pane stamp: pane %7 is not this supervisor's parent" {
		t.Fatalf("error rows %v", rows)
	}
}

func TestStampPaneNoneWithoutPane(t *testing.T) {
	tm := &fakeTmux{}
	startHarness(t, func(c *Config) { c.Tmux = tm })
	if got := tm.runs(); len(got) != 0 {
		t.Fatalf("tmux calls %q without a pane", got)
	}
}

func TestStartRowPostedOnce(t *testing.T) {
	host, _ := os.Hostname()
	for _, c := range []struct {
		name string
		prev *SupRecord
		want string
	}{
		{"first run", nil, ""},
		{"prev ended", &SupRecord{PID: 77, Host: "h0", Start: "s77", Ended: true}, " prev 77@h0 ended"},
		{"prev gone", &SupRecord{PID: 78, Host: "h0", Start: "s78"}, " prev 78@h0 gone"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, nil)
			if c.prev != nil {
				if err := PrepareDir(h.dir); err != nil {
					t.Fatal(err)
				}
				if err := WriteSession(h.dir, Session{Engine: "fake", Sup: *c.prev}); err != nil {
					t.Fatal(err)
				}
			}
			h.start(t)
			h.ok(t, Request{Verb: "pause"})
			h.ok(t, Request{Verb: "resume"})
			want := fmt.Sprintf("sup: start fake sess-1 pid %d@%s%s", os.Getpid(), host, c.want)
			if got := h.poster.starts(); len(got) != 1 || got[0] != want {
				t.Fatalf("start rows %q, want [%q]", got, want)
			}
			if all := h.poster.all(); all[0] != "working "+want {
				t.Fatalf("first row %q", all[0])
			}
		})
	}
}

func TestStartRowRolePostsNone(t *testing.T) {
	h := startHarness(t, func(c *Config) { c.Worker = "role:feat/x:critic" })
	h.cancel()
	if err := h.wait(t); err != nil {
		t.Fatal(err)
	}
	if got := h.poster.all(); len(got) != 0 {
		t.Fatalf("role posted %q", got)
	}
}

// exitingEngine is a fake whose child exits right after Start, as a damaged
// session does on resume.
type exitingEngine struct{ *fakeEngine }

func (e exitingEngine) Start(ctx context.Context) error {
	if err := e.fakeEngine.Start(ctx); err != nil {
		return err
	}
	return e.Close()
}

// dyingEngine is a fake whose child exits on its own while pause interrupts
// it, so the exit lands while pause holds cmdMu.
type dyingEngine struct{ *fakeEngine }

func (e dyingEngine) Interrupt() error {
	_ = e.Close()
	time.Sleep(50 * time.Millisecond) // let watch reach cmdMu
	return errors.New("child gone")
}

// wrapLaunch has launch n (0 is the first start) use wrap's engine.
func (h *supHarness) wrapLaunch(n int, wrap func(*fakeEngine) event.Engine) {
	h.cfg.Factory = func(o event.Options) (event.Engine, error) {
		i := h.launches()
		e, err := h.factory(o)
		if err != nil || i != n {
			return e, err
		}
		return wrap(e.(*fakeEngine)), nil
	}
}

func TestResumeEarlyExitPauses(t *testing.T) {
	h := newHarness(t, nil)
	h.wrapLaunch(1, func(f *fakeEngine) event.Engine { return exitingEngine{f} })
	h.start(t)
	h.ok(t, Request{Verb: "pause"})
	h.ok(t, Request{Verb: "resume"})
	eventually(t, "paused after early exit", func() bool { return h.call(t, Request{Verb: "status"}).State == statePaused })
	eventually(t, "hold row", func() bool {
		return h.newestStatus() == "blocked paused: resume failed: child exited at start: exit 0"
	})
	if rows := h.rows(t, "resume_failed"); len(rows) != 1 || rows[0]["child_error"] != "exit 0" {
		t.Fatalf("resume_failed rows = %v", rows)
	}
	if rows := h.rows(t, "stop"); len(rows) != 0 {
		t.Fatalf("early exit tore down: %v", rows)
	}
	if _, err := lock.Acquire(filepath.Join(h.dir, SupLockFile)); !errors.Is(err, lock.ErrHeld) {
		t.Fatalf("sup.lock released by an early exit: %v", err)
	}
	wantFree(t, filepath.Join(h.dir, SessionLockFile))
	second := h.cfg
	second.Poster = &testPoster{}
	if err := second.Serve(t.Context()); err == nil || !strings.HasPrefix(err.Error(), "supervisor running") {
		t.Fatalf("second Serve = %v", err)
	}
	if rep := h.ok(t, Request{Verb: "resume"}); rep.State != stateRunning {
		t.Fatalf("retry = %+v", rep)
	}
	if got := h.lastStatus(t); got != "working sup: resumed" {
		t.Fatalf("resume row = %q", got)
	}
	if rep := h.ok(t, Request{Verb: "send", Text: "after", Wait: true}); rep.Text != "echo:after" {
		t.Fatalf("send after retry = %+v", rep)
	}
}

func TestResumeLateExitTearsDown(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.ResumeGrace = time.Nanosecond })
	h.wrapLaunch(1, func(f *fakeEngine) event.Engine { return exitingEngine{f} })
	h.start(t)
	h.ok(t, Request{Verb: "pause"})
	h.ok(t, Request{Verb: "resume"})
	if err := h.wait(t); err != nil {
		t.Fatalf("Serve = %v", err)
	}
	if rows := h.rows(t, "stop"); len(rows) != 1 || rows[0]["reason"] != "child exited" {
		t.Fatalf("stop rows = %v", rows)
	}
	if rows := h.rows(t, "resume_failed"); len(rows) != 0 {
		t.Fatalf("resume_failed rows = %v", rows)
	}
}

func TestEarlyExitRacesPause(t *testing.T) {
	h := newHarness(t, nil)
	h.wrapLaunch(1, func(f *fakeEngine) event.Engine { return dyingEngine{f} })
	h.start(t)
	h.ok(t, Request{Verb: "pause"})
	h.ok(t, Request{Verb: "resume"})
	h.ok(t, Request{Verb: "send", Text: "hold"})
	eventually(t, "turn open", func() bool { return h.call(t, Request{Verb: "status"}).Turn == "active" })
	if rep := h.ok(t, Request{Verb: "pause"}); rep.State != statePaused {
		t.Fatalf("pause = %+v", rep)
	}
	if st := h.ok(t, Request{Verb: "status"}); st.State != statePaused {
		t.Fatalf("status = %+v", st)
	}
	if rows := h.rows(t, "resume_failed"); len(rows) != 0 {
		t.Fatalf("the pause's exit was taken for a failed resume: %v", rows)
	}
	for _, r := range h.poster.statuses() {
		if strings.HasPrefix(r, "blocked ") {
			t.Fatalf("hold posted over a pause: %v", h.poster.statuses())
		}
	}
	h.ok(t, Request{Verb: "resume"})
}

func TestHomePlaceholder(t *testing.T) {
	for _, c := range []struct{ work, home, want string }{
		{"/home/u/work", "/home/u", "$HOME/work"},
		{"/home/u", "/home/u", "$HOME"},
		{"/home/u2/work", "/home/u", "/home/u2/work"},
		{"/home/u/.cache/t/x", "/srv/h", "/home/u/.cache/t/x"},
		{"/home/u/work", "", "/home/u/work"},
	} {
		if got := homePlaceholder(c.work, c.home); got != c.want {
			t.Errorf("homePlaceholder(%q, %q) = %q, want %q", c.work, c.home, got, c.want)
		}
	}
}
