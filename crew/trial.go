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
	"github.com/noamsto/dispatcher/crew/internal/rate"
	"github.com/noamsto/dispatcher/crew/internal/routes"
)

// repoSlugRe rejects what git.RepoSlug leaves of a credentialed or non-GitHub
// origin, so a token never reaches the state file or the bus.
var repoSlugRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// trialRefRe is what dispatch passes as --ref: a GitHub issue or a Linear id.
var trialRefRe = regexp.MustCompile(`^(#[1-9][0-9]*|[A-Z][A-Z0-9]*-[1-9][0-9]*)$`)

// exitTrialState is `crew trial held`'s status for an unreadable route-state,
// apart from 1 (not held), so dispatch can fall back instead of refusing.
const exitTrialState = 2

// runTrial runs `crew trial start|stop|status` and the hidden assignment
// subcommands dispatch drives: match, assign, commit, release and held. A bus
// announcement that fails after the save is a warning: the state file is the
// truth.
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
			if spec.Repo = strings.ToLower(git.RepoSlug(strings.TrimSpace(out))); !repoSlugRe.MatchString(spec.Repo) {
				say(stderr, "crew: trial: --repo needs an origin remote that is a GitHub owner/repo slug\n")
				return exitFailure
			}
		}
		t, err := routes.Start(spec, env)
		if code, failed := cmdFailure("trial", err, stderr); failed {
			return code
		}
		say(stdout, "routing trial %s started (stop: crew trial stop %s)\n", t.ID, t.ID)
		return 0
	case "stop":
		id := parsed.typed.Trial.Stop.ID
		_, err := routes.Stop(id, env)
		if code, failed := cmdFailure("trial", err, stderr); failed {
			return code
		}
		say(stdout, "routing trial %s stopped\n", id)
		return 0
	case "match":
		return runTrialMatch(ctx, parsed.typed.Trial.Match, env, paths, stdout, stderr)
	case "assign":
		return runTrialAssign(ctx, parsed.typed.Trial.Assign, env, paths, stdout, stderr)
	case "commit":
		if _, err := routes.Commit(parsed.typed.Trial.Commit.Token, env); err != nil {
			say(stderr, "crew: trial: %v\n", err)
			return exitFailure
		}
		return 0
	case "release":
		if err := routes.Release(parsed.typed.Trial.Release.Token, env); err != nil {
			say(stderr, "crew: trial: %v\n", err)
			return exitFailure
		}
		return 0
	case "held":
		c := parsed.typed.Trial.Held
		ref, ok := trialRef(ctx, c.Ref, paths, stderr)
		if !ok {
			return exitUsage
		}
		token, held, warnings := routes.Held(c.Branch, c.Token, ref, env)
		if len(warnings) > 0 {
			for _, w := range warnings {
				say(stderr, "crew: trial: %s\n", w)
			}
			return exitTrialState
		}
		if !held {
			return exitFailure
		}
		say(stdout, "%s\n", token)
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
		views := make([]trialView, 0, len(trials))
		for _, t := range trials {
			v := trialView{Trial: t, Reserved: make([]reservedView, 0, len(t.Reserved))}
			for _, a := range t.Reserved {
				v.Reserved = append(v.Reserved, reservedView{Token: a.Token, Branch: a.Branch, TS: a.TS})
			}
			views = append(views, v)
		}
		b, err := json.Marshal(views)
		if err != nil {
			say(stderr, "crew: trial: %v\n", err)
			return exitFailure
		}
		say(stdout, "%s\n", b)
		return exit
	}
	rows, rowsErr := rate.ReadStoreStrict(env.WithDefaults().Getenv)
	if rowsErr != nil {
		say(stderr, "crew: trial: ratings store unreadable, per-arm counts unavailable: %v\n", rowsErr)
		exit = exitFailure
	}
	now := env.WithDefaults().Now().UnixMilli()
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
		if rowsErr != nil {
			continue
		}
		for _, a := range routes.Tally(t, rows, now) {
			say(stdout, "  %s\n", a.Line())
		}
	}
	return exit
}

// trialView is a trial as `status --json` prints it. A reservation's arm and
// draw stay unprinted until it commits.
type trialView struct {
	routes.Trial
	Reserved []reservedView `json:"reserved"`
}

type reservedView struct {
	Token  string `json:"token"`
	Branch string `json:"branch"`
	TS     int64  `json:"ts"`
}

