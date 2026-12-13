package reply

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/lock"
	"github.com/noamsto/dispatcher/crew/internal/nudge"
	"github.com/noamsto/dispatcher/crew/internal/proc"
	"github.com/noamsto/dispatcher/crew/internal/proc/proctest"
	"github.com/noamsto/dispatcher/crew/internal/sender"
	"github.com/noamsto/dispatcher/crew/internal/sup"
	"github.com/noamsto/dispatcher/crew/internal/supctl"
	"github.com/noamsto/dispatcher/crew/internal/supctl/supctltest"
	"github.com/noamsto/dispatcher/crew/internal/testjson"
	"github.com/noamsto/dispatcher/crew/internal/tmux/tmuxtest"
)

// now is the fixed clock every case runs on: 2023-11-14T22:13:20.5Z, so the
// row's `ts` is the deterministic 1700000000500.
var now = time.Unix(1700000000, 500_000_000).UTC()

const (
	tsText = `1700000000500`
	// elidedMarker is bus's `_ELIDED`, spelled out so this fails if the marker
	// the port copies ever changes.
	elidedMarker = " …[elided]"
)

// tree is a bus without git: Run reads bus.Paths, so a temp dir stands in for
// the common dir.
type tree struct {
	paths bus.Paths
}

func setup(t *testing.T) *tree {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &tree{paths: bus.Paths{Common: dir, Dir: dir + "/crew", Log: dir + "/crew/events.jsonl"}}
}

