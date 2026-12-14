package ciwait

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/gh"
	"github.com/noamsto/dispatcher/crew/internal/gh/ghtest"
	"github.com/noamsto/dispatcher/crew/internal/required"
)

const (
	green   = `{"state":"OPEN","headRefOid":"aaa","statusCheckRollup":[{"__typename":"CheckRun","name":"check","status":"COMPLETED","conclusion":"SUCCESS"},{"__typename":"StatusContext","context":"ci","state":"SUCCESS"}]}`
	pending = `{"state":"OPEN","headRefOid":"aaa","statusCheckRollup":[{"__typename":"CheckRun","name":"check","status":"IN_PROGRESS","conclusion":""}]}`
	failing = `{"state":"OPEN","headRefOid":"aaa","statusCheckRollup":[{"__typename":"CheckRun","name":"a","status":"COMPLETED","conclusion":"FAILURE"},{"__typename":"CheckRun","name":"b","status":"IN_PROGRESS","conclusion":""}]}`
	closed  = `{"state":"MERGED","headRefOid":"aaa","statusCheckRollup":[]}`
	empty   = `{"state":"OPEN","headRefOid":"aaa","statusCheckRollup":[]}`
	oldHead = `{"state":"OPEN","headRefOid":"old","statusCheckRollup":[{"__typename":"CheckRun","name":"check","status":"COMPLETED","conclusion":"SUCCESS"}]}`
	newPend = `{"state":"OPEN","headRefOid":"new","statusCheckRollup":[{"__typename":"CheckRun","name":"check","status":"QUEUED","conclusion":""}]}`
	newDone = `{"state":"OPEN","headRefOid":"new","statusCheckRollup":[{"__typename":"CheckRun","name":"check","status":"COMPLETED","conclusion":"SUCCESS"}]}`
)

// script answers each `pr view` with the next reply; the last repeats. An
// "ERR" reply is a failed read. An `api` call (the required-checks read) fails
// without consuming a reply, so every pending check blocks.
func script(replies ...string) *ghtest.Fake {
	var mu sync.Mutex
	n := 0
	return &ghtest.Fake{Func: func(args []string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		if args[0] == "api" {
			return "", errors.New("exit status 1")
		}
		r := replies[min(n, len(replies)-1)]
		n++
		if r == "ERR" {
			return "", errors.New("exit status 1")
		}
		return r, nil
	}}
}

// rig is the seams: a watcher fed by events, and a timer whose firings are
// counted and which fires at once.
type rig struct {
	events chan struct{}
	timers []time.Duration
	opts   Options
}

func newRig(g *ghtest.Fake) *rig {
	r := &rig{events: make(chan struct{}, 8)}
	r.opts = Options{
		GH:    g,
		Watch: func(context.Context, string, string) (<-chan struct{}, func()) { return r.events, func() {} },
		After: func(d time.Duration) <-chan time.Time {
			r.timers = append(r.timers, d)
			c := make(chan time.Time, 1)
			c <- time.Time{}
			return c
		},
		Now: func() time.Time { return time.Unix(0, 0).Add(time.Duration(len(r.timers)) * time.Minute) },
	}
	return r
}

func run(r *rig, req Request) (int, string) {
	var out, errb bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	code := Run(ctx, req, &out, &errb, r.opts)
	return code, out.String() + errb.String()
}

func req() Request {
	return Request{PR: "7", Repo: "o/r", Timeout: 30 * time.Minute, Interval: 5 * time.Minute}
}

func TestEventThenGreenFiresNoTimer(t *testing.T) { // (a)
	r := newRig(script(pending, green))
	r.opts.After = func(d time.Duration) <-chan time.Time {
		r.timers = append(r.timers, d)
		return make(chan time.Time)
	}
	r.events <- struct{}{}
	if code, out := run(r, req()); code != 0 {
		t.Fatalf("code = %d: %s", code, out)
	}
}

