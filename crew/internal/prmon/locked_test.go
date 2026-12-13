package prmon_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/gh/ghtest"
	"github.com/noamsto/dispatcher/crew/internal/prmon"
)

type lockedRun struct {
	gh     *ghtest.Fake
	cancel context.CancelFunc
	done   chan struct{}
}

func startLocked(t *testing.T, h *harness, lockDir, owner string) *lockedRun {
	t.Helper()
	r := &lockedRun{gh: &ghtest.Fake{Func: h.reads.answer}, done: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	o := prmon.Options{
		Crew: "c1", Log: h.log, StateFile: h.state, StateRoot: h.root,
		GH:        r.gh,
		Origin:    func(string) string { return "git@github.com:o/n.git" },
		Subscribe: func(context.Context) prmon.Subscriber { return newFakeSub() },
		ScanTick:  make(chan time.Time), PollTick: make(chan time.Time),
		Now:    func() int64 { return fixedNow },
		Post:   func(string) error { return nil },
		Report: func(string, string) {},
	}
	go func() {
		defer close(r.done)
		prmon.RunLocked(ctx, o, lockDir, owner, 10*time.Millisecond)
	}()
	t.Cleanup(func() { cancel(); <-r.done })
	return r
}

func waitCalls(t *testing.T, f *ghtest.Fake) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for len(f.Calls()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("no gh read")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestRunLockedSecondWaitsThenTakesOver(t *testing.T) {
	h := newHarness(t)
	h.append(dispatchLine("feat/a", workerA), prOpenLine(workerA, 1))
	h.reads.set(1, prView("OPEN", "MERGEABLE", "h1"))
	lockDir := filepath.Join(t.TempDir(), "prmon.lock.d")

	a := startLocked(t, h, lockDir, "a")
	waitCalls(t, a.gh)
	b := startLocked(t, h, lockDir, "b")
	time.Sleep(100 * time.Millisecond)
	if n := len(b.gh.Calls()); n != 0 {
		t.Fatalf("b read %d times while a held the lock", n)
	}
	a.cancel()
	<-a.done
	waitCalls(t, b.gh)
}

func TestRunLockedCancelWhileWaiting(t *testing.T) {
	h := newHarness(t)
	h.append(dispatchLine("feat/a", workerA), prOpenLine(workerA, 1))
	h.reads.set(1, prView("OPEN", "MERGEABLE", "h1"))
	lockDir := filepath.Join(t.TempDir(), "prmon.lock.d")

	a := startLocked(t, h, lockDir, "a")
	waitCalls(t, a.gh)
	b := startLocked(t, h, lockDir, "b")
	b.cancel()
	select {
	case <-b.done:
	case <-time.After(5 * time.Second):
		t.Fatal("RunLocked did not return on cancel")
	}
	if n := len(b.gh.Calls()); n != 0 {
		t.Fatalf("b read %d times", n)
	}
}