// write seeds the bus; no rows means no log file at all, which is the arm's
// `[ -f "$log" ]` miss rather than an empty one.
func (tr *tree) write(t *testing.T, rows ...string) {
	t.Helper()
	if len(rows) == 0 {
		return
	}
	if err := os.MkdirAll(tr.paths.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tr.paths.Log, []byte(strings.Join(rows, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// rawLog is the log as bytes, before any parse: the appended row's own text.
func (tr *tree) rawLog(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(tr.paths.Log)
	if err != nil {
		t.Fatalf("no log written: %v", err)
	}
	return string(data)
}

// rows are the bus lines, newest last.
func (tr *tree) rows(t *testing.T) []string {
	t.Helper()
	lines := strings.Split(strings.TrimRight(tr.rawLog(t), "\n"), "\n")
	return lines
}

// crewDir registers a crew's dispatcher pid, the file the cross-crew lookup
// probes. An empty pid still creates the (empty) file.
func (tr *tree) crewDir(t *testing.T, id, pid string) {
	t.Helper()
	dir := tr.paths.CrewDir(id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir+"/pid", []byte(pid), 0o644); err != nil {
		t.Fatal(err)
	}
}

// run is one arm invocation. The crew defaults to c1 so the with-crew path reads
// like the arm's `CREW_ID=c1 crew reply …`; a case wanting the cross-crew path
// passes its own Options.
func (tr *tree) run(t *testing.T, o Options, to, body string) (string, int) {
	t.Helper()
	return tr.runReq(t, o, Request{To: to, Body: body})
}

func (tr *tree) runReq(t *testing.T, o Options, req Request) (string, int) {
	t.Helper()
	if o.CrewID == nil {
		o.CrewID = func() string { return "c1" }
	}
	if o.Clock.Now == nil {
		o.Clock.Now = func() time.Time { return now }
	}
	if o.Proc == nil {
		o.Proc = &proctest.Table{}
	}
	var errB bytes.Buffer
	code := Run(t.Context(), req, tr.paths, &errB, o)
	return errB.String(), code
}

func status(ts int64, crew, from, state string) string {
	return fmt.Sprintf(`{"ts":%d,"crew_id":"%s","kind":"status","from":%q,"body":{"state":%q}}`, ts, crew, from, state)
}

func dispatch(ts int64, crew, branch, session string) string {
	return fmt.Sprintf(`{"ts":%d,"crew_id":"%s","kind":"dispatch","branch":%q,"session":%q,"body":{}}`, ts, crew, branch, session)
}

// resume is dispatch-resume.sh's row: like a dispatch row, it opens a session.
func resume(ts int64, crew, branch, session string) string {
	return fmt.Sprintf(`{"ts":%d,"crew_id":"%s","kind":"resume","branch":%q,"session":%q,"worker_id":%q}`,
		ts, crew, branch, session, "worker:"+branch+"#"+session)
}

// watchdog is a session-less status row carrying the watchers' source, which
// `crew status` cannot write.
func watchdog(ts int64, crew, from, state, detail string) string {
	return fmt.Sprintf(`{"ts":%d,"crew_id":"%s","kind":"status","from":%q,"to":"dispatcher:%s","body":{"state":%q,"detail":%q,"source":"watchdog"}}`,
		ts, crew, from, crew, state, detail)
}

// row is the appended line with everything but the body spelled out.
func row(crew, to, body string) string {
	return fmt.Sprintf(`{"ts":%s,"crew_id":%q,"from":"dispatcher:%s","to":%q,"kind":"msg","body":%q}`, tsText, crew, crew, to, body)
}

// wantRow asserts the last bus line is value-equal to want (key order is
// engine-internal for a row whose body is plain text, #821).
func (tr *tree) wantRow(t *testing.T, want string) {
	t.Helper()
	rows := tr.rows(t)
	got := testjson.MustParse(t, rows[len(rows)-1])
	if gotJSON := testjson.Compact(got); gotJSON != testjson.Compact(testjson.MustParse(t, want)) {
		t.Fatalf("row\n got %s\nwant %s", gotJSON, testjson.Compact(testjson.MustParse(t, want)))
	}
}

func TestExplicitSessionIDAppendsArmOrderRow(t *testing.T) {
	tr := setup(t)
	tr.write(t, status(1785951000000, "c1", "worker:feat/x#s1-1", "done"))
	if _, code := tr.run(t, Options{}, "worker:feat/x#s1-1", "go"); code != 0 {
		t.Fatalf("code %d, want 0", code)
	}
	// Byte-exact once, to pin the construction order the arm's jq -c wrote, and
	// that `ts` is jq's `now*1000|floor` rather than the virtual clock's seconds.
	if got, want := strings.TrimSpace(tr.rows(t)[1]), row("c1", "worker:feat/x#s1-1", "go"); got != want {
		t.Fatalf("row\n got %s\nwant %s", got, want)
	}
}

func TestBranchResolvesToNewestSession(t *testing.T) {
	tr := setup(t)
	tr.write(t,
		status(1785951000000, "c1", "worker:feat/x#s1-1", "done"),
		status(1785951100000, "c1", "worker:feat/x#s2-2", "working"),
	)
	if _, code := tr.run(t, Options{}, "worker:feat/x", "go"); code != 0 {
		t.Fatalf("code %d, want 0", code)
	}
	tr.wantRow(t, row("c1", "worker:feat/x#s2-2", "go"))
}

// A session-less watchdog row after the live session joins it (#173); after a
// terminal one it stays a null session and the address is refused.
func TestSessionlessRowJoinsTheSessionBeforeIt(t *testing.T) {
	tr := setup(t)
	tr.write(t,
		status(1785951000000, "c1", "worker:feat/x#s1-1", "working"),
		watchdog(1785951100000, "c1", "worker:feat/x", "blocked", "prompt: interactive prompt in pane %186"),
	)
	if _, code := tr.run(t, Options{}, "worker:feat/x", "ship it"); code != 0 {
		t.Fatalf("code %d, want 0", code)
	}
	tr.wantRow(t, row("c1", "worker:feat/x#s1-1", "ship it"))
}

// A session-less watchdog row joins the session the resume row opened, so a
// branch-only reply reaches the resumed worker (#173's resume shape).
func TestSessionlessRowAfterAResumeRowReachesTheResumedSession(t *testing.T) {
	tr := setup(t)
	tr.write(t,
		dispatch(1785951000000, "c1", "feat/x", "s1-1"),
		status(1785951100000, "c1", "worker:feat/x#s1-1", "working"),
		resume(1785951200000, "c1", "feat/x", "s2-2"),
		watchdog(1785951300000, "c1", "worker:feat/x", "blocked", "prompt: interactive prompt in pane %9"),
	)
	if _, code := tr.run(t, Options{}, "worker:feat/x", "resume-directive"); code != 0 {
		t.Fatalf("code %d, want 0", code)
	}
	tr.wantRow(t, row("c1", "worker:feat/x#s2-2", "resume-directive"))
}

func TestRefusals(t *testing.T) {
	cases := []struct {
		name, branch, line string
		rows               []string
	}{
		{
			name:   "newest terminal",
			branch: "feat/x",
			rows:   []string{status(1785951000000, "c1", "worker:feat/x#s1-1", "done")},
			line:   "crew: newest session on feat/x is done — a stopped session never reads its inbox; re-dispatch with the context baked in",
		},
		{
			// The reaper's own row: `reaped` is terminal.
			name:   "newest reaped",
			branch: "feat/x",
			rows:   []string{`{"ts":1785951000000,"crew_id":"c1","from":"worker:feat/x#s1-1","to":"dispatcher:c1","kind":"status","body":{"state":"reaped","detail":"PR #8 MERGED","source":"reap"}}`},
			line:   "crew: newest session on feat/x is reaped — a stopped session never reads its inbox; re-dispatch with the context baked in",
		},
		{
			name:   "no session on branch",
			branch: "feat/nope",
			rows:   []string{status(1785951000000, "c1", "worker:feat/y#s1-1", "working")},
			line:   "crew: no session on feat/nope — dispatch a worker before replying to one",
		},
		{
			name:   "null session id",
			branch: "feat/x",
			rows:   []string{status(1785951000000, "c1", "worker:feat/x", "working")},
			line:   "crew: feat/x has no session id on the bus — a branch-only address can never reach a live worker's inbox; re-dispatch",
		},
		{
			// The heartbeat joins no session (its predecessor is terminal), so the
			// newest entry is the null-session one rather than the finished one.
			name:   "session-less heartbeat after a finished session",
			branch: "feat/x",
			rows: []string{
				status(1785951000000, "c1", "worker:feat/x#s1-1", "done"),
				status(1785951100000, "c1", "worker:feat/x", "working"),
			},
			line: "crew: feat/x has no session id on the bus — a branch-only address can never reach a live worker's inbox; re-dispatch",
		},
		{
			// Ties break the other way: in the same millisecond the finished
			// session is still the newest entry, so the refusal names its state.
			name:   "session-less row in the same millisecond as a finished session",
			branch: "feat/x",
			rows: []string{
				status(1785951000000, "c1", "worker:feat/x#s1-1", "done"),
				status(1785951000000, "c1", "worker:feat/x", "working"),
			},
			line: "crew: newest session on feat/x is done — a stopped session never reads its inbox; re-dispatch with the context baked in",
		},
		{
			// A watchdog `failed` while the session is still live joins it, and the
			// joined state is what the terminal check reads.
			name:   "session-less failed after a live session",
			branch: "feat/x",
			rows: []string{
				status(1785951000000, "c1", "worker:feat/x#s1-1", "working"),
				status(1785951100000, "c1", "worker:feat/x", "failed"),
			},
			line: "crew: newest session on feat/x is failed — a stopped session never reads its inbox; re-dispatch with the context baked in",
		},
		{
			// `.state` is read straight off the bus, and `jq -r` prints a non-string
			// value rather than bare: a hand-written row carrying an array prints
			// the array, in jq's pretty form, not a misleading `null`.
			name:   "state is not a string",
			branch: "feat/x",
			rows: []string{
				`{"ts":1785951000000,"crew_id":"c1","kind":"status","from":"worker:feat/x#s1-1","body":{"state":["done"]}}`,
			},
			line: "crew: newest session on feat/x is [\n  \"done\"\n] — a stopped session never reads its inbox; re-dispatch with the context baked in",
		},
		{
			name:   "no log at all",
			branch: "feat/x",
			rows:   nil,
			line:   "crew: no session on feat/x — dispatch a worker before replying to one",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fx := setup(t)
			fx.write(t, c.rows...)
			errs, code := fx.run(t, Options{}, "worker:"+c.branch, "go")
			if code != 1 {
				t.Fatalf("code %d, want 1 (%s)", code, errs)
			}
			if errs != c.line+"\n" {
				t.Fatalf("stderr\n got %q\nwant %q", errs, c.line+"\n")
			}
			if c.rows != nil {
				if got := len(fx.rows(t)); got != len(c.rows) {
					t.Fatalf("%d rows, want the bus untouched at %d", got, len(c.rows))
				}
			}
		})
	}
}

// A branch whose only row is a dispatch has a session id but no state: the arm
// resolves it (state null, terminal false) and addresses it.
func TestDispatchOnlySessionResolves(t *testing.T) {
	tr := setup(t)
	tr.write(t, dispatch(1785951000000, "c1", "feat/x", "s4-4"))
	if _, code := tr.run(t, Options{}, "worker:feat/x", "go"); code != 0 {
		t.Fatalf("code %d, want 0", code)
	}
	tr.wantRow(t, row("c1", "worker:feat/x#s4-4", "go"))
}

func TestCorruptLogIsJqFailure(t *testing.T) {
	tr := setup(t)
	tr.write(t, `{"ts":1785951000000,"crew_id":"c1","kind":"status","from":"worker:feat/x#s1-1","body":{"state":"working"}`)
	errs, code := tr.run(t, Options{}, "worker:feat/x", "go")
	if code != 5 {
		t.Fatalf("code %d, want 5 (%s)", code, errs)
	}
	if !strings.HasPrefix(errs, "crew: reply: "+tr.paths.Log+": ") || strings.Count(errs, "\n") != 1 {
		t.Fatalf("stderr %q, want one crew: reply: <log>: line", errs)
	}
}

// A log that exists but will not open is jq's exit 2, not a missing one's.
func TestUnreadableLogIsExitTwo(t *testing.T) {
	tr := setup(t)
	tr.write(t, status(1785951000000, "c1", "worker:feat/x#s1-1", "working"))
	if err := os.Chmod(tr.paths.Log, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(tr.paths.Log, 0o644) })
	errs, code := tr.run(t, Options{}, "worker:feat/x", "go")
	if code != 2 {
		t.Fatalf("code %d, want 2 (%s)", code, errs)
	}
	if !strings.HasPrefix(errs, "crew: reply: "+tr.paths.Log+": ") {
		t.Fatalf("stderr %q, want one crew: reply: <log>: line", errs)
	}
}

func TestCrossCrewLookup(t *testing.T) {
	// A registered pid that is dead is a crashed crew; no pid file at all is
	// unknown, not dead, so it never narrows the lookup (#327).
	cases := []struct {
		name   string
		rows   []string
		crews  map[string]string
		live   map[int]bool
		want   string
		refuse string
	}{
		{
			name:  "single live crew resolves",
			rows:  []string{status(1785951000000, "c-a", "worker:feat/x#s1-1", "working")},
			crews: map[string]string{"c-a": "4321"},
			live:  map[int]bool{4321: true},
			want:  row("c-a", "worker:feat/x#s1-1", "go"),
		},
		{
			name:  "no pid file is unknown, not dead",
			rows:  []string{status(1785951000000, "c-none", "worker:feat/x#s1-1", "working")},
			crews: map[string]string{"c-none": ""},
			want:  row("c-none", "worker:feat/x#s1-1", "go"),
		},
		{
			name: "dead crew dropped beside a live one",
			rows: []string{
				status(1785951000000, "c-a", "worker:feat/x#s1-1", "working"),
				status(1785951100000, "c-b", "worker:feat/x#s2-2", "working"),
			},
			crews: map[string]string{"c-a": "4321", "c-b": "4322"},
			live:  map[int]bool{4322: true},
			want:  row("c-b", "worker:feat/x#s2-2", "go"),
		},
		{
			// One candidate is never dropped for being dead: with nothing to
			// prefer it still delivers, exactly as before #327.
			name:  "the only crew, dead, still delivers",
			rows:  []string{status(1785951000000, "c-a", "worker:feat/x#s1-1", "working")},
			crews: map[string]string{"c-a": "0"},
			want:  row("c-a", "worker:feat/x#s1-1", "go"),
		},
		{
			name: "every crew dead refuses naming both",
			rows: []string{
				status(1785951000000, "c-a", "worker:feat/x#s1-1", "working"),
				status(1785951100000, "c-b", "worker:feat/x#s2-2", "working"),
			},
			crews:  map[string]string{"c-a": "4321", "c-b": "4322"},
			refuse: "has live sessions in crews: c-a, c-b",
		},
		{
			// No pid file is unknown liveness, not dead, so both crews stay
			// candidates and the refusal names them.
			name: "no pid registered in either crew refuses naming both",
			rows: []string{
				status(1785951000000, "c1", "worker:feat/x#s1-1", "working"),
				status(1785951100000, "c2", "worker:feat/x#s2-2", "working"),
			},
			refuse: "has live sessions in crews: c1, c2 — pass --crew <id>",
		},
		{
			// A terminal newest is no candidate, so a crew whose only session
			// finished is named in the refusal, never picked (#302).
			name:   "only a terminal session in any crew",
			rows:   []string{status(1785951000000, "c1", "worker:feat/x#s1-1", "done")},
			refuse: "CREW_ID not set and no live session on feat/x in any crew",
		},
		{
			name:   "no crew has a live session",
			rows:   []string{status(1785951000000, "c-a", "worker:feat/x#s1-1", "failed")},
			crews:  map[string]string{"c-a": "4321"},
			live:   map[int]bool{4321: true},
			refuse: "no live session on feat/x in any crew",
		},
		{
			name:   "no crew has a session at all",
			rows:   []string{status(1785951000000, "c-a", "worker:feat/y#s1-1", "working")},
			crews:  map[string]string{"c-a": "4321"},
			live:   map[int]bool{4321: true},
			refuse: "no live session on feat/x in any crew",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fx := setup(t)
			fx.write(t, c.rows...)
			for id, pid := range c.crews {
				fx.crewDir(t, id, pid)
			}
			errs, code := fx.run(t, Options{CrewID: func() string { return "" }, Proc: proctest.New(c.live, nil)}, "worker:feat/x", "go")
			if c.refuse != "" {
				if code != 1 || !strings.Contains(errs, c.refuse) {
					t.Fatalf("code %d stderr %q, want 1 naming %q", code, errs, c.refuse)
				}
				if got := len(fx.rows(t)); got != len(c.rows) {
					t.Fatalf("%d rows, want the bus untouched at %d", got, len(c.rows))
				}
				return
			}
			if code != 0 {
				t.Fatalf("code %d, want 0 (%s)", code, errs)
			}
			fx.wantRow(t, c.want)
		})
	}
}

func TestTwoLiveCrewsRefuseNamingBoth(t *testing.T) {
	tr := setup(t)
	tr.crewDir(t, "c-a", "4321")
	tr.crewDir(t, "c-b", "4322")
	tr.write(t,
		status(1785951000000, "c-a", "worker:feat/x#s1-1", "working"),
		status(1785951100000, "c-b", "worker:feat/x#s2-2", "blocked"),
	)
	errs, code := tr.run(t, Options{CrewID: func() string { return "" }, Proc: proctest.New(map[int]bool{4321: true, 4322: true}, nil)}, "worker:feat/x", "go")
	if code != 1 {
		t.Fatalf("code %d, want 1 (%s)", code, errs)
	}
	if want := "crew: CREW_ID not set and feat/x has live sessions in crews: c-a, c-b — pass --crew <id>\n"; errs != want {
		t.Fatalf("stderr\n got %q\nwant %q", errs, want)
	}
	if got := len(tr.rows(t)); got != 2 {
		t.Fatalf("%d rows, want the bus untouched at 2", got)
	}
}

func TestNoLiveSessionInAnyCrew(t *testing.T) {
	tr := setup(t)
	tr.crewDir(t, "c-a", "4321")
	tr.write(t, status(1785951000000, "c-a", "worker:feat/x#s1-1", "failed"))
	errs, code := tr.run(t, Options{CrewID: func() string { return "" }, Proc: proctest.New(map[int]bool{4321: true}, nil)}, "worker:feat/x", "go")
	if code != 1 {
		t.Fatalf("code %d, want 1 (%s)", code, errs)
	}
	want := "crew: CREW_ID not set and no live session on feat/x in any crew — pass --crew <id> (or dispatch a worker before replying to one)\n"
	if errs != want {
		t.Fatalf("stderr\n got %q\nwant %q", errs, want)
	}
}

// With no crew anywhere and a target that needs no resolution, the append still
// needs a crew to post as — and refuses without one.
func TestNoCrewAtAll(t *testing.T) {
	tr := setup(t)
	errs, code := tr.run(t, Options{CrewID: func() string { return "" }}, "role:feat/x:reviewer", "go")
	if code != 1 {
		t.Fatalf("code %d, want 1 (%s)", code, errs)
	}
	if want := "crew: CREW_ID not set and no WORKER_TASK.md crew_id — pass --crew <id>\n"; errs != want {
		t.Fatalf("stderr\n got %q\nwant %q", errs, want)
	}
}

func TestRequestTargets(t *testing.T) {
	cases := []struct {
		name string
		req  Request
		want string
	}{
		{name: "an explicit crew", req: Request{Crew: "c2", To: "role:a", Body: "go"}, want: row("c2", "role:a", "go")},
		{name: "a non-worker target is untouched", req: Request{To: "metrics:c1", Body: "{}"}, want: row("c1", "metrics:c1", "{}")},
		{name: "a branch with a # is branch-only", req: Request{To: "worker:feat/12-a#b", Body: "go"}, want: row("c1", "worker:feat/12-a#b#s9-9", "go")},
		{name: "a missing body is the empty string", req: Request{To: "role:a"}, want: row("c1", "role:a", "")},
		{name: "an empty request", req: Request{}, want: row("c1", "", "")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fx := setup(t)
			fx.write(t,
				status(1785951000000, "c1", "worker:feat/12-a#b#s9-9", "working"),
				status(1785951100000, "c1", "worker:feat/x#s1-1", "working"),
			)
			errs, code := fx.runReq(t, Options{}, c.req)
			if code != 0 {
				t.Fatalf("code %d, want 0 (%s)", code, errs)
			}
			fx.wantRow(t, c.want)
		})
	}
}

