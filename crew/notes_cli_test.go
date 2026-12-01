package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/notes"
)

// notesCLI is newHoldCLI plus a layout-2 crew c1 under the same state root, so
// `crew notes` resolves it the way the super agent's store does.
func notesCLI(t *testing.T) (*holdCLI, string) {
	t.Helper()
	h := newHoldCLI(t)
	state := filepath.Join(os.Getenv("XDG_STATE_HOME"), "crew")
	if err := bus.CreateMeta(state, bus.Meta{ID: "c1", Created: 1700000000000, HomeHost: "h", CreatedBy: "register"}); err != nil {
		t.Fatal(err)
	}
	return h, state
}

// TestNotesUsage: bare notes and a set with no file are grammar refusals.
func TestNotesUsage(t *testing.T) {
	h, _ := notesCLI(t)
	file := filepath.Join(t.TempDir(), "note")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		args []string
		want string
	}{
		{[]string{"notes"}, notes.Usage},
		{[]string{"notes", "set"}, notes.SetUsage},
		{[]string{"notes", "set", "--crew"}, notes.SetUsage},
		{[]string{"notes", "set", file, "--crew"}, "crew: --crew needs a value"},
	} {
		out, errs, code := h.run(tt.args...)
		if code != 1 || out != "" || !strings.Contains(errs, tt.want) {
			t.Errorf("%v: code %d stdout %q stderr %q, want %q", tt.args, code, out, errs, tt.want)
		}
	}
}

// TestNotesRoundTrip: set publishes the crew's standing notes and show reads
// them back, on a layout-2 crew.
func TestNotesRoundTrip(t *testing.T) {
	h, state := notesCLI(t)
	file := filepath.Join(t.TempDir(), "note")
	if err := os.WriteFile(file, []byte("durable standing note\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	out, errs, code := h.run("notes", "set", "--crew", "c1", file)
	if code != 0 || out != "" || errs != "" {
		t.Fatalf("set: code %d stdout %q stderr %q", code, out, errs)
	}
	out, errs, code = h.run("notes", "show", "--crew", "c1")
	if code != 0 || errs != "" || out != "durable standing note\n" {
		t.Fatalf("show: code %d stdout %q stderr %q", code, out, errs)
	}

	stored := filepath.Join(state, "crews", "c1", notes.FileName)
	data, err := os.ReadFile(stored)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(data); got != "durable standing note\n" {
		t.Errorf("%s holds %q", stored, got)
	}
	fi, err := os.Stat(stored)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); got != 0o600 {
		t.Errorf("%s is mode %o, want 0600", stored, got)
	}
}

// TestNotesSetRefusesWorker: a worker session never writes dispatcher notes.
func TestNotesSetRefusesWorker(t *testing.T) {
	h, _ := notesCLI(t)
	t.Setenv("CREW_WORKER_ID", "worker:feat/x#s1-1")
	file := filepath.Join(t.TempDir(), "note")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, errs, code := h.run("notes", "set", "--crew", "c1", file)
	if code != 1 || out != "" || !strings.Contains(errs, "workers never write dispatcher notes") {
		t.Errorf("set under CREW_WORKER_ID: code %d stdout %q stderr %q", code, out, errs)
	}
}

// TestNotesShowAbsent: show of a crew with no notes exits 0 and prints nothing.
func TestNotesShowAbsent(t *testing.T) {
	h, _ := notesCLI(t)
	out, errs, code := h.run("notes", "show", "--crew", "c1")
	if code != 0 || out != "" || errs != "" {
		t.Errorf("show absent: code %d stdout %q stderr %q", code, out, errs)
	}
}
