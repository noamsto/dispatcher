package rosterrender

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/tmux/tmuxtest"
	"github.com/noamsto/dispatcher/crew/internal/tmuxcards"
)

// cardTmux answers the tmux reads a card pass makes: one lead window for feat/a
// and the dispatcher pane in a second window, with every other read empty.
func cardTmux(args []string) (string, error) {
	if args[0] == "set-option" {
		return "", nil
	}
	switch strings.Join(args, " ") {
	case "list-windows -a -F #{window_id}\t#{window_index}\t#{session_id}":
		return "@5\t1\t$1\n@6\t2\t$1", nil
	case "list-windows -a -F #{@crew_branch}":
		return "feat/a", nil
	case "show-options -wqv -t @5 @crew_branch":
		return "feat/a", nil
	case "show-options -wqv -t @5 @crew_id":
		return "c1", nil
	case "show-options -wqv -t @6 @crew_branch", "show-options -wqv -t @6 @crew_id":
		return "", nil
	case "list-panes -a -F #{window_id}\t#{pane_id}\t#{pane_index}":
		return "@6\t%7\t0\n@5\t%8\t0", nil
	}
	return "", tmuxtest.ErrNoServer
}

func TestStampCardsWritesLeadWindowAndDispatcherSummary(t *testing.T) {
	dir := t.TempDir()
	crewDir := filepath.Join(dir, "crew")
	if err := os.MkdirAll(crewDir, 0o755); err != nil {
		t.Fatal(err)
	}
	const crew = "c1"
	events := []map[string]any{
		{"ts": 1791359999000, "crew_id": crew, "from": "worker:feat/a#s1", "kind": "status",
			"body": map[string]any{"state": "working", "detail": "execute"}},
	}
	var raw strings.Builder
	for _, ev := range events {
		b, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		raw.Write(b)
		raw.WriteByte('\n')
	}
	logPath := filepath.Join(crewDir, "events.jsonl")
	if err := os.WriteFile(logPath, []byte(raw.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(crewDir, "pane"), []byte("%7\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	paths := bus.Paths{Common: dir, Dir: crewDir, Log: logPath}

	tm := &tmuxtest.Fake{Func: cardTmux}
	o := Options{Stderr: io.Discard, Probes: Probes{Tmux: tm}}
	w := tmuxcards.NewWriter()
	const now = 1791360000.0

	if err := o.stampCards(context.Background(), paths, crewDir, crew, now, w); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"set-option -wu -t @5 @crew_ac",
		"set-option -wu -t @5 @crew_alert",
		"set-option -wu -t @5 @crew_model_short",
		"set-option -w -t @5 @crew_phase execute",
		"set-option -w -t @5 @crew_phase_step 3/6",
		"set-option -wu -t @5 @crew_tier",
		"set-option -w -t @6 @crew_summary 1 agents",
	}
	if got := setOptionCalls(tm.Calls()); !slices.Equal(got, want) {
		t.Fatalf("first pass:\n got %q\nwant %q", got, want)
	}

	before := len(tm.Calls())
	if err := o.stampCards(context.Background(), paths, crewDir, crew, now, w); err != nil {
		t.Fatal(err)
	}
	if got := setOptionCalls(tm.Calls()[before:]); len(got) != 0 {
		t.Fatalf("an unchanged bus wrote %q", got)
	}
}

// setOptionCalls is the set-option calls among the recorded tmux calls.
func setOptionCalls(calls []string) []string {
	var out []string
	for _, c := range calls {
		if strings.HasPrefix(c, "set-option ") {
			out = append(out, c)
		}
	}
	return out
}
