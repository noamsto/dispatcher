package sup

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/proc"
	"github.com/noamsto/dispatcher/crew/internal/sup/peer"
)

const paneHelperEnv = "CREW_PANE_HELPER"

func paneSupHarness(t *testing.T) (*supHarness, string) {
	t.Helper()
	h := startEscalating(t, nil)
	return h, h.ask(t, "e1")
}

// TestPaneTypedTextNeverActs feeds the reader answers and a respond line while
// an escalation is open.
func TestPaneTypedTextNeverActs(t *testing.T) {
	h, id := paneSupHarness(t)
	var hooked atomic.Int32
	out := &e2eBuf{}
	p := &paneKeys{hook: func() { hooked.Add(1) }, notice: out, now: time.Now}
	p.read(strings.NewReader("y\n1\nallow\ncrew sup respond w " + id + " allow_once\n"))

	if got := len(h.call(t, Request{Verb: "status"}).Pending); got != 1 {
		t.Fatalf("pending = %d, want the escalation still open", got)
	}
	for _, kind := range []string{"answer", "send"} {
		if rows := h.rows(t, kind); len(rows) != 0 {
			t.Fatalf("%s rows = %v, want none", kind, rows)
		}
	}
	if hooked.Load() != 0 {
		t.Fatal("hook called by typed text")
	}
	if n := strings.Count(out.String(), "pane input is not delivered"); n != 1 {
		t.Fatalf("notice printed %d times, want 1:\n%s", n, out.String())
	}
}

func TestPaneNoticeRateLimited(t *testing.T) {
	out := &e2eBuf{}
	now := time.Unix(1000, 0)
	p := &paneKeys{hook: func() {}, notice: out, now: func() time.Time { return now }}
	p.read(strings.NewReader("a"))
	now = now.Add(paneNoticeEvery - time.Second)
	p.read(strings.NewReader("b"))
	now = now.Add(time.Second)
	p.read(strings.NewReader("c"))
	if n := strings.Count(out.String(), "pane input is not delivered"); n != 2 {
		t.Fatalf("notices = %d, want 2", n)
	}
}

// TestHelperPaneCtrlT is a re-exec helper, not a test: a child of the
// supervisor typing C-t twice into the pane pipe (fd 3).
func TestHelperPaneCtrlT(t *testing.T) {
	if os.Getenv(paneHelperEnv) == "" {
		t.Skip("helper process only")
	}
	w := os.NewFile(3, "pane")
	if _, err := w.Write([]byte{paneCtrlT, paneCtrlT}); err != nil {
		os.Exit(2)
	}
	os.Exit(0)
}

func TestPaneCtrlTFromChildStandIn(t *testing.T) {
	h, _ := paneSupHarness(t)
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pr.Close() }()

	var calls atomic.Int32
	release := make(chan struct{})
	hook := func() {
		calls.Add(1)
		_, _ = Call(context.Background(), h.sock, Request{V: ProtocolV, Verb: "pause", Takeover: true, Window: "%1"})
		<-release
	}
	stop := startPaneKeys(context.Background(), RunRequest{}, &e2eBuf{}, RunOptions{Input: pr, OnTakeoverKey: hook})
	defer stop()

	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperPaneCtrlT$")
	cmd.Env = append(os.Environ(), paneHelperEnv+"=1")
	cmd.ExtraFiles = []*os.File{pw}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("helper: %v\n%s", err, out)
	}
	_ = pw.Close()

	eventually(t, "takeover pause", func() bool { return h.call(t, Request{Verb: "status"}).State == "takeover" })
	time.Sleep(50 * time.Millisecond)
	if n := calls.Load(); n != 1 {
		t.Fatalf("hook calls = %d, want the second C-t ignored while one runs", n)
	}
	close(release)
	eventually(t, "escalation expiry", func() bool { return len(h.rows(t, "expired")) == 1 })
	if rows := h.rows(t, "answer"); len(rows) != 0 {
		t.Fatalf("answer rows = %v, want none", rows)
	}
}

