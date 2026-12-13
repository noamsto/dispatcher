package prmon_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/gh"
	"github.com/noamsto/dispatcher/crew/internal/gh/ghtest"
	"github.com/noamsto/dispatcher/crew/internal/prmon"
)

const (
	cloneO   = "/clones/o"
	workerA  = "worker:feat/a#s1"
	workerB  = "worker:feat/b#s1"
	fixedNow = 1234
)

type fakeSub struct {
	mu      sync.Mutex
	updates [][]prmon.ID
	pending map[prmon.ID]bool
	sig     chan struct{}
	closed  bool
}

func newFakeSub() *fakeSub {
	return &fakeSub{pending: map[prmon.ID]bool{}, sig: make(chan struct{}, 1)}
}

func (s *fakeSub) send(id prmon.ID) {
	s.mu.Lock()
	s.pending[id] = true
	s.mu.Unlock()
	select {
	case s.sig <- struct{}{}:
	default:
	}
}

func (s *fakeSub) TakeHints() []prmon.ID {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := slices.Sorted(maps.Keys(s.pending))
	clear(s.pending)
	return ids
}

func (s *fakeSub) Update(targets []prmon.Target) {
	ids := []prmon.ID{}
	for _, t := range targets {
		ids = append(ids, t.ID)
	}
	slices.Sort(ids)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.updates = append(s.updates, ids)
}

func (s *fakeSub) Hints() <-chan struct{} { return s.sig }

func (s *fakeSub) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
}

// last is the newest Update set; nil when Update was never called.
func (s *fakeSub) last() []prmon.ID {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.updates) == 0 {
		return nil
	}
	return s.updates[len(s.updates)-1]
}

// prReads scripts `pr view` answers per PR number: each read pops the next
// answer and the final one repeats. An answer starting "err:" is an error.
type prReads struct {
	mu     sync.Mutex
	queue  map[int][]string
	before func(n int)
}

func (r *prReads) set(n int, answers ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.queue == nil {
		r.queue = map[int][]string{}
	}
	r.queue[n] = answers
}

func (r *prReads) answer(args []string) (string, error) {
	n, err := strconv.Atoi(args[2])
	if err != nil {
		return "", err
	}
	r.mu.Lock()
	before := r.before
	q := r.queue[n]
	var out string
	if len(q) > 0 {
		out = q[0]
		if len(q) > 1 {
			r.queue[n] = q[1:]
		}
	}
	r.mu.Unlock()
	if before != nil {
		before(n)
	}
	if msg, ok := strings.CutPrefix(out, "err:"); ok {
		return "", errors.New(msg)
	}
	if out == "" {
		return "", fmt.Errorf("no answer for PR %d", n)
	}
	return out, nil
}

func prView(state, mergeable, head string) string {
	return fmt.Sprintf(`{"state":%q,"mergeable":%q,"headRefOid":%q,"headRefName":"feat/a","baseRefName":"main","statusCheckRollup":[],"reviews":[],"reviewDecision":""}`, state, mergeable, head)
}

const failingView = `{"state":"OPEN","mergeable":"MERGEABLE","headRefOid":"h1","reviewDecision":"",` +
	`"statusCheckRollup":[{"__typename":"CheckRun","name":"build","status":"COMPLETED","conclusion":"FAILURE"}],"reviews":[]}`

func viewArgs(n int) string {
	return "pr view " + strconv.Itoa(n) + " --repo o/n --json state,mergeable,headRefOid,headRefName,baseRefName,statusCheckRollup,reviews,reviewDecision"
}

func dispatchLine(branch, worker string) string {
	return fmt.Sprintf(`{"ts":1,"crew_id":"c1","kind":"dispatch","branch":%q,"worker_id":%q,"repo":%q}`, branch, worker, cloneO)
}

func prOpenLine(worker string, n int) string {
	return fmt.Sprintf(`{"ts":2,"crew_id":"c1","from":%q,"to":"dispatcher:c1","kind":"status","body":{"state":"pr_open","pr_url":"https://github.com/o/n/pull/%d"}}`, worker, n)
}

type report struct{ cause, detail string }

