package protoreload

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var (
	oldID   = strings.Repeat("a", 64)
	newID   = strings.Repeat("b", 64)
	thirdID = strings.Repeat("c", 64)
)

type fixture struct {
	t       *testing.T
	dir     string
	log     string
	targets map[string]string
	ids     map[string]string
	err     error
	queries int
	now     time.Time
	since   int64
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	f := &fixture{
		t: t, dir: dir, log: filepath.Join(dir, "events.jsonl"),
		targets: map[string]string{}, ids: map[string]string{},
		now: time.UnixMilli(1_000_000),
	}
	f.target("entry", "#!/bin/sh\n--protocol-id)\n")
	f.ids["entry"] = oldID
	f.record(`{"id":"` + oldID + `","agent":"claude","super":false,"entry":"x","reload":true}`)
	return f
}

// target makes entry resolve to a script file with the given content.
func (f *fixture) target(entry, content string) {
	f.t.Helper()
	path := filepath.Join(f.dir, "t-"+entry)
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		f.t.Fatal(err)
	}
	f.targets[entry] = path
}

func (f *fixture) record(text string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, "protocol"), []byte(text), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) check() bool {
	f.t.Helper()
	return Check(f.dir, f.log, "c1", f.since, Options{
		Entry: "entry",
		Now:   func() time.Time { return f.now },
		Resolve: func(e string) (string, error) {
			if p, ok := f.targets[e]; ok {
				return p, nil
			}
			return "", os.ErrNotExist
		},
		Query: func(e, agent string, super bool) (string, error) {
			f.queries++
			return f.ids[e], f.err
		},
	})
}

func (f *fixture) rows() []map[string]any {
	f.t.Helper()
	data, err := os.ReadFile(f.log)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		f.t.Fatal(err)
	}
	var rows []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			f.t.Fatal(err)
		}
		rows = append(rows, m)
	}
	return rows
}

func (f *fixture) seen() seen {
	return readSeen(filepath.Join(f.dir, "protocol.seen"))
}

func TestUnchangedQueriesOncePerTarget(t *testing.T) {
	f := newFixture(t)
	if f.check() || len(f.rows()) != 0 {
		t.Fatal("unchanged id posted")
	}
	if f.queries != 1 || f.seen().Target != f.targets["entry"] || f.seen().ID != oldID {
		t.Fatalf("queries %d seen %+v", f.queries, f.seen())
	}
	f.check()
	if f.queries != 1 {
		t.Errorf("same target queried again: %d", f.queries)
	}
}

func TestChangedPostsOneRow(t *testing.T) {
	f := newFixture(t)
	f.ids["entry"] = newID
	f.since = 2_000_000
	if !f.check() {
		t.Fatal("changed id did not post")
	}
	rows := f.rows()
	if len(rows) != 1 {
		t.Fatalf("rows = %v", rows)
	}
	r := rows[0]
	if r["from"] != "crew:protocol" || r["to"] != "dispatcher:c1" || r["kind"] != "msg" || r["crew_id"] != "c1" {
		t.Errorf("row = %v", r)
	}
	if r["ts"] != float64(2_000_001) {
		t.Errorf("ts = %v, want since+1", r["ts"])
	}
	want := `{"event":"protocol_changed","was":"` + oldID + `","now":"` + newID + `"}`
	if r["body"] != want {
		t.Errorf("body = %v", r["body"])
	}
}

func TestSameNewIDPostsOnce(t *testing.T) {
	f := newFixture(t)
	f.ids["entry"] = newID
	f.check()
	f.check()
	f.target("moved", "#!/bin/sh\n--protocol-id)\n")
	f.targets["entry"] = f.targets["moved"]
	if f.check() {
		t.Fatal("same id on a new target posted again")
	}
	if len(f.rows()) != 1 {
		t.Errorf("rows = %v", f.rows())
	}
	if f.queries != 2 {
		t.Errorf("queries = %d, want 2 (one per target)", f.queries)
	}
}

