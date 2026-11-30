package ui

import (
	"strings"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/progress"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/noamsto/dispatcher/dash/internal/data"
	"github.com/noamsto/dispatcher/dash/internal/engines"
	vm "github.com/noamsto/dispatcher/dash/internal/view"
)

var budgetEngineOrder = engines.Labels()

// winRef locates one selectable window row: engine name + index into that
// engine's Windows slice.
type winRef struct {
	engine string
	idx    int
}

type budgetView struct {
	now      int64 // BudgetView.Now — the budget pane's "fetched X ago" clock (once.go parity)
	report   *data.BudgetReport
	warnings []string
	err      *string

	sel    []winRef
	cursor int
	detail bool
	loaded bool
}

func newBudgetView(bv vm.BudgetView) budgetView {
	var v budgetView
	v.load(bv)
	return v
}

func (v *budgetView) load(bv vm.BudgetView) {
	v.now = bv.Now
	v.report = bv.Report
	v.warnings = bv.Warnings
	v.err = bv.Error
	v.loaded = bv.Loaded
	v.rebuildSel()
}

func (v *budgetView) rebuildSel() {
	v.sel = nil
	if v.report == nil {
		return
	}
	for _, e := range budgetEngineOrder {
		eb := v.report.Engines[e]
		if eb == nil || eb.Unlimited {
			// unlimited engines render no window rows, so none are selectable
			continue
		}
		for i := range eb.Windows {
			v.sel = append(v.sel, winRef{engine: e, idx: i})
		}
	}
	v.cursor = clamp(v.cursor, 0, len(v.sel)-1)
}

func (v budgetView) curWindow() (data.Window, bool) {
	if v.cursor < 0 || v.cursor >= len(v.sel) {
		return data.Window{}, false
	}
	ref := v.sel[v.cursor]
	return v.report.Engines[ref.engine].Windows[ref.idx], true
}

func (v budgetView) Update(msg tea.Msg) (view, tea.Cmd) {
	switch msg := msg.(type) {
	case snapshotMsg:
		v.load(msg.budget)
		return v, nil

	case tea.KeyMsg:
		if v.detail {
			switch msg.String() {
			case "esc", "enter":
				v.detail = false
			}
			return v, nil
		}
		switch msg.String() {
		case "j", "down":
			v.cursor = clamp(v.cursor+1, 0, len(v.sel)-1)
		case "k", "up":
			v.cursor = clamp(v.cursor-1, 0, len(v.sel)-1)
		case "g":
			v.cursor = 0
		case "G":
			v.cursor = len(v.sel) - 1
		case "enter":
			if _, ok := v.curWindow(); ok {
				v.detail = true
			}
		}
	}
	return v, nil
}

func (v budgetView) Keys() []key.Binding {
	return []key.Binding{
		key.NewBinding(key.WithKeys("j", "k"), key.WithHelp("j/k", "move")),
		key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "verdict")),
	}
}

func (v budgetView) Selection() data.Selection {
	// No data.Selection variant exists yet for an engine/window (only
	// SettingRow/Worker/Run) — nothing to bind to here until one is added.
	return nil
}

func (v budgetView) Capturing() bool {
	return false
}

func (v budgetView) View(w, h int) string {
	if !v.loaded {
		return strings.Join(normalizeFrame(loadingLine(srcBudget, w), h, w), "\n")
	}
	if v.err != nil {
		lines := []string{truncateLine("unavailable: "+cleanText(*v.err), w)}
		return strings.Join(normalizeFrame(strings.Join(lines, "\n"), h, w), "\n")
	}
	if v.detail {
		return strings.Join(normalizeFrame(v.detailView(w), h, w), "\n")
	}
	return strings.Join(normalizeFrame(v.tableView(w), h, w), "\n")
}

func (v budgetView) tableView(w int) string {
	var lines []string
	if v.report != nil {
		age := v.now - v.report.FetchedEpoch
		fetched := "fetched " + reltime(age) + " ago"
		if age > 7200 {
			fetched = staleStyle.Render(fetched + " (stale)")
		}
		lines = append(lines, truncateLine(fetched, w))
	}
	for _, warn := range v.warnings {
		lines = append(lines, truncateLine(warnStyle.Render("warning: "+cleanText(warn)), w))
	}

	if v.report == nil {
		return strings.Join(lines, "\n")
	}
	for _, e := range budgetEngineOrder {
		lines = append(lines, v.engineLines(e, v.report.Engines[e], w)...)
	}
	if c := v.report.AnthropicCredit; c != nil {
		lines = append(lines, truncateLine(headerStyle.Render(data.LabelAnthropicKey+" (prepaid credit)"), w),
			truncateLine(creditStyle(c).Render("  "+c.Detail()), w))
	}
	if g := v.report.GeminiBudget; g != nil {
		lines = append(lines, truncateLine(headerStyle.Render(data.LabelGemini+" (monthly budget)"), w),
			truncateLine(exhaustedStyle(g.Exhausted()).Render("  "+g.Detail()), w))
	}
	return strings.Join(lines, "\n")
}

