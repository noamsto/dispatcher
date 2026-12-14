package status

import (
	"encoding/json"
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/ledger"
	"github.com/noamsto/dispatcher/crew/internal/verify"
)

type protocolRow struct {
	CrewID   string `json:"crew_id"`
	Kind     string `json:"kind"`
	Branch   string `json:"branch"`
	Protocol string `json:"protocol"`
}

// Protocol resolves the authoritative worker protocol ("light" or "full") for
// session from in crew. Bus dispatch/resume rows override trustedDocText so
// resume --protocol overrides take effect and migrated runs without a task
// record still resolve; trustedDocText (from the dispatch-written task record,
// never the worktree doc) is the fallback for pre-change runs; everything else
// defaults fail-closed to "full".
func Protocol(lines []string, crew, from, trustedDocText string) string {
	if branch, ok := verify.BranchOf(from); ok && crew != "" {
		proto := ""
		for _, line := range lines {
			var r protocolRow
			if json.Unmarshal([]byte(line), &r) != nil {
				continue
			}
			if r.CrewID == crew && r.Branch == branch && (r.Kind == "dispatch" || r.Kind == "resume") && (r.Protocol == "light" || r.Protocol == "full") {
				proto = r.Protocol
			}
		}
		if proto != "" {
			return proto
		}
	}
	if trustedDocText != "" {
		if p := headerOnlyField(trustedDocText, "protocol"); p == "light" || p == "full" {
			return p
		}
	}
	return "full"
}

// headerOnlyField reads the first header line starting with `name:` before the
// first blank line, preventing body text (e.g., under `## Task`) from shadowing
// an absent header field.
func headerOnlyField(text, name string) string {
	for line := range strings.SplitSeq(text, "\n") {
		if strings.TrimRight(line, "\r") == "" {
			break
		}
		if strings.HasPrefix(line, name+":") {
			return ledger.HeaderField(line, name)
		}
	}
	return ""
}
