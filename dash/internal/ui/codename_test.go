package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"

	vm "github.com/noamsto/dispatcher/dash/internal/view"
)

func TestCodenameStyleUsesTmuxColourOrFallback(t *testing.T) {
	trueColor(t)
	fallback := lipgloss.NewStyle().Italic(true)
	good, bad := "colour25", "sky"
	for _, tc := range []struct {
		name string
		tmux *string
		want string // substring of the rendered cell
	}{
		{"tmux colour", &good, "38;5;25"},
		{"missing", nil, "\x1b[3m"},
		{"malformed", &bad, "\x1b[3m"},
	} {
		got := codenameStyle(tc.tmux, fallback).Render("moss")
		if !strings.Contains(got, tc.want) {
			t.Errorf("%s: %q lacks %q", tc.name, got, tc.want)
		}
	}
	if got := codenameStyle(&good, fallback).Render("moss"); !strings.Contains(got, "\x1b[1;") {
		t.Errorf("tmux codename not bold: %q", got)
	}
}

func TestSelectedRowKeepsCodenameColour(t *testing.T) {
	trueColor(t)
	c := "colour25"
	ov := vm.OverviewView{Workers: []vm.OverviewWorker{{Crew: "c", Branch: "feat/x", Tmux: &c, State: "working"}}}
	st := overviewState{worker: workerKey{crew: "c", branch: "feat/x"}}
	out := renderOverview(120, 40, ov, st, pillRound, vm.Loaded{Settings: true, Budget: true, Retro: true, Ratings: true, Roster: true, Bus: true})
	for _, line := range strings.Split(out, "\n") {
		if !strings.Contains(line, "feat/x") {
			continue
		}
		if !strings.Contains(line, "38;5;25") || !strings.Contains(line, "48;2;") {
			t.Errorf("selected row = %q, want the tmux colour on the selection background", line)
		}
		return
	}
	t.Errorf("no row names feat/x in %q", out)
}

func TestBoardCardHeadUsesTmuxColour(t *testing.T) {
	trueColor(t)
	row := func(extra map[string]any) []string {
		w := map[string]any{"branch": "feat/1-a", "name": "moss", "state": "working", "tier": "standard"}
		for k, v := range extra {
			w[k] = v
		}
		return cardRows(fieldsOf(workerRow("c", w)), lipgloss.NewStyle())
	}
	if got := row(map[string]any{"tmux": "colour25"})[0]; !strings.Contains(got, "38;5;25") {
		t.Errorf("head = %q, want the tmux colour", got)
	}
	if got := row(nil)[0]; strings.Contains(got, "38;5;") {
		t.Errorf("head without tmux = %q, want the default style", got)
	}
}

func TestEventTmuxFollowsEventFrom(t *testing.T) {
	c, nm := "colour25", "lime·1"
	ov := vm.OverviewView{Workers: []vm.OverviewWorker{{Branch: "feat/x", Name: &nm, Tmux: &c}}}
	for from, want := range map[string]bool{
		"worker:feat/x#s1":   true,
		"role:feat/x:critic": true,
		"role:feat/x":        false,
		"worker:feat/other":  false,
		"dispatcher:c":       false,
	} {
		if got := eventTmux(ov, vm.EventRow{Worker: from}) != nil; got != want {
			t.Errorf("eventTmux(%q) set = %v, want %v", from, got, want)
		}
	}
}

func TestEventTmuxKeyedByCrew(t *testing.T) {
	a, b, nm := "colour25", "colour99", "lime·1"
	ov := vm.OverviewView{Workers: []vm.OverviewWorker{
		{Crew: "c1", Branch: "feat/x", Name: &nm, Tmux: &a},
		{Crew: "c2", Branch: "feat/x", Name: &nm, Tmux: &b},
		{Crew: "c1", Branch: "feat/solo", Tmux: &a},
		{Crew: "c1", Branch: "feat/named", Name: &nm, Tmux: &a},
		{Crew: "c2", Branch: "feat/named"}, // no codename yet: not a rival
	}}
	tint := func(crew, from string) string {
		if t := eventTmux(ov, vm.EventRow{Crew: crew, Worker: from}); t != nil {
			return *t
		}
		return ""
	}
	for _, tc := range []struct{ crew, from, want string }{
		{"c1", "worker:feat/x#s1", a},
		{"c2", "worker:feat/x#s1", b},
		{"", "worker:feat/x#s1", ""},    // two crews: no guess
		{"", "worker:feat/solo#s1", ""}, // no codename: never a fallback
		{"", "worker:feat/named#s1", a},
		{"c2", "worker:feat/solo#s1", ""},
	} {
		if got := tint(tc.crew, tc.from); got != tc.want {
			t.Errorf("eventTmux(crew %q, %q) = %q, want %q", tc.crew, tc.from, got, tc.want)
		}
	}
}

func TestOverviewLinesUseTmuxColour(t *testing.T) {
	trueColor(t)
	c := "colour25"
	ov := vm.OverviewView{Workers: []vm.OverviewWorker{{Branch: "feat/x", Tmux: &c}}}
	detail := strings.Join(detailLines(ov, 0, 80), "\n")
	if !strings.Contains(detail, "38;5;25") {
		t.Errorf("detail header lacks the tmux colour: %q", detail)
	}
}
