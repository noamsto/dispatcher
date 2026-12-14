package verify

import (
	"slices"
	"strings"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/acceptance"
	"github.com/noamsto/dispatcher/crew/internal/bus"
)

const (
	crewID = "c1"
	branch = "feat/x"
	sess   = "worker:feat/x#s1-1"
	head   = "abc123"
)

const gateDoc = "## Acceptance\n\n- AC1: `true` passes\n- AC2: `rg foo` prints nothing (exit 1)\n- AC3: reads well\n"

func vrow(from string, b Body) string {
	return encodeLine(row{TS: b.Run, CrewID: crewID, From: from, To: "dispatcher:" + crewID, Kind: bus.KindVerify, Body: b})
}

// passRun is a complete passing run of gateDoc's runnable items stamped run.
func passRun(from string, run int64, items []acceptance.Item) []string {
	sha := acceptance.ItemsHash(items)
	var lines []string
	for _, it := range acceptance.Runnable(items) {
		lines = append(lines, vrow(from, Body{Run: run, Head: head, TaskSHA: sha, ID: it.ID, Result: "pass"}))
	}
	return append(lines, vrow(from, Body{Run: run, Head: head, TaskSHA: sha, ID: RunID, Result: "pass"}))
}

func TestGate(t *testing.T) {
	items := acceptance.Parse(gateDoc)
	sha := acceptance.ItemsHash(items)
	changed := acceptance.Parse(strings.Replace(gateDoc, "`true`", "`true 1`", 1))
	fail := func(from string, run int64, id, result string) string {
		return vrow(from, Body{Run: run, Head: head, TaskSHA: sha, ID: id, Result: result})
	}
	// failRun is a complete run where AC1 passes and AC2 ends result.
	failRun := func(from string, run int64, result string) []string {
		return []string{fail(from, run, "AC1", "pass"), fail(from, run, "AC2", result), fail(from, run, RunID, "fail")}
	}
	waive := func(from, to, body string) string {
		return encodeLine(map[string]any{"ts": 9, "crew_id": crewID, "from": from, "to": to, "kind": "msg", "body": body})
	}

	cases := []struct {
		name   string
		lines  []string
		head   string
		items  []acceptance.Item
		want   string // "" passes; else a substring of the refusal
		waived []string
	}{
		{name: "all pass", lines: passRun(sess, 100, items)},
		{name: "no run", want: "run crew verify"},
		{name: "one fail row names the id", lines: []string{
			fail(sess, 100, "AC1", "pass"), fail(sess, 100, "AC2", "fail"), fail(sess, 100, RunID, "fail"),
		}, want: "AC2 failed in the latest crew verify"},
		{name: "timeout names the id", lines: []string{
			fail(sess, 100, "AC1", "timeout"),
		}, want: "AC1 timed out"},
		{name: "head moved", lines: passRun(sess, 100, items), head: "def456", want: "head moved since the last crew verify (abc123→def456): re-run crew verify"},
		{name: "incomplete: no _run row", lines: passRun(sess, 100, items)[:2], want: "incomplete"},
		{name: "dirty", lines: append(passRun(sess, 100, items)[:2], fail(sess, 100, RunID, "dirty")), want: "dirty"},
		{name: "task sha mismatch", lines: passRun(sess, 100, items), items: changed, want: "task acceptance changed"},
		{name: "latest run decides", lines: append(passRun(sess, 100, items), fail(sess, 200, "AC1", "fail")), want: "AC1 failed"},
		{name: "a later pass clears an earlier fail", lines: append([]string{fail(sess, 100, "AC1", "fail")}, passRun(sess, 200, items)...)},
		{name: "other branch with the prefix ignored", lines: append(passRun(sess, 100, items), fail("worker:feat/x-x#s1-1", 200, "AC1", "fail"))},
		{name: "other branch only", lines: passRun("worker:feat/x-x#s1-1", 100, items), want: "run crew verify"},
		{name: "earlier session of the branch counts", lines: passRun("worker:feat/x#s0-1", 100, items)},
		{name: "branch-only from counts", lines: passRun("worker:feat/x", 100, items)},
		{name: "other crew ignored", lines: append(passRun(sess, 100, items), strings.Replace(fail(sess, 200, "AC1", "fail"), `"crew_id":"c1"`, `"crew_id":"c2"`, 1))},
		{name: "a dispatcher waiver clears a failed item", lines: append(failRun(sess, 100, "fail"), waive("dispatcher:"+crewID, sess, "waive AC2")), waived: []string{"AC2"}},
		{name: "a dispatcher waiver clears a timed-out item", lines: append(failRun(sess, 100, "timeout"), waive("dispatcher:"+crewID, sess, "waive AC2")), waived: []string{"AC2"}},
		{name: "a worker-sent waiver is refused", lines: append(failRun(sess, 100, "fail"), waive(sess, "dispatcher:"+crewID, "waive AC2"), waive(sess, sess, "waive AC2")), want: "AC2 failed"},
		{name: "a waiver from another crew's dispatcher is refused", lines: append(failRun(sess, 100, "fail"), waive("dispatcher:c2", sess, "waive AC2")), want: "AC2 failed"},
		{name: "a waiver to an earlier session is refused", lines: append(failRun(sess, 100, "fail"), waive("dispatcher:"+crewID, "worker:feat/x#s0-1", "waive AC2")), want: "AC2 failed"},
		{name: "a waiver naming another item is refused", lines: append(failRun(sess, 100, "fail"), waive("dispatcher:"+crewID, sess, "waive AC1")), want: "AC2 failed"},
		{name: "a waiver does not clear a dirty run", lines: append(append(failRun(sess, 100, "fail")[:2], fail(sess, 100, RunID, "dirty")), waive("dispatcher:"+crewID, sess, "waive AC2")), want: "dirty"},
		{name: "a waiver does not clear a git status failure", lines: append(append(failRun(sess, 100, "fail")[:2], vrow(sess, Body{Run: 100, Head: head, TaskSHA: sha, ID: RunID, Result: "fail", Tail: "git status: boom"})), waive("dispatcher:"+crewID, sess, "waive AC2")), want: "ended fail"},
		{name: "a waiver does not clear a moved head", lines: append(failRun(sess, 100, "fail"), waive("dispatcher:"+crewID, sess, "waive AC2")), head: "def456", want: "head moved"},
		{name: "torn line skipped", lines: append([]string{`{"kind":"verify",`}, passRun(sess, 100, items)...)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := GateInput{Lines: tc.lines, Crew: crewID, From: sess, Head: head, Items: items}
			if tc.head != "" {
				in.Head = tc.head
			}
			if tc.items != nil {
				in.Items = tc.items
			}
			got, waived := Gate(in)
			switch {
			case tc.want == "" && got != "":
				t.Errorf("refused: %q", got)
			case tc.want != "" && !strings.Contains(got, tc.want):
				t.Errorf("got %q, want it to contain %q", got, tc.want)
			case !slices.Equal(waived, tc.waived):
				t.Errorf("waived = %q, want %q", waived, tc.waived)
			}
		})
	}
}

