// Package acp drives an Agent Client Protocol v1 agent (newline-delimited
// JSON-RPC 2.0 on the child's stdio) as an event.Engine. A per-engine Flavor
// supplies the argv, environment, session _meta, config options and how a
// tool call names its tool.
package acp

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
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/sup/event"
)

const (
	graceWait  = 10 * time.Second
	maxPending = 8 // permission requests awaiting Respond
)

// Package vars so tests can shrink them; a test that sets one restores it with t.Cleanup.
var (
	handshake = 60 * time.Second
	maxLine   = 8 << 20 // longest accepted frame
	maxRead   = 4 << 20 // largest fs/read_text_file reply
)

// ToolCall is the part of an ACP toolCall the client reads.
type ToolCall struct {
	ID, Title, Kind, Name string // Name: agy's toolCall.name
	RawInput              json.RawMessage
	Meta                  json.RawMessage // toolCall._meta, grok's flavor reads x.ai/tool
	Locations             []string
}

// Flavor is what differs between ACP engines.
type Flavor struct {
	Name     string                                // registry name
	Args     func(event.Options) ([]string, error) // full child argv, binary first
	Env      func(environ, extra []string) []string
	Meta     map[string]any                                         // _meta on session/new and session/resume (nil: none)
	Config   func(event.Options) ([][2]string, error)               // ordered {configId, value} set_config_option pairs; nil: none
	ToolName func(ToolCall) string                                  // engine tool name, "" if none
	Input    func(tool string, raw json.RawMessage) json.RawMessage // policy input; nil: raw
}

type reply func(result json.RawMessage, err *rpcError)

type pending struct {
	id      json.RawMessage
	options []option
	read    *fsRead // set for a synthesized fs/read_text_file permission
}

// turn is the state of one open session/prompt.
type turn struct {
	// clientCancelled: the client cancelled the turn (Interrupt or an expiry
	// deny); permission requests until the prompt result are answered cancelled.
	clientCancelled bool
	done            chan struct{} // closed when the prompt result arrives
}

type engine struct {
	f      Flavor
	opts   event.Options
	root   string // Options.Work with symlinks resolved at Start
	events chan event.Event
	stop   chan struct{} // closed when the child is gone or killed
	done   chan struct{} // closed after Exit is emitted

	cmd   *exec.Cmd
	stdin io.WriteCloser

	wmu       sync.Mutex // serialises stdin writes
	closeOnce sync.Once  // not under wmu: a blocked write must not stall Cancel

	mu        sync.Mutex
	nextID    int
	calls     map[int]reply
	gone      bool               // stdout ended: no call will be answered
	perms     map[string]pending // by the raw JSON id text
	names     map[string]string  // tool name the flavor read from each announced toolCallId
	text      strings.Builder
	sessionID string
	turn      *turn // nil between turns
	queue     []string
	waitErr   error
	stopOnce  sync.Once
}

// New returns an unstarted engine for flavor f.
func New(f Flavor, o event.Options) (event.Engine, error) {
	if _, err := f.Args(o); err != nil {
		return nil, err
	}
	return &engine{
		f:      f,
		opts:   o,
		events: make(chan event.Event, 256),
		stop:   make(chan struct{}),
		done:   make(chan struct{}),
		calls:  map[int]reply{},
		perms:  map[string]pending{},
		names:  map[string]string{},
	}, nil
}

func (e *engine) Events() <-chan event.Event { return e.events }

func (e *engine) Pid() int {
	if e.cmd == nil || e.cmd.Process == nil {
		return 0
	}
	return e.cmd.Process.Pid
}

