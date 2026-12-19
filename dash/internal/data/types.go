// Package data is the read-only collector for crew dash: it runs the
// existing CLIs (dispatch-config, refresh-budget, crew) through a Runner,
// folds their outputs into one Snapshot, and degrades a failing source to
// its own pane rather than aborting the whole collection.
package data

import (
	"encoding/json"

	"github.com/noamsto/dispatcher/dash/internal/engines"
)

// Snapshot is the whole model both the --once and --json renderers read.
// Its top-level JSON keys (now, settings, budget, runs, roster) and the
// settings/budget/runs row shapes are the contract the once golden and the
// bats suite pin.
type Snapshot struct {
	Now      int64           `json:"now"`
	Settings SettingsSection `json:"settings"`
	Budget   BudgetSection   `json:"budget"`
	Runs     RunsSection     `json:"runs"`
	Roster   RosterSection   `json:"roster"`
}

type SettingsSection struct {
	Layers   *Layers      `json:"layers"`
	Rows     []SettingRow `json:"rows"`
	Warnings []string     `json:"warnings"`
	Error    *string      `json:"error"`
}

type Layers struct {
	Base   string    `json:"base"`
	User   UserLayer `json:"user"`
	Locked *string   `json:"locked"`
}

type UserLayer struct {
	Path    string `json:"path"`
	Present bool   `json:"present"`
}

// SettingRow is one leaf of the --show-origin tree. It also serves as one
// variant of the Selection tagged union (Path/Origin/Editable) a future TUI
// action layer will read.
type SettingRow struct {
	Path       []string        `json:"path"`
	Value      json.RawMessage `json:"value"`
	Origin     string          `json:"origin"`
	LockedOnly bool            `json:"locked_only"`
	Editable   bool            `json:"editable"`
}

func (SettingRow) isSelection() {}

type BudgetSection struct {
	Report   *BudgetReport `json:"report"`
	Warnings []string      `json:"warnings"`
	Error    *string       `json:"error"`
}

// BudgetReport decodes refresh-budget --report --json. EngineBudget models the
// fields dash reads; LimitReached is kept raw (json.RawMessage) so its
// engine-specific shape — codex's absolute-limit signals vs grok's
// {reason,resets_at} vs pi's {reason} — round-trips a Go re-marshal unchanged.
// Fields no renderer reads (limit_reset, pi's starts_at/resets_at, the credit's elapsed_pct/starts_at/summary) are intentionally unmodeled and are dropped on
// re-marshal.
type BudgetReport struct {
	FetchedEpoch    int64                    `json:"fetched_epoch"`
	Engines         map[string]*EngineBudget `json:"engines"`
	AnthropicCredit *AnthropicCredit         `json:"anthropic_credit,omitempty"`
	GeminiBudget    *GeminiBudget            `json:"gemini_budget,omitempty"`
	// PiPrices and PiWorkers are derived by EnrichPi, not decoded or marshaled.
	PiPrices  []PiPrice                     `json:"-"`
	PiWorkers map[PiWorkerKey]PiWorkerSpend `json:"-"`
}

// Engine returns the budget entry for name. grok falls back to a historical
// engines.cursor key; grok wins when both are present.
func (r *BudgetReport) Engine(name string) *EngineBudget {
	if r == nil || r.Engines == nil {
		return nil
	}
	name = engines.Canonical(name)
	if eb := r.Engines[name]; eb != nil {
		return eb
	}
	if name == "grok" {
		return r.Engines["cursor"]
	}
	return nil
}

// PiUpstream is the OpenRouter provider that served a pi worker's newest
// generation, as refresh-budget records it.
type PiUpstream struct {
	Provider  string `json:"provider"`
	Model     string `json:"model"`
	PaneModel string `json:"pane_model"`
	Crew      string `json:"crew"`
	At        int64  `json:"at"`
}

// PiWorkerKey identifies a pi worker by crew and branch, so a branch name
// reused in two crews never cross-attributes; the upstream provider map is
// keyed by branch alone, so EnrichPi also matches PiUpstream.Crew.
type PiWorkerKey struct{ Crew, Branch string }

type PiWorkerSpend struct {
	Provider string
	CostUSD  *float64
}

// PiPrice is one pi model's catalog prices in $/million tokens; nil when the
// catalog has none.
type PiPrice struct {
	ID         string
	DefaultFor []string
	Provider   string
	In, Out    *float64
	CacheRead  *float64
}