type harness struct {
	t                  *testing.T
	log, state, root   string
	reads              *prReads
	sub                *fakeSub
	gh                 *ghtest.Fake
	scanTick, pollTick chan time.Time
	cancel             context.CancelFunc
	done               chan struct{}

	mu      sync.Mutex
	posted  []string
	reports []report
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	dir := t.TempDir()
	return &harness{
		t:     t,
		log:   filepath.Join(dir, "bus.jsonl"),
		state: filepath.Join(dir, "prmon.json"),
		root:  filepath.Join(dir, "state"),
		reads: &prReads{},
	}
}

func (h *harness) write(lines ...string) {
	h.t.Helper()
	f, err := os.OpenFile(h.log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		h.t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	for _, l := range lines {
		if _, err := f.WriteString(l); err != nil {
			h.t.Fatal(err)
		}
	}
}

func (h *harness) append(lines ...string) {
	h.t.Helper()
	for _, l := range lines {
		h.write(l + "\n")
	}
}

// start runs a fresh monitor (new subscriber, gh fake and ticks) on the
// harness's log and state file and waits until its startup scan is done.
func (h *harness) start() {
	h.t.Helper()
	h.sub = newFakeSub()
	h.gh = &ghtest.Fake{Func: h.reads.answer}
	h.scanTick, h.pollTick = make(chan time.Time), make(chan time.Time)
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel, h.done = cancel, make(chan struct{})
	o := prmon.Options{
		Crew: "c1", Log: h.log, StateFile: h.state, StateRoot: h.root,
		GH: h.gh,
		Origin: func(common string) string {
			if common == cloneO {
				return "git@github.com:o/n.git"
			}
			return ""
		},
		Subscribe: func(context.Context) prmon.Subscriber { return h.sub },
		ScanTick:  h.scanTick, PollTick: h.pollTick,
		Now: func() int64 { return fixedNow },
		Post: func(line string) error {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.posted = append(h.posted, line)
			return nil
		},
		Report: func(cause, detail string) {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.reports = append(h.reports, report{cause, detail})
		},
	}
	go func() {
		defer close(h.done)
		prmon.Run(ctx, o)
	}()
	h.t.Cleanup(h.stop)
	h.sync()
}

// sync returns once the loop has finished everything queued before it. Hints
// race the ticks in the loop's select, so it first waits for them to be
// taken; an unbuffered tick is only taken in the loop's select, so the third
// tick being taken means the work of the first two is done.
func (h *harness) sync() {
	h.t.Helper()
	waitFor(h.t, "hints taken", func() bool {
		h.sub.mu.Lock()
		defer h.sub.mu.Unlock()
		return len(h.sub.pending) == 0 && len(h.sub.sig) == 0
	})
	for range 3 {
		h.scanTick <- time.Time{}
	}
}

func (h *harness) poll() {
	h.t.Helper()
	h.pollTick <- time.Time{}
	h.sync()
}

func (h *harness) hint(id prmon.ID) {
	h.t.Helper()
	h.sub.send(id)
	h.sync()
}

func (h *harness) stop() {
	if h.cancel == nil {
		return
	}
	h.cancel()
	<-h.done
	h.cancel = nil
	h.sub.mu.Lock()
	closed := h.sub.closed
	h.sub.mu.Unlock()
	if !closed {
		h.t.Error("Run returned without closing its subscriber")
	}
}

func (h *harness) rows() []map[string]any {
	h.t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []map[string]any
	for _, l := range h.posted {
		var row map[string]any
		if err := json.Unmarshal([]byte(l), &row); err != nil {
			h.t.Fatalf("posted line is not JSON: %v: %s", err, l)
		}
		out = append(out, row)
	}
	return out
}

func (h *harness) events() []string {
	h.t.Helper()
	var out []string
	for _, r := range h.rows() {
		out = append(out, r["body"].(map[string]any)["event"].(string))
	}
	return out
}

func (h *harness) reported() []report {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.reports)
}

func (h *harness) record(id prmon.ID) *prmon.Record {
	h.t.Helper()
	st, err := prmon.Load(h.state)
	if err != nil {
		h.t.Fatal(err)
	}
	return st.PRs[id]
}

