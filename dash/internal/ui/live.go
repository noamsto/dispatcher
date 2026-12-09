package ui

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/noamsto/dispatcher/buswatch"
	"github.com/noamsto/dispatcher/dash/internal/data"
	"github.com/noamsto/dispatcher/dash/internal/engines"
	vm "github.com/noamsto/dispatcher/dash/internal/view"
)

// liveDeps bundles the live view's live-refresh seams. eventsPath and
// watcher are resolved/started once by ui.Run (not here — see buswatch
// and ui.go): eventsPath "" disables the enter-to-drill-in Cmd, watcher nil
// disables the bus-change reload (liveOffNote explains why).
type liveDeps struct {
	eventsPath  string
	watcher     buswatch.Watcher
	liveOffNote string

	// fleetWatcher polls every known repo's bus, relay cursors and peer
	// files; the root refreshes the Fleet tab on its events.
	fleetWatcher buswatch.Watcher
}

const debounceDelay = 300 * time.Millisecond

// rosterMsg tags the message types the live view's background
// watcher/ticker loop produces, so the root model can route them straight
// to the live view (see model.go) even while another tab is active —
// the watcher and the age ticker must keep running out of sight.
type rosterMsg interface{ isRosterMsg() }

type tickMsg struct{}
type busChangedMsg struct{}
type debounceFireMsg struct{ at time.Time }
type recentEventsMsg struct {
	events []data.Event
	err    string
}

func (tickMsg) isRosterMsg()         {}
func (busChangedMsg) isRosterMsg()   {}
func (debounceFireMsg) isRosterMsg() {}
func (recentEventsMsg) isRosterMsg() {}

func tickCmd() tea.Cmd {
	return tea.Tick(time.Second, func(time.Time) tea.Msg { return tickMsg{} })
}

// waitForBusChange is the standard waitForActivity pattern: block on the
// watcher's channel, re-arming happens by the caller issuing this Cmd again
// in response to the busChangedMsg it produces. A closed channel (watcher
// shutting down) ends the loop with no message, never a panic.
func waitForBusChange(w buswatch.Watcher) tea.Cmd {
	return func() tea.Msg {
		if _, ok := <-w.Events(); !ok {
			return nil
		}
		return busChangedMsg{}
	}
}

func debounceCmd(at time.Time) tea.Cmd {
	return tea.Tick(debounceDelay, func(time.Time) tea.Msg { return debounceFireMsg{at: at} })
}

func requestRosterCmd() tea.Cmd {
	return func() tea.Msg { return requestRosterMsg{} }
}

// rowKey identifies a worker across reloads and re-sorts.
func rowKey(w vm.WorkerRow) string {
	return w.Crew + "\x00" + w.Branch + "\x00" + strOf(w.Session)
}

// liveMode is what owns the keyboard: the table, the reply prompt or the
// nudge confirm.
type liveMode int

const (
	modeNormal liveMode = iota
	modeReply
	modeConfirmNudge
	modeConfirmTakeover
)

type liveView struct {
	actionUI

	deps liveDeps
	now  func() time.Time

	roster vm.RosterView
	budget vm.BudgetView

	rows         []vm.WorkerRow // the flat, cursor-navigable list; holds are informational only
	showReaped   bool
	hiddenReaped int
	cursor       int
	selKey       string // rowKey of the cursor row; the cursor follows it across reloads

	lastChange time.Time

	detail        bool
	detailLoading bool
	detailEvents  []data.Event
	detailErr     string
	detailCursor  int // index into detailEvents — RecentEvents is oldest-first, so this starts at the last (newest) event
}

func newLiveView(roster vm.RosterView, budget vm.BudgetView, deps liveDeps, now func() time.Time) liveView {
	v := liveView{deps: deps, now: now}
	v.load(roster, budget)
	return v
}

func (v *liveView) load(roster vm.RosterView, budget vm.BudgetView) {
	v.roster = roster
	v.budget = budget
	v.setRoster()
}

// stateRank orders worker states by how much they need an operator.
func stateRank(state string) int {
	switch state {
	case "blocked":
		return 0
	case "answered":
		return 1
	case "failed":
		return 1
	case "working":
		return 2
	case "pr_open":
		return 3
	case "idle":
		return 4
	case "done":
		return 5
	case "reaped":
		return 7
	}
	return 6
}