func TestNoWatcherTimerThenGreen(t *testing.T) { // (b)
	r := newRig(script(pending, green))
	r.opts.Watch = nil
	if code, out := run(r, req()); code != 0 {
		t.Fatalf("code = %d: %s", code, out)
	}
	if len(r.timers) != 1 || r.timers[0] != 5*time.Minute {
		t.Fatalf("timers = %v", r.timers)
	}
}

func TestFailureReturnsAtOnce(t *testing.T) { // (c)
	r := newRig(script(failing))
	code, out := run(r, req())
	if code != 1 || !strings.Contains(out, "PR 7: check a: failure") {
		t.Fatalf("code = %d: %s", code, out)
	}
	if len(r.timers) != 0 {
		t.Fatalf("waited: %v", r.timers)
	}
}

func TestTimeout(t *testing.T) { // (d)
	r := newRig(script(pending))
	r.opts.Watch = nil
	if code, out := run(r, req()); code != 3 {
		t.Fatalf("code = %d: %s", code, out)
	}
}

func TestZeroChecksTimeOut(t *testing.T) {
	r := newRig(script(empty))
	r.opts.Watch = nil
	if code, out := run(r, req()); code != 3 {
		t.Fatalf("code = %d: %s", code, out)
	}
}

func TestClosedPR(t *testing.T) { // (e)
	r := newRig(script(closed))
	if code, out := run(r, req()); code != 1 {
		t.Fatalf("code = %d: %s", code, out)
	}
}

func TestStreamEndingFallsBackToTimer(t *testing.T) { // (f)
	r := newRig(script(pending, pending, green))
	r.opts.Watch = func(context.Context, string, string) (<-chan struct{}, func()) {
		return nil, func() {} // a stream that never wakes
	}
	if code, out := run(r, req()); code != 0 {
		t.Fatalf("code = %d: %s", code, out)
	}
	if len(r.timers) != 2 {
		t.Fatalf("timers = %v", r.timers)
	}
}

func TestHeadMismatchIsPending(t *testing.T) { // (g)
	r := newRig(script(oldHead, newPend, newDone))
	r.opts.Watch = nil
	q := req()
	q.Head = "new"
	if code, out := run(r, q); code != 0 {
		t.Fatalf("code = %d: %s", code, out)
	}
	if len(r.timers) != 2 {
		t.Fatalf("returned before the new head went green: timers = %v", r.timers)
	}
}

func TestFirstReadErrorFails(t *testing.T) { // (h)
	r := newRig(script("ERR", green))
	if code, out := run(r, req()); code != 1 {
		t.Fatalf("code = %d: %s", code, out)
	}
}

func TestLaterReadErrorIsTransient(t *testing.T) { // (h)
	r := newRig(script(pending, "ERR", green))
	r.opts.Watch = nil
	if code, out := run(r, req()); code != 0 {
		t.Fatalf("code = %d: %s", code, out)
	}
}

func TestSilentWatcherTimerReturnsOnGreen(t *testing.T) { // (i)
	r := newRig(script(pending, green)) // r.events never emits
	if code, out := run(r, req()); code != 0 {
		t.Fatalf("code = %d: %s", code, out)
	}
	if len(r.timers) != 1 {
		t.Fatalf("timers = %v", r.timers)
	}
}

func TestBadUsage(t *testing.T) {
	for _, q := range []Request{{PR: "", Repo: "o/r"}, {PR: "x", Repo: "o/r"}} {
		r := newRig(script(green))
		if code, _ := run(r, q); code != 1 {
			t.Errorf("%+v: code = %d", q, code)
		}
	}
}

