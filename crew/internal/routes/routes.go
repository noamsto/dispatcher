// Package routes keeps the routing-trial declarations of auto-routing §5.2 in
// model-route-state.json, beside the class-state file. Trial commands never
// write model-class-state.json.
package routes

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/noamsto/dispatcher/crew/internal/classes"
	"github.com/noamsto/dispatcher/crew/internal/lock"
	"github.com/noamsto/dispatcher/crew/internal/rate"
)

const (
	// DefaultPerArm and DefaultMaxDays apply when the owner passes neither flag.
	DefaultPerArm  = 5
	DefaultMaxDays = 60

	warnPrefix = "route-state: "
)

const (
	Active       = "active"
	Paused       = "paused"
	Evaluating   = "evaluating"
	Concluded    = "concluded"
	Inconclusive = "inconclusive"
	Stopped      = "stopped"
)

var (
	errWorker   = errors.New("refusing to run with CREW_WORKER_ID set")
	errBusy     = errors.New("class lock is busy; retry")
	errUnusable = errors.New("route-state is unusable")
)

// Trial is one routing trial. Committed, Reserved and Released are typed
// Assignments, decoded strictly and validated on load; only the assignment
// commands write them. Released holds the draws given up or dropped as stale.
type Trial struct {
	ID        string            `json:"id"`
	Engine    string            `json:"engine"`
	Tier      string            `json:"tier"`
	Cohort    string            `json:"cohort"`
	Repo      *string           `json:"repo"`
	Arms      []string          `json:"arms"`
	ArmModels map[string]string `json:"arm_models"`
	PerArm    int               `json:"per_arm"`
	MaxDays   int               `json:"max_days"`
	StartedTS int64             `json:"started_ts"`
	State     string            `json:"state"`
	Committed []Assignment      `json:"committed"`
	Refused   int               `json:"refused"`
	Reserved  []Assignment      `json:"reserved"`
	Released  []Assignment      `json:"released"`
}

// open reports whether the trial still claims its cohort.
func (t Trial) open() bool {
	return t.State == Active || t.State == Paused || t.State == Evaluating
}

// State is the whole file. Routes is keyed "<engine>/<tier>/<cohort>" and
// RepoRoutes holds the same map per repo slug. Other (every other top-level
// key) belongs to other writers and round-trips untouched.
type State struct {
	Trials     []Trial
	Routes     map[string]Route
	RepoRoutes map[string]map[string]Route
	Other      map[string]json.RawMessage
}

// StatePath is the route-state file.
func StatePath(getenv func(string) string) string {
	return filepath.Join(classes.DataDir(getenv), "model-route-state.json")
}

// Load reads the state file. A missing file is an empty state with no warning.
// A file that is not a bounded regular JSON object, or a malformed trial, warns;
// a writer must refuse on any warning, since saving the survivors would erase
// what was dropped.
func Load(path string) (st State, warnings []string) {
	warn := func(format string, args ...any) {
		warnings = append(warnings, warnPrefix+fmt.Sprintf(format, args...))
	}
	data, err := classes.ReadBounded(path)
	if errors.Is(err, fs.ErrNotExist) {
		return State{}, nil
	}
	if err != nil {
		warn("%v", err)
		return State{}, warnings
	}
	var top map[string]json.RawMessage
	if t := bytes.TrimSpace(data); len(t) == 0 || t[0] != '{' || json.Unmarshal(t, &top) != nil {
		warn("%s is not a JSON object", path)
		return State{}, warnings
	}
	st.Routes = parseRouteMap(top["routes"], "routes", warn)
	if raw := top["repo_routes"]; len(raw) > 0 {
		var repos map[string]json.RawMessage
		if json.Unmarshal(raw, &repos) != nil {
			warn("repo_routes is not an object")
		}
		for slug, v := range repos {
			if m := parseRouteMap(v, "repo_routes "+strconv.Quote(slug), warn); m != nil {
				if st.RepoRoutes == nil {
					st.RepoRoutes = map[string]map[string]Route{}
				}
				st.RepoRoutes[slug] = m
			}
		}
	}
	for k, v := range top {
		if k != "trials" && k != "routes" && k != "repo_routes" {
			if st.Other == nil {
				st.Other = map[string]json.RawMessage{}
			}
			st.Other[k] = v
		}
	}
	if raw, ok := top["trials"]; ok {
		var items []json.RawMessage
		if json.Unmarshal(raw, &items) != nil {
			warn("trials is not an array")
			return st, warnings
		}
		for i, item := range items {
			t, why := parseTrial(item)
			if why != "" {
				warn("trial %d: %s", i, why)
				continue
			}
			st.Trials = append(st.Trials, t)
		}
	}
	return st, warnings
}

