package rate

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// claudeAssistant is one claude transcript assistant line. Claude writes one
// line per content block and repeats the message's usage on every line, so a
// caller can pass the same line twice to prove the (message.id, requestId)
// dedupe.
func claudeAssistant(id, ts string, in, out, cacheRead, cacheWrite int) string {
	return claudeAssistantModel(id, ts, "", in, out, cacheRead, cacheWrite)
}

// claudeAssistantModel is claudeAssistant with the model the turn ran on: a
// claude assistant line carries it, and a subagent transcript's model is what
// makes an advisor cost unattributable.
func claudeAssistantModel(id, ts, model string, in, out, cacheRead, cacheWrite int) string {
	return fmt.Sprintf(`{"type":"assistant","timestamp":%q,"requestId":"req_%s","message":{"id":%q,"model":%q,"role":"assistant","usage":{"input_tokens":%d,"output_tokens":%d,"cache_read_input_tokens":%d,"cache_creation_input_tokens":%d,"iterations":[]}}}`,
		ts, id, id, model, in, out, cacheRead, cacheWrite)
}

// piAssistant is one pi transcript assistant message line.
func piAssistant(ts string, in, out, cacheRead, cacheWrite int) string {
	return fmt.Sprintf(`{"type":"message","timestamp":%q,"message":{"role":"assistant","usage":{"input":%d,"output":%d,"cacheRead":%d,"cacheWrite":%d}}}`, ts, in, out, cacheRead, cacheWrite)
}

// claudeSubagentTranscript writes one of a claude session's subagent
// transcripts: claude keeps them in a <sid>/subagents directory beside the
// lead <sid>.jsonl, in the same project directory.
func (a *advisorSweep) claudeSubagentTranscript(t *testing.T, sid, name string, lines ...string) string {
	t.Helper()
	dir := filepath.Join(a.root, "-repo-slug", sid, "subagents")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name+".jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func stamp(ms int64) string {
	return time.UnixMilli(ms).UTC().Format(time.RFC3339Nano)
}

// dispatchSession is a dispatch on a session-bearing engine with no advisor
// key, so the advisor gate leaves the row alone and only tokens/gaps move.
func (a *advisorSweep) dispatchSession(branch string, ts int64, engine, sid string) {
	a.event(fmt.Sprintf(`{"ts":%d,"crew_id":"c1","kind":"dispatch","branch":%q,"engine":%q,"model":"sonnet","tier":"standard","effort":"medium","engine_session":%q,"title":"t"}`,
		ts, branch, engine, sid))
}

