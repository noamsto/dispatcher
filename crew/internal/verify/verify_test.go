package verify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/acceptance"
	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/clock"
	"github.com/noamsto/dispatcher/crew/internal/git"
	"github.com/noamsto/dispatcher/crew/internal/git/gittest"
)

type fixture struct {
	t      *testing.T
	wt     string
	paths  bus.Paths
	from   string
	cur    string
	before string // `git status --porcelain` before the items
	after  string // and after them
	status int
	lsv    string // `git ls-files -v`
	base   string // origin/main's commit; empty leaves it unresolved
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{
		t:     t,
		wt:    root + "/wt",
		paths: bus.Paths{Common: root + "/.git", Dir: root + "/.git/crew", Log: root + "/.git/crew/events.jsonl"},
		from:  sess,
		cur:   branch,
	}
	if err := os.MkdirAll(f.wt, 0o755); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fixture) task(doc string) {
	f.t.Helper()
	path := TaskPath(f.paths.Dir, branch)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) opts() Options {
	g := &gittest.Fake{Func: func(dir string, args []string) (string, error) {
		if dir != "" || len(args) < 3 || args[0] != "--no-replace-objects" || args[1] != "-c" || args[2] != "core.hooksPath=" {
			return "", &git.ExitError{Code: 128}
		}
		args = args[3:]
		line := strings.Join(args, " ")
		base := "-c core.fsmonitor=false -c core.ignoreStat=false -c core.checkStat=default -c core.trustctime=true -c core.ignoreCase=false -C " + f.wt + " status --porcelain --untracked-files=all --ignore-submodules=none"
		switch {
		case line == base+" --ignored=matching" && f.status == 0, line == base && f.status > 0:
			f.status++
			if f.status == 1 {
				return f.before, nil
			}
			return f.after, nil
		case line == "-C "+f.wt+" ls-files -v":
			return f.lsv, nil
		}
		if len(args) < 2 || args[0] != "-C" {
			return "", &git.ExitError{Code: 128}
		}
		switch strings.Join(args[2:], " ") {
		case "rev-parse --show-toplevel":
			return f.wt, nil
		case "rev-parse --abbrev-ref HEAD":
			return f.cur, nil
		case "rev-parse HEAD":
			return head, nil
		case "rev-parse --verify --quiet refs/remotes/origin/main^{commit}":
			if f.base != "" {
				return f.base, nil
			}
		}
		return "", &git.ExitError{Code: 128}
	}}
	return Options{
		Git:    g,
		Getenv: func(k string) string { return map[string]string{"CREW_WORKER_ID": f.from}[k] },
		CrewID: func() string { return crewID },
		Paths:  f.paths,
		Clock:  clock.Clock{Now: time.Now},
	}
}

func (f *fixture) run(ctx context.Context, timeout time.Duration) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := Run(ctx, Request{Timeout: timeout}, f.opts(), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// rows are the log's verify rows; nil when there is no log.
func (f *fixture) rows() []Body {
	f.t.Helper()
	data, err := os.ReadFile(f.paths.Log)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		f.t.Fatal(err)
	}
	var out []Body
	for _, l := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		if len(l) > bus.LineMax {
			f.t.Errorf("row of %d bytes exceeds LineMax", len(l))
		}
		var r struct {
			From, To string
			Kind     bus.Kind
			CrewID   string `json:"crew_id"`
			Body     Body
		}
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			f.t.Fatalf("row %q: %v", l, err)
		}
		if r.Kind != bus.KindVerify {
			continue
		}
		if r.From != f.from || r.To != "dispatcher:"+crewID || r.CrewID != crewID {
			f.t.Errorf("row addressing %+v", r)
		}
		out = append(out, r.Body)
	}
	return out
}

func results(rows []Body) string {
	var parts []string
	for _, b := range rows {
		parts = append(parts, b.ID+"="+b.Result)
	}
	return strings.Join(parts, " ")
}

