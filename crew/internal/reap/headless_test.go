package reap

import (
	"context"
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/supctl"
	"github.com/noamsto/dispatcher/crew/internal/supctl/supctltest"
	"github.com/noamsto/dispatcher/crew/internal/tmux/tmuxtest"
	"github.com/noamsto/dispatcher/crew/internal/wtgit"
)

// stampCase is one pane shape every engine-pane reader must agree on.
type stampCase struct {
	name, cmd string
	// pane builds the stamp and pane pid; it may kill the supervisor first.
	pane      func(t *testing.T) (stamp string, pid int)
	engine    bool
	wantStamp bool
}

func stampCases() []stampCase {
	live := func(t *testing.T) (string, int) {
		stamp, pid, _ := supctltest.Fixture(t)
		return stamp, pid
	}
	return []stampCase{
		{"engine cmd", "claude", func(*testing.T) (string, int) { return "", 0 }, true, false},
		{"live stamp", "crew", live, true, true},
		{"stale stamp", "crew", func(t *testing.T) (string, int) {
			stamp, pid, kill := supctltest.Fixture(t)
			kill()
			return stamp, pid
		}, false, false},
		{"copied stamp", "crew", func(t *testing.T) (string, int) {
			stamp, _, _ := supctltest.Fixture(t)
			return stamp, os.Getppid()
		}, false, false},
	}
}

func TestEnginePanesHeadlessParity(t *testing.T) {
	for _, tc := range stampCases() {
		t.Run(tc.name, func(t *testing.T) {
			stamp, pid := tc.pane(t)
			r := &run{live: "@1\t%1\t" + tc.cmd + "\t/wt\t" + strconv.Itoa(pid) + "\t" + stamp}
			got := r.enginePanes("/wt")
			if !tc.engine {
				if len(got) != 0 {
					t.Fatalf("enginePanes = %+v, want none", got)
				}
				return
			}
			want := enginePane{"@1", "%1", tc.cmd, ""}
			if tc.wantStamp {
				want.stamp = stamp
			}
			if !slices.Equal(got, []enginePane{want}) {
				t.Fatalf("enginePanes = %+v, want %+v", got, want)
			}
			if other := r.enginePanes("/wt/b"); len(other) != 0 {
				t.Fatalf("another path matched: %+v", other)
			}
		})
	}
}

func TestWindowOccupantHeadlessParity(t *testing.T) {
	for _, tc := range stampCases() {
		t.Run(tc.name, func(t *testing.T) {
			stamp, pid := tc.pane(t)
			o := windowOccupant("@1\t%1\t"+tc.cmd+"\t"+strconv.Itoa(pid)+"\t"+stamp, "@1", "w")
			if o.Engine != tc.engine {
				t.Fatalf("occupant %+v, want engine %v", o, tc.engine)
			}
			if !tc.engine {
				return
			}
			want := PaneCmd{Pane: "%1", Command: tc.cmd}
			if tc.wantStamp {
				want.Stamp = stamp
			}
			if o.Pane != "%1" || o.Command != tc.cmd || !slices.Equal(o.Panes, []PaneCmd{want}) {
				t.Fatalf("occupant %+v, want panes %+v", o, want)
			}
		})
	}
}

var (
	supIdleReply    = supctl.Reply{OK: true, State: "running", Turn: "idle"}
	supActiveReply  = supctl.Reply{OK: true, State: "running", Turn: "active"}
	supPendingReply = supctl.Reply{OK: true, State: "running", Turn: "idle", Pending: []supctl.Pending{{Req: "r1"}}}
)

// supReplies answers each status call with the next of replies (an error
// past the end) and records the stamps asked about.
func supReplies(asked *[]string, replies ...any) func(context.Context, string) (supctl.Reply, error) {
	return func(_ context.Context, stamp string) (supctl.Reply, error) {
		*asked = append(*asked, stamp)
		if len(*asked) > len(replies) {
			return supctl.Reply{}, errors.New("no more replies")
		}
		r := replies[len(*asked)-1]
		if err, ok := r.(error); ok {
			return supctl.Reply{}, err
		}
		return r.(supctl.Reply), nil
	}
}

// headlessFx is a merged, done branch whose only engine pane is a headless
// supervisor's `crew` pane with a live stamp.
func headlessFx(t *testing.T) (*fx, string) {
	f := newFx(t)
	stamp, pid, _ := supctltest.Fixture(t)
	f.bus(status("done", prURL, 0))
	f.gh["pr view "+prURL+" --json state --jq .state"] = "MERGED"
	f.tmux["list-panes -a -F "+livePanesFormat] = "@5\t%5\tcrew\t" + f.wt + "\t" + strconv.Itoa(pid) + "\t" + stamp
	return f, stamp
}

