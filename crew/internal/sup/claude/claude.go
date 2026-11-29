// Package claude adapts the claude CLI's stream-json + control protocol
// (--permission-prompt-tool stdio) to event.Engine.
package claude

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/noamsto/dispatcher/crew/internal/sup/event"
)

var closeGrace = 10 * time.Second

// ownedFlags are set by Args; an Argv that already carries one is refused.
var ownedFlags = []string{
	"-p", "--print", "--input-format", "--output-format", "--verbose", "--permission-prompt-tool",
	"--session-id", "--resume", "-r", "--continue", "-c",
}

// Args builds the child argv, binary first: o.Argv plus the flags the
// supervisor owns.
func Args(o event.Options) ([]string, error) {
	if len(o.Argv) == 0 {
		return nil, errors.New("claude: Options.Argv is empty")
	}
	for _, a := range o.Argv[1:] {
		for _, f := range ownedFlags {
			if a == f || strings.HasPrefix(a, f+"=") {
				return nil, fmt.Errorf("claude: %s: %w", f, event.ErrOwnedFlag)
			}
		}
	}
	args := append(slices.Clone(o.Argv),
		"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
		"--permission-prompt-tool", "stdio")
	if o.Resume {
		return append(args, "--resume", o.SessionID), nil
	}
	return append(args, "--session-id", o.SessionID), nil
}

type engine struct {
	opts event.Options

	cmd    *exec.Cmd
	stdin  io.WriteCloser
	events chan event.Event

	wmu       sync.Mutex // guards stdin writes and reqSeq
	reqSeq    int
	closeOnce sync.Once // not under wmu: a blocked write must not stall Cancel or Close
	stdinDone atomic.Bool

	smu     sync.Mutex
	session string

	done    chan struct{}
	waitErr error
}

// New returns an unstarted claude engine.
func New(opts event.Options) (event.Engine, error) {
	if _, err := Args(opts); err != nil {
		return nil, err
	}
	return &engine{
		opts:    opts,
		events:  make(chan event.Event, 1024),
		done:    make(chan struct{}),
		session: opts.SessionID,
	}, nil
}

func (e *engine) Start(ctx context.Context) error {
	args, err := Args(e.opts)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.ExtraFiles = e.opts.Inherit
	cmd.Dir = e.opts.Work
	cmd.Env = event.ChildEnv(os.Environ(), e.opts.Env)
	stdin, childIn, err := stdioPair("claude-stdin")
	if err != nil {
		return err
	}
	defer func() { _ = childIn.Close() }()
	stdout, childOut, err := stdioPair("claude-stdout")
	if err != nil {
		_ = stdin.Close()
		return err
	}
	defer func() { _ = childOut.Close() }()
	fail := func(err error) error {
		_ = stdin.Close()
		_ = stdout.Close()
		return err
	}
	cmd.Stdin, cmd.Stdout = childIn, childOut
	e.stdin = stdin
	// Cancelling ctx ends the child the way Close does: EOF on stdin, then
	// SIGKILL only once the grace runs out. ErrProcessDone keeps a clean exit
	// from being reported as the context error.
	cmd.Cancel = func() error {
		e.closeStdin()
		return os.ErrProcessDone
	}
	cmd.WaitDelay = closeGrace
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return fail(err)
	}
	if err := cmd.Start(); err != nil {
		return fail(err)
	}
	e.cmd = cmd

	var errWG sync.WaitGroup
	errWG.Add(1)
	go func() {
		defer errWG.Done()
		e.pumpStderr(stderr)
	}()
	go func() {
		e.pumpStdout(stdout)
		_ = stdout.Close()
		errWG.Wait()
		e.waitErr = cmd.Wait()
		e.closeStdin()
		close(e.done)
		exit := event.Event{Kind: event.KindExit, At: time.Now()}
		if e.waitErr != nil {
			exit.Text = e.waitErr.Error()
		}
		e.events <- exit
		close(e.events)
	}()

	return nil
}

func (e *engine) pumpStdout(r io.Reader) {
	br := bufio.NewReaderSize(r, 1<<20)
	for {
		line, err := br.ReadBytes('\n')
		if line = bytes.TrimSpace(line); len(line) > 0 {
			e.handleLine(line)
		}
		if err != nil {
			if err != io.EOF {
				e.note("stdout_error", err.Error())
			}
			return
		}
	}
}

func (e *engine) handleLine(line []byte) {
	e.log("in", line)
	if id, _, ok := UnsupportedRequest(line); ok {
		_ = e.writeFrame(map[string]any{
			"type": "control_response",
			"response": map[string]any{
				"subtype":    "error",
				"request_id": id,
				"error":      "unsupported by crew sup",
			},
		})
	}
	evs, err := Decode(line, time.Now())
	if err != nil {
		e.events <- event.Event{Kind: event.KindError, At: time.Now(), Text: "undecodable frame: " + err.Error(), IsError: true, Raw: append([]byte(nil), line...)}
		return
	}
	for _, ev := range evs {
		if ev.Kind == event.KindInit && ev.SessionID != "" {
			e.smu.Lock()
			e.session = ev.SessionID
			e.smu.Unlock()
		}
		e.events <- ev
	}
}

