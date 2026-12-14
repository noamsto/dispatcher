package sup

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/sup/event"
)

// toolPolicyRun is a tool-policy RunRun request over fx's repo and its options.
func toolPolicyRun(t *testing.T, fx *e2eFx) (RunRequest, RunOptions) {
	t.Helper()
	req := RunRequest{
		Crew: e2eCrew, Worker: e2eWorker, Engine: "claude", Work: fx.repo, Session: e2eSession,
		Argv: []string{"claude"}, Policy: "tool", Branch: "feat/e2e",
	}
	env := map[string]string{"HOME": fx.home, "XDG_STATE_HOME": filepath.Join(fx.home, "state")}
	approverFile := filepath.Join(t.TempDir(), "approver")
	return req, RunOptions{
		ApproverPath: func() (string, error) { return approverFile, nil },
		Getwd:        func() (string, error) { return fx.repo, nil },
		Getenv:       func(k string) string { return env[k] },
		Environ:      func() []string { return nil },
		GrantRoots:   func(context.Context) ([]string, error) { return nil, nil },
		Build:        Build{GatePath: fx.gate, GateSHA256: fx.gateSHA},
	}
}

// runPolicy calls RunRun over fx's repo with a tool-policy request edited by
// edit; every case here refuses before a child starts.
func runPolicy(t *testing.T, fx *e2eFx, edit func(*RunRequest, *RunOptions)) (int, string) {
	t.Helper()
	req, o := toolPolicyRun(t, fx)
	edit(&req, &o)
	var se bytes.Buffer
	code := RunRun(context.Background(), req, &bytes.Buffer{}, &se, o)
	return code, se.String()
}

