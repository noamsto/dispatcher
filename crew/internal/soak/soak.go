// Package soak is `crew soak`: the read-only report of the headless P5 soak
// criteria (docs/headless-workers-redesign.md 5.3). One embedded jq program
// (soak.jq, the section's queries) folds each crew's log into per-engine counts;
// this package sums them over the crews, judges them against the thresholds and
// prints a verdict per criterion and a flip-ready answer per engine. It decides
// nothing: flipping an engine's default stays a human step.
package soak

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/clock"
	"github.com/noamsto/dispatcher/crew/internal/crews"
	"github.com/noamsto/dispatcher/crew/internal/jqrun"
)

//go:embed soak.jq
var program string

const (
	// Usage is the one line a flag outside the grammar prints.
	Usage = "crew: soak takes --since YYYY-MM-DD, --crew ID, --engine NAME, --seams-on and --json"
	// DefaultSince is the recorded start of the soak window.
	DefaultSince = "2026-12-09"

	exitFailure = 1
	exitType    = 5
	dateLayout  = "2006-01-02"
)

// Thresholds are the values P5 judges with, echoed in every report.
type Thresholds struct {
	Days         float64 `json:"days"`
	Runs         int     `json:"runs"`
	Remote       int     `json:"remote"`
	Migrated     int     `json:"migrated"`
	Resumed      int     `json:"resumed"`
	Fresh        int     `json:"fresh"`
	Takeovers    int     `json:"takeovers"`
	PiEscalation float64 `json:"pi_escalation_per_session"`
}

// DefaultThresholds are the section's proposals.
var DefaultThresholds = Thresholds{Days: 14, Runs: 40, Remote: 3, Migrated: 3, Resumed: 3, Fresh: 5, Takeovers: 5, PiEscalation: 0.2}

// Request is `crew soak`'s flags.
type Request struct {
	Since     string
	Crews     []string
	Engines   []string
	SeamsOn   bool
	JSON      bool
	LocalHost string // "" reads the machine's short host name
}

// Options is everything Run reads beyond the logs.
type Options struct {
	Clock      clock.Clock
	Thresholds Thresholds
}

// Counts is what the queries measured for one engine, summed over crews.
type Counts struct {
	Sessions        int `json:"sessions"`
	Runs            int `json:"runs"`
	Remote          int `json:"remote"`
	Migrated        int `json:"migrated"`
	Resumed         int `json:"resumed"`
	FreshSessions   int `json:"fresh_sessions"`
	FreshRuns       int `json:"fresh_runs"`
	Unread          int `json:"unread"`
	Q2b             int `json:"q2b"`
	Locks           int `json:"locks"`
	Q4a             int `json:"q4a"`
	Q4b             int `json:"q4b"`
	UnknownRequests int `json:"unknown_requests"`
	Escalations     int `json:"escalations"`
	Takeovers       int `json:"takeovers"`
	FailedTakeovers int `json:"failed_takeovers"`
	OpenTakeovers   int `json:"open_takeovers"`
	PaneSessions    int `json:"pane_sessions"`
	PanePrompts     int `json:"pane_prompts"`
}

func (c *Counts) add(o Counts) {
	c.Sessions += o.Sessions
	c.Runs += o.Runs
	c.Remote += o.Remote
	c.Migrated += o.Migrated
	c.Resumed += o.Resumed
	c.FreshSessions += o.FreshSessions
	c.FreshRuns += o.FreshRuns
	c.Unread += o.Unread
	c.Q2b += o.Q2b
	c.Locks += o.Locks
	c.Q4a += o.Q4a
	c.Q4b += o.Q4b
	c.UnknownRequests += o.UnknownRequests
	c.Escalations += o.Escalations
	c.Takeovers += o.Takeovers
	c.FailedTakeovers += o.FailedTakeovers
	c.OpenTakeovers += o.OpenTakeovers
	c.PaneSessions += o.PaneSessions
	c.PanePrompts += o.PanePrompts
}

// Criterion is one row of the 5.3 table judged for one engine.
type Criterion struct {
	Name    string `json:"name"`
	Verdict string `json:"verdict"`
	Detail  string `json:"detail"`
}