// setRoster rebuilds the sorted worker list (state rank, then age
// descending), leaving reaped workers out unless showReaped, and puts the cursor back on the worker it was on, falling back
// to the same index, clamped, when that worker vanished.
func (v *liveView) setRoster() {
	var rows []vm.WorkerRow
	hidden := 0
	for _, c := range v.roster.Crews {
		if c.WorkersError != nil {
			continue
		}
		for _, w := range c.Workers {
			if w.State == "reaped" && !v.showReaped {
				hidden++
				continue
			}
			rows = append(rows, w)
		}
	}
	v.hiddenReaped = hidden
	now := v.now()
	sort.SliceStable(rows, func(i, j int) bool {
		if ri, rj := stateRank(rows[i].State), stateRank(rows[j].State); ri != rj {
			return ri < rj
		}
		return workerAge(rows[i], now) > workerAge(rows[j], now)
	})
	v.rows = rows

	cursor := clamp(v.cursor, 0, len(rows)-1)
	for i, row := range rows {
		if rowKey(row) == v.selKey {
			cursor = i
			break
		}
	}
	v.moveTo(cursor)
}

// moveTo clamps i into the row list and records the worker under it.
func (v *liveView) moveTo(i int) {
	v.cursor = clamp(i, 0, len(v.rows)-1)
	v.selKey = ""
	if v.cursor < len(v.rows) {
		v.selKey = rowKey(v.rows[v.cursor])
	}
}

// workerAge is always recomputed from the worker's ts against the passed-in
// now — never read from a stale age_s snapshot field — so the 1s tick can
// animate it without a collect. age_s is only the fallback for a worker
// with no ts.
func workerAge(w vm.WorkerRow, now time.Time) int64 {
	var tsMs float64
	switch {
	case w.TS != nil:
		tsMs = float64(*w.TS)
	case w.AgeS != nil:
		return max(0, *w.AgeS)
	}
	return max(0, now.Unix()-int64(math.Floor(tsMs/1000)))
}

// Init starts the age ticker and, when a watcher was started (ui.Run
// resolved the bus log path successfully), the bus-change wait loop. Called
// by the root model's Init (model.go), which type-asserts views[0].
func (v liveView) Init() tea.Cmd {
	cmds := []tea.Cmd{tickCmd()}
	if v.deps.watcher != nil {
		cmds = append(cmds, waitForBusChange(v.deps.watcher))
	}
	return tea.Batch(cmds...)
}

func (v liveView) Update(msg tea.Msg) (view, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		v.width = msg.Width
		v.fit()
		return v, nil

	case snapshotMsg:
		v.load(msg.roster, msg.budget)
		return v, nil

	case tickMsg:
		return v, tickCmd()

	case busChangedMsg:
		v.lastChange = v.now()
		var cmds []tea.Cmd
		if v.deps.watcher != nil {
			cmds = append(cmds, waitForBusChange(v.deps.watcher))
		}
		cmds = append(cmds, debounceCmd(v.lastChange))
		return v, tea.Batch(cmds...)

	case debounceFireMsg:
		if !msg.at.Equal(v.lastChange) {
			return v, nil // superseded by a newer change
		}
		return v, requestRosterCmd()

	case recentEventsMsg:
		v.detailLoading = false
		v.detailEvents = msg.events
		v.detailErr = msg.err
		// RecentEvents is oldest-first; start scrolled to the newest event
		// rather than the oldest — a user drilling in wants to land on what
		// just happened, not what happened first.
		v.detailCursor = max0(len(msg.events) - 1)
		return v, nil

	case tea.MouseMsg:
		if d := wheelDelta(msg); d != 0 && !v.detail {
			v.moveTo(v.cursor + d)
		}
		return v, nil

	case tea.KeyMsg:
		if v.detail {
			return v.handleDetailKey(msg)
		}
		if cmd, ok := v.actionUI.handleKey(msg); ok {
			return v, cmd
		}
		return v.handleKey(msg)
	}
	return v, nil
}

func (v liveView) enter(data.Selection) (view, tea.Cmd) { return v, tea.EnableMouseCellMotion }

func (v liveView) leave() (view, tea.Cmd) { return v, tea.DisableMouse }

