// Package wake lets a poll reader's sleep end early when its bus log changes.
package wake

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/noamsto/dispatcher/buswatch"
	"github.com/noamsto/dispatcher/crew/internal/clock"
)

// Wait runs sleep under a ctx that a bus event cancels. woken reports that the
// event, not sleep, ended the wait; any other error is sleep's own.
func Wait(base context.Context, w *buswatch.Waker, sleep func(context.Context) error) (woken bool, err error) {
	ctx, stop := w.WakeCtx(base)
	defer stop()
	err = sleep(ctx)
	if err != nil && base.Err() == nil && ctx.Err() != nil {
		return true, nil
	}
	return false, err
}

// NewWaker is buswatch.NewWaker; tests replace it to refuse or silence the watch.
var NewWaker = buswatch.NewWaker

// validateWindow bounds the probe run of the real sleep that checks an
// interval before any wake can hide a rejection.
const validateWindow = 100 * time.Millisecond

// Sleeper is c.SleepCtx cut short by w: a wake returns nil, as an elapsed
// interval does, and every other error passes through unchanged. A wake ctx
// that is already done would fail the child's start and mask `sleep`'s own
// rejection of the interval, so the first call runs the real sleep once under a
// short deadline of its own: a rejected interval returns its own error and
// propagates; a valid one is cut off by the deadline, or finishes inside it if
// shorter, and the wake-aware sleep then runs.
func Sleeper(w *buswatch.Waker, c clock.Clock) func(interval string, stderr io.Writer) error {
	validated := c.CrewClock != ""
	return func(interval string, stderr io.Writer) error {
		if !validated {
			validated = true
			vctx, cancel := context.WithTimeout(context.Background(), validateWindow)
			err := c.SleepCtx(vctx, interval, stderr)
			cancel()
			if err != nil && !errors.Is(err, context.DeadlineExceeded) {
				return err
			}
		}
		_, err := Wait(context.Background(), w, func(ctx context.Context) error {
			return c.SleepCtx(ctx, interval, stderr)
		})
		return err
	}
}

// Available reports whether the fsnotify watch on path's log is accepted here.
func Available(path string) bool {
	w := NewWaker(path)
	defer func() { _ = w.Close() }()
	return w.Active()
}
