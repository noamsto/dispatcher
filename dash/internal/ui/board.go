package ui

import (
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/noamsto/dispatcher/dash/internal/data"
	vm "github.com/noamsto/dispatcher/dash/internal/view"
)

// Card geometry: boardCardW is the outer width, border and padding included;
// the content is boardCardW minus the frame.
const (
	boardCardW   = 28
	boardGap     = 1
	boardPadX    = 1
	boardContent = boardCardW - 2 - 2*boardPadX
)

const (
	grpWorking = iota
	grpBlocked
	grpPROpen
	grpDone
	numGroups
)

var groupTitles = [numGroups]string{"working", "blocked", "pr_open", "done/failed"}

// boardGroup maps a worker state to its column; a state this build does not
// know draws as working, like the SVG roster.
func boardGroup(state string) int {
	switch state {
	case "blocked":
		return grpBlocked
	case "pr_open":
		return grpPROpen
	case "done", "failed", "exited", "migrated":
		return grpDone
	}
	return grpWorking
}

func stateColor(state string) lipgloss.Color {
	switch state {
	case "failed", "exited":
		return stateFailedColor
	case "migrated":
		return colDim
	}
	switch boardGroup(state) {
	case grpBlocked:
		return stateBlockedColor
	case grpPROpen:
		return statePROpenColor
	case grpDone:
		return stateDoneColor
	}
	return stateWorkingColor
}

// cardFields is the text of one worker's card before it is cut to fit. It
// follows the SVG card (crew/internal/rosterrender/card.go cardTextOf); the
// two modules cannot share code, so board_test.go and card_test.go assert the
// same fixture against both.
type cardFields struct {
	head   string // "codename · #N"
	tmux   *string
	state  string
	title  string
	meta   string // "tier·engine·model"
	tier   string
	host   string
	detail string
}

var (
	issueRe  = regexp.MustCompile(`\A([0-9]+)(?:-|\z)`)
	foldIDRe = regexp.MustCompile(`\A(?:[A-Za-z]+-[0-9]+|[0-9]+)\z`)
)

func orQ(s string) string {
	if s == "" {
		return "?"
	}
	return s
}

// modelAlias shortens a model id to its family word or, failing that, to the
// part after the last slash.
func modelAlias(s string) string {
	if i := strings.LastIndex(s, "/"); i >= 0 {
		s = s[i+1:]
	}
	lower := strings.ToLower(s)
	for _, f := range []string{"opus", "sonnet", "haiku", "fable"} {
		if strings.Contains(lower, f) {
			return f
		}
	}
	return s
}

// oneLine is bus-sourced free text with control characters dropped and runs
// of whitespace collapsed.
func oneLine(s string) string { return strings.Join(strings.Fields(cleanText(s)), " ") }

func fieldsOf(w vm.WorkerRow) cardFields {
	branch := w.Branch
	codename, suffix, _ := strings.Cut(strOf(w.Name), "·")
	codename = oneLine(codename)
	if codename == "" {
		codename = "?"
	}
	rest := branch
	if _, r, ok := strings.Cut(rest, "/"); ok {
		rest = r
	}
	issue := ""
	if m := issueRe.FindStringSubmatch(rest); m != nil {
		issue = m[1]
	}
	if issue == "" && foldIDRe.MatchString(suffix) {
		issue = suffix
	}
	head := codename
	if issue != "" {
		head += " · "
		if strings.Trim(issue, "0123456789") == "" {
			head += "#"
		}
		head += issue
	}
	tier := oneLine(strOf(w.Tier))
	c := cardFields{
		head:   head,
		tmux:   w.Tmux,
		state:  strings.ReplaceAll(oneLine(w.State), "_", " "),
		title:  oneLine(strOf(w.Title)),
		tier:   tier,
		meta:   orQ(tier) + "·" + orQ(oneLine(strOf(w.Engine))) + "·" + orQ(oneLine(modelAlias(strOf(w.Model)))),
		detail: oneLine(strOf(w.Detail)),
	}
	if host := w.Host; host != "" {
		if c.host = oneLine(host); c.host == "" {
			c.host = "?"
		}
	}
	return c
}

