package reap

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/remote"
	"github.com/noamsto/dispatcher/crew/internal/roster"
)

const remoteHost = "tp-g6"

func remoteDispatchRow(crew string, ts int64, extra string) string {
	return `{"ts":` + itoa(ts) + `,"crew_id":"` + crew + `","kind":"dispatch","branch":"` + rb + `","host":"` + remoteHost + `","remote":true,"name":"tan"` + extra + `}`
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// remoteFx is a repo whose bus holds one remote dispatch and nothing else.
func remoteFx(t *testing.T, prState string) *fx {
	t.Helper()
	f := newFx(t)
	f.bus(remoteDispatchRow("c1", (nowUnix-100)*1000, ""))
	list := "pr list --head " + rb + " --state all --json url,state,headRefOid,isCrossRepository"
	switch prState {
	case "":
		f.gh[list] = "[]"
	default:
		f.gh[list] = `[{"url":"` + prURL + `","state":"` + prState + `","headRefOid":"abc","isCrossRepository":false}]`
		f.gh["pr view "+prURL+" --json state --jq .state"] = prState
		f.gh["pr view "+prURL+" --json closedAt --jq .closedAt"] = time.Unix(nowUnix-50, 0).UTC().Format(time.RFC3339)
	}
	return f
}

// remoteReap runs reap with a probe answering up for every host, counting calls.
func (f *fx) remoteReap(req Request, up bool, probes *int) int {
	f.t.Helper()
	f.stdout.Reset()
	f.stderr.Reset()
	o := f.opts()
	o.RemoteProbe = func(_ context.Context, dir, host, crew string) bool {
		*probes++
		if host != remoteHost || crew != "c1" || dir != f.main {
			f.t.Errorf("probe(dir=%q, host=%q, crew=%q)", dir, host, crew)
		}
		return up
	}
	return Run(context.Background(), req, f.paths, f.main, &f.stdout, &f.stderr, o)
}

func (f *fx) reapKindRows() []map[string]any {
	f.t.Helper()
	var rows []map[string]any
	for _, line := range f.appended {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			f.t.Fatal(err)
		}
		if m["kind"] == "reap" {
			rows = append(rows, m)
		}
	}
	return rows
}

func TestRemoteRetire(t *testing.T) {
	for _, state := range []string{"MERGED", "CLOSED"} {
		t.Run(state, func(t *testing.T) {
			f := remoteFx(t, state)
			var probes int
			if rc := f.remoteReap(Request{}, false, &probes); rc != 0 {
				t.Fatalf("rc=%d %s", rc, f.stderr.String())
			}
			rows := f.reapKindRows()
			if len(rows) != 1 {
				t.Fatalf("rows %v", f.appended)
			}
			row := rows[0]
			if row["branch"] != rb || row["crew_id"] != "c1" || row["pr"] != prURL || row["pr_state"] != state ||
				row["detail"] != "host unreachable; remote worktree left" || row["repo"] != repoTag(f.paths.Common) {
				t.Fatalf("row %v", row)
			}
			if !strings.Contains(f.stdout.String(), "crew reap: retired "+rb+" (PR "+state+"; host unreachable; remote worktree left)") {
				t.Fatalf("stdout %q", f.stdout.String())
			}
			// The row leaves the crew's remote workers, and with it the roster.
			events := append(mustEvents(t, f.paths.Log), bus.EventsFromLines(f.appended)...)
			if ws := remote.RemoteWorkers(events, "c1"); len(ws) != 0 {
				t.Fatalf("still a remote worker: %v", ws)
			}
			if got := roster.MergeRemote(context.Background(), nil, events, "c1", nil); len(got) != 0 {
				t.Fatalf("roster rows: %v", got)
			}
		})
	}
}

func TestRemoteKept(t *testing.T) {
	for _, tc := range []struct {
		name, pr string
		up       bool
		probes   int
	}{
		{"open PR", "OPEN", false, 0},
		{"no PR", "", false, 0},
		{"reachable host", "MERGED", true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := remoteFx(t, tc.pr)
			var probes int
			f.remoteReap(Request{}, tc.up, &probes)
			if len(f.reapKindRows()) != 0 {
				t.Fatalf("retired: %v", f.appended)
			}
			if probes != tc.probes {
				t.Fatalf("probes = %d, want %d", probes, tc.probes)
			}
		})
	}
}

// A branch name reused after an old PR landed: the PR closed before this
// dispatch, so the live worker stays.
func TestRemoteOldPRKeepsReusedBranch(t *testing.T) {
	f := remoteFx(t, "MERGED")
	f.gh["pr view "+prURL+" --json closedAt --jq .closedAt"] = time.Unix(nowUnix-1000, 0).UTC().Format(time.RFC3339)
	var probes int
	f.remoteReap(Request{}, false, &probes)
	if probes != 0 || len(f.reapKindRows()) != 0 {
		t.Fatalf("probes=%d rows=%v", probes, f.appended)
	}
}

func TestRemoteUnreadableClosedAtKeeps(t *testing.T) {
	f := remoteFx(t, "MERGED")
	f.ghFail["pr view "+prURL+" --json closedAt --jq .closedAt"] = true
	var probes int
	f.remoteReap(Request{}, false, &probes)
	if probes != 0 || len(f.reapKindRows()) != 0 {
		t.Fatalf("probes=%d rows=%v", probes, f.appended)
	}
}

