// Package base is `crew base`: the ref a worker's branch is compared against.
// Precedence: the base of the branch's own OPEN PR, else the task header's
// `base:`, else the default branch.
package base

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/gh"
	"github.com/noamsto/dispatcher/crew/internal/git"
)

// Options are the seams: the gh and git on PATH when nil. Dir is the worktree
// and must be the process cwd, which is where gh looks up the branch's PR.
type Options struct {
	GH  gh.Client
	Git git.Client
	Dir string
}

// Result is the resolved base: Ref is a full refs/remotes/... name, SHA the
// merge-base of HEAD and Ref.
type Result struct {
	Ref, SHA string
}

// Resolve reads the base of the worktree at o.Dir. A non-nil error is the
// refusal's message, ready for stderr.
func Resolve(ctx context.Context, o Options) (Result, error) {
	if o.GH == nil {
		o.GH = gh.Exec{}
	}
	if o.Git == nil {
		o.Git = git.Exec{}
	}
	stacked, err := stackedBase(ctx, o)
	if err != nil {
		return Result{}, err
	}
	ref, err := baseRef(ctx, o, stacked)
	if err != nil {
		return Result{}, err
	}
	if _, err := o.Git.Run(ctx, o.Dir, "show-ref", "--verify", "--quiet", ref); err != nil {
		return Result{}, fmt.Errorf("crew: base: %s does not exist", ref)
	}
	sha, err := o.Git.Run(ctx, o.Dir, "merge-base", "HEAD", ref)
	if err != nil || sha == "" {
		return Result{}, fmt.Errorf("crew: base: no merge base of HEAD and %s", ref)
	}
	return Result{Ref: ref, SHA: sha}, nil
}

// stackedBase is the parent branch the worker is stacked on, "" when none.
func stackedBase(ctx context.Context, o Options) (string, error) {
	out, err := o.GH.Run(ctx, "pr", "view", "--json", "baseRefName,state", "--jq", `select(.state == "OPEN") | .baseRefName`)
	switch {
	case err == nil:
		if out != "" {
			return out, nil
		}
	case noPR(err):
	default:
		return "", fmt.Errorf("crew: base: gh pr view failed: %s", reason(err))
	}
	return headerBase(ctx, o)
}

func noPR(err error) bool {
	var re *gh.RunError
	text := err.Error()
	if errors.As(err, &re) {
		text += re.Stderr
	}
	return strings.Contains(text, "no pull requests found")
}

func reason(err error) string {
	var re *gh.RunError
	if errors.As(err, &re) && strings.TrimSpace(re.Stderr) != "" {
		return strings.TrimSpace(re.Stderr)
	}
	return err.Error()
}

// headerBase is the first `base:` line of WORKER_TASK.md's header, which ends
// at the first blank line. A missing file or line is no stacked base.
func headerBase(ctx context.Context, o Options) (string, error) {
	top, err := o.Git.Run(ctx, o.Dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", fmt.Errorf("crew: base: git rev-parse --show-toplevel failed: %v", err)
	}
	if top == "" {
		return "", errors.New("crew: base: not in a git work tree")
	}
	f, err := os.Open(filepath.Join(top, "WORKER_TASK.md"))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("crew: base: cannot read WORKER_TASK.md: %v", err)
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			break
		}
		if v, ok := strings.CutPrefix(line, "base: "); ok {
			return strings.TrimSpace(v), nil
		}
	}
	if err := sc.Err(); err != nil {
		return "", fmt.Errorf("crew: base: cannot read WORKER_TASK.md: %v", err)
	}
	return "", nil
}

// baseRef fetches a stacked base, or names the default branch's remote ref.
// The value is data: it is validated and passed as a git argument, never to a
// shell, and never as an option.
func baseRef(ctx context.Context, o Options, stacked string) (string, error) {
	if stacked == "" {
		sym, err := o.Git.Run(ctx, o.Dir, "symbolic-ref", "refs/remotes/origin/HEAD")
		if err == nil && strings.HasPrefix(sym, "refs/remotes/origin/") && len(sym) > len("refs/remotes/origin/") {
			return sym, nil
		}
		return "refs/remotes/origin/main", nil
	}
	if strings.HasPrefix(stacked, "-") || strings.HasPrefix(stacked, "+") || strings.Contains(stacked, ":") {
		return "", fmt.Errorf("crew: base: '%s' is not a plain branch name", stacked)
	}
	if _, err := o.Git.Run(ctx, o.Dir, "check-ref-format", "--branch", stacked); err != nil {
		return "", fmt.Errorf("crew: base: '%s' is not a plain branch name", stacked)
	}
	if _, err := o.Git.Run(ctx, o.Dir, "fetch", "-q", "origin", "+refs/heads/"+stacked+":refs/remotes/origin/"+stacked); err != nil {
		return "", fmt.Errorf("crew: base: cannot fetch '%s' from origin", stacked)
	}
	return "refs/remotes/origin/" + stacked, nil
}
