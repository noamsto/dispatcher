package routes

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/classes"
)

// seenKey is the state key holding the class defaults the last stale check saw.
const seenKey = "class_defaults"

// classDefaults is each class's default as class-state holds it, keyed
// "<engine>/<class>". ok is false when the file has warnings: a corrupt file
// must not read as every default removed.
func classDefaults(env classes.Env) (out map[string]string, st classes.State, ok bool) {
	st, _, warnings := classes.Load(classes.StatePath(env.WithDefaults().Getenv))
	if len(warnings) > 0 {
		return nil, nil, false
	}
	out = map[string]string{}
	for engine, classesOf := range st {
		for class, e := range classesOf {
			if e.Default != "" {
				out[engine+"/"+class] = e.Default
			}
		}
	}
	return out, st, true
}

// seenDefaults is the class defaults the last stale check saw; known is false
// before any check has run on this state file.
func seenDefaults(st State) (seen map[string]string, known bool) {
	raw, ok := st.Other[seenKey]
	if !ok || json.Unmarshal(raw, &seen) != nil {
		return nil, false
	}
	return seen, true
}

// MarkStale marks stale each route whose beaten class has had its default moved
// since the last check. When no seen defaults are recorded yet (the first
// check), a route is judged by its beaten class's history instead: marked when
// that class has a history change newer than the route's Since; a route with
// Since == 0 is left unmarked. The route keeps applying. The seen defaults
// advance only once every mark has landed, so a check that stopped early is
// redone.
func MarkStale(env classes.Env, stderr io.Writer) {
	env = env.WithDefaults()
	if !sweepable(env) {
		return
	}
	st, ok := loadSweep(env, stderr)
	if !ok {
		return
	}
	current, cs, ok := classDefaults(env)
	if !ok {
		say(stderr, "crew rate: route stale check skipped: class-state is unusable\n")
		return
	}
	seen, known := seenDefaults(st)
	if known && maps.Equal(seen, current) {
		return
	}
	moved := func(engineClass string, since int64) bool {
		return since > 0 && changedSince(cs, engineClass, since)
	}
	if known {
		changed := movedClasses(seen, current)
		moved = func(engineClass string, _ int64) bool { return changed[engineClass] }
	}
	var announce *AnnounceError
	missed := false
	for _, ref := range st.refs() {
		err := mutate(env, func(st *State, _ int64) (string, error) {
			return markStale(st, ref, moved, env)
		})
		if reportSweep(err, stderr, ref) {
			return
		}
		if err != nil && !errors.Is(err, errNoChange) && !errors.As(err, &announce) {
			missed = true
		}
	}
	if missed {
		return // a mark that did not land must be retried, so the seen defaults stay put
	}
	rememberDefaults(env, stderr, current)
}

// changedSince reports whether engineClass's default has a history change newer than since.
func changedSince(st classes.State, engineClass string, since int64) bool {
	engine, class, _ := strings.Cut(engineClass, "/")
	for _, c := range st[engine][class].History {
		if c.TS > since {
			return true
		}
	}
	return false
}

// markStale marks ref stale when moved reports its beaten class.
func markStale(st *State, ref routeRef, moved func(string, int64) bool, env classes.Env) (string, error) {
	m := st.scope(ref.repo)
	r := m[ref.key]
	if r.Stale || r.Default == "" {
		return "", errNoChange
	}
	s, err := env.LoadSettings()
	if err != nil {
		return "", err
	}
	beaten, ok := beatenClass(*st, ref, r, s)
	if !ok || !moved(engineOf(ref.key)+"/"+beaten, r.Since) {
		return "", errNoChange
	}
	r.Stale = true
	m[ref.key] = r
	parts := strings.SplitN(ref.key, "/", 3)
	return fmt.Sprintf("route %s: stale: @%s was promoted since this route replaced it; re-trial: crew trial start %s %s --cohort %s --arms %s,%s",
		routeLabel(ref), classes.CleanID(beaten),
		parts[0], parts[1], classes.CleanID(parts[2]), classes.CleanID(r.Default), classes.CleanID(beaten)), nil
}

// rememberDefaults saves current as the defaults the next check diffs against.
func rememberDefaults(env classes.Env, stderr io.Writer, current map[string]string) {
	data, err := json.Marshal(current)
	if err != nil {
		say(stderr, "crew rate: route stale check: %v\n", err)
		return
	}
	err = mutate(env, func(st *State, _ int64) (string, error) {
		if st.Other == nil {
			st.Other = map[string]json.RawMessage{}
		}
		st.Other[seenKey] = data
		return "", nil
	})
	if err != nil {
		say(stderr, "crew rate: route stale check: %v\n", err)
	}
}

// movedClasses names the classes whose default differs between before and after.
func movedClasses(before, after map[string]string) map[string]bool {
	moved := map[string]bool{}
	for k, v := range after {
		if before[k] != v {
			moved[k] = true
		}
	}
	for k := range before {
		if _, ok := after[k]; !ok {
			moved[k] = true
		}
	}
	return moved
}

// beatenClass is the class a route displaced: the other arm of its trial, or
// for an owner-forced route the tier row's class. ok is false when that cannot
// be told, such as a trial the state no longer holds.
func beatenClass(st State, ref routeRef, r Route, s classes.Settings) (string, bool) {
	parts := strings.SplitN(ref.key, "/", 3)
	if r.Trial == "" {
		class := s.Classes[parts[0]].Tiers[parts[1]].Class
		return class, class != ""
	}
	for _, t := range st.Trials {
		if t.ID != r.Trial || len(t.Arms) != 2 {
			continue
		}
		switch r.Default {
		case t.Arms[0]:
			return t.Arms[1], true
		case t.Arms[1]:
			return t.Arms[0], true
		}
	}
	return "", false
}

func engineOf(key string) string {
	engine, _, _ := strings.Cut(key, "/")
	return engine
}
