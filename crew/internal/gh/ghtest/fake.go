// Package ghtest is a scripted gh.Client for tests.
package ghtest

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/noamsto/dispatcher/crew/internal/gh"
)

var _ gh.Client = (*Fake)(nil)

// Fake is a scripted gh.Client; Run and Combined answer alike. Func, when set,
// answers every call; otherwise Out[key] does, and an unmatched call fails.
type Fake struct {
	Out  map[string]string
	Func func(args []string) (string, error)

	mu     sync.Mutex
	calls  []string
	cached []string
}

func (f *Fake) Run(ctx context.Context, args ...string) (string, error) {
	return f.answer(ctx, args)
}

func (f *Fake) Combined(ctx context.Context, args ...string) (string, error) {
	return f.answer(ctx, args)
}

func (f *Fake) answer(ctx context.Context, args []string) (string, error) {
	k := strings.Join(args, " ")
	f.mu.Lock()
	f.calls = append(f.calls, k)
	if gh.IsCached(ctx) {
		f.cached = append(f.cached, k)
	}
	f.mu.Unlock()

	if f.Func != nil {
		return f.Func(args)
	}
	if out, ok := f.Out[k]; ok {
		return out, nil
	}
	return "", fmt.Errorf("ghtest: no answer for %s", k)
}

// Calls returns the space-joined argv of each call, in order.
func (f *Fake) Calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

// CachedCalls returns the argv of each call whose ctx was marked gh.Cached.
func (f *Fake) CachedCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.cached...)
}
