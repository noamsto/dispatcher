package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/git"
	"github.com/noamsto/dispatcher/crew/internal/policy"
)

// readCrew is the crew a read names, --crew before the positional; reads is
// false for a call that is not one of the reads or hold/queue verbs that
// resolve a layout-2 crew outside a repo.
func readCrew(p crewArgs) (id string, reads bool) {
	t := p.typed
	switch {
	case p.sub == "roster":
		return cmp.Or(str(t.Roster.CrewFlag), t.Roster.Crew), true
	case p.sub == "log":
		return cmp.Or(str(t.Log.CrewFlag), t.Log.Crew), true
	case p.sub == "inbox":
		return cmp.Or(str(t.Inbox.CrewFlag), t.Inbox.Crew), true
	case p.sub == "peek":
		return cmp.Or(str(t.Peek.CrewFlag), t.Peek.Crew), true
	case p.sub == "rate":
		r := t.Rate
		return str(r.Crew), r.Report && !r.Pooled && !r.SweepAll && !r.Advise
	case p.sub == "retro":
		r := t.Retro
		return str(r.Crew), r.Report && !r.Draft && !r.Sweep && !r.All
	case p.cmd == "policy list":
		return str(t.Policy.List.CrewFlag), true
	case p.cmd == "hold list":
		return str(t.Hold.List.Crew), true
	case p.cmd == "hold due":
		return str(t.Hold.Due.Crew), true
	case p.cmd == "queue list":
		return str(t.Queue.List.Crew), true
	case p.cmd == "queue drop" || strings.HasPrefix(p.cmd, "queue drop "):
		return str(t.Queue.Drop.Crew), true
	}
	return "", false
}

// outsideCrew is the crew a read outside a repo resolves: the named one, else CREW_ID.
func outsideCrew(p crewArgs) (string, bool) {
	id, reads := readCrew(p)
	return cmp.Or(id, os.Getenv("CREW_ID")), reads
}

// notInRepoMessage is the refusal for a call outside a repo. A read naming a
// crew no state root knows is a layout-1 crew, which only its repo can resolve.
func notInRepoMessage(p crewArgs, state string) string {
	if id, reads := outsideCrew(p); reads && state != "" {
		_, err := bus.StatePaths(state).Crew(id)
		if errors.Is(err, bus.ErrNotRepo) {
			return fmt.Sprintf("crew: crew %s is repo-local (layout 1); run from its repo\n", id)
		}
		if bus.IsRefusal(err) {
			return fmt.Sprintf("crew: %v\n", err)
		}
	}
	return "crew: not in a git repo\n"
}

// homeWorktrees is the worktree list of the crew's home repo, empty when the
// crew has none, so an exited worker outside a repo reads as unresolved
// instead of failing the roster.
func homeWorktrees(ctx context.Context, state, crew string) func() (string, error) {
	return func() (string, error) {
		home, err := homePaths(state, crew)
		if errors.Is(err, errNoHomeRepo) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		return git.Worktrees(ctx, git.Exec{}, home.Common, "")
	}
}

// runPolicyListOutside lists the policies of the crew's home repo, or, for a
// crew registered outside a repo, of every repo its dispatch rows name.
func runPolicyListOutside(ctx context.Context, req policy.Request, state, crew string, o policy.Options, stdout, stderr io.Writer) int {
	home, err := homePaths(state, crew)
	switch {
	case err == nil:
		return policy.Run(ctx, req, home.Common, stdout, stderr, o)
	case !errors.Is(err, errNoHomeRepo):
		say(stderr, "crew: policy: %v\n", err)
		return exitFailure
	}
	commons, err := dispatchedCommons(state, crew, false)
	if err != nil {
		say(stderr, "crew: policy: %v\n", err)
		return exitFailure
	}
	return policyListAll(ctx, req, commons, o, stdout, stderr)
}

// dispatchedCommons is the git common dir of each repo the crew's dispatch
// rows name, in first-seen order. A repo that no longer resolves is skipped, or
// with keepGone kept under the path the row names.
func dispatchedCommons(state, crew string, keepGone bool) ([]string, error) {
	c, err := bus.StatePaths(state).Crew(crew)
	if err != nil {
		return nil, err
	}
	events, err := bus.ReadEvents(c.Log)
	if errors.Is(err, bus.ErrNoLog) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var commons []string
	for _, ev := range events {
		obj, _ := ev.Doc.(map[string]any)
		repo, _ := obj["repo"].(string)
		if ev.Kind != bus.KindDispatch || ev.CrewID != crew || repo == "" {
			continue
		}
		tag, err := bus.RepoTag(repo)
		if err != nil && !keepGone {
			continue
		}
		if err != nil {
			tag = repo
		}
		if slices.Contains(commons, tag) {
			continue
		}
		commons = append(commons, tag)
	}
	return commons, nil
}

// onceDefaults memoises read, so one invocation reads the owner's settings once
// however many repos it lists. A nil read stays nil.
func onceDefaults(read func() ([]string, error)) func() ([]string, error) {
	if read == nil {
		return nil
	}
	var (
		done bool
		defs []string
		err  error
	)
	return func() ([]string, error) {
		if !done {
			defs, err = read()
			done = true
		}
		return defs, err
	}
}

// crewRepos is the git common dir of each repo a layout-2 crew worked in: the
// ones its dispatch rows name, else its home repo, else none.
func crewRepos(state, crew string) ([]string, error) {
	commons, err := dispatchedCommons(state, crew, true)
	if err != nil || len(commons) > 0 {
		return commons, err
	}
	home, err := homePaths(state, crew)
	if errors.Is(err, errNoHomeRepo) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return []string{home.Common}, nil
}

// policyListAll is `policy list` over several repos: one merged array for
// --json, one merged stream for --brief, and the default form with each
// policy's first line prefixed by its repo.
func policyListAll(ctx context.Context, req policy.Request, commons []string, o policy.Options, stdout, stderr io.Writer) int {
	code := 0
	if req.JSON {
		all := []any{}
		o.Defaults = onceDefaults(o.Defaults)
		for _, common := range commons {
			elems, warnings, err := policy.ListJSON(common, o)
			for _, w := range warnings {
				say(stderr, "crew: policy: %s\n", w)
			}
			if err != nil {
				say(stderr, "crew: policy: %v\n", err)
				code = exitFailure
				continue
			}
			all = append(all, elems...)
		}
		if err := json.NewEncoder(stdout).Encode(all); err != nil {
			say(stderr, "crew: policy: %v\n", err)
			return exitFailure
		}
		return code
	}
	printed := false
	for _, common := range commons {
		var out bytes.Buffer
		if c := policy.Run(ctx, req, common, &out, stderr, o); c != 0 {
			code = c
			continue
		}
		if out.String() == "no standing policy in this repo\n" {
			continue
		}
		printed = printed || out.Len() > 0
		label := policy.RepoLabel(common)
		for line := range strings.Lines(out.String()) {
			if req.Brief && strings.TrimSpace(line) == "" {
				continue
			}
			if req.Brief || !strings.HasPrefix(line, " ") {
				line = label + ": " + line
			}
			_, _ = io.WriteString(stdout, line)
		}
	}
	if !printed && !req.Brief && code == 0 {
		say(stdout, "no standing policy in this repo\n")
	}
	return code
}
