// Package supctltest builds a live @crew_sup stamp for tests: a private sup
// dir whose sup.json names a child process the test itself started.
package supctltest

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/proc"
	"github.com/noamsto/dispatcher/crew/internal/supctl"
)

// Fixture starts a `sleep 60` child and writes a 0600 sup.json naming it into
// a fresh 0700 dir under t.TempDir. The test process is the child's parent, so
// os.Getpid() is the pane pid that makes the stamp live. kill terminates and
// reaps the child, turning the stamp stale; it also runs at cleanup.
func Fixture(t testing.TB) (stamp string, panePID int, kill func()) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "sup")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	kill = func() {
		once.Do(func() {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		})
	}
	t.Cleanup(kill)
	start, ok := proc.OS{}.Start(cmd.Process.Pid)
	if !ok {
		t.Fatalf("no start token for child %d", cmd.Process.Pid)
	}
	stamp = filepath.Join(dir, supctl.SupFile)
	WriteSupJSON(t, stamp, supctl.SupJSON{PID: cmd.Process.Pid, Start: start, Socket: filepath.Join(dir, "sup.sock")})
	return stamp, os.Getpid(), kill
}

// WriteSupJSON writes sj to path as a 0600 sup.json at the current protocol.
func WriteSupJSON(t testing.TB, path string, sj supctl.SupJSON) {
	t.Helper()
	sj.V = supctl.ProtocolV
	b, err := json.Marshal(sj)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
}
