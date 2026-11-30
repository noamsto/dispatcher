package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/gh/ghtest"
)

func TestGHRateLimitReadsStderrOnStdin(t *testing.T) {
	ghtest.Bins(t, map[string]string{"gh": "echo 1795000000\n"})
	tests := []struct {
		name  string
		stdin string
		code  int
		want  string
	}{
		{"rate limit", "gh: API rate limit exceeded for user ID 1.\n", 0, "GitHub rate limit hit; resets at 2026-11-18T11:06:40Z (in "},
		{"other failure", "GraphQL: Could not resolve to a PullRequest with the number of 99.\n", 1, ""},
		{"empty", "", 1, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			e := env{stdin: strings.NewReader(tt.stdin)}
			code := run(context.Background(), []string{"gh-rate-limit"}, &stdout, &stderr, e)
			if code != tt.code {
				t.Errorf("code = %d, want %d (stderr %q)", code, tt.code, stderr.String())
			}
			if tt.want == "" && stdout.Len() != 0 || !strings.Contains(stdout.String(), tt.want) {
				t.Errorf("stdout = %q, want %q", stdout.String(), tt.want)
			}
		})
	}
}