// EngineReport is one engine's counts and verdicts.
type EngineReport struct {
	Counts       Counts      `json:"counts"`
	Criteria     []Criterion `json:"criteria"`
	FlipReady    bool        `json:"flip_ready"`
	PendingHuman bool        `json:"pending_human"`
}

// Report is the whole answer, and the --json shape.
type Report struct {
	Since      string                  `json:"since"`
	Days       float64                 `json:"days"`
	Crews      []string                `json:"crews"`
	LocalHost  string                  `json:"local_host"`
	Thresholds Thresholds              `json:"thresholds"`
	RoleRows   int                     `json:"role_rows"`
	Engines    map[string]EngineReport `json:"engines"`
}

const (
	pass         = "pass"
	fail         = "fail"
	insufficient = "insufficient"
	needsHuman   = "needs-human"
)

func say(w io.Writer, format string, args ...any) { _, _ = fmt.Fprintf(w, format, args...) }

// Run reads every selected crew's log and prints the report.
func Run(req Request, paths bus.Paths, stdout, stderr io.Writer, o Options) int {
	if o.Clock.Now == nil {
		o.Clock = clock.FromEnv()
	}
	if o.Thresholds == (Thresholds{}) {
		o.Thresholds = DefaultThresholds
	}
	since := req.Since
	if since == "" {
		since = DefaultSince
	}
	at, err := time.Parse(dateLayout, since)
	if err != nil {
		say(stderr, "crew: soak: --since wants YYYY-MM-DD, got %q\n", since)
		return exitFailure
	}
	sinceMs := float64(at.UnixMilli())
	engines := req.Engines
	if len(engines) == 0 {
		engines = []string{"claude", "pi"}
	}
	local := req.LocalHost
	if local == "" {
		local = shortHost()
	}

	ids, err := selectCrews(req.Crews, paths)
	if err != nil {
		say(stderr, "crew: soak: %v\n", err)
		return exitFailure
	}
	explicit := len(req.Crews) > 0

	rep := Report{
		Since:      since,
		Days:       math.Round(o.Clock.Now().Sub(at).Hours()/24*100) / 100,
		Crews:      []string{},
		LocalHost:  local,
		Thresholds: o.Thresholds,
		Engines:    map[string]EngineReport{},
	}
	sums := map[string]*Counts{}
	logs := map[string][]any{}
	for _, id := range ids {
		c, err := paths.Crew(id)
		if err != nil {
			say(stderr, "crew: soak: %v\n", err)
			return exitFailure
		}
		docs, seen := logs[c.Log]
		if !seen {
			events, err := bus.ReadEvents(c.Log)
			if err != nil {
				if errors.Is(err, bus.ErrNoLog) && !explicit {
					continue
				}
				msg, code := bus.JQFailure(err)
				say(stderr, "crew: soak: %s: %s\n", c.Log, msg)
				return code
			}
			docs = make([]any, len(events))
			for i, ev := range events {
				docs[i] = ev.Doc
			}
			logs[c.Log] = docs
		}
		// Layout-1 crews share the repo log: each reads only its own rows, so a
		// row is counted once however many crew ids the log carries.
		var only any
		if c.Layout == 1 {
			only = id
		}
		out, err := jqrun.RunAny(program, docs, 0, map[string]any{"since": sinceMs, "local": local, "crew": only})
		if err != nil {
			say(stderr, "crew: soak: %s: %v\n", c.Log, err)
			return exitType
		}
		var fold struct {
			Engines  map[string]Counts `json:"engines"`
			RoleRows int               `json:"role_rows"`
		}
		raw, err := json.Marshal(out)
		if err == nil {
			err = json.Unmarshal(raw, &fold)
		}
		if err != nil {
			say(stderr, "crew: soak: %s: %v\n", c.Log, err)
			return exitType
		}
		if !explicit && len(fold.Engines) == 0 && !inWindow(docs, sinceMs, only) {
			continue
		}
		rep.Crews = append(rep.Crews, id)
		rep.RoleRows += fold.RoleRows
		for e, n := range fold.Engines {
			if sums[e] == nil {
				sums[e] = &Counts{}
			}
			sums[e].add(n)
		}
	}

	for _, e := range engines {
		var c Counts
		if s := sums[e]; s != nil {
			c = *s
		}
		rep.Engines[e] = judge(e, c, rep.Days, o.Thresholds, req.SeamsOn)
	}

	if req.JSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			say(stderr, "crew: soak: %v\n", err)
			return exitFailure
		}
		return 0
	}
	render(stdout, rep, engines)
	return 0
}

