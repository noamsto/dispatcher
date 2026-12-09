package acp

import (
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// stdioPair returns a connected AF_UNIX stream pair: a non-blocking parent end
// and a blocking end for the child's stdin or stdout. Unlike a pipe, a socket
// cannot be reopened through /proc/<pid>/fd, so the engine's descendants can
// neither forge nor steal control frames.
func stdioPair(name string) (parent, child *os.File, err error) {
	// SOCK_CLOEXEC is Linux-only; ForkLock keeps a concurrent fork from
	// inheriting the fds before they are marked close-on-exec.
	syscall.ForkLock.RLock()
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err == nil {
		unix.CloseOnExec(fds[0])
		unix.CloseOnExec(fds[1])
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return nil, nil, err
	}
	// Non-blocking makes the parent end pollable, so closing it wakes a
	// writer blocked on a child that stopped reading.
	if err := unix.SetNonblock(fds[0], true); err != nil {
		_ = unix.Close(fds[0])
		_ = unix.Close(fds[1])
		return nil, nil, err
	}
	return os.NewFile(uintptr(fds[0]), name), os.NewFile(uintptr(fds[1]), name), nil
}