// A body past the cap is elided the way _fit_line does: the encoded line fits
// LineMax and the body ends with the marker.
func TestOversizedBodyIsElided(t *testing.T) {
	tr := setup(t)
	body := strings.Repeat("x", 6000)
	if _, code := tr.run(t, Options{}, "role:a", body); code != 0 {
		t.Fatalf("code %d, want 0", code)
	}
	lines := strings.Split(strings.TrimRight(tr.rawLog(t), "\n"), "\n")
	line := lines[len(lines)-1]
	if len(line) > bus.LineMax {
		t.Fatalf("line is %d bytes, over _LINE_MAX", len(line))
	}
	if !strings.HasSuffix(line, elidedMarker+`"}`) {
		t.Fatalf("line %q does not end with the elided marker", line[len(line)-40:])
	}
}

// The append is the point of the command, so a bus dir that does not exist yet
// is created rather than failing the write.
func TestCreatesBusDir(t *testing.T) {
	tr := setup(t)
	if _, code := tr.run(t, Options{}, "role:a", "go"); code != 0 {
		t.Fatalf("code %d, want 0", code)
	}
	if _, err := os.Stat(tr.paths.Log); err != nil {
		t.Fatalf("no row written: %v", err)
	}
}

func envProbes(k, v string) sender.Probes {
	return sender.Probes{Getenv: func(name string) string {
		if name == k {
			return v
		}
		return ""
	}}
}