func count(calls []string, want string) int {
	n := 0
	for _, c := range calls {
		if c == want {
			n++
		}
	}
	return n
}

func wantIDs(t *testing.T, got []prmon.ID, want ...prmon.ID) {
	t.Helper()
	if want == nil {
		want = []prmon.ID{}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Update set = %v, want %v", got, want)
	}
}

func TestMonitorRescopes(t *testing.T) {
	h := newHarness(t)
	h.append(dispatchLine("feat/a", workerA), prOpenLine(workerA, 1))
	h.reads.set(1, prView("OPEN", "MERGEABLE", "h1"))
	h.start()
	wantIDs(t, h.sub.last(), "o/n#1")
	if count(h.gh.CachedCalls(), viewArgs(1)) != 1 {
		t.Fatalf("backlog read of PR 1 not cached: %v", h.gh.CachedCalls())
	}

	h.append(dispatchLine("feat/b", workerB), prOpenLine(workerB, 2))
	h.reads.set(2, prView("OPEN", "MERGEABLE", "h2"))
	h.sync()
	wantIDs(t, h.sub.last(), "o/n#1", "o/n#2")
	if count(h.gh.Calls(), viewArgs(2)) != 1 || count(h.gh.CachedCalls(), viewArgs(2)) != 0 {
		t.Fatalf("PR 2 found after the backlog wants one fresh read: calls %v cached %v", h.gh.Calls(), h.gh.CachedCalls())
	}

	h.reads.set(1, prView("MERGED", "", "h1"))
	h.hint("o/n#1")
	wantIDs(t, h.sub.last(), "o/n#2")
	if got := h.events(); !reflect.DeepEqual(got, []string{"merged"}) {
		t.Fatalf("events = %v, want [merged]", got)
	}
	if r := h.record("o/n#1"); r == nil || !r.Terminal {
		t.Fatalf("PR 1 record = %+v, want terminal", r)
	}
}

func TestMonitorHintPostsConflictRow(t *testing.T) {
	h := newHarness(t)
	h.append(dispatchLine("feat/a", workerA), prOpenLine(workerA, 1))
	h.reads.set(1, prView("OPEN", "MERGEABLE", "h1"))
	h.start()
	cachedBefore := len(h.gh.CachedCalls())

	h.reads.set(1, prView("OPEN", "CONFLICTING", "h1"))
	h.hint("o/n#1")
	if len(h.gh.CachedCalls()) != cachedBefore {
		t.Fatalf("hint read was cached: %v", h.gh.CachedCalls())
	}
	rows := h.rows()
	if len(rows) != 1 {
		t.Fatalf("rows = %v, want one", rows)
	}
	want := map[string]any{
		"ts": float64(fixedNow), "crew_id": "c1", "from": "pr-monitor:o/n#1", "to": "dispatcher:c1", "kind": "pr_event",
		"body": map[string]any{
			"event": "conflict", "pr": float64(1), "repo": "o/n", "url": "https://github.com/o/n/pull/1", "branch": "feat/a",
			"head": "h1", "worker": workerA, "detail": "conflicts with main",
		},
	}
	if !reflect.DeepEqual(rows[0], want) {
		t.Fatalf("row = %v\nwant  %v", rows[0], want)
	}
}

func TestMonitorPollBackstopConfirmsFresh(t *testing.T) {
	h := newHarness(t)
	h.append(dispatchLine("feat/a", workerA), prOpenLine(workerA, 1))
	h.reads.set(1, prView("OPEN", "MERGEABLE", "h1"))
	h.start()
	calls, cached := len(h.gh.Calls()), len(h.gh.CachedCalls())

	h.reads.set(1, failingView)
	h.poll()
	if got := h.events(); !reflect.DeepEqual(got, []string{"check_failed"}) {
		t.Fatalf("events = %v, want [check_failed]", got)
	}
	if len(h.gh.Calls())-calls != 2 || len(h.gh.CachedCalls())-cached != 1 {
		t.Fatalf("poll wants one cached read and one fresh confirmation: calls %v cached %v", h.gh.Calls(), h.gh.CachedCalls())
	}
	wantIDs(t, h.sub.last(), "o/n#1")
}

