// Package wake lets a poll reader's sleep end early when its bus log changes.
package wake

import (
	"context"
	"io"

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

// Sleeper is c.SleepCtx cut short by w: a wake returns nil, as an elapsed
// interval does, and every other error passes through unchanged.
func Sleeper(w *buswatch.Waker, c clock.Clock) func(interval string, stderr io.Writer) error {
	return func(interval string, stderr io.Writer) error {
		_, err := Wait(context.Background(), w, func(ctx context.Context) error {
			return c.SleepCtx(ctx, interval, stderr)
		})
		return err
	}
}
