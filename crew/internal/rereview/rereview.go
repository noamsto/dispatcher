// Package rereview enforces the worker protocol's targeted re-review: a review
// seam that reports fixes (review_high or medium_fixed above zero) must be
// followed by a later seam with rereview:true and a head. The same head is
// allowed, since re-review of the post-fix head is what the protocol asks for.
// It also enforces the review→fix round cap (Cap).
package rereview

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/jqrun"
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
	Branch string          `json:"branch"`
	Body   json.RawMessage `json:"body"`
}

// MaxRounds caps the review→fix loop; each dispatcher "waive review-cap" to a
// session of the branch allows one round more.
const MaxRounds = 2

const capWaiver = "review-cap"

const capRemedy = `the review→fix loop is capped at %d rounds since the branch's latest dispatch or pr_open. Do not run another round: post crew status blocked and crew ask the dispatcher to "waive review-cap" (one more round) or "waive re-review" (ship the fixes without it); never self-waive`

// Cap enforces the round cap over this branch's counting review seams since its
// latest dispatch row or pr_open status row (a resume row is the same run). A
// seam whose body repeats an already counted one is a re-post, not a round.
// With next set (the body `crew msg` is about to post) it refuses a seam that
// would open a round past the cap; with next empty it refuses a log already
// holding more rounds than allowed. "" when within the cap.
func Cap(log []string, crew, from, next string) string {
	bodies, allowed := rounds(log, crew, from)
	if next == "" {
		if len(bodies) <= allowed {
			return ""
		}
		return fmt.Sprintf("the branch holds %d review rounds, %d allowed; "+capRemedy, len(bodies), allowed, MaxRounds)
	}
	if _, ok := countingSeam(next); !ok || slices.Contains(bodies, next) || len(bodies) < allowed {
		return ""
	}
	return fmt.Sprintf("this seam would record review round %d, %d allowed; "+capRemedy, len(bodies)+1, allowed, MaxRounds)
}

// rounds is Cap's count: the distinct counting seam bodies since the reset, and
// the rounds allowed. A waiver to any session of the branch counts, since a
// resume carries the count to a new session.
func rounds(log []string, crew, from string) (bodies []string, allowed int) {
	branch := branchSession(from)
	name := strings.TrimPrefix(branch, "worker:")
	allowed = MaxRounds
	for _, line := range log {
		var r row
		if json.Unmarshal([]byte(line), &r) != nil || r.CrewID != crew {
			continue
		}
		if r.Kind == "dispatch" && r.Branch == name || r.Kind == "status" && branchSession(r.From) == branch && state(r.Body) == "pr_open" {
			bodies, allowed = nil, MaxRounds
			continue
		}
		if r.Kind == "msg" && branchSession(r.To) == branch && ledger.Waived([]string{line}, crew, r.To, capWaiver) {
			allowed++
			continue
		}
		if _, text, ok := r.reviewSeam(crew, branch); ok && !slices.Contains(bodies, text) {
			bodies = append(bodies, text)
		}
	}
	return bodies, allowed
}

func state(body json.RawMessage) string {
	var b struct {
		State string `json:"state"`
	}
	_ = json.Unmarshal(body, &b)
	return b.State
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
	// At the cap the re-review hint would send the worker into a round Cap
	// refuses; point it at the waivers instead.
	if bodies, allowed := rounds(log, crew, from); len(bodies) >= allowed {
		return fmt.Sprintf("a review round reported fixes and no targeted re-review followed, but %d review rounds are already recorded; "+capRemedy, len(bodies), MaxRounds)
	}
	return Refusal(crew)
}

// reviewSeam decodes a line that is this branch's counting review seam, the
// rows seam.jq accepts: a msg to review:<crew> with review_mode absent, full or
// downgraded and no tag.
func reviewSeam(line, crew, branch string) (seam, bool) {
	var r row
	if json.Unmarshal([]byte(line), &r) != nil {
		return seam{}, false
	}
	s, _, ok := r.reviewSeam(crew, branch)
	return s, ok
}

// reviewSeam is the row form of reviewSeam, also returning the body text.
func (r row) reviewSeam(crew, branch string) (seam, string, bool) {
	if r.CrewID != crew || r.Kind != "msg" || branchSession(r.From) != branch || r.To != "review:"+crew {
		return seam{}, "", false
	}
	var text string
	if json.Unmarshal(r.Body, &text) != nil {
		return seam{}, "", false
	}
	s, ok := countingSeam(text)
	return s, text, ok
}

// countingSeam decodes a review seam body that counts as a review round. The
// count is decided on seam.jq's reading (jqrun.FromJSON: exact keys, BOM
// skipped), so no body the review gate accepts escapes the round cap; the
// fields Check reads come from a struct decode, zero when that fails.
func countingSeam(text string) (seam, bool) {
	v, err := jqrun.FromJSON(text)
	m, ok := v.(map[string]any)
	if err != nil || !ok || m["seam"] != "review" {
		return seam{}, false
	}
	if _, tagged := m["tag"]; tagged {
		return seam{}, false
	}
	if mode, has := m["review_mode"]; has && mode != "full" && mode != "downgraded" {
		return seam{}, false
	}
	var s seam
	_ = json.Unmarshal([]byte(strings.TrimPrefix(text, "\ufeff")), &s)
	return s, true
}

func branchSession(from string) string {
	if i := strings.LastIndex(from, "#s"); i >= 0 {
		return from[:i]
	}
	return from
}