// panesProbes is a caller under a pane (pid 200) whose window carries the
// given stamps.
func panesProbes(line string) sender.Probes {
	return sender.Probes{
		Tmux: &tmuxtest.Fake{Out: map[string]string{"list-panes": line}},
		Proc: proctest.New(nil, map[int]int{os.Getpid(): 200, 200: 1}),
	}
}

func TestWorkerAndRoleSessionsCannotPostAsDispatcher(t *testing.T) {
	for name, p := range map[string]sender.Probes{
		"worker env":   envProbes("CREW_WORKER_ID", "worker:feat/x#s1-1"),
		"role env":     envProbes("CREW_ROLE_ID", "role:feat/x:reviewer"),
		"overseer env": envProbes("CREW_OVERSEER", "h1"),
		"stamped role": panesProbes("200\x1ffeat/x\x1freviewer\x1fc1\x1f@1\x1f%1\n"),
	} {
		t.Run(name, func(t *testing.T) {
			tr := setup(t)
			errs, code := tr.run(t, Options{Sender: p}, "worker:feat/x#s1-1", "go")
			reason := sender.Check(t.Context(), "dispatcher:c1", "c1", p)
			if reason == "" {
				t.Fatal("fixture does not trip the sender check")
			}
			if want := "crew: reply: refusing sender 'dispatcher:c1' — " + reason + "\n"; code != 1 || errs != want {
				t.Fatalf("code %d, stderr %q, want 1, %q", code, errs, want)
			}
			if _, err := os.Stat(tr.paths.Log); !os.IsNotExist(err) {
				t.Fatalf("log written on a refused sender: %v", err)
			}
		})
	}
}

func TestUnstampedAnchorMayReply(t *testing.T) {
	tr := setup(t)
	if errs, code := tr.run(t, Options{Sender: panesProbes("200\x1f\x1f\x1f\x1f@1\x1f%1\n")}, "worker:feat/x#s1-1", "go"); code != 0 {
		t.Fatalf("code %d: %s", code, errs)
	}
	tr.wantRow(t, row("c1", "worker:feat/x#s1-1", "go"))
}

// remoteDispatch is a dispatch row of crew c1 that put the branch on host.
func remoteDispatch(ts int64, branch, host string) string {
	return fmt.Sprintf(`{"ts":%d,"crew_id":"c1","kind":"dispatch","branch":%q,"host":%q,"remote":true}`, ts, branch, host)
}

type remoteCall struct {
	host, crew string
	argv       []string
}

// recorder is a Remote that records each call and answers rc.
func recorder(calls *[]remoteCall, rc int) func(string, string, []string, bool) int {
	return func(host, crew string, argv []string, _ bool) int {
		*calls = append(*calls, remoteCall{host, crew, argv})
		return rc
	}
}

func TestReplyRoutesToTheWorkersHost(t *testing.T) {
	for _, to := range []string{"worker:feat/far", "worker:feat/far#s1-2"} {
		t.Run(to, func(t *testing.T) {
			tr := setup(t)
			tr.write(t, dispatch(1, "c1", "feat/near", "s1-1"), remoteDispatch(2, "feat/far", "mini"))
			before := tr.rawLog(t)
			var calls []remoteCall
			errs, code := tr.run(t, Options{Remote: recorder(&calls, 7)}, to, "go on")
			if code != 7 || errs != "" {
				t.Fatalf("code %d stderr %q, want the remote's 7 and nothing", code, errs)
			}
			want := []remoteCall{{"mini", "c1", []string{"crew", "reply", "--crew", "c1", "--", to, "go on"}}}
			if !reflect.DeepEqual(calls, want) {
				t.Fatalf("remote calls = %v, want %v", calls, want)
			}
			if got := tr.rawLog(t); got != before {
				t.Fatalf("a routed reply wrote a local row: %q", got[len(before):])
			}
		})
	}
}

