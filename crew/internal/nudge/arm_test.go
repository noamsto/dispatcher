package nudge

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/clock"
	"github.com/noamsto/dispatcher/crew/internal/git/gittest"
	"github.com/noamsto/dispatcher/crew/internal/proc/proctest"
	"github.com/noamsto/dispatcher/crew/internal/sender"
	"github.com/noamsto/dispatcher/crew/internal/tmux/tmuxtest"
)

// armFixture is the CLI under test with its side effects faked: the bus log and the
// paths dir are real (the wait lock and the appended rows are the contract), tmux,
// the unread scan, the log tail, the clock and the sleep are not.
type armFixture struct {
	t      *testing.T
	paths  bus.Paths
	stdout *bytes.Buffer
	stderr *bytes.Buffer
	pane   *fakePane
	bus    *fakeBus

	now    int64
	slept  []string
	env    map[string]string
	crewID string

	// unread is the scan triple, "<oldest> <newest> role|dispatcher".
	unread string
	// unreadSeq, when set, is what the scan answers call by call (the last entry
	// repeats), the first call being the arm's own gate: a follow-up msg landing, or
	// one being read, mid-wait.
	unreadSeq   []string
	unreadCalls int
	// keepUnread keeps the scan answering the configured triple after the line is typed:
	// the lead's mark never advances.
	keepUnread bool

	// rows are the log lines the arm reads; toplevel/workerTask drive the
	// dispatcher-only gate.
	rows         []any
	toplevel     string
	workerTask   bool
	releaseAfter int
	releasePath  string
	// holdLock is a live pid owning the wait lock, so the arm joins instead.
	holdLock string
	// remote is Options.Remote: where a remote worker's nudge goes.
	remote func(host string, argv []string, _ bool) int
	// sender is Options.Sender; zero checks nothing.
	sender sender.Probes
	// sup, when set, is a headless lead's supervisor (Deps.SupStatus/SupSend).
	sup *fakeSup
}

const (
	featX  = "feat/x"
	leadID = "%9"
)

// tmuxServer is the identity (pid:start_time) the fake tmux server reports to
// the arm's display-message read and the bus rows here record.
const tmuxServer = "111:222"

func newArm(t *testing.T) *armFixture {
	t.Helper()
	common := t.TempDir()
	f := &armFixture{
		t: t,
		paths: bus.Paths{
			Common: common, Dir: common + "/crew", Log: common + "/crew/events.jsonl",
		},
		stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{},
		pane:   &fakePane{frames: acceptedFrames(t), server: tmuxServer},
		bus:    &fakeBus{},
		now:    time.Now().UnixMilli(),
		crewID: "c1",
		unread: idleTS + " " + idleTS + " dispatcher",
	}
	f.pane.windows, f.pane.panes = f.windowRows("@7", featX, "lead"), f.paneRows("@7", leadID, "lead", "claude")
	f.bus.rows = sessionRows(t, idleReq, "working")
	f.rows = dispatchRows(t, "claude")
	f.pane.captures, f.pane.colored = 0, 0
	return f
}

// windowRows is `list-windows`' answer for one window anchored to this checkout.
func (f *armFixture) windowRows(win, branch, name string) string {
	return win + "\t" + branch + "\t" + f.paths.Dir + "\tc1\t" + name
}

func (f *armFixture) paneRows(win, pane, role, cmd string) string {
	return win + "\t" + pane + "\t" + role + "\t" + cmd
}

func (f *armFixture) run(req Request) int {
	f.t.Helper()
	deps := newDeps(f.pane, f.bus, f.env)
	deps.Sleep = func(_ context.Context, secs string) error {
		f.slept = append(f.slept, secs)
		ms, _ := strconv.Atoi(secs)
		f.now += int64(ms) * 1000
		if f.releasePath != "" && len(f.slept) == f.releaseAfter {
			if err := os.RemoveAll(f.releasePath); err != nil {
				return err
			}
		}
		return nil
	}
	deps.Clock = f.clock()
	if f.sup != nil {
		deps.SupStatus, deps.SupSend = f.sup.status, f.sup.send
	}
	if f.holdLock != "" {
		if err := os.MkdirAll(f.lockDir(), 0o755); err != nil {
			f.t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.lockDir(), "pid"), []byte(f.holdLock+"\n"), 0o644); err != nil {
			f.t.Fatal(err)
		}
	}
	return Run(context.Background(), req, f.paths, f.stdout, f.stderr, Options{
		Deps:   deps,
		CrewID: func() string { return f.crewID },
		Git:    &gittest.Fake{Out: map[string]string{"rev-parse --show-toplevel": f.toplevel}},
		Exists: func(path string) bool {
			return f.workerTask && strings.HasSuffix(path, "/WORKER_TASK.md")
		},
		Unread: f.scan,
		Rows:   func(int) ([]any, bool) { return f.rows, true },
		PID:    4242,
		Remote: f.remote,
		Sender: f.sender,
	})
}

// clock is the arm's clock: a fake wall clock the fake sleep advances, so a --wait
// budget is spent without the test spending it.
func (f *armFixture) clock() clock.Clock {
	return clock.Clock{Now: func() time.Time { return time.UnixMilli(f.now) }}
}

// runWith drives the arm with Deps a test has rewritten (a failing bus write),
// leaving the rest of the fixture alone.
func (f *armFixture) runWith(deps Deps, req Request) int {
	f.t.Helper()
	return Run(context.Background(), req, f.paths, f.stdout, f.stderr, Options{
		Deps: deps, CrewID: func() string { return f.crewID },
		Git:    &gittest.Fake{Out: map[string]string{"rev-parse --show-toplevel": f.toplevel}},
		Exists: func(string) bool { return false },
		Unread: f.scan,
		Rows:   func(int) ([]any, bool) { return f.rows, true },
		PID:    4242,
	})
}

// scan is the unread scan: the configured triple until the fake pane has been typed
// into, then "" because the typed line made the lead read its inbox, unless keepUnread.
func (f *armFixture) scan(context.Context, string, string, string) string {
	f.unreadCalls++
	if !f.keepUnread && len(keys(f.pane)) > 0 {
		return ""
	}
	if n := len(f.unreadSeq); n > 0 {
		return f.unreadSeq[min(f.unreadCalls, n)-1]
	}
	return f.unread
}

// ticks are the --wait loop's sleeps: the pane's own settle and gap are shorter, and
// counting only the interval keeps the loop's pacing what the assertion reads.
func (f *armFixture) ticks(interval string) int {
	n := 0
	for _, s := range f.slept {
		if s == interval {
			n++
		}
	}
	return n
}

func (f *armFixture) lockDir() string {
	c, err := f.paths.Crew(f.crewID)
	if err != nil {
		f.t.Fatal(err)
	}
	return filepath.Join(c.State, "nudge-wait", lockName(idleReq))
}

func (f *armFixture) out() string { return f.stdout.String() }
func (f *armFixture) errOut() string {
	return strings.TrimPrefix(strings.TrimSuffix(f.stderr.String(), "\n"), "crew: nudge: ")
}

// rowsText is the rows the call appended, one per line, in order.
func (f *armFixture) rowsText() string {
	var b strings.Builder
	for _, r := range f.bus.appended {
		b.WriteString(rowJSON(f.t, r) + "\n")
	}
	return b.String()
}

func (f *armFixture) rowAt(i int) string {
	lines := strings.Split(strings.TrimRight(f.rowsText(), "\n"), "\n")
	if i >= len(lines) {
		f.t.Fatalf("%d rows appended, want at least %d:\n%s", len(lines), i+1, f.rowsText())
	}
	return lines[i]
}

