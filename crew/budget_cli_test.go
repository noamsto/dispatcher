package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func budgetData(t *testing.T) string {
	t.Helper()
	data := t.TempDir()
	t.Setenv("XDG_DATA_HOME", data)
	t.Setenv("CREW_WORKER_ID", "")
	t.Setenv("DISPATCH_CONFIG_BIN", "/nonexistent")
	return data
}

func TestBudgetCapSetListClear(t *testing.T) {
	data := budgetData(t)
	dir := t.TempDir()
	if out, _, code := runCrew(t, dir, "budget", "cap"); code != 0 || !strings.Contains(out, "no dispatch budget caps") {
		t.Fatalf("empty list: %d %q", code, out)
	}
	if out, errs, code := runCrew(t, dir, "budget", "cap", "grok", "40", "--pace", "10"); code != 0 || out != "budget cap grok: 40\n" {
		t.Fatalf("set: %d %q %q", code, out, errs)
	}
	if _, _, code := runCrew(t, dir, "budget", "cap", "agy:gemini", "50"); code != 0 {
		t.Fatalf("set pool: %d", code)
	}
	out, _, _ := runCrew(t, dir, "budget", "cap", "list")
	if !strings.Contains(out, "agy:gemini: 50% (set by ") || !strings.Contains(out, "grok: 40%, pace 10 points (set by ") {
		t.Errorf("list: %q", out)
	}
	if _, err := os.Stat(filepath.Join(data, "crew", "budget-caps.json")); err != nil {
		t.Fatal(err)
	}
	if out, errs, code := runCrew(t, dir, "budget", "cap", "cursor", "25"); code != 0 || out != "budget cap cursor: 25\n" {
		t.Fatalf("alias set: %d %q %q", code, out, errs)
	}
	if out, _, _ := runCrew(t, dir, "budget", "cap", "list"); !strings.Contains(out, "grok: 25%") || strings.Contains(out, "cursor:") {
		t.Errorf("alias list: %q", out)
	}
	runCrew(t, dir, "budget", "cap", "grok", "off")
	if out, _, _ := runCrew(t, dir, "budget", "cap"); !strings.Contains(out, "grok: off (set by ") {
		t.Errorf("after off: %q", out)
	}
}

func TestBudgetCapRefusals(t *testing.T) {
	budgetData(t)
	dir := t.TempDir()
	for _, args := range [][]string{
		{"budget", "cap", "grok"},
		{"budget", "cap", "grok", "0"},
		{"budget", "cap", "grok", "101"},
		{"budget", "cap", "grok", "abc"},
		{"budget", "cap", "bogus", "40"},
		{"budget", "cap", "grok:gemini", "40"},
		{"budget", "cap", "cursor:gemini", "40"},
		{"budget", "cap", "agy:nope", "40"},
		{"budget", "cap", "grok", "off", "--pace", "5"},
		{"budget", "cap", "grok", "40", "--pace", "0"},
		{"budget", "cap", "list", "40"},
	} {
		if _, _, code := runCrew(t, dir, args...); code != exitFailure {
			t.Errorf("crew %v: exit %d, want %d", args, code, exitFailure)
		}
	}
}

func TestBudgetCapRefusesAWorker(t *testing.T) {
	data := budgetData(t)
	t.Setenv("CREW_WORKER_ID", "worker:x")
	for _, args := range [][]string{{"budget", "cap", "grok", "40"}, {"budget", "cap"}} {
		_, errs, code := runCrew(t, t.TempDir(), args...)
		if code != exitFailure || errs != "crew: budget: a worker cannot change a dispatch budget cap (it is the owner's lever)\n" {
			t.Errorf("crew %v: %d %q", args, code, errs)
		}
	}
	if _, err := os.Stat(filepath.Join(data, "crew")); !os.IsNotExist(err) {
		t.Errorf("state written for a worker: %v", err)
	}
}