func TestStartForgedWatchEmitsOnOutput(t *testing.T) {
	dir := t.TempDir()
	script := "#!/bin/sh\necho \"$@\" > \"" + filepath.Join(dir, "args") + "\"\necho event\nsleep 30\n"
	if err := os.WriteFile(filepath.Join(dir, "forged"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	ev, stop := StartForgedWatch(context.Background(), "o/r", "7")
	select {
	case <-ev:
	case <-time.After(5 * time.Second):
		t.Fatal("no wake from the forged line")
	}
	stop()
	b, _ := os.ReadFile(filepath.Join(dir, "args"))
	if got := strings.TrimSpace(string(b)); got != "watch -R o/r --pr 7" {
		t.Fatalf("argv = %q", got)
	}
}

func TestStartForgedWatchAbsent(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	ev, stop := StartForgedWatch(context.Background(), "o/r", "7")
	defer stop()
	select {
	case <-ev:
		t.Fatal("woke with no forged")
	case <-time.After(50 * time.Millisecond):
	}
}

func TestOriginRepo(t *testing.T) {
	for url, want := range map[string]string{
		"git@github.com:o/r.git":       "o/r",
		"https://github.com/o/r":       "o/r",
		"ssh://git@github.com/o/r.git": "o/r",
	} {
		got, err := originRepo(context.Background(), Options{Git: gitStub(url)})
		if err != nil || got != want {
			t.Errorf("%s: %q, %v", url, got, err)
		}
	}
	if _, err := originRepo(context.Background(), Options{Git: gitStub("")}); err == nil {
		t.Error("no origin accepted")
	}
}

type gitStub string

func (g gitStub) Run(context.Context, string, ...string) (string, error) { return string(g), nil }

func TestReadErrorsUntilTimeoutIsUnknown(t *testing.T) {
	r := newRig(script(pending, "ERR"))
	r.opts.Watch = nil
	code, out := run(r, req())
	if code != 1 {
		t.Fatalf("code = %d: %s", code, out)
	}
	for _, want := range []string{
		"crew: ci wait: read failed: exit status 1",
		"crew: ci wait: checks unknown after 30m0s: last read failed: exit status 1",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %s", want, out)
		}
	}
}

func TestRecoveredReadClearsLastError(t *testing.T) {
	r := newRig(script(pending, "ERR", pending))
	r.opts.Watch = nil
	if code, out := run(r, req()); code != 3 {
		t.Fatalf("code = %d: %s", code, out)
	}
}

type blockingGH struct{}

func (blockingGH) Run(ctx context.Context, _ ...string) (string, error) {
	<-ctx.Done()
	return "", ctx.Err()
}
func (b blockingGH) Combined(ctx context.Context, a ...string) (string, error) {
	return b.Run(ctx, a...)
}

func TestReadBoundByDeadline(t *testing.T) {
	r := newRig(nil)
	r.opts.GH = blockingGH{}
	r.opts.Watch = nil
	q := req()
	q.Timeout = 50 * time.Millisecond
	code, out := run(r, q)
	if code != 1 || !strings.Contains(out, "checks unknown after 50ms: last read failed") {
		t.Fatalf("code = %d: %s", code, out)
	}
}

type pendingThenCutGH struct{}

func (pendingThenCutGH) Run(ctx context.Context, _ ...string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return pending, nil
}
func (g pendingThenCutGH) Combined(ctx context.Context, a ...string) (string, error) {
	return g.Run(ctx, a...)
}

func TestPendingThenDeadlineCutIsTimeout(t *testing.T) {
	for i := range 20 {
		var out, errb bytes.Buffer
		code := Run(context.Background(), Request{PR: "7", Repo: "o/r", Timeout: 30 * time.Millisecond, Interval: time.Millisecond},
			&out, &errb, Options{GH: pendingThenCutGH{}, Watch: func(context.Context, string, string) (<-chan struct{}, func()) { return nil, func() {} }})
		if code != 3 || !strings.Contains(out.String(), "checks still pending") {
			t.Fatalf("iteration %d: code = %d: %s%s", i, code, out.String(), errb.String())
		}
	}
}

type cacheSpy struct {
	cached []bool
	n      int
}

func (c *cacheSpy) Run(ctx context.Context, args ...string) (string, error) {
	if args[0] == "api" {
		return "", errors.New("exit status 1")
	}
	c.cached = append(c.cached, gh.IsCached(ctx))
	c.n++
	if c.n < 3 {
		return pending, nil
	}
	return green, nil
}
func (c *cacheSpy) Combined(ctx context.Context, a ...string) (string, error) {
	return c.Run(ctx, a...)
}

func TestFirstReadFreshLaterCached(t *testing.T) {
	spy := &cacheSpy{}
	r := newRig(nil)
	r.opts.GH = spy
	r.opts.Watch = nil
	if code, out := run(r, req()); code != 0 {
		t.Fatalf("code = %d: %s", code, out)
	}
	if got := spy.cached; len(got) != 3 || got[0] || !got[1] || !got[2] {
		t.Fatalf("cached per read = %v", got)
	}
}

func TestIgnoreSkipsCheck(t *testing.T) {
	const doc = `{"state":"OPEN","headRefOid":"aaa","statusCheckRollup":[{"__typename":"CheckRun","name":"ok","status":"COMPLETED","conclusion":"SUCCESS"},{"__typename":"CheckRun","name":"flaky","status":"COMPLETED","conclusion":"FAILURE"},{"__typename":"StatusContext","context":"slow","state":"PENDING"}]}`
	r := newRig(script(doc))
	q := req()
	q.Ignore = []string{"flaky", "slow"}
	if code, out := run(r, q); code != 0 {
		t.Fatalf("code = %d: %s", code, out)
	}
	if code, out := run(newRig(script(doc)), req()); code != 1 {
		t.Fatalf("unignored code = %d: %s", code, out)
	}
}

func TestOnlyIgnoredChecksNeverPass(t *testing.T) {
	const doc = `{"state":"OPEN","headRefOid":"aaa","statusCheckRollup":[{"__typename":"CheckRun","name":"flaky","status":"COMPLETED","conclusion":"SUCCESS"}]}`
	q := req()
	q.Ignore = []string{"flaky"}
	q.Timeout = time.Minute
	if code, out := run(newRig(script(doc)), q); code != 3 {
		t.Fatalf("code = %d: %s", code, out)
	}
}

func withMergeable(doc, m string) string {
	return strings.Replace(doc, `"state":"OPEN"`, `"state":"OPEN","mergeable":"`+m+`"`, 1)
}

func TestConflictWithGreenChecksExits4(t *testing.T) {
	r := newRig(script(withMergeable(green, "CONFLICTING")))
	code, out := run(r, req())
	if code != 4 || !strings.Contains(out, "PR 7 conflicts with its base in o/r") {
		t.Fatalf("code = %d: %s", code, out)
	}
	if len(r.timers) != 0 {
		t.Fatalf("waited: %v", r.timers)
	}
}

func TestConflictWithPendingChecksExits4(t *testing.T) {
	r := newRig(script(withMergeable(pending, "CONFLICTING")))
	r.opts.Watch = nil
	if code, out := run(r, req()); code != 4 {
		t.Fatalf("code = %d: %s", code, out)
	}
	if len(r.timers) != 0 {
		t.Fatalf("waited: %v", r.timers)
	}
}

func TestConflictOnSupersededHeadIsPending(t *testing.T) {
	q := req()
	q.Head = "new"
	if code, out := run(newRig(script(withMergeable(oldHead, "CONFLICTING"), newDone)), q); code != 0 {
		t.Fatalf("code = %d: %s", code, out)
	}
}

func TestMergeableStatesKeepGoingToGreen(t *testing.T) {
	for _, m := range []string{"MERGEABLE", "UNKNOWN"} {
		if code, out := run(newRig(script(withMergeable(green, m))), req()); code != 0 {
			t.Fatalf("%s: code = %d: %s", m, code, out)
		}
	}
}

func TestClosedConflictingPRStillFails(t *testing.T) {
	doc := strings.Replace(withMergeable(green, "CONFLICTING"), `"state":"OPEN"`, `"state":"MERGED"`, 1)
	if code, out := run(newRig(script(doc)), req()); code != 1 {
		t.Fatalf("code = %d: %s", code, out)
	}
}

func TestFailedChecks(t *testing.T) {
	r := Rollup{
		{Typename: "CheckRun", Name: "ok", Status: "COMPLETED", Conclusion: "SUCCESS"},
		{Typename: "CheckRun", Name: "build", Status: "COMPLETED", Conclusion: "FAILURE"},
		{Typename: "StatusContext", Context: "ci/x", State: "ERROR"},
		{Typename: "CheckRun", Name: "flaky", Status: "COMPLETED", Conclusion: "FAILURE"},
		{Typename: "CheckRun", Name: "lint", Status: "COMPLETED", Conclusion: "FAILURE"},
	}
	if got, want := FailedChecks(r, []string{"flaky"}), []string{"build", "ci/x", "lint"}; !slices.Equal(got, want) {
		t.Errorf("FailedChecks = %v, want %v", got, want)
	}
	if got := FailedChecks(nil, nil); got != nil {
		t.Errorf("FailedChecks(nil) = %v, want nil", got)
	}
}

func TestFailedCheck(t *testing.T) {
	tests := []struct {
		name   string
		rollup Rollup
		ignore []string
		detail string
		failed bool
	}{
		{"check run failure", Rollup{{Typename: "CheckRun", Name: "build", Status: "COMPLETED", Conclusion: "FAILURE"}}, nil, "check build: failure", true},
		{"status context error", Rollup{{Typename: "StatusContext", Context: "ci/x", State: "ERROR"}}, nil, "check ci/x: error", true},
		{"success", Rollup{{Typename: "CheckRun", Name: "build", Status: "COMPLETED", Conclusion: "SUCCESS"}}, nil, "", false},
		{"pending", Rollup{{Typename: "CheckRun", Name: "build", Status: "IN_PROGRESS"}}, nil, "", false},
		{"pending status context", Rollup{{Typename: "StatusContext", Context: "ci/x", State: "PENDING"}}, nil, "", false},
		{"ignored failure", Rollup{{Typename: "CheckRun", Name: "build", Status: "COMPLETED", Conclusion: "FAILURE"}}, []string{"build"}, "", false},
		{"failure after pending", Rollup{
			{Typename: "CheckRun", Name: "slow", Status: "IN_PROGRESS"},
			{Typename: "CheckRun", Name: "lint", Status: "COMPLETED", Conclusion: "TIMED_OUT"},
		}, nil, "check lint: timed_out", true},
		{"empty", nil, nil, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			detail, failed := FailedCheck(tt.rollup, tt.ignore)
			if detail != tt.detail || failed != tt.failed {
				t.Errorf("FailedCheck = (%q, %v), want (%q, %v)", detail, failed, tt.detail, tt.failed)
			}
		})
	}
}

