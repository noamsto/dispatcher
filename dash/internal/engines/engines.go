// Package engines holds dispatcher's engine labels for the dashboard, pinned
// to hookyard's engine list by its test.
package engines

import "github.com/noamsto/hookyard/pkg/envelope"

// Labels are dispatcher's engine names, as written in bus records, budget
// cache keys, settings and `--agent`, in display order. Each call returns a
// fresh slice, so a caller may sort or edit it.
func Labels() []string { return []string{"claude", "codex", "cursor", "pi", "agy"} }

// UnhookedLabels lists dispatcher engine labels not yet supported by hookyard
// (tracked in https://github.com/noamsto/hookyard/issues/325). Remove an entry
// once hookyard publishes it; TestLabelsMatchHookyardEngines enforces removal.
var UnhookedLabels = map[string]bool{
	"agy": true,
}

// HookyardID is the hookyard engine id for a dispatcher label. Only Claude's
// differs.
func HookyardID(label string) envelope.Engine {
	if label == "claude" {
		return "claude-code"
	}
	return envelope.Engine(label)
}