func parseTrial(raw json.RawMessage) (Trial, string) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var t Trial
	if err := dec.Decode(&t); err != nil {
		return Trial{}, err.Error()
	}
	switch {
	case t.ID == "" || t.Engine == "" || t.Tier == "" || t.Cohort == "":
		return Trial{}, "needs id, engine, tier and cohort"
	case len(t.Arms) != 2:
		return Trial{}, "needs two arms"
	case !slices.Contains([]string{Active, Paused, Evaluating, Concluded, Inconclusive, Stopped}, t.State):
		return Trial{}, "unknown state " + strconv.Quote(t.State)
	}
	for _, list := range []struct {
		name    string
		entries []Assignment
	}{{"committed", t.Committed}, {"reserved", t.Reserved}, {"released", t.Released}} {
		for i, a := range list.entries {
			if why := a.invalid(t.Arms); why != "" {
				return Trial{}, fmt.Sprintf("%s entry %d: %s", list.name, i, why)
			}
		}
	}
	return t, ""
}

// invalid says what is wrong with an assignment read from the file, "" for
// nothing. Its fields reach dispatch's stderr and the bus.
func (a Assignment) invalid(arms []string) string {
	switch {
	case !tokenRe.MatchString(a.Token):
		return "token " + strconv.Quote(a.Token) + " is not r-<8 hex digits>"
	case !slices.Contains(arms, a.Arm):
		return "arm " + strconv.Quote(a.Arm) + " is not one of the trial's arms"
	case a.Branch == "" || strings.ContainsFunc(a.Branch, unprintable):
		return "branch is empty or carries a control or format character"
	case strings.ContainsFunc(a.Ref, unprintable):
		return "ref carries a control or format character"
	case !drawRe.MatchString(a.Draw):
		return "draw " + strconv.Quote(a.Draw) + " is not 0.<5 digits>"
	case a.TS <= 0:
		return "ts is not positive"
	}
	return ""
}

func unprintable(r rune) bool { return unicode.IsControl(r) || unicode.In(r, unicode.Cf) }

