package routes

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/classes"
)

// adviseWindow is the window of the ratings an owner-forced route records its
// baseline from, matching `crew rate --advise`.
const adviseWindow = 60 * 24 * time.Hour

// Baseline is the evidence a route's drift is judged against. Source is "trial"
// or "advise"; LoserMerge is the merge rate of the class the route replaced and
// WinnerRework the mean rework of the class it chose.
type Baseline struct {
	Source       string  `json:"source"`
	LoserMerge   float64 `json:"loser_merge"`
	WinnerRework float64 `json:"winner_rework"`
}

// Route sends a cohort to a class. The embedded Entry's Default names the class;
// an empty one means the route only remembers a veto. Suspended is null or
// whatever the drift check recorded.
type Route struct {
	classes.Entry
	Trial     string          `json:"trial,omitempty"`
	Baseline  *Baseline       `json:"baseline"`
	Suspended json.RawMessage `json:"suspended"`
	Stale     bool            `json:"stale"`
	// Since is when the default was last set; drift judges only runs started at
	// or after it, so a re-promote does not inherit the runs that suspended it.
	Since int64 `json:"since,omitempty"`
}

func (r Route) suspended() bool {
	s := bytes.TrimSpace(r.Suspended)
	return len(s) > 0 && string(s) != "null"
}

func routeKey(engine, tier, cohort string) string { return engine + "/" + tier + "/" + cohort }

// scope is the route map of repo, "" for the global one, created on demand.
func (st *State) scope(repo string) map[string]Route {
	if repo == "" {
		if st.Routes == nil {
			st.Routes = map[string]Route{}
		}
		return st.Routes
	}
	if st.RepoRoutes == nil {
		st.RepoRoutes = map[string]map[string]Route{}
	}
	if st.RepoRoutes[repo] == nil {
		st.RepoRoutes[repo] = map[string]Route{}
	}
	return st.RepoRoutes[repo]
}

// overlapping returns a route in m other than key that one dispatch could match
// together with key at equal specificity: same engine and tier, agreeing cohorts
// naming the same number of keys.
func overlapping(m map[string]Route, key string) (string, bool) {
	prefix, cohort := splitKey(key)
	for _, other := range slices.Sorted(maps.Keys(m)) {
		p, c := splitKey(other)
		if other != key && p == prefix && cohortsOverlap(c, cohort) && len(parseStored(c)) == len(parseStored(cohort)) {
			return other, true
		}
	}
	return "", false
}

func splitKey(key string) (prefix, cohort string) {
	parts := strings.SplitN(key, "/", 3)
	return parts[0] + "/" + parts[1], parts[2]
}

func parseRouteMap(raw json.RawMessage, name string, warn func(string, ...any)) map[string]Route {
	if len(raw) == 0 {
		return nil
	}
	var items map[string]json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		warn("%s is not an object", name)
		return nil
	}
	out := make(map[string]Route, len(items))
	for key, v := range items {
		r, why := parseRoute(key, v)
		if why != "" {
			warn("%s %s: %s", name, strconv.Quote(key), why)
			continue
		}
		out[key] = r
	}
	return out
}

