package ui

import (
	"regexp"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"

	"github.com/noamsto/dispatcher/dash/internal/data"
)

func newTestBudgetView(t *testing.T) budgetView {
	t.Helper()
	return testBudgetView(loadSnapshot(t), allLoaded)
}

func ptrStr(s string) *string { return &s }
func ptrI64(n int64) *int64   { return &n }
func ptrF64(f float64) *float64 {
	return &f
}

func TestBudgetGaugePresentPerWindow(t *testing.T) {
	v := newTestBudgetView(t)
	if len(v.sel) == 0 {
		t.Fatalf("no selectable windows in fixture")
	}
	out := v.View(120, 24)
	if !strings.Contains(out, "claude") {
		t.Fatalf("claude engine heading missing:\n%s", out)
	}
	if strings.Contains(out, "(oauth_usage)") {
		t.Fatalf("internal source (oauth_usage) should not appear:\n%s", out)
	}
	if !strings.Contains(out, "━") || !strings.Contains(out, "─") {
		t.Fatalf("custom bar glyphs ━/─ missing:\n%s", out)
	}
}

func TestBudgetPaceAndResetsVisibleAt120(t *testing.T) {
	v := newTestBudgetView(t)
	out := v.View(120, 24)
	if !strings.Contains(out, "40 ahead") {
		t.Fatalf("pace \"40 ahead\" not visible at 120 cols:\n%s", out)
	}
	if !strings.Contains(out, "3d 12h") {
		t.Fatalf("resets-in 3d 12h not visible at 120 cols:\n%s", out)
	}
}

func TestBudgetVerdictVisibleAt80AndFullInDetail(t *testing.T) {
	v := newTestBudgetView(t)
	full := "real budget: prefer a cheaper burn class or rotate engines"
	plain := "use cheaper models or another engine"
	for _, w := range []int{80, 120} {
		out := v.View(w, 24)
		if !strings.Contains(out, plain) || strings.Contains(out, "burn class") {
			t.Fatalf("plain advice missing (or jargon kept) at %d cols:\n%s", w, out)
		}
		if strings.Contains(out, "…") {
			t.Fatalf("unexpected ellipsis at %d cols:\n%s", w, out)
		}
	}

	// move cursor to the 7d claude window (index 1: 5h then 7d) and enter.
	v.cursor = 1
	win, ok := v.curWindow()
	if !ok || win.Key != "7d" {
		t.Fatalf("expected cursor on 7d window, got %+v ok=%v", win, ok)
	}
	nv, _ := v.Update(keyType(tea.KeyEnter))
	v = nv.(budgetView)
	if !v.detail {
		t.Fatalf("enter did not open detail")
	}
	detail := v.View(80, 24)
	if !strings.Contains(detail, full) {
		t.Fatalf("detail pane missing full verdict:\n%s", detail)
	}
	if !strings.Contains(detail, "🧠 claude 7d") {
		t.Fatalf("detail header missing engine icon:\n%s", detail)
	}

	nv, _ = v.Update(keyType(tea.KeyEsc))
	v = nv.(budgetView)
	if v.detail {
		t.Fatalf("esc did not close detail")
	}
}

// TestBudgetDetailWrapsMultiByteAndLongWord checks that the detail pane's
// verdict wrap is display-width-aware (a len()-based wrapper undercounts
// multi-byte runes) and hard-breaks a word longer than the width, never
// letting a rendered line exceed it.
func TestBudgetDetailWrapsMultiByteAndLongWord(t *testing.T) {
	v := newTestBudgetView(t)
	verdict := "日本語のテキストが混じった長い説明文です。 " + strings.Repeat("x", 120) + " tail"
	v.report.Engines["claude"].Windows[0].Verdict = &verdict
	v.cursor = 0
	nv, _ := v.Update(keyType(tea.KeyEnter))
	v = nv.(budgetView)
	if !v.detail {
		t.Fatalf("enter did not open detail")
	}
	// detailView directly, not View: View's normalizeFrame belt-and-suspenders
	// truncates every line to w regardless, which would mask exactly the
	// overflow this test exists to catch.
	out := v.detailView(80)
	for _, line := range strings.Split(out, "\n") {
		if w := ansi.StringWidth(line); w > 80 {
			t.Errorf("detail line %q is %d cells wide, want <= 80", line, w)
		}
	}
	if !strings.Contains(out, "日本語") {
		t.Errorf("detail pane missing multi-byte verdict text:\n%s", out)
	}
}

func TestBudgetUnknownEngines(t *testing.T) {
	v := newTestBudgetView(t)
	out := v.View(80, 24)
	if !strings.Contains(out, "pi  no budget data") {
		t.Fatalf("pi engine not rendered as no data:\n%s", out)
	}
}

// TestBudgetLimitReachedReasonCleaned checks the renderer surfaces an engine's
// limit-reached reason and runs it through cleanText (tab/newline become a
// space), matching the text report()'s limit verdict.
func TestBudgetLimitReachedReasonCleaned(t *testing.T) {
	snap := loadSnapshot(t)
	snap.Budget.Report.Engines["cursor"].LimitReached = []byte(`{"reason":"limit\tat\n50%"}`)
	v := testBudgetView(snap, allLoaded)
	lines, _ := v.engineLines("cursor", snap.Budget.Report.Engines["cursor"], budgetLayout(196), nil, 200)
	out := strings.Join(lines, "\n")
	if !strings.Contains(out, "limit reached: limit at 50%") {
		t.Fatalf("cleaned limit-reached reason missing:\n%s", out)
	}
}

