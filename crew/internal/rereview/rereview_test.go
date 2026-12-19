package rereview_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/rereview"
)

const (
	crew = "c1"
	from = "worker:feat/x#s2"
)

func msg(c, sender, to string, body string) string {
	b, _ := json.Marshal(body)
	r, _ := json.Marshal(map[string]any{"ts": 1, "crew_id": c, "from": sender, "to": to, "kind": "msg", "body": json.RawMessage(b)})
	return string(r)
}

func seam(body string) string { return msg(crew, from, "review:"+crew, body) }

func waive(text string) string { return msg(crew, "dispatcher:"+crew, from, text) }

func TestCheck(t *testing.T) {
	fixedHigh := seam(`{"seam":"review","review_high":1,"head":"aaa"}`)
	reviewed := seam(`{"seam":"review","review_mode":"downgraded","rereview":true,"head":"bbb"}`)
	tests := []struct {
		name    string
		log     []string
		refused bool
	}{
		{"no seams", nil, false},
		{"review without fixes", []string{seam(`{"seam":"review","review_mode":"full"}`)}, false},
		{"review_high 0", []string{seam(`{"seam":"review","review_high":0,"medium_fixed":0,"head":"aaa"}`)}, false},
		{"review_high null", []string{seam(`{"seam":"review","review_high":null,"head":"aaa"}`)}, false},
		{"review_high string", []string{seam(`{"seam":"review","review_high":"1","head":"aaa"}`)}, true},
		{"review_high float", []string{seam(`{"seam":"review","review_high":1.0,"head":"aaa"}`)}, true},
		{"review_high bool", []string{seam(`{"seam":"review","review_high":true,"head":"aaa"}`)}, true},
		{"medium_fixed string", []string{seam(`{"seam":"review","medium_fixed":"1","head":"aaa"}`)}, true},
		{"rereview string does not cover", []string{fixedHigh, seam(`{"seam":"review","rereview":"true","head":"bbb"}`)}, true},
		{"fixed HIGH, no re-review", []string{fixedHigh}, true},
		{"fixed HIGH, re-review on a new head", []string{fixedHigh, reviewed}, false},
		{"re-review on the same head, later in the log", []string{fixedHigh, seam(`{"seam":"review","rereview":true,"head":"aaa"}`)}, false},
		{"re-review without a head", []string{fixedHigh, seam(`{"seam":"review","rereview":true}`)}, true},
		{"new head without rereview flag", []string{fixedHigh, seam(`{"seam":"review","head":"bbb"}`)}, true},
		{"fixed HIGH without a head, re-review with one", []string{seam(`{"seam":"review","review_high":2}`), reviewed}, false},
		{"medium_fixed", []string{seam(`{"seam":"review","medium_fixed":1,"head":"aaa"}`)}, true},
		{"re-review that reports new fixes stays pending", []string{fixedHigh, seam(`{"seam":"review","rereview":true,"head":"bbb","review_high":1}`)}, true},
		{"second re-review covers it", []string{fixedHigh, seam(`{"seam":"review","rereview":true,"head":"bbb","review_high":1}`), seam(`{"seam":"review","rereview":true,"head":"ccc"}`)}, false},
		{"re-posted re-review body does not cover a later fix", []string{fixedHigh, reviewed, seam(`{"seam":"review","review_high":1,"head":"ccc"}`), reviewed}, true},
		{"re-review before the fix does not cover it", []string{reviewed, fixedHigh}, true},
		{"re-review before the fix at the same head does not cover it", []string{seam(`{"seam":"review","rereview":true,"head":"aaa"}`), fixedHigh}, true},
		{"same-head re-review that reports new fixes stays pending", []string{fixedHigh, seam(`{"seam":"review","rereview":true,"head":"aaa","review_high":1}`)}, true},
		{"waiver", []string{fixedHigh, waive("waive re-review")}, false},
		{"waiver sentence", []string{fixedHigh, waive("OK, I waive re-review for this one.")}, false},
		{"negated waiver", []string{fixedHigh, waive("I will not waive re-review")}, true},
		{"unhyphenated phrase is not the id", []string{fixedHigh, waive("waive rereview")}, true},
		{"waiver to another session", []string{fixedHigh, msg(crew, "dispatcher:"+crew, "worker:feat/x#s1", "waive re-review")}, true},
		{"other crew's seam", []string{msg("c2", from, "review:c2", `{"seam":"review","review_high":1}`)}, false},
		{"other branch's seam", []string{msg(crew, "worker:feat/y#s1", "review:"+crew, `{"seam":"review","review_high":1}`)}, false},
		{"earlier session's seam counts", []string{msg(crew, "worker:feat/x#s1", "review:"+crew, `{"seam":"review","review_high":1,"head":"aaa"}`)}, true},
		{"earlier session's re-review counts", []string{fixedHigh, msg(crew, "worker:feat/x#s3", "review:"+crew, `{"seam":"review","rereview":true,"head":"bbb"}`)}, false},
		{"seam to another sink", []string{msg(crew, from, "dispatcher:"+crew, `{"seam":"review","review_high":1}`)}, false},
		{"tagged note", []string{seam(`{"seam":"review","tag":"note","review_high":1}`)}, false},
		{"weird review_mode", []string{seam(`{"seam":"review","review_mode":"weird","review_high":1}`)}, false},
		{"not a review seam", []string{seam(`{"seam":"deslop","review_high":1}`)}, false},
		{"body not JSON", []string{seam(`plain text`)}, false},
		{"corrupt line", []string{"{not json", fixedHigh}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := rereview.Check(tt.log, crew, from)
			if (got != "") != tt.refused {
				t.Fatalf("Check = %q, refused want %v", got, tt.refused)
			}
			if !tt.refused {
				return
			}
			if strings.Contains(got, "already recorded") {
				if !strings.Contains(got, `"waive review-cap"`) || !strings.Contains(got, `"waive re-review"`) {
					t.Errorf("at-cap refusal %q does not name the waivers", got)
				}
				return
			}
			if got != rereview.Refusal(crew) || !strings.Contains(got, `"waive re-review"`) || !strings.Contains(got, `"rereview":true`) {
				t.Errorf("refusal %q does not name the remedy", got)
			}
		})
	}
}

