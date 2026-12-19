package classes

import (
	"encoding/json"

	"github.com/noamsto/dispatcher/crew/internal/engines"
)

// Key identifies one model within an engine and tier.
type Key struct{ Engine, Tier, Model string }

// Stats aggregates the rated runs of one Key.
type Stats struct {
	N, Merged, Failed, Costed, CostedMerged int
	ReworkN                                 int
	ReworkSum, CostMS                       float64
}

// Rated reports whether row is a run with a settled outcome: an owned PR that
// was merged or closed, or a PR-less run that failed. Open, unreconciled,
// duplicate (owns_pr false) and PR-less done runs say nothing about the model.
func Rated(row map[string]any) bool {
	for _, f := range []string{"engine", "model", "tier"} {
		if s, _ := row[f].(string); s == "" {
			return false
		}
	}
	if row["task_kind"] == "review" {
		return false
	}
	// Code Mode trials, and runs whose mode is unknown, are not class evidence.
	if cm, ok := row["code_mode"]; ok && cm != false && cm != nil {
		return false
	}
	if row["owns_pr"] == true {
		state, _ := row["pr_state"].(string)
		return state == "MERGED" || state == "CLOSED"
	}
	if url, _ := row["pr_url"].(string); url != "" {
		return false
	}
	return row["terminal_state"] == "failed"
}

// Collect folds the rated rows into per-model stats; other rows are skipped.
func Collect(rows []any) map[Key]*Stats {
	out := map[Key]*Stats{}
	for _, r := range rows {
		row, ok := r.(map[string]any)
		if !ok || !Rated(row) {
			continue
		}
		k := Key{engines.Canonical(row["engine"].(string)), row["tier"].(string), row["model"].(string)}
		s := out[k]
		if s == nil {
			s = &Stats{}
			out[k] = s
		}
		s.Add(row)
	}
	return out
}

// Add counts one run's row into s.
func (s *Stats) Add(row map[string]any) {
	s.N++
	if row["pr_state"] == "MERGED" {
		s.Merged++
	}
	if row["owns_pr"] != true {
		s.Failed++
	}
	if v, ok := number(row["rework_count"]); ok {
		s.ReworkN++
		s.ReworkSum += v
	}
	if v, ok := number(row["cost_proxy"]); ok {
		s.Costed++
		s.CostMS += v
		if row["pr_state"] == "MERGED" {
			s.CostedMerged++
		}
	}
}

// Recent folds the rated runs of k that started at or after sinceMS.
func Recent(rows []any, k Key, sinceMS int64) Stats {
	var in []any
	for _, r := range rows {
		row, _ := r.(map[string]any)
		if t0, ok := number(row["t0_ms"]); ok && int64(t0) >= sinceMS {
			in = append(in, r)
		}
	}
	if s := Collect(in)[k]; s != nil {
		return *s
	}
	return Stats{}
}

// Measured reports whether s has enough rated runs to be more than anecdote.
func (s Stats) Measured() bool { return s.N >= minRuns }

func number(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	}
	return 0, false
}

// MergeRate is the share of rated runs whose PR merged.
func (s Stats) MergeRate() (float64, bool) {
	if s.N == 0 {
		return 0, false
	}
	return float64(s.Merged) / float64(s.N), true
}

// Rework is the mean rework count over runs that recorded one.
func (s Stats) Rework() (float64, bool) {
	if s.ReworkN == 0 {
		return 0, false
	}
	return s.ReworkSum / float64(s.ReworkN), true
}

// BurnPerMergedHours is the wall-clock spent per merged PR, in hours, over the
// costed runs. The divisor is the costed merged runs: an uncosted merged run
// must leave the sum and the divisor alike, or it reads too cheap. Costed
// failed or closed runs stay in the sum, since their wasted work is part of the
// cost. It is measured when every rated run is costed, or when at least minRuns
// are costed; a thinner partly costed sample is unmeasured.
func (s Stats) BurnPerMergedHours() (float64, bool) {
	if s.CostedMerged == 0 || (s.Costed != s.N && s.Costed < minRuns) {
		return 0, false
	}
	return s.CostMS / float64(s.CostedMerged) / 3_600_000, true
}
