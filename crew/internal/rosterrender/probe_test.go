package rosterrender

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestSpawnDetachedExitZeroInsideTheWindowIsSuccess(t *testing.T) {
	log := filepath.Join(t.TempDir(), "r.log")
	if err := SpawnDetached([]string{"sh", "-c", "exit 0"}, os.Environ(), log); err != nil {
		t.Fatalf("a lock-held child exits 0: %v", err)
	}
}

func TestSpawnDetachedReportsAnEarlyFailureWithTheLogTail(t *testing.T) {
	log := filepath.Join(t.TempDir(), "r.log")
	err := SpawnDetached([]string{"sh", "-c", "echo boom >&2; exit 3"}, os.Environ(), log)
	if err == nil {
		t.Fatal("a child that exited 3 was reported as started")
	}
	for _, want := range []string{"exit status 3", "boom"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
}

func TestSpawnDetachedLeavesALongLivedChildRunning(t *testing.T) {
	log := filepath.Join(t.TempDir(), "r.log")
	pidFile := filepath.Join(t.TempDir(), "pid")
	argv := []string{"sh", "-c", "echo $$ >" + pidFile + "; exec sleep 30"}
	if err := SpawnDetached(argv, os.Environ(), log); err != nil {
		t.Fatalf("a live child: %v", err)
	}
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	var pid int
	if _, err := fmt.Sscan(strings.TrimSpace(string(raw)), &pid); err != nil || pid <= 1 {
		t.Fatalf("pid %q: %v", raw, err)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	if err := syscall.Kill(pid, 0); err != nil {
		t.Errorf("child %d is not alive: %v", pid, err)
	}
}

func TestSpawnDetachedTruncatesAnOversizedLog(t *testing.T) {
	log := filepath.Join(t.TempDir(), "r.log")
	if err := os.WriteFile(log, []byte(strings.Repeat("x", maxLogBytes+1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := SpawnDetached([]string{"sh", "-c", "echo fresh; exit 0"}, os.Environ(), log); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "fresh\n" {
		t.Errorf("log = %d bytes, want just the new child's output", len(got))
	}
}
