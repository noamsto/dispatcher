package fleet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/clock"
	"github.com/noamsto/dispatcher/crew/internal/gh/ghtest"
	"github.com/noamsto/dispatcher/crew/internal/git"
	"github.com/noamsto/dispatcher/crew/internal/git/gittest"
	"github.com/noamsto/dispatcher/crew/internal/lane"
	"github.com/noamsto/dispatcher/crew/internal/proc/proctest"
	"github.com/noamsto/dispatcher/crew/internal/roster"
	"github.com/noamsto/dispatcher/crew/internal/supctl/supctltest"
	"github.com/noamsto/dispatcher/crew/internal/tmux/tmuxtest"
)

var nowS = fixedNow.Unix()

// ago is the ms timestamp of a row posted s seconds before the fixed clock.
func ago(s int64) int64 { return (nowS - s) * 1000 }

func wstatus(s int64, crew, branch, state string, extra string) string {
	return fmt.Sprintf(`{"ts":%d,"crew_id":%q,"kind":"status","from":"worker:%s#s1-1","to":"dispatcher:%s","body":{"state":%q%s}}`,
		ago(s), crew, branch, crew, state, extra)
}

func wmsg(s int64, crew, from, to, body string) string {
	return fmt.Sprintf(`{"ts":%d,"crew_id":%q,"kind":"msg","from":%q,"to":%q,"body":%s}`, ago(s), crew, from, to, body)
}

type statusFix struct {
	t      *testing.T
	root   string
	common string
	env    map[string]string
	procs  *proctest.Table
	tmux   *tmuxtest.Fake
	opts   StatusOptions
}