func TestConflicting(t *testing.T) {
	for mergeable, want := range map[string]bool{
		"CONFLICTING": true,
		"MERGEABLE":   false,
		"UNKNOWN":     false,
		"":            false,
	} {
		if got := Conflicting(mergeable); got != want {
			t.Errorf("Conflicting(%q) = %v, want %v", mergeable, got, want)
		}
	}
}

const (
	rulesIn = "api --paginate repos/o/r/rules/branches/main?per_page=100"
	protIn  = "api repos/o/r/branches/main/protection/required_status_checks"
)

// optional is a head whose "check" is green and whose "darwin" is still running.
func optional(darwin string) string {
	return `{"state":"OPEN","headRefOid":"aaa","baseRefName":"main","statusCheckRollup":[{"__typename":"CheckRun","name":"check","status":"COMPLETED","conclusion":"SUCCESS"},` + darwin + `]}`
}

const (
	darwinRunning = `{"__typename":"CheckRun","name":"darwin","status":"IN_PROGRESS","conclusion":""}`
	darwinRed     = `{"__typename":"CheckRun","name":"darwin","status":"COMPLETED","conclusion":"FAILURE"}`
)

// withRequired answers `pr view` with the replies as script does, and the
// required-checks read with the contexts, or with an error when readErr is set.
func withRequired(readErr bool, contexts []string, replies ...string) *ghtest.Fake {
	pr := script(replies...)
	var cs []string
	for _, c := range contexts {
		cs = append(cs, `{"context":"`+c+`"}`)
	}
	rules := `[{"type":"required_status_checks","parameters":{"required_status_checks":[` + strings.Join(cs, ",") + `]}}]`
	return &ghtest.Fake{Func: func(args []string) (string, error) {
		switch strings.Join(args, " ") {
		case rulesIn:
			if readErr {
				return "", errors.New("exit status 1")
			}
			return rules, nil
		case protIn:
			return "", &gh.RunError{Err: errors.New("exit status 1"), Stderr: "gh: Branch not protected (HTTP 404)"}
		}
		return pr.Func(args)
	}}
}