// Start spawns the child and returns once initialize, the session call and
// the config options are answered; on any failure the child is killed.
func (e *engine) Start(ctx context.Context) error {
	args, err := e.f.Args(e.opts)
	if err != nil {
		return err
	}
	if e.root, err = filepath.EvalSymlinks(e.opts.Work); err != nil {
		return fmt.Errorf("acp: worktree: %w", err)
	}
	e.cmd = exec.CommandContext(ctx, args[0], args[1:]...)
	e.cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	e.cmd.Dir = e.opts.Work
	e.cmd.ExtraFiles = e.opts.Inherit
	e.cmd.Env = e.f.Env(os.Environ(), e.opts.Env)
	stdin, childIn, err := stdioPair("acp-stdin")
	if err != nil {
		return err
	}
	defer func() { _ = childIn.Close() }()
	stdout, childOut, err := stdioPair("acp-stdout")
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
	// grace runs out. ErrProcessDone keeps Wait from reporting the
	// cancellation as an error when the child exits cleanly on EOF.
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
	limit := maxLine
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); e.readStdout(stdout, limit); _ = stdout.Close() }()
	go func() { defer wg.Done(); e.readStderr(stderr) }()
	go func() {
		wg.Wait()
		err := e.cmd.Wait()
		e.closeStdin()
		e.mu.Lock()
		e.waitErr = err
		e.mu.Unlock()
		x := event.Event{Kind: event.KindExit, IsError: err != nil}
		if err != nil {
			x.Text = err.Error()
		}
		e.emit(x)
		e.shutdown()
		close(e.events)
		close(e.done)
	}()
	if err := e.handshake(ctx); err != nil {
		_ = e.Kill()
		return err
	}
	return nil
}

func (e *engine) handshake(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, handshake)
	defer cancel()
	res, err := e.call(ctx, "initialize", map[string]any{
		"protocolVersion": 1,
		"clientCapabilities": map[string]any{
			"fs":       map[string]bool{"readTextFile": false, "writeTextFile": false},
			"terminal": false,
		},
	})
	if err != nil {
		return fmt.Errorf("acp: initialize: %w", err)
	}
	var init struct {
		ProtocolVersion int `json:"protocolVersion"`
	}
	if err := json.Unmarshal(res, &init); err != nil || init.ProtocolVersion != 1 {
		return fmt.Errorf("acp: initialize: protocolVersion in %s is not 1", res)
	}

	sid := e.opts.SessionID
	params := map[string]any{"cwd": e.opts.Work, "mcpServers": []any{}}
	if e.f.Meta != nil {
		params["_meta"] = e.f.Meta
	}
	if e.opts.Resume {
		// The result may omit sessionId (grok); the requested id stands.
		params["sessionId"] = sid
		if _, err := e.call(ctx, "session/resume", params); err != nil {
			return fmt.Errorf("acp: session/resume: %w", err)
		}
	} else {
		res, err := e.call(ctx, "session/new", params)
		if err != nil {
			return fmt.Errorf("acp: session/new: %w", err)
		}
		var sn struct {
			SessionID string `json:"sessionId"`
		}
		if err := json.Unmarshal(res, &sn); err != nil || sn.SessionID == "" {
			return fmt.Errorf("acp: session/new result has no sessionId: %s", res)
		}
		sid = sn.SessionID
	}
	e.mu.Lock()
	e.sessionID = sid
	e.mu.Unlock()

	if e.f.Config != nil {
		pairs, err := e.f.Config(e.opts)
		if err != nil {
			return err
		}
		for _, kv := range pairs {
			p := map[string]any{"sessionId": sid, "configId": kv[0], "value": kv[1]}
			if _, err := e.call(ctx, "session/set_config_option", p); err != nil {
				return fmt.Errorf("acp: set %s=%s: %w", kv[0], kv[1], err)
			}
		}
	}
	e.emit(event.Event{Kind: event.KindInit, SessionID: sid})
	return nil
}

func (e *engine) closeStdin() {
	e.closeOnce.Do(func() { _ = e.stdin.Close() })
}

func (e *engine) shutdown() { e.stopOnce.Do(func() { close(e.stop) }) }