func TestSelectPolicyProtectsApproverFile(t *testing.T) {
	fx := newE2E(t)
	req, o := toolPolicyRun(t, fx)
	file, err := o.ApproverPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mk := func(engine, tool string, input map[string]any) *event.Request {
		raw, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		return &event.Request{
			ID: "r1", Engine: engine, Class: event.ClassPermission, Tool: tool, Input: raw, DecisionReasonType: "workingDir",
		}
	}
	for _, c := range []struct {
		name, engine, reason string
		r                    *event.Request
	}{
		{"claude Write", "claude", "approver file", mk("claude", "Write", map[string]any{"file_path": file})},
		{"claude Edit", "claude", "approver file", mk("claude", "Edit", map[string]any{"file_path": file})},
		{"pi write", "pi", "approver file", mk("pi", "write", map[string]any{"path": file})},
		{"pi bash", "pi", "protected target", mk("pi", "bash", map[string]any{"command": "printf x > " + file})},
	} {
		t.Run(c.name, func(t *testing.T) {
			req.Engine = c.engine
			pol, err := selectPolicy(context.Background(), req, fx.repo, fx.crew(), file, o, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			out := pol.Decide(c.r)
			if out.Escalate || out.Verdict != "deny" || !strings.Contains(out.Reason, c.reason) {
				t.Fatalf("Decide = %+v, want deny naming %q", out, c.reason)
			}
		})
	}
}

// TestSelectPolicyUnattended: the tool policy crew sup run wires denies a
// permission request it would escalate, naming the blocked line to post; every
// other outcome passes through, and a question still escalates.
func TestSelectPolicyUnattended(t *testing.T) {
	fx := newE2E(t)
	req, o := toolPolicyRun(t, fx)
	req.LaunchMode = "auto"
	pol, err := selectPolicy(context.Background(), req, fx.repo, fx.crew(), "", o, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	mk := func(class event.Class, tool string, input map[string]any) *event.Request {
		raw, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		r := &event.Request{ID: "r1", Engine: "claude", Class: class, Tool: tool, Input: raw, DecisionReasonType: "workingDir"}
		if p, ok := input["file_path"].(string); ok {
			r.Detail = event.Detail{Kind: "write", Path: p}
		}
		return r
	}
	for _, c := range []struct {
		name, want, reason string
		r                  *event.Request
	}{
		{"escalating permission", "deny",
			`outside the unattended policy: write baseline: not under a writable root: /nonexistent/x (resolved /nonexistent/x) — post blocked "permission: Write /nonexistent/x" and wait for the dispatcher`,
			mk(event.ClassPermission, "Write", map[string]any{"file_path": "/nonexistent/x"})},
		{"allow passes", "allow_once", "write baseline",
			mk(event.ClassPermission, "Write", map[string]any{"file_path": filepath.Join(fx.repo, "n.go")})},
		{"question escalates", "escalate", "answer request", mk(event.ClassQuestion, "AskUserQuestion", map[string]any{})},
		{"plan exit allowed", "allow_once", "plan exit", mk(event.ClassPlan, "ExitPlanMode", map[string]any{})},
	} {
		out := pol.Decide(c.r)
		got := string(out.Verdict)
		if out.Escalate {
			got = "escalate"
		}
		if got != c.want || !strings.Contains(out.Reason, c.reason) {
			t.Errorf("%s: Decide = %s %q, want %s containing %q", c.name, got, out.Reason, c.want, c.reason)
		}
	}
}

// TestUnattendedDenyLine: the line the worker is told to post carries only
// what the supervisor's own blocked row would, never a command's arguments.
func TestUnattendedDenyLine(t *testing.T) {
	const token = "sk-ant-api03-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	cmd := `curl -H "Authorization: Bearer ` + token + `" https://example.invalid`
	r := &event.Request{Tool: "Bash", Class: event.ClassPermission, Detail: event.Detail{Kind: "bash", Command: cmd}}
	got := unattendedDeny(r, "claude bash grammar")
	if strings.Contains(got, token) || strings.Contains(got, "Authorization") {
		t.Fatalf("deny reason leaks the command's arguments: %q", got)
	}
	if want := `post blocked "permission: Bash curl …" and wait`; !strings.Contains(got, want) {
		t.Fatalf("deny reason %q, want it to contain %q", got, want)
	}

	web := &event.Request{Tool: "WebFetch", Class: event.ClassPermission,
		Detail: event.Detail{Kind: "web", URL: "https://api.example.invalid/x?access_token=" + token}}
	got = unattendedDeny(web, "web baseline: WebFetch escalates")
	if strings.Contains(got, token) || strings.Contains(got, "access_token") {
		t.Fatalf("deny reason leaks the URL's query: %q", got)
	}
	if want := `"permission: WebFetch api.example.invalid"`; !strings.Contains(got, want) {
		t.Fatalf("deny reason %q, want it to contain %q", got, want)
	}
}

func TestPolicyUsageLaunchModeMatchesArgv(t *testing.T) {
	req := RunRequest{Worker: e2eWorker, Policy: "tool", Branch: workerBranch(e2eWorker), LaunchMode: "auto"}
	for _, argv := range [][]string{
		{"claude", "--permission-mode", "auto"},
		{"claude", "--permission-mode=default", "--permission-mode=auto"},
	} {
		req.Argv = argv
		if got := policyUsage(req); got != "" {
			t.Errorf("policyUsage(argv %q) = %q, want none", argv, got)
		}
	}
}

func TestPolicyUsageScope(t *testing.T) {
	req := RunRequest{Worker: e2eWorker, Policy: "tool", Branch: workerBranch(e2eWorker)}
	for _, s := range []struct{ slug, url, base string }{
		{"acme/widget", "git@github.com:acme/widget.git", "main"},
		{"acme/widget.go", "https://github.com/acme/widget.go.git", "feat/parent"},
		{"", "", "main"},
		{"", "", ""},
	} {
		req.Slug, req.PushURL, req.Base = s.slug, s.url, s.base
		if got := policyUsage(req); got != "" {
			t.Errorf("policyUsage(%+v) = %q, want none", s, got)
		}
	}
}

func TestRunPolicyFlagsRefused(t *testing.T) {
	notDir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notDir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		edit func(*RunRequest, *RunOptions)
		code int
		want string
	}{
		{"unknown policy", func(r *RunRequest, _ *RunOptions) { r.Policy = "allow-all" }, exitUsage, "--policy must be deny-all or tool"},
		{"tool without branch", func(r *RunRequest, _ *RunOptions) { r.Branch = "" }, exitUsage, "--policy tool requires --branch"},
		{"branch mismatch", func(r *RunRequest, _ *RunOptions) { r.Branch = "feat/other" }, exitUsage, "is not the branch of --worker"},
		{"branch without tool", func(r *RunRequest, _ *RunOptions) { r.Policy = "" }, exitUsage, "need --policy tool"},
		{"ro-root without tool", func(r *RunRequest, _ *RunOptions) { r.Policy, r.Branch, r.RORoots = "deny-all", "", []string{"/"} }, exitUsage, "need --policy tool"},
		{"launch-mode without tool", func(r *RunRequest, _ *RunOptions) { r.Policy, r.Branch, r.LaunchMode = "deny-all", "", "auto" }, exitUsage, "need --policy tool"},
		{"slug without tool", func(r *RunRequest, _ *RunOptions) {
			r.Policy, r.Branch, r.Slug, r.PushURL = "deny-all", "", "acme/widget", "git@github.com:acme/widget.git"
		}, exitUsage, "need --policy tool"},
		{"base without tool", func(r *RunRequest, _ *RunOptions) { r.Policy, r.Branch, r.Base = "", "", "main" }, exitUsage, "need --policy tool"},
		{"slug without push-url", func(r *RunRequest, _ *RunOptions) { r.Slug = "acme/widget" }, exitUsage, "--slug and --push-url go together"},
		{"push-url without slug", func(r *RunRequest, _ *RunOptions) { r.PushURL = "git@github.com:acme/widget.git" }, exitUsage, "--slug and --push-url go together"},
		{"slug not owner/repo", func(r *RunRequest, _ *RunOptions) { r.Slug, r.PushURL = "widget", "git@github.com:acme/widget.git" }, exitUsage, `--slug "widget" is not owner/repo`},
		{"push-url with a space", func(r *RunRequest, _ *RunOptions) {
			r.Slug, r.PushURL = "acme/widget", "git@github.com:acme/widget.git x"
		}, exitUsage, "--push-url"},
		{"base like a flag", func(r *RunRequest, _ *RunOptions) { r.Base = "--force" }, exitUsage, `--base "--force" is not printable ASCII`},
		{"launch-mode not in argv", func(r *RunRequest, _ *RunOptions) { r.LaunchMode = "auto" },
			exitUsage, `--launch-mode "auto" is not the engine argv's --permission-mode ""`},
		{"launch-mode differs from argv", func(r *RunRequest, _ *RunOptions) {
			r.LaunchMode, r.Argv = "auto", []string{"claude", "--permission-mode", "auto", "--permission-mode=bypassPermissions"}
		}, exitUsage, `--permission-mode "bypassPermissions"`},
		{"dotdot branch", func(r *RunRequest, _ *RunOptions) {
			r.Worker, r.Branch = "worker:feat/../x#s1", "feat/../x"
		}, exitRefused, "empty, . or .. component"},
		{"empty component", func(r *RunRequest, _ *RunOptions) {
			r.Worker, r.Branch = "role:feat//x:critic", "feat//x"
		}, exitRefused, "empty, . or .. component"},
		{"relative ro-root", func(r *RunRequest, _ *RunOptions) { r.RORoots = []string{"rel/dir"} }, exitRefused, "is not absolute"},
		{"missing ro-root", func(r *RunRequest, _ *RunOptions) { r.RORoots = []string{"/nonexistent/ro"} }, exitRefused, "not an existing directory"},
		{"file ro-root", func(r *RunRequest, _ *RunOptions) { r.RORoots = []string{notDir} }, exitRefused, "not an existing directory"},
		{"relative XDG_STATE_HOME", func(_ *RunRequest, o *RunOptions) {
			o.Getenv = func(k string) string {
				return map[string]string{"HOME": "/home/x", "XDG_STATE_HOME": "state"}[k]
			}
		}, exitRefused, "XDG_STATE_HOME"},
		{"relative HOME", func(_ *RunRequest, o *RunOptions) {
			o.Getenv = func(k string) string { return map[string]string{"HOME": "home"}[k] }
		}, exitRefused, "HOME \"home\" is not absolute"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newE2E(t)
			code, errs := runPolicy(t, fx, tc.edit)
			if code != tc.code || !strings.Contains(errs, tc.want) {
				t.Fatalf("exit %d stderr %q, want exit %d naming %q", code, errs, tc.code, tc.want)
			}
		})
	}
}

