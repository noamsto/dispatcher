package gh

import (
	"context"
	"errors"
	"sync"
	"time"
)

// Backoff keeps a follower from hammering GitHub while the rate limit
// `crew gh-rate-limit` names is in force: once a call is refused for it, every
// call fails locally, with the refusal's stderr, until the limit resets.
type Backoff struct {
	Client Client
	Now    func() time.Time
	// Unknown is the pause when GitHub does not say when the limit resets.
	Unknown time.Duration

	mu     sync.Mutex
	until  time.Time
	stderr string
}

func (b *Backoff) Run(ctx context.Context, args ...string) (string, error) {
	if err := b.paused(); err != nil {
		return "", err
	}
	out, err := b.Client.Run(ctx, args...)
	b.observe(ctx, err)
	return out, err
}

func (b *Backoff) Combined(ctx context.Context, args ...string) (string, error) {
	if err := b.paused(); err != nil {
		return "", err
	}
	out, err := b.Client.Combined(ctx, args...)
	b.observe(ctx, err)
	return out, err
}

func (b *Backoff) paused() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.Now().Before(b.until) {
		return nil
	}
	return &RunError{Err: errors.New("paused for GitHub rate limit"), Stderr: b.stderr}
}

func (b *Backoff) observe(ctx context.Context, err error) {
	var re *RunError
	if !errors.As(err, &re) || !RateLimited(re.Stderr) {
		return
	}
	// The lookup can take seconds; other callers must not queue behind it.
	until, ok := ResetOf(ctx, b.Client)
	b.mu.Lock()
	defer b.mu.Unlock()
	if !ok {
		until = b.Now().Add(b.Unknown)
	}
	b.until, b.stderr = until, re.Stderr
}
