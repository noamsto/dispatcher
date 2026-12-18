package sup

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/frame"
	"github.com/noamsto/dispatcher/crew/internal/sup/capability"
	"github.com/noamsto/dispatcher/crew/internal/sup/event"
	"golang.org/x/sys/unix"
)

const (
	paneCtrlT = 0x14
	// paneReset undoes what a TUI may leave on: attributes, a hidden cursor,
	// the alternate screen, bracketed paste, focus and mouse reporting, and
	// kitty keyboard flags. Focus reports left on would arrive as keys.
	paneReset = "\x1b[0m\x1b[?25h\x1b[?1049l\x1b[?2004l\x1b[?1004l\x1b[?1000l\x1b[?1002l\x1b[?1003l\x1b[?1006l\x1b[<u\r\n"
	// paneStopStep is how long each of HUP, TERM and KILL gets to end the
	// TUI's process group, as the take-over window's wrapper allows.
	paneStopStep = 10 * time.Second
	paneTmuxWait = 5 * time.Second
)

// tuiUnset is the take-over wrapper's list: the TUI is a human's session,
// not the worker's, and an inherited CLAUDE_CODE_CHILD_SESSION turns its
// transcript saving off.
var tuiUnset = []string{
	"CLAUDECODE", "CLAUDE_CODE_CHILD_SESSION", "CLAUDE_CODE_ENTRYPOINT", "CLAUDE_CODE_SESSION_ID",
	"CLAUDE_CODE_EXECPATH", "CLAUDE_CODE_SUBAGENT_EFFORT", "CLAUDE_CODE_SSE_PORT",
	"CREW_WORKER_ID", "CREW_ID", "CREW_SUP", "TMUX", "TMUX_PANE",
}

func tuiEnv(environ []string) []string {
	var out []string
	for _, kv := range environ {
		k, _, _ := strings.Cut(kv, "=")
		if !strings.HasPrefix(k, "CREW_LEAD_") && !slices.Contains(tuiUnset, k) {
			out = append(out, kv)
		}
	}
	return out
}

// paneSetup is what the pane's take-over needs from RunRun.
type paneSetup struct {
	caps   capability.Engine
	crewID string
	work   string
	log    string // the crew's event log, where the worker's stage is read
	notice string // shown as one dim line under the header
}

// startPane starts the pane's read-only view and its key reader. It returns
// the hook Config.Peek takes (nil when the pane is no terminal) and the func
// that stops both and restores the terminal.
func startPane(ctx context.Context, req RunRequest, stderr io.Writer, o RunOptions, ps paneSetup) (func(event.Event), func()) {
	tty := o.Input == nil && isTerminal(os.Stdin) && isTerminal(os.Stdout)
	if o.Input == nil && !tty {
		return nil, func() {}
	}
	color := tty && o.Getenv("NO_COLOR") == "" && o.Getenv("TERM") != "dumb"
	var bar *statusBar
	if tty {
		// The launcher's command line is still on screen; the header replaces it.
		_, _ = io.WriteString(stderr, "\x1b[H\x1b[2J\x1b[3J")
		bar = &statusBar{size: termSize(os.Stdin), color: color}
		if ps.log != "" {
			bar.stage = busStage(ps.log, req.Worker)
		}
		_, _ = io.WriteString(stderr, bar.on())
	}
	view, stopView := newPeekView(stderr, color, tty, bar)
	c := newInPlace(ctx, req, o, ps, view)
	onKey := c.key
	if o.OnPaneKey != nil {
		onKey = o.OnPaneKey
	}
	view.say("peek · %s · %s — any key takes over · C-c stops", workerBranch(req.Worker), req.Engine)
	if ps.notice != "" {
		view.say("%s", ps.notice)
	}
	if !tty {
		c.term = nopTerm{}
		go readKeys(o.Input, onKey)
		return view.event, stopView
	}
	t, err := newTTYTerm(onKey)
	if err != nil {
		view.say("pane keys off: %v", err)
		return view.event, stopView
	}
	c.term = t
	c.start = func(script string) (tuiProc, error) {
		dir, err := c.dir()
		if err != nil {
			return nil, err
		}
		return startPaneTUI(o.Build, t.fd, filepath.Join(dir, SessionLockFile), ps.work, script, tuiEnv(o.Environ()), paneStopStep)
	}
	return view.event, func() {
		t.close()
		stopView()
	}
}

