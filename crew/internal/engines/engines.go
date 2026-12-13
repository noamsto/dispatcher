// Package engines is the one place that maps dispatcher's engine labels to
// hookyard's engine ids and takes engine process names from hookyard.
package engines

import (
	"slices"

	"github.com/noamsto/hookyard/pkg/envelope"
)

// Labels are dispatcher's engine names, as written in bus records, budget
// cache keys, settings and `--agent`, in display order. Each call returns a
// fresh slice, so a caller may sort or edit it.
func Labels() []string { return []string{"claude", "codex", "cursor", "pi", "agy"} }

// HookyardID is the hookyard engine id for a dispatcher label. Only Claude's
// differs.
func HookyardID(label string) envelope.Engine {
	if label == "claude" {
		return "claude-code"
	}
	return envelope.Engine(label)
}

// UnhookedProcessNames lists engines dispatcher supports before hookyard
// knows them. Remove an entry once hookyard publishes it;
// TestLabelsMatchHookyardEngines enforces that.
var UnhookedProcessNames = map[string][]string{}

// ProcessNames are the pane commands of every engine, in label order, without
// duplicates.
func ProcessNames() []string {
	var out []string
	for _, l := range Labels() {
		names, ok := UnhookedProcessNames[l]
		if !ok {
			names = envelope.ProcessNames(HookyardID(l))
		}
		for _, n := range names {
			// hookyard lists grok as cursor's second argv0, but dispatch
			// launches cursor as cursor-agent; grok panes are a separate change.
			if n == "grok" {
				continue
			}
			if !slices.Contains(out, n) {
				out = append(out, n)
			}
		}
	}
	return out
}
