package ui

import (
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
	if !strings.Contains(out, "+40") {
		t.Fatalf("pace +40 not visible at 120 cols:\n%s", out)
	}
	if !strings.Contains(out, "3d 12h") {
		t.Fatalf("resets-in 3d 12h not visible at 120 cols:\n%s", out)
	}
}

func TestBudgetVerdictVisibleAt80AndFullInDetail(t *testing.T) {
	v := newTestBudgetView(t)
	full := "real budget: prefer a cheaper burn class or rotate engines"
	for _, w := range []int{80, 120} {
		out := v.View(w, 24)
		if !strings.Contains(out, full) {
			t.Fatalf("full verdict missing at %d cols:\n%s", w, out)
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
	if !strings.Contains(out, "pi  unknown") {
		t.Fatalf("pi engine not rendered unknown:\n%s", out)
	}
}

// TestBudgetLimitReachedReasonCleaned checks the renderer surfaces an engine's
// limit-reached reason and runs it through cleanText (tab/newline become a
// space), matching the text report()'s limit verdict.
func TestBudgetLimitReachedReasonCleaned(t *testing.T) {
	snap := loadSnapshot(t)
	snap.Budget.Report.Engines["cursor"].LimitReached = []byte(`{"reason":"limit\tat\n50%"}`)
	v := testBudgetView(snap, allLoaded)
	lines, _ := v.engineLines("cursor", snap.Budget.Report.Engines["cursor"], budgetLayout(200), 200)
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
	lines, _ := v.engineLines("codex", eb, budgetLayout(200), 200)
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
		if strings.Contains(barNoTick, "│") {
			t.Errorf("width=%d no-tick: unexpected pace tick in %q", width, barNoTick)
		}
		if !strings.Contains(barNoTick, "━") {
			t.Errorf("width=%d 8.5%%: expected non-empty fill in %q", width, barNoTick)
		}

		barWithTick := renderBudgetBar(115, ptrI64(90), width, stateAhead)
		if got := ansi.StringWidth(barWithTick); got != width {
			t.Errorf("width=%d with-tick: StringWidth=%d, want %d (%q)", width, got, width, barWithTick)
		}
		if !strings.Contains(barWithTick, "│") {
			t.Errorf("width=%d with-tick: missing pace tick │ in %q", width, barWithTick)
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

func TestBudgetAdvisoryNoTruncationAt80And120(t *testing.T) {
	asciiProfile(t)
	snap := loadSnapshot(t)
	verdict := "binding window; holdable: inside the window's last 15%, wait past the reset before starting deep runs"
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
		flat := strings.ReplaceAll(out, "\n      ", " ")
		if !strings.Contains(flat, verdict) {
			t.Fatalf("%d cols: full advisory not preserved:\n%s", w, out)
		}
	}
}

func TestBudgetNarrowDropsBarBeforeLabels(t *testing.T) {
	asciiProfile(t)
	v := newTestBudgetView(t)
	out := v.View(48, 24)
	if strings.Contains(out, "━") || strings.Contains(out, "─") {
		t.Fatalf("bar glyphs should be dropped at 48 cols:\n%s", out)
	}
	for _, want := range []string{"subscription 5h", "10%", "+40", "3d 12h"} {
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
		want   bool
	}{
		{"positive active", &data.AnthropicCredit{BalanceUSD: 50, SpentUSD: 30, RemainingUSD: 20, UsedPct: 60}, true},
		{"zero remaining", &data.AnthropicCredit{BalanceUSD: 50, SpentUSD: 50, RemainingUSD: 0, UsedPct: 100}, false},
		{"negative remaining", &data.AnthropicCredit{BalanceUSD: 50, SpentUSD: 60, RemainingUSD: -10, UsedPct: 120}, false},
		{"expired with balance", &data.AnthropicCredit{BalanceUSD: 50, SpentUSD: 30, RemainingUSD: 20, UsedPct: 60, Expired: true}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			snap := loadSnapshot(t)
			snap.Budget.Report.AnthropicCredit = tc.credit
			out := testBudgetView(snap, allLoaded).View(100, 30)
			got := strings.Contains(out, data.LabelAnthropicKey)
			if got != tc.want {
				t.Errorf("contains %q = %v, want %v:\n%s", data.LabelAnthropicKey, got, tc.want, out)
			}
			if tc.want && !strings.Contains(out, "$20.00 left") {
				t.Errorf("expected remaining balance in:\n%s", out)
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
	note := "size pi fan-out down and consider routing overflow to cheaper models"
	rawProj := "pi projected $121.28 at month end — " + note
	keyPfx, contPfx, prefixW := orPrefixes("projected")

	t.Run("note wraps onto continuation prefix at w=52", func(t *testing.T) {
		lines := openRouterOverTargetLines(121.28, 30.00, &rawProj, 52)
		if len(lines) < 3 {
			t.Fatalf("expected >= 3 lines at w=52, got %d: %q", len(lines), lines)
		}
		for i, line := range lines {
			if lw := ansi.StringWidth(line); lw > 52 {
				t.Errorf("line %d width %d > 52: %q", i, lw, line)
			}
			if i > 0 && !strings.HasPrefix(line, contPfx) {
				t.Errorf("continuation line %d lacks contPfx indent (width %d): %q", i, prefixW, line)
			}
		}
		joined := collapseWrappedLines(lines, keyPfx, contPfx)
		for _, want := range []string{"$121.28 / $30.00  OVER TARGET", note} {
			if !strings.Contains(joined, want) {
				t.Errorf("missing %q in collapsed %q\nraw:\n%s", want, joined, strings.Join(lines, "\n"))
			}
		}
	})

	t.Run("headline wraps when headW > avail at w=36", func(t *testing.T) {
		lines := openRouterOverTargetLines(121.28, 30.00, &rawProj, 36)
		if len(lines) < 4 {
			t.Fatalf("expected >= 4 lines at w=36, got %d: %q", len(lines), lines)
		}
		for i, line := range lines {
			if lw := ansi.StringWidth(line); lw > 36 {
				t.Errorf("line %d width %d > 36: %q", i, lw, line)
			}
			if i > 0 && !strings.HasPrefix(line, contPfx) {
				t.Errorf("continuation line %d lacks contPfx indent (width %d): %q", i, prefixW, line)
			}
		}
		joined := collapseWrappedLines(lines, keyPfx, contPfx)
		for _, want := range []string{"$121.28 / $30.00  OVER TARGET", note} {
			if !strings.Contains(joined, want) {
				t.Errorf("missing %q in collapsed %q\nraw:\n%s", want, joined, strings.Join(lines, "\n"))
			}
		}
	})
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
	prices := []data.PiPrice{{ID: "openrouter/deepseek/a-very-long-model-name-v4.1-flash", DefaultFor: []string{"standard"}}}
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
