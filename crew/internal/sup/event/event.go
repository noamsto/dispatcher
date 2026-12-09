// Package event is the engine-neutral vocabulary shared by the claude and pi
// adapters and the supervisor. Options lives here rather than in the adapter
// packages.
package event

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"time"
)

type Kind string

const (
	KindInit       Kind = "init"
	KindTurnStart  Kind = "turn_start"
	KindText       Kind = "text"
	KindToolStart  Kind = "tool_start"
	KindToolResult Kind = "tool_result"
	KindPermission Kind = "permission"
	KindTurnEnd    Kind = "turn_end"
	KindRetry      Kind = "retry"
	KindError      Kind = "error"
	KindExit       Kind = "exit"
	// KindUnknownRequest reports an engine request the adapter cannot serve.
	KindUnknownRequest Kind = "unknown_request"
	// KindBlocked reports an adapter paused the turn and needs a human; Text
	// is the hold line.
	KindBlocked Kind = "blocked"
)

// Deny reasons for requests the supervisor answers itself.
const (
	ReasonBudget      = "no answer within the escalation budget"
	ReasonChildGone   = "child gone"
	ReasonInterrupted = "supervisor interrupted"
	ReasonPaused      = "supervisor paused"
	ReasonStopping    = "supervisor stopping"
)

// Fault is an optional classification carried by an event. A nil Fault means
// the event carries no fault.
type Fault struct {
	Status   int
	Reset    time.Time
	Delay    time.Duration
	Text     string
	RateType string
	Act      bool
}

type Event struct {
	Kind      Kind
	At        time.Time
	Tool      string
	ToolUseID string
	Detail    Detail // for Permission and ToolStart
	Text      string // Text / ToolResult content / Error message
	IsError   bool
	SessionID string   // Init
	Req       *Request // Permission only
	Fault     *Fault   // nil means the event carries no fault
	Raw       json.RawMessage
}

// Detail.Kind is one of: bash | write | read | mcp | web | ask | plan | other.
type Detail struct {
	Kind      string
	Command   string
	Path      string
	URL       string
	Domain    string
	Server    string
	Options   []string
	Questions json.RawMessage
}

// Class is the kind of decision a Request asks for.
type Class string

const (
	ClassPermission Class = "permission"
	ClassQuestion   Class = "question"
	ClassPlan       Class = "plan"
)

// Request.ID is the engine's own request id.
type Request struct {
	ID     string
	Engine string
	Class  Class
	Detail Detail
	Tool   string
	Input  json.RawMessage
	// DecisionReason is claude's can_use_tool decision_reason.
	DecisionReason string
	// DecisionReasonType is claude's decision_reason_type; absent decodes to "".
	DecisionReasonType string
	// BlockedPath is claude's blocked_path, raw.
	BlockedPath string
}

type Verdict string // allow_once | allow_session | deny | answer

type Decision struct {
	Verdict Verdict
	Reason  string
	Answers map[string]string
}

type Engine interface {
	Start(ctx context.Context) error
	// Events is closed when the child exits, after an Exit event.
	Events() <-chan Event
	// Send is a user message; mid-turn behaviour is engine-native.
	Send(text string) error
	Interrupt() error
	Respond(r *Request, d Decision) error
	// SessionID is the latest child-reported id, falling back to Options.SessionID.
	SessionID() string
	// Close is graceful: claude closes stdin; pi aborts (if streaming), then
	// closes stdin; both then Wait.
	Close() error
	Kill() error // SIGKILL
	Wait() error
	Pid() int
}

// FrameLog receives raw engine frames; a nil FrameLog disables the log.
type FrameLog interface {
	Log(dir string, frame json.RawMessage)
}

// ErrOwnedFlag is wrapped by an adapter's Args when the argv already carries a
// flag the supervisor owns.
var ErrOwnedFlag = errors.New("flag is owned by the supervisor")

type Options struct {
	Argv      []string // engine command line after `--`; Argv[0] is the binary
	Work      string   // child cwd
	SessionID string   // new session id, or the id to resume
	Resume    bool
	Env       []string // extra KEY=VALUE appended after ChildEnv(os.Environ())
	// Inherit is passed to the child as extra fds (cmd.ExtraFiles). The
	// supervisor puts its session.lock here so the flock lives as long as the
	// child does, even if the supervisor itself dies.
	Inherit  []*os.File
	Frames   FrameLog
	GatePath string // pi only
}

// ChildEnv is the parent environment minus Claude Code's own session markers,
// plus extra and exactly one CREW_SUP=1. Inherited session markers make the
// child refuse to persist its transcript; crew identity variables are kept.
func ChildEnv(environ, extra []string) []string {
	out := make([]string, 0, len(environ)+len(extra)+1)
	for _, kv := range environ {
		k, _, _ := strings.Cut(kv, "=")
		switch k {
		case "CLAUDECODE", "CLAUDE_CODE_CHILD_SESSION", "CLAUDE_CODE_ENTRYPOINT",
			"CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_EXECPATH", "CLAUDE_CODE_SSE_PORT", "CREW_SUP":
			continue
		}
		out = append(out, kv)
	}
	for _, kv := range extra {
		if k, _, _ := strings.Cut(kv, "="); k != "CREW_SUP" {
			out = append(out, kv)
		}
	}
	return append(out, "CREW_SUP=1")
}
