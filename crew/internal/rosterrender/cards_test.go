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
	"github.com/noamsto/dispatcher/crew/internal/git/gittest"
	"github.com/noamsto/dispatcher/crew/internal/roster"
	"github.com/noamsto/dispatcher/crew/internal/tmux/tmuxtest"
	"github.com/noamsto/dispatcher/crew/internal/tmuxcards"
)

// foldBus is the bus fold a pass hands the window cards, read at now.
func foldBus(t *testing.T, o Options, paths bus.Paths, crew string, now float64) *busFold {
	t.Helper()
	ctx := t.Context()
	rp, live := o.passProbes(ctx, paths.Common, func() map[string]bool { return roster.Windows(ctx, o.Probes.Tmux) })
	_, fold, err := model(ctx, paths, crew, now, nil, rp, live)
	if err != nil {
		t.Fatal(err)
	}
	return fold
}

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

	if err := o.stampCards(context.Background(), crewDir, crew, foldBus(t, o, paths, crew, now), now, w); err != nil {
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
	if err := o.stampCards(context.Background(), crewDir, crew, foldBus(t, o, paths, crew, now), now, w); err != nil {
		t.Fatal(err)
	}
	if got := setOptionCalls(tm.Calls()[before:]); len(got) != 0 {
		t.Fatalf("an unchanged bus wrote %q", got)
	}
}

// doneWorkerTmux answers the tmux reads for a finished worker whose window is
// still open: a live window for feat/a, one for feat/done, one for the reaped
// feat/reaped, one for the failed feat/failed, the dispatcher pane in a fifth.
func doneWorkerTmux(args []string) (string, error) {
	if args[0] == "set-option" {
		return "", nil
	}
	switch strings.Join(args, " ") {
	case "list-windows -a -F #{window_id}\t#{window_index}\t#{session_id}":
		return "@5\t1\t$1\n@6\t2\t$1\n@7\t3\t$1\n@8\t4\t$1\n@9\t5\t$1", nil
	case "list-windows -a -F #{@crew_branch}":
		return "feat/a\nfeat/done\nfeat/reaped\nfeat/failed", nil
	case "show-options -wqv -t @5 @crew_branch":
		return "feat/a", nil
	case "show-options -wqv -t @5 @crew_id":
		return "c1", nil
	case "show-options -wqv -t @7 @crew_branch":
		return "feat/done", nil
	case "show-options -wqv -t @7 @crew_id":
		return "c1", nil
	case "show-options -wqv -t @8 @crew_branch":
		return "feat/reaped", nil
	case "show-options -wqv -t @8 @crew_id":
		return "c1", nil
	case "show-options -wqv -t @9 @crew_branch":
		return "feat/failed", nil
	case "show-options -wqv -t @9 @crew_id":
		return "c1", nil
	case "show-options -wqv -t @6 @crew_branch", "show-options -wqv -t @6 @crew_id":
		return "", nil
	case "list-panes -a -F #{window_id}\t#{pane_id}\t#{pane_index}":
		return "@6\t%7\t0\n@5\t%8\t0\n@7\t%9\t0\n@8\t%10\t0\n@9\t%11\t0", nil
	}
	return "", tmuxtest.ErrNoServer
}

