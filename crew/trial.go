package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/classes"
	"github.com/noamsto/dispatcher/crew/internal/git"
	"github.com/noamsto/dispatcher/crew/internal/routes"
)

// repoSlugRe rejects what git.RepoSlug leaves of a credentialed or non-GitHub
// origin, so a token never reaches the state file or the bus.
var repoSlugRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// runTrial runs `crew trial start|stop|status`. A bus announcement that fails
// after the save is a warning: the state file is the truth.
func runTrial(ctx context.Context, parsed crewArgs, env classes.Env, paths bus.Paths, stdout, stderr io.Writer) int {
	switch strings.Fields(parsed.cmd)[1] {
	case "start":
		c := parsed.typed.Trial.Start
		spec := routes.StartSpec{Engine: c.Engine, Tier: c.Tier, Cohort: c.Cohort.Filter, PerArm: c.PerArm, MaxDays: c.MaxDays}
		for _, arm := range strings.Split(c.Arms, ",") {
			spec.Arms = append(spec.Arms, strings.TrimPrefix(strings.TrimSpace(arm), "@"))
		}
		if c.Repo {
			out, err := git.Origin(ctx, git.Exec{}, paths.Common)
			if err != nil {
				say(stderr, "crew: trial: %v\n", err)
				return exitFailure
			}
			if spec.Repo = git.RepoSlug(strings.TrimSpace(out)); !repoSlugRe.MatchString(spec.Repo) {
				say(stderr, "crew: trial: --repo needs an origin remote that is a GitHub owner/repo slug\n")
				return exitFailure
			}
		}
		t, err := routes.Start(spec, env)
		if code, failed := trialFailure(err, stderr); failed {
			return code
		}
		say(stdout, "routing trial %s started (stop: crew trial stop %s)\n", t.ID, t.ID)
		return 0
	case "stop":
		id := parsed.typed.Trial.Stop.ID
		_, err := routes.Stop(id, env)
		if code, failed := trialFailure(err, stderr); failed {
			return code
		}
		say(stdout, "routing trial %s stopped\n", id)
		return 0
	}
	c := parsed.typed.Trial.Status
	trials, warnings, err := routes.Status(c.ID, env)
	for _, w := range warnings {
		say(stderr, "crew: trial: %s\n", w)
	}
	if err != nil {
		say(stderr, "crew: trial: %v\n", err)
		return exitFailure
	}
	exit := 0
	if len(warnings) > 0 {
		exit = exitFailure
	}
	if c.JSON {
		if trials == nil {
			trials = []routes.Trial{}
		}
		b, err := json.Marshal(trials)
		if err != nil {
			say(stderr, "crew: trial: %v\n", err)
			return exitFailure
		}
		say(stdout, "%s\n", b)
		return exit
	}
	for _, t := range trials {
		scope := "all repos"
		if t.Repo != nil {
			scope = *t.Repo
		}
		arms := make([]string, 0, len(t.Arms))
		for _, arm := range t.Arms {
			arms = append(arms, arm+"="+t.ArmModels[arm])
		}
		say(stdout, "routing trial %s  %s  %s %s  cohort %s  %s  arms %s  started %s  committed %d  refused %d\n",
			t.ID, t.State, t.Engine, t.Tier, t.Cohort, scope, strings.Join(arms, ","),
			time.UnixMilli(t.StartedTS).UTC().Format(time.RFC3339), len(t.Committed), t.Refused)
	}
	return exit
}

// trialFailure reports err on stderr; failed is false for no error and for an
// announcement that failed after the save, which only warns.
func trialFailure(err error, stderr io.Writer) (code int, failed bool) {
	if err == nil {
		return 0, false
	}
	if ae := (*routes.AnnounceError)(nil); errors.As(err, &ae) {
		say(stderr, "crew: trial: warning: %v\n", err)
		return 0, false
	}
	if bus.IsRefusal(err) {
		say(stderr, "crew: %v\n", err)
		return exitFailure, true
	}
	say(stderr, "crew: trial: %v\n", err)
	return exitFailure, true
}
