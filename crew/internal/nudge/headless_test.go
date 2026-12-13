package nudge

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/sup"
	"github.com/noamsto/dispatcher/crew/internal/supctl"
	"github.com/noamsto/dispatcher/crew/internal/supctl/supctltest"
)

// fakeSup is a headless lead's supervisor: status answers call by call (the last
// repeating), and every send is recorded and answered with sent.
type fakeSup struct {
	statuses []supctl.Reply
	calls    int
	sent     supctl.Reply
	dirs     []string
	texts    []string
	// onStatus, when set, runs at each status call with its 1-based number: the
	// bus moving on while the supervisor is asked.
	onStatus func(call int)
}

func (s *fakeSup) status(_ context.Context, dir string) (supctl.Reply, error) {
	s.calls++
	s.dirs = append(s.dirs, dir)
	if s.onStatus != nil {
		s.onStatus(s.calls)
	}
	return s.statuses[min(s.calls, len(s.statuses))-1], nil
}

func (s *fakeSup) send(_ context.Context, dir, text string) (supctl.Reply, error) {
	s.dirs = append(s.dirs, dir)
	s.texts = append(s.texts, text)
	return s.sent, nil
}

var (
	supReady    = supctl.Reply{OK: true, State: "running"}
	supAwaiting = supctl.Reply{OK: true, State: "running", Awaiting: true}
	supPaused   = supctl.Reply{OK: true, State: "paused"}
)

// headless makes the fixture's worker a headless lead: a live sup.json in the
// crew's supervisor dir for feat/x, and its window's lead pane running `crew`
// stamped with that sup.json, the test process as the pane pid. kill turns the
// supervisor stale.
func (f *armFixture) headless(statuses ...supctl.Reply) (dir string, kill func()) {
	f.t.Helper()
	stamp, pid, kill := supctltest.Fixture(f.t)
	sj, err := supctl.ReadSupJSON(filepath.Dir(stamp), os.Getuid())
	if err != nil {
		f.t.Fatal(err)
	}
	c, err := f.paths.Crew(f.crewID)
	if err != nil {
		f.t.Fatal(err)
	}
	key, err := sup.WorkerKey("worker:" + featX)
	if err != nil {
		f.t.Fatal(err)
	}
	dir = sup.SupDir(c.Dir, key)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		f.t.Fatal(err)
	}
	supctltest.WriteSupJSON(f.t, filepath.Join(dir, supctl.SupFile), sj)
	f.pane.panes = f.paneRows("@7", leadID, "lead", "crew")
	f.pane.panePID, f.pane.crewSup = pid, filepath.Join(dir, supctl.SupFile)
	f.sup = &fakeSup{statuses: statuses, sent: supctl.Reply{OK: true, Delivered: "between-turn"}}
	return dir, kill
}

// sentNothing fails the test when the call typed into the pane or sent to the
// supervisor.
func (f *armFixture) sentNothing() {
	f.t.Helper()
	if got := keys(f.pane); len(got) != 0 {
		f.t.Errorf("typed into the pane: %q", got)
	}
	if f.sup != nil && len(f.sup.texts) != 0 {
		f.t.Errorf("sent to the supervisor: %q", f.sup.texts)
	}
}

// An unread msg and a ready supervisor: one send of the inbox line to the lead's
// own supervisor, the accepted outcome line, one nudge row, and no pane touched.
func TestRunHeadlessSendsOnce(t *testing.T) {
	f := newArm(t)
	dir, _ := f.headless(supReady)
	if rc := f.run(Request{Target: featX}); rc != 0 {
		t.Fatalf("rc = %d, stderr = %q", rc, f.errOut())
	}
	if want := "nudge accepted: " + leadID + " " + idleReq + " — the supervisor took the line (between-turn)\n"; f.out() != want {
		t.Errorf("out = %q, want %q", f.out(), want)
	}
	if !slices.Equal(f.sup.texts, []string{supctl.InboxLine}) {
		t.Errorf("sends = %q, want the inbox line once", f.sup.texts)
	}
	for _, d := range f.sup.dirs {
		if d != dir {
			t.Errorf("supervisor dir = %q, want %q", d, dir)
		}
	}
	if got := keys(f.pane); len(got) != 0 || f.pane.captures != 0 {
		t.Errorf("the headless path touched the pane: keys %q, %d captures", got, f.pane.captures)
	}
	rows := nudgeRows(t, f)
	if len(rows) != 1 {
		t.Fatalf("nudge rows = %v, want one", rows)
	}
	for _, want := range []string{`"result":"accepted"`, `"msg_ts":` + idleTS, `"to":"` + idleReq + `"`, `"from":"dispatcher:c1"`} {
		if !strings.Contains(rows[0], want) {
			t.Errorf("row %s lacks %s", rows[0], want)
		}
	}
}

