package prmon

import "github.com/noamsto/dispatcher/crew/internal/bus"

// BeforeReadRows runs hook before every log read until the returned restore.
func BeforeReadRows(hook func(path string)) (restore func()) {
	old := readLog
	readLog = func(path string, from int64) ([]logRow, bus.OffsetCursor, error) {
		hook(path)
		return old(path, from)
	}
	return func() { readLog = old }
}
