package stall

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/proc"
	"github.com/noamsto/dispatcher/crew/internal/supctl"
	"github.com/noamsto/dispatcher/crew/internal/supctl/supctltest"
)

// supFixture is a supervisor dir whose sup.json names a live child; kill turns
// it into a gone supervisor. The journal's mtime is whatever the test says.
func supFixture(t *testing.T, mtime int64) (SupProbes, func()) {
	t.Helper()
	stamp, _, kill := supctltest.Fixture(t)
	dir := filepath.Dir(stamp)
	return SupProbes{
		Dir:          func(context.Context) (string, error) { return dir, nil },
		JournalMTime: func(string) (int64, bool) { return mtime, true },
	}, kill
}

const supGone = "worker:feat/x|failed|watchdog|dead: supervisor gone"

func TestSupSkipsFrameDetectors(t *testing.T) {
	sp, _ := supFixture(t, 1<<62)
	_, rows := watchRun(t, watchScript{
		frames: repeat("prompt_trust.txt", 5), sup: sp,
		req: Request{Sup: true, MaxLife: ptr("4")},
	})
	if len(rows) != 0 {
		t.Errorf("rows %q, want none: a prompt frame is not read under --sup", rows)
	}
}

func TestSupAliveIsQuiet(t *testing.T) {
	sp, _ := supFixture(t, 1<<62)
	_, rows := watchRun(t, watchScript{sup: sp, req: Request{Sup: true, Dead: ptr("2"), MaxLife: ptr("8")}})
	if len(rows) != 0 {
		t.Errorf("rows %q, want none", rows)
	}
}

func TestSupGonePostsFailedOnce(t *testing.T) {
	for _, tc := range []struct {
		name  string
		gone  func(kill func()) // how the supervisor goes away
		mtime int64
	}{
		{"process dead", func(kill func()) { kill() }, 1 << 62},
		{"journal stale", func(func()) {}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, kill := supFixture(t, tc.mtime)
			tc.gone(kill)
			_, rows := watchRun(t, watchScript{sup: sp, req: Request{Sup: true, Dead: ptr("3"), MaxLife: ptr("20")}})
			if !slices.Equal(rows, []string{supGone}) {
				t.Errorf("rows %q, want exactly %q", rows, supGone)
			}
		})
	}
}

func TestSupGoneWaitsOutDead(t *testing.T) {
	sp, kill := supFixture(t, 1<<62)
	kill()
	_, rows := watchRun(t, watchScript{sup: sp, req: Request{Sup: true, Dead: ptr("50"), MaxLife: ptr("6")}})
	if len(rows) != 0 {
		t.Errorf("rows %q, want none before --dead", rows)
	}
}

func TestSupWorkerBlockedSuppresses(t *testing.T) {
	sp, kill := supFixture(t, 1<<62)
	kill()
	blocked := "worker:feat/x|blocked|null|awaiting"
	_, rows := watchRun(t, watchScript{
		sup: sp, req: Request{Sup: true, Dead: ptr("2"), MaxLife: ptr("8")},
		bus: func(h *harness) []string {
			return []string{h.status("worker:feat/x", 0, `{"state":"blocked","detail":"awaiting"}`)}
		},
	})
	if !slices.Equal(rows, []string{blocked}) {
		t.Errorf("rows %q, want only the worker's own %q", rows, blocked)
	}
}

func TestSupReleaseIdleByStatusOnTwoTicks(t *testing.T) {
	idle := supctl.Reply{OK: true, State: "running", Turn: "idle"}
	busy := supctl.Reply{OK: true, State: "running", Turn: "busy"}
	f := newFake()
	f.sample = sampling("headless pane")
	h, w := releaseWatch(t, f, "worker:feat/x", `{"state":"done"}`, Request{Engine: ptr("claude"), Sup: true})
	replies := []supctl.Reply{idle, busy, idle, idle}
	calls := 0
	sp, _ := supFixture(t, 1<<62)
	w.o.Sup = SupProbes{
		Dir:   sp.Dir,
		Procs: proc.OS{},
		Status: func(context.Context, string) (supctl.Reply, error) {
			r := replies[min(calls, len(replies)-1)]
			calls++
			return r, nil
		},
	}
	if code, ok := codeOf(w.finishedRelease()); !ok || code != 0 {
		t.Fatalf("finishedRelease = %d, %v", code, ok)
	}
	if calls != 4 || len(f.shCalls) != 1 {
		t.Errorf("status calls %d, release calls %q; want 4 and one (a busy tick resets the count)", calls, f.shCalls)
	}
	_ = h
}

