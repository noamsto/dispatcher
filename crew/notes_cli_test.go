package main

import (
	"bytes"
	"context"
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

// TestNotesOutsideRepo pins that `crew notes` is repo-optional: the super
// agent runs from a folder no git repo owns, so the crew resolves from the
// state root alone.
func TestNotesOutsideRepo(t *testing.T) {
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CREW_ID", "c1")
	for _, k := range []string{"CREW_WORKER_ID", "CREW_ROLE_ID", "CREW_OVERSEER", "TMUX_PANE"} {
		t.Setenv(k, "")
		if err := os.Unsetenv(k); err != nil {
			t.Fatal(err)
		}
	}
	if err := bus.CreateMeta(bus.StateRoot(os.Getenv), bus.Meta{ID: "c1", Created: 1700000000000, HomeHost: "h", CreatedBy: "register"}); err != nil {
		t.Fatal(err)
	}

	outside, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(outside))
	e := env{getwd: func() (string, error) { return outside, nil }}

	file := filepath.Join(t.TempDir(), "note")
	if err := os.WriteFile(file, []byte("standing note\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), []string{"notes", "set", file}, &stdout, &stderr, e); code != 0 || stdout.String() != "" || stderr.String() != "" {
		t.Fatalf("notes set outside a repo: code %d stdout %q stderr %q", code, stdout.String(), stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := run(context.Background(), []string{"notes", "show"}, &stdout, &stderr, e); code != 0 || stderr.String() != "" || stdout.String() != "standing note\n" {
		t.Fatalf("notes show outside a repo: code %d stdout %q stderr %q", code, stdout.String(), stderr.String())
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
