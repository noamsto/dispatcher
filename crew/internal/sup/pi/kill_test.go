package pi

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/sup/event"
)

func pidAlive(pid int) bool {
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	// A zombie awaiting a non-reaping parent is already dead.
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	return err != nil || !strings.Contains(string(stat), ") Z")
}

func TestKillReapsGrandchildren(t *testing.T) {
	dir := t.TempDir()
	pidfile := filepath.Join(dir, "pid")
	script := filepath.Join(dir, "fake-pi")
	body := "#!/bin/sh\nsleep 300 &\necho $! > " + pidfile + "\nwait\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	eng, err := New(event.Options{Argv: []string{script}, Work: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	var pid int
	deadline := time.Now().Add(10 * time.Second)
	for pid == 0 {
		if time.Now().After(deadline) {
			_ = eng.Kill()
			t.Fatal("grandchild never started")
		}
		if b, err := os.ReadFile(pidfile); err == nil {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := eng.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = eng.Wait()
	for pidAlive(pid) {
		if time.Now().After(deadline) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("grandchild %d survived Kill", pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestWaitAfterFailedStart(t *testing.T) {
	eng, err := New(event.Options{Argv: []string{"/nonexistent/pi-binary"}, Work: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(context.Background()); err == nil {
		t.Fatal("Start succeeded")
	}
	waited := make(chan error, 1)
	go func() { waited <- eng.Wait() }()
	select {
	case err := <-waited:
		if err == nil {
			t.Error("Wait = nil after a failed Start")
		}
	case <-time.After(time.Second):
		t.Fatal("Wait blocked after a failed Start")
	}
	if _, ok := <-eng.Events(); ok {
		t.Error("Events still open after a failed Start")
	}
}
