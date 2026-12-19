package ui

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"

	"github.com/noamsto/dispatcher/dash/internal/data"
	"github.com/noamsto/dispatcher/dash/internal/engines"
	vm "github.com/noamsto/dispatcher/dash/internal/view"
)

func trueColorProfile(t *testing.T) {
	t.Helper()
	orig := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	t.Cleanup(func() { lipgloss.SetColorProfile(orig) })
}

func TestPillRound(t *testing.T) {
	trueColorProfile(t)
	got := pill("ATTENTION", colPillFg, colAmber, pillRound)
	if !strings.Contains(got, pillCapLeft) || !strings.Contains(got, pillCapRight) {
		t.Errorf("round pill lacks caps: %q", got)
	}
	if w, want := lipgloss.Width(got), pillWidth(len("ATTENTION"), pillRound); w != want {
		t.Errorf("width = %d, want %d", w, want)
	}
}

func TestPillSquare(t *testing.T) {
	trueColorProfile(t)
	got := pill("ATTENTION", colPillFg, colAmber, pillSquare)
	if strings.Contains(got, pillCapLeft) || strings.Contains(got, pillCapRight) {
		t.Errorf("square pill has caps: %q", got)
	}
	if w := lipgloss.Width(got); w != len("ATTENTION")+2 {
		t.Errorf("width = %d, want %d", w, len("ATTENTION")+2)
	}
}