// anyRows decodes each line into gojq form, numbers as json.Number.
func anyRows(t *testing.T, lines ...string) []any {
	t.Helper()
	out := make([]any, 0, len(lines))
	for _, l := range lines {
		dec := json.NewDecoder(strings.NewReader(l))
		dec.UseNumber()
		var v any
		if err := dec.Decode(&v); err != nil {
			t.Fatalf("anyRows %q: %v", l, err)
		}
		out = append(out, v)
	}
	return out
}

// dispatchRows is the log the engine lookup reads.
func dispatchRows(t *testing.T, engine string) []any {
	t.Helper()
	return anyRows(t, `{"ts":1,"crew_id":"c1","kind":"dispatch","branch":"feat/x","session":"s100-1",`+
		`"worker_id":"`+idleReq+`","engine":"`+engine+`"}`)
}

func TestRunIsDispatcherOnly(t *testing.T) {
	for _, tc := range []struct {
		name       string
		env        map[string]string
		toplevel   string
		workerTask bool
	}{
		{name: "worker session", env: map[string]string{"CREW_WORKER_ID": idleReq}},
		{name: "role session", env: map[string]string{"CREW_ROLE_ID": "role:feat/x#s100-1:reviewer"}},
		{name: "checkout with its own task file", toplevel: "/repo/work", workerTask: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newArm(t)
			f.env, f.toplevel, f.workerTask = tc.env, tc.toplevel, tc.workerTask
			if rc := f.run(Request{Target: idleReq}); rc != 2 {
				t.Errorf("rc = %d, want 2", rc)
			}
			// This refusal prints bare and exits 2: it is not a nudge that refused,
			// it is a caller who may not ask.
			if f.stderr.String() != "crew: nudge is a dispatcher command\n" {
				t.Errorf("stderr = %q", f.stderr.String())
			}
			if len(f.pane.tmux) != 0 {
				t.Errorf("a dispatcher-only refusal touched tmux: %v", f.pane.tmux)
			}
		})
	}
}

func TestRunRefusesSender(t *testing.T) {
	for _, tc := range []struct {
		name   string
		probes sender.Probes
		reason string
	}{
		{
			name: "overseer env",
			probes: sender.Probes{
				Getenv: func(k string) string { return map[string]string{"CREW_OVERSEER": "h1"}[k] },
			},
			reason: "this is the overseer session (CREW_OVERSEER is set), which posts only as overseer:<host> through crew overseer msg",
		},
		{
			name: "overseer pane with the env blanked",
			probes: sender.Probes{
				Getenv: func(string) string { return "" },
				Tmux:   &tmuxtest.Fake{Out: map[string]string{"list-panes": "200\x1f\x1foverseer\x1f\x1f@1\x1f%1\n"}},
				Proc:   proctest.New(nil, map[int]int{os.Getpid(): 200, 200: 1}),
				Self:   func() (string, error) { return "h1", nil },
			},
			reason: "this pane is stamped as the overseer's (@crew_role overseer), which posts only as overseer:h1",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newArm(t)
			f.sender = tc.probes
			if rc := f.run(Request{Target: featX}); rc != 2 {
				t.Errorf("rc = %d, want 2", rc)
			}
			want := "crew: nudge: refusing sender 'dispatcher:c1' — " + tc.reason + "\n"
			if f.stderr.String() != want {
				t.Errorf("stderr = %q, want %q", f.stderr.String(), want)
			}
			if len(f.pane.tmux) != 0 {
				t.Errorf("a sender refusal touched tmux: %q", f.pane.tmux)
			}
			if len(f.bus.appended) != 0 {
				t.Errorf("a sender refusal appended rows:\n%s", f.rowsText())
			}
		})
	}
}

func TestRunUsage(t *testing.T) {
	for _, tc := range []struct {
		name string
		req  Request
		want string
	}{
		{"no target", Request{}, "usage: crew nudge"},
		{"pane id target", Request{Target: "%9"}, "a pane id is not an anchored address"},
		{"no crew", Request{Target: featX}, "CREW_ID not set"},
		{"invalid crew", Request{Target: featX, Crew: "../x"}, "invalid crew id ../x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newArm(t)
			if tc.name == "no crew" {
				f.crewID = ""
			}
			if rc := f.run(tc.req); rc != 1 {
				t.Errorf("rc = %d, want 1", rc)
			}
			if !strings.Contains(f.errOut(), tc.want) {
				t.Errorf("stderr = %q, want %q", f.errOut(), tc.want)
			}
			// A bad argument is refused without asking tmux anything, so nothing is typed.
			if len(f.pane.tmux) != 0 {
				t.Errorf("a usage refusal reached tmux: %q", f.pane.tmux)
			}
		})
	}
}

func TestRunResolvesTarget(t *testing.T) {
	t.Run("branch", func(t *testing.T) {
		f := newArm(t)
		if rc := f.run(Request{Target: featX}); rc != 0 {
			t.Fatalf("rc = %d, stderr = %q", rc, f.errOut())
		}
		if !strings.Contains(f.out(), "nudge accepted: "+leadID+" "+idleReq) {
			t.Errorf("out = %q", f.out())
		}
	})

	t.Run("crew from the request beats the checkout's", func(t *testing.T) {
		f := newArm(t)
		f.crewID = ""
		if rc := f.run(Request{Crew: "c1", Target: featX}); rc != 0 {
			t.Fatalf("rc = %d, stderr = %q", rc, f.errOut())
		}
	})
	t.Run("codename", func(t *testing.T) {
		f := newArm(t)
		f.pane.windows = f.windowRows("@7", featX, "reef")
		if rc := f.run(Request{Target: "reef"}); rc != 0 {
			t.Fatalf("rc = %d, stderr = %q", rc, f.errOut())
		}
	})

	t.Run("ambiguous codename", func(t *testing.T) {
		f := newArm(t)
		f.pane.windows = strings.Join([]string{
			f.windowRows("@7", featX, "reef"),
			f.windowRows("@8", "feat/y", "reef"),
		}, "\n")
		if rc := f.run(Request{Target: "reef"}); rc != 1 ||
			!strings.Contains(f.errOut(), "ambiguous codename 'reef' — matches feat/x,feat/y; pass a branch") {
			t.Errorf("rc = %d, stderr = %q", rc, f.errOut())
		}
	})

	t.Run("another checkout's window", func(t *testing.T) {
		f := newArm(t)
		f.pane.windows = "@7\tfeat/x\t/other/crew\tc1\treef"
		if rc := f.run(Request{Target: featX}); rc != 1 || !strings.Contains(f.errOut(), "no worker matches 'feat/x'") {
			t.Errorf("rc = %d, stderr = %q", rc, f.errOut())
		}
	})

	t.Run("another crew's window", func(t *testing.T) {
		f := newArm(t)
		f.pane.windows = "@7\tfeat/x\t" + f.paths.Dir + "\tc2\treef"
		// The branch is on the bus, so the target resolves and the pane does not:
		// a gone window is a different answer from "no worker matches".
		if err := os.MkdirAll(filepath.Dir(f.paths.Log), 0o755); err != nil {
			t.Fatal(err)
		}
		line := `{"ts":1,"crew_id":"c1","kind":"dispatch","branch":"feat/x","name":"reef","worker_id":"` + idleReq + `"}`
		if err := bus.Append(f.paths.Log, line); err != nil {
			t.Fatal(err)
		}
		if rc := f.run(Request{Target: "reef"}); rc != 1 ||
			!strings.Contains(f.errOut(), "no live pane for 'reef' (branch feat/x) — its window is gone") {
			t.Errorf("rc = %d, stderr = %q", rc, f.errOut())
		}
		for _, c := range f.pane.tmux {
			if strings.HasPrefix(c, "send-keys") {
				t.Errorf("an unresolved target was nudged: %q", c)
			}
		}
		if len(f.bus.appended) != 0 {
			t.Errorf("an unresolved target records no row: %s", f.rowsText())
		}
	})

	t.Run("branch with no window falls back to the bus", func(t *testing.T) {
		f := newArm(t)
		f.pane.windows = ""
		// A branch on the bus with no live window: the target resolved, the pane did
		// not survive, which is a different answer from "no worker matches".
		if err := os.MkdirAll(filepath.Dir(f.paths.Log), 0o755); err != nil {
			t.Fatal(err)
		}
		line := `{"ts":1,"crew_id":"c1","kind":"dispatch","branch":"feat/x","worker_id":"` + idleReq + `"}`
		if err := bus.Append(f.paths.Log, line); err != nil {
			t.Fatal(err)
		}
		if rc := f.run(Request{Target: featX}); rc != 1 ||
			!strings.Contains(f.errOut(), "no live pane for 'feat/x' (branch feat/x) — its window is gone") {
			t.Errorf("rc = %d, stderr = %q", rc, f.errOut())
		}
	})

	t.Run("window with no pane", func(t *testing.T) {
		f := newArm(t)
		f.pane.panes = ""
		if rc := f.run(Request{Target: featX}); rc != 1 || !strings.Contains(f.errOut(), "no pane in the window for 'feat/x'") {
			t.Errorf("rc = %d, stderr = %q", rc, f.errOut())
		}
	})

	t.Run("role pane is not the lead", func(t *testing.T) {
		f := newArm(t)
		// The lead pane is found by @crew_role=lead; a window whose only pane is a
		// role pane still resolves, because the arm falls back to any pane.
		f.pane.panes = strings.Join([]string{
			f.paneRows("@7", "%8", "reviewer", "claude"),
			f.paneRows("@7", leadID, "lead", "claude"),
		}, "\n")
		if rc := f.run(Request{Target: featX}); rc != 0 {
			t.Fatalf("rc = %d, stderr = %q", rc, f.errOut())
		}
		for _, c := range f.pane.tmux {
			if strings.Contains(c, "send-keys -t %8") {
				t.Errorf("typed into the role pane: %q", c)
			}
		}
	})

	t.Run("tmux unreadable", func(t *testing.T) {
		f := newArm(t)
		f.pane.failWindows = true
		if rc := f.run(Request{Target: featX}); rc != 1 ||
			!strings.Contains(f.errOut(), "cannot read tmux windows (is a tmux server running?)") {
			t.Errorf("rc = %d, stderr = %q", rc, f.errOut())
		}
		f = newArm(t)
		f.pane.failPanes = true
		if rc := f.run(Request{Target: featX}); rc != 1 ||
			!strings.Contains(f.errOut(), "cannot read tmux panes (is a tmux server running?)") {
			t.Errorf("rc = %d, stderr = %q", rc, f.errOut())
		}
	})
}