// TestStampCardsKeepsAFinishedWorkerOnItsLiveWindow pins #2135: a worker that
// said done while its worktree is gone is a row the roster no longer draws, but
// its window still stands and still carries its card.
func TestStampCardsKeepsAFinishedWorkerOnItsLiveWindow(t *testing.T) {
	dir := t.TempDir()
	crewDir := filepath.Join(dir, "crew")
	if err := os.MkdirAll(crewDir, 0o755); err != nil {
		t.Fatal(err)
	}
	const crew = "c1"
	events := []map[string]any{
		{"ts": 1791359900000, "crew_id": crew, "kind": "dispatch", "branch": "feat/done",
			"tier": "standard", "model": "claude/opus-4.5"},
		{"ts": 1791359999000, "crew_id": crew, "from": "worker:feat/a#s1", "kind": "status",
			"body": map[string]any{"state": "working", "detail": "execute"}},
		{"ts": 1791359998000, "crew_id": crew, "from": "worker:feat/done#s2", "kind": "status",
			"body": map[string]any{"state": "done", "detail": "follow-ups: untracked"}},
		{"ts": 1791359899000, "crew_id": crew, "kind": "dispatch", "branch": "feat/failed",
			"tier": "trivial", "model": "claude/haiku-4.5"},
		{"ts": 1791359996500, "crew_id": crew, "from": "worker:feat/failed#s4", "kind": "status",
			"body": map[string]any{"state": "failed", "detail": "gate thrash"}},
		{"ts": 1791359996000, "crew_id": crew, "from": "worker:feat/reaped#s3", "kind": "status",
			"body": map[string]any{"state": "working", "detail": "execute"}},
		{"ts": 1791359997000, "crew_id": crew, "from": "worker:feat/reaped#s3", "kind": "status",
			"body": map[string]any{"state": "reaped", "detail": "PR #999 MERGED"}},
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

	tm := &tmuxtest.Fake{Func: doneWorkerTmux}
	// No worktree stands for either branch, so the finished row is not drawn.
	o := Options{
		Stderr: io.Discard,
		Probes: Probes{Tmux: tm},
		Git:    &gittest.Fake{Func: func(string, []string) (string, error) { return "", nil }},
	}
	const now = 1791360000.0
	fold := foldBus(t, o, paths, crew, now)

	var doneRow, workingRow, reapedRow, failedRow map[string]any
	for _, row := range fold.rows {
		switch row["branch"] {
		case "feat/done":
			doneRow = row
		case "feat/a":
			workingRow = row
		case "feat/failed":
			failedRow = row
		case "feat/reaped":
			reapedRow = row
		}
	}
	if s, _ := doneRow["state"].(string); s != "done" {
		t.Fatalf("no done row for feat/done: %v", doneRow)
	}
	if fold.live.Drawn(doneRow) {
		t.Fatal("the fixture draws the finished row, so it pins nothing")
	}
	if !fold.live.Drawn(workingRow) {
		t.Fatal("the fixture does not draw the working row")
	}
	if s, _ := reapedRow["state"].(string); s != "reaped" {
		t.Fatalf("no reaped row for feat/reaped: %v", reapedRow)
	}
	if fold.live.Drawn(reapedRow) {
		t.Fatal("the fixture draws the reaped row, so it pins nothing")
	}
	if s, _ := failedRow["state"].(string); s != "failed" {
		t.Fatalf("no failed row for feat/failed: %v", failedRow)
	}
	if fold.live.Drawn(failedRow) {
		t.Fatal("the fixture draws the failed row, so it pins nothing")
	}

	w := tmuxcards.NewWriter()
	if err := o.stampCards(context.Background(), crewDir, crew, fold, now, w); err != nil {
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
		"set-option -wu -t @7 @crew_ac",
		"set-option -wu -t @7 @crew_alert",
		"set-option -w -t @7 @crew_model_short opus",
		"set-option -w -t @7 @crew_phase done",
		"set-option -wu -t @7 @crew_phase_step",
		"set-option -w -t @7 @crew_tier std",
		"set-option -wu -t @9 @crew_ac",
		"set-option -wu -t @9 @crew_alert",
		"set-option -w -t @9 @crew_model_short haiku",
		"set-option -w -t @9 @crew_phase failed",
		"set-option -wu -t @9 @crew_phase_step",
		"set-option -w -t @9 @crew_tier triv",
	}
	if got := setOptionCalls(tm.Calls()); !slices.Equal(got, want) {
		t.Fatalf("finished worker:\n got %q\nwant %q", got, want)
	}
	for _, call := range setOptionCalls(tm.Calls()) {
		if strings.Contains(call, "@8") {
			t.Fatalf("a reaped worker's live window was stamped: %q", call)
		}
	}
}

// TestStampCardsKeepsTheCardWhenTheRowStopsBeingDrawn pins the reported sequence
// on one writer: the card is stamped while the finished worker's worktree still
// stands, and the pass that stops drawing the row leaves the card standing.
func TestStampCardsKeepsTheCardWhenTheRowStopsBeingDrawn(t *testing.T) {
	dir := t.TempDir()
	crewDir := filepath.Join(dir, "crew")
	if err := os.MkdirAll(crewDir, 0o755); err != nil {
		t.Fatal(err)
	}
	const crew = "c1"
	events := []map[string]any{
		{"ts": 1791359900000, "crew_id": crew, "kind": "dispatch", "branch": "feat/done",
			"tier": "standard", "model": "claude/opus-4.5"},
		{"ts": 1791359999000, "crew_id": crew, "from": "worker:feat/a#s1", "kind": "status",
			"body": map[string]any{"state": "working", "detail": "execute"}},
		{"ts": 1791359998000, "crew_id": crew, "from": "worker:feat/done#s2", "kind": "status",
			"body": map[string]any{"state": "done", "detail": "follow-ups: untracked"}},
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

	tm := &tmuxtest.Fake{Func: doneWorkerTmux}
	const now = 1791360000.0
	w := tmuxcards.NewWriter()

	// The worktree still stands, so the finished row is drawn and its card stamped.
	onDisk := Options{
		Stderr: io.Discard,
		Probes: Probes{Tmux: tm},
		Git: &gittest.Fake{Func: func(string, []string) (string, error) {
			return "worktree /w/main\nbranch refs/heads/main\n\nworktree /w/done\nbranch refs/heads/feat/done\n", nil
		}},
	}
	fold := foldBus(t, onDisk, paths, crew, now)
	var doneRow map[string]any
	for _, row := range fold.rows {
		if row["branch"] == "feat/done" {
			doneRow = row
		}
	}
	if !fold.live.Drawn(doneRow) {
		t.Fatal("the fixture does not draw the finished row while its worktree stands")
	}
	if err := onDisk.stampCards(context.Background(), crewDir, crew, fold, now, w); err != nil {
		t.Fatal(err)
	}
	const phase = "set-option -w -t @7 @crew_phase done"
	if got := setOptionCalls(tm.Calls()); !slices.Contains(got, phase) {
		t.Fatalf("no %q in %q", phase, got)
	}

	// The worktree is reaped, so the row stops being drawn. The same writer must
	// leave the card on the window that still stands.
	gone := Options{
		Stderr: io.Discard,
		Probes: Probes{Tmux: tm},
		Git:    &gittest.Fake{Func: func(string, []string) (string, error) { return "", nil }},
	}
	fold2 := foldBus(t, gone, paths, crew, now)
	var row2 map[string]any
	for _, row := range fold2.rows {
		if row["branch"] == "feat/done" {
			row2 = row
		}
	}
	if fold2.live.Drawn(row2) {
		t.Fatal("the second pass still draws the row, so it pins nothing")
	}
	before := len(tm.Calls())
	if err := gone.stampCards(context.Background(), crewDir, crew, fold2, now, w); err != nil {
		t.Fatal(err)
	}
	for _, call := range setOptionCalls(tm.Calls()[before:]) {
		if strings.Contains(call, "@7") {
			t.Fatalf("the card was unset when the row stopped being drawn: %q", call)
		}
	}
}

func setOptionCalls(calls []string) []string {
	var out []string
	for _, c := range calls {
		if strings.HasPrefix(c, "set-option ") {
			out = append(out, c)
		}
	}
	return out
}

// fiveWorkerTmux answers the tmux reads for the five-worker fixture: one lead
// window per branch and the dispatcher pane in its own window.
func fiveWorkerTmux(args []string) (string, error) {
	if args[0] == "set-option" {
		return "", nil
	}
	leads := map[string]string{"feat/execute": "@1", "feat/review": "@2", "feat/prdone": "@3", "feat/quota": "@4", "feat/ask": "@5"}
	switch strings.Join(args, " ") {
	case "list-windows -a -F #{window_id}\t#{window_index}\t#{session_id}":
		out := []string{"@6\t6\t$1"}
		for _, win := range leads {
			out = append(out, win+"\t1\t$1")
		}
		return strings.Join(out, "\n"), nil
	case "list-windows -a -F #{@crew_branch}":
		var out []string
		for b := range leads {
			out = append(out, b)
		}
		return strings.Join(out, "\n"), nil
	case "list-panes -a -F #{window_id}\t#{pane_id}\t#{pane_index}":
		return "@6\t%9\t0", nil
	}
	if len(args) == 5 && args[0] == "show-options" {
		for b, win := range leads {
			if args[3] == win {
				switch args[4] {
				case "@crew_branch":
					return b, nil
				case "@crew_id":
					return "c1", nil
				}
			}
		}
		return "", nil
	}
	return "", tmuxtest.ErrNoServer
}

func TestStampCardsFiveWorkerBus(t *testing.T) {
	dir := t.TempDir()
	crewDir := filepath.Join(dir, "crew")
	if err := os.MkdirAll(crewDir, 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../tmuxcards/testdata/bus.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(crewDir, "events.jsonl")
	if err := os.WriteFile(logPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(crewDir, "pane"), []byte("%9\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	paths := bus.Paths{Common: dir, Dir: crewDir, Log: logPath}
	tm := &tmuxtest.Fake{Func: fiveWorkerTmux}
	o := Options{Stderr: io.Discard, Probes: Probes{Tmux: tm}}
	if err := o.stampCards(context.Background(), crewDir, "c1", foldBus(t, o, paths, "c1", 1791360000.0), 1791360000.0, tmuxcards.NewWriter()); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"set-option -wu -t @1 @crew_ac",
		"set-option -wu -t @1 @crew_alert",
		"set-option -wu -t @1 @crew_model_short",
		"set-option -w -t @1 @crew_phase execute",
		"set-option -w -t @1 @crew_phase_step 3/6",
		"set-option -wu -t @1 @crew_tier",
		"set-option -w -t @2 @crew_ac 5/7",
		"set-option -wu -t @2 @crew_alert",
		"set-option -wu -t @2 @crew_model_short",
		"set-option -w -t @2 @crew_phase review",
		"set-option -w -t @2 @crew_phase_step 5/6",
		"set-option -wu -t @2 @crew_tier",
		"set-option -w -t @3 @crew_ac 2/2",
		"set-option -wu -t @3 @crew_alert",
		"set-option -wu -t @3 @crew_model_short",
		"set-option -w -t @3 @crew_phase pr_open",
		"set-option -wu -t @3 @crew_phase_step",
		"set-option -wu -t @3 @crew_tier",
		"set-option -wu -t @4 @crew_ac",
		"set-option -w -t @4 @crew_alert quota",
		"set-option -wu -t @4 @crew_model_short",
		"set-option -w -t @4 @crew_phase execute",
		"set-option -w -t @4 @crew_phase_step 3/6",
		"set-option -wu -t @4 @crew_tier",
		"set-option -wu -t @5 @crew_ac",
		"set-option -w -t @5 @crew_alert ask",
		"set-option -wu -t @5 @crew_model_short",
		"set-option -w -t @5 @crew_phase execute",
		"set-option -w -t @5 @crew_phase_step 3/6",
		"set-option -wu -t @5 @crew_tier",
		"set-option -w -t @6 @crew_summary 4 agents · 2 blocked",
	}
	if got := setOptionCalls(tm.Calls()); !slices.Equal(got, want) {
		t.Fatalf("five-worker pass:\n got %q\nwant %q", got, want)
	}
}

// TestStampCardsLeavesDeadWorkersOutOfTheSummary pins that a blocked row whose
// window is gone, and whose row is stale, counts nowhere.
func TestStampCardsLeavesDeadWorkersOutOfTheSummary(t *testing.T) {
	dir := t.TempDir()
	crewDir := filepath.Join(dir, "crew")
	if err := os.MkdirAll(crewDir, 0o755); err != nil {
		t.Fatal(err)
	}
	live := `{"ts":1791359999000,"crew_id":"c1","from":"worker:feat/a#s1","kind":"status","body":{"state":"working","detail":"execute"}}`
	dead := `{"ts":1000,"crew_id":"c1","from":"worker:feat/dead#s2","kind":"status","body":{"state":"blocked","detail":"need a decision"}}`
	logPath := filepath.Join(crewDir, "events.jsonl")
	if err := os.WriteFile(logPath, []byte(live+"\n"+dead+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(crewDir, "pane"), []byte("%7\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	paths := bus.Paths{Common: dir, Dir: crewDir, Log: logPath}
	tm := &tmuxtest.Fake{Func: cardTmux}
	o := Options{Stderr: io.Discard, Probes: Probes{Tmux: tm}}
	if err := o.stampCards(context.Background(), crewDir, "c1", foldBus(t, o, paths, "c1", 1791360000.0), 1791360000.0, tmuxcards.NewWriter()); err != nil {
		t.Fatal(err)
	}
	const summary = "set-option -w -t @6 @crew_summary 1 agents"
	if got := setOptionCalls(tm.Calls()); !slices.Contains(got, summary) {
		t.Fatalf("summary not %q in %q", summary, got)
	}
}