func (v liveView) handleKey(msg tea.KeyMsg) (view, tea.Cmd) {
	switch msg.String() {
	case "j", "down":
		v.moveTo(v.cursor + 1)
	case "k", "up":
		v.moveTo(v.cursor - 1)
	case "g":
		v.moveTo(0)
	case "G":
		v.moveTo(len(v.rows) - 1)
	case "t":
		return v.startAction(actJump)
	case "T":
		return v.startAction(actTakeover)
	case "o":
		return v.startAction(actOpenPR)
	case "m":
		return v.startAction(actReply)
	case "n":
		return v.startAction(actNudge)
	case "a":
		v.showReaped = !v.showReaped
		v.setRoster()
	case "enter":
		if v.cursor >= len(v.rows) || v.deps.eventsPath == "" {
			return v, nil
		}
		v.detail = true
		v.detailLoading = true
		v.detailEvents = nil
		v.detailErr = ""
		branch := v.rows[v.cursor].Branch
		path := v.deps.eventsPath
		return v, func() tea.Msg {
			events, err := data.RecentEvents(path, branch, 20)
			m := recentEventsMsg{events: events}
			if err != nil {
				m.err = err.Error()
			}
			return m
		}
	}
	return v, nil
}

func (v liveView) handleDetailKey(msg tea.KeyMsg) (view, tea.Cmd) {
	switch msg.String() {
	case "esc":
		v.detail = false
	case "j", "down":
		v.detailCursor = clamp(v.detailCursor+1, 0, len(v.detailEvents)-1)
	case "k", "up":
		v.detailCursor = clamp(v.detailCursor-1, 0, len(v.detailEvents)-1)
	case "g":
		v.detailCursor = 0
	case "G":
		v.detailCursor = max0(len(v.detailEvents) - 1)
	}
	return v, nil
}

func (v liveView) Keys() []key.Binding {
	reapedHelp := "show reaped"
	if v.showReaped {
		reapedHelp = "hide reaped"
	}
	if v.detail {
		return []key.Binding{
			key.NewBinding(key.WithKeys("j", "k"), key.WithHelp("j/k", "scroll")),
			key.NewBinding(key.WithKeys("g", "G"), key.WithHelp("g/G", "top/bottom")),
			key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "back")),
		}
	}
	if keys := v.promptKeys(); keys != nil {
		return keys
	}
	return []key.Binding{
		key.NewBinding(key.WithKeys("j", "k"), key.WithHelp("j/k", "move")),
		key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "events")),
		key.NewBinding(key.WithKeys("t"), key.WithHelp("t", "jump")),
		key.NewBinding(key.WithKeys("o"), key.WithHelp("o", "open PR")),
		key.NewBinding(key.WithKeys("m"), key.WithHelp("m", "reply")),
		key.NewBinding(key.WithKeys("n"), key.WithHelp("n", "nudge")),
		key.NewBinding(key.WithKeys("T"), key.WithHelp("T", "take over")),
		key.NewBinding(key.WithKeys("a"), key.WithHelp("a", reapedHelp)),
	}
}

func (v liveView) Selection() data.Selection {
	if v.cursor >= len(v.rows) {
		return nil
	}
	return workerFromRow(v.rows[v.cursor])
}

// startAction runs the key's action on the selected worker.
func (v liveView) startAction(a action) (view, tea.Cmd) {
	sel, have := v.Selection().(data.Worker)
	cmd := v.start(a, sel, have)
	return v, cmd
}

// Capturing is true while the reply prompt or nudge confirm owns the keys.
func (v liveView) Capturing() bool { return v.mode != modeNormal }

func (v liveView) View(w, h int) string {
	if v.detail {
		return strings.Join(normalizeFrame(v.detailView(w, h), h, w), "\n")
	}
	return strings.Join(normalizeFrame(v.tableView(w, h), h, w), "\n")
}

// selectedPaneH is the rule plus four selected-worker lines: where it
// lives, its PR, and two lines of detail.
const selectedPaneH = 5

// minBodyH is the fewest table lines (rows and holds) worth giving up the
// selected-worker pane for.
const minBodyH = 2