func TestPillMode(t *testing.T) {
	env := func(kv map[string]string) func(string) string {
		return func(k string) string { return kv[k] }
	}
	tests := []struct {
		name    string
		env     map[string]string
		profile termenv.Profile
		want    pillMode
	}{
		{"default", map[string]string{"TERM": "xterm-256color"}, termenv.TrueColor, pillRound},
		{"env square", map[string]string{"CREW_DASH_PILLS": "square"}, termenv.TrueColor, pillSquare},
		{"linux console", map[string]string{"TERM": "linux"}, termenv.TrueColor, pillSquare},
		{"ascii profile", nil, termenv.Ascii, pillSquare},
		{"other env value", map[string]string{"CREW_DASH_PILLS": "round"}, termenv.ANSI256, pillRound},
	}
	for _, tc := range tests {
		if got := pillModeOf(env(tc.env), tc.profile); got != tc.want {
			t.Errorf("%s: mode = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestSparkline(t *testing.T) {
	tests := []struct {
		name   string
		counts []int
		width  int
		want   string
	}{
		{"scaled to max", []int{0, 1, 2, 4, 8}, 5, "▁▂▃▅█"},
		{"all zero", []int{0, 0, 0}, 3, "▁▁▁"},
		{"nil is dots", nil, 6, "······"},
		{"newest buckets win", []int{8, 0, 0, 4}, 3, "▁▁█"},
		{"short series pads left", []int{4}, 3, "··█"},
		{"zero width", []int{1}, 0, ""},
	}
	for _, tc := range tests {
		got := sparkline(tc.counts, tc.width)
		if got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
		if w := ansi.StringWidth(got); w != tc.width {
			t.Errorf("%s: width %d, want %d", tc.name, w, tc.width)
		}
	}
}

func TestPanelWidth(t *testing.T) {
	trueColorProfile(t)
	long := strings.Repeat("x", 300)
	for _, mode := range []pillMode{pillRound, pillSquare} {
		for w := 20; w <= 120; w++ {
			for _, h := range []int{2, 3, 7, 12} {
				sp := panelSpec{title: "CHECKLISTS and a very long title", count: "12 of 40 done", color: colTeal, focused: w%2 == 0}
				got := renderPanel(w, h, sp, mode, []string{long, "short", "", long})
				if len(got) != h {
					t.Fatalf("w=%d h=%d: %d lines", w, h, len(got))
				}
				for i, l := range got {
					if lw := ansi.StringWidth(l); lw != w {
						t.Fatalf("w=%d h=%d line %d is %d cells: %q", w, h, i, lw, l)
					}
				}
			}
		}
	}
}

// visibleCells walks s and reports, for each printed cell, whether a
// background SGR was active.
func visibleCells(t *testing.T, s string) (cells []rune, hasBg []bool) {
	t.Helper()
	bg := false
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		if rs[i] != 0x1b {
			cells = append(cells, rs[i])
			hasBg = append(hasBg, bg)
			continue
		}
		j := i + 2
		for j < len(rs) && rs[j] != 'm' {
			j++
		}
		params := strings.Split(string(rs[i+2:j]), ";")
		for k := 0; k < len(params); k++ {
			n, _ := strconv.Atoi(params[k])
			switch n {
			case 0:
				bg = false
			case 48:
				bg = true
			case 38, 58:
				k += 4
			}
		}
		i = j
	}
	return cells, hasBg
}

func TestRowBackground(t *testing.T) {
	trueColorProfile(t)
	const w = 30
	row := newSpans(w, colSelBg).
		add("▌", fg(colTeal)).
		add("1 ", fg(colDim)).
		col("amber", 8, fg(colText).Bold(true), false).
		add("blocked on a prompt that is much too long to fit in the row", fg(colAmber)).
		String()
	cells, hasBg := visibleCells(t, row)
	if len(cells) != w {
		t.Fatalf("row has %d cells, want %d: %q", len(cells), w, row)
	}
	for i, c := range cells {
		if !hasBg[i] {
			t.Errorf("cell %d (%q) has no background", i, c)
		}
	}

	plain := newSpans(w, nil).add("abc", fg(colText)).String()
	_, hasBg = visibleCells(t, plain)
	for i, b := range hasBg {
		if b {
			t.Errorf("unselected cell %d has a background", i)
		}
	}
}

func TestPhaseTrack(t *testing.T) {
	steps := func(statuses ...string) *vm.Phase {
		p := &vm.Phase{}
		for i, s := range statuses {
			p.Steps = append(p.Steps, vm.PhaseStep{Name: fmt.Sprint(i), Status: s})
		}
		return p
	}
	tests := []struct {
		name string
		in   *vm.Phase
		want string
	}{
		{"mixed", steps("done", "skipped", "current", "pending", "pending", "pending"), "●─-─◉─○─○─○"},
		{"all done", steps("done", "done", "done"), "●─●─●"},
		{"nil", nil, "?"},
		{"empty", &vm.Phase{}, "?"},
	}
	for _, tc := range tests {
		if got := phaseTrack(tc.in); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestBudgetBarDollarTextTruncatesBeforePercent(t *testing.T) {
	row := vm.BudgetRow{Label: "claude api-key", UsedPct: 60, Text: "$20.00 left expired", Critical: true}
	wide := ansi.Strip(budgetBar(row, newSpans(70, nil), 70))
	if !strings.Contains(wide, "claude api-key") || !strings.Contains(wide, "60%") || !strings.Contains(wide, "$20.00 left expired") {
		t.Errorf("wide row = %q", wide)
	}
	narrow := ansi.Strip(budgetBar(row, newSpans(30, nil), 30))
	if !strings.Contains(narrow, "60%") || strings.Contains(narrow, "expired") {
		t.Errorf("narrow row = %q, want the percent kept and the text cut", narrow)
	}
}

func TestBudgetBarCriticalIsRed(t *testing.T) {
	trueColorProfile(t)
	row := vm.BudgetRow{Label: "claude api-key", UsedPct: 25, Text: "$37 left expired"}
	healthy := budgetBar(row, newSpans(60, nil), 60)
	row.Critical = true
	if budgetBar(row, newSpans(60, nil), 60) == healthy {
		t.Error("a critical row renders like a healthy one at 25%")
	}
}

func TestCreditPctRedWhenExhausted(t *testing.T) {
	if got := creditPct(&data.AnthropicCredit{UsedPct: 25, RemainingUSD: 5}); got != 25 {
		t.Errorf("healthy credit pct = %v", got)
	}
	if got := creditPct(&data.AnthropicCredit{UsedPct: 25, RemainingUSD: 5, Expired: true}); got != 100 {
		t.Errorf("expired credit pct = %v", got)
	}
}

func TestPhaseLabel(t *testing.T) {
	mkPhase := func(cur *string) *vm.Phase {
		return &vm.Phase{
			Current: cur,
			Steps: []vm.PhaseStep{
				{Name: "spec", Status: "pending"},
				{Name: "plan", Status: "pending"},
				{Name: "execute", Status: "pending"},
				{Name: "gate", Status: "pending"},
				{Name: "review", Status: "pending"},
				{Name: "ship", Status: "pending"},
			},
		}
	}

	tests := []struct {
		name string
		w    vm.OverviewWorker
		want string
	}{
		{"working spec", vm.OverviewWorker{State: "working", Phase: mkPhase(ptr("spec"))}, "spec"},
		{"working plan", vm.OverviewWorker{State: "working", Phase: mkPhase(ptr("plan"))}, "planning"},
		{"working execute", vm.OverviewWorker{State: "working", Phase: mkPhase(ptr("execute"))}, "executing"},
		{"working gate", vm.OverviewWorker{State: "working", Phase: mkPhase(ptr("gate"))}, "gate"},
		{"working review", vm.OverviewWorker{State: "working", Phase: mkPhase(ptr("review"))}, "reviewing"},
		{"working ship", vm.OverviewWorker{State: "working", Phase: mkPhase(ptr("ship"))}, "shipping"},
		{
			"working no current with detail",
			vm.OverviewWorker{State: "working", Detail: ptr("waiting for db"), Phase: mkPhase(nil)},
			"working · waiting for db",
		},
		{
			"working no current empty detail",
			vm.OverviewWorker{State: "working", Detail: ptr(""), Phase: mkPhase(nil)},
			"working · phase unknown",
		},
		{
			"working no current nil detail",
			vm.OverviewWorker{State: "working", Detail: nil, Phase: mkPhase(nil)},
			"working · phase unknown",
		},
		{
			"blocked with detail",
			vm.OverviewWorker{State: "blocked", Detail: ptr("need approval"), Phase: mkPhase(ptr("execute"))},
			"blocked: need approval",
		},
		{
			"blocked empty detail",
			vm.OverviewWorker{State: "blocked", Detail: ptr(""), Phase: mkPhase(ptr("execute"))},
			"blocked",
		},
		{
			"blocked nil detail",
			vm.OverviewWorker{State: "blocked", Detail: nil, Phase: mkPhase(ptr("execute"))},
			"blocked",
		},
		{"pr_open", vm.OverviewWorker{State: "pr_open", Phase: mkPhase(ptr("ship"))}, "PR open"},
		{"done", vm.OverviewWorker{State: "done", Phase: mkPhase(ptr("ship"))}, "done"},
		{"failed", vm.OverviewWorker{State: "failed", Phase: mkPhase(ptr("execute"))}, "failed"},
		{
			"stale working",
			vm.OverviewWorker{State: "working", NeedsCleanup: true, Phase: mkPhase(ptr("execute"))},
			"stale",
		},
		{
			"stale nil phase",
			vm.OverviewWorker{State: "done", NeedsCleanup: true, Phase: nil},
			"stale",
		},
		{
			"remote worker nil phase",
			vm.OverviewWorker{State: "working", NeedsCleanup: false, Phase: nil},
			"",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := phaseLabel(tc.w); got != tc.want {
				t.Errorf("phaseLabel() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCardLinesPhaseRendering(t *testing.T) {
	asciiProfile(t)

	renderLine2 := func(w vm.OverviewWorker, iw int) string {
		ov := vm.OverviewView{Workers: []vm.OverviewWorker{w}}
		line := func() *spans {
			return newSpans(iw, nil).add(" ", lipgloss.NewStyle())
		}
		lines := cardLines(ov, 2, placed{entry: entry{idx: 0}}, line, iw)
		return ansi.Strip(lines[1])
	}

	execSteps := []vm.PhaseStep{
		{Name: "spec", Status: "done"},
		{Name: "plan", Status: "done"},
		{Name: "execute", Status: "current", SinceSec: ptr(int64(720))},
		{Name: "gate", Status: "pending"},
		{Name: "review", Status: "pending"},
		{Name: "ship", Status: "pending"},
	}
	execWorker := vm.OverviewWorker{
		Branch: "feat-exec",
		State:  "working",
		Phase:  &vm.Phase{Current: ptr("execute"), Steps: execSteps},
	}

	wide := renderLine2(execWorker, 40)
	if !strings.Contains(wide, "executing · 12m") || !strings.Contains(wide, "●─●─◉─○─○─○") {
		t.Errorf("wide line2 = %q, want track and executing · 12m", wide)
	}

	narrow := renderLine2(execWorker, 24)
	if !strings.Contains(narrow, "executing") || strings.Contains(narrow, "12m") || strings.Contains(narrow, "·") || strings.Contains(narrow, "…") {
		t.Errorf("narrow line2 = %q, want executing without truncated duration", narrow)
	}

	pendingSteps := []vm.PhaseStep{
		{Name: "spec", Status: "pending"},
		{Name: "plan", Status: "pending"},
		{Name: "execute", Status: "pending"},
		{Name: "gate", Status: "pending"},
		{Name: "review", Status: "pending"},
		{Name: "ship", Status: "pending"},
	}

	unknownNoDetail := vm.OverviewWorker{
		Branch: "feat-unknown",
		State:  "working",
		Phase:  &vm.Phase{Current: nil, Steps: pendingSteps},
	}
	gotUnknown := renderLine2(unknownNoDetail, 40)
	if !strings.Contains(gotUnknown, "? working · phase unknown") || strings.Contains(gotUnknown, "○─○─○─○─○─○") {
		t.Errorf("unknown no-detail line2 = %q, want '? working · phase unknown' and no empty track", gotUnknown)
	}

	unknownDetail := vm.OverviewWorker{
		Branch: "feat-migrating",
		State:  "working",
		Detail: ptr("migrating"),
		Phase:  &vm.Phase{Current: nil, Steps: pendingSteps},
	}
	gotDetail := renderLine2(unknownDetail, 40)
	if !strings.Contains(gotDetail, "? working · migrating") || strings.Contains(gotDetail, "○─○─○─○─○─○") {
		t.Errorf("unknown with-detail line2 = %q, want '? working · migrating' and no empty track", gotDetail)
	}
}

func TestBudgetBarIconOnlyForEngineLabel(t *testing.T) {
	sub := vm.BudgetRow{Label: "claude subscription 5h", Engine: "claude", UsedPct: 10}
	if got := ansi.Strip(budgetBar(sub, newSpans(70, nil), 70)); !strings.HasPrefix(strings.TrimSpace(got), engines.Icon("claude")) {
		t.Errorf("engine-labelled row lost its icon: %q", got)
	}
	api := vm.BudgetRow{Label: "claude api-key", Engine: "pi", UsedPct: 10}
	got := ansi.Strip(budgetBar(api, newSpans(70, nil), 70))
	if icon := engines.Icon("pi"); icon != "" && strings.Contains(got, icon) {
		t.Errorf("api-key row shows the pi icon: %q", got)
	}
	if !strings.Contains(got, "claude api-key") {
		t.Errorf("label missing: %q", got)
	}
}

func TestBudgetBarIconOnlyForEngineKeyedRows(t *testing.T) {
	keyed := ansi.Strip(budgetBar(vm.BudgetRow{Engine: "grok", Label: "grok month"}, newSpans(70, nil), 70))
	if !strings.HasPrefix(keyed, "🧊 grok month") {
		t.Errorf("keyed row = %q, want the grok icon and name", keyed)
	}
	alias := ansi.Strip(budgetBar(vm.BudgetRow{Engine: "cursor", Label: "cursor month"}, newSpans(70, nil), 70))
	if !strings.HasPrefix(alias, "🧊 grok month") {
		t.Errorf("alias row = %q, want the cursor icon and grok name", alias)
	}
	piRow := ansi.Strip(budgetBar(vm.BudgetRow{Engine: "pi", Label: "claude api-key"}, newSpans(70, nil), 70))
	if strings.HasPrefix(piRow, engines.Icon("pi")) {
		t.Errorf("api-key row = %q, want no engine icon", piRow)
	}
}