// newStatusFix is one repo whose bus holds lines, found through a registry, on
// a clock fixed at fixedNow. Pids 100 (started long ago) and 102 (started
// recently) are alive.
func newStatusFix(t *testing.T, lines ...string) *statusFix {
	t.Helper()
	root := t.TempDir()
	f := &statusFix{t: t, root: root, env: map[string]string{}}
	f.common = mkRepo(t, root, "alpha", "", lines...)
	registry := filepath.Join(root, "registry")
	if err := os.WriteFile(registry, []byte(f.common+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	empty := t.TempDir()
	f.env["HOME"], f.env["CREW_SWEEP_ROOTS"], f.env["XDG_STATE_HOME"] = empty, empty, filepath.Join(root, "state")
	f.env["DISPATCH_LOADAVG_FILE"] = filepath.Join(root, "loadavg")
	// A nonexistent dir: no test reads the machine's own pane state.
	f.env["CLAUDE_STATUS_DIR"] = filepath.Join(root, "no-claude-status")
	if err := os.WriteFile(f.env["DISPATCH_LOADAVG_FILE"], []byte("0.50 0 0 1/1 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.procs = proctest.New(nil, nil)
	f.procs.Procs[100] = proctest.Proc{Elapsed: 5000}
	f.procs.Procs[102] = proctest.Proc{Elapsed: 500}
	f.tmux = &tmuxtest.Fake{Out: map[string]string{"list-panes": "", "list-windows": ""}}
	f.opts = StatusOptions{
		Options: Options{
			Getenv:   func(k string) string { return f.env[k] },
			Registry: registry,
			Tmux:     f.tmux,
			Git:      stubGit(f.common, nil),
			Clock:    clock.Clock{Now: func() time.Time { return fixedNow }},
		},
		Proc:   f.procs,
		Host:   func() (string, error) { return "box", nil },
		Budget: func(context.Context) (int, error) { return 8, nil },
		Cmd: func(_ context.Context, name string, _ ...string) (string, error) {
			if name == "nproc" {
				return "4", nil
			}
			return "", fmt.Errorf("no such command")
		},
		BudgetFile: filepath.Join(root, "engine-budget.json"),
	}
	return f
}

func (f *statusFix) windows(branches ...string) {
	f.tmux.Out["list-windows"] = strings.Join(branches, "\n")
}

func (f *statusFix) crewFile(crew, name, text string) string {
	f.t.Helper()
	path := filepath.Join(f.common, "crew", "crews", crew, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		f.t.Fatal(err)
	}
	return path
}

// pidfile registers crew under pid, the file last written 1000 s ago.
func (f *statusFix) pidfile(crew, pid string) {
	f.t.Helper()
	path := f.crewFile(crew, "pid", pid+"\n")
	then := time.Unix(nowS-1000, 0)
	if err := os.Chtimes(path, then, then); err != nil {
		f.t.Fatal(err)
	}
}

func (f *statusFix) collect(req StatusRequest) StatusDoc {
	f.t.Helper()
	return CollectStatus(f.t.Context(), req, io.Discard, f.opts)
}

func (d StatusDoc) crew(t *testing.T, id string) CrewStatus {
	t.Helper()
	for _, r := range d.Repos {
		for _, c := range r.Crews {
			if c.CrewID == id {
				return c
			}
		}
	}
	t.Fatalf("no crew %s in %+v", id, d.Repos)
	return CrewStatus{}
}

func (c CrewStatus) worker(t *testing.T, branch string) map[string]any {
	t.Helper()
	for _, w := range c.Workers {
		if w["branch"] == branch {
			return w
		}
	}
	t.Fatalf("no worker %s in crew %s: %v", branch, c.CrewID, c.Workers)
	return nil
}

func TestStatusDispatcherState(t *testing.T) {
	f := newStatusFix(t)
	f.pidfile("c-live", "100")
	f.pidfile("c-dead", "101")
	f.pidfile("c-recycled", "102") // alive, but started after its pid file was written
	f.pidfile("c-junk", "abc")
	f.crewFile("c-live", "pane", "%81\n")
	f.crewFile("c-closed", "pane", "%82\n")
	doc := f.collect(StatusRequest{})

	for _, tc := range []struct {
		crew, state string
		pid         int
		pane        string
	}{
		{"c-live", "live", 100, "%81"},
		{"c-dead", "dead", 101, ""},
		{"c-recycled", "dead", 102, ""},
		{"c-junk", "dead", 0, ""},
		{"c-closed", "closed", 0, "%82"},
	} {
		d := doc.crew(t, tc.crew).Dispatcher
		if d.State != tc.state {
			t.Errorf("%s state = %q, want %q", tc.crew, d.State, tc.state)
		}
		if (tc.pid == 0) != (d.PID == nil) || d.PID != nil && *d.PID != tc.pid {
			t.Errorf("%s pid = %v, want %d", tc.crew, d.PID, tc.pid)
		}
		if (tc.pane == "") != (d.Pane == nil) || d.Pane != nil && *d.Pane != tc.pane {
			t.Errorf("%s pane = %v, want %q", tc.crew, d.Pane, tc.pane)
		}
	}
}

func TestStatusDispatcherPaneState(t *testing.T) {
	paneState := func(d Dispatcher) string {
		if d.PaneState == nil {
			return ""
		}
		return *d.PaneState
	}
	setup := func(t *testing.T, mode os.FileMode) *statusFix {
		t.Helper()
		f := newStatusFix(t)
		f.pidfile("c-live", "100")
		f.pidfile("c-dead", "101")
		f.crewFile("c-live", "pane", "%81\n")
		f.crewFile("c-dead", "pane", "%81\n")
		f.crewFile("c-closed", "pane", "%81\n")
		f.env["CLAUDE_STATUS_DIR"] = paneDir(t, mode, "81", "state=waiting\n")
		return f
	}

	t.Run("live dispatcher only", func(t *testing.T) {
		doc := setup(t, 0o700).collect(StatusRequest{})
		for crew, want := range map[string]string{"c-live": "waiting", "c-dead": "", "c-closed": ""} {
			if got := paneState(doc.crew(t, crew).Dispatcher); got != want {
				t.Errorf("%s pane_state = %q, want %q", crew, got, want)
			}
		}
	})

	t.Run("agent_pid under the dispatcher", func(t *testing.T) {
		f := setup(t, 0o700)
		f.procs.Procs[2403590] = proctest.Proc{Parent: 100}
		f.env["CLAUDE_STATUS_DIR"] = paneDir(t, 0o700, "81", "state=waiting\nagent_pid=2403590\n")
		if got := paneState(f.collect(StatusRequest{}).crew(t, "c-live").Dispatcher); got != "waiting" {
			t.Errorf("pane_state = %q, want waiting", got)
		}
	})

	t.Run("agent_pid of another tmux server", func(t *testing.T) {
		f := setup(t, 0o700)
		f.procs.Procs[2403590] = proctest.Proc{Parent: 102}
		f.env["CLAUDE_STATUS_DIR"] = paneDir(t, 0o700, "81", "state=waiting\nagent_pid=2403590\n")
		if got := f.collect(StatusRequest{}).crew(t, "c-live").Dispatcher.PaneState; got != nil {
			t.Errorf("pane_state = %q, want nil", *got)
		}
	})

	t.Run("untrusted dir", func(t *testing.T) {
		doc := setup(t, 0o755).collect(StatusRequest{})
		if got := doc.crew(t, "c-live").Dispatcher.PaneState; got != nil {
			t.Errorf("pane_state = %q, want nil", *got)
		}
	})

	t.Run("no pane file", func(t *testing.T) {
		f := newStatusFix(t)
		f.pidfile("c-live", "100")
		f.env["CLAUDE_STATUS_DIR"] = paneDir(t, 0o700, "81", "state=waiting\n")
		if got := f.collect(StatusRequest{}).crew(t, "c-live").Dispatcher.PaneState; got != nil {
			t.Errorf("pane_state = %q, want nil", *got)
		}
	})

	t.Run("served", func(t *testing.T) {
		f := setup(t, 0o700)
		ans, err := ServeFar(t.Context(), "halo", ago(1000), io.Discard, f.opts)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range ans.Status.Repos {
			for _, c := range r.Crews {
				if c.Dispatcher.PaneState != nil {
					t.Errorf("served %s pane_state = %q, want nil", c.CrewID, *c.Dispatcher.PaneState)
				}
			}
		}
		if len(ans.Status.Repos) == 0 {
			t.Fatal("no served repos")
		}
	})
}

func TestStatusLaneStates(t *testing.T) {
	f := newStatusFix(t)
	tick := func(crew, holder string, ageS int64) {
		f.crewFile(crew, "stream.lock.d/pid", holder+"\n")
		f.crewFile(crew, "stream.tick", fmt.Sprintf(`{"pid":%s,"ts":%d,"park":300}`, holder, ago(ageS)))
	}
	tick("lane-alive", "100", 10)
	tick("lane-stale", "100", 5000)
	tick("lane-dead", "101", 10)
	f.pidfile("lane-none", "100")
	doc := f.collect(StatusRequest{})

	for crew, want := range map[string]string{"lane-alive": "alive", "lane-stale": "stale", "lane-dead": "dead", "lane-none": ""} {
		got := doc.crew(t, crew).Dispatcher.Lane
		switch {
		case want == "" && got != nil:
			t.Errorf("%s lane = %q, want null", crew, *got)
		case want != "" && (got == nil || *got != want):
			t.Errorf("%s lane = %v, want %q", crew, got, want)
		}
	}
}

// A live dispatcher's lane is the freshest tick of its per-repo lane and its
// fleet-stream lane, and a tick from before the dispatcher started is no tick.
func TestStatusLaneSessions(t *testing.T) {
	f := newStatusFix(t)
	fleetTick := func(crew, holder string, ageS int64) {
		dir := filepath.Join(f.env["XDG_STATE_HOME"], "crew", "fleet-stream", crew)
		for name, text := range map[string]string{
			"stream.lock.d/pid": holder + "\n",
			"stream.tick":       fmt.Sprintf(`{"pid":%s,"ts":%d,"park":300}`, holder, ago(ageS)),
		} {
			path := filepath.Join(dir, name)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	repoTick := func(crew, holder string, ageS int64) {
		f.crewFile(crew, "stream.lock.d/pid", holder+"\n")
		f.crewFile(crew, "stream.tick", fmt.Sprintf(`{"pid":%s,"ts":%d,"park":300}`, holder, ago(ageS)))
	}
	// Pid 100 started 5000 s ago.
	f.pidfile("moved", "100")
	repoTick("moved", "100", 4000) // this session's per-repo tick, long stopped
	fleetTick("moved", "100", 10)
	f.pidfile("leftover", "100")
	repoTick("leftover", "101", 9000) // an earlier session's tick
	f.pidfile("died", "100")
	repoTick("died", "101", 4000) // this session's tick, now old, its holder gone
	f.pidfile("back", "100")
	repoTick("back", "100", 10)
	fleetTick("back", "101", 4000) // older than the per-repo tick, its holder gone
	f.pidfile("fleet-leftover", "100")
	fleetTick("fleet-leftover", "101", 9000)
	doc := f.collect(StatusRequest{})

	for crew, want := range map[string]string{"moved": "alive", "leftover": "", "died": "dead", "back": "alive", "fleet-leftover": ""} {
		got := doc.crew(t, crew).Dispatcher.Lane
		switch {
		case want == "" && got != nil:
			t.Errorf("%s lane = %q, want null", crew, *got)
		case want != "" && (got == nil || *got != want):
			t.Errorf("%s lane = %v, want %q", crew, got, want)
		}
	}
}

func TestStatusAttention(t *testing.T) {
	f := newStatusFix(t,
		// c-live is attended by a live dispatcher whatever its workers do.
		wstatus(100, "c-live", "feat/a", "working", ""),
		// c-down has a worker with a window: nobody is watching it.
		wstatus(100, "c-down", "feat/b", "working", ""),
		// c-leftover has only a row no window backs: cleanup, not a need.
		wstatus(100, "c-leftover", "feat/c", "working", ""),
		wstatus(100, "c-finished", "feat/d", "done", ""),
		wstatus(100, "c-held", "feat/e", "done", ""),
		wmsg(50, "c-held", "dispatcher:c-held", "hold:c-held",
			`"{\"id\":\"h1\",\"wait\":{\"engine\":\"claude\",\"window\":\"five_hour\",\"resets_at\":1700009999},\"task\":{}}"`),
	)
	f.windows("feat/b")
	f.pidfile("c-live", "100")
	for _, c := range []string{"c-down", "c-leftover", "c-finished", "c-held"} {
		f.pidfile(c, "101")
	}
	doc := f.collect(StatusRequest{})

	for crew, want := range map[string]string{
		"c-live": "attended", "c-down": "unattended", "c-leftover": "idle", "c-finished": "idle", "c-held": "unattended",
	} {
		if got := doc.crew(t, crew).Attention; got != want {
			t.Errorf("%s attention = %q, want %q", crew, got, want)
		}
	}
	if !doc.crew(t, "c-leftover").worker(t, "feat/c")["stale"].(bool) {
		t.Error("the leftover row should be stale")
	}
}

func TestStatusRemoteWorkers(t *testing.T) {
	dispatchRemote := fmt.Sprintf(`{"ts":%d,"crew_id":"c1","kind":"dispatch","branch":"r/1","name":"remy","host":"h1","remote":true}`, ago(60))
	var asked []string
	f := newStatusFix(t, dispatchRemote)
	f.opts.Remote = func(dir, crew string) roster.Capture {
		return func(_ context.Context, host string, _ []string, stdout, _ io.Writer) int {
			asked = append(asked, host)
			_, _ = io.WriteString(stdout, `[{"branch":"r/1","state":"working","live":true,"age_s":5}]`)
			return 0
		}
	}

	doc := f.collect(StatusRequest{})
	w := doc.crew(t, "c1").worker(t, "r/1")
	if len(asked) != 1 || w["state"] != "working" || w["remote_unprobed"] != false {
		t.Errorf("without CREW_OVERSEER the host is asked: asked=%v row=%v", asked, w)
	}

	asked = nil
	f.env["CREW_OVERSEER"] = "1"
	doc = f.collect(StatusRequest{})
	w = doc.crew(t, "c1").worker(t, "r/1")
	if len(asked) != 0 {
		t.Errorf("with CREW_OVERSEER no remote capture may run, asked %v", asked)
	}
	if w["remote_unprobed"] != true || w["host"] != "h1" || w["state"] != nil {
		t.Errorf("overseer row = %v, want the bus's placeholder marked remote_unprobed", w)
	}
	if _, has := w["host_error"]; has {
		t.Errorf("an unprobed row carries no host_error: %v", w)
	}
}

func TestStatusBlocked(t *testing.T) {
	const detail = `,"detail":"waiting (cycle 7 of 24)","restamp":true`
	f := newStatusFix(t,
		// feat/b: an old run, a working row that breaks it, then three restamps.
		wstatus(1200, "c1", "feat/b", "blocked", `,"detail":"old"`),
		wstatus(1100, "c1", "feat/b", "working", ""),
		wstatus(900, "c1", "feat/b", "blocked", `,"detail":"first"`),
		wstatus(600, "c1", "feat/b", "blocked", `,"detail":"waiting (cycle 1 of 24)","restamp":true`),
		wstatus(300, "c1", "feat/b", "blocked", detail),
		wmsg(200, "c1", "dispatcher:c1", "worker:feat/b#s1-1", `"go"`),
		// feat/c: the reply predates the run; posted by the watchdog; no cycle.
		wmsg(2000, "c1", "dispatcher:c1", "worker:feat/c#s1-1", `"early"`),
		wstatus(400, "c1", "feat/c", "blocked", `,"detail":"stalled: quiet","source":"watchdog"`),
		// feat/g: a fresh question after the reply is a new, unanswered episode.
		wstatus(900, "c1", "feat/g", "blocked", `,"detail":"first"`),
		wmsg(700, "c1", "dispatcher:c1", "worker:feat/g#s1-1", `"go"`),
		wstatus(600, "c1", "feat/g", "blocked", `,"detail":"second"`),
		// feat/d: a msg from someone else is no answer.
		wstatus(300, "c1", "feat/d", "blocked", ""),
		wmsg(100, "c1", "dispatcher:other", "worker:feat/d#s1-1", `"x"`),
		wstatus(50, "c1", "feat/e", "working", ""),
	)
	c := f.collect(StatusRequest{}).crew(t, "c1")

	b := c.worker(t, "feat/b")["blocked"].(map[string]any)
	if b["since"] != ago(900) || b["cycle"] != 7 || b["budget_left_s"] != 17*300 || b["source"] != "worker" || b["answered"] != true {
		t.Errorf("feat/b blocked = %v", b)
	}
	b = c.worker(t, "feat/g")["blocked"].(map[string]any)
	if b["since"] != ago(600) || b["answered"] != false {
		t.Errorf("feat/g blocked = %v", b)
	}
	b = c.worker(t, "feat/c")["blocked"].(map[string]any)
	if b["since"] != ago(400) || b["cycle"] != nil || b["budget_left_s"] != nil || b["source"] != "watchdog" || b["answered"] != false {
		t.Errorf("feat/c blocked = %v", b)
	}
	if b := c.worker(t, "feat/d")["blocked"].(map[string]any); b["answered"] != false {
		t.Errorf("feat/d blocked = %v, want unanswered", b)
	}
	if c.worker(t, "feat/e")["blocked"] != nil {
		t.Error("a working row has no blocked object")
	}
}

func TestStatusFinishedWindow(t *testing.T) {
	f := newStatusFix(t,
		wstatus(400, "c1", "feat/old", "done", ""),
		wstatus(100, "c1", "feat/fresh", "done", ""),
		wstatus(4000, "c1", "feat/open", "pr_open", `,"pr_url":"https://github.com/acme/alpha/pull/1"`),
		wstatus(400, "c1", "feat/gone", "done", ""),
		wstatus(400, "c1", "feat/moved", "migrated", `,"to_host":"mini"`),
	)
	f.windows("feat/old", "feat/fresh", "feat/open", "feat/moved")
	c := f.collect(StatusRequest{}).crew(t, "c1")
	for branch, want := range map[string]bool{"feat/old": true, "feat/fresh": false, "feat/open": false, "feat/gone": false, "feat/moved": true} {
		if got := c.worker(t, branch)["finished_window"]; got != want {
			t.Errorf("%s finished_window = %v, want %v", branch, got, want)
		}
	}
}

func TestStatusPRCandidates(t *testing.T) {
	url := func(n int) string { return fmt.Sprintf(`,"pr_url":"https://github.com/acme/alpha/pull/%d"`, n) }
	f := newStatusFix(t,
		wstatus(300, "c1", "feat/open", "pr_open", url(1)),
		wstatus(200, "c1", "feat/done", "pr_open", url(2)),
		wstatus(100, "c1", "feat/done", "done", ""),
		wstatus(100, "c1", "feat/nourl", "done", ""),
		wstatus(300, "c1", "feat/reaped", "done", url(3)),
		wstatus(100, "c1", "feat/reaped", "reaped", ""),
		wstatus(100, "c1", "feat/working", "working", url(4)),
	)
	c := f.collect(StatusRequest{}).crew(t, "c1")
	for branch, want := range map[string]bool{
		"feat/open": true, "feat/done": true, "feat/nourl": false, "feat/reaped": false, "feat/working": false,
	} {
		if got := c.worker(t, branch)["pr_candidate"]; got != want {
			t.Errorf("%s pr_candidate = %v, want %v", branch, got, want)
		}
	}
	if got := c.worker(t, "feat/reaped")["state"]; got != "reaped" {
		t.Errorf("reaped row state = %v", got)
	}
}

func TestStatusQuotaHolds(t *testing.T) {
	hold := func(id string, resets int64) string {
		return fmt.Sprintf(`"{\"id\":\"%s\",\"wait\":{\"engine\":\"claude\",\"window\":\"five_hour\",\"resets_at\":%d},\"task\":{}}"`, id, resets)
	}
	f := newStatusFix(t,
		wmsg(500, "c1", "dispatcher:c1", "hold:c1", hold("due", nowS-10)),
		wmsg(400, "c1", "dispatcher:c1", "hold:c1", hold("later", nowS+3600)),
		wmsg(300, "c1", "dispatcher:c1", "hold:c1", hold("gone", nowS-10)),
		wmsg(200, "c1", "dispatcher:c1", "hold:c1", `"{\"id\":\"gone\",\"released\":true}"`),
	)
	holds := f.collect(StatusRequest{}).crew(t, "c1").Holds
	want := []HoldStatus{{ID: "due", Kind: "quota", WaitedS: 500, Due: true}, {ID: "later", Kind: "quota", WaitedS: 400}}
	if fmt.Sprint(holds) != fmt.Sprint(want) {
		t.Errorf("holds = %+v, want %+v", holds, want)
	}
}

// Only the dispatcher writes a hold row: a worker's post to hold:<crew> makes
// no crew a holder, adds no hold and dates none.
func TestStatusIgnoresWorkerHoldRows(t *testing.T) {
	quota := func(id string) string {
		return fmt.Sprintf(`"{\"id\":\"%s\",\"wait\":{\"engine\":\"claude\",\"window\":\"five_hour\",\"resets_at\":%d},\"task\":{}}"`, id, nowS+3600)
	}
	f := newStatusFix(t,
		wmsg(900, "c1", "worker:feat/x#s1", "hold:c1", quota("h")),
		wmsg(300, "c1", "dispatcher:c1", "hold:c1", quota("h")),
		wmsg(800, "c2", "worker:feat/y#s1", "hold:c2", quota("f")),
	)
	f.pidfile("c1", "101")
	f.pidfile("c2", "101")
	doc := f.collect(StatusRequest{})
	if got, want := doc.crew(t, "c1").Holds, []HoldStatus{{ID: "h", Kind: "quota", WaitedS: 300}}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("c1 holds = %+v, want %+v", got, want)
	}
	if c := doc.crew(t, "c2"); len(c.Holds) != 0 || c.Attention != "idle" {
		t.Errorf("c2 = %+v, want no hold and idle", c)
	}
}

// A crew id is worker-written and becomes a path under crews/: one that is not
// a valid id never becomes a crew, so it cannot point status at a file the
// worker made.
func TestStatusIgnoresInvalidCrewIDs(t *testing.T) {
	f := newStatusFix(t,
		wstatus(10, "../../escape", "feat/a", "working", ""),
		wmsg(10, "../../escape", "dispatcher:../../escape", "hold:../../escape", `"{\"id\":\"h\"}"`),
		wstatus(10, "c1", "feat/b", "working", ""),
	)
	doc := f.collect(StatusRequest{})
	if got := len(doc.Repos[0].Crews); got != 1 || doc.Repos[0].Crews[0].CrewID != "c1" {
		t.Errorf("crews = %+v, want only c1", doc.Repos[0].Crews)
	}
}

// A bus the hold fold cannot read must not read as a crew with no holds.
func TestStatusUnreadableHoldFoldSkipsTheRepo(t *testing.T) {
	f := newStatusFix(t,
		wmsg(20, "c1", "dispatcher:c1", "hold:c1", `"5"`),
		wmsg(10, "c1", "dispatcher:c1", "hold:c1", `"{\"id\":\"h\"}"`))
	doc := f.collect(StatusRequest{})
	if len(doc.Repos) != 0 || len(doc.Skipped) != 1 || doc.Skipped[0].Path != f.common {
		t.Errorf("repos = %+v, skipped = %+v, want the repo skipped", doc.Repos, doc.Skipped)
	}
}

func TestStatusOverseerInbox(t *testing.T) {
	f := newStatusFix(t,
		wstatus(10, "c1", "feat/a", "working", ""),
		// older than a day: outside the no-cursor window
		wmsg(2*86400, "c1", "dispatcher:c1", "overseer:box", `{"kind":"ack","re":1}`),
		wmsg(3000, "c1", "dispatcher:c1", "overseer:box", `{"kind":"ack","re":7}`),
		wmsg(2000, "c1", "dispatcher:c1", "overseer:box", `"{\"kind\":\"note\"}"`),
		// to another host's overseer: not ours
		wmsg(1000, "c1", "dispatcher:c1", "overseer:elsewhere", `{"kind":"ack"}`),
		// a worker and another crew's dispatcher cannot write the inbox
		wmsg(900, "c1", "worker:feat/a#s1-1", "overseer:box", `{"kind":"ack"}`),
		wmsg(800, "c1", "dispatcher:c2", "overseer:box", `{"kind":"ack"}`),
	)
	r := f.collect(StatusRequest{}).Repos[0]
	got := r.Crews[0].OverseerInbox
	if len(got) != 2 || got[0].TS != ago(3000) || *got[0].Kind != "ack" || *got[0].Re != 7 ||
		got[1].TS != ago(2000) || *got[1].Kind != "note" || got[1].Re != nil {
		t.Errorf("inbox = %+v, want the ack then the note", got)
	}
	if r.Misrouted != 2 {
		t.Errorf("misrouted = %d, want the worker's msg and the other crew's", r.Misrouted)
	}

	// The overseer's cursor, outside the bus, moves the window.
	if _, err := os.Stat(f.env["XDG_STATE_HOME"]); err == nil {
		t.Fatal("status must not write overseer state")
	}
	cursor := lane.OverseerCursor(f.env["XDG_STATE_HOME"], f.common)
	if err := os.MkdirAll(filepath.Dir(cursor), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cursor, []byte(fmt.Sprintf("%d\n", ago(2500))), 0o644); err != nil {
		t.Fatal(err)
	}
	r = f.collect(StatusRequest{}).Repos[0]
	if got := r.Crews[0].OverseerInbox; len(got) != 1 || got[0].TS != ago(2000) {
		t.Errorf("inbox above the cursor = %+v, want only the newer msg", got)
	}
	if r.Misrouted != 2 {
		t.Errorf("misrouted above the cursor = %d, want 2", r.Misrouted)
	}
}

// The overseer lane's cursor passes every misrouted msg within a poll, so
// misrouted keeps the fixed day back instead.
func TestStatusMisroutedIgnoresTheOverseerCursor(t *testing.T) {
	f := newStatusFix(t,
		wstatus(10, "c1", "feat/a", "working", ""),
		wmsg(25*3600, "c1", "worker:feat/a#s1-1", "overseer:box", `{"kind":"ack"}`),
		wmsg(3600, "c1", "worker:feat/a#s1-1", "overseer:box", `{"kind":"ack"}`),
	)
	cursor := lane.OverseerCursor(f.env["XDG_STATE_HOME"], f.common)
	if err := os.MkdirAll(filepath.Dir(cursor), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cursor, []byte(fmt.Sprintf("%d\n", ago(60))), 0o644); err != nil {
		t.Fatal(err)
	}
	if r := f.collect(StatusRequest{}).Repos[0]; r.Misrouted != 1 {
		t.Errorf("misrouted = %d, want the msg from an hour ago, not the one from 25 h ago", r.Misrouted)
	}
}

func TestStatusSkippedReposAndNonGitCwd(t *testing.T) {
	f := newStatusFix(t, wstatus(10, "c1", "feat/a", "working", ""))
	gone := filepath.Join(f.root, "vanished", ".git")
	nobus := filepath.Join(f.root, "nobus", ".git")
	if err := os.MkdirAll(nobus, 0o755); err != nil {
		t.Fatal(err)
	}
	reg := f.common + "\n" + gone + "\n" + nobus + "\n"
	if err := os.WriteFile(f.opts.Registry, []byte(reg), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())

	var out, errb bytes.Buffer
	if code := Status(t.Context(), StatusRequest{JSON: true}, &out, &errb, f.opts); code != 0 {
		t.Fatalf("exit %d, stderr:\n%s", code, errb.String())
	}
	var doc StatusDoc
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatalf("not a document: %v\n%s", err, out.String())
	}
	if len(doc.Repos) != 1 || doc.Repos[0].Repo != "acme/alpha" {
		t.Errorf("repos = %+v, want the one readable repo", doc.Repos)
	}
	skipped := map[string]string{}
	for _, s := range doc.Skipped {
		skipped[s.Path] = s.Status
	}
	if skipped[nobus] != "no bus" || len(skipped) != 1 {
		t.Errorf("skipped = %v", skipped)
	}
}

// originGit answers the fixture repo's origin with origin, and every other git
// call as stubGit does.
func originGit(f *statusFix, origin string) *gittest.Fake {
	stub := stubGit(f.common, nil)
	return &gittest.Fake{Func: func(dir string, args []string) (string, error) {
		if args[0] == "--git-dir="+f.common && args[len(args)-1] != "--porcelain" {
			return origin, nil
		}
		return stub.Func(dir, args)
	}}
}

func TestStatusLabelsARepoAsOverseerAddressesIt(t *testing.T) {
	f := newStatusFix(t, wstatus(10, "c1", "feat/a", "working", ""))
	f.opts.Git = originGit(f, "https://github.com/acme/my repo+x.git")

	doc := f.collect(StatusRequest{})
	if len(doc.Repos) != 1 || doc.Repos[0].Repo != "acme/my?repo?x" {
		t.Errorf("repos = %+v, want the one repo labelled acme/my?repo?x", doc.Repos)
	}
}

// The PR-ownership check compares against the raw owner/name, so a name past
// the label's cap still enriches its PR.
func TestStatusPRsOfALongRepoNameStillEnrich(t *testing.T) {
	name := strings.Repeat("a", 120)
	url := "https://github.com/acme/" + name + "/pull/1"
	f := newStatusFix(t, wstatus(10, "c1", "feat/long", "pr_open", `,"pr_url":"`+url+`"`))
	f.opts.Git = originGit(f, "https://github.com/acme/"+name+".git")
	f.opts.Gh = &ghtest.Fake{Func: func(args []string) (string, error) {
		if args[2] == url {
			return `{"state":"OPEN","statusCheckRollup":[]}`, nil
		}
		return "", errors.New("unexpected call")
	}}

	row := f.collect(StatusRequest{GH: true}).crew(t, "c1").worker(t, "feat/long")
	if row["pr"] == nil || row["pr_error"] != nil {
		t.Errorf("worker row = %v, want its PR enriched", row)
	}
}

// A PR URL on github.com is no PR of a repo whose origin lives elsewhere, and
// gh is not asked.
func TestStatusPRsOfANonGitHubOriginAreNotAsked(t *testing.T) {
	url := "https://github.com/acme/alpha/pull/1"
	f := newStatusFix(t, wstatus(10, "c1", "feat/a", "pr_open", `,"pr_url":"`+url+`"`))
	f.opts.Git = originGit(f, "https://gitlab.com/acme/alpha.git")
	f.opts.Gh = &ghtest.Fake{Func: func([]string) (string, error) {
		t.Error("gh was asked about a PR of a repo not on github.com")
		return "", nil
	}}

	row := f.collect(StatusRequest{GH: true}).crew(t, "c1").worker(t, "feat/a")
	if msg, _ := row["pr_error"].(string); !strings.Contains(msg, "github.com") || row["pr"] != nil {
		t.Errorf("worker row = %v, want a pr_error naming github.com", row)
	}
}

func TestStatusPRsNameAFailedOriginRead(t *testing.T) {
	url := "https://github.com/acme/alpha/pull/1"
	f := newStatusFix(t, wstatus(10, "c1", "feat/a", "pr_open", `,"pr_url":"`+url+`"`))
	stub := stubGit(f.common, nil)
	f.opts.Git = &gittest.Fake{Func: func(dir string, args []string) (string, error) {
		if args[0] == "--git-dir="+f.common && args[len(args)-1] != "--porcelain" {
			return "", errors.New("config unreadable\nsecond line")
		}
		return stub.Func(dir, args)
	}}
	f.opts.Gh = &ghtest.Fake{Func: func([]string) (string, error) {
		t.Error("gh was asked after the origin read failed")
		return "", nil
	}}

	row := f.collect(StatusRequest{GH: true}).crew(t, "c1").worker(t, "feat/a")
	if row["pr_error"] != "origin could not be read: config unreadable" {
		t.Errorf("worker row = %v, want a pr_error naming the origin read", row)
	}
}

func TestStatusMachineAndShape(t *testing.T) {
	f := newStatusFix(t)
	var out bytes.Buffer
	Status(t.Context(), StatusRequest{JSON: true}, &out, io.Discard, f.opts)
	var raw map[string]any
	if err := json.Unmarshal(out.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"ts", "host", "machine", "queue", "repos", "skipped"} {
		if _, ok := raw[k]; !ok {
			t.Errorf("document lacks %q: %v", k, raw)
		}
	}
	if raw["host"] != "box" || raw["ts"] != float64(fixedNow.UnixMilli()) {
		t.Errorf("host/ts = %v/%v", raw["host"], raw["ts"])
	}
	machine := raw["machine"].(map[string]any)
	if machine["budget"] != float64(8) || machine["cores"] != float64(4) || machine["load1"] != 0.5 {
		t.Errorf("machine = %v", machine)
	}
	queue := raw["queue"].(map[string]any)
	if queue["head"] != nil || len(queue["demoted"].([]any)) != 0 || len(queue["parked"].([]any)) != 0 {
		t.Errorf("queue = %v, want empty", queue)
	}
}

// Two runs with the overseer's state dir deleted between them read the same
// fleet: nothing is remembered in between.
func TestStatusIsStateless(t *testing.T) {
	f := newStatusFix(t,
		wstatus(100, "c1", "feat/a", "working", ""),
		wstatus(100, "c1", "feat/b", "blocked", `,"detail":"(cycle 2 of 24)"`),
		wmsg(50, "c1", "dispatcher:c1", "overseer:box", `{"kind":"ack"}`),
	)
	f.pidfile("c1", "100")
	state := f.env["XDG_STATE_HOME"]
	snapshot := func() string {
		t.Helper()
		if err := os.RemoveAll(state); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		Status(t.Context(), StatusRequest{JSON: true}, &out, io.Discard, f.opts)
		return out.String()
	}
	first, second := snapshot(), snapshot()
	if first != second {
		t.Errorf("runs differ:\n%s\n%s", first, second)
	}
	if _, err := os.Stat(state); err == nil {
		t.Error("status wrote the overseer state dir")
	}
}

func TestUnsentInput(t *testing.T) {
	const rule = "────────────────────────────────"
	frame := func(row string) string {
		return strings.Join([]string{"  ⎿  Done", rule, row, rule, "  ? for shortcuts"}, "\n")
	}
	plain := func(row string) string {
		return strings.NewReplacer("\x1b[2m", "", "\x1b[0m", "", "\x1b[39m", "").Replace(frame(row))
	}
	ghost := "\x1b[39m❯\u00a0\x1b[2mmerge it\x1b[0m"
	typed := "\x1b[39m❯\u00a0merge it"
	for _, tc := range []struct {
		name, plain, colored string
		want                 bool
	}{
		{"dim ghost text is a suggestion", plain(ghost), frame(ghost), false},
		{"the same text typed is input", plain(typed), frame(typed), true},
		{"an empty prompt has none", plain("❯\u00a0"), frame("❯\u00a0"), false},
		{"without a colored capture a suggestion cannot be ruled out", plain(typed), "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tm := &tmuxtest.Fake{Func: func(args []string) (string, error) {
				if args[0] != "capture-pane" {
					return "", tmuxtest.ErrNoServer
				}
				for _, a := range args {
					if a == "-e" {
						return tc.colored, nil
					}
				}
				return tc.plain, nil
			}}
			if got := UnsentInput(t.Context(), tm, "%81"); got != tc.want {
				t.Errorf("UnsentInput = %v, want %v", got, tc.want)
			}
			if tc.colored != "" && !strings.Contains(strings.Join(tm.Calls(), "\n"), "capture-pane -e -p -t %81") {
				t.Errorf("the read must be a colored capture, calls: %v", tm.Calls())
			}
		})
	}
}

func TestStatusTableGolden(t *testing.T) {
	const url = `,"pr_url":"https://github.com/acme/alpha/pull/1"`
	f := newStatusFix(t,
		wstatus(900, "c1", "feat/a", "blocked", `,"detail":"(cycle 3 of 24)"`),
		wstatus(300, "c1", "feat/b", "working", ""),
		wstatus(200, "c1", "feat/c", "pr_open", url),
		wstatus(100, "c2", "feat/d", "done", url),
		wmsg(60, "c2", "dispatcher:c2", "hold:c2",
			`"{\"id\":\"h1\",\"wait\":{\"engine\":\"claude\",\"window\":\"five_hour\",\"resets_at\":1700009999},\"task\":{}}"`),
	)
	f.windows("feat/a", "feat/b", "feat/c")
	f.pidfile("c1", "100")
	f.crewFile("c1", "stream.lock.d/pid", "100\n")
	f.crewFile("c1", "stream.tick", fmt.Sprintf(`{"pid":100,"ts":%d,"park":300}`, ago(5)))
	f.pidfile("c2", "101")
	f.crewFile("c3", "pane", "%9\n")
	// A federated overseer: mbp answers, zed last answered two hours ago.
	f.overseer("box", "mbp", "zed")
	if err := WriteOK(f.hostDir("zed"), ago(7200)); err != nil {
		t.Fatal(err)
	}
	mbp := answering(string(marshal(t, farAnswer())))
	f.opts.Federate = func(ctx context.Context, host string, argv []string, stdout, stderr io.Writer) int {
		if host == "mbp" {
			return mbp(ctx, host, argv, stdout, stderr)
		}
		_, _ = io.WriteString(stderr, "ssh: connect to host zed port 22: Connection refused\x1b[0m\n")
		return 255
	}

	var out bytes.Buffer
	if code := Status(t.Context(), StatusRequest{}, &out, io.Discard, f.opts); code != 0 {
		t.Fatalf("exit %d", code)
	}
	golden := filepath.Join("testdata", "status_table.golden")
	if os.Getenv("UPDATE_GOLDEN") != "" {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(golden, out.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if out.String() != string(want) {
		t.Errorf("table differs from %s:\n got:\n%s\nwant:\n%s", golden, out.String(), want)
	}
}

// The queue object and each fleet hold's due come from one read-only queue
// evaluation over the registry; a repo the walk alone finds is never in it.
func TestStatusFleetQueue(t *testing.T) {
	fleetHold := func(agoS int64, crew, id string, weight int) string {
		return fleetAddRow(ago(agoS), crew, id, "feat/"+id, "normal", weight)
	}
	f := newStatusFix(t,
		fleetHold(900, "c1", "h1", 2),
		fleetHold(800, "c1", "h2", 1), // demoted in the record
		fleetHold(700, "c1", "h3", 9), // heavier than the budget
		fleetHold(600, "c2", "h4", 1), // its dispatcher is dead
		fleetHold(500, "c1", "h5", 1), // parked by demotion
		wmsg(400, "c1", "dispatcher:c1", "hold:c1",
			fmt.Sprintf(`"{\"id\":\"q1\",\"wait\":{\"engine\":\"claude\",\"window\":\"five_hour\",\"resets_at\":%d},\"task\":{}}"`, nowS-10)),
	)
	f.pidfile("c1", "100")
	f.pidfile("c2", "101")
	walked := mkRepo(t, f.env["CREW_SWEEP_ROOTS"], "walked", "", fleetHold(1000, "w1", "hw", 1))
	pid := filepath.Join(walked, "crew", "crews", "w1", "pid")
	if err := os.MkdirAll(filepath.Dir(pid), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pid, []byte("100\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(f.env["XDG_STATE_HOME"], "crew", "fleet-due.json")
	if err := os.MkdirAll(filepath.Dir(record), 0o755); err != nil {
		t.Fatal(err)
	}
	rec, _ := json.Marshal(dueDoc(map[holdKey]dueEntry{
		{f.common, "c1", "h2"}: {Demoted: ago(300)},
		{f.common, "c1", "h5"}: {Demoted: ago(400), Parked: ago(200)},
	}))
	if err := os.WriteFile(record, rec, 0o644); err != nil {
		t.Fatal(err)
	}

	doc := f.collect(StatusRequest{})
	q := doc.Queue
	if q.Head == nil || *q.Head != (QueueHead{Repo: "acme/alpha", CrewID: "c1", ID: "h1", WaitedS: 900}) {
		t.Errorf("head = %+v", q.Head)
	}
	if want := []QueueDemote{{Repo: "acme/alpha", CrewID: "c1", ID: "h2", DemotedAt: ago(300)}}; fmt.Sprint(q.Demoted) != fmt.Sprint(want) {
		t.Errorf("demoted = %+v, want %+v", q.Demoted, want)
	}
	wantParked := []QueueParked{
		{Repo: "acme/alpha", CrewID: "c1", ID: "h3", Reason: "oversize"},
		{Repo: "acme/alpha", CrewID: "c2", ID: "h4", Reason: "ineligible"},
		{Repo: "acme/alpha", CrewID: "c1", ID: "h5", Reason: "demoted"},
	}
	if fmt.Sprint(q.Parked) != fmt.Sprint(wantParked) {
		t.Errorf("parked = %+v, want %+v", q.Parked, wantParked)
	}
	wantHolds := []HoldStatus{
		{ID: "h1", Kind: "fleet", WaitedS: 900, Due: true},
		{ID: "h2", Kind: "fleet", WaitedS: 800},
		{ID: "h3", Kind: "fleet", WaitedS: 700},
		{ID: "h5", Kind: "fleet", WaitedS: 500},
		{ID: "q1", Kind: "quota", WaitedS: 400, Due: true},
	}
	if got := doc.crew(t, "c1").Holds; fmt.Sprint(got) != fmt.Sprint(wantHolds) {
		t.Errorf("c1 holds = %+v\nwant %+v", got, wantHolds)
	}
	if got := doc.crew(t, "w1").Holds; fmt.Sprint(got) != fmt.Sprint([]HoldStatus{{ID: "hw", Kind: "fleet", WaitedS: 1000}}) {
		t.Errorf("a walk-only repo's hold = %+v, want never due", got)
	}

	// With h1 released, the demoted h2 is the due hold and carries its clock.
	bus, err := os.OpenFile(filepath.Join(f.common, "crew", "events.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = bus.WriteString(releaseRow(ago(0), "c1", "h1") + "\n")
	_ = bus.Close()
	doc = f.collect(StatusRequest{})
	if doc.Queue.Head != nil {
		t.Errorf("head = %+v, want none: every other hold is demoted or parked", doc.Queue.Head)
	}
	if want := []QueueDemote{{Repo: "acme/alpha", CrewID: "c1", ID: "h2", FirstDue: fixedNow.UnixMilli(), DemotedAt: ago(300)}}; fmt.Sprint(doc.Queue.Demoted) != fmt.Sprint(want) {
		t.Errorf("demoted = %+v, want %+v", doc.Queue.Demoted, want)
	}
	if h := doc.crew(t, "c1").Holds; len(h) != 4 || h[0].ID != "h2" || !h[0].Due {
		t.Errorf("c1 holds = %+v, want h2 due", h)
	}
	if data, _ := os.ReadFile(record); !strings.Contains(string(data), `"h5"`) || strings.Contains(string(data), "first_due") {
		t.Errorf("status wrote the record: %s", data)
	}
}

func TestStatusHostFieldsAndEmptyHosts(t *testing.T) {
	f := newStatusFix(t, wstatus(100, "c1", "feat/a", "working", ""))
	for _, overseer := range []bool{false, true} {
		if overseer {
			f.env["CREW_OVERSEER"] = "1"
		}
		doc := f.collect(StatusRequest{})
		if doc.Repos[0].Host != "box" {
			t.Errorf("overseer=%v repos[0].host = %q, want box", overseer, doc.Repos[0].Host)
		}
		raw, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]json.RawMessage
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		if string(m["hosts"]) != "[]" {
			t.Errorf("overseer=%v hosts = %s, want []", overseer, m["hosts"])
		}
	}
}

func TestStatusServed(t *testing.T) {
	f := newStatusFix(t,
		wstatus(5000, "c1", "feat/a", "working", ""),
		wmsg(3000, "c1", "dispatcher:c1", "overseer:halo", `{"kind":"ack","re":7}`),
		wmsg(2000, "c1", "dispatcher:c1", "overseer:halo", `{"kind":"note"}`),
		wmsg(1500, "c1", "dispatcher:c1", "overseer:box", `{"kind":"ack"}`),
		wmsg(900, "c1", "worker:feat/a#s1-1", "overseer:halo", `{"kind":"ack"}`),
	)
	f.opts.Served = &ServedStatus{Origin: "halo", Since: ago(2500)}
	cursor := lane.OverseerCursor(f.env["XDG_STATE_HOME"], f.common)
	if err := os.MkdirAll(filepath.Dir(cursor), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cursor, []byte(fmt.Sprintf("%d\n", ago(100))), 0o644); err != nil {
		t.Fatal(err)
	}
	doc := f.collect(StatusRequest{})
	if doc.Host != "box" {
		t.Errorf("host = %q, want box", doc.Host)
	}
	r := doc.Repos[0]
	if got := r.Crews[0].OverseerInbox; len(got) != 1 || got[0].TS != ago(2000) {
		t.Errorf("inbox = %+v, want only the halo note after Since (local cursor ignored)", got)
	}
	if r.Misrouted != 1 {
		t.Errorf("misrouted = %d, want the worker's msg to overseer:halo", r.Misrouted)
	}
}

func TestStatusServedRunsNoRemoteCapture(t *testing.T) {
	dispatchRemote := fmt.Sprintf(`{"ts":%d,"crew_id":"c1","kind":"dispatch","branch":"r/1","name":"remy","host":"h1","remote":true}`, ago(60))
	f := newStatusFix(t, dispatchRemote)
	asked := 0
	f.opts.Remote = func(string, string) roster.Capture {
		return func(context.Context, string, []string, io.Writer, io.Writer) int {
			asked++
			return 0
		}
	}
	f.opts.Served = &ServedStatus{Origin: "halo", Since: 0}
	w := f.collect(StatusRequest{}).crew(t, "c1").worker(t, "r/1")
	if asked != 0 || w["remote_unprobed"] != true || w["state"] != nil {
		t.Errorf("asked=%d row=%v, want no capture and a remote_unprobed placeholder", asked, w)
	}
}

func TestStatusServedDiscovery(t *testing.T) {
	f := newStatusFix(t)
	walked := mkRepo(t, f.root, "walked", "")
	f.opts.Served = &ServedStatus{Origin: "halo"}
	if doc := f.collect(StatusRequest{}); len(doc.Repos) != 1 || doc.Repos[0].Common != f.common {
		t.Errorf("registry-only repos = %+v, want only the registered bus", doc.Repos)
	}
	f.opts.Served.Root = f.root
	var got []string
	for _, r := range f.collect(StatusRequest{}).Repos {
		got = append(got, r.Common)
	}
	if len(got) != 2 || !slices.Contains(got, walked) {
		t.Errorf("walked repos = %v, want the registered bus and %s", got, walked)
	}
}

func TestStatusRepoPeers(t *testing.T) {
	f := newStatusFix(t, wstatus(5000, "c1", "feat/a", "working", ""))
	f.opts.PeerHosts = peerSettings
	writePeerFiles(t, f.common, map[string]string{
		"mbp.link":   `{"ok":1700000098000,"err":0,"detail":""}`,
		"mbp.roster": `{"synced":1700000099000,"rows":[{"crew_id":"c7","branch":"feat/p","name":"otter","state":"working","ts":1700000090000}]}`,
	})
	data, err := json.Marshal(f.collect(StatusRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Repos []struct {
			Peers *struct {
				Links   []map[string]any `json:"links"`
				Rows    []map[string]any `json:"rows"`
				Dropped *int             `json:"dropped"`
			} `json:"peers"`
			PeersError *string `json:"peers_error"`
		} `json:"repos"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	p := doc.Repos[0].Peers
	if p == nil || len(p.Links) != 1 || len(p.Rows) != 1 || p.Dropped == nil || *p.Dropped != 0 {
		t.Fatalf("peers = %+v\n%s", p, data)
	}
	if p.Links[0]["err_ts"] != nil || p.Links[0]["detail"] != nil || p.Links[0]["ok_ts"] == nil {
		t.Errorf("link = %v", p.Links[0])
	}
	if doc.Repos[0].PeersError != nil {
		t.Errorf("peers_error = %q", *doc.Repos[0].PeersError)
	}
}

func TestStatusPeersOmittedWhenServed(t *testing.T) {
	f := newStatusFix(t, wstatus(5000, "c1", "feat/a", "working", ""))
	f.opts.PeerHosts = peerSettings
	writePeerFiles(t, f.common, map[string]string{"mbp.link": `{"ok":1700000098000,"err":0,"detail":""}`})
	f.opts.Served = &ServedStatus{Origin: "halo", Since: ago(2500)}
	data, err := json.Marshal(f.collect(StatusRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"peers`) {
		t.Errorf("served doc carries peers: %s", data)
	}
}

func TestStatusPeersReadErrorDoesNotFailTheDoc(t *testing.T) {
	f := newStatusFix(t, wstatus(5000, "c1", "feat/a", "working", ""))
	f.opts.PeerHosts = peerSettings
	writePeerFiles(t, f.common, map[string]string{"mbp.link": `not json`})
	doc := f.collect(StatusRequest{})
	if len(doc.Repos) != 1 || len(doc.Repos[0].Crews) != 1 {
		t.Fatalf("repos = %+v, want the repo still built", doc.Repos)
	}
	r := doc.Repos[0]
	if r.PeersError == nil || r.Peers == nil || len(r.Peers.Rows) != 0 {
		t.Errorf("peers = %+v, peers_error = %v", r.Peers, r.PeersError)
	}
}

func TestStatusCrewRelays(t *testing.T) {
	f := newStatusFix(t, wstatus(5000, "c1", "feat/a", "working", ""), wstatus(5000, "c2", "feat/b", "working", ""))
	mtime := time.UnixMilli(1700000010000)
	writeRelayFile(t, f.common, "c1", "halo.lock.d/pid", "100\n", mtime)
	writeRelayFile(t, f.common, "c1", "halo.cursor", "1\n", mtime)
	doc := f.collect(StatusRequest{})
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	ts := mtime.UnixMilli()
	if got, want := doc.crew(t, "c1").Relays, []RelayStatus{{Host: "halo", Live: true, CursorTS: &ts}}; !reflect.DeepEqual(got, want) {
		t.Errorf("c1 relays = %+v, want %+v", got, want)
	}
	if !strings.Contains(string(data), `"relays":[]`) {
		t.Errorf("c2 relays not rendered as []: %s", data)
	}
}

func TestStatusRelaysOmittedWhenServed(t *testing.T) {
	f := newStatusFix(t, wstatus(5000, "c1", "feat/a", "working", ""))
	writeRelayFile(t, f.common, "c1", "halo.cursor", "1\n", time.Now())
	f.opts.Served = &ServedStatus{Origin: "halo", Since: ago(2500)}
	data, err := json.Marshal(f.collect(StatusRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"relays`) {
		t.Errorf("served doc carries relays: %s", data)
	}
}

func TestStatusConcurrentBuildsKeepRepoOrder(t *testing.T) {
	f := newStatusFix(t)
	var commons []string
	for i := range 12 {
		name := fmt.Sprintf("r%02d", i)
		commons = append(commons, mkRepo(t, f.root, name, "", worker(nowS-60, "c"+name, "feat/"+name, "working")))
	}
	if err := os.WriteFile(f.opts.Registry, []byte(strings.Join(commons, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Later repos answer first, so completion order is the reverse of launch.
	f.opts.Git = &gittest.Fake{Func: func(dir string, args []string) (string, error) {
		for i, c := range commons {
			if args[0] == "--git-dir="+c {
				time.Sleep(time.Duration(len(commons)-i) * 3 * time.Millisecond)
			}
		}
		return "", &git.ExitError{Code: 1}
	}}
	for range 3 {
		doc := f.collect(StatusRequest{})
		var got []string
		for _, r := range doc.Repos {
			got = append(got, r.Common)
		}
		if !slices.Equal(got, commons) {
			t.Fatalf("repos = %q, want registry order %q", got, commons)
		}
	}
}

type countTmux struct {
	mu    sync.Mutex
	calls int
}

func (c *countTmux) Run(context.Context, ...string) (string, error) {
	c.mu.Lock()
	c.calls++
	c.mu.Unlock()
	time.Sleep(10 * time.Millisecond)
	return "out", nil
}

func TestOnceTmuxReadsEachArgvOnceConcurrently(t *testing.T) {
	c := &countTmux{}
	once := newOnceTmux(c)
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			if out, _ := once.Run(t.Context(), "list-windows", "-a"); out != "out" {
				t.Errorf("out = %q", out)
			}
		})
	}
	wg.Wait()
	if c.calls != 1 {
		t.Errorf("tmux ran %d times, want 1", c.calls)
	}
}

func TestUnsentInputHeadlessPane(t *testing.T) {
	stamp, pid, kill := supctltest.Fixture(t)
	const typed = "  \u23bf  Done\n\u2500\n\x1b[39m\u276f\u00a0merge it\n\u2500\n  ? for shortcuts"
	for _, tc := range []struct {
		name  string
		pid   int
		stamp string
		stale bool
		want  bool // the pane is treated as headless, so no capture is read
	}{
		{"crew with live stamp", pid, stamp, false, true},
		{"crew with copied stamp", pid + 1, stamp, false, false},
		{"no stamp", pid, "", false, false},
		{"crew with stale stamp", pid, stamp, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.stale {
				kill()
			}
			tm := &tmuxtest.Fake{Func: func(args []string) (string, error) {
				if args[0] == "display-message" {
					return strconv.Itoa(tc.pid) + "\x1f" + tc.stamp, nil
				}
				return typed, nil
			}}
			UnsentInput(t.Context(), tm, "%81")
			captured := strings.Contains(strings.Join(tm.Calls(), "\n"), "capture-pane")
			if captured == tc.want {
				t.Errorf("captured = %v, headless = %v", captured, tc.want)
			}
		})
	}
}