// TestBudgetUnlimitedHidesWindowTable checks an unlimited plan renders the
// `unlimited` line in place of its window rows, the way report() does.
func TestBudgetUnlimitedHidesWindowTable(t *testing.T) {
	snap := loadSnapshot(t)
	eb := snap.Budget.Report.Engines["codex"]
	eb.Unlimited = true
	v := testBudgetView(snap, allLoaded)
	// claude's 5h+7d and cursor's month stay selectable; codex's 5h does not.
	if len(v.sel) != 3 {
		t.Fatalf("unlimited engine's windows still selectable: %+v", v.sel)
	}
	lines, _ := v.engineLines("codex", eb, budgetLayout(196), nil, 200)
	out := strings.Join(lines, "\n")
	if !strings.Contains(out, "unlimited") {
		t.Fatalf("unlimited line missing:\n%s", out)
	}
	if strings.Contains(out, "5h") {
		t.Fatalf("window table rendered for an unlimited engine:\n%s", out)
	}
}

func TestBudgetStaleFlag(t *testing.T) {
	snap := loadSnapshot(t)
	v := testBudgetView(snap, allLoaded)
	out := v.View(80, 24)
	if strings.Contains(out, "stale") {
		t.Fatalf("fresh budget flagged stale:\n%s", out)
	}

	snap.Budget.Report.FetchedEpoch = snap.Now - 7201
	v = testBudgetView(snap, allLoaded)
	out = v.View(80, 24)
	if !strings.Contains(out, "stale") {
		t.Fatalf("budget older than 7200s not flagged stale:\n%s", out)
	}
}

func TestBudgetGaugeMinWidth(t *testing.T) {
	v := newTestBudgetView(t)
	line := v.windowLine("claude", data.Window{Key: "5h", UsedPct: 10}, false, false, budgetLayout(10), 10)
	if ansi.StringWidth(line) > 10 {
		t.Fatalf("window line at width 10 overflows: %d: %q", ansi.StringWidth(line), line)
	}
}

func TestBudgetGaugeColorThresholds(t *testing.T) {
	cases := []struct {
		pct  float64
		want string
	}{
		{10, gaugeNormalColor},
		{85, gaugeWarningColor},
		{94, gaugeWarningColor},
		{95, gaugeDangerColor},
		{100, gaugeDangerColor},
	}
	for _, c := range cases {
		if got := gaugeColor(c.pct); got != c.want {
			t.Fatalf("gaugeColor(%v) = %q, want %q", c.pct, got, c.want)
		}
	}
}

func TestBudgetAgyPoolLabelsUnique(t *testing.T) {
	asciiProfile(t)
	snap := loadSnapshot(t)
	snap.Budget.Report.Engines["agy"] = &data.EngineBudget{
		Source: "agy_usage",
		Windows: []data.Window{
			{Key: "7d", Pool: ptrStr("gemini"), UsedPct: 36.3, AheadPts: ptrI64(-7), ResetsInS: ptrI64(342000)},
			{Key: "5h", Pool: ptrStr("gemini"), UsedPct: 8.5, ResetsInS: ptrI64(11460)},
			{Key: "7d", Pool: ptrStr("claude_gpt"), UsedPct: 50, AheadPts: ptrI64(7), ResetsInS: ptrI64(345600)},
		},
	}
	out := testBudgetView(snap, allLoaded).View(120, 30)
	for _, lbl := range []string{"gemini 7d", "gemini 5h", "claude/gpt 7d"} {
		if n := strings.Count(out, lbl); n != 1 {
			t.Errorf("label %q count = %d, want 1:\n%s", lbl, n, out)
		}
	}
}

func TestBudgetBarPaceTickAndWidth(t *testing.T) {
	asciiProfile(t)
	for _, width := range []int{10, 20, 32} {
		barNoTick := renderBudgetBar(8.5, nil, width, stateOK)
		if got := ansi.StringWidth(barNoTick); got != width {
			t.Errorf("width=%d no-tick: StringWidth=%d, want %d (%q)", width, got, width, barNoTick)
		}
		if strings.ContainsAny(barNoTick, "┿┼") {
			t.Errorf("width=%d no-tick: unexpected pace tick in %q", width, barNoTick)
		}
		if !strings.Contains(barNoTick, "━") {
			t.Errorf("width=%d 8.5%%: expected non-empty fill in %q", width, barNoTick)
		}

		barWithTick := renderBudgetBar(115, ptrF64(25), width, stateAhead)
		if got := ansi.StringWidth(barWithTick); got != width {
			t.Errorf("width=%d with-tick: StringWidth=%d, want %d (%q)", width, got, width, barWithTick)
		}
		if !strings.ContainsAny(barWithTick, "┿┼") {
			t.Errorf("width=%d with-tick: missing pace tick in %q", width, barWithTick)
		}
		// One continuous bar: every cell is a bar glyph, none a gap-making
		// separator like │.
		for _, r := range ansi.Strip(barWithTick) {
			if !strings.ContainsRune("━─┿┼", r) {
				t.Errorf("width=%d with-tick: %q is not a bar glyph in %q", width, r, barWithTick)
			}
		}
		// Elapsed ahead of use: the tick sits on the empty track as ┼.
		behind := ansi.Strip(renderBudgetBar(20, ptrF64(60), width, stateOK))
		if !strings.Contains(behind, "┼") || strings.Contains(behind, "┿") {
			t.Errorf("width=%d behind pace: want ┼ on the empty track, got %q", width, behind)
		}
	}
}

