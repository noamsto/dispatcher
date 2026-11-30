package stall

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/clock"
	"github.com/noamsto/dispatcher/crew/internal/nudge"
	"github.com/noamsto/dispatcher/crew/internal/proc/proctest"
	"github.com/noamsto/dispatcher/crew/internal/sender"
	"github.com/noamsto/dispatcher/crew/internal/stall/probe"
	"github.com/noamsto/dispatcher/crew/internal/tmux/tmuxtest"
	"github.com/noamsto/dispatcher/crew/internal/unread"
)

// fake is a scripted probe.Probes that counts what the loop asked for.
type fake struct {
	newProbes, samples, busReads int
	pane                         string
	sample                       func(n int) (string, bool) // n is the 0-based sample index
	paneModel, paneCmd           string
	panePID                      int
	paneStamp                    string
	sh                           func(op string, args ...string) (string, int)
	shc                          func(ctx context.Context, op string, args ...string) (string, int) // wins over sh
	// unread answers D6's in-process scan and unreadCalls logs its modes: since
	// #968 the scan is not a side effect that leaves the process, so the D6 rows
	// read this list where they used to find the `--sh unread` argv.
	unread      func(mode string) string
	unreadCalls []string
	// nudge is D6's type, and nudgeHook logs it into shCalls: the D6 rows check
	// "the type" as the side effect that leaves the process, which is how the
	// bash `--sh nudge` op used to appear.
	nudge   func(context.Context, nudge.PaneRequest) (string, int)
	shCalls []string
	opts    [][]string // tmux set-option argv
	tm      tmuxtest.Fake
	busRows func(path string, sinceMS int64, maxLines int) ([]any, bool)
}

func newFake() *fake { return &fake{} }

// unreadSeam is the fake's D6 scan: it logs the mode, then answers whatever
// the test scripted; unscripted answers are the empty scan.
func (f *fake) unreadSeam() func(context.Context, unread.Mode) string {
	return func(_ context.Context, mode unread.Mode) string {
		f.unreadCalls = append(f.unreadCalls, string(mode))
		if f.unread == nil {
			return ""
		}
		return f.unread(string(mode))
	}
}

// nudgeHook is the fake's D6 type: it logs the argv the bash op used to receive, then
// answers whatever the test scripted. A test that never scripts one is not checking
// what was typed, so it reads accepted.
func (f *fake) nudgeHook() func(context.Context, nudge.PaneRequest) (string, int) {
	return func(ctx context.Context, req nudge.PaneRequest) (string, int) {
		f.shCalls = append(f.shCalls,
			"nudge "+req.Pane+" "+req.Engine+" "+req.Session+" "+req.Crew+" "+req.MsgTS)
		if f.nudge == nil {
			return "", 0
		}
		return f.nudge(ctx, req)
	}
}

// releaseHook is the fake's finished-worker release: it logs the argv the bash op
// used to receive and answers what f.sh/f.shc script for "release" through the
// --sh decode, so a status that decodes to ok=false is a release that failed.
func (f *fake) releaseHook() func(context.Context, string, string, string, int64, int64) (int, error) {
	return func(ctx context.Context, branch, session, state string, tsMS, grace int64) (int, error) {
		args := []string{branch, session, state, strconv.FormatInt(tsMS, 10), strconv.FormatInt(grace, 10)}
		f.shCalls = append(f.shCalls, strings.Join(append([]string{"release"}, args...), " "))
		rc := shOffset
		switch {
		case f.shc != nil:
			_, rc = f.shc(ctx, "release", args...)
		case f.sh != nil:
			_, rc = f.sh("release", args...)
		}
		verdict, ok := shVerdict(rc)
		if !ok {
			return 0, fmt.Errorf("release failed (status %d)", rc)
		}
		return verdict, nil
	}
}

