package routes

import (
	"fmt"
	"io"
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/classes"
)

// ClassDefaults is each class's default as class-state holds it, keyed
// "<engine>/<class>". Take it before a class change and pass it to MarkStale.
func ClassDefaults(env classes.Env) map[string]string {
	st, _, _ := classes.Load(classes.StatePath(env.WithDefaults().Getenv))
	out := map[string]string{}
	for engine, classesOf := range st {
		for class, e := range classesOf {
			if e.Default != "" {
				out[engine+"/"+class] = e.Default
			}
		}
	}
	return out
}

// MarkStale marks stale each route whose beaten class, the class it displaced,
// has had its default moved since before (a ClassDefaults snapshot). The route
// keeps applying; its report line and a msg propose a re-trial.
func MarkStale(before map[string]string, env classes.Env, stderr io.Writer) {
	env = env.WithDefaults()
	changed := movedClasses(before, ClassDefaults(env))
	if len(changed) == 0 || !sweepable(env) {
		return
	}
	st, ok := loadSweep(env, stderr)
	if !ok {
		return
	}
	for _, ref := range st.refs() {
		err := mutate(env, func(st *State, _ int64) (string, error) {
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
			if !ok || !changed[engineOf(ref.key)+"/"+beaten] {
				return "", errNoChange
			}
			r.Stale = true
			m[ref.key] = r
			parts := strings.SplitN(ref.key, "/", 3)
			return fmt.Sprintf("route %s: stale: @%s was promoted since this route replaced it; re-trial: crew trial start %s %s --cohort %s --arms %s,%s",
				routeLabel(ref), classes.CleanID(beaten),
				parts[0], parts[1], classes.CleanID(parts[2]), classes.CleanID(r.Default), classes.CleanID(beaten)), nil
		})
		if reportSweep(err, stderr, ref) {
			return
		}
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
