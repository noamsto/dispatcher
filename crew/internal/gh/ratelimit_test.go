package gh_test

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/gh"
	"github.com/noamsto/dispatcher/crew/internal/gh/ghtest"
)

func TestRateLimited(t *testing.T) {
	tests := []struct {
		stderr string
		want   bool
	}{
		{"gh: API rate limit exceeded for user ID 1.", true},
		{"gh: API rate limit already exceeded for user ID 1.", true},
		{"You have exceeded a secondary rate limit.", true},
		{"gh: HTTP 429: Too Many Requests", true},
		{"GH: API RATE LIMIT EXCEEDED", true},
		{"GraphQL: Could not resolve to a PullRequest with the number of 99.", false},
		{"gh: Not Found (HTTP 404)", false},
		{"", false},
	}
	for _, tt := range tests {
		if got := gh.RateLimited(tt.stderr); got != tt.want {
			t.Errorf("RateLimited(%q) = %v, want %v", tt.stderr, got, tt.want)
		}
	}
}

func TestRunErrorKeepsCause(t *testing.T) {
	err := error(&gh.RunError{Err: errors.New("exit status 1"), Stderr: "boom"})
	if err.Error() != "exit status 1" {
		t.Errorf("Error() = %q", err.Error())
	}
	var re *gh.RunError
	if !errors.As(err, &re) || re.Stderr != "boom" {
		t.Errorf("errors.As = %v", re)
	}
}

func TestResetOf(t *testing.T) {
	const call = "api rate_limit --jq [.resources[] | select(.remaining == 0) | .reset] | max // empty"
	tests := []struct {
		name string
		out  string
		err  error
		want time.Time
		ok   bool
	}{
		{"epoch", "1795000000", nil, time.Unix(1795000000, 0), true},
		{"failure", "", errors.New("exit status 1"), time.Time{}, false},
		{"garbage", "soon", nil, time.Time{}, false},
		{"empty", "", nil, time.Time{}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &ghtest.Fake{Func: func(args []string) (string, error) { return tt.out, tt.err }}
			got, ok := gh.ResetOf(context.Background(), f)
			if ok != tt.ok || !got.Equal(tt.want) {
				t.Errorf("ResetOf = %v, %v; want %v, %v", got, ok, tt.want, tt.ok)
			}
			if c := f.Calls(); len(c) != 1 || c[0] != call {
				t.Errorf("calls = %v, want %q", c, call)
			}
		})
	}
}

func TestResetOfSelectsExhaustedResources(t *testing.T) {
	jq, err := exec.LookPath("jq")
	if err != nil {
		t.Skip("jq not on PATH")
	}
	tests := []struct {
		name string
		body string
		want time.Time
		ok   bool
	}{
		{"exhausted core", `{"resources":{"core":{"remaining":0,"reset":1795000000},"graphql":{"remaining":50,"reset":1795009999}}}`, time.Unix(1795000000, 0), true},
		{"latest of the exhausted", `{"resources":{"core":{"remaining":0,"reset":1795000000},"graphql":{"remaining":0,"reset":1795000100}}}`, time.Unix(1795000100, 0), true},
		{"secondary limit, nothing exhausted", `{"resources":{"core":{"remaining":4000,"reset":1795000000},"graphql":{"remaining":50,"reset":1795009999}}}`, time.Time{}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &ghtest.Fake{Func: func(args []string) (string, error) {
				cmd := exec.Command(jq, "-r", args[3])
				cmd.Stdin = strings.NewReader(tt.body)
				out, err := cmd.Output()
				return string(out), err
			}}
			got, ok := gh.ResetOf(context.Background(), f)
			if ok != tt.ok || !got.Equal(tt.want) {
				t.Errorf("ResetOf = %v, %v; want %v, %v", got, ok, tt.want, tt.ok)
			}
		})
	}
}

func TestRateLimitMessage(t *testing.T) {
	now := time.Date(2026, 11, 30, 11, 54, 48, 0, time.UTC)
	reset := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name  string
		reset time.Time
		known bool
		want  string
	}{
		{"known", reset, true, "GitHub rate limit hit; resets at 2026-11-30T12:00:00Z (in 312s)"},
		{"past clamps to zero", now.Add(-time.Minute), true, "GitHub rate limit hit; resets at 2026-11-30T11:53:48Z (in 0s)"},
		{"unknown", time.Time{}, false, "GitHub rate limit hit; reset time unknown"},
	}
	for _, tt := range tests {
		if got := gh.RateLimitMessage(tt.reset, tt.known, now); got != tt.want {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestRunKeepsStderrInRunError(t *testing.T) {
	ghtest.Bins(t, map[string]string{"gh": "echo out\necho 'gh: API rate limit exceeded' >&2\nexit 1\n"})
	got, err := gh.Exec{}.Run(context.Background(), "api", "x")
	if got != "out" {
		t.Errorf("stdout = %q, want it free of stderr", got)
	}
	var re *gh.RunError
	if !errors.As(err, &re) || !gh.RateLimited(re.Stderr) {
		t.Fatalf("err = %v, want a *RunError carrying stderr", err)
	}
	if err.Error() != "exit status 1" {
		t.Errorf("Error() = %q", err.Error())
	}
}
