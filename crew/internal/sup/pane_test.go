package sup

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/proc"
	"github.com/noamsto/dispatcher/crew/internal/sup/capability"
	"github.com/noamsto/dispatcher/crew/internal/sup/peer"
)

// keyLog records what the pane's key handler was handed.
type keyLog struct {
	mu   sync.Mutex
	keys []byte
}

func (k *keyLog) on(b []byte) {
	k.mu.Lock()
	k.keys = append(k.keys, b...)
	k.mu.Unlock()
}

func (k *keyLog) String() string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return string(k.keys)
}

// TestPaneTypedTextNeverActs is the read-only guarantee: answers and a respond
// line typed into the pane while an escalation is open reach only the
// take-over's key handler, never the engine or the escalation.
func TestPaneTypedTextNeverActs(t *testing.T) {
	h := startEscalating(t, nil)
	id := h.ask(t, "e1")
	sentBefore := len(h.fake(0).sentTexts())
	typed := "y\n1\nallow\ncrew sup respond w " + id + " allow_once\n"
	keys := &keyLog{}
	caps, _ := capability.Lookup("claude")
	_, stop := startPane(context.Background(), RunRequest{Worker: h.cfg.Worker, Engine: "claude"}, &e2eBuf{},
		RunOptions{Input: strings.NewReader(typed), OnPaneKey: keys.on, Getenv: func(string) string { return "" }},
		paneSetup{caps: caps})
	defer stop()

	eventually(t, "keys read", func() bool { return keys.String() == typed })
	if got := len(h.call(t, Request{Verb: "status"}).Pending); got != 1 {
		t.Fatalf("pending = %d, want the escalation still open", got)
	}
	for _, kind := range []string{"answer", "send"} {
		if rows := h.rows(t, kind); len(rows) != 0 {
			t.Fatalf("%s rows = %v, want none", kind, rows)
		}
	}
	if n := len(h.fake(0).sentTexts()); n != sentBefore {
		t.Fatalf("engine sends = %d, want %d", n, sentBefore)
	}
}

// TestPanePeekRendersEngineEvents: the view the pane shows is fed by the
// supervisor's own event stream, scrubbed, through Config.Peek.
func TestPanePeekRendersEngineEvents(t *testing.T) {
	out := &e2eBuf{}
	caps, _ := capability.Lookup("claude")
	peek, stop := startPane(context.Background(), RunRequest{Worker: "worker:b", Engine: "claude"}, out,
		RunOptions{Input: strings.NewReader(""), OnPaneKey: func([]byte) {}, Getenv: func(string) string { return "" }},
		paneSetup{caps: caps})
	defer stop()
	h := startHarness(t, func(c *Config) { c.Peek = peek })
	h.ok(t, Request{Verb: "send", Text: "hello\x1b]52;c;eA==\x07"})
	eventually(t, "peek lines", func() bool { return strings.Contains(out.String(), "── turn ended ──") })
	s := out.String()
	if strings.ContainsAny(s, "\x1b\x07") {
		t.Fatalf("peek wrote a control byte: %q", s)
	}
	for _, want := range []string{"peek: read-only view of worker:b", "── turn ended ──"} {
		if !strings.Contains(s, want) {
			t.Fatalf("peek lacks %q:\n%s", want, s)
		}
	}
}

// paneFx is an in-process supervisor with real peer credentials and the
// controller newInPlace builds against it, with tmux and dispatch stubbed and
// the TUI replaced by a fake.
type paneFx struct {
	h    *supHarness
	c    *inPlace
	view *e2eBuf
}

