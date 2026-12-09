package acp

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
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
	permID   json.RawMessage // id of the fake's own outstanding request
	answered int             // over-cap flood requests the client answered
	asked    int             // permission requests asked in this turn
	lastReq  int             // id of the last permission request asked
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

// request sends an agent-to-client request; its answer ends the turn.
func (f *fake) request(id any, method string, params map[string]any) {
	raw, _ := json.Marshal(id)
	f.permID = raw
	f.send(map[string]any{"id": id, "method": method, "params": params})
}

func (f *fake) askPermission(id any, toolCall map[string]any, options []map[string]string) {
	f.request(id, "session/request_permission", map[string]any{
		"sessionId": "s-1", "toolCall": toolCall, "options": options,
	})
}

// floodN permission requests are sent back to back in the flood scenario.
const floodN = 12

// rejectContinueAsks is how many permission requests a rejectcontinue turn
// asks before it ends end_turn.
const rejectContinueAsks = 5

// denyTurn asks one permission request at every prompt in the deny
// scenarios and reports whether the scenario is one.
func (f *fake) denyTurn() bool {
	switch f.scenario {
	case "rejectcancel", "rejectcontinue", "rejecterror", "allowdeny":
		f.ask(allOptions)
	case "noreject":
		f.ask([]map[string]string{optAllowAlways, optAllowOnce, optRejectAlways})
	default:
		return false
	}
	return true
}

func (f *fake) ask(options []map[string]string) {
	f.lastReq++
	f.asked++
	f.askPermission(f.lastReq, f.writeCall(fmt.Sprintf("t%d", f.lastReq), "write"), options)
}

// denyAnswer plays the engine's reaction to the client's answer: an allow
// ends the turn; a reject (or cancelled) ends it cancelled (grok), with a
// JSON-RPC error, or fails only the call and asks again (agy). An allowdeny
// turn asks twice whatever the answer, then ends end_turn.
func (f *fake) denyAnswer(m fakeFrame) {
	if string(m.ID) != string(f.permID) || f.prompt == nil {
		return
	}
	allowed := strings.Contains(string(m.Result), `"`+optAllowOnce["optionId"]+`"`)
	switch {
	case f.scenario == "rejectcontinue" && f.asked < rejectContinueAsks,
		f.scenario == "allowdeny" && f.asked < 2:
		f.ask(allOptions)
	case allowed || f.scenario == "rejectcontinue" || f.scenario == "allowdeny":
		f.endPrompt("end_turn")
	case f.scenario == "rejecterror":
		f.fail(f.prompt, -32603, "permission rejected")
		f.prompt = nil
	default:
		f.endPrompt("cancelled")
	}
}

// answer handles the client's answer to one of the fake's requests.
func (f *fake) answer(m fakeFrame) {
	id := m.ID
	switch {
	case f.scenario == "rejectcancel", f.scenario == "rejectcontinue", f.scenario == "rejecterror", f.scenario == "noreject", f.scenario == "allowdeny":
		f.denyAnswer(m)
	case f.scenario == "cancel":
	case f.scenario == "flood":
		// The turn ends once every over-cap request is answered, which the
		// client must do without waiting for a verdict.
		if n, err := strconv.Atoi(string(id)); err == nil && n > maxPending {
			f.answered++
			if f.answered == floodN-maxPending {
				f.endPrompt("end_turn")
			}
		}
	case string(id) == string(f.permID):
		f.permID = nil
		f.endPrompt("end_turn")
	}
}

// malformedLines are frames a hostile agent writes; the client skips each.
var malformedLines = []string{
	`not json`,
	`{"jsonrpc":"1.0","id":1,"result":{}}`,
	`{"jsonrpc":"2.0","id":{},"method":"session/request_permission","params":{}}`,
	`{"jsonrpc":"2.0","id":[1],"result":{}}`,
	`{"jsonrpc":"2.0","id":999,"result":{}}`,
	overLongChunk(),
}

// overLongChunk is a valid agent_message_chunk one byte over 1 MiB, so its
// text must never surface.
func overLongChunk() string {
	head := `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s-1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"`
	tail := `"}}}}`
	return head + strings.Repeat("a", 1<<20+1-len(head)-len(tail)) + tail
}

// fsRead asks to read the path the test put in CREW_ACP_FAKE_PATH.
func (f *fake) fsRead() {
	p := map[string]any{"sessionId": "s-1", "path": os.Getenv("CREW_ACP_FAKE_PATH")}
	if f.scenario == "fsread-ok" {
		p["line"], p["limit"] = 2, 1
	}
	f.request(5, "fs/read_text_file", p)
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
		if f.scenario == "early" {
			// Asked before the client knows its session: an empty and a
			// missing sessionId.
			f.send(map[string]any{"id": 3, "method": "session/request_permission", "params": map[string]any{
				"sessionId": "", "toolCall": f.writeCall("t3", "write"), "options": allOptions,
			}})
			f.send(map[string]any{"id": 4, "method": "session/request_permission", "params": map[string]any{
				"toolCall": f.writeCall("t4", "write"), "options": allOptions,
			}})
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
		f.asked = 0
		if f.denyTurn() {
			return
		}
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
		f.answer(m)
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
	case "fswrite":
		f.request(5, "fs/write_text_file", map[string]any{"sessionId": "s-1", "path": f.work + "/w.txt", "content": "x"})
	case "terminal":
		f.request(5, "terminal/create", map[string]any{"sessionId": "s-1", "command": "ls"})
	case "unknown":
		f.send(map[string]any{"method": "foo/baz", "params": map[string]any{}})
		f.request(5, "foo/bar", map[string]any{})
	case "foreign":
		f.request(0, "session/request_permission", map[string]any{
			"sessionId": "other", "toolCall": f.writeCall("t1", "write"), "options": allOptions,
		})
	case "malformed":
		for _, l := range malformedLines {
			_, _ = os.Stdout.WriteString(l + "\n")
		}
		f.update(map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "ok"}})
		f.endPrompt("end_turn")
	case "flood":
		for i := 1; i <= floodN; i++ {
			f.send(map[string]any{"id": i, "method": "session/request_permission", "params": map[string]any{
				"sessionId": "s-1", "toolCall": f.writeCall(fmt.Sprintf("t%d", i), "write"), "options": allOptions,
			}})
		}
	case "fsread-escapes":
		p := map[string]any{"sessionId": "s-1", "path": os.Getenv("CREW_ACP_FAKE_PATH")}
		for id := 5; id <= 7; id++ {
			f.request(id, "fs/read_text_file", p)
		}
	default:
		if !strings.HasPrefix(f.scenario, "fsread-") {
			return false
		}
		f.fsRead()
	}
	return true
}