func TestMonitorStaleCachedEventDecidedByFreshRead(t *testing.T) {
	h := newHarness(t)
	h.append(dispatchLine("feat/a", workerA), prOpenLine(workerA, 1))
	h.reads.set(1, prView("OPEN", "MERGEABLE", "h1"))
	h.start()

	h.reads.set(1, prView("OPEN", "CONFLICTING", "h1"), prView("OPEN", "MERGEABLE", "h1"))
	h.poll()
	if got := h.events(); got != nil {
		t.Fatalf("events = %v, want none: the fresh read shows no conflict", got)
	}
	if r := h.record("o/n#1"); r.MergeableEvent != "" {
		t.Fatalf("record = %+v, want the fresh read applied", r)
	}
}

func TestMonitorRestartDedupes(t *testing.T) {
	h := newHarness(t)
	h.append(dispatchLine("feat/a", workerA), prOpenLine(workerA, 1))
	h.reads.set(1, prView("OPEN", "CONFLICTING", "h1"))
	h.start()
	if got := h.events(); !reflect.DeepEqual(got, []string{"conflict"}) {
		t.Fatalf("first run events = %v, want [conflict]", got)
	}
	h.stop()

	h.posted = nil
	h.start()
	h.poll()
	if n := count(h.gh.Calls(), viewArgs(1)); n < 2 {
		t.Fatalf("restart issued %d reads of PR 1, want the backlog and the poll read", n)
	}
	if got := h.events(); got != nil {
		t.Fatalf("restart events = %v, want none", got)
	}
}

func TestMonitorRestartPastCursorStillWatches(t *testing.T) {
	h := newHarness(t)
	h.append(dispatchLine("feat/a", workerA), prOpenLine(workerA, 1))
	h.reads.set(1, prView("OPEN", "MERGEABLE", "h1"))
	h.start()
	h.stop()
	if st, _ := prmon.Load(h.state); st.Cursor.Off == 0 {
		t.Fatalf("cursor not advanced: %+v", st.Cursor)
	}

	h.start()
	wantIDs(t, h.sub.last(), "o/n#1")
	before := count(h.gh.Calls(), viewArgs(1))
	h.poll()
	if count(h.gh.Calls(), viewArgs(1)) != before+1 {
		t.Fatalf("poll did not read PR 1: %v", h.gh.Calls())
	}
	wantIDs(t, h.sub.last(), "o/n#1")
}

func TestMonitorFailedFirstReadKeepsFirstSight(t *testing.T) {
	h := newHarness(t)
	h.append(dispatchLine("feat/a", workerA), prOpenLine(workerA, 1))
	h.reads.set(1, "err:boom")
	h.start()
	if r := h.record("o/n#1"); r == nil || r.Seen || r.Worker != workerA || r.Common != cloneO {
		t.Fatalf("record after failed read = %+v, want discovered and unseen", r)
	}
	wantIDs(t, h.sub.last(), "o/n#1")

	h.reads.set(1, `{"state":"OPEN","mergeable":"MERGEABLE","headRefOid":"h1","statusCheckRollup":[],"reviewDecision":"APPROVED",`+
		`"reviews":[{"id":"r1","author":{"login":"bob"},"state":"CHANGES_REQUESTED","submittedAt":"2026-01-01T00:00:00Z","body":"x"}]}`)
	h.poll()
	if got := h.events(); got != nil {
		t.Fatalf("events = %v, want none under first-sight rules", got)
	}
	if r := h.record("o/n#1"); !r.Seen || !reflect.DeepEqual(r.ChangesRequested, []string{"r1"}) {
		t.Fatalf("record = %+v, want seen with r1 recorded", r)
	}
	wantIDs(t, h.sub.last(), "o/n#1")
}

func TestMonitorRestartWhileReadsFailKeepsWatching(t *testing.T) {
	h := newHarness(t)
	h.append(dispatchLine("feat/a", workerA), prOpenLine(workerA, 1))
	h.reads.set(1, "err:boom")
	h.start()
	if r := h.record("o/n#1"); r == nil || r.LastState != "" {
		t.Fatalf("record = %+v, want no last state", r)
	}
	h.stop()

	h.start()
	wantIDs(t, h.sub.last(), "o/n#1")
	h.poll()
	wantIDs(t, h.sub.last(), "o/n#1")
}