func TestRunToolPolicyRefusesWorkAtHome(t *testing.T) {
	fx := newE2E(t)
	code, errs := runPolicy(t, fx, func(_ *RunRequest, o *RunOptions) {
		o.Getenv = func(k string) string { return map[string]string{"HOME": fx.repo}[k] }
	})
	if code != exitRefused || !strings.Contains(errs, "contains home") {
		t.Fatalf("exit %d stderr %q, want a refusal naming home", code, errs)
	}
}

func TestWorkerBranch(t *testing.T) {
	if got := workerBranch("role:feat/x:critic"); got != "feat/x" {
		t.Errorf("role branch %q", got)
	}
	if got := workerBranch("worker:feat/x#s2"); got != "feat/x" {
		t.Errorf("worker branch %q", got)
	}
}

func TestRunPiGateRefused(t *testing.T) {
	isolate(t)
	good := writeGate(t, "gate")
	for name, b := range map[string]Build{
		"empty":    {},
		"mismatch": {GatePath: good.Path, GateSHA256: strings.Repeat("0", 64)},
		"missing":  {GatePath: filepath.Join(t.TempDir(), "gone.ts"), GateSHA256: good.SHA256},
	} {
		t.Run(name, func(t *testing.T) {
			var se bytes.Buffer
			code := RunRun(context.Background(), RunRequest{
				Crew: e2eCrew, Worker: e2eWorker, Engine: "pi", Work: t.TempDir(), Session: e2eSession, Argv: []string{"pi"},
			}, &bytes.Buffer{}, &se, RunOptions{Build: b, ApproverPath: func() (string, error) { return filepath.Join(t.TempDir(), "approver"), nil }})
			if code != exitRefused || !strings.Contains(se.String(), "crew: sup run: pi gate: ") {
				t.Fatalf("exit %d stderr %q, want a pi gate refusal", code, se.String())
			}
		})
	}
}

