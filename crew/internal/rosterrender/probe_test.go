package rosterrender

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/tmux"
	"github.com/noamsto/dispatcher/crew/internal/tmux/tmuxtest"
)

// testSettle is the settle window the early-exit tests pass: they wait for the
// child's exit, not a wall-clock window, so load cannot flip them.
const testSettle = 30 * time.Second

func TestSpawnDetachedExitZeroInsideTheWindowIsSuccess(t *testing.T) {
	log := filepath.Join(t.TempDir(), "r.log")
	if err := spawnDetached([]string{"sh", "-c", "exit 0"}, os.Environ(), log, testSettle); err != nil {
		t.Fatalf("a lock-held child exits 0: %v", err)
	}
}

func TestSpawnDetachedReportsAnEarlyFailureWithTheLogTail(t *testing.T) {
	log := filepath.Join(t.TempDir(), "r.log")
	err := spawnDetached([]string{"sh", "-c", "echo boom >&2; exit 3"}, os.Environ(), log, testSettle)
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
	err := spawnDetached([]string{"sh", "-c", "exit 3"}, os.Environ(), log, testSettle)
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
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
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
	if err := spawnDetached([]string{"sh", "-c", "echo fresh; exit 0"}, os.Environ(), log, testSettle); err != nil {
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

func TestDetectOrientation(t *testing.T) {
	const paneFmt = "#{pane_current_command}|#{pane_width}|#{pane_height}|#{window_cell_width}|#{window_cell_height}"
	for _, tc := range []struct {
		name string
		tc   tmux.Client
		pane string
		want orientation
	}{
		{
			name: "portrait aeye pane alongside bash",
			tc: &tmuxtest.Fake{Out: map[string]string{
				"list-panes -t %7 -F " + paneFmt: "bash|112|62|16|32\naeye|52|62|16|32\n",
			}},
			pane: "%7",
			want: orientPortrait,
		},
		{
			name: "landscape aeye pane",
			tc: &tmuxtest.Fake{Out: map[string]string{
				"list-panes -t %7 -F " + paneFmt: "aeye|160|30|16|32\n",
			}},
			pane: "%7",
			want: orientLandscape,
		},
		{
			name: "missing cell dims fallback portrait",
			tc: &tmuxtest.Fake{Out: map[string]string{
				"list-panes -t %7 -F " + paneFmt: "aeye|50|40||\n",
			}},
			pane: "%7",
			want: orientPortrait,
		},
		{
			name: "zero cell dims fallback landscape",
			tc: &tmuxtest.Fake{Out: map[string]string{
				"list-panes -t %7 -F " + paneFmt: "aeye|100|40|0|0\n",
			}},
			pane: "%7",
			want: orientLandscape,
		},
		{
			name: "no aeye pane defaults to portrait",
			tc: &tmuxtest.Fake{Out: map[string]string{
				"list-panes -t %7 -F " + paneFmt: "bash|160|30|16|32\n",
			}},
			pane: "%7",
			want: orientPortrait,
		},
		{
			name: "tmux error defaults to portrait",
			tc:   &tmuxtest.Fake{},
			pane: "%7",
			want: orientPortrait,
		},
		{
			name: "empty pane defaults to portrait",
			tc: &tmuxtest.Fake{Out: map[string]string{
				"list-panes": "aeye|160|30|16|32\n",
			}},
			pane: "",
			want: orientPortrait,
		},
		{
			name: "nil tmux client defaults to portrait",
			tc:   nil,
			pane: "%7",
			want: orientPortrait,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := detectOrientation(context.Background(), tc.tc, tc.pane); got != tc.want {
				t.Errorf("detectOrientation = %v, want %v", got, tc.want)
			}
		})
	}
}