func TestMonitorRestartResolvesEarlierDispatch(t *testing.T) {
	h := newHarness(t)
	h.append(dispatchLine("feat/a", workerA))
	h.start()
	h.stop()

	h.append(prOpenLine(workerA, 1))
	h.reads.set(1, prView("OPEN", "MERGEABLE", "h1"))
	h.start()
	wantIDs(t, h.sub.last(), "o/n#1")
	if r := h.record("o/n#1"); r == nil || r.Common != cloneO {
		t.Fatalf("record = %+v, want resolved to %s", r, cloneO)
	}
}

func TestMonitorRestartResolvesEarlierUnresolvedCandidate(t *testing.T) {
	h := newHarness(t)
	h.append(prOpenLine(workerA, 1))
	h.start()
	wantIDs(t, h.sub.last())
	h.stop()
	if st, _ := prmon.Load(h.state); st.Cursor.Off == 0 {
		t.Fatalf("cursor not advanced past the unresolved row: %+v", st.Cursor)
	}

	h.append(dispatchLine("feat/a", workerA))
	h.reads.set(1, prView("OPEN", "MERGEABLE", "h1"))
	h.start()
	wantIDs(t, h.sub.last(), "o/n#1")
	if n := count(h.gh.Calls(), viewArgs(1)); n == 0 {
		t.Fatalf("PR 1 was not read: %v", h.gh.Calls())
	}
}

func TestMonitorCrewMergeMarker(t *testing.T) {
	h := newHarness(t)
	h.append(dispatchLine("feat/a", workerA), prOpenLine(workerA, 1))
	h.reads.set(1, prView("OPEN", "MERGEABLE", "h1"))
	h.start()

	if err := prmon.MarkCrewMerge(h.root, "o/n", 1); err != nil {
		t.Fatal(err)
	}
	h.reads.set(1, prView("MERGED", "", "h1"))
	h.hint("o/n#1")
	if got := h.events(); got != nil {
		t.Fatalf("events = %v, want none for a crew merge", got)
	}
	if prmon.CrewMerged(h.root, "o/n", 1) {
		t.Fatal("marker not consumed")
	}
	if r := h.record("o/n#1"); !r.Terminal {
		t.Fatalf("record = %+v, want terminal", r)
	}
	wantIDs(t, h.sub.last())
}

func TestMonitorReadErrorReports(t *testing.T) {
	h := newHarness(t)
	h.append(dispatchLine("feat/a", workerA), prOpenLine(workerA, 1))
	h.reads.set(1, "err:boom 502\nsecond line")
	h.start()
	if got, want := h.reported(), []report{{"read", "pr monitor: boom 502"}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("reports = %v, want %v", got, want)
	}
	if got := h.events(); got != nil {
		t.Fatalf("events = %v, want none", got)
	}
}

func TestMonitorReadErrorUsesStderr(t *testing.T) {
	h := newHarness(t)
	h.append(dispatchLine("feat/a", workerA), prOpenLine(workerA, 1))
	h.start()
	h.gh.Func = func([]string) (string, error) {
		return "", &gh.RunError{Err: errors.New("exit status 1"), Stderr: "HTTP 502: bad gateway\nmore\n"}
	}
	h.poll()
	got := h.reported()
	if len(got) == 0 || got[len(got)-1] != (report{"read", "pr monitor: HTTP 502: bad gateway"}) {
		t.Fatalf("reports = %v, want the stderr first line", got)
	}
}

func TestMonitorBadStateIsReadError(t *testing.T) {
	h := newHarness(t)
	h.append(dispatchLine("feat/a", workerA), prOpenLine(workerA, 1))
	h.reads.set(1, `{"state":"","mergeable":"","headRefOid":""}`)
	h.start()
	if got := h.reported(); len(got) != 1 || got[0].cause != "read" {
		t.Fatalf("reports = %v, want one read error", got)
	}
	before := count(h.gh.Calls(), viewArgs(1))
	h.poll()
	if count(h.gh.Calls(), viewArgs(1)) != before+1 {
		t.Fatal("target dropped after a read with no state")
	}
	if got := h.events(); got != nil {
		t.Fatalf("events = %v, want none", got)
	}
	if r := h.record("o/n#1"); r == nil || r.Terminal || r.Seen {
		t.Fatalf("record = %+v, want unseen and not terminal", r)
	}
}

