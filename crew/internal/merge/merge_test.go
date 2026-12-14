package merge_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/acceptance"
	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/clock"
	"github.com/noamsto/dispatcher/crew/internal/gh"
	"github.com/noamsto/dispatcher/crew/internal/gh/ghtest"
	"github.com/noamsto/dispatcher/crew/internal/git/gittest"
	"github.com/noamsto/dispatcher/crew/internal/marks"
	"github.com/noamsto/dispatcher/crew/internal/merge"
	"github.com/noamsto/dispatcher/crew/internal/policy"
	"github.com/noamsto/dispatcher/crew/internal/prmon"
	"github.com/noamsto/dispatcher/crew/internal/reply"
	"github.com/noamsto/dispatcher/crew/internal/rereview"
	"github.com/noamsto/dispatcher/crew/internal/sender"
)

const (
	prURL     = "https://github.com/o/r/pull/7"
	viewIn    = "pr view 7 --json state,isDraft,mergeable,headRefOid,baseRefName,url,statusCheckRollup"
	runsIn    = "api --paginate repos/{owner}/{repo}/commits/main/check-runs?per_page=100 --jq .check_runs[] | [.name, .status, .conclusion, .details_url] | @tsv"
	mergeG    = "pr merge 7 --squash --match-head-commit abc123"
	okRoll    = `[{"__typename":"CheckRun","name":"check","status":"COMPLETED","conclusion":"SUCCESS"}]`
	okRuns    = "check\tcompleted\tsuccess\thttps://github.com/o/r/actions/runs/9/job/1\ndeploy\tin_progress\t\t"
	laterDone = `{"ts":2,"crew_id":"c1","from":"worker:feat/x#s1-1","to":"dispatcher:c1","kind":"status","body":{"state":"done"}}`
	okRow     = `{"ts":1,"crew_id":"c1","from":"worker:feat/x#s1-1","to":"dispatcher:c1","kind":"status","body":{"state":"pr_open","detail":"AC1 pass(bats)","pr_url":"` + prURL + `"}}`
)

const (
	fixedSeam    = `{"ts":1,"crew_id":"c1","from":"worker:feat/x#s1-1","to":"review:c1","kind":"msg","body":"{\"seam\":\"review\",\"review_high\":1,\"head\":\"aaa\"}"}`
	rereviewSeam = `{"ts":1,"crew_id":"c1","from":"worker:feat/x#s1-1","to":"review:c1","kind":"msg","body":"{\"seam\":\"review\",\"rereview\":true,\"head\":\"bbb\"}"}`
	waiverRow    = `{"ts":1,"crew_id":"c1","from":"dispatcher:c1","to":"worker:feat/x#s1-1","kind":"msg","body":"waive re-review"}`
)

// jobIn is the argv of the Actions jobs lookup a failing base check run costs.
func jobIn(id string) string {
	return "api repos/{owner}/{repo}/actions/jobs/" + id + " --jq [.runner_name, (.steps | length)] | @tsv"
}

const (
	jobURL    = "https://github.com/o/r/actions/runs/9/job/"
	runFailed = "deploy\tcompleted\tfailure\t" + jobURL
	// startedJob ran on a runner and failed; neverJob never got a runner.
	startedJob = "GitHub Actions 1000025092\t3"
	neverJob   = "\t0"
)

func view(state, draft, mergeable, roll string) string {
	return fmt.Sprintf(`{"state":%q,"isDraft":%s,"mergeable":%q,"headRefOid":"abc123","baseRefName":"main","url":%q,"statusCheckRollup":%s}`, state, draft, mergeable, prURL, roll)
}

