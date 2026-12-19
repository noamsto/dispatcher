package engines

import (
	"slices"
	"testing"

	"github.com/noamsto/hookyard/pkg/envelope"
)

// TestLabelsMatchHookyardEngines fails when hookyard gains an engine that has
// no dispatcher label, or a label maps to an engine hookyard does not know.
func TestLabelsMatchHookyardEngines(t *testing.T) {
	mapped := map[envelope.Engine]string{}
	for _, l := range Labels() {
		id := HookyardID(l)
		if prev, dup := mapped[id]; dup {
			t.Errorf("labels %q and %q both map to hookyard engine %q", prev, l, id)
		}
		mapped[id] = l
	}
	known := envelope.Engines()
	for _, e := range known {
		if _, ok := mapped[e]; !ok {
			t.Errorf("hookyard engine %q has no dispatcher label", e)
		}
	}
	for id, l := range mapped {
		if slices.Contains(known, id) {
			if _, ok := UnhookedProcessNames[l]; ok {
				t.Errorf("label %q maps to %q, now known to hookyard — remove it from UnhookedProcessNames", l, id)
			}
			continue
		}
		if _, ok := UnhookedProcessNames[l]; !ok {
			t.Errorf("label %q maps to %q, unknown to hookyard and absent from UnhookedProcessNames", l, id)
		}
	}
}

func TestProcessNames(t *testing.T) {
	got := slices.Clone(ProcessNames())
	slices.Sort(got)
	want := []string{"agy", "claude", "codex", "cursor-agent", "node", "pi"}
	if !slices.Equal(got, want) {
		t.Errorf("ProcessNames = %v, want %v", got, want)
	}
}

func TestProcessNamesSkipsGrok(t *testing.T) {
	if !slices.Contains(envelope.ProcessNames(HookyardID("grok")), "grok") {
		t.Error("hookyard no longer lists grok for cursor; drop the skip in ProcessNames")
	}
	if slices.Contains(ProcessNames(), "grok") {
		t.Error("ProcessNames contains grok")
	}
}

func TestCanonicalCursorAlias(t *testing.T) {
	if got := Canonical("cursor"); got != "grok" {
		t.Errorf("Canonical(%q) = %q, want %q", "cursor", got, "grok")
	}
	if got := Canonical("grok"); got != "grok" {
		t.Errorf("Canonical(%q) = %q, want %q", "grok", got, "grok")
	}
	for _, label := range []string{"claude", "codex", "pi", "agy"} {
		if got := Canonical(label); got != label {
			t.Errorf("Canonical(%q) = %q, want unchanged", label, got)
		}
	}
}
