package routes

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/classes"
)

// driftWindow is how many of a route's latest rated runs drift judges (O8).
const driftWindow = 5

// reworkDrift is the multiple of the winner's baseline mean rework that counts
// as drift (O8).
const reworkDrift = 1.5

// routeRef names one route: repo "" is the global map.
type routeRef struct{ repo, key string }

// refs lists every route, global first, in a stable order.
func (st State) refs() []routeRef {
	var out []routeRef
	for _, k := range slices.Sorted(maps.Keys(st.Routes)) {
		out = append(out, routeRef{"", k})
	}
	for _, repo := range slices.Sorted(maps.Keys(st.RepoRoutes)) {
		for _, k := range slices.Sorted(maps.Keys(st.RepoRoutes[repo])) {
			out = append(out, routeRef{repo, k})
		}
	}
	return out
}

// sweepable reports whether a ratings sweep may write routes: no worker
// session, and a crew to announce to.
func sweepable(env classes.Env) bool {
	if env.Getenv("CREW_WORKER_ID") != "" {
		return false
	}
	_, err := env.Target()
	return err == nil
}

// loadSweep reads the state for a sweep, printing why it cannot.
func loadSweep(env classes.Env, stderr io.Writer) (State, bool) {
	path := StatePath(env.Getenv)
	st, warnings := Load(path)
	if len(warnings) == 0 {
		return st, true
	}
	for _, w := range warnings {
		say(stderr, "crew rate: %s\n", w)
	}
	say(stderr, "crew rate: route sweep skipped: fix or remove %s\n", path)
	return State{}, false
}

// routeArgs is a route as `crew route` takes it: engine, tier and cohort.
func routeArgs(ref routeRef) string {
	args := classes.CleanID(strings.ReplaceAll(ref.key, "/", " "))
	if ref.repo != "" {
		args += " --repo"
	}
	return args
}

// routeLabel names a route for people reading a msg or a report.
func routeLabel(ref routeRef) string {
	return classes.CleanID(strings.ReplaceAll(ref.key, "/", " ")) + repoNote(ref.repo)
}

// reportSweep prints a route write's failure and reports whether the sweep must
// stop: a busy lock or unusable state would fail every route the same way.
func reportSweep(err error, stderr io.Writer, ref routeRef) (stop bool) {
	var announce *AnnounceError
	switch {
	case err == nil, errors.Is(err, errNoChange):
		return false
	case errors.As(err, &announce):
		say(stderr, "crew rate: route %s: warning: %v\n", routeLabel(ref), err)
		return false
	default:
		say(stderr, "crew rate: route %s: %v\n", routeLabel(ref), err)
		return errors.Is(err, errBusy) || errors.Is(err, errUnusable)
	}
}

// Drift suspends each route whose latest driftWindow rated runs cross its
// baseline (O7, O8). A route without a baseline never drifts. A suspension posts
// a msg and a decision row; a promote or revert lifts it.
func Drift(rows []any, env classes.Env, stderr io.Writer) {
	env = env.WithDefaults()
	if !sweepable(env) {
		return
	}
	st, ok := loadSweep(env, stderr)
	if !ok {
		return
	}
	for _, ref := range st.refs() {
		err := mutate(env, func(st *State, now int64) (string, error) {
			m := st.scope(ref.repo)
			r := m[ref.key]
			if r.Baseline == nil || r.suspended() || r.Default == "" {
				return "", errNoChange
			}
			why := driftWhy(*r.Baseline, routedRuns(*st, rows, ref, r.Since))
			if why == "" {
				return "", errNoChange
			}
			r.Suspended, _ = json.Marshal(map[string]any{"ts": now, "why": why})
			m[ref.key] = r
			return fmt.Sprintf("route %s: suspended: %s; @auto falls back to the tier class; undo: crew route revert %s",
				routeLabel(ref), why, routeArgs(ref)), nil
		})
		if reportSweep(err, stderr, ref) {
			return
		}
	}
}

// routedRuns are the rated runs stamped with ref's route, started at or after
// since, newest first. A global route's runs exclude any repo that has its own
// route under the same key, since that route answered them. Route state keys
// hold lowercased repo slugs, so the row's slug is lowercased to match.
func routedRuns(st State, rows []any, ref routeRef, since int64) []map[string]any {
	var runs []map[string]any
	for _, r := range rows {
		row, _ := r.(map[string]any)
		route, _ := row["route"].(map[string]any)
		if rule, _ := route["rule"].(string); rule != ref.key || !classes.Rated(row) || t0Of(row) < float64(since) {
			continue
		}
		repo, _ := row["repo"].(string)
		repo = strings.ToLower(repo)
		if ref.repo != "" && repo != ref.repo {
			continue
		}
		if _, own := st.RepoRoutes[repo][ref.key]; ref.repo == "" && own {
			continue
		}
		runs = append(runs, row)
	}
	slices.SortFunc(runs, func(a, b map[string]any) int { return cmp.Compare(t0Of(b), t0Of(a)) })
	return runs
}

func t0Of(row map[string]any) float64 {
	switch v := row["t0_ms"].(type) {
	case float64:
		return v
	case json.Number:
		f, _ := v.Float64()
		return f
	}
	return 0
}

// driftWhy names the threshold the latest driftWindow runs cross, "" for none
// or with fewer runs than the window.
func driftWhy(b Baseline, runs []map[string]any) string {
	if len(runs) < driftWindow {
		return ""
	}
	var s classes.Stats
	for _, row := range runs[:driftWindow] {
		s.Add(row)
	}
	merge, _ := s.MergeRate()
	if merge < b.LoserMerge {
		return fmt.Sprintf("merge %.0f%% over the last %d runs, below the %s baseline's %.0f%%",
			merge*100, driftWindow, b.Source, b.LoserMerge*100)
	}
	if rework, ok := s.Rework(); ok && rework > reworkDrift*b.WinnerRework {
		return fmt.Sprintf("rework %.1f over the last %d runs, above %.1f× the %s baseline's %.1f",
			rework, driftWindow, reworkDrift, b.Source, b.WinnerRework)
	}
	return ""
}

// suspendedWhy is the reason a suspension recorded.
func suspendedWhy(raw json.RawMessage) string {
	var s struct {
		Why string `json:"why"`
	}
	if json.Unmarshal(raw, &s) != nil || strings.TrimSpace(s.Why) == "" {
		return "suspended"
	}
	return s.Why
}