// tableView composes the Live frame top to bottom: budget strip, attention
// line, crew error lines, the worker table (header fixed, rows and hold
// lines windowed around the cursor) and the selected-worker pane pinned to
// the bottom. Every line is built to at most w cells; the chrome is never
// scrolled.
func (v liveView) tableView(w, h int) string {
	var top []string
	if v.deps.watcher == nil && v.deps.liveOffNote != "" {
		top = append(top, truncateLine(warnStyle.Render(v.deps.liveOffNote), w))
	}
	top = append(top, v.budgetLines(w)...)

	roster := v.roster
	switch {
	case !roster.Loaded:
		top = append(top, loadingLine(srcRoster, w))
		return strings.Join(top, "\n")
	case roster.Error != nil:
		top = append(top, truncateLine("roster unavailable: "+cleanText(*roster.Error), w))
		return strings.Join(top, "\n")
	case len(roster.Crews) == 0:
		top = append(top, v.foreignLines(w)...)
		top = append(top, truncateLine("no active crew", w))
		return strings.Join(top, "\n")
	}

	top = append(top, v.attentionLines(w)...)

	var body []string
	cursorLine := 0
	if len(v.rows) == 0 {
		body = append(body, truncateLine("no workers", w))
	} else {
		var header string
		header, body, cursorLine = v.workerLines(w)
		top = append(top, header)
	}
	for _, c := range roster.Crews {
		for _, hd := range c.Holds {
			body = append(body, truncateLine("  "+holdLine(hd), w))
		}
		for _, q := range c.Queued {
			body = append(body, truncateLine("  "+queuedLine(q), w))
		}
	}

	// An open prompt or confirm renders on the pane, so it outranks the body.
	needBody := minBodyH
	if v.mode != modeNormal {
		needBody = 0
	}
	paneH := 0
	if len(v.rows) > 0 && h-len(top)-selectedPaneH >= needBody {
		paneH = selectedPaneH
	}
	bodyH := max0(h - len(top) - paneH)
	offset := windowOffset(cursorLine, len(body), bodyH)
	end := min(offset+bodyH, len(body))

	out := append(top, body[offset:end]...)
	if paneH > 0 {
		for len(out) < h-paneH {
			out = append(out, "")
		}
		out = append(out, v.selectedPane(w)...)
	}
	return strings.Join(out, "\n")
}

// attentionLines is the "N blocked · M holds · K reaped hidden" summary plus one line per
// crew-level failure, so a failing crew is never silently dropped.
func (v liveView) attentionLines(w int) []string {
	blocked := 0
	for _, r := range v.rows {
		if r.State == "blocked" {
			blocked++
		}
	}
	holds, queued := 0, 0
	for _, c := range v.roster.Crews {
		holds += len(c.Holds)
		queued += len(c.Queued)
	}
	var parts []string
	if blocked > 0 {
		parts = append(parts, fmt.Sprintf("%d blocked", blocked))
	}
	if holds > 0 {
		noun := "holds"
		if holds == 1 {
			noun = "hold"
		}
		parts = append(parts, fmt.Sprintf("%d %s", holds, noun))
	}
	if queued > 0 {
		parts = append(parts, fmt.Sprintf("%d queued", queued))
	}
	if v.hiddenReaped > 0 {
		parts = append(parts, fmt.Sprintf("%d reaped hidden", v.hiddenReaped))
	}
	var out []string
	if len(parts) > 0 {
		out = append(out, attentionStyle.Render(truncateLine(strings.Join(parts, " · "), w)))
	}
	for _, c := range v.roster.Crews {
		id := cleanText(c.ID)
		if c.WorkersError != nil {
			out = append(out, truncateLine(warnStyle.Render("crew "+id+": workers unavailable: "+cleanText(*c.WorkersError)), w))
		}
		if c.HoldsError != nil {
			out = append(out, truncateLine(warnStyle.Render("crew "+id+": holds unavailable: "+cleanText(*c.HoldsError)), w))
		}
		if c.QueuedError != nil {
			out = append(out, truncateLine(warnStyle.Render("crew "+id+": queued unavailable: "+cleanText(*c.QueuedError)), w))
		}
	}
	return append(out, v.foreignLines(w)...)
}

// foreignLines is the one-line warning for a failed foreign-crew lookup.
func (v liveView) foreignLines(w int) []string {
	if v.roster.ForeignError == nil {
		return nil
	}
	return []string{truncateLine(warnStyle.Render(cleanText(*v.roster.ForeignError)), w)}
}

// selectedPane is the rule plus four lines about the selected worker: where
// it lives (or the open reply prompt / nudge confirm), its full PR URL, and
// its detail text wrapped to the remaining two lines — the place truncated
// table cells are readable in full.
func (v liveView) selectedPane(w int) []string {
	out := []string{ruleStyle.Render(strings.Repeat("─", w))}
	sel, _ := v.Selection().(data.Worker)
	row := v.rows[v.cursor]

	branch, session := cleanText(sel.Branch), cleanText(sel.Session)
	if branch == "" {
		branch = "—"
	}
	where := branch + " · " + session
	if sel.Host != "" {
		where += " · host " + cleanText(sel.Host)
	}
	pr := "—"
	if sel.PRURL != "" {
		pr = cleanText(sel.PRURL)
	}
	out = append(out, truncateLine(v.prompt(where), w), truncateLine("PR "+pr, w))

	detail := strOf(row.Detail)
	room := selectedPaneH - len(out)
	var wrapped []string
	if d := cleanText(detail); d != "" && w > 0 {
		wrapped = strings.Split(ansi.Wrap(d, w, ""), "\n")
	}
	if len(wrapped) > room {
		wrapped = wrapped[:room]
		wrapped[room-1] = ansi.Truncate(wrapped[room-1], max0(w-1), "") + "…"
	}
	out = append(out, wrapped...)
	for len(out) < selectedPaneH {
		out = append(out, "")
	}
	return out
}