var errNoPane = errors.New("not in a tmux pane")

// newInPlace builds the controller over the real socket, launch line and tmux.
func newInPlace(ctx context.Context, req RunRequest, o RunOptions, ps paneSetup, view *peekView) *inPlace {
	pane := o.Getenv("TMUX_PANE")
	var dirOnce sync.Once
	var dir string
	var dirErr error
	c := &inPlace{
		worker: req.Worker, view: view, ticker: newTicker,
		grace: inPlaceGrace, quiet: inPlaceQuiet, tick: inPlaceTick,
		start: func(string) (tuiProc, error) { return nil, errors.New("the pane is no terminal") },
	}
	c.dir = func() (string, error) {
		dirOnce.Do(func() {
			cwd, err := o.Getwd()
			if err != nil {
				dirErr = err
				return
			}
			dir, dirErr = Locate(ctx, cwd, req.Crew, req.Worker)
		})
		return dir, dirErr
	}
	c.call = func(r Request) (Reply, error) {
		d, err := c.dir()
		if err != nil {
			return Reply{}, err
		}
		sock, err := socketOf(d)
		if err != nil {
			return Reply{}, err
		}
		return Call(ctx, sock, r)
	}
	c.sid = func() (string, error) {
		d, err := c.dir()
		if err != nil {
			return "", err
		}
		return readTakeoverSessionID(d, ps.caps)
	}
	c.line = func(sid string) (string, error) {
		return takeoverLine(ctx, []string{"dispatch", "resume"}, ps.work, workerBranch(req.Worker), sid, ps.crewID)
	}
	tmuxRun := func(args ...string) (string, error) {
		if pane == "" {
			return "", errNoPane
		}
		tctx, cancel := context.WithTimeout(ctx, paneTmuxWait)
		defer cancel()
		return o.Tmux.Run(tctx, args...)
	}
	c.window = func() string {
		if out, err := tmuxRun("display-message", "-p", "-t", pane, "#{session_name}:#{window_name}"); err == nil {
			return windowLabel(strings.TrimSpace(out))
		}
		return windowLabel("pane " + pane)
	}
	c.watch = func() (int, time.Time, error) {
		out, err := tmuxRun("display-message", "-p", "-t", pane, "#{window_active_clients} #{window_activity}")
		if err != nil {
			return 0, time.Time{}, err
		}
		return parseWatch(out)
	}
	c.idleFrame = func() bool {
		plain, err := tmuxRun("capture-pane", "-p", "-t", pane)
		if err != nil {
			return false
		}
		switch req.Engine {
		case "claude":
			colored, err := tmuxRun("capture-pane", "-e", "-p", "-t", pane)
			if err != nil {
				return false
			}
			_, idle := frame.TerminalPaneIdleReason(plain, colored, false)
			return idle
		case "pi":
			_, idle := frame.PiIdleReason(plain)
			return idle
		}
		return false
	}
	return c
}

// parseWatch reads `#{window_active_clients} #{window_activity}`.
func parseWatch(out string) (int, time.Time, error) {
	f := strings.Fields(out)
	if len(f) != 2 {
		return 0, time.Time{}, errors.New("tmux watch: unexpected " + strconv.Quote(out))
	}
	viewers, err := strconv.Atoi(f[0])
	if err != nil {
		return 0, time.Time{}, errors.New("tmux watch: " + err.Error())
	}
	at, err := strconv.ParseInt(f[1], 10, 64)
	if err != nil {
		return 0, time.Time{}, errors.New("tmux watch: " + err.Error())
	}
	return viewers, time.Unix(at, 0), nil
}

func newTicker(d time.Duration) (<-chan time.Time, func()) {
	t := time.NewTicker(d)
	return t.C, t.Stop
}

// readKeys feeds a non-terminal key source (a test's pipe) until it ends.
func readKeys(r io.Reader, on func([]byte)) {
	buf := make([]byte, 256)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			on(append([]byte(nil), buf[:n]...))
		}
		if err != nil {
			return
		}
	}
}

