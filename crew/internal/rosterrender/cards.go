package rosterrender

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/roster"
	"github.com/noamsto/dispatcher/crew/internal/tmuxcards"
	"github.com/noamsto/dispatcher/crew/internal/tmuxstamp"
)

// stampCards sets the window cards of crew's local workers and the crew summary on
// its dispatcher's window. Windows are found through their own @crew_branch and
// @crew_id stamps, never by name.
func (o Options) stampCards(ctx context.Context, paths bus.Paths, cdir, crew string, nowSec float64, w *tmuxcards.Writer) error {
	bc, err := paths.Crew(crew)
	if err != nil {
		return err
	}
	events, err := bus.ReadEvents(bc.Log)
	if errors.Is(err, bus.ErrNoLog) {
		return nil
	}
	if err != nil {
		return err
	}
	docs := make([]any, len(events))
	for i, ev := range events {
		docs[i] = ev.Doc
	}
	rp, live := o.passProbes(ctx, paths.Common, func() map[string]bool { return roster.Windows(ctx, o.Probes.Tmux) })
	rows, err := roster.Fold(ctx, docs, crew, nowSec, rp)
	if err != nil {
		return err
	}
	leads, alive, err := leadWindows(ctx, o, crew)
	if err != nil {
		return err
	}
	digest := tmuxcards.Fold(docs)
	want := map[string]map[string]string{}
	var summaryRows []tmuxcards.Row
	for _, row := range rows {
		// A row the roster does not draw is a dead worker: it counts nowhere.
		if !live.Drawn(row) {
			continue
		}
		r := cardRow(row, crew)
		summaryRows = append(summaryRows, r)
		win, ok := leads[r.Branch]
		if !ok || !r.Local {
			continue
		}
		if _, seen := want[win]; !seen {
			want[win] = digest.CardOf(r).Values()
		}
	}
	if win, ok := o.dispatcherWindow(ctx, cdir); ok {
		want[win] = map[string]string{tmuxcards.SummaryOption: tmuxcards.Summary(summaryRows, o.hotWindows(nowSec))}
	}
	w.Sync(ctx, o.Probes.Tmux, want, alive)
	return nil
}

// cardRow is the part of a roster row a card reads. A row with no host is this
// machine's worker.
func cardRow(row map[string]any, crew string) tmuxcards.Row {
	str := func(k string) string {
		s, _ := row[k].(string)
		return s
	}
	return tmuxcards.Row{
		Crew: crew, Branch: str("branch"), State: str("state"), Detail: str("detail"),
		Model: str("model"), Tier: str("tier"), Local: str("host") == "",
	}
}

// leadWindows maps each branch of crew to the window that carries its lead stamps,
// and returns the ids of every window tmux lists.
func leadWindows(ctx context.Context, o Options, crew string) (map[string]string, map[string]bool, error) {
	wins, err := tmuxstamp.Windows(ctx, o.Probes.Tmux)
	if err != nil {
		return nil, nil, err
	}
	leads := map[string]string{}
	alive := map[string]bool{}
	for _, win := range wins {
		alive[win.ID] = true
		id, _, _ := tmuxstamp.WindowOption(ctx, o.Probes.Tmux, win.ID, "@crew_id")
		branch, ok, _ := tmuxstamp.WindowOption(ctx, o.Probes.Tmux, win.ID, "@crew_branch")
		if id == crew && ok && branch != "" {
			leads[branch] = win.ID
		}
	}
	return leads, alive, nil
}

// dispatcherWindow is the window holding the crew's dispatcher pane, which the
// crew dir records. ok is false when there is none.
func (o Options) dispatcherWindow(ctx context.Context, cdir string) (string, bool) {
	raw, err := os.ReadFile(filepath.Join(cdir, "pane"))
	if err != nil {
		return "", false
	}
	pane := strings.TrimSpace(string(raw))
	if pane == "" {
		return "", false
	}
	panes, err := tmuxstamp.Panes(ctx, o.Probes.Tmux)
	if err != nil {
		return "", false
	}
	for _, p := range panes {
		if p.ID == pane {
			return p.Window, true
		}
	}
	return "", false
}

// hotWindows is the budget readings that carry a used percentage.
func (o Options) hotWindows(nowSec float64) []tmuxcards.Hot {
	var hot []tmuxcards.Hot
	for _, r := range o.engineReadings(nowSec) {
		if r.pct != nil {
			hot = append(hot, tmuxcards.Hot{Engine: r.name, Pct: *r.pct})
		}
	}
	return hot
}