// budgetLines is the strip of one segment per engine (its highest-used
// window), at most two lines.
func (v liveView) budgetLines(w int) []string {
	b := v.budget
	switch {
	case !b.Loaded:
		return []string{loadingLine(srcBudget, w)}
	case b.Error != nil:
		return []string{truncateLine("budget unavailable: "+cleanText(*b.Error), w)}
	case b.Report == nil:
		return []string{truncateLine("budget unavailable", w)}
	}
	names := make([]string, 0, len(b.Report.Engines))
	for name := range b.Report.Engines {
		names = append(names, name)
	}
	sort.Strings(names)
	segs := make([]budgetSeg, 0, len(names))
	for _, name := range names {
		segs = append(segs, engineSegment(name, b.Report.Engines[name]))
	}
	if c := b.Report.AnthropicCredit; c != nil && !c.Exhausted() {
		segs = append(segs, budgetSeg{text: fmt.Sprintf("%s %s", data.LabelAnthropicKey, livePctText(c.UsedPct)), color: gaugeColor(creditPct(c))})
	}
	if g := b.Report.GeminiBudget; g != nil {
		segs = append(segs, budgetSeg{text: fmt.Sprintf("%s %s", data.LabelGemini, livePctText(g.UsedPct)), color: gaugeColor(geminiPct(g))})
	}
	return flowSegments(segs, w, 2)
}

func livePctText(pct float64) string {
	if pct > 100 {
		return "over"
	}
	return fmt.Sprintf("%.0f%%", pct)
}

// budgetSeg is one engine's strip segment; color is "" for the unstyled
// (no data) case.
type budgetSeg struct{ text, color string }

func engineSegment(name string, e *data.EngineBudget) budgetSeg {
	lead := ""
	if icon := engines.Icon(name); icon != "" {
		lead = icon + " "
	}
	name = cleanText(engines.DisplayName(name))
	if e == nil || len(e.Windows) == 0 {
		return budgetSeg{text: lead + name + " ?"}
	}
	top := e.Windows[0]
	for _, win := range e.Windows[1:] {
		if win.UsedPct > top.UsedPct {
			top = win
		}
	}
	text := fmt.Sprintf("%s%s %s", lead, cleanText(data.WindowDisplayLabel(name, top)), livePctText(top.UsedPct))
	pct := top.UsedPct
	if _, limited := e.LimitReachedReason(); limited {
		text += " LIMIT"
		pct = max(pct, 100)
	}
	return budgetSeg{text: text, color: gaugeColor(pct)}
}

// flowSegments lays segs onto at most maxLines lines of width w, joined by
// colGap spaces; what does not fit on the last line is ellipsized. The
// colour is applied to each already-fitted segment text.
func flowSegments(segs []budgetSeg, w, maxLines int) []string {
	render := func(s budgetSeg, text string) string {
		if s.color == "" {
			return text
		}
		return lipgloss.NewStyle().Foreground(lipgloss.Color(s.color)).Render(text)
	}
	var lines []string
	var cur strings.Builder
	curW := 0
	for _, s := range segs {
		gap := 0
		if curW > 0 {
			gap = colGap
		}
		segW := ansi.StringWidth(s.text)
		if curW+gap+segW > w {
			if curW > 0 && len(lines)+1 < maxLines {
				lines = append(lines, cur.String())
				cur.Reset()
				curW, gap = 0, 0
			} else if curW > 0 {
				if room := w - curW - gap; room > 0 {
					cur.WriteString(strings.Repeat(" ", gap) + render(s, truncateLine(s.text+"…", room)))
				}
				break
			}
		}
		text := truncateLine(s.text, w)
		cur.WriteString(strings.Repeat(" ", gap) + render(s, text))
		curW += gap + ansi.StringWidth(text)
	}
	if curW > 0 {
		lines = append(lines, cur.String())
	}
	return lines
}

// Worker table columns. Widths are computed per frame from the content
// within each column's [min, max]; one flex column absorbs the remainder.
type colID int

const (
	colCrew colID = iota
	colName
	colState
	colAge
	colTier
	colPR
	colDetail
	numCols
)