// The headless path never reads the engine, so this characterizes an agy lead
// rather than driving a change: it passes with or without agy support in Pane.
func TestRunHeadlessSendsOnceAgy(t *testing.T) {
	f := newArm(t)
	f.rows = dispatchRows(t, "agy")
	dir, _ := f.headless(supReady)
	if rc := f.run(Request{Target: featX}); rc != 0 {
		t.Fatalf("rc = %d, stderr = %q", rc, f.errOut())
	}
	if want := "nudge accepted: " + leadID + " " + idleReq + " — the supervisor took the line (between-turn)\n"; f.out() != want {
		t.Errorf("out = %q, want %q", f.out(), want)
	}
	if !slices.Equal(f.sup.texts, []string{supctl.InboxLine}) {
		t.Errorf("sends = %q, want the inbox line once", f.sup.texts)
	}
	for _, d := range f.sup.dirs {
		if d != dir {
			t.Errorf("supervisor dir = %q, want %q", d, dir)
		}
	}
	if got := keys(f.pane); len(got) != 0 || f.pane.captures != 0 {
		t.Errorf("the headless path touched the pane: keys %q, %d captures", got, f.pane.captures)
	}
	rows := nudgeRows(t, f)
	if len(rows) != 1 {
		t.Fatalf("nudge rows = %v, want one", rows)
	}
	for _, want := range []string{`"result":"accepted"`, `"engine":"agy"`, `"msg_ts":` + idleTS, `"to":"` + idleReq + `"`} {
		if !strings.Contains(rows[0], want) {
			t.Errorf("row %s lacks %s", rows[0], want)
		}
	}
}

// A supervisor that is not ready, or refuses the send, is a refusal at 2 with no
// row: an awaiting lead reads the msg through its own `crew await`.
func TestRunHeadlessRefusals(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status supctl.Reply
		sent   *supctl.Reply
		want   string
	}{
		{name: "awaiting", status: supAwaiting, want: "refused — headless: running, awaiting"},
		{name: "paused", status: supPaused, want: "refused — headless: paused"},
		{name: "status refused", status: supctl.Reply{Error: "status: boom"}, want: "refused — headless: status: boom"},
		{name: "send refused", status: supReady, sent: &supctl.Reply{Error: "send: takeover open"}, want: "refused — headless: send: takeover open"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newArm(t)
			f.headless(tc.status)
			if tc.sent != nil {
				f.sup.sent = *tc.sent
			}
			if rc := f.run(Request{Target: featX}); rc != exitRefused || f.errOut() != tc.want {
				t.Errorf("rc = %d, stderr = %q, want 2 and %q", rc, f.errOut(), tc.want)
			}
			if tc.sent == nil {
				f.sentNothing()
			}
			if len(f.bus.appended) != 0 {
				t.Errorf("a refusal records no row: %s", f.rowsText())
			}
		})
	}
}

// --wait on an awaiting lead sends nothing: the wait parks until the await
// consumes the msg, then ends `read`.
func TestRunHeadlessWaitEndsReadWhileAwaiting(t *testing.T) {
	f := newArm(t)
	f.headless(supAwaiting)
	f.env = map[string]string{"CREW_NUDGE_WAIT_INTERVAL": "5"}
	triple := f.unread
	f.unreadSeq = []string{triple, triple, ""}
	if rc := f.run(Request{Wait: "30", Target: idleReq}); rc != 0 {
		t.Fatalf("rc = %d, stderr = %q", rc, f.errOut())
	}
	if !strings.Contains(f.out(), "nudge waiting: "+leadID+" "+idleReq) ||
		!strings.Contains(f.out(), "nudge not needed: "+leadID+" "+idleReq+" — the lead read the msg during the wait; nothing typed") {
		t.Errorf("out = %q, want waiting then not needed", f.out())
	}
	f.sentNothing()
	if len(f.bus.appended) != 2 || !strings.Contains(f.rowAt(1), `"result":"read"`) {
		t.Errorf("rows:\n%s\nwant waiting then resolved read", f.rowsText())
	}
}

// --wait sends once the supervisor turns ready, through the same rows a typed
// nudge resolves with.
func TestRunHeadlessWaitSendsOnceReady(t *testing.T) {
	f := newArm(t)
	f.headless(supPaused, supReady)
	f.env = map[string]string{"CREW_NUDGE_WAIT_INTERVAL": "5"}
	if rc := f.run(Request{Wait: "30", Target: idleReq}); rc != 0 {
		t.Fatalf("rc = %d, stderr = %q", rc, f.errOut())
	}
	if len(f.sup.texts) != 1 {
		t.Errorf("sends = %q, want one", f.sup.texts)
	}
	if f.ticks("5") != 1 {
		t.Errorf("slept %v, want one interval", f.slept)
	}
	if len(f.bus.appended) != 3 {
		t.Fatalf("rows:\n%s\nwant waiting, nudge and resolved", f.rowsText())
	}
	for i, want := range []string{`"state":"waiting"`, `"kind":"nudge"`, `"result":"accepted"`} {
		if !strings.Contains(f.rowAt(i), want) {
			t.Errorf("row %d %s lacks %s", i, f.rowAt(i), want)
		}
	}
}