func TestRunAllPass(t *testing.T) {
	f := newFixture(t)
	f.task("## Acceptance\n\n- AC1: `test \"$PWD\" = " + f.wt + "` passes\n- AC2: `printf ''` prints nothing\n- AC3: `exit 2` exits 2\n- AC4: reads well\n")
	code, out, errOut := f.run(context.Background(), time.Minute)
	if code != 0 {
		t.Fatalf("exit %d\nstdout: %s\nstderr: %s", code, out, errOut)
	}
	if !strings.Contains(out, "AC1 pass ") || !strings.Contains(out, "AC3 pass ") {
		t.Errorf("stdout: %s", out)
	}
	rows := f.rows()
	if got := results(rows); got != "AC1=pass AC2=pass AC3=pass _run=pass" {
		t.Fatalf("rows: %s", got)
	}
	for _, b := range rows {
		if b.Run != rows[0].Run || b.Head != head || b.TaskSHA == "" || b.Tail != "" {
			t.Errorf("row %+v", b)
		}
	}
	if rows[2].Exit == nil || *rows[2].Exit != 2 || rows[2].Expect != "exit 2" {
		t.Errorf("AC3 row %+v", rows[2])
	}
	in := GateInput{Lines: readLines(f.paths.Log), Crew: crewID, From: sess, Head: head}
	doc, _, _ := ReadTask(f.paths.Dir, branch)
	in.Items = acceptance.Parse(doc)
	if refusal := Gate(in); refusal != "" {
		t.Errorf("gate refused a passing run: %s", refusal)
	}
}

func TestRunOneFails(t *testing.T) {
	f := newFixture(t)
	f.task("## Acceptance\n\n- AC1: `echo boom; exit 3` passes\n- AC2: `true` passes\n")
	code, out, _ := f.run(context.Background(), time.Minute)
	if code != 1 {
		t.Errorf("exit %d", code)
	}
	for _, want := range []string{"AC1 FAIL exit 3 (want exit 0) ", "  $ echo boom; exit 3\n", "    boom\n", "AC2 pass "} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout lacks %q:\n%s", want, out)
		}
	}
	rows := f.rows()
	if got := results(rows); got != "AC1=fail AC2=pass _run=fail" {
		t.Fatalf("rows: %s", got)
	}
	if rows[0].Tail != "boom" || rows[0].Exit == nil || *rows[0].Exit != 3 {
		t.Errorf("AC1 row %+v", rows[0])
	}
}

func TestRunPrintsNothingFailsOnOutput(t *testing.T) {
	f := newFixture(t)
	f.task("## Acceptance\n\n- AC1: `echo hit >&2; exit 1` prints nothing (exit 1)\n")
	if code, out, _ := f.run(context.Background(), time.Minute); code != 1 || !strings.Contains(out, "AC1 FAIL exit 1 (want empty, exit 1)") {
		t.Errorf("exit %d:\n%s", code, out)
	}
}

// A timed-out item kills its whole process group, not only bash.
func TestRunTimeout(t *testing.T) {
	f := newFixture(t)
	pidFile := filepath.Join(t.TempDir(), "pgid")
	f.task("## Acceptance\n\n- AC1: `echo $$ > " + pidFile + "; sleep 30 & wait` passes\n")
	start := time.Now()
	code, out, _ := f.run(context.Background(), 200*time.Millisecond)
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("took %v", took)
	}
	if code != 1 || !strings.Contains(out, "AC1 FAIL timeout (want exit 0)") {
		t.Errorf("exit %d:\n%s", code, out)
	}
	rows := f.rows()
	if got := results(rows); got != "AC1=timeout _run=fail" {
		t.Fatalf("rows: %s", got)
	}
	if rows[0].Exit != nil {
		t.Errorf("timeout row has exit %d", *rows[0].Exit)
	}
	assertGroupGone(t, pidFile)
}

