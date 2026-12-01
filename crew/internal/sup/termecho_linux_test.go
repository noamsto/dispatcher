//go:build linux

package sup

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// openPty returns both ends of a fresh pseudo-terminal, or skips the test where
// ptys are unavailable (a sandbox without /dev/ptmx or devpts).
func openPty(t *testing.T) (master, slave *os.File) {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no pty available: %v", err)
	}
	t.Cleanup(func() { _ = master.Close() })
	// Fd() would switch master to blocking mode and disable read deadlines.
	rc, err := master.SyscallConn()
	if err != nil {
		t.Skipf("cannot reach pty fd: %v", err)
	}
	var n int
	var ioErr error
	if err := rc.Control(func(fd uintptr) {
		if ioErr = unix.IoctlSetPointerInt(int(fd), unix.TIOCSPTLCK, 0); ioErr != nil {
			return
		}
		n, ioErr = unix.IoctlGetInt(int(fd), unix.TIOCGPTN)
	}); err != nil {
		ioErr = err
	}
	if ioErr != nil {
		t.Skipf("cannot unlock pty or name its slave: %v", ioErr)
	}
	slave, err = os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("cannot open pty slave: %v", err)
	}
	t.Cleanup(func() { _ = slave.Close() })
	return master, slave
}

func TestReadHiddenClearsEchoOnATerminalAndRestoresIt(t *testing.T) {
	master, slave := openPty(t)
	sfd := int(slave.Fd())
	orig, err := unix.IoctlGetTermios(sfd, ioctlGetTermios)
	if err != nil {
		t.Fatal(err)
	}
	if orig.Lflag&unix.ECHO == 0 {
		t.Fatal("fresh pty slave has ECHO off; test premise broken")
	}

	type result struct {
		line string
		err  error
	}
	done := make(chan result, 1)
	go func() {
		line, err := readHidden(slave)
		done <- result{line, err}
	}()

	deadline := time.Now().Add(5 * time.Second)
	for {
		cur, err := unix.IoctlGetTermios(sfd, ioctlGetTermios)
		if err != nil {
			t.Fatal(err)
		}
		if cur.Lflag&unix.ECHO == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("ECHO still set while readHidden is reading")
		}
		time.Sleep(5 * time.Millisecond)
	}

	if _, err := master.WriteString("pw\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-done:
		if r.err != nil || r.line != "pw" {
			t.Fatalf("readHidden = %q, %v; want pw", r.line, r.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("readHidden did not return after a line was written")
	}

	after, err := unix.IoctlGetTermios(sfd, ioctlGetTermios)
	if err != nil {
		t.Fatal(err)
	}
	if after.Lflag != orig.Lflag {
		t.Fatalf("Lflag = %#x after readHidden; want original %#x", after.Lflag, orig.Lflag)
	}

	// What the terminal displayed: the newline readHidden writes, never the secret.
	var shown bytes.Buffer
	buf := make([]byte, 64)
	_ = master.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	for {
		n, err := master.Read(buf)
		shown.Write(buf[:n])
		if err != nil {
			if !errors.Is(err, os.ErrDeadlineExceeded) {
				t.Fatal(err)
			}
			break
		}
	}
	if bytes.Contains(shown.Bytes(), []byte("pw")) {
		t.Fatalf("terminal output %q echoes the passphrase", shown.Bytes())
	}
	if !bytes.Contains(shown.Bytes(), []byte("\n")) {
		t.Fatalf("terminal output %q lacks the newline readHidden writes", shown.Bytes())
	}
}
