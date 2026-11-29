package routes

import (
	"bytes"
	crand "crypto/rand"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/classes"
	"github.com/noamsto/dispatcher/crew/internal/lock"
)

const dispatchCohort = "claude/standard/plan=provided,spec_clean=true,profile=none,advisor=none"

var testModels = map[string]string{"cheap": "haiku-1", "standard": "sonnet-1"}

func trialFor(id, cohort string) Trial {
	return Trial{
		ID: id, Engine: "claude", Tier: "standard", Cohort: cohort,
		Arms: []string{"cheap", "standard"}, ArmModels: maps.Clone(testModels),
		PerArm: 5, MaxDays: 60, State: Active, Committed: []Assignment{}, Reserved: []Assignment{}, Released: []Assignment{},
	}
}

func (f *fixture) seed(trials ...Trial) {
	f.t.Helper()
	if err := os.MkdirAll(classes.DataDir(f.env.Getenv), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := Save(StatePath(f.env.Getenv), State{Trials: trials}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) load() State {
	f.t.Helper()
	st, warnings := Load(StatePath(f.env.Getenv))
	if len(warnings) > 0 {
		f.t.Fatalf("warnings: %v", warnings)
	}
	return st
}

func (f *fixture) holdLock() {
	f.t.Helper()
	dir := filepath.Join(classes.DataDir(f.env.Getenv), classes.LockName)
	if err := os.MkdirAll(classes.DataDir(f.env.Getenv), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if !lock.Acquire(dir, "test") {
		f.t.Fatal("could not take the lock")
	}
	f.t.Cleanup(func() { lock.Release(dir) })
	old := lockWait
	lockWait = 200 * time.Millisecond
	f.t.Cleanup(func() { lockWait = old })
}

func withRand(t *testing.T, b []byte) {
	t.Helper()
	old := randSource
	randSource = bytes.NewReader(b)
	t.Cleanup(func() { randSource = old })
}

func TestCohortMatches(t *testing.T) {
	for _, tc := range []struct {
		trial, dispatch string
		want            bool
	}{
		{"plan=provided", dispatchCohort, true},
		{"plan=provided,spec_clean=true", dispatchCohort, true},
		{"spec_clean=false", dispatchCohort, false},
		{"advisor=on", dispatchCohort, false},
		{"plan=provided", "claude/standard/", false},
		{"plan=provided", "claude", false},
	} {
		if got := CohortMatches(tc.trial, tc.dispatch); got != tc.want {
			t.Errorf("CohortMatches(%q, %q) = %v, want %v", tc.trial, tc.dispatch, got, tc.want)
		}
	}
}

func TestMatch(t *testing.T) {
	f := newFixture(t)
	repo := "acme/app"
	global := trialFor("t-global", "plan=provided")
	scoped := trialFor("t-scoped", "spec_clean=true")
	scoped.Repo = &repo
	stopped := trialFor("t-stopped", "plan=provided")
	stopped.State = Stopped
	other := trialFor("t-other", "spec_clean=false")
	f.seed(stopped, other, global, scoped)

	got, ok, warnings := Match("claude", "standard", dispatchCohort, repo, f.env)
	if !ok || got.ID != "t-scoped" || len(warnings) > 0 {
		t.Errorf("repo match = %s %v %v, want t-scoped", got.ID, ok, warnings)
	}
	got, ok, _ = Match("claude", "standard", dispatchCohort, "acme/other", f.env)
	if !ok || got.ID != "t-global" {
		t.Errorf("other repo match = %s %v, want t-global", got.ID, ok)
	}
	if _, ok, _ = Match("claude", "premium", dispatchCohort, repo, f.env); ok {
		t.Error("matched a different tier")
	}
	if _, ok, _ = Match("claude", "standard", "claude/standard/plan=none", repo, f.env); ok {
		t.Error("matched a different cohort")
	}
}

func TestMatchGarbled(t *testing.T) {
	f := newFixture(t)
	if err := os.MkdirAll(classes.DataDir(f.env.Getenv), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(StatePath(f.env.Getenv), []byte("{nope"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, ok, warnings := Match("claude", "standard", dispatchCohort, "", f.env)
	if ok || len(warnings) == 0 {
		t.Errorf("garbled: ok=%v warnings=%v", ok, warnings)
	}
}

func TestArmFor(t *testing.T) {
	arms := []string{"a", "b"}
	if armFor(arms, 49999) != "a" || armFor(arms, 50000) != "b" || armFor(arms, 0) != "a" || armFor(arms, 99999) != "b" {
		t.Error("armFor boundary wrong")
	}
}

// entry is a well-formed assignment of arm cheap.
func entry(token, branch string, ts int64) Assignment {
	return Assignment{Token: token, Branch: branch, Arm: "cheap", Draw: "0.12345", TS: ts}
}

func TestAssignHappyPath(t *testing.T) {
	for _, tc := range []struct {
		n    []byte
		arm  string
		draw string
	}{
		{[]byte{0x00, 0xC3, 0x4F}, "cheap", "0.49999"},
		{[]byte{0x00, 0xC3, 0x50}, "standard", "0.50000"},
	} {
		f := newFixture(t)
		f.seed(trialFor("t-1", "plan=provided"))
		withRand(t, tc.n)
		a, err := Assign("t-1", "feat/x", "r-deadbeef", "", dispatchCohort, testModels, f.env)
		if err != nil {
			t.Fatal(err)
		}
		if a.Arm != tc.arm || a.Draw != tc.draw || a.Token != "r-deadbeef" || a.Branch != "feat/x" || a.TS != f.env.Now().UnixMilli() {
			t.Errorf("assignment = %+v", a)
		}
		st := f.load()
		if got := st.Trials[0].Reserved; len(got) != 1 || got[0] != a {
			t.Errorf("reserved = %+v", got)
		}
	}
}

func TestDrawCoinFairness(t *testing.T) {
	const total = 20000
	low := 0
	for range total {
		n, err := drawCoin(crand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		if n < 0 || n >= drawScale {
			t.Fatalf("n = %d out of range", n)
		}
		if n < drawScale/2 {
			low++
		}
	}
	if share := float64(low) / total; share < 0.47 || share > 0.53 {
		t.Errorf("arm 0 share = %.3f, want 0.50 +- 0.03", share)
	}
}

func TestAssignRefusals(t *testing.T) {
	stopped := trialFor("t-stopped", "plan=provided")
	stopped.State = Stopped
	paused := trialFor("t-paused", "plan=provided")
	paused.State = Paused
	held := trialFor("t-held", "plan=provided")
	held.Committed = []Assignment{entry("r-0000000c", "feat/committed", 1795900000000)}
	held.Reserved = []Assignment{entry("r-0000000e", "feat/reserved", 1795900000000-60_000)}
	held.Released = []Assignment{entry("r-0000000a", "feat/released", 1795900000000-60_000)}
	for _, tc := range []struct {
		name, id, branch, token, cohort string
		models                          map[string]string
		want                            string
	}{
		{"unknown", "t-nope", "feat/x", "r-00000001", dispatchCohort, testModels, "no routing trial"},
		{"stopped", "t-stopped", "feat/x", "r-00000001", dispatchCohort, testModels, "not active"},
		{"paused", "t-paused", "feat/x", "r-00000001", dispatchCohort, testModels, "not active"},
		{"cohort", "t-held", "feat/x", "r-00000001", "claude/standard/plan=none", testModels, "outside routing trial"},
		{"arm models", "t-held", "feat/x", "r-00000001", dispatchCohort, map[string]string{"cheap": "haiku-2", "standard": "sonnet-1"}, "arm models"},
		{"committed", "t-held", "feat/committed", "r-00000001", dispatchCohort, testModels, "r-0000000c"},
		{"reserved", "t-held", "feat/reserved", "r-00000001", dispatchCohort, testModels, "r-0000000e"},
		{"released", "t-held", "feat/released", "r-00000001", dispatchCohort, testModels, "r-0000000a"},
		{"token in use", "t-held", "feat/x", "r-0000000a", dispatchCohort, testModels, "already in use"},
		{"malformed token", "t-held", "feat/x", "r-xyz", dispatchCohort, testModels, "not r-<8 hex digits>"},
		{"empty branch", "t-held", "", "r-00000001", dispatchCohort, testModels, "refusing to record"},
		{"bidi branch", "t-held", "feat/\u202ex", "r-00000001", dispatchCohort, testModels, "refusing to record"},
		{"zero-width branch", "t-held", "feat/\u200bx", "r-00000001", dispatchCohort, testModels, "refusing to record"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.seed(stopped, paused, held)
			before := f.bytes(StatePath(f.env.Getenv))
			_, err := Assign(tc.id, tc.branch, tc.token, "", tc.cohort, tc.models, f.env)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
			if f.bytes(StatePath(f.env.Getenv)) != before {
				t.Error("state changed on refusal")
			}
		})
	}
}

func TestAssignDropsStaleReservations(t *testing.T) {
	f := newFixture(t)
	now := f.env.Now()
	tr := trialFor("t-1", "plan=provided")
	old := entry("r-00000001", "feat/old", now.Add(-2*time.Hour).UnixMilli())
	future := entry("r-00000002", "feat/future", now.Add(2*time.Minute).UnixMilli())
	skewed := entry("r-00000003", "feat/skewed", now.Add(30*time.Second).UnixMilli())
	tr.Reserved = []Assignment{old, future, skewed}
	f.seed(tr)
	for _, tc := range []struct {
		branch string
		ok     bool
	}{{"feat/old", true}, {"feat/future", true}, {"feat/skewed", true}} {
		if _, ok, _ := Held(tc.branch, "", "", f.env); ok != tc.ok {
			t.Errorf("Held(%s) = %v, want %v", tc.branch, ok, tc.ok)
		}
	}
	a, err := Assign("t-1", "feat/x", "r-00000004", "", dispatchCohort, testModels, f.env)
	if err != nil {
		t.Fatal(err)
	}
	got := f.load().Trials[0]
	if got.Refused != 2 || len(got.Reserved) != 2 || got.Reserved[0] != skewed || got.Reserved[1] != a ||
		len(got.Released) != 2 || got.Released[0] != old || got.Released[1] != future {
		t.Errorf("trial = %+v", got)
	}
	for _, branch := range []string{"feat/old", "feat/future"} {
		if _, err := Assign("t-1", branch, "r-00000005", "", dispatchCohort, testModels, f.env); err == nil || !strings.Contains(err.Error(), "already holds") {
			t.Errorf("redraw of dropped %s: err = %v", branch, err)
		}
	}
}

func TestLockBusy(t *testing.T) {
	f := newFixture(t)
	tr := trialFor("t-1", "plan=provided")
	tr.Reserved = []Assignment{entry("r-00000001", "feat/y", f.env.Now().UnixMilli())}
	f.seed(tr)
	before := f.bytes(StatePath(f.env.Getenv))
	f.holdLock()
	lockDir := filepath.Join(classes.DataDir(f.env.Getenv), classes.LockName)
	_, errA := Assign("t-1", "feat/x", "r-00000002", "", dispatchCohort, testModels, f.env)
	_, errC := Commit("r-00000001", f.env)
	errR := Release("r-00000001", f.env)
	for _, tc := range []struct {
		name, untouched string
		err             error
	}{{"assign", "nothing reserved", errA}, {"commit", "nothing changed", errC}, {"release", "nothing changed", errR}} {
		if tc.err == nil || !strings.Contains(tc.err.Error(), lockDir) || !strings.HasSuffix(tc.err.Error(), "; "+tc.untouched) {
			t.Errorf("%s err = %v, want busy naming %s and ending %q", tc.name, tc.err, lockDir, tc.untouched)
		}
	}
	if f.bytes(StatePath(f.env.Getenv)) != before {
		t.Error("state changed under a busy lock")
	}
}

func TestAssignWaitsForTheLock(t *testing.T) {
	f := newFixture(t)
	f.seed(trialFor("t-1", "plan=provided"))
	dir := filepath.Join(classes.DataDir(f.env.Getenv), classes.LockName)
	if !lock.Acquire(dir, "test") {
		t.Fatal("could not take the lock")
	}
	old := lockWait
	lockWait = 2 * time.Second
	t.Cleanup(func() { lockWait = old })
	released := make(chan struct{})
	go func() {
		time.Sleep(150 * time.Millisecond)
		lock.Release(dir)
		close(released)
	}()
	a, err := Assign("t-1", "feat/x", "r-00000001", "", dispatchCohort, testModels, f.env)
	<-released
	if err != nil {
		t.Fatal(err)
	}
	if got := f.load().Trials[0].Reserved; len(got) != 1 || got[0] != a {
		t.Errorf("reserved = %+v", got)
	}
}

func TestCommit(t *testing.T) {
	f := newFixture(t)
	f.seed(trialFor("t-1", "plan=provided"))
	a, err := Assign("t-1", "feat/x", "r-00000001", "", dispatchCohort, testModels, f.env)
	if err != nil {
		t.Fatal(err)
	}
	f.env.Now = func() time.Time { return time.Unix(1795900100, 0) }
	c, err := Commit(a.Token, f.env)
	if err != nil {
		t.Fatal(err)
	}
	if c.Token != a.Token || c.Branch != a.Branch || c.Arm != a.Arm || c.Draw != a.Draw || c.TS != 1795900100000 {
		t.Errorf("committed = %+v, reserved was %+v", c, a)
	}
	got := f.load().Trials[0]
	if len(got.Reserved) != 0 || len(got.Committed) != 1 || got.Committed[0] != c {
		t.Errorf("trial = %+v", got)
	}
	if _, err := Commit(a.Token, f.env); err == nil || !strings.Contains(err.Error(), "is not reserved") {
		t.Errorf("second commit err = %v", err)
	}
}

func TestRelease(t *testing.T) {
	f := newFixture(t)
	f.seed(trialFor("t-1", "plan=provided"))
	a, err := Assign("t-1", "feat/x", "r-00000001", "", dispatchCohort, testModels, f.env)
	if err != nil {
		t.Fatal(err)
	}
	if err := Release(a.Token, f.env); err != nil {
		t.Fatal(err)
	}
	got := f.load().Trials[0]
	if len(got.Reserved) != 0 || got.Refused != 1 || len(got.Released) != 1 || got.Released[0] != a {
		t.Errorf("trial = %+v", got)
	}
	if tok, ok, _ := Held("feat/x", "", "", f.env); !ok || tok != a.Token {
		t.Errorf("released branch Held = %q %v, want %s", tok, ok, a.Token)
	}
	if _, ok, _ := Held("feat/x", a.Token, "", f.env); ok {
		t.Error("a released token passed the committed-only check")
	}
	if _, err := Assign("t-1", "feat/x", "r-00000002", "", dispatchCohort, testModels, f.env); err == nil || !strings.Contains(err.Error(), "already holds routing-trial token "+a.Token) {
		t.Errorf("redraw after release: err = %v", err)
	}

	b, err := Assign("t-1", "feat/y", "r-00000003", "", dispatchCohort, testModels, f.env)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Commit(b.Token, f.env); err != nil {
		t.Fatal(err)
	}
	before := f.bytes(StatePath(f.env.Getenv))
	for _, tok := range []string{"r-ffffffff", a.Token, b.Token} {
		if err := Release(tok, f.env); err != nil {
			t.Errorf("Release(%s) = %v", tok, err)
		}
	}
	if f.bytes(StatePath(f.env.Getenv)) != before {
		t.Error("no-op release changed the file")
	}
}

func TestHeld(t *testing.T) {
	f := newFixture(t)
	now := f.env.Now().UnixMilli()
	tr := trialFor("t-1", "plan=provided")
	tr.Committed = []Assignment{entry("r-0000000c", "feat/c", now)}
	tr.Reserved = []Assignment{
		entry("r-00000001", "feat/live", now-60_000),
		entry("r-00000002", "feat/stale", now-2*time.Hour.Milliseconds()),
	}
	tr.Released = []Assignment{entry("r-0000000a", "feat/released", now)}
	f.seed(tr)
	for _, tc := range []struct {
		branch, token, want string
		ok                  bool
	}{
		{"feat/c", "", "r-0000000c", true},
		{"feat/c", "r-0000000c", "r-0000000c", true},
		{"feat/c", "r-ffffffff", "", false},
		{"feat/other", "r-0000000c", "", false},
		{"feat/live", "", "r-00000001", true},
		{"feat/live", "r-00000001", "", false},
		{"feat/released", "", "r-0000000a", true},
		{"feat/released", "r-0000000a", "", false},
		{"feat/stale", "", "r-00000002", true},
		{"feat/none", "", "", false},
	} {
		got, ok, warnings := Held(tc.branch, tc.token, "", f.env)
		if got != tc.want || ok != tc.ok || len(warnings) > 0 {
			t.Errorf("Held(%q, %q) = %q %v %v, want %q %v", tc.branch, tc.token, got, ok, warnings, tc.want, tc.ok)
		}
	}
}

func withRef(a Assignment, ref string) Assignment {
	a.Ref = ref
	return a
}

func TestHeldByRef(t *testing.T) {
	f := newFixture(t)
	now := f.env.Now().UnixMilli()
	tr := trialFor("t-1", "plan=provided")
	tr.Committed = []Assignment{withRef(entry("r-0000000c", "feat/1-c", now), "o/r #1")}
	tr.Reserved = []Assignment{withRef(entry("r-00000002", "feat/2-stale", now-2*time.Hour.Milliseconds()), "o/r #2")}
	other := trialFor("t-2", "plan=required")
	other.Released = []Assignment{withRef(entry("r-0000000a", "feat/3-r", now), "o/r #3")}
	f.seed(tr, other)
	for _, tc := range []struct {
		branch, token, ref, want string
		ok                       bool
	}{
		{"feat/1-new", "", "o/r #1", "r-0000000c", true},
		{"feat/2-new", "", "o/r #2", "r-00000002", true},
		{"feat/3-new", "", "o/r #3", "r-0000000a", true},
		{"feat/1-new", "", "", "", false},
		{"feat/1-new", "", "x/y #1", "", false},
		{"feat/1-c", "", "o/r #9", "r-0000000c", true},
		{"feat/1-new", "r-0000000c", "o/r #1", "", false},
		{"feat/1-c", "r-0000000c", "o/r #9", "r-0000000c", true},
	} {
		got, ok, warnings := Held(tc.branch, tc.token, tc.ref, f.env)
		if got != tc.want || ok != tc.ok || len(warnings) > 0 {
			t.Errorf("Held(%q, %q, %q) = %q %v %v, want %q %v", tc.branch, tc.token, tc.ref, got, ok, warnings, tc.want, tc.ok)
		}
	}
}

func TestAssignByRef(t *testing.T) {
	now := newFixture(t).env.Now().UnixMilli()
	for _, tc := range []struct {
		name string
		seed func(tr *Trial)
	}{
		{"committed", func(tr *Trial) {
			tr.Committed = []Assignment{withRef(entry("r-0000000c", "feat/42-old", now), "o/r #42")}
		}},
		{"reserved", func(tr *Trial) {
			tr.Reserved = []Assignment{withRef(entry("r-0000000c", "feat/42-old", now), "o/r #42")}
		}},
		{"stale reservation", func(tr *Trial) {
			tr.Reserved = []Assignment{withRef(entry("r-0000000c", "feat/42-old", now-2*time.Hour.Milliseconds()), "o/r #42")}
		}},
		{"released", func(tr *Trial) {
			tr.Released = []Assignment{withRef(entry("r-0000000c", "feat/42-old", now), "o/r #42")}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			tr := trialFor("t-1", "plan=provided")
			tc.seed(&tr)
			f.seed(tr)
			_, err := Assign("t-1", "feat/42-new", "r-00000001", "o/r #42", dispatchCohort, testModels, f.env)
			if err == nil || !strings.Contains(err.Error(), "o/r #42 already holds routing-trial token r-0000000c") {
				t.Fatalf("err = %v", err)
			}
			if _, err := Assign("t-1", "feat/42-new", "r-00000001", "", dispatchCohort, testModels, f.env); err != nil {
				t.Errorf("no ref, new branch: %v", err)
			}
		})
	}
	f := newFixture(t)
	f.seed(trialFor("t-1", "plan=provided"))
	a, err := Assign("t-1", "feat/7-x", "r-00000001", "o/r #7", dispatchCohort, testModels, f.env)
	if err != nil || a.Ref != "o/r #7" {
		t.Fatalf("assign = %+v %v", a, err)
	}
	if got := f.load().Trials[0].Reserved; len(got) != 1 || got[0].Ref != "o/r #7" {
		t.Errorf("reserved = %+v", got)
	}
}

func TestLoadValidatesEntries(t *testing.T) {
	good := entry("r-0123abcd", "feat/x", 1)
	for _, tc := range []struct {
		name string
		edit func(tr *Trial, a Assignment)
		want string
	}{
		{"token", func(tr *Trial, a Assignment) { a.Token = "r-0123ABCD"; tr.Committed = []Assignment{good, a} }, "committed entry 1: token"},
		{"short token", func(tr *Trial, a Assignment) { a.Token = "r-0123"; tr.Reserved = []Assignment{a} }, "reserved entry 0: token"},
		{"arm", func(tr *Trial, a Assignment) { a.Arm = "premium"; tr.Released = []Assignment{a} }, "released entry 0: arm"},
		{"empty branch", func(tr *Trial, a Assignment) { a.Branch = ""; tr.Committed = []Assignment{a} }, "committed entry 0: branch"},
		{"control branch", func(tr *Trial, a Assignment) { a.Branch = "feat/x\x1b[2J"; tr.Committed = []Assignment{a} }, "committed entry 0: branch"},
		{"format branch", func(tr *Trial, a Assignment) { a.Branch = "feat/\u202ex"; tr.Reserved = []Assignment{a} }, "reserved entry 0: branch"},
		{"control ref", func(tr *Trial, a Assignment) { a.Ref = "o/r #4\x1b[2J"; tr.Committed = []Assignment{a} }, "committed entry 0: ref"},
		{"format ref", func(tr *Trial, a Assignment) { a.Ref = "o/r #\u200b4"; tr.Released = []Assignment{a} }, "released entry 0: ref"},
		{"draw", func(tr *Trial, a Assignment) { a.Draw = "0.1"; tr.Committed = []Assignment{a} }, "committed entry 0: draw"},
		{"draw one", func(tr *Trial, a Assignment) { a.Draw = "1.00000"; tr.Committed = []Assignment{a} }, "committed entry 0: draw"},
		{"ts", func(tr *Trial, a Assignment) { a.TS = 0; tr.Released = []Assignment{a} }, "released entry 0: ts"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			tr := trialFor("t-1", "plan=provided")
			tc.edit(&tr, good)
			f.seed(tr)
			st, warnings := Load(StatePath(f.env.Getenv))
			if len(st.Trials) != 0 || len(warnings) != 1 || !strings.HasPrefix(warnings[0], warnPrefix+"trial 0: "+tc.want) {
				t.Errorf("trials %d, warnings %v, want %q", len(st.Trials), warnings, tc.want)
			}
		})
	}
	f := newFixture(t)
	tr := trialFor("t-1", "plan=provided")
	tr.Committed = []Assignment{good}
	tr.Released = nil
	f.seed(tr)
	if st := f.load(); len(st.Trials) != 1 || st.Trials[0].Released != nil {
		t.Errorf("a well-formed trial with released null: %+v", st.Trials)
	}
}

func TestAssignmentWritersRefuseInWorker(t *testing.T) {
	f := newFixture(t)
	f.seed(trialFor("t-1", "plan=provided"))
	f.vars["CREW_WORKER_ID"] = "w1"
	before := f.bytes(StatePath(f.env.Getenv))
	_, errA := Assign("t-1", "feat/x", "r-00000001", "", dispatchCohort, testModels, f.env)
	_, errC := Commit("r-00000001", f.env)
	errR := Release("r-00000001", f.env)
	for name, err := range map[string]error{"assign": errA, "commit": errC, "release": errR} {
		if err != errWorker {
			t.Errorf("%s err = %v, want errWorker", name, err)
		}
	}
	if f.bytes(StatePath(f.env.Getenv)) != before {
		t.Error("state changed in a worker")
	}
}
