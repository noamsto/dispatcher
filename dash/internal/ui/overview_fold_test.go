package ui

import (
	"fmt"
	"strings"
	"testing"

	vm "github.com/noamsto/dispatcher/dash/internal/view"
	"github.com/noamsto/dispatcher/dash/internal/view/viewtest"
)

// foldInputs is one crew of live working workers plus finished ones: done,
// failed, and done-but-kept-for-cleanup (stale).
func foldInputs(live, done, failed, stale int) vm.Inputs {
	in := viewtest.Inputs()
	in.Snap.Roster.Peers = nil
	in.Snap.Roster.Crews = in.Snap.Roster.Crews[:1]
	var ws []map[string]any
	add := func(prefix string, n int, state string, cleanup bool) {
		for i := range n {
			ws = append(ws, map[string]any{
				"branch": fmt.Sprintf("feat/%s%d", prefix, i), "from": fmt.Sprintf("worker:feat/%s%d", prefix, i),
				"state": state, "needs_cleanup": cleanup, "ts": int64(1794800000000 + i*1000),
				"engine": "claude", "model": "sonnet", "tier": "standard", "title": prefix + " task",
			})
		}
	}
	add("live", live, "working", false)
	add("done", done, "done", false)
	add("fail", failed, "failed", false)
	add("stale", stale, "done", true)
	in.Snap.Roster.Crews[0].Workers = ws
	return in
}

func foldView(t *testing.T, in vm.Inputs, w, h int) overviewView {
	t.Helper()
	asciiProfile(t)
	v := newOverviewView(in, overviewNow)
	v.View(w, h)
	return v
}

func foldSel(v overviewView) int { return v.layout().sel.worker }

func ovShowsFold(pl panelLayout) bool {
	for _, it := range pl.items {
		if it.kind == eFold {
			return true
		}
	}
	return false
}

func TestOverviewFoldMixed(t *testing.T) {
	v := foldView(t, foldInputs(3, 6, 2, 3), 150, 40)
	folded := stripped(v.View(150, 40))
	for _, want := range []string{"▸ finished: 6 done · 2 failed · 3 stale", "▸ finished: 6 done · 2 failed "} {
		if !strings.Contains(folded, want) {
			t.Errorf("folded view lacks %q:\n%s", want, folded)
		}
	}
	for _, hidden := range []string{"feat/done0", "feat/fail0 standard", "feat/stale0 standard"} {
		if strings.Contains(folded, hidden) {
			t.Errorf("folded view shows finished worker %s", hidden)
		}
	}
	if !strings.Contains(folded, "9 of 14 done") {
		t.Errorf("header count changed:\n%s", folded)
	}
	checkGolden(t, "overview_fold_folded_150x40.golden", v.View(150, 40), 150, 40)

	v, _ = ovKeys(ovAt(t, v, panelChecklists, 0), "z")
	open := stripped(v.View(150, 40))
	if !strings.Contains(open, "▾ finished: 6 done · 2 failed · 3 stale") || !strings.Contains(open, "feat/done0") {
		t.Errorf("expanded view lacks the finished rows:\n%s", open)
	}
	if !strings.Contains(open, "9 of 14 done") {
		t.Errorf("header count changed when expanded:\n%s", open)
	}
	checkGolden(t, "overview_fold_expanded_150x40.golden", v.View(150, 40), 150, 40)
}

func TestOverviewFoldNoFinished(t *testing.T) {
	v := foldView(t, foldInputs(3, 0, 0, 0), 150, 40)
	if got := stripped(v.View(150, 40)); strings.Contains(got, "finished:") {
		t.Errorf("summary row with nothing finished:\n%s", got)
	}
	v, _ = ovKeys(ovAt(t, v, panelChecklists, 0), "z", "enter")
	if v.mode != ovDetail || foldSel(v) < 0 {
		t.Errorf("z with nothing to fold broke selection: mode=%v sel=%d", v.mode, foldSel(v))
	}
}

