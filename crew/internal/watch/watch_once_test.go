package watch

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/lock"
	"github.com/noamsto/dispatcher/crew/internal/protoreload"
)

func once(t *testing.T, p bus.Paths, o Options, req Request) (Outcome, string, string, int) {
	t.Helper()
	if o.CrewID == nil {
		o.CrewID = func() string { return "c1" }
	}
	var out, errB bytes.Buffer
	oc, rc := Once(req, p, &out, &errB, o)
	return oc, out.String(), errB.String(), rc
}

func TestOnceDeliversAndAdvancesCursor(t *testing.T) {
	p := fixture(t)
	row := status(1785951264000, "worker:feat/x#s1-1", "done", "", "")
	writeLog(t, p, row)

	oc, stdout, stderr, rc := once(t, p, Options{}, Request{})
	if oc != Delivered || rc != 0 || stderr != "" {
		t.Fatalf("outcome %v rc %d stderr %q", oc, rc, stderr)
	}
	if stdout != want(t, 1785951264000, row) {
		t.Errorf("stdout = %s", stdout)
	}
	if got := cursorOf(t, p, "c1"); got != "1785951264000" {
		t.Errorf("cursor = %q", got)
	}
	oc, stdout, _, _ = once(t, p, Options{}, Request{})
	if oc != Empty || stdout != "" {
		t.Errorf("second pass outcome %v stdout %q", oc, stdout)
	}
}

func TestOnceEmptyLeavesCursor(t *testing.T) {
	p := fixture(t)
	writeLog(t, p, status(5, "worker:feat/x#s1-1", "working", "", ""))

	oc, stdout, stderr, rc := once(t, p, Options{}, Request{})
	if oc != Empty || rc != 0 || stdout != "" || stderr != "" {
		t.Fatalf("outcome %v rc %d stdout %q stderr %q", oc, rc, stdout, stderr)
	}
	if got := cursorOf(t, p, "c1"); got != "<missing>" {
		t.Errorf("cursor = %q", got)
	}
}

func TestOnceWritesOffsetCursor(t *testing.T) {
	p := fixture(t)
	writeLog(t, p, status(5, "worker:feat/x#s1-1", "working", "", ""))
	offsetFile := filepath.Join(p.CrewDir("c1"), "offset-cursor")

	if oc, _, _, _ := once(t, p, Options{}, Request{}); oc != Empty {
		t.Fatalf("outcome %v, want Empty", oc)
	}
	if _, ok := bus.ReadOffsetCursor(offsetFile); ok {
		t.Error("an Empty pass wrote an offset cursor")
	}

	row := status(1785951264000, "worker:feat/x#s1-1", "done", "", "")
	writeLog(t, p, status(5, "worker:feat/x#s1-1", "working", "", ""), row)
	oc, stdout, _, _ := once(t, p, Options{}, Request{})
	if oc != Delivered {
		t.Fatalf("outcome %v, want Delivered", oc)
	}
	wantPos, err := bus.Position(p.Log)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := bus.ReadOffsetCursor(offsetFile)
	if !ok || got != wantPos || got.Gen == "" {
		t.Errorf("offset cursor = %+v, %v; want %+v", got, ok, wantPos)
	}
	if c := cursorOf(t, p, "c1"); c != "1785951264000" {
		t.Errorf("cursor = %q", c)
	}
	var batch struct{ Events []map[string]any }
	if err := json.Unmarshal([]byte(stdout), &batch); err != nil {
		t.Fatal(err)
	}
	for _, e := range batch.Events {
		if _, has := e["offset"]; has {
			t.Errorf("crew watch event carries offset: %v", e)
		}
	}
}

func TestOnceRepoLabel(t *testing.T) {
	p := fixture(t)
	writeLog(t, p, status(7, "worker:feat/x#s1-1", "done", "", ""))

	_, stdout, _, _ := once(t, p, Options{Repo: "alpha"}, Request{})
	var got map[string]any
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatal(err)
	}
	if got["repo"] != "alpha" {
		t.Errorf("repo = %v in %s", got["repo"], stdout)
	}
	if got := cursorOf(t, p, "c1"); got != "7" {
		t.Errorf("cursor = %q", got)
	}
}