// inWindow reports whether a log has any row at or after the cutoff: a crew
// with none is not part of the soak.
func inWindow(docs []any, sinceMs float64, crew any) bool {
	for _, d := range docs {
		m, ok := d.(map[string]any)
		if !ok || (crew != nil && m["crew_id"] != crew) {
			continue
		}
		if ts, ok := toFloat(m["ts"]); ok && ts >= sinceMs {
			return true
		}
	}
	return false
}

func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	case float64:
		return n, true
	case int:
		return float64(n), true
	}
	return 0, false
}

// selectCrews is the explicit --crew list, each of which must be a crew this
// host knows, else every crew this host keeps a log for: the state root's
// crews plus the repo's own.
func selectCrews(explicit []string, paths bus.Paths) ([]string, error) {
	known, err := knownCrews(paths)
	if err != nil {
		return nil, err
	}
	if len(explicit) > 0 {
		for _, id := range explicit {
			if _, err := paths.Crew(id); err != nil {
				return nil, fmt.Errorf("crew %s: %w", id, err)
			}
			if !slices.Contains(known, id) {
				return nil, fmt.Errorf("crew %s: not a crew of this repo or state root", id)
			}
		}
		return slices.Compact(slices.Sorted(slices.Values(explicit))), nil
	}
	return known, nil
}