func TestRunSessionGate(t *testing.T) {
	for _, tc := range []struct {
		name   string
		rows   []any
		target string
		want   string
	}{
		{
			name: "no session on the branch", rows: nil,
			want: "no session on feat/x — dispatch a worker before nudging one",
		},
		{
			name: "stopped newest session",
			rows: sessionRows(t, idleReq, "done"),
			want: "newest session on feat/x is done — a stopped session never reads its inbox; re-dispatch with the context baked in",
		},
		{
			name: "lead has not started",
			rows: rows(t, `{"ts":1,"crew_id":"c1","kind":"dispatch","branch":"feat/x","session":"s100-1"}`),
			want: "lead has not posted its first status yet — wait for it to start",
		},
		{
			name: "branch-only id on the bus",
			rows: rows(t, `{"ts":2,"crew_id":"c1","kind":"status","from":"worker:feat/x","body":{"state":"working"}}`),
			want: "feat/x has no session id on the bus — a branch-only address can never reach a live worker's inbox; re-dispatch",
		},
		{
			name:   "an older session was named",
			rows:   sessionRows(t, idleReq, "working"),
			target: "worker:feat/x#s9-9",
			want:   "worker:feat/x#s9-9 is not the newest session on feat/x (" + idleReq + ")",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newArm(t)
			f.bus.rows = tc.rows
			target := tc.target
			if target == "" {
				target = featX
			}
			if rc := f.run(Request{Target: target}); rc != 2 {
				t.Errorf("rc = %d, want 2 (a refusal, not a failure)", rc)
			}
			if f.errOut() != tc.want {
				t.Errorf("stderr = %q, want %q", f.errOut(), tc.want)
			}
			for _, c := range f.pane.tmux {
				if strings.HasPrefix(c, "send-keys") {
					t.Errorf("a session refusal typed: %q", c)
				}
			}
		})
	}
}

func TestRunEngineGate(t *testing.T) {
	f := newArm(t)
	f.rows = nil
	if rc := f.run(Request{Target: featX}); rc != 2 ||
		f.errOut() != "no dispatch or resume row records "+idleReq+"'s engine" {
		t.Errorf("rc = %d, stderr = %q", rc, f.errOut())
	}

	// A resume row carries the engine the same way, and the pi frames decide with it.
	f = newArm(t)
	f.rows = anyRows(t, `{"ts":3,"crew_id":"c1","kind":"resume","branch":"feat/x","worker_id":"`+idleReq+`","engine":"pi"}`)
	f.pane.frames = []string{
		fixture(t, "nudge_pi_idle.txt"), fixture(t, "nudge_pi_idle.txt"),
		fixture(t, "nudge_pi_typed.txt"), fixture(t, "nudge_pi_live.txt"),
	}
	if rc := f.run(Request{Target: featX}); rc != 0 {
		t.Errorf("rc = %d, stderr = %q, want accepted on pi frames", rc, f.errOut())
	}
}

// EngineOf is the arm's own lookup, so a caller reading the same log gets the same
// engine the arm refuses and types with.
func TestEngineOf(t *testing.T) {
	const other = "worker:feat/x#s100-2"
	for _, tc := range []struct {
		name string
		rows []string
		want string
	}{
		{name: "no rows"},
		{name: "no matching row", rows: []string{
			`{"ts":1,"crew_id":"c1","kind":"status","worker_id":"` + idleReq + `","engine":"claude"}`,
			`{"ts":2,"crew_id":"c1","kind":"msg","worker_id":"` + idleReq + `","engine":"claude"}`,
		}},
		{name: "newest dispatch decides", rows: []string{
			`{"ts":1,"crew_id":"c1","kind":"dispatch","worker_id":"` + idleReq + `","engine":"claude"}`,
			`{"ts":2,"crew_id":"c1","kind":"dispatch","worker_id":"` + idleReq + `","engine":"pi"}`,
		}, want: "pi"},
		{name: "resume counts like a dispatch", rows: []string{
			`{"ts":1,"crew_id":"c1","kind":"dispatch","worker_id":"` + idleReq + `","engine":"claude"}`,
			`{"ts":2,"crew_id":"c1","kind":"resume","worker_id":"` + idleReq + `","engine":"codex"}`,
		}, want: "codex"},
		{name: "another crew's row is ignored", rows: []string{
			`{"ts":1,"crew_id":"c1","kind":"dispatch","worker_id":"` + idleReq + `","engine":"claude"}`,
			`{"ts":2,"crew_id":"c2","kind":"dispatch","worker_id":"` + idleReq + `","engine":"pi"}`,
		}, want: "claude"},
		{name: "another worker's row is ignored", rows: []string{
			`{"ts":1,"crew_id":"c1","kind":"dispatch","worker_id":"` + idleReq + `","engine":"claude"}`,
			`{"ts":2,"crew_id":"c1","kind":"resume","worker_id":"` + other + `","engine":"pi"}`,
		}, want: "claude"},
		{name: "only another worker's row", rows: []string{
			`{"ts":1,"crew_id":"c1","kind":"dispatch","worker_id":"` + other + `","engine":"pi"}`,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var docs []any
			if len(tc.rows) > 0 {
				docs = anyRows(t, tc.rows...)
			}
			if got := EngineOf(docs, "c1", idleReq); got != tc.want {
				t.Errorf("EngineOf = %q, want %q", got, tc.want)
			}
		})
	}
}

