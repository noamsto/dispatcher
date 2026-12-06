package tmuxcards

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
)

// busDocs reads testdata/bus.jsonl, the bus the dash parity test reads too.
func busDocs(t *testing.T) []any {
	t.Helper()
	raw, err := os.ReadFile("testdata/bus.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	var docs []any
	for line := range strings.SplitSeq(strings.TrimSpace(string(raw)), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatal(err)
		}
		docs = append(docs, m)
	}
	return docs
}

func TestCardsForBusRows(t *testing.T) {
	d := Fold(busDocs(t))
	tests := []struct {
		branch, state string
		want          Card
	}{
		{"feat/execute", "working", Card{Phase: "execute", PhaseStep: "3/6"}},
		{"feat/review", "working", Card{Phase: "review", PhaseStep: "5/6", AC: "5/7"}},
		{"feat/prdone", "pr_open", Card{Phase: "pr_open", AC: "2/2"}},
		{"feat/quota", "working", Card{Phase: "execute", PhaseStep: "3/6", Alert: "quota"}},
		{"feat/ask", "blocked", Card{Phase: "execute", PhaseStep: "3/6", Alert: "ask"}},
	}
	for _, tc := range tests {
		t.Run(tc.branch, func(t *testing.T) {
			got := d.CardOf(Row{Crew: "c1", Branch: tc.branch, State: tc.state, Model: "claude-haiku-5-5", Tier: "standard", Local: true})
			want := tc.want
			want.ModelShort, want.Tier = "haiku", "std"
			if got != want {
				t.Fatalf("card = %+v, want %+v", got, want)
			}
		})
	}
}

func TestRemoteWorkerHasNoCardRowsBeyondItsFields(t *testing.T) {
	// A remote row is never stamped: the writer only sees local rows, so its card is
	// derived but unused. Its phase still follows the bus, which keeps a mirror
	// window honest if one is ever stamped.
	d := Fold(busDocs(t))
	got := d.CardOf(Row{Crew: "c1", Branch: "feat/execute", State: "working", Local: false})
	if got.Phase != "execute" {
		t.Fatalf("phase = %q, want execute", got.Phase)
	}
}

func TestModelShort(t *testing.T) {
	tests := map[string]string{
		"claude-haiku-5-5":                             "haiku",
		"claude-opus-5-5":                              "opus",
		"gemini-4-neon-medium":                         "neon",
		"openrouter/deepseek/deepseek-v4.1-flash-1017": "v4.1-flash",
		"openrouter/@preset/ds-flash-1017":             "ds-flash-1",
		"Qwen3.8-Flash-Next-Strata":                    "Qwen3.8-Fl",
		"":                                             "",
		"acme/#[fg=red,bg=red]x":                       "",
		"acme/ab\ncd":                                  "",
	}
	for model, want := range tests {
		if got := ModelShort(model); got != want {
			t.Errorf("ModelShort(%q) = %q, want %q", model, got, want)
		}
	}
}

func TestSummary(t *testing.T) {
	workers := []Row{{State: "working"}, {State: "working"}, {State: "working"}, {State: "blocked"}, {State: "done"}}
	hot := []Hot{{"claude", 97}, {"codex", 90}, {"kimi", 86}, {"grok", 84.9}}
	tests := []struct {
		name string
		rows []Row
		hot  []Hot
		want string
	}{
		{"agents, a blocked one and two hot windows", workers, hot, "4 agents · 1 blocked · claude 97% · codex 90%"},
		{"hot window with no agents", nil, []Hot{{"claude", 88}}, "0 agents · claude 88%"},
		{"nothing live and nothing hot", []Row{{State: "done"}}, []Hot{{"claude", 50}}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := Summary(tc.rows, tc.hot); got != tc.want {
				t.Fatalf("Summary = %q, want %q", got, tc.want)
			}
		})
	}
}

// fakeTmux records every call and answers with no output; failUnset makes the
// unset calls fail.
type fakeTmux struct {
	calls     [][]string
	failUnset bool
}

func (f *fakeTmux) Run(_ context.Context, args ...string) (string, error) {
	f.calls = append(f.calls, slices.Clone(args))
	if f.failUnset && slices.Contains(args, "-wu") {
		return "", errors.New("unset refused")
	}
	return "", nil
}