func TestNoReloadNeverQueries(t *testing.T) {
	f := newFixture(t)
	f.record(`{"id":"` + oldID + `","agent":"claude","reload":false,"why":"x"}`)
	f.ids["entry"] = newID
	if f.check() || f.queries != 0 || len(f.rows()) != 0 {
		t.Fatalf("queries %d rows %v", f.queries, f.rows())
	}
}

func TestBadRecordNoRow(t *testing.T) {
	f := newFixture(t)
	f.ids["entry"] = newID
	for _, rec := range []string{"not json", `{"id":"x","agent":"codex","reload":true}`} {
		f.record(rec)
		if f.check() {
			t.Errorf("record %q posted", rec)
		}
	}
	if err := os.Remove(filepath.Join(f.dir, "protocol")); err != nil {
		t.Fatal(err)
	}
	if f.check() || f.queries != 0 || len(f.rows()) != 0 {
		t.Errorf("queries %d rows %v", f.queries, f.rows())
	}
}

func TestQueryErrorRetriesAfterWindow(t *testing.T) {
	f := newFixture(t)
	f.err = errors.New("boom")
	if f.check() || len(f.rows()) != 0 {
		t.Fatal("failed query posted")
	}
	if s := f.seen(); s.Target != f.targets["entry"] || s.ID != "" || s.MS != 1_000_000 || s.Err != "boom" {
		t.Fatalf("seen = %+v", s)
	}
	f.check()
	if f.queries != 1 {
		t.Fatalf("re-queried within the window: %d", f.queries)
	}
	f.now = f.now.Add(301 * time.Second)
	f.err = nil
	f.ids["entry"] = newID
	if !f.check() || f.queries != 2 {
		t.Errorf("no retry after the window: queries %d", f.queries)
	}
}

func TestEntryWithoutMarkerNeverQueried(t *testing.T) {
	f := newFixture(t)
	f.target("entry", "#!/bin/sh\necho launching\n")
	f.ids["entry"] = newID
	if f.check() || f.queries != 0 || len(f.rows()) != 0 {
		t.Fatalf("queries %d rows %v", f.queries, f.rows())
	}
	if f.seen().Target != f.targets["entry"] {
		t.Errorf("seen = %+v", f.seen())
	}
}

func TestEmptyEntryNoCheck(t *testing.T) {
	f := newFixture(t)
	t.Setenv(entryEnv, "")
	if Check(f.dir, f.log, "c1", 0, Options{Query: func(string, string, bool) (string, error) {
		f.queries++
		return newID, nil
	}}) || f.queries != 0 {
		t.Fatal("check ran without an entry")
	}
}

func script(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dispatcher")
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDefaultQuery(t *testing.T) {
	// The script reports its argv and whether the protocol dir leaked in.
	body := `#!/bin/sh
case "$1" in
--protocol-id)
	[ -z "${DISPATCHER_PROTOCOL_DIR:-}" ] || exit 3
	[ "$*" = "--protocol-id --agent pi --super" ] || exit 4
	printf '%s\t/some/dir\n' ` + newID + `
	exit 0 ;;
esac
touch "$0.ran"
`
	t.Setenv(protocolDir, "/leaky")
	f := newFixture(t)
	entry := script(t, body)
	f.record(`{"id":"` + oldID + `","agent":"pi","super":true,"reload":true}`)
	if !Check(f.dir, f.log, "c1", 0, Options{Entry: entry}) {
		t.Fatalf("default query did not post; seen %+v", f.seen())
	}
	if rows := f.rows(); len(rows) != 1 || !strings.Contains(rows[0]["body"].(string), newID) {
		t.Errorf("rows = %v", rows)
	}
}

func TestDefaultQueryWithoutMarkerNotExecuted(t *testing.T) {
	f := newFixture(t)
	entry := script(t, "#!/bin/sh\ntouch \"$0.ran\"\n")
	if Check(f.dir, f.log, "c1", 0, Options{Entry: entry}) {
		t.Fatal("posted")
	}
	if _, err := os.Stat(entry + ".ran"); err == nil {
		t.Error("entry without the marker was executed")
	}
	if f.seen().ID != "" || f.seen().Target == "" {
		t.Errorf("seen = %+v", f.seen())
	}
}

func TestDefaultQueryMalformedOutput(t *testing.T) {
	f := newFixture(t)
	entry := script(t, "#!/bin/sh\ncase \"$1\" in\n--protocol-id) echo nothex ;;\nesac\n")
	if Check(f.dir, f.log, "c1", 0, Options{Entry: entry}) || len(f.rows()) != 0 {
		t.Fatal("malformed id posted")
	}
	if f.seen().ID != "" {
		t.Errorf("seen = %+v", f.seen())
	}
}

func TestNonHexRecordIDNeverQueries(t *testing.T) {
	f := newFixture(t)
	f.ids["entry"] = newID
	f.record(`{"id":"../../etc/passwd","agent":"claude","reload":true}`)
	if f.check() || f.queries != 0 || len(f.rows()) != 0 {
		t.Fatalf("queries %d rows %v", f.queries, f.rows())
	}
}

func TestUnwritableSeenNeverPosts(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	f := newFixture(t)
	f.log = filepath.Join(t.TempDir(), "events.jsonl")
	f.ids["entry"] = newID
	if err := os.Chmod(f.dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(f.dir, 0o700) })
	if f.check() || len(f.rows()) != 0 {
		t.Fatalf("posted without a durable seen: rows %v", f.rows())
	}
}

