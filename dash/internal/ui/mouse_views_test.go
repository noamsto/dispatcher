package ui

import (
	"fmt"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/noamsto/dispatcher/dash/internal/data"
	vm "github.com/noamsto/dispatcher/dash/internal/view"
)

func wheel(b tea.MouseButton) tea.MouseMsg {
	return tea.MouseMsg{Action: tea.MouseActionPress, Button: b}
}

func TestMouseViewsWheelLive(t *testing.T) {
	snap := boardSnapshot()
	var v view = testLiveView(snap, allLoaded, liveDeps{}, fixedNow(snap))
	if len(v.(liveView).rows) < 3 {
		t.Fatalf("fixture has %d rows, want >= 3", len(v.(liveView).rows))
	}
	v, _ = v.Update(wheel(tea.MouseButtonWheelDown))
	v, _ = v.Update(wheel(tea.MouseButtonWheelDown))
	if got := v.(liveView).cursor; got != 2 {
		t.Fatalf("cursor after 2 wheel-down = %d, want 2", got)
	}
	v, _ = v.Update(wheel(tea.MouseButtonWheelUp))
	if got := v.(liveView).cursor; got != 1 {
		t.Fatalf("cursor after wheel-up = %d, want 1", got)
	}
}

func TestMouseViewsWheelBoard(t *testing.T) {
	m := boardModel(t, 120, 40)
	v := m.views[boardTab]
	v, _ = v.Update(wheel(tea.MouseButtonWheelDown))
	if got := v.(boardView).cursor; got != 1 {
		t.Fatalf("cursor after wheel-down = %d, want 1", got)
	}
	v, _ = v.Update(wheel(tea.MouseButtonWheelUp))
	if got := v.(boardView).cursor; got != 0 {
		t.Fatalf("cursor after wheel-up = %d, want 0", got)
	}
}

func TestMouseViewsWheelRuns(t *testing.T) {
	var v view = mouseRunsView(t, 3, 8)
	v, _ = v.Update(wheel(tea.MouseButtonWheelDown))
	if rv := v.(runsView); rv.ratingsCursor != 1 || rv.rowsCursor != 0 {
		t.Fatalf("ratings focus: cursors = %d/%d, want 1/0", rv.ratingsCursor, rv.rowsCursor)
	}
	rv := v.(runsView)
	rv.focus = 1
	v, _ = rv.Update(wheel(tea.MouseButtonWheelDown))
	if rv := v.(runsView); rv.ratingsCursor != 1 || rv.rowsCursor != 1 {
		t.Fatalf("rows focus: cursors = %d/%d, want 1/1", rv.ratingsCursor, rv.rowsCursor)
	}
}

func TestMouseViewsWheelBudget(t *testing.T) {
	var v view = testBudgetView(loadSnapshot(t), allLoaded)
	if len(v.(budgetView).sel) < 2 {
		t.Fatalf("fixture has %d windows, want >= 2", len(v.(budgetView).sel))
	}
	v, _ = v.Update(wheel(tea.MouseButtonWheelDown))
	if got := v.(budgetView).cursor; got != 1 {
		t.Fatalf("cursor after wheel-down = %d, want 1", got)
	}
	v, _ = v.Update(wheel(tea.MouseButtonWheelUp))
	if got := v.(budgetView).cursor; got != 0 {
		t.Fatalf("cursor after wheel-up = %d, want 0", got)
	}
}

// mouseRunsView is a Runs view of nRatings ratings and nRows retro rows
// that has drawn a 80x24 frame, so its click geometry is known.
func mouseRunsView(t *testing.T, nRatings, nRows int) runsView {
	t.Helper()
	var rv vm.RunsView
	rv.Loaded, rv.RatingsLoaded, rv.RetroLoaded = true, true, true
	for i := range nRatings {
		rv.RatingsGroups = append(rv.RatingsGroups, data.RatingGroup{
			Tier: "standard", Engine: "claude", Model: fmt.Sprintf("m%02d", i),
		})
	}
	rv.Retro = &data.RetroReport{}
	for i := range nRows {
		rv.Retro.Rows = append(rv.Retro.Rows, data.RetroRow{
			Kind: "run", Branch: fmt.Sprintf("feat/%d", i), Tier: "standard",
			Engine: "claude", Model: "m", Outcome: "merged", T0: int64(1000 - i),
		})
	}
	v := newRunsView(rv)
	v.View(80, 24)
	return v
}

