package main

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

const askMe = "worker:feat/x#s1-1"

// askRow is one bus row as the ask tests read it.
type askRow struct {
	Kind string `json:"kind"`
	From string `json:"from"`
	To   string `json:"to"`
	Body any    `json:"body"`
}

func askRows(t *testing.T, logPath string) []askRow {
	t.Helper()
	var rows []askRow
	for _, line := range busLines(t, logPath) {
		var r askRow
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("row %q: %v", line, err)
		}
		rows = append(rows, r)
	}
	return rows
}

// statusRows are the status bodies in log order.
func statusRows(rows []askRow) []map[string]any {
	var got []map[string]any
	for _, r := range rows {
		if m, ok := r.Body.(map[string]any); ok && r.Kind == "status" {
			got = append(got, m)
		}
	}
	return got
}

func countMsgs(rows []askRow, to string) int {
	n := 0
	for _, r := range rows {
		if r.Kind == "msg" && r.To == to {
			n++
		}
	}
	return n
}

func seedFrom(t *testing.T, logPath, from, to string) string {
	t.Helper()
	row := `{"ts":1785951264000,"crew_id":"c1","kind":"msg","from":"` + from + `","to":"` + to + `","body":"answer"}`
	(&busSeed{t: t, log: logPath}).raw(row)
	return row
}