type EngineBudget struct {
	Source               string          `json:"source"`
	PlanType             *string         `json:"plan_type"`
	CreditsCover         *bool           `json:"credits_cover"`
	Unlimited            bool            `json:"unlimited"`
	SpendUSD             *float64        `json:"spend_usd"`
	TargetUSD            *float64        `json:"target_usd"`
	TargetSource         *string         `json:"target_source,omitempty"`
	KeyLimitUSD          *float64        `json:"key_limit_usd,omitempty"`
	KeyLimitRemainingUSD *float64        `json:"key_limit_remaining_usd,omitempty"`
	ElapsedPct           *float64        `json:"elapsed_pct"`
	ProjectedMonthEndUSD *float64        `json:"projected_month_end_usd"`
	OverTarget           *bool           `json:"over_target,omitempty"`
	Windows              []Window        `json:"windows"`
	LimitReached         json.RawMessage `json:"limit_reached"`
	Projection           *string         `json:"projection"`
	// Workers is pi's per-branch upstream provider map (refresh-budget).
	Workers map[string]PiUpstream `json:"workers,omitempty"`
}

// LimitReachedReason reports the reason from LimitReached, if any. Engines
// that signal exhaustion without one (codex's absolute-limit object) return
// false, matching the text report().
func (b *EngineBudget) LimitReachedReason() (string, bool) {
	if len(b.LimitReached) == 0 {
		return "", false
	}
	var lr struct {
		Reason *string `json:"reason"`
	}
	if err := json.Unmarshal(b.LimitReached, &lr); err != nil || lr.Reason == nil || *lr.Reason == "" {
		return "", false
	}
	return *lr.Reason, true
}

type Window struct {
	Key       string  `json:"key"`
	Pool      *string `json:"pool,omitempty"`
	UsedPct   float64 `json:"used_pct"`
	ResetsAt  *int64  `json:"resets_at"`
	ResetsInS *int64  `json:"resets_in_s"`
	AheadPts  *int64  `json:"ahead_pts"`
	Verdict   *string `json:"verdict"`
	// State is "ok", "ahead" or "danger"; nil on a report that predates it.
	State      *string  `json:"state,omitempty"`
	ElapsedPct *float64 `json:"elapsed_pct,omitempty"`
	Advice     *string  `json:"advice,omitempty"`
}

// RunsSection combines retro notes and rate ratings. Ratings is kept as raw
// JSON (the full rate --report --json array, every aggregate column) since
// the once/ui renderers read only a few of its fields but the --json
// contract must not drop the rest. RatingsGroups is that same array decoded
// into the typed shape both renderers read; it is derived (never itself
// marshaled) so a wrong-shape-but-valid Ratings payload can't silently
// render as "no runs swept" — UnmarshalJSON and Collect both route through
// decodeRatings, which sets RatingsError on a decode failure.
type RunsSection struct {
	Retro         *RetroReport    `json:"retro"`
	RetroError    *string         `json:"retro_error"`
	Ratings       json.RawMessage `json:"ratings"`
	RatingsGroups []RatingGroup   `json:"-"`
	RatingsError  *string         `json:"ratings_error"`
}

// UnmarshalJSON lets any Snapshot reconstructed from JSON (test fixtures,
// once.golden's source, a live bus snapshot) decode RatingsGroups the same
// way Collect does, instead of leaving it for each renderer to parse (and
// potentially ignore errors from) independently.
func (r *RunsSection) UnmarshalJSON(b []byte) error {
	type alias RunsSection
	var a alias
	if err := json.Unmarshal(b, &a); err != nil {
		return err
	}
	*r = RunsSection(a)
	r.decodeRatings()
	return nil
}

// decodeRatings parses Ratings into RatingsGroups, setting RatingsError on a
// parse failure. A RatingsError already set (the rate source itself failed)
// is left alone.
func (r *RunsSection) decodeRatings() {
	if r.RatingsError != nil {
		return
	}
	if len(r.Ratings) == 0 {
		return
	}
	var groups []RatingGroup
	if err := json.Unmarshal(r.Ratings, &groups); err != nil {
		msg := "unparseable crew rate output: " + err.Error()
		r.RatingsError = &msg
		return
	}
	r.RatingsGroups = groups
}

// Agg mirrors `rate --report --json`'s {value,k,n} aggregate shape.
type Agg struct {
	Value *float64 `json:"value"`
	K     int      `json:"k"`
	N     int      `json:"n"`
}

