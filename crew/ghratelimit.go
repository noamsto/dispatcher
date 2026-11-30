package main

import (
	"context"
	"io"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/gh"
)

// runGHRateLimit reads a failed gh's stderr from stdin: a rate limit prints its
// message and exits 0, anything else prints nothing and exits 1.
func runGHRateLimit(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer) int {
	b, err := io.ReadAll(stdin)
	if err != nil {
		say(stderr, "crew: gh-rate-limit: %v\n", err)
		return exitFailure
	}
	if !gh.RateLimited(string(b)) {
		return exitFailure
	}
	reset, known := gh.ResetOf(ctx, gh.Exec{})
	say(stdout, "%s\n", gh.RateLimitMessage(reset, known, time.Now()))
	return 0
}
