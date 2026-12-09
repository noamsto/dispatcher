package ui

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/noamsto/dispatcher/dash/internal/data"
)

const (
	mouseW = 120
	mouseH = 30
)

func clickAt(x, y int) tea.MouseMsg {
	return tea.MouseMsg{X: x, Y: y, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft}
}

func wheelAt(x, y int, down bool) tea.MouseMsg {
	b := tea.MouseButtonWheelUp
	if down {
		b = tea.MouseButtonWheelDown
	}
	return tea.MouseMsg{X: x, Y: y, Action: tea.MouseActionPress, Button: b}
}

// drawn renders the harness view so its shared size is recorded, as the root
// does before any mouse event arrives.
func (h *knobHarness) drawn(w, ht int) string {
	return h.v.View(w, ht)
}

func TestSettingsMouseClickSection(t *testing.T) {
	asciiProfile(t)
	h := newKnobHarness(t, "", nil)
	out := h.drawn(mouseW, mouseH)
	x, y := findCell(t, out, "Notifications", 3, 20)
	h.press(clickAt(x, y))
	if got := dotPath(h.v.rows[h.v.cursor].row.Path); got != "overseer.autoRelaunch" {
		t.Fatalf("cursor on %s, want first Notifications row", got)
	}
}

func TestSettingsMouseClickRow(t *testing.T) {
	asciiProfile(t)
	h := newKnobHarness(t, "", nil)
	h.at(rowOf(t, h.v, "dashAutoOpen"))
	out := h.drawn(mouseW, mouseH)
	x, y := findCell(t, out, "dashPlacement", 3, mouseW)
	h.press(clickAt(x, y))
	if got := dotPath(h.v.rows[h.v.cursor].row.Path); got != "dashPlacement" {
		t.Fatalf("cursor on %s, want dashPlacement", got)
	}
}

func TestSettingsMouseClickToggleWrites(t *testing.T) {
	asciiProfile(t)
	h := newKnobHarness(t, "", nil)
	h.at(rowOf(t, h.v, "dashTailscale"))
	out := h.drawn(mouseW, mouseH)
	_, y := findCell(t, out, "dashAutoOpen", 3, mouseW)
	x, _ := findCell(t, out, "[ ]", y, mouseW)
	msgs := h.press(clickAt(x+1, y))
	if got := h.fileDoc()["dashAutoOpen"]; got != true {
		t.Fatalf("dashAutoOpen = %v, want true", got)
	}
	if st := statusOf(t, msgs); st.err {
		t.Fatalf("status = %+v", st)
	}
}

func TestSettingsMouseClickLockedToggleRefused(t *testing.T) {
	asciiProfile(t)
	h := newKnobHarness(t, "", func(s *data.Snapshot) {
		s.Settings.Rows = append(s.Settings.Rows, data.SettingRow{Path: []string{"freshSeams"}, Value: []byte("false"), Origin: "locked"})
	})
	h.at(rowOf(t, h.v, "profile"))
	out := h.drawn(mouseW, mouseH)
	_, y := findCell(t, out, "freshSeams", 3, mouseW)
	x, _ := findCell(t, out, "[ ]", y, mouseW)
	msgs := h.press(clickAt(x+1, y))
	if st := statusOf(t, msgs); !st.err || !strings.Contains(st.text, "locked") {
		t.Fatalf("status = %+v, want locked refusal", st)
	}
	if _, err := os.Stat(h.file); err == nil {
		t.Fatalf("user file written despite refusal:\n%s", h.fileBytes())
	}
}

func TestSettingsMouseWheel(t *testing.T) {
	asciiProfile(t)
	h := newKnobHarness(t, "", nil)
	h.at(rowOf(t, h.v, "dashAutoOpen"))
	h.drawn(mouseW, mouseH)
	start := h.v.cursor

	h.press(wheelAt(60, 10, true))
	if h.v.cursor != start+1 {
		t.Fatalf("form wheel down: cursor %d, want %d", h.v.cursor, start+1)
	}
	h.press(wheelAt(60, 10, false))
	if h.v.cursor != start {
		t.Fatalf("form wheel up: cursor %d, want %d", h.v.cursor, start)
	}
	h.press(wheelAt(2, 5, true))
	if got := dotPath(h.v.rows[h.v.cursor].row.Path); got != "overseer.autoRelaunch" {
		t.Fatalf("sidebar wheel down: cursor on %s", got)
	}
	h.press(wheelAt(2, 5, false))
	if got := dotPath(h.v.rows[h.v.cursor].row.Path); got != "dashTailscale" {
		t.Fatalf("sidebar wheel up: cursor on %s", got)
	}
}

func TestSettingsMouseIgnoredWhileEditing(t *testing.T) {
	asciiProfile(t)
	h := newKnobHarness(t, "", nil).at(rowFleetBudget)
	h.press(keyType(tea.KeyEnter))
	if !h.v.editing {
		t.Fatal("not editing")
	}
	out := h.drawn(mouseW, mouseH)
	x, y := findCell(t, out, "Notifications", 3, 20)
	h.press(clickAt(x, y), wheelAt(60, 10, true))
	if h.v.cursor != rowFleetBudget {
		t.Fatalf("cursor moved to %d while editing", h.v.cursor)
	}
}