func TestSecondIdentityAfterHandOff(t *testing.T) {
	f := newFixture(t)
	f.ids["entry"] = newID
	if !f.check() {
		t.Fatal("first change did not post")
	}
	f.record(`{"id":"` + newID + `","agent":"claude","super":false,"reload":true}`)
	f.target("t2", "#!/bin/sh\n--protocol-id)\n")
	f.targets["entry"] = f.targets["t2"]
	f.ids["entry"] = thirdID
	if !f.check() {
		t.Fatal("second change did not post")
	}
	rows := f.rows()
	if len(rows) != 2 {
		t.Fatalf("rows = %v", rows)
	}
	want := `{"event":"protocol_changed","was":"` + newID + `","now":"` + thirdID + `"}`
	if rows[1]["body"] != want {
		t.Errorf("body = %v", rows[1]["body"])
	}
}

func TestAppendFailureRollsBackAndRetriesAfterWindow(t *testing.T) {
	f := newFixture(t)
	f.ids["entry"] = newID
	f.log = t.TempDir()
	if f.check() {
		t.Fatal("posted to a log that cannot be appended")
	}
	f.log = filepath.Join(t.TempDir(), "events.jsonl")
	if f.seen().Target != f.targets["entry"] || f.seen().ID != "" || len(f.rows()) != 0 {
		t.Fatalf("seen %+v rows %v", f.seen(), f.rows())
	}
	if !strings.HasPrefix(f.seen().Err, "append: ") {
		t.Errorf("rollback did not record the append error: %+v", f.seen())
	}
	f.now = f.now.Add(301 * time.Second)
	if !f.check() {
		t.Fatal("retry after the window did not post")
	}
	if rows := f.rows(); len(rows) != 1 {
		t.Fatalf("rows = %v", rows)
	}
}

// A kill between the pending write and the append leaves this record behind.
func TestKilledBeforeAppendPostsAfterWindow(t *testing.T) {
	f := newFixture(t)
	f.ids["entry"] = newID
	writeSeen(f.dir, filepath.Join(f.dir, "protocol.seen"),
		seen{Target: f.targets["entry"], ID: newID, Pending: true, MS: f.now.UnixMilli()})
	if f.check() || len(f.rows()) != 0 {
		t.Fatal("posted inside the pending window")
	}
	f.now = f.now.Add(301 * time.Second)
	if !f.check() {
		t.Fatal("pending entry past the window did not post")
	}
	if rows := f.rows(); len(rows) != 1 {
		t.Fatalf("rows = %v", rows)
	}
	if s := f.seen(); s.Pending || s.ID != newID {
		t.Errorf("seen = %+v", s)
	}
	if f.check() || len(f.rows()) != 1 {
		t.Error("posted again after the pending entry cleared")
	}
}
