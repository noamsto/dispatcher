package ui

import (
	"slices"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/noamsto/dispatcher/dash/internal/data"
)

// plainLines is out with styling removed, one entry per line.
func plainLines(out string) []string {
	return strings.Split(ansi.Strip(out), "\n")
}

// findCell locates sub on a line below minY, searching only the first maxX
// cells; the cell column comes from display width, not bytes.
func findCell(t *testing.T, out, sub string, minY, maxX int) (x, y int) {
	t.Helper()
	for i, l := range plainLines(out) {
		if i < minY {
			continue
		}
		head := ansi.Truncate(l, maxX, "")
		if idx := strings.Index(head, sub); idx >= 0 {
			return ansi.StringWidth(head[:idx]), i
		}
	}
	t.Fatalf("%q not found below row %d in:\n%s", sub, minY, ansi.Strip(out))
	return 0, 0
}

func knobHelp(t *testing.T, path ...string) string {
	t.Helper()
	for _, k := range quickKnobs {
		if slices.Equal(k.path, path) {
			if k.help == "" {
				t.Fatalf("knob %v has no help", path)
			}
			return k.help
		}
	}
	t.Fatalf("no knob %v", path)
	return ""
}

func rowOf(t *testing.T, v settingsView, path string) int {
	t.Helper()
	for i, r := range v.rows {
		if dotPath(r.row.Path) == path {
			return i
		}
	}
	t.Fatalf("no row %s", path)
	return -1
}

func checkSettingsScreen(t *testing.T, w, h int) {
	t.Helper()
	asciiProfile(t)

	m := sized(newTestModel(t), w, h)
	m.active = settingsTab
	lines := plainLines(m.View())
	if len(lines) != h {
		t.Fatalf("%dx%d: %d lines, want %d", w, h, len(lines), h)
	}
	for i, l := range lines {
		if got := ansi.StringWidth(l); got > w {
			t.Fatalf("%dx%d: line %d is %d cells: %q", w, h, i, got, l)
		}
	}

	bodyH := h - 2
	snapTweak := func(s *data.Snapshot) {
		s.Settings.Rows = append(s.Settings.Rows, data.SettingRow{Path: []string{"dashAutoOpen"}, Value: []byte("true"), Origin: "user", Editable: true})
	}
	k := newKnobHarness(t, "", snapTweak)
	cursor := rowOf(t, k.v, "dashAutoOpen")
	out := k.at(cursor).v.View(w, bodyH)

	for _, name := range []string{"Engines", "Budget", "Models", "Dash", "Notifications", "General"} {
		findCell(t, out, name, 3, 20)
	}
	if !strings.Contains(ansi.Strip(out), knobHelp(t, "dashAutoOpen")) {
		t.Errorf("help of the cursor row missing:\n%s", ansi.Strip(out))
	}
	if !strings.Contains(ansi.Strip(out), "[x]") || !strings.Contains(ansi.Strip(out), "[ ]") {
		t.Errorf("bool rows lack [x]/[ ]:\n%s", ansi.Strip(out))
	}

	out = k.at(rowOf(t, k.v, "profile")).v.View(w, bodyH)
	if !strings.Contains(ansi.Strip(out), "set in nix-config") {
		t.Errorf("locked row lacks the nix-config note:\n%s", ansi.Strip(out))
	}
}

func TestSettingsScreen80x24(t *testing.T)  { checkSettingsScreen(t, 80, 24) }
func TestSettingsScreen120x40(t *testing.T) { checkSettingsScreen(t, 120, 40) }

func TestSettingsScreenNarrowStrip(t *testing.T) {
	asciiProfile(t)
	k := newKnobHarness(t, "", nil)
	out := ansi.Strip(k.v.View(50, 20))
	lines := plainLines(out)
	if len(lines) != 20 {
		t.Fatalf("%d lines, want 20", len(lines))
	}
	for i, l := range lines {
		if ansi.StringWidth(l) > 50 {
			t.Fatalf("line %d too wide: %q", i, l)
		}
	}
	if strings.Contains(out, "│") {
		t.Errorf("narrow layout kept the sidebar:\n%s", out)
	}
	if !strings.Contains(lines[3], "Engines") || !strings.Contains(lines[3], "General") {
		t.Errorf("section strip missing: %q", lines[3])
	}
}

func TestSettingsSectionJumpKeys(t *testing.T) {
	k := newKnobHarness(t, "", nil)
	k.at(rowOf(t, k.v, "dashPlacement"))
	k.press(keyRune('l'))
	if got := dotPath(k.v.rows[k.v.cursor].row.Path); got != "overseer.autoRelaunch" {
		t.Fatalf("l: cursor on %s", got)
	}
	k.press(keyRune('h'), keyRune('h'))
	if got := dotPath(k.v.rows[k.v.cursor].row.Path); got != "orchestratorDefaults.claude.model" {
		t.Fatalf("h h: cursor on %s", got)
	}
	k.press(keyRune('h'), keyRune('h'), keyRune('h'))
	if k.v.cursor != 0 {
		t.Fatalf("h clamps at first section, cursor = %d", k.v.cursor)
	}
	k.press(keyRune('G'), keyRune('l'))
	if k.v.cursor != rowOf(t, k.v, "profile") {
		t.Fatalf("l at last section stays in it, cursor = %d", k.v.cursor)
	}
}

func TestSettingsKnobsAreSectioned(t *testing.T) {
	for _, k := range quickKnobs {
		if k.section == "" || k.help == "" {
			t.Errorf("knob %v lacks section/help", k.path)
		}
	}
	var got []string
	for _, s := range newKnobHarness(t, "", nil).v.sections() {
		got = append(got, s.name)
	}
	if want := []string{"Engines", "Budget", "Models", "Dash", "Notifications", "General"}; !slices.Equal(got, want) {
		t.Fatalf("sections = %v, want %v", got, want)
	}
}
