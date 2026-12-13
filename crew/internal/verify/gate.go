package verify

import (
	"fmt"

	"github.com/noamsto/dispatcher/crew/internal/acceptance"
)

// GateInput is what the pr_open gate knows: the bus log lines, the crew, the
// posting session, the worktree's HEAD and the trusted doc's parsed items.
type GateInput struct {
	Lines            []string
	Crew, From, Head string
	Items            []acceptance.Item
}

// Gate is "" when the branch's latest verify run, from any of its sessions,
// passed every runnable item of Items on Head with a clean tree; otherwise the
// refusal, naming its fix.
func Gate(in GateInput) string {
	branch, _ := BranchOf(in.From)
	rows := latestRun(in.Lines, in.Crew, branch)
	if rows == nil {
		return "no crew verify run for this branch: run crew verify"
	}
	sha := acceptance.ItemsHash(in.Items)
	for _, b := range rows {
		if b.Head != in.Head {
			return fmt.Sprintf("head moved since the last crew verify (%s→%s): re-run crew verify", b.Head, in.Head)
		}
		if b.TaskSHA != sha {
			return "task acceptance changed since the last crew verify: re-run crew verify"
		}
	}
	passed := map[string]bool{}
	closing := ""
	for _, b := range rows {
		switch {
		case b.ID == RunID:
			closing = b.Result
		case b.Result != "pass":
			return fmt.Sprintf("%s %s in the latest crew verify: fix, commit and re-run crew verify", b.ID, failWord(b.Result))
		default:
			passed[b.ID] = true
		}
	}
	switch closing {
	case "":
		return "the latest crew verify run is incomplete: re-run crew verify"
	case "dirty":
		return "the latest crew verify left the tree dirty: commit or remove what it wrote, then re-run crew verify"
	case "pass":
	default:
		return fmt.Sprintf("the latest crew verify run ended %s: re-run crew verify", closing)
	}
	for _, it := range acceptance.Runnable(in.Items) {
		if !passed[it.ID] {
			return fmt.Sprintf("%s has no pass in the latest crew verify: re-run crew verify", it.ID)
		}
	}
	return ""
}

func failWord(result string) string {
	if result == "timeout" {
		return "timed out"
	}
	return "failed"
}