func TestNonRequiredPendingPasses(t *testing.T) {
	r := newRig(withRequired(false, []string{"check"}, optional(darwinRunning)))
	code, out := run(r, req())
	want := "PR 7: all required checks passed; still running, not required by main: darwin"
	if code != 0 || !strings.Contains(out, want) {
		t.Fatalf("code = %d, want 0 with %q: %s", code, want, out)
	}
	if len(r.timers) != 0 {
		t.Fatalf("waited: %v", r.timers)
	}
}

func TestRequiredPendingKeepsWaiting(t *testing.T) {
	r := newRig(withRequired(false, []string{"check", "darwin"}, optional(darwinRunning)))
	r.opts.Watch = nil
	if code, out := run(r, req()); code != 3 {
		t.Fatalf("code = %d, want 3: %s", code, out)
	}
}

func TestRequiredReadErrorWaitsForAll(t *testing.T) {
	r := newRig(withRequired(true, nil, optional(darwinRunning)))
	r.opts.Watch = nil
	if code, out := run(r, req()); code != 3 {
		t.Fatalf("code = %d, want 3: %s", code, out)
	}
}

func TestNonRequiredFailureStillFails(t *testing.T) {
	r := newRig(withRequired(false, []string{"check"}, optional(darwinRed)))
	code, out := run(r, req())
	if code != 1 || !strings.Contains(out, "PR 7: check darwin: failure") {
		t.Fatalf("code = %d: %s", code, out)
	}
}

