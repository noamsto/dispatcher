package view

import (
	"fmt"
	"math"

	"github.com/noamsto/dispatcher/dash/internal/data"
)

// RosterView is what Live and Board read: every crew's workers and holds
// (reaped workers included; Live hides them on a toggle), plus peer rows.
type RosterView struct {
	SchemaVersion int         `json:"schema_version"`
	View          string      `json:"view"`
	Loaded        bool        `json:"loaded"`
	Error         *string     `json:"error"`
	ForeignError  *string     `json:"foreign_error,omitempty"`
	Crews         []CrewRow   `json:"crews"`
	Peers         []WorkerRow `json:"peers"`
}

type CrewRow struct {
	ID           string            `json:"id"`
	Workers      []WorkerRow       `json:"workers"`
	Holds        []HoldRow         `json:"holds"`
	WorkersError *string           `json:"workers_error"`
	HoldsError   *string           `json:"holds_error"`
	Queued       []QueueRow        `json:"queued"`
	QueuedError  *string           `json:"queued_error"`
	Lane         *string           `json:"lane"`
	Dispatcher   *WorkerDispatcher `json:"dispatcher"`
}

// WorkerDispatcher says where a crew's dispatcher lives relative to the bus
// the rows were read from: here, elsewhere (Repo/Common name the repo whose
// dispatcher is live) or none.
type WorkerDispatcher struct {
	Where  string  `json:"where"`
	Repo   *string `json:"repo"`
	Common *string `json:"common"`
	// PID, Pane and Alive are the dispatcher's registration (pid file, pane
	// file, signal-0 probe); null when unknown.
	PID   *int    `json:"pid"`
	Pane  *string `json:"pane"`
	Alive *bool   `json:"alive"`
}

func dispatcherOf(loc *data.DispatcherLoc) *WorkerDispatcher {
	if loc == nil {
		return nil
	}
	return &WorkerDispatcher{Where: loc.Where, Repo: loc.Repo, Common: loc.Common, PID: loc.PID, Pane: loc.Pane, Alive: loc.Alive}
}

type WorkerRow struct {
	Crew         string   `json:"crew"`
	Branch       string   `json:"branch"`
	Session      *string  `json:"session"`
	Name         *string  `json:"name"`
	State        string   `json:"state"`
	PrevState    *string  `json:"prev_state"`
	Detail       *string  `json:"detail"`
	Source       *string  `json:"source"`
	PRURL        *string  `json:"pr_url"`
	PR           *int     `json:"pr"`
	Host         string   `json:"host"`
	Origin       Origin   `json:"origin"`
	HostError    *string  `json:"host_error"`
	PeerError    *string  `json:"peer_error"`
	Title        *string  `json:"title"`
	Repo         *string  `json:"repo"`
	Engine       *string  `json:"engine"`
	Model        *string  `json:"model"`
	Tier         *string  `json:"tier"`
	Tmux         *string  `json:"tmux"`
	Color        *string  `json:"color"`
	From         *string  `json:"from"`
	TS           *int64   `json:"ts"`
	BlockedSince *int64   `json:"blocked_since"`
	AnsweredAt   *int64   `json:"answered_at"`
	AgeS         *int64   `json:"age_s"`
	Live         *bool    `json:"live"`
	ExitSuspect  *bool    `json:"exit_suspect"`
	Actions      []Action `json:"actions"`

	// NeedsCleanup marks a finished worker crew reap kept for a human; the
	// Cleanup strings are reap's reason and the commands to run.
	NeedsCleanup    bool   `json:"needs_cleanup,omitempty"`
	CleanupReason   string `json:"cleanup_reason,omitempty"`
	CleanupWorktree string `json:"cleanup_worktree,omitempty"`
	CleanupInspect  string `json:"cleanup_inspect,omitempty"`
	CleanupRemove   string `json:"cleanup_remove,omitempty"`

	stale bool
}

type QueueRow struct {
	ID    string   `json:"id"`
	Ref   *string  `json:"ref"`
	Title string   `json:"title"`
	After []string `json:"after"`
}

type HoldRow struct {
	ID      string  `json:"id"`
	Kind    *string `json:"kind"`
	Engine  *string `json:"engine"`
	Window  *string `json:"window"`
	ResetAt *int64  `json:"resets_at"`
	Title   *string `json:"title"`
	Matured bool    `json:"matured"`
}

func optStr(m map[string]any, k string) *string {
	s, ok := m[k].(string)
	if !ok {
		return nil
	}
	return &s
}

func optBool(m map[string]any, k string) *bool {
	b, ok := m[k].(bool)
	if !ok {
		return nil
	}
	return &b
}

func optInt(m map[string]any, k string) *int64 {
	var n int64
	switch v := m[k].(type) {
	case float64:
		n = int64(math.Floor(v))
	case int64:
		n = v
	case int:
		n = int64(v)
	default:
		return nil
	}
	return &n
}

func str(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return s
}