// tmuxFunc answers the loop's pane reads; set-option lands in f.opts.
func (f *fake) tmuxFunc(args []string) (string, error) {
	switch args[0] {
	case "capture-pane":
		if slices.Contains(args, "-e") {
			return "", nil
		}
		n := f.samples
		f.samples++
		text, alive := "frame "+strconv.Itoa(n), true
		if f.sample != nil {
			text, alive = f.sample(n)
		}
		if !alive {
			return text, tmuxtest.ErrNoServer
		}
		return text, nil
	case "list-panes":
		return f.pane + "\t" + f.paneCmd + "\t" + strconv.Itoa(f.panePID) + "\t" + f.paneStamp, nil
	case "show-options":
		return f.paneModel, nil
	case "set-option":
		f.opts = append(f.opts, args)
	}
	return "", nil
}

func (f *fake) probes() probe.Probes {
	f.tm.Func = f.tmuxFunc
	return probe.Probes{
		Env:           probe.Env{Pane: f.pane, Getenv: func(string) string { return "" }},
		Tmux:          &f.tm,
		Load:          func(context.Context) string { return "" },
		Top:           func(context.Context) string { return "" },
		RefreshBudget: func(context.Context) {},
		Sh: func(ctx context.Context, op string, args ...string) (string, int) {
			f.shCalls = append(f.shCalls, strings.Join(append([]string{op}, args...), " "))
			switch {
			case f.shc != nil:
				return f.shc(ctx, op, args...)
			case f.sh == nil:
				return "", shOffset
			}
			return f.sh(op, args...)
		},
		BusRows: func(path string, sinceMS int64, maxLines int) ([]any, bool) {
			f.busReads++
			if f.busRows != nil {
				return f.busRows(path, sinceMS, maxLines)
			}
			return probe.BusRows(path, sinceMS, maxLines)
		},
	}
}

// harness is a temp bus plus a virtual clock seeded at the real time, the way
// CREW_CLOCK starts in production, so rows stamped seed*1000 are in this run.
type harness struct {
	t      *testing.T
	f      *fake
	crew   string
	paths  bus.Paths
	clock  clock.Clock
	seed   int64
	ctx    context.Context
	stderr bytes.Buffer
}

