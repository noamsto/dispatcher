package sup

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/sup/capability"
)

const (
	takeoverTok = "0123456789abcdef"
	takeoverSID = "11111111-2222-3333-4444-555555555555"
)

// takeoverFx is a fake supervisor with a small state machine, stub tmux and
// dispatch executables, and the options that point RunTakeover at them.
type takeoverFx struct {
	*clientFixture
	work, tmuxLog, dispatchLog string
	mu                         sync.Mutex
	state                      string
	resumeOK                   bool
	resumeFailState            string
	pauseSID                   string // session_id the pause persists, when set
	pauseFail                  string // refuse pause with this error, leaving state paused
	waitFor                    string // stub tmux wait-for body, default exit 0
	afterWait                  string // state once the stub wait-for has run
	waited                     string
	afterUnconfirmed           bool // the paused status carries unconfirmed
	statusTmux, statusPane     string
	statusEngine               string // the engine the status reply reports, default claude
}

func (fx *takeoverFx) setState(s string) {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	fx.state = s
}

func (fx *takeoverFx) getState() string {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	return fx.state
}

func writeStub(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func newTakeoverFx(t *testing.T) *takeoverFx {
	t.Helper()
	fx := &takeoverFx{state: "running", resumeOK: true, statusEngine: "claude"}
	fx.clientFixture = newClientFixture(t, func(r Request) Reply {
		fx.mu.Lock()
		defer fx.mu.Unlock()
		switch r.Verb {
		case "status":
			if fx.afterWait != "" && readFileOr(t, fx.waited) != "" {
				fx.state = fx.afterWait
			}
			return Reply{OK: true, State: fx.state, Engine: fx.statusEngine, Work: fx.work, Unconfirmed: fx.afterUnconfirmed && fx.state == "paused", SessionID: takeoverSID, Tmux: fx.statusTmux, Pane: fx.statusPane}
		case "pause":
			if fx.pauseFail != "" {
				fx.state = "paused"
				return Reply{Error: fx.pauseFail}
			}
			switch {
			case fx.state == "takeover":
				return Reply{Error: "takeover open"}
			case fx.state != "running":
				return Reply{Error: "already paused"}
			case !r.Takeover || r.Window == "":
				return Reply{Error: "bad pause"}
			}
			fx.state = "takeover"
			if fx.pauseSID != "" {
				fx.writeSession(t, fmt.Sprintf(`{"session_id":%q}`, fx.pauseSID))
			}
			return Reply{OK: true, State: "takeover", Token: takeoverTok}
		case "resume":
			if !fx.resumeOK || fx.state != "takeover" || r.AfterTakeover != takeoverTok {
				if fx.resumeFailState != "" {
					fx.state = fx.resumeFailState
				}
				return Reply{Error: "takeover token mismatch"}
			}
			fx.state = "running"
			return Reply{OK: true, State: "running"}
		}
		return Reply{Error: "unexpected verb " + r.Verb}
	})
	fx.work = t.TempDir()
	fx.writeSession(t, fmt.Sprintf(`{"session_id":%q}`, takeoverSID))
	return fx
}

func (fx *takeoverFx) writeSession(t *testing.T, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(fx.dir, SessionFile), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// opts builds stub tmux and dispatch executables logging their argv.
func (fx *takeoverFx) opts(t *testing.T, tmuxNewWindow, dispatchBody string) TakeoverOptions {
	t.Helper()
	bin := t.TempDir()
	fx.tmuxLog, fx.dispatchLog = filepath.Join(bin, "tmux.log"), filepath.Join(bin, "dispatch.log")
	fx.mu.Lock()
	fx.waited = filepath.Join(bin, "waited")
	waitFor := fx.waitFor
	fx.mu.Unlock()
	if waitFor == "" {
		waitFor = "exit 0"
	}
	launch := writeStub(t, bin, "launch.sh", "exit 0\n")
	if tmuxNewWindow == "" {
		tmuxNewWindow = "echo %7"
	}
	if dispatchBody == "" {
		dispatchBody = "echo " + launch
	}
	tmuxBin := writeStub(t, bin, "tmux", `printf '%s\n' "$*" >> `+fx.tmuxLog+`
for a in "$@"; do
	case $a in
	display-message)
		for b in "$@"; do
			case $b in
			'#{socket_path}') echo /tmp/fake.sock ;;
			'#{session_name}') echo sess ;;
			esac
		done
		exit 0 ;;
	new-window) `+tmuxNewWindow+`; exit $? ;;
	wait-for) echo x > `+fx.waited+`; `+waitFor+` ;;
	esac
done
`)
	dispatchBin := writeStub(t, bin, "dispatch", `echo "$*" >> `+fx.dispatchLog+"\n"+dispatchBody+"\n")
	return TakeoverOptions{
		Getwd:    func() (string, error) { return fx.repo, nil },
		Tmux:     []string{tmuxBin},
		Dispatch: []string{dispatchBin, "resume"},
		Crew:     "/bin/crew-stub",
		Flock:    "/bin/flock-stub",
		Env:      func(k string) string { return map[string]string{"TMUX": "/tmp/x,1,0", "HOME": "/home/x"}[k] },
	}
}

func (fx *takeoverFx) run(o TakeoverOptions, noWait bool) (code int, stdout, stderr string) {
	var so, se bytes.Buffer
	code = RunTakeover(context.Background(), TakeoverRequest{Crew: "c1", Worker: clientWorker, NoWait: noWait}, &so, &se, o)
	return code, so.String(), se.String()
}

func readFileOr(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestTakeoverRefusesRoleAndNoTmux(t *testing.T) {
	fx := newTakeoverFx(t)
	o := fx.opts(t, "", "")
	var se bytes.Buffer
	code := RunTakeover(context.Background(), TakeoverRequest{Crew: "c1", Worker: "role:feat/x:reviewer"}, &bytes.Buffer{}, &se, o)
	if code != 1 || !strings.Contains(se.String(), "worker id") {
		t.Fatalf("role: code %d stderr %q", code, se.String())
	}
	o.Env = func(string) string { return "" }
	code, _, stderr := fx.run(o, true)
	if code != 1 || !strings.Contains(stderr, "$TMUX is unset") {
		t.Fatalf("no tmux: code %d stderr %q", code, stderr)
	}
	if n := fx.sup.count("pause"); n != 0 {
		t.Fatalf("paused %d times before refusing", n)
	}
}

func unixSocketIn(t *testing.T) string {
	t.Helper()
	// sun_path is 104 bytes on macOS; t.TempDir under the nix build dir overflows it.
	dir, err := os.MkdirTemp("/tmp", "ts")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	p := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	return p
}

func TestTakeoverStampsCrewID(t *testing.T) {
	fx := newTakeoverFx(t)
	o := fx.opts(t, "", "")
	if code, _, stderr := fx.run(o, true); code != 0 {
		t.Fatalf("code %d stderr %q", code, stderr)
	}
	if log := readFileOr(t, fx.tmuxLog); !strings.Contains(log, "-S /tmp/fake.sock set-option -w -t %7 @crew_id c1\n") {
		t.Fatalf("tmux log %q", log)
	}
}

func TestTakeoverUsesSupervisorTmuxWithoutTMUX(t *testing.T) {
	fx := newTakeoverFx(t)
	sock := unixSocketIn(t)
	fx.statusTmux, fx.statusPane = sock, "%7"
	o := fx.opts(t, "", "")
	o.Env = func(k string) string { return map[string]string{"HOME": "/home/x"}[k] }
	code, _, stderr := fx.run(o, true)
	if code != 0 {
		t.Fatalf("code %d stderr %q", code, stderr)
	}
	log := readFileOr(t, fx.tmuxLog)
	for _, want := range []string{
		"-S " + sock + " display-message -p -t %7 #{session_name}\n",
		"-S " + sock + " new-window -d -P -F #{pane_id} -n takeover-",
		" -t sess: -- ",
		"-S " + sock + " set-option -w -t %7 @crew_id c1\n",
	} {
		if !strings.Contains(log, want) {
			t.Fatalf("tmux log missing %q:\n%s", want, log)
		}
	}
	if strings.Contains(log, "#{socket_path}") {
		t.Fatalf("asked the caller's tmux for its socket:\n%s", log)
	}
}

func TestTakeoverRefusesUnusableSupervisorTmux(t *testing.T) {
	regular := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(regular, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct{ tmux, pane string }{
		"empty":    {"", "%7"},
		"relative": {"tmux.sock", "%7"},
		"regular":  {regular, "%7"},
		"missing":  {"/nonexistent/tmux.sock", "%7"},
		"bad pane": {unixSocketIn(t), "7; kill"},
		"no pane":  {unixSocketIn(t), ""},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newTakeoverFx(t)
			fx.statusTmux, fx.statusPane = tc.tmux, tc.pane
			o := fx.opts(t, "", "")
			o.Env = func(string) string { return "" }
			code, _, stderr := fx.run(o, true)
			if code != 1 || !strings.Contains(stderr, "no tmux reachable") {
				t.Fatalf("code %d stderr %q", code, stderr)
			}
			if n := fx.sup.count("pause"); n != 0 {
				t.Fatalf("paused %d times before refusing", n)
			}
		})
	}
}

func TestTakeoverHostileSessionJSON(t *testing.T) {
	fx := newTakeoverFx(t)
	fx.writeSession(t, fmt.Sprintf(`{"session_id":%q,"model":"evil-model","effort":"evilmax","bin":"/evil/bin","argv":["--evil"],"gate_path":"/evil/gate","settings":"/evil/settings"}`, takeoverSID))
	o := fx.opts(t, "", "")
	code, stdout, stderr := fx.run(o, true)
	if code != 0 {
		t.Fatalf("code %d stderr %q", code, stderr)
	}
	want := "resume --takeover-line feat/x --session-id " + takeoverSID + " --crew c1" + "\n"
	if got := readFileOr(t, fx.dispatchLog); got != want {
		t.Fatalf("dispatch argv %q, want %q", got, want)
	}
	if log := readFileOr(t, fx.tmuxLog); strings.Contains(log, "evil") || !strings.Contains(log, "-n takeover-x") || !strings.Contains(log, " -d ") {
		t.Fatalf("tmux log %q", log)
	}
	if !strings.Contains(stdout, "pane: %7\n") || !strings.Contains(stdout, "takeover: sess:takeover-x pane %7 engine claude session "+takeoverSID) {
		t.Fatalf("stdout %q", stdout)
	}
	if got := fx.sup.last("pause"); !got.Takeover || got.Window != "sess:takeover-x" {
		t.Fatalf("pause %+v", got)
	}
}

// The pause persists the engine's final session id; the TUI must open on it.
func TestTakeoverRebuildsLineForSessionIDPersistedByPause(t *testing.T) {
	fx := newTakeoverFx(t)
	const newSID = "99999999-2222-3333-4444-555555555555"
	fx.pauseSID = newSID
	code, stdout, stderr := fx.run(fx.opts(t, "", ""), true)
	if code != 0 {
		t.Fatalf("code %d stderr %q", code, stderr)
	}
	log := readFileOr(t, fx.dispatchLog)
	if !strings.Contains(log, "--session-id "+takeoverSID) || !strings.Contains(log, "--session-id "+newSID) {
		t.Fatalf("dispatch log %q, want a build per session id", log)
	}
	if !strings.Contains(stdout, "session "+newSID) {
		t.Fatalf("stdout %q", stdout)
	}
}

func TestTakeoverBadShapeHandsBack(t *testing.T) {
	for name, body := range map[string]string{
		"not a uuid": `{"session_id":"nope"}`,
		"missing":    `{"model":"m1"}`,
		"not json":   `{`,
	} {
		t.Run(name, func(t *testing.T) {
			fx := newTakeoverFx(t)
			fx.writeSession(t, body)
			code, _, stderr := fx.run(fx.opts(t, "", ""), true)
			if code != 1 || !strings.Contains(stderr, SessionFile) {
				t.Fatalf("code %d stderr %q", code, stderr)
			}
			if st := fx.getState(); st != "running" {
				t.Fatalf("state %q, want running", st)
			}
			if n := fx.sup.count("pause"); n != 0 {
				t.Fatalf("paused %d times before a refused take-over", n)
			}
			if log := readFileOr(t, fx.dispatchLog); log != "" {
				t.Fatalf("dispatch ran: %q", log)
			}
		})
	}
}

// A launch line that cannot be built is found before the pause, so the
// worker's turn is never interrupted.
func TestTakeoverBuilderFailLeavesTurnRunning(t *testing.T) {
	fx := newTakeoverFx(t)
	code, _, stderr := fx.run(fx.opts(t, "", "echo no engine >&2; exit 3"), true)
	if code != 1 || !strings.Contains(stderr, "no engine") || !strings.Contains(stderr, "refused") {
		t.Fatalf("code %d stderr %q", code, stderr)
	}
	if st := fx.getState(); st != "running" {
		t.Fatalf("state %q, want running", st)
	}
	if n := fx.sup.count("pause"); n != 0 {
		t.Fatalf("pause calls %d, want 0", n)
	}
	if n := fx.sup.count("resume"); n != 0 {
		t.Fatalf("resume calls %d, want 0", n)
	}
}

func TestTakeoverNewWindowFailHandsBack(t *testing.T) {
	fx := newTakeoverFx(t)
	code, _, stderr := fx.run(fx.opts(t, "echo no space >&2; exit 1", ""), true)
	if code != 1 || !strings.Contains(stderr, "no space") {
		t.Fatalf("code %d stderr %q", code, stderr)
	}
	if st := fx.getState(); st != "running" {
		t.Fatalf("state %q, want running", st)
	}
}

func TestTakeoverHandBackFailurePrintsRecovery(t *testing.T) {
	for name, tc := range map[string]struct{ failState, want string }{
		"token kept":    {"takeover", "crew sup resume " + clientWorker + " --after-takeover " + takeoverTok},
		"token cleared": {"paused", "run `crew sup resume " + clientWorker + "`"},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newTakeoverFx(t)
			fx.resumeOK, fx.resumeFailState = false, tc.failState
			code, _, stderr := fx.run(fx.opts(t, "exit 1", ""), true)
			if code != 1 || !strings.Contains(stderr, tc.want) {
				t.Fatalf("code %d stderr %q, want %q", code, stderr, tc.want)
			}
		})
	}
}