type RatingGroup struct {
	Tier       string `json:"tier"`
	Engine     string `json:"engine"`
	Model      string `json:"model"`
	N          Agg    `json:"n"`
	PrPct      Agg    `json:"pr_pct"`
	MergePct   Agg    `json:"merge_pct"`
	BurnMedian Agg    `json:"burn_median"`
}

// RetroReport mirrors crew retro --report --json. Tags is kept raw (no view
// reads it yet); Rows is fully typed since it is exactly the shape a view
// reads and nothing more.
type RetroReport struct {
	Tags    json.RawMessage `json:"tags"`
	Unknown []string        `json:"unknown"`
	Rows    []RetroRow      `json:"rows"`
}

type RetroRow struct {
	Kind string  `json:"kind"`
	Crew *string `json:"crew"`
	// Repo labels the run's repo; null on dispatcher rows and older crew builds.
	Repo    *string `json:"repo"`
	Branch  string  `json:"branch"`
	Engine  string  `json:"engine"`
	Model   string  `json:"model"`
	Tier    string  `json:"tier"`
	Outcome string  `json:"outcome"`
	T0      int64   `json:"t0"`
	Notes   []Note  `json:"notes"`
	// Pi is derived by EnrichPi, not decoded or marshaled.
	Pi *PiWorkerSpend `json:"-"`
}

type Note struct {
	Seam   string `json:"seam"`
	Tag    string `json:"tag"`
	Detail string `json:"detail"`
}

// Peers holds other hosts' rows (`peer: true`), deduped across crews. It and
// RosterCrew.Lane are json:"-" so the --json snapshot contract is unchanged.
type RosterSection struct {
	Crews []RosterCrew     `json:"crews"`
	Peers []map[string]any `json:"-"`
	Error *string          `json:"error"`
	// ForeignError says why the foreign-crew lookup failed; the here crews are
	// still listed, so it is not a whole-roster Error.
	ForeignError *string `json:"-"`
	// Scope is json:"-" like Lane, so the --json snapshot never carries it.
	Scope Scope `json:"-"`
}

// LaneStatus is one crew's `crew stream --status` probe: State is alive,
// stale (live pid, no ticks: notifications are not flowing), dead, parked
// (a live dispatcher whose engine — pi, codex or grok — parks on
// `crew watch` and never arms a lane) or unknown (Error says why the
// probe could not tell).
type LaneStatus struct {
	State string
	Error *string
}

// RosterCrew keeps workers/holds as raw maps (pass-through: crew roster and
// crew hold list --json carry fields no view reads yet, e.g. sessions,
// prev_state, task.spec). The collector adds "age_s" to each worker.
// WorkersError/HoldsError are set when `crew roster <id>` or `crew hold
// list --crew <id>` itself fails (non-zero exit or unparseable JSON) —
// otherwise that per-crew failure would be indistinguishable from a
// genuinely idle crew or a crew with no holds. They're independent: a
// holds failure must not blank out workers that loaded fine, and vice
// versa. QueuedError is the same for `crew queue list --crew <id> --json`
// and is independent of both.
type RosterCrew struct {
	ID           string           `json:"id"`
	Workers      []map[string]any `json:"workers"`
	Holds        []map[string]any `json:"holds"`
	WorkersError *string          `json:"workers_error"`
	HoldsError   *string          `json:"holds_error"`
	Queued       []QueuedTask     `json:"queued"`
	QueuedError  *string          `json:"queued_error"`
	Lane         *LaneStatus      `json:"-"`
	Dispatcher   *DispatcherLoc   `json:"-"`
}

// QueuedTask is one `crew queue list --json` row: a task filed, not yet
// dispatched.
type QueuedTask struct {
	ID    string    `json:"id"`
	Task  QueueTask `json:"task"`
	After []string  `json:"after"`
}

type QueueTask struct {
	Ref    *string `json:"ref"`
	Branch *string `json:"branch"`
	Title  string  `json:"title"`
}

// DispatcherLoc says where a crew's dispatcher lives relative to the bus the
// roster was read from: here, in another repo (Repo/Common name it), or
// nowhere live. Nil means unknown. Like Lane it is json:"-".
type DispatcherLoc struct {
	Where  string
	Repo   *string
	Common *string
	// Since is the unix time the here-dispatcher last (re)launched, from the
	// mtime of its crew pid file; nil when unknown.
	Since *int64
	// PID, Pane and Alive describe the here-dispatcher's registration, read
	// from its crew dir's pid and pane files; nil when the file is absent or
	// unreadable. Alive is a signal-0 probe of PID.
	PID   *int
	Pane  *string
	Alive *bool
}
