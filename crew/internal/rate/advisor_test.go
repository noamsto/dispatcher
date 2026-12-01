package rate

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var advisorMsgSeq int

func advisorIter(in, out int) string {
	advisorMsgSeq++
	return advisorMsg(fmt.Sprintf("msg_%d", advisorMsgSeq), in, out)
}

func advisorMsg(id string, in, out int) string {
	return fmt.Sprintf(`{"type":"assistant","requestId":"req_`+id+`","message":{"id":%q,"role":"assistant","usage":{"input_tokens":3,"iterations":[{"type":"message","model":"claude-sonnet-5-5","input_tokens":3,"output_tokens":9},{"type":"advisor_message","model":"claude-opus-5-5","input_tokens":%d,"output_tokens":%d}]}}}`, id, in, out)
}

func costState(usd map[string]float64) string {
	var parts []string
	for m, c := range usd {
		parts = append(parts, fmt.Sprintf(`%q:{"inputTokens":1,"costUSD":%v}`, m, c))
	}
	return `{"type":"cost-state","modelUsage":{` + strings.Join(parts, ",") + `}}`
}

// advisorSweep is a sweep whose transcript root is a temp dir.
type advisorSweep struct {
	*sweepFixture
	root string
}

func newAdvisorSweep(t *testing.T) *advisorSweep {
	t.Helper()
	f := newSweepFixture(t)
	root := t.TempDir()
	f.env = map[string]string{"CREW_CLAUDE_PROJECTS": root}
	return &advisorSweep{f, root}
}

func (a *advisorSweep) transcript(sid string, lines ...string) string {
	a.t.Helper()
	dir := filepath.Join(a.root, "-repo-slug")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		a.t.Fatal(err)
	}
	p := filepath.Join(dir, sid+".jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		a.t.Fatal(err)
	}
	return p
}

func (a *advisorSweep) advised(branch string, ts int64, sid, advisor string) {
	a.event(fmt.Sprintf(`{"ts":%d,"crew_id":"c1","kind":"dispatch","branch":%q,"engine":"claude","model":"sonnet","tier":"standard","effort":"medium","advisor":%q,"engine_session":%q,"title":"t"}`,
		ts, branch, advisor, sid))
}

func advNum(t *testing.T, row map[string]any, k string) float64 {
	t.Helper()
	v, ok := row[k].(float64)
	if !ok {
		t.Fatalf("%s = %v (%T), want number", k, row[k], row[k])
	}
	return v
}

func TestAdvisorUsageMeasured(t *testing.T) {
	a := newAdvisorSweep(t)
	a.advised("b", 1000, "sid-1", "opus")
	a.status("worker:b", 2000, "done")
	a.transcript("sid-1",
		`{"type":"system"}`, // valid JSON, not an assistant/cost-state marker: skipped
		`{"type":"assistant","message":{"usage":{"iterations":[{"type":"advisor_message","model":"x","input_tokens":"many"}]}}}`,
		`{"type":"user","message":{"usage":{"iterations":[{"type":"advisor_message","input_tokens":99}]}}}`,
		advisorIter(100, 10),
		advisorIter(200, 20),
		costState(map[string]float64{"claude-sonnet-5-5": 1}),
		costState(map[string]float64{"claude-sonnet-5-5": 2, "claude-opus-5-5": 1}),
	)
	a.sweep()

	row := a.row("b")
	if row["advisor_burn"] != "measured" || row["advisor_model"] != "claude-opus-5-5" {
		t.Fatalf("row = %v", row)
	}
	for k, want := range map[string]float64{
		"advisor_calls": 2, "advisor_input_tokens": 300, "advisor_output_tokens": 30, "advisor_cost_usd": 1,
		// weight 2 x 1000ms wall = 2000, plus 1/2 of it for the advisor's USD.
		"cost_proxy": 3000,
	} {
		if got := advNum(t, row, k); got != want {
			t.Errorf("%s = %v, want %v", k, got, want)
		}
	}

	before := len(a.rows())
	a.sweep()
	if after := len(a.rows()); after != before {
		t.Errorf("second sweep appended %d rows", after-before)
	}
}

func TestAdvisorUsageZeroCalls(t *testing.T) {
	a := newAdvisorSweep(t)
	a.advised("b", 1000, "sid-1", "opus")
	a.status("worker:b", 2000, "done")
	a.transcript("sid-1", `{"type":"assistant","message":{"usage":{"iterations":[]}}}`)
	a.sweep()

	row := a.row("b")
	if row["advisor_burn"] != "measured" || advNum(t, row, "advisor_calls") != 0 || advNum(t, row, "cost_proxy") != 2000 {
		t.Errorf("row = %v", row)
	}
}