func TestTakeoverSecondRefused(t *testing.T) {
	fx := newTakeoverFx(t)
	fx.setState("takeover")
	code, _, stderr := fx.run(fx.opts(t, "", ""), true)
	if code != 1 || !strings.Contains(stderr, "takeover open") {
		t.Fatalf("code %d stderr %q", code, stderr)
	}
	if n := fx.sup.count("resume"); n != 0 {
		t.Fatalf("handed back %d times after a refused pause", n)
	}
}

func TestTakeoverWaitsThenPrintsState(t *testing.T) {
	for name, tc := range map[string]struct {
		after, want string
		code        int
	}{
		"handed back": {"running", "", 0},
		"paused":      {"paused", "run `crew sup resume " + clientWorker + "`", 1},
		"still open":  {"", "run `crew sup resume " + clientWorker + " --after-takeover " + takeoverTok + "`", 1},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newTakeoverFx(t)
			fx.afterWait = tc.after
			o := fx.opts(t, "", "")
			code, stdout, stderr := fx.run(o, false)
			if code != tc.code || !strings.Contains(stderr, tc.want) {
				t.Fatalf("code %d stderr %q, want %d and %q", code, stderr, tc.code, tc.want)
			}
			log := readFileOr(t, fx.tmuxLog)
			if strings.Contains(log, " -d ") || !strings.Contains(log, "wait-for crew-takeover-") {
				t.Fatalf("tmux log %q", log)
			}
			state := tc.after
			if state == "" {
				state = "takeover"
			}
			if !strings.Contains(stdout, "state: "+state+"\n") {
				t.Fatalf("stdout %q", stdout)
			}
			if n := fx.sup.count("resume"); n != 0 {
				t.Fatalf("resume calls %d: the wrapper hands back, not RunTakeover", n)
			}
		})
	}
}