// WaitLockDir is where crew reply's nudge waits take their lock, so it has to be the
// arm's own path: under nudge-wait, named by lockName.
func TestWaitLockDir(t *testing.T) {
	crewDir := "/crew"
	parent := filepath.Join(crewDir, "nudge-wait")
	for _, sid := range []string{idleReq, "worker:feat/y#s100-2", "worker:feat/x#s1/a..b"} {
		got := WaitLockDir(crewDir, sid)
		if filepath.Dir(got) != parent {
			t.Errorf("WaitLockDir(%q) = %q, not under %q", sid, got, parent)
		}
		if want := lockName(sid); filepath.Base(got) != want {
			t.Errorf("WaitLockDir(%q) last element = %q, want %q", sid, filepath.Base(got), want)
		}
	}
	if a, b := WaitLockDir(crewDir, idleReq), WaitLockDir(crewDir, "worker:feat/y#s100-2"); a == b {
		t.Errorf("two session ids share the wait dir %q", a)
	}
	// lockName rewrites a '/' to '_', so a sid that looks like a path still lands one
	// level under nudge-wait.
	odd := WaitLockDir(crewDir, "worker:feat/x#s1/../../etc")
	if filepath.Dir(odd) != parent || strings.ContainsRune(filepath.Base(odd), '/') {
		t.Errorf("WaitLockDir of a sid with '/' = %q, want a single name under %q", odd, parent)
	}
}

func TestRunUnreadGate(t *testing.T) {
	f := newArm(t)
	f.unread = ""
	if rc := f.run(Request{Target: featX}); rc != 2 ||
		!strings.Contains(f.errOut(), "no unread msg from dispatcher:c1 or a role to "+idleReq+
			" — nothing to nudge; a directive needs `crew reply` first, a role verdict needs no post") {
		t.Errorf("rc = %d, stderr = %q", rc, f.errOut())
	}
	for _, c := range f.pane.tmux {
		if strings.HasPrefix(c, "send-keys") {
			t.Errorf("the unread gate typed: %q", c)
		}
	}
}

// nudgeRows is the kind:"nudge" rows the call appended, decoded to JSON text.
func nudgeRows(t *testing.T, f *armFixture) []string {
	t.Helper()
	var rows []string
	for _, row := range f.bus.appended {
		if s := rowJSON(t, row); strings.Contains(s, `"kind":"nudge"`) {
			rows = append(rows, s)
		}
	}
	return rows
}

// A role or critic verdict the lead has not answered is a nudge reason too: the arm
// types the line and its row points at the verdict's ts.
func TestRunNudgesForARoleVerdict(t *testing.T) {
	f := newArm(t)
	f.unread = "1500000000000 1500000000000 role"
	if rc := f.run(Request{Target: featX}); rc != 0 {
		t.Fatalf("rc = %d, stderr = %q", rc, f.errOut())
	}
	if !strings.Contains(f.out(), "nudge accepted: "+leadID+" "+idleReq) {
		t.Errorf("out = %q, want the accepted outcome", f.out())
	}
	if strings.Contains(f.stderr.String(), "crew: nudge:") {
		t.Errorf("stderr = %q, want no error", f.stderr.String())
	}
	rows := nudgeRows(t, f)
	if len(rows) != 1 || !strings.Contains(rows[0], `"msg_ts":1500000000000`) {
		t.Errorf("nudge rows = %v, want one with msg_ts 1500000000000", rows)
	}
}

// The row points at the newest reason: a newer verdict than a directive is the ts the
// nudge carries.
func TestRunMixedSourcesPointsAtNewest(t *testing.T) {
	f := newArm(t)
	f.unread = "1500000000000 1600000000000 dispatcher"
	if rc := f.run(Request{Target: featX}); rc != 0 {
		t.Fatalf("rc = %d, stderr = %q", rc, f.errOut())
	}
	rows := nudgeRows(t, f)
	if len(rows) != 1 || !strings.Contains(rows[0], `"msg_ts":1600000000000`) {
		t.Fatalf("nudge rows = %v, want one with msg_ts 1600000000000", rows)
	}
	if strings.Contains(rows[0], "1500000000000") {
		t.Errorf("row %s points at the oldest, want the newest", rows[0])
	}
}

func TestRunReportsPaneOutcome(t *testing.T) {
	f := newArm(t)
	f.pane.frames = []string{fixture(t, "nudge_draft.txt")}
	if rc := f.run(Request{Target: featX}); rc != 2 {
		t.Fatalf("rc = %d, want 2", rc)
	}
	if f.errOut() != "refused — unsent input in the input box" {
		t.Errorf("stderr = %q", f.errOut())
	}
	if len(f.bus.appended) != 0 {
		t.Errorf("a refusal records no row: %s", f.rowsText())
	}

	// A nudge row the bus refuses to take is not a failure: the pane was typed, and
	// the outcome line is what tells the dispatcher the box may hold the line.
	f = newArm(t)
	f.pane.frames = acceptedFrames(t)
	deps := newDeps(f.pane, f.bus, f.env)
	deps.Append = func(any) error { return os.ErrPermission }
	if rc := f.runWith(deps, Request{Target: featX}); rc != 0 || !strings.Contains(f.out(), "nudge accepted: %9") {
		t.Errorf("rc = %d, out = %q, want the accepted outcome at 0", rc, f.out())
	}

	// A `nudge_wait` row is a plain statement in the arm, so its write failure does
	// reach `set -e`: the wait ends at 1 rather than reporting an outcome no row holds.
	f = newArm(t)
	f.pane.frames = []string{fixture(t, "meter.2s.1.2k.txt")}
	deps = newDeps(f.pane, f.bus, f.env)
	deps.Append = func(any) error { return os.ErrPermission }
	deps.Sleep = func(context.Context, string) error { return nil }
	deps.Clock = f.clock()
	if rc := f.runWith(deps, Request{Wait: "30", Target: idleReq}); rc != 1 ||
		!strings.Contains(f.errOut(), "permission denied") {
		t.Errorf("rc = %d, stderr = %q, want the wait-row write failure", rc, f.errOut())
	}
}

// A pane that looks accepted is not delivered until the lead's mark covers the msg: the
// outcome is its own result at 3, one row says so, and the line is typed once.
func TestRunReportsAnUndeliveredNudge(t *testing.T) {
	f := newArm(t)
	f.keepUnread = true
	if rc := f.run(Request{Target: featX}); rc != 3 {
		t.Fatalf("rc = %d, want 3 (typed, not delivered), out = %q", rc, f.out())
	}
	if want := "nudge typed, not delivered: " + leadID + " " + idleReq + " — "; !strings.HasPrefix(f.out(), want) {
		t.Errorf("out = %q, want prefix %q", f.out(), want)
	}
	if got := keys(f.pane); !slices.Equal(got, typedArgv) {
		t.Errorf("keys = %q, want the line typed once with one Enter", got)
	}
	if rows := nudgeRows(t, f); len(rows) != 1 || !strings.Contains(rows[0], `"result":"typed, not delivered"`) {
		t.Errorf("rows = %q, want one nudge row with the undelivered result", rows)
	}

	// The same call where typing makes the lead read its inbox is accepted.
	f = newArm(t)
	if rc := f.run(Request{Target: featX}); rc != 0 || !strings.HasPrefix(f.out(), "nudge accepted: ") {
		t.Errorf("rc = %d, out = %q, want accepted at 0", rc, f.out())
	}
}

