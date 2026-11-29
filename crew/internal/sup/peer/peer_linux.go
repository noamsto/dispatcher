package peer

import (
	"net"
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

// Creds reads SO_PEERCRED and pins the peer with SO_PEERPIDFD, else
// pidfd_open on the credential pid. Neither available leaves pin nil.
func (OS) Creds(c *net.UnixConn) (pid, uid int, pin Pin, err error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return 0, 0, nil, err
	}
	var cred *unix.Ucred
	var credErr error
	pidfd := -1
	err = raw.Control(func(fd uintptr) {
		cred, credErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		if credErr != nil {
			return
		}
		if pfd, e := unix.GetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_PEERPIDFD); e == nil {
			pidfd = pfd
			return
		}
		if pfd, e := unix.PidfdOpen(int(cred.Pid), 0); e == nil {
			pidfd = pfd
		}
	})
	if err == nil {
		err = credErr
	}
	if err != nil {
		return 0, 0, nil, err
	}
	if pidfd >= 0 {
		pin = pidfdPin(pidfd)
	}
	return int(cred.Pid), int(cred.Uid), pin, nil
}

// RequiresPin: linux has pidfds, so a peer without one is refused decision verbs.
func (OS) RequiresPin() bool { return true }

type pidfdPin int

func (p pidfdPin) Alive() bool  { return unix.PidfdSendSignal(int(p), 0, nil, 0) == nil }
func (p pidfdPin) Close() error { return unix.Close(int(p)) }

func (OS) PGID(pid int) (int, error) { return unix.Getpgid(pid) }

// HasTTY is tty_nr ≠ 0 in /proc/<pid>/stat.
func (OS) HasTTY(pid int) (bool, error) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false, err
	}
	n, err := ttyNr(b)
	return n != 0, err
}

// SetSubreaper makes this process the child subreaper, so a descendant that
// double-forks is reparented here and stays inside the peer walk.
func SetSubreaper() error { return unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0) }
