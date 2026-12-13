package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/status"
)

// `crew flag` at the argv boundary: a flag is one msg row to the flag: sink,
// recorded once, refused when malformed, and invisible to `crew watch`.

func flagRows(t *testing.T, logPath string) []map[string]any {
	t.Helper()
	var rows []map[string]any
	for _, line := range busLines(t, logPath) {
		var row map[string]any
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatalf("row %q: %v", line, err)
		}
		if to, _ := row["to"].(string); strings.HasPrefix(to, "flag:") {
			rows = append(rows, row)
		}
	}
	return rows
}

func TestFlagRecordsOneRowToTheFlagSink(t *testing.T) {
	repo, logPath := unanchoredBus(t)
	stdout, stderr, code := runCrew(t, repo, "flag", "worker:feat/x#s1", "missing-path", "docs/plan.md is not in the tree")
	if code != 0 || stdout != "" || stderr != "" {
		t.Fatalf("flag: code %d, stdout %q stderr %q", code, stdout, stderr)
	}
	rows := flagRows(t, logPath)
	if len(rows) != 1 {
		t.Fatalf("%d flag rows, want 1", len(rows))
	}
	row := rows[0]
	if row["from"] != "worker:feat/x#s1" || row["to"] != "flag:c1" || row["kind"] != "msg" || row["crew_id"] != "c1" {
		t.Errorf("row = %v", row)
	}
	var body map[string]string
	if err := json.Unmarshal([]byte(row["body"].(string)), &body); err != nil {
		t.Fatal(err)
	}
	if body["kind"] != "missing-path" || body["detail"] != "docs/plan.md is not in the tree" {
		t.Errorf("body = %v", body)
	}
	if got := len(busLines(t, logPath)); got != 1 {
		t.Errorf("%d rows on the bus, want only the flag (no status row)", got)
	}
}

func TestFlagRecordsAnIdenticalFlagOnce(t *testing.T) {
	repo, logPath := unanchoredBus(t)
	for range 2 {
		if _, stderr, code := runCrew(t, repo, "flag", "worker:feat/x#s1", "credential", "gh auth fails"); code != 0 {
			t.Fatalf("flag: code %d, stderr %q", code, stderr)
		}
	}
	if n := len(flagRows(t, logPath)); n != 1 {
		t.Fatalf("%d rows after a duplicate, want 1", n)
	}
	// A different detail, kind or session is a different flag.
	runCrew(t, repo, "flag", "worker:feat/x#s1", "credential", "other detail")
	runCrew(t, repo, "flag", "worker:feat/x#s1", "other", "gh auth fails")
	runCrew(t, repo, "flag", "worker:feat/x#s2", "credential", "gh auth fails")
	if n := len(flagRows(t, logPath)); n != 4 {
		t.Fatalf("%d rows, want 4 distinct flags", n)
	}
}

func TestFlagRefusesAnUnknownKind(t *testing.T) {
	repo, logPath := unanchoredBus(t)
	_, stderr, code := runCrew(t, repo, "flag", "worker:feat/x#s1", "bogus", "detail")
	if code == 0 || !strings.Contains(stderr, "unknown kind 'bogus'") || !strings.Contains(stderr, "missing-path") {
		t.Fatalf("code %d, stderr %q, want a refusal naming the kinds", code, stderr)
	}
	if !logHasNoRows(t, logPath) {
		t.Errorf("a refused flag wrote a row")
	}
}

func TestFlagRefusesAnOverLongDetailAndKeepsTheLimit(t *testing.T) {
	repo, logPath := unanchoredBus(t)
	_, stderr, code := runCrew(t, repo, "flag", "worker:feat/x#s1", "other", strings.Repeat("a", 501))
	if code == 0 || !strings.Contains(stderr, "over the 500-byte limit") {
		t.Fatalf("code %d, stderr %q, want the length refusal", code, stderr)
	}
	if !logHasNoRows(t, logPath) {
		t.Errorf("a refused flag wrote a row")
	}
	if _, stderr, code := runCrew(t, repo, "flag", "worker:feat/x#s1", "other", strings.Repeat("a", 500)); code != 0 {
		t.Fatalf("500 bytes: code %d, stderr %q", code, stderr)
	}
}