// The newest dispatch row's crew_layout decides whether the host is asked in
// crew scope; a layout-1 row keeps today's repo-scope call.
func TestReplyRoutesAsCrewScopeByLayout(t *testing.T) {
	for _, tc := range []struct {
		name    string
		row     string
		noNudge bool
		scope   bool
	}{
		{"layout 2", `{"ts":2,"crew_id":"c1","kind":"dispatch","branch":"feat/far","host":"mini","remote":true,"crew_layout":2}`, false, true},
		{"layout 2 no-nudge", `{"ts":2,"crew_id":"c1","kind":"dispatch","branch":"feat/far","host":"mini","remote":true,"crew_layout":2}`, true, true},
		{"no layout", remoteDispatch(2, "feat/far", "mini"), false, false},
		{"layout 1", `{"ts":2,"crew_id":"c1","kind":"dispatch","branch":"feat/far","host":"mini","remote":true,"crew_layout":1}`, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := setup(t)
			tr.write(t, tc.row)
			var scope []bool
			var calls []remoteCall
			rec := recorder(&calls, 0)
			o := Options{Remote: func(host, crew string, argv []string, crewScope bool) int {
				scope = append(scope, crewScope)
				return rec(host, crew, argv, crewScope)
			}}
			errs, code := tr.runReq(t, o, Request{Crew: "c1", To: "worker:feat/far", Body: "go", NoNudge: tc.noNudge})
			if code != 0 {
				t.Fatalf("code %d: %s", code, errs)
			}
			argv := []string{"crew", "reply", "--crew", "c1"}
			if tc.noNudge {
				argv = append(argv, "--no-nudge")
			}
			argv = append(argv, "--", "worker:feat/far", "go")
			want := []remoteCall{{"mini", "c1", argv}}
			if !reflect.DeepEqual(calls, want) || !reflect.DeepEqual(scope, []bool{tc.scope}) {
				t.Fatalf("remote calls = %v scope %v, want %v scope %v", calls, scope, want, tc.scope)
			}
		})
	}
}

func TestCrewlessReplyRoutesAsCrewScopeByLayout(t *testing.T) {
	tr := setup(t)
	tr.write(t, `{"ts":2,"crew_id":"c1","kind":"dispatch","branch":"feat/far","host":"mini","remote":true,"crew_layout":2}`)
	var scope []bool
	o := Options{CrewID: func() string { return "" }, Remote: func(_, _ string, _ []string, crewScope bool) int {
		scope = append(scope, crewScope)
		return 0
	}}
	if errs, code := tr.run(t, o, "worker:feat/far", "x"); code != 0 {
		t.Fatalf("code %d: %s", code, errs)
	}
	if !reflect.DeepEqual(scope, []bool{true}) {
		t.Fatalf("crew scope = %v, want [true]", scope)
	}
}

func TestReplyToALocalWorkerIsNotRouted(t *testing.T) {
	for name, rows := range map[string][]string{
		"local worker":          {dispatch(1, "c1", "feat/near", "s1-1")},
		"newest dispatch local": {remoteDispatch(1, "feat/near", "mini"), dispatch(2, "c1", "feat/near", "s2-2")},
		"remote in another crew": {`{"ts":1,"crew_id":"c9","kind":"dispatch","branch":"feat/near","host":"mini","remote":true}`,
			dispatch(2, "c1", "feat/near", "s1-1")},
	} {
		t.Run(name, func(t *testing.T) {
			tr := setup(t)
			tr.write(t, append(rows, status(3, "c1", "worker:feat/near#s1-1", "working"))...)
			o := Options{Remote: func(string, string, []string, bool) int { t.Fatal("a local worker's reply reached Remote"); return 0 }}
			if errs, code := tr.run(t, o, "worker:feat/near#s1-1", "go"); code != 0 {
				t.Fatalf("code %d: %s", code, errs)
			}
			tr.wantRow(t, row("c1", "worker:feat/near#s1-1", "go"))
		})
	}
}

func TestRefusedSenderNeverReachesRemote(t *testing.T) {
	tr := setup(t)
	tr.write(t, remoteDispatch(1, "feat/far", "mini"))
	before := tr.rawLog(t)
	p := envProbes("CREW_WORKER_ID", "worker:feat/x#s1-1")
	errs, code := tr.run(t, Options{
		Sender: p,
		Remote: func(string, string, []string, bool) int { t.Fatal("a refused sender reached Remote"); return 0 },
	}, "worker:feat/far", "go")
	if want := "crew: reply: refusing sender 'dispatcher:c1' — " + sender.Check(t.Context(), "dispatcher:c1", "c1", p) + "\n"; code != 1 || errs != want {
		t.Fatalf("code %d, stderr %q, want 1, %q", code, errs, want)
	}
	if got := tr.rawLog(t); got != before {
		t.Fatalf("log changed on a refused sender")
	}
}

// A body is data on the remote too: one that starts with a dash is never read
// there as a flag.
func TestRoutedReplyEndsFlagsBeforeTheBody(t *testing.T) {
	for _, body := range []string{"- fix it", "--crew=zz"} {
		t.Run(body, func(t *testing.T) {
			tr := setup(t)
			tr.write(t, remoteDispatch(1, "feat/far", "mini"))
			var calls []remoteCall
			if errs, code := tr.run(t, Options{Remote: recorder(&calls, 0)}, "worker:feat/far", body); code != 0 {
				t.Fatalf("code %d: %s", code, errs)
			}
			want := []remoteCall{{"mini", "c1", []string{"crew", "reply", "--crew", "c1", "--", "worker:feat/far", body}}}
			if !reflect.DeepEqual(calls, want) {
				t.Fatalf("remote calls = %v, want %v", calls, want)
			}
		})
	}
}

// With no crew named, a remote worker is still routed: the crew is the one its
// dispatch row names, and nothing lands on the local bus, where the mirrored
// dispatch row would read as a live session nobody reads.
func TestCrewlessReplyRoutesOnTheDispatchRowsCrew(t *testing.T) {
	for _, to := range []string{"worker:feat/far", "worker:feat/far#s1-2"} {
		t.Run(to, func(t *testing.T) {
			tr := setup(t)
			tr.write(t, remoteDispatch(1, "feat/far", "mini"))
			before := tr.rawLog(t)
			var calls []remoteCall
			errs, code := tr.run(t, Options{CrewID: func() string { return "" }, Remote: recorder(&calls, 0)}, to, "x")
			if code != 0 || errs != "" {
				t.Fatalf("code %d stderr %q", code, errs)
			}
			want := []remoteCall{{"mini", "c1", []string{"crew", "reply", "--crew", "c1", "--", to, "x"}}}
			if !reflect.DeepEqual(calls, want) {
				t.Fatalf("remote calls = %v, want %v", calls, want)
			}
			if got := tr.rawLog(t); got != before {
				t.Fatalf("a routed reply wrote a local row: %q", got[len(before):])
			}
		})
	}
}

// A branch dispatched in several crews, one of them remote, names no single
// crew to route as: the reply is refused rather than guessed.
func TestCrewlessReplyRefusesAmbiguousCrews(t *testing.T) {
	tr := setup(t)
	tr.write(t, dispatch(1, "c0", "feat/far", "s1-1"), remoteDispatch(2, "feat/far", "mini"))
	before := tr.rawLog(t)
	errs, code := tr.run(t, Options{
		CrewID: func() string { return "" },
		Remote: func(string, string, []string, bool) int { t.Fatal("an ambiguous reply reached Remote"); return 0 },
	}, "worker:feat/far", "x")
	if want := "crew: reply: CREW_ID not set and feat/far is dispatched in crews c0, c1, one of them on a remote host — pass --crew <id>\n"; code != 1 || errs != want {
		t.Fatalf("code %d stderr %q, want 1 and %q", code, errs, want)
	}
	if got := tr.rawLog(t); got != before {
		t.Fatal("an ambiguous reply wrote a row")
	}
}