func TestWriterWritesOnlyChangedOptions(t *testing.T) {
	ctx := context.Background()
	f := &fakeTmux{}
	w := NewWriter()
	card := Card{Phase: "execute", PhaseStep: "3/6", ModelShort: "haiku", Tier: "std"}
	pass := func(c Card) {
		w.Sync(ctx, f, map[string]map[string]string{"@5": c.Values()}, map[string]bool{"@5": true})
	}

	pass(card)
	want := [][]string{
		{"set-option", "-wu", "-t", "@5", "@crew_ac"},
		{"set-option", "-wu", "-t", "@5", "@crew_alert"},
		{"set-option", "-w", "-t", "@5", "@crew_model_short", "haiku"},
		{"set-option", "-w", "-t", "@5", "@crew_phase", "execute"},
		{"set-option", "-w", "-t", "@5", "@crew_phase_step", "3/6"},
		{"set-option", "-w", "-t", "@5", "@crew_tier", "std"},
	}
	if !equalCalls(f.calls, want) {
		t.Fatalf("first pass calls = %q, want %q", f.calls, want)
	}

	f.calls = nil
	pass(card)
	if len(f.calls) != 0 {
		t.Fatalf("an unchanged pass wrote %q", f.calls)
	}

	f.calls = nil
	pass(Card{Phase: "review", PhaseStep: "5/6", ModelShort: "haiku", Tier: "std"})
	want = [][]string{{"set-option", "-w", "-t", "@5", "@crew_phase", "review"}, {"set-option", "-w", "-t", "@5", "@crew_phase_step", "5/6"}}
	if !equalCalls(f.calls, want) {
		t.Fatalf("changed pass calls = %q, want %q", f.calls, want)
	}

	f.calls = nil
	w.Sync(ctx, f, map[string]map[string]string{}, map[string]bool{"@5": true})
	want = [][]string{
		{"set-option", "-wu", "-t", "@5", "@crew_model_short"},
		{"set-option", "-wu", "-t", "@5", "@crew_phase"},
		{"set-option", "-wu", "-t", "@5", "@crew_phase_step"},
		{"set-option", "-wu", "-t", "@5", "@crew_tier"},
	}
	if !equalCalls(f.calls, want) {
		t.Fatalf("window gone calls = %q, want %q", f.calls, want)
	}
}

func TestWriterSummaryOnlyOnDispatcherWindow(t *testing.T) {
	ctx := context.Background()
	f := &fakeTmux{}
	w := NewWriter()
	w.Sync(ctx, f, map[string]map[string]string{"@9": {SummaryOption: "1 agents"}}, map[string]bool{"@9": true})
	want := [][]string{{"set-option", "-w", "-t", "@9", SummaryOption, "1 agents"}}
	if !equalCalls(f.calls, want) {
		t.Fatalf("calls = %q, want %q", f.calls, want)
	}
}

func equalCalls(got, want [][]string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if !slices.Equal(got[i], want[i]) {
			return false
		}
	}
	return true
}

func TestWriterRetriesAFailedUnsetAndDropsAGoneWindow(t *testing.T) {
	ctx := context.Background()
	f := &fakeTmux{failUnset: true}
	w := NewWriter()
	w.Sync(ctx, f, map[string]map[string]string{"@5": {"@crew_phase": "execute"}}, map[string]bool{"@5": true})

	// The window drops out of the wanted set but is still alive, and the unset is
	// refused: the option stays cached for the next pass.
	w.Sync(ctx, f, map[string]map[string]string{}, map[string]bool{"@5": true})
	f.failUnset = false
	f.calls = nil
	w.Sync(ctx, f, map[string]map[string]string{}, map[string]bool{"@5": true})
	want := [][]string{{"set-option", "-wu", "-t", "@5", "@crew_phase"}}
	if !equalCalls(f.calls, want) {
		t.Fatalf("retry calls = %q, want %q", f.calls, want)
	}

	// A window that is gone has nothing to unset, so no write is attempted.
	f.calls = nil
	w.Sync(ctx, f, map[string]map[string]string{"@5": {"@crew_phase": "review"}}, map[string]bool{"@5": true})
	w.Sync(ctx, f, map[string]map[string]string{}, map[string]bool{})
	f.calls = nil
	w.Sync(ctx, f, map[string]map[string]string{}, map[string]bool{})
	if len(f.calls) != 0 {
		t.Fatalf("a gone window was written: %q", f.calls)
	}
}
