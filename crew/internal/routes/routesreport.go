package routes

import (
	"fmt"
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/classes"
)

// RouteReportLines is the "Routes" section `crew rate --report` appends: each
// route with the baseline it was judged on and its source, and whether it is
// suspended or stale. It is nil with no routes, so the report is unchanged for
// an owner who has none.
func RouteReportLines(env classes.Env) []string {
	env = env.WithDefaults()
	st, warnings := Load(StatePath(env.Getenv))
	if len(warnings) > 0 {
		return []string{"Routes: unavailable (" + strings.TrimPrefix(warnings[0], warnPrefix) + ")"}
	}
	out := []string{"Routes:"}
	for _, ref := range st.refs() {
		r := st.scope(ref.repo)[ref.key]
		if r.Default == "" {
			continue
		}
		line := fmt.Sprintf("  %s: @%s, %s", routeLabel(ref), classes.CleanID(r.Default), baselineText(r.Baseline))
		if r.suspended() {
			line += "; suspended: " + classes.CleanID(suspendedWhy(r.Suspended))
		}
		if r.Stale {
			line += "; stale: re-trial proposed"
		}
		out = append(out, line)
	}
	if len(out) == 1 {
		return nil
	}
	return out
}

func baselineText(b *Baseline) string {
	if b == nil {
		return "no baseline, drift off"
	}
	return fmt.Sprintf("baseline %s: merge %.0f%%, rework %.1f", b.Source, b.LoserMerge*100, b.WinnerRework)
}
