package rosterrender

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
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

func TestSpawnDetachedFailureTailsOnlyThisChildsOutput(t *testing.T) {
	log := filepath.Join(t.TempDir(), "r.log")
	if err := os.WriteFile(log, []byte("old stale line\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := SpawnDetached([]string{"sh", "-c", "exit 3"}, os.Environ(), log)
	if err == nil {
		t.Fatal("a child that exited 3 was reported as started")
	}
	if !strings.Contains(err.Error(), "exit status 3") {
		t.Errorf("error %q lacks the exit status", err)
	}
	if strings.Contains(err.Error(), "old stale line") {
		t.Errorf("error %q carries an earlier run's output", err)
	}
}

func TestSpawnDetachedLeavesALongLivedChildRunning(t *testing.T) {
	log := filepath.Join(t.TempDir(), "r.log")
	pidFile := filepath.Join(t.TempDir(), "pid")
	argv := []string{"sh", "-c", "echo $$ >" + pidFile + "; exec sleep 30"}
	if err := SpawnDetached(argv, os.Environ(), log); err != nil {
		t.Fatalf("a live child: %v", err)
	}
	var pid int
	for range 250 {
		raw, err := os.ReadFile(pidFile)
		if err == nil {
			if _, err := fmt.Sscan(strings.TrimSpace(string(raw)), &pid); err == nil && pid > 1 {
				break
			}
			pid = 0
		}
		time.Sleep(20 * time.Millisecond)
	}
	if pid <= 1 {
		t.Fatal("child never wrote its pid")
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
