package gc

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/proc/proctest"
	"github.com/noamsto/dispatcher/crew/internal/tmux"
	"github.com/noamsto/dispatcher/crew/internal/tmux/tmuxtest"
)

type sweepCall struct {
	repo string
	rows []bus.Event
}

// env is one test's isolated state: every path lives under root, the
// CREW_GC_TEST_ROOT the fence admits.
type env struct {
	root, state, repo string
	now               time.Time
	procs             *proctest.Table
	tmux              *tmuxtest.Fake
	settings          Settings
	sweeps            []sweepCall
	sweepErr          error
	onSweep           func(repo string)
}

func newEnv(t *testing.T) *env {
	t.Helper()
	root := t.TempDir()
	t.Setenv("XDG_STATE_HOME", root+"/xdg-state")
	t.Setenv("XDG_DATA_HOME", root+"/xdg-data")
	t.Setenv("HOME", root+"/home")
	t.Setenv("CREW_GC_TEST_ROOT", root)
	e := &env{
		root:     root,
		state:    bus.StateRoot(os.Getenv),
		repo:     root + "/repo/.git",
		now:      time.Now().Truncate(time.Millisecond),
		procs:    proctest.New(nil, nil),
		tmux:     &tmuxtest.Fake{Out: map[string]string{"list-windows": ""}},
		settings: Settings{GraceDays: 7},
	}
	mkdir(t, e.repo)
	mkdir(t, e.state)
	return e
}

func (e *env) opts() Options {
	return Options{
		State:    e.state,
		Now:      func() time.Time { return e.now },
		Proc:     e.procs,
		Tmux:     e.tmux,
		Settings: func(context.Context) (Settings, error) { return e.settings, nil },
		Sweep: func(_ context.Context, repo string, rows []bus.Event) error {
			e.sweeps = append(e.sweeps, sweepCall{repo, rows})
			if e.onSweep != nil {
				e.onSweep(repo)
			}
			return e.sweepErr
		},
		SlugOf: func(string) string { return "slug" },
		Getenv: os.Getenv,
	}
}

func (e *env) run(t *testing.T, req Request) (stdout, stderr string, code int) {
	t.Helper()
	var out, errb bytes.Buffer
	code = Run(context.Background(), req, &out, &errb, e.opts())
	return out.String(), errb.String(), code
}

func (e *env) ago(d time.Duration) int64 { return e.now.Add(-d).UnixMilli() }

// crew makes a layout-2 crew created at createdMs with lines as its log, the
// log's mtime set to the newest of createdMs and its rows' ts.
func (e *env) crew(t *testing.T, id string, createdMs int64, lines ...string) string {
	t.Helper()
	if err := bus.CreateMeta(e.state, bus.Meta{ID: id, Created: createdMs, CreatedBy: "register"}); err != nil {
		t.Fatal(err)
	}
	dir := bus.StoreDir(e.state, id)
	if len(lines) > 0 {
		writeLog(t, dir, createdMs, lines...)
	}
	return dir
}

func writeLog(t *testing.T, dir string, mtimeMs int64, lines ...string) {
	t.Helper()
	path := dir + "/events.jsonl"
	write(t, path, strings.Join(lines, "\n")+"\n")
	mt := time.UnixMilli(mtimeMs)
	if err := os.Chtimes(path, mt, mt); err != nil {
		t.Fatal(err)
	}
}

func dispatchRow(ts int64, id, branch, repo string) string {
	return fmt.Sprintf(`{"ts":%d,"kind":"dispatch","crew_id":%q,"from":"dispatcher:%s","branch":%q,"repo":%q}`, ts, id, id, branch, repo)
}

func statusRow(ts int64, id, branch, repo string) string {
	return fmt.Sprintf(`{"ts":%d,"kind":"status","crew_id":%q,"from":"worker:%s#s1-1","branch":%q,"repo":%q,"body":{"state":"done"}}`, ts, id, branch, branch, repo)
}

func reapRow(ts int64, branch string) string {
	return fmt.Sprintf(`{"ts":%d,"kind":"reap","branch":%q}`, ts, branch)
}

func msgRow(ts int64, id string) string {
	return fmt.Sprintf(`{"ts":%d,"kind":"msg","crew_id":%q,"from":"dispatcher:%s","to":"all","body":"hi"}`, ts, id, id)
}

func holdRow(ts int64, id, holdID string) string {
	return fmt.Sprintf(`{"ts":%d,"kind":"msg","crew_id":%q,"from":"dispatcher:%s","to":"hold:%s","body":"{\"id\":\"%s\"}"}`, ts, id, id, id, holdID)
}

func mkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
}

func write(t *testing.T, path, data string) {
	t.Helper()
	mkdir(t, filepath.Dir(path))
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func gunzip(t *testing.T, path string) string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// snapshot is every path under dir with its type and content, gc.lock.d's
// record and flock file aside: a dry run still takes the lock.
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	snap := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.HasPrefix(d.Name(), "gc.lock.d") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			target, _ := os.Readlink(p)
			snap[rel] = "link:" + target
		case d.IsDir():
			snap[rel] = "dir"
		default:
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			st, _ := d.Info()
			snap[rel] = "file:" + string(data) + "@" + strconv.FormatInt(st.ModTime().UnixNano(), 10)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

func equalSnap(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func machineRows(t *testing.T, e *env) string {
	t.Helper()
	data, _ := os.ReadFile(bus.MachineLogPath(e.state, e.now))
	return string(data)
}

// endedCrew is a crew whose one dispatch was reaped a month ago.
func (e *env) endedCrew(t *testing.T, id string) (dir string, log []string) {
	t.Helper()
	old := e.ago(30 * 24 * time.Hour)
	log = []string{
		dispatchRow(old, id, "feat/x", e.repo),
		statusRow(old+1, id, "feat/x", e.repo),
		reapRow(old+2, "feat/x"),
	}
	return e.crew(t, id, old, log...), log
}

func TestArchivesEndedCrew(t *testing.T) {
	e := newEnv(t)
	dir, log := e.endedCrew(t, "c1")
	write(t, dir+"/pid", "999999\n")
	write(t, dir+"/pid.start", "999999 x\n")
	scratch := []string{"pane", "stream.out", "roster-render.txt", ".relaunch.lock", "identity.lock", ".events.jsonl.gz.tmp"}
	for _, f := range scratch {
		write(t, dir+"/"+f, "x")
	}
	scratchDirs := []string{"await.lock", "nudge-wait", "send.lock.d", "relay/hostA.lock.d"}
	for _, d := range scratchDirs {
		mkdir(t, dir+"/"+d)
	}
	write(t, dir+"/relay/hostA.lock.d/pid", "999998\n")
	kept := []string{"pidfile.log", "launch", "relaunch", "msg-bodies/m1", "handoff/h", "holds/x", "await/a", "directive-delivery/d", "relay/hostA.cursor", "cursor.json"}
	for _, f := range kept {
		write(t, dir+"/"+f, "keep")
	}

	out, errOut, code := e.run(t, Request{})
	if code != 0 || out != "archived c1\n" {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
	arch := bus.ArchiveDir(e.state, "c1")
	if exists(dir) {
		t.Error("crews/c1 still exists")
	}
	if got := gunzip(t, arch+"/events.jsonl.gz"); got != strings.Join(log, "\n")+"\n" {
		t.Errorf("gz round trip = %q", got)
	}
	if exists(arch + "/events.jsonl") {
		t.Error("events.jsonl left beside the .gz")
	}
	if !exists(arch + "/meta.json") {
		t.Error("meta.json missing")
	}
	if ms, ok := readStamp(arch); !ok || ms != e.now.UnixMilli() {
		t.Errorf("stamp = %d %v, want %d", ms, ok, e.now.UnixMilli())
	}
	for _, f := range append(append([]string{"pid", "pid.start"}, scratch...), scratchDirs...) {
		if exists(arch + "/" + f) {
			t.Errorf("scratch %s survived", f)
		}
	}
	for _, f := range kept {
		if !exists(arch + "/" + f) {
			t.Errorf("kept file %s removed", f)
		}
	}
	want := fmt.Sprintf(`{"ts":%d,"kind":"gc","action":"archive","crew_id":"c1"}`+"\n", e.now.UnixMilli())
	if got := machineRows(t, e); got != want {
		t.Errorf("machine log = %q, want %q", got, want)
	}
	if len(e.sweeps) != 1 || e.sweeps[0].repo != e.repo || len(e.sweeps[0].rows) != 3 {
		t.Errorf("sweeps = %+v, want one for %s with the crew's 3 rows", e.sweeps, e.repo)
	}
	if !bus.IndexListed(e.state, "c1") {
		t.Error("repo index no longer lists the archived crew")
	}
}

func TestLiveCrewNeverArchived(t *testing.T) {
	for _, tt := range []struct {
		name  string
		setup func(t *testing.T, e *env, dir string)
		log   func(e *env) []string
	}{
		{name: "pid", setup: func(t *testing.T, e *env, dir string) {
			write(t, dir+"/pid", "4242\n")
			e.procs.Procs[4242] = proctest.Proc{}
		}},
		{name: "window", setup: func(_ *testing.T, e *env, _ string) {
			e.tmux.Out["list-windows"] = "other\nc1"
		}},
		{name: "dispatch without reap", log: func(e *env) []string {
			old := e.ago(30 * 24 * time.Hour)
			return []string{dispatchRow(old, "c1", "feat/x", e.repo), reapRow(old-1, "feat/x")}
		}},
		{name: "hold", log: func(e *env) []string {
			return []string{holdRow(e.ago(30*24*time.Hour), "c1", "h1")}
		}},
		{name: "relay lock", setup: func(t *testing.T, e *env, dir string) {
			write(t, dir+"/relay/hostA.lock.d/pid", "4343\n")
			e.procs.Procs[4343] = proctest.Proc{}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			old := e.ago(30 * 24 * time.Hour)
			log := []string{msgRow(old, "c1")}
			if tt.log != nil {
				log = tt.log(e)
			}
			dir := e.crew(t, "c1", old, log...)
			if tt.setup != nil {
				tt.setup(t, e, dir)
			}
			before, err := os.Stat(dir + "/events.jsonl")
			if err != nil {
				t.Fatal(err)
			}
			beforeData, _ := os.ReadFile(dir + "/events.jsonl")

			out, errOut, code := e.run(t, Request{})
			if code != 0 || out != "" || errOut != "" {
				t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
			}
			if exists(bus.ArchiveDir(e.state, "c1")) {
				t.Fatal("live crew archived")
			}
			after, err := os.Stat(dir + "/events.jsonl")
			if err != nil || !os.SameFile(before, after) {
				t.Fatalf("live log replaced: %v", err)
			}
			if afterData, _ := os.ReadFile(dir + "/events.jsonl"); !bytes.Equal(beforeData, afterData) {
				t.Error("live log bytes changed")
			}
			if len(e.sweeps) != 0 {
				t.Errorf("live crew swept: %+v", e.sweeps)
			}
		})
	}
}

func TestInsideGraceKept(t *testing.T) {
	e := newEnv(t)
	recent := e.ago(50 * time.Hour)
	dir := e.crew(t, "c1", recent, msgRow(recent, "c1"))
	out, _, code := e.run(t, Request{})
	if code != 0 || out != "kept c1: ended 2d ago, grace 7d\n" {
		t.Fatalf("code %d, stdout %q", code, out)
	}
	if !exists(dir) || exists(bus.ArchiveDir(e.state, "c1")) {
		t.Error("crew inside grace moved")
	}
}

func TestSweepFailureKeepsCrew(t *testing.T) {
	e := newEnv(t)
	dir, _ := e.endedCrew(t, "c1")
	e.sweepErr = errors.New("1 gh call(s) failed")
	out, _, code := e.run(t, Request{})
	if code != 1 || out != "kept c1: sweep: 1 gh call(s) failed\n" {
		t.Fatalf("code %d, stdout %q", code, out)
	}
	if !exists(dir+"/events.jsonl") || exists(bus.ArchiveDir(e.state, "c1")) {
		t.Error("crew with a failed sweep moved")
	}
}

func TestSweepEachRepoBeforeRename(t *testing.T) {
	e := newEnv(t)
	repo2 := e.root + "/repo2/.git"
	mkdir(t, repo2)
	old := e.ago(30 * 24 * time.Hour)
	e.crew(t, "c1", old,
		dispatchRow(old, "c1", "feat/a", e.repo),
		dispatchRow(old+1, "c1", "feat/b", repo2),
		statusRow(old+2, "c1", "feat/b", repo2),
		reapRow(old+3, "feat/a"),
		reapRow(old+4, "feat/b"),
	)
	e.onSweep = func(repo string) {
		if !exists(bus.StoreDir(e.state, "c1")) || exists(bus.ArchiveDir(e.state, "c1")) {
			t.Errorf("sweep of %s ran after the rename", repo)
		}
	}
	if out, errOut, code := e.run(t, Request{}); code != 0 || out != "archived c1\n" {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
	if len(e.sweeps) != 2 {
		t.Fatalf("sweeps = %+v, want one per repo", e.sweeps)
	}
	byRepo := map[string]int{}
	for _, s := range e.sweeps {
		byRepo[s.repo] = len(s.rows)
	}
	if byRepo[e.repo] != 2 || byRepo[repo2] != 3 {
		t.Errorf("rows per repo = %v, want %s:2 %s:3", byRepo, e.repo, repo2)
	}
}

// The newer crew's re-dispatch of feat/x wins the repo-wide fold, but the older
// crew's own runs of it must still reach its sweep before it is archived.
func TestOlderCrewSweepGetsItsOwnBranchRows(t *testing.T) {
	e := newEnv(t)
	older := e.ago(40 * 24 * time.Hour)
	newer := e.ago(30 * 24 * time.Hour)
	e.crew(t, "c-old", older, dispatchRow(older, "c-old", "feat/x", e.repo), statusRow(older+1, "c-old", "feat/x", e.repo), reapRow(older+2, "feat/x"))
	e.crew(t, "c-new", newer, dispatchRow(newer, "c-new", "feat/x", e.repo), reapRow(newer+2, "feat/x"))
	if out, errOut, code := e.run(t, Request{}); code != 0 {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
	for _, s := range e.sweeps {
		if len(s.rows) > 0 && s.rows[0].CrewID == "c-old" {
			if len(s.rows) != 3 || s.rows[0].Branch != "feat/x" {
				t.Fatalf("c-old sweep rows = %+v", s.rows)
			}
			return
		}
	}
	t.Fatalf("no sweep carried c-old's feat/x rows: %+v", e.sweeps)
}

func TestRepoGoneKept(t *testing.T) {
	e := newEnv(t)
	gone := e.root + "/gone/.git"
	old := e.ago(30 * 24 * time.Hour)
	dir := e.crew(t, "c1", old, dispatchRow(old, "c1", "feat/x", gone), reapRow(old+1, "feat/x"))
	out, _, code := e.run(t, Request{})
	if code != 1 || out != "kept c1: repo gone: "+gone+"\n" {
		t.Fatalf("code %d, stdout %q", code, out)
	}
	if !exists(dir) || len(e.sweeps) != 0 {
		t.Errorf("crew moved or swept with its repo gone: %+v", e.sweeps)
	}
}

func TestArchiveExistsKept(t *testing.T) {
	e := newEnv(t)
	dir, _ := e.endedCrew(t, "c1")
	mkdir(t, bus.ArchiveDir(e.state, "c1"))
	out, _, code := e.run(t, Request{})
	if code != 1 || out != "kept c1: archive/c1 exists\n" {
		t.Fatalf("code %d, stdout %q", code, out)
	}
	if !exists(dir + "/events.jsonl") {
		t.Error("crew moved over an existing archive")
	}
}

func TestLogChangedDuringSweepKept(t *testing.T) {
	e := newEnv(t)
	dir, _ := e.endedCrew(t, "c1")
	e.onSweep = func(string) {
		if err := bus.Append(dir+"/events.jsonl", msgRow(e.ago(29*24*time.Hour), "c1")); err != nil {
			t.Error(err)
		}
		mt := time.UnixMilli(e.ago(29 * 24 * time.Hour))
		_ = os.Chtimes(dir+"/events.jsonl", mt, mt)
	}
	out, _, code := e.run(t, Request{})
	if code != 0 || out != "kept c1: log changed during sweep\n" {
		t.Fatalf("code %d, stdout %q", code, out)
	}
	if !exists(dir) {
		t.Error("crew whose log changed was moved")
	}
}

// archived writes a stamped (stampMs > 0) or unstamped archive.
func (e *env) archived(t *testing.T, id string, stampMs int64) string {
	t.Helper()
	e.crew(t, id, e.ago(400*24*time.Hour))
	dst := bus.ArchiveDir(e.state, id)
	mkdir(t, filepath.Dir(dst))
	if err := os.Rename(bus.StoreDir(e.state, id), dst); err != nil {
		t.Fatal(err)
	}
	if stampMs > 0 {
		write(t, dst+"/archived", strconv.FormatInt(stampMs, 10)+"\n")
	}
	return dst
}

func segment(e *env, monthsAgo int) string {
	n := e.now.UTC()
	return time.Date(n.Year(), n.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, -monthsAgo, 0).Format("2006-01") + ".jsonl"
}

func TestDryRunChangesNothing(t *testing.T) {
	e := newEnv(t)
	e.settings.PruneDays = 30
	e.endedCrew(t, "c1")
	e.archived(t, "c2", 0)
	e.archived(t, "c3", e.ago(400*24*time.Hour))
	write(t, e.state+"/machine/2020-01.jsonl", "{}\n")
	before := snapshot(t, e.state)

	out, errOut, code := e.run(t, Request{DryRun: true})
	want := "would archive c1\nwould archive c2\nwould prune c3\nwould prune machine/2020-01.jsonl\n"
	if code != 0 || out != want {
		t.Fatalf("code %d, stdout %q, stderr %q; want %q", code, out, errOut, want)
	}
	if !equalSnap(before, snapshot(t, e.state)) {
		t.Error("dry run changed the state tree")
	}
	if len(e.sweeps) != 0 {
		t.Errorf("dry run swept: %+v", e.sweeps)
	}
}

func TestTmuxOtherErrorChangesNothing(t *testing.T) {
	e := newEnv(t)
	e.settings.PruneDays = 30
	e.endedCrew(t, "c1")
	e.archived(t, "c3", e.ago(400*24*time.Hour))
	e.tmux.Func = func([]string) (string, error) { return "", errors.New("lost server") }
	before := snapshot(t, e.state)
	out, errOut, code := e.run(t, Request{})
	if code != 1 || out != "" || !strings.Contains(errOut, "crew gc: tmux: lost server") {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
	if !equalSnap(before, snapshot(t, e.state)) || len(e.sweeps) != 0 {
		t.Error("an unknown tmux state still changed something")
	}
}

func TestTmuxNoServerProceeds(t *testing.T) {
	e := newEnv(t)
	e.endedCrew(t, "c1")
	bin := e.root + "/bin"
	write(t, bin+"/tmux", "#!/bin/sh\necho 'no server running on /tmp/x' >&2\nexit 1\n")
	if err := os.Chmod(bin+"/tmux", 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	e.tmux.Func = func(args []string) (string, error) {
		return tmux.Exec{}.Run(context.Background(), args...)
	}
	if out, errOut, code := e.run(t, Request{}); code != 0 || out != "archived c1\n" {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
}

// No tmux binary is not "no server": the live windows are unknown.
func TestTmuxMissingChangesNothing(t *testing.T) {
	e := newEnv(t)
	e.endedCrew(t, "c1")
	e.tmux.Func = func([]string) (string, error) {
		return "", &exec.Error{Name: "tmux", Err: exec.ErrNotFound}
	}
	before := snapshot(t, e.state)
	out, errOut, code := e.run(t, Request{})
	if code != 1 || out != "" || !strings.Contains(errOut, "crew gc: tmux: ") {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
	if !equalSnap(before, snapshot(t, e.state)) || len(e.sweeps) != 0 {
		t.Error("a missing tmux still changed something")
	}
}

func TestPruneOffByDefault(t *testing.T) {
	e := newEnv(t)
	arch := e.archived(t, "c1", e.ago(3*365*24*time.Hour))
	write(t, e.state+"/machine/2020-01.jsonl", "{}\n")
	if out, errOut, code := e.run(t, Request{}); code != 0 || out != "" {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
	if !exists(arch) || !exists(e.state+"/machine/2020-01.jsonl") {
		t.Error("pruned with pruneDays 0")
	}
}

func TestPruneOn(t *testing.T) {
	e := newEnv(t)
	e.settings.PruneDays = 30
	old := e.archived(t, "c-old", e.ago(31*24*time.Hour))
	recent := e.archived(t, "c-recent", e.ago(29*24*time.Hour))
	unstamped := e.archived(t, "c-unstamped", 0)
	cur, prev, two := segment(e, 0), segment(e, 1), segment(e, 2)
	for _, name := range []string{cur, prev, two, "2020-01.jsonl", "notes.jsonl", "2020-01.jsonl.bak"} {
		write(t, e.state+"/machine/"+name, "{}\n")
	}
	twoGone := e.now.UTC().Sub(time.Date(e.now.UTC().Year(), e.now.UTC().Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, -1, 0)) > 30*24*time.Hour

	out, errOut, code := e.run(t, Request{})
	if code != 0 {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
	if exists(old) || !strings.Contains(out, "pruned c-old\n") {
		t.Errorf("old archive not pruned; stdout %q", out)
	}
	if !exists(recent) || !exists(unstamped) {
		t.Error("recent or unstamped archive pruned")
	}
	if !strings.Contains(out, "archived c-unstamped\n") {
		t.Errorf("unstamped archive not finished; stdout %q", out)
	}
	for _, name := range []string{cur, prev, "notes.jsonl", "2020-01.jsonl.bak"} {
		if !exists(e.state + "/machine/" + name) {
			t.Errorf("segment %s deleted", name)
		}
	}
	if exists(e.state+"/machine/2020-01.jsonl") || !strings.Contains(out, "pruned machine/2020-01.jsonl\n") {
		t.Errorf("old segment not pruned; stdout %q", out)
	}
	if exists(e.state+"/machine/"+two) == twoGone {
		t.Errorf("segment %s: exists %v, window says gone %v", two, !twoGone, twoGone)
	}
	rows := machineRows(t, e)
	for _, want := range []string{
		fmt.Sprintf(`{"ts":%d,"kind":"gc","action":"prune","crew_id":"c-old"}`, e.now.UnixMilli()),
		fmt.Sprintf(`{"ts":%d,"kind":"gc","action":"prune","segment":"2020-01"}`, e.now.UnixMilli()),
	} {
		if !strings.Contains(rows, want+"\n") {
			t.Errorf("machine log lacks %s:\n%s", want, rows)
		}
	}
}

// The machine row is written before the delete: no row, no delete.
func TestPruneWithoutRowKeepsArchive(t *testing.T) {
	e := newEnv(t)
	e.settings.PruneDays = 30
	old := e.archived(t, "c-old", e.ago(31*24*time.Hour))
	write(t, e.state+"/machine", "not a dir")
	out, errOut, code := e.run(t, Request{})
	if code != 1 || !exists(old) || !strings.Contains(errOut, "archive/c-old: machine row") {
		t.Fatalf("code %d, stdout %q, stderr %q, archive kept %v", code, out, errOut, exists(old))
	}
}

func TestReArchiveAfterRestoreKeepsEveryRowOnce(t *testing.T) {
	e := newEnv(t)
	dir, first := e.endedCrew(t, "c1")
	if _, errOut, code := e.run(t, Request{}); code != 0 {
		t.Fatalf("first pass: %d %s", code, errOut)
	}
	arch := bus.ArchiveDir(e.state, "c1")
	if err := os.Rename(arch, dir); err != nil {
		t.Fatal(err)
	}
	ts := e.ago(20 * 24 * time.Hour)
	second := []string{dispatchRow(ts, "c1", "feat/y", e.repo), reapRow(ts+1, "feat/y")}
	writeLog(t, dir, ts, second...)
	e.now = e.now.Add(time.Hour)

	if out, errOut, code := e.run(t, Request{}); code != 0 || out != "archived c1\n" {
		t.Fatalf("second pass: code %d, stdout %q, stderr %q", code, out, errOut)
	}
	want := strings.Join(first, "\n") + "\n" + strings.Join(second, "\n") + "\n"
	if got := gunzip(t, arch+"/events.jsonl.gz"); got != want {
		t.Errorf("gz after re-archive = %q, want %q", got, want)
	}
	if ms, _ := readStamp(arch); ms != e.now.UnixMilli() {
		t.Errorf("stamp %d, want the re-archive's %d", ms, e.now.UnixMilli())
	}
}

func TestInterruptedFoldNoDuplicate(t *testing.T) {
	e := newEnv(t)
	arch := e.archived(t, "c1", 0)
	data := msgRow(e.ago(30*24*time.Hour), "c1") + "\n"
	write(t, arch+"/events.jsonl", data)
	if err := foldLogWithoutRemove(arch, []byte(data)); err != nil {
		t.Fatal(err)
	}
	if out, errOut, code := e.run(t, Request{}); code != 0 || out != "archived c1\n" {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
	if got := gunzip(t, arch+"/events.jsonl.gz"); got != data {
		t.Errorf("gz = %q, want one copy %q", got, data)
	}
	if exists(arch+"/events.jsonl") || !exists(arch+"/archived") {
		t.Error("interrupted fold not finished")
	}
}

// foldLogWithoutRemove is a fold that crashed after the rename, before the
// remove.
func foldLogWithoutRemove(dir string, data []byte) error {
	sum := sha256Hex(data)
	return writeGz(dir, nil, data, sum)
}

func TestStaleStampRemovedBeforeRename(t *testing.T) {
	e := newEnv(t)
	dir, _ := e.endedCrew(t, "c1")
	write(t, dir+"/archived", strconv.FormatInt(e.ago(400*24*time.Hour), 10)+"\n")
	mkdir(t, dir+"/events.jsonl.gz") // makes the fold fail after the rename
	out, errOut, code := e.run(t, Request{})
	if code != 1 || !strings.Contains(errOut, "archive/c1: fold log") {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
	arch := bus.ArchiveDir(e.state, "c1")
	if !exists(arch) || exists(arch+"/archived") {
		t.Error("a half-finished archive kept the stale stamp from before the restore")
	}
}

func TestStrayCrewDirReportedAndUntouched(t *testing.T) {
	e := newEnv(t)
	e.archived(t, "c1", e.now.UnixMilli())
	write(t, bus.StoreDir(e.state, "c1")+"/cursor", "x")
	out, errOut, code := e.run(t, Request{})
	if code != 0 || out != "" || !strings.Contains(errOut, "stray") {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
	if !exists(bus.StoreDir(e.state, "c1") + "/cursor") {
		t.Error("stray crew dir touched")
	}
}

func TestUnreadableMetaAndSymlinkReported(t *testing.T) {
	e := newEnv(t)
	write(t, bus.StoreDir(e.state, "bad")+"/meta.json", "{not json")
	if err := os.Symlink(e.root, bus.StoreDir(e.state, "link")); err != nil {
		t.Fatal(err)
	}
	out, errOut, code := e.run(t, Request{})
	if code != 1 || !strings.Contains(errOut, "crews/bad:") || !strings.Contains(errOut, "crews/link is a symlink; skipped") {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
}

func TestFenceRefusesWithoutTestRoot(t *testing.T) {
	e := newEnv(t)
	dir, _ := e.endedCrew(t, "c1")
	t.Setenv("CREW_GC_TEST_ROOT", "")
	out, errOut, code := e.run(t, Request{})
	if code != 1 || out != "" || !strings.Contains(errOut, "refusing: state root "+resolveExisting(e.state)+" resolves outside the test root") {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
	if !exists(dir+"/events.jsonl") || len(e.sweeps) != 0 {
		t.Error("refused pass changed state")
	}
}

func TestFenceRefusesSymlinkOutside(t *testing.T) {
	e := newEnv(t)
	outside := t.TempDir()
	if err := os.RemoveAll(e.root + "/xdg-state"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, e.root+"/xdg-state"); err != nil {
		t.Fatal(err)
	}
	dir, _ := e.endedCrew(t, "c1")
	out, errOut, code := e.run(t, Request{})
	realOutside, _ := filepath.EvalSymlinks(outside)
	if code != 1 || out != "" || !strings.Contains(errOut, "refusing: state root "+realOutside+"/crew resolves outside") {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
	if !exists(dir + "/events.jsonl") {
		t.Error("refused pass changed state")
	}
}

func TestOpenDispatches(t *testing.T) {
	d := func(ts int, id, b string) string {
		return fmt.Sprintf(`{"ts":%d,"kind":"dispatch","crew_id":%q,"branch":%q}`, ts, id, b)
	}
	closeRow := func(ts int, kind, b string) string {
		return fmt.Sprintf(`{"ts":%d,"kind":%q,"branch":%q}`, ts, kind, b)
	}
	for _, tt := range []struct {
		name  string
		lines []string
		want  string
	}{
		{"reaped", []string{d(1, "c1", "a"), closeRow(2, "reap", "a")}, ""},
		{"released", []string{d(1, "c1", "a"), closeRow(2, "release", "a")}, ""},
		{"no reap", []string{d(1, "c1", "a")}, "a"},
		{"re-dispatched after reap", []string{d(1, "c1", "a"), closeRow(2, "reap", "a"), d(3, "c1", "a")}, "a"},
		{"reap earlier ts later in file", []string{d(5, "c1", "a"), closeRow(4, "reap", "a")}, "a"},
		{"tie, reap after in file", []string{d(5, "c1", "a"), closeRow(5, "reap", "a")}, ""},
		{"tie, reap before in file", []string{closeRow(5, "reap", "a"), d(5, "c1", "a")}, "a"},
		{"another crew's dispatch", []string{d(1, "c2", "a")}, ""},
		{"one of two open", []string{d(1, "c1", "b"), d(1, "c1", "a"), closeRow(2, "reap", "a")}, "b"},
	} {
		got := strings.Join(openDispatches(bus.EventsFromLines(tt.lines), "c1"), ",")
		if got != tt.want {
			t.Errorf("%s: open = %q, want %q", tt.name, got, tt.want)
		}
	}
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Readers read the current and the previous month's segment, so even a
// one-day window never deletes those two.
func TestPruneKeepsCurrentAndPreviousSegments(t *testing.T) {
	e := newEnv(t)
	e.now = time.Date(2026, 6, 20, 12, 0, 0, 0, time.UTC)
	e.settings.PruneDays = 1
	for _, name := range []string{"2026-06.jsonl", "2026-05.jsonl", "2026-04.jsonl"} {
		write(t, e.state+"/machine/"+name, "{}\n")
	}
	out, errOut, code := e.run(t, Request{})
	if code != 0 || out != "pruned machine/2026-04.jsonl\n" {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
	if !exists(e.state+"/machine/2026-06.jsonl") || !exists(e.state+"/machine/2026-05.jsonl") {
		t.Error("current or previous segment deleted")
	}
}

// A day count past what a Duration holds must not wrap into "everything is old".
func TestHugePruneDaysPrunesNothing(t *testing.T) {
	e := newEnv(t)
	e.settings.PruneDays = 1_000_000
	arch := e.archived(t, "c1", e.ago(3*365*24*time.Hour))
	write(t, e.state+"/machine/2020-01.jsonl", "{}\n")
	if out, errOut, code := e.run(t, Request{}); code != 0 || out != "" {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
	if !exists(arch) || !exists(e.state+"/machine/2020-01.jsonl") {
		t.Error("pruned inside a 1000000-day window")
	}
}

func TestHugeGraceDaysKeepsCrew(t *testing.T) {
	e := newEnv(t)
	e.settings.GraceDays = 1_000_000
	dir, _ := e.endedCrew(t, "c1")
	out, errOut, code := e.run(t, Request{})
	if code != 0 || !strings.HasPrefix(out, "kept c1: ended ") || !strings.HasSuffix(out, " ago, grace 1000000d\n") {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
	if !exists(dir) || exists(bus.ArchiveDir(e.state, "c1")) {
		t.Error("crew inside a 1000000-day grace archived")
	}
}

// An archive still holding events.jsonl is unfinished whatever its stamp says:
// it is finalized, never pruned on the stale stamp.
func TestStampedArchiveWithLogFinalizedNotPruned(t *testing.T) {
	e := newEnv(t)
	e.settings.PruneDays = 30
	arch := e.archived(t, "c1", e.ago(3*365*24*time.Hour))
	data := msgRow(e.ago(400*24*time.Hour), "c1") + "\n"
	write(t, arch+"/events.jsonl", data)
	if out, errOut, code := e.run(t, Request{}); code != 0 || out != "archived c1\n" {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
	if got := gunzip(t, arch+"/events.jsonl.gz"); got != data {
		t.Errorf("gz = %q, want %q", got, data)
	}
	if exists(arch + "/events.jsonl") {
		t.Error("events.jsonl left beside the .gz")
	}
	if ms, ok := readStamp(arch); !ok || ms != e.now.UnixMilli() {
		t.Errorf("stamp = %d %v, want %d", ms, ok, e.now.UnixMilli())
	}
}

// A finalize that fails after the fold leaves no stamp, so the folded archive
// is not pruned on the stale one.
func TestFinalizeFailureAfterFoldDropsStaleStamp(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes the read-only scratch dir")
	}
	e := newEnv(t)
	e.settings.PruneDays = 30
	arch := e.archived(t, "c1", e.ago(3*365*24*time.Hour))
	data := msgRow(e.ago(400*24*time.Hour), "c1") + "\n"
	write(t, arch+"/events.jsonl", data)
	write(t, arch+"/stream.x/held", "x")
	if err := os.Chmod(arch+"/stream.x", 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(arch+"/stream.x", 0o755) })

	out, errOut, code := e.run(t, Request{})
	if code != 1 || !strings.Contains(errOut, "archive/c1: remove scratch") {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
	if !exists(arch) || strings.Contains(out, "pruned c1") {
		t.Fatalf("folded archive pruned; stdout %q", out)
	}
	if got := gunzip(t, arch+"/events.jsonl.gz"); got != data {
		t.Errorf("gz = %q, want %q", got, data)
	}
	if exists(arch + "/archived") {
		t.Error("half-finished archive kept the stale stamp")
	}

	if err := os.Chmod(arch+"/stream.x", 0o755); err != nil {
		t.Fatal(err)
	}
	if out, errOut, code := e.run(t, Request{}); code != 0 || out != "archived c1\n" {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
	if ms, ok := readStamp(arch); !exists(arch) || !ok || ms != e.now.UnixMilli() {
		t.Errorf("archive kept %v, stamp = %d %v, want %d", exists(arch), ms, ok, e.now.UnixMilli())
	}
}