func TestSettingsMouseEnableOnEnter(t *testing.T) {
	asciiProfile(t)
	h := newKnobHarness(t, "", nil)
	_, cmd := h.v.enter(nil)
	if got := fmt.Sprintf("%T", cmd()); got != "tea.enableMouseCellMotionMsg" {
		t.Fatalf("enter emits %s", got)
	}
	_, cmd = h.v.leave()
	if got := fmt.Sprintf("%T", cmd()); got != "tea.disableMouseMsg" {
		t.Fatalf("leave emits %s", got)
	}
}

// At 80x12 the Models section cannot show two lines per row; the cursor row
// alone keeps its help line, which shifts the rows below it by one.
func TestSettingsMouseCompactModelsSection(t *testing.T) {
	asciiProfile(t)
	h := newKnobHarness(t, "", nil)
	h.at(rowOf(t, h.v, "orchestratorDefaults.claude.model"))
	out := h.drawn(80, 12)
	if !strings.Contains(out, knobHelpOf(t, h.v)) {
		t.Fatalf("cursor row lost its help line:\n%s", out)
	}
	x, y := findCell(t, out, "pi.model", 3, 80)
	h.press(clickAt(x, y))
	if got := dotPath(h.v.rows[h.v.cursor].row.Path); !strings.HasSuffix(got, "pi.model") {
		t.Fatalf("cursor on %s, want pi.model", got)
	}
}

func knobHelpOf(t *testing.T, v settingsView) string {
	t.Helper()
	r, _ := v.cur()
	return r.knob.help
}

func TestSettingsSidebarScrollsToSelectedSection(t *testing.T) {
	asciiProfile(t)
	h := newKnobHarness(t, "", nil)
	h.v.cursor = rowOf(t, h.v, "profile")
	x, y := findCell(t, h.drawn(80, 6), "General", 3, 20)
	h.press(clickAt(x, y))
	if got := dotPath(h.v.rows[h.v.cursor].row.Path); got != "profile" {
		t.Fatalf("cursor on %s", got)
	}
	// click another visible section at its drawn position
	x, y = findCell(t, h.drawn(80, 6), "Notifications", 3, 20)
	h.press(clickAt(x, y))
	if got := dotPath(h.v.rows[h.v.cursor].row.Path); got != "overseer.autoRelaunch" {
		t.Fatalf("cursor on %s, want Notifications", got)
	}
}

func TestSettingsStripKeepsSelectedSectionVisible(t *testing.T) {
	asciiProfile(t)
	for _, w := range []int{36, 40} {
		h := newKnobHarness(t, "", nil)
		h.v.cursor = rowOf(t, h.v, "profile")
		out := h.drawn(w, 14)
		x, y := findCell(t, out, "General", 3, w)
		h.press(clickAt(x, y))
		if got := dotPath(h.v.rows[h.v.cursor].row.Path); got != "profile" {
			t.Fatalf("w=%d: cursor on %s", w, got)
		}
	}
}

func TestSettingsEditShowsCursorOfLongValue(t *testing.T) {
	asciiProfile(t)
	h := newKnobHarness(t, "", nil)
	h.v.cursor = rowOf(t, h.v, "orchestratorDefaults.claude.model")
	h.drawn(80, 14)
	h.press(keyType(tea.KeyEnter))
	long := strings.Repeat("abcdefghi", 7) + "TAIL"
	h.v.input.SetValue(long)
	h.v.input.CursorEnd()
	out := ansi.Strip(h.drawn(80, 14))
	if !strings.Contains(out, "TAIL") {
		t.Fatalf("edit tail not visible:\n%s", out)
	}
}

func TestSettingsValueColumnKeepsRoom(t *testing.T) {
	asciiProfile(t)
	h := newKnobHarness(t, "", nil)
	for _, w := range []int{60, 70, 80} {
		h.drawn(w, 20)
		for i := range h.v.rows {
			h.v.cursor = i
			g := h.v.layout(w, 20)
			if got := g.ctlRoom(h.v.rows[i]); got < 8 && g.formW >= 40 {
				t.Fatalf("w=%d row %s: control room %d", w, dotPath(h.v.rows[i].row.Path), got)
			}
		}
	}
}

func TestSettingsClickBadgeDoesNotToggleCutCheckbox(t *testing.T) {
	asciiProfile(t)
	h := newKnobHarness(t, "", nil)
	h.v.cursor = rowOf(t, h.v, "dashTailscale")
	idx := rowOf(t, h.v, "dashAutoOpen")
	// a form so narrow that alignRight drops the checkbox.
	g := settingsGeom{formX: 0, formW: 14, labelW: 8, rows: []settingsRowSpan{{idx: idx, y: 3, lines: 1}}}
	nv, cmd := h.v.clickRow(g, 11, 3)
	if cmd != nil {
		t.Fatalf("badge click toggled: %v", cmd())
	}
	if nv.(settingsView).cursor != idx {
		t.Fatal("click did not select the row")
	}
}

