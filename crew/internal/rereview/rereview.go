// Package rereview enforces the worker protocol's targeted re-review: a review
// seam that reports fixes (review_high or medium_fixed above zero) must be
// followed by a later seam with rereview:true and a head. The same head is
// allowed, since re-review of the post-fix head is what the protocol asks for.
package rereview

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/ledger"
)

const hint = `a review round reported fixes (review_high/medium_fixed) but no targeted re-review followed on the post-fix head; after the targeted re-review post a review round on that head: crew msg "$CREW_WORKER_ID" "review:%s" '{"seam":"review","review_mode":"downgraded","rereview":true,"head":"<post-fix sha>"}' (review_high and medium_fixed are mandatory on any seam that follows fixes), or block and ask the dispatcher to "waive re-review"`

// Refusal is the text Check returns for a crew with an uncovered fix round.
func Refusal(crew string) string {
	return fmt.Sprintf(hint, crew)
}

type row struct {
	CrewID string          `json:"crew_id"`
	Kind   string          `json:"kind"`
	From   string          `json:"from"`
	To     string          `json:"to"`
	Body   json.RawMessage `json:"body"`
}

type seam struct {
	Seam       string          `json:"seam"`
	ReviewMode json.RawMessage `json:"review_mode"`
	Tag        json.RawMessage `json:"tag"`
	ReviewHigh json.RawMessage `json:"review_high"`
	MediumFix  json.RawMessage `json:"medium_fixed"`
	Head       json.RawMessage `json:"head"`
	Rereview   json.RawMessage `json:"rereview"`
}

// fixed reports a fix count that is anything but absent, null or a literal 0,
// so a malformed count is refused rather than read as no fixes.
func fixed(count json.RawMessage) bool {
	c := string(count)
	return c != "" && c != "null" && c != "0"
}

func (s seam) head() string {
	var h string
	_ = json.Unmarshal(s.Head, &h)
	return h
}

// Check returns "" when the branch's review seams leave no fix round without a
// later targeted re-review, or a dispatcher waived it for this session, else
// the refusal text. Seams from earlier sessions on the branch count.
func Check(log []string, crew, from string) string {
	branch := branchSession(from)
	pending := false
	for _, line := range log {
		s, ok := reviewSeam(line, crew, branch)
		if !ok {
			continue
		}
		h := s.head()
		if pending && string(s.Rereview) == "true" && h != "" {
			pending = false
		}
		if fixed(s.ReviewHigh) || fixed(s.MediumFix) {
			pending = true
		}
	}
	if !pending || ledger.Waived(log, crew, from, "re-review") {
		return ""
	}
	return Refusal(crew)
}

// reviewSeam decodes a line that is this branch's counting review seam, the
// rows seam.jq accepts: a msg to review:<crew> with review_mode absent, full or
// downgraded and no tag.
func reviewSeam(line, crew, branch string) (seam, bool) {
	var r row
	if json.Unmarshal([]byte(line), &r) != nil || r.CrewID != crew || r.Kind != "msg" ||
		branchSession(r.From) != branch || r.To != "review:"+crew {
		return seam{}, false
	}
	var text string
	var s seam
	if json.Unmarshal(r.Body, &text) != nil || json.Unmarshal([]byte(text), &s) != nil {
		return seam{}, false
	}
	if s.Seam != "review" || s.Tag != nil {
		return seam{}, false
	}
	if s.ReviewMode != nil {
		var mode string
		if json.Unmarshal(s.ReviewMode, &mode) != nil || mode != "full" && mode != "downgraded" {
			return seam{}, false
		}
	}
	return s, true
}

func branchSession(from string) string {
	if i := strings.LastIndex(from, "#s"); i >= 0 {
		return from[:i]
	}
	return from
}