func newHarness(t *testing.T, f *fake) *harness {
	t.Helper()
	dir := t.TempDir()
	seed := time.Now().Unix()
	clockFile := dir + "/clock"
	if err := os.WriteFile(clockFile, []byte(strconv.FormatInt(seed, 10)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return &harness{
		t: t, f: f, crew: "c1", seed: seed, ctx: t.Context(),
		paths: bus.Paths{Common: dir, Dir: dir + "/crew", Log: dir + "/crew/events.jsonl"},
		clock: clock.Clock{Now: time.Now, CrewClock: clockFile},
	}
}

func (h *harness) options() Options {
	return Options{
		CrewID: func() string { return h.crew },
		Clock:  h.clock,
		Unread: h.f.unreadSeam(),
		NewProbes: func(pane string) probe.Probes {
			h.f.newProbes++
			h.f.pane = pane
			return h.f.probes()
		},
		Nudge:      h.f.nudgeHook(),
		Release:    h.f.releaseHook(),
		BudgetFile: h.paths.Common + "/engine-budget.json",
		PID:        os.Getpid(),
	}
}

func (h *harness) run(req Request) (int, string) {
	h.stderr.Reset()
	code := Run(h.ctx, req, h.paths, &h.stderr, h.options())
	return code, h.stderr.String()
}

func (h *harness) clockText() string {
	data, _ := os.ReadFile(h.clock.CrewClock)
	return strings.TrimSpace(string(data))
}

// watch builds the watch Run would, for driving its methods directly.
func (h *harness) watch(req Request) *watch {
	h.t.Helper()
	cfg, err := parseArgs(req, func() string { return h.crew })
	if err != nil {
		h.t.Fatal(err)
	}
	cfg.runStartMS = (h.seed - 1) * 1000
	h.f.pane = cfg.pane
	return &watch{ctx: h.ctx, cfg: cfg, p: h.f.probes(), o: h.options(), paths: h.paths, stderr: &h.stderr}
}

func (h *harness) writeRows(rows ...string) {
	h.t.Helper()
	if err := os.MkdirAll(h.paths.Dir, 0o755); err != nil {
		h.t.Fatal(err)
	}
	fh, err := os.OpenFile(h.paths.Log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		h.t.Fatal(err)
	}
	defer func() { _ = fh.Close() }()
	for _, r := range rows {
		if _, err := fh.WriteString(r + "\n"); err != nil {
			h.t.Fatal(err)
		}
	}
}

// status is a status row in this run (ts = the clock seed, plus offset ms).
func (h *harness) status(from string, offMS int64, body string) string {
	return fmt.Sprintf(`{"ts":%d,"crew_id":"c1","from":%q,"to":"dispatcher:c1","kind":"status","body":%s}`,
		h.seed*1000+offMS, from, body)
}

func ptr(s string) *string { return &s }

func codeOf(err error) (int, bool) {
	var c exitCode
	if errors.As(err, &c) {
		return int(c), true
	}
	return 0, false
}

func TestRefreshView(t *testing.T) {
	cases := []struct {
		name string
		id   string
		rows func(h *harness) []string
		want busView
	}{
		{"no log", "feat/x", nil, busView{}},
		{"last own row wins", "feat/x", func(h *harness) []string {
			return []string{
				h.status("worker:feat/x", 0, `{"state":"working","detail":"a","source":"w"}`),
				h.status("worker:feat/x#s1-1", 5, `{"state":"blocked","detail":"quiet: x","source":"watchdog"}`),
			}
		}, busView{ts: 5, state: "blocked", source: "watchdog", detail: "quiet: x"}},
		{"previous run ignored", "feat/x", func(h *harness) []string {
			return []string{
				h.status("worker:feat/x", -1500, `{"state":"done"}`),
			}
		}, busView{}},
		{"slack second kept", "feat/x", func(h *harness) []string {
			return []string{h.status("worker:feat/x", -1000, `{"state":"working"}`)}
		}, busView{ts: -1000, state: "working"}},
		{"other crew, kind, branch ignored", "feat/x", func(h *harness) []string {
			return []string{
				h.status("worker:feat/x", 1, `{"state":"working"}`),
				strings.Replace(h.status("worker:feat/x", 2, `{"state":"done"}`), `"crew_id":"c1"`, `"crew_id":"c2"`, 1),
				strings.Replace(h.status("worker:feat/x", 3, `{"state":"done"}`), `"kind":"status"`, `"kind":"msg"`, 1),
				h.status("worker:feat/xy", 4, `{"state":"done"}`),
				h.status("role:feat/x:rev", 5, `{"state":"done"}`),
			}
		}, busView{ts: 1, state: "working"}},
		// The arm's IFS-tab read shifted the detail into bus_source here; Go
		// reads by name.
		{"detail without source", "feat/x", func(h *harness) []string {
			return []string{h.status("worker:feat/x", 7, `{"state":"blocked","detail":"waiting on review"}`)}
		}, busView{ts: 7, state: "blocked", detail: "waiting on review"}},
		{"older session no step-aside", "worker:feat/x#s100-1", func(h *harness) []string {
			return []string{
				h.status("worker:feat/x#s50-9", 1, `{"state":"working"}`),
				h.status("worker:feat/x#s100-1", 2, `{"state":"working","source":"x"}`),
			}
		}, busView{ts: 2, state: "working", source: "x"}},
		{"sessionless never steps aside", "feat/x", func(h *harness) []string {
			return []string{h.status("worker:feat/x#s900-9", 1, `{"state":"working"}`)}
		}, busView{ts: 1, state: "working"}},
		{"role row", "role:feat/x:rev", func(h *harness) []string {
			return []string{
				h.status("role:feat/x:rev", 1, `{"state":"blocked","source":"watchdog","detail":"prompt: p"}`),
				h.status("worker:feat/x", 2, `{"state":"done"}`),
			}
		}, busView{ts: 1, state: "blocked", source: "watchdog", detail: "prompt: p"}},
		// jq skips an input that errors and carries on with the next.
		{"bad rows skipped alone", "feat/x", func(h *harness) []string {
			return []string{
				h.status("worker:feat/x", 1, `{"state":"working"}`),
				h.status("worker:feat/x", 2, `"not an object"`),
				strings.Replace(h.status("worker:feat/x", 3, `{"state":"done"}`), `"from":"worker:feat/x"`, `"from":7`, 1),
				`5`,
				h.status("worker:feat/x", 4, `{"state":"blocked","source":"watchdog","detail":"quiet: x"}`),
				h.status("worker:feat/x", 5, `"also bad"`),
			}
		}, busView{ts: 4, state: "blocked", source: "watchdog", detail: "quiet: x"}},
		{"torn tail keeps the prefix", "feat/x", func(h *harness) []string {
			return []string{h.status("worker:feat/x", 1, `{"state":"working"}`), `{"ts":`}
		}, busView{ts: 1, state: "working"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, newFake())
			if tc.rows != nil {
				h.writeRows(tc.rows(h)...)
			}
			w := h.watch(Request{Target: tc.id, Pane: ptr("%1")})
			w.bus = busView{ts: 99, state: "stale"}
			if err := w.refresh(); err != nil {
				t.Fatalf("refresh: %v", err)
			}
			want := tc.want
			if want != (busView{}) {
				want.ts += h.seed * 1000
			}
			if w.bus != want {
				t.Errorf("view %+v, want %+v", w.bus, want)
			}
		})
	}
}

func TestRefreshStepAside(t *testing.T) {
	cases := []struct {
		from string
		step bool
	}{
		{"worker:feat/x#s200-5", true},
		{"worker:feat/x#s100-2", true},
		{"worker:feat/x#s100-1", false},
		{"worker:feat/x#s99-1", false},
		{"worker:feat/x", false},
	}
	for _, tc := range cases {
		t.Run(tc.from, func(t *testing.T) {
			h := newHarness(t, newFake())
			h.writeRows(
				h.status(tc.from, 1, `{"state":"working"}`),
				h.status("worker:feat/x#s100-1", 2, `{"state":"working"}`),
			)
			w := h.watch(Request{Target: "worker:feat/x#s100-1", Pane: ptr("%1")})
			code, isExit := codeOf(w.refresh())
			if isExit != tc.step || code != 0 {
				t.Errorf("exit=%v code=%d, want step-aside=%v", isExit, code, tc.step)
			}
		})
	}
}

// A malformed row does not hide a later successor's post.
func TestRefreshStepAsideAfterBadRow(t *testing.T) {
	h := newHarness(t, newFake())
	h.writeRows(
		h.status("worker:feat/x#s100-1", 1, `{"state":"working"}`),
		h.status("worker:feat/x#s100-1", 2, `"not an object"`),
		h.status("worker:feat/x#s200-5", 3, `{"state":"working"}`),
	)
	w := h.watch(Request{Target: "worker:feat/x#s100-1", Pane: ptr("%1")})
	if code, ok := codeOf(w.refresh()); !ok || code != 0 {
		t.Errorf("refresh did not step aside past the bad row")
	}
}

// A newer session's row before this run's start is a previous run, not a
// successor.
func TestRefreshStepAsideRunScoped(t *testing.T) {
	h := newHarness(t, newFake())
	h.writeRows(h.status("worker:feat/x#s200-5", -5000, `{"state":"working"}`))
	w := h.watch(Request{Target: "worker:feat/x#s100-1", Pane: ptr("%1")})
	if err := w.refresh(); err != nil {
		t.Errorf("refresh: %v", err)
	}
}

func TestStepAsideExitsRun(t *testing.T) {
	f := newFake()
	h := newHarness(t, f)
	h.writeRows(h.status("worker:feat/x#s200-5", 1, `{"state":"working"}`))
	code, _ := h.run(Request{Target: "worker:feat/x#s100-1", Pane: ptr("%1"), Grace: ptr("0")})
	if code != 0 || f.samples != 0 {
		t.Errorf("exit %d after %d samples, want 0 before sampling", code, f.samples)
	}
}

func TestPaneGoneQuorum(t *testing.T) {
	f := newFake()
	f.sample = func(int) (string, bool) { return "", false }
	h := newHarness(t, f)
	code, stderr := h.run(Request{Target: "feat/x", Pane: ptr("%1"), Grace: ptr("0"), Interval: ptr("15")})
	if code != 0 || stderr != "" {
		t.Fatalf("exit %d stderr %q", code, stderr)
	}
	if f.samples != 3 {
		t.Errorf("samples %d, want 3", f.samples)
	}
	if got, want := h.clockText(), strconv.FormatInt(h.seed+30, 10); got != want {
		t.Errorf("clock %s, want %s (two sleeps between three fails)", got, want)
	}
}

// Fails must be consecutive: a good sample resets the count.
func TestPaneGoneQuorumResets(t *testing.T) {
	f := newFake()
	f.sample = func(n int) (string, bool) { return "x", n%3 == 2 }
	h := newHarness(t, f)
	code, _ := h.run(Request{Target: "feat/x", Pane: ptr("%1"), Grace: ptr("0"), MaxLife: ptr("300")})
	if code != 0 || f.samples != 20 {
		t.Errorf("exit %d after %d samples, want 0 after 20 (max-life)", code, f.samples)
	}
}

func TestMaxLife(t *testing.T) {
	cases := []struct {
		grace   string
		samples int
	}{{"0", 4}, {"30", 2}}
	for _, tc := range cases {
		f := newFake()
		h := newHarness(t, f)
		code, _ := h.run(Request{Target: "feat/x", Pane: ptr("%1"), Grace: ptr(tc.grace), MaxLife: ptr("60")})
		if code != 0 || f.samples != tc.samples {
			t.Errorf("grace %s: exit %d after %d samples, want 0 after %d", tc.grace, code, f.samples, tc.samples)
		}
	}
}

func TestBusCadence(t *testing.T) {
	f := newFake()
	h := newHarness(t, f)
	code, _ := h.run(Request{Target: "feat/x", Pane: ptr("%1"), Grace: ptr("0"), MaxLife: ptr("150")})
	if code != 0 || f.samples != 10 {
		t.Fatalf("exit %d after %d samples", code, f.samples)
	}
	// The startup read, then ticks 4 and 8.
	if f.busReads != 3 {
		t.Errorf("bus reads %d, want 3", f.busReads)
	}
}

// A pane-gone tick reaching the cadence skips the read and marks the view
// stale; the next cadence read clears it.
func TestPaneGoneTickMarksBusStale(t *testing.T) {
	cases := []struct {
		maxLife string
		reads   int
		stale   bool
	}{{"75", 1, true}, {"135", 2, false}}
	for _, tc := range cases {
		f := newFake()
		f.sample = func(n int) (string, bool) { return "x", n != 3 }
		h := newHarness(t, f)
		w := h.watch(Request{Target: "feat/x", Pane: ptr("%1"), Grace: ptr("0"), MaxLife: ptr(tc.maxLife)})
		if code, ok := codeOf(w.run()); !ok || code != 0 {
			t.Fatalf("max-life %s: run ended with %d", tc.maxLife, code)
		}
		if f.busReads != tc.reads || w.busStale != tc.stale {
			t.Errorf("max-life %s: reads %d stale %v, want %d %v", tc.maxLife, f.busReads, w.busStale, tc.reads, tc.stale)
		}
	}
}

func TestTerminalStates(t *testing.T) {
	cases := []struct {
		name    string
		id      string
		req     Request
		state   string
		samples bool
	}{
		{"done release off", "feat/x", Request{Release: ptr("0")}, "done", false},
		{"failed role", "role:feat/x:rev", Request{Engine: ptr("claude")}, "failed", false},
		{"exited", "feat/x", Request{}, "exited", false},
		{"reaped", "feat/x", Request{}, "reaped", false},
		{"migrated", "feat/x", Request{}, "migrated", false},
		{"pr_open keeps watching", "feat/x", Request{}, "pr_open", true},
		{"working keeps watching", "feat/x", Request{}, "working", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake()
			h := newHarness(t, f)
			from := "worker:" + tc.id
			if strings.HasPrefix(tc.id, "role:") {
				from = tc.id
			}
			h.writeRows(h.status(from, 1, `{"state":"`+tc.state+`"}`))
			req := tc.req
			req.Target, req.Pane, req.Grace, req.MaxLife = tc.id, ptr("%1"), ptr("0"), ptr("30")
			code, _ := h.run(req)
			if code != 0 || (f.samples > 0) != tc.samples {
				t.Errorf("exit %d samples %d, want 0 and sampling=%v", code, f.samples, tc.samples)
			}
		})
	}
}