func TestOverviewFoldOnlyFinished(t *testing.T) {
	v := foldView(t, foldInputs(0, 2, 1, 0), 150, 40)
	if got := stripped(v.View(150, 40)); !strings.Contains(got, "▸ finished: 2 done · 1 failed") || strings.Contains(got, "feat/done0") {
		t.Errorf("want the summary row alone:\n%s", got)
	}
	v.setFocus(panelChecklists)
	if foldSel(v) != foldStop {
		t.Fatalf("focus left the strip with %d selected, want the summary row", foldSel(v))
	}
	v, _ = ovKeys(v, "enter")
	if v.mode != ovNormal || !v.st.foldOpen || !strings.Contains(stripped(v.View(150, 40)), "feat/done0") {
		t.Errorf("enter on the summary row did not expand: mode=%v open=%v", v.mode, v.st.foldOpen)
	}
}

func TestOverviewFoldCursor(t *testing.T) {
	v := foldView(t, foldInputs(3, 2, 1, 1), 150, 40)
	for _, p := range []ovPanel{panelChecklists, panelAgents} {
		w := ovAt(t, v, p, 0)
		w, _ = ovKeys(w, "j", "j")
		if selBranch(w) != "feat/live2" {
			t.Fatalf("panel %v: two j reached %q, want feat/live2", p, selBranch(w))
		}
		w, _ = ovKeys(w, "j")
		if foldSel(w) != foldStop || w.st.focus != p {
			t.Errorf("panel %v: j from the last live row: sel=%d focus=%v", p, foldSel(w), w.st.focus)
		}
		w, _ = ovKeys(w, "k")
		if selBranch(w) != "feat/live2" {
			t.Errorf("panel %v: k from the summary row: %q", p, selBranch(w))
		}
		w, _ = ovKeys(w, "j", "enter")
		if !w.st.foldOpen || foldSel(w) != foldStop {
			t.Errorf("panel %v: enter on the summary row: open=%v sel=%d", p, w.st.foldOpen, foldSel(w))
		}
		w, _ = ovKeys(w, "j")
		if selBranch(w) != "feat/done0" {
			t.Errorf("panel %v: j into the expanded rows: %q", p, selBranch(w))
		}
		w, _ = ovKeys(w, "k", "enter")
		if w.st.foldOpen || foldSel(w) != foldStop {
			t.Errorf("panel %v: enter folds again: open=%v sel=%d", p, w.st.foldOpen, foldSel(w))
		}
	}
}

func TestOverviewFoldKeyAndActions(t *testing.T) {
	v := foldView(t, foldInputs(2, 2, 0, 0), 150, 40)
	v = ovAt(t, v, panelChecklists, 0)
	v, _ = ovKeys(v, "z")
	if !v.st.foldOpen {
		t.Fatal("z did not expand")
	}
	v, _ = ovKeys(v, "z")
	if v.st.foldOpen {
		t.Error("z did not fold again")
	}
	v, _ = ovKeys(v, "j", "j", "enter")
	if v.mode != ovNormal {
		t.Error("enter on the summary row opened the detail overlay")
	}
	if _, cmd := ovKeys(v, "p"); status(t, cmd) != "peek: no worker selected" {
		t.Error("an action ran with the summary row selected")
	}
	v, _ = ovKeys(v, "enter", "z")
	if !v.st.foldOpen || foldSel(v) != foldStop {
		t.Errorf("z on the summary row: open=%v sel=%d", v.st.foldOpen, foldSel(v))
	}
}

func TestOverviewFoldEdges(t *testing.T) {
	v := foldView(t, foldInputs(12, 3, 0, 0), 100, 20)
	v = ovAt(t, v, panelChecklists, 0)
	first := foldSel(v)
	v, _ = ovKeys(v, "G")
	pl := v.layout().panels[panelChecklists]
	if foldSel(v) != foldStop || !ovShowsFold(pl) {
		t.Errorf("G: sel=%d, summary row drawn=%v", foldSel(v), ovShowsFold(pl))
	}
	v, _ = ovKeys(v, "pgdown")
	if foldSel(v) != foldStop {
		t.Errorf("pgdown moved the summary row selection to %d", foldSel(v))
	}
	v, _ = ovKeys(v, "g")
	if foldSel(v) != first {
		t.Errorf("g: sel=%d, want the first live row %d", foldSel(v), first)
	}
}