func row(fields map[string]any) string {
	r, _ := json.Marshal(fields)
	return string(r)
}

func TestCap(t *testing.T) {
	r1 := seam(`{"seam":"review","review_mode":"full","review_high":1,"head":"aaa"}`)
	r2 := seam(`{"seam":"review","review_mode":"full","rereview":true,"head":"bbb"}`)
	next := `{"seam":"review","review_mode":"full","rereview":true,"head":"ccc"}`
	dispatch := row(map[string]any{"ts": 1, "crew_id": crew, "kind": "dispatch", "branch": "feat/x"})
	resume := row(map[string]any{"ts": 1, "crew_id": crew, "kind": "resume", "branch": "feat/x"})
	prOpen := row(map[string]any{"ts": 1, "crew_id": crew, "kind": "status", "from": "worker:feat/x#s1", "body": map[string]any{"state": "pr_open"}})
	waiver := waive("waive review-cap")
	tests := []struct {
		name    string
		log     []string
		next    string
		refused bool
	}{
		{"first round", nil, next, false},
		{"second round", []string{r1}, next, false},
		{"third round", []string{r1, r2}, next, true},
		{"third round at the round-2 head with a new body", []string{r1, r2}, `{"seam":"review","rereview":true,"head":"bbb","review_high":1}`, true},
		{"identical re-post of a counted body", []string{r1, r2}, `{"seam":"review","review_mode":"full","rereview":true,"head":"bbb"}`, false},
		{"tagged note past the cap", []string{r1, r2}, `{"seam":"review","tag":"note"}`, false},
		{"unavailable seam past the cap", []string{r1, r2}, `{"seam":"review","review_mode":"unavailable"}`, false},
		{"deslop seam past the cap", []string{r1, r2}, `{"seam":"deslop"}`, false},
		{"duplicate rows count once", []string{r1, r1}, next, false},
		{"waiver grants one round", []string{r1, r2, waiver}, next, false},
		{"one waiver grants only one round", []string{r1, r2, waiver, seam(next)}, `{"seam":"review","head":"ddd"}`, true},
		{"two waivers grant two rounds", []string{r1, r2, waiver, seam(next), waiver}, `{"seam":"review","head":"ddd"}`, false},
		{"negated waiver", []string{r1, r2, waive("I will not waive review-cap")}, next, true},
		{"re-review waiver is not a cap waiver", []string{r1, r2, waive("waive re-review")}, next, true},
		{"waiver to an earlier session of the branch", []string{r1, r2, msg(crew, "dispatcher:"+crew, "worker:feat/x#s1", "waive review-cap")}, next, false},
		{"waiver to another branch", []string{r1, r2, msg(crew, "dispatcher:"+crew, "worker:feat/y#s1", "waive review-cap")}, next, true},
		{"waiver from a worker", []string{r1, r2, msg(crew, "worker:feat/y#s1", from, "waive review-cap")}, next, true},
		// Bodies seam.jq counts as review seams count here too.
		{"differently cased Tag key", []string{r1, r2}, `{"seam":"review","review_mode":"full","head":"ccc","Tag":0}`, true},
		{"differently cased SEAM key", []string{r1, r2}, `{"seam":"review","SEAM":"x","head":"ccc"}`, true},
		{"differently cased Review_Mode key", []string{r1, r2}, `{"seam":"review","Review_Mode":"zzz"}`, true},
		{"leading byte order mark", []string{r1, r2}, "\ufeff" + next, true},
		{"byte order mark seam in the log counts", []string{r1, seam("\ufeff" + `{"seam":"review","head":"bbb"}`)}, next, true},
		{"null review_mode is not a round", []string{r1, r2}, `{"seam":"review","review_mode":null}`, false},
		{"dispatch resets", []string{r1, r2, dispatch}, next, false},
		{"another branch's dispatch does not reset", []string{r1, r2, row(map[string]any{"crew_id": crew, "kind": "dispatch", "branch": "feat/y"})}, next, true},
		{"pr_open resets", []string{r1, r2, prOpen}, next, false},
		{"another branch's pr_open does not reset", []string{r1, r2, row(map[string]any{"crew_id": crew, "kind": "status", "from": "worker:feat/y#s1", "body": map[string]any{"state": "pr_open"}})}, next, true},
		{"working status does not reset", []string{r1, r2, row(map[string]any{"crew_id": crew, "kind": "status", "from": from, "body": map[string]any{"state": "working"}})}, next, true},
		{"resume does not reset", []string{r1, r2, resume}, next, true},
		{"waiver before the reset is spent", []string{waiver, dispatch, r1, r2}, next, true},
		{"earlier session's rounds count", []string{msg(crew, "worker:feat/x#s1", "review:"+crew, `{"seam":"review","head":"aaa"}`), r2}, next, true},
		{"other branch's rounds", []string{msg(crew, "worker:feat/y#s1", "review:"+crew, `{"seam":"review","head":"aaa"}`), r2}, next, false},
		{"other crew's rounds", []string{msg("c2", from, "review:c2", `{"seam":"review","head":"aaa"}`), r2}, next, false},
		{"holding two rounds", []string{r1, r2}, "", false},
		{"holding three rounds", []string{r1, r2, seam(next)}, "", true},
		{"holding three rounds, waived", []string{r1, r2, waiver, seam(next)}, "", false},
		{"holding three rounds across a pr_open", []string{r1, prOpen, r2, seam(next)}, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := rereview.Cap(tt.log, crew, from, tt.next)
			if (got != "") != tt.refused {
				t.Fatalf("Cap = %q, refused want %v", got, tt.refused)
			}
			if tt.refused && (!strings.Contains(got, `"waive review-cap"`) || !strings.Contains(got, "crew status blocked")) {
				t.Errorf("refusal %q does not name the remedy", got)
			}
		})
	}
}

// TestCheckAtCap pins which remedy Check names for a pending fix round: the
// targeted re-review while a round is left, the waivers once none is.
func TestCheckAtCap(t *testing.T) {
	fixed := seam(`{"seam":"review","review_high":1,"head":"aaa"}`)
	refixed := seam(`{"seam":"review","rereview":true,"head":"bbb","review_high":1}`)
	tests := []struct {
		name   string
		log    []string
		capped bool
	}{
		{"one round, pending", []string{fixed}, false},
		{"two rounds, pending", []string{fixed, refixed}, true},
		{"two rounds, a review-cap waiver leaves a round", []string{fixed, refixed, waive("waive review-cap")}, false},
		{"two rounds before a pr_open", []string{fixed, row(map[string]any{"crew_id": crew, "kind": "status", "from": from, "body": map[string]any{"state": "pr_open"}}), refixed}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := rereview.Check(tt.log, crew, from)
			if tt.capped == (got == rereview.Refusal(crew)) {
				t.Fatalf("Check = %q, capped want %v", got, tt.capped)
			}
			if tt.capped && !strings.Contains(got, `"waive review-cap"`) {
				t.Errorf("at-cap refusal %q does not name the cap waiver", got)
			}
		})
	}
}
