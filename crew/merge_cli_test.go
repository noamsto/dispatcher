package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/policy"
)

// mergeRepoRun runs argv through run() with a caller cwd, so --repo can be told
// to resolve somewhere else.
func mergeRepoRun(t *testing.T, cwd string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	// merge --repo now chdirs for real, so gh resolves the path; restore the
	// process cwd after each call or a later test's relative data dirs break.
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.Chdir(old); err != nil {
			t.Fatalf("restore cwd: %v", err)
		}
	}()
	var out, errb bytes.Buffer
	code = run(context.Background(), args, &out, &errb, env{getwd: func() (string, error) { return cwd, nil }})
	return code, out.String(), errb.String()
}

// clearMergeRepoEnv drops the session markers that would make a sender check
// refuse, and points state at a temp dir.
func clearMergeRepoEnv(t *testing.T) {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", filepath.Join(t.TempDir(), "state"))
	t.Setenv("HOME", t.TempDir())
	stubDispatchConfig(t, "echo '{}'")
	for _, k := range []string{"CREW_ID", "CREW_WORKER_ID", "CREW_ROLE_ID", "CREW_OVERSEER", "TMUX_PANE"} {
		t.Setenv(k, "")
	}
}

// ghStubOnPath puts a gh executable on a PATH that still carries git, so bus
// lookups work while gh (and forged, deliberately left off) is our stub.
func ghStubOnPath(t *testing.T, script string) {
	t.Helper()
	stubDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(stubDir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", stubDir+string(os.PathListSeparator)+filepath.Dir(gitPath))
}

// TestMergeRepoSingleRepoFlags refuses a --repo that is not a git work tree
// before any bus lookup.
func TestMergeRepoSingleRepoFlags(t *testing.T) {
	dir := t.TempDir()
	code, _, stderr := mergeRepoRun(t, dir, "merge", "7", "--repo", dir)
	if code != 1 || !strings.Contains(stderr, "is not a git work tree") {
		t.Fatalf("code = %d, stderr = %q", code, stderr)
	}
}

// TestMergeRepoLoadsPolicyFromPath proves --repo selects the policy of that
// repo's git common dir, not the cwd's.
func TestMergeRepoLoadsPolicyFromPath(t *testing.T) {
	repoA, _ := repoWithLog(t, nil, 0)
	repoB, _ := repoWithLog(t, nil, 0)
	clearMergeRepoEnv(t)
	// A failing gh keeps the second run off the network once the policy loads.
	ghStubOnPath(t, "#!/bin/sh\nexit 1\n")

	commonA := filepath.Join(repoA, ".git")
	_, realA, err := policy.Dir(commonA, os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	recA := policy.Record{Name: "night", Text: "merge when green", Repo: realA, By: "owner", Host: "h1", UID: os.Getuid(), TTY: "/dev/pts/9", At: "2026-11-19T01:02:03Z"}
	if err := policy.Write(commonA, recA, policy.DefaultOptions()); err != nil {
		t.Fatal(err)
	}

	code, _, stderr := mergeRepoRun(t, repoA, "merge", "7", "--repo", repoB, "--policy", "night")
	if code != 1 || !strings.Contains(stderr, "no standing policy or preset 'night' in this repo") {
		t.Fatalf("with only A's policy: code = %d, stderr = %q", code, stderr)
	}

	commonB := filepath.Join(repoB, ".git")
	_, realB, err := policy.Dir(commonB, os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	recB := recA
	recB.Repo = realB
	if err := policy.Write(commonB, recB, policy.DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	code, _, stderr = mergeRepoRun(t, repoA, "merge", "7", "--repo", repoB, "--policy", "night")
	if code != 1 || !strings.Contains(stderr, "gh pr view failed") {
		t.Fatalf("B's policy should be in force and the gh stub reached: code = %d, stderr = %q", code, stderr)
	}
}

// TestMergeRepoRunsGhInPath pins that --repo makes the gh calls run inside
// <path>: gh's own cwd, not the caller's, is what names the repository.
func TestMergeRepoRunsGhInPath(t *testing.T) {
	repoA, _ := repoWithLog(t, nil, 0)
	repoB, _ := repoWithLog(t, nil, 0)
	clearMergeRepoEnv(t)
	stubDir := t.TempDir()
	cwdLog := filepath.Join(stubDir, "cwd.log")
	t.Setenv("GH_CWD_LOG", cwdLog)
	writeStub(t, stubDir, "gh", "#!/bin/sh\npwd -P >>\"$GH_CWD_LOG\"\nexit 1\n")
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", stubDir+string(os.PathListSeparator)+filepath.Dir(gitPath))
	// t.Chdir restores the process cwd after run chdirs into --repo.
	t.Chdir(repoA)

	var stdout, stderr bytes.Buffer
	_ = run(context.Background(), []string{"merge", "7", "--repo", repoB, "--dry-run"}, &stdout, &stderr, env{getwd: func() (string, error) { return repoA, nil }})
	got := strings.Fields(stubLog(t, cwdLog))
	if len(got) == 0 || got[0] != repoB {
		t.Fatalf("gh cwd %v, want %s (stderr %q)", got, repoB, stderr.String())
	}
}

// TestMergeRepoLoadsPathsFromPath proves --repo selects that repo's bus log:
// B's pr_open row is found, A's absence refuses.
func TestMergeRepoLoadsPathsFromPath(t *testing.T) {
	repoA, _ := repoWithLog(t, nil, 0)
	repoB, _ := repoWithLog(t, nil, 0)
	ghStubOnPath(t, `#!/bin/sh
case "$*" in
  "pr view 7 --json "*) printf '%s' '{"state":"OPEN","isDraft":false,"mergeable":"MERGEABLE","headRefOid":"abc123","baseRefName":"main","url":"https://github.com/o/r/pull/7","statusCheckRollup":[{"__typename":"CheckRun","name":"check","status":"COMPLETED","conclusion":"SUCCESS"}]}' ;;
  "api --paginate repos/{owner}/{repo}/commits/main/check-runs?per_page=100 "*) : ;;
  *) exit 1 ;;
esac
`)
	clearMergeRepoEnv(t)

	row := `{"ts":1,"crew_id":"c1","from":"worker:feat/x#s1-1","to":"dispatcher:c1","kind":"status","body":{"state":"pr_open","detail":"AC1 pass(bats)","pr_url":"https://github.com/o/r/pull/7"}}` + "\n"
	logB := filepath.Join(repoB, ".git", "crew", "events.jsonl")
	if err := os.MkdirAll(filepath.Dir(logB), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logB, []byte(row), 0o644); err != nil {
		t.Fatal(err)
	}

	code, stdout, stderr := mergeRepoRun(t, repoA, "merge", "7", "--repo", repoB, "--crew", "c1", "--dry-run")
	if code != 0 || !strings.Contains(stdout, "validates") {
		t.Fatalf("--repo B: code = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}

	code, _, stderr = mergeRepoRun(t, repoA, "merge", "7", "--repo", repoA, "--crew", "c1", "--dry-run")
	if code != 1 || !strings.Contains(stderr, "no pr_open ledger") {
		t.Fatalf("--repo A: code = %d, stderr = %q", code, stderr)
	}
}

// TestMergeRepoEmptyRefused pins that `--repo=` (empty) is refused with the
// merge usage instead of silently merging in the caller's repo.
func TestMergeRepoEmptyRefused(t *testing.T) {
	repo, _ := repoWithLog(t, nil, 0)
	clearMergeRepoEnv(t)
	code, _, stderr := mergeRepoRun(t, repo, "merge", "7", "--repo=")
	if code != 1 || !strings.Contains(stderr, "usage: crew merge") {
		t.Fatalf("code = %d, stderr = %q, want the merge usage", code, stderr)
	}
}

// TestMergeWaiveCheckFlagWired pins that --waive-check reaches merge: a worker
// session is refused, and a repeated key is refused as given twice.
func TestMergeWaiveCheckFlagWired(t *testing.T) {
	repo, _ := repoWithLog(t, nil, 0)
	clearMergeRepoEnv(t)

	t.Setenv("CREW_WORKER_ID", "worker:feat/x#s1-1")
	code, _, stderr := mergeRepoRun(t, repo, "merge", "7", "--waive-check", "darwin=built on mac1, ok")
	if code != 1 || !strings.Contains(stderr, "refusing --waive-check") {
		t.Fatalf("worker session: code = %d, stderr = %q, want refusing --waive-check", code, stderr)
	}

	t.Setenv("CREW_WORKER_ID", "")
	code, _, stderr = mergeRepoRun(t, repo, "merge", "7", "--waive-check", "darwin=a,b", "--waive-check", "darwin=c")
	if code != 1 || !strings.Contains(stderr, "given twice") {
		t.Fatalf("repeated key: code = %d, stderr = %q, want given twice", code, stderr)
	}
}

// TestMergeDefaultPresetGrant proves a preset on by default resolves to a
// grant: the merge goes on to gh, which fails, instead of refusing on policy.
func TestMergeDefaultPresetGrant(t *testing.T) {
	repo, _ := repoWithLog(t, nil, 0)
	clearMergeRepoEnv(t)
	stubPolicyDefaults(t, `["merge-on-green"]`)
	ghStubOnPath(t, "#!/bin/sh\nexit 1\n")
	code, _, stderr := mergeRepoRun(t, repo, "merge", "7", "--policy", "merge-on-green")
	if code != 1 || strings.Contains(stderr, "is not in force") || !strings.Contains(stderr, "gh pr view failed") {
		t.Fatalf("code = %d, stderr = %q", code, stderr)
	}
}