func TestFailingRuns(t *testing.T) {
	items := acceptance.Parse(gateDoc)
	failing := func(run int64) []string {
		return []string{
			vrow(sess, Body{Run: run, ID: "AC1", Result: "pass"}),
			vrow(sess, Body{Run: run, ID: "AC2", Result: "fail"}),
			vrow(sess, Body{Run: run, ID: RunID, Result: "fail"}),
		}
	}
	var five []string
	for run := int64(1); run <= 5; run++ {
		five = append(five, failing(run)...)
	}
	dispatcherMsg := encodeLine(map[string]any{"ts": 9, "crew_id": crewID, "from": "dispatcher:" + crewID, "to": sess, "kind": "msg", "body": "try X"})
	otherMsg := encodeLine(map[string]any{"ts": 9, "crew_id": crewID, "from": "dispatcher:" + crewID, "to": "worker:other#s1-1", "kind": "msg", "body": "hi"})

	bareMsg := encodeLine(map[string]any{"ts": 9, "crew_id": crewID, "from": "dispatcher:" + crewID, "to": "worker:feat/x", "kind": "msg", "body": "hi"})
	prefixMsg := encodeLine(map[string]any{"ts": 9, "crew_id": crewID, "from": "dispatcher:" + crewID, "to": "worker:feat/xy#s1-1", "kind": "msg", "body": "hi"})

	cases := []struct {
		name  string
		lines []string
		want  int
	}{
		{name: "five failing runs", lines: five, want: 5},
		{name: "a dispatcher msg resets", lines: append(append([]string{}, five...), dispatcherMsg), want: 0},
		{name: "runs after the msg count", lines: append(append(append([]string{}, five...), dispatcherMsg), failing(6)...), want: 1},
		{name: "a msg to another session does not reset", lines: append(append([]string{}, five...), otherMsg), want: 5},
		{name: "incomplete run of passes not counted", lines: []string{vrow(sess, Body{Run: 1, ID: "AC1", Result: "pass"})}, want: 0},
		{name: "passing run not counted", lines: passRun(sess, 1, items), want: 0},
		{name: "dirty run counted", lines: []string{vrow(sess, Body{Run: 1, ID: "AC1", Result: "pass"}), vrow(sess, Body{Run: 1, ID: RunID, Result: "dirty"})}, want: 1},
		{name: "fresh session of the branch counts", lines: []string{vrow("worker:feat/x#s0-1", Body{Run: 1, ID: "AC1", Result: "fail"}), vrow(sess, Body{Run: 2, ID: "AC1", Result: "fail"})}, want: 2},
		{name: "a reply to the bare worker resets", lines: append(append([]string{}, five...), bareMsg), want: 0},
		{name: "other branch not counted", lines: []string{vrow("worker:feat/y#s0-1", Body{Run: 1, ID: "AC1", Result: "fail"})}, want: 0},
		{name: "a prefix branch does not reset", lines: append(append([]string{}, five...), prefixMsg), want: 5},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := failingRuns(tc.lines, crewID, "feat/x"); got != tc.want {
				t.Errorf("failingRuns = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestBranchOf(t *testing.T) {
	cases := []struct {
		from, want string
		ok         bool
	}{
		{"worker:feat/x#s1-1", "feat/x", true},
		{"worker:feat/x", "feat/x", true},
		{"worker:", "", false},
		{"worker:a/../b", "", false},
		{"worker:a//b#s1-1", "", false},
		{"role:feat/x", "", false},
	}
	for _, tc := range cases {
		got, ok := BranchOf(tc.from)
		if got != tc.want || ok != tc.ok {
			t.Errorf("BranchOf(%q) = %q, %v; want %q, %v", tc.from, got, ok, tc.want, tc.ok)
		}
	}
}

func TestLedgerIDs(t *testing.T) {
	items := acceptance.Parse("## Acceptance\n\n- AC1: `true` passes\n- AC2: `true` passes\n- AC3: (manual: look at it)\n")
	verified, manual := LedgerIDs(items, []string{"ac2"})
	if !slices.Equal(verified, []string{"AC1"}) || !slices.Equal(manual, []string{"AC3", "ac2"}) {
		t.Errorf("LedgerIDs = %q, %q", verified, manual)
	}
}
