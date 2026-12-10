package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/policy"
)

// policyRun runs argv through run() in a temp repo whose policy dir lives under
// a temp XDG_STATE_HOME, with no owner-refusing marker in the environment.
// stubDispatchConfig points DISPATCH_CONFIG_BIN at a script with the given body
// and returns its path.
func stubDispatchConfig(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	writeStub(t, dir, "dispatch-config", "#!/bin/sh\n"+body+"\n")
	bin := filepath.Join(dir, "dispatch-config")
	t.Setenv("DISPATCH_CONFIG_BIN", bin)
	return bin
}

// stubPolicyDefaults makes dispatch-config print {"policy":{"defaults":<list>}}.
func stubPolicyDefaults(t *testing.T, list string) {
	t.Helper()
	stubDispatchConfig(t, `echo '{"policy":{"defaults":`+list+`}}'`)
}

func policyRun(t *testing.T) (repo string, runPolicy func(args ...string) (string, string, int)) {
	t.Helper()
	repo, _ = repoWithLog(t, nil, 0)
	t.Setenv("XDG_STATE_HOME", filepath.Join(t.TempDir(), "state"))
	t.Setenv("HOME", t.TempDir())
	stubDispatchConfig(t, "echo '{}'")
	for _, k := range []string{"CREW_ID", "CREW_WORKER_ID", "CREW_ROLE_ID", "CREW_OVERSEER", "DISPATCHER_LAUNCHER_PID", "DISPATCHER_HANDOFF_DIR", "TMUX_PANE"} {
		t.Setenv(k, "")
	}
	e := env{getwd: func() (string, error) { return repo, nil }}
	return repo, func(args ...string) (string, string, int) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), args, &stdout, &stderr, e)
		return stdout.String(), stderr.String(), code
	}
}

func TestPolicyWriteRefusals(t *testing.T) {
	_, runPolicy := policyRun(t)
	state := os.Getenv("XDG_STATE_HOME")
	for _, tt := range []struct {
		name, marker, want string
	}{
		{"worker", "CREW_WORKER_ID", "CREW_WORKER_ID is set, so this is a worker session"},
		{"no terminal", "", "stdin is not a terminal"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if tt.marker != "" {
				t.Setenv(tt.marker, "worker:feat/x#s1-1")
			}
			for _, args := range [][]string{{"policy", "set", "night", "merge when green"}, {"policy", "clear", "night"}} {
				out, errs, code := runPolicy(args...)
				if code != 1 || out != "" || !strings.Contains(errs, "crew: policy: ") || !strings.Contains(errs, tt.want) {
					t.Errorf("%v: code %d stdout %q stderr %q", args, code, out, errs)
				}
			}
			if _, err := os.Stat(filepath.Join(state, "crew")); !os.IsNotExist(err) {
				t.Errorf("a refused write left state behind: %v", err)
			}
		})
	}
}