func TestAskReplyDuringTheWait(t *testing.T) {
	repo, logPath := blockedCycleBus(t)
	row := `{"ts":1785951264000,"crew_id":"c1","kind":"msg","from":"dispatcher:c1","to":"` + askMe + `","body":"answer"}` + "\n"
	appended := make(chan error, 1)
	go func() {
		deadline := time.Now().Add(5 * time.Second)
		for !questionPosted(logPath) {
			if time.Now().After(deadline) {
				appended <- fmt.Errorf("ask never posted its question")
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		f, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0o644)
		if err == nil {
			_, err = f.WriteString(row)
			err = joinClose(f, err)
		}
		appended <- err
	}()
	out, errOut, code := runCrew(t, repo, "ask", askMe, "why?", "--timeout", "30", "--interval", "1")
	if err := <-appended; err != nil {
		t.Fatal(err)
	}
	if code != 0 || !sameRow(t, out, row) {
		t.Fatalf("ask: code %d, stdout %q, stderr %q", code, out, errOut)
	}
	st := statusRows(askRows(t, logPath))
	if len(st) < 2 || st[0]["state"] != "blocked" || st[len(st)-1]["state"] != "working" {
		t.Errorf("status rows = %v, want blocked first and working last", st)
	}
}

// questionPosted is whether ask's msg to the dispatcher is in the log; it reads
// raw so a poll never fails the test from a goroutine.
func questionPosted(logPath string) bool {
	data, err := os.ReadFile(logPath)
	return err == nil && strings.Contains(string(data), `"to":"dispatcher:c1"`) && strings.Contains(string(data), `"kind":"msg"`)
}

func joinClose(f *os.File, err error) error {
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

func TestAskReplyBeforeTheWait(t *testing.T) {
	repo, logPath := blockedCycleBus(t)
	mustStatus(t, repo, askMe, "working")
	reply := seedReply(t, logPath, askMe)
	out, errOut, code := runCrew(t, repo, "ask", askMe, "why?", "--timeout", "0")
	if code != 0 || !sameRow(t, out, reply) {
		t.Fatalf("ask: code %d, stdout %q, stderr %q", code, out, errOut)
	}
	st := statusRows(askRows(t, logPath))
	if last := st[len(st)-1]; last["state"] != "working" {
		t.Errorf("last status = %v, want working", last)
	}
}

func TestAskTimeoutRestampsAndExitsRetry(t *testing.T) {
	repo, logPath := blockedCycleBus(t)
	out, errOut, code := runCrew(t, repo, "ask", askMe, "why?", "--timeout", "0")
	if code != 75 || out != "" {
		t.Fatalf("ask: code %d, stdout %q, stderr %q", code, out, errOut)
	}
	if !strings.Contains(errOut, "crew: ask: no reply after 0s (cycle 1 of 24) — run the same command again") || strings.Contains(errOut, "await ended") {
		t.Errorf("stderr = %q, want ask's retry line and no await line", errOut)
	}
	st := statusRows(askRows(t, logPath))
	last := st[len(st)-1]
	detail, _ := last["detail"].(string)
	if last["state"] != "blocked" || last["restamp"] != true || !strings.HasSuffix(detail, "(cycle 1 of 24)") {
		t.Errorf("last status = %v, want a restamped blocked ending (cycle 1 of 24)", last)
	}
}

func TestAskRerunDoesNotRepost(t *testing.T) {
	repo, logPath := blockedCycleBus(t)
	for i := 0; i < 2; i++ {
		if _, errOut, code := runCrew(t, repo, "ask", askMe, "why?", "--timeout", "0"); code != 75 {
			t.Fatalf("run %d: code %d, stderr %q", i+1, code, errOut)
		}
	}
	rows := askRows(t, logPath)
	if n := countMsgs(rows, "dispatcher:c1"); n != 1 {
		t.Errorf("msgs to the dispatcher = %d, want 1", n)
	}
	plain := 0
	for _, s := range statusRows(rows) {
		if s["state"] == "blocked" && s["restamp"] != true {
			plain++
		}
	}
	if plain != 1 {
		t.Errorf("non-restamp blocked rows = %d, want 1", plain)
	}
}

func TestAskRepostsWhenTheQuestionWasAnsweredElsewhere(t *testing.T) {
	repo, logPath := blockedCycleBus(t)
	if _, errOut, code := runCrew(t, repo, "ask", askMe, "why?", "--timeout", "0"); code != 75 {
		t.Fatalf("first ask: code %d, stderr %q", code, errOut)
	}
	mustStatus(t, repo, askMe, "working")
	if _, errOut, code := runCrew(t, repo, "ask", askMe, "why?", "--timeout", "0"); code != 75 {
		t.Fatalf("second ask: code %d, stderr %q", code, errOut)
	}
	rows := askRows(t, logPath)
	if n := countMsgs(rows, "dispatcher:c1"); n != 2 {
		t.Errorf("msgs to the dispatcher = %d, want 2", n)
	}
	st := statusRows(rows)
	if detail, _ := st[len(st)-1]["detail"].(string); !strings.HasSuffix(detail, "(cycle 1 of 24)") {
		t.Errorf("last detail = %q, want the count reset to cycle 1", detail)
	}
}

func TestAskIgnoresWatchdogRowsWhenContinuing(t *testing.T) {
	repo, logPath := blockedCycleBus(t)
	if _, errOut, code := runCrew(t, repo, "ask", askMe, "why?", "--timeout", "0"); code != 75 {
		t.Fatalf("first ask: code %d, stderr %q", code, errOut)
	}
	mustStatus(t, repo, askMe, "working")
	watchdog := fmt.Sprintf(`{"ts":%d,"crew_id":"c1","from":"%s","to":"dispatcher:c1","kind":"status","body":{"state":"blocked","detail":"quiet: test","source":"watchdog"}}`, time.Now().UnixMilli(), askMe)
	(&busSeed{t: t, log: logPath}).raw(watchdog)
	if _, errOut, code := runCrew(t, repo, "ask", askMe, "why?", "--timeout", "0"); code != 75 {
		t.Fatalf("second ask: code %d, stderr %q", code, errOut)
	}
	rows := askRows(t, logPath)
	if n := countMsgs(rows, "dispatcher:c1"); n != 2 {
		t.Errorf("msgs to the dispatcher = %d, want 2", n)
	}
	st := statusRows(rows)
	if detail, _ := st[len(st)-1]["detail"].(string); !strings.HasSuffix(detail, "(cycle 1 of 24)") {
		t.Errorf("last detail = %q, want the count at cycle 1 of 24", detail)
	}
}

func TestAskBudgetExhaustion(t *testing.T) {
	repo, logPath := blockedCycleBus(t)
	for i := 1; i <= 24; i++ {
		want := 75
		if i == 24 {
			want = 76
		}
		if out, errOut, code := runCrew(t, repo, "ask", askMe, "why?", "--timeout", "0"); code != want || out != "" {
			t.Fatalf("run %d: code %d (want %d), stdout %q, stderr %q", i, code, want, out, errOut)
		}
	}
	before := len(askRows(t, logPath))
	var failed []string
	for _, s := range statusRows(askRows(t, logPath)) {
		if s["state"] == "failed" {
			failed = append(failed, fmt.Sprint(s["detail"]))
		}
	}
	if !slices.Equal(failed, []string{"blocked, no dispatcher reply"}) {
		t.Errorf("failed rows = %v, want exactly one", failed)
	}
	if _, _, code := runCrew(t, repo, "ask", askMe, "why?", "--timeout", "0"); code != 76 {
		t.Errorf("run 25: code %d, want 76", code)
	}
	if after := len(askRows(t, logPath)); after != before {
		t.Errorf("run 25 posted %d new rows, want none", after-before)
	}
}

func TestAskPermissionIgnoresOtherSenders(t *testing.T) {
	repo, logPath := blockedCycleBus(t)
	mustStatus(t, repo, askMe, "working")
	seedFrom(t, logPath, "role:feat/x:spec-critic", askMe)
	out, errOut, code := runCrew(t, repo, "ask", askMe, "may I?", "--permission", "--timeout", "0")
	if code != 75 || out != "" {
		t.Fatalf("non-dispatcher sender: code %d, stdout %q, stderr %q", code, out, errOut)
	}
	reply := seedFrom(t, logPath, "dispatcher:c1", askMe)
	out, errOut, code = runCrew(t, repo, "ask", askMe, "may I?", "--permission", "--timeout", "0")
	if code != 0 || !sameRow(t, out, reply) {
		t.Fatalf("dispatcher sender: code %d, stdout %q, stderr %q", code, out, errOut)
	}
}

func TestAskDifferentQuestionRepostsAndResets(t *testing.T) {
	repo, logPath := blockedCycleBus(t)
	for _, q := range []string{"one?", "one?", "two?"} {
		if _, errOut, code := runCrew(t, repo, "ask", askMe, q, "--timeout", "0"); code != 75 {
			t.Fatalf("%q: code %d, stderr %q", q, code, errOut)
		}
	}
	rows := askRows(t, logPath)
	if n := countMsgs(rows, "dispatcher:c1"); n != 2 {
		t.Errorf("msgs to the dispatcher = %d, want 2", n)
	}
	st := statusRows(rows)
	if detail, _ := st[len(st)-1]["detail"].(string); !strings.HasSuffix(detail, "(cycle 1 of 24)") {
		t.Errorf("last detail = %q, want the count reset to cycle 1", detail)
	}
}

func TestAskUsage(t *testing.T) {
	repo, logPath := blockedCycleBus(t)
	for _, argv := range [][]string{{"ask"}, {"ask", askMe}, {"ask", "worker:feat/x", "q"}, {"ask", askMe, "q", "--timeout", "x"}} {
		if _, _, code := runCrew(t, repo, argv...); code != 1 {
			t.Errorf("%v: code %d, want 1", argv, code)
		}
	}
	if !logHasNoRows(t, logPath) {
		t.Error("a refused call posted a row")
	}
}