func TestBudgetStateColors(t *testing.T) {
	cases := []struct {
		name         string
		win          data.Window
		limitReached bool
		want         budgetState
	}{
		{"ok nil ahead", data.Window{UsedPct: 10}, false, stateOK},
		{"ok negative ahead", data.Window{UsedPct: 50, AheadPts: ptrI64(-7)}, false, stateOK},
		{"ahead positive", data.Window{UsedPct: 50, AheadPts: ptrI64(7)}, false, stateAhead},
		{"used 85", data.Window{UsedPct: 85}, false, stateAhead},
		{"used 95", data.Window{UsedPct: 95}, false, stateDanger},
		{"limit reached", data.Window{UsedPct: 20}, true, stateDanger},
	}
	for _, tc := range cases {
		if got := windowState(tc.win, tc.limitReached); got != tc.want {
			t.Errorf("%s: windowState(%+v, %v) = %v, want %v", tc.name, tc.win, tc.limitReached, got, tc.want)
		}
	}
}

// The report's own state, tick, advice and over-target flag win over the
// figures derived from the rest of the window.
func TestBudgetReportFieldsWin(t *testing.T) {
	win := data.Window{
		UsedPct:    20,
		AheadPts:   ptrI64(7),
		Verdict:    ptrStr("real budget: prefer a cheaper burn class"),
		State:      ptrStr("danger"),
		ElapsedPct: ptrF64(33),
		Advice:     ptrStr("use cheaper models"),
	}
	if got := windowState(win, false); got != stateDanger {
		t.Errorf("windowState = %v, want stateDanger from the report", got)
	}
	if got := elapsedOf(win); got == nil || *got != 33 {
		t.Errorf("elapsedOf = %v, want 33 from the report", got)
	}
	if got := windowAdvice(win); got != "use cheaper models" {
		t.Errorf("windowAdvice = %q, want the report's advice", got)
	}

	bare := data.Window{UsedPct: 50, AheadPts: ptrI64(-10)}
	if got := elapsedOf(bare); got == nil || *got != 60 {
		t.Errorf("elapsedOf without the report = %v, want 60 derived", got)
	}
	if got := windowAdvice(data.Window{Verdict: ptrStr("real budget: prefer a cheaper burn class or rotate engines")}); got != plainAdvice("real budget: prefer a cheaper burn class or rotate engines") {
		t.Errorf("windowAdvice without the report = %q, want plainAdvice", got)
	}

	no := false
	eb := &data.EngineBudget{ProjectedMonthEndUSD: ptrF64(200), TargetUSD: ptrF64(50), TargetSource: ptrStr("config"), OverTarget: &no}
	if overTarget(eb) {
		t.Error("overTarget = true, want the report's false")
	}
	eb.OverTarget = nil
	if !overTarget(eb) {
		t.Error("overTarget without the report = false, want true from projection over target")
	}
}

func TestBudgetAdvisoryNoTruncationAt80And120(t *testing.T) {
	asciiProfile(t)
	snap := loadSnapshot(t)
	verdict := "binding window; holdable: inside the window's last 15%, wait past the reset before starting deep runs"
	want := plainAdvice(verdict)
	snap.Budget.Report.Engines["claude"].Windows[1].Verdict = &verdict
	v := testBudgetView(snap, allLoaded)

	for _, w := range []int{80, 120} {
		out := v.View(w, 30)
		if strings.Contains(out, "…") {
			t.Fatalf("%d cols: unexpected ellipsis in:\n%s", w, out)
		}
		for i, line := range strings.Split(out, "\n") {
			if lw := ansi.StringWidth(line); lw > w {
				t.Errorf("%d cols line %d width %d > %d: %q", w, i, lw, w, line)
			}
		}
		// Collapse wrapped continuation indent so multi-line wraps match the full advisory text.
		flat := boxWrapJoin.ReplaceAllString(out, " ")
		if !strings.Contains(flat, want) {
			t.Fatalf("%d cols: full advisory not preserved:\n%s", w, out)
		}
	}
}

func TestBudgetNarrowDropsBarBeforeLabels(t *testing.T) {
	asciiProfile(t)
	v := newTestBudgetView(t)
	out := v.View(48, 24)
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "╭") || strings.HasPrefix(l, "╰") || strings.Contains(l, "even pace") {
			continue // box edge or header, not a bar
		}
		if strings.ContainsAny(l, "━─") {
			t.Fatalf("bar glyphs should be dropped at 48 cols:\n%s", out)
		}
	}
	for _, want := range []string{"5h", "10%", "+40", "3d 12h"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q at 48 cols:\n%s", want, out)
		}
	}
	for i, line := range strings.Split(out, "\n") {
		if lw := ansi.StringWidth(line); lw > 48 {
			t.Errorf("line %d width %d > 48: %q", i, lw, line)
		}
	}
}

