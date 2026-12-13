package base

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/gh"
	"github.com/noamsto/dispatcher/crew/internal/gh/ghtest"
	"github.com/noamsto/dispatcher/crew/internal/git"
	"github.com/noamsto/dispatcher/crew/internal/git/gittest"
)

// rig is a worktree with a task doc and scripted gh and git. fetchFails makes
// the fetch of any branch fail.
type rig struct {
	pr         string // gh's answer
	ghErr      error
	header     string // WORKER_TASK.md text, "" for none
	originHead string // symbolic-ref answer, "" for unset
	fetchFails bool
	noRevParse bool
	headerDir  bool // WORKER_TASK.md is a directory
	longHeader bool // a header line over the scanner limit
}

func (r rig) resolve(t *testing.T) (Result, *gittest.Fake, error) {
	t.Helper()
	dir := t.TempDir()
	switch {
	case r.headerDir:
		if err := os.Mkdir(filepath.Join(dir, "WORKER_TASK.md"), 0o755); err != nil {
			t.Fatal(err)
		}
	case r.longHeader:
		if err := os.WriteFile(filepath.Join(dir, "WORKER_TASK.md"), []byte("x: "+strings.Repeat("a", 1<<17)+"\nbase: p\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	case r.header != "":
		if err := os.WriteFile(filepath.Join(dir, "WORKER_TASK.md"), []byte(r.header), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	g := &ghtest.Fake{Func: func([]string) (string, error) { return r.pr, r.ghErr }}
	gt := &gittest.Fake{Func: func(_ string, args []string) (string, error) {
		switch args[0] {
		case "rev-parse":
			if r.noRevParse {
				return "", &git.ExitError{Code: 128}
			}
			return dir, nil
		case "check-ref-format":
			if strings.HasPrefix(args[2], "-") || strings.ContainsAny(args[2], " ~^?*[\\") || strings.Contains(args[2], "..") {
				return "", &git.ExitError{Code: 1}
			}
			return args[2], nil
		case "fetch":
			if r.fetchFails {
				return "", &git.ExitError{Code: 128}
			}
			return "", nil
		case "symbolic-ref":
			if r.originHead == "" {
				return "", &git.ExitError{Code: 128}
			}
			return r.originHead, nil
		case "show-ref":
			return "", nil
		case "merge-base":
			return "sha-of-" + args[2], nil
		}
		return "", &git.ExitError{Code: 128}
	}}
	res, err := Resolve(context.Background(), Options{GH: g, Git: gt, Dir: dir})
	return res, gt, err
}

func TestResolve(t *testing.T) {
	const header = "tier: standard\nbase: parent\n\n## Task\nbase: nope\n"
	for _, tc := range []struct {
		name    string
		r       rig
		want    string
		fetched bool
	}{
		{"open own PR wins over the header", rig{pr: "feat/up", header: header}, "refs/remotes/origin/feat/up", true},
		{"closed or merged own PR is ignored", rig{pr: "", header: header}, "refs/remotes/origin/parent", true},
		{"no PR falls back to the header", rig{ghErr: &gh.RunError{Err: errors.New("exit status 1"), Stderr: "no pull requests found for branch x"}, header: header}, "refs/remotes/origin/parent", true},
		{"no header falls back to the default branch", rig{pr: "", header: "tier: standard\n", originHead: "refs/remotes/origin/trunk"}, "refs/remotes/origin/trunk", false},
		{"unset origin HEAD means main", rig{pr: ""}, "refs/remotes/origin/main", false},
		{"base in the body is not a header", rig{pr: "", header: "tier: x\n\nbase: late\n"}, "refs/remotes/origin/main", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, gt, err := tc.r.resolve(t)
			if err != nil {
				t.Fatal(err)
			}
			if res.Ref != tc.want || res.SHA != "sha-of-"+tc.want {
				t.Fatalf("got %+v, want ref %s", res, tc.want)
			}
			if b, ok := strings.CutPrefix(tc.want, "refs/remotes/origin/"); ok && tc.fetched {
				want := "fetch -q origin +refs/heads/" + b + ":refs/remotes/origin/" + b
				if !slices.ContainsFunc(gt.Calls(), func(c string) bool { return strings.HasSuffix(c, ": "+want) }) {
					t.Fatalf("calls %v lack %q", gt.Calls(), want)
				}
			}
		})
	}
}

func TestResolveRefuses(t *testing.T) {
	for _, tc := range []struct {
		name string
		r    rig
		want string
	}{
		{"gh error is fatal, header unused", rig{ghErr: &gh.RunError{Err: errors.New("exit status 1"), Stderr: "HTTP 502"}, header: "base: parent\n"}, "gh pr view failed: HTTP 502"},
		{"invalid ref name", rig{header: "base: a..b\n"}, "not a plain branch name"},
		{"rev-parse failure", rig{noRevParse: true}, "rev-parse --show-toplevel failed"},
		{"unreadable task doc", rig{headerDir: true}, "cannot read WORKER_TASK.md"},
		{"overlong header line", rig{longHeader: true}, "cannot read WORKER_TASK.md"},
		{"dash base", rig{header: "base: --upload-pack=x\n"}, "not a plain branch name"},
		{"plus base", rig{header: "base: +main\n"}, "not a plain branch name"},
		{"colon base", rig{header: "base: a:b\n"}, "not a plain branch name"},
		{"PR base is validated too", rig{pr: "-x"}, "not a plain branch name"},
		{"unfetchable base", rig{header: "base: gone\n", fetchFails: true}, "cannot fetch 'gone'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, gt, err := tc.r.resolve(t)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			for _, c := range gt.Calls() {
				if strings.Contains(c, ": fetch ") && !tc.r.fetchFails {
					t.Fatalf("a rejected base reached fetch: %s", c)
				}
			}
		})
	}
}
