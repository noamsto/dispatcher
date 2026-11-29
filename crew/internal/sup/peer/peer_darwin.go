package peer

import (
	"net"
	"os/exec"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// Creds reads LOCAL_PEERPID and LOCAL_PEERCRED. darwin has no pidfd, so pin
// is nil and the start-token check is the only pin.
func (OS) Creds(c *net.UnixConn) (pid, uid int, pin Pin, err error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return 0, 0, nil, err
	}
	var cred *unix.Xucred
	var credErr error
	err = raw.Control(func(fd uintptr) {
		pid, credErr = unix.GetsockoptInt(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERPID)
		if credErr != nil {
			return
		}
		cred, credErr = unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	})
	if err == nil {
		err = credErr
	}
	if err != nil {
		return 0, 0, nil, err
	}
	return pid, int(cred.Uid), nil, nil
}

// RequiresPin is false: darwin has no pidfd, and the start-token check stands in.
func (OS) RequiresPin() bool { return false }

func (OS) PGID(pid int) (int, error) { return unix.Getpgid(pid) }

// HasTTY is `ps -o tty= -p <pid>` naming a terminal; "??" or empty is none.
func (OS) HasTTY(pid int) (bool, error) {
	out, err := exec.Command("ps", "-o", "tty=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return false, err
	}
	tty := strings.TrimSpace(string(out))
	return tty != "" && tty != "??", nil
}

// SetSubreaper is a no-op: darwin has no child subreaper.
func SetSubreaper() error { return nil }
