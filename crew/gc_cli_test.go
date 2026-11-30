package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/clock"
)

// gcCLI is lifecycleCLI with an ended layout-2 crew and a clock 30 days past
// its creation, so the default grace has long run out.
type gcCLI struct {
	*lifecycleCLI
	now time.Time
}

func newGcCLI(t *testing.T, id string) *gcCLI {
	t.Helper()
	c := &gcCLI{lifecycleCLI: newLifecycleCLI(t)}
	t.Setenv("CREW_LAYOUT", "2")
	t.Setenv("CREW_GC_TEST_ROOT", filepath.Dir(c.state))
	created := time.Now().Add(-time.Hour)
	c.now = created.Add(30 * 24 * time.Hour)
	if err := bus.CreateMeta(c.state, bus.Meta{ID: id, Created: created.UnixMilli(), CreatedBy: "register"}); err != nil {
		t.Fatal(err)
	}
	c.configStub(`{"crewGc":{"graceDays":7,"pruneDays":0}}`, 0)
	return c
}

// configStub points DISPATCH_CONFIG_BIN at a script that prints out and exits code.
func (c *gcCLI) configStub(out string, code int) {
	c.t.Helper()
	dir := c.t.TempDir()
	body := "#!/bin/sh\nprintf '%s\\n' '" + out + "'\nexit " + strconv.Itoa(code) + "\n"
	writeStub(c.t, dir, "config", body)
	c.t.Setenv("DISPATCH_CONFIG_BIN", filepath.Join(dir, "config"))
}

func (c *gcCLI) runAt(dir string, args ...string) (string, string, int) {
	c.t.Helper()
	e := env{getwd: func() (string, error) { return dir, nil }, proc: c.proc, clock: clock.Clock{Now: func() time.Time { return c.now }}}
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), args, &stdout, &stderr, e)
	return stdout.String(), stderr.String(), code
}

func TestGcCLI(t *testing.T) {
	const id = "c-gc1"
	t.Run("archives an ended crew and every verb then refuses it", func(t *testing.T) {
		c := newGcCLI(t, id)
		out, errOut, code := c.runAt(c.outside, "gc")
		if code != 0 || out != "archived "+id+"\n" || errOut != "" {
			t.Fatalf("gc: code %d stdout %q stderr %q", code, out, errOut)
		}
		readText(t, bus.ArchiveDir(c.state, id)+"/meta.json")
		missing(t, c.store(id))
		missing(t, c.crewDir(id))

		t.Setenv("CREW_ID", id)
		for _, args := range [][]string{
			{"adopt", id},
			{"stream", "--status", "--crew", id},
			{"status", "worker:feat/x#s1-1", "working"},
		} {
			out, errOut, code := c.runAt(c.repo, args...)
			if code == 0 || out != "" || errOut != "crew: crew "+id+" is archived\n" {
				t.Errorf("%v: code %d stdout %q stderr %q", args, code, out, errOut)
			}
		}
		missing(t, c.crewDir(id))
		missing(t, c.store(id))
	})
	t.Run("refuses without the test root", func(t *testing.T) {
		c := newGcCLI(t, id)
		unsetenv(t, "CREW_GC_TEST_ROOT")
		_, errOut, code := c.runAt(c.outside, "gc")
		if code != 1 || !strings.HasPrefix(errOut, "crew gc: refusing") {
			t.Fatalf("gc: code %d stderr %q", code, errOut)
		}
		readText(t, c.store(id)+"/meta.json")
		missing(t, bus.ArchiveDir(c.state, id))
	})
	t.Run("help outside a repo", func(t *testing.T) {
		c := newGcCLI(t, id)
		out, _, code := c.runAt(c.outside, "gc", "--help")
		if code != 0 || !strings.HasPrefix(out, "usage: crew gc [--dry-run]") {
			t.Fatalf("gc --help: code %d stdout %q", code, out)
		}
	})
	t.Run("failing settings move nothing", func(t *testing.T) {
		c := newGcCLI(t, id)
		c.configStub("", 1)
		_, errOut, code := c.runAt(c.outside, "gc")
		if code != 1 || !strings.HasPrefix(errOut, "crew gc: settings: ") {
			t.Fatalf("gc: code %d stderr %q", code, errOut)
		}
		readText(t, c.store(id)+"/meta.json")
		missing(t, bus.ArchiveDir(c.state, id))
	})
	t.Run("a dispatch repo with no origin remote keeps the crew", func(t *testing.T) {
		c := newGcCLI(t, id)
		ts := time.Now().Add(-time.Hour).UnixMilli()
		common := filepath.Join(c.repo, ".git")
		rows := fmt.Sprintf(`{"ts":%d,"kind":"dispatch","crew_id":%q,"from":"dispatcher:%s","branch":"feat/x","repo":%q}`+"\n"+
			`{"ts":%d,"kind":"reap","branch":"feat/x"}`+"\n", ts, id, id, common, ts+1)
		if err := os.WriteFile(c.store(id)+"/events.jsonl", []byte(rows), 0o644); err != nil {
			t.Fatal(err)
		}
		out, errOut, code := c.runAt(c.outside, "gc")
		if code != 1 || out != "kept "+id+": sweep: "+c.repo+": no origin remote\n" {
			t.Fatalf("gc: code %d stdout %q stderr %q", code, out, errOut)
		}
		readText(t, c.store(id)+"/events.jsonl")
		missing(t, bus.ArchiveDir(c.state, id))
	})
	t.Run("dry run moves nothing", func(t *testing.T) {
		c := newGcCLI(t, id)
		out, _, code := c.runAt(c.outside, "gc", "--dry-run")
		if code != 0 || out != "would archive "+id+"\n" {
			t.Fatalf("gc --dry-run: code %d stdout %q", code, out)
		}
		readText(t, c.store(id)+"/meta.json")
	})
}
