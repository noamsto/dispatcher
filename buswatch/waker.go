package buswatch

import "context"

// Waker turns bus-log changes into context cancellation so a reader's
// poll sleep can end early. It only shortens a sleep: a missed event costs
// one poll interval, never correctness.
type Waker struct {
	w Watcher
}

// NewWaker watches path's directory with fsnotify only. A refused watch
// yields a Waker that never fires, leaving the caller's own poll in charge.
func NewWaker(path string) *Waker { return newWaker(path, newFsnotifyWatcher) }

func newWaker(path string, ctor func(string) (Watcher, error)) *Waker {
	w, err := ctor(path)
	if err != nil {
		return &Waker{}
	}
	return &Waker{w: w}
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