func TestBudgetGroupRuleFillsWidth(t *testing.T) {
	asciiProfile(t)
	v := newTestBudgetView(t)
	for _, w := range []int{80, 160, 49} {
		out := v.View(w, 40)
		rules := 0
		for i, line := range strings.Split(out, "\n") {
			lw := ansi.StringWidth(line)
			if lw > w {
				t.Errorf("w=%d line %d width %d: %q", w, i, lw, line)
			}
			if strings.HasPrefix(line, "╭─ ") {
				rules++
				if lw != w {
					t.Errorf("w=%d rule width %d, want full: %q", w, lw, line)
				}
			}
		}
		if rules == 0 {
			t.Errorf("w=%d: no box top rendered:\n%s", w, out)
		}
	}
	for _, c := range []struct {
		heading string
		w       int
		want    string
	}{
		{"a-very-long-engine-heading", 10, "── a-very…"},
		{"abc", 7, "── abc"},
		{"abc", 8, "── abc ─"},
	} {
		if got := groupRule(c.heading, c.w); got != c.want {
			t.Errorf("groupRule(%q, %d) = %q, want %q", c.heading, c.w, got, c.want)
		}
	}
}

func TestBudgetScrollKeepsCursorVisible(t *testing.T) {
	asciiProfile(t)
	snap := loadSnapshot(t)
	snap.Budget.Report.Engines["agy"] = &data.EngineBudget{
		Source: "agy_usage",
		Windows: []data.Window{
			{Key: "7d", Pool: ptrStr("gemini"), UsedPct: 36.3, AheadPts: ptrI64(-7), ResetsInS: ptrI64(342000)},
			{Key: "5h", Pool: ptrStr("gemini"), UsedPct: 8.5, ResetsInS: ptrI64(11460)},
			{Key: "7d", Pool: ptrStr("claude_gpt"), UsedPct: 50, AheadPts: ptrI64(7), ResetsInS: ptrI64(345600)},
		},
	}
	v := testBudgetView(snap, allLoaded)
	nv, _ := v.Update(keyRune('G'))
	v = nv.(budgetView)

	out := v.View(80, 10)
	assertWidth(t, out, 80, 10)
	if !strings.Contains(out, "›") {
		t.Fatalf("cursor › not visible after G at h=10:\n%s", out)
	}
	if !strings.Contains(out, "claude/gpt 7d") {
		t.Fatalf("last window claude/gpt 7d not visible after G at h=10:\n%s", out)
	}
}

func TestBudgetErrorInjectionIsCleaned(t *testing.T) {
	orig := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.Ascii)
	defer lipgloss.SetColorProfile(orig)

	snap := loadFullSnapshot(t)
	msg := injectedErr
	snap.Budget.Error = &msg
	out := testBudgetView(snap, allLoaded).View(120, 24)
	requireNoControl(t, out)
	if !strings.Contains(out, "unavailable: boom") {
		t.Errorf("missing unavailable: boom:\n%q", out)
	}
}

func TestBudgetFieldsInjectionAreCleaned(t *testing.T) {
	orig := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.Ascii)
	defer lipgloss.SetColorProfile(orig)

	snap := loadFullSnapshot(t)
	snap.Budget.Warnings = []string{injectedErr}
	proj := injectedErr
	for _, eb := range snap.Budget.Report.Engines {
		if eb == nil {
			continue
		}
		eb.Projection = &proj
		eb.Source = "openrouter_key"
		for i := range eb.Windows {
			eb.Windows[i].Key = "k" + injectedErr
			verdict := "v" + injectedErr
			eb.Windows[i].Verdict = &verdict
		}
	}
	v := testBudgetView(snap, allLoaded)
	out := v.View(160, 40)
	requireNoControl(t, out)
	nv, _ := v.Update(keyType(tea.KeyEnter))
	requireNoControl(t, nv.(budgetView).View(160, 40))
	if !strings.Contains(out, "warning: boom") {
		t.Errorf("missing warning: boom:\n%q", out)
	}
}

func TestBudgetTrueColorRenderingAndWidths(t *testing.T) {
	orig := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(orig)

	snap := loadSnapshot(t)
	snap.Budget.Report.Engines["claude"].Windows = []data.Window{
		{Key: "5h", UsedPct: 10, ResetsInS: ptrI64(7200)},
		{Key: "7d", UsedPct: 96, AheadPts: ptrI64(3), ResetsInS: ptrI64(3600)},
	}
	snap.Budget.Report.Engines["codex"].Windows = []data.Window{
		{Key: "5h", UsedPct: 50, AheadPts: ptrI64(15), ResetsInS: ptrI64(3600)},
	}
	snap.Budget.Report.Engines["cursor"].LimitReached = []byte(`{"reason":"hit"}`)
	snap.Budget.Report.Engines["pi"] = &data.EngineBudget{
		Source:               "openrouter_key",
		SpendUSD:             ptrF64(19.02),
		TargetUSD:            ptrF64(30.00),
		TargetSource:         ptrStr("config"),
		ElapsedPct:           ptrF64(15.7),
		ProjectedMonthEndUSD: ptrF64(121.28),
		Projection:           ptrStr("pi projected $121.28 at month end — size pi fan-out down"),
		Windows:              []data.Window{{Key: "month", UsedPct: 63.4, AheadPts: ptrI64(48)}},
	}

	var sgrs []string
	seen := map[string]bool{}
	for _, st := range []budgetState{stateOK, stateAhead, stateDanger} {
		sgr, _, ok := strings.Cut(fg(budgetStateColor(st)).Render("X"), "X")
		if !ok || !strings.HasPrefix(sgr, "\x1b[38;") {
			t.Fatalf("unexpected TrueColor SGR for state %v: %q", st, sgr)
		}
		if seen[sgr] {
			t.Fatalf("duplicate SGR %q across budget states", sgr)
		}
		seen[sgr] = true
		sgrs = append(sgrs, sgr)
	}

	v := testBudgetView(snap, allLoaded)
	for _, w := range []int{80, 120, 48} {
		out := v.View(w, 30)
		assertWidth(t, out, w, 30)
		for _, sgr := range sgrs {
			if !strings.Contains(out, sgr) {
				t.Errorf("width=%d: missing SGR %q in:\n%s", w, sgr, out)
			}
		}
	}
}