const stderrLineMax = 8 << 20

// pumpStderr logs every stderr line until EOF. An over-long line is clipped,
// not fatal, so a crash trace after it is still logged and the child never
// blocks on a full pipe.
func (e *engine) pumpStderr(r io.Reader) {
	br := bufio.NewReaderSize(r, 64<<10)
	for {
		line, clipped, err := readLine(br, stderrLineMax)
		if clipped {
			line += "…[clipped]"
		}
		if err == nil || line != "" {
			e.note("stderr", line)
		}
		if err != nil {
			if err != io.EOF {
				e.note("stderr_error", err.Error())
			}
			return
		}
	}
}

// readLine reads one line without its newline, keeping at most limit bytes of
// it; the rest of a longer line is read and dropped, and clipped reports that.
func readLine(br *bufio.Reader, limit int) (line string, clipped bool, err error) {
	var b []byte
	for {
		frag, err := br.ReadSlice('\n')
		if err == nil {
			frag = frag[:len(frag)-1]
		}
		keep := min(len(frag), limit-len(b))
		b = append(b, frag[:keep]...)
		clipped = clipped || keep < len(frag)
		if err != bufio.ErrBufferFull {
			return string(b), clipped, err
		}
	}
}

func (e *engine) log(dir string, frame []byte) {
	if e.opts.Frames != nil {
		e.opts.Frames.Log(dir, frame)
	}
}

// note journals a non-frame observation as a JSON string or object under dir.
func (e *engine) note(dir string, v any) {
	if b, err := json.Marshal(v); err == nil {
		e.log(dir, b)
	}
}

func (e *engine) nextID() string {
	e.wmu.Lock()
	defer e.wmu.Unlock()
	e.reqSeq++
	return fmt.Sprintf("hsup-%d", e.reqSeq)
}

func (e *engine) writeFrame(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	e.wmu.Lock()
	defer e.wmu.Unlock()
	if e.stdin == nil || e.stdinDone.Load() {
		return errors.New("claude: stdin closed")
	}
	e.log("out", b)
	_, err = e.stdin.Write(append(b, '\n'))
	return err
}

func (e *engine) Events() <-chan event.Event { return e.events }

func (e *engine) Send(text string) error {
	return e.writeFrame(map[string]any{
		"type":               "user",
		"message":            map[string]any{"role": "user", "content": text},
		"parent_tool_use_id": nil,
	})
}

func (e *engine) Interrupt() error {
	return e.writeFrame(map[string]any{
		"type":       "control_request",
		"request_id": e.nextID(),
		"request":    map[string]any{"subtype": "interrupt"},
	})
}

func (e *engine) SessionID() string {
	e.smu.Lock()
	defer e.smu.Unlock()
	return e.session
}

func (e *engine) closeStdin() {
	e.closeOnce.Do(func() {
		e.stdinDone.Store(true)
		if e.stdin != nil {
			_ = e.stdin.Close()
		}
	})
}

func (e *engine) Close() error {
	e.closeStdin()
	select {
	case <-e.done:
	case <-time.After(closeGrace):
		_ = e.Kill()
	}
	return e.Wait()
}

func (e *engine) Kill() error {
	if e.cmd == nil || e.cmd.Process == nil {
		return errors.New("claude: not started")
	}
	if err := e.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return err
	}
	return nil
}

// stdioPair returns a connected AF_UNIX stream pair: a non-blocking parent end
// and a blocking end for the child's stdin or stdout. Unlike a pipe, a socket
// cannot be reopened through /proc/<pid>/fd, so the engine's descendants can
// neither forge nor steal control frames.
func stdioPair(name string) (parent, child *os.File, err error) {
	// SOCK_CLOEXEC is Linux-only; ForkLock keeps a concurrent fork from
	// inheriting the fds before they are marked close-on-exec.
	syscall.ForkLock.RLock()
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err == nil {
		unix.CloseOnExec(fds[0])
		unix.CloseOnExec(fds[1])
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return nil, nil, err
	}
	// Non-blocking makes the parent end pollable, so closing it wakes a
	// writer blocked on a child that stopped reading.
	if err := unix.SetNonblock(fds[0], true); err != nil {
		_ = unix.Close(fds[0])
		_ = unix.Close(fds[1])
		return nil, nil, err
	}
	return os.NewFile(uintptr(fds[0]), name), os.NewFile(uintptr(fds[1]), name), nil
}

func (e *engine) Pid() int {
	if e.cmd == nil || e.cmd.Process == nil {
		return 0
	}
	return e.cmd.Process.Pid
}

func (e *engine) Wait() error {
	<-e.done
	return e.waitErr
}
