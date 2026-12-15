//go:build linux

package sup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/sup/lock"
	"github.com/noamsto/dispatcher/crew/internal/sup/peer"
	"golang.org/x/sys/unix"
)

const paneTUIHelperEnv = "CREW_PANE_TUI_HELPER"

// TestHelperPaneTUI is a re-exec helper, not a test: a session leader whose
// controlling terminal is a pty, standing in for the supervisor pane, runs
// the real in-place launcher under a live subreaper and reports on fd 3.
func TestHelperPaneTUI(t *testing.T) {
	mode := os.Getenv(paneTUIHelperEnv)
	if mode == "" {
		t.Skip("helper process only")
	}
	rep := os.NewFile(3, "report")
	fail := func(format string, a ...any) {
		_, _ = fmt.Fprintf(rep, "FAIL "+format+"\n", a...)
		os.Exit(1)
	}
	dir := os.Getenv("CREW_PANE_TUI_DIR")
	lockPath := filepath.Join(dir, SessionLockFile)
	script := filepath.Join(dir, "tui.sh")
	ready := filepath.Join(dir, "ready")
	if err := os.WriteFile(script, []byte(": >"+ready+"\nsleep 30\n"), 0o600); err != nil {
		fail("%v", err)
	}
	// The supervisor creates session.lock 0600 before any take-over.
	if err := os.WriteFile(lockPath, nil, 0o600); err != nil {
		fail("%v", err)
	}
	if err := peer.SetSubreaper(); err != nil {
		fail("subreaper: %v", err)
	}
	startReaper(context.Background(), paneChild.owns)
	fg, err := unix.IoctlGetInt(0, unix.TIOCGPGRP)
	if err != nil {
		fail("tcgetpgrp: %v", err)
	}
	start := func() *paneTUI {
		p, err := startPaneTUI(Build{}, 0, lockPath, dir, script, os.Environ(), time.Second)
		if err != nil {
			fail("start: %v", err)
		}
		return p
	}
	foreground := func(p *paneTUI) {
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			if pg, _ := unix.IoctlGetInt(0, unix.TIOCGPGRP); pg == p.pgid {
				return
			}
		}
		fail("the TUI's group never owned the terminal")
	}
	running := func() {
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			if _, err := os.Stat(ready); err == nil {
				return
			}
		}
		fail("the TUI never ran")
	}
	groupAlive := func(p *paneTUI) bool { return !errors.Is(unix.Kill(-p.pgid, 0), unix.ESRCH) }

	switch mode {
	case "locked":
		l, err := lock.Acquire(lockPath)
		if err != nil {
			fail("lock: %v", err)
		}
		defer func() { _ = l.Release() }()
		// The reaper runs on every SIGCHLD; the status must still reach Wait.
		if rc := start().Wait(); rc != exitLockHeld {
			fail("rc = %d, want %d", rc, exitLockHeld)
		}
	case "tui75":
		if err := os.WriteFile(script, []byte("exit 75\n"), 0o600); err != nil {
			fail("%v", err)
		}
		if rc := start().Wait(); rc != 1 {
			fail("rc = %d, want the TUI's own 75 mapped to 1", rc)
		}
	case "handback":
		p := start()
		foreground(p)
		running()
		if _, err := lock.Acquire(lockPath); !errors.Is(err, lock.ErrHeld) {
			fail("session.lock not held while the TUI runs: %v", err)
		}
		// tmux names the pane after the group leader's argv[0].
		if b, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", p.pgid)); err != nil || !strings.HasPrefix(string(b), "crew\x00") {
			fail("leader argv[0] = %q, %v; want crew", b, err)
		}
		exited := make(chan int, 1)
		go func() { exited <- p.Wait() }()
		if !p.Stop() {
			fail("stop not confirmed")
		}
		<-exited
		if groupAlive(p) {
			fail("group alive after a confirmed stop")
		}
		signal.Ignore(syscall.SIGTTOU)
		err := unix.IoctlSetPointerInt(0, unix.TIOCSPGRP, fg)
		signal.Reset(syscall.SIGTTOU)
		if pg, _ := unix.IoctlGetInt(0, unix.TIOCGPGRP); err != nil || pg != fg {
			fail("foreground not reclaimed: %v, pgrp %d want %d", err, pg, fg)
		}
	case "holderdies":
		p := start()
		foreground(p)
		running()
		// The lock holder dies before the TUI: its exit alone proves nothing.
		if err := unix.Kill(p.pgid, unix.SIGKILL); err != nil {
			fail("kill the holder: %v", err)
		}
		if rc := p.Wait(); rc != 128+int(unix.SIGKILL) {
			fail("rc = %d", rc)
		}
		if !groupAlive(p) {
			fail("the TUI died with its holder; the case proves nothing")
		}
		if !p.Stop() || groupAlive(p) {
			fail("the TUI outlived the stop")
		}
	default:
		fail("unknown mode %q", mode)
	}
	_, _ = fmt.Fprintln(rep, "OK")
	os.Exit(0)
}

func runPaneTUIHelper(t *testing.T, mode string) {
	t.Helper()
	if _, err := exec.LookPath("flock"); err != nil {
		t.Skip("no flock on PATH")
	}
	master, slave := openPty(t)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperPaneTUI$")
	cmd.Env = append(os.Environ(), paneTUIHelperEnv+"="+mode, "CREW_PANE_TUI_DIR="+t.TempDir())
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.ExtraFiles = []*os.File{w}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	go func() { _, _ = io.Copy(io.Discard, master) }()
	out := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(r)
		out <- string(b)
	}()
	select {
	case s := <-out:
		_ = cmd.Wait()
		if strings.TrimSpace(s) != "OK" {
			t.Fatalf("helper %s: %q", mode, s)
		}
	case <-time.After(30 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("helper %s timed out", mode)
	}
}

func TestPaneTUIExit75SurvivesReaper(t *testing.T) { runPaneTUIHelper(t, "locked") }

func TestPaneTUIOwnExit75IsNotLockHeld(t *testing.T) { runPaneTUIHelper(t, "tui75") }

func TestPaneTUIForegroundStopAndReclaim(t *testing.T) { runPaneTUIHelper(t, "handback") }

func TestPaneTUIGroupOutlivesHolder(t *testing.T) { runPaneTUIHelper(t, "holderdies") }