func TestBudgetAnthropicCreditVisibility(t *testing.T) {
	asciiProfile(t)
	cases := []struct {
		name   string
		credit *data.AnthropicCredit
		want   string // the one-line state of an exhausted credit; "" for an active one
	}{
		{"positive active", &data.AnthropicCredit{BalanceUSD: 50, SpentUSD: 30, RemainingUSD: 20, UsedPct: 60}, ""},
		{"zero remaining", &data.AnthropicCredit{BalanceUSD: 50, SpentUSD: 50, RemainingUSD: 0, UsedPct: 100}, "exhausted · $0.00 of $50.00 left"},
		{"negative remaining", &data.AnthropicCredit{BalanceUSD: 50, SpentUSD: 60, RemainingUSD: -10, UsedPct: 120}, "exhausted · $0.00 of $50.00 left"},
		{"expired with balance", &data.AnthropicCredit{BalanceUSD: 50, SpentUSD: 30, RemainingUSD: 20, UsedPct: 60, Expired: true}, "expired · $20.00 of $50.00 left"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			snap := loadSnapshot(t)
			snap.Budget.Report.AnthropicCredit = tc.credit
			out := testBudgetView(snap, allLoaded).View(100, 30)
			if !strings.Contains(out, data.LabelAnthropicKey) {
				t.Errorf("credit missing from:\n%s", out)
			}
			if tc.want == "" {
				if !strings.Contains(out, "$20.00 left") {
					t.Errorf("expected remaining balance in:\n%s", out)
				}
				return
			}
			if !strings.Contains(out, tc.want) || strings.Contains(out, "prepaid credit") {
				t.Errorf("want one-line %q (no bar row) in:\n%s", tc.want, out)
			}
		})
	}
}

func TestBudgetGeminiAndOver100Rendering(t *testing.T) {
	asciiProfile(t)
	snap := loadSnapshot(t)
	snap.Budget.Report.GeminiBudget = &data.GeminiBudget{
		TargetUSD:    40,
		SpentUSD:     10,
		RemainingUSD: 30,
		UsedPct:      25,
	}
	out := testBudgetView(snap, allLoaded).View(100, 30)
	if !strings.Contains(out, data.LabelGemini) || !strings.Contains(out, "25%") || !strings.Contains(out, "$30.00 left") {
		t.Fatalf("active gemini budget missing expected fields:\n%s", out)
	}
	if strings.Contains(out, "EXHAUSTED") {
		t.Fatalf("active gemini budget should not be marked EXHAUSTED:\n%s", out)
	}

	snap.Budget.Report.GeminiBudget = &data.GeminiBudget{
		TargetUSD:    40,
		SpentUSD:     46,
		RemainingUSD: 0,
		UsedPct:      115,
	}
	snap.Budget.Report.Engines["claude"].Windows[0].UsedPct = 115
	out = testBudgetView(snap, allLoaded).View(100, 30)
	if strings.Contains(out, "115%") {
		t.Fatalf("percentage above 100%% should render as over, never 115%%:\n%s", out)
	}
	if !strings.Contains(out, "EXHAUSTED") {
		t.Fatalf("exhausted gemini budget missing EXHAUSTED badge:\n%s", out)
	}
	if n := strings.Count(out, "over"); n < 2 {
		t.Fatalf("expected both claude window and gemini budget to render 'over' (count=%d):\n%s", n, out)
	}
}

func collapseWrappedLines(lines []string, firstPrefix, contPrefix string) string {
	var b strings.Builder
	for i, line := range lines {
		s := line
		if i == 0 {
			s = strings.TrimPrefix(s, firstPrefix)
		} else {
			s = strings.TrimPrefix(s, contPrefix)
			if prev := b.String(); len(prev) > 0 && !strings.HasSuffix(prev, "-") {
				b.WriteByte(' ')
			}
		}
		b.WriteString(s)
	}
	return b.String()
}

func TestBudgetOpenRouterOverTargetNarrowWrapping(t *testing.T) {
	asciiProfile(t)
	keyPfx, contPfx, _ := orPrefixes("projected")

	for _, w := range []int{80, 36} {
		lines := openRouterOverTargetLines(121.28, 30.00, w)
		for i, line := range lines {
			if lw := ansi.StringWidth(line); lw > w {
				t.Errorf("w=%d line %d width %d: %q", w, i, lw, line)
			}
			if i > 0 && !strings.HasPrefix(line, contPfx) {
				t.Errorf("w=%d continuation %d lacks indent: %q", w, i, line)
			}
		}
		joined := collapseWrappedLines(lines, keyPfx, contPfx)
		if !strings.Contains(joined, "$121.28 at month end — over target") {
			t.Errorf("w=%d missing projection and flag in %q", w, joined)
		}
		if strings.Contains(joined, "fan-out") {
			t.Errorf("w=%d repeats the dispatcher note: %q", w, joined)
		}
	}
	if got := openRouterOverTargetLines(121.28, 30.00, 80); len(got) != 1 {
		t.Errorf("w=80 should fit one line, got %q", got)
	}
}