func TestRequiredSetIsReadOnce(t *testing.T) {
	g := withRequired(false, []string{"check", "darwin"}, optional(darwinRunning), optional(darwinRunning), green)
	r := newRig(g)
	r.opts.Watch = nil
	if code, out := run(r, req()); code != 0 {
		t.Fatalf("code = %d: %s", code, out)
	}
	n := 0
	for _, c := range g.Calls() {
		if c == rulesIn {
			n++
		}
	}
	if n != 1 {
		t.Errorf("rules read %d times, want 1 (calls %v)", n, g.Calls())
	}
}

func TestRequiredReadErrorSaidOnce(t *testing.T) {
	r := newRig(withRequired(true, nil, optional(darwinRunning)))
	r.opts.Watch = nil
	code, out := run(r, req())
	if code != 3 {
		t.Fatalf("code = %d, want 3: %s", code, out)
	}
	want := "crew: ci wait: required checks of main unreadable: "
	if n := strings.Count(out, want); n != 1 || !strings.Contains(out, "; waiting for every check") {
		t.Errorf("said %d times, want once with the fallback: %s", n, out)
	}
}

func TestNoRequiredChecksWaitsForAll(t *testing.T) {
	r := newRig(withRequired(false, nil, optional(darwinRunning)))
	r.opts.Watch = nil
	code, out := run(r, req())
	if code != 3 || !strings.Contains(out, "no required status checks found for main") {
		t.Fatalf("code = %d, want 3 naming the empty set: %s", code, out)
	}
}

