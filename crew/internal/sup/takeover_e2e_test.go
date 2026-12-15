package sup

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// e2eResumeRepoEnv marks the crew-resume helper and names the repo it
// resolves the crew from.
const e2eResumeRepoEnv = "SUP_E2E_RESUME_REPO"

// TestHelperE2ECrewResume is a re-exec helper, not a test: the `crew` the
// take-over wrapper hands back with, `crew sup resume|pause --crew <id>
// --after-takeover <token> <worker>`.
func TestHelperE2ECrewResume(t *testing.T) {
	repo := os.Getenv(e2eResumeRepoEnv)
	if repo == "" {
		t.Skip("helper process only")
	}
	args := os.Args[slices.Index(os.Args, "--")+1:]
	if len(args) != 7 || args[0] != "sup" || (args[1] != "resume" && args[1] != "pause") || args[2] != "--crew" || args[4] != "--after-takeover" {
		_, _ = os.Stderr.WriteString("crew helper: unexpected argv " + strings.Join(args, " ") + "\n")
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	code := RunVerb(ctx, VerbRequest{Verb: args[1], Crew: args[3], AfterTakeover: args[5], Worker: args[6]},
		os.Stdout, os.Stderr, VerbOptions{
			Getwd:        func() (string, error) { return repo, nil },
			TTY:          e2eNoTTY,
			ApproverPath: func() (string, error) { return filepath.Join(repo, "approver"), nil },
		})
	cancel()
	os.Exit(code)
}

// takeoverE2E is a real supervisor plus a private tmux server, a stub
// dispatch whose launch script runs a stub TUI, and a stub crew that resumes
// through the helper above. The stub TUI is driven by marker files in dir.
type takeoverE2E struct {
	*e2eFx
	dir, sock string
	opts      TakeoverOptions
}

func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func newTakeoverE2E(t *testing.T) *takeoverE2E {
	t.Helper()
	var pathDirs []string
	for _, b := range []string{"tmux", "flock", "bash", "sh", "sleep", "touch", "cat"} {
		p, err := exec.LookPath(b)
		if err != nil {
			t.Skipf("%s not on PATH", b)
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			t.Fatal(err)
		}
		if d := filepath.Dir(abs); !slices.Contains(pathDirs, d) {
			pathDirs = append(pathDirs, d)
		}
	}
	// Every child inherits this process's env: none may reach the live server.
	for _, k := range []string{"TMUX", "TMUX_PANE"} {
		t.Setenv(k, "")
		if err := os.Unsetenv(k); err != nil {
			t.Fatal(err)
		}
	}
	fx := newE2E(t)
	fx.start(t, "claude", false)

	dir, err := os.MkdirTemp("/tmp", "tk")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	x := &takeoverE2E{e2eFx: fx, dir: dir, sock: filepath.Join(dir, "s")}

	tui := writeStub(t, dir, "tui", `if [ -e `+shq(x.path("slowhup"))+` ]; then
	trap 'sleep 2; touch `+x.path("hupdone")+`; exit 0' HUP
fi
echo $$ > `+shq(x.path("tui.pid"))+`
touch `+shq(x.path("started"))+`
i=0
while [ ! -e `+shq(x.path("release"))+` ] && [ $i -lt 200 ]; do sleep 0.1; i=$((i+1)); done
rc=0
if [ -e `+shq(x.path("rc"))+` ]; then rc=$(cat `+shq(x.path("rc"))+`); fi
exit "$rc"
`)
	if err := os.WriteFile(x.path("launch.sh"), []byte("exec "+shq(tui)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	flock, _ := exec.LookPath("flock")
	// With a holdlock marker the flock the wrapper runs, after the pause, makes
	// another process hold session.lock first.
	lockFile := filepath.Join(fx.supDir, SessionLockFile)
	flockWrap := writeStub(t, dir, "flockwrap", `if [ -e `+shq(x.path("holdlock"))+` ] && [ ! -e `+shq(x.path("holder.pid"))+` ]; then
	# flock on an fd, not flock FILE CMD: that forks, and the pid recorded below would not own the lock.
	( exec 8>>`+shq(lockFile)+`; `+shq(flock)+` 8; exec sh -c 'echo $$ > "$0"; exec sleep 60' `+shq(x.path("holder.pid"))+` ) </dev/null >/dev/null 2>&1 &
	i=0
	while [ ! -s `+shq(x.path("holder.pid"))+` ] && [ $i -lt 200 ]; do
		sleep 0.05
		i=$((i+1))
	done
fi
exec `+shq(flock)+` "$@"
`)
	dispatch := writeStub(t, dir, "dispatch", `echo "$*" >> `+shq(x.path("dispatch.log"))+`
echo `+shq(x.path("launch.sh"))+"\n")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	crew := writeStub(t, dir, "crew", `echo "$*" >> `+shq(x.path("crew.log"))+`
if [ -e `+shq(x.path("hupdone"))+` ]; then touch `+shq(x.path("crew-after-tui"))+`; fi
exec env HOME=`+shq(fx.home)+` XDG_STATE_HOME=`+shq(filepath.Join(fx.home, "state"))+
		` XDG_CACHE_HOME=`+shq(filepath.Join(fx.home, "cache"))+` XDG_RUNTIME_DIR=`+shq(fx.run)+
		` GIT_CEILING_DIRECTORIES=`+shq(filepath.Dir(fx.repo))+` `+e2eResumeRepoEnv+`=`+shq(fx.repo)+
		` `+shq(self)+` -test.run='^TestHelperE2ECrewResume$' -- "$@" >> `+shq(x.path("resume.out"))+" 2>&1\n")

	env := []string{"PATH=" + strings.Join(pathDirs, ":"), "HOME=" + fx.home, "TERM=xterm"}
	srv := exec.Command("tmux", "-S", x.sock, "-f", "/dev/null", "new-session", "-d", "-s", "t")
	srv.Env = env
	if out, err := srv.CombinedOutput(); err != nil {
		t.Skipf("private tmux server: %v: %s", err, out)
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("crew.log %q\nresume.out %q", x.read("crew.log"), x.read("resume.out"))
		}
		kill := exec.Command("tmux", "-S", x.sock, "kill-server")
		kill.Env = env
		_ = kill.Run()
		if pid := x.tuiPID(); pid > 0 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})

	x.opts = TakeoverOptions{
		Getwd:    func() (string, error) { return fx.repo, nil },
		Tmux:     []string{"tmux", "-S", x.sock},
		Dispatch: []string{dispatch},
		Crew:     crew,
		Flock:    flockWrap,
		Env: func(k string) string {
			if k == "TMUX" {
				return x.sock + ",1,0"
			}
			return os.Getenv(k)
		},
	}
	return x
}

func (x *takeoverE2E) path(name string) string { return filepath.Join(x.dir, name) }

func (x *takeoverE2E) read(name string) string {
	b, _ := os.ReadFile(x.path(name))
	return string(b)
}

func (x *takeoverE2E) touch(t *testing.T, name, body string) {
	t.Helper()
	if err := os.WriteFile(x.path(name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (x *takeoverE2E) tuiPID() int {
	pid, _ := strconv.Atoi(strings.TrimSpace(x.read("tui.pid")))
	return pid
}

func (x *takeoverE2E) waitFile(t *testing.T, name string) {
	t.Helper()
	e2eWait(t, name, func() bool {
		_, err := os.Stat(x.path(name))
		return err == nil
	})
}

type takeoverRun struct {
	done           chan struct{}
	code           int
	stdout, stderr bytes.Buffer
}

// takeover runs RunTakeover in the background; cleanup cancels it and waits.
func (x *takeoverE2E) takeover(t *testing.T, noWait bool) *takeoverRun {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	r := &takeoverRun{done: make(chan struct{})}
	go func() {
		defer close(r.done)
		r.code = RunTakeover(ctx, TakeoverRequest{Crew: e2eCrew, Worker: e2eWorker, NoWait: noWait}, &r.stdout, &r.stderr, x.opts)
	}()
	t.Cleanup(func() {
		cancel()
		<-r.done
	})
	return r
}

func (r *takeoverRun) wait(t *testing.T) int {
	t.Helper()
	select {
	case <-r.done:
	case <-time.After(30 * time.Second):
		t.Fatal("RunTakeover did not return")
	}
	return r.code
}

// roundTrip takes the worker over, releases the stub TUI and returns the
// token the wrapper handed back with.
func (x *takeoverE2E) roundTrip(t *testing.T) string {
	t.Helper()
	r := x.takeover(t, false)
	x.waitFile(t, "started")
	x.waitStatus(t, "state: takeover")
	x.touch(t, "release", "")
	if code := r.wait(t); code != 0 {
		t.Fatalf("takeover exit %d\nstdout %s\nstderr %s\nresume %s", code, r.stdout.String(), r.stderr.String(), x.read("resume.out"))
	}
	e2eWantAll(t, "takeover stdout", r.stdout.String(), "takeover: t:takeover-e2e pane %", "engine claude session "+e2eSession, "state: running")
	x.waitStatus(t, "state: running")
	f := strings.Fields(x.read("crew.log"))
	if len(f) != 7 {
		t.Fatalf("crew argv %q", x.read("crew.log"))
	}
	return f[5]
}

// resumedRows counts the supervisor's `working "sup: resumed after takeover"`
// rows on the crew log.
func (x *takeoverE2E) resumedRows(t *testing.T) int {
	t.Helper()
	return x.statusRows(t, "working", "sup: resumed after takeover")
}

// statusRows counts the supervisor's status rows in state whose detail starts
// with prefix.
func (x *takeoverE2E) statusRows(t *testing.T, state, prefix string) int {
	t.Helper()
	b, err := os.ReadFile(x.log)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for line := range strings.SplitSeq(string(b), "\n") {
		var row struct {
			Kind string `json:"kind"`
			From string `json:"from"`
			Body struct {
				State  string `json:"state"`
				Detail string `json:"detail"`
				Source string `json:"source"`
			} `json:"body"`
		}
		if json.Unmarshal([]byte(line), &row) == nil && row.Kind == "status" && row.From == e2eWorker &&
			row.Body.State == state && strings.HasPrefix(row.Body.Detail, prefix) && row.Body.Source == supSource {
			n++
		}
	}
	return n
}

// running is false for a zombie: an orphan reparented to this test binary,
// a subreaper once an in-process server has started, is never reaped.
func running(pid int) bool {
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	st, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return true
	}
	_, after, _ := bytes.Cut(st, []byte(") "))
	return !bytes.HasPrefix(after, []byte("Z"))
}

func TestTakeoverE2ERoundTrip(t *testing.T) {
	x := newTakeoverE2E(t)
	tok := x.roundTrip(t)

	want := "sup resume --crew " + e2eCrew + " --after-takeover " + tok + " " + e2eWorker + "\n"
	if got := x.read("crew.log"); got != want {
		t.Fatalf("crew argv %q, want %q", got, want)
	}
	if got := x.read("dispatch.log"); got != "--takeover-line feat/e2e --session-id "+e2eSession+" --crew "+e2eCrew+"\n" {
		t.Fatalf("dispatch argv %q", got)
	}
	rows := x.journal(t, "pause")
	if len(rows) != 1 {
		t.Fatalf("pause rows %v", rows)
	}
	if r := rows[0]; r["takeover"] != true || r["window"] != "t:takeover-e2e" || r["check"] != "ok" || r["peer_pid"] == nil || r["peer_pid"] == float64(0) {
		t.Fatalf("pause row %v", r)
	}
	e2eWait(t, "a resumed-after-takeover row", func() bool { return x.resumedRows(t) == 1 })
}

func TestTakeoverE2EExit75Pauses(t *testing.T) {
	x := newTakeoverE2E(t)
	x.touch(t, "holdlock", "")
	r := x.takeover(t, false)
	if code := r.wait(t); code != 1 {
		t.Fatalf("takeover exit %d, want 1: %s", code, r.stderr.String())
	}
	holder, _ := strconv.Atoi(strings.TrimSpace(x.read("holder.pid")))
	if holder <= 0 {
		t.Fatal("the dispatch stub started no lock holder")
	}
	t.Cleanup(func() { _ = syscall.Kill(holder, syscall.SIGKILL) })
	if _, err := os.Stat(x.path("started")); err == nil {
		t.Fatal("the TUI ran without session.lock")
	}
	e2eWantAll(t, "takeover stdout", r.stdout.String(), "state: paused")
	e2eWantAll(t, "takeover stderr", r.stderr.String(), "run `crew sup resume "+e2eWorker+"`")
	x.waitStatus(t, "state: paused")
	if got := x.read("crew.log"); !strings.HasPrefix(got, "sup pause --crew "+e2eCrew+" --after-takeover ") {
		t.Fatalf("crew argv %q, want the take-over closed with pause", got)
	}
	if n := x.statusRows(t, "blocked", "takeover: TUI could not take session.lock; paused since "); n != 1 {
		t.Fatalf("%d could-not-take-lock hold rows", n)
	}
	if n := x.resumedRows(t); n != 0 {
		t.Fatalf("%d resumed rows after the lock failure", n)
	}
	if err := syscall.Kill(holder, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	e2eWait(t, "session.lock released", func() bool {
		return exec.Command(x.opts.Flock, "-n", filepath.Join(x.supDir, SessionLockFile), "true").Run() == nil
	})
	x.must(t, VerbRequest{Verb: "resume"})
	x.waitStatus(t, "state: running")
}

func TestTakeoverE2EStaleTokenRefused(t *testing.T) {
	x := newTakeoverE2E(t)
	tok := x.roundTrip(t)
	x.refused(t, VerbRequest{Verb: "resume", AfterTakeover: tok}, "takeover token mismatch")
	x.waitStatus(t, "state: running")
}

func TestTakeoverE2EWindowKilled(t *testing.T) {
	for name, slow := range map[string]bool{"TUI exits on HUP": false, "TUI takes 2 s on HUP": true} {
		t.Run(name, func(t *testing.T) {
			x := newTakeoverE2E(t)
			if slow {
				x.touch(t, "slowhup", "")
			}
			r := x.takeover(t, true)
			if code := r.wait(t); code != 0 {
				t.Fatalf("takeover exit %d: %s", code, r.stderr.String())
			}
			pane := e2eField(r.stdout.String(), "pane")
			if !takeoverPane.MatchString(pane) {
				t.Fatalf("no pane in %q", r.stdout.String())
			}
			x.waitFile(t, "started")
			tui := x.tuiPID()
			x.waitStatus(t, "state: takeover")
			kill := exec.Command("tmux", "-S", x.sock, "kill-window", "-t", pane)
			if out, err := kill.CombinedOutput(); err != nil {
				t.Fatalf("kill-window: %v: %s", err, out)
			}
			e2eWait(t, "state running after kill-window", func() bool {
				return strings.Contains(x.verb(VerbRequest{Verb: "status"}).out, "state: running")
			})
			if tui <= 0 {
				t.Fatal("stub TUI wrote no pid")
			}
			if running(tui) {
				t.Fatalf("stub TUI %d outlived its window", tui)
			}
			if _, err := os.Stat(x.path("release")); err == nil {
				t.Fatal("release marker exists: the TUI was not blocked")
			}
			e2eWait(t, "a resumed-after-takeover row", func() bool { return x.resumedRows(t) == 1 })
			if !slow {
				return
			}
			if _, err := os.Stat(x.path("hupdone")); err != nil {
				t.Fatal("the slow TUI never finished its HUP handler")
			}
			if _, err := os.Stat(x.path("crew-after-tui")); err != nil {
				t.Fatal("resume ran before the TUI finished")
			}
		})
	}
}
