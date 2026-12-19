// Package engines holds dispatcher's engine labels for the dashboard, pinned
// to hookyard's engine list by its test.
package engines

import "github.com/noamsto/hookyard/pkg/envelope"

// Labels are dispatcher's current engine ids, in display order. "cursor"
// remains a deprecated alias resolved by Canonical. Each call returns a
// fresh slice, so a caller may sort or edit it.
func Labels() []string { return []string{"claude", "codex", "grok", "pi", "agy"} }

// UnhookedLabels lists engines dispatcher supports before hookyard knows
// them. Remove an entry once hookyard publishes it;
// TestLabelsMatchHookyardEngines enforces that.
var UnhookedLabels = map[string]bool{}

// HookyardID is the hookyard engine id for a dispatcher label. Claude maps to
// claude-code; grok and its cursor alias map to hookyard's cursor id.
func HookyardID(label string) envelope.Engine {
	label = Canonical(label)
	if label == "claude" {
		return "claude-code"
	}
	if label == "grok" {
		return "cursor"
	}
	return envelope.Engine(label)
}
