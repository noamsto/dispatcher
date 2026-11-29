package main

import (
	"context"
	"io"
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/classes"
	"github.com/noamsto/dispatcher/crew/internal/rate"
	"github.com/noamsto/dispatcher/crew/internal/routes"
)

// ratingsCheck is what a default-mode ratings sweep runs on its folded rows:
// the class promotion check, then the routing trial conclusions, route drift,
// and the stale marks a class promotion leaves behind.
func ratingsCheck(rows []any, env classes.Env, stderr io.Writer) {
	before := routes.ClassDefaults(env)
	classes.Check(rows, env, stderr)
	routes.Conclude(rows, env, stderr)
	routes.Drift(rows, env, stderr)
	routes.MarkStale(before, env, stderr)
}

// runRoute runs `crew route promote|revert`. A bus announcement that fails
// after the save is a warning: the state file is the truth.
func runRoute(ctx context.Context, parsed crewArgs, env classes.Env, paths bus.Paths, stderr io.Writer) int {
	var repo string
	var err error
	sub := strings.Fields(parsed.cmd)[1]
	r := parsed.typed.Route
	wantRepo := r.Promote.Repo
	if sub == "revert" {
		wantRepo = r.Revert.Repo
	}
	if wantRepo {
		if repo = originSlug(ctx, paths); repo == "" {
			say(stderr, "crew: route: --repo needs an origin remote that is a GitHub owner/repo slug\n")
			return exitFailure
		}
	}
	if sub == "revert" {
		c := r.Revert
		err = routes.Revert(c.Engine, c.Tier, c.Cohort, repo, env)
	} else {
		c := r.Promote
		var rows []any
		if rows, err = rate.ReadStoreStrict(env.WithDefaults().Getenv); err != nil {
			say(stderr, "crew: route: ratings store unreadable, refusing to promote without its baseline: %v\n", err)
			return exitFailure
		}
		err = routes.Promote(c.Engine, c.Tier, c.Cohort, c.Class, repo, rows, env)
	}
	if code, failed := cmdFailure("route", err, stderr); failed {
		return code
	}
	return 0
}