func parseRoute(key string, raw json.RawMessage) (Route, string) {
	if parts := strings.SplitN(key, "/", 3); len(parts) != 3 || slices.Contains(parts, "") {
		return Route{}, "key is not <engine>/<tier>/<cohort>"
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var r Route
	if err := dec.Decode(&r); err != nil {
		return Route{}, err.Error()
	}
	texts := slices.Concat([]string{r.Default, r.Trial}, r.Vetoed)
	for _, c := range r.History {
		texts = append(texts, c.From, c.To, c.By, c.Why)
	}
	switch {
	case slices.ContainsFunc(texts, func(s string) bool { return strings.ContainsFunc(s, unprintable) }):
		return Route{}, "carries a control or format character"
	case r.Baseline != nil && r.Baseline.Source != "trial" && r.Baseline.Source != "advise":
		return Route{}, "baseline source " + strconv.Quote(r.Baseline.Source) + " is not trial or advise"
	}
	return r, ""
}

// Promote writes an owner-forced route to class for the cohort, clears the
// class's veto and lifts a suspension. rows are the ratings the baseline is
// read from: the tier class model's merge rate and mean rework over the last 60
// days, or none with fewer than 5 rated runs. repo is "" for a global route.
func Promote(engine, tier, cohort, class, repo string, rows []any, env classes.Env) error {
	env = env.WithDefaults()
	if engine != "claude" {
		return fmt.Errorf("routes are claude-only in v1 (O13); engine %q is refused", engine)
	}
	if err := routedTier(tier); err != nil {
		return err
	}
	cohort, err := canonicalCohort(cohort)
	if err != nil {
		return err
	}
	return mutate(env, func(st *State, now int64) (string, error) {
		s, err := env.LoadSettings()
		if err != nil {
			return "", err
		}
		row, ok := s.Classes[engine].Tiers[tier]
		if !ok {
			return "", fmt.Errorf("engine %s has no tier %s", engine, tier)
		}
		if !slices.Contains(row.Admits, class) {
			return "", fmt.Errorf("class %q is not admitted by %s %s (admits: %s)", class, engine, tier, strings.Join(row.Admits, ", "))
		}
		key := routeKey(engine, tier, cohort)
		m := st.scope(repo)
		if other, clash := overlapping(m, key); clash {
			return "", fmt.Errorf("conflicting routes: %s overlaps existing route %s at equal specificity", key, other)
		}
		models, err := armModels(env, s, engine, []string{row.Class})
		if err != nil {
			return "", err
		}
		stats := classes.Recent(rows, classes.Key{Engine: engine, Tier: tier, Model: models[row.Class]}, now-adviseWindow.Milliseconds())
		model := classes.CleanID(models[row.Class])
		baseline := "no baseline: fewer than 5 rated runs behind " + model + ", drift is off"
		if stats.Measured() {
			baseline = "no baseline: rework is unmeasured for " + model + ", drift is off"
		}
		r := m[key]
		r.Baseline = nil
		if merge, mok := stats.MergeRate(); mok && stats.Measured() {
			if rework, rok := stats.Rework(); rok {
				r.Baseline = &Baseline{Source: "advise", LoserMerge: merge, WinnerRework: rework}
				baseline = fmt.Sprintf("baseline from %s: merge %.0f%%, rework %.1f", model, merge*100, rework)
			}
		}
		from := cmp.Or(r.Default, row.Class)
		if from != class {
			r.Push(classes.Change{From: from, To: class, TS: now, By: "promote"})
		}
		r.Unveto(class)
		r.Default, r.Trial, r.Suspended, r.Stale, r.Since = class, "", nil, false, now
		m[key] = r
		return fmt.Sprintf("route %s %s %s%s: %s → %s (promote); %s; undo: crew route revert %s %s %s",
			engine, tier, cohort, repoNote(repo), classes.CleanID(from), classes.CleanID(class), baseline, engine, tier, cohort), nil
	})
}

// Revert undoes the route's last change and vetoes the class it had switched
// to, so a later trial does not route there again. A route whose history empties
// keeps only the veto and no default.
func Revert(engine, tier, cohort, repo string, env classes.Env) error {
	env = env.WithDefaults()
	cohort, err := canonicalCohort(cohort)
	if err != nil {
		return err
	}
	return mutate(env, func(st *State, now int64) (string, error) {
		key := routeKey(engine, tier, cohort)
		m := st.scope(repo)
		r := m[key]
		n := len(r.History)
		if n == 0 {
			return "", fmt.Errorf("no route change to revert for %s", key)
		}
		last := r.History[n-1]
		r.History = r.History[:n-1]
		r.Default = ""
		if n > 1 {
			r.Default = last.From
		}
		r.Unveto(last.From)
		if last.From != last.To && !r.IsVetoed(last.To) {
			r.Vetoed = append(r.Vetoed, last.To)
		}
		r.Trial, r.Baseline, r.Suspended, r.Since = "", nil, nil, now
		m[key] = r
		to := classes.CleanID(last.To)
		veto := ""
		if last.From != last.To {
			veto = "; " + to + " vetoed for auto-routing"
		}
		return fmt.Sprintf("route %s %s %s%s: %s → %s (revert)%s",
			engine, tier, cohort, repoNote(repo), to, classes.CleanID(last.From), veto), nil
	})
}

func repoNote(repo string) string {
	if repo == "" {
		return ""
	}
	return " (repo " + classes.CleanID(repo) + ")"
}

var errNoChange = errors.New("nothing to change")
