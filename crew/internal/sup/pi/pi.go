// Package pi drives `pi --mode rpc` as an event.Engine. Permission gating
// comes from a gate extension that turns tool calls into extension_ui_request
// select prompts that Respond answers.
package pi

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
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/noamsto/dispatcher/crew/internal/sup/event"
)

const graceWait = 10 * time.Second

const (
	verdictAllowOnce = event.Verdict("allow_once")
	verdictDeny      = event.Verdict("deny")
)

// ownedFlags are set by Args; an Argv that already carries one is refused.
var ownedFlags = []string{"--mode", "--session-id", "--session", "--continue", "-c", "--resume", "-r"}

// Args builds the child argv, binary first: o.Argv plus the flags the
// supervisor owns. The gate goes last so no later tool_call handler can mutate
// event.input after the gate approved it.
func Args(o event.Options) ([]string, error) {
	if len(o.Argv) == 0 {
		return nil, errors.New("pi: Options.Argv is empty")
	}
	for _, a := range o.Argv[1:] {
		for _, f := range ownedFlags {
			if a == f || strings.HasPrefix(a, f+"=") {
				return nil, fmt.Errorf("pi: %s: %w", f, event.ErrOwnedFlag)
			}
		}
	}
	args := append(slices.Clone(o.Argv), "--mode", "rpc", "--session-id", o.SessionID)
	if o.GatePath != "" {
		args = append(args, "-e", o.GatePath)
	}
	return args, nil
}

type engine struct {
	opts   event.Options
	events chan event.Event
	stop   chan struct{} // closed when the child is gone or killed
	done   chan struct{} // closed after Exit is emitted

	cmd   *exec.Cmd
	stdin io.WriteCloser

	wmu       sync.Mutex // serialises stdin writes
	closeOnce sync.Once  // not under wmu: a blocked write must not stall Cancel

	mu         sync.Mutex
	dec        decoder
	streaming  bool
	bashActive int
	sessionID  string
	denyReason string
	waitErr    error
	stopOnce   sync.Once
	launched   bool // the waiter goroutine owns done and events
}

// New returns an unstarted pi engine.
func New(o event.Options) (event.Engine, error) {
	if _, err := Args(o); err != nil {
		return nil, err
	}
	return &engine{
		opts:   o,
		events: make(chan event.Event, 256),
		stop:   make(chan struct{}),
		done:   make(chan struct{}),
	}, nil
}

func (e *engine) Events() <-chan event.Event { return e.events }

func (e *engine) Pid() int {
	if e.cmd == nil || e.cmd.Process == nil {
		return 0
	}
	return e.cmd.Process.Pid
}

func (e *engine) Start(ctx context.Context) error {
	err := e.start(ctx)
	if err != nil && !e.launched {
		// No waiter goroutine will close these, so Wait and Events would
		// block forever.
		e.mu.Lock()
		e.waitErr = err
		e.mu.Unlock()
		e.shutdown()
		close(e.events)
		close(e.done)
	}
	return err
}

