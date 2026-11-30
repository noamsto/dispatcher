package gh

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// RunError is a failed Run: Err is the exit status and Stderr what gh printed.
type RunError struct {
	Err    error
	Stderr string
}

func (e *RunError) Error() string { return e.Err.Error() }

func (e *RunError) Unwrap() error { return e.Err }

var rateLimitPhrases = []string{
	"api rate limit exceeded",
	"api rate limit already exceeded",
	"secondary rate limit",
	"http 429",
}

// RateLimited reports that stderr is gh refusing for GitHub's rate limit.
func RateLimited(stderr string) bool {
	s := strings.ToLower(stderr)
	for _, p := range rateLimitPhrases {
		if strings.Contains(s, p) {
			return true
		}
	}
	return false
}

// resetJQ prints nothing when no resource is exhausted.
const resetJQ = `[.resources[] | select(.remaining == 0) | .reset] | max // empty`

// ResetOf asks GitHub when the rate limit lifts, the latest reset among the
// exhausted resources (GitHub fills reset for the others too). With none
// exhausted, as under a secondary limit, or on any failure it is unknown; the
// lookup is bounded so a refusal is never held up by it.
func ResetOf(ctx context.Context, c Client) (time.Time, bool) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := c.Run(ctx, "api", "rate_limit", "--jq", resetJQ)
	if err != nil {
		return time.Time{}, false
	}
	epoch, err := strconv.ParseInt(strings.TrimSpace(out), 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	return time.Unix(epoch, 0), true
}

// RateLimitMessage names the rate limit and when it resets.
func RateLimitMessage(reset time.Time, known bool, now time.Time) string {
	if !known {
		return "GitHub rate limit hit; reset time unknown"
	}
	until := max(reset.Sub(now), 0)
	return fmt.Sprintf("GitHub rate limit hit; resets at %s (in %ds)", reset.UTC().Format(time.RFC3339), int64(until.Seconds()))
}