// A branch named like a session id (no '#') is a branch: the reply resolves it
// on the local bus.
func TestReplyToASessionShapedBranch(t *testing.T) {
	tr := setup(t)
	tr.write(t, dispatch(1, "c1", "feat/near", "s1-1"))
	want, wantCode := tr.run(t, Options{}, "worker:s1-2", "hi")
	errs, code := tr.run(t, Options{Remote: func(string, string, []string, bool) int { t.Fatal("routed"); return 0 }}, "worker:s1-2", "hi")
	if code != wantCode || errs != want {
		t.Fatalf("code %d stderr %q, want %d and %q", code, errs, wantCode, want)
	}
	if want := "crew: no session on s1-2 — dispatch a worker before replying to one\n"; errs != want {
		t.Fatalf("stderr %q, want %q", errs, want)
	}
}

func TestInvalidOwnCrewID(t *testing.T) {
	tr := setup(t)
	errs, code := tr.runReq(t, Options{}, Request{Crew: "bad id", To: "role:a", Body: "go"})
	if code != 1 {
		t.Fatalf("code %d, want 1 (%s)", code, errs)
	}
	if want := "crew: reply: invalid crew id bad id\n"; errs != want {
		t.Fatalf("stderr\n got %q\nwant %q", errs, want)
	}
	if _, err := os.Stat(tr.paths.Dir); err == nil {
		t.Error("bus dir created for a refused crew id")
	}
}

// A crew_id the log carries but ValidCrewID refuses (a worker can plant one)
// is still a candidate: it only loses the pid read.
func TestMalformedLogCrewIDStaysACandidate(t *testing.T) {
	tr := setup(t)
	tr.crewDir(t, "c-a", "4321")
	tr.write(t,
		status(1785951000000, "c-a", "worker:feat/x#s1-1", "working"),
		status(1785951100000, "bad id", "worker:feat/x#s2-2", "working"),
	)
	errs, code := tr.run(t, Options{CrewID: func() string { return "" }, Proc: proctest.New(map[int]bool{4321: true}, nil)}, "worker:feat/x", "go")
	if code != 1 {
		t.Fatalf("code %d, want 1 (%s)", code, errs)
	}
	if want := "crew: CREW_ID not set and feat/x has live sessions in crews: bad id, c-a — pass --crew <id>\n"; errs != want {
		t.Fatalf("stderr\n got %q\nwant %q", errs, want)
	}
}

// Only the chosen crew is posted as, so a malformed one that wins is refused
// rather than given a crew directory.
func TestMalformedLogCrewIDChosenIsRefused(t *testing.T) {
	tr := setup(t)
	tr.write(t, status(1785951100000, "bad id", "worker:feat/x#s2-2", "working"))
	errs, code := tr.run(t, Options{CrewID: func() string { return "" }}, "worker:feat/x", "go")
	if code != 1 {
		t.Fatalf("code %d, want 1 (%s)", code, errs)
	}
	if want := "crew: reply: invalid crew id bad id\n"; errs != want {
		t.Fatalf("stderr\n got %q\nwant %q", errs, want)
	}
	if got := len(tr.rows(t)); got != 1 {
		t.Fatalf("%d rows, want the bus untouched at 1", got)
	}
}

// engineDispatch is a dispatch row the engine lookup can read: the existing
// dispatch() helper carries neither worker_id nor engine, which nudge.EngineOf
// needs to name the lead the reply resolved to.
func engineDispatch(ts int64, crew, branch, session, engine string) string {
	return fmt.Sprintf(`{"ts":%d,"crew_id":%q,"kind":"dispatch","branch":%q,"session":%q,"worker_id":%q,"engine":%q,"body":{}}`,
		ts, crew, branch, session, "worker:"+branch+"#"+session, engine)
}

// claudeWorker is the bus shape the auto-nudge reads: a dispatch row recording
// the engine and the worker id, then the live status row the branch resolves to.
func claudeWorker(t *testing.T, tr *tree) {
	t.Helper()
	tr.write(t,
		engineDispatch(1785950000000, "c1", "feat/x", "s1-1", "claude"),
		status(1785951000000, "c1", "worker:feat/x#s1-1", "working"),
	)
}

// nudgeCall is one Options.Nudge start: the argv it was handed and the log it
// was told to write.
type nudgeCall struct {
	argv    []string
	logPath string
}

// nudgeRecorder is a Nudge that records each start and answers err, so a test
// can assert both what reply asked for and that reply does not wait on it.
func nudgeRecorder(calls *[]nudgeCall, err error) func([]string, string) error {
	return func(argv []string, logPath string) error {
		*calls = append(*calls, nudgeCall{argv, logPath})
		return err
	}
}

// A reply to a live local claude lead backgrounds exactly one wait and returns
// as soon as the starter does, naming the branch and the log it will write.
func TestReplyStartsOneNudgeWaitForAClaudeLead(t *testing.T) {
	tr := setup(t)
	claudeWorker(t, tr)
	var calls []nudgeCall
	errs, code := tr.run(t, Options{Nudge: nudgeRecorder(&calls, nil)}, "worker:feat/x", "go")
	if code != 0 {
		t.Fatalf("code %d: %s", code, errs)
	}
	wantLog := filepath.Join(tr.paths.Dir, "nudge-wait.log")
	if want := "reply: nudge wait started for feat/x (log: " + wantLog + ")\n"; errs != want {
		t.Fatalf("stderr\n got %q\nwant %q", errs, want)
	}
	want := []nudgeCall{{[]string{"nudge", "--crew", "c1", "--wait", "--", "worker:feat/x#s1-1"}, wantLog}}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("nudge calls = %v, want %v", calls, want)
	}
	tr.wantRow(t, row("c1", "worker:feat/x#s1-1", "go"))
}

// A pi lead is the other engine that gets a wait.
func TestReplyStartsAWaitForAPiLead(t *testing.T) {
	tr := setup(t)
	tr.write(t,
		engineDispatch(1785950000000, "c1", "feat/x", "s1-1", "pi"),
		status(1785951000000, "c1", "worker:feat/x#s1-1", "working"),
	)
	var calls []nudgeCall
	errs, code := tr.run(t, Options{Nudge: nudgeRecorder(&calls, nil)}, "worker:feat/x", "go")
	if code != 0 || len(calls) != 1 {
		t.Fatalf("code %d stderr %q calls %v, want one start", code, errs, calls)
	}
}

// An agy lead gets the same wait as a claude or pi lead.
func TestReplyStartsAWaitForAgy(t *testing.T) {
	tr := setup(t)
	tr.write(t,
		engineDispatch(1785950000000, "c1", "feat/x", "s1-1", "agy"),
		status(1785951000000, "c1", "worker:feat/x#s1-1", "working"),
	)
	var calls []nudgeCall
	errs, code := tr.run(t, Options{Nudge: nudgeRecorder(&calls, nil)}, "worker:feat/x", "go")
	if code != 0 || len(calls) != 1 || strings.Contains(errs, "no nudge") {
		t.Fatalf("code %d stderr %q calls %v, want one start", code, errs, calls)
	}
}