func TestPolicyReadsAndUsage(t *testing.T) {
	repo, runPolicy := policyRun(t)
	if out, errs, code := runPolicy("policy", "show", "night"); code != 1 || out != "" || !strings.Contains(errs, "no standing policy night in this repo") {
		t.Errorf("show missing: code %d stdout %q stderr %q", code, out, errs)
	}
	if out, errs, code := runPolicy("policy", "list"); code != 0 || out != "no standing policy in this repo\n" || errs != "" {
		t.Errorf("empty list: code %d stdout %q stderr %q", code, out, errs)
	}
	for _, tt := range []struct {
		args []string
		want string
	}{
		{[]string{"policy", "set", "night"}, policy.SetUsage},
		{[]string{"policy", "set"}, policy.SetUsage},
		{[]string{"policy", "clear"}, policy.ClearUsage},
		{[]string{"policy", "show"}, policy.ShowUsage},
		{[]string{"policy", "list", "--json", "--brief"}, policy.ListUsage},
		{[]string{"policy", "propose", "night"}, policy.ProposeUsage},
		{[]string{"policy", "propose"}, policy.ProposeUsage},
		{[]string{"policy", "accept"}, policy.AcceptUsage},
		{[]string{"policy", "accept", "--repo", "/x"}, policy.AcceptUsage},
		{[]string{"policy", "accept", "--repo=", "0123456789abcdef0123456789abcdef"}, policy.AcceptUsage},
		{[]string{"policy", "attach"}, policy.AttachUsage},
		{[]string{"policy", "attach", "--repo", "", "merge-on-green"}, policy.AttachUsage},
		{[]string{"policy", "detach"}, policy.DetachUsage},
		{[]string{"policy", "detach", "--repo="}, policy.DetachUsage},
		{[]string{"policy"}, policy.Usage},
	} {
		if out, errs, code := runPolicy(tt.args...); code != 1 || out != "" || errs != tt.want+"\n" {
			t.Errorf("%v: code %d stdout %q stderr %q, want %q", tt.args, code, out, errs, tt.want)
		}
	}

	common := filepath.Join(repo, ".git")
	_, real, err := policy.Dir(common, os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	o := policy.DefaultOptions()
	rec := policy.Record{Name: "night", Text: "merge when green", Repo: real, By: "owner", Host: "h1", UID: os.Getuid(), TTY: "/dev/pts/9", At: "2026-11-19T01:02:03Z"}
	if err := policy.Write(common, rec, o); err != nil {
		t.Fatal(err)
	}
	out, errs, code := runPolicy("policy", "show", "night")
	if code != 0 || errs != "" || !strings.Contains(out, "policy night — set by owner@h1 from /dev/pts/9 at 2026-11-19T01:02:03Z, verbatim:") || !strings.Contains(out, "merge when green") {
		t.Errorf("show: code %d stdout %q stderr %q", code, out, errs)
	}
	out, _, code = runPolicy("policy", "show", "night", "--json")
	var got policy.Record
	if code != 0 || json.Unmarshal([]byte(out), &got) != nil || got != rec {
		t.Errorf("show --json: code %d stdout %q", code, out)
	}
	out, errs, code = runPolicy("policy", "list", "--brief")
	if want := `'night' set by owner@h1 from /dev/pts/9 at 2026-11-19T01:02:03Z: "merge when green"` + "\n"; code != 0 || errs != "" || out != want {
		t.Errorf("list --brief: code %d stdout %q stderr %q, want %q", code, out, errs, want)
	}
}

func TestPolicyProposeAccept(t *testing.T) {
	_, runPolicy := policyRun(t)
	t.Setenv("CREW_ID", "c1")
	out, errs, code := runPolicy("policy", "propose", "night", "merge when green")
	m := regexp.MustCompile(`crew policy accept ([0-9a-f]{32})`).FindStringSubmatch(out)
	if code != 0 || m == nil {
		t.Fatalf("propose: code %d stdout %q stderr %q", code, out, errs)
	}
	id := m[1]
	out, errs, code = runPolicy("policy", "accept", id)
	if code != 1 || out != "" || !strings.Contains(errs, "CREW_ID is set, so this is a dispatcher session") {
		t.Errorf("accept from dispatcher: code %d stdout %q stderr %q", code, out, errs)
	}
	out, errs, code = runPolicy("policy", "list")
	if code != 0 || !strings.Contains(out, "no standing policy in this repo") || !strings.Contains(out, "pending proposal "+id+" for policy night — not in force") {
		t.Errorf("list: code %d stdout %q stderr %q", code, out, errs)
	}
	t.Setenv("CREW_ID", "")
	out, errs, code = runPolicy("policy", "accept", id)
	if code != 1 || out != "" || !strings.Contains(errs, "stdin is not a terminal") {
		t.Errorf("accept without tty: code %d stdout %q stderr %q", code, out, errs)
	}
}

func TestPolicyAcceptOutsideRepo(t *testing.T) {
	repo, _ := policyRun(t)
	outside, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CEILING_DIRECTORIES", os.Getenv("GIT_CEILING_DIRECTORIES")+":"+filepath.Dir(outside))
	e := env{getwd: func() (string, error) { return outside, nil }}
	runOutside := func(args ...string) (string, string, int) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), args, &stdout, &stderr, e)
		return stdout.String(), stderr.String(), code
	}
	const id = "0123456789abcdef0123456789abcdef"
	if out, errs, code := runOutside("policy", "accept", "--repo", repo, id); code != 1 || out != "" || !strings.Contains(errs, "stdin is not a terminal") {
		t.Errorf("batch accept outside repo: code %d stdout %q stderr %q", code, out, errs)
	}
	if out, errs, code := runOutside("policy", "accept", id); code != 1 || out != "" || !strings.Contains(errs, "not in a git repo") {
		t.Errorf("accept outside repo without --repo: code %d stdout %q stderr %q", code, out, errs)
	}
	t.Setenv("CREW_WORKER_ID", "worker:feat/x#s1-1")
	if out, errs, code := runOutside("policy", "accept", "--repo", outside, id); code != 1 || out != "" || !strings.Contains(errs, "CREW_WORKER_ID is set") || strings.Contains(errs, "is not in a git repo") {
		t.Errorf("worker accept outside repo: code %d stdout %q stderr %q", code, out, errs)
	}
}

