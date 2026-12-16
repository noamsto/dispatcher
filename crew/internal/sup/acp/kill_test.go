package acp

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

// A child that never answers initialize fails Start, which kills it; the
// grandchild it spawned must go with it.
func TestKillReapsGrandchildren(t *testing.T) {
	prev := handshake
	handshake = 500 * time.Millisecond
	t.Cleanup(func() { handshake = prev })
	pidfile := filepath.Join(t.TempDir(), "pid")
	f, _ := testFlavor(t, "silent")
	f.Args = func(event.Options) ([]string, error) {
		return []string{"sh", "-c", "sleep 300 & echo $! > " + pidfile + "; wait"}, nil
	}
	eng, err := New(f, testOptions(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(context.Background()); err == nil {
		t.Fatal("Start succeeded")
	}
	_ = eng.Wait()
	b, err := os.ReadFile(pidfile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for pidAlive(pid) {
		if time.Now().After(deadline) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("grandchild %d survived Kill", pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestWaitAfterFailedStart(t *testing.T) {
	f, _ := testFlavor(t, "silent")
	f.Args = func(event.Options) ([]string, error) { return []string{"/nonexistent/acp-binary"}, nil }
	eng, err := New(f, testOptions(t))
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