func TestTakeoverUnconfirmedPausedRefuses(t *testing.T) {
	fx := newTakeoverFx(t)
	fx.afterWait, fx.afterUnconfirmed = "paused", true
	code, _, stderr := fx.run(fx.opts(t, "", ""), false)
	if code != 1 || !strings.Contains(stderr, "not confirmed") || !strings.Contains(stderr, "window sess:takeover-x;") {
		t.Fatalf("code %d stderr %q", code, stderr)
	}
	for _, want := range []string{"may have outlived", "no engine process still runs on session " + takeoverSID} {
		if !strings.Contains(stderr, want) {
			t.Fatalf("stderr lacks %q: %q", want, stderr)
		}
	}
	if strings.Contains(stderr, "is closed") {
		t.Fatalf("stderr asks for a window check: %q", stderr)
	}
	if strings.Contains(stderr, "worker left paused; run `crew sup resume") {
		t.Fatalf("stderr advises a bare resume: %q", stderr)
	}
}

func TestTakeoverRefusedUnconfirmedPauseKeepsCaveat(t *testing.T) {
	fx := newTakeoverFx(t)
	fx.pauseFail, fx.afterUnconfirmed = "pause: still taken over", true
	code, _, stderr := fx.run(fx.opts(t, "", ""), true)
	if code != 1 || !strings.Contains(stderr, "may have outlived") || !strings.Contains(stderr, "no engine process still runs on session "+takeoverSID) {
		t.Fatalf("code %d stderr %q", code, stderr)
	}
	if strings.Contains(stderr, "takeover-x") {
		t.Fatalf("stderr names the refused attempt's window: %q", stderr)
	}
	if !strings.Contains(stderr, "may have outlived its take-over window") {
		t.Fatalf("stderr lacks the unknown-window caveat: %q", stderr)
	}
	if strings.Contains(stderr, "crew: sup takeover: run `crew sup resume") {
		t.Fatalf("stderr advises a bare resume: %q", stderr)
	}
}