func (v budgetView) engineLines(e string, eb *data.EngineBudget, w int) []string {
	if eb == nil {
		return []string{truncateLine(e+": unknown", w)}
	}
	heading := e + " (" + cleanText(eb.Source) + ")"
	if eb.PlanType != nil {
		heading += " [" + cleanText(*eb.PlanType) + "]"
	}
	out := []string{truncateLine(headerStyle.Render(heading), w)}
	if eb.Unlimited {
		out = append(out, truncateLine("  unlimited", w))
	} else {
		var curRef winRef
		hasCur := v.cursor >= 0 && v.cursor < len(v.sel)
		if hasCur {
			curRef = v.sel[v.cursor]
		}
		for i, win := range eb.Windows {
			selected := hasCur && curRef.engine == e && curRef.idx == i
			out = append(out, v.windowLine(e, win, selected, w))
		}
	}
	if eb.Source == "openrouter_key" {
		if target := eb.LocalTarget(); target != nil {
			out = append(out, truncateLine(
				"  spend $"+usd(f64(eb.SpendUSD))+" of $"+usd(*target)+" local target, "+
					formatNumber(f64(eb.ElapsedPct))+"% of month elapsed", w))
		} else {
			out = append(out, truncateLine("  spend $"+usd(f64(eb.SpendUSD))+" month-to-date (no local target)", w))
		}
		if keyText := eb.KeyLimitText(); keyText != "" {
			out = append(out, truncateLine("  "+keyText, w))
		}
		if eb.Projection != nil {
			out = append(out, truncateLine("  "+cleanText(*eb.Projection), w))
		}
	}

	if reason, ok := eb.LimitReachedReason(); ok {
		out = append(out, truncateLine("  limit reached: "+cleanText(reason), w))
	}
	return out
}

// windowLine lays out one window row: name, gauge, used%, pace, resets-in,
// verdict (truncated); the gauge takes what's left after the fixed columns,
// floored at 10.
func (v budgetView) windowLine(engine string, win data.Window, selected bool, w int) string {
	const nameW, usedW, paceW, resetsW = 22, 5, 4, 8
	prefix := "  "
	if selected {
		prefix = cursorStyle.Render("›") + " "
	}
	fixed := nameW + usedW + paceW + resetsW + 5 // 5 single-space gaps
	remaining := max0(w - fixed - 2)             // 2 = prefix width
	gaugeW := clamp(remaining/3, 10, max0(remaining))
	verdictW := max0(remaining - gaugeW)

	name := padRight(truncateLine(cleanText(data.WindowName(engine, win.Key)), nameW), nameW)
	pct := win.UsedPct
	if pct < 0 {
		pct = 0
	}
	pm := progress.New(progress.WithSolidFill(gaugeColor(pct)), progress.WithWidth(gaugeW), progress.WithoutPercentage())
	frac := pct / 100
	if frac > 1 {
		frac = 1
	}
	gauge := pm.ViewAs(frac)

	usedTxt := formatNumber(win.UsedPct) + "%"
	usedCell := rightAlignCell(usedTxt, usedW)

	paceTxt := pace(win.AheadPts)
	paceCell := rightAlignCell(paceTxt, paceW)

	resetsTxt := "—"
	if win.ResetsInS != nil {
		resetsTxt = reltime(*win.ResetsInS)
	}
	resetsCell := rightAlignCell(resetsTxt, resetsW)

	verdictTxt := "—"
	if win.Verdict != nil {
		verdictTxt = cleanText(*win.Verdict)
	}
	verdictCell := truncateLine(verdictTxt, verdictW)

	line := prefix + name + " " + gauge + " " + usedCell + " " + paceCell + " " + resetsCell + " " + verdictCell
	return truncateLine(line, w)
}

// rightAlignCell pads s with leading spaces to width w (truncating first if
// s alone would overflow).
func rightAlignCell(s string, w int) string {
	s = truncateLine(s, w)
	p := w - ansi.StringWidth(s)
	if p <= 0 {
		return s
	}
	return strings.Repeat(" ", p) + s
}

func (v budgetView) detailView(w int) string {
	win, ok := v.curWindow()
	if !ok {
		return ""
	}
	verdict := "—"
	if win.Verdict != nil {
		verdict = cleanText(*win.Verdict)
	}
	header := headerStyle.Render(cleanText(win.Key) + " — full verdict")
	// This is the one place the dashboard deliberately wraps instead of
	// clipping, since it is the verdict's own full-text detail; ansi.Wrap is
	// display-width-aware and hard-breaks a word longer than w — len()
	// undercounts multi-byte runes.
	wrapped := strings.Split(ansi.Wrap(verdict, max0(w), ""), "\n")
	lines := append([]string{truncateLine(header, w), ""}, wrapped...)
	lines = append(lines, "", "esc back")
	return strings.Join(lines, "\n")
}

// creditStyle paints an expired or spent credit in the danger colour.
func creditStyle(c *data.AnthropicCredit) lipgloss.Style {
	return exhaustedStyle(c.Exhausted())
}

func exhaustedStyle(exhausted bool) lipgloss.Style {
	if exhausted {
		return lipgloss.NewStyle().Foreground(lipgloss.Color(gaugeDangerColor))
	}
	return lipgloss.NewStyle()
}