type nopTerm struct{}

func (nopTerm) release() {}
func (nopTerm) reclaim() {}

func isTerminal(f *os.File) bool {
	_, err := unix.IoctlGetTermios(int(f.Fd()), ioctlGetTermios)
	return err == nil
}

// ttyTerm is the supervisor pane's terminal: raw keys while peeking, its own
// modes while a TUI runs, and its foreground process group back after.
type ttyTerm struct {
	fd    int
	saved *unix.Termios
	fg    int // the foreground process group at start, this supervisor's
	keys  *ttyKeys

	mu     sync.Mutex // the take-over and shutdown both drive the terminal
	closed bool
}

func newTTYTerm(on func([]byte)) (*ttyTerm, error) {
	fd := int(os.Stdin.Fd())
	saved, err := unix.IoctlGetTermios(fd, ioctlGetTermios)
	if err != nil {
		return nil, err
	}
	fg, err := unix.IoctlGetInt(fd, unix.TIOCGPGRP)
	if err != nil {
		return nil, err
	}
	t := &ttyTerm{fd: fd, saved: saved, fg: fg, keys: &ttyKeys{fd: fd, on: on}}
	if err := t.raw(); err != nil {
		return nil, err
	}
	if err := t.keys.start(); err != nil {
		t.restore()
		return nil, err
	}
	return t, nil
}

// raw turns off canonical mode and echo, keeping ISIG so C-c still tears the
// supervisor down.
func (t *ttyTerm) raw() error {
	raw := *t.saved
	raw.Lflag &^= unix.ICANON | unix.ECHO
	raw.Cc[unix.VMIN] = 1
	raw.Cc[unix.VTIME] = 0
	return unix.IoctlSetTermios(t.fd, ioctlSetTermios, &raw)
}

func (t *ttyTerm) restore() { _ = unix.IoctlSetTermios(t.fd, ioctlSetTermios, t.saved) }

func (t *ttyTerm) release() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return
	}
	t.keys.stop()
	t.restore()
}

// close stops reading keys for good and restores the terminal only while this
// supervisor's group is its foreground: a background group's TCSETS raises
// SIGTTOU, and a running TUI owns the terminal's modes.
func (t *ttyTerm) close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return
	}
	t.closed = true
	t.keys.stop()
	if fg, err := unix.IoctlGetInt(t.fd, unix.TIOCGPGRP); err == nil && fg == t.fg {
		t.restore()
	}
}

// reclaim makes this supervisor's group the foreground again. A background
// group's TIOCSPGRP raises SIGTTOU, which stops the process unless ignored.
func (t *ttyTerm) reclaim() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return
	}
	signal.Ignore(syscall.SIGTTOU)
	_ = unix.IoctlSetPointerInt(t.fd, unix.TIOCSPGRP, t.fg)
	signal.Reset(syscall.SIGTTOU)
	_, _ = os.Stdout.WriteString(paneReset)
	_ = flushInput(t.fd)
	_ = t.raw()
	_ = t.keys.start()
}

// ttyKeys reads the terminal through poll with a stop pipe, so stop leaves no
// read pending that would take the TUI's input.
type ttyKeys struct {
	fd    int
	on    func([]byte)
	stopW *os.File
	done  chan struct{}
}

func (k *ttyKeys) start() error {
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	k.stopW, k.done = w, make(chan struct{})
	go k.loop(r, k.done)
	return nil
}

func (k *ttyKeys) stop() {
	if k.stopW == nil {
		return
	}
	_ = k.stopW.Close()
	<-k.done
	k.stopW = nil
}

func (k *ttyKeys) loop(stop *os.File, done chan struct{}) {
	defer close(done)
	defer func() { _ = stop.Close() }()
	sfd := int32(stop.Fd())
	buf := make([]byte, 256)
	for {
		fds := []unix.PollFd{{Fd: int32(k.fd), Events: unix.POLLIN}, {Fd: sfd, Events: unix.POLLIN}}
		if _, err := unix.Poll(fds, -1); err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}
			return
		}
		if fds[1].Revents != 0 || fds[0].Revents&(unix.POLLHUP|unix.POLLERR|unix.POLLNVAL) != 0 {
			return
		}
		if fds[0].Revents&unix.POLLIN == 0 {
			continue
		}
		n, err := unix.Read(k.fd, buf)
		if errors.Is(err, unix.EINTR) || errors.Is(err, unix.EAGAIN) {
			continue
		}
		if err != nil || n <= 0 {
			return
		}
		k.on(append([]byte(nil), buf[:n]...))
	}
}

