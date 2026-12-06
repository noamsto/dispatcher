package tmuxcards

import (
	"context"
	"maps"
	"slices"

	"github.com/noamsto/dispatcher/crew/internal/tmux"
)

// Writer sets card options on tmux windows, writing an option only when its value
// differs from the last pass's. A failed write is not cached, so the next pass
// retries it.
type Writer struct {
	cache map[string]map[string]string
}

// NewWriter is a writer with nothing cached: its first pass writes every option
// it is given.
func NewWriter() *Writer {
	return &Writer{cache: map[string]map[string]string{}}
}

// Sync makes each window in want show its values. want maps a window id to its
// options, where "" unsets one. A window stamped on an earlier pass and absent
// from want has its stamped options unset.
func (w *Writer) Sync(ctx context.Context, c tmux.Client, want map[string]map[string]string) {
	for _, win := range slices.Sorted(maps.Keys(w.cache)) {
		if _, ok := want[win]; ok {
			continue
		}
		for _, opt := range slices.Sorted(maps.Keys(w.cache[win])) {
			if w.cache[win][opt] != "" {
				_, _ = c.Run(ctx, writeArgs(win, opt, "")...)
			}
		}
		delete(w.cache, win)
	}
	for _, win := range slices.Sorted(maps.Keys(want)) {
		w.syncWindow(ctx, c, win, want[win])
	}
}

func (w *Writer) syncWindow(ctx context.Context, c tmux.Client, win string, values map[string]string) {
	cached := w.cache[win]
	if cached == nil {
		cached = map[string]string{}
		w.cache[win] = cached
	}
	opts := slices.Sorted(maps.Keys(values))
	for opt := range cached {
		if _, ok := values[opt]; !ok {
			opts = append(opts, opt)
		}
	}
	for _, opt := range slices.Sorted(slices.Values(opts)) {
		val, have := cached[opt]
		if have && val == values[opt] {
			continue
		}
		if _, err := c.Run(ctx, writeArgs(win, opt, values[opt])...); err != nil {
			continue
		}
		cached[opt] = values[opt]
	}
}

// writeArgs is the tmux call that sets opt on win, or unsets it when value is "".
func writeArgs(win, opt, value string) []string {
	if value == "" {
		return []string{"set-option", "-wu", "-t", win, opt}
	}
	return []string{"set-option", "-w", "-t", win, opt, value}
}