func TestAdvisorUsageMissingTranscriptStaysUnmeasured(t *testing.T) {
	a := newAdvisorSweep(t)
	a.advised("b", 1000, "sid-1", "opus")
	a.status("worker:b", 2000, "done")
	a.sweep()

	row := a.row("b")
	if row["advisor_burn"] != "unmeasured" {
		t.Errorf("advisor_burn = %v", row["advisor_burn"])
	}
	if _, ok := row["advisor_calls"]; ok {
		t.Errorf("row carries advisor_calls: %v", row)
	}
}

func TestAdvisorUsageEmptyHomeStaysUnmeasured(t *testing.T) {
	a := newAdvisorSweep(t)
	a.env = map[string]string{}
	a.advised("b", 1000, "sid-1", "opus")
	a.status("worker:b", 2000, "done")
	a.sweep()
	if got := a.row("b")["advisor_burn"]; got != "unmeasured" {
		t.Errorf("advisor_burn = %v", got)
	}
}

func TestAdvisorUsageSameModelIsPartial(t *testing.T) {
	a := newAdvisorSweep(t)
	a.advised("b", 1000, "sid-1", "sonnet")
	a.status("worker:b", 2000, "done")
	a.transcript("sid-1",
		strings.Replace(advisorIter(100, 10), "claude-opus-5-5", "claude-sonnet-5-5", 1),
		costState(map[string]float64{"claude-sonnet-5-5": 2}),
	)
	a.sweep()

	row := a.row("b")
	if row["advisor_burn"] != "partial" || row["advisor_cost_usd"] != nil || advNum(t, row, "advisor_input_tokens") != 100 || advNum(t, row, "cost_proxy") != 2000 {
		t.Errorf("row = %v", row)
	}
}

func TestAdvisorUsageSessionWithoutCostStateIsPartial(t *testing.T) {
	a := newAdvisorSweep(t)
	a.advised("b", 1000, "sid-1", "opus")
	a.event(`{"ts":1500,"crew_id":"c1","kind":"resume","branch":"b","engine_session":"sid-2"}`)
	a.status("worker:b", 2000, "done")
	a.transcript("sid-1", advisorIter(100, 10),
		costState(map[string]float64{"claude-sonnet-5-5": 2, "claude-opus-5-5": 1}))
	a.transcript("sid-2", advisorIter(50, 5))
	a.sweep()

	row := a.row("b")
	if row["advisor_burn"] != "partial" || row["advisor_cost_usd"] != nil || advNum(t, row, "advisor_input_tokens") != 150 || advNum(t, row, "cost_proxy") != 2000 {
		t.Errorf("row = %v", row)
	}
}

func TestAdvisorUsageMixedAdvisorModelIsPartial(t *testing.T) {
	a := newAdvisorSweep(t)
	a.advised("b", 1000, "sid-1", "opus")
	a.status("worker:b", 2000, "done")
	a.transcript("sid-1", advisorIter(100, 10),
		strings.Replace(advisorIter(50, 5), "claude-opus-5-5", "claude-opus-4-1", 1),
		costState(map[string]float64{"claude-sonnet-5-5": 2, "claude-opus-5-5": 1}))
	a.sweep()

	row := a.row("b")
	if row["advisor_burn"] != "partial" || row["advisor_cost_usd"] != nil || advNum(t, row, "advisor_input_tokens") != 150 || advNum(t, row, "cost_proxy") != 2000 {
		t.Errorf("row = %v", row)
	}
}

func TestAdvisorUsageSessionsAcrossRows(t *testing.T) {
	a := newAdvisorSweep(t)
	a.advised("b", 1000, "sid-1", "opus")
	a.event(`{"ts":1500,"crew_id":"c1","kind":"resume","branch":"b","engine_session":"sid-1"}`)
	a.event(`{"ts":1600,"crew_id":"c1","kind":"resume","branch":"b","engine_session":"sid-2"}`)
	a.status("worker:b", 2000, "done")
	a.advised("b", 3000, "sid-3", "opus")
	a.status("worker:b", 4000, "done")
	a.transcript("sid-1", advisorIter(100, 10))
	a.transcript("sid-2", advisorIter(50, 5))
	a.transcript("sid-3", advisorIter(7000, 700))
	a.sweep()

	var first map[string]any
	for _, r := range a.folded() {
		if advNum(t, r, "t0_ms") == 1000 {
			first = r
		}
	}
	if advNum(t, first, "advisor_calls") != 2 || advNum(t, first, "advisor_input_tokens") != 150 {
		t.Errorf("first run = %v", first)
	}
}