func TestFlagRefusesMissingWords(t *testing.T) {
	repo, _ := unanchoredBus(t)
	for _, argv := range [][]string{{"flag"}, {"flag", "worker:feat/x#s1"}, {"flag", "worker:feat/x#s1", "other"}} {
		if _, stderr, code := runCrew(t, repo, argv...); code == 0 || !strings.Contains(stderr, "crew flag <agent-id> <kind> <detail>") {
			t.Errorf("%v: code %d, stderr %q", argv, code, stderr)
		}
	}
}

func TestWatchDoesNotEndOnAFlag(t *testing.T) {
	repo, _ := unanchoredBus(t)
	if _, stderr, code := runCrew(t, repo, "flag", "worker:feat/x#s1", "tool-failure", "rg exits 0 with no output"); code != 0 {
		t.Fatalf("flag: code %d, stderr %q", code, stderr)
	}
	e := env{getwd: func() (string, error) { return repo, nil }}
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"watch", "--since", "1", "--timeout", "1", "--interval", "1"}, &stdout, &stderr, e)
	if code != 0 || stdout.String() != "" {
		t.Fatalf("watch ended on a flag: code %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
}

func TestRetroReportCountsFlagsByKind(t *testing.T) {
	repo, _ := unanchoredBus(t)
	for _, f := range [][2]string{{"credential", "a"}, {"credential", "b"}, {"missing-path", "c"}} {
		if _, stderr, code := runCrew(t, repo, "flag", "worker:feat/x#s1", f[0], f[1]); code != 0 {
			t.Fatalf("flag: code %d, stderr %q", code, stderr)
		}
	}
	out, stderr, code := runCrew(t, repo, "retro", "--report")
	if code != 0 || stderr != "" || !strings.Contains(out, "flags: credential 2, missing-path 1") {
		t.Fatalf("retro --report: code %d, stderr %q, out %q", code, stderr, out)
	}
	out, _, code = runCrew(t, repo, "retro", "--report", "--json")
	var r struct {
		Flags []struct {
			Kind  string `json:"kind"`
			Count int    `json:"count"`
		} `json:"flags"`
	}
	if err := json.Unmarshal([]byte(out), &r); code != 0 || err != nil {
		t.Fatalf("retro --report --json: code %d, err %v, out %q", code, err, out)
	}
	if len(r.Flags) != 2 || r.Flags[0].Kind != "credential" || r.Flags[0].Count != 2 || r.Flags[1].Kind != "missing-path" || r.Flags[1].Count != 1 {
		t.Errorf("flags = %+v", r.Flags)
	}
}

func TestRetroReportIgnoresHandPostedFlagKinds(t *testing.T) {
	repo, _ := unanchoredBus(t)
	runCrew(t, repo, "msg", "worker", "flag:c1", `{"kind":"bogus","detail":"x"}`)
	out, _, code := runCrew(t, repo, "retro", "--report")
	if code != 0 || strings.Contains(out, "flags:") {
		t.Fatalf("code %d, out %q, want no flags line", code, out)
	}
}

// retro.jq spells the kinds out; this keeps it in step with FlagKinds.
func TestRetroReportCountsEveryAcceptedFlagKind(t *testing.T) {
	repo, _ := unanchoredBus(t)
	for _, k := range status.FlagKinds {
		if _, stderr, code := runCrew(t, repo, "flag", "worker:feat/x#s1", k, "d"); code != 0 {
			t.Fatalf("flag %s: code %d, stderr %q", k, code, stderr)
		}
	}
	out, _, _ := runCrew(t, repo, "retro", "--report")
	for _, k := range status.FlagKinds {
		if !strings.Contains(out, k+" 1") {
			t.Errorf("retro --report does not count kind %q: %q", k, out)
		}
	}
}
