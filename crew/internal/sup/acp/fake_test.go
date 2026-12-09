package acp

import (
	"bufio"
	"encoding/json"
	"os"
)

// fake is a scripted ACP agent. It runs in a child copy of the test binary
// (TestMain, CREW_ACP_FAKE=<scenario>) and appends every frame it receives to
// CREW_ACP_FAKE_LOG, one JSON object per line.
type fake struct {
	scenario string
	out      *json.Encoder
	log      *os.File
	work     string
	prompts  int
	prompt   json.RawMessage // id of the session/prompt awaiting its result
	permID   json.RawMessage // id of the fake's own outstanding permission request
}

type fakeFrame struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
}

func fakeAgent(scenario string) {
	log, err := os.OpenFile(os.Getenv("CREW_ACP_FAKE_LOG"), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		os.Exit(2)
	}
	f := &fake{scenario: scenario, out: json.NewEncoder(os.Stdout), log: log}
	br := bufio.NewReaderSize(os.Stdin, 1<<20)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			_, _ = log.Write(line)
			var m fakeFrame
			if json.Unmarshal(line, &m) == nil {
				f.handle(m)
			}
		}
		if err != nil {
			os.Exit(0)
		}
	}
}

func (f *fake) send(v map[string]any) {
	v["jsonrpc"] = "2.0"
	_ = f.out.Encode(v)
}

func (f *fake) result(id json.RawMessage, res any) {
	f.send(map[string]any{"id": id, "result": res})
}

func (f *fake) fail(id json.RawMessage, code int, msg string) {
	f.send(map[string]any{"id": id, "error": map[string]any{"code": code, "message": msg}})
}

func (f *fake) update(u map[string]any) {
	f.send(map[string]any{"method": "session/update", "params": map[string]any{"sessionId": "s-1", "update": u}})
}

func (f *fake) endPrompt(stop string) {
	if f.prompt == nil {
		return
	}
	f.result(f.prompt, map[string]any{"stopReason": stop})
	f.prompt = nil
}

var (
	optAllowAlways  = map[string]string{"optionId": "allow-edits-session", "name": "Always", "kind": "allow_always"}
	optAllowOnce    = map[string]string{"optionId": "allow-once", "name": "Yes", "kind": "allow_once"}
	optRejectOnce   = map[string]string{"optionId": "reject-once", "name": "No", "kind": "reject_once"}
	optRejectAlways = map[string]string{"optionId": "reject-always", "name": "Never", "kind": "reject_always"}
	allOptions      = []map[string]string{optAllowAlways, optAllowOnce, optRejectOnce, optRejectAlways}
)

func xaiTool(name string) map[string]any {
	return map[string]any{"x.ai/tool": map[string]any{"name": name}}
}

func (f *fake) askPermission(id any, toolCall map[string]any, options []map[string]string) {
	raw, _ := json.Marshal(id)
	f.permID = raw
	f.send(map[string]any{"id": id, "method": "session/request_permission", "params": map[string]any{
		"sessionId": "s-1", "toolCall": toolCall, "options": options,
	}})
}

func (f *fake) writeCall(id, tool string) map[string]any {
	return map[string]any{
		"toolCallId": id, "kind": "edit", "title": "Write a.txt",
		"rawInput": map[string]any{"file_path": f.work + "/a.txt", "content": "x"},
		"_meta":    xaiTool(tool),
	}
}

func (f *fake) handle(m fakeFrame) {
	if f.scenario == "silent" {
		return
	}
	switch m.Method {
	case "initialize":
		f.initialize(m.ID)
	case "session/new":
		var p struct {
			Cwd string `json:"cwd"`
		}
		_ = json.Unmarshal(m.Params, &p)
		f.work = p.Cwd
		if f.scenario == "newerr" {
			f.fail(m.ID, -32603, "no session for you")
			return
		}
		f.result(m.ID, map[string]any{"sessionId": "s-1"})
	case "session/resume":
		var p struct {
			Cwd string `json:"cwd"`
		}
		_ = json.Unmarshal(m.Params, &p)
		f.work = p.Cwd
		f.result(m.ID, map[string]any{})
	case "session/set_config_option":
		if f.scenario == "configerr" {
			f.fail(m.ID, -32602, "Invalid params")
			return
		}
		f.result(m.ID, map[string]any{"configOptions": []any{}})
	case "session/prompt":
		f.prompts++
		f.prompt = m.ID
		if f.prompts > 1 || !f.scripted() {
			f.endPrompt("end_turn")
		}
	case "session/cancel":
		if f.scenario == "cancel" {
			// Asked while the turn is client-cancelled: the client must answer it
			// cancelled at once, with no event.
			f.askPermission(7, f.writeCall("t2", "write"), allOptions)
		}
		f.endPrompt("cancelled")
	case "":
		if string(m.ID) == string(f.permID) && f.scenario != "cancel" {
			f.permID = nil
			f.endPrompt("end_turn")
		}
	}
}

func (f *fake) initialize(id json.RawMessage) {
	switch f.scenario {
	case "basic":
		f.send(map[string]any{"method": "_x.ai/settings/update", "params": map[string]any{}})
	case "badversion":
		f.result(id, map[string]any{"protocolVersion": 2})
		return
	case "initerr":
		f.fail(id, -32603, "init failed")
		return
	}
	f.result(id, map[string]any{"protocolVersion": 1, "agentCapabilities": map[string]any{}})
}

// scripted runs the scenario's first turn and reports whether it scripted
// one; an unscripted prompt is answered end_turn.
func (f *fake) scripted() bool {
	switch f.scenario {
	case "basic":
		f.update(map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "hello "}})
		f.update(map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "world"}})
		f.update(map[string]any{
			"sessionUpdate": "tool_call", "toolCallId": "t1", "title": "run_terminal_command", "kind": "execute",
			"rawInput": map[string]any{"command": "ls"}, "_meta": xaiTool("run_terminal_command"),
		})
		f.update(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "t1", "status": "completed",
			"content": []any{map[string]any{"type": "content", "content": map[string]any{"type": "text", "text": "a.txt"}}}})
		f.endPrompt("end_turn")
	case "permission", "cancel", "queue":
		f.askPermission(0, f.writeCall("t1", "write"), allOptions)
	case "noallow":
		f.askPermission(0, f.writeCall("t1", "write"), []map[string]string{optAllowAlways, optRejectOnce, optRejectAlways})
	case "stringid":
		f.askPermission("jetski-acp-front:2", f.writeCall("t1", "write"), allOptions)
	case "kindmismatch":
		f.askPermission(0, f.writeCall("t1", "read_file"), allOptions)
	case "fallbackname":
		f.update(map[string]any{
			"sessionUpdate": "tool_call", "toolCallId": "t1", "title": "Delete", "kind": "delete",
			"rawInput": map[string]any{"file_path": f.work + "/x.txt"}, "_meta": xaiTool("Delete"),
		})
		f.askPermission(0, map[string]any{
			"toolCallId": "t1", "kind": "delete", "title": "Delete x.txt",
			"rawInput": map[string]any{"file_path": f.work + "/x.txt"},
		}, allOptions)
	default:
		return false
	}
	return true
}