func (e *engine) start(ctx context.Context) error {
	args, err := Args(e.opts)
	if err != nil {
		return err
	}
	e.cmd = exec.CommandContext(ctx, args[0], args[1:]...)
	e.cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	e.cmd.Dir = e.opts.Work
	e.cmd.ExtraFiles = e.opts.Inherit
	e.cmd.Env = event.ChildEnv(os.Environ(), e.opts.Env)
	stdin, childIn, err := stdioPair("pi-stdin")
	if err != nil {
		return err
	}
	defer func() { _ = childIn.Close() }()
	stdout, childOut, err := stdioPair("pi-stdout")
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
	e.cmd.Stdin, e.cmd.Stdout = childIn, childOut
	// Cancelling ctx ends the child with EOF on stdin, then SIGKILL once the
	// grace runs out. No abort frame: a write could block and stall the kill.
	// ErrProcessDone keeps Wait from reporting the cancellation as an error
	// when the child exits cleanly on EOF.
	e.cmd.Cancel = func() error {
		e.closeStdin()
		return os.ErrProcessDone
	}
	e.cmd.WaitDelay = graceWait
	stderr, err := e.cmd.StderrPipe()
	if err != nil {
		return fail(err)
	}
	e.stdin = stdin
	if err := e.cmd.Start(); err != nil {
		return fail(err)
	}
	e.launched = true
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); e.readStdout(stdout); _ = stdout.Close() }()
	go func() { defer wg.Done(); e.readStderr(stderr) }()
	go func() {
		wg.Wait()
		err := e.cmd.Wait()
		e.closeStdin()
		e.mu.Lock()
		e.waitErr = err
		e.mu.Unlock()
		x := event.Event{Kind: event.KindExit, At: time.Now(), IsError: err != nil}
		if err != nil {
			x.Text = err.Error()
		}
		e.emit(x)
		e.shutdown()
		close(e.events)
		close(e.done)
	}()
	return e.write(map[string]any{"type": "get_state"})
}

func (e *engine) closeStdin() {
	e.closeOnce.Do(func() { _ = e.stdin.Close() })
}

func (e *engine) shutdown() { e.stopOnce.Do(func() { close(e.stop) }) }

func (e *engine) emit(ev event.Event) {
	select {
	case e.events <- ev:
	case <-e.stop:
		// Consumer is gone and the child is dead or killed; drop.
		select {
		case e.events <- ev:
		default:
		}
	}
}

func (e *engine) readStdout(r io.Reader) {
	br := bufio.NewReaderSize(r, 64<<10)
	for {
		line, err := br.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			e.handle(bytes.TrimRight(line, "\n"))
		}
		if err != nil {
			return
		}
	}
}

const stderrLineMax = 4 << 20