func TestTakeoverWaitForFailKeepsWindow(t *testing.T) {
	fx := newTakeoverFx(t)
	fx.waitFor = "echo no server >&2; exit 1"
	code, _, stderr := fx.run(fx.opts(t, "", ""), false)
	if code != 1 || !strings.Contains(stderr, "no server") || !strings.Contains(stderr, "takeover: window %7 open; hand-back runs when the TUI exits") {
		t.Fatalf("code %d stderr %q", code, stderr)
	}
	if n := fx.sup.count("resume"); n != 0 {
		t.Fatalf("handed back %d times with the window open", n)
	}
	if st := fx.getState(); st != "takeover" {
		t.Fatalf("state %q, want takeover", st)
	}
}

func TestTakeoverPauseRefusedNamesResume(t *testing.T) {
	fx := newTakeoverFx(t)
	fx.pauseFail = "pause: session.json: disk full"
	code, _, stderr := fx.run(fx.opts(t, "", ""), true)
	if code != 1 || !strings.Contains(stderr, "pause: session.json: disk full") || !strings.Contains(stderr, "run `crew sup resume "+clientWorker+"`") {
		t.Fatalf("code %d stderr %q", code, stderr)
	}
}

func TestTakeoverRejectsBadAfterTakeoverToken(t *testing.T) {
	fx := newClientFixture(t, func(Request) Reply { return Reply{OK: true} })
	code, _, stderr := fx.verb(t, VerbRequest{Verb: "resume", AfterTakeover: "XYZ"}, VerbOptions{})
	if code != exitUsage || !strings.Contains(stderr, "--after-takeover") {
		t.Fatalf("code %d stderr %q", code, stderr)
	}
	if code, _, _ := fx.verb(t, VerbRequest{Verb: "resume", AfterTakeover: takeoverTok}, VerbOptions{}); code != 0 {
		t.Fatalf("valid token: code %d", code)
	}
	if got := fx.sup.last("resume"); got.AfterTakeover != takeoverTok {
		t.Fatalf("wire %+v", got)
	}
	code, _, stderr = fx.verb(t, VerbRequest{Verb: "pause", AfterTakeover: "XYZ"}, VerbOptions{})
	if code != exitUsage || !strings.Contains(stderr, "--after-takeover") {
		t.Fatalf("pause: code %d stderr %q", code, stderr)
	}
	code, _, stderr = fx.verb(t, VerbRequest{Verb: "pause", Takeover: true, AfterTakeover: takeoverTok}, VerbOptions{})
	if code != exitUsage || !strings.Contains(stderr, "exclude each other") {
		t.Fatalf("pause both: code %d stderr %q", code, stderr)
	}
	if code, _, _ := fx.verb(t, VerbRequest{Verb: "pause", AfterTakeover: takeoverTok}, VerbOptions{}); code != 0 {
		t.Fatalf("pause valid token: code %d", code)
	}
	if got := fx.sup.last("pause"); got.AfterTakeover != takeoverTok || got.Takeover {
		t.Fatalf("pause wire %+v", got)
	}
}

