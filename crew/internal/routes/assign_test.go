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
		PerArm: 5, MaxDays: 60, State: Active, Committed: []Assignment{}, Reserved: []Assignment{},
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
		withRand(t, append(tc.n, 0xde, 0xad, 0xbe, 0xef))
		a, err := Assign("t-1", "feat/x", dispatchCohort, testModels, f.env)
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
	held.Committed = []Assignment{{Token: "r-c", Branch: "feat/committed", Arm: "cheap", Draw: "0.1", TS: 1795900000000}}
	held.Reserved = []Assignment{{Token: "r-r", Branch: "feat/reserved", Arm: "cheap", Draw: "0.1", TS: 1795900000000 - 60_000}}
	for _, tc := range []struct {
		name, id, branch, cohort string
		models                   map[string]string
		want                     string
	}{
		{"unknown", "t-nope", "feat/x", dispatchCohort, testModels, "no routing trial"},
		{"stopped", "t-stopped", "feat/x", dispatchCohort, testModels, "not active"},
		{"paused", "t-paused", "feat/x", dispatchCohort, testModels, "not active"},
		{"cohort", "t-held", "feat/x", "claude/standard/plan=none", testModels, "outside routing trial"},
		{"arm models", "t-held", "feat/x", dispatchCohort, map[string]string{"cheap": "haiku-2", "standard": "sonnet-1"}, "arm models"},
		{"committed", "t-held", "feat/committed", dispatchCohort, testModels, "r-c"},
		{"reserved", "t-held", "feat/reserved", dispatchCohort, testModels, "r-r"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.seed(stopped, paused, held)
			before := f.bytes(StatePath(f.env.Getenv))
			_, err := Assign(tc.id, tc.branch, tc.cohort, tc.models, f.env)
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
	tr := trialFor("t-1", "plan=provided")
	tr.Reserved = []Assignment{{Token: "r-old", Branch: "feat/x", Arm: "cheap", Draw: "0.1", TS: f.env.Now().Add(-2 * time.Hour).UnixMilli()}}
	f.seed(tr)
	a, err := Assign("t-1", "feat/x", dispatchCohort, testModels, f.env)
	if err != nil {
		t.Fatal(err)
	}
	got := f.load().Trials[0]
	if got.Refused != 1 || len(got.Reserved) != 1 || got.Reserved[0].Token != a.Token {
		t.Errorf("trial = %+v", got)
	}
}

func TestLockBusy(t *testing.T) {
	f := newFixture(t)
	tr := trialFor("t-1", "plan=provided")
	tr.Reserved = []Assignment{{Token: "r-1", Branch: "feat/y", Arm: "cheap", Draw: "0.1", TS: f.env.Now().UnixMilli()}}
	f.seed(tr)
	before := f.bytes(StatePath(f.env.Getenv))
	f.holdLock()
	lockDir := filepath.Join(classes.DataDir(f.env.Getenv), classes.LockName)
	_, errA := Assign("t-1", "feat/x", dispatchCohort, testModels, f.env)
	_, errC := Commit("r-1", f.env)
	errR := Release("r-1", f.env)
	for name, err := range map[string]error{"assign": errA, "commit": errC, "release": errR} {
		if err == nil || !strings.Contains(err.Error(), lockDir) || !strings.Contains(err.Error(), "nothing reserved") {
			t.Errorf("%s err = %v, want busy naming %s", name, err, lockDir)
		}
	}
	if f.bytes(StatePath(f.env.Getenv)) != before {
		t.Error("state changed under a busy lock")
	}
}

func TestCommit(t *testing.T) {
	f := newFixture(t)
	f.seed(trialFor("t-1", "plan=provided"))
	a, err := Assign("t-1", "feat/x", dispatchCohort, testModels, f.env)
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
	a, err := Assign("t-1", "feat/x", dispatchCohort, testModels, f.env)
	if err != nil {
		t.Fatal(err)
	}
	if err := Release(a.Token, f.env); err != nil {
		t.Fatal(err)
	}
	got := f.load().Trials[0]
	if len(got.Reserved) != 0 || got.Refused != 1 {
		t.Errorf("trial = %+v", got)
	}

	b, err := Assign("t-1", "feat/y", dispatchCohort, testModels, f.env)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Commit(b.Token, f.env); err != nil {
		t.Fatal(err)
	}
	before := f.bytes(StatePath(f.env.Getenv))
	for _, tok := range []string{"r-unknown", b.Token} {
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
	tr.Committed = []Assignment{{Token: "r-c", Branch: "feat/c", TS: now}}
	tr.Reserved = []Assignment{
		{Token: "r-live", Branch: "feat/live", TS: now - 60_000},
		{Token: "r-stale", Branch: "feat/stale", TS: now - 2*time.Hour.Milliseconds()},
	}
	f.seed(tr)
	for _, tc := range []struct {
		branch, token, want string
		ok                  bool
	}{
		{"feat/c", "", "r-c", true},
		{"feat/c", "r-c", "r-c", true},
		{"feat/c", "r-other", "", false},
		{"feat/other", "r-c", "", false},
		{"feat/live", "", "r-live", true},
		{"feat/live", "r-live", "", false},
		{"feat/stale", "", "", false},
		{"feat/none", "", "", false},
	} {
		got, ok, warnings := Held(tc.branch, tc.token, f.env)
		if got != tc.want || ok != tc.ok || len(warnings) > 0 {
			t.Errorf("Held(%q, %q) = %q %v %v, want %q %v", tc.branch, tc.token, got, ok, warnings, tc.want, tc.ok)
		}
	}
}

func TestAssignmentWritersRefuseInWorker(t *testing.T) {
	f := newFixture(t)
	f.seed(trialFor("t-1", "plan=provided"))
	f.vars["CREW_WORKER_ID"] = "w1"
	before := f.bytes(StatePath(f.env.Getenv))
	_, errA := Assign("t-1", "feat/x", dispatchCohort, testModels, f.env)
	_, errC := Commit("r-1", f.env)
	errR := Release("r-1", f.env)
	for name, err := range map[string]error{"assign": errA, "commit": errC, "release": errR} {
		if err != errWorker {
			t.Errorf("%s err = %v, want errWorker", name, err)
		}
	}
	if f.bytes(StatePath(f.env.Getenv)) != before {
		t.Error("state changed in a worker")
	}
}
