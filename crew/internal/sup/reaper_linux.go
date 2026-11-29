//go:build linux

package sup

import (
	"context"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// reapEvery backs up SIGCHLD, which coalesces and can be missed.
const reapEvery = 5 * time.Second

// startReaper waits on this process's exited children, on SIGCHLD and every
// reapEvery, until ctx is done. As child subreaper the supervisor adopts
// orphaned descendants, which stay zombies unless something waits on them.
// Each child is waited on by pid, never wait4(-1), and only when skip(pid) is
// false: a child os/exec waits on itself must be skipped or its status is lost.
func startReaper(ctx context.Context, skip func(pid int) bool) {
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGCHLD)
	go func() {
		defer signal.Stop(sig)
		t := time.NewTicker(reapEvery)
		defer t.Stop()
		for {
			reapChildren(skip)
			select {
			case <-ctx.Done():
				return
			case <-sig:
			case <-t.C:
			}
		}
	}()
}

func reapChildren(skip func(pid int) bool) {
	for _, pid := range childPids() {
		if !skip(pid) {
			_, _ = unix.Wait4(pid, nil, unix.WNOHANG, nil)
		}
	}
}

// childPids lists this process's children, zombies included, across all threads.
func childPids() []int {
	files, _ := filepath.Glob("/proc/self/task/*/children")
	var pids []int
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue // the thread exited
		}
		for _, s := range strings.Fields(string(b)) {
			if pid, err := strconv.Atoi(s); err == nil {
				pids = append(pids, pid)
			}
		}
	}
	return pids
}