// paneChild is the in-place TUI's launcher while it runs: os/exec waits on it,
// so the subreaper must not.
var paneChild childHold

type childHold struct {
	mu       sync.Mutex
	starting bool
	pid      int
}

func (h *childHold) begin() {
	h.mu.Lock()
	h.starting = true
	h.mu.Unlock()
}

func (h *childHold) set(pid int) {
	h.mu.Lock()
	h.starting, h.pid = false, pid
	h.mu.Unlock()
}

func (h *childHold) owns(pid int) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.starting || h.pid != 0 && h.pid == pid
}

// paneTUI is the TUI's launcher: a shell that holds session.lock on its own
// fd 9 and runs the TUI as its child without it, so no process the hand-back
// cannot see keeps the session locked, and the lock outlives this supervisor.
type paneTUI struct {
	cmd  *exec.Cmd
	pgid int
	step time.Duration
}

// paneTUIWrapper is the lock holder: <flock> <lockfile> -- <tui argv...>.
// It exits 75 only when another process holds the lock, else with the TUI's
// status, a TUI's own 75 mapped to 1.
const paneTUIWrapper = `flock=$1 lockfile=$2
shift 3
exec 9<>"$lockfile" || exit
"$flock" -n -E 75 9 || exit
"$@" 9>&-
rc=$?
[ "$rc" -ne 75 ] || rc=1
exit "$rc"
`

// startPaneTUI runs the lock holder and the TUI on the pane's terminal in
// their own process group, made the foreground one, so the terminal's signals
// reach the TUI and never this supervisor. The holder's argv[0] is crew:
// tmux names a pane by its foreground group leader's argv[0], so roster and
// reap still see the supervisor pane.
func startPaneTUI(b Build, fd int, lock, work, script string, env []string, step time.Duration) (*paneTUI, error) {
	flock, bash := b.Flock, b.Bash
	if flock == "" {
		flock = "flock"
	}
	if bash == "" {
		bash = "bash"
	}
	path, err := exec.LookPath(bash)
	if err != nil {
		return nil, err
	}
	cmd := &exec.Cmd{
		Path: path,
		Args: []string{"crew", "-c", paneTUIWrapper, "crew-sup-tui", flock, lock, "--", bash, script},
		Dir:  work, Env: env,
		Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr,
		SysProcAttr: &syscall.SysProcAttr{Setpgid: true, Foreground: true, Ctty: fd},
	}
	paneChild.begin()
	if err := cmd.Start(); err != nil {
		paneChild.set(0)
		return nil, err
	}
	paneChild.set(cmd.Process.Pid)
	return &paneTUI{cmd: cmd, pgid: cmd.Process.Pid, step: step}, nil
}

func (p *paneTUI) Wait() int {
	err := p.cmd.Wait()
	paneChild.set(0)
	return exitStatus(err)
}

func (p *paneTUI) Stop() bool { return stopGroup(p.pgid, p.step) }

func exitStatus(err error) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		return -1
	}
	if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return ee.ExitCode()
}

// stopGroup ends process group pgid: HUP, TERM, then KILL, each given step,
// until no member is left. It reports whether the group is gone.
func stopGroup(pgid int, step time.Duration) bool {
	gone := func() bool { return errors.Is(unix.Kill(-pgid, 0), unix.ESRCH) }
	if gone() {
		return true
	}
	for _, sig := range []unix.Signal{unix.SIGHUP, unix.SIGTERM, unix.SIGKILL} {
		if errors.Is(unix.Kill(-pgid, sig), unix.ESRCH) {
			return true
		}
		for end := time.Now().Add(step); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
			if gone() {
				return true
			}
		}
	}
	return gone()
}