// WorkerRowOf types one roster row of crewID. Origin is derived from the raw
// row so peer rows (which lack most fields) stay peer.
func WorkerRowOf(crew []string, crewID string, w map[string]any) WorkerRow {
	origin := OriginOf(w)
	prURL := optStr(w, "pr_url")
	var pr *int
	if prURL != nil {
		pr = PRNumber(*prURL)
	}
	row := WorkerRow{
		Crew:         crewID,
		Branch:       str(w, "branch"),
		Session:      optStr(w, "session"),
		Name:         optStr(w, "name"),
		State:        str(w, "state"),
		PrevState:    optStr(w, "prev_state"),
		Detail:       optStr(w, "detail"),
		Source:       optStr(w, "source"),
		PRURL:        prURL,
		PR:           pr,
		Host:         str(w, "host"),
		Origin:       origin,
		HostError:    optStr(w, "host_error"),
		PeerError:    optStr(w, "peer_error"),
		Title:        optStr(w, "title"),
		Repo:         optStr(w, "repo"),
		Engine:       optStr(w, "engine"),
		Model:        optStr(w, "model"),
		Tier:         optStr(w, "tier"),
		Tmux:         optStr(w, "tmux"),
		Color:        optStr(w, "color"),
		From:         optStr(w, "from"),
		TS:           optInt(w, "ts"),
		BlockedSince: optInt(w, "blocked_since"),
		AnsweredAt:   optInt(w, "answered_at"),
		AgeS:         optInt(w, "age_s"),
		Live:         optBool(w, "live"),
		ExitSuspect:  optBool(w, "exit_suspect"),
		stale:        w["stale"] == true,

		NeedsCleanup:    w["needs_cleanup"] == true,
		CleanupReason:   str(w, "cleanup_reason"),
		CleanupWorktree: str(w, "cleanup_worktree"),
		CleanupInspect:  str(w, "cleanup_inspect"),
		CleanupRemove:   str(w, "cleanup_remove"),
	}
	name := ""
	if row.Name != nil {
		name = *row.Name
	}
	if row.State == "migrated" {
		if to := str(w, "to_host"); to != "" {
			detail := "moved to " + to
			row.Detail = &detail
		}
	}
	row.Actions = WorkerActions(origin, crew, crewID, row.Branch, name, pr)
	return row
}

// HoldRowOf types one hold from either shape: a roster hold (nested wait),
// where matured follows crew's own rule (not a fleet wait and past its reset),
// or a `crew fleet status` hold ({id, kind, waited_s, due}).
func HoldRowOf(h map[string]any, nowSec int64) HoldRow {
	wait, _ := h["wait"].(map[string]any)
	task, _ := h["task"].(map[string]any)
	row := HoldRow{
		ID:      fmt.Sprintf("%v", h["id"]),
		Kind:    optStr(wait, "kind"),
		Engine:  optStr(wait, "engine"),
		Window:  optStr(wait, "window"),
		ResetAt: optInt(wait, "resets_at"),
		Title:   optStr(task, "title"),
	}
	if wait == nil {
		row.Kind = optStr(h, "kind")
		due, _ := h["due"].(bool)
		row.Matured = row.Kind != nil && *row.Kind == "quota" && due
		return row
	}
	row.Matured = (row.Kind == nil || *row.Kind != "fleet") && row.ResetAt != nil && *row.ResetAt <= nowSec
	return row
}

func workerRows(crew []string, crewID string, rows []map[string]any) []WorkerRow {
	out := make([]WorkerRow, 0, len(rows))
	for _, w := range rows {
		out = append(out, WorkerRowOf(crew, crewID, w))
	}
	return out
}

func BuildRoster(in Inputs) RosterView {
	now := in.nowSec()
	v := RosterView{
		SchemaVersion: SchemaVersion,
		View:          "roster",
		Loaded:        in.Loaded.Roster,
		Error:         in.Snap.Roster.Error,
		ForeignError:  in.Snap.Roster.ForeignError,
		Crews:         make([]CrewRow, 0, len(in.Snap.Roster.Crews)),
		Peers:         make([]WorkerRow, 0, len(in.Snap.Roster.Peers)),
	}
	for _, c := range in.Snap.Roster.Crews {
		row := CrewRow{
			ID:           c.ID,
			Workers:      workerRows(in.Crew, c.ID, c.Workers),
			Holds:        make([]HoldRow, 0, len(c.Holds)),
			WorkersError: c.WorkersError,
			HoldsError:   c.HoldsError,
			Queued:       make([]QueueRow, 0, len(c.Queued)),
			QueuedError:  c.QueuedError,
			Dispatcher:   dispatcherOf(c.Dispatcher),
		}
		for _, h := range c.Holds {
			row.Holds = append(row.Holds, HoldRowOf(h, now))
		}
		for _, q := range c.Queued {
			row.Queued = append(row.Queued, QueueRow{ID: q.ID, Ref: q.Task.Ref, Title: q.Task.Title, After: q.After})
		}
		if c.Lane != nil {
			row.Lane = &c.Lane.State
		}
		v.Crews = append(v.Crews, row)
	}
	for _, p := range in.Snap.Roster.Peers {
		v.Peers = append(v.Peers, WorkerRowOf(in.Crew, str(p, "crew_id"), p))
	}
	return v
}