func TestBudgetScrollRevealsTrailingCreditAtBottom(t *testing.T) {
	asciiProfile(t)
	snap := loadSnapshot(t)
	snap.Budget.Report.AnthropicCredit = &data.AnthropicCredit{
		BalanceUSD:   50,
		SpentUSD:     20,
		RemainingUSD: 30,
		UsedPct:      40,
	}
	snap.Budget.Report.GeminiBudget = &data.GeminiBudget{
		TargetUSD:    40,
		SpentUSD:     10,
		RemainingUSD: 30,
		UsedPct:      25,
	}
	v := testBudgetView(snap, allLoaded)
	nv, _ := v.Update(keyRune('G'))
	v = nv.(budgetView)

	out := v.View(80, 12)
	assertWidth(t, out, 80, 12)
	if !strings.Contains(out, "›") {
		t.Fatalf("cursor › not visible after G at h=12:\n%s", out)
	}
	if !strings.Contains(out, data.LabelGemini) {
		t.Fatalf("trailing %q section not visible after G at h=12:\n%s", data.LabelGemini, out)
	}

	out = v.View(80, 10)
	assertWidth(t, out, 80, 10)
	if !strings.Contains(out, "›") {
		t.Fatalf("cursor › not visible after G at h=10:\n%s", out)
	}
}

func TestPiPriceLinesKeepsDefaultMarkerWhenTruncated(t *testing.T) {
	in := 0.28
	prices := []data.PiPrice{{ID: "openrouter/deepseek/a-very-long-model-name-v4.1-flash", DefaultFor: []string{"standard"}, In: &in}}
	lines := piPriceLines(prices, 60)
	var found bool
	for _, l := range lines {
		if ansi.StringWidth(l) > 60 {
			t.Fatalf("line wider than 60: %q", l)
		}
		if strings.Contains(l, "… *") {
			found = true
		}
	}
	if !found {
		t.Fatalf("default row lost its marker: %q", lines)
	}
}

func TestPiPriceLinesDropsEmptyColumnsAndRows(t *testing.T) {
	in, out := 0.05, 0.48
	lines := piPriceLines([]data.PiPrice{
		{ID: "openrouter/@preset/empty", DefaultFor: []string{"standard"}},
		{ID: "deepseek/v4", In: &in, Out: &out},
	}, 80)
	joined := strings.Join(lines, "\n")
	for _, bad := range []string{"PROVIDER", "@preset/empty", "tier default"} {
		if strings.Contains(joined, bad) {
			t.Errorf("table keeps %q:\n%s", bad, joined)
		}
	}
	if !strings.Contains(joined, "deepseek/v4") {
		t.Errorf("priced row missing:\n%s", joined)
	}
	if got := piPriceLines([]data.PiPrice{{ID: "x"}}, 80); got != nil {
		t.Errorf("all-empty catalog should render nothing, got %q", got)
	}
}

func TestBudgetDisabledEnginesShowReadingsAndStayUnselectable(t *testing.T) {
	asciiProfile(t)
	// The fixture host runs claude and pi; engines it doesn't run still show
	// whatever the cache holds.
	snap := loadSnapshot(t)
	v := testBudgetViewHost(snap, allLoaded)
	out := v.View(100, 40)
	if strings.Contains(out, "not enabled here") {
		t.Fatalf("collapsed line should be gone:\n%s", out)
	}
	for _, e := range []string{"codex", "cursor", "agy"} {
		eb := snap.Budget.Report.Engines[e]
		var found bool
		for _, line := range strings.Split(out, "\n") {
			if !strings.Contains(line, engineLabel(e)) {
				continue
			}
			found = true
			hasBox := strings.Contains(line, "╭─ ")
			if eb == nil && (hasBox || !strings.Contains(line, "no reading")) {
				t.Errorf("%s has no reading, want one rule line: %q", e, line)
			}
			if eb != nil && (!hasBox || !strings.Contains(line, "off here")) {
				t.Errorf("%s has a reading, want a box tagged off here: %q", e, line)
			}
		}
		if !found {
			t.Errorf("%s missing from the list:\n%s", e, out)
		}
	}
	nv, _ := v.Update(keyRune('G'))
	v = nv.(budgetView)
	for _, ref := range v.sel {
		if ref.engine != "claude" && ref.engine != "pi" {
			t.Fatalf("disabled engine selectable: %+v", ref)
		}
	}
	if win, ok := v.curWindow(); ok && v.sel[v.cursor].engine != "claude" {
		t.Fatalf("G landed on %+v of %s", win, v.sel[v.cursor].engine)
	}
}

func TestBudgetCursorHeaderReadsGrokBuild(t *testing.T) {
	asciiProfile(t)
	v := testBudgetViewHost(richBudgetSnapshot(t), allLoaded)
	if out := v.View(100, 40); !strings.Contains(out, "╭─ 🧊 Grok Build") {
		t.Fatalf("cursor box header should read Grok Build:\n%s", out)
	}
}

func TestBudgetAheadAndBehindPaceWording(t *testing.T) {
	for _, tc := range []struct {
		ahead *int64
		want  string
	}{
		{nil, "—"}, {ptrI64(29), "29 ahead"}, {ptrI64(-14), "14 behind"}, {ptrI64(0), "on pace"},
	} {
		if got := pace(tc.ahead); got != tc.want {
			t.Errorf("pace(%v) = %q, want %q", tc.ahead, got, tc.want)
		}
	}
}

