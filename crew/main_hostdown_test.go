package main

import "testing"

func TestHostDown(t *testing.T) {
	// The statuses are the wire contract (ssh's own 255; 128+SIGKILL), kept as
	// literals so a wrong exitDeadlineKill in main.go fails here.
	for _, tc := range []struct {
		rc       int
		timedOut bool
		want     bool
	}{
		{255, false, true},
		{255, true, true},
		{137, true, true},
		{137, false, false},
		{143, true, false},
		{2, true, false},
		{126, true, false},
		{1, false, false},
		{0, false, false},
		{0, true, false},
		{1, true, false},
		{127, true, false},
	} {
		if got := hostDown(tc.rc, tc.timedOut); got != tc.want {
			t.Errorf("hostDown(%d, %v) = %v, want %v", tc.rc, tc.timedOut, got, tc.want)
		}
	}
}