func TestRunWaitReportsAnUndeliveredNudge(t *testing.T) {
	parkedFrames := func() []string {
		return []string{
			fixture(t, "meter.2s.1.2k.txt"),
			fixture(t, "done_idle.txt"), fixture(t, "done_idle.txt"),
			fixture(t, "nudge_typed.txt"), fixture(t, "meter.2s.1.2k.txt"),
		}
	}

	f := newArm(t)
	f.keepUnread = true
	f.pane.frames = parkedFrames()
	f.env = map[string]string{"CREW_NUDGE_WAIT_INTERVAL": "5"}
	if rc := f.run(Request{Wait: "30", Target: idleReq}); rc != 3 {
		t.Fatalf("rc = %d, want 3, out = %q", rc, f.out())
	}
	if want := "nudge typed, not delivered: " + leadID + " " + idleReq + " — "; !strings.Contains(f.out(), want) {
		t.Errorf("out = %q, want %q", f.out(), want)
	}
	if rows := nudgeRows(t, f); len(rows) != 1 || !strings.Contains(rows[0], `"result":"typed, not delivered"`) {
		t.Errorf("rows = %q, want one nudge row with the undelivered result", rows)
	}
	if len(f.bus.appended) != 3 {
		t.Fatalf("%s, want waiting, nudge and resolved rows", f.rowsText())
	}
	for _, want := range []string{`"state":"resolved"`, `"result":"typed, not delivered"`, `"rc":3`} {
		if !strings.Contains(f.rowAt(2), want) {
			t.Errorf("resolved row %s lacks %s", f.rowAt(2), want)
		}
	}

	// Typing that makes the lead read its inbox resolves as accepted, as before.
	f = newArm(t)
	f.pane.frames = parkedFrames()
	f.env = map[string]string{"CREW_NUDGE_WAIT_INTERVAL": "5"}
	if rc := f.run(Request{Wait: "30", Target: idleReq}); rc != 0 {
		t.Fatalf("rc = %d, want 0, out = %q", rc, f.out())
	}
	if !strings.Contains(f.rowAt(2), `"result":"accepted"`) {
		t.Errorf("resolved row %s, want accepted", f.rowAt(2))
	}

	// A second --wait for the same msg reports the undelivered row and types nothing.
	f = newArm(t)
	f.rows = append(dispatchRows(t, "claude"), anyRows(t,
		`{"ts":2,"crew_id":"c1","kind":"nudge","to":"`+idleReq+`","result":"typed, not delivered","detail":"mark not advanced","msg_ts":`+idleTS+`}`)...)
	if rc := f.run(Request{Wait: "30", Target: idleReq}); rc != 3 {
		t.Fatalf("rc = %d, want 3, out = %q", rc, f.out())
	}
	if want := "nudge already typed: " + leadID + " " + idleReq + " — typed, not delivered: mark not advanced"; !strings.Contains(f.out(), want) {
		t.Errorf("out = %q, want %q", f.out(), want)
	}
	if got := keys(f.pane); len(got) != 0 {
		t.Errorf("a second --wait typed again: %q", got)
	}
}

func TestRunWaitJoining(t *testing.T) {
	f := newArm(t)
	f.holdLock = strconv.Itoa(os.Getpid())
	// A joiner waits for the lock: it reports the first waiter's outcome once it owns
	// the lead, never while another call holds it.
	f.releasePath, f.releaseAfter = f.lockDir(), 1
	// The first waiter resolved this lead's nudge after the joiner started, for a msg
	// at least as new: the joiner reports it instead of typing.
	f.rows = append(dispatchRows(t, "claude"), anyRows(t,
		`{"ts":9999999999999,"crew_id":"c1","kind":"nudge_wait","state":"resolved","to":"`+idleReq+
			`","result":"accepted","rc":0,"detail":"the lead took the line","msg_ts":`+idleTS+`}`)...)
	if rc := f.run(Request{Wait: "30", Target: idleReq}); rc != 0 {
		t.Fatalf("rc = %d, stderr = %q", rc, f.errOut())
	}
	if !strings.Contains(f.out(), "nudge joining: "+leadID+" "+idleReq+" — another crew nudge --wait (pid "+f.holdLock+") owns this lead's wait") {
		t.Errorf("out = %q", f.out())
	}
	if !strings.Contains(f.out(), "nudge joined: "+leadID+" "+idleReq+" — accepted: the lead took the line") {
		t.Errorf("out = %q", f.out())
	}
	if len(f.bus.appended) != 0 {
		t.Errorf("a joiner records no row of its own: %s", f.rowsText())
	}
	for _, c := range f.pane.tmux {
		if strings.HasPrefix(c, "send-keys") {
			t.Errorf("a joiner that took an outcome typed: %q", c)
		}
	}
}

// The outcome a joiner reports has to cover its own directive: `joined.jq` reads only a
// row posted after the joiner started and for a msg at least as new, so an older
// directive's outcome never answers a newer one. With nothing to join onto, the joiner
// waits for the lead itself and types.
func TestRunWaitJoinerSkipsAnOlderMsgsOutcome(t *testing.T) {
	f := newArm(t)
	f.holdLock = strconv.Itoa(os.Getpid())
	f.releasePath, f.releaseAfter = f.lockDir(), 1
	// Resolved after the joiner started, but for msg_ts 1: an older directive.
	f.rows = append(dispatchRows(t, "claude"), anyRows(t,
		`{"ts":9999999999999,"crew_id":"c1","kind":"nudge_wait","state":"resolved","to":"`+idleReq+
			`","result":"read","rc":0,"detail":"older msg","msg_ts":1}`)...)
	if rc := f.run(Request{Wait: "30", Target: idleReq}); rc != 0 {
		t.Fatalf("rc = %d, stderr = %q", rc, f.errOut())
	}
	if !strings.Contains(f.out(), "nudge joining: "+leadID) {
		t.Errorf("out = %q, want the joining line first", f.out())
	}
	if strings.Contains(f.out(), "nudge joined") {
		t.Errorf("out = %q, want the older msg's outcome refused", f.out())
	}
	if !strings.Contains(f.out(), "nudge accepted: "+leadID+" "+idleReq) {
		t.Errorf("out = %q, want the joiner's own accepted nudge", f.out())
	}
	if got := keys(f.pane); !slices.Equal(got, typedArgv) {
		t.Errorf("keys = %q, want %q", got, typedArgv)
	}
}

func TestRunWaitJoinerTimesOut(t *testing.T) {
	f := newArm(t)
	f.holdLock = strconv.Itoa(os.Getpid())
	f.rows = dispatchRows(t, "claude")
	// A zero budget refuses on the first look: the other waiter still owns the lead.
	if rc := f.run(Request{Wait: "0", Target: idleReq}); rc != 2 {
		t.Fatalf("rc = %d, stderr = %q", rc, f.errOut())
	}
	if want := "refused — still waiting on another crew nudge --wait (pid " + f.holdLock + ")"; f.errOut() != want {
		t.Errorf("stderr = %q, want %q", f.errOut(), want)
	}
	for _, c := range f.pane.tmux {
		if strings.HasPrefix(c, "send-keys") {
			t.Errorf("a joiner typed: %q", c)
		}
	}
}

func TestRunWaitAlreadyTyped(t *testing.T) {
	f := newArm(t)
	f.rows = append(dispatchRows(t, "claude"), anyRows(t,
		`{"ts":2,"crew_id":"c1","kind":"nudge","to":"`+idleReq+`","result":"held","detail":"still in the box","msg_ts":`+idleTS+`}`)...)
	if rc := f.run(Request{Wait: "30", Target: idleReq}); rc != 3 {
		t.Fatalf("rc = %d, want 3 (a held nudge is typed-but-not-accepted)", rc)
	}
	if !strings.Contains(f.out(), "nudge already typed: "+leadID+" "+idleReq+" — held: still in the box") {
		t.Errorf("out = %q", f.out())
	}
	for _, c := range f.pane.tmux {
		if strings.HasPrefix(c, "send-keys") {
			t.Errorf("--wait that found a nudge typed: %q", c)
		}
	}

	// The same check with an accepted outcome exits 0.
	f = newArm(t)
	f.rows = append(dispatchRows(t, "claude"), anyRows(t,
		`{"ts":2,"crew_id":"c1","kind":"nudge","to":"`+idleReq+`","result":"accepted","detail":"took the line","msg_ts":`+idleTS+`}`)...)
	if rc := f.run(Request{Wait: "30", Target: idleReq}); rc != 0 {
		t.Fatalf("rc = %d, stderr = %q", rc, f.errOut())
	}
}