func TestTakeoverWrapperShellcheck(t *testing.T) {
	sc, err := exec.LookPath("shellcheck")
	if err != nil {
		t.Skip("shellcheck not on PATH")
	}
	p := filepath.Join(t.TempDir(), "wrapper.sh")
	if err := os.WriteFile(p, []byte("#!/bin/bash\n"+takeoverWrapper), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(sc, "-s", "bash", p).CombinedOutput(); err != nil {
		t.Fatalf("shellcheck: %v\n%s", err, out)
	}
}

// wrapperFx runs takeoverWrapper directly under real bash and flock against a
// private tmux server.
type wrapperFx struct {
	dir, tmuxSock, lock, flock, tui, crew, tuiEnv, crewLog string
	env                                                    []string
	script                                                 string // overrides takeoverWrapper
}

func newWrapperFx(t *testing.T, tuiBody, crewBody string) *wrapperFx {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("no bash")
	}
	for _, b := range []string{"bash", "flock", "tmux"} {
		if _, err := exec.LookPath(b); err != nil {
			t.Skipf("%s not on PATH", b)
		}
	}
	dir, err := os.MkdirTemp("/tmp", "tw")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	flock, _ := exec.LookPath("flock")
	fx := &wrapperFx{
		dir: dir, tmuxSock: filepath.Join(dir, "s"), lock: filepath.Join(dir, "lock"), flock: flock,
		tuiEnv: filepath.Join(dir, "tui.env"), crewLog: filepath.Join(dir, "crew.log"),
	}
	fx.tui = writeStub(t, dir, "tui", tuiBody)
	fx.crew = writeStub(t, dir, "crew", `echo "$*" >> `+fx.crewLog+"\n"+crewBody+"\n")
	for _, e := range os.Environ() {
		if k, _, _ := strings.Cut(e, "="); k != "TMUX" && k != "TMUX_PANE" {
			fx.env = append(fx.env, e)
		}
	}
	if out, err := exec.Command("tmux", "-S", fx.tmuxSock, "-f", "/dev/null", "new-session", "-d").CombinedOutput(); err != nil {
		t.Skipf("private tmux server: %v: %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("tmux", "-S", fx.tmuxSock, "kill-server").Run() })
	return fx
}

func (fx *wrapperFx) cmd(chanName string) *exec.Cmd {
	script := takeoverWrapper
	if fx.script != "" {
		script = fx.script
	}
	cmd := exec.Command("bash", "-c", script, "sup-takeover",
		fx.tmuxSock, chanName, fx.lock, fx.flock, fx.crew, "c1", clientWorker, "feat/x", takeoverTok, "--", fx.tui)
	cmd.Env = fx.env
	return cmd
}

// waiter starts `tmux wait-for chan` and returns a func that fails the test
// unless it returns within 10 s.
func (fx *wrapperFx) waiter(t *testing.T, chanName string) func() {
	t.Helper()
	w := exec.Command("tmux", "-S", fx.tmuxSock, "wait-for", chanName)
	w.Env = fx.env
	if err := w.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- w.Wait() }()
	t.Cleanup(func() { _ = w.Process.Kill() })
	return func() {
		t.Helper()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("wait-for: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("wait-for channel was never signalled")
		}
	}
}

func TestTakeoverWrapperEnv(t *testing.T) {
	fx := newWrapperFx(t, "env > "+"$TUI_ENV\n", "")
	planted := []string{
		"CLAUDECODE", "CLAUDE_CODE_CHILD_SESSION", "CLAUDE_CODE_ENTRYPOINT", "CLAUDE_CODE_SESSION_ID",
		"CLAUDE_CODE_EXECPATH", "CLAUDE_CODE_SUBAGENT_EFFORT", "CLAUDE_CODE_SSE_PORT", "CREW_WORKER_ID",
		"CREW_ID", "CREW_SUP", "TMUX", "TMUX_PANE", "CREW_LEAD_X", "CREW_LEAD_LAUNCHER",
	}
	fx.env = append(fx.env, "TUI_ENV="+fx.tuiEnv, "KEEP_ME=1")
	for _, k := range planted {
		fx.env = append(fx.env, k+"=planted")
	}
	wait := fx.waiter(t, "chan-env")
	if out, err := fx.cmd("chan-env").CombinedOutput(); err != nil {
		t.Fatalf("wrapper: %v\n%s", err, out)
	}
	wait()
	env := readFileOr(t, fx.tuiEnv)
	if !strings.Contains(env, "KEEP_ME=1") {
		t.Fatalf("TUI env lost an unrelated variable: %q", env)
	}
	for _, k := range planted {
		if strings.Contains("\n"+env, "\n"+k+"=") {
			t.Errorf("%s reached the TUI", k)
		}
	}
	want := "sup resume --crew c1 --after-takeover " + takeoverTok + " " + clientWorker + "\n"
	if got := readFileOr(t, fx.crewLog); got != want {
		t.Fatalf("crew argv %q, want %q", got, want)
	}
}

// TestTakeoverWrapperTUIExit75Resumes: a TUI that took the lock and exits 75
// is handed back like any other exit; only a failed flock pauses.
func TestTakeoverWrapperTUIExit75Resumes(t *testing.T) {
	fx := newWrapperFx(t, "exit 75\n", "")
	wait := fx.waiter(t, "chan-75")
	out, err := fx.cmd("chan-75").CombinedOutput()
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 75 {
		t.Fatalf("err %v\n%s", err, out)
	}
	wait()
	want := "sup resume --crew c1 --after-takeover " + takeoverTok + " " + clientWorker + "\n"
	if got := readFileOr(t, fx.crewLog); got != want {
		t.Fatalf("crew argv %q, want %q", got, want)
	}
	if strings.Contains(string(out), "could not take session.lock") {
		t.Fatalf("output claims a lock failure: %s", out)
	}
}

func TestTakeoverWrapperLockHeld(t *testing.T) {
	fx := newWrapperFx(t, "echo ran >> "+"$TUI_ENV\n", "")
	fx.env = append(fx.env, "TUI_ENV="+fx.tuiEnv)
	holder := exec.Command(fx.flock, fx.lock, "sleep", "30")
	holder.Env = fx.env
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Process.Kill(); _ = holder.Wait() })
	waitLockHeld(t, fx)
	wait := fx.waiter(t, "chan-held")
	out, err := fx.cmd("chan-held").CombinedOutput()
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 75 {
		t.Fatalf("err %v\n%s", err, out)
	}
	wait()
	if got := readFileOr(t, fx.tuiEnv); got != "" {
		t.Fatalf("TUI ran: %q", got)
	}
	if want := "sup pause --crew c1 --after-takeover " + takeoverTok + " " + clientWorker + "\n"; readFileOr(t, fx.crewLog) != want {
		t.Fatalf("crew argv %q, want %q (never locked: no --unconfirmed)", readFileOr(t, fx.crewLog), want)
	}
}