func TestMonitorCoalescesHints(t *testing.T) {
	h := newHarness(t)
	h.append(dispatchLine("feat/a", workerA), prOpenLine(workerA, 1))
	h.reads.set(1, prView("OPEN", "MERGEABLE", "h1"))
	h.start()
	before := count(h.gh.Calls(), viewArgs(1))

	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	h.reads.mu.Lock()
	h.reads.before = func(int) {
		once.Do(func() {
			close(entered)
			<-release
		})
	}
	h.reads.mu.Unlock()
	h.sub.send("o/n#1")
	<-entered
	for range 10 {
		h.sub.send("o/n#1")
	}
	close(release)
	h.sync()
	if n := count(h.gh.Calls(), viewArgs(1)) - before; n != 2 {
		t.Fatalf("ten hints during one read cost %d reads, want 2", n)
	}
}

func TestMonitorLogResetRescansAsBacklog(t *testing.T) {
	h := newHarness(t)
	h.append(dispatchLine("feat/a", workerA), prOpenLine(workerA, 1))
	h.reads.set(1, prView("OPEN", "MERGEABLE", "h1"))
	h.reads.set(2, prView("OPEN", "MERGEABLE", "h2"))
	h.start()

	next := h.log + ".new"
	body := `{"ts":0,"crew_id":"c1","kind":"note"}` + "\n" + dispatchLine("feat/b", workerB) + "\n" + prOpenLine(workerB, 2) + "\n"
	if err := os.WriteFile(next, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, h.log); err != nil {
		t.Fatal(err)
	}
	h.sync()
	wantIDs(t, h.sub.last(), "o/n#1", "o/n#2")
	if count(h.gh.CachedCalls(), viewArgs(2)) != 1 {
		t.Fatalf("PR 2 found by a rescan wants a cached backlog read: %v", h.gh.CachedCalls())
	}
}

func TestMonitorTornTailIsReread(t *testing.T) {
	h := newHarness(t)
	h.append(dispatchLine("feat/a", workerA))
	h.reads.set(1, prView("OPEN", "MERGEABLE", "h1"))
	h.start()

	line := prOpenLine(workerA, 1)
	h.write(line[:20])
	h.sync()
	wantIDs(t, h.sub.last())
	h.write(line[20:] + "\n")
	h.sync()
	wantIDs(t, h.sub.last(), "o/n#1")
}

func TestMonitorSubscribesBeforeReading(t *testing.T) {
	h := newHarness(t)
	h.append(dispatchLine("feat/a", workerA), prOpenLine(workerA, 1))
	h.reads.set(1, prView("OPEN", "MERGEABLE", "h1"))
	var once sync.Once
	var atFirstRead []prmon.ID
	h.reads.before = func(int) {
		once.Do(func() { atFirstRead = h.sub.last() })
	}
	h.start()
	wantIDs(t, atFirstRead, "o/n#1")
}

func TestMonitorReportsTargetSkipOnce(t *testing.T) {
	h := newHarness(t)
	h.append(
		dispatchLine("feat/a", workerA),
		strings.Replace(prOpenLine(workerA, 1), "github.com/o/n/", "github.com/x/y/", 1),
	)
	h.start()
	h.sync()
	var targets []report
	for _, r := range h.reported() {
		if r.cause == "target" {
			targets = append(targets, r)
		}
	}
	if len(targets) != 1 || !strings.Contains(targets[0].detail, "x/y#1") {
		t.Fatalf("target reports = %v, want one naming x/y#1", targets)
	}
}

const notFoundErr = "err:GraphQL: Could not resolve to a PullRequest with the number of 1. (repository.pullRequest)"

func (h *harness) targetReports() []report {
	var out []report
	for _, r := range h.reported() {
		if r.cause == "target" {
			out = append(out, r)
		}
	}
	return out
}

