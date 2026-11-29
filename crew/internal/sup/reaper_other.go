//go:build !linux

package sup

import "context"

// startReaper is a no-op: only linux has a child subreaper that adopts orphans.
func startReaper(context.Context, func(pid int) bool) {}