func TestBudgetAdviceHiddenWhenNothingToDo(t *testing.T) {
	asciiProfile(t)
	snap := loadSnapshot(t)
	win := &snap.Budget.Report.Engines["claude"].Windows[1]
	win.UsedPct, win.AheadPts = 30, ptrI64(-5)
	out := testBudgetView(snap, allLoaded).View(120, 24)
	if strings.Contains(out, "→") {
		t.Fatalf("advice shown for an on-track window:\n%s", out)
	}
}

func TestBudgetPiPricesOnlyInDetail(t *testing.T) {
	asciiProfile(t)
	snap := loadSnapshot(t)
	snap.Budget.Report.Engines["pi"] = &data.EngineBudget{
		Source:  "openrouter_key",
		Windows: []data.Window{{Key: "month", UsedPct: 20, ResetsInS: ptrI64(86400)}},
	}
	snap.Budget.Report.PiPrices = []data.PiPrice{{ID: "openrouter/deepseek/v4", In: ptrF64(0.05), Out: ptrF64(0.48)}}
	v := testBudgetView(snap, allLoaded)
	if out := v.View(120, 40); strings.Contains(out, "prices") {
		t.Fatalf("price table on the main table:\n%s", out)
	}
	for i, ref := range v.sel {
		if ref.engine == "pi" {
			v.cursor = i
		}
	}
	nv, _ := v.Update(keyType(tea.KeyEnter))
	if out := nv.(budgetView).View(120, 40); !strings.Contains(out, "prices ($/M tokens)") || !strings.Contains(out, "deepseek/v4") {
		t.Fatalf("detail view missing price table:\n%s", out)
	}
}

func TestBudgetReviewFollowUps(t *testing.T) {
	asciiProfile(t)
	t.Run("pi catalog shown inline when pi has no window", func(t *testing.T) {
		snap := loadSnapshot(t)
		snap.Budget.Report.PiPrices = []data.PiPrice{{ID: "openrouter/deepseek/v4", In: ptrF64(0.05), Out: ptrF64(0.48)}}
		snap.Budget.Report.AnthropicCredit = &data.AnthropicCredit{BalanceUSD: 50, SpentUSD: 50}
		out := testBudgetView(snap, allLoaded).View(120, 40)
		if !strings.Contains(out, "prices ($/M tokens)") {
			t.Fatalf("catalog unreachable without a pi window:\n%s", out)
		}
		if strings.Index(out, "prices (") < strings.Index(out, data.LabelAnthropicKey) {
			t.Fatalf("catalog above the budget alerts:\n%s", out)
		}
	})
	t.Run("pi-billed budgets hide with pi disabled", func(t *testing.T) {
		snap := withEngines(loadSnapshot(t), "claude")
		snap.Budget.Report.AnthropicCredit = &data.AnthropicCredit{BalanceUSD: 50, SpentUSD: 30, RemainingUSD: 20, UsedPct: 60}
		out := testBudgetViewHost(snap, allLoaded).View(100, 30)
		if strings.Contains(out, data.LabelAnthropicKey) {
			t.Fatalf("pi-billed credit shown with pi disabled:\n%s", out)
		}
	})
	t.Run("exhausted credit amount never truncated narrow", func(t *testing.T) {
		snap := loadSnapshot(t)
		snap.Budget.Report.AnthropicCredit = &data.AnthropicCredit{BalanceUSD: 162.95, SpentUSD: 188.18, UsedPct: 115}
		for _, w := range []int{40, 47, 80} {
			out := testBudgetView(snap, allLoaded).View(w, 60)
			flat := strings.Join(strings.Fields(boxWrapJoin.ReplaceAllString(out, " ")), " ")
			// At 40 the Grok Build title alone (icon, plan, LIMIT REACHED) is one cell
			// wider than a box title can be, independent of the off-here tag.
			if w == 40 {
				var rows []string
				for _, l := range strings.Split(out, "\n") {
					if !strings.HasPrefix(ansi.Strip(l), "╭") {
						rows = append(rows, l)
					}
				}
				out = strings.Join(rows, "\n")
			}
			if !strings.Contains(flat, "$0.00 of $162.95 left") || strings.Contains(out, "…") {
				t.Errorf("w=%d credit truncated:\n%s", w, out)
			}
		}
	})
	t.Run("legend sits in the column header and names both tick glyphs", func(t *testing.T) {
		snap := loadSnapshot(t)
		snap.Budget.Report.FetchedEpoch = snap.Now - 3*86400
		for _, w := range []int{65, 70, 75, 80} {
			out := testBudgetView(snap, allLoaded).View(w, 24)
			lines := strings.Split(out, "\n")
			var hdr string
			for _, l := range lines {
				if strings.Contains(l, "USAGE") {
					hdr = l
					break
				}
			}
			if !strings.Contains(hdr, "┿") {
				t.Errorf("w=%d header lacks tick legend: %q", w, hdr)
			}
			for i, l := range lines {
				if lw := ansi.StringWidth(l); lw > w {
					t.Errorf("w=%d line %d width %d", w, i, lw)
				}
			}
		}
		out := testBudgetView(loadSnapshot(t), allLoaded).View(120, 24)
		if !strings.Contains(out, "┿/┼ even pace") {
			t.Errorf("legend omits ┼:\n%s", out)
		}
	})
	t.Run("pool windows stay distinguishable narrow", func(t *testing.T) {
		pool := "gemini"
		a := windowName(data.Window{Key: "7d", Pool: &pool}, 6)
		b := windowName(data.Window{Key: "5h", Pool: &pool}, 6)
		if a == b || !strings.HasSuffix(a, "7d") || !strings.HasSuffix(b, "5h") {
			t.Errorf("names %q / %q lost their cadence", a, b)
		}
	})
}