func TestRunWaitLeadReadIt(t *testing.T) {
	f := newArm(t)
	f.rows = dispatchRows(t, "claude")
	// The directive was there when the call started and is gone by the next look:
	// the lead read it, so nothing is typed.
	f.unreadSeq = []string{idleTS + " " + idleTS + " dispatcher", ""}
	if rc := f.run(Request{Wait: "30", Target: idleReq}); rc != 0 {
		t.Fatalf("rc = %d, stderr = %q", rc, f.errOut())
	}
	if want := "nudge not needed: " + leadID + " " + idleReq +
		" — the lead read the msg during the wait; nothing typed"; !strings.Contains(f.out(), want) {
		t.Errorf("out = %q, want %q", f.out(), want)
	}
	for _, c := range f.pane.tmux {
		if strings.HasPrefix(c, "send-keys") {
			t.Errorf("a read msg was typed for: %q", c)
		}
	}
}

func TestRunWaitParksThenTypes(t *testing.T) {
	f := newArm(t)
	// Mid-turn on the first look, idle on the second: one waiting row, then the nudge.
	f.pane.frames = []string{
		fixture(t, "meter.2s.1.2k.txt"),
		fixture(t, "done_idle.txt"), fixture(t, "done_idle.txt"),
		fixture(t, "nudge_typed.txt"), fixture(t, "meter.2s.1.2k.txt"),
	}
	f.env = map[string]string{"CREW_NUDGE_WAIT_INTERVAL": "5"}
	if rc := f.run(Request{Wait: "30", Target: idleReq}); rc != 0 {
		t.Fatalf("rc = %d, stderr = %q", rc, f.errOut())
	}
	if !strings.Contains(f.out(), "nudge waiting: "+leadID+" "+idleReq+" — live turn; re-checking every 5s for up to 30s") {
		t.Errorf("out = %q", f.out())
	}
	if got := keys(f.pane); !slices.Equal(got, typedArgv) {
		t.Errorf("keys = %q, want %q", got, typedArgv)
	}
	if f.ticks("5") != 1 {
		t.Errorf("slept %v, want one 5s tick", f.slept)
	}
	if _, err := os.Stat(f.lockDir()); err == nil {
		t.Error("the wait lock leaked")
	}
	first, second, third := f.rowAt(0), f.rowAt(1), f.rowAt(2)
	for _, want := range []string{`"kind":"nudge_wait"`, `"state":"waiting"`, `"result":""`, `"detail":"live turn"`} {
		if !strings.Contains(first, want) {
			t.Errorf("waiting row %s lacks %s", first, want)
		}
	}
	if strings.Contains(first, `"rc"`) {
		t.Errorf("waiting row %s has an rc before there is one", first)
	}
	if !strings.Contains(second, `"kind":"nudge"`) || !strings.Contains(second, `"result":"accepted"`) {
		t.Errorf("second row %s, want the accepted nudge", second)
	}
	for _, want := range []string{`"kind":"nudge_wait"`, `"state":"resolved"`, `"result":"accepted"`, `"rc":0`} {
		if !strings.Contains(third, want) {
			t.Errorf("resolved row %s lacks %s", third, want)
		}
	}
}

func TestRunWaitTimeout(t *testing.T) {
	f := newArm(t)
	f.pane.frames = []string{fixture(t, "meter.2s.1.2k.txt")}
	f.env = map[string]string{"CREW_NUDGE_WAIT_INTERVAL": "5"}
	if rc := f.run(Request{Wait: "10", Target: idleReq}); rc != 2 {
		t.Fatalf("rc = %d, stderr = %q", rc, f.errOut())
	}
	if want := "refused — live turn or no idle input box (waited 10s)"; f.errOut() != want {
		t.Errorf("stderr = %q, want %q", f.errOut(), want)
	}
	// Two ticks of 5s spend the 10s budget; the third look times out.
	if f.ticks("5") != 2 {
		t.Errorf("slept %v, want two 5s ticks", f.slept)
	}
	if len(f.bus.appended) != 2 {
		t.Fatalf("%s, want a waiting row and a resolved timeout", f.rowsText())
	}
	if !strings.Contains(f.rowAt(0), `"state":"waiting"`) {
		t.Errorf("first row = %s", f.rowAt(0))
	}
	timeout := f.rowAt(1)
	for _, want := range []string{`"state":"resolved"`, `"result":"timeout"`, `"rc":2`, `"msg_ts":1700000000000`} {
		if !strings.Contains(timeout, want) {
			t.Errorf("timeout row %s lacks %s", timeout, want)
		}
	}
	// The lock this call created is gone on every exit path.
	if _, err := os.Stat(f.lockDir()); err == nil {
		t.Error("the wait lock leaked")
	}
}

// A frame the wait must not sit through — a draft, a dialog, a permission prompt, a
// freshly booted engine — refuses on the first look: no waiting row, no sleep, and only
// the one capture that refused.
func TestRunWaitRefusesNonLiveTurnImmediately(t *testing.T) {
	for _, tc := range []struct {
		name   string
		frame  string
		reason string
	}{
		{"unsent draft", "nudge_draft.txt", "unsent input in the input box"},
		{"option-select dialog", "prompt_select.txt", "dialog on screen (option-select or workspace trust)"},
		{"permission dialog", "rw_permission.txt", "permission dialog on screen"},
		{"no finished turn", "nudge_fresh.txt", "no finished-turn marker above the input box"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newArm(t)
			f.pane.frames = []string{fixture(t, tc.frame)}
			if rc := f.run(Request{Wait: "30", Target: idleReq}); rc != 2 {
				t.Fatalf("rc = %d, stderr = %q", rc, f.errOut())
			}
			if f.errOut() != "refused — "+tc.reason {
				t.Errorf("stderr = %q, want %q", f.errOut(), tc.reason)
			}
			if len(f.slept) != 0 {
				t.Errorf("a dialog or draft must not be waited out, slept %v", f.slept)
			}
			if len(f.bus.appended) != 0 {
				t.Errorf("a refusal before any waiting row records nothing: %s", f.rowsText())
			}
			if f.pane.captures != 1 {
				t.Errorf("%d captures, want the single gate read that refused", f.pane.captures)
			}
		})
	}
}

// A lead on an engine with no verifiable idle frame, and a lead with nothing to read,
// both refuse on the arm's own gates: before the wait loop, before any sleep, with no
// row saying a wait ever started.
func TestRunWaitRefusesACodexLeadAndAMissingMsg(t *testing.T) {
	for _, tc := range []struct {
		name   string
		engine string
		unread string
		want   string
	}{
		{
			name: "codex lead", engine: "codex", unread: idleTS + " " + idleTS + " dispatcher",
			want: "refused — no verified idle lead frame for codex",
		},
		{
			name: "no unread msg", engine: "claude",
			want: "no unread msg from dispatcher:c1 or a role to " + idleReq,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newArm(t)
			f.rows = dispatchRows(t, tc.engine)
			f.unread = tc.unread
			f.pane.frames = []string{fixture(t, "done_idle.txt")}
			if rc := f.run(Request{Wait: "60", Target: idleReq}); rc != 2 ||
				!strings.Contains(f.errOut(), tc.want) {
				t.Errorf("rc = %d, stderr = %q, want %q", rc, f.errOut(), tc.want)
			}
			if len(f.slept) != 0 || len(f.bus.appended) != 0 {
				t.Errorf("waited %v and recorded %d rows before refusing", f.slept, len(f.bus.appended))
			}
		})
	}
}