// piTranscript writes a pi session under root/<project>/<ts>_<sid>.jsonl.
func piTranscript(t *testing.T, root, sid string, lines ...string) string {
	t.Helper()
	dir := filepath.Join(root, "-home-noams-repo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "2026-06-01T00-00-00-000Z_"+sid+".jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

var tokenKeys = []string{"token_input", "token_output", "token_cache_read", "token_cache_write"}

func requireTokens(t *testing.T, row map[string]any, want map[string]float64) {
	t.Helper()
	for _, k := range tokenKeys {
		w := want[k]
		if got := advNum(t, row, k); got != w {
			t.Errorf("%s = %v, want %v (row %v)", k, got, w, row)
		}
	}
}

func requireNoTokens(t *testing.T, row map[string]any) {
	t.Helper()
	for _, k := range tokenKeys {
		if v, ok := row[k]; ok {
			t.Errorf("%s = %v, want absent (row %v)", k, v, row)
		}
	}
}

func TestSweepRecordsClaudeTokens(t *testing.T) {
	a := newAdvisorSweep(t)
	a.dispatchSession("b", 1000, "claude", "sid-1")
	a.status("worker:b", 61000, "done")
	turn := claudeAssistant("m1", stamp(2000), 100, 20, 30, 40)
	a.transcript("sid-1",
		turn,
		turn, // same message written twice: counted once
		claudeAssistant("m2", stamp(3000), 1, 2, 3, 4),
	)
	a.sweep()

	requireTokens(t, a.row("b"), map[string]float64{
		"token_input": 101, "token_output": 22, "token_cache_read": 33, "token_cache_write": 44,
	})
}

// TestSweepRecordsClaudeSubagentTokens: a claude run's subagent transcripts
// sit in <sid>/subagents/ beside its lead transcript, and their tokens are the
// run's too, so the totals are lead + every subagent file (each still deduped
// within its own file). token_src says which definition the row's totals hold.
func TestSweepRecordsClaudeSubagentTokens(t *testing.T) {
	a := newAdvisorSweep(t)
	a.dispatchSession("b", 1000, "claude", "sid-1")
	a.status("worker:b", 61000, "done")
	turn := claudeAssistant("m1", stamp(2000), 100, 20, 30, 40)
	a.transcript("sid-1",
		turn,
		turn, // same message written twice: counted once
		claudeAssistant("m2", stamp(3000), 1, 2, 3, 4),
	)
	a.claudeSubagentTranscript(t, "sid-1", "agent-1",
		claudeAssistant("s1", stamp(2500), 5, 1, 0, 0),
	)
	a.claudeSubagentTranscript(t, "sid-1", "agent-2",
		claudeAssistant("s2", stamp(2600), 6, 2, 1, 1),
		claudeAssistant("s2", stamp(2600), 6, 2, 1, 1), // same message twice: counted once
	)
	a.sweep()

	row := a.row("b")
	requireTokens(t, row, map[string]float64{
		"token_input": 112, "token_output": 25, "token_cache_read": 34, "token_cache_write": 45,
	})
	if row["token_src"] != "lead+sub" {
		t.Errorf("token_src = %v, want \"lead+sub\" (row %v)", row["token_src"], row)
	}
}

// TestSweepTornSubagentTranscriptLeavesTokensUnknown: a subagent transcript is
// part of the run's usage, so a torn line in one makes the whole run's totals
// unknown rather than counting the readable files as if they were all of it.
func TestSweepTornSubagentTranscriptLeavesTokensUnknown(t *testing.T) {
	a := newAdvisorSweep(t)
	a.dispatchSession("b", 1000, "claude", "sid-1")
	a.status("worker:b", 61000, "done")
	a.transcript("sid-1", claudeAssistant("m1", stamp(2000), 100, 20, 30, 40))
	a.claudeSubagentTranscript(t, "sid-1", "agent-1",
		claudeAssistant("s1", stamp(2500), 5, 1, 0, 0),
		`{"type":"assistant","timestamp":"`, // torn: invalid JSON
	)
	a.sweep()

	row := a.row("b")
	requireNoTokens(t, row)
	if v, ok := row["token_src"]; ok {
		t.Errorf("token_src = %v, want absent with the totals unknown (row %v)", v, row)
	}
}

// TestSweepSubagentTokensBoundToRunWindow: the subagent transcripts are read
// through the same half-open window as the lead, so a superseded run's totals
// stop at its own next dispatch even though the shared session's subagent file
// keeps going.
func TestSweepSubagentTokensBoundToRunWindow(t *testing.T) {
	a := newAdvisorSweep(t)
	t0a := int64(1000)
	t0b := t0a + 10*minuteMs
	a.dispatchSession("b", t0a, "claude", "sid-1")
	a.dispatchSession("b", t0b, "claude", "sid-1")
	a.status("worker:b", t0b+9*minuteMs, "done")
	a.transcript("sid-1",
		claudeAssistant("mA", stamp(t0a+minuteMs), 10, 1, 2, 3),
		claudeAssistant("mB", stamp(t0b+minuteMs), 20, 2, 4, 6),
	)
	a.claudeSubagentTranscript(t, "sid-1", "agent-1",
		claudeAssistant("sA", stamp(t0a+2*minuteMs), 5, 1, 1, 1),
		claudeAssistant("sB", stamp(t0b+2*minuteMs), 700, 7, 7, 7), // the later run's turn
	)
	a.sweep()

	var first map[string]any
	for _, r := range a.folded() {
		if advNum(t, r, "t0_ms") == float64(t0a) {
			first = r
		}
	}
	if first == nil {
		t.Fatalf("folded rows = %v, want the first dispatch", a.folded())
	}
	requireTokens(t, first, map[string]float64{
		"token_input": 15, "token_output": 2, "token_cache_read": 3, "token_cache_write": 4,
	})
	if first["token_src"] != "lead+sub" {
		t.Errorf("token_src = %v, want \"lead+sub\" (row %v)", first["token_src"], first)
	}
}

func TestSweepRecordsMissingTranscriptTokensNull(t *testing.T) {
	a := newAdvisorSweep(t)
	a.dispatchSession("b", 1000, "claude", "sid-1")
	a.status("worker:b", 61000, "done")
	a.sweep()

	row := a.row("b")
	requireNoTokens(t, row)
	if got := advNum(t, row, "wall_clock_raw_ms"); got != advNum(t, row, "wall_clock_ms") {
		t.Errorf("wall_clock_raw_ms = %v, wall_clock_ms = %v", row["wall_clock_raw_ms"], row["wall_clock_ms"])
	}
}

func TestSweepRecordsPiTokens(t *testing.T) {
	a := newAdvisorSweep(t)
	piroot := t.TempDir()
	a.env["CREW_PI_SESSIONS"] = piroot
	a.dispatchSession("b", 1000, "pi", "sid-pi")
	a.status("worker:b", 61000, "done")
	piTranscript(t, piroot, "sid-pi",
		piAssistant(stamp(2000), 100, 20, 30, 40),
		piAssistant(stamp(3000), 1, 2, 3, 4),
		`{"type":"message","timestamp":"`+stamp(4000)+`","message":{"role":"user","usage":{"input":9999,"output":9999}}}`,
	)
	a.sweep()

	requireTokens(t, a.row("b"), map[string]float64{
		"token_input": 101, "token_output": 22, "token_cache_read": 33, "token_cache_write": 44,
	})
}

func TestSweepPiTokensFromDefaultRoot(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, ".pi", "dispatcher-worker", "sessions")
	a := newAdvisorSweep(t)
	a.env["HOME"] = home
	a.dispatchSession("b", 1000, "pi", "sid-pi")
	a.status("worker:b", 61000, "done")
	piTranscript(t, root, "sid-pi",
		piAssistant(stamp(2000), 7, 8, 9, 10),
		piAssistant(stamp(3000), 1, 1, 1, 1),
	)
	a.sweep()

	requireTokens(t, a.row("b"), map[string]float64{
		"token_input": 8, "token_output": 9, "token_cache_read": 10, "token_cache_write": 11,
	})
}

// TestSweepRecordsPiUsageEntries: a type:"usage" entry carries its usage at
// the top level, not under message.usage, and must still be counted.
func TestSweepRecordsPiUsageEntries(t *testing.T) {
	a := newAdvisorSweep(t)
	piroot := t.TempDir()
	a.env["CREW_PI_SESSIONS"] = piroot
	a.dispatchSession("b", 1000, "pi", "sid-pi")
	a.status("worker:b", 61000, "done")
	piTranscript(t, piroot, "sid-pi",
		piAssistant(stamp(2000), 100, 20, 30, 40),
		`{"type":"usage","timestamp":"`+stamp(3000)+`","usage":{"input":1,"output":2,"cacheRead":3,"cacheWrite":4}}`,
	)
	a.sweep()

	requireTokens(t, a.row("b"), map[string]float64{
		"token_input": 101, "token_output": 22, "token_cache_read": 33, "token_cache_write": 44,
	})
}

// TestSweepSharedSessionBindsUsageToEachWindow: two runs on one branch share
// an engine_session; each reads the same transcript but counts only the usage
// lines timestamped inside its own window.
func TestSweepSharedSessionBindsUsageToEachWindow(t *testing.T) {
	a := newAdvisorSweep(t)
	t0a := int64(1000)
	endA := t0a + 9*minuteMs
	t0b := t0a + 10*minuteMs
	endB := t0b + 9*minuteMs
	a.dispatchSession("b", t0a, "claude", "sid-1")
	a.status("worker:b", endA, "done")
	a.dispatchSession("b", t0b, "claude", "sid-1")
	a.status("worker:b", endB, "done")
	a.transcript("sid-1",
		claudeAssistant("mA", stamp(t0a+minuteMs), 10, 1, 2, 3),
		claudeAssistant("mB", stamp(t0b+minuteMs), 20, 2, 4, 6),
	)
	a.sweep()

	var first, second map[string]any
	for _, r := range a.folded() {
		switch advNum(t, r, "t0_ms") {
		case float64(t0a):
			first = r
		case float64(t0b):
			second = r
		}
	}
	if first == nil || second == nil {
		t.Fatalf("folded rows = %v, want one row per dispatch", a.folded())
	}
	requireTokens(t, first, map[string]float64{
		"token_input": 10, "token_output": 1, "token_cache_read": 2, "token_cache_write": 3,
	})
	requireTokens(t, second, map[string]float64{
		"token_input": 20, "token_output": 2, "token_cache_read": 4, "token_cache_write": 6,
	})
}

// withTokenFields stamps the four transcript token totals on a row, the shape
// transcript.go writes; a row without them is one whose transcript was never
// found, so the column k falls below n.
func withTokenFields(row string, in, out, cacheRead, cacheWrite int) string {
	return strings.Replace(row, "{", fmt.Sprintf(`{"token_input":%d,"token_output":%d,"token_cache_read":%d,"token_cache_write":%d,`,
		in, out, cacheRead, cacheWrite), 1)
}

// The report renders token totals as integers (12345, not 12345.0), marks the
// row whose tokens were measured over fewer runs than it has, and carries the
// four {value,k,n} objects in --json.
func TestReportShowsTokens(t *testing.T) {
	store := storeOf(
		withTokenFields(mergedRow("acme/widgets", "tk1", "claude", "opus", "deep", ""), 12345, 2345, 345, 45),
		mergedRow("acme/widgets", "tk2", "claude", "opus", "deep", ""),
	)
	out := reportOut(t, store, Request{})
	row := lineWithPrefix(t, out, "claude  ")
	for _, cell := range []string{"12345(1)!", "2345(1)!", "345(1)!", "45(1)!"} {
		if !strings.Contains(row, cell) {
			t.Errorf("row = %q, want the integer token cell %q", row, cell)
		}
	}
	for _, frac := range []string{"12345.0", "2345.0", "345.0", "45.0"} {
		if strings.Contains(out, frac) {
			t.Errorf("report printed a float token cell %q:\n%s", frac, out)
		}
	}

	groups := decodeGroups(t, reportOut(t, store, Request{JSON: true}))
	if len(groups) != 1 {
		t.Fatalf("groups = %v, want one", groups)
	}
	want := map[string]float64{"tok_in": 12345, "tok_out": 2345, "tok_cr": 345, "tok_cw": 45}
	for _, k := range []string{"tok_in", "tok_out", "tok_cr", "tok_cw"} {
		agg, ok := groups[0][k].(map[string]any)
		if !ok {
			t.Fatalf("%s = %v, want a {value,k,n} object", k, groups[0][k])
		}
		if agg["value"] != want[k] || agg["k"] != float64(1) || agg["n"] != float64(2) {
			t.Errorf("%s = %v, want {value:%v k:1 n:2}", k, agg, want[k])
		}
	}
}

// A store written by a real claude transcript sweep must feed the report's
// token aggregates: this pins the field names the writer emits against the
// ones report.jq reads.
func TestReportTokensFromSweptStore(t *testing.T) {
	a := newAdvisorSweep(t)
	a.dispatchSession("b", 1000, "claude", "sid-1")
	a.status("worker:b", 61000, "done")
	a.transcript("sid-1",
		claudeAssistant("m1", stamp(2000), 100, 20, 30, 40),
		claudeAssistant("m2", stamp(3000), 1, 2, 3, 4),
	)
	a.sweep()
	data, err := os.ReadFile(a.store)
	if err != nil {
		t.Fatal(err)
	}
	store := string(data)

	groups := decodeGroups(t, reportOut(t, &store, Request{JSON: true}))
	if len(groups) != 1 {
		t.Fatalf("groups = %v, want the one swept row", groups)
	}
	want := map[string]float64{"tok_in": 101, "tok_out": 22, "tok_cr": 33, "tok_cw": 44}
	for _, k := range []string{"tok_in", "tok_out", "tok_cr", "tok_cw"} {
		agg, ok := groups[0][k].(map[string]any)
		if !ok {
			t.Fatalf("%s = %v, want a {value,k,n} object (store row %v)", k, groups[0][k], a.rows())
		}
		if agg["value"] != want[k] || agg["k"] != float64(1) || agg["n"] != float64(1) {
			t.Errorf("%s = %v, want {value:%v k:1 n:1}", k, agg, want[k])
		}
	}
	if out := reportOut(t, &store, Request{}); !strings.Contains(out, "101") || strings.Contains(out, "101.0") {
		t.Errorf("report text lacks the integer token cell 101:\n%s", out)
	}
}

// TestFindTranscriptRejectsSymlink: the sid comes off the bus, so a symlinked
// <root>/<project>/<sid>.jsonl must not let the lookup leave root.
func TestFindTranscriptRejectsSymlink(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	real := filepath.Join(outside, "sid-1.jsonl")
	if err := os.WriteFile(real, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(root, "-repo-slug")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(project, "sid-1.jsonl")); err != nil {
		t.Fatal(err)
	}
	if p, ok := findTranscript(root, "sid-1"); ok {
		t.Errorf("findTranscript = %q, true, want false for a symlinked transcript", p)
	}
}