func TestPaneDefaultHookIsRunTakeover(t *testing.T) {
	var got TakeoverRequest
	var opts TakeoverOptions
	var called bool
	old := takeoverFn
	takeoverFn = func(_ context.Context, r TakeoverRequest, _, _ io.Writer, o TakeoverOptions) int {
		got, opts, called = r, o, true
		return 0
	}
	t.Cleanup(func() { takeoverFn = old })

	paneHook(context.Background(), RunRequest{Crew: "c1", Worker: "worker:b#s1"}, io.Discard,
		RunOptions{Build: Build{Flock: "/bin/flock"}})()
	if !called {
		t.Fatal("takeoverFn not called")
	}
	if got != (TakeoverRequest{Crew: "c1", Worker: "worker:b#s1", NoWait: true}) {
		t.Fatalf("request = %+v", got)
	}
	if opts.Flock != "/bin/flock" {
		t.Fatalf("flock = %q", opts.Flock)
	}
}

// TestPaneCtrlTFailureHandsBack drives C-t through the default hook into the
// real RunTakeover against an in-process supervisor with real peer
// credentials: the hand-back after a failed open comes from the supervisor's
// own pid and must not be refused as a descendant.
func TestPaneCtrlTFailureHandsBack(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("needs pidfd peer credentials")
	}
	for _, k := range []string{"CREW_ID", "GIT_DIR", "GIT_WORK_TREE"} {
		t.Setenv(k, "")
		if err := os.Unsetenv(k); err != nil {
			t.Fatal(err)
		}
	}
	var repo string
	h := newHarness(t, func(c *Config) {
		repo = filepath.Join(filepath.Dir(c.Opts.Work), "repo")
		if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
			t.Fatalf("git init: %v: %s", err, out)
		}
		paths, err := bus.Locate(context.Background(), repo)
		if err != nil {
			t.Fatal(err)
		}
		if c.Crew, err = paths.Crew("c1"); err != nil {
			t.Fatal(err)
		}
		c.Engine, c.Opts.SessionID = "claude", takeoverSID
		c.Peers, c.Proc = peer.OS{}, proc.OS{}
	})
	h.start(t)

	bin := t.TempDir()
	tmuxBin := writeStub(t, bin, "tmux", `case "$*" in
*socket_path*) echo /tmp/fake.sock ;;
*session_name*) echo sess ;;
*) exit 1 ;;
esac
`)
	dispatchBin := writeStub(t, bin, "dispatch", "echo no engine >&2; exit 3\n")
	var code atomic.Int32
	code.Store(-1)
	old := takeoverFn
	takeoverFn = func(ctx context.Context, r TakeoverRequest, so, se io.Writer, _ TakeoverOptions) int {
		c := RunTakeover(ctx, r, so, se, TakeoverOptions{
			Getwd:    func() (string, error) { return repo, nil },
			Tmux:     []string{tmuxBin},
			Dispatch: []string{dispatchBin, "resume"},
			Crew:     "/bin/crew-stub",
			Flock:    "/bin/flock-stub",
			Env: func(k string) string {
				if k == "TMUX" {
					return "/tmp/fake.sock,1,0"
				}
				return os.Getenv(k)
			},
		})
		code.Store(int32(c))
		return c
	}
	t.Cleanup(func() { takeoverFn = old })

	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pr.Close() }()
	stderr := &e2eBuf{}
	stop := startPaneKeys(context.Background(), RunRequest{Crew: "c1", Worker: h.cfg.Worker}, stderr, RunOptions{Input: pr})
	defer stop()
	if _, err := pw.Write([]byte{paneCtrlT}); err != nil {
		t.Fatal(err)
	}
	_ = pw.Close()

	eventually(t, "take-over attempt", func() bool { return code.Load() != -1 })
	if c := code.Load(); c != exitRefused || !strings.Contains(stderr.String(), "no engine") {
		t.Fatalf("RunTakeover = %d, stderr %q", c, stderr.String())
	}
	if strings.Contains(stderr.String(), "hand-back") {
		t.Fatalf("hand-back failed: %q", stderr.String())
	}
	if st := h.ok(t, Request{Verb: "status"}); st.State != stateRunning {
		t.Fatalf("state %q after a failed C-t, want running", st.State)
	}
	for _, kind := range []string{"pause", "peer"} {
		rows := h.rows(t, kind)
		if len(rows) != 1 {
			t.Fatalf("%s rows %v, want one", kind, rows)
		}
		for _, r := range rows {
			if r["check"] != "ok" || r["peer_pid"] != float64(os.Getpid()) {
				t.Fatalf("%s row %v, want the supervisor's own pid, check ok", kind, r)
			}
		}
	}
	if rows := h.rows(t, "refused"); len(rows) != 0 {
		t.Fatalf("refused rows %v", rows)
	}
}
