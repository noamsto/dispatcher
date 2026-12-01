package notes

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/bus"
)

// layout2 builds a state dir with crew c1 pinned layout 2 and returns its
// paths and the state root.
func layout2(t *testing.T) (bus.Paths, string) {
	t.Helper()
	state := t.TempDir()
	if err := bus.CreateMeta(state, bus.Meta{ID: "c1", Created: 1700000000000, HomeHost: "h", CreatedBy: "register"}); err != nil {
		t.Fatal(err)
	}
	return bus.StatePaths(state), state
}

// noWorker is a Getenv that sets nothing, so a set is not refused as a worker.
func noWorker(string) string { return "" }

// TestSetWritesMode0600AndShowRoundTrips: set publishes the file with mode
// 0600, and show prints its bytes verbatim.
func TestSetWritesMode0600AndShowRoundTrips(t *testing.T) {
	paths, state := layout2(t)
	var stdout, stderr bytes.Buffer
	code := Run(Request{Set: true, Crew: "c1", Path: "-"}, paths, &stdout, &stderr, Options{
		Getenv: noWorker,
		Stdin:  strings.NewReader("standing orders\n"),
	})
	if code != 0 {
		t.Fatalf("set: code %d, stderr %q", code, stderr.String())
	}
	if stdout.Len() != 0 || stderr.Len() != 0 {
		t.Errorf("set printed stdout %q stderr %q, want nothing", stdout.String(), stderr.String())
	}

	file := filepath.Join(state, "crews", "c1", FileName)
	fi, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); got != 0o600 {
		t.Errorf("%s is mode %o, want 0600", file, got)
	}

	stdout.Reset()
	stderr.Reset()
	code = Run(Request{Show: true, Crew: "c1"}, paths, &stdout, &stderr, Options{})
	if code != 0 || stderr.Len() != 0 {
		t.Fatalf("show: code %d, stderr %q", code, stderr.String())
	}
	if got := stdout.String(); got != "standing orders\n" {
		t.Errorf("show printed %q, want %q", got, "standing orders\n")
	}
}

// TestSetRefusesGroupReadableInput: a note file another session can read is
// refused, and nothing is written.
func TestSetRefusesGroupReadableInput(t *testing.T) {
	paths, state := layout2(t)
	in := filepath.Join(t.TempDir(), "note")
	if err := os.WriteFile(in, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	code := Run(Request{Set: true, Crew: "c1", Path: in}, paths, io.Discard, &stderr, Options{Getenv: noWorker})
	if code != 1 {
		t.Fatalf("set of a 0644 file: code %d, stderr %q", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "readable beyond you") || !strings.Contains(stderr.String(), "mktemp") {
		t.Errorf("refusal %q does not name the mode tripwire", stderr.String())
	}
	if _, err := os.Stat(filepath.Join(state, "crews", "c1", FileName)); !os.IsNotExist(err) {
		t.Errorf("a refused set left notes behind: %v", err)
	}
}

// TestSetRefusesWorkerSession: a worker never writes dispatcher notes.
func TestSetRefusesWorkerSession(t *testing.T) {
	paths, _ := layout2(t)
	var stderr bytes.Buffer
	code := Run(Request{Set: true, Crew: "c1", Path: "-"}, paths, io.Discard, &stderr, Options{
		Getenv: func(k string) string {
			if k == "CREW_WORKER_ID" {
				return "worker:feat/x#s1-1"
			}
			return ""
		},
		Stdin: strings.NewReader("x"),
	})
	if code != 1 {
		t.Fatalf("set in a worker session: code %d, stderr %q", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "workers never write dispatcher notes") {
		t.Errorf("refusal %q does not name the worker refusal", stderr.String())
	}
}

// TestShowAbsentPrintsNothing: show of a crew whose notes are absent exits 0
// with no output.
func TestShowAbsentPrintsNothing(t *testing.T) {
	paths, _ := layout2(t)
	var stdout, stderr bytes.Buffer
	code := Run(Request{Show: true, Crew: "c1"}, paths, &stdout, &stderr, Options{})
	if code != 0 {
		t.Fatalf("show absent: code %d, stderr %q", code, stderr.String())
	}
	if stdout.Len() != 0 || stderr.Len() != 0 {
		t.Errorf("show absent printed stdout %q stderr %q, want nothing", stdout.String(), stderr.String())
	}
}

// TestLayout2RoundTrip: set then show through a layout-2 crew's store dir,
// and the bytes land at state/crews/c1/standing-notes.md.
func TestLayout2RoundTrip(t *testing.T) {
	state := t.TempDir()
	if err := bus.CreateMeta(state, bus.Meta{ID: "c1", Created: 1700000000000, HomeHost: "h", CreatedBy: "register"}); err != nil {
		t.Fatal(err)
	}
	paths := bus.StatePaths(state)

	var stdout, stderr bytes.Buffer
	if code := Run(Request{Set: true, Crew: "c1", Path: "-"}, paths, &stdout, &stderr, Options{
		Getenv: noWorker,
		Stdin:  strings.NewReader("layout two notes\n"),
	}); code != 0 {
		t.Fatalf("set: code %d, stderr %q", code, stderr.String())
	}

	file := filepath.Join(state, "crews", "c1", FileName)
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(data); got != "layout two notes\n" {
		t.Errorf("%s holds %q", file, got)
	}

	stdout.Reset()
	stderr.Reset()
	if code := Run(Request{Show: true, Crew: "c1"}, paths, &stdout, &stderr, Options{}); code != 0 {
		t.Fatalf("show: code %d, stderr %q", code, stderr.String())
	}
	if got := stdout.String(); got != "layout two notes\n" {
		t.Errorf("show printed %q", got)
	}
}