// A follow-up msg landing mid-wait is not a new directive to chase and not a reason to
// stop: the oldest unread is what the loop reads, and it is unchanged, so the call types
// once and its row keeps pointing at the directive the call started for.
func TestRunWaitStillTypesOnceForAFollowUpMsg(t *testing.T) {
	f := newArm(t)
	// Scan 1 is the arm's own gate; scan 2, inside the wait, sees a newer msg too.
	f.unreadSeq = []string{
		idleTS + " " + idleTS + " dispatcher",
		idleTS + " " + "1800000000000 dispatcher",
	}
	f.pane.frames = []string{
		fixture(t, "meter.2s.1.2k.txt"),
		fixture(t, "done_idle.txt"), fixture(t, "done_idle.txt"),
		fixture(t, "nudge_typed.txt"), fixture(t, "meter.2s.1.2k.txt"),
	}
	f.env = map[string]string{"CREW_NUDGE_WAIT_INTERVAL": "5"}
	if rc := f.run(Request{Wait: "30", Target: idleReq}); rc != 0 {
		t.Fatalf("rc = %d, stderr = %q", rc, f.errOut())
	}
	if got := keys(f.pane); !slices.Equal(got, typedArgv) {
		t.Errorf("keys = %q, want the line typed once with one Enter", got)
	}
	// One nudge row, accepted, for the directive the call opened on — not the follow-up.
	var nudges []string
	for _, row := range f.bus.appended {
		if s := rowJSON(f.t, row); strings.Contains(s, `"kind":"nudge"`) {
			nudges = append(nudges, s)
		}
	}
	if len(nudges) != 1 {
		t.Fatalf("%d nudge rows, want 1:\n%s", len(nudges), f.rowsText())
	}
	for _, want := range []string{`"result":"accepted"`, `"msg_ts":1700000000000`} {
		if !strings.Contains(nudges[0], want) {
			t.Errorf("row %s lacks %s", nudges[0], want)
		}
	}
}

// A dialog raised during the wait ends it at once, exactly as it refuses on the first
// look: waiting once, then a `refused` outcome, and no key ever sent.
func TestRunWaitStopsOnADialogThatAppearsMidWait(t *testing.T) {
	f := newArm(t)
	f.pane.frames = []string{
		fixture(t, "meter.2s.1.2k.txt"),
		fixture(t, "prompt_select.txt"),
	}
	f.env = map[string]string{"CREW_NUDGE_WAIT_INTERVAL": "5"}
	if rc := f.run(Request{Wait: "60", Target: idleReq}); rc != 2 {
		t.Fatalf("rc = %d, stderr = %q", rc, f.errOut())
	}
	if want := "refused — dialog on screen (option-select or workspace trust)"; f.errOut() != want {
		t.Errorf("stderr = %q, want %q", f.errOut(), want)
	}
	for _, c := range f.pane.tmux {
		if strings.HasPrefix(c, "send-keys") {
			t.Errorf("a dialog got a keystroke: %q", c)
		}
	}
	if len(f.bus.appended) != 2 {
		t.Fatalf("%s, want a waiting row and a resolved refusal", f.rowsText())
	}
	if !strings.Contains(f.rowAt(0), `"state":"waiting"`) {
		t.Errorf("first row = %s", f.rowAt(0))
	}
	for _, want := range []string{`"state":"resolved"`, `"result":"refused"`, `"rc":2`} {
		if !strings.Contains(f.rowAt(1), want) {
			t.Errorf("resolved row %s lacks %s", f.rowAt(1), want)
		}
	}
}

func TestRunWaitRowFollowsCrewClock(t *testing.T) {
	f := newArm(t)
	clockFile := t.TempDir() + "/clock"
	if err := os.WriteFile(clockFile, []byte("1000\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.pane.frames = []string{
		fixture(t, "meter.2s.1.2k.txt"),
		fixture(t, "done_idle.txt"), fixture(t, "done_idle.txt"),
		fixture(t, "nudge_typed.txt"), fixture(t, "meter.2s.1.2k.txt"),
	}
	deps := newDeps(f.pane, f.bus, f.env)
	deps.Clock = clock.Clock{Now: func() time.Time { return time.UnixMilli(f.now) }, CrewClock: clockFile}
	deps.Sleep = func(_ context.Context, secs string) error {
		f.slept = append(f.slept, secs)
		return nil
	}
	if rc := Run(context.Background(), Request{Wait: "30", Target: idleReq}, f.paths, f.stdout, f.stderr, Options{
		Deps: deps, CrewID: func() string { return f.crewID },
		Git:    &gittest.Fake{Out: map[string]string{"rev-parse --show-toplevel": ""}},
		Exists: func(string) bool { return false },
		Unread: f.scan,
		Rows:   func(int) ([]any, bool) { return f.rows, true },
		PID:    4242,
	}); rc != 0 {
		t.Fatalf("rc = %d, stderr = %q", rc, f.errOut())
	}
	// CREW_CLOCK moves the wait rows and the loop's waits; the nudge row's stamp is jq's
	// `now*1000|floor`, which is real time either way.
	waiting, nudge, resolved := f.rowAt(0), f.rowAt(1), f.rowAt(2)
	for _, rowText := range []string{waiting, resolved} {
		if !strings.Contains(rowText, `"ts":1000000`) {
			t.Errorf("wait row %s does not follow CREW_CLOCK", rowText)
		}
	}
	if strings.Contains(nudge, `"ts":1000000,`) {
		t.Errorf("nudge row %s followed CREW_CLOCK", nudge)
	}
	if !strings.Contains(nudge, `"ts":17`) && !strings.Contains(nudge, `"ts":18`) {
		t.Errorf("nudge row %s is not stamped with real time", nudge)
	}
}

func TestRunWaitParsesOnlyDigits(t *testing.T) {
	for _, tc := range []struct {
		name   string
		req    Request
		budget string
	}{
		{"no value waits the default", Request{Wait: "1800", Target: idleReq}, "1800"},
		{"value", Request{Wait: "7", Target: idleReq}, "7"},
		// A zero budget is a budget: it spends itself on the first look.
		{"zero", Request{Wait: "0", Target: idleReq}, "0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newArm(t)
			f.pane.frames = []string{fixture(t, "meter.2s.1.2k.txt")}
			f.env = map[string]string{"CREW_NUDGE_WAIT_INTERVAL": "1"}
			// The budget shows up verbatim in the timeout line, which is how the test
			// reads back what `--wait` took.
			if rc := f.run(tc.req); rc != 2 {
				t.Fatalf("rc = %d, stderr = %q", rc, f.errOut())
			}
			if !strings.Contains(f.errOut(), "(waited "+tc.budget+"s)") {
				t.Errorf("stderr = %q, want a %ss budget", f.errOut(), tc.budget)
			}
		})
	}

}