// tierMarker stands in for the SVG card's border weight, which a terminal
// cannot vary.
func tierMarker(tier string) string {
	switch tier {
	case "deep":
		return "◆"
	case "trivial":
		return "·"
	}
	return "◇"
}

// wrapWords takes the words of s that fit in w cells; a first word wider than
// w is cut. It returns the line and the rest of s.
func wrapWords(s string, w int) (line, rest string) {
	words := strings.Fields(s)
	n := 0
	for n < len(words) {
		next := words[n]
		if line != "" {
			next = line + " " + words[n]
		}
		if lipgloss.Width(next) > w {
			break
		}
		line = next
		n++
	}
	if n == 0 && len(words) > 0 {
		// A first word wider than the card is cut; the words after it go on.
		return truncateLine(words[0], w), strings.Join(words[1:], " ")
	}
	return line, strings.Join(words[n:], " ")
}

// cardRows are the content rows of a card, each exactly boardContent cells.
func cardRows(c cardFields, stateSt lipgloss.Style) []string {
	pad := func(s string) string { return padRight(truncateLine(s, boardContent), boardContent) }

	state := truncateLine(c.state, boardContent/2)
	stateW := lipgloss.Width(state)
	headW := max0(boardContent - stateW - 1)
	headTxt := truncateLine(c.head, headW)
	head := codenameStyle(c.tmux, lipgloss.NewStyle()).Render(headTxt) +
		strings.Repeat(" ", max0(boardContent-stateW-lipgloss.Width(headTxt))) + stateSt.Render(state)

	t1, rest := wrapWords(c.title, boardContent)

	meta := tierMarker(c.tier) + " " + c.meta
	if c.host != "" {
		suffix := truncateLine(" @"+c.host, boardContent/2)
		room := max0(boardContent - lipgloss.Width(suffix))
		meta = truncateLine(meta, room) + suffix
	}

	return []string{
		head,
		pad(t1),
		pad(rest),
		pad(meta),
		warnStyle.Render(pad(c.detail)),
	}
}

// renderCard draws one card at exactly boardCardW cells: a rounded border in
// the state colour, or a double one when selected (visible without colour).
func renderCard(w vm.WorkerRow, selected bool) []string {
	c := fieldsOf(w)
	col := stateColor(w.State)
	border := lipgloss.RoundedBorder()
	if selected {
		border = lipgloss.DoubleBorder()
	}
	st := lipgloss.NewStyle().Border(border).BorderForeground(col).Padding(0, boardPadX)
	rows := cardRows(c, lipgloss.NewStyle().Foreground(col))
	return strings.Split(st.Render(strings.Join(rows, "\n")), "\n")
}

type boardItem struct {
	repo  string
	group int
	w     vm.WorkerRow
}

// boardView is the roster as lipgloss task cards, one column per state.
type boardView struct {
	actionUI

	roster vm.RosterView
	now    func() time.Time

	items  []boardItem // display order: group, repo, then age
	failed []string    // crews whose worker list did not load
	cursor int
	selKey string // rowKey of the selected card; it follows the worker across reloads
}

func newBoardView(roster vm.RosterView, now func() time.Time, acts actionDeps) boardView {
	v := boardView{now: now}
	v.acts = acts
	v.load(roster)
	return v
}

func (v *boardView) load(roster vm.RosterView) {
	v.roster = roster
	var items []boardItem
	v.failed = nil
	for _, c := range roster.Crews {
		if c.WorkersError != nil {
			v.failed = append(v.failed, "crew "+cleanText(c.ID)+": workers unavailable: "+cleanText(*c.WorkersError))
			continue
		}
		for _, w := range c.Workers {
			if w.State == "reaped" {
				continue
			}
			repo := strOf(w.Repo)
			if repo == "" {
				repo = c.ID
			}
			items = append(items, boardItem{repo: repo, group: boardGroup(w.State), w: w})
		}
	}
	now := v.now()
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if a.group != b.group {
			return a.group < b.group
		}
		if a.repo != b.repo {
			return a.repo < b.repo
		}
		return workerAge(a.w, now) < workerAge(b.w, now)
	})
	v.items = items

	cursor := clamp(v.cursor, 0, len(items)-1)
	for i, it := range items {
		if rowKey(it.w) == v.selKey {
			cursor = i
			break
		}
	}
	v.moveTo(cursor)
}

