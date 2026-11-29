// Package lock holds a non-blocking flock(2) session lock, compatible with flock(1).
package lock

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

var (
	ErrHeld = errors.New("lock held by another process")
	// ErrReplaced means the lock path was swapped for another file on every attempt.
	ErrReplaced = errors.New("lock file replaced while locking")
)

// afterOpen runs between open and flock so tests can swap the file.
var afterOpen = func(string) {}

type Lock struct {
	f *os.File
}

func Acquire(path string) (*Lock, error) {
	for range 2 {
		l, err := acquire(path)
		if err != nil || l != nil {
			return l, err
		}
	}
	return nil, ErrReplaced
}

// acquire returns (nil, nil) when the path no longer names the locked file.
func acquire(path string) (*Lock, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	if err := checkFile(f); err != nil {
		_ = f.Close()
		return nil, err
	}
	afterOpen(path)
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrHeld
		}
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	pi, err := os.Stat(path)
	if err != nil || !os.SameFile(fi, pi) {
		_ = f.Close()
		return nil, nil
	}
	return &Lock{f: f}, nil
}

func checkFile(f *os.File) error {
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("lock %s is not a regular file", f.Name())
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Geteuid() {
		return fmt.Errorf("lock %s is owned by another user", f.Name())
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("lock %s has group/other permission bits", f.Name())
	}
	return nil
}

// File is the locked file. A child given it as an extra fd shares the open
// file description, so the flock lives until every holder has closed it.
func (l *Lock) File() *os.File { return l.f }

// Release closes this process's handle. It never LOCK_UNs: that would drop the
// flock for a child still holding the shared description.
func (l *Lock) Release() error {
	return l.f.Close()
}