func TestSupReleaseIdleOnceSupervisorExited(t *testing.T) {
	f := newFake()
	f.sample = sampling("headless pane")
	_, w := releaseWatch(t, f, "worker:feat/x", `{"state":"done"}`, Request{Engine: ptr("claude"), Sup: true})
	sp, kill := supFixture(t, 1<<62)
	kill()
	sp.Procs = proc.OS{}
	sp.Status = func(context.Context, string) (supctl.Reply, error) {
		t.Fatal("status called for a supervisor that already exited")
		return supctl.Reply{}, nil
	}
	w.o.Sup = sp
	if code, ok := codeOf(w.finishedRelease()); !ok || code != 0 {
		t.Fatalf("finishedRelease = %d, %v", code, ok)
	}
	if len(f.shCalls) != 1 {
		t.Errorf("release calls %q, want one", f.shCalls)
	}
}

// The supervisor's own escalation row is not the worker's `blocked`: a
// supervisor killed while one is open is still reported gone.
func TestSupEscalationRowDoesNotSuppress(t *testing.T) {
	sp, kill := supFixture(t, 1<<62)
	kill()
	escalation := "worker:feat/x|blocked|sup|permission: Bash"
	_, rows := watchRun(t, watchScript{
		sup: sp, req: Request{Sup: true, Dead: ptr("2"), MaxLife: ptr("8")},
		bus: func(h *harness) []string {
			return []string{h.status("worker:feat/x", 0, `{"state":"blocked","source":"sup","detail":"permission: Bash"}`)}
		},
	})
	if !slices.Equal(rows, []string{escalation, supGone}) {
		t.Errorf("rows %q, want %q then exactly one %q", rows, escalation, supGone)
	}
}

// noStart is a process table that cannot read any start token.
type noStart struct{ proc.OS }

func (noStart) Start(int) (string, bool) { return "", false }

// supIdle reads a supervisor as exited only on clear evidence; a sup.json it
// cannot trust, or a pid it cannot identify, is a busy tick, never idle.
func TestSupIdleExitNeedsEvidence(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, stamp string, kill func())
		procs proc.Table
		want  bool
	}{
		{"sup.json missing", func(t *testing.T, stamp string, _ func()) {
			if err := os.Remove(stamp); err != nil {
				t.Fatal(err)
			}
		}, proc.OS{}, true},
		{"pid dead", func(_ *testing.T, _ string, kill func()) { kill() }, proc.OS{}, true},
		{"start token differs", func(t *testing.T, stamp string, _ func()) {
			sj, err := supctl.ReadSupJSON(filepath.Dir(stamp), os.Getuid())
			if err != nil {
				t.Fatal(err)
			}
			sj.Start = "recycled"
			supctltest.WriteSupJSON(t, stamp, sj)
		}, proc.OS{}, true},
		{"sup.json mode 0644", func(t *testing.T, stamp string, _ func()) {
			if err := os.Chmod(stamp, 0o644); err != nil {
				t.Fatal(err)
			}
		}, proc.OS{}, false},
		{"sup.json unreadable", func(t *testing.T, stamp string, _ func()) {
			if err := os.Chmod(stamp, 0); err != nil {
				t.Fatal(err)
			}
		}, proc.OS{}, false},
		{"start token unreadable", func(*testing.T, string, func()) {}, noStart{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake()
			_, w := releaseWatch(t, f, "worker:feat/x", `{"state":"done"}`, Request{Engine: ptr("claude"), Sup: true})
			stamp, _, kill := supctltest.Fixture(t)
			tc.setup(t, stamp, kill)
			w.o.Sup = SupProbes{
				Dir:   func(context.Context) (string, error) { return filepath.Dir(stamp), nil },
				Procs: tc.procs,
				// An idle answer shows the verdict is the exit check's, not the supervisor's.
				Status: func(context.Context, string) (supctl.Reply, error) {
					return supctl.Reply{OK: true, State: "running", Turn: "idle"}, nil
				},
			}
			if got := w.supIdle(); got != tc.want {
				t.Errorf("supIdle = %v, want %v", got, tc.want)
			}
		})
	}
}