func mouseClick(y int) tea.MouseMsg {
	return tea.MouseMsg{X: 4, Y: y, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft}
}

func TestMouseViewsClickRunsRatings(t *testing.T) {
	var v view = mouseRunsView(t, 3, 8)
	rv := v.(runsView)
	rv.focus = 1
	// title, header, then ratings rows from Y=2.
	v, _ = rv.Update(mouseClick(3))
	if rv := v.(runsView); rv.focus != 0 || rv.ratingsCursor != 1 {
		t.Fatalf("focus/cursor = %d/%d, want 0/1", rv.focus, rv.ratingsCursor)
	}
	// Below the last ratings row is the rows pane's title or rows, never a ratings row.
	v, _ = v.Update(mouseClick(0))
	if rv := v.(runsView); rv.ratingsCursor != 1 {
		t.Fatalf("title click moved the ratings cursor to %d", rv.ratingsCursor)
	}
}

func TestMouseViewsClickRunsRows(t *testing.T) {
	// 3 ratings make the top pane 5 lines, well short of h/2 = 12, so the
	// rows pane title sits at Y=5 and its first row at Y=6.
	var v view = mouseRunsView(t, 3, 8)
	v, _ = v.Update(mouseClick(6 + 2))
	if rv := v.(runsView); rv.focus != 1 || rv.rowsCursor != 2 {
		t.Fatalf("focus/cursor = %d/%d, want 1/2", rv.focus, rv.rowsCursor)
	}
	v, _ = v.Update(mouseClick(5))
	if rv := v.(runsView); rv.rowsCursor != 2 {
		t.Fatalf("title click moved the rows cursor to %d", rv.rowsCursor)
	}
	v, _ = v.Update(mouseClick(23))
	if rv := v.(runsView); rv.rowsCursor != 2 {
		t.Fatalf("click past the last row moved the cursor to %d", rv.rowsCursor)
	}
}

func TestMouseViewsClickRunsIgnoredInDetail(t *testing.T) {
	rv := mouseRunsView(t, 3, 8)
	rv.focus, rv.detail = 1, true
	nv, _ := rv.Update(mouseClick(8))
	if got := nv.(runsView).rowsCursor; got != 0 {
		t.Fatalf("click in detail moved the cursor to %d", got)
	}
}

func TestMouseViewsEnableMouse(t *testing.T) {
	snap := boardSnapshot()
	views := map[string]view{
		"live":   testLiveView(snap, allLoaded, liveDeps{}, fixedNow(snap)),
		"board":  testModel(snap).views[boardTab],
		"budget": testBudgetView(snap, allLoaded),
		"runs":   testRunsView(snap, allLoaded),
	}
	for name, v := range views {
		h, ok := v.(tabHooks)
		if !ok {
			t.Errorf("%s: no tab hooks", name)
			continue
		}
		_, cmd := h.enter(nil)
		if cmd == nil || fmt.Sprintf("%T", cmd()) != "tea.enableMouseCellMotionMsg" {
			t.Errorf("%s: enter does not enable mouse", name)
		}
		_, cmd = h.leave()
		if cmd == nil || fmt.Sprintf("%T", cmd()) != "tea.disableMouseMsg" {
			t.Errorf("%s: leave does not disable mouse", name)
		}
	}
}

func TestMouseViewsClickRunsBlankBelowWindow(t *testing.T) {
	// 40 rows overflow the 11-line rows window; the blank lines under it
	// must not select a row that is scrolled off screen.
	var v view = mouseRunsView(t, 3, 40)
	v, _ = v.Update(mouseClick(22))
	if rv := v.(runsView); rv.focus == 1 || rv.rowsCursor != 0 {
		t.Fatalf("blank click: focus/cursor = %d/%d", rv.focus, rv.rowsCursor)
	}
}
