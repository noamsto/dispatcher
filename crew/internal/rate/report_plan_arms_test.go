package rate

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// armRow is one swept standard-tier implement run; extra is a JSON fragment
// of fields appended last, so its keys override the defaults.
func armRow(runID, plan, verdict, extra string) string {
	v := "null"
	if verdict != "" {
		v = fmt.Sprintf("%q", verdict)
	}
	if extra != "" {
		extra = "," + extra
	}
	return fmt.Sprintf(`{"repo":"acme/widgets","run_id":%q,"engine":"claude","model":"sonnet","tier":"standard","task_kind":"implement","owns_pr":true,"plan":%q,"plan_critic_first_pass":%s,"outcome":"merged","reached_pr":true,"time_to_pr_ms":3600000,"pr_state":"MERGED","merged":true,"reverted":false,"rework_count":1,"review_mode":"full","review_high":2,"first_ci_green":true,"cost_proxy":7200000,"swept_at":1%s}`,
		runID, plan, v, extra)
}

func TestReportPlanArmsCountsAndRatesPerArm(t *testing.T) {
	store := storeOf(
		armRow("p1", "provided", "", ""),
		armRow("p2", "provided", "", `"pr_state":"CLOSED","merged":false,"first_ci_green":false`),
		armRow("a1", "required", "accept", ""),
		// an open PR is unsettled: out of the merge% denominator.
		armRow("o1", "required", "accept", `"pr_state":"OPEN","merged":false`),
		armRow("v1", "required", "revise", `"reverted":true`),
		armRow("v2", "required", "reject", ""),
		// the store appends a row per sweep: only the latest swept_at counts.
		armRow("s1", "required", "", `"swept_at":0,"rework_count":9`),
		armRow("s1", "required", "", `"swept_at":2,"rework_count":3`),
		armRow("s1", "required", "", `"swept_at":1,"rework_count":8`),
		armRow("r1", "required", "accept", `"task_kind":"review"`),
		armRow("t1", "required", "accept", `"tier":"trivial"`),
		armRow("n1", "required", "accept", `"owns_pr":false`),
	)
	out := reportOut(t, store, Request{Pooled: true})
	i := strings.Index(out, "Plan arms (")
	if i < 0 {
		t.Fatalf("no plan-arm section:\n%s", out)
	}
	tail := out[i:]
	// n, merge%, ci1, rework, high, cost median (h), ttpr, revert%
	for arm, want := range map[string][]string{
		"provided":               {"2!", "50!", "50!", "1.0!", "2.0!", "2.0!", "60m!", "0(1)!"},
		"required/accept":        {"2!", "100(1)!", "100!", "1.0!", "2.0!", "2.0!", "60m!", "0(1)!"},
		"required/revise-reject": {"2!", "100!", "100!", "1.0!", "2.0!", "2.0!", "60m!", "50!"},
		"required/skipped":       {"1!", "100!", "100!", "3.0!", "2.0!", "2.0!", "60m!", "0!"},
	} {
		fields := strings.Fields(lineWithPrefix(t, tail, "claude  sonnet  standard  unknown   "+arm))
		if got := fields[5:]; !slices.Equal(got, want) {
			t.Errorf("%s: got %v, want %v", arm, got, want)
		}
	}
	if strings.Contains(tail, "  trivial  ") {
		t.Errorf("trivial row leaked into the arms:\n%s", tail)
	}

	var std map[string]any
	for _, g := range decodeGroups(t, reportOut(t, store, Request{Pooled: true, JSON: true})) {
		if g["tier"] == "standard" {
			std = g
		}
	}
	arms, _ := std["plan_arms"].([]any)
	if len(arms) != 4 {
		t.Fatalf("want 4 arms in JSON, got %v", std["plan_arms"])
	}
	revise := arms[2].(map[string]any)
	if revise["arm"] != "required/revise-reject" || valueOf(revise["n"]) != 2 || valueOf(revise["revert_pct"]) != 50 {
		t.Errorf("revise/reject arm = %v", revise)
	}
}

func TestReportPlanArmsLightProtocolRows(t *testing.T) {
	store := storeOf(
		armRow("l1", "required", "accept", `"protocol":"light"`),
		armRow("l2", "required", "", `"protocol":"light"`),
	)
	out := reportOut(t, store, Request{Pooled: true})
	i := strings.Index(out, "Plan arms (")
	if i < 0 {
		t.Fatalf("no plan-arm section:\n%s", out)
	}
	tail := out[i:]
	for _, arm := range []string{"required/accept", "required/skipped"} {
		fields := strings.Fields(lineWithPrefix(t, tail, "claude  sonnet  standard  light     "+arm))
		if got := fields[5]; got != "1!" {
			t.Errorf("%s: n = %s, want 1!", arm, got)
		}
	}
}
