// Package ciwait is `crew ci wait`: block until a PR's required checks are all
// green, one check fails, or the timeout passes. A check the base branch does
// not require never holds the wait while it is still running. A forged watch
// stream is only a wake hint: every wake re-reads the PR, and the read
// decides. The timer is the backstop and the only wake when forged is absent
// or its stream ends.
package ciwait

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/gh"
	"github.com/noamsto/dispatcher/crew/internal/git"
	"github.com/noamsto/dispatcher/crew/internal/required"
)

const (
	exitFailure  = 1
	exitTimeout  = 3
	exitConflict = 4

	DefaultTimeout  = 30 * time.Minute
	DefaultInterval = 5 * time.Minute
)

// Watch starts the wake source for one PR. The channel receives a hint per
// event and is never closed (nil: no wake source); stop ends the source and
// waits for it.
type Watch func(ctx context.Context, repo, pr string) (events <-chan struct{}, stop func())

// Options are the seams: nil Watch, After or Now take the real ones.
type Options struct {
	GH    gh.Client
	Git   git.Client
	Dir   string
	Watch Watch
	After func(d time.Duration) <-chan time.Time
	Now   func() time.Time
}

// Request is the parsed command line; Repo and Head may be empty.
type Request struct {
	PR, Repo, Head    string
	Timeout, Interval time.Duration
	Ignore            []string // check names skipped in classification
}