func TestRemoteAppendFailureReported(t *testing.T) {
	f := remoteFx(t, "MERGED")
	f.appendErr = errors.New("disk full")
	var probes int
	f.remoteReap(Request{}, false, &probes)
	if !strings.Contains(f.stderr.String(), "could not record the retirement of "+rb+": disk full") || strings.Contains(f.stdout.String(), "retired") {
		t.Fatalf("stdout %q stderr %q", f.stdout.String(), f.stderr.String())
	}
}

func TestRemoteUnknownReachabilityKeeps(t *testing.T) {
	f := remoteFx(t, "MERGED")
	f.reap(f.main, Request{})
	if len(f.reapKindRows()) != 0 {
		t.Fatalf("nil probe retired: %v", f.appended)
	}
}

func TestRemoteLocalDispatchUntouched(t *testing.T) {
	f := remoteFx(t, "MERGED")
	f.bus(`{"ts":1,"crew_id":"c1","kind":"dispatch","branch":"` + rb + `","host":"` + remoteHost + `"}`)
	var probes int
	f.remoteReap(Request{}, false, &probes)
	if probes != 0 || len(f.reapKindRows()) != 0 {
		t.Fatalf("probes=%d rows=%v", probes, f.appended)
	}
}

func TestRemoteDryRun(t *testing.T) {
	f := remoteFx(t, "MERGED")
	var probes int
	f.remoteReap(Request{DryRun: true}, false, &probes)
	if len(f.appended) != 0 {
		t.Fatalf("dry-run wrote %v", f.appended)
	}
	if !strings.Contains(f.stdout.String(), "crew reap: would retire "+rb+" (PR MERGED; host unreachable; remote worktree left)") {
		t.Fatalf("stdout %q", f.stdout.String())
	}
}

func TestRemoteJSONSkipsProbe(t *testing.T) {
	f := remoteFx(t, "MERGED")
	var probes int
	f.remoteReap(Request{DryRun: true, JSON: true}, false, &probes)
	if probes != 0 {
		t.Fatalf("--json probed %d hosts", probes)
	}
}

// After retirement a second pass does nothing, a reachable host's reply adds no
// row, and only a newer remote dispatch brings the branch back.
func TestRemoteRetiredStaysRetired(t *testing.T) {
	f := remoteFx(t, "MERGED")
	var probes int
	f.remoteReap(Request{}, false, &probes)
	retired := f.appended[0]
	f.bus(remoteDispatchRow("c1", (nowUnix-100)*1000, ""), retired)
	f.appended = nil
	f.remoteReap(Request{}, false, &probes)
	if len(f.appended) != 0 {
		t.Fatalf("second pass wrote %v", f.appended)
	}

	events := mustEvents(t, f.paths.Log)
	reply := func(_ context.Context, _ string, _ []string, stdout, _ io.Writer) int {
		_, _ = stdout.Write([]byte(`[{"branch":"` + rb + `","state":"working"}]`))
		return 0
	}
	if got := roster.MergeRemote(context.Background(), nil, events, "c1", reply); len(got) != 0 {
		t.Fatalf("relayed row resurrected the branch: %v", got)
	}

	f.bus(remoteDispatchRow("c1", (nowUnix-100)*1000, ""), retired, remoteDispatchRow("c1", (nowUnix+100)*1000, ""))
	events = mustEvents(t, f.paths.Log)
	if ws := remote.RemoteWorkers(events, "c1"); len(ws) != 1 {
		t.Fatalf("re-dispatch not followed: %v", ws)
	}
}

// A layout-2 crew's retirement lands in its own log, the one crew roster reads.
func TestRemoteRetireLayout2(t *testing.T) {
	l := newL2(t)
	l.crewRows(`{"ts":` + itoa((nowUnix-100)*1000) + `,"crew_id":"c2","kind":"dispatch","branch":"` + rb + `","repo":"` + l.tag + `","host":"` + remoteHost + `","remote":true,"name":"tan"}`)
	list := "pr list --head " + rb + " --state all --json url,state,headRefOid,isCrossRepository"
	l.gh[list] = `[{"url":"` + prURL + `","state":"MERGED","headRefOid":"abc","isCrossRepository":false}]`
	l.gh["pr view "+prURL+" --json state --jq .state"] = "MERGED"
	l.gh["pr view "+prURL+" --json closedAt --jq .closedAt"] = time.Unix(nowUnix-50, 0).UTC().Format(time.RFC3339)
	o := l.options()
	o.RemoteProbe = func(context.Context, string, string, string) bool { return false }
	if rc := Run(context.Background(), Request{}, l.paths, l.main, &l.stdout, &l.stderr, o); rc != 0 {
		t.Fatalf("rc=%d %s", rc, l.stderr.String())
	}
	var found bool
	for _, row := range l.rows {
		if strings.Contains(row[1], `"kind":"reap"`) && strings.Contains(row[1], "host unreachable") {
			found = true
			if row[0] != l.crewLog {
				t.Fatalf("row appended to %s, want %s", row[0], l.crewLog)
			}
		}
	}
	if !found {
		t.Fatalf("no retirement row: %v", l.rows)
	}
}

func mustEvents(t *testing.T, log string) []bus.Event {
	t.Helper()
	ev, err := bus.ReadEvents(log)
	if err != nil {
		t.Fatal(err)
	}
	return ev
}
