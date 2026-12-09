package ui

import (
	"fmt"
	"os"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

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