// A msg read between the status and the send is never sent: the scan is re-checked
// right before it.
func TestRunHeadlessReadBeforeSendSendsNothing(t *testing.T) {
	f := newArm(t)
	f.headless(supReady)
	f.unreadSeq = []string{f.unread, ""}
	if rc := f.run(Request{Target: featX}); rc != 0 {
		t.Fatalf("rc = %d, stderr = %q", rc, f.errOut())
	}
	if want := "nudge not needed: " + leadID + " " + idleReq + " — the lead read the msg; nothing sent\n"; f.out() != want {
		t.Errorf("out = %q, want %q", f.out(), want)
	}
	f.sentNothing()

	f = newArm(t)
	f.headless(supReady)
	f.unreadSeq = []string{f.unread, f.unread, ""}
	if rc := f.run(Request{Wait: "30", Target: idleReq}); rc != 0 ||
		!strings.Contains(f.out(), "nudge not needed: "+leadID+" "+idleReq) {
		t.Fatalf("rc = %d, out = %q, want not needed at 0", rc, f.out())
	}
	f.sentNothing()
	if len(f.bus.appended) != 0 {
		t.Errorf("rows:\n%s\nwant none", f.rowsText())
	}
}

// A live supervisor counts only behind its own stamped pane: a lead pane that runs
// an engine is typed into, and an unstamped or stale `crew` pane goes to Pane,
// whose anchor gate refuses it. The supervisor is never asked.
func TestRunHeadlessNeedsTheSupervisorsPane(t *testing.T) {
	f := newArm(t)
	f.headless(supReady)
	f.pane.panes = f.paneRows("@7", leadID, "lead", "claude")
	if rc := f.run(Request{Target: featX}); rc != 0 || !slices.Equal(keys(f.pane), typedArgv) {
		t.Errorf("rc = %d, keys = %q, want the pane lane's typed line", rc, keys(f.pane))
	}
	if f.sup.calls != 0 || len(f.sup.texts) != 0 {
		t.Errorf("asked the supervisor %d times, sent %q", f.sup.calls, f.sup.texts)
	}

	for _, stale := range []bool{false, true} {
		f = newArm(t)
		_, kill := f.headless(supReady)
		if stale {
			kill()
		} else {
			f.pane.crewSup = ""
		}
		want := "refused — anchor: " + leadID + " is not running an engine (crew)"
		if rc := f.run(Request{Target: featX}); rc != exitRefused || f.errOut() != want {
			t.Errorf("stale %v: rc = %d, stderr = %q, want %q", stale, rc, f.errOut(), want)
		}
		f.sentNothing()
		if f.sup.calls != 0 {
			t.Errorf("stale %v: asked the supervisor %d times", stale, f.sup.calls)
		}
	}
}

// A window with no pane reaches a worker whose sup.json is live; without one it is
// still the no-pane failure.
func TestRunHeadlessWithoutAPane(t *testing.T) {
	f := newArm(t)
	f.headless(supReady)
	f.pane.panes = ""
	if rc := f.run(Request{Target: featX}); rc != 0 || len(f.sup.texts) != 1 {
		t.Errorf("rc = %d, sends %q, stderr %q, want one send", rc, f.sup.texts, f.errOut())
	}

	f = newArm(t)
	_, kill := f.headless(supReady)
	kill()
	f.pane.panes = ""
	if rc := f.run(Request{Target: featX}); rc != 1 || f.errOut() != "no pane in the window for 'feat/x'" {
		t.Errorf("rc = %d, stderr = %q, want the no-pane failure", rc, f.errOut())
	}
}

// A --wait begun mid-turn re-checks the session right before the send: a lead
// that posted `done` without reading the msg leaves a ready supervisor of a
// finished session, which is refused and sent nothing, with or without a pane.
func TestRunHeadlessWaitRefusesAFinishedSession(t *testing.T) {
	for _, withPane := range []bool{true, false} {
		f := newArm(t)
		f.headless(supPaused, supReady)
		if !withPane {
			f.pane.panes = ""
		}
		f.sup.onStatus = func(call int) {
			if call == 2 {
				f.bus.rows = sessionRows(t, idleReq, "done")
			}
		}
		f.env = map[string]string{"CREW_NUDGE_WAIT_INTERVAL": "5"}
		want := "refused — anchor: " + idleReq + " is not the live newest session on " + featX
		if rc := f.run(Request{Wait: "30", Target: idleReq}); rc != exitRefused || f.errOut() != want {
			t.Errorf("pane %v: rc = %d, stderr = %q, want 2 and %q", withPane, rc, f.errOut(), want)
		}
		f.sentNothing()
		if len(f.bus.appended) != 2 || !strings.Contains(f.rowAt(1), `"result":"refused"`) {
			t.Errorf("pane %v: rows:\n%s\nwant waiting then resolved refused", withPane, f.rowsText())
		}
	}
}