func TestMergePolicyWiring(t *testing.T) {
	_, runPolicy := policyRun(t)
	// The policy refusal precedes any gh call, so no fake gh is needed.
	out, errs, code := runPolicy("merge", "7", "--policy", "night")
	if code != 1 || out != "" || !strings.Contains(errs, "standing policy 'night' is not in force") || !strings.Contains(errs, "no standing policy or preset 'night' in this repo") {
		t.Errorf("code %d stdout %q stderr %q", code, out, errs)
	}
	out, errs, code = runPolicy("merge", "7", "--policy", "")
	if code != 1 || out != "" || !strings.Contains(errs, "usage: crew merge") {
		t.Errorf("empty value: code %d stdout %q stderr %q", code, out, errs)
	}
}

func TestPolicyAttachDetachGate(t *testing.T) {
	_, runPolicy := policyRun(t)
	t.Setenv("CREW_WORKER_ID", "worker:feat/x#s1-1")
	out, errs, code := runPolicy("policy", "attach", "merge-on-green")
	if code != 1 || out != "" || !strings.Contains(errs, "CREW_WORKER_ID is set, so this is a worker session") {
		t.Errorf("attach from a worker: code %d stdout %q stderr %q", code, out, errs)
	}
	out, errs, code = runPolicy("policy", "detach", "merge-on-green")
	if code != 0 || errs != "" || !strings.Contains(out, "merge-on-green") {
		t.Errorf("detach from a worker: code %d stdout %q stderr %q", code, out, errs)
	}
}

func listJSON(t *testing.T, runPolicy func(args ...string) (string, string, int)) ([]map[string]any, string) {
	t.Helper()
	out, errs, code := runPolicy("policy", "list", "--json")
	if code != 0 {
		t.Fatalf("list --json: code %d stdout %q stderr %q", code, out, errs)
	}
	var elems []map[string]any
	if err := json.Unmarshal([]byte(out), &elems); err != nil {
		t.Fatalf("list --json: %v: %q", err, out)
	}
	return elems, errs
}

func TestPolicyListJSONDefaults(t *testing.T) {
	_, runPolicy := policyRun(t)
	stubPolicyDefaults(t, `["merge-on-green"]`)
	elems, errs := listJSON(t, runPolicy)
	if errs != "" || len(elems) != 1 || elems[0]["kind"] != "preset" || elems[0]["name"] != "merge-on-green" || elems[0]["source"] != "default" || elems[0]["in_force"] != true {
		t.Errorf("elements %v stderr %q, want one default merge-on-green", elems, errs)
	}
}

func TestPolicyListJSONSettingsFailClosed(t *testing.T) {
	for name, body := range map[string]string{
		"exit 1":              "exit 1",
		"not json":            "echo 'not json'",
		"policy string":       `echo '{"policy":"x"}'`,
		"defaults not a list": `echo '{"policy":{"defaults":"merge-on-green"}}'`,
	} {
		t.Run(name, func(t *testing.T) {
			_, runPolicy := policyRun(t)
			stubDispatchConfig(t, body)
			elems, errs := listJSON(t, runPolicy)
			if !strings.Contains(errs, "crew: policy: ") {
				t.Errorf("stderr %q, want a warning", errs)
			}
			for _, el := range elems {
				if el["source"] == "default" {
					t.Errorf("default element %v despite unreadable settings", el)
				}
			}
		})
	}
}

func TestPolicyDetachOutsideRepo(t *testing.T) {
	repo, _ := policyRun(t)
	outside, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CEILING_DIRECTORIES", os.Getenv("GIT_CEILING_DIRECTORIES")+":"+filepath.Dir(outside))
	e := env{getwd: func() (string, error) { return outside, nil }}
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"policy", "detach", "--repo", repo, "follow-ups"}, &stdout, &stderr, e)
	if code != 0 || stderr.Len() != 0 || !strings.Contains(stdout.String(), "follow-ups") {
		t.Errorf("detach --repo outside a repo: code %d stdout %q stderr %q", code, stdout.String(), stderr.String())
	}
}

func TestMergePolicySettingsError(t *testing.T) {
	_, runPolicy := policyRun(t)
	stubDispatchConfig(t, "exit 1")
	out, errs, code := runPolicy("merge", "7", "--policy", "merge-on-green")
	if code != 1 || out != "" || !strings.Contains(errs, "the owner's defaults could not be read") || !strings.Contains(errs, "dispatch-config") {
		t.Errorf("code %d stdout %q stderr %q", code, out, errs)
	}
}