type col struct {
	id       colID
	title    string
	min, max int
	flex     bool
}

const (
	livePrefixW = 2 // cursor marker and its space
	colGap      = 2
	unbounded   = 1 << 20
	detailMinW  = 120 // narrowest frame that gets the detail column
)

// liveColumns lists the columns shown at frame width w: crew only when more
// than one crew is alive; tier/engine/model flexes below detailMinW, where
// the detail column does not exist; at or above it detail flexes instead.
func liveColumns(w int, multiCrew bool) []col {
	var cols []col
	if multiCrew {
		cols = append(cols, col{id: colCrew, title: "crew", min: 4, max: 12})
	}
	tierMax := 30
	if w >= detailMinW {
		tierMax = 56
	}
	cols = append(cols,
		col{id: colName, title: "name", min: 6, max: 14},
		col{id: colState, title: "state", min: 7, max: 9},
		col{id: colAge, title: "age", min: 3, max: 6},
		col{id: colTier, title: "tier/engine/model", min: 10, max: tierMax, flex: w < detailMinW},
		col{id: colPR, title: "pr", min: 3, max: 8},
	)
	if w >= detailMinW {
		cols = append(cols, col{id: colDetail, title: "detail", min: 10, max: unbounded, flex: true})
	}
	return cols
}

// layoutColumns picks the kept columns and their widths so a row fits in w.
// When the minimums cannot fit it drops detail, then crew, then pr; the
// caller truncates the composed row as the last resort.
func layoutColumns(cols []col, rows [][numCols]string, w int) ([]col, []int) {
	drop := []colID{colDetail, colCrew, colPR}
	for {
		widths := fitColumns(cols, rows, w)
		if tableWidth(widths) <= w {
			return cols, widths
		}
		dropped := false
		for len(drop) > 0 && !dropped {
			id := drop[0]
			drop = drop[1:]
			if i := slices.IndexFunc(cols, func(c col) bool { return c.id == id }); i >= 0 {
				cols = slices.Delete(slices.Clone(cols), i, i+1)
				dropped = true
			}
		}
		if !dropped {
			return cols, widths
		}
	}
}

func tableWidth(widths []int) int {
	if len(widths) == 0 {
		return livePrefixW
	}
	total := livePrefixW + colGap*(len(widths)-1)
	for _, wd := range widths {
		total += wd
	}
	return total
}

// fitColumns gives each column clamp(content, min, max), lets the flex
// column take what the others leave (never below its min), and if that is
// still too wide shrinks the non-flex columns toward their mins right to
// left.
func fitColumns(cols []col, rows [][numCols]string, w int) []int {
	widths := make([]int, len(cols))
	fixed, flex := 0, -1
	for i, c := range cols {
		content := ansi.StringWidth(c.title)
		for _, r := range rows {
			content = max(content, ansi.StringWidth(r[c.id]))
		}
		widths[i] = clamp(content, c.min, c.max)
		if c.flex {
			flex = i
		} else {
			fixed += widths[i]
		}
	}
	budget := w - livePrefixW - colGap*max0(len(cols)-1)
	if flex >= 0 {
		widths[flex] = clamp(min(budget-fixed, widths[flex]), cols[flex].min, cols[flex].max)
	}
	over := -budget
	for _, wd := range widths {
		over += wd
	}
	for i := len(cols) - 1; i >= 0 && over > 0; i-- {
		if cols[i].flex {
			continue
		}
		cut := min(over, widths[i]-cols[i].min)
		widths[i] -= cut
		over -= cut
	}
	return widths
}

// liveCells are one worker's plain (cleaned, unstyled) cell texts by column.
func liveCells(w vm.WorkerRow, now time.Time) [numCols]string {
	or := func(s string) string {
		if s != "" {
			return cleanText(s)
		}
		return "—"
	}
	name := or(strOf(w.Name))
	if w.Name == nil {
		name = or(w.Branch)
	}
	var c [numCols]string
	c[colCrew] = cleanText(w.Crew)
	c[colName] = name
	c[colState] = or(w.State)
	c[colAge] = reltime(workerAge(w, now))
	engine := or(strOf(w.Engine))
	if strOf(w.Engine) != "" {
		engine = engineLabel(engine)
	}
	c[colTier] = or(strOf(w.Tier)) + "/" + engine + "/" + or(strOf(w.Model))
	c[colPR] = prCell(or(strOf(w.PRURL)))
	c[colDetail] = or(strOf(w.Detail))
	return c
}

