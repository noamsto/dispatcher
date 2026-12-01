package rate

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/bus"
)

// newEventsFixture is newFixture with the XDG roots and HOME under the test's
// temp dir, so the layout-2 crew read cannot reach the real state.
func newEventsFixture(t *testing.T) *fixture {
	t.Helper()
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "state"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(root, "data"))
	return newFixture(t)
}

// suppliedEvents reads the fixture's bus back as the event set a caller hands
// SweepEvents, then removes the log so the sweep can only see what it is given.
func (f *fixture) suppliedEvents() []bus.Event {
	f.t.Helper()
	events, err := bus.ReadRepoEvents(f.paths)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := os.Remove(f.paths.Log); err != nil {
		f.t.Fatal(err)
	}
	return events
}

func openPRGh(args string) (string, bool) {
	switch {
	case strings.Contains(args, "reviewThreads"):
		return `{"reviewThreads":[]}`, true
	case strings.HasPrefix(args, "pr view"):
		return `{"state":"OPEN","closedAt":null,"mergedAt":null,"mergeCommit":null,"commits":[],"reviews":[]}`, true
	default:
		return `{"workflow_runs":[]}`, true
	}
}

func TestSweepEventsGhFailureIsAnError(t *testing.T) {
	f := newEventsFixture(t)
	f.seedSettings()
	f.seedPRRow()
	events := f.suppliedEvents()
	f.gh = func(args string) (string, bool) {
		if strings.HasPrefix(args, "pr view") && !strings.Contains(args, "reviewThreads") {
			return "", false
		}
		return openPRGh(args)
	}
	var errb bytes.Buffer
	err := SweepEvents(f.paths, events, "/repo", &errb, f.options())
	if err == nil || err.Error() != "1 gh call(s) failed" {
		t.Fatalf("err = %v, want the gh failure named", err)
	}
	if strings.Contains(errb.String(), "gh call(s) failed") {
		t.Errorf("stderr = %q, want the failure returned, not printed", errb.String())
	}
}

func TestSweepEventsStoresTheRun(t *testing.T) {
	f := newEventsFixture(t)
	f.seedSettings()
	f.seedPRRow()
	events := f.suppliedEvents()
	f.gh = openPRGh
	var errb bytes.Buffer
	if err := SweepEvents(f.paths, events, "/repo", &errb, f.options()); err != nil {
		t.Fatalf("err = %v (stderr %q)", err, errb.String())
	}
	rows := f.rows()
	if len(rows) != 1 || rows[0]["run_id"] != "acme/widgets:feat/x:1000" || rows[0]["pr_state"] != "OPEN" {
		t.Fatalf("store rows = %v", rows)
	}
}

func TestSweepEventsSweepFailureIsAnError(t *testing.T) {
	f := newEventsFixture(t)
	f.seedSettings()
	f.seedPRRow()
	events := f.suppliedEvents()
	f.gh = openPRGh
	if err := os.MkdirAll(f.store, 0o755); err != nil {
		t.Fatal(err)
	}
	var errb bytes.Buffer
	err := SweepEvents(f.paths, events, "/repo", &errb, f.options())
	if err == nil || !strings.HasPrefix(err.Error(), "sweep exited ") {
		t.Fatalf("err = %v, want the sweep's exit code", err)
	}
}

func TestSweepEventsEmptyLeavesStoreUntouched(t *testing.T) {
	f := newEventsFixture(t)
	f.seedSettings()
	var errb bytes.Buffer
	if err := SweepEvents(f.paths, nil, "/repo", &errb, f.options()); err != nil {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(f.store); !os.IsNotExist(err) {
		t.Errorf("an empty sweep touched the store: %v", err)
	}
	if len(f.calls) != 0 {
		t.Errorf("an empty sweep ran calls:\n%s", f.callLog())
	}
}