func knownCrews(paths bus.Paths) ([]string, error) {
	var ids []string
	if paths.State != "" {
		ents, err := os.ReadDir(bus.StoreDir(paths.State, ""))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		for _, e := range ents {
			if e.IsDir() && bus.ValidCrewID(e.Name()) {
				ids = append(ids, e.Name())
			}
		}
	}
	if paths.Common != "" {
		ids = append(ids, crews.IDs(paths)...)
	}
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

func shortHost() string {
	h, err := os.Hostname()
	if err != nil {
		return ""
	}
	h, _, _ = strings.Cut(h, ".")
	return h
}

// judge applies the thresholds. Zero-tolerance criteria fail at the first hit
// and pass only once the run-count criterion is met, since an empty window
// proves nothing; needs-human is a nonzero count only a person can clear.
func judge(engine string, c Counts, days float64, th Thresholds, seamsOn bool) EngineReport {
	var crit []Criterion
	add := func(name, verdict, detail string) { crit = append(crit, Criterion{name, verdict, detail}) }

	var short []string
	need := func(label string, got, want int) {
		if got < want {
			short = append(short, fmt.Sprintf("%s %d/%d", label, got, want))
		}
	}
	if days < th.Days {
		short = append(short, fmt.Sprintf("days %.1f/%g", days, th.Days))
	}
	need("runs", c.Runs, th.Runs)
	need("remote", c.Remote, th.Remote)
	need("migrated", c.Migrated, th.Migrated)
	need("resumed", c.Resumed, th.Resumed)
	judgeFresh := seamsOn || c.FreshSessions > 0
	if judgeFresh {
		need("fresh-seam", c.FreshRuns, th.Fresh)
	}
	counted := fmt.Sprintf("runs %d, remote %d, migrated %d, resumed %d, fresh-seam %s",
		c.Runs, c.Remote, c.Migrated, c.Resumed, map[bool]string{true: fmt.Sprint(c.FreshRuns), false: "n/a"}[judgeFresh])
	if len(short) == 0 {
		add("run-counts", pass, counted)
	} else {
		add("run-counts", insufficient, strings.Join(short, ", "))
	}
	enough := len(short) == 0

	zero := func(name string, hard int, hardWhat string, human int, humanWhat string) {
		switch {
		case hard > 0:
			add(name, fail, fmt.Sprintf("%d %s", hard, hardWhat))
		case human > 0:
			add(name, needsHuman, fmt.Sprintf("%d %s", human, humanWhat))
		case enough:
			add(name, pass, "none")
		default:
			add(name, insufficient, "none yet; run counts not met")
		}
	}
	zero("lost-directives", c.Unread, "unread: episodes", c.Q2b, "unanswered dispatcher msgs to check against the journal")
	zero("lock-violations", c.Locks, "lock violations", 0, "")
	zero("unexplained-blocked", c.Q4a, "blocked rows with no known prefix", c.UnknownRequests+c.Q4b,
		fmt.Sprintf("to trace (%d unknown-request, %d dead: supervisor gone)", c.UnknownRequests, c.Q4b))

	bound, boundWhat := th.PiEscalation, fmt.Sprintf("%.2f", th.PiEscalation)
	if engine == "claude" {
		if c.PaneSessions > 0 {
			bound = float64(c.PanePrompts) / float64(c.PaneSessions)
		}
		boundWhat = fmt.Sprintf("%.2f (%d pane prompt: permission episodes / %d pane sessions)", bound, c.PanePrompts, c.PaneSessions)
	}
	switch {
	case c.Sessions == 0:
		add("escalation-rate", insufficient, "no headless sessions")
	case engine == "claude" && c.PaneSessions == 0:
		add("escalation-rate", insufficient, fmt.Sprintf("%d escalations / %d sessions; no pane baseline", c.Escalations, c.Sessions))
	default:
		rate := float64(c.Escalations) / float64(c.Sessions)
		detail := fmt.Sprintf("%d escalations / %d sessions = %.2f, bound %s", c.Escalations, c.Sessions, rate, boundWhat)
		switch {
		case rate > bound:
			add("escalation-rate", fail, detail)
		case enough:
			add("escalation-rate", pass, detail)
		default:
			add("escalation-rate", insufficient, detail+"; run counts not met")
		}
	}

	switch {
	case c.FailedTakeovers > 0 || c.OpenTakeovers > 0:
		add("takeover-round-trips", needsHuman, fmt.Sprintf("%d resume failed, %d open take-overs", c.FailedTakeovers, c.OpenTakeovers))
	case c.Takeovers < th.Takeovers:
		add("takeover-round-trips", insufficient, fmt.Sprintf("%d/%d round trips", c.Takeovers, th.Takeovers))
	default:
		add("takeover-round-trips", pass, fmt.Sprintf("%d round trips", c.Takeovers))
	}

	ready, human, failed := true, false, false
	for _, cr := range crit {
		ready = ready && cr.Verdict == pass
		human = human || cr.Verdict == needsHuman
		failed = failed || cr.Verdict == fail
	}
	return EngineReport{Counts: c, Criteria: crit, FlipReady: ready, PendingHuman: human && !failed}
}

func render(w io.Writer, rep Report, engines []string) {
	th := rep.Thresholds
	say(w, "soak since %s: day %.1f of %g, %d crews, local host %s\n", rep.Since, rep.Days, th.Days, len(rep.Crews), rep.LocalHost)
	say(w, "thresholds: runs>=%d remote>=%d migrated>=%d resumed>=%d fresh>=%d takeovers>=%d pi-escalations<=%.2f/session\n",
		th.Runs, th.Remote, th.Migrated, th.Resumed, th.Fresh, th.Takeovers, th.PiEscalation)
	for _, e := range engines {
		r := rep.Engines[e]
		say(w, "\nengine %s: %d headless sessions, %d runs\n", e, r.Counts.Sessions, r.Counts.Runs)
		for _, c := range r.Criteria {
			say(w, "  %-22s %-13s %s\n", c.Name, c.Verdict, c.Detail)
		}
		verdict := "no"
		switch {
		case r.FlipReady:
			verdict = "yes"
		case r.PendingHuman:
			verdict = "no (pending human review)"
		}
		say(w, "  flip-ready: %s\n", verdict)
	}
	say(w, "\nnot machine-checked: no escalated class that runs unattended on the pane lane (V2); every unknown-request needs an issue; every dead supervisor needs a reboot or OOM cause.\n")
}