var prURLRe = regexp.MustCompile(`^https?://[^/\s]+/[^/\s]+/[^/\s]+/pull/(\d+)(?:[/?#]\S*)?$`)

// prCell shows a PR URL as #<n>; a value that does not parse stays raw (the
// column truncates it).
func prCell(url string) string {
	if m := prURLRe.FindStringSubmatch(url); m != nil {
		return "#" + m[1]
	}
	return url
}

// workerLines is the table header, one line per worker, and the index (into
// the worker lines) of the cursor's line.
func (v liveView) workerLines(w int) (header string, lines []string, cursorLine int) {
	now := v.now()
	cells := make([][numCols]string, len(v.rows))
	base := make([]string, len(v.rows))   // tier cell before its pi spend suffix
	suffix := make([]string, len(v.rows)) // pi spend suffix; "" = none
	for i, r := range v.rows {
		cells[i] = liveCells(r, now)
		if v.budget.Report == nil {
			continue
		}
		spend, ok := v.budget.Report.PiWorkers[data.PiWorkerKey{Crew: r.Crew, Branch: r.Branch}]
		if txt := piSpendText(spend); ok && txt != "" {
			base[i], suffix[i] = cells[i][colTier], txt
			cells[i][colTier] += " · " + txt
		}
	}
	cols, widths := layoutColumns(liveColumns(w, len(v.roster.Crews) > 1), cells, w)

	compose := func(prefix string, text func(c col) string) string {
		var b strings.Builder
		b.WriteString(prefix)
		for i, c := range cols {
			cell := text(c)
			if i < len(cols)-1 {
				cell = padCell(cell, widths[i], true) + strings.Repeat(" ", colGap)
			}
			b.WriteString(cell)
		}
		return truncateLine(b.String(), w)
	}
	blank := strings.Repeat(" ", livePrefixW)
	header = headerStyle.Render(compose(blank, func(c col) string {
		return truncateLine(c.title, widthOf(cols, widths, c.id))
	}))
	for i, r := range v.rows {
		prefix := blank
		if i == v.cursor {
			prefix = padCell(cursorStyle.Render("›"), livePrefixW, true)
			cursorLine = i
		}
		lines = append(lines, compose(prefix, func(c col) string {
			wd := widthOf(cols, widths, c.id)
			if c.id == colTier && suffix[i] != "" {
				// The suffix gives way before the base is clipped.
				bw := ansi.StringWidth(base[i])
				if wd < bw+ansi.StringWidth(" · ")+1 {
					return truncateLine(base[i], wd)
				}
				return base[i] + fg(colDim).Render(truncateLine(" · "+suffix[i], wd-bw))
			}
			cell := truncateLine(cells[i][c.id], wd)
			if c.id == colName {
				return tmuxColorStyle(r).Render(cell)
			}
			return cell
		}))
	}
	return header, lines, cursorLine
}

// piSpendText is a pi worker's "<provider> · $<cost>" cell suffix, either part
// alone when the other is missing.
func piSpendText(s data.PiWorkerSpend) string {
	var parts []string
	if p := cleanText(s.Provider); p != "" {
		parts = append(parts, p)
	}
	if s.CostUSD != nil {
		if *s.CostUSD < 1 {
			parts = append(parts, fmt.Sprintf("$%.3f", *s.CostUSD))
		} else {
			parts = append(parts, fmt.Sprintf("$%.2f", *s.CostUSD))
		}
	}
	return strings.Join(parts, " · ")
}

func widthOf(cols []col, widths []int, id colID) int {
	for i, c := range cols {
		if c.id == id {
			return widths[i]
		}
	}
	return 0
}

// padCell pads s to w display cells (never trimming — callers truncate
// first if s might already exceed w); unlike padRight it works fine on an
// already-styled string since ansi.StringWidth ignores escape codes.
func padCell(s string, w int, left bool) string {
	p := w - ansi.StringWidth(s)
	if p <= 0 {
		return s
	}
	pad := strings.Repeat(" ", p)
	if left {
		return s + pad
	}
	return pad + s
}

// tmuxColorStyle renders a codename in its recorded tmux colour ("colour137"
// -> lipgloss.Color("137")); a missing or malformed field is the default
// style.
func tmuxColorStyle(w vm.WorkerRow) lipgloss.Style {
	st, _ := tmuxFg(w.Tmux)
	return st
}