func TestGrantRootsFromEnv(t *testing.T) {
	got, err := grantRoots(func(k string) string {
		return map[string]string{"DISPATCH_GRANT_ROOTS": "/a::/b:"}[k]
	})(context.Background())
	if err != nil || strings.Join(got, ",") != "/a,/b" {
		t.Fatalf("roots %q err %v", got, err)
	}
}

func TestGrantRootsFromConfig(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "dispatch-config")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho '{\"grantRoots\":[\"/g1\",\"/g2\"]}'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DISPATCH_CONFIG_BIN", bin)
	got, err := grantRoots(func(string) string { return "" })(context.Background())
	if err != nil || strings.Join(got, ",") != "/g1,/g2" {
		t.Fatalf("roots %q err %v", got, err)
	}
	t.Setenv("DISPATCH_CONFIG_BIN", filepath.Join(t.TempDir(), "missing"))
	if got, err := grantRoots(func(string) string { return "" })(context.Background()); err == nil || got != nil {
		t.Fatalf("missing resolver: roots %q err %v, want an error and none", got, err)
	}
}

func TestRunRefusesRefusedEngine(t *testing.T) {
	fx := newE2E(t)
	code, errs := runPolicy(t, fx, func(r *RunRequest, _ *RunOptions) {
		r.Engine, r.Argv = "agy", []string{"agy"}
	})
	want := "crew: sup run: agy: refused: agy acp cannot gate file edits (V6 saw a write outside the session cwd without a permission request)\n"
	if code != exitRefused || errs != want {
		t.Fatalf("exit %d stderr %q, want exit %d stderr %q", code, errs, exitRefused, want)
	}
}