func TestLoopState(t *testing.T) {
	f := newFake()
	f.sample = func(n int) (string, bool) { return "same", true }
	h := newHarness(t, f)
	h.writeRows(h.status("worker:feat/x", 1, `{"state":"blocked","detail":"waiting"}`))
	w := h.watch(Request{Target: "feat/x", Pane: ptr("%1"), Grace: ptr("0"), MaxLife: ptr("60")})
	if _, ok := codeOf(w.run()); !ok {
		t.Fatal("run did not exit")
	}
	if !w.suppressed || w.quietFor != 45 || w.text != "same" || w.tick != 4 || w.now != h.seed+60 {
		t.Errorf("suppressed=%v quietFor=%d text=%q tick=%d now=%d", w.suppressed, w.quietFor, w.text, w.tick, w.now-h.seed)
	}
}

func TestSleepFailureExitsOne(t *testing.T) {
	f := newFake()
	h := newHarness(t, f)
	h.clock.CrewClock = ""
	code, stderr := h.run(Request{Target: "feat/x", Pane: ptr("%1"), Grace: ptr("abc")})
	if code != 1 || stderr == "" || f.samples != 0 {
		t.Errorf("exit %d stderr %q samples %d, want 1 with sleep's message", code, stderr, f.samples)
	}
}

