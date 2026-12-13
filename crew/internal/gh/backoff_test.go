package gh_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/gh"
	"github.com/noamsto/dispatcher/crew/internal/gh/ghtest"
)

var backoffStart = time.Unix(1795000000, 0)

// limitedFake refuses every call but the rate_limit lookup, which answers
// reset (an epoch string) or fails when reset is empty.
func limitedFake(reset string) *ghtest.Fake {
	return &ghtest.Fake{Func: func(args []string) (string, error) {
		if len(args) > 1 && args[1] == "rate_limit" {
			if reset == "" {
				return "", errors.New("exit status 1")
			}
			return reset, nil
		}
		return "", &gh.RunError{Err: errors.New("exit status 1"), Stderr: "API rate limit exceeded"}
	}}
}

func countPRCalls(f *ghtest.Fake) int {
	n := 0
	for _, c := range f.Calls() {
		if strings.HasPrefix(c, "pr ") {
			n++
		}
	}
	return n
}

func TestBackoffPausesUntilReset(t *testing.T) {
	f := limitedFake("1795000060")
	now := backoffStart
	b := &gh.Backoff{Client: f, Now: func() time.Time { return now }, Unknown: time.Minute}

	if _, err := b.Run(context.Background(), "pr", "list"); err == nil {
		t.Fatal("first call: want error")
	}
	now = backoffStart.Add(30 * time.Second)
	before := len(f.Calls())
	_, err := b.Run(context.Background(), "pr", "list")
	var re *gh.RunError
	if !errors.As(err, &re) || !gh.RateLimited(re.Stderr) {
		t.Fatalf("paused err = %v, want RunError with rate-limit stderr", err)
	}
	if got := len(f.Calls()); got != before {
		t.Errorf("paused call reached client: %d calls, want %d", got, before)
	}
	now = backoffStart.Add(61 * time.Second)
	if _, err := b.Run(context.Background(), "pr", "list"); err == nil {
		t.Fatal("after reset: want the client's error")
	}
	if got := countPRCalls(f); got != 2 {
		t.Errorf("pr calls = %d, want 2", got)
	}
}

func TestBackoffUnknownReset(t *testing.T) {
	f := limitedFake("")
	now := backoffStart
	b := &gh.Backoff{Client: f, Now: func() time.Time { return now }, Unknown: 2 * time.Minute}

	_, _ = b.Run(context.Background(), "pr", "list")
	now = backoffStart.Add(119 * time.Second)
	_, _ = b.Run(context.Background(), "pr", "list")
	if got := countPRCalls(f); got != 1 {
		t.Errorf("pr calls inside Unknown = %d, want 1", got)
	}
	now = backoffStart.Add(121 * time.Second)
	_, _ = b.Run(context.Background(), "pr", "list")
	if got := countPRCalls(f); got != 2 {
		t.Errorf("pr calls after Unknown = %d, want 2", got)
	}
}

func TestBackoffPassesOtherErrorsThrough(t *testing.T) {
	f := &ghtest.Fake{Func: func(args []string) (string, error) {
		return "", &gh.RunError{Err: errors.New("exit status 1"), Stderr: "Not Found (HTTP 404)"}
	}}
	b := &gh.Backoff{Client: f, Now: func() time.Time { return backoffStart }, Unknown: time.Minute}

	_, _ = b.Run(context.Background(), "pr", "view")
	_, _ = b.Run(context.Background(), "pr", "view")
	if got := len(f.Calls()); got != 2 {
		t.Errorf("calls = %d, want 2", got)
	}
}

func TestBackoffPausesCombined(t *testing.T) {
	f := limitedFake("1795000060")
	b := &gh.Backoff{Client: f, Now: func() time.Time { return backoffStart }, Unknown: time.Minute}

	_, _ = b.Run(context.Background(), "pr", "list")
	before := len(f.Calls())
	_, err := b.Combined(context.Background(), "pr", "list")
	var re *gh.RunError
	if !errors.As(err, &re) || !gh.RateLimited(re.Stderr) {
		t.Fatalf("Combined err = %v, want paused RunError", err)
	}
	if got := len(f.Calls()); got != before {
		t.Errorf("Combined reached client while paused")
	}
}