// Save writes st atomically.
func Save(path string, st State) error {
	trials := st.Trials
	if trials == nil {
		trials = []Trial{}
	}
	routes, repoRoutes := st.Routes, st.RepoRoutes
	if routes == nil {
		routes = map[string]Route{}
	}
	if repoRoutes == nil {
		repoRoutes = map[string]map[string]Route{}
	}
	doc := map[string]any{"trials": trials, "routes": routes, "repo_routes": repoRoutes}
	for k, v := range st.Other {
		if _, known := doc[k]; !known {
			doc[k] = v
		}
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	return classes.WriteAtomic(path, append(data, '\n'), ".model-route-state.*")
}

// StartSpec is `crew trial start`'s input. Repo is the resolved slug, "" for a
// trial on every repo.
type StartSpec struct {
	Engine, Tier, Cohort string
	Arms                 []string
	PerArm, MaxDays      int
	Repo                 string
}

// Status returns the trial with the given id, or every trial for "". It
// writes nothing.
func Status(id string, env classes.Env) ([]Trial, []string, error) {
	st, warnings := Load(StatePath(env.WithDefaults().Getenv))
	if id == "" {
		return st.Trials, warnings, nil
	}
	i := slices.IndexFunc(st.Trials, func(t Trial) bool { return t.ID == id })
	if i < 0 {
		return nil, warnings, fmt.Errorf("no routing trial %q", id)
	}
	return st.Trials[i : i+1], warnings, nil
}

// routedTier is the error routing's writers return for a tier routing does not
// cover: on deep a concluded trial or a route could put the lead one rung below
// the tier row's premium model, which the rule that a cheap model never leads
// deep work forbids.
func routedTier(tier string) error {
	if tier == "deep" {
		return fmt.Errorf("routing covers the standard and trivial tiers only; tier %q is refused", tier)
	}
	return nil
}

// Start declares a routing trial and announces it.
func Start(spec StartSpec, env classes.Env) (Trial, error) {
	env = env.WithDefaults()
	if spec.Engine != "claude" {
		return Trial{}, fmt.Errorf("routing trials are claude-only in v1 (O13); engine %q is refused", spec.Engine)
	}
	if err := routedTier(spec.Tier); err != nil {
		return Trial{}, err
	}
	cohort, err := canonicalCohort(spec.Cohort)
	if err != nil {
		return Trial{}, err
	}
	arms, err := bareArms(spec.Arms)
	if err != nil {
		return Trial{}, err
	}
	perArm, maxDays := spec.PerArm, spec.MaxDays
	if perArm == 0 {
		perArm = DefaultPerArm
	}
	if maxDays == 0 {
		maxDays = DefaultMaxDays
	}
	if perArm < 1 || maxDays < 1 {
		return Trial{}, errors.New("--per-arm and --max-days must be positive")
	}
	var repo *string
	if spec.Repo != "" {
		repo = &spec.Repo
	}
	var trial Trial
	err = mutate(env, func(st *State, now int64) (string, error) {
		s, err := env.LoadSettings()
		if err != nil {
			return "", err
		}
		admits := s.Classes[spec.Engine].Tiers[spec.Tier].Admits
		for _, arm := range arms {
			if !slices.Contains(admits, arm) {
				return "", fmt.Errorf("arm %q is not admitted by %s %s (admits: %s)", arm, spec.Engine, spec.Tier, strings.Join(admits, ", "))
			}
		}
		for _, t := range st.Trials {
			if t.open() && t.Engine == spec.Engine && t.Tier == spec.Tier && sameScope(t.Repo, repo) && cohortsOverlap(t.Cohort, cohort) {
				return "", fmt.Errorf("overlaps routing trial %s (%s) on %s %s", t.ID, t.Cohort, t.Engine, t.Tier)
			}
		}
		models, err := armModels(env, s, spec.Engine, arms)
		if err != nil {
			return "", err
		}
		trial = Trial{
			ID: newID(st.Trials, now/1000), Engine: spec.Engine, Tier: spec.Tier, Cohort: cohort, Repo: repo,
			Arms: arms, ArmModels: models, PerArm: perArm, MaxDays: maxDays, StartedTS: now, State: Active,
			Committed: []Assignment{}, Reserved: []Assignment{}, Released: []Assignment{},
		}
		st.Trials = append(st.Trials, trial)
		scope := "all repos"
		if repo != nil {
			scope = "repo " + *repo
		}
		return fmt.Sprintf("routing trial %s started: %s %s, cohort %s, arms %s vs %s (%s); stop: crew trial stop %s",
			trial.ID, trial.Engine, trial.Tier, trial.Cohort, arms[0], arms[1], scope, trial.ID), nil
	})
	return trial, err
}

// Stop ends a routing trial that is still open and announces it.
func Stop(id string, env classes.Env) (Trial, error) {
	env = env.WithDefaults()
	var trial Trial
	err := mutate(env, func(st *State, _ int64) (string, error) {
		i := slices.IndexFunc(st.Trials, func(t Trial) bool { return t.ID == id })
		if i < 0 {
			return "", fmt.Errorf("no routing trial %q", id)
		}
		t := &st.Trials[i]
		if !t.open() {
			return "", fmt.Errorf("routing trial %s is already %s", id, t.State)
		}
		t.State = Stopped
		trial = *t
		return fmt.Sprintf("routing trial %s stopped: %s %s, cohort %s, arms %s vs %s",
			t.ID, t.Engine, t.Tier, t.Cohort, t.Arms[0], t.Arms[1]), nil
	})
	return trial, err
}

// mutate is the single write path: under the class lock it reloads the state,
// lets change edit it and say what changed, then saves and announces; an empty
// description saves without announcing. An announcement that cannot be made (no
// crew id, a row peers would drop) stops the change before the save; one that
// fails after it is returned as a warning.
func mutate(env classes.Env, change func(st *State, nowMS int64) (string, error)) error {
	if env.Getenv("CREW_WORKER_ID") != "" {
		return errWorker
	}
	c, err := env.Target()
	if err != nil {
		return err
	}
	dataDir := classes.DataDir(env.Getenv)
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return err
	}
	lockDir := filepath.Join(dataDir, classes.LockName)
	if !lock.Acquire(lockDir, strconv.Itoa(os.Getpid())) {
		return errBusy
	}
	defer lock.Release(lockDir)

	path := StatePath(env.Getenv)
	st, warnings := Load(path)
	if len(warnings) > 0 {
		return fmt.Errorf("%w (%s); fix or remove %s", errUnusable, strings.TrimPrefix(warnings[0], warnPrefix), path)
	}
	now := env.Now().UnixMilli()
	body, err := change(&st, now)
	if err != nil {
		return err
	}
	if body == "" {
		return Save(path, st)
	}
	if reason := env.DropReason(body); reason != "" {
		return fmt.Errorf("peers would drop the announcement as %s; nothing changed", reason)
	}
	if err := Save(path, st); err != nil {
		return err
	}
	if err := classes.Announce(env, c, "crew:route", body); err != nil {
		return &AnnounceError{err}
	}
	return nil
}