func TestAdvisorUsageKeptWhenTranscriptVanishes(t *testing.T) {
	a := newAdvisorSweep(t)
	a.advised("b", 1000, "sid-1", "opus")
	a.status("worker:b", 2000, "done")
	p := a.transcript("sid-1", advisorIter(100, 10),
		costState(map[string]float64{"claude-sonnet-5-5": 2, "claude-opus-5-5": 1}))
	a.sweep()
	want := a.row("b")
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	before := len(a.rows())
	a.sweep()
	if after := len(a.rows()); after != before {
		t.Errorf("sweep appended %d rows after transcript vanished", after-before)
	}
	got := a.row("b")
	if got["advisor_burn"] != "measured" || got["cost_proxy"] != want["cost_proxy"] {
		t.Errorf("row = %v, want %v", got, want)
	}
}

func TestAdvisorUsageRefusesTraversalSession(t *testing.T) {
	a := newAdvisorSweep(t)
	outside := filepath.Join(filepath.Dir(a.root), "evil.jsonl")
	if err := os.WriteFile(outside, []byte(advisorIter(1, 1)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(a.root, "p"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, ok := findTranscript(a.root, "../../evil"); ok {
		t.Fatal("traversal sid resolved")
	}
	a.advised("b", 1000, "../../evil", "opus")
	a.status("worker:b", 2000, "done")
	a.sweep()
	if got := a.row("b")["advisor_burn"]; got != "unmeasured" {
		t.Errorf("advisor_burn = %v", got)
	}
}

func TestAdvisorUsageCountsEachMessageOnce(t *testing.T) {
	a := newAdvisorSweep(t)
	a.advised("b", 1000, "sid-1", "opus")
	a.status("worker:b", 2000, "done")
	line := advisorMsg("m1", 100, 10)
	a.transcript("sid-1", line, line, line, advisorMsg("m2", 5, 1))
	a.sweep()

	row := a.row("b")
	if advNum(t, row, "advisor_calls") != 2 || advNum(t, row, "advisor_input_tokens") != 105 || advNum(t, row, "advisor_output_tokens") != 11 {
		t.Errorf("row = %v", row)
	}
}

func TestAdvisorUsageSubagentOnAdvisorModelIsPartial(t *testing.T) {
	a := newAdvisorSweep(t)
	a.advised("b", 1000, "sid-1", "opus")
	a.status("worker:b", 2000, "done")
	p := a.transcript("sid-1", advisorIter(100, 10),
		costState(map[string]float64{"claude-sonnet-5-5": 2, "claude-opus-5-5": 1}))
	sub := filepath.Join(strings.TrimSuffix(p, ".jsonl"), "subagents")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "agent-1.jsonl"),
		[]byte(`{"type":"assistant","message":{"model":"claude-opus-5-5"}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	a.sweep()

	row := a.row("b")
	if row["advisor_burn"] != "partial" || row["advisor_cost_usd"] != nil || advNum(t, row, "advisor_input_tokens") != 100 || advNum(t, row, "cost_proxy") != 2000 {
		t.Errorf("row = %v", row)
	}
}

func TestAdvisorCarryForwardProxy(t *testing.T) {
	for _, tc := range []struct {
		name  string
		costs map[string]float64
		burn  string
		want  float64
	}{
		{"partial keeps the fresh proxy", map[string]float64{"claude-opus-5-5": 1}, "partial", 4000},
		{"measured adds the stored share to the fresh base", map[string]float64{"claude-sonnet-5-5": 2, "claude-opus-5-5": 1}, "measured", 5000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newAdvisorSweep(t)
			a.advised("b", 1000, "sid-1", "opus")
			a.status("worker:b", 2000, "done")
			p := a.transcript("sid-1", advisorIter(100, 10), costState(tc.costs))
			a.sweep()
			if got := a.row("b"); got["advisor_burn"] != tc.burn {
				t.Fatalf("first row = %v", got)
			}
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
			a.status("worker:b", 3000, "done")
			a.sweep()

			row := a.row("b")
			if row["advisor_burn"] != tc.burn || advNum(t, row, "cost_proxy") != tc.want {
				t.Errorf("row = %v, want cost_proxy %v", row, tc.want)
			}
		})
	}
}
