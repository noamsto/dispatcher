package acp

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/sup/capability"
	"github.com/noamsto/dispatcher/crew/internal/sup/event"
)

const (
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
	codeServer         = -32000
)

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string { return fmt.Sprintf("rpc error %d: %s", e.Code, e.Message) }

// frame is a JSON-RPC 2.0 request, notification or response.
type frame struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
	Result  json.RawMessage `json:"result"`
	Error   *rpcError       `json:"error"`
}

func decodeFrame(line []byte) (frame, error) {
	var m frame
	if err := json.Unmarshal(line, &m); err != nil {
		return m, err
	}
	if m.JSONRPC != "2.0" {
		return m, errors.New("not JSON-RPC 2.0")
	}
	if len(m.ID) > 0 && !validID(m.ID) {
		return m, fmt.Errorf("id %s is neither a string nor a number", m.ID)
	}
	if m.Method == "" && len(m.ID) == 0 {
		return m, errors.New("no method and no id")
	}
	return m, nil
}

// validID reports whether a decoded id value is a JSON string or number.
func validID(id json.RawMessage) bool {
	c := id[0]
	return c == '"' || c == '-' || c >= '0' && c <= '9'
}

// readLine reads one line without its newline, keeping at most limit bytes of
// it; the rest of a longer line is read and dropped, and over reports that.
func readLine(br *bufio.Reader, limit int) (line []byte, over bool, err error) {
	var b []byte
	for {
		frag, err := br.ReadSlice('\n')
		if err == nil {
			frag = frag[:len(frag)-1]
		}
		keep := min(len(frag), limit-len(b))
		b = append(b, frag[:keep]...)
		over = over || keep < len(frag)
		if err != bufio.ErrBufferFull {
			return b, over, err
		}
	}
}

// toolCallWire is an ACP toolCall as sent in session/update and
// session/request_permission.
type toolCallWire struct {
	ToolCallID string          `json:"toolCallId"`
	Title      string          `json:"title"`
	Kind       string          `json:"kind"`
	Name       string          `json:"name"`
	Status     string          `json:"status"`
	RawInput   json.RawMessage `json:"rawInput"`
	RawOutput  json.RawMessage `json:"rawOutput"`
	Content    json.RawMessage `json:"content"`
	Meta       json.RawMessage `json:"_meta"`
	Locations  []struct {
		Path string `json:"path"`
	} `json:"locations"`
}

func (w toolCallWire) toolCall() ToolCall {
	tc := ToolCall{ID: w.ToolCallID, Title: w.Title, Kind: w.Kind, Name: w.Name, RawInput: w.RawInput, Meta: w.Meta}
	for _, l := range w.Locations {
		tc.Locations = append(tc.Locations, l.Path)
	}
	return tc
}

func (w toolCallWire) resultText() string {
	var blocks []struct {
		Content struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	var parts []string
	if json.Unmarshal(w.Content, &blocks) == nil {
		for _, b := range blocks {
			if b.Content.Text != "" {
				parts = append(parts, b.Content.Text)
			}
		}
	}
	if len(parts) > 0 {
		return strings.Join(parts, "\n")
	}
	if len(w.RawOutput) > 0 && string(w.RawOutput) != "null" {
		return string(w.RawOutput)
	}
	return ""
}

// detail maps an ACP tool call to the engine-neutral Detail. ACP kinds:
// read, edit, delete, move, search, execute, think, fetch, switch_mode, other.
func detail(tc ToolCall) event.Detail {
	d := event.Detail{Kind: "other"}
	switch tc.Kind {
	case "execute":
		d.Kind = "bash"
	case "edit", "delete", "move":
		d.Kind = "write"
	case "read", "search":
		d.Kind = "read"
	case "fetch":
		d.Kind = "web"
	case "switch_mode":
		d.Kind = "plan"
	}
	var in map[string]any
	_ = json.Unmarshal(tc.RawInput, &in)
	str := func(keys ...string) string {
		for _, k := range keys {
			if s, ok := in[k].(string); ok && s != "" {
				return s
			}
		}
		return ""
	}
	d.Command = str("command", "cmd")
	d.Path = str("path", "file_path", "filePath", "target_file", "target_directory", "Path")
	if d.Path == "" && len(tc.Locations) > 0 {
		d.Path = tc.Locations[0]
	}
	d.URL = str("url")
	return d
}

// kindAgrees reports whether engine's registry kind for tool matches the
// request's ACP kind, so a write cannot be judged as a read by its name.
// ACP kinds with no registry counterpart accept any name.
func kindAgrees(engine, tool, acpKind string) bool {
	var want capability.ToolKind
	switch acpKind {
	case "execute":
		want = capability.ToolBash
	case "edit", "delete", "move":
		want = capability.ToolWrite
	case "read", "search":
		want = capability.ToolRead
	default:
		return true
	}
	e, _ := capability.Lookup(engine)
	return e.Policy.Tools[tool] == want
}

type option struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
}

var outcomeCancelled = map[string]string{"outcome": "cancelled"}

// selectOption picks the permission outcome for a verdict: an allow selects an
// allow_once option, a deny a reject_once one. The *_always kinds are never
// selected: the engine persists them in state the owner's sessions share.
// ok is false when no option matches; the outcome is then cancelled.
func selectOption(opts []option, v event.Verdict) (outcome map[string]string, ok bool) {
	var kind string
	switch v {
	case "allow_once", "allow_session":
		kind = "allow_once"
	case "deny":
		kind = "reject_once"
	default:
		return outcomeCancelled, false
	}
	for _, o := range opts {
		if o.Kind == kind {
			return map[string]string{"outcome": "selected", "optionId": o.OptionID}, true
		}
	}
	return outcomeCancelled, false
}
