package buswatch

import (
	"context"
	"sync"
	"time"
)

// defaultMinGap floors the spacing of wakes so a chatty log cannot make every
// reader rerun its probes on each append.
const defaultMinGap = 250 * time.Millisecond

// Waker turns bus-log changes into context cancellation so a reader's
// poll sleep can end early. It only shortens a sleep: a missed event costs
// one poll interval, never correctness.
type Waker struct {
	w      Watcher
	minGap time.Duration

	mu   sync.Mutex
	last time.Time
}

// NewWaker watches path's directory with fsnotify only. A refused watch
// yields a Waker that never fires, leaving the caller's own poll in charge.
func NewWaker(path string) *Waker { return newWaker(path, newFsnotifyWatcher) }

func newWaker(path string, ctor func(string) (Watcher, error)) *Waker {
	w, err := ctor(path)
	if err != nil {
		return &Waker{minGap: defaultMinGap}
	}
	return &Waker{w: w, minGap: defaultMinGap}
}

// NewSilentWaker is a Waker whose watch was refused: it never fires.
func NewSilentWaker() *Waker { return &Waker{minGap: defaultMinGap} }

// Active reports whether a watch is in place.
func (k *Waker) Active() bool { return k.w != nil }

// remainingGap is how long a wake arriving now must wait to keep minGap from
// the previous one, and reserves the slot it will fire in.
func (k *Waker) remainingGap() time.Duration {
	k.mu.Lock()
	defer k.mu.Unlock()
	now := time.Now()
	fire := now
	if next := k.last.Add(k.minGap); next.After(now) {
		fire = next
	}
	k.last = fire
	return fire.Sub(now)
}

// WakeCtx returns a child of parent that is cancelled when a bus event
// arrives or parent ends. Call stop to release the helper goroutine.
func (k *Waker) WakeCtx(parent context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(parent)
	if k.w == nil {
		return ctx, cancel
	}
	events := k.w.Events()
	go func() {
		select {
		case _, ok := <-events:
			if ok {
				if d := k.remainingGap(); d > 0 {
					t := time.NewTimer(d)
					defer t.Stop()
					select {
					case <-t.C:
					case <-ctx.Done():
						return
					}
				}
				cancel()
				return
			}
			// Closed means the watcher is gone, not that the log changed.
			<-ctx.Done()
		case <-ctx.Done():
		}
	}()
	return ctx, cancel
}

// Close releases the underlying watcher.
func (k *Waker) Close() error {
	if k.w == nil {
		return nil
	}
	return k.w.Close()
}