func TestRunRefusesGrok(t *testing.T) {
	fx := newE2E(t)
	code, errs := runPolicy(t, fx, func(r *RunRequest, _ *RunOptions) {
		r.Engine, r.Argv = "grok", []string{"grok"}
	})
	want := "crew: sup run: grok: refused: grok runs reads anywhere and calls covered by imported Claude allow rules without asking, so crew policy and the secret-read guard never see them\n"
	if code != exitRefused || errs != want {
		t.Fatalf("exit %d stderr %q, want exit %d stderr %q", code, errs, exitRefused, want)
	}
}

func TestRunUnknownEngineListsStartable(t *testing.T) {
	fx := newE2E(t)
	code, errs := runPolicy(t, fx, func(r *RunRequest, _ *RunOptions) {
		r.Engine, r.Argv = "nope", []string{"nope"}
	})
	if code != exitUsage || !strings.Contains(errs, "claude or pi") || strings.Contains(errs, "agy") || strings.Contains(errs, "grok") {
		t.Fatalf("exit %d stderr %q, want exit %d listing claude or pi without agy or grok", code, errs, exitUsage)
	}
}

// TestSelectPolicyArtifactsDir: dispatch stamps artifacts_dir as the repo's
// <common>/crew/artifacts/<branch>, in both crew layouts, so a headless
// worker of either engine can write there, and never in another branch's.
func TestSelectPolicyArtifactsDir(t *testing.T) {
	for _, layout := range []int{1, 2} {
		t.Run(fmt.Sprintf("layout %d", layout), func(t *testing.T) {
			fx := newE2E(t)
			if layout == 2 {
				store := bus.StoreDir(bus.StateRoot(os.Getenv), e2eCrew)
				if err := os.MkdirAll(store, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(store, "meta.json"), []byte("{}\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			wt := linkedWorktree(t, fx.repo)
			ctx := context.Background()
			paths, err := bus.Locate(ctx, wt)
			if err != nil {
				t.Fatal(err)
			}
			crew, err := paths.Crew(e2eCrew)
			if err != nil {
				t.Fatal(err)
			}
			if crew.Layout != layout {
				t.Fatalf("crew layout %d, want %d", crew.Layout, layout)
			}
			arts := filepath.Join(fx.repo, ".git", "crew", "artifacts")
			own, other := filepath.Join(arts, "feat", "e2e"), filepath.Join(arts, "feat", "other")
			for _, d := range []string{own, other} {
				if err := os.MkdirAll(d, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			for _, c := range []struct {
				engine, tool, key string
			}{{"claude", "Write", "file_path"}, {"pi", "write", "path"}} {
				req, o := toolPolicyRun(t, fx)
				req.Engine, req.Work = c.engine, wt
				pol, err := selectPolicy(ctx, req, wt, crew, "", o, io.Discard)
				if err != nil {
					t.Fatal(err)
				}
				for _, w := range []struct {
					path, want string
				}{{filepath.Join(own, "x"), "allow_once"}, {filepath.Join(other, "x"), "deny"}} {
					raw, err := json.Marshal(map[string]any{c.key: w.path})
					if err != nil {
						t.Fatal(err)
					}
					out := pol.Decide(&event.Request{
						ID: "r1", Engine: c.engine, Class: event.ClassPermission, Tool: c.tool, Input: raw,
						DecisionReasonType: "workingDir", Detail: event.Detail{Kind: "write", Path: w.path},
					})
					if string(out.Verdict) != w.want || out.Escalate {
						t.Errorf("%s %s %s: Decide = %+v, want %s", c.engine, c.tool, w.path, out, w.want)
					}
				}
			}
		})
	}
}

// linkedWorktree adds a worktree of repo on a fresh branch, as dispatch gives
// each worker, and returns its path.
func linkedWorktree(t *testing.T, repo string) string {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	wt := filepath.Join(t.TempDir(), "wt")
	for _, args := range [][]string{
		{"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "init"},
		{"worktree", "add", "-q", "-b", "feat/e2e", wt},
	} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return wt
}

// crew is fx's layout-1 crew as RunRun resolves it from the repo.
func (fx *e2eFx) crew() bus.Crew {
	return bus.Crew{ID: e2eCrew, Dir: fx.crewDir, RepoDir: filepath.Join(fx.repo, ".git", "crew"), Layout: 1}
}