// tmuxFg is the foreground style for a "colourNN" tmux colour; ok is false
// (and the style empty) when the field is missing or malformed.
func tmuxFg(tmux *string) (lipgloss.Style, bool) {
	if tmux == nil {
		return lipgloss.NewStyle(), false
	}
	n, found := strings.CutPrefix(*tmux, "colour")
	if !found {
		return lipgloss.NewStyle(), false
	}
	idx, err := strconv.Atoi(n)
	if err != nil {
		return lipgloss.NewStyle(), false
	}
	if lightActive {
		return lipgloss.NewStyle().Foreground(lipgloss.Color(darkenForLight(idx))), true
	}
	return lipgloss.NewStyle().Foreground(lipgloss.Color(n)), true
}

// codenameStyle is the bold style for a worker codename: its tmux colour, or
// fallback when the colour is missing or malformed.
func codenameStyle(tmux *string, fallback lipgloss.Style) lipgloss.Style {
	if st, ok := tmuxFg(tmux); ok {
		return st.Bold(true)
	}
	return fallback
}

func holdLine(h vm.HoldRow) string {
	var resetsAt int64
	if h.ResetAt != nil {
		resetsAt = *h.ResetAt
	}
	return "hold " + cleanText(h.ID) + ": " + engineLabel(strOf(h.Engine)) + " " + cleanText(strOf(h.Window)) +
		" until " + isoUTC(resetsAt) + " — " + cleanText(strOf(h.Title))
}

func queuedLine(q vm.QueueRow) string {
	s := "queued " + cleanText(q.ID) + ": "
	if q.Ref != nil {
		s += cleanText(*q.Ref) + " — "
	}
	s += cleanText(q.Title)
	if len(q.After) > 0 {
		after := make([]string, len(q.After))
		for i, a := range q.After {
			after[i] = cleanText(a)
		}
		s += " after " + strings.Join(after, ",")
	}
	return s
}

// detailView windows the event list to h the same way tableView windows the
// worker table: the header is never scrolled, and the body is clipped by
// windowOffset (centered on detailCursor) instead of by normalizeFrame
// silently dropping rows past h. detailCursor starts at the newest event
// (RecentEvents is oldest-first) and is moved by j/k/g/G in handleDetailKey.
func (v liveView) detailView(w, h int) string {
	header := []string{truncateLine(headerStyle.Render("recent events"), w)}
	var body []string
	switch {
	case v.detailLoading:
		body = append(body, truncateLine("loading…", w))
	case v.detailErr != "":
		body = append(body, truncateLine("unavailable: "+cleanText(v.detailErr), w))
	case len(v.detailEvents) == 0:
		body = append(body, truncateLine("no recent events", w))
	default:
		for _, ev := range v.detailEvents {
			body = append(body, truncateLine(eventLine(ev), w))
		}
	}

	bodyH := max0(h - len(header))
	total := len(body)
	offset := windowOffset(v.detailCursor, total, bodyH)
	end := offset + bodyH
	if end > total {
		end = total
	}
	out := append([]string{}, header...)
	out = append(out, body[offset:end]...)
	return strings.Join(out, "\n")
}

func eventLine(ev data.Event) string {
	var ts float64
	if v, ok := ev["ts"].(float64); ok {
		ts = v
	}
	t := time.UnixMilli(int64(ts)).UTC().Format("15:04:05")
	kind, _ := ev["kind"].(string)
	return t + "  " + cleanText(kind) + "  " + cleanText(eventDetail(ev))
}

// eventDetail renders a status event as "state: detail" (or just "state")
// and a msg event as "to <target> <body>"; any other kind (dispatch,
// resume, …) shows blank — the header still carries the timestamp/kind.
func eventDetail(ev data.Event) string {
	switch ev["kind"] {
	case "status":
		body, _ := ev["body"].(map[string]any)
		state, _ := body["state"].(string)
		if d, ok := body["detail"].(string); ok && d != "" {
			return state + ": " + d
		}
		return state
	case "msg":
		to, _ := ev["to"].(string)
		var bodyStr string
		switch b := ev["body"].(type) {
		case string:
			bodyStr = b
		case nil:
			bodyStr = ""
		default:
			bodyStr = fmt.Sprintf("%v", b)
		}
		return "to " + to + " " + bodyStr
	default:
		return ""
	}
}

// creditPct is the usage that colours a credit: full once expired or spent.
func creditPct(c *data.AnthropicCredit) float64 {
	if c.Exhausted() {
		return 100
	}
	return c.UsedPct
}

// geminiPct is the usage that colours the Gemini budget: full once spent.
func geminiPct(g *data.GeminiBudget) float64 {
	if g.Exhausted() {
		return 100
	}
	return g.UsedPct
}