// runTrialMatch always exits 0: a dispatch without a matching trial, or with
// unreadable state, proceeds untouched.
func runTrialMatch(ctx context.Context, c trialMatchCmd, env classes.Env, paths bus.Paths, stdout, stderr io.Writer) int {
	t, ok, warnings := routes.Match(c.Engine, c.Tier, c.Cohort, originSlug(ctx, paths), env)
	for _, w := range warnings {
		say(stderr, "crew: trial: %s\n", w)
	}
	if !ok {
		return 0
	}
	b, err := json.Marshal(struct {
		ID        string            `json:"id"`
		Arms      []string          `json:"arms"`
		ArmModels map[string]string `json:"arm_models"`
	}{t.ID, t.Arms, t.ArmModels})
	if err != nil {
		say(stderr, "crew: trial: %v\n", err)
		return 0
	}
	say(stdout, "%s\n", b)
	return 0
}

// originSlug is the origin's GitHub owner/repo slug, lowercased because GitHub
// matches both case-insensitively; "" for none.
func originSlug(ctx context.Context, paths bus.Paths) string {
	out, err := git.Origin(ctx, git.Exec{}, paths.Common)
	if err != nil {
		return ""
	}
	if slug := git.RepoSlug(strings.TrimSpace(out)); repoSlugRe.MatchString(slug) {
		return strings.ToLower(slug)
	}
	return ""
}

// trialRef canonicalises a --ref to "<repo> <ref>", so the same issue number in
// two repos is two refs. Without an origin slug the common git dir names the
// repo: the state file is per machine. ok is false for a malformed ref.
func trialRef(ctx context.Context, raw string, paths bus.Paths, stderr io.Writer) (ref string, ok bool) {
	if raw == "" {
		return "", true
	}
	if !trialRefRe.MatchString(raw) {
		say(stderr, "crew: trial: --ref takes #<issue number> or a Linear id like ENG-123\n")
		return "", false
	}
	repo := originSlug(ctx, paths)
	if repo == "" {
		repo = paths.Common
	}
	// The space keeps o/rE+NG-7 apart from o/r+ENG-7: neither a slug nor a ref
	// contains one.
	return repo + " " + raw, true
}

func runTrialAssign(ctx context.Context, c trialAssignCmd, env classes.Env, paths bus.Paths, stdout, stderr io.Writer) int {
	armModels := map[string]string{}
	for _, pair := range strings.Split(c.ArmModels, ",") {
		k, v, ok := strings.Cut(pair, "=")
		if !ok || k == "" || v == "" {
			armModels = nil
			break
		}
		armModels[k] = v
	}
	if len(armModels) != 2 {
		say(stderr, "crew: trial: --arm-models takes a=model,b=model\n")
		return exitUsage
	}
	if c.Token == "" {
		say(stderr, "crew: trial: --token is required\n")
		return exitUsage
	}
	ref, ok := trialRef(ctx, c.Ref, paths, stderr)
	if !ok {
		return exitUsage
	}
	a, err := routes.Assign(c.ID, c.Branch, c.Token, ref, c.Cohort, armModels, env)
	if err != nil {
		say(stderr, "crew: trial: %v\n", err)
		return exitFailure
	}
	b, err := json.Marshal(struct {
		ID    string `json:"id"`
		Token string `json:"token"`
		Arm   string `json:"arm"`
		Draw  string `json:"draw"`
	}{c.ID, a.Token, a.Arm, a.Draw})
	if err != nil {
		say(stderr, "crew: trial: %v\n", err)
		return exitFailure
	}
	say(stdout, "%s\n", b)
	return 0
}

// cmdFailure reports err on stderr as crew's cmd command; failed is false for
// no error and for an announcement that failed after the save, which only warns.
func cmdFailure(cmd string, err error, stderr io.Writer) (code int, failed bool) {
	if err == nil {
		return 0, false
	}
	if ae := (*routes.AnnounceError)(nil); errors.As(err, &ae) {
		say(stderr, "crew: %s: warning: %v\n", cmd, err)
		return 0, false
	}
	if bus.IsRefusal(err) {
		say(stderr, "crew: %v\n", err)
		return exitFailure, true
	}
	say(stderr, "crew: %s: %v\n", cmd, err)
	return exitFailure, true
}