func (v *boardView) moveTo(i int) {
	v.cursor = clamp(i, 0, len(v.items)-1)
	v.selKey = ""
	if v.cursor < len(v.items) {
		v.selKey = rowKey(v.items[v.cursor].w)
	}
}

type column struct {
	group int
	idx   []int // indexes into items
}

func (v boardView) columns() []column {
	var cols []column
	for i, it := range v.items {
		if n := len(cols); n == 0 || cols[n-1].group != it.group {
			cols = append(cols, column{group: it.group})
		}
		c := &cols[len(cols)-1]
		c.idx = append(c.idx, i)
	}
	return cols
}

// moveColumn moves the selection to the neighbouring column, keeping its
// position in the column.
func (v *boardView) moveColumn(d int) {
	cols := v.columns()
	for ci, c := range cols {
		pos := slices.Index(c.idx, v.cursor)
		if pos < 0 {
			continue
		}
		next := ci + d
		if next < 0 || next >= len(cols) {
			return
		}
		idx := cols[next].idx
		v.moveTo(idx[min(pos, len(idx)-1)])
		return
	}
}

func (v boardView) Update(msg tea.Msg) (view, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		v.width = msg.Width
		v.fit()
	case snapshotMsg:
		v.load(msg.roster)
	case tea.MouseMsg:
		if d := wheelDelta(msg); d != 0 {
			v.moveTo(v.cursor + d)
		}
	case tea.KeyMsg:
		if cmd, ok := v.actionUI.handleKey(msg); ok {
			return v, cmd
		}
		return v.handleKey(msg)
	}
	return v, nil
}

func (v boardView) enter(data.Selection) (view, tea.Cmd) { return v, tea.EnableMouseCellMotion }

func (v boardView) leave() (view, tea.Cmd) { return v, tea.DisableMouse }

func (v boardView) handleKey(msg tea.KeyMsg) (view, tea.Cmd) {
	switch msg.String() {
	case "j", "down":
		v.moveTo(v.cursor + 1)
	case "k", "up":
		v.moveTo(v.cursor - 1)
	case "h", "left":
		v.moveColumn(-1)
	case "l", "right":
		v.moveColumn(1)
	case "g":
		v.moveTo(0)
	case "G":
		v.moveTo(len(v.items) - 1)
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
	}
	return v, nil
}

func (v boardView) startAction(a action) (view, tea.Cmd) {
	sel, have := v.Selection().(data.Worker)
	return v, v.start(a, sel, have)
}

func (v boardView) Keys() []key.Binding {
	if keys := v.promptKeys(); keys != nil {
		return keys
	}
	return []key.Binding{
		key.NewBinding(key.WithKeys("h", "j", "k", "l", "left", "down", "up", "right"), key.WithHelp("hjkl", "move")),
		key.NewBinding(key.WithKeys("t"), key.WithHelp("t", "jump")),
		key.NewBinding(key.WithKeys("o"), key.WithHelp("o", "open PR")),
		key.NewBinding(key.WithKeys("m"), key.WithHelp("m", "reply")),
		key.NewBinding(key.WithKeys("n"), key.WithHelp("n", "nudge")),
		key.NewBinding(key.WithKeys("T"), key.WithHelp("T", "take over")),
	}
}

func (v boardView) Selection() data.Selection {
	if v.cursor >= len(v.items) {
		return nil
	}
	return workerFromRow(v.items[v.cursor].w)
}

func (v boardView) Capturing() bool { return v.mode != modeNormal }

// infoLine is the selected worker's crew and branch, the one line below the
// cards.
func (v boardView) infoLine() string {
	if v.cursor >= len(v.items) {
		return ""
	}
	w := v.items[v.cursor].w
	return cleanText(w.Crew + " · " + w.Branch)
}

// groupStates is a representative state per group, for the header colour.
var groupStates = [numGroups]string{"working", "blocked", "pr_open", "done"}