func TestEmptyRequiredSetIsReadOnce(t *testing.T) {
	g := withRequired(false, nil, optional(darwinRunning))
	r := newRig(g)
	r.opts.Watch = nil
	if code, out := run(r, req()); code != 3 {
		t.Fatalf("code = %d: %s", code, out)
	}
	n := 0
	for _, c := range g.Calls() {
		if strings.HasPrefix(c, "api ") {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("api calls = %d, want the two reads of one lookup: %v", n, g.Calls())
	}
}

func TestRequiredSetIsReadPerBase(t *testing.T) {
	onDev := strings.Replace(optional(darwinRunning), `"main"`, `"dev"`, 1)
	devGreen := `{"state":"OPEN","headRefOid":"aaa","baseRefName":"dev","statusCheckRollup":[{"__typename":"CheckRun","name":"check","status":"COMPLETED","conclusion":"SUCCESS"},{"__typename":"CheckRun","name":"darwin","status":"COMPLETED","conclusion":"SUCCESS"}]}`
	pr := script(optional(darwinRunning), onDev, devGreen)
	rules := `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"check"},{"context":"darwin"}]}}]`
	g := &ghtest.Fake{Func: func(args []string) (string, error) {
		switch k := strings.Join(args, " "); {
		case strings.HasPrefix(k, "api --paginate"):
			return rules, nil
		case args[0] == "api":
			return "", &gh.RunError{Err: errors.New("exit status 1"), Stderr: "gh: Branch not protected (HTTP 404)"}
		}
		return pr.Func(args)
	}}
	r := newRig(g)
	r.opts.Watch = nil
	if code, out := run(r, req()); code != 0 {
		t.Fatalf("code = %d: %s", code, out)
	}
	var bases []string
	for _, c := range g.Calls() {
		if strings.HasPrefix(c, "api --paginate") {
			bases = append(bases, c)
		}
	}
	if len(bases) != 2 || !strings.Contains(bases[0], "/main?") || !strings.Contains(bases[1], "/dev?") {
		t.Errorf("rules reads = %v, want main then dev", bases)
	}
}

func TestMissingRequiredCheckWaits(t *testing.T) {
	lookup := func(string) (required.Set, error) { return required.Set{"check": true}, nil }
	doc := func(entries ...string) string {
		return `{"state":"OPEN","headRefOid":"aaa","baseRefName":"main","statusCheckRollup":[` + strings.Join(entries, ",") + `]}`
	}
	const (
		otherPending = `{"__typename":"CheckRun","name":"other","status":"IN_PROGRESS","conclusion":""}`
		otherGreen   = `{"__typename":"CheckRun","name":"other","status":"COMPLETED","conclusion":"SUCCESS"}`
		checkGreen   = `{"__typename":"CheckRun","name":"check","status":"COMPLETED","conclusion":"SUCCESS"}`
	)
	tests := []struct {
		name   string
		roll   string
		ignore []string
		want   verdict
	}{
		{"pending non-required, required absent", doc(otherPending), nil, waiting},
		{"all green, required absent", doc(otherGreen), nil, waiting},
		{"required present and green", doc(otherGreen, checkGreen), nil, passed},
		{"required ignored", doc(otherGreen), []string{"check"}, passed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v, _, err := judge(tt.roll, "", tt.ignore, lookup)
			if err != nil {
				t.Fatalf("judge: %v", err)
			}
			if v != tt.want {
				t.Errorf("judge = %v, want %v", v, tt.want)
			}
		})
	}
}