func TestOnceLockHeldByForeignOwner(t *testing.T) {
	p := fixture(t)
	writeLog(t, p, status(7, "worker:feat/x#s1-1", "done", "", ""))
	wlock := filepath.Join(p.CrewDir("c1"), "watch.lock.d")
	if err := os.MkdirAll(p.CrewDir("c1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if !lock.Acquire(wlock, "someone-else") {
		t.Fatal("could not take lock")
	}

	oc, stdout, stderr, rc := once(t, p, Options{}, Request{})
	if oc != Locked || rc != 0 || stdout != "" || stderr != "" {
		t.Fatalf("outcome %v rc %d stdout %q stderr %q", oc, rc, stdout, stderr)
	}
	if got := cursorOf(t, p, "c1"); got != "<missing>" {
		t.Errorf("cursor = %q", got)
	}
}

func TestOnceFlushBeforeCursor(t *testing.T) {
	p := fixture(t)
	writeLog(t, p, status(9, "worker:feat/x#s1-1", "done", "", ""))
	var atFlush string
	o := Options{Flush: func() error {
		atFlush = cursorOf(t, p, "c1")
		return nil
	}}
	oc, _, _, _ := once(t, p, o, Request{})
	if oc != Delivered || atFlush != "<missing>" {
		t.Errorf("outcome %v cursor at flush %q", oc, atFlush)
	}
	if got := cursorOf(t, p, "c1"); got != "9" {
		t.Errorf("cursor = %q", got)
	}
}

func TestOnceRefusal(t *testing.T) {
	p := fixture(t)
	oc, _, stderr, rc := once(t, p, Options{}, Request{Timeout: "x"})
	if oc != Empty || rc != 1 || stderr == "" {
		t.Errorf("outcome %v rc %d stderr %q", oc, rc, stderr)
	}
	if Validate(Request{Timeout: "x"}, Options{}) == "" || Validate(Request{Crew: "c1"}, Options{}) != "" {
		t.Error("Validate disagrees with check")
	}
}

func TestOnceDeliversProtocolChange(t *testing.T) {
	p := fixture(t)
	writeLog(t, p, status(5, "worker:feat/x#s1-1", "working", "", ""))
	oldID, newID := strings.Repeat("a", 64), strings.Repeat("b", 64)
	if err := os.MkdirAll(p.CrewDir("c1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.CrewDir("c1"), "protocol"),
		[]byte(`{"id":"`+oldID+`","agent":"claude","super":false,"reload":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	entry := filepath.Join(t.TempDir(), "dispatcher")
	if err := os.WriteFile(entry, []byte("#!/bin/sh\n--protocol-id)\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	o := Options{Protocol: protoreload.Options{
		Entry: entry,
		Query: func(string, string, bool) (string, error) { return newID, nil },
	}}

	oc, stdout, stderr, rc := once(t, p, o, Request{})
	if oc != Delivered || rc != 0 || stderr != "" {
		t.Fatalf("outcome %v rc %d stderr %q", oc, rc, stderr)
	}
	var batch struct {
		Events []struct {
			From, Kind, Body string
		}
	}
	if err := json.Unmarshal([]byte(stdout), &batch); err != nil {
		t.Fatalf("stdout %q: %v", stdout, err)
	}
	if len(batch.Events) != 1 || batch.Events[0].From != "crew:protocol" || batch.Events[0].Kind != "msg" ||
		!strings.Contains(batch.Events[0].Body, `"now":"`+newID+`"`) {
		t.Errorf("events = %+v", batch.Events)
	}
	if oc, stdout, _, _ = once(t, p, o, Request{}); oc != Empty || stdout != "" {
		t.Errorf("second pass outcome %v stdout %q", oc, stdout)
	}
}