func TestMonitorDropsTargetAfterThreeNotFoundReads(t *testing.T) {
	h := newHarness(t)
	h.append(dispatchLine("feat/a", workerA), prOpenLine(workerA, 1))
	h.reads.set(1, notFoundErr)
	h.start()
	h.poll()
	if r := h.record("o/n#1"); r == nil || r.Terminal || r.NotFound != 2 {
		t.Fatalf("record after two reads = %+v, want NotFound 2", r)
	}
	h.poll()
	if r := h.record("o/n#1"); r == nil || !r.Terminal {
		t.Fatalf("record after three reads = %+v, want terminal", r)
	}
	before := count(h.gh.Calls(), viewArgs(1))
	h.poll()
	if count(h.gh.Calls(), viewArgs(1)) != before {
		t.Fatal("dropped target still read")
	}
	if got := h.events(); got != nil {
		t.Fatalf("events = %v, want none", got)
	}
	wantIDs(t, h.sub.last())
	reps := h.targetReports()
	if len(reps) != 1 || reps[0].detail != "pr monitor: o/n#1 ("+workerA+") not found; no longer watched" {
		t.Fatalf("target reports = %v", reps)
	}
}

func TestMonitorNullStateRecordIsAbsent(t *testing.T) {
	h := newHarness(t)
	if err := os.WriteFile(h.state, []byte(`{"v":1,"prs":{"o/n#1":null}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	h.append(dispatchLine("feat/a", workerA), prOpenLine(workerA, 1))
	h.reads.set(1, prView("OPEN", "MERGEABLE", "h1"))
	h.start()
	wantIDs(t, h.sub.last(), "o/n#1")
	if count(h.gh.Calls(), viewArgs(1)) == 0 {
		t.Fatalf("PR 1 was not read: %v", h.gh.Calls())
	}
}

func TestMonitorGoodReadResetsNotFound(t *testing.T) {
	h := newHarness(t)
	h.append(dispatchLine("feat/a", workerA), prOpenLine(workerA, 1))
	h.reads.set(1, notFoundErr)
	h.start()
	h.poll()
	h.reads.set(1, prView("OPEN", "MERGEABLE", "h1"))
	h.poll()
	if r := h.record("o/n#1"); r == nil || r.Terminal || r.NotFound != 0 {
		t.Fatalf("record = %+v, want NotFound reset", r)
	}
	h.reads.set(1, notFoundErr)
	h.poll()
	h.poll()
	if r := h.record("o/n#1"); r == nil || r.Terminal || r.NotFound != 2 {
		t.Fatalf("record = %+v, want still watched with NotFound 2", r)
	}
	wantIDs(t, h.sub.last(), "o/n#1")
}

func TestMonitorNetworkErrorsNeverDrop(t *testing.T) {
	h := newHarness(t)
	h.append(dispatchLine("feat/a", workerA), prOpenLine(workerA, 1))
	h.reads.set(1, "err:dial tcp: connection refused")
	h.start()
	for range 5 {
		h.poll()
	}
	if r := h.record("o/n#1"); r == nil || r.Terminal || r.NotFound != 0 {
		t.Fatalf("record = %+v, want still watched", r)
	}
	if got := h.targetReports(); got != nil {
		t.Fatalf("target reports = %v, want none", got)
	}
}

func (h *harness) retireNotFound(n int) {
	h.t.Helper()
	h.reads.set(n, notFoundErr)
	h.start()
	h.poll()
	h.poll()
	id := prmon.ID("o/n#" + strconv.Itoa(n))
	if r := h.record(id); r == nil || !r.Terminal || r.Seen {
		h.t.Fatalf("record = %+v, want retired as not found", r)
	}
}

func TestMonitorReadmitsRetiredNumberFromAnotherWorker(t *testing.T) {
	h := newHarness(t)
	h.append(dispatchLine("feat/a", workerA), prOpenLine(workerA, 5))
	h.retireNotFound(5)
	wantIDs(t, h.sub.last())

	h.reads.set(5, prView("OPEN", "MERGEABLE", "h5"))
	before := count(h.gh.Calls(), viewArgs(5))
	h.append(dispatchLine("feat/b", workerB), prOpenLine(workerB, 5))
	h.sync()
	wantIDs(t, h.sub.last(), "o/n#5")
	if count(h.gh.Calls(), viewArgs(5)) <= before {
		t.Fatalf("PR 5 was not read after the new worker's pr_open: %v", h.gh.Calls())
	}
	if r := h.record("o/n#5"); r == nil || r.Worker != workerB || r.Terminal || r.NotFound != 0 {
		t.Fatalf("record = %+v, want a fresh record for %s", r, workerB)
	}

	h.reads.set(5, notFoundErr)
	for range 3 {
		h.poll()
	}
	wantIDs(t, h.sub.last())
	want := []string{
		"pr monitor: o/n#5 (" + workerA + ") not found; no longer watched",
		"pr monitor: o/n#5 (" + workerB + ") not found; no longer watched",
	}
	var got []string
	for _, r := range h.targetReports() {
		got = append(got, r.detail)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("target reports = %q, want %q", got, want)
	}
}

func TestMonitorRetiredNumberStaysRetiredForSameWorker(t *testing.T) {
	h := newHarness(t)
	h.append(dispatchLine("feat/a", workerA), prOpenLine(workerA, 5))
	h.retireNotFound(5)

	h.reads.set(5, prView("OPEN", "MERGEABLE", "h5"))
	before := count(h.gh.Calls(), viewArgs(5))
	h.append(prOpenLine(workerA, 5))
	h.sync()
	wantIDs(t, h.sub.last())
	if count(h.gh.Calls(), viewArgs(5)) != before {
		t.Fatalf("retired PR 5 was read again: %v", h.gh.Calls())
	}
	if r := h.record("o/n#5"); r == nil || r.Worker != workerA || !r.Terminal {
		t.Fatalf("record = %+v, want still retired", r)
	}
}

func TestMonitorReplacedLogBetweenResumeAndReadRescansOnce(t *testing.T) {
	h := newHarness(t)
	h.append(dispatchLine("feat/a", workerA), prOpenLine(workerA, 1))
	h.reads.set(1, prView("OPEN", "MERGEABLE", "h1"))
	h.reads.set(2, prView("OPEN", "MERGEABLE", "h2"))
	h.reads.set(3, prView("OPEN", "MERGEABLE", "h3"))

	body := `{"ts":0,"crew_id":"c1","kind":"note"}` + "\n" + dispatchLine("feat/b", workerB) + "\n" + prOpenLine(workerB, 2) + "\n"
	var armed atomic.Bool
	var reads atomic.Int32
	var once sync.Once
	t.Cleanup(prmon.BeforeReadRows(func(string) {
		if !armed.Load() {
			return
		}
		reads.Add(1)
		once.Do(func() {
			// Only the old log has PR 3.
			h.append(dispatchLine("feat/c", workerB), prOpenLine(workerB, 3))
			next := h.log + ".new"
			if err := os.WriteFile(next, []byte(body), 0o644); err != nil {
				t.Error(err)
			}
			if err := os.Rename(next, h.log); err != nil {
				t.Error(err)
			}
		})
	}))
	h.start()
	armed.Store(true)
	h.sync()
	if n := reads.Load(); n < 2 {
		t.Fatalf("log reads = %d, want the stale read and its rescan", n)
	}
	wantIDs(t, h.sub.last(), "o/n#1", "o/n#2")
	if count(h.gh.CachedCalls(), viewArgs(2)) != 1 {
		t.Fatalf("PR 2 wants one cached backlog read: %v", h.gh.CachedCalls())
	}
	if n := count(h.gh.Calls(), viewArgs(3)); n != 0 {
		t.Fatalf("PR 3 from the old log was read %d times", n)
	}
	st, err := prmon.Load(h.state)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(h.log)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	gen, err := bus.Epoch(f)
	if err != nil {
		t.Fatal(err)
	}
	if st.Cursor.Gen != gen || st.Cursor.Off != int64(len(body)) {
		t.Fatalf("cursor = %+v, want gen %s at offset %d of the new log", st.Cursor, gen, len(body))
	}
}