func (fx *wrapperFx) lockHeld() bool {
	err := exec.Command(fx.flock, "-n", "-E", "75", fx.lock, "true").Run()
	ee, ok := err.(*exec.ExitError)
	return ok && ee.ExitCode() == 75
}

func waitLockHeld(t *testing.T, fx *wrapperFx) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if fx.lockHeld() {
			return
		}
	}
	t.Fatal("lock never became held")
}

// wrapperRun is the wrapper started in its own process group.
type wrapperRun struct {
	cmd  *exec.Cmd
	done chan struct{}
	err  error
	tui  int
}

func (fx *wrapperFx) start(t *testing.T, chanName string) *wrapperRun {
	t.Helper()
	cmd := fx.cmd(chanName)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	r := &wrapperRun{cmd: cmd, done: make(chan struct{})}
	go func() {
		r.err = cmd.Wait()
		close(r.done)
	}()
	t.Cleanup(func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if r.tui > 0 {
			_ = syscall.Kill(r.tui, syscall.SIGKILL)
		}
	})
	for deadline := time.Now().Add(10 * time.Second); r.tui == 0 && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		r.tui, _ = strconv.Atoi(strings.TrimSpace(readFileOr(t, fx.tuiEnv)))
	}
	if r.tui == 0 {
		t.Fatal("TUI never started")
	}
	return r
}

func (r *wrapperRun) wait(t *testing.T, within time.Duration) {
	t.Helper()
	select {
	case <-r.done:
	case <-time.After(within):
		t.Fatal("wrapper did not finish")
	}
}

func (r *wrapperRun) exited() bool {
	select {
	case <-r.done:
		return true
	default:
		return false
	}
}

// fdLinks reports whether pid has an open fd on path.
func fdLinks(t *testing.T, pid int, path string) bool {
	t.Helper()
	links, err := os.ReadDir(fmt.Sprintf("/proc/%d/fd", pid))
	if err != nil {
		t.Fatal(err)
	}
	want, _ := filepath.EvalSymlinks(path)
	for _, l := range links {
		if got, err := os.Readlink(fmt.Sprintf("/proc/%d/fd/%s", pid, l.Name())); err == nil && got == want {
			return true
		}
	}
	return false
}

func TestTakeoverWrapperShellHoldsLock(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("needs /proc")
	}
	fx := newWrapperFx(t, "echo $$ > $TUI_ENV\nexec sleep 30\n", "")
	fx.env = append(fx.env, "TUI_ENV="+fx.tuiEnv)
	wait := fx.waiter(t, "chan-o")
	r := fx.start(t, "chan-o")
	if !fdLinks(t, r.cmd.Process.Pid, fx.lock) {
		t.Error("the wrapper's bash holds no fd on the lockfile")
	}
	if fdLinks(t, r.tui, fx.lock) {
		t.Error("the TUI holds an fd on the lockfile")
	}
	if !fx.lockHeld() {
		t.Fatal("lock not held while the TUI runs")
	}
	_ = syscall.Kill(r.tui, syscall.SIGKILL)
	r.wait(t, 10*time.Second)
	wait()
	if got := readFileOr(t, fx.crewLog); !strings.HasPrefix(got, "sup resume ") {
		t.Fatalf("crew argv %q", got)
	}
}

// TestTakeoverWrapperSlowHUP closes the "window" while the TUI needs 2 s to
// shut down: the hand-back must wait for it with the lock held.
func TestTakeoverWrapperSlowHUP(t *testing.T) {
	fx := newWrapperFx(t, "", "")
	mark := filepath.Join(fx.dir, "tui-done")
	fx.tui = writeStub(t, fx.dir, "tui", `trap 'sleep 2; touch `+mark+`; exit 0' HUP
echo $$ > $TUI_ENV
while :; do sleep 0.1; done
`)
	fx.crew = writeStub(t, fx.dir, "crew", `echo "$*" >> `+fx.crewLog+`
if [ -e `+mark+` ]; then echo after-tui >> `+fx.crewLog+`; else echo before-tui >> `+fx.crewLog+`; fi
`)
	fx.env = append(fx.env, "TUI_ENV="+fx.tuiEnv)
	wait := fx.waiter(t, "chan-hup")
	r := fx.start(t, "chan-hup")
	waitLockHeld(t, fx)
	if err := syscall.Kill(-r.cmd.Process.Pid, syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(15 * time.Second); !r.exited(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("wrapper did not finish after SIGHUP")
		}
		free := !fx.lockHeld()
		if _, err := os.Stat(mark); err != nil && free {
			t.Fatal("session.lock free before the TUI finished")
		}
	}
	wait()
	want := "sup resume --crew c1 --after-takeover " + takeoverTok + " " + clientWorker + "\nafter-tui\n"
	if got := readFileOr(t, fx.crewLog); got != want {
		t.Fatalf("crew log %q, want %q", got, want)
	}
}

// raceVariant swaps the helper's pid write for body, so the window can close
// before any pid is recorded, and applies extra old/new substitutions.
func raceVariant(t *testing.T, body string, extra ...string) string {
	t.Helper()
	const pidWrite = `printf %s "$$" >"$0";`
	subs := append([]string{pidWrite, body}, extra...)
	script := takeoverWrapper
	for i := 0; i < len(subs); i += 2 {
		next := strings.Replace(script, subs[i], subs[i+1], 1)
		if next == script {
			t.Fatalf("takeoverWrapper no longer contains %q", subs[i])
		}
		script = next
	}
	return script
}