func newPaneFx(t *testing.T, dispatchBody string) *paneFx {
	t.Helper()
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
	writeStub(t, bin, "dispatch", dispatchBody)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	now := strconv.FormatInt(time.Now().Unix(), 10)
	tm := &formatTmux{out: map[string]string{
		"#{window_active_clients} #{window_activity}": "1 " + now,
		"#{session_name}:#{window_name}":              "sess:feat-x",
	}}
	view := &e2eBuf{}
	caps, _ := capability.Lookup("claude")
	c := newInPlace(context.Background(), RunRequest{Crew: "c1", Worker: h.cfg.Worker, Engine: "claude"},
		RunOptions{Getwd: func() (string, error) { return repo, nil }, Tmux: tm,
			Getenv: func(k string) string {
				if k == "TMUX_PANE" {
					return "%9"
				}
				return ""
			}},
		paneSetup{caps: caps, crewID: "c1", work: h.cfg.Opts.Work}, &peekView{w: view})
	c.term = nopTerm{}
	return &paneFx{h: h, c: c, view: view}
}

// formatTmux answers display-message by its format and fails everything else.
type formatTmux struct {
	mu  sync.Mutex
	out map[string]string
}

func (f *formatTmux) Run(_ context.Context, args ...string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s, ok := f.out[args[len(args)-1]]; ok {
		return s, nil
	}
	return "", exec.ErrNotFound
}

// TestPaneInPlaceRoundTrip drives a key through the real controller into the
// in-process supervisor: the pause and the hand-back come from the
// supervisor's own pid and pass the peer check, and the worker ends running.
func TestPaneInPlaceRoundTrip(t *testing.T) {
	script := filepath.Join(t.TempDir(), "launch.sh")
	if err := os.WriteFile(script, []byte("exit 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fx := newPaneFx(t, "echo "+script+"\n")
	started := make(chan string, 1)
	fx.c.start = func(s string) (tuiProc, error) {
		started <- s
		return &fakeTUI{exit: make(chan int, 1), stopped: true, rc: 0, autoExit: true}, nil
	}
	fx.c.key([]byte("x"))
	select {
	case s := <-started:
		if s != script {
			t.Fatalf("TUI script = %q, want %q", s, script)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("TUI never started; view:\n%s", fx.view.String())
	}
	eventually(t, "hand-back", func() bool { return strings.Contains(fx.view.String(), "headless again") })
	if st := fx.h.ok(t, Request{Verb: "status"}); st.State != stateRunning {
		t.Fatalf("state %q after the TUI exited, want running", st.State)
	}
	if rows := fx.h.rows(t, "refused"); len(rows) != 0 {
		t.Fatalf("refused rows %v", rows)
	}
	statuses := strings.Join(fx.h.poster.statuses(), "\n")
	if !strings.Contains(statuses, "takeover: sess:feat-x in place since") {
		t.Fatalf("no in-place hold row in:\n%s", statuses)
	}
}

// TestPaneInPlaceLineFailureLeavesWorkerRunning: a launch line that cannot be
// built refuses before any pause, so the turn is never touched.
func TestPaneInPlaceLineFailureLeavesWorkerRunning(t *testing.T) {
	fx := newPaneFx(t, "echo no engine >&2; exit 3\n")
	fx.c.start = func(string) (tuiProc, error) {
		t.Error("TUI started")
		return nil, exec.ErrNotFound
	}
	fx.c.key([]byte("x"))
	eventually(t, "refusal", func() bool { return strings.Contains(fx.view.String(), "take-over refused") })
	if !strings.Contains(fx.view.String(), "the worker keeps running") {
		t.Fatalf("view:\n%s", fx.view.String())
	}
	if rows := fx.h.rows(t, "pause"); len(rows) != 0 {
		t.Fatalf("pause rows %v, want none", rows)
	}
	if st := fx.h.ok(t, Request{Verb: "status"}); st.State != stateRunning {
		t.Fatalf("state %q, want running", st.State)
	}
}

func TestTUIEnvDropsWorkerIdentity(t *testing.T) {
	got := tuiEnv([]string{"HOME=/h", "CREW_WORKER_ID=w", "CREW_LEAD_MODEL=m", "CLAUDE_CODE_CHILD_SESSION=1",
		"TMUX=/s,1,0", "TMUX_TMPDIR=/t", "CREW_SUP=1", "PATH=/bin"})
	if strings.Join(got, " ") != "HOME=/h TMUX_TMPDIR=/t PATH=/bin" {
		t.Fatalf("tuiEnv = %v", got)
	}
}