// --no-nudge is the opt-out: the row lands, nothing is started.
func TestReplyNoNudgePostsOnly(t *testing.T) {
	tr := setup(t)
	claudeWorker(t, tr)
	var calls []nudgeCall
	errs, code := tr.runReq(t, Options{Nudge: nudgeRecorder(&calls, nil)}, Request{To: "worker:feat/x", Body: "go", NoNudge: true})
	if code != 0 || errs != "reply: no nudge (--no-nudge)\n" {
		t.Fatalf("code %d stderr %q", code, errs)
	}
	if len(calls) != 0 {
		t.Fatalf("started %v, want none", calls)
	}
	tr.wantRow(t, row("c1", "worker:feat/x#s1-1", "go"))
}

// A headless lead (a live supervisor for its branch) gets the same detached wait:
// the arm, not reply, picks the lane. --no-nudge still starts none.
func TestReplyToAHeadlessLeadStartsTheSameWait(t *testing.T) {
	for _, noNudge := range []bool{false, true} {
		tr := setup(t)
		claudeWorker(t, tr)
		stamp, _, _ := supctltest.Fixture(t)
		sj, err := supctl.ReadSupJSON(filepath.Dir(stamp), os.Getuid())
		if err != nil {
			t.Fatal(err)
		}
		c, err := tr.paths.Crew("c1")
		if err != nil {
			t.Fatal(err)
		}
		key, err := sup.WorkerKey("worker:feat/x")
		if err != nil {
			t.Fatal(err)
		}
		dir := sup.SupDir(c.Dir, key)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		supctltest.WriteSupJSON(t, filepath.Join(dir, supctl.SupFile), sj)
		if _, ok := supctl.LiveWorker(dir, proc.OS{}); !ok {
			t.Fatal("the fixture supervisor is not live")
		}

		var calls []nudgeCall
		errs, code := tr.runReq(t, Options{Nudge: nudgeRecorder(&calls, nil)}, Request{To: "worker:feat/x", Body: "go", NoNudge: noNudge})
		if code != 0 {
			t.Fatalf("no-nudge %v: code %d: %s", noNudge, code, errs)
		}
		var want []nudgeCall
		if !noNudge {
			want = []nudgeCall{{[]string{"nudge", "--crew", "c1", "--wait", "--", "worker:feat/x#s1-1"}, filepath.Join(tr.paths.Dir, "nudge-wait.log")}}
		}
		if !reflect.DeepEqual(calls, want) {
			t.Errorf("no-nudge %v: nudge calls = %v, want %v (stderr %q)", noNudge, calls, want, errs)
		}
		tr.wantRow(t, row("c1", "worker:feat/x#s1-1", "go"))
	}
}

// Only claude, pi and agy have a wait loop worth starting; another engine is named
// in the skip line so the caller knows why nothing ran.
func TestReplySkipsAnEngineWithoutAWait(t *testing.T) {
	for _, engine := range []string{"codex", "cursor"} {
		t.Run(engine, func(t *testing.T) {
			tr := setup(t)
			tr.write(t,
				engineDispatch(1785950000000, "c1", "feat/x", "s1-1", engine),
				status(1785951000000, "c1", "worker:feat/x#s1-1", "working"),
			)
			var calls []nudgeCall
			errs, code := tr.run(t, Options{Nudge: nudgeRecorder(&calls, nil)}, "worker:feat/x", "go")
			if code != 0 || errs != "reply: no nudge (engine is "+engine+")\n" {
				t.Fatalf("code %d stderr %q", code, errs)
			}
			if len(calls) != 0 {
				t.Fatal("started a wait for an engine with none")
			}
			tr.wantRow(t, row("c1", "worker:feat/x#s1-1", "go"))
		})
	}
}

// A role recipient never gets a wait, whatever is recorded; the row still lands.
func TestReplyToARoleNeverStartsAWait(t *testing.T) {
	tr := setup(t)
	var calls []nudgeCall
	errs, code := tr.run(t, Options{Nudge: nudgeRecorder(&calls, nil)}, "role:feat/x:reviewer", "go")
	if code != 0 || errs != "reply: no nudge (role recipient)\n" {
		t.Fatalf("code %d stderr %q", code, errs)
	}
	if len(calls) != 0 {
		t.Fatal("started a wait for a role")
	}
	tr.wantRow(t, row("c1", "role:feat/x:reviewer", "go"))
}

// A remote reply posts on the host and starts nothing locally; the host's own
// reply decides there, and --no-nudge crosses the hop to tell it not to.
func TestReplyToARemoteWorkerStartsNoLocalWait(t *testing.T) {
	for _, tc := range []struct {
		name   string
		nudge  bool
		reason string
	}{
		{name: "remote host", reason: "remote host: its own reply decides"},
		{name: "--no-nudge wins", nudge: true, reason: "--no-nudge"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := setup(t)
			tr.write(t, remoteDispatch(1, "feat/far", "mini"))
			before := tr.rawLog(t)
			var (
				calls  []nudgeCall
				remote []remoteCall
			)
			errs, code := tr.runReq(t, Options{
				Nudge:  nudgeRecorder(&calls, nil),
				Remote: recorder(&remote, 0),
			}, Request{Crew: "c1", To: "worker:feat/far", Body: "go", NoNudge: tc.nudge})
			if code != 0 || errs != "reply: no nudge ("+tc.reason+")\n" {
				t.Fatalf("code %d stderr %q", code, errs)
			}
			if len(calls) != 0 {
				t.Fatal("a remote reply started a local wait")
			}
			argv := []string{"crew", "reply", "--crew", "c1"}
			if tc.nudge {
				argv = append(argv, "--no-nudge")
			}
			argv = append(argv, "--", "worker:feat/far", "go")
			want := []remoteCall{{"mini", "c1", argv}}
			if !reflect.DeepEqual(remote, want) {
				t.Fatalf("remote calls = %v, want %v", remote, want)
			}
			if got := tr.rawLog(t); got != before {
				t.Fatalf("a routed reply wrote a local row: %q", got[len(before):])
			}
		})
	}
}

// With no dispatch row naming an engine, nothing is started: the skip line says
// so, and the directive still lands.
func TestReplyWithNoEngineRecordedStartsNoWait(t *testing.T) {
	tr := setup(t)
	tr.write(t, status(1785951000000, "c1", "worker:feat/x#s1-1", "working"))
	var calls []nudgeCall
	errs, code := tr.run(t, Options{Nudge: nudgeRecorder(&calls, nil)}, "worker:feat/x", "go")
	if code != 0 || errs != "reply: no nudge (no engine recorded)\n" {
		t.Fatalf("code %d stderr %q", code, errs)
	}
	if len(calls) != 0 {
		t.Fatal("started a wait with no engine recorded")
	}
	tr.wantRow(t, row("c1", "worker:feat/x#s1-1", "go"))
}

