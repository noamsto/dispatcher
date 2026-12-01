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
			if tt.refused && (got != rereview.Refusal(crew) || !strings.Contains(got, `"waive re-review"`) || !strings.Contains(got, `"rereview":true`)) {
				t.Errorf("refusal %q does not name the remedy", got)
			}
		})
	}
}