// readStderr notes every stderr line until EOF. An over-long line is clipped,
// not fatal, so a crash trace after it is still noted and the child never
// blocks on a full pipe.
func (e *engine) readStderr(r io.Reader) {
	br := bufio.NewReaderSize(r, 64<<10)
	for {
		line, clipped, err := readLine(br, stderrLineMax)
		if clipped {
			line += "…[clipped]"
		}
		if err == nil || line != "" {
			e.note(map[string]string{"stderr": line})
		}
		if err != nil {
			if err != io.EOF {
				e.note(map[string]string{"stderr_error": err.Error()})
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

func (e *engine) note(v map[string]string) {
	if e.opts.Frames == nil {
		return
	}
	if b, err := json.Marshal(v); err == nil {
		e.opts.Frames.Log("note", b)
	}
}

func (e *engine) handle(line []byte) {
	if e.opts.Frames != nil {
		e.opts.Frames.Log("in", json.RawMessage(line))
	}
	e.mu.Lock()
	eff := e.dec.decode(line, time.Now())
	if eff.streaming != nil {
		e.streaming = *eff.streaming
	}
	if eff.sessionID != "" {
		e.sessionID = eff.sessionID
	}
	switch {
	case eff.toolStart == "bash":
		e.bashActive++
	case eff.toolEnd && e.bashActive > 0:
		e.bashActive--
	}
	reason := e.denyReason
	if eff.denyAsk != "" {
		e.denyReason = ""
	}
	e.mu.Unlock()

	if eff.denyAsk != "" {
		e.note(map[string]string{"sup": "deny-reason answered internally", "reason": reason})
		_ = e.write(uiResponse(eff.denyAsk, map[string]any{"value": reason}))
	}
	if eff.cancel != "" {
		_ = e.write(uiResponse(eff.cancel, map[string]any{"cancelled": true}))
	}
	if eff.settled {
		_ = e.write(map[string]any{"type": "get_state"})
	}
	for _, ev := range eff.events {
		e.emit(ev)
	}
}

func uiResponse(id string, fields map[string]any) map[string]any {
	m := map[string]any{"type": "extension_ui_response", "id": id}
	for k, v := range fields {
		m[k] = v
	}
	return m
}

func (e *engine) write(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if e.opts.Frames != nil {
		e.opts.Frames.Log("out", b)
	}
	e.wmu.Lock()
	defer e.wmu.Unlock()
	_, err = e.stdin.Write(append(b, '\n'))
	return err
}

func (e *engine) Send(text string) error {
	e.mu.Lock()
	streaming := e.streaming
	e.mu.Unlock()
	if streaming {
		return e.write(map[string]any{"type": "steer", "message": text})
	}
	return e.write(map[string]any{"type": "prompt", "message": text})
}

func (e *engine) Interrupt() error {
	e.mu.Lock()
	bash := e.bashActive > 0
	e.mu.Unlock()
	if bash {
		if err := e.write(map[string]any{"type": "abort_bash"}); err != nil {
			return err
		}
	}
	return e.write(map[string]any{"type": "abort"})
}

func (e *engine) Respond(r *event.Request, d event.Decision) error {
	if d.Verdict == verdictDeny {
		e.mu.Lock()
		e.denyReason = d.Reason
		e.mu.Unlock()
	}
	return e.write(uiResponse(r.ID, responseFields(r, d)))
}

// responseFields maps a decision onto the extension_ui_response payload.
func responseFields(r *event.Request, d event.Decision) map[string]any {
	switch r.Class {
	case event.ClassPlan:
		// An answer on a plan never approves it.
		return map[string]any{"value": planOption(r.Detail.Options, d.Verdict == verdictAllowOnce)}
	case event.ClassQuestion:
		if v := answerValue(d); v != "" {
			return map[string]any{"value": v}
		}
		return map[string]any{"cancelled": true}
	case event.ClassPermission:
		switch d.Verdict {
		case "allow_once", "allow_session":
			return map[string]any{"value": "allow"}
		case "deny":
			return map[string]any{"value": "deny"}
		}
	}
	return map[string]any{"cancelled": true}
}

// answerValue is the single chosen option of an answer decision.
func answerValue(d event.Decision) string {
	if d.Answers == nil {
		return ""
	}
	if v, ok := d.Answers["answer"]; ok {
		return v
	}
	for _, v := range d.Answers {
		return v
	}
	return ""
}

func planOption(opts []string, approve bool) string {
	prefix := "Stay"
	if approve {
		prefix = "Execute"
	}
	for _, o := range opts {
		if strings.HasPrefix(o, prefix) {
			return o
		}
	}
	return ""
}

func (e *engine) SessionID() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.sessionID != "" {
		return e.sessionID
	}
	return e.opts.SessionID
}

func (e *engine) Close() error {
	e.mu.Lock()
	streaming := e.streaming
	e.mu.Unlock()
	if streaming {
		_ = e.write(map[string]any{"type": "abort"})
		e.waitFor(func() bool {
			e.mu.Lock()
			defer e.mu.Unlock()
			return !e.streaming
		}, graceWait)
	}
	e.closeStdin()
	select {
	case <-e.done:
	case <-time.After(graceWait):
		_ = e.Kill()
	}
	return e.Wait()
}

func (e *engine) waitFor(cond func() bool, d time.Duration) {
	deadline := time.Now().Add(d)
	for !cond() && time.Now().Before(deadline) {
		select {
		case <-e.done:
			return
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func (e *engine) Kill() error {
	e.shutdown()
	if e.cmd == nil || e.cmd.Process == nil {
		return nil
	}
	// Once the waiter finished, the leader is reaped and its pid may belong
	// to an unrelated group.
	select {
	case <-e.done:
		return nil
	default:
	}
	// Setsid made the child its own group leader: signal the group so tool
	// subprocesses die with it.
	if err := syscall.Kill(-e.cmd.Process.Pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}

func (e *engine) Wait() error {
	<-e.done
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.waitErr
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
