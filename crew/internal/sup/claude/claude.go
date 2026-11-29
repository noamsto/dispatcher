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
	"syscall"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/sup/event"
)

const closeGrace = 10 * time.Second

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

	wmu       sync.Mutex // guards stdin writes and closeOnce state
	stdinDone bool
	reqSeq    int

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
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	e.stdin = stdin
	// Cancelling ctx ends the child the way Close does: EOF on stdin, then
	// SIGKILL only once the grace runs out. ErrProcessDone keeps a clean exit
	// from being reported as the context error.
	cmd.Cancel = func() error {
		e.closeStdin()
		return os.ErrProcessDone
	}
	cmd.WaitDelay = closeGrace
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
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
		errWG.Wait()
		e.waitErr = cmd.Wait()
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

func (e *engine) pumpStderr(r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 8<<20)
	for sc.Scan() {
		e.note("stderr", sc.Text())
	}
	if err := sc.Err(); err != nil {
		e.note("stderr_error", err.Error())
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
	if e.stdin == nil || e.stdinDone {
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
	e.wmu.Lock()
	defer e.wmu.Unlock()
	if e.stdin != nil && !e.stdinDone {
		e.stdinDone = true
		_ = e.stdin.Close()
	}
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
	return e.cmd.Process.Kill()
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