func TestNewRequest(t *testing.T) {
	str := func(s string) *string { return &s }
	for _, tc := range []struct {
		name   string
		target string
		wait   *string
		want   Request
		ok     bool
	}{
		{"no wait", "nova", nil, Request{Target: "nova"}, true},
		{"bare wait is the default", "nova", str(""), Request{Target: "nova", Wait: "1800"}, true},
		{"digits", "nova", str("5"), Request{Target: "nova", Wait: "5"}, true},
		{"at the cap", "nova", str("86400"), Request{Target: "nova", Wait: "86400"}, true},
		{"over the cap", "nova", str("86401"), Request{Target: "nova", Wait: "86400"}, true},
		{"overflowing", "nova", str("99999999999999999999999"), Request{Target: "nova", Wait: "86400"}, true},
		// `--wait abc nova` is two targets, which the arm refuses rather than reading as a wait.
		{"word with a target is a second target", "nova", str("abc"), Request{Target: "nova"}, false},
		// `--wait nova` is a wait for a target named nova, budget still the default.
		{"word with no target is the target", "", str("nova"), Request{Target: "nova", Wait: "1800"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := NewRequest("", tc.target, tc.wait)
			if ok != tc.ok || (ok && got != tc.want) {
				t.Errorf("NewRequest = %+v, %v; want %+v, %v", got, ok, tc.want, tc.ok)
			}
		})
	}
}

// remoteLog seeds the bus with the dispatch rows that put branches on hosts.
func (f *armFixture) remoteLog(rows ...string) {
	f.t.Helper()
	if err := os.MkdirAll(f.paths.Dir, 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(f.paths.Log, []byte(strings.Join(rows, "\n")+"\n"), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

const farRow = `{"ts":5,"crew_id":"c1","kind":"dispatch","branch":"feat/far","name":"iris","host":"mini","remote":true}`

type remoteCall struct {
	host string
	argv []string
}

func TestRunRoutesARemoteWorker(t *testing.T) {
	for _, tc := range []struct {
		name string
		req  Request
		argv []string
	}{
		{"branch", Request{Target: "feat/far"}, []string{"crew", "nudge", "--crew", "c1", "--", "feat/far"}},
		{"codename", Request{Target: "iris"}, []string{"crew", "nudge", "--crew", "c1", "--", "feat/far"}},
		{"wait", Request{Target: "iris", Wait: "60"}, []string{"crew", "nudge", "--crew", "c1", "--wait", "60", "--", "feat/far"}},
		{"crew flag", Request{Crew: "c1", Target: "feat/far"}, []string{"crew", "nudge", "--crew", "c1", "--", "feat/far"}},
		{"session id", Request{Target: "worker:feat/far#s1-2"}, []string{"crew", "nudge", "--crew", "c1", "--", "worker:feat/far#s1-2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newArm(t)
			f.remoteLog(farRow)
			var calls []remoteCall
			f.remote = func(host string, argv []string, _ bool) int {
				calls = append(calls, remoteCall{host, argv})
				return 3
			}
			if rc := f.run(tc.req); rc != 3 {
				t.Fatalf("rc = %d (stderr %q), want the remote's 3", rc, f.errOut())
			}
			if len(calls) != 1 || calls[0].host != "mini" || !reflect.DeepEqual(calls[0].argv, tc.argv) {
				t.Fatalf("remote calls = %v, want one to mini with %v", calls, tc.argv)
			}
			if f.out() != "" || f.pane.captures != 0 || len(f.bus.appended) != 0 {
				t.Errorf("a routed nudge touched the local pane or bus: out %q captures %d rows %d", f.out(), f.pane.captures, len(f.bus.appended))
			}
		})
	}
}

// The newest dispatch row's crew_layout decides crew scope; argv is the same.
func TestRunRoutesAsCrewScopeByLayout(t *testing.T) {
	for _, tc := range []struct {
		name  string
		row   string
		scope bool
	}{
		{"layout 2", `{"ts":5,"crew_id":"c1","kind":"dispatch","branch":"feat/far","name":"iris","host":"mini","remote":true,"crew_layout":2}`, true},
		{"layout 1", `{"ts":5,"crew_id":"c1","kind":"dispatch","branch":"feat/far","name":"iris","host":"mini","remote":true,"crew_layout":1}`, false},
		{"no layout", farRow, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newArm(t)
			f.remoteLog(tc.row)
			var scope []bool
			var argvs [][]string
			f.remote = func(_ string, argv []string, crewScope bool) int {
				scope, argvs = append(scope, crewScope), append(argvs, argv)
				return 0
			}
			if rc := f.run(Request{Target: "iris", Wait: "60"}); rc != 0 {
				t.Fatalf("rc = %d, stderr = %q", rc, f.errOut())
			}
			want := []string{"crew", "nudge", "--crew", "c1", "--wait", "60", "--", "feat/far"}
			if !reflect.DeepEqual(scope, []bool{tc.scope}) || !reflect.DeepEqual(argvs, [][]string{want}) {
				t.Fatalf("scope %v argv %v, want %v %v", scope, argvs, tc.scope, want)
			}
		})
	}
}

func TestRunWithoutARemoteRowStaysLocal(t *testing.T) {
	f := newArm(t)
	f.remoteLog(farRow)
	f.remote = func(string, []string, bool) int { t.Fatal("a local worker's nudge reached Remote"); return 0 }
	if rc := f.run(Request{Target: featX}); rc != 0 {
		t.Fatalf("rc = %d, stderr = %q", rc, f.errOut())
	}
	if !strings.Contains(f.out(), "nudge accepted: "+leadID+" "+idleReq) {
		t.Errorf("out = %q", f.out())
	}
}

func TestRunRefusesATargetOnBothSides(t *testing.T) {
	f := newArm(t)
	f.pane.windows = f.windowRows("@7", featX, "iris")
	f.remoteLog(farRow)
	f.remote = func(string, []string, bool) int { t.Fatal("an ambiguous target reached Remote"); return 0 }
	want := "ambiguous target 'iris' — matches a local worker (feat/x) and a remote one on mini (feat/far); pass a branch"
	if rc := f.run(Request{Target: "iris"}); rc != 1 || f.errOut() != want {
		t.Errorf("rc = %d, stderr = %q, want 1 and %q", rc, f.errOut(), want)
	}
}

func TestRunDispatcherGateComesBeforeRouting(t *testing.T) {
	f := newArm(t)
	f.env = map[string]string{"CREW_WORKER_ID": "worker:feat/x#s1-1"}
	f.remoteLog(farRow)
	f.remote = func(string, []string, bool) int { t.Fatal("a worker's nudge reached Remote"); return 0 }
	if rc := f.run(Request{Target: "iris"}); rc != 2 {
		t.Errorf("rc = %d, want the dispatcher-only refusal's 2", rc)
	}
}

// An agent-finished frame parks the --wait loop like a live turn, then types once a
// later look finds the frame unchanged past the stability window.
func TestRunWaitConfirmsAnAgentFinishedFrame(t *testing.T) {
	f := newArm(t)
	agent := fixture(t, "nudge_agent_finished.txt")
	f.pane.frames = []string{agent, agent, agent, fixture(t, "nudge_typed.txt"), fixture(t, "meter.2s.1.2k.txt")}
	f.env = map[string]string{"CREW_NUDGE_WAIT_INTERVAL": "15"}
	if rc := f.run(Request{Wait: "60", Target: idleReq}); rc != 0 {
		t.Fatalf("rc = %d, stderr = %q", rc, f.errOut())
	}
	if f.ticks("15") != 1 {
		t.Errorf("slept %v, want one 15s tick", f.slept)
	}
	if got := keys(f.pane); !slices.Equal(got, typedArgv) {
		t.Errorf("keys = %q, want %q", got, typedArgv)
	}
}

// Without --wait one look at that frame refuses and names --wait.
func TestRunRefusesAnAgentFinishedFrameWithoutWait(t *testing.T) {
	f := newArm(t)
	f.pane.frames = []string{fixture(t, "nudge_agent_finished.txt")}
	if rc := f.run(Request{Target: idleReq}); rc != 2 {
		t.Fatalf("rc = %d, stderr = %q", rc, f.errOut())
	}
	if want := "refused — " + ReasonAgentOnce; f.errOut() != want {
		t.Errorf("stderr = %q, want %q", f.errOut(), want)
	}
	if got := keys(f.pane); len(got) != 0 {
		t.Errorf("typed on a single look: %q", got)
	}
}