func TestHeadlessIdleBothSamplesReclaimed(t *testing.T) {
	f, stamp := headlessFx(t)
	var asked []string
	f.supStatus = supReplies(&asked, supIdleReply, supIdleReply)
	if rc := f.reap(f.main, Request{DryRun: true}); rc != 0 {
		t.Fatalf("rc=%d stderr=%q", rc, f.stderr.String())
	}
	anchor, _ := wtgit.AnchorPath(f.wt)
	f.wantOut("crew reap: would kill window @5 (feat/r idle engine)",
		"crew reap: would reap feat/r (MERGED) @ "+f.wt, "crew reap: would prune record "+anchor)
	if !slices.Equal(asked, []string{stamp, stamp}) {
		t.Fatalf("status asked %q, want the stamp twice", asked)
	}
	if slices.ContainsFunc(f.calls, func(c string) bool { return strings.HasPrefix(c, "tmux capture-pane") }) {
		t.Fatalf("a headless pane was captured: %q", f.calls)
	}
}

func TestHeadlessActiveFirstSampleKept(t *testing.T) {
	f, _ := headlessFx(t)
	var asked []string
	f.supStatus = supReplies(&asked, supActiveReply)
	f.reap(f.main, Request{DryRun: true})
	f.wantOut("crew reap: keeping feat/r — an engine is still running there (headless: running/active)")
	f.noKill()
	if len(asked) != 1 {
		t.Fatalf("status asked %d times, want 1", len(asked))
	}
}

func TestHeadlessPendingSecondSampleKept(t *testing.T) {
	f, _ := headlessFx(t)
	var asked []string
	f.supStatus = supReplies(&asked, supIdleReply, supPendingReply)
	f.reap(f.main, Request{DryRun: true})
	f.wantOut("crew reap: keeping feat/r — headless: running/idle, 1 pending")
	f.noKill()
	if len(asked) != 2 {
		t.Fatalf("status asked %d times, want 2", len(asked))
	}
}

func TestHeadlessStatusErrorKept(t *testing.T) {
	f, _ := headlessFx(t)
	var asked []string
	f.supStatus = supReplies(&asked, errors.New("connection refused"))
	f.reap(f.main, Request{DryRun: true})
	f.wantOut("crew reap: keeping feat/r — an engine is still running there (headless: status unavailable)")
	f.noKill()
}

func TestFramesBusyHeadless(t *testing.T) {
	occ := []Occupant{{Window: "@1", Name: "w", Pane: "%1", Command: "crew", Engine: true,
		Panes: []PaneCmd{{Pane: "%1", Command: "crew", Stamp: "/s/sup.json"}}}}
	tests := []struct {
		name    string
		replies []any
		why     string
		busy    bool
		asks    int
		sleeps  int
	}{
		{"idle on both samples", []any{supIdleReply, supIdleReply}, "", false, 2, 1},
		{"active on the first", []any{supActiveReply}, "%1 is not idle (headless: running/active)", true, 1, 0},
		{"pending on the second", []any{supIdleReply, supPendingReply}, "%1 is not idle (headless: running/idle, 1 pending)", true, 2, 1},
		{"status error", []any{errors.New("refused")}, "%1 is not idle (headless: status unavailable)", true, 1, 0},
		{"refusal", []any{supctl.Reply{Error: "nope"}}, "%1 is not idle (headless: status unavailable)", true, 1, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var asked []string
			sleeps := 0
			tm := &tmuxtest.Fake{}
			p := Probes{Tmux: tm, Sleep: func(time.Duration) { sleeps++ }, supStatus: supReplies(&asked, tc.replies...)}
			why, busy := framesBusy(context.Background(), p, occ, false)
			if why != tc.why || busy != tc.busy {
				t.Fatalf("framesBusy = %q, %v; want %q, %v", why, busy, tc.why, tc.busy)
			}
			if len(asked) != tc.asks || sleeps != tc.sleeps {
				t.Fatalf("asked %q, slept %d; want %d asks, %d sleeps", asked, sleeps, tc.asks, tc.sleeps)
			}
			if calls := tm.Calls(); len(calls) != 0 {
				t.Fatalf("a headless pane was captured: %q", calls)
			}
		})
	}
}