// A log the process cannot read is not "no engine recorded": the reason says the
// read failed, and the directive still lands. A write-only mode makes the read
// fail while the append still succeeds (0o000 would refuse the append too).
func TestReplyUnreadableBusLogNamesTheReadFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a write-only log")
	}
	tr := setup(t)
	tr.write(t,
		engineDispatch(1785950000000, "c1", "feat/x", "s1-1", "claude"),
		status(1785951000000, "c1", "worker:feat/x#s1-1", "working"),
	)
	if err := os.Chmod(tr.paths.Log, 0o200); err != nil {
		t.Fatal(err)
	}
	var calls []nudgeCall
	errs, code := tr.run(t, Options{Nudge: nudgeRecorder(&calls, nil)}, "worker:feat/x#s1-1", "go")
	if err := os.Chmod(tr.paths.Log, 0o644); err != nil {
		t.Fatal(err)
	}
	if code != 0 || errs != "reply: no nudge (the bus log could not be read)\n" {
		t.Fatalf("code %d stderr %q", code, errs)
	}
	if len(calls) != 0 {
		t.Fatal("started a wait on an unreadable log")
	}
	tr.wantRow(t, row("c1", "worker:feat/x#s1-1", "go"))
}

// A starter that fails does not undo the directive: the row stays, the arm
// still exits 0, and the skip line carries the error.
func TestReplySurvivesAFailedNudgeStart(t *testing.T) {
	tr := setup(t)
	claudeWorker(t, tr)
	var calls []nudgeCall
	errs, code := tr.run(t, Options{Nudge: nudgeRecorder(&calls, errors.New("boom"))}, "worker:feat/x", "go")
	if code != 0 {
		t.Fatalf("code %d, want 0 even when the start failed", code)
	}
	if want := "reply: no nudge (start failed: boom)\n"; errs != want {
		t.Fatalf("stderr\n got %q\nwant %q", errs, want)
	}
	if len(calls) != 1 {
		t.Fatalf("started %d, want the one attempt", len(calls))
	}
	tr.wantRow(t, row("c1", "worker:feat/x#s1-1", "go"))
}

// A nil starter is crew merge's internal reply.Run: post only, nothing about
// nudges on stderr, byte-identical to before the auto-nudge existed.
func TestReplyWithNoNudgeStarterPrintsNothing(t *testing.T) {
	tr := setup(t)
	claudeWorker(t, tr)
	errs, code := tr.run(t, Options{}, "worker:feat/x", "go")
	if code != 0 || errs != "" {
		t.Fatalf("code %d stderr %q, want nothing", code, errs)
	}
	tr.wantRow(t, row("c1", "worker:feat/x#s1-1", "go"))
}

// Two replies in a row to the same lead must address the same wait lock: reply
// names the same lead and the same lock dir both times, and a second Acquire on
// that lock joins rather than takes it. The dedupe itself is nudge's arm.wait
// loop, tested there.
func TestReplyTwoRepliesJoinOneWaitLock(t *testing.T) {
	tr := setup(t)
	claudeWorker(t, tr)
	var (
		mu      sync.Mutex
		outcome []string
		locks   []string
	)
	o := Options{Nudge: func(argv []string, logPath string) error {
		sid := argv[len(argv)-1]
		// the lock is the wait's, under the bus dir — never derived from the
		// reply's own log path
		if got := filepath.Dir(logPath); got != tr.paths.Dir {
			t.Errorf("wait log dir = %q, want the crew dir %q", got, tr.paths.Dir)
		}
		dir := nudge.WaitLockDir(tr.paths.Dir, sid)
		if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
			return err
		}
		mu.Lock()
		defer mu.Unlock()
		locks = append(locks, dir)
		// A distinct owner per reply stands in for two separate wait processes;
		// the lock package treats a different owner on a held lock as a join.
		owner := fmt.Sprintf("%d", len(locks))
		if lock.Acquire(dir, owner) {
			outcome = append(outcome, "waited")
		} else {
			outcome = append(outcome, "joined")
		}
		return nil
	}}
	if _, code := tr.run(t, o, "worker:feat/x", "go"); code != 0 {
		t.Fatalf("first reply code %d", code)
	}
	if _, code := tr.run(t, o, "worker:feat/x", "go"); code != 0 {
		t.Fatalf("second reply code %d", code)
	}
	if len(locks) != 2 {
		t.Fatalf("spawned %d waits, want both replies to spawn", len(locks))
	}
	if locks[0] != locks[1] {
		t.Fatalf("lock dirs differ: %q vs %q", locks[0], locks[1])
	}
	if want := []string{"waited", "joined"}; !reflect.DeepEqual(outcome, want) {
		t.Fatalf("outcomes = %v, want %v", outcome, want)
	}
	t.Cleanup(func() { lock.Release(locks[0]) })
}

// detachedNudge reports an entry it cannot exec instead of swallowing it.
func TestDetachedNudgeReportsAnExecFailure(t *testing.T) {
	dir := t.TempDir()
	self := filepath.Join(dir, "no-such-crew")
	logPath := filepath.Join(dir, "nudge-wait.log")
	if err := detachedNudge(self)([]string{"nudge", "--wait"}, logPath); err == nil {
		t.Fatal("detachedNudge started a nonexistent self")
	}
}

// startDetached runs the child it is handed and logs exactly the argv it was
// given; the test owns the command, so it waits on it rather than polling.
func TestStartDetachedRunsTheChildAndLogsIt(t *testing.T) {
	dir := t.TempDir()
	self := filepath.Join(dir, "fake-crew")
	if err := os.WriteFile(self, []byte("#!/bin/sh\necho \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, "nudge-wait.log")
	argv := []string{"nudge", "--crew", "c1", "--wait", "--", "worker:feat/x#s1-1"}
	cmd, err := startDetached(self, argv, logPath)
	if err != nil {
		t.Fatalf("startDetached: %v", err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("the child failed: %v", err)
	}
	if got := cmd.ProcessState.ExitCode(); got != 0 {
		t.Fatalf("child exited %d, want 0", got)
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("no log at the path the caller passed (%s): %v", logPath, err)
	}
	if want := strings.Join(argv, " ") + "\n"; string(data) != want {
		t.Fatalf("log\n got %q\nwant %q", string(data), want)
	}
	info, err := os.Stat(logPath)
	if err != nil {
		t.Fatalf("stat log: %v", err)
	}
	if got := info.Mode().Perm(); got&0o077 != 0 {
		t.Fatalf("log mode is %v, want no group/other bits", got)
	}
}

// TestStartDetachedRefusesASymlinkedLog pins syscall.O_NOFOLLOW and 0o600: a
// symlink left at the log path must not be followed, and its target stays as
// it was. startDetached opens the log before it ever execs, so self is unused.
func TestStartDetachedRefusesASymlinkedLog(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, "nudge-wait.log")
	if err := os.Symlink(target, logPath); err != nil {
		t.Fatal(err)
	}
	if _, err := startDetached(filepath.Join(dir, "self"), []string{"nudge"}, logPath); err == nil {
		t.Fatal("startDetached followed a symlinked log")
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read target: %v", err)
	}
	if string(data) != "keep me" {
		t.Fatalf("target contents changed to %q", string(data))
	}
}
