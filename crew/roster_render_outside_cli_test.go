package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// `crew roster-render --once` outside any repo renders a layout-2 crew's
// diagram and publishes it into $CREW_ROSTER_DIR. The arm must resolve the
// crew from the state root, with no repo to fall back on; c1 has a home repo
// while c2 does not, so both reaches are covered.
func TestRosterRenderOnceOutsideRepo(t *testing.T) {
	o := newOutsideReads(t)
	for _, id := range []string{"c1", "c2"} {
		t.Run(id, func(t *testing.T) {
			roster := t.TempDir()
			t.Setenv("CREW_ROSTER_DIR", roster)
			// rosterrender.Run chdirs this process to the crew dir and never
			// restores it, so put it back before the next test reads a cwd.
			wd, _ := os.Getwd()
			t.Cleanup(func() { _ = os.Chdir(wd) })

			_, errOut, code := o.run("roster-render", "--crew", id, "--once")
			if code != 0 {
				t.Fatalf("code %d stderr %q", code, errOut)
			}
			if errOut != "" {
				t.Errorf("stderr = %q, want empty", errOut)
			}
			matches, err := filepath.Glob(filepath.Join(roster, "roster-*.svg"))
			if err != nil {
				t.Fatal(err)
			}
			if len(matches) == 0 {
				t.Errorf("no roster-*.svg in %s", roster)
			}
		})
	}
}

// `crew roster-render --detach` outside any repo hands the daemon to
// $CREW_SELF, run from the crew's store dir and started with the daemon args.
// SpawnDetached watches the child for only its settle window, so the assertion
// polls the stub's own log rather than reading it once.
func TestRosterRenderDetachOutsideRepo(t *testing.T) {
	o := newOutsideReads(t)
	stubs := t.TempDir()
	log := filepath.Join(stubs, "spawn.log")
	stub := filepath.Join(stubs, "crew-stub")
	writeStub(t, stubs, "crew-stub", "#!/bin/sh\necho \"$PWD $*\" >> \""+log+"\"\nsleep 2\n")
	t.Setenv("CREW_SELF", stub)

	wd, _ := os.Getwd()
	t.Cleanup(func() { _ = os.Chdir(wd) })

	_, errOut, code := o.run("roster-render", "--crew", "c1", "--detach")
	if code != 0 {
		t.Fatalf("code %d stderr %q", code, errOut)
	}
	if errOut != "" {
		t.Errorf("stderr = %q, want empty", errOut)
	}

	deadline := time.Now().Add(5 * time.Second)
	var line string
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(log); err == nil && strings.TrimSpace(string(b)) != "" {
			line = strings.TrimSpace(string(b))
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if line == "" {
		t.Fatalf("stub never wrote to %s", log)
	}
	if !strings.Contains(line, o.store("c1")) {
		t.Errorf("line = %q, want the crew store dir %q", line, o.store("c1"))
	}
	if !strings.Contains(line, "roster-render --crew c1 --interval 2") {
		t.Errorf("line = %q, want the daemon args", line)
	}
}