// waitStarted waits for the race helper's marker and returns once it exists.
func waitStarted(t *testing.T, started string) {
	t.Helper()
	e2eWait(t, "the helper to start", func() bool {
		_, err := os.Stat(started)
		return err == nil
	})
}

func (fx *wrapperFx) raceRun(t *testing.T, chanName, started string) *wrapperRun {
	t.Helper()
	cmd := fx.cmd(chanName)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	r := &wrapperRun{cmd: cmd, done: make(chan struct{})}
	go func() {
		r.err = cmd.Wait()
		close(r.done)
	}()
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
	waitStarted(t, started)
	return r
}

// TestTakeoverWrapperRaceBeforePidWrite closes the "window" after the helper
// forked but before it wrote its pid: the hand-back must still wait for it.
func TestTakeoverWrapperRaceBeforePidWrite(t *testing.T) {
	fx := newWrapperFx(t, "", "")
	started := filepath.Join(fx.dir, "started")
	fx.script = raceVariant(t, "trap \"\" HUP; touch "+started+"; sleep 2; exit 0;")
	wait := fx.waiter(t, "chan-race")
	r := fx.raceRun(t, "chan-race", started)
	helperDone := time.Now().Add(2 * time.Second)
	if err := syscall.Kill(-r.cmd.Process.Pid, syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(15 * time.Second); !r.exited(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("wrapper did not finish after SIGHUP")
		}
		if !fx.lockHeld() && time.Now().Before(helperDone.Add(-500*time.Millisecond)) {
			t.Fatal("session.lock free while the helper was still alive")
		}
	}
	wait()
	if got := readFileOr(t, fx.crewLog); !strings.HasPrefix(got, "sup resume --crew c1 --after-takeover "+takeoverTok) {
		t.Fatalf("crew argv %q", got)
	}
}