func (e *engine) emit(ev event.Event) {
	if ev.At.IsZero() {
		ev.At = time.Now()
	}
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

// readStdout handles every frame until EOF. A line over limit is dropped
// without buffering it whole, and reading goes on.
func (e *engine) readStdout(r io.Reader, limit int) {
	br := bufio.NewReaderSize(r, 64<<10)
	for {
		line, over, err := readLine(br, limit)
		switch {
		case over:
			e.note(map[string]string{"dropped": fmt.Sprintf("frame over %d bytes", limit)})
		case len(bytes.TrimSpace(line)) > 0:
			e.handleLine(line)
		}
		if err != nil {
			if err != io.EOF {
				e.note(map[string]string{"stdout_error": err.Error()})
			}
			e.failCalls()
			return
		}
	}
}

const stderrLineMax = 4 << 20

// readStderr notes every stderr line until EOF. An over-long line is clipped,
// not fatal, so the child never blocks on a full pipe.
func (e *engine) readStderr(r io.Reader) {
	br := bufio.NewReaderSize(r, 64<<10)
	for {
		line, clipped, err := readLine(br, stderrLineMax)
		s := string(line)
		if clipped {
			s += "…[clipped]"
		}
		if err == nil || s != "" {
			e.note(map[string]string{"stderr": s})
		}
		if err != nil {
			if err != io.EOF {
				e.note(map[string]string{"stderr_error": err.Error()})
			}
			return
		}
	}
}

// failCalls unblocks every outstanding call once the child's stdout ends.
func (e *engine) failCalls() {
	e.mu.Lock()
	e.gone = true
	calls := e.calls
	e.calls = map[int]reply{}
	e.mu.Unlock()
	for _, cb := range calls {
		cb(nil, &rpcError{Code: codeServer, Message: "agent exited"})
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

// handleLine dispatches one frame. Undecodable frames are noted and skipped.
func (e *engine) handleLine(line []byte) {
	if e.opts.Frames != nil {
		e.opts.Frames.Log("in", json.RawMessage(line))
	}
	m, err := decodeFrame(line)
	if err != nil {
		e.note(map[string]string{"undecodable": err.Error()})
		return
	}
	switch {
	case m.Method == "":
		e.handleResponse(m)
	case len(m.ID) > 0:
		e.serve(m, line)
	case m.Method == "session/update":
		e.handleUpdate(m.Params, line)
	}
}

// serve answers an agent-to-client request. Methods the client does not
// implement get -32601.
func (e *engine) serve(m frame, raw []byte) {
	switch m.Method {
	case "session/request_permission":
		e.permission(m, raw)
	case "fs/read_text_file":
		e.readFile(m, raw)
	default:
		_ = e.replyError(m.ID, codeMethodNotFound, "method not found")
	}
}

func (e *engine) handleResponse(m frame) {
	id, err := strconv.Atoi(string(m.ID))
	if err != nil {
		return
	}
	e.mu.Lock()
	cb := e.calls[id]
	delete(e.calls, id)
	e.mu.Unlock()
	if cb != nil {
		cb(m.Result, m.Error)
	}
}

// flushText emits the coalesced assistant text, if any.
func (e *engine) flushText() {
	e.mu.Lock()
	t := e.text.String()
	e.text.Reset()
	e.mu.Unlock()
	if t != "" {
		e.emit(event.Event{Kind: event.KindText, Text: t})
	}
}

func (e *engine) handleUpdate(params json.RawMessage, raw []byte) {
	var p struct {
		Update json.RawMessage `json:"update"`
	}
	if json.Unmarshal(params, &p) != nil {
		return
	}
	var head struct {
		SessionUpdate string          `json:"sessionUpdate"`
		Content       json.RawMessage `json:"content"` // an object for message chunks, an array for tool updates
	}
	if json.Unmarshal(p.Update, &head) != nil {
		return
	}
	switch head.SessionUpdate {
	case "agent_message_chunk":
		var c struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(head.Content, &c) == nil && c.Type == "text" {
			e.mu.Lock()
			e.text.WriteString(c.Text)
			e.mu.Unlock()
		}
	case "tool_call", "tool_call_update":
		var w toolCallWire
		if json.Unmarshal(p.Update, &w) != nil {
			return
		}
		name := e.announce(w.toolCall(), raw)
		if w.Status == "completed" || w.Status == "failed" {
			e.emit(event.Event{
				Kind: event.KindToolResult, Tool: name, ToolUseID: w.ToolCallID,
				Text: w.resultText(), IsError: w.Status == "failed", Raw: raw,
			})
		}
	}
}

// announce emits KindToolStart the first time a tool call id is seen and
// returns the tool name recorded for it.
func (e *engine) announce(tc ToolCall, raw []byte) string {
	name := e.f.ToolName(tc)
	e.mu.Lock()
	prev, seen := e.names[tc.ID]
	if !seen || prev == "" {
		e.names[tc.ID] = name
	} else {
		name = prev
	}
	e.mu.Unlock()
	if !seen {
		e.flushText()
		e.emit(event.Event{Kind: event.KindToolStart, Tool: name, ToolUseID: tc.ID, Detail: detail(tc), Raw: raw})
	}
	return name
}

func (e *engine) permission(m frame, raw []byte) {
	var p struct {
		SessionID string       `json:"sessionId"`
		ToolCall  toolCallWire `json:"toolCall"`
		Options   []option     `json:"options"`
	}
	if err := json.Unmarshal(m.Params, &p); err != nil {
		_ = e.replyError(m.ID, codeInvalidParams, "invalid params")
		return
	}
	if !e.ownSession(m.ID, p.SessionID) {
		return
	}
	tc := p.ToolCall.toolCall()
	tool := e.f.ToolName(tc)
	if tool == "" {
		e.mu.Lock()
		tool = e.names[tc.ID]
		e.mu.Unlock()
	}
	if !e.admit(pending{id: m.ID, options: p.Options}) {
		return
	}
	if !kindAgrees(e.f.Name, tool, tc.Kind) {
		tool = ""
	}
	input := tc.RawInput
	if e.f.Input != nil {
		input = e.f.Input(tool, input)
	}
	d := detail(tc)
	for _, o := range p.Options {
		d.Options = append(d.Options, o.Name)
	}
	e.flushText()
	e.emit(event.Event{
		Kind: event.KindPermission, Tool: tool, ToolUseID: tc.ID, Detail: d,
		Req: &event.Request{ID: string(m.ID), Engine: e.f.Name, Class: event.ClassPermission, Detail: d, Tool: tool, Input: input},
		Raw: raw,
	})
}

// readFile serves an fs/read_text_file the agent sends although the client
// advertised none: a regular file inside the worktree is judged like a read
// tool's permission and read on an allow; anything else is refused unread.
func (e *engine) readFile(m frame, raw []byte) {
	var p struct {
		SessionID string `json:"sessionId"`
		Path      string `json:"path"`
		Line      int    `json:"line"`
		Limit     int    `json:"limit"`
	}
	if err := json.Unmarshal(m.Params, &p); err != nil {
		_ = e.replyError(m.ID, codeInvalidParams, "invalid params")
		return
	}
	if !e.ownSession(m.ID, p.SessionID) {
		return
	}
	r, err := contain(e.root, p.Path)
	if err != nil {
		e.note(map[string]string{"fs_read_refused": err.Error()})
		_ = e.replyError(m.ID, codeInvalidParams, "refused: "+err.Error())
		return
	}
	r.line, r.limit = p.Line, p.Limit
	if !e.admit(pending{id: m.ID, read: r}) {
		return
	}
	input, _ := json.Marshal(map[string]string{"path": r.path})
	d := event.Detail{Kind: "read", Path: r.path}
	e.flushText()
	e.emit(event.Event{
		Kind: event.KindPermission, Tool: readTool, Detail: d,
		Req: &event.Request{ID: string(m.ID), Engine: e.f.Name, Class: event.ClassPermission, Detail: d, Tool: readTool, Input: input},
		Raw: raw,
	})
}

// ownSession answers a request for any session but the client's with an
// error, so it never reaches policy.
func (e *engine) ownSession(id json.RawMessage, sid string) bool {
	if sid == e.SessionID() {
		return true
	}
	_ = e.replyError(id, codeInvalidParams, "unknown session")
	return false
}

// admit records p as pending, or answers it at once: cancelled while the
// turn is client-cancelled or maxPending requests already wait, an error
// when its id is already pending.
func (e *engine) admit(p pending) bool {
	id := string(p.id)
	e.mu.Lock()
	_, dup := e.perms[id]
	switch {
	case e.turn != nil && e.turn.clientCancelled, len(e.perms) >= maxPending:
		e.mu.Unlock()
		_ = e.answerCancelled(p)
		return false
	case dup:
		e.mu.Unlock()
		_ = e.replyError(p.id, codeServer, "request id already pending")
		return false
	}
	e.perms[id] = p
	e.mu.Unlock()
	return true
}

// answerCancelled answers a request the client will not judge: a permission
// with the cancelled outcome, a read with an error.
func (e *engine) answerCancelled(p pending) error {
	if p.read != nil {
		return e.replyError(p.id, codeServer, "cancelled by crew sup")
	}
	return e.reply(p.id, map[string]any{"outcome": outcomeCancelled})
}

// answerRead serves a contained read on an allow verdict.
func (e *engine) answerRead(p pending, v event.Verdict) error {
	if v != "allow_once" && v != "allow_session" {
		return e.replyError(p.id, codeServer, "denied by crew sup")
	}
	s, err := p.read.read(maxRead)
	if err != nil {
		return e.replyError(p.id, codeServer, err.Error())
	}
	return e.reply(p.id, map[string]string{"content": s})
}

// expiry reports a deny reason the supervisor gives when it expires requests
// before an interrupt, a pause or shutdown: the client cancelled the turn.
func expiry(reason string) bool {
	switch reason {
	case event.ReasonInterrupted, event.ReasonPaused, event.ReasonStopping:
		return true
	}
	return false
}

// Respond answers a pending permission request. A request that is no longer
// pending (answered, or cancelled by Interrupt) writes nothing.
func (e *engine) Respond(r *event.Request, d event.Decision) error {
	e.mu.Lock()
	p, ok := e.perms[r.ID]
	if !ok {
		e.mu.Unlock()
		return nil
	}
	delete(e.perms, r.ID)
	expired := d.Verdict == "deny" && expiry(d.Reason)
	if expired && e.turn != nil {
		e.turn.clientCancelled = true
	}
	e.mu.Unlock()
	switch {
	case p.read != nil:
		return e.answerRead(p, d.Verdict)
	case expired:
		return e.answerCancelled(p)
	}
	outcome, _ := selectOption(p.options, d.Verdict)
	return e.reply(p.id, map[string]any{"outcome": outcome})
}

func (e *engine) Send(text string) error {
	e.mu.Lock()
	if e.sessionID == "" {
		e.mu.Unlock()
		return errors.New("acp: no session")
	}
	if e.turn != nil {
		e.queue = append(e.queue, text)
		e.mu.Unlock()
		e.note(map[string]string{"send": "mid-turn: queued as the next session/prompt"})
		return nil
	}
	e.turn = &turn{done: make(chan struct{})}
	e.mu.Unlock()
	return e.startPrompt(text)
}

func (e *engine) startPrompt(text string) error {
	e.emit(event.Event{Kind: event.KindTurnStart})
	err := e.request("session/prompt", map[string]any{
		"sessionId": e.SessionID(),
		"prompt":    []map[string]string{{"type": "text", "text": text}},
	}, e.promptDone)
	if err != nil {
		e.promptDone(nil, &rpcError{Code: codeServer, Message: err.Error()})
	}
	return err
}

// promptDone ends the open turn and starts the next queued prompt, if any.
func (e *engine) promptDone(res json.RawMessage, rerr *rpcError) {
	e.flushText()
	end := event.Event{Kind: event.KindTurnEnd, Raw: res}
	if rerr != nil {
		end.IsError, end.Text = true, rerr.Message
	} else {
		var r struct {
			StopReason string `json:"stopReason"`
		}
		_ = json.Unmarshal(res, &r)
		end.Text = r.StopReason
	}
	e.mu.Lock()
	t := e.turn
	e.perms = map[string]pending{}
	var next string
	queued := len(e.queue) > 0
	if queued {
		next, e.queue = e.queue[0], e.queue[1:]
		e.turn = &turn{done: make(chan struct{})}
	} else {
		e.turn = nil
	}
	e.mu.Unlock()
	close(t.done)
	e.emit(end)
	if queued {
		_ = e.startPrompt(next)
	}
}

// Interrupt cancels the open turn: session/cancel, then every pending
// permission request answered cancelled, as ACP requires.
func (e *engine) Interrupt() error {
	e.mu.Lock()
	if e.turn == nil {
		e.mu.Unlock()
		return nil
	}
	e.turn.clientCancelled = true
	pend := e.perms
	e.perms = map[string]pending{}
	sid := e.sessionID
	e.mu.Unlock()
	err := e.write(map[string]any{"jsonrpc": "2.0", "method": "session/cancel", "params": map[string]string{"sessionId": sid}})
	for _, p := range pend {
		_ = e.answerCancelled(p)
	}
	return err
}

func (e *engine) SessionID() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.sessionID != "" {
		return e.sessionID
	}
	return e.opts.SessionID
}

// request sends a JSON-RPC request; cb runs on the read goroutine.
func (e *engine) request(method string, params any, cb reply) error {
	e.mu.Lock()
	if e.gone {
		e.mu.Unlock()
		return errors.New("acp: agent exited")
	}
	e.nextID++
	id := e.nextID
	e.calls[id] = cb
	e.mu.Unlock()
	err := e.write(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if err != nil {
		e.mu.Lock()
		_, mine := e.calls[id]
		delete(e.calls, id)
		e.mu.Unlock()
		if !mine {
			// failCalls already ran cb; reporting err too would end the call twice.
			return nil
		}
	}
	return err
}

// call is a blocking request.
func (e *engine) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	type answer struct {
		res json.RawMessage
		err *rpcError
	}
	ch := make(chan answer, 1)
	if err := e.request(method, params, func(r json.RawMessage, err *rpcError) { ch <- answer{r, err} }); err != nil {
		return nil, err
	}
	select {
	case a := <-ch:
		if a.err != nil {
			return nil, a.err
		}
		return a.res, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (e *engine) reply(id json.RawMessage, result any) error {
	return e.write(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

func (e *engine) replyError(id json.RawMessage, code int, msg string) error {
	return e.write(map[string]any{"jsonrpc": "2.0", "id": id, "error": rpcError{Code: code, Message: msg}})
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

// Close cancels an open turn and waits up to the grace for its end, then
// closes stdin and waits for the child, killing it on timeout.
func (e *engine) Close() error {
	e.mu.Lock()
	e.queue = nil
	t := e.turn
	e.mu.Unlock()
	if t != nil {
		_ = e.Interrupt()
		select {
		case <-t.done:
		case <-e.done:
		case <-time.After(graceWait):
		}
	}
	e.closeStdin()
	select {
	case <-e.done:
	case <-time.After(graceWait):
		_ = e.Kill()
	}
	return e.Wait()
}

func (e *engine) Kill() error {
	e.shutdown()
	if e.cmd == nil || e.cmd.Process == nil {
		return nil
	}
	if err := e.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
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