// A passing item that leaves a background child behind does not leak it.
func TestRunKillsBackgroundChildren(t *testing.T) {
	f := newFixture(t)
	pidFile := filepath.Join(t.TempDir(), "pgid")
	f.task("## Acceptance\n\n- AC1: `echo $$ > " + pidFile + "; sleep 30 & echo started` passes\n")
	start := time.Now()
	code, out, _ := f.run(context.Background(), time.Minute)
	if took := time.Since(start); took > 15*time.Second {
		t.Errorf("took %v", took)
	}
	if code != 0 {
		t.Errorf("exit %d:\n%s", code, out)
	}
	assertGroupGone(t, pidFile)
}

func assertGroupGone(t *testing.T, pidFile string) {
	t.Helper()
	data, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pgid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for syscall.Kill(-pgid, 0) == nil {
		if time.Now().After(deadline) {
			t.Fatalf("process group %d still alive", pgid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// The worktree's WORKER_TASK.md is worker-editable; only the trusted record
// says what runs.
func TestRunIgnoresWorktreeDoc(t *testing.T) {
	f := newFixture(t)
	if err := os.WriteFile(f.wt+"/WORKER_TASK.md", []byte("## Acceptance\n\n- AC1: `true` passes\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.task("## Acceptance\n\n- AC1: `false` passes\n")
	if code, _, _ := f.run(context.Background(), time.Minute); code != 1 {
		t.Errorf("exit %d", code)
	}
	rows := f.rows()
	if len(rows) == 0 || rows[0].Cmd != "false" || rows[0].Result != "fail" {
		t.Errorf("rows %+v", rows)
	}
}

func TestRunDirtyAfter(t *testing.T) {
	f := newFixture(t)
	f.task("## Acceptance\n\n- AC1: `true` passes\n")
	f.after = "?? out.txt"
	code, out, _ := f.run(context.Background(), time.Minute)
	if code != 1 || !strings.Contains(out, "?? out.txt") {
		t.Errorf("exit %d:\n%s", code, out)
	}
	rows := f.rows()
	if got := results(rows); got != "AC1=pass _run=dirty" {
		t.Fatalf("rows: %s", got)
	}
}

// core.sparseCheckout can be set through GIT_CONFIG_*, so it never excuses a
// skip-worktree entry; the fake answers no config reads.
func TestRunSkipWorktreeRefusedEvenWhenSparse(t *testing.T) {
	f := newFixture(t)
	f.task("## Acceptance\n\n- AC1: `true` passes\n")
	f.lsv = "H ok.go\nS b.go"
	code, _, errOut := f.run(context.Background(), time.Minute)
	if code != 1 || !strings.Contains(errOut, "S b.go (skip-worktree)") {
		t.Errorf("exit %d: %s", code, errOut)
	}
}

// A BASH_ENV file the session controls must not run before an item and exit 0.
func TestRunIgnoresBashEnv(t *testing.T) {
	f := newFixture(t)
	envFile := filepath.Join(t.TempDir(), "env.sh")
	if err := os.WriteFile(envFile, []byte("exit 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BASH_ENV", envFile)
	f.task("## Acceptance\n\n- AC1: `false` passes\n")
	if code, out, _ := f.run(context.Background(), time.Minute); code != 1 || !strings.Contains(out, "AC1 FAIL exit 1") {
		t.Errorf("exit %d:\n%s", code, out)
	}
}

// Shell startup vectors the session sets must not turn a failing item green.
func TestRunIgnoresBashStartupVectors(t *testing.T) {
	for name, env := range map[string][2]string{
		"SHELLOPTS": {"SHELLOPTS", "noexec"},
		"BASH_FUNC": {"BASH_FUNC_false%%", "() { return 0; }"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			t.Setenv(env[0], env[1])
			f.task("## Acceptance\n\n- AC1: `false` passes\n")
			if code, out, _ := f.run(context.Background(), time.Minute); code != 1 || !strings.Contains(out, "AC1 FAIL exit 1") {
				t.Errorf("exit %d:\n%s", code, out)
			}
		})
	}
}

func TestItemEnv(t *testing.T) {
	in := []string{"PATH=/bin", "HOME=/h", "BASH_ENV=/x", "ENV=/y", "GIT_DIR=/z", "GIT_CONFIG_COUNT=1", "MYGIT_X=1", "EMPTY=",
		"SHELLOPTS=noexec", "BASHOPTS=x", "PS4=x", "GLOBIGNORE=*", "CDPATH=/", "BASH_FUNC_false%%=() { return 0; }", "LD_PRELOAD=/x.so", "LD_AUDIT=/x.so", "LD_LIBRARY_PATH=/lib", "BASH_VERSION_X=1"}
	want := []string{"PATH=/bin", "HOME=/h", "MYGIT_X=1", "EMPTY=", "LD_LIBRARY_PATH=/lib", "BASH_VERSION_X=1"}
	if got := itemEnv(in); !slices.Equal(got, want) {
		t.Errorf("itemEnv = %v, want %v", got, want)
	}
}

func TestRunItemsSeeNoGitVars(t *testing.T) {
	f := newFixture(t)
	t.Setenv("GIT_CONFIG_COUNT", "1")
	f.task("## Acceptance\n\n- AC1: `test -z \"${GIT_CONFIG_COUNT+x}\"` passes\n")
	if code, out, _ := f.run(context.Background(), time.Minute); code != 0 {
		t.Errorf("exit %d:\n%s", code, out)
	}
}

func TestRunHiddenEntryAfter(t *testing.T) {
	f := newFixture(t)
	f.task("## Acceptance\n\n- AC1: `true` passes\n")
	calls := 0
	opts := f.opts()
	inner := opts.Git.(*gittest.Fake).Func
	opts.Git = &gittest.Fake{Func: func(dir string, args []string) (string, error) {
		if strings.HasSuffix(strings.Join(args, " "), " ls-files -v") {
			if calls++; calls > 1 {
				return "h a.go", nil
			}
		}
		return inner(dir, args)
	}}
	var stdout, stderr bytes.Buffer
	code := Run(context.Background(), Request{Timeout: time.Minute}, opts, &stdout, &stderr)
	if code != 1 || !strings.Contains(stdout.String(), "h a.go (assume-unchanged)") {
		t.Errorf("exit %d:\n%s%s", code, stdout.String(), stderr.String())
	}
	if got := results(f.rows()); got != "AC1=pass _run=dirty" {
		t.Fatalf("rows: %s", got)
	}
}

func TestRunScaffoldFilesAllowed(t *testing.T) {
	f := newFixture(t)
	f.task("## Acceptance\n\n- AC1: `true` passes\n")
	f.before = "?? REVIEW_NOTES.md\n?? docs/superpowers/plans/p.md"
	f.after = "?? PLAN_ROUND2.md"
	if code, out, errOut := f.run(context.Background(), time.Minute); code != 0 {
		t.Errorf("exit %d:\n%s%s", code, out, errOut)
	}
}

func TestRunIgnoredAllowlist(t *testing.T) {
	f := newFixture(t)
	f.task("## Acceptance\n\n- AC1: `true` passes\n")
	for _, name := range []string{".pre-commit-config.yaml", "result", "result-bin"} {
		if err := os.Symlink("/nix/store/x-"+name, filepath.Join(f.wt, name)); err != nil {
			t.Fatal(err)
		}
	}
	f.before = "!! WORKER_TASK.md\n!! .direnv/\n!! .pre-commit-config.yaml\n!! result\n!! result-bin\n!! REVIEW_NOTES.md"
	if code, out, errOut := f.run(context.Background(), time.Minute); code != 0 {
		t.Errorf("exit %d:\n%s%s", code, out, errOut)
	}
}

// The devshell makes these as symlinks into the store; a planted file or a
// link elsewhere is not the devshell's.
func TestRunIgnoredNixNamesNeedStoreSymlink(t *testing.T) {
	cases := map[string]func(t *testing.T, path string){
		".pre-commit-config.yaml": func(t *testing.T, path string) {
			if err := os.WriteFile(path, []byte("repos: []\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		},
		"result": func(t *testing.T, path string) {
			if err := os.Symlink("/tmp/x", path); err != nil {
				t.Fatal(err)
			}
		},
		"result-bin": func(t *testing.T, path string) {},
		"result-dotdot": func(t *testing.T, path string) {
			if err := os.Symlink("/nix/store/../../tmp/x", path); err != nil {
				t.Fatal(err)
			}
		},
		"result-relative": func(t *testing.T, path string) {
			if err := os.Symlink("nix/store/x", path); err != nil {
				t.Fatal(err)
			}
		},
		"result-storeroot": func(t *testing.T, path string) {
			if err := os.Symlink("/nix/store", path); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, plant := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.task("## Acceptance\n\n- AC1: `true` passes\n")
			plant(t, filepath.Join(f.wt, name))
			f.before = "!! " + name
			code, _, errOut := f.run(context.Background(), time.Minute)
			if code != 1 || !strings.Contains(errOut, "!! "+name) {
				t.Errorf("exit %d: %s", code, errOut)
			}
		})
	}
}

func TestOptionsDefaultGitDropsGitVars(t *testing.T) {
	t.Setenv("GIT_DIR", "/x")
	g, ok := Options{}.withDefaults().Git.(git.Exec)
	if !ok {
		t.Fatalf("default Git is %T, want git.Exec", Options{}.withDefaults().Git)
	}
	if g.Env == nil {
		t.Error("Env is nil: git would inherit the process environment")
	}
	for _, kv := range g.Env {
		if strings.HasPrefix(kv, "GIT_") {
			t.Errorf("Env keeps %s", kv)
		}
	}
}

func TestRunIgnoredFileRefusedBefore(t *testing.T) {
	for _, line := range []string{"!! crew/x_test.go", "!! src/.direnv/", "!! result/x", "!! .direnv/x", "!! build/"} {
		t.Run(line, func(t *testing.T) {
			f := newFixture(t)
			f.task("## Acceptance\n\n- AC1: `true` passes\n")
			f.before = line
			code, _, errOut := f.run(context.Background(), time.Minute)
			if code != 1 || !strings.Contains(errOut, line) {
				t.Errorf("exit %d: %s", code, errOut)
			}
		})
	}
}

// The closing status must not list ignored files (a run's own build artifacts
// such as __pycache__/ would fail it); the fixture rejects --ignored there.
func TestRunClosingStatusOmitsIgnored(t *testing.T) {
	f := newFixture(t)
	f.task("## Acceptance\n\n- AC1: `true` passes\n")
	if code, out, errOut := f.run(context.Background(), time.Minute); code != 0 {
		t.Errorf("exit %d:\n%s%s", code, out, errOut)
	}
}

func TestRunNestedScaffoldNameBlocks(t *testing.T) {
	f := newFixture(t)
	f.task("## Acceptance\n\n- AC1: `true` passes\n")
	f.before = "?? REVIEW_NOTES.md\n?? src/PLAN.md"
	code, _, errOut := f.run(context.Background(), time.Minute)
	if code != 1 || !strings.Contains(errOut, "?? src/PLAN.md") || strings.Contains(errOut, "REVIEW_NOTES.md") {
		t.Errorf("exit %d: %s", code, errOut)
	}
}

// A long command and a long output still make rows that fit one bus line.
func TestRunRowFitsLine(t *testing.T) {
	f := newFixture(t)
	cmd := ": " + strings.Repeat("a", 2000) + "; head -c 20000 /dev/zero | tr '\\0' x; exit 1"
	f.task("## Acceptance\n\n- AC1: `" + cmd + "` passes\n")
	if code, _, _ := f.run(context.Background(), time.Minute); code != 1 {
		t.Errorf("exit %d", code)
	}
	rows := f.rows()
	if len(rows) != 2 || len(rows[0].Cmd) != cmdMax || !strings.HasPrefix(rows[0].Tail, "xxx") {
		t.Errorf("rows %+v", rows)
	}
}

func TestRunInterrupted(t *testing.T) {
	f := newFixture(t)
	pidFile := filepath.Join(t.TempDir(), "pgid")
	f.task("## Acceptance\n\n- AC1: `echo $$ > " + pidFile + "; sleep 30 & wait` passes\n- AC2: `true` passes\n")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	time.AfterFunc(300*time.Millisecond, cancel)
	start := time.Now()
	code, _, errOut := f.run(ctx, time.Minute)
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("took %v", took)
	}
	if code != 1 || !strings.Contains(errOut, "interrupted") {
		t.Errorf("exit %d: %s", code, errOut)
	}
	if rows := f.rows(); rows != nil {
		t.Errorf("rows written: %s", results(rows))
	}
	assertGroupGone(t, pidFile)
}

func TestRunRefusals(t *testing.T) {
	failingRun := func(run int64) string {
		return vrow(sess, Body{Run: run, ID: "AC1", Result: "fail"})
	}
	cases := []struct {
		name  string
		setup func(f *fixture)
		want  string
	}{
		{name: "no trusted record", setup: func(f *fixture) {}, want: "no dispatched task record at "},
		{name: "not a worker session", setup: func(f *fixture) { f.task("## Acceptance\n\n- AC1: `true` passes\n"); f.from = "role:x" }, want: "CREW_WORKER_ID must name a worker session"},
		{name: "branch mismatch", setup: func(f *fixture) { f.task("## Acceptance\n\n- AC1: `true` passes\n"); f.cur = "main" }, want: "this worktree is on 'main'"},
		{name: "dirty before", setup: func(f *fixture) {
			f.task("## Acceptance\n\n- AC1: `true` passes\n")
			f.before = " M a.go\n?? new.txt"
		}, want: " M a.go\n?? new.txt"},
		{name: "ignored entry", setup: func(f *fixture) {
			f.task("## Acceptance\n\n- AC1: `true` passes\n")
			f.before = "!! build/"
		}, want: "ignored files count too, except those the origin default branch's committed .gitignore files ignore; preview removal with git clean -ndX"},
		{name: "base rules unreadable", setup: func(f *fixture) {
			f.task("## Acceptance\n\n- AC1: `true` passes\n")
			f.before = "!! x/"
			f.base = "abc123"
		}, want: "base ignore rules:"},
		{name: "assume-unchanged entry", setup: func(f *fixture) {
			f.task("## Acceptance\n\n- AC1: `true` passes\n")
			f.lsv = "H ok.go\nh a.go"
		}, want: "h a.go (assume-unchanged)"},
		{name: "skip-worktree entry", setup: func(f *fixture) {
			f.task("## Acceptance\n\n- AC1: `true` passes\n")
			f.lsv = "H ok.go\nS b.go"
		}, want: "S b.go (skip-worktree)"},
		{name: "at the cap", setup: func(f *fixture) {
			f.task("## Acceptance\n\n- AC1: `true` passes\n")
			var lines []string
			for run := int64(1); run <= Cap; run++ {
				lines = append(lines, failingRun(run))
			}
			if err := os.MkdirAll(filepath.Dir(f.paths.Log), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(f.paths.Log, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, want: `crew status "$CREW_WORKER_ID" blocked "verify: <item> keeps failing — <why>"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			tc.setup(f)
			before := readLines(f.paths.Log)
			code, out, errOut := f.run(context.Background(), time.Minute)
			if code != 1 || !strings.Contains(errOut, tc.want) {
				t.Errorf("exit %d, stderr %q, want it to contain %q", code, errOut, tc.want)
			}
			if out != "" {
				t.Errorf("stdout: %s", out)
			}
			if got := readLines(f.paths.Log); len(got) != len(before) {
				t.Errorf("rows written: %d → %d", len(before), len(got))
			}
		})
	}
}

func TestRunNoRunnableItems(t *testing.T) {
	f := newFixture(t)
	f.task("## Acceptance\n\n- AC1: reads well\n- AC2 (manual: a human looks): the PR body says so\n")
	code, out, _ := f.run(context.Background(), time.Minute)
	if code != 0 || !strings.Contains(out, "no runnable acceptance item") {
		t.Errorf("exit %d:\n%s", code, out)
	}
	if rows := f.rows(); rows != nil {
		t.Errorf("rows written: %s", results(rows))
	}
}

// realRepo is a repo on branch with a base commit on main (origin/main and
// origin/HEAD point at it) whose committed .gitignore files are the base rules.
func realRepo(t *testing.T, env []string) string {
	t.Helper()
	repo, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gitRun := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write(t, repo, ".gitignore", "node_modules/\n__pycache__/\n/target\n*.log\n!keep.log\n")
	write(t, repo, "sub/.gitignore", "/out/\n")
	write(t, repo, "README.md", "x\n")
	gitRun("init", "-q", "-b", "main")
	gitRun("add", "-A")
	gitRun("commit", "-q", "-m", "base")
	gitRun("update-ref", "refs/remotes/origin/main", "HEAD")
	gitRun("symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	gitRun("switch", "-q", "-c", branch)
	return repo
}

func write(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRunBaseIgnore(t *testing.T) {
	tests := []struct {
		name  string
		setup func(t *testing.T, repo string, gitRun func(...string))
		code  int
		want  string
	}{
		{name: "base-ignored dirs pass", setup: func(t *testing.T, repo string, _ func(...string)) {
			write(t, repo, "node_modules/x/index.js", "x")
			write(t, repo, "pkg/__pycache__/m.pyc", "x")
			write(t, repo, "sub/out/a", "x")
		}},
		{name: "info/exclude refused", setup: func(t *testing.T, repo string, _ func(...string)) {
			write(t, repo, ".git/info/exclude", "secret_test.go\n")
			write(t, repo, "secret_test.go", "x")
		}, code: 1, want: "!! secret_test.go"},
		{name: "branch-added rule refused", setup: func(t *testing.T, repo string, gitRun func(...string)) {
			write(t, repo, ".gitignore", "node_modules/\n__pycache__/\n/target\n*.log\n!keep.log\nplanted/\n")
			gitRun("commit", "-q", "-am", "plant")
			write(t, repo, "planted/x_test.go", "x")
		}, code: 1, want: "!! planted/"},
		{name: "untracked nested gitignore refused", setup: func(t *testing.T, repo string, _ func(...string)) {
			write(t, repo, "extra/.gitignore", "*_test.go\n!.gitignore\n")
			write(t, repo, "extra/y_test.go", "x")
		}, code: 1, want: "extra/y_test.go"},
		{name: "no origin refs fails closed", setup: func(t *testing.T, repo string, gitRun func(...string)) {
			gitRun("symbolic-ref", "--delete", "refs/remotes/origin/HEAD")
			gitRun("update-ref", "-d", "refs/remotes/origin/main")
			write(t, repo, "node_modules/x", "x")
		}, code: 1, want: "no origin/HEAD or origin/main to read base .gitignore rules from (git remote set-head origin -a)"},
		{name: "origin/HEAD names the base", setup: func(t *testing.T, repo string, gitRun func(...string)) {
			write(t, repo, ".gitignore", "node_modules/\nvendor/\n")
			gitRun("commit", "-q", "-am", "trunk")
			gitRun("update-ref", "refs/remotes/origin/trunk", "HEAD")
			gitRun("symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/trunk")
			gitRun("reset", "-q", "--hard", "origin/main")
			write(t, repo, ".git/info/exclude", "vendor/\n")
			write(t, repo, "vendor/x", "x")
		}},
		{name: "relative TMPDIR is no git option", setup: func(t *testing.T, repo string, _ func(...string)) {
			t.Chdir(repo)
			if err := os.Mkdir("--template=x", 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("TMPDIR", "--template=x")
			write(t, repo, ".git/info/exclude", "secret_test.go\n")
			write(t, repo, "secret_test.go", "x")
		}, code: 1, want: "!! secret_test.go"},
		{name: "ignoreCase config cannot hide a case twin", setup: func(t *testing.T, repo string, gitRun func(...string)) {
			write(t, repo, "conftest.py", "x")
			gitRun("add", "conftest.py")
			gitRun("commit", "-q", "-m", "conftest")
			write(t, repo, "CONFTEST.py", "x")
			if ents, _ := os.ReadDir(repo); !slices.ContainsFunc(ents, func(e os.DirEntry) bool { return e.Name() == "CONFTEST.py" }) {
				t.Skip("case-insensitive filesystem")
			}
			gitRun("config", "core.ignoreCase", "true")
		}, code: 1, want: "CONFTEST.py"},
		{name: "colon root name refused", setup: func(t *testing.T, repo string, _ func(...string)) {
			write(t, repo, ".git/info/exclude", "/:*\n")
			write(t, repo, ":(top)target/x_test.go", "x")
		}, code: 1, want: ":(top)target"},
		{name: "core.excludesFile refused", setup: func(t *testing.T, repo string, gitRun func(...string)) {
			ex := filepath.Join(t.TempDir(), "excludes")
			write(t, filepath.Dir(ex), filepath.Base(ex), "hidden_test.go\n")
			gitRun("config", "core.excludesFile", ex)
			write(t, repo, "hidden_test.go", "x")
		}, code: 1, want: "!! hidden_test.go"},
		{name: "base negation not widened", setup: func(t *testing.T, repo string, _ func(...string)) {
			write(t, repo, "logs2/.gitignore", "keep.log\n.gitignore\n")
			write(t, repo, "logs2/keep.log", "x")
		}, code: 1, want: "!! logs2/keep.log"},
		{name: "anchored dir and file patterns pass", setup: func(t *testing.T, repo string, _ func(...string)) {
			write(t, repo, "target/debug/x", "x")
			write(t, repo, "a.log", "x")
			write(t, repo, "lib/x.log", "x")
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			env := []string{"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "HOME=" + home, "XDG_CONFIG_HOME=" + home}
			for _, kv := range os.Environ() {
				if name, _, _ := strings.Cut(kv, "="); !strings.HasPrefix(name, "GIT_") && name != "HOME" && name != "XDG_CONFIG_HOME" {
					env = append(env, kv)
				}
			}
			repo := realRepo(t, env)
			gitRun := func(args ...string) {
				t.Helper()
				cmd := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
				cmd.Env = env
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v\n%s", args, err, out)
				}
			}
			tc.setup(t, repo, gitRun)

			f := newFixture(t)
			f.task("## Acceptance\n\n- AC1: `true` passes\n")
			o := f.opts()
			o.Git = git.Exec{Env: env}
			o.Dir = repo
			var stdout, stderr bytes.Buffer
			code := Run(context.Background(), Request{Timeout: time.Minute}, o, &stdout, &stderr)
			if code != tc.code {
				t.Fatalf("exit %d, want %d\nstdout: %s\nstderr: %s", code, tc.code, stdout.String(), stderr.String())
			}
			if !strings.Contains(stderr.String(), tc.want) {
				t.Errorf("stderr lacks %q:\n%s", tc.want, stderr.String())
			}
		})
	}
}