// Check is one statusCheckRollup entry: a CheckRun or a StatusContext.
type Check struct {
	Typename   string `json:"__typename"`
	Name       string `json:"name"`
	Context    string `json:"context"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	State      string `json:"state"`
}

// Rollup is a PR's statusCheckRollup.
type Rollup = []Check

type rollup struct {
	State             string `json:"state"`
	Mergeable         string `json:"mergeable"`
	HeadRefOid        string `json:"headRefOid"`
	BaseRefName       string `json:"baseRefName"`
	StatusCheckRollup Rollup `json:"statusCheckRollup"`
}

type verdict int

const (
	waiting verdict = iota
	passed
	failed
	conflicting
)

// Run waits for PR checks. Exit 0: every required check green; a check the
// base does not require may still be running, and is named in the output. 1: a
// check failed, the PR is closed, bad usage, an unreadable PR on the first read, or timed out with
// the latest read failed. 3: timed out with checks pending. 4: the PR conflicts
// with its base, so no green could merge.
func Run(ctx context.Context, req Request, stdout, stderr io.Writer, o Options) int {
	if n, err := strconv.Atoi(req.PR); err != nil || n <= 0 {
		say(stderr, "crew: ci wait: PR number needed\n")
		return exitFailure
	}
	repo := req.Repo
	if repo == "" {
		var err error
		if repo, err = originRepo(ctx, o); err != nil {
			say(stderr, "crew: ci wait: pass --repo owner/name (%v)\n", err)
			return exitFailure
		}
	}
	after, now := o.After, o.Now
	if after == nil {
		after = time.After
	}
	if now == nil {
		now = time.Now
	}
	watch := o.Watch
	if watch == nil {
		watch = StartForgedWatch
	}

	// Started before the first read so an event landing during it is not lost.
	events, stop := watch(ctx, repo, req.PR)
	defer stop()

	start := now()
	dctx, cancel := context.WithDeadline(ctx, time.Now().Add(req.Timeout))
	defer cancel()
	// Memoised per base on success; an error is retried on the next poll and
	// said once per distinct text. dctx, not the poll's readCtx: the rules are
	// not served from forged's cache.
	var (
		requiredSet  required.Set
		requiredBase string
		noneBase     string // a base known to require nothing: settled, not retried
		warned       string
	)
	lookup := func(base string) (required.Set, error) {
		if requiredSet != nil && requiredBase == base {
			return requiredSet, nil
		}
		if noneBase == base {
			return nil, required.ErrNoneRequired
		}
		set, err := required.Contexts(dctx, o.GH, repo, base)
		if err != nil {
			if errors.Is(err, required.ErrNoneRequired) {
				noneBase = base
			}
			if msg := err.Error(); msg != warned {
				warned = msg
				say(stderr, "crew: ci wait: required checks of %s unreadable: %v; waiting for every check\n", base, err)
			}
			return set, err
		}
		requiredSet, requiredBase = set, base
		return set, nil
	}
	var lastErr error
	for first := true; ; first = false {
		readCtx := gh.Cached(dctx)
		if first {
			readCtx = dctx
		}
		out, err := o.GH.Run(readCtx, "pr", "view", req.PR, "--repo", repo, "--json", "state,mergeable,headRefOid,baseRefName,statusCheckRollup")
		switch {
		case err != nil && dctx.Err() != nil && ctx.Err() == nil:
			// Cut at the deadline: the timeout path below reports it. Only a
			// hang on the first read leaves the checks unknown; later cuts
			// keep what the last good read said.
			if first {
				lastErr = err
			}
		case err != nil && first:
			say(stderr, "crew: ci wait: cannot read PR %s in %s: %v\n", req.PR, repo, err)
			return exitFailure
		case err != nil:
			say(stderr, "crew: ci wait: read failed: %v\n", err)
			lastErr = err
		default:
			lastErr = nil
			v, detail, jerr := judge(out, req.Head, req.Ignore, lookup)
			if jerr != nil {
				say(stderr, "crew: ci wait: %v\n", jerr)
				return exitFailure
			}
			switch v {
			case passed:
				if detail == "" {
					detail = "all checks passed"
				}
				say(stdout, "PR %s: %s\n", req.PR, detail)
				return 0
			case failed:
				say(stdout, "PR %s: %s\n", req.PR, detail)
				return exitFailure
			case conflicting:
				say(stderr, "crew: ci wait: PR %s %s in %s\n", req.PR, detail, repo)
				return exitConflict
			case waiting:
			}
		}

		remaining := req.Timeout - now().Sub(start)
		if remaining <= 0 || dctx.Err() != nil && ctx.Err() == nil {
			if lastErr != nil {
				say(stderr, "crew: ci wait: checks unknown after %s: last read failed: %v\n", req.Timeout, lastErr)
				return exitFailure
			}
			say(stdout, "PR %s: checks still pending after %s\n", req.PR, req.Timeout)
			return exitTimeout
		}
		select {
		case <-events:
		case <-after(min(req.Interval, remaining)):
		case <-ctx.Done():
			return exitFailure
		}
	}
}

// judge classifies one read. A head other than want is pending: the checks
// belong to a commit that has been superseded. lookup reads the required
// contexts of a base; a required context with no check on the head yet keeps
// the read waiting, and a lookup error keeps every pending check blocking.
func judge(out, want string, ignore []string, lookup func(base string) (required.Set, error)) (verdict, string, error) {
	var r rollup
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		return waiting, "", fmt.Errorf("unreadable PR: %w", err)
	}
	if r.State != "OPEN" {
		return failed, "is " + strings.ToLower(r.State), nil
	}
	if want != "" && r.HeadRefOid != want {
		return waiting, "", nil
	}
	if Conflicting(r.Mergeable) {
		return conflicting, "conflicts with its base", nil
	}
	if detail, ok := FailedCheck(r.StatusCheckRollup, ignore); ok {
		return failed, detail, nil
	}
	var pending, present []string
	considered := 0
	for _, c := range r.StatusCheckRollup {
		name, result, done := c.outcome()
		if slices.Contains(ignore, name) {
			continue
		}
		considered++
		present = append(present, name)
		if (result == "SUCCESS" || result == "NEUTRAL" || result == "SKIPPED") && done {
			continue
		}
		if !slices.Contains(pending, name) {
			pending = append(pending, name)
		}
	}
	if considered == 0 {
		return waiting, "", nil
	}
	if len(pending) == 0 {
		if set, err := lookup(r.BaseRefName); err == nil && len(missingRequired(set, present, ignore)) > 0 {
			return waiting, "", nil
		}
		return passed, "", nil
	}
	set, err := lookup(r.BaseRefName)
	if err != nil {
		return waiting, "", nil
	}
	for _, name := range pending {
		if set[name] {
			return waiting, "", nil
		}
	}
	if len(missingRequired(set, present, ignore)) > 0 {
		return waiting, "", nil
	}
	return passed, fmt.Sprintf("all required checks passed; still running, not required by %s: %s", r.BaseRefName, strings.Join(pending, ", ")), nil
}

// missingRequired returns the required contexts that have no check on the
// head yet, skipping ignored names, in sorted order.
func missingRequired(set required.Set, present, ignore []string) []string {
	var missing []string
	for name := range set {
		if slices.Contains(ignore, name) || slices.Contains(present, name) {
			continue
		}
		missing = append(missing, name)
	}
	slices.Sort(missing)
	return missing
}

// Conflicting reports whether a PR's mergeable field says it conflicts with
// its base.
func Conflicting(mergeable string) bool { return mergeable == "CONFLICTING" }

// FailedCheck returns the first non-ignored check that ended in a failing
// result, as "check <name>: <result>".
func FailedCheck(r Rollup, ignore []string) (detail string, failed bool) {
	for _, c := range r {
		name, result, _ := c.outcome()
		if slices.Contains(ignore, name) {
			continue
		}
		if failingResult(result) {
			return fmt.Sprintf("check %s: %s", name, strings.ToLower(result)), true
		}
	}
	return "", false
}

// FailedChecks returns the names of all non-ignored checks that ended in a
// failing result, in rollup order.
func FailedChecks(r Rollup, ignore []string) []string {
	var names []string
	for _, c := range r {
		name, result, _ := c.outcome()
		if !slices.Contains(ignore, name) && failingResult(result) {
			names = append(names, name)
		}
	}
	return names
}

func failingResult(result string) bool {
	switch result {
	case "FAILURE", "TIMED_OUT", "CANCELLED", "ACTION_REQUIRED", "STARTUP_FAILURE", "STALE", "ERROR":
		return true
	}
	return false
}

// outcome normalises a CheckRun and a StatusContext to name, result and
// whether the result is final.
func (c Check) outcome() (name, result string, done bool) {
	if c.Typename == "StatusContext" {
		return c.Context, c.State, c.State != "PENDING" && c.State != "EXPECTED"
	}
	return c.Name, c.Conclusion, c.Status == "COMPLETED"
}

// originRepo is owner/name from the origin remote, as pr-watch derives it.
func originRepo(ctx context.Context, o Options) (string, error) {
	g := o.Git
	if g == nil {
		g = git.Exec{}
	}
	url, err := g.Run(ctx, o.Dir, "config", "--get", "remote.origin.url")
	if err != nil || url == "" {
		return "", fmt.Errorf("no origin remote")
	}
	path := strings.TrimSuffix(url, ".git")
	if _, rest, ok := strings.Cut(path, "://"); ok {
		_, path, _ = strings.Cut(rest, "/")
	} else if _, rest, ok := strings.Cut(path, ":"); ok {
		path = rest
	}
	if strings.Count(path, "/") != 1 {
		return "", fmt.Errorf("origin %q is not owner/name", url)
	}
	return path, nil
}

// StartForgedWatch runs `forged watch -R repo --pr pr` unfiltered as a child;
// any output line is a wake hint. With no forged, or once the stream ends, it
// stays silent and the timer carries the wait.
func StartForgedWatch(ctx context.Context, repo, pr string) (<-chan struct{}, func()) {
	events := make(chan struct{}, 1)
	noop := func() {}
	if _, err := exec.LookPath("forged"); err != nil {
		return events, noop
	}
	ctx, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(ctx, "forged", "watch", "-R", repo, "--pr", pr)
	cmd.WaitDelay = 2 * time.Second
	pipe, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		cancel()
		return events, noop
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		sc := bufio.NewScanner(pipe)
		for sc.Scan() {
			select {
			case events <- struct{}{}:
			default:
			}
		}
		// A broken stream is silent, like an absent forged: the timer carries on.
		_ = sc.Err()
		_ = cmd.Wait()
	}()
	return events, func() {
		cancel()
		<-done
	}
}

func say(w io.Writer, format string, args ...any) { _, _ = fmt.Fprintf(w, format, args...) }