// columnLines draws one group: a header, then its cards, with a dim repo line
// before each repo's run when the board spans several repos. selStart and
// selEnd bound the selected card's lines, -1 when it is not in this group.
func (v boardView) columnLines(c column, multiRepo bool) (lines []string, selStart, selEnd int) {
	selStart, selEnd = -1, -1
	title := groupTitles[c.group] + " (" + strconv.Itoa(len(c.idx)) + ")"
	hdr := lipgloss.NewStyle().Bold(true).Foreground(stateColor(groupStates[c.group])).
		Render(truncateLine(title, boardCardW))
	lines = append(lines, padRight(hdr, boardCardW))

	prev := ""
	for _, i := range c.idx {
		it := v.items[i]
		if multiRepo && it.repo != prev {
			lines = append(lines, padRight(ruleStyle.Render(truncateLine(cleanText(it.repo), boardCardW)), boardCardW))
			prev = it.repo
		}
		card := renderCard(it.w, i == v.cursor)
		if i == v.cursor {
			selStart, selEnd = len(lines), len(lines)+len(card)
		}
		lines = append(lines, card...)
	}
	return lines, selStart, selEnd
}

// View lays the columns side by side when they fit the width, else stacks
// them; either way the selected card is scrolled into view above the info
// line.
func (v boardView) View(w, h int) string {
	switch {
	case !v.roster.Loaded:
		return loadingLine(srcRoster, w)
	case v.roster.Error != nil:
		return truncateLine("roster unavailable: "+cleanText(*v.roster.Error), w)
	}

	// Crews whose workers did not load are chrome above the columns, as on
	// Live, so a failed crew never reads as an empty one.
	var top []string
	for _, f := range v.failed {
		top = append(top, truncateLine(warnStyle.Render(f), w))
	}
	// A failed foreign lookup says nothing about the local crews, so it sits
	// outside the crew-failure count and does not hide "no workers".
	var foreign []string
	if e := v.roster.ForeignError; e != nil {
		foreign = append(foreign, truncateLine(warnStyle.Render(cleanText(*e)), w))
	}
	// Keep the info/prompt line and a card line on screen.
	if limit := max(h-2-len(foreign), 1); len(top) > limit {
		more := truncateLine(warnStyle.Render("+"+strconv.Itoa(len(top)-limit+1)+" more crews: workers unavailable"), w)
		top = append(top[:limit-1], more)
	}
	switch {
	case len(v.items) == 0 && len(top) == 0:
		return strings.Join(append(foreign, truncateLine("no workers", w)), "\n")
	case len(v.items) == 0:
		return strings.Join(append(foreign, top...), "\n")
	case w < boardCardW:
		return truncateLine("terminal too narrow for the board", w)
	}

	cols := v.columns()
	multiRepo := slices.ContainsFunc(v.items, func(it boardItem) bool { return it.repo != v.items[0].repo })
	side := len(cols)*boardCardW+(len(cols)-1)*boardGap <= w

	var blocks [][]string
	selStart, selEnd, base := 0, 0, 0
	for _, c := range cols {
		lines, s, e := v.columnLines(c, multiRepo)
		blocks = append(blocks, lines)
		if s >= 0 {
			selStart, selEnd = s, e
			if !side {
				selStart, selEnd = base+s, base+e
			}
		}
		base += len(lines) + 1
	}

	var body []string
	if side {
		body = joinColumns(blocks)
	} else {
		for i, b := range blocks {
			if i > 0 {
				body = append(body, "")
			}
			body = append(body, b...)
		}
	}

	top = append(foreign, top...)
	room := max0(h - 1 - len(top))
	if len(body) > room {
		off := clamp(selEnd-room, 0, selStart)
		body = body[off:min(len(body), off+room)]
	}
	out := append(top, body...)
	out = append(out, truncateLine(v.prompt(v.infoLine()), w))
	return strings.Join(out, "\n")
}

func joinColumns(blocks [][]string) []string {
	n := 0
	for _, b := range blocks {
		n = max(n, len(b))
	}
	blank := strings.Repeat(" ", boardCardW)
	out := make([]string, n)
	for i := range out {
		parts := make([]string, len(blocks))
		for j, b := range blocks {
			parts[j] = blank
			if i < len(b) {
				parts[j] = b[i]
			}
		}
		out[i] = strings.Join(parts, strings.Repeat(" ", boardGap))
	}
	return out
}
