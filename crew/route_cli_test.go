package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRouteRefusesAWorker(t *testing.T) {
	e, _ := decideRepo(t)
	data := t.TempDir()
	t.Setenv("XDG_DATA_HOME", data)
	t.Setenv("CREW_WORKER_ID", "worker:x")
	for _, args := range [][]string{
		{"route", "promote", "claude", "standard", trialCohort, "cheap"},
		{"route", "revert", "claude", "standard", trialCohort},
	} {
		code, out, errs := crewRun(t, e, args...)
		if code != exitFailure || out != "" || errs != "crew: route: refusing to run with CREW_WORKER_ID set\n" {
			t.Errorf("crew %v: %d %q %q", args, code, out, errs)
		}
	}
	if _, err := os.Stat(filepath.Join(data, "crew", "model-route-state.json")); !os.IsNotExist(err) {
		t.Errorf("state file written for a worker: %v", err)
	}
}

func TestRouteGrammarRefusals(t *testing.T) {
	e, _ := decideRepo(t)
	for _, args := range [][]string{
		{"route"},
		{"route", "bogus"},
		{"route", "promote", "claude", "standard", trialCohort},
		{"route", "revert", "claude", "standard"},
	} {
		code, out, errs := crewRun(t, e, args...)
		if code != exitFailure || out != "" || !strings.HasPrefix(errs, "usage: crew route") {
			t.Errorf("crew %v: %d %q %q", args, code, out, errs)
		}
	}
}

func TestRoutePromoteAndRevert(t *testing.T) {
	e, logPath, _ := classRepo(t)
	t.Setenv("CREW_WORKER_ID", "")
	code, out, errs := crewRun(t, e, "route", "promote", "claude", "standard", "spec_clean=true,plan=provided", "cheap")
	if code != 0 || out != "" || errs != "" {
		t.Fatalf("promote: %d %q %q", code, out, errs)
	}
	routesPath, classPath := trialStatePaths(t)
	b, err := os.ReadFile(routesPath)
	if err != nil || !strings.Contains(string(b), `"claude/standard/`+trialCohort+`"`) || !strings.Contains(string(b), `"default": "cheap"`) {
		t.Fatalf("route state %s: %v", b, err)
	}
	if _, err := os.Stat(classPath); !os.IsNotExist(err) {
		t.Errorf("class state written by a route: %v", err)
	}
	if code, _, errs := crewRun(t, e, "route", "promote", "codex", "standard", trialCohort, "cheap"); code != exitFailure || !strings.Contains(errs, "claude-only") {
		t.Errorf("codex promote: %d %q", code, errs)
	}
	code, out, errs = crewRun(t, e, "route", "revert", "claude", "standard", trialCohort)
	if code != 0 || out != "" || errs != "" {
		t.Fatalf("revert: %d %q %q", code, out, errs)
	}
	msgs, decisions := busKinds(t, logPath)
	if len(msgs) != 2 || len(decisions) != 2 || msgs[0]["from"] != "crew:route" || !strings.Contains(msgs[1]["body"].(string), "(revert)") {
		t.Errorf("msgs = %v, decisions = %v", msgs, decisions)
	}
}

func TestRoutePromoteRefusesAnUnreadableStore(t *testing.T) {
	e, _, _ := classRepo(t)
	t.Setenv("CREW_WORKER_ID", "")
	store := filepath.Join(os.Getenv("XDG_DATA_HOME"), "crew", "ratings.jsonl")
	if err := os.MkdirAll(filepath.Dir(store), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store, []byte("{not json\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errs := crewRun(t, e, "route", "promote", "claude", "standard", trialCohort, "cheap")
	if code != exitFailure || out != "" || !strings.Contains(errs, "ratings store unreadable") {
		t.Errorf("%d %q %q", code, out, errs)
	}
	routesPath, _ := trialStatePaths(t)
	if _, err := os.Stat(routesPath); !os.IsNotExist(err) {
		t.Errorf("route state written for an unreadable store: %v", err)
	}
}