// More live rows than fit clip the summary row; j onto it scrolls it in.
func TestOverviewFoldClippedRowScrollsIn(t *testing.T) {
	v := foldView(t, foldInputs(12, 3, 0, 0), 100, 20)
	v = ovAt(t, v, panelChecklists, 0)
	if ovShowsFold(v.layout().panels[panelChecklists]) {
		t.Fatal("fixture: the summary row is already in view")
	}
	for range 12 {
		v, _ = ovKeys(v, "j")
	}
	if foldSel(v) != foldStop || !ovShowsFold(v.layout().panels[panelChecklists]) {
		t.Errorf("sel=%d, summary row drawn=%v", foldSel(v), ovShowsFold(v.layout().panels[panelChecklists]))
	}
}

func TestOverviewFoldSelectedWorkerFinishes(t *testing.T) {
	v := foldView(t, foldInputs(3, 1, 0, 0), 150, 40)
	selectBranch(t, &v, "feat/live1")
	if selBranch(v) != "feat/live1" {
		t.Fatalf("selected %s", selBranch(v))
	}
	in := foldInputs(3, 1, 0, 0)
	in.Snap.Roster.Crews[0].Workers[1]["state"] = "done"
	v.in = in
	v.rebuild()
	if foldSel(v) != foldStop {
		t.Errorf("sel=%d after the selected worker finished, want the summary row", foldSel(v))
	}
	if got := stripped(v.View(150, 40)); !strings.Contains(got, "2 done") {
		t.Errorf("summary lacks the new count:\n%s", got)
	}
}

func TestOverviewFoldStripHandoff(t *testing.T) {
	v := foldView(t, foldInputs(2, 1, 0, 2), 150, 40)
	idx := -1
	for i, a := range v.model.Attention {
		if a.Branch == "feat/stale0" {
			idx = i
		}
	}
	if idx < 0 {
		t.Fatal("no attention item for the stale worker")
	}
	v, _ = ovKeys(ovStripAt(v, idx), "enter")
	if v.st.focus != panelChecklists || foldSel(v) != foldStop || v.st.foldOpen {
		t.Errorf("focus=%v sel=%d open=%v, want the summary row selected, still folded", v.st.focus, foldSel(v), v.st.foldOpen)
	}
}

// Leaving the strip with the cursor on a hidden finished worker lands on the
// summary row, not an unrelated worker.
func TestOverviewFoldStripTabLeaves(t *testing.T) {
	v := foldView(t, foldInputs(2, 1, 0, 2), 150, 40)
	idx := -1
	for i, a := range v.model.Attention {
		if a.Branch == "feat/stale0" {
			idx = i
		}
	}
	if idx < 0 {
		t.Fatal("no attention item for the stale worker")
	}
	w, _ := ovKeys(ovStripAt(v, idx), "tab")
	if w.st.focus == panelAttention || foldSel(w) != foldStop {
		t.Errorf("tab: focus=%v sel=%d, want the summary row", w.st.focus, foldSel(w))
	}
	w, _ = ovKeys(ovStripAt(v, idx), "enter")
	if foldSel(w) != foldStop {
		t.Errorf("enter: sel=%d, want the summary row", foldSel(w))
	}
}

// k from the summary row crosses to the strip and j returns to the row.
func TestOverviewFoldStripRoundTrip(t *testing.T) {
	v := foldView(t, foldInputs(0, 2, 0, 1), 150, 40)
	v.setFocus(panelChecklists)
	v, _ = ovKeys(v, "j")
	if foldSel(v) != foldStop {
		t.Fatalf("sel=%d, want the summary row", foldSel(v))
	}
	v, _ = ovKeys(v, "k")
	if v.st.focus != panelAttention {
		t.Fatalf("k from the summary row: focus=%v", v.st.focus)
	}
	v, _ = ovKeys(v, "j")
	if v.st.focus != panelChecklists || foldSel(v) != foldStop {
		t.Errorf("j back: focus=%v sel=%d, want the summary row", v.st.focus, foldSel(v))
	}
}