func TestSettingsEditorDoneReenablesMouse(t *testing.T) {
	h := newKnobHarness(t, `{"a":1}`+"\n", nil)
	for name, msg := range map[string]editorDoneMsg{
		"saved":     {},
		"error":     {err: errors.New("boom")},
		"effective": {effective: true, tmp: filepath.Join(t.TempDir(), "gone")},
		"eff error": {effective: true, tmp: filepath.Join(t.TempDir(), "gone"), err: errors.New("boom")},
	} {
		_, cmd := h.v.editorDone(msg)
		var on bool
		for _, m := range flattenCmd(cmd) {
			on = on || fmt.Sprintf("%T", m) == "tea.enableMouseCellMotionMsg"
		}
		if !on {
			t.Errorf("%s: no mouse re-enable", name)
		}
	}
}

func TestSettingsModelsRowsDistinguishableWhenNarrow(t *testing.T) {
	asciiProfile(t)
	for _, w := range []int{64, 70} {
		h := newKnobHarness(t, "", nil)
		h.v.cursor = rowOf(t, h.v, "orchestratorDefaults.claude.model")
		h.drawn(w, 30)
		g := h.v.layout(w, 30)
		sec := g.secs[g.sel]
		seen := map[string]string{}
		for i := sec.first; i < sec.first+sec.n; i++ {
			r := h.v.rows[i]
			label := g.label(r)
			if prev, dup := seen[label]; dup {
				t.Fatalf("w=%d: rows %s and %s both draw %q", w, prev, r.displayName(), label)
			}
			seen[label] = r.displayName()
		}
	}
}

func TestSettingsBoolSectionGivesLabelsRoom(t *testing.T) {
	asciiProfile(t)
	h := newKnobHarness(t, "", nil)
	h.v.cursor = rowOf(t, h.v, "overseer.autoRelaunch")
	h.drawn(70, 30)
	g := h.v.layout(70, 30)
	sec := g.secs[g.sel]
	widest := 0
	for i := sec.first; i < sec.first+sec.n; i++ {
		widest = max(widest, ansi.StringWidth(h.v.rows[i].displayName()))
	}
	if g.labelW != widest {
		t.Fatalf("bool-only section labelW %d, want full %d", g.labelW, widest)
	}
}

func TestSettingsEditFollowsResize(t *testing.T) {
	asciiProfile(t)
	h := newKnobHarness(t, "", nil)
	h.v.cursor = rowOf(t, h.v, "orchestratorDefaults.claude.model")
	h.drawn(100, 14)
	h.press(keyType(tea.KeyEnter))
	h.v.input.SetValue(strings.Repeat("abcdefghi", 6) + "TAIL")
	h.v.input.CursorEnd()
	h.drawn(100, 14)
	out := ansi.Strip(h.drawn(70, 14))
	if !strings.Contains(out, "TAIL") {
		t.Fatalf("tail clipped after resize:\n%s", out)
	}
}

func TestSettingsLabelNeverExceedsColumnWithEmojiEngines(t *testing.T) {
	asciiProfile(t)
	h := newKnobHarness(t, "", nil)
	h.drawn(100, 30)
	g := h.v.layout(100, 30)
	checked := 0
	for _, r := range h.v.rows {
		name := r.displayName()
		if ansi.StringWidth(name) == len(name) {
			continue
		}
		for w := 2; w <= ansi.StringWidth(name); w++ {
			g.labelW = w
			if got := ansi.StringWidth(g.label(r)); got > w {
				t.Fatalf("labelW=%d %q drew %q (%d cells)", w, name, g.label(r), got)
			}
			checked++
		}
		if r.knob.kind != knobBool {
			continue
		}
		for w := 4; w < ansi.StringWidth(name); w++ {
			g.labelW = w
			out := ansi.Strip(h.v.formRow(g, r, false))
			i := strings.LastIndexAny(out, "[")
			if i < 0 {
				t.Fatalf("labelW=%d %q: no checkbox in %q", w, name, out)
			}
			if got, want := ansi.StringWidth(out[:i]), 2+w+2; got != want {
				t.Fatalf("labelW=%d %q: checkbox at cell %d, want %d", w, name, got, want)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no emoji rows")
	}
}

func TestSettingsEditCursorVisibleAfterNarrowing(t *testing.T) {
	asciiProfile(t)
	h := newKnobHarness(t, "", nil)
	h.v.cursor = rowOf(t, h.v, "orchestratorDefaults.claude.model")
	h.drawn(120, 14)
	h.press(keyType(tea.KeyEnter))
	h.v.input.SetValue(strings.Repeat("abcdefghi", 6) + "TAIL")
	h.v.input.CursorEnd()
	h.drawn(120, 14)
	h.press(keyType(tea.KeyLeft), keyType(tea.KeyLeft), keyType(tea.KeyLeft))
	pos := h.v.input.Position()
	out := ansi.Strip(h.drawn(70, 14))
	near := h.v.input.Value()[pos-2 : pos]
	if !strings.Contains(out, near) {
		t.Fatalf("text at cursor %q not visible:\n%s", near, out)
	}
}