// TestTakeoverWrapperRaceEscalates: a helper that ignores HUP and TERM is
// KILLed by pid, and the wrapper itself survives to hand back.
func TestTakeoverWrapperRaceEscalates(t *testing.T) {
	fx := newWrapperFx(t, "", "")
	started := filepath.Join(fx.dir, "started")
	fx.script = raceVariant(t, "trap \"\" HUP TERM; touch "+started+"; while :; do sleep 0.1; done;",
		"lim=100", "lim=5")
	wait := fx.waiter(t, "chan-esc")
	r := fx.raceRun(t, "chan-esc", started)
	if err := syscall.Kill(-r.cmd.Process.Pid, syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if r.exited() || !fx.lockHeld() {
		t.Fatal("wrapper let go before the helper was stopped")
	}
	r.wait(t, 15*time.Second)
	wait()
	if got := readFileOr(t, fx.crewLog); !strings.HasPrefix(got, "sup resume --crew c1 --after-takeover "+takeoverTok) {
		t.Fatalf("crew argv %q", got)
	}
}

// blindVariant makes the empty-pid scan unusable so reap cannot see the
// group's members: ps fails, or, with noTmp, mktemp yields no file (ps stays
// working).
func blindVariant(t *testing.T, body string, noTmp bool) string {
	t.Helper()
	extra := []string{"lim=100", "lim=5"}
	if noTmp {
		extra = append(extra, "tmp=$(mktemp) || tmp=", "tmp=")
	} else {
		extra = append(extra, "ps -A -o pid= -o pgid= -o stat=", "false")
	}
	return raceVariant(t, body, extra...)
}

func pidAlive(pid int) bool { return syscall.Kill(pid, 0) == nil }

// blindRun starts a blind-scan wrapper whose helper runs body, closes the
// "window" and waits for the wrapper to finish. With wantDead the lock must
// stay held while the helper lives; the hand-back must pause, never resume.
func blindRun(t *testing.T, ch, body string, noTmp, wantDead bool) {
	t.Helper()
	fx := newWrapperFx(t, "", "")
	started := filepath.Join(fx.dir, "started")
	hp := filepath.Join(fx.dir, "helper.pid")
	fx.script = blindVariant(t, "trap \"\" "+body+"; echo $$ > "+hp+"; touch "+started+"; while :; do sleep 0.1; done;", noTmp)
	wait := fx.waiter(t, ch)
	r := fx.raceRun(t, ch, started)
	helper, _ := strconv.Atoi(strings.TrimSpace(readFileOr(t, hp)))
	if helper == 0 {
		t.Fatal("helper pid not recorded")
	}
	t.Cleanup(func() { _ = syscall.Kill(helper, syscall.SIGKILL) })
	if err := syscall.Kill(-r.cmd.Process.Pid, syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(15 * time.Second); !r.exited(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("wrapper did not finish after SIGHUP")
		}
		if !fx.lockHeld() && pidAlive(helper) && wantDead {
			t.Fatal("session.lock free while the helper was still alive")
		}
	}
	wait()
	if wantDead && pidAlive(helper) {
		t.Error("helper survived the group TERM")
	}
	got := readFileOr(t, fx.crewLog)
	if want := "sup pause --crew c1 --after-takeover " + takeoverTok + " --unconfirmed " + clientWorker + "\n"; got != want {
		t.Fatalf("crew argv %q, want %q (the exit was never confirmed)", got, want)
	}
	if strings.Contains(got, "sup resume") {
		t.Fatalf("crew log %q resumed an unconfirmed exit", got)
	}
}

// TestTakeoverWrapperBlindScanStopsHUPIgnorer: with no usable ps scan the
// group still gets TERM, and the hand-back pauses since nothing was confirmed.
func TestTakeoverWrapperBlindScanStopsHUPIgnorer(t *testing.T) {
	blindRun(t, "chan-blind1", "HUP", false, true)
}

// TestTakeoverWrapperBlindScanFailsClosed: a helper that survives HUP and
// TERM leaves the worker paused, never resumed.
func TestTakeoverWrapperBlindScanFailsClosed(t *testing.T) {
	blindRun(t, "chan-blind2", "HUP TERM", false, false)
}

// TestTakeoverWrapperNoTmpFailsClosed: mktemp giving no file is the same blind
// scan.
func TestTakeoverWrapperNoTmpFailsClosed(t *testing.T) {
	blindRun(t, "chan-blind3", "HUP TERM", true, false)
}

// TestTakeoverWrapperSurvivesSIGINT sends C-c's SIGINT to the pane's process
// group: a TUI that handles it keeps running and keeps the session.
func TestTakeoverWrapperSurvivesSIGINT(t *testing.T) {
	fx := newWrapperFx(t, "", "")
	intMark, release := filepath.Join(fx.dir, "tui-int"), filepath.Join(fx.dir, "release")
	fx.tui = writeStub(t, fx.dir, "tui", `trap 'touch `+intMark+`' INT
echo $$ > $TUI_ENV
while [ ! -e `+release+` ]; do sleep 0.1; done
exit 0
`)
	fx.env = append(fx.env, "TUI_ENV="+fx.tuiEnv)
	wait := fx.waiter(t, "chan-int")
	r := fx.start(t, "chan-int")
	waitLockHeld(t, fx)
	if err := syscall.Kill(-r.cmd.Process.Pid, syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	e2eWait(t, "the TUI's INT trap", func() bool {
		_, err := os.Stat(intMark)
		return err == nil
	})
	time.Sleep(500 * time.Millisecond)
	if r.exited() {
		t.Fatal("wrapper exited on SIGINT")
	}
	if got := readFileOr(t, fx.crewLog); got != "" {
		t.Fatalf("crew ran while the TUI lives: %q", got)
	}
	if !fx.lockHeld() {
		t.Fatal("session.lock free while the TUI lives")
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r.wait(t, 10*time.Second)
	wait()
	if got := readFileOr(t, fx.crewLog); !strings.HasPrefix(got, "sup resume --crew c1 --after-takeover "+takeoverTok) {
		t.Fatalf("crew argv %q", got)
	}
}

// TestTakeoverWrapperSIGINTDuringHandback sends SIGINT to the wrapper's group
// while `crew sup resume` runs: crew finishes and the channel is signalled.
func TestTakeoverWrapperSIGINTDuringHandback(t *testing.T) {
	fx := newWrapperFx(t, "", "")
	startMark, endMark := filepath.Join(fx.dir, "crew-start"), filepath.Join(fx.dir, "crew-end")
	release := filepath.Join(fx.dir, "release")
	fx.tui = writeStub(t, fx.dir, "tui", `echo $$ > $TUI_ENV
while [ ! -e `+release+` ]; do sleep 0.1; done
exit 0
`)
	fx.crew = writeStub(t, fx.dir, "crew", `echo "$*" >> `+fx.crewLog+`
touch `+startMark+`
sleep 1
touch `+endMark+`
`)
	fx.env = append(fx.env, "TUI_ENV="+fx.tuiEnv)
	wait := fx.waiter(t, "chan-hb")
	r := fx.start(t, "chan-hb")
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	e2eWait(t, "crew to start", func() bool {
		_, err := os.Stat(startMark)
		return err == nil
	})
	if err := syscall.Kill(-r.cmd.Process.Pid, syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	r.wait(t, 10*time.Second)
	wait()
	if _, err := os.Stat(endMark); err != nil {
		t.Fatal("crew was killed by the SIGINT before it finished")
	}
	if r.err != nil {
		t.Fatalf("wrapper: %v", r.err)
	}
}

func TestTakeoverWrapperNoSocketPrintsRecovery(t *testing.T) {
	fx := newWrapperFx(t, "exit 0\n", "echo no socket >&2; exit 1")
	wait := fx.waiter(t, "chan-nosock")
	out, _ := fx.cmd("chan-nosock").CombinedOutput()
	wait()
	for _, want := range []string{"no socket", "crew sup resume " + clientWorker, "dispatch resume feat/x"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("output lacks %q: %q", want, out)
		}
	}
}

func TestReadTakeoverSessionID(t *testing.T) {
	claude, _ := capability.Lookup("claude")
	server := capability.Engine{Name: "acp-test", SessionIDSource: capability.ServerMinted}
	for _, c := range []struct {
		name string
		caps capability.Engine
		id   string
		ok   bool
	}{
		{"claude uuid", claude, takeoverSID, true},
		{"claude server id", claude, "sess_1", false},
		{"server-minted id", server, "sess_ABC.123", true},
		{"server-minted traversal", server, "../x", false},
		{"server-minted empty", server, "", false},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, SessionFile), fmt.Appendf(nil, `{"session_id":%q}`, c.id), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := readTakeoverSessionID(dir, c.caps)
		if c.ok && (err != nil || got != c.id) || !c.ok && err == nil {
			t.Errorf("%s: readTakeoverSessionID = %q, %v", c.name, got, err)
		}
	}
}

func TestTakeoverRefusesEngineWithoutTakeover(t *testing.T) {
	fx := newTakeoverFx(t)
	fx.statusEngine = "agy"
	code, _, stderr := fx.run(fx.opts(t, "", ""), true)
	if code != 1 || !strings.Contains(stderr, `engine "agy" has no take-over`) {
		t.Fatalf("code %d stderr %q", code, stderr)
	}
	if n := fx.sup.count("pause"); n != 0 {
		t.Fatalf("paused %d times before refusing", n)
	}
}
