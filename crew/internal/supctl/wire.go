package supctl

import "encoding/json"

// Request is the one JSON line a client writes to the control socket.
type Request struct {
	V             int               `json:"v"`
	Verb          string            `json:"verb"`
	Text          string            `json:"text,omitempty"`
	Wait          bool              `json:"wait,omitempty"`
	Req           string            `json:"req,omitempty"`
	Verdict       string            `json:"verdict,omitempty"`
	Digest        string            `json:"digest,omitempty"`
	Reason        string            `json:"reason,omitempty"`
	Answers       map[string]string `json:"answers,omitempty"`
	Approval      string            `json:"approval,omitempty"`
	Takeover      bool              `json:"takeover,omitempty"`
	AfterTakeover string            `json:"after_takeover,omitempty"`
	Unconfirmed   bool              `json:"unconfirmed,omitempty"`
	Window        string            `json:"window,omitempty"`
	InPlace       bool              `json:"in_place,omitempty"` // the take-over TUI runs in the supervisor's own pane
	Idle          bool              `json:"idle,omitempty"`     // pause only between turns; refuse "turn open" otherwise
	Drain         bool              `json:"drain,omitempty"`
	GraceMS       int               `json:"grace_ms,omitempty"`
}

// Reply is the one JSON line the supervisor answers with before closing.
type Reply struct {
	V              int       `json:"v"`
	OK             bool      `json:"ok"`
	Error          string    `json:"error,omitempty"`
	State          string    `json:"state,omitempty"`
	Turn           string    `json:"turn,omitempty"`
	Engine         string    `json:"engine,omitempty"`
	SessionID      string    `json:"session_id,omitempty"`
	Work           string    `json:"work,omitempty"`
	JournalAgeS    int       `json:"journal_age_s,omitempty"`
	JournalDropped int64     `json:"journal_dropped,omitempty"`
	JournalError   string    `json:"journal_error,omitempty"`
	Pending        []Pending `json:"pending,omitempty"`
	Awaiting       bool      `json:"awaiting,omitempty"`
	Delivered      string    `json:"delivered,omitempty"`
	Origin         string    `json:"origin,omitempty"`
	Text           string    `json:"text,omitempty"`
	Show           *Show     `json:"show,omitempty"`
	Applied        string    `json:"applied,omitempty"`
	Token          string    `json:"token,omitempty"`
	Unconfirmed    bool      `json:"unconfirmed,omitempty"`
	Tmux           string    `json:"tmux,omitempty"`
	Pane           string    `json:"pane,omitempty"`
	Approver       string    `json:"approver,omitempty"`
	Scope          *Scope    `json:"scope,omitempty"`
}

// Pending is one open escalation in a status reply.
type Pending struct {
	Req     string `json:"req"`
	Class   string `json:"class"`
	Tool    string `json:"tool"`
	Summary string `json:"summary,omitempty"`
	AgeS    int    `json:"age_s"`
}

// Scope is the trusted push scope the supervisor pinned at start, as the scope
// verb reports it. Slug and PushURL are empty for a repo with no record.
type Scope struct {
	Branch   string `json:"branch"`
	WorkerID string `json:"worker_id"`
	CrewID   string `json:"crew_id"`
	Slug     string `json:"slug,omitempty"`
	PushURL  string `json:"push_url,omitempty"`
	Base     string `json:"base,omitempty"`
}

// Show is a held request as the show verb reports it.
type Show struct {
	Class    string          `json:"class"`
	Tool     string          `json:"tool"`
	Input    json.RawMessage `json:"input"`
	EngineID string          `json:"engine_id"`
	Digest   string          `json:"digest"`
	Redacted int             `json:"redacted,omitempty"` // secret token spans hidden from Input
	Approver string          `json:"approver,omitempty"` // the pinned approver key's fingerprint; empty when none
}