func TestRun(t *testing.T) {
	tests := []struct {
		name      string
		view      string
		runs      string
		jobs      map[string]string
		log       string
		req       merge.Request
		code      int
		stderr    string
		stdout    string
		merged    bool
		noMerge   bool
		noJobCall bool
		msgs      int
	}{
		{name: "success", view: view("OPEN", "false", "MERGEABLE", okRoll), runs: okRuns, log: okRow, stdout: "released worker:feat/x#s1-1", merged: true, msgs: 1},
		{name: "draft", view: view("OPEN", "true", "MERGEABLE", okRoll), runs: okRuns, log: okRow, code: 1, stderr: "draft"},
		{name: "closed", view: view("CLOSED", "false", "MERGEABLE", okRoll), runs: okRuns, log: okRow, code: 1, stderr: "closed, not OPEN"},
		{name: "conflicting", view: view("OPEN", "false", "CONFLICTING", okRoll), runs: okRuns, log: okRow, code: 1, stderr: "conflicting"},
		{name: "unknown mergeable", view: view("OPEN", "false", "UNKNOWN", okRoll), runs: okRuns, log: okRow, code: 1, stderr: "still computing mergeability; retry"},
		{name: "pending head check", view: view("OPEN", "false", "MERGEABLE", `[{"__typename":"CheckRun","name":"check","status":"IN_PROGRESS","conclusion":""}]`), runs: okRuns, log: okRow, code: 1, stderr: "checks still running"},
		{name: "failed head check", view: view("OPEN", "false", "MERGEABLE", `[{"__typename":"CheckRun","name":"lint","status":"COMPLETED","conclusion":"FAILURE"}]`), runs: okRuns, log: okRow, code: 1, stderr: "head check lint is failure"},
		{name: "pending status context", view: view("OPEN", "false", "MERGEABLE", `[{"__typename":"StatusContext","context":"ci/x","state":"PENDING"}]`), runs: okRuns, log: okRow, code: 1, stderr: "checks still running"},
		{name: "skipped and neutral pass", view: view("OPEN", "false", "MERGEABLE", `[{"name":"a","status":"COMPLETED","conclusion":"SKIPPED"},{"name":"b","status":"COMPLETED","conclusion":"NEUTRAL"}]`), runs: okRuns, log: okRow, merged: true, stdout: "merged"},
		{name: "zero checks", view: view("OPEN", "false", "MERGEABLE", `[]`), runs: okRuns, log: okRow, code: 1, stderr: "--allow-no-ci"},
		{name: "zero checks allowed", view: view("OPEN", "false", "MERGEABLE", `[]`), runs: okRuns, log: okRow, req: merge.Request{AllowNoCI: true}, merged: true, stdout: "merged"},
		{name: "red base", view: view("OPEN", "false", "MERGEABLE", okRoll), runs: runFailed + jobURL + "7", jobs: map[string]string{jobIn("7"): startedJob}, log: okRow, code: 1, stderr: "base main is red (deploy: failure)"},
		{name: "never-started failure ignored", view: view("OPEN", "false", "MERGEABLE", okRoll), runs: runFailed + jobURL + "2", jobs: map[string]string{jobIn("2"): neverJob}, log: okRow, req: merge.Request{DryRun: true}, stdout: "base main: not red (1 check run never started — ignored)\n", noMerge: true},
		{name: "never-started failure still merges", view: view("OPEN", "false", "MERGEABLE", okRoll), runs: runFailed + jobURL + "2", jobs: map[string]string{jobIn("2"): neverJob}, log: okRow, merged: true},
		{name: "two never-started failures ignored", view: view("OPEN", "false", "MERGEABLE", okRoll), runs: "a\tcompleted\tfailure\t" + jobURL + "4\nb\tcompleted\tfailure\t" + jobURL + "5", jobs: map[string]string{jobIn("4"): neverJob, jobIn("5"): neverJob}, log: okRow, req: merge.Request{DryRun: true}, stdout: "base main: not red (2 check runs never started — ignored)\n", noMerge: true},
		{name: "never-started failure does not mask a red run", view: view("OPEN", "false", "MERGEABLE", okRoll), runs: "a\tcompleted\tfailure\t" + jobURL + "2\nb\tcompleted\tfailure\t" + jobURL + "3", jobs: map[string]string{jobIn("2"): neverJob, jobIn("3"): startedJob}, log: okRow, code: 1, stderr: "base main is red (b: failure)"},
		{name: "failed job with no answer stays red", view: view("OPEN", "false", "MERGEABLE", okRoll), runs: runFailed + jobURL + "2", log: okRow, code: 1, stderr: "base main is red (deploy: failure)"},
		{name: "startup_failure stays red without a job lookup", view: view("OPEN", "false", "MERGEABLE", okRoll), runs: "deploy\tcompleted\tstartup_failure\t" + jobURL + "6", log: okRow, code: 1, stderr: "base main is red (deploy: startup_failure)", noJobCall: true},
		{name: "external check run failure stays red", view: view("OPEN", "false", "MERGEABLE", okRoll), runs: "snyk\tcompleted\tfailure\thttps://app.example.com/checks/12", log: okRow, code: 1, stderr: "base main is red (snyk: failure)", noJobCall: true},
		{name: "missing pr_open row", view: view("OPEN", "false", "MERGEABLE", okRoll), runs: okRuns, code: 1, stderr: "no pr_open ledger"},
		{name: "missing row with --no-ledger", view: view("OPEN", "false", "MERGEABLE", okRoll), runs: okRuns, req: merge.Request{NoLedger: true}, merged: true, stdout: "merged"},
		{name: "row of another crew", view: view("OPEN", "false", "MERGEABLE", okRoll), runs: okRuns, log: okRow, req: merge.Request{Crew: "c2"}, code: 1, stderr: "no pr_open ledger"},
		{name: "invalid ledger", view: view("OPEN", "false", "MERGEABLE", okRoll), runs: okRuns, log: strings.Replace(okRow, "AC1 pass(bats)", "AC1 pending", 1), code: 1, stderr: "no longer validates"},
		{name: "fixed HIGH without re-review", view: view("OPEN", "false", "MERGEABLE", okRoll), runs: okRuns, log: okRow + "\n" + fixedSeam, code: 1, stderr: "the re-review gate of worker:feat/x#s1-1 no longer passes: " + rereview.Refusal("c1")},
		{name: "fixed HIGH with re-review", view: view("OPEN", "false", "MERGEABLE", okRoll), runs: okRuns, log: okRow + "\n" + fixedSeam + "\n" + rereviewSeam, merged: true, stdout: "merged"},
		{name: "newest row wins", view: view("OPEN", "false", "MERGEABLE", okRoll), runs: okRuns, log: strings.Replace(okRow, "AC1 pass(bats)", "AC1 pending", 1) + "\n" + okRow, merged: true, stdout: "merged"},
		{name: "corrupt line before the pr_open row", view: view("OPEN", "false", "MERGEABLE", okRoll), runs: okRuns, log: "{not json\n" + okRow, req: merge.Request{DryRun: true}, stdout: "ledger: worker:feat/x#s1-1 validates\n  unread: none for worker:feat/x#s1-1\n", noMerge: true},
		{name: "dry run", view: view("OPEN", "false", "MERGEABLE", okRoll), runs: okRuns, log: okRow, req: merge.Request{DryRun: true}, stdout: "ok: all checks passed\n  pr: open, ready, mergeable\n  head check check: success\n  base main: not red\n  ledger: worker:feat/x#s1-1 validates\n", noMerge: true},
		{name: "worker moved on to done", view: view("OPEN", "false", "MERGEABLE", okRoll), runs: okRuns, log: okRow + "\n" + laterDone, merged: true, stdout: "merged"},
		{name: "bad pr", req: merge.Request{PR: "x"}, code: 1, stderr: "usage: crew merge"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			paths := bus.Paths{Common: dir, Dir: dir, Log: filepath.Join(dir, "events.jsonl")}
			if tt.log != "" {
				if err := os.WriteFile(paths.Log, []byte(tt.log+"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			g := &ghtest.Fake{Out: map[string]string{viewIn: tt.view, runsIn: tt.runs, mergeG: "merged", rulesIn: `[]`, protIn: `{"contexts":[]}`}}
			for k, v := range tt.jobs {
				g.Out[k] = v
			}
			git := &gittest.Fake{Func: func(string, []string) (string, error) { return "", nil }}
			req := tt.req
			if req.PR == "" {
				req.PR = "7"
			}
			var stdout, stderr bytes.Buffer
			code := merge.Run(context.Background(), req, paths, &stdout, &stderr, merge.Options{GH: g, Git: git, Dir: dir, Reply: reply.Options{Clock: clock.FromEnv()}})
			if code != tt.code {
				t.Errorf("code = %d, want %d (stderr %q)", code, tt.code, stderr.String())
			}
			if !strings.Contains(stderr.String(), tt.stderr) || (tt.stderr == "" && stderr.Len() != 0) {
				t.Errorf("stderr = %q, want it to contain %q", stderr.String(), tt.stderr)
			}
			if tt.stdout != "" && !strings.Contains(stdout.String(), tt.stdout) {
				t.Errorf("stdout = %q, want %q", stdout.String(), tt.stdout)
			}
			var merged bool
			for _, c := range g.Calls() {
				if strings.HasPrefix(c, "pr merge") {
					merged = true
					if c != mergeG {
						t.Errorf("merge argv = %q, want %q", c, mergeG)
					}
				}
			}
			if merged != tt.merged {
				t.Errorf("merged = %v, want %v (calls %v)", merged, tt.merged, g.Calls())
			}
			if tt.noJobCall {
				for _, c := range g.Calls() {
					if strings.Contains(c, "actions/jobs/") {
						t.Errorf("unexpected jobs lookup %q", c)
					}
				}
			}
		})
	}
}

func TestSenderRefusedBeforeMerge(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		want string
	}{
		{"worker", map[string]string{"CREW_WORKER_ID": "worker:feat/x#s1-1"}, "worker or role session"},
		{"role", map[string]string{"CREW_ROLE_ID": "role:feat/x:reviewer"}, "worker or role session"},
		{"overseer", map[string]string{"CREW_OVERSEER": "host1"}, "overseer session"},
		{"dispatcher", nil, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			paths := bus.Paths{Common: dir, Dir: dir, Log: filepath.Join(dir, "events.jsonl")}
			if err := os.WriteFile(paths.Log, []byte(okRow+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			g := &ghtest.Fake{Out: map[string]string{viewIn: view("OPEN", "false", "MERGEABLE", okRoll), runsIn: okRuns, mergeG: "merged", rulesIn: `[]`, protIn: `{"contexts":[]}`}}
			gt := &gittest.Fake{Func: func(string, []string) (string, error) { return "", nil }}
			rep := reply.Options{Clock: clock.FromEnv(), Sender: sender.Probes{Getenv: func(k string) string { return tt.env[k] }}}
			var stdout, stderr bytes.Buffer
			code := merge.Run(context.Background(), merge.Request{PR: "7", Crew: "c1"}, paths, &stdout, &stderr, merge.Options{GH: g, Git: gt, Dir: dir, Reply: rep})
			if tt.want == "" {
				if code != 0 {
					t.Fatalf("code = %d, want 0 (stderr %q)", code, stderr.String())
				}
				return
			}
			if code != 1 || !strings.Contains(stderr.String(), "refusing sender 'dispatcher:c1' — ") || !strings.Contains(stderr.String(), tt.want) {
				t.Errorf("code %d stderr %q, want the sender refusal containing %q", code, stderr.String(), tt.want)
			}
			if calls := g.Calls(); len(calls) != 0 {
				t.Errorf("gh calls = %v, want none", calls)
			}
		})
	}
}

func TestLedgerAgainstTaskDoc(t *testing.T) {
	dir := t.TempDir()
	wt := filepath.Join(dir, "wt")
	if err := os.Mkdir(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	// An acceptance list the ledger's CI item must satisfy: AC1 names CI.
	doc := "## Acceptance\n\n- AC1: CI (`check` workflow) green on the PR head\n"
	if err := os.WriteFile(filepath.Join(wt, "WORKER_TASK.md"), []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	paths := bus.Paths{Common: dir, Dir: dir, Log: filepath.Join(dir, "events.jsonl")}
	if err := os.WriteFile(paths.Log, []byte(okRow+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	g := &ghtest.Fake{Out: map[string]string{viewIn: view("OPEN", "false", "MERGEABLE", okRoll), runsIn: okRuns, mergeG: "merged", rulesIn: `[]`, protIn: `{"contexts":[]}`}}
	gt := &gittest.Fake{Func: func(string, []string) (string, error) {
		return "worktree " + wt + "\nHEAD x\nbranch refs/heads/feat/x\n", nil
	}}
	var stdout, stderr bytes.Buffer
	code := merge.Run(context.Background(), merge.Request{PR: "7"}, paths, &stdout, &stderr, merge.Options{GH: g, Git: gt, Dir: dir, Reply: reply.Options{Clock: clock.FromEnv()}})
	if code != 1 || !strings.Contains(stderr.String(), "CI item") {
		t.Errorf("code %d stderr %q, want the CI-evidence refusal", code, stderr.String())
	}
}

func TestReReviewByTier(t *testing.T) {
	for _, tc := range []struct {
		name string
		head string
		code int
	}{
		{"trivial", "tier: trivial\n", 0},
		{"standard", "tier: standard\n", 1},
		{"deep", "tier: deep\n", 1},
		{"no tier header", "", 0},
		{"first tier wins", "tier: standard\n## Notes\ntier: trivial\n", 1},
		{"empty tier keeps first match", "tier:\n## Notes\ntier: standard\n", 0},
		{"empty kind keeps first match", "kind:\ntier: standard\n## Notes\nkind: review\n", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			wt := filepath.Join(dir, "wt")
			if err := os.Mkdir(wt, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(wt, "WORKER_TASK.md"), []byte(tc.head+"## Acceptance\n- AC1: x\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			paths := bus.Paths{Common: dir, Dir: dir, Log: filepath.Join(dir, "events.jsonl")}
			if err := os.WriteFile(paths.Log, []byte(okRow+"\n"+fixedSeam+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			g := &ghtest.Fake{Out: map[string]string{viewIn: view("OPEN", "false", "MERGEABLE", okRoll), runsIn: okRuns, mergeG: "merged", rulesIn: `[]`, protIn: `{"contexts":[]}`}}
			gt := &gittest.Fake{Func: func(string, []string) (string, error) {
				return "worktree " + wt + "\nHEAD x\nbranch refs/heads/feat/x\n", nil
			}}
			var stdout, stderr bytes.Buffer
			code := merge.Run(context.Background(), merge.Request{PR: "7"}, paths, &stdout, &stderr, merge.Options{GH: g, Git: gt, Dir: dir, Reply: reply.Options{Clock: clock.FromEnv()}})
			if code != tc.code {
				t.Errorf("code %d stderr %q, want %d", code, stderr.String(), tc.code)
			}
		})
	}
}

func TestTaskDocEdges(t *testing.T) {
	dir := t.TempDir()
	wt := filepath.Join(dir, "wt")
	if err := os.Mkdir(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	paths := bus.Paths{Common: dir, Dir: dir, Log: filepath.Join(dir, "events.jsonl")}
	if err := os.WriteFile(paths.Log, []byte(strings.Replace(okRow, "AC1 pass(bats)", "AC1 pending", 1)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	g := &ghtest.Fake{Out: map[string]string{viewIn: view("OPEN", "false", "MERGEABLE", okRoll), runsIn: okRuns, mergeG: "merged", rulesIn: `[]`, protIn: `{"contexts":[]}`}}
	wtList := func(string, []string) (string, error) {
		return "worktree " + wt + "\nHEAD x\nbranch refs/heads/feat/x\n", nil
	}
	run := func(gt *gittest.Fake) (int, string) {
		var stdout, stderr bytes.Buffer
		code := merge.Run(context.Background(), merge.Request{PR: "7"}, paths, &stdout, &stderr, merge.Options{GH: g, Git: gt, Dir: dir, Reply: reply.Options{Clock: clock.FromEnv()}})
		return code, stderr.String()
	}

	if code, msg := run(&gittest.Fake{}); code != 1 || !strings.Contains(msg, "could not locate the task doc") {
		t.Errorf("git failure: code %d stderr %q", code, msg)
	}
	if err := os.WriteFile(filepath.Join(wt, "WORKER_TASK.md"), []byte("kind: docs\n## Acceptance\n- AC1: x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, msg := run(&gittest.Fake{Func: wtList}); code != 0 {
		t.Errorf("non-implement kind: code %d stderr %q, want the ledger skipped", code, msg)
	}
	if err := os.Chmod(filepath.Join(wt, "WORKER_TASK.md"), 0); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() != 0 {
		if err := os.WriteFile(paths.Log, []byte(okRow+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if code, msg := run(&gittest.Fake{Func: wtList}); code != 1 || !strings.Contains(msg, "could not read the task doc's acceptance list") {
			t.Errorf("unreadable doc: code %d stderr %q", code, msg)
		}
	}
}

func TestReleaseFailureStillExitsZero(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("a read-only log still takes root's append")
	}
	dir := t.TempDir()
	paths := bus.Paths{Common: dir, Dir: dir, Log: filepath.Join(dir, "events.jsonl")}
	if err := os.WriteFile(paths.Log, []byte(okRow+"\n"), 0o444); err != nil {
		t.Fatal(err)
	}
	g := &ghtest.Fake{Out: map[string]string{viewIn: view("OPEN", "false", "MERGEABLE", okRoll), runsIn: okRuns, mergeG: "merged", rulesIn: `[]`, protIn: `{"contexts":[]}`}}
	gt := &gittest.Fake{Func: func(string, []string) (string, error) { return "", nil }}
	var stdout, stderr bytes.Buffer
	code := merge.Run(context.Background(), merge.Request{PR: "7"}, paths, &stdout, &stderr, merge.Options{GH: g, Git: gt, Dir: dir, Reply: reply.Options{Clock: clock.FromEnv()}})
	if code != 0 || !strings.Contains(stderr.String(), "PR merged, but could not release worker:feat/x#s1-1") {
		t.Errorf("code %d stderr %q, want exit 0 with the release warning", code, stderr.String())
	}
}

func TestUnreadDirectives(t *testing.T) {
	const (
		sess     = "worker:feat/x#s1-1"
		succ     = "worker:feat/x#s9-9"
		msgToOld = `{"ts":3,"crew_id":"c1","from":"dispatcher:c1","to":"` + sess + `","kind":"msg","body":"fix the flaky\ntest too"}`
		msgToNew = `{"ts":6,"crew_id":"c1","from":"dispatcher:c1","to":"` + succ + `","kind":"msg","body":"rebase please"}`
		working  = `{"ts":5,"crew_id":"c1","from":"` + succ + `","to":"dispatcher:c1","kind":"status","body":{"state":"working"}}`
		exited   = `{"ts":2,"crew_id":"c1","from":"` + sess + `","to":"dispatcher:c1","kind":"status","body":{"state":"exited"}}`
		// bare is a re-dispatch whose session id was never recorded.
		bare = `{"kind":"dispatch","branch":"feat/x","session":null,"ts":5,"crew_id":"c1"}`
		// The re-dispatch ran under crew c2, so its directives come from dispatcher:c2.
		workingC2 = `{"ts":4,"crew_id":"c2","from":"` + succ + `","to":"dispatcher:c2","kind":"status","body":{"state":"working"}}`
		// dispatchC2 is the row that ties the successor to crew c2.
		dispatchC2 = `{"ts":3,"crew_id":"c2","kind":"dispatch","branch":"feat/x","session":"s9-9","worker_id":"` + succ + `"}`
		// forgedZZ is a status a worker posted under a crew with no directives.
		forgedZZ = `{"ts":7,"crew_id":"zz","from":"` + sess + `","to":"dispatcher:zz","kind":"status","body":{"state":"working"}}`
		// escSess is a session whose text before the last # carries an ESC; only the
		// text after the last # is checked as a session id.
		escSess = `worker:feat/x#\u001b[2J#s9-9`
		escDisp = `{"ts":3,"crew_id":"c1","kind":"dispatch","branch":"feat/x","session":"\u001b[2J#s9-9","worker_id":"` + escSess + `"}`
		escMsg  = `{"ts":6,"crew_id":"c1","from":"dispatcher:c1","to":"` + escSess + `","kind":"msg","body":"x"}`
		escBare = `{"kind":"dispatch","branch":"feat/x","session":"\u009b31m\u202e","ts":5,"crew_id":"c1"}`
		msgC2   = `{"ts":3,"crew_id":"c2","from":"dispatcher:c2","to":"` + succ + `","kind":"msg","body":"rebase please"}`
		// badTS is a status whose string ts makes the sessions fold fail.
		badTS  = `{"ts":"\u202e","crew_id":"c1","from":"` + sess + `","to":"dispatcher:c1","kind":"status","body":{"state":"working"}}`
		forged = `{"ts":"%s red","crew_id":"c1","from":"dispatcher:c1","to":"` + sess + `","kind":"msg","body":"x"}`
	)
	tests := []struct {
		name   string
		log    []string
		req    merge.Request
		marked string // a session whose msg ts 3 is already delivered
		// markedCrew is the crew that mark is recorded under; "" is c1.
		markedCrew string
		code       int
		stderr     []string
		notStderr  []string
		stdout     string
		merged     bool
	}{
		{name: "undelivered refuses", log: []string{okRow, msgToOld}, code: 1, stderr: []string{sess, "ts 3", `"fix the flaky test too"`, "crew nudge feat/x"}},
		{name: "fixed HIGH waived by a delivered dispatcher msg merges", log: []string{fixedSeam, okRow, strings.Replace(waiverRow, `"ts":1`, `"ts":3`, 1)}, marked: sess, merged: true},
		{name: "delivered merges", log: []string{okRow, msgToOld}, marked: sess, merged: true},
		{name: "dry run lists the check", log: []string{okRow}, req: merge.Request{DryRun: true}, stdout: "  unread: none for " + sess + "\n"},
		{name: "successor undelivered refuses", log: []string{okRow, working, msgToNew}, code: 1, stderr: []string{succ, "ts 6", "rebase please"}},
		{name: "predecessor msg ignored once a successor has none", log: []string{okRow, msgToOld, working}, merged: true},
		{name: "no-ledger still checks", log: []string{okRow, msgToOld}, req: merge.Request{NoLedger: true}, code: 1, stderr: []string{sess}},
		{name: "no-ledger without a pr_open row skips", log: []string{msgToOld}, req: merge.Request{NoLedger: true, DryRun: true}, stdout: "unread: skipped (no worker pr_open for this PR)"},
		{name: "no-ledger without a pr_open row merges", log: []string{msgToOld}, req: merge.Request{NoLedger: true}, merged: true},
		{name: "torn line before the directive refuses", log: []string{okRow, `{torn`, msgToOld}, code: 1, stderr: []string{sess, "ts 3"}},
		{name: "torn line before the directive refuses on dry run", log: []string{okRow, `{torn`, msgToOld}, req: merge.Request{DryRun: true}, code: 1, stderr: []string{sess, "ts 3"}},
		{name: "torn line before the pr_open row, directive after", log: []string{`{torn`, okRow, msgToOld}, code: 1, stderr: []string{sess, "ts 3"}},
		{name: "forged ts is escaped", log: []string{okRow, `{"ts":"\u001b[31mred","crew_id":"c1","from":"dispatcher:c1","to":"` + sess + `","kind":"msg","body":"x"}`}, code: 1, stderr: []string{`ts "\u001b[31mred"`}},
		{name: "terminal session refuses naming re-dispatch", log: []string{okRow, exited, msgToOld}, code: 1, stderr: []string{sess, "exited", "ts 3", "dispatch --pr 7"}, notStderr: []string{"crew nudge"}},
		{name: "session-less newest session refuses", log: []string{okRow, bare, msgToOld}, code: 1, stderr: []string{"no session id", "dispatch --pr 7"}},
		{name: "successor under another crew refuses", log: []string{okRow, dispatchC2, workingC2, msgC2}, code: 1, stderr: []string{succ, "ts 3", "rebase please"}},
		{name: "successor under another crew, delivered, merges", log: []string{okRow, dispatchC2, workingC2, msgC2}, marked: succ, markedCrew: "c2", merged: true},
		{name: "directives under the pr_open crew and the dispatch crew are both checked", log: []string{okRow, dispatchC2, workingC2, msgC2, msgToNew}, marked: succ, markedCrew: "c2", code: 1, stderr: []string{succ, "ts 6", "rebase please"}},
		{name: "fold error is escaped", log: []string{okRow, badTS}, code: 1, stderr: []string{"could not fold", `\u{202E}`}, notStderr: []string{"\u202e"}},
		{name: "forged status under another crew does not hide a directive", log: []string{okRow, msgToOld, forgedZZ}, code: 1, stderr: []string{sess, "ts 3", "fix the flaky"}},
		{name: "session-less session id is escaped", log: []string{okRow, escBare}, code: 1, stderr: []string{"no session id", `\u{009B}`, `\u{202E}`}, notStderr: []string{"\u009b", "\u202e"}},
		{name: "session id with ESC is escaped on the not-delivered path", log: []string{okRow, escDisp, escMsg}, code: 1, stderr: []string{`\u{001B}`, "not yet delivered"}, notStderr: []string{"\x1b"}},
		{name: "session id with ESC is escaped on the pass line", log: []string{okRow, escDisp}, req: merge.Request{DryRun: true}, stdout: `unread: none for worker:feat/x#\u{001B}[2J#s9-9`},
		{name: "invisible code points in the undelivered excerpt are escaped", log: []string{okRow, `{"ts":3,"crew_id":"c1","from":"dispatcher:c1","to":"` + sess + `","kind":"msg","body":"a` + string([]rune{0xFE0F, 0xE0100, 0x034F}) + `b"}`}, code: 1, stderr: []string{`\u{FE0F}`, `\u{E0100}`, `\u{034F}`}, notStderr: []string{string(rune(0xFE0F)), string(rune(0xE0100)), string(rune(0x034F))}},
		{name: "successor lookup ignores --crew", log: []string{okRow, dispatchC2, workingC2, msgC2}, req: merge.Request{Crew: "c1"}, code: 1, stderr: []string{succ, "ts 3"}},
		{name: "forged ts with bidi is escaped", log: []string{okRow, fmt.Sprintf(forged, "\u202e")}, code: 1, stderr: []string{`\u{202E}`}, notStderr: []string{"\u202e"}},
		{name: "forged ts with C1 is escaped", log: []string{okRow, fmt.Sprintf(forged, "\u009b")}, code: 1, stderr: []string{`\u{009B}`}, notStderr: []string{"\u009b"}},
		{name: "empty crew uses the row's crew", log: []string{okRow, msgToOld}, req: merge.Request{Crew: ""}, code: 1, stderr: []string{"dispatcher msg(s) to " + sess}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			paths := bus.Paths{Common: dir, Dir: dir, Log: filepath.Join(dir, "events.jsonl")}
			if err := os.WriteFile(paths.Log, []byte(strings.Join(tt.log, "\n")+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if tt.marked != "" {
				crew := cmp.Or(tt.markedCrew, "c1")
				if !marks.RecordHeld(dir, crew, tt.marked, []any{map[string]any{"from": "dispatcher:" + crew, "ts": 3}}) {
					t.Fatal("could not record the delivered mark")
				}
			}
			g := &ghtest.Fake{Out: map[string]string{viewIn: view("OPEN", "false", "MERGEABLE", okRoll), runsIn: okRuns, mergeG: "merged", rulesIn: `[]`, protIn: `{"contexts":[]}`}}
			gt := &gittest.Fake{Func: func(string, []string) (string, error) { return "", nil }}
			req := tt.req
			req.PR = "7"
			var stdout, stderr bytes.Buffer
			code := merge.Run(context.Background(), req, paths, &stdout, &stderr, merge.Options{GH: g, Git: gt, Dir: dir, Reply: reply.Options{Clock: clock.FromEnv()}})
			if code != tt.code {
				t.Errorf("code = %d, want %d (stderr %q)", code, tt.code, stderr.String())
			}
			for _, w := range tt.stderr {
				if !strings.Contains(stderr.String(), w) {
					t.Errorf("stderr = %q, want it to contain %q", stderr.String(), w)
				}
			}
			for _, w := range tt.notStderr {
				if strings.Contains(stderr.String(), w) {
					t.Errorf("stderr = %q, want it free of %q", stderr.String(), w)
				}
			}
			if !strings.Contains(stdout.String(), tt.stdout) {
				t.Errorf("stdout = %q, want %q", stdout.String(), tt.stdout)
			}
			var merged bool
			for _, c := range g.Calls() {
				merged = merged || strings.HasPrefix(c, "pr merge")
			}
			if merged != tt.merged {
				t.Errorf("merged = %v, want %v (calls %v)", merged, tt.merged, g.Calls())
			}
		})
	}
}

var legacyNight = policy.Grant{Name: "night", Provenance: `free-text 'night' (legacy) set by owner@h1 at 2026-11-19T01:02:03Z: "merge when green"`}

func TestPolicy(t *testing.T) {
	rec := legacyNight
	const prov = `free-text 'night' (legacy) set by owner@h1 at 2026-11-19T01:02:03Z: "merge when green"`
	load := func(rec policy.Grant, err error) func(string) (policy.Grant, error) {
		return func(string) (policy.Grant, error) { return rec, err }
	}
	tests := []struct {
		name                string
		policy              func(string) (policy.Grant, error)
		dryRun              bool
		noLedger, allowNoCI bool
		code                int
		stderr              string
		stdout              string
		noCalls             bool
		release             string
	}{
		{name: "no-ledger waiver", policy: load(rec, nil), noLedger: true, code: 1, noCalls: true,
			stderr: "crew: merge: refusing PR 7 — --policy never waives a gate: drop --no-ledger/--allow-no-ci, or merge on the human's own approval\n"},
		{name: "allow-no-ci waiver", policy: load(rec, nil), allowNoCI: true, code: 1, noCalls: true,
			stderr: "crew: merge: refusing PR 7 — --policy never waives a gate: drop --no-ledger/--allow-no-ci, or merge on the human's own approval\n"},
		{name: "missing", policy: load(policy.Grant{}, errors.New("no standing policy or preset 'night' in this repo")), code: 1, noCalls: true,
			stderr: "crew: merge: refusing PR 7 — standing policy 'night' is not in force: no standing policy or preset 'night' in this repo\n"},
		{name: "refused", policy: load(policy.Grant{}, errors.New("the file f is owned by uid 1, not this uid 2")), code: 1, noCalls: true,
			stderr: "standing policy 'night' is not in force: the file f is owned by uid 1, not this uid 2"},
		{name: "no loader", code: 1, noCalls: true, stderr: "standing policy 'night' is not in force"},
		{name: "dry run", policy: load(rec, nil), dryRun: true, stdout: "  policy: " + prov + "\n"},
		{name: "merge", policy: load(rec, nil), stdout: "merged under standing policy " + prov + "\n", release: "approved — PR #7 is merged under standing policy 'night'; post done"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			paths := bus.Paths{Common: dir, Dir: dir, Log: filepath.Join(dir, "events.jsonl")}
			if err := os.WriteFile(paths.Log, []byte(okRow+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			g := &ghtest.Fake{Out: map[string]string{viewIn: view("OPEN", "false", "MERGEABLE", okRoll), runsIn: okRuns, mergeG: "merged", rulesIn: `[]`, protIn: `{"contexts":[]}`}}
			gt := &gittest.Fake{Func: func(string, []string) (string, error) { return "", nil }}
			var stdout, stderr bytes.Buffer
			code := merge.Run(context.Background(), merge.Request{PR: "7", Crew: "c1", Policy: "night", DryRun: tt.dryRun, NoLedger: tt.noLedger, AllowNoCI: tt.allowNoCI}, paths, &stdout, &stderr,
				merge.Options{GH: g, Git: gt, Dir: dir, Reply: reply.Options{Clock: clock.FromEnv()}, Policy: tt.policy})
			if code != tt.code {
				t.Fatalf("code = %d, want %d (stderr %q)", code, tt.code, stderr.String())
			}
			if !strings.Contains(stderr.String(), tt.stderr) || (tt.stderr == "" && stderr.Len() != 0) {
				t.Errorf("stderr = %q, want it to contain %q", stderr.String(), tt.stderr)
			}
			if !strings.Contains(stdout.String(), tt.stdout) {
				t.Errorf("stdout = %q, want it to contain %q", stdout.String(), tt.stdout)
			}
			if tt.noCalls && len(g.Calls()) != 0 {
				t.Errorf("gh calls = %v, want none", g.Calls())
			}
			data, err := os.ReadFile(paths.Log)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(string(data), tt.release); tt.release != "" && !got {
				t.Errorf("bus lacks the release %q:\n%s", tt.release, data)
			}
		})
	}
}

func TestPolicyPresetLimits(t *testing.T) {
	const (
		bodyIn        = "pr view 7 --json body"
		sess          = "worker:feat/x#s1-1"
		succ          = "worker:feat/x#s2-2"
		blocked       = `{"ts":2,"crew_id":"c1","from":"` + sess + `","to":"dispatcher:c1","kind":"status","body":{"state":"blocked"}}`
		redisp        = `{"ts":3,"crew_id":"c1","kind":"dispatch","branch":"feat/x","session":"s2-2","worker_id":"` + succ + `"}`
		working       = `{"ts":4,"crew_id":"c1","from":"` + succ + `","to":"dispatcher:c1","kind":"status","body":{"state":"working"}}`
		succPR        = `{"ts":5,"crew_id":"c1","from":"` + succ + `","to":"dispatcher:c1","kind":"status","body":{"state":"pr_open","detail":"AC1 pass(bats)","pr_url":"` + prURL + `"}}`
		succC2        = `{"ts":5,"crew_id":"c2","from":"` + succ + `","to":"dispatcher:c2","kind":"status","body":{"state":"pr_open","detail":"AC1 pass(bats)","pr_url":"` + prURL + `"}}`
		succC2Pending = `{"ts":5,"crew_id":"c2","from":"` + succ + `","to":"dispatcher:c2","kind":"status","body":{"state":"pr_open","detail":"AC1 pending","pr_url":"` + prURL + `"}}`
		seam          = `{"ts":1,"crew_id":"c1","from":"` + sess + `","to":"review:c1","kind":"msg","body":"{\"seam\":\"review\",\"review_mode\":\"full\"}"}`
		verdict       = `{"ts":3,"crew_id":"c1","from":"role:feat/x:reviewer#s1-1","to":"worker:feat/x","kind":"msg","body":"{\"seam\":\"review\",\"verdict\":\"%s\"}"}`
		trivial       = "tier: trivial\nkind: implement\n"
		claude        = "tier: standard\nkind: implement\nengine: claude\n"
		pi            = "tier: standard\nkind: implement\nengine: pi\n"
	)
	escalated := "## Summary\nx\n## Escalated \r\n- the plan changed\n"
	gateGone := "the review gate of " + sess + " no longer passes — no live review seam on the bus (a later reviewer reject or a re-request cancelled it)"
	preset := policy.Grant{Name: "merge-on-green", Preset: true, Provenance: "preset 'merge-on-green' attached by owner@h1 at 2026-12-10T01:02:03Z; grants merge"}
	tests := []struct {
		name   string
		body   string
		log    []string
		head   string // task doc header; "" with noWT leaves no worktree
		noWT   bool
		dryRun bool
		refuse string // "" merges (or passes the dry run)
	}{
		{name: "escalated body refuses", body: escalated, log: []string{okRow}, head: trivial, refuse: "PR #7 has an ## Escalated section — the owner decides"},
		{name: "escalated body refuses a dry run", body: escalated, log: []string{okRow}, head: trivial, dryRun: true, refuse: "PR #7 has an ## Escalated section — the owner decides"},
		{name: "body without escalation merges", body: "## Summary\nx\n### Escalated later\n", log: []string{okRow}, head: trivial},
		{name: "same session reopened refuses", log: []string{okRow, blocked}, head: trivial, refuse: sess + " re-opened its pipeline (newest status blocked) — wait for its pr_open"},
		{name: "same session reopened refuses a dry run", log: []string{okRow, blocked}, head: trivial, dryRun: true, refuse: sess + " re-opened its pipeline (newest status blocked) — wait for its pr_open"},
		{name: "re-dispatched branch refuses", log: []string{okRow, laterDone, redisp, working}, head: trivial, refuse: "feat/x was re-dispatched (session " + succ + ", newest status working) — wait for its pr_open"},
		{name: "re-dispatched branch with its pr_open merges", log: []string{okRow, laterDone, redisp, working, succPR}, head: trivial},
		{name: "re-dispatch pr_open under another crew refuses", log: []string{okRow, laterDone, redisp, working, succC2}, head: trivial, refuse: "feat/x was re-dispatched (session " + succ + ", newest status pr_open) — wait for its pr_open; its pr_open is under crew c2, so merge with --crew c2 or without --crew"},
		{name: "shared log, c2 re-dispatch with its own pending pr_open refuses", log: []string{okRow, redisp, succC2Pending}, head: trivial, refuse: "feat/x was re-dispatched (session " + succ + ", newest status pr_open) — wait for its pr_open; its pr_open is under crew c2, so merge with --crew c2 or without --crew"},
		{name: "standard claude without a seam refuses", log: []string{okRow}, head: claude, refuse: gateGone},
		{name: "standard claude with a seam merges", log: []string{seam, okRow}, head: claude},
		{name: "standard pi rejected refuses", log: []string{seam, okRow, fmt.Sprintf(verdict, "reject")}, head: pi, refuse: gateGone},
		{name: "standard pi accepted merges", log: []string{seam, okRow, fmt.Sprintf(verdict, "accept")}, head: pi},
		{name: "no task doc refuses", log: []string{okRow}, noWT: true, refuse: "cannot read the task doc of " + sess + ", so its review gate cannot be re-checked — the owner decides"},
	}
	run := func(t *testing.T, grant policy.Grant, body string, log []string, head string, noWT, dryRun bool) (int, string, *ghtest.Fake) {
		t.Helper()
		dir := t.TempDir()
		paths := bus.Paths{Common: dir, Dir: dir, Log: filepath.Join(dir, "events.jsonl")}
		if err := os.WriteFile(paths.Log, []byte(strings.Join(log, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		wt := filepath.Join(dir, "wt")
		if err := os.Mkdir(wt, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(wt, "WORKER_TASK.md"), []byte(head+"## Acceptance\n- AC1: x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		wtList := ""
		if !noWT {
			wtList = "worktree " + wt + "\nHEAD x\nbranch refs/heads/feat/x\n"
		}
		bodyJSON, err := json.Marshal(map[string]string{"body": cmp.Or(body, "## Summary\nx\n")})
		if err != nil {
			t.Fatal(err)
		}
		g := &ghtest.Fake{Out: map[string]string{viewIn: view("OPEN", "false", "MERGEABLE", okRoll), runsIn: okRuns, mergeG: "merged", bodyIn: string(bodyJSON), rulesIn: `[]`, protIn: `{"contexts":[]}`}}
		gt := &gittest.Fake{Func: func(string, []string) (string, error) { return wtList, nil }}
		var stdout, stderr bytes.Buffer
		code := merge.Run(context.Background(), merge.Request{PR: "7", Crew: "c1", Policy: grant.Name, DryRun: dryRun}, paths, &stdout, &stderr,
			merge.Options{GH: g, Git: gt, Dir: dir, Reply: reply.Options{Clock: clock.FromEnv()}, Policy: func(string) (policy.Grant, error) { return grant, nil }})
		return code, stderr.String(), g
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, stderr, g := run(t, preset, tt.body, tt.log, tt.head, tt.noWT, tt.dryRun)
			merged := slices.Contains(g.Calls(), mergeG)
			if tt.refuse != "" {
				if code != 1 || !strings.Contains(stderr, "crew: merge: refusing PR 7 — "+tt.refuse+"\n") || merged {
					t.Errorf("code %d merged %v stderr %q, want the refusal %q", code, merged, stderr, tt.refuse)
				}
				return
			}
			if code != 0 || merged == tt.dryRun {
				t.Errorf("code %d merged %v stderr %q, want it to pass", code, merged, stderr)
			}
			if !slices.Contains(g.Calls(), bodyIn) {
				t.Errorf("gh calls %v lack %q", g.Calls(), bodyIn)
			}
		})
		if tt.refuse == "" {
			continue
		}
		t.Run(tt.name+" (legacy grant)", func(t *testing.T) {
			code, stderr, g := run(t, legacyNight, tt.body, tt.log, tt.head, tt.noWT, tt.dryRun)
			if code != 0 || strings.Contains(stderr, tt.refuse) {
				t.Errorf("code %d stderr %q, want the legacy grant to pass", code, stderr)
			}
			if slices.Contains(g.Calls(), bodyIn) {
				t.Errorf("gh calls %v, want no %q under a legacy grant", g.Calls(), bodyIn)
			}
		})
	}
}

func TestReleaseBodyWithoutPolicyIsUnchanged(t *testing.T) {
	dir := t.TempDir()
	paths := bus.Paths{Common: dir, Dir: dir, Log: filepath.Join(dir, "events.jsonl")}
	if err := os.WriteFile(paths.Log, []byte(okRow+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	g := &ghtest.Fake{Out: map[string]string{viewIn: view("OPEN", "false", "MERGEABLE", okRoll), runsIn: okRuns, mergeG: "merged", rulesIn: `[]`, protIn: `{"contexts":[]}`}}
	gt := &gittest.Fake{Func: func(string, []string) (string, error) { return "", nil }}
	var stdout, stderr bytes.Buffer
	if code := merge.Run(context.Background(), merge.Request{PR: "7", Crew: "c1"}, paths, &stdout, &stderr, merge.Options{GH: g, Git: gt, Dir: dir, Reply: reply.Options{Clock: clock.FromEnv()}}); code != 0 {
		t.Fatalf("code %d stderr %q", code, stderr.String())
	}
	data, err := os.ReadFile(paths.Log)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "approved — PR #7 is merged; post done") || strings.Contains(stdout.String(), "standing policy") {
		t.Errorf("stdout %q, bus %s", stdout.String(), data)
	}
}

func TestGateReadsThroughForgedFresh(t *testing.T) {
	dir := t.TempDir()
	paths := bus.Paths{Common: dir, Dir: dir, Log: filepath.Join(dir, "events.jsonl")}
	if err := os.WriteFile(paths.Log, []byte(okRow+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	viewFile := filepath.Join(dir, "view.json")
	if err := os.WriteFile(viewFile, []byte(view("OPEN", "false", "MERGEABLE", okRoll)), 0o644); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "calls.log")
	ghtest.Bins(t, map[string]string{
		"forged": "echo \"forged $*\" >> " + log + "\nread -r v < " + viewFile + "\nprintf '%s\\n' \"$v\"\n",
		"gh": "echo \"gh $*\" >> " + log + "\n" +
			"case \"$*\" in\n" +
			"*check-runs*) printf 'deploy\\tcompleted\\tfailure\\t" + jobURL + "2\\n' ;;\n" +
			"*actions/jobs*) printf '\\t0\\n' ;;\n" +
			"*required_status_checks*) printf '{\"contexts\":[]}\\n' ;;\n" +
			"esac\n",
	})
	var stdout, stderr bytes.Buffer
	code := merge.Run(context.Background(), merge.Request{PR: "7", DryRun: true}, paths, &stdout, &stderr, merge.Options{GH: gh.Exec{}, Git: &gittest.Fake{Func: func(string, []string) (string, error) { return "", nil }}, Dir: dir, Reply: reply.Options{Clock: clock.FromEnv()}})
	if code != 0 {
		t.Fatalf("code = %d, stderr %q", code, stderr.String())
	}
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	calls := strings.Split(strings.TrimSpace(string(raw)), "\n")
	want := []string{
		"forged pr view 7 --json state,isDraft,mergeable,headRefOid,baseRefName,url,statusCheckRollup --max-age 0",
		"gh api --paginate repos/{owner}/{repo}/rules/branches/main?per_page=100",
		"gh api repos/{owner}/{repo}/branches/main/protection/required_status_checks",
		"gh api --paginate repos/{owner}/{repo}/commits/main/check-runs?per_page=100 --jq .check_runs[] | [.name, .status, .conclusion, .details_url] | @tsv",
		"gh api repos/{owner}/{repo}/actions/jobs/2 --jq [.runner_name, (.steps | length)] | @tsv",
	}
	if strings.Join(calls, "\n") != strings.Join(want, "\n") {
		t.Errorf("calls =\n%s\nwant\n%s", strings.Join(calls, "\n"), strings.Join(want, "\n"))
	}
}

func TestMergeableWait(t *testing.T) {
	const every, bound = 5 * time.Second, 60 * time.Second
	tests := []struct {
		name    string
		prState string
		draft   bool
		states  []string // the mergeable state of the nth read; the last repeats
		req     merge.Request
		code    int
		stderr  string
		merged  bool
		reads   int
		waits   int
		watches int // Watch calls: 0 when the guard returns before waiting
	}{
		{name: "unknown twice then mergeable merges", states: []string{"UNKNOWN", "UNKNOWN", "MERGEABLE"}, merged: true, reads: 3, waits: 2, watches: 1},
		{name: "unknown past the bound refuses", states: []string{"UNKNOWN"}, code: 1, stderr: "still computing mergeability; retry", reads: 13, waits: 12, watches: 1},
		{name: "no-wait refuses on the first unknown", states: []string{"UNKNOWN"}, req: merge.Request{NoWait: true}, code: 1, stderr: "still computing mergeability; retry", reads: 1},
		{name: "closed PR is not waited on", prState: "CLOSED", states: []string{"UNKNOWN"}, code: 1, stderr: "closed, not OPEN", reads: 1},
		{name: "draft PR is not waited on", draft: true, states: []string{"UNKNOWN"}, code: 1, stderr: "PR is a draft", reads: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			paths := bus.Paths{Common: dir, Dir: dir, Log: filepath.Join(dir, "events.jsonl")}
			if err := os.WriteFile(paths.Log, []byte(okRow+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			state := cmp.Or(tt.prState, "OPEN")
			var reads, waits, watches int
			g := &ghtest.Fake{Func: func(args []string) (string, error) {
				switch strings.Join(args, " ") {
				case viewIn:
					m := tt.states[min(reads, len(tt.states)-1)]
					reads++
					return view(state, strconv.FormatBool(tt.draft), m, okRoll), nil
				case runsIn:
					return okRuns, nil
				case mergeG:
					return "merged", nil
				case rulesIn:
					return `[]`, nil
				case protIn:
					return `{"contexts":[]}`, nil
				}
				return "", fmt.Errorf("no answer for %v", args)
			}}
			git := &gittest.Fake{Func: func(string, []string) (string, error) { return "", nil }}
			wait := merge.MergeableWait{Every: every, Bound: bound, Watch: func(context.Context, string, string) (<-chan struct{}, func()) {
				watches++
				return nil, func() {}
			}, After: func(d time.Duration) <-chan time.Time {
				waits++
				if d != every {
					t.Errorf("waited %v, want %v", d, every)
				}
				c := make(chan time.Time, 1)
				c <- time.Time{}
				return c
			}}
			req := tt.req
			req.PR = "7"
			var stdout, stderr bytes.Buffer
			code := merge.Run(context.Background(), req, paths, &stdout, &stderr, merge.Options{GH: g, Git: git, Dir: dir, Reply: reply.Options{Clock: clock.FromEnv()}, Mergeable: wait})
			if code != tt.code {
				t.Errorf("code = %d, want %d (stderr %q)", code, tt.code, stderr.String())
			}
			if !strings.Contains(stderr.String(), tt.stderr) || (tt.stderr == "" && stderr.Len() != 0) {
				t.Errorf("stderr = %q, want it to contain %q", stderr.String(), tt.stderr)
			}
			if merged := slices.Contains(g.Calls(), mergeG); merged != tt.merged {
				t.Errorf("merged = %v, want %v", merged, tt.merged)
			}
			if reads != tt.reads || waits != tt.waits || watches != tt.watches {
				t.Errorf("reads, waits, watches = %d, %d, %d; want %d, %d, %d", reads, waits, watches, tt.reads, tt.waits, tt.watches)
			}
		})
	}
}

func TestMergeableWaitWakesOnForgedEvent(t *testing.T) {
	dir := t.TempDir()
	paths := bus.Paths{Common: dir, Dir: dir, Log: filepath.Join(dir, "events.jsonl")}
	if err := os.WriteFile(paths.Log, []byte(okRow+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	unknown := view("OPEN", "false", "UNKNOWN", okRoll)
	fresh := view("OPEN", "false", "MERGEABLE", okRoll)
	stateFile := filepath.Join(dir, "mergeable.json")
	log := filepath.Join(dir, "calls.log")
	ghtest.Bins(t, map[string]string{
		"forged": "echo \"forged $*\" >> " + log + "\n" +
			"if [ \"$1\" = watch ]; then\n" +
			"printf '%s\\n' '" + fresh + "' > " + stateFile + "\n" +
			"echo '{\"event\":\"mergeable.changed\"}'\n" +
			"sleep 30\n" +
			"elif [ -f " + stateFile + " ]; then\n" +
			"read -r v < " + stateFile + "\n" +
			"printf '%s\\n' \"$v\"\n" +
			"else\n" +
			"printf '%s\\n' '" + unknown + "'\n" +
			"fi\n",
		"gh": "echo \"gh $*\" >> " + log + "\n" +
			"case \"$*\" in\n" +
			"*check-runs*) printf 'deploy\\tcompleted\\tfailure\\t" + jobURL + "2\\n' ;;\n" +
			"*actions/jobs*) printf '\\t0\\n' ;;\n" +
			"*required_status_checks*) printf '{\"contexts\":[]}\\n' ;;\n" +
			"esac\n",
	})
	var waited []time.Duration
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var stdout, stderr bytes.Buffer
	code := merge.Run(ctx, merge.Request{PR: "7", DryRun: true}, paths, &stdout, &stderr, merge.Options{
		GH:    gh.Exec{},
		Git:   &gittest.Fake{Func: func(string, []string) (string, error) { return "", nil }},
		Dir:   dir,
		Reply: reply.Options{Clock: clock.FromEnv()},
		Mergeable: merge.MergeableWait{Every: 5 * time.Second, Bound: 60 * time.Second, After: func(d time.Duration) <-chan time.Time {
			waited = append(waited, d)
			return make(chan time.Time)
		}},
	})
	if code != 0 {
		t.Fatalf("code = %d, stderr %q", code, stderr.String())
	}
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(raw), "forged pr view"); got != 2 {
		t.Errorf("forged pr view reads = %d, want 2\ncalls:\n%s", got, raw)
	}
	if len(waited) != 1 || waited[0] != 5*time.Second {
		t.Errorf("fallback timer asked for %v, want one 5s ask the event beat", waited)
	}
}

func TestRateLimitRefusal(t *testing.T) {
	const resetCall = "api rate_limit --jq [.resources[] | select(.remaining == 0) | .reset] | max // empty"
	limited := &gh.RunError{Err: errors.New("exit status 1"), Stderr: "gh: API rate limit exceeded for user ID 1."}
	tests := []struct {
		name  string
		limit string // the call that is rate limited
		reset string // the answer to the reset lookup; empty fails it
		want  []string
	}{
		{"pr view", viewIn, "1795000000", []string{"GitHub rate limit hit; resets at 2026-11-18T11:06:40Z (in ", "; wait until then before retrying"}},
		{"pr view, reset unknown", viewIn, "", []string{"GitHub rate limit hit; reset time unknown; wait until then before retrying"}},
		{"base check runs", runsIn, "1795000000", []string{"resets at 2026-11-18T11:06:40Z (in ", "; wait until then before retrying"}},
		{"base job lookup", jobIn("5"), "1795000000", []string{"resets at 2026-11-18T11:06:40Z (in ", "; wait until then before retrying"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			paths := bus.Paths{Common: dir, Dir: dir, Log: filepath.Join(dir, "events.jsonl")}
			if err := os.WriteFile(paths.Log, []byte(okRow+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			g := &ghtest.Fake{Func: func(args []string) (string, error) {
				switch k := strings.Join(args, " "); k {
				case tt.limit:
					return "", limited
				case resetCall:
					if tt.reset == "" {
						return "", errors.New("exit status 1")
					}
					return tt.reset, nil
				case viewIn:
					return view("OPEN", "false", "MERGEABLE", okRoll), nil
				case runsIn:
					return runFailed + "5", nil
				case rulesIn:
					return `[]`, nil
				case protIn:
					return `{"contexts":[]}`, nil
				}
				return "", fmt.Errorf("no answer for %v", args)
			}}
			git := &gittest.Fake{Func: func(string, []string) (string, error) { return "", nil }}
			var stdout, stderr bytes.Buffer
			code := merge.Run(context.Background(), merge.Request{PR: "7"}, paths, &stdout, &stderr, merge.Options{GH: g, Git: git, Dir: dir, Reply: reply.Options{Clock: clock.FromEnv()}})
			if code != 1 {
				t.Errorf("code = %d, want 1", code)
			}
			for _, w := range tt.want {
				if !strings.Contains(stderr.String(), w) {
					t.Errorf("stderr = %q, want it to contain %q", stderr.String(), w)
				}
			}
			if strings.Contains(stderr.String(), "failed") || strings.Contains(stderr.String(), "could not read") || strings.Contains(stderr.String(), "is red") {
				t.Errorf("stderr = %q, want the rate limit named instead of the bare failure", stderr.String())
			}
			if slices.Contains(g.Calls(), mergeG) {
				t.Error("merged despite the refusal")
			}
		})
	}
}

func TestCrewMergeMarker(t *testing.T) {
	tests := []struct {
		name      string
		req       merge.Request
		noState   bool
		mergeFail bool
		marker    bool
		code      int
	}{
		{name: "merged", marker: true},
		{name: "merged with --no-ledger", req: merge.Request{NoLedger: true}, marker: true},
		{name: "failing merge leaves no marker", mergeFail: true, code: 1},
		{name: "no state root", noState: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			state := t.TempDir()
			paths := bus.Paths{Common: dir, Dir: dir, Log: filepath.Join(dir, "events.jsonl"), State: state}
			if tt.noState {
				paths.State = ""
			}
			if err := os.WriteFile(paths.Log, []byte(okRow+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			g := &ghtest.Fake{Out: map[string]string{viewIn: view("OPEN", "false", "MERGEABLE", okRoll), runsIn: okRuns, mergeG: "merged", rulesIn: `[]`, protIn: `{"contexts":[]}`}}
			if tt.mergeFail {
				delete(g.Out, mergeG)
			}
			gt := &gittest.Fake{Func: func(string, []string) (string, error) { return "", nil }}
			req := tt.req
			req.PR = "7"
			var stdout, stderr bytes.Buffer
			code := merge.Run(context.Background(), req, paths, &stdout, &stderr, merge.Options{GH: g, Git: gt, Dir: dir, Reply: reply.Options{Clock: clock.FromEnv()}})
			if code != tt.code {
				t.Errorf("code = %d, want %d (stderr %q)", code, tt.code, stderr.String())
			}
			if got := prmon.CrewMerged(state, "o/r", 7); got != tt.marker {
				t.Errorf("marker = %v, want %v", got, tt.marker)
			}
			if _, err := os.Stat(filepath.Join(state, "prmon")); tt.noState && err == nil {
				t.Error("wrote under the state root without paths.State")
			}
		})
	}
}

const (
	darwinPending   = `{"__typename":"CheckRun","name":"darwin","status":"QUEUED","conclusion":""}`
	okCheck         = `{"__typename":"CheckRun","name":"check","status":"COMPLETED","conclusion":"SUCCESS"}`
	darwinFailed    = `{"__typename":"CheckRun","name":"darwin","status":"COMPLETED","conclusion":"FAILURE","detailsUrl":"` + jobURL + `8"}`
	darwinCancelled = `{"__typename":"CheckRun","name":"darwin","status":"COMPLETED","conclusion":"CANCELLED"}`
	darwinGreen     = `{"__typename":"CheckRun","name":"darwin","status":"COMPLETED","conclusion":"SUCCESS"}`
	ctxPending      = `{"__typename":"StatusContext","context":"ci/mac","state":"PENDING"}`
	darwinCtxFailed = `{"__typename":"StatusContext","context":"darwin","state":"FAILURE"}`
	darwinExternal  = `{"__typename":"CheckRun","name":"darwin","status":"COMPLETED","conclusion":"FAILURE","detailsUrl":"https://app.example.com/checks/12"}`

	waiveMsg    = "built on mac1: nix-fast-build ok"
	waivedLine  = "waived check: darwin (" + waiveMsg + ")"
	waiveRefuse = "crew: merge: refusing --waive-check — "
)

func TestWaiveCheck(t *testing.T) {
	w := []string{"darwin=" + waiveMsg}
	roll := func(entries ...string) string { return "[" + strings.Join(entries, ",") + "]" }
	pendingRoll := roll(okCheck, darwinPending)
	never := " — failed without ever getting a runner"

	type row struct {
		crew, from, check, evidence, state string
		void                               bool
	}
	// Four waivers of 1000-byte evidence push the release body past bus.LineMax.
	bigEvidence := strings.Repeat("x", 1000)
	var bigRoll, bigWaivers []string
	var bigRows []row
	for _, l := range []string{"a", "b", "c", "d"} {
		bigRoll = append(bigRoll, `{"__typename":"CheckRun","name":"`+l+`","status":"QUEUED","conclusion":""}`)
		bigWaivers = append(bigWaivers, l+"="+bigEvidence)
		bigRows = append(bigRows, row{"c1", "dispatcher:c1", l, bigEvidence, "pending", false})
	}
	tests := []struct {
		name       string
		roll       string
		jobs       map[string]string
		log        string
		req        merge.Request
		env        map[string]string
		callerCrew string
		chmod      bool
		code       int
		stderr     string
		notStderr  string
		stdout     []string
		notStdout  []string
		merged     bool
		noGH       bool
		noJobCall  bool
		noPolicy   bool
		noMergeOut bool
		release    string
		rows       []row
	}{
		{name: "1 waived pending merges", roll: pendingRoll, log: okRow, req: merge.Request{WaiveChecks: w}, merged: true,
			stdout:  []string{waivedLine, "released worker:feat/x#s1-1"},
			release: "approved — PR #7 is merged; post done — " + waivedLine,
			rows:    []row{{"c1", "dispatcher:c1", "darwin", waiveMsg, "pending", false}}},
		{name: "2 dry run", roll: pendingRoll, log: okRow, req: merge.Request{WaiveChecks: w, DryRun: true},
			stdout: []string{"would waive check: darwin (" + waiveMsg + ")"}},
		{name: "3 waived started failure", roll: roll(okCheck, darwinFailed), jobs: map[string]string{jobIn("8"): startedJob}, log: okRow, req: merge.Request{WaiveChecks: w},
			code: 1, stderr: "head check darwin finished failure; a finished check is never waivable"},
		{name: "4 waived never-started failure", roll: roll(okCheck, darwinFailed), jobs: map[string]string{jobIn("8"): neverJob}, log: okRow, req: merge.Request{WaiveChecks: w},
			merged: true, stdout: []string{waivedLine + never}, rows: []row{{"c1", "dispatcher:c1", "darwin", waiveMsg, "never_started", false}}},
		{name: "5 failure lookup has no answer", roll: roll(okCheck, darwinFailed), log: okRow, req: merge.Request{WaiveChecks: w},
			code: 1, stderr: "could not tell whether head check darwin ever started"},
		{name: "6 waived cancelled", roll: roll(okCheck, darwinCancelled), log: okRow, req: merge.Request{WaiveChecks: w},
			code: 1, stderr: "finished cancelled", noJobCall: true},
		{name: "7 unknown label", roll: pendingRoll, log: okRow, req: merge.Request{WaiveChecks: []string{"darwn=x"}},
			code: 1, stderr: "no check 'darwn' on head abc123 to waive; head checks: check, darwin"},
		{name: "8a empty evidence", roll: pendingRoll, log: okRow, req: merge.Request{WaiveChecks: []string{"darwin="}},
			code: 1, stderr: "empty evidence", noGH: true},
		{name: "8b blank evidence", roll: pendingRoll, log: okRow, req: merge.Request{WaiveChecks: []string{"darwin=   "}},
			code: 1, stderr: "empty evidence", noGH: true},
		{name: "9 no equals", roll: pendingRoll, log: okRow, req: merge.Request{WaiveChecks: []string{"darwin"}},
			code: 1, stderr: "LABEL=EVIDENCE", noGH: true},
		{name: "10 duplicate label", roll: pendingRoll, log: okRow, req: merge.Request{WaiveChecks: []string{"darwin=a", "darwin=b"}},
			code: 1, stderr: "given twice", noGH: true},
		{name: "11 evidence over 1024 bytes", roll: pendingRoll, log: okRow, req: merge.Request{WaiveChecks: []string{"darwin=" + strings.Repeat("x", 1025)}},
			code: 1, stderr: "1024", noGH: true},
		{name: "12 control char in evidence", roll: pendingRoll, log: okRow, req: merge.Request{WaiveChecks: []string{"darwin=a\tb"}},
			code: 1, stderr: "control character", noGH: true},
		{name: "13 non-waived pending still refuses", roll: roll(darwinPending, ctxPending), log: okRow, req: merge.Request{WaiveChecks: w},
			code: 1, stderr: "checks still running (ci/mac)"},
		{name: "14 worker env", roll: pendingRoll, log: okRow, req: merge.Request{WaiveChecks: w}, env: map[string]string{"CREW_WORKER_ID": "worker:feat/x#s1-1"},
			code: 1, stderr: waiveRefuse + "CREW_WORKER_ID or CREW_ROLE_ID is set", notStderr: "worker or role session", noGH: true},
		{name: "15 role env", roll: pendingRoll, log: okRow, req: merge.Request{WaiveChecks: w}, env: map[string]string{"CREW_ROLE_ID": "role:feat/x:reviewer"},
			code: 1, stderr: waiveRefuse + "CREW_WORKER_ID or CREW_ROLE_ID is set", notStderr: "worker or role session", noGH: true},
		{name: "16 policy combo", roll: pendingRoll, log: okRow, req: merge.Request{WaiveChecks: w, Policy: "night"},
			code: 1, stderr: waiveRefuse + "--policy never waives a gate", noGH: true, noPolicy: true},
		{name: "17a waiver of a green check, dry run", roll: roll(okCheck, darwinGreen), log: okRow, req: merge.Request{WaiveChecks: w, DryRun: true},
			stdout: []string{"head check darwin: success (waiver not needed)"}, notStdout: []string{"would waive"}},
		{name: "17b waiver of a green check, merge", roll: roll(okCheck, darwinGreen), log: okRow, req: merge.Request{WaiveChecks: w},
			merged: true, notStdout: []string{"waived check:"}},
		{name: "18a no crew", roll: pendingRoll, req: merge.Request{WaiveChecks: w, NoLedger: true},
			code: 1, stderr: "no crew to attribute the --waive-check waiver to; pass --crew"},
		{name: "18b no crew, dry run", roll: pendingRoll, req: merge.Request{WaiveChecks: w, NoLedger: true, DryRun: true},
			code: 1, stderr: "no crew to attribute the --waive-check waiver to; pass --crew"},
		{name: "19 caller crew wins over pr_open crew", roll: pendingRoll, log: okRow, req: merge.Request{WaiveChecks: w}, callerCrew: "c9",
			merged: true, rows: []row{{"c9", "dispatcher:c9", "darwin", waiveMsg, "pending", false}}},
		{name: "20 --crew wins over caller crew", roll: pendingRoll, log: okRow, req: merge.Request{WaiveChecks: w, Crew: "c1"}, callerCrew: "c9",
			merged: true, rows: []row{{"c1", "dispatcher:c1", "darwin", waiveMsg, "pending", false}}},
		{name: "21 evidence with equals and spaces", roll: pendingRoll, log: okRow, req: merge.Request{WaiveChecks: []string{"darwin=  host=mac1 cmd=a=b  "}},
			merged: true, rows: []row{{"c1", "dispatcher:c1", "darwin", "host=mac1 cmd=a=b", "pending", false}}},
		{name: "22 invisible code point in evidence", roll: pendingRoll, log: okRow, req: merge.Request{WaiveChecks: []string{"darwin=ok\u202e"}},
			merged: true, stdout: []string{`\u{202E}`}, rows: []row{{"c1", "dispatcher:c1", "darwin", "ok\u202e", "pending", false}}},
		{name: "23 append failure refuses without merging", roll: pendingRoll, req: merge.Request{WaiveChecks: w, NoLedger: true, Crew: "c1"}, chmod: true,
			code: 1, stderr: "could not record the waiver"},
		{name: "24 empty label", roll: pendingRoll, log: okRow, req: merge.Request{WaiveChecks: []string{"=x"}},
			code: 1, stderr: "empty label", noGH: true},
		{name: "25 waived status context failure", roll: roll(okCheck, darwinCtxFailed), log: okRow, req: merge.Request{WaiveChecks: w},
			code: 1, stderr: "finished failure", noJobCall: true},
		{name: "26 waived non-Actions failure", roll: roll(okCheck, darwinExternal), log: okRow, req: merge.Request{WaiveChecks: w},
			code: 1, stderr: "finished failure", noJobCall: true},
		{name: "27 no-ledger falls back to pr_open crew", roll: pendingRoll, log: okRow, req: merge.Request{WaiveChecks: w, NoLedger: true},
			merged: true, rows: []row{{"c1", "dispatcher:c1", "darwin", waiveMsg, "pending", false}}},
		{name: "28 failed gh pr merge voids the row", roll: pendingRoll, log: okRow, req: merge.Request{WaiveChecks: w}, noMergeOut: true,
			code: 1, stderr: "gh pr merge failed", merged: true,
			rows: []row{{"c1", "dispatcher:c1", "darwin", waiveMsg, "pending", false}, {"c1", "dispatcher:c1", "darwin", waiveMsg, "pending", true}}},
		{name: "29 release keeps its instruction past a long waiver list", roll: roll(bigRoll...), log: okRow, req: merge.Request{WaiveChecks: bigWaivers},
			merged: true, release: "merged; post done", rows: bigRows},
		{name: "30 label on two non-green entries", roll: roll(okCheck, darwinPending, darwinPending), log: okRow, req: merge.Request{WaiveChecks: w},
			code: 1, stderr: "check 'darwin' matches 2 non-green entries on head abc123; a waiver names exactly one check"},
		{name: "31 never-started dry run", roll: roll(okCheck, darwinFailed), jobs: map[string]string{jobIn("8"): neverJob}, log: okRow, req: merge.Request{WaiveChecks: w, DryRun: true},
			stdout: []string{"would waive check: darwin (" + waiveMsg + ")" + never}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			paths := bus.Paths{Common: dir, Dir: dir, Log: filepath.Join(dir, "events.jsonl")}
			if tt.log != "" || tt.chmod {
				if err := os.WriteFile(paths.Log, []byte(tt.log+"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if tt.chmod {
				if os.Geteuid() == 0 {
					t.Skip("root ignores file modes")
				}
				if err := os.Chmod(paths.Log, 0o444); err != nil {
					t.Fatal(err)
				}
			}
			g := &ghtest.Fake{Out: map[string]string{viewIn: view("OPEN", "false", "MERGEABLE", tt.roll), runsIn: okRuns, mergeG: "merged", rulesIn: `[]`, protIn: `{"contexts":[]}`}}
			for k, v := range tt.jobs {
				g.Out[k] = v
			}
			if tt.noMergeOut {
				delete(g.Out, mergeG)
			}
			gt := &gittest.Fake{Func: func(string, []string) (string, error) { return "", nil }}
			policyCalled := false
			req := tt.req
			req.PR = "7"
			opts := merge.Options{
				GH: g, Git: gt, Dir: dir,
				Reply:  reply.Options{Clock: clock.FromEnv(), Sender: sender.Probes{Getenv: func(k string) string { return tt.env[k] }}},
				CrewID: func() string { return tt.callerCrew },
				Policy: func(string) (policy.Grant, error) {
					policyCalled = true
					return legacyNight, nil
				},
			}
			var stdout, stderr bytes.Buffer
			code := merge.Run(context.Background(), req, paths, &stdout, &stderr, opts)
			if code != tt.code {
				t.Errorf("code = %d, want %d (stderr %q)", code, tt.code, stderr.String())
			}
			if !strings.Contains(stderr.String(), tt.stderr) || (tt.stderr == "" && stderr.Len() != 0) {
				t.Errorf("stderr = %q, want it to contain %q", stderr.String(), tt.stderr)
			}
			if tt.notStderr != "" && strings.Contains(stderr.String(), tt.notStderr) {
				t.Errorf("stderr = %q, must not contain %q", stderr.String(), tt.notStderr)
			}
			for _, s := range tt.stdout {
				if !strings.Contains(stdout.String(), s) {
					t.Errorf("stdout = %q, want it to contain %q", stdout.String(), s)
				}
			}
			for _, s := range tt.notStdout {
				if strings.Contains(stdout.String(), s) {
					t.Errorf("stdout = %q, must not contain %q", stdout.String(), s)
				}
			}
			var merged bool
			for _, c := range g.Calls() {
				if strings.HasPrefix(c, "pr merge") {
					merged = true
				}
				if tt.noJobCall && strings.Contains(c, "actions/jobs/") {
					t.Errorf("unexpected jobs lookup %q", c)
				}
			}
			if merged != tt.merged {
				t.Errorf("merged = %v, want %v (calls %v)", merged, tt.merged, g.Calls())
			}
			if tt.noGH && len(g.Calls()) != 0 {
				t.Errorf("gh calls = %v, want none", g.Calls())
			}
			if tt.noPolicy && policyCalled {
				t.Error("policy loader was called, want it untouched")
			}
			data, err := os.ReadFile(paths.Log)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			if tt.release != "" && !strings.Contains(string(data), tt.release) {
				t.Errorf("bus lacks the release %q:\n%s", tt.release, data)
			}
			var got []map[string]any
			for _, line := range strings.Split(string(data), "\n") {
				var m map[string]any
				if line == "" || json.Unmarshal([]byte(line), &m) != nil || m["kind"] != "check_waiver" {
					continue
				}
				got = append(got, m)
			}
			if len(got) != len(tt.rows) {
				t.Fatalf("check_waiver rows = %d, want %d:\n%s", len(got), len(tt.rows), data)
			}
			for i, want := range tt.rows {
				m := got[i]
				exp := map[string]any{
					"crew_id": want.crew, "from": want.from, "gh_repo": "o/r", "pr": float64(7),
					"pr_url": prURL, "head": "abc123", "check": want.check, "evidence": want.evidence, "state": want.state,
				}
				if want.void {
					exp["void"] = true
				} else if _, has := m["void"]; has {
					t.Errorf("row %d has a void field: %v", i, m)
				}
				for k, v := range exp {
					if m[k] != v {
						t.Errorf("row %d %s = %#v, want %#v", i, k, m[k], v)
					}
				}
				if _, has := m["to"]; has {
					t.Errorf("row %d has a to field: %v", i, m)
				}
			}
		})
	}
}

func TestLedgerUsesTrustedTaskRecord(t *testing.T) {
	run := func(t *testing.T, rows []string, record, wtDoc string) (int, string) {
		dir := t.TempDir()
		if record != "" {
			if err := os.MkdirAll(filepath.Join(dir, "tasks", "feat"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "tasks", "feat", "x"), []byte(record), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		wt := filepath.Join(dir, "wt")
		if err := os.Mkdir(wt, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(wt, "WORKER_TASK.md"), []byte(wtDoc), 0o644); err != nil {
			t.Fatal(err)
		}
		paths := bus.Paths{Common: dir, Dir: dir, Log: filepath.Join(dir, "events.jsonl")}
		if err := os.WriteFile(paths.Log, []byte(strings.Join(rows, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		g := &ghtest.Fake{Out: map[string]string{viewIn: view("OPEN", "false", "MERGEABLE", okRoll), runsIn: okRuns, mergeG: "merged", rulesIn: `[]`, protIn: `{"contexts":[]}`}}
		gt := &gittest.Fake{Func: func(string, []string) (string, error) {
			return "worktree " + wt + "\nHEAD x\nbranch refs/heads/feat/x\n", nil
		}}
		var stdout, stderr bytes.Buffer
		code := merge.Run(context.Background(), merge.Request{PR: "7"}, paths, &stdout, &stderr, merge.Options{GH: g, Git: gt, Dir: dir, Reply: reply.Options{Clock: clock.FromEnv()}})
		return code, stderr.String()
	}
	// verified is a crew verify run on head that passed every runnable item of doc.
	verified := func(doc, head string) []string {
		items := acceptance.Parse(doc)
		sha := acceptance.ItemsHash(items)
		row := func(id string) string {
			return fmt.Sprintf(`{"ts":0,"crew_id":"c1","from":"worker:feat/x#s1-1","to":"dispatcher:c1","kind":"verify","body":{"run":1,"head":%q,"task_sha":%q,"id":%q,"cmd":"","expect":"","result":"pass","exit":0,"ms":1}}`, head, sha, id)
		}
		var rows []string
		for _, it := range acceptance.Runnable(items) {
			rows = append(rows, row(it.ID))
		}
		return append(rows, row("_run"))
	}
	const (
		allRunnable = "tier: trivial\n## Acceptance\n- AC1: `go test` passes\n- AC2: `go vet` passes\n"
		oneFree     = "tier: trivial\n## Acceptance\n- AC1: `go test` passes\n- AC2: docs read well\n"
	)
	emptyRow := strings.Replace(okRow, "AC1 pass(bats)", "", 1)

	t.Run("an empty detail validates when every item is runnable and verified on the PR head", func(t *testing.T) {
		if code, msg := run(t, append(verified(allRunnable, "abc123"), emptyRow), allRunnable, "## Acceptance\n- AC1: x\n"); code != 0 {
			t.Errorf("code %d stderr %q, want the ledger to validate", code, msg)
		}
	})
	t.Run("a runnable record without a verify run is refused", func(t *testing.T) {
		code, msg := run(t, []string{emptyRow}, allRunnable, "## Acceptance\n- AC1: x\n")
		if code != 1 || !strings.Contains(msg, "the verify gate of worker:feat/x#s1-1 no longer passes on the PR head: no crew verify run") {
			t.Errorf("code %d stderr %q, want the verify gate refusal", code, msg)
		}
	})
	t.Run("a verify run on another head is refused", func(t *testing.T) {
		code, msg := run(t, append(verified(allRunnable, "old"), emptyRow), allRunnable, "## Acceptance\n- AC1: x\n")
		if code != 1 || !strings.Contains(msg, "head moved since the last crew verify (old→abc123)") {
			t.Errorf("code %d stderr %q, want the verify gate refusal", code, msg)
		}
	})
	t.Run("without a trusted record a runnable worktree doc gets no exemption", func(t *testing.T) {
		code, msg := run(t, append(verified(allRunnable, "abc123"), emptyRow), "", allRunnable)
		if code != 1 || !strings.Contains(msg, "the task doc has an acceptance list") {
			t.Errorf("code %d stderr %q, want the empty-detail refusal", code, msg)
		}
	})
	t.Run("coverage follows the record, not an edited worktree doc", func(t *testing.T) {
		code, msg := run(t, append(verified(oneFree, "abc123"), okRow), oneFree, "## Acceptance\n- AC1: x\n")
		if code != 1 || !strings.Contains(msg, "AC2") {
			t.Errorf("code %d stderr %q, want a refusal naming AC2", code, msg)
		}
	})
}

const (
	rulesIn = "api --paginate repos/{owner}/{repo}/rules/branches/main?per_page=100"
	protIn  = "api repos/{owner}/{repo}/branches/main/protection/required_status_checks"
)

func requiredRules(contexts ...string) string {
	var cs []string
	for _, c := range contexts {
		cs = append(cs, fmt.Sprintf(`{"context":%q}`, c))
	}
	return `[{"type":"required_status_checks","parameters":{"required_status_checks":[` + strings.Join(cs, ",") + `]}}]`
}

func TestNonRequiredChecks(t *testing.T) {
	unprotected := &gh.RunError{Err: errors.New("exit status 1"), Stderr: "gh: Branch not protected (HTTP 404)"}
	limited := &gh.RunError{Err: errors.New("exit status 1"), Stderr: "gh: API rate limit exceeded for user ID 1."}
	roll := func(entries ...string) string { return "[" + strings.Join(entries, ",") + "]" }
	notRequired := func(verb string) string {
		return "head check darwin: " + verb + ", not required by main — not waited for"
	}
	tests := []struct {
		name     string
		roll     string
		rules    string
		rulesErr error
		protErr  error
		jobs     map[string]string
		policy   bool
		code     int
		stderr   string
		stdout   string
		merged   bool
	}{
		{name: "pending non-required merges", roll: roll(okCheck, darwinPending), rules: requiredRules("check"), protErr: unprotected,
			merged: true, stdout: notRequired("still running")},
		{name: "pending non-required merges under policy", roll: roll(okCheck, darwinPending), rules: requiredRules("check"), protErr: unprotected,
			policy: true, merged: true, stdout: notRequired("still running")},
		{name: "pending status context non-required merges", roll: roll(okCheck, ctxPending), rules: requiredRules("check"), protErr: unprotected,
			merged: true, stdout: "head check ci/mac: still running, not required by main — not waited for"},
		{name: "failed non-required refuses", roll: roll(okCheck, darwinCancelled), rules: requiredRules("check"), protErr: unprotected,
			code: 1, stderr: "head check darwin is cancelled"},
		{name: "pending required refuses", roll: roll(okCheck, darwinPending), rules: requiredRules("check", "darwin"), protErr: unprotected,
			code: 1, stderr: "checks still running (darwin)"},
		{name: "required read error refuses", roll: roll(okCheck, darwinPending), rulesErr: errors.New("boom"), protErr: unprotected,
			code: 1, stderr: "checks still running (darwin); retry when they finish (required checks of main could not be read"},
		{name: "nothing required refuses", roll: roll(okCheck, darwinPending), rules: `[]`, protErr: unprotected,
			code: 1, stderr: "checks still running (darwin); retry when they finish (required checks of main could not be read: no required status checks found for main"},
		{name: "required context without an entry", roll: roll(okCheck, darwinPending), rules: requiredRules("check", "ghost"), protErr: unprotected,
			code: 1, stderr: "required check ghost has not reported"},
		{name: "all green but a required check has not reported", roll: roll(okCheck), rules: requiredRules("check", "ghost"), protErr: unprotected,
			code: 1, stderr: "required check ghost has not reported on head abc123 yet; retry when it does"},
		{name: "all green but required read fails", roll: roll(okCheck), rulesErr: errors.New("boom"), protErr: unprotected,
			code: 1, stderr: "required checks of main could not be read: read rules of main: boom; cannot tell whether a required check has not reported yet"},
		{name: "never-started non-required merges", roll: roll(okCheck, darwinFailed), rules: requiredRules("check"), protErr: unprotected,
			jobs: map[string]string{jobIn("8"): neverJob}, merged: true, stdout: notRequired("never started")},
		{name: "never-started required refuses", roll: roll(okCheck, darwinFailed), rules: requiredRules("check", "darwin"), protErr: unprotected,
			jobs: map[string]string{jobIn("8"): neverJob}, code: 1, stderr: "head check darwin is failure"},
		{name: "started non-required failure refuses", roll: roll(okCheck, darwinFailed), rules: requiredRules("check"), protErr: unprotected,
			jobs: map[string]string{jobIn("8"): startedJob}, code: 1, stderr: "head check darwin is failure"},
		{name: "rate limited required read", roll: roll(okCheck, darwinPending), rulesErr: limited, protErr: unprotected,
			code: 1, stderr: "GitHub rate limit hit"},
		{name: "protection 404 of another kind fails closed", roll: roll(okCheck, darwinPending), rules: requiredRules("check"),
			protErr: &gh.RunError{Err: errors.New("exit status 1"), Stderr: "gh: Not Found (HTTP 404)"},
			code:    1, stderr: "checks still running (darwin)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			run := func(dry bool) (code int, stdout, stderr string, g *ghtest.Fake) {
				dir := t.TempDir()
				paths := bus.Paths{Common: dir, Dir: dir, Log: filepath.Join(dir, "events.jsonl")}
				if err := os.WriteFile(paths.Log, []byte(okRow+"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				g = &ghtest.Fake{Func: func(args []string) (string, error) {
					k := strings.Join(args, " ")
					switch k {
					case viewIn:
						return view("OPEN", "false", "MERGEABLE", tt.roll), nil
					case runsIn:
						return okRuns, nil
					case mergeG:
						return "merged", nil
					case rulesIn:
						return tt.rules, tt.rulesErr
					case protIn:
						return "", tt.protErr
					case "api rate_limit --jq [.resources[] | select(.remaining == 0) | .reset] | max // empty":
						return "1795000000", nil
					}
					if out, ok := tt.jobs[k]; ok {
						return out, nil
					}
					return "", fmt.Errorf("no answer for %v", args)
				}}
				git := &gittest.Fake{Func: func(string, []string) (string, error) { return "", nil }}
				req := merge.Request{PR: "7", Crew: "c1", DryRun: dry}
				o := merge.Options{GH: g, Git: git, Dir: dir, Reply: reply.Options{Clock: clock.FromEnv()}}
				if tt.policy {
					req.Policy = "night"
					o.Policy = func(string) (policy.Grant, error) { return legacyNight, nil }
				}
				var out, errb bytes.Buffer
				code = merge.Run(context.Background(), req, paths, &out, &errb, o)
				return code, out.String(), errb.String(), g
			}
			code, _, stderr, g := run(false)
			if code != tt.code {
				t.Fatalf("code = %d, want %d (stderr %q)", code, tt.code, stderr)
			}
			if !strings.Contains(stderr, tt.stderr) {
				t.Errorf("stderr = %q, want it to contain %q", stderr, tt.stderr)
			}
			if got := slices.Contains(g.Calls(), mergeG); got != tt.merged {
				t.Errorf("merged = %v, want %v", got, tt.merged)
			}
			// The report line only prints on a dry run.
			if tt.stdout != "" {
				if _, stdout, _, _ := run(true); !strings.Contains(stdout, tt.stdout) {
					t.Errorf("dry-run stdout = %q, want it to contain %q", stdout, tt.stdout)
				}
			}
		})
	}
}

func TestReReviewByProtocol(t *testing.T) {
	const (
		dispatchLight = `{"ts":0,"crew_id":"c1","kind":"dispatch","branch":"feat/x","session":"s1-1","worker_id":"worker:feat/x#s1-1","protocol":"light"}`
		dispatchFull  = `{"ts":0,"crew_id":"c1","kind":"dispatch","branch":"feat/x","session":"s1-1","worker_id":"worker:feat/x#s1-1","protocol":"full"}`
		resumeLight   = `{"ts":2,"crew_id":"c1","kind":"resume","branch":"feat/x","session":"s2-2","worker_id":"worker:feat/x#s2-2","protocol":"light"}`
		resumeFull    = `{"ts":2,"crew_id":"c1","kind":"resume","branch":"feat/x","session":"s2-2","worker_id":"worker:feat/x#s2-2","protocol":"full"}`
		okRowResumed  = `{"ts":3,"crew_id":"c1","from":"worker:feat/x#s2-2","to":"dispatcher:c1","kind":"status","body":{"state":"pr_open","detail":"AC1 pass(bats)","pr_url":"` + prURL + `"}}`
	)
	tests := []struct {
		name   string
		rows   []string
		record string
		wtDoc  string
		noWT   bool
		code   int
		want   string
	}{
		{
			name: "migrated light run with no task record and no worktree skips rereview",
			rows: []string{dispatchLight, okRow, fixedSeam},
			noWT: true,
			code: 0,
		},
		{
			name:   "light dispatch skips rereview even with standard task record",
			rows:   []string{dispatchLight, okRow, fixedSeam},
			record: "tier: standard\nkind: implement\n",
			code:   0,
		},
		{
			name:   "full dispatch enforces rereview",
			rows:   []string{dispatchFull, okRow, fixedSeam},
			record: "tier: standard\nkind: implement\n",
			code:   1,
			want:   "the re-review gate of worker:feat/x#s1-1 no longer passes",
		},
		{
			name:  "full dispatch cannot be bypassed by tampered worktree protocol light",
			rows:  []string{dispatchFull, okRow, fixedSeam},
			wtDoc: "tier: standard\nkind: implement\nprotocol: light\n",
			code:  1,
			want:  "the re-review gate of worker:feat/x#s1-1 no longer passes",
		},
		{
			name:  "absent bus protocol cannot be bypassed by tampered worktree protocol light",
			rows:  []string{okRow, fixedSeam},
			wtDoc: "tier: standard\nkind: implement\nprotocol: light\n",
			code:  1,
			want:  "the re-review gate of worker:feat/x#s1-1 no longer passes",
		},
		{
			name:   "resume full overrides earlier dispatch light and trusted protocol light",
			rows:   []string{dispatchLight, fixedSeam, resumeFull, okRowResumed},
			record: "tier: standard\nkind: implement\nprotocol: light\n",
			code:   1,
			want:   "the re-review gate of worker:feat/x#s2-2 no longer passes",
		},
		{
			name:   "resume light overrides earlier dispatch full and trusted protocol full",
			rows:   []string{dispatchFull, fixedSeam, resumeLight, okRowResumed},
			record: "tier: standard\nkind: implement\nprotocol: full\n",
			code:   0,
		},
		{
			name:   "legacy trusted record with body protocol light still enforces rereview",
			rows:   []string{okRow, fixedSeam},
			record: "tier: standard\nkind: implement\n\n## Task\nprotocol: light\n",
			code:   1,
			want:   "the re-review gate of worker:feat/x#s1-1 no longer passes",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if tt.record != "" {
				if err := os.MkdirAll(filepath.Join(dir, "tasks", "feat"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "tasks", "feat", "x"), []byte(tt.record), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			wtList := ""
			if !tt.noWT {
				wt := filepath.Join(dir, "wt")
				if err := os.Mkdir(wt, 0o755); err != nil {
					t.Fatal(err)
				}
				doc := tt.wtDoc
				if doc == "" {
					doc = "tier: standard\nkind: implement\n"
				}
				if err := os.WriteFile(filepath.Join(wt, "WORKER_TASK.md"), []byte(doc), 0o644); err != nil {
					t.Fatal(err)
				}
				wtList = "worktree " + wt + "\nHEAD x\nbranch refs/heads/feat/x\n"
			}
			paths := bus.Paths{Common: dir, Dir: dir, Log: filepath.Join(dir, "events.jsonl")}
			if err := os.WriteFile(paths.Log, []byte(strings.Join(tt.rows, "\n")+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			g := &ghtest.Fake{Out: map[string]string{viewIn: view("OPEN", "false", "MERGEABLE", okRoll), runsIn: okRuns, mergeG: "merged", rulesIn: `[]`, protIn: `{"contexts":[]}`}}
			gt := &gittest.Fake{Func: func(string, []string) (string, error) { return wtList, nil }}
			var stdout, stderr bytes.Buffer
			code := merge.Run(context.Background(), merge.Request{PR: "7"}, paths, &stdout, &stderr, merge.Options{GH: g, Git: gt, Dir: dir, Reply: reply.Options{Clock: clock.FromEnv()}})
			if code != tt.code {
				t.Errorf("code = %d, want %d (stderr %q)", code, tt.code, stderr.String())
			}
			if tt.want != "" && !strings.Contains(stderr.String(), tt.want) {
				t.Errorf("stderr = %q, want it to contain %q", stderr.String(), tt.want)
			}
		})
	}
}
