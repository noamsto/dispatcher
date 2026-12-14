package verify

import (
	"fmt"
	"slices"
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/acceptance"
	"github.com/noamsto/dispatcher/crew/internal/ledger"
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
// refusal, naming its fix. An item that failed or timed out still clears when
// the dispatcher waived it by name in a reply to From (ledger.Waived); waived
// lists those ids, which the ledger must then carry as waived(dispatcher).
func Gate(in GateInput) (refusal string, waived []string) {
	branch, _ := BranchOf(in.From)
	rows := latestRun(in.Lines, in.Crew, branch)
	if rows == nil {
		return "no crew verify run for this branch: run crew verify", nil
	}
	sha := acceptance.ItemsHash(in.Items)
	for _, b := range rows {
		if b.Head != in.Head {
			return fmt.Sprintf("head moved since the last crew verify (%s→%s): re-run crew verify", b.Head, in.Head), nil
		}
		if b.TaskSHA != sha {
			return "task acceptance changed since the last crew verify: re-run crew verify", nil
		}
	}
	settled := map[string]bool{}
	var closing Body
	for _, b := range rows {
		switch {
		case b.ID == RunID:
			closing = b
		case b.Result == "pass":
			settled[b.ID] = true
		case ledger.Waived(in.Lines, in.Crew, in.From, b.ID):
			settled[b.ID] = true
			waived = append(waived, b.ID)
		default:
			return fmt.Sprintf("%s %s in the latest crew verify: fix, commit and re-run crew verify; if it fails for the environment alone (it fails the same way on the base), block and ask the dispatcher to waive %s by name", b.ID, failWord(b.Result), b.ID), nil
		}
	}
	switch closing.Result {
	case "":
		return "the latest crew verify run is incomplete: re-run crew verify", nil
	case "dirty":
		return "the latest crew verify left the tree dirty: commit or remove what it wrote, then re-run crew verify", nil
	case "pass":
	case "fail":
		// A run closes fail with an empty tail only for its failed items; a
		// tail is a git status error no waiver covers.
		if closing.Tail != "" || len(waived) == 0 {
			return "the latest crew verify run ended fail: re-run crew verify", nil
		}
	default:
		return fmt.Sprintf("the latest crew verify run ended %s: re-run crew verify", closing.Result), nil
	}
	for _, it := range acceptance.Runnable(in.Items) {
		if !settled[it.ID] {
			return fmt.Sprintf("%s has no pass in the latest crew verify: re-run crew verify", it.ID), nil
		}
	}
	return "", waived
}

func failWord(result string) string {
	if result == "timeout" {
		return "timed out"
	}
	return "failed"
}

// LedgerIDs are the ledger.Input Verified and Manual ids for items after Gate:
// a runnable item the dispatcher waived is no longer settled by the verify run,
// so the ledger must carry it as waived(dispatcher), like a manual item.
func LedgerIDs(items []acceptance.Item, waived []string) (verified, manual []string) {
	for _, id := range acceptance.VerifiedIDs(items) {
		if !slices.ContainsFunc(waived, func(w string) bool { return strings.EqualFold(w, id) }) {
			verified = append(verified, id)
		}
	}
	for _, it := range acceptance.Manual(items) {
		manual = append(manual, it.ID)
	}
	return verified, append(manual, waived...)
}