func TestSignalExitCode(t *testing.T) {
	f := newFake()
	h := newHarness(t, f)
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(SignalError{Sig: syscall.SIGTERM})
	h.ctx = ctx
	code, _ := h.run(Request{Target: "feat/x", Pane: ptr("%1")})
	if code != 143 || f.samples != 0 {
		t.Errorf("exit %d samples %d, want 143 before sampling", code, f.samples)
	}
}

func TestRunRefusesForeignSender(t *testing.T) {
	f := newFake()
	h := newHarness(t, f)
	o := h.options()
	o.Sender = sender.Probes{
		Tmux: &tmuxtest.Fake{Out: map[string]string{"list-panes": fmt.Sprintf("%d\x1ffeat/x\x1flead\x1fc1\x1f@1\x1f%%1\n", os.Getpid())}},
		Proc: &proctest.Table{},
	}
	code := Run(h.ctx, Request{Target: "worker:feat/y#s1-1", Pane: ptr("%1")}, h.paths, &h.stderr, o)
	if code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	if want := "crew: stall-watch: refusing sender 'worker:feat/y#s1-1' on pane %1: "; !strings.Contains(h.stderr.String(), want) {
		t.Errorf("stderr %q lacks %q", h.stderr.String(), want)
	}
	if f.newProbes != 0 {
		t.Errorf("NewProbes called %d times, want 0", f.newProbes)
	}
	if _, err := os.Stat(h.paths.Log); !os.IsNotExist(err) {
		t.Errorf("bus log stat err = %v, want not-exist", err)
	}
}

func TestRunPrintsTheArchivedRefusal(t *testing.T) {
	f := newFake()
	h := newHarness(t, f)
	state := t.TempDir()
	if err := os.MkdirAll(bus.ArchiveDir(state, h.crew), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bus.ArchiveDir(state, h.crew)+"/meta.json", []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	h.paths = h.paths.WithState(state)
	code, stderr := h.run(Request{Target: "worker:feat/x#s1-1", Pane: ptr("%1")})
	if want := "crew: crew " + h.crew + " is archived\n"; code != 1 || stderr != want {
		t.Errorf("got %d %q, want 1 %q", code, stderr, want)
	}
}
