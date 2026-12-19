package ui

import (
	"math"
	"strconv"
	"strings"

	"github.com/charmbracelet/bubbles/key"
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
	enabled  map[string]bool // nil: every engine is enabled
	warnings []string
	err      *string

	sel            []winRef
	cursor         int
	detail         bool
	loaded         bool
	settingsLoaded bool
}

func newBudgetView(bv vm.BudgetView) budgetView {
	var v budgetView
	v.load(bv)
	return v
}

func (v *budgetView) load(bv vm.BudgetView) {
	v.now = bv.Now
	v.report = bv.Report
	v.enabled = bv.Enabled
	v.warnings = bv.Warnings
	v.err = bv.Error
	v.loaded = bv.Loaded
	v.settingsLoaded = bv.SettingsLoaded
	v.rebuildSel()
}

func (v *budgetView) rebuildSel() {
	v.sel = nil
	if v.report == nil {
		return
	}
	for _, e := range budgetEngineOrder {
		eb := v.report.Engine(e)
		if !v.engineOn(e) || eb == nil || eb.Unlimited {
			// disabled engines' rows are read-only (their box is tagged "off
			// here") and unlimited ones render no window rows, so none of their
			// windows are selectable
			continue
		}
		for i := range eb.Windows {
			v.sel = append(v.sel, winRef{engine: e, idx: i})
		}
	}
	v.cursor = clamp(v.cursor, 0, len(v.sel)-1)
}

func (v budgetView) engineOn(e string) bool {
	return v.enabled == nil || v.enabled[engines.Canonical(e)]
}

func (v budgetView) curWindow() (data.Window, bool) {
	if v.cursor < 0 || v.cursor >= len(v.sel) {
		return data.Window{}, false
	}
	ref := v.sel[v.cursor]
	eb := v.report.Engine(ref.engine)
	if eb == nil {
		return data.Window{}, false
	}
	return eb.Windows[ref.idx], true
}

