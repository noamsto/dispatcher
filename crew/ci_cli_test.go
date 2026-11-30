package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCIWaitCLI(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"zero timeout", []string{"ci", "wait", "7", "--timeout", "0s"}, "--timeout needs a positive duration"},
		{"bad interval", []string{"ci", "wait", "7", "--interval", "soon"}, "--interval needs a positive duration"},
		{"non-numeric PR", []string{"ci", "wait", "abc"}, "PR number needed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, _ := decideRepo(t)
			code, _, stderr := crewRun(t, e, tc.args...)
			if code != 1 || !strings.Contains(stderr, tc.want) {
				t.Fatalf("code = %d, stderr = %q, want %q", code, stderr, tc.want)
			}
		})
	}
}

// TestCIWaitCLIIgnore passes --ignore as a comma list and as a repeated flag
// through a stub gh that prints a PR with two failing checks.
func TestCIWaitCLIIgnore(t *testing.T) {
	const doc = `{"state":"OPEN","headRefOid":"aaa","statusCheckRollup":[` +
		`{"__typename":"CheckRun","name":"a","status":"COMPLETED","conclusion":"FAILURE"},` +
		`{"__typename":"CheckRun","name":"b","status":"COMPLETED","conclusion":"FAILURE"},` +
		`{"__typename":"CheckRun","name":"c","status":"COMPLETED","conclusion":"FAILURE"},` +
		`{"__typename":"CheckRun","name":"ok","status":"COMPLETED","conclusion":"SUCCESS"}]}`
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\nprintf '%s' '"+doc+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	for _, tc := range []struct {
		name string
		args []string
		code int
	}{
		{"all failing ignored", []string{"--ignore", "a,b", "--ignore", "c"}, 0},
		{"one failing left", []string{"--ignore", "a,b"}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, _ := decideRepo(t)
			args := append([]string{"ci", "wait", "7", "--repo", "o/r", "--timeout", "5s"}, tc.args...)
			code, stdout, stderr := crewRun(t, e, args...)
			if code != tc.code {
				t.Fatalf("code = %d, want %d, stdout = %q, stderr = %q", code, tc.code, stdout, stderr)
			}
		})
	}
}