// boxWrapJoin collapses a wrapped box row (right border, next row's left
// border and indent) so a wrapped sentence can be matched whole.
var boxWrapJoin = regexp.MustCompile(`\s*│\n│\s+`)

func TestBudgetNarrowWidths(t *testing.T) {
	asciiProfile(t)
	v := testBudgetViewHost(richBudgetSnapshot(t), allLoaded)
	for _, w := range []int{80, 60, 40, 30, 26, 24, 20, 16} {
		out := v.View(w, 40)
		for i, line := range strings.Split(out, "\n") {
			if lw := ansi.StringWidth(line); lw > w {
				t.Errorf("w=%d line %d width %d: %q", w, i, lw, line)
			}
			if body := strings.Trim(ansi.Strip(line), "│ "); body != "" && strings.Trim(body, "…") == "" {
				t.Errorf("w=%d line %d is only ellipsis: %q", w, i, line)
			}
		}
		if w < 40 {
			continue
		}
		flat := strings.Join(strings.Fields(boxWrapJoin.ReplaceAllString(out, " ")), " ")
		for _, want := range []string{"spend", "key limit", "projected", "api-key", "no reading"} {
			if !strings.Contains(flat, want) {
				t.Errorf("w=%d: %q missing:\n%s", w, want, out)
			}
		}
	}
}

func TestBudgetScrolledCursorStaysVisible(t *testing.T) {
	asciiProfile(t)
	v := testBudgetViewHost(richBudgetSnapshot(t), allLoaded)
	for i := range v.sel {
		v.cursor = i
		out := v.View(80, 10)
		if !strings.Contains(out, "›") {
			t.Fatalf("cursor %d scrolled out of view at h=10:\n%s", i, out)
		}
	}
	nv, _ := v.Update(keyRune('G'))
	if out := nv.(budgetView).View(80, 10); !strings.Contains(out, "›") {
		t.Fatalf("cursor lost after G:\n%s", out)
	}
}

func TestBudgetCursorBoxTitleStaysVisibleBeforeDisabledBoxes(t *testing.T) {
	asciiProfile(t)
	snap := withEngines(richBudgetSnapshot(t), "claude", "cursor")
	v := testBudgetViewHost(snap, allLoaded)
	nv, _ := v.Update(keyRune('G'))
	cv := nv.(budgetView)
	ref := cv.sel[cv.cursor]
	if ref.engine != "cursor" {
		t.Fatalf("cursor on %q, want the last enabled engine cursor", ref.engine)
	}
	for _, key := range []tea.Msg{keyRune('G'), keyRune('j')} {
		nv, _ := v.Update(key)
		out := ansi.Strip(nv.(budgetView).View(80, 10))
		if !strings.Contains(out, "╭─ "+engineLabel("cursor")) || !strings.Contains(out, "›") {
			t.Fatalf("selected box title or cursor row scrolled away:\n%s", out)
		}
	}
}

func TestBudgetEnabledBoxesBeatStaleDisabledReadings(t *testing.T) {
	asciiProfile(t)
	snap := withEngines(richBudgetSnapshot(t), "claude", "pi")
	snap.Budget.Report.Engines["pi"] = &data.EngineBudget{Source: "openrouter_key"}
	out := ansi.Strip(testBudgetViewHost(snap, allLoaded).View(80, 12))
	if !strings.Contains(out, "╭─ "+engineLabel("pi")) {
		t.Fatalf("enabled pi box scrolled off behind disabled boxes:\n%s", out)
	}
}

func TestBudgetBottomPinKeepsTrailingPiAlertsVisible(t *testing.T) {
	asciiProfile(t)
	snap := withAllEnginesEnabled(loadSnapshot(t))
	adv := ptrStr("binding window; holdable: wait past the reset")
	snap.Budget.Report = &data.BudgetReport{
		FetchedEpoch: snap.Now - 600,
		Engines: map[string]*data.EngineBudget{
			"claude": {
				Source: "oauth_usage",
				Windows: []data.Window{
					{Key: "7d", UsedPct: 96, ResetsInS: ptrI64(3600), Verdict: adv},
					{Key: "5h", UsedPct: 90, ResetsInS: ptrI64(600), Verdict: adv},
				},
			},
		},
		AnthropicCredit: &data.AnthropicCredit{BalanceUSD: 162.95, SpentUSD: 188.18, RemainingUSD: 0, UsedPct: 115.5},
		GeminiBudget:    &data.GeminiBudget{TargetUSD: 40, SpentUSD: 46, RemainingUSD: 0, UsedPct: 115},
	}
	nv, _ := testBudgetViewHost(snap, allLoaded).Update(keyRune('G'))
	out := ansi.Strip(nv.(budgetView).View(80, 14))
	for _, want := range []string{"exhausted · $0.00 of $162.95 left", "EXHAUSTED", "›"} {
		if !strings.Contains(out, want) {
			t.Fatalf("%q not visible after G at 80x14:\n%s", want, out)
		}
	}
}