// AnnounceError means the change is saved but its bus announcement failed.
type AnnounceError struct{ Err error }

func (e *AnnounceError) Error() string {
	return "the change is saved but its announcement failed: " + e.Err.Error()
}

func (e *AnnounceError) Unwrap() error { return e.Err }

func canonicalCohort(spec string) (string, error) {
	if spec == "" {
		return "", errors.New("--cohort is required")
	}
	filter, why := rate.ParseCohortFilter(spec)
	if why != "" {
		return "", errors.New(strings.TrimPrefix(why, "crew: rate --cohort: "))
	}
	return formatCohort(filter), nil
}

func formatCohort(filter map[string]string) string {
	var pairs []string
	for _, k := range rate.CohortKeys() {
		if v, ok := filter[k]; ok {
			pairs = append(pairs, k+"="+v)
		}
	}
	return strings.Join(pairs, ",")
}

func parseStored(cohort string) map[string]string {
	filter := map[string]string{}
	for pair := range strings.SplitSeq(cohort, ",") {
		if k, v, ok := strings.Cut(pair, "="); ok {
			filter[k] = v
		}
	}
	return filter
}

// cohortsOverlap reports whether one dispatch could match both cohorts: they
// agree on every key both name.
func cohortsOverlap(a, b string) bool {
	fa, fb := parseStored(a), parseStored(b)
	for k, v := range fa {
		if w, ok := fb[k]; ok && w != v {
			return false
		}
	}
	return true
}

func sameScope(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func bareArms(in []string) ([]string, error) {
	arms := make([]string, len(in))
	for i, a := range in {
		arms[i] = strings.TrimPrefix(a, "@")
	}
	if len(arms) != 2 || arms[0] == "" || arms[1] == "" {
		return nil, errors.New("--arms takes exactly two classes")
	}
	if arms[0] == arms[1] {
		return nil, errors.New("--arms must name two different classes")
	}
	return arms, nil
}

// armModels resolves each arm's class to the model id it gives today.
func armModels(env classes.Env, s classes.Settings, engine string, arms []string) (map[string]string, error) {
	r := env.NewResolver(s)
	statePath := classes.StatePath(env.Getenv)
	if _, _, warnings := classes.Load(statePath); len(warnings) > 0 {
		return nil, fmt.Errorf("class-state is unusable (%s)", strings.TrimPrefix(warnings[0], "class-state: "))
	}
	models := map[string]string{}
	for _, arm := range arms {
		tiers := s.TiersOf(engine, arm)
		if len(tiers) == 0 {
			return nil, fmt.Errorf("engine %s has no class %s", engine, arm)
		}
		res, err := r.Resolve(engine, tiers[0], statePath)
		if err != nil {
			return nil, err
		}
		models[arm] = res.Default
	}
	return models, nil
}

func newID(trials []Trial, sec int64) string {
	for {
		id := "t-" + strconv.FormatInt(sec, 10)
		if !slices.ContainsFunc(trials, func(t Trial) bool { return t.ID == id }) {
			return id
		}
		sec++
	}
}