func (v budgetView) Update(msg tea.Msg) (view, tea.Cmd) {
	switch msg := msg.(type) {
	case snapshotMsg:
		v.load(msg.budget)
		return v, nil

	case tea.MouseMsg:
		if d := wheelDelta(msg); d != 0 && !v.detail {
			v.cursor = clamp(v.cursor+d, 0, len(v.sel)-1)
		}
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

func (v budgetView) enter(data.Selection) (view, tea.Cmd) { return v, tea.EnableMouseCellMotion }

func (v budgetView) leave() (view, tea.Cmd) { return v, tea.DisableMouse }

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
	if !v.settingsLoaded {
		return strings.Join(normalizeFrame(loadingLine(srcSettings, w), h, w), "\n")
	}
	if v.err != nil {
		lines := []string{truncateLine("unavailable: "+cleanText(*v.err), w)}
		return strings.Join(normalizeFrame(strings.Join(lines, "\n"), h, w), "\n")
	}
	if v.detail {
		return strings.Join(normalizeFrame(v.detailView(w), h, w), "\n")
	}
	return strings.Join(normalizeFrame(v.tableView(w, h), h, w), "\n")
}

// budgetCols holds the single shared column widths for the budget table header
// and every window/credit row so columns never shear across widths.
type budgetCols struct {
	showBar bool
	nameW   int
	barW    int
	usedW   int
	paceW   int
	// compactPace swaps the worded pace ("40 ahead") for a signed number
	// ("+40") once the row no longer fits at full width.
	compactPace bool
	resetsW     int
	gap         int
}

func budgetLayout(w int) budgetCols {
	const (
		prefixW = 2
		usedW   = 6
		paceW   = 10
		resetsW = 7
	)
	cols := budgetCols{
		nameW:   18,
		usedW:   usedW,
		paceW:   paceW,
		resetsW: resetsW,
		gap:     2,
	}
	fixedWithBar := prefixW + cols.nameW + usedW + paceW + resetsW + 4*cols.gap
	if w-fixedWithBar >= 10 {
		cols.showBar = true
		cols.barW = clamp(w-fixedWithBar, 10, 32)
		return cols
	}
	fixedNoBar := prefixW + cols.nameW + usedW + paceW + resetsW + 3*cols.gap
	if w < fixedNoBar {
		cols.gap = 1
		cols.compactPace = true
		cols.paceW = 5
		fixedNoName := prefixW + usedW + cols.paceW + resetsW + 3*cols.gap
		cols.nameW = max(6, w-fixedNoName)
	}
	return cols
}

type budgetState int

const (
	stateOK budgetState = iota
	stateAhead
	stateDanger
)

// windowState is the report's state when it carries one, and otherwise
// derives it for a report that predates the field.
func windowState(win data.Window, limitReached bool) budgetState {
	if win.State != nil {
		switch *win.State {
		case "danger":
			return stateDanger
		case "ahead":
			return stateAhead
		}
		return stateOK
	}
	if limitReached || win.UsedPct >= 95 {
		return stateDanger
	}
	if win.UsedPct >= 85 || (win.AheadPts != nil && *win.AheadPts > 0) {
		return stateAhead
	}
	return stateOK
}

// elapsedOf is where the even-burn tick sits, as percent of the window: the
// report's elapsed_pct, or for a report that predates it, used less the points
// ahead of pace. The fallback subtracts from the uncapped used percent, so a
// window over 100% (e.g. 115% used, +90 ahead) still places the tick at 25%.
func elapsedOf(win data.Window) *float64 {
	if win.ElapsedPct != nil {
		return win.ElapsedPct
	}
	if win.AheadPts == nil {
		return nil
	}
	e := clampFloat(win.UsedPct-float64(*win.AheadPts), 0, 100)
	return &e
}

func budgetStateColor(s budgetState) lipgloss.Color {
	switch s {
	case stateDanger:
		return lipgloss.Color(gaugeDangerColor)
	case stateAhead:
		return lipgloss.Color(gaugeWarningColor)
	default:
		return lipgloss.Color(gaugeNormalColor)
	}
}

func clampFloat(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// renderBudgetBar draws a horizontal usage gauge with an optional elapsed-time
// pace tick (┿ over fill, ┼ over the empty track: the tick crosses the line
// instead of cutting it, so used and expected read as one bar). Contiguous
// runs of identical glyph/style are batched into one Render call to keep ANSI
// output compact.
func renderBudgetBar(usedPct float64, elapsed *float64, width int, state budgetState) string {
	if width <= 0 {
		return ""
	}
	pct := clampFloat(usedPct, 0, 100)
	filled := int(math.Round(pct / 100 * float64(width)))
	if usedPct > 0 && filled == 0 {
		filled = 1
	}
	filled = clamp(filled, 0, width)

	hasTick := elapsed != nil && width >= 3
	tick := -1
	if hasTick {
		tick = clamp(int(math.Round(*elapsed/100*float64(width-1))), 0, width-1)
	}

	type segKind uint8
	const (
		segNone segKind = 255
		segTick segKind = iota
		segFill
		segEmpty
	)

	var out strings.Builder
	var run strings.Builder
	curKind := segNone
	flush := func() {
		if run.Len() == 0 {
			return
		}
		var st lipgloss.Style
		switch curKind {
		case segTick:
			st = fg(colText).Bold(true)
		case segFill:
			st = fg(budgetStateColor(state))
		case segEmpty:
			st = fg(colBorderOff)
		}
		out.WriteString(st.Render(run.String()))
		run.Reset()
	}

	for i := 0; i < width; i++ {
		var k segKind
		var g rune
		switch {
		case hasTick && i == tick:
			k, g = segTick, '┼'
			if i < filled {
				g = '┿'
			}
		case i < filled:
			k, g = segFill, '━'
		default:
			k, g = segEmpty, '─'
		}
		if k != curKind {
			flush()
			curKind = k
		}
		run.WriteRune(g)
	}
	flush()
	return out.String()
}

func joinBudgetRow(prefix, nameCell, barCell, usedCell, paceCell, resetsCell string, cols budgetCols) string {
	sep := strings.Repeat(" ", cols.gap)
	parts := make([]string, 0, 5)
	parts = append(parts, nameCell)
	if cols.showBar {
		parts = append(parts, barCell)
	}
	parts = append(parts, usedCell, paceCell, resetsCell)
	return prefix + strings.Join(parts, sep)
}

func budgetColHeader(cols budgetCols, w int) string {
	nameCell := padRight(truncateLine("WINDOW", cols.nameW), cols.nameW)
	barCell := ""
	if cols.showBar {
		head := "USAGE"
		for _, cand := range []string{"USAGE  ┿/┼ even pace", "USAGE ┿/┼=pace", "USAGE ┿/┼"} {
			if cols.barW >= ansi.StringWidth(cand) {
				head = cand
				break
			}
		}
		barCell = padRight(truncateLine(head, cols.barW), cols.barW)
	}
	usedCell := rightAlignCell("USED", cols.usedW)
	paceHead := "VS PACE"
	if cols.compactPace {
		paceHead = "PACE"
	}
	paceCell := rightAlignCell(paceHead, cols.paceW)
	resetsCell := rightAlignCell("RESETS", cols.resetsW)
	return truncateLine(fg(colDim).Render(joinBudgetRow("  ", nameCell, barCell, usedCell, paceCell, resetsCell, cols)), w)
}

func wrapStyledLines(firstPrefix, contPrefix, text string, w int, textStyle lipgloss.Style) []string {
	prefixW := max(ansi.StringWidth(firstPrefix), ansi.StringWidth(contPrefix))
	wrapW := max(1, w-prefixW)
	wrapped := strings.Split(ansi.Wrap(text, wrapW, ""), "\n")
	out := make([]string, 0, len(wrapped))
	for i, line := range wrapped {
		pfx := contPrefix
		if i == 0 {
			pfx = firstPrefix
		}
		out = append(out, truncateLine(pfx+textStyle.Render(line), w))
	}
	return out
}

func (v budgetView) tableView(w, h int) string {
	var pinned []string
	if v.report != nil {
		age := v.now - v.report.FetchedEpoch
		fetched := "updated " + reltime(age) + " ago"
		var fetchedSpan string
		if age > 7200 {
			fetchedSpan = staleStyle.Render(fetched + " (stale)")
		} else {
			fetchedSpan = fg(colDim).Render(fetched)
		}
		pinned = append(pinned, truncateLine(fetchedSpan, w))
	}
	for _, warn := range v.warnings {
		pinned = append(pinned, wrapStyledLines("", "", "warning: "+cleanText(warn), w, warnStyle)...)
	}
	if v.report == nil {
		return strings.Join(pinned, "\n")
	}

	cols := budgetLayout(max0(w - boxChrome(w)))
	// The header sits inside the box interior: border + pad.
	pinned = append(pinned, truncateLine(strings.Repeat(" ", boxChrome(w)/2)+budgetColHeader(cols, max0(w-boxChrome(w))), w))

	var body []string
	cursorLine := -1
	var catalog []string
	piOn := v.engineOn("pi")
	// Both budgets are pi-billed (engines.pi.anthropic / .gemini): they live in
	// pi's box and hidden when pi is off.
	var piExtra []string
	iw := max0(w - boxChrome(w))
	if piOn {
		for _, d := range v.directBudgets(cols, iw) {
			piExtra = append(piExtra, d.lines()...)
		}
	}
	// Enabled engines first so disabled readings can't push them out of a short
	// frame; engines with no reading at all are bare rules at the end.
	var order, rules []string
	for _, on := range []bool{true, false} {
		for _, e := range budgetEngineOrder {
			if v.engineOn(e) != on {
				continue
			}
			if !on && v.report.Engine(e) == nil {
				rules = append(rules, e)
				continue
			}
			order = append(order, e)
		}
	}
	boxStart, boxEnd, enabledEnd := -1, -1, 0
	for _, e := range order {
		eb := v.report.Engine(e)
		var extra []string
		if e == "pi" {
			extra = piExtra
		}
		lines, cur := v.engineLines(e, eb, cols, extra, w)
		if cur >= 0 && cursorLine < 0 {
			cursorLine = len(body) + cur
			boxStart, boxEnd = len(body), len(body)+len(lines)
		}
		body = append(body, lines...)
		if v.engineOn(e) && (eb != nil || len(extra) > 0) {
			enabledEnd = len(body)
		}
		// With no window to open, the detail view can't show pi's catalog.
		if e == "pi" && piOn && (eb == nil || len(eb.Windows) == 0 || eb.Unlimited) {
			catalog = piPriceLines(v.report.PiPrices, w)
		}
	}
	for _, e := range rules {
		body = append(body, groupRule(engineLabel(e)+"  "+fg(colDim).Render("no reading"), w))
	}

	// Last, so a short frame clips the catalog before any budget alert.
	body = append(body, catalog...)

	bodyH := max0(h - len(pinned))
	if len(body) > bodyH {
		if cursorLine < 0 {
			cursorLine = 0
		}
		var off int
		if len(v.sel) > 0 && v.cursor == len(v.sel)-1 {
			// Pin to the end of the last enabled box with content (trailing
			// pi-billed alerts; engines with no reading don't count). The cursor
			// box always counts toward enabledEnd, so capping at cursorLine keeps
			// the cursor row visible. The box title stays visible only while the
			// pinned alerts fit with it, otherwise the alerts beat the title.
			off = min(max0(enabledEnd-bodyH), cursorLine)
		} else {
			off = windowOffset(cursorLine, len(body), bodyH)
			// Keep the selected engine's whole box, title included, in view when it fits.
			if boxStart >= 0 && boxEnd-boxStart <= bodyH {
				off = clamp(off, boxEnd-bodyH, boxStart)
			}
		}
		body = body[off:min(len(body), off+bodyH)]
	}
	return strings.Join(append(pinned, body...), "\n")
}

// groupRule renders heading inside a dim full-width rule: "── heading ───…".
// The heading is truncated, with no trailing run, when it alone fills w.
func groupRule(heading string, w int) string {
	rule := fg(colDim)
	lead := rule.Render("── ")
	head := truncateLine(heading, max0(w-ansi.StringWidth(lead)))
	used := ansi.StringWidth(lead) + ansi.StringWidth(head)
	if used+2 > w {
		return truncateLine(lead+head, w)
	}
	return lead + head + " " + rule.Render(strings.Repeat("─", w-used-1))
}

// engineLines is one engine's box: cols are laid out for the box interior and
// extra rows (pi-billed budgets) end it. The cursor offset counts the top edge.
func (v budgetView) engineLines(e string, eb *data.EngineBudget, cols budgetCols, extra []string, w int) ([]string, int) {
	iw := max0(w - boxChrome(w))
	title := headerStyle.Render(engineLabel(e))
	// Appended last so a truncated title drops it before the badges.
	offHere := ""
	if !v.engineOn(e) {
		offHere = "  " + fg(colDim).Render("off here")
	}
	if eb == nil {
		title += "  " + fg(colDim).Render("no budget data") + offHere
		return boxGroup(title, extra, w), -1
	}
	if eb.Source == "openrouter_key" {
		title += "  " + fg(colDim).Render("openrouter")
	}
	if eb.PlanType != nil {
		if pt := cleanText(*eb.PlanType); pt != "" {
			title += "  " + fg(colPurple).Render("["+pt+"]")
		}
	}
	if eb.CreditsCover != nil && *eb.CreditsCover {
		title += "  " + fg(colDim).Render("[credits cover]")
	}
	reason, limited := eb.LimitReachedReason()
	if limited {
		title += "  " + fg(budgetStateColor(stateDanger)).Bold(true).Render("LIMIT REACHED")
	}
	title += offHere
	var out []string

	cursorLine := -1
	if eb.Unlimited {
		out = append(out, truncateLine(fg(colDim).Render("  unlimited"), iw))
	} else {
		var curRef winRef
		hasCur := v.cursor >= 0 && v.cursor < len(v.sel)
		if hasCur {
			curRef = v.sel[v.cursor]
		}
		for i, win := range eb.Windows {
			selected := hasCur && curRef.engine == e && curRef.idx == i
			if selected {
				cursorLine = len(out) + 1
			}
			out = append(out, v.windowLine(e, win, selected, limited, cols, iw))
			// Advice shows only when there is something to do; the full text
			// stays in the detail view.
			if st := windowState(win, limited); st != stateOK {
				if advice := windowAdvice(win); advice != "" {
					out = append(out, wrapStyledLines("    → ", "      ", advice, iw, fg(budgetStateColor(st)))...)
				}
			}
		}
	}

	if eb.Source == "openrouter_key" {
		out = append(out, openRouterLines(eb, iw)...)
	}
	if limited {
		if r := cleanText(reason); r != "" {
			out = append(out, wrapStyledLines("    ", "    ", "limit reached: "+r, iw, fg(budgetStateColor(stateDanger)))...)
		}
	}
	return boxGroup(title, append(out, extra...), w), cursorLine
}

// boxChrome is the width the box border and padding take from w: a box needs
// room for a border and a pad on each side plus a usable interior.
func boxChrome(w int) int {
	if w < minBoxW {
		return 0
	}
	return boxChromeW
}

const (
	// boxChromeW is border + pad on both sides.
	boxChromeW = 4
	// minBoxW leaves the OpenRouter key prefix plus 8 value cells inside.
	minBoxW = boxChromeW + 4 + orKeyW + 8
	// boxTitleInset is the cells the top edge spends around the title: "╭─ "
	// and a trailing " ╮" plus the one dash that always follows the title.
	boxTitleInset = boxChromeW + 2
)

// boxGroup draws inner inside a rounded border of outer width w with title
// notched into the top edge; every line is exactly w wide. Narrower than
// minBoxW it degrades to a groupRule over the unframed rows.
func boxGroup(title string, inner []string, w int) []string {
	if w < minBoxW {
		return append([]string{groupRule(title, w)}, inner...)
	}
	edge := fg(colBorderOff)
	iw := w - boxChromeW
	head := truncateLine(title, w-boxTitleInset)
	fill := max0(w - boxTitleInset + 1 - ansi.StringWidth(head))
	out := make([]string, 0, len(inner)+2)
	out = append(out, edge.Render("╭─ ")+head+edge.Render(" "+strings.Repeat("─", fill)+"╮"))
	side := edge.Render("│")
	for _, l := range inner {
		l = padRight(truncateLine(l, iw), iw)
		out = append(out, side+" "+l+" "+side)
	}
	return append(out, edge.Render("╰"+strings.Repeat("─", w-2)+"╯"))
}

// advicePhrases rewrites refresh-budget's lever wording, which is written for
// the dispatcher, into plain words for a human reading the tab.
var advicePhrases = strings.NewReplacer(
	"real budget: ", "",
	"binding window; ", "",
	"prefer a cheaper burn class or rotate engines", "use cheaper models or another engine",
	"burn class", "model tier",
)

func plainAdvice(verdict string) string {
	return strings.TrimSpace(advicePhrases.Replace(verdict))
}

// windowAdvice is the report's plain advice when it carries one, and otherwise
// rewrites the verdict for a report that predates the field.
func windowAdvice(win data.Window) string {
	if win.Advice != nil {
		return cleanText(*win.Advice)
	}
	if win.Verdict == nil {
		return ""
	}
	return plainAdvice(cleanText(*win.Verdict))
}

const orKeyW = 10

func orPrefixes(key string) (first, cont string, width int) {
	first = "    " + fg(colDim).Render(padRight(key, orKeyW))
	width = ansi.StringWidth(first)
	cont = strings.Repeat(" ", width)
	return first, cont, width
}

func openRouterLines(eb *data.EngineBudget, w int) []string {
	kv := func(key, val string, valStyle lipgloss.Style) []string {
		keyPfx, contPfx, _ := orPrefixes(key)
		return wrapStyledLines(keyPfx, contPfx, val, w, valStyle)
	}
	var out []string
	if target := eb.LocalTarget(); target != nil {
		spend := "$" + usd(f64(eb.SpendUSD)) + " / $" + usd(*target) + " target (" + formatNumber(f64(eb.ElapsedPct)) + "% elapsed)"
		out = append(out, kv("spend", spend, lipgloss.NewStyle())...)
	} else {
		spend := "$" + usd(f64(eb.SpendUSD)) + " MTD (no local target)"
		out = append(out, kv("spend", spend, lipgloss.NewStyle())...)
	}
	if eb.KeyLimitUSD != nil {
		var kl string
		if eb.KeyLimitRemainingUSD != nil {
			kl = "$" + usd(max(*eb.KeyLimitRemainingUSD, 0)) + " left of $" + formatNumber(*eb.KeyLimitUSD)
		} else {
			kl = "$" + formatNumber(*eb.KeyLimitUSD)
		}
		out = append(out, kv("key limit", kl, lipgloss.NewStyle())...)
	}
	if eb.ProjectedMonthEndUSD != nil {
		if overTarget(eb) {
			out = append(out, openRouterOverTargetLines(*eb.ProjectedMonthEndUSD, f64(eb.TargetUSD), w)...)
		} else {
			out = append(out, kv("projected", "$"+usd(*eb.ProjectedMonthEndUSD)+" at month end", lipgloss.NewStyle())...)
		}
	} else if eb.Projection != nil {
		if proj := cleanText(*eb.Projection); proj != "" {
			out = append(out, kv("projected", proj, lipgloss.NewStyle())...)
		}
	}
	return out
}

// overTarget is the report's over_target flag, or for a report that predates
// it, the projection compared against the local monthly target.
func overTarget(eb *data.EngineBudget) bool {
	if eb.OverTarget != nil {
		return *eb.OverTarget
	}
	target := eb.LocalTarget()
	return target != nil && eb.ProjectedMonthEndUSD != nil && *eb.ProjectedMonthEndUSD > *target
}

// openRouterOverTargetLines is the projected month-end spend flagged once as
// over the target the spend line above already states.
func openRouterOverTargetLines(projected, target float64, w int) []string {
	keyPfx, contPfx, _ := orPrefixes("projected")
	plain := "$" + usd(projected) + " at month end — over target"
	styled := "$" + usd(projected) + " at month end — " + fg(budgetStateColor(stateAhead)).Bold(true).Render("over target")
	if ansi.StringWidth(keyPfx+styled) > w {
		return wrapStyledLines(keyPfx, contPfx, plain, w, fg(budgetStateColor(stateAhead)))
	}
	return []string{truncateLine(keyPfx+styled, w)}
}

// windowName fits a window's label into w cells by shortening the pool, never
// the cadence suffix that tells two rows of one pool apart.
func windowName(win data.Window, w int) string {
	full := cleanText(data.WindowDisplayName(win))
	if ansi.StringWidth(full) <= w || win.Pool == nil || *win.Pool == "" {
		return truncateLine(full, w)
	}
	key := cleanText(win.Key)
	room := w - 1 - ansi.StringWidth(key)
	if room < 2 {
		return truncateLine(full, w)
	}
	pool := cleanText(strings.TrimSuffix(full, " "+key))
	return truncateLine(pool, room) + " " + key
}

func formatUsedPct(pct float64) string {
	if pct > 100 {
		return "over"
	}
	return formatNumber(pct) + "%"
}

func (v budgetView) windowLine(engine string, win data.Window, selected, limited bool, cols budgetCols, w int) string {
	st := windowState(win, limited)
	prefix := "  "
	if selected {
		prefix = cursorStyle.Render("›") + " "
	}
	name := padRight(windowName(win, cols.nameW), cols.nameW)
	var bar string
	if cols.showBar {
		bar = renderBudgetBar(win.UsedPct, elapsedOf(win), cols.barW, st)
	}

	usedStyle := fg(budgetStateColor(st))
	if st == stateDanger {
		usedStyle = usedStyle.Bold(true)
	}
	usedCell := usedStyle.Render(rightAlignCell(formatUsedPct(win.UsedPct), cols.usedW))

	paceStyle := fg(colDim)
	switch {
	case win.AheadPts == nil:
	case *win.AheadPts > 0:
		paceStyle = fg(budgetStateColor(st))
	default:
		paceStyle = fg(budgetStateColor(stateOK))
	}
	paceCell := paceStyle.Render(rightAlignCell(paceText(win.AheadPts, cols.compactPace), cols.paceW))

	resetsTxt := "—"
	if win.ResetsInS != nil {
		resetsTxt = reltime(*win.ResetsInS)
	}
	resetsCell := fg(colDim).Render(rightAlignCell(resetsTxt, cols.resetsW))

	return truncateLine(joinBudgetRow(prefix, name, bar, usedCell, paceCell, resetsCell, cols), w)
}

// directBudget is a pi-billed spend budget: a title, then its rows.
type directBudget struct {
	title string
	rows  []string
}

// lines is the budget as a sub-section of another box.
func (d directBudget) lines() []string {
	return append([]string{d.title}, d.rows...)
}

func (v budgetView) directBudgets(cols budgetCols, w int) []directBudget {
	var out []directBudget
	if c := v.report.AnthropicCredit; c != nil {
		out = append(out, anthropicCreditLines(c, cols, w))
	}
	if g := v.report.GeminiBudget; g != nil {
		out = append(out, geminiBudgetLines(g, cols, w))
	}
	return out
}

func directBudgetLines(label, subtitle, rowName string, badge string, usedPct, spent, budget, remaining float64, exhausted bool, resetsTxt string, cols budgetCols, w int) directBudget {
	heading := headerStyle.Render(label) + "  " + fg(colDim).Render(subtitle)
	if badge != "" {
		heading += "  " + fg(budgetStateColor(stateDanger)).Bold(true).Render(badge)
	}
	st := windowState(data.Window{UsedPct: usedPct}, exhausted)
	name := padRight(truncateLine(rowName, cols.nameW), cols.nameW)
	var bar string
	if cols.showBar {
		bar = renderBudgetBar(usedPct, nil, cols.barW, st)
	}
	usedStyle := fg(budgetStateColor(st))
	if st == stateDanger {
		usedStyle = usedStyle.Bold(true)
	}
	usedCell := usedStyle.Render(rightAlignCell(formatUsedPct(usedPct), cols.usedW))
	paceCell := fg(colDim).Render(rightAlignCell("—", cols.paceW))
	resetsCell := fg(colDim).Render(rightAlignCell(resetsTxt, cols.resetsW))

	row := truncateLine(joinBudgetRow("  ", name, bar, usedCell, paceCell, resetsCell, cols), w)
	detail := "spent $" + usd(spent) + " / $" + usd(budget) + " budget · $" + usd(max(remaining, 0)) + " left"
	detailStyle := fg(colDim)
	if exhausted {
		detailStyle = fg(budgetStateColor(stateDanger))
	}
	return directBudget{heading, append([]string{row}, wrapStyledLines("    ", "    ", detail, w, detailStyle)...)}
}

func anthropicCreditLines(c *data.AnthropicCredit, cols budgetCols, w int) directBudget {
	if c.Exhausted() {
		state := "exhausted"
		if c.Expired {
			state = "expired"
		}
		return directBudget{headerStyle.Render(data.LabelAnthropicKey), wrapStyledLines("    ", "    ",
			state+" · $"+usd(max(c.RemainingUSD, 0))+" of $"+usd(c.BalanceUSD)+" left", w, fg(colDim))}
	}
	var badge string
	resetsTxt := "—"
	if c.Expired {
		badge = "EXPIRED"
		resetsTxt = "expired"
	}
	return directBudgetLines(data.LabelAnthropicKey, "prepaid credit", "credit", badge,
		c.UsedPct, c.SpentUSD, c.BalanceUSD, c.RemainingUSD, c.Exhausted(), resetsTxt, cols, w)
}

func geminiBudgetLines(g *data.GeminiBudget, cols budgetCols, w int) directBudget {
	var badge string
	if g.Exhausted() {
		badge = "EXHAUSTED"
	}
	return directBudgetLines(data.LabelGemini, "monthly budget", "budget", badge,
		g.UsedPct, g.SpentUSD, g.TargetUSD, g.RemainingUSD, g.Exhausted(), "—", cols, w)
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
	ref := v.sel[v.cursor]
	verdict := "—"
	if win.Verdict != nil {
		verdict = cleanText(*win.Verdict)
	}
	header := headerStyle.Render(engineLabel(ref.engine) + " " + cleanText(data.WindowDisplayName(win)))
	// This is the one place the dashboard deliberately wraps instead of
	// clipping, since it is the verdict's own full-text detail; ansi.Wrap is
	// display-width-aware and hard-breaks a word longer than w — len()
	// undercounts multi-byte runes.
	wrapped := strings.Split(ansi.Wrap(verdict, max0(w), ""), "\n")
	lines := append([]string{truncateLine(header, w), ""}, wrapped...)
	if ref.engine == "pi" && len(v.report.PiPrices) > 0 {
		if prices := piPriceLines(v.report.PiPrices, w); len(prices) > 0 {
			lines = append(lines, "")
			lines = append(lines, prices...)
		}
	}
	lines = append(lines, "", "ahead = faster than time passes", "esc back")
	return strings.Join(lines, "\n")
}

const (
	priceIndent  = 4
	priceProvW   = 12
	priceNumW    = 7
	priceModelMn = 10
)

// priceNum is a $/M price in at most three decimals, "—" when unknown.
func priceNum(f *float64) string {
	if f == nil {
		return "—"
	}
	s := strconv.FormatFloat(*f, 'f', 3, 64)
	s = strings.TrimRight(s, "0")
	if i := strings.IndexByte(s, '.'); len(s)-i-1 < 2 {
		s += strings.Repeat("0", 2-(len(s)-i-1))
	}
	return s
}

// piPriceLines is the pi catalog price table shown in a pi window's detail
// view. Models without any price and an all-empty provider column are dropped.
func piPriceLines(prices []data.PiPrice, w int) []string {
	var shown []data.PiPrice
	hasProv := false
	for _, p := range prices {
		if p.In == nil && p.Out == nil && p.CacheRead == nil {
			continue
		}
		shown = append(shown, p)
		hasProv = hasProv || cleanText(p.Provider) != ""
	}
	if len(shown) == 0 {
		return nil
	}
	provW := 0
	if hasProv {
		provW = priceProvW
	}
	labels := make([]string, len(shown))
	contentW := ansi.StringWidth("MODEL")
	hasDefault := false
	for i, p := range shown {
		labels[i] = strings.TrimPrefix(cleanText(p.ID), "openrouter/")
		if len(p.DefaultFor) > 0 {
			labels[i] += " *"
			hasDefault = true
		}
		contentW = max(contentW, ansi.StringWidth(labels[i]))
	}
	gaps := 3
	if hasProv {
		gaps = 4
	}
	modelW := max(priceModelMn, min(contentW, w-priceIndent-provW-3*priceNumW-gaps*colGap))
	for i, p := range shown {
		if len(p.DefaultFor) > 0 {
			labels[i] = truncateLine(strings.TrimSuffix(labels[i], " *"), modelW-2) + " *"
		}
	}
	row := func(model, prov, in, out, cache string) string {
		r := strings.Repeat(" ", priceIndent) + padCell(truncateLine(model, modelW), modelW, true) + strings.Repeat(" ", colGap)
		if hasProv {
			r += padCell(truncateLine(prov, provW), provW, true) + strings.Repeat(" ", colGap)
		}
		return r + padCell(in, priceNumW, false) + strings.Repeat(" ", colGap) +
			padCell(out, priceNumW, false) + strings.Repeat(" ", colGap) +
			padCell(cache, priceNumW, false)
	}
	out := []string{
		truncateLine(fg(colDim).Render("prices ($/M tokens)"), w),
		truncateLine(fg(colDim).Render(row("MODEL", "PROVIDER", "IN/M", "OUT/M", "CACHE/M")), w),
	}
	for i, p := range shown {
		prov := cleanText(p.Provider)
		if prov == "" {
			prov = "—"
		}
		out = append(out, truncateLine(row(labels[i], prov, priceNum(p.In), priceNum(p.Out), priceNum(p.CacheRead)), w))
	}
	if hasDefault {
		out = append(out, truncateLine(fg(colDim).Render("* tier default"), w))
	}
	return out
}