func TestOverviewFoldClick(t *testing.T) {
	v := foldView(t, foldInputs(2, 2, 0, 0), 150, 40)
	var row placed
	for _, it := range v.layout().panels[panelChecklists].items {
		if it.kind == eFold {
			row = it
		}
	}
	if row.rect.w == 0 {
		t.Fatal("no summary row drawn")
	}
	v = ovClick(v, row.rect.x+1, row.rect.y)
	if foldSel(v) != foldStop || v.st.foldOpen {
		t.Errorf("click: sel=%d open=%v, want selected, not toggled", foldSel(v), v.st.foldOpen)
	}
}

func TestOverviewFoldFits(t *testing.T) {
	asciiProfile(t)
	in := foldInputs(3, 6, 2, 3)
	for _, open := range []bool{false, true} {
		for w := 30; w <= 200; w += 10 {
			for h := 8; h <= 50; h += 6 {
				v := newOverviewView(in, overviewNow)
				v.st.foldOpen = open
				frame := v.View(w, h)
				assertWidth(t, frame, w, h)
				if w < wideWidth {
					assertClosedBorders(t, fmt.Sprintf("%dx%d open=%v", w, h, open), stripped(frame))
				}
			}
		}
	}
}

func TestOverviewFoldHelp(t *testing.T) {
	v := foldView(t, foldInputs(1, 1, 0, 0), 150, 40)
	found := false
	for _, k := range v.Keys() {
		found = found || k.Help().Key == "z"
	}
	if !found {
		t.Error("the key bar has no z entry")
	}
	v, _ = ovKeys(v, "?")
	if !strings.Contains(stripped(v.View(150, 40)), "fold or unfold") {
		t.Error("the help overlay has no fold entry")
	}
}

// A finished worker hidden by the closed fold stays the strip's target.
func TestOverviewFoldStripActsOnHiddenWorker(t *testing.T) {
	v := foldView(t, foldInputs(2, 1, 0, 2), 150, 40)
	idx := -1
	for i, a := range v.model.Attention {
		if a.Branch == "feat/stale0" {
			idx = i
		}
	}
	if idx < 0 {
		t.Fatal("no attention item for the stale worker")
	}
	v = ovStripAt(v, idx)
	if _, ok := v.target(); !ok {
		t.Error("p on a hidden stale worker has no target")
	}
}

// Cards drop to two lines whenever that lets the summary row stay in view.
func TestOverviewFoldKeepsSummaryAtExactFit(t *testing.T) {
	asciiProfile(t)
	in := foldInputs(3, 2, 0, 0)
	for h := 10; h <= 40; h++ {
		v := newOverviewView(in, overviewNow)
		v.View(150, h)
		pl := v.layout().panels[panelChecklists]
		if !pl.shown {
			continue
		}
		ix := newOvIndex(v.model, v.st)
		if totalLines(checklistEntries(v.model, ix, 2)) <= pl.inner.h && !ovShowsFold(pl) {
			t.Errorf("h=%d: summary row pushed out of a %d-line panel", h, pl.inner.h)
		}
	}
}

// Crossing from the summary row to Recent Events keeps the panels scrolled.
func TestOverviewFoldEventsKeepsScroll(t *testing.T) {
	v := foldView(t, foldInputs(8, 2, 0, 0), 150, 22)
	v = ovAt(t, v, panelChecklists, 0)
	for range 12 {
		v, _ = ovKeys(v, "j")
	}
	if foldSel(v) != foldStop {
		t.Fatalf("sel=%d, want the summary row", foldSel(v))
	}
	v.View(150, 22)
	before := v.layout().panels[panelChecklists].off
	v.setFocus(panelEvents)
	v.View(150, 22)
	if after := v.layout().panels[panelChecklists].off; after != before {
		t.Errorf("checklists off %d -> %d after focusing Recent Events", before, after)
	}
}
