// Package ui is the interactive Bubble Tea program: a root model holding
// tabs, a help bar and the current Snapshot, and one sub-model per view.
package ui

import (
	"context"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/help"
	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/noamsto/dispatcher/buswatch"
	"github.com/noamsto/dispatcher/dash/internal/data"
	vm "github.com/noamsto/dispatcher/dash/internal/view"
)

// view is the interface every tab's sub-model satisfies. Capturing is true
// while a textinput owns keystrokes (the settings number input) — the root does
// not intercept global keys (q, digits, tab, r, ?) while it is true.
type view interface {
	Update(tea.Msg) (view, tea.Cmd)
	View(w, h int) string
	Keys() []key.Binding
	Selection() data.Selection
	Capturing() bool
}

// keyOwner is implemented by a view that sometimes wants a global key (tab,
// digits, r, ?) for itself; the root then forwards it instead of acting. It
// is never consulted for quit, `[`/`]` or `R`.
type keyOwner interface{ ownsKey(tea.KeyMsg) bool }

// tabOwner is implemented by a view that sometimes wants tab and shift+tab
// for itself; the root then forwards them instead of switching views.
type tabOwner interface{ ownsTab() bool }

// tabHooks is implemented by a view that does work while it is the active tab.
// enter gets the first view's selection, so a view can open on what the
// operator was looking at.
type tabHooks interface {
	enter(first data.Selection) (view, tea.Cmd)
	leave() (view, tea.Cmd)
}

var tabTitles = []string{"Overview", "Live", "Board", "Budget", "Runs", "Settings", "Map", "Fleet"}

// Tab indexes into Model.views and tabTitles.
const (
	overviewTab = iota
	liveTab
	boardTab
	budgetTab
	runsTab
	settingsTab
	mapTab
	fleetTab
	numTabs
)

// snapshotMsg carries the view models built from the root's current sources
// to every view's Update, not just the active one, so a tab rebuilds its
// rows/tree even while off-screen.
type snapshotMsg struct {
	in     vm.Inputs        // the view-model inputs the root assembled from snap and the bus digest
	loaded [numSources]bool // per source: Runs shows its two sources' loading separately

	roster   vm.RosterView
	budget   vm.BudgetView
	runs     vm.RunsView
	settings vm.SettingsView
	mapv     vm.MapView

	fleet   vm.FleetView
	fleetIn vm.FleetInputs // what fleet was built from, for drill-down
}

func newSnapshotMsg(in vm.Inputs, loaded [numSources]bool) snapshotMsg {
	return snapshotMsg{
		in:       in,
		loaded:   loaded,
		roster:   vm.BuildRoster(in),
		budget:   vm.BuildBudget(in),
		runs:     vm.BuildRuns(in),
		settings: vm.BuildSettings(in),
		mapv:     vm.BuildMap(in),
	}
}

// requestRosterMsg asks the root to reload the roster source (emitted by the
// live view's bus-change debounce).
type requestRosterMsg struct{}

// clearStatusMsg clears the status line it was scheduled for; a newer
// status has a later at and survives.
type clearStatusMsg struct{ at time.Time }

const statusTTL = 10 * time.Second

// fleetTickEvery is the Fleet tab's refresh cadence while it is active.
const fleetTickEvery = 10 * time.Second

// fleetCooldown is the least gap between watcher-triggered fleet loads; a
// change inside it is served by one deferred fleetSettleMsg.
const fleetCooldown = 2 * time.Second

// fleetSettleMsg ends a cooldown that swallowed a change.
type fleetSettleMsg struct{}

// fleetTickMsg refreshes the fleet source; gen ties it to one activation so a
// quick switch away and back cannot leave two tick chains running.
type fleetTickMsg struct{ gen int }

// fleetChangedMsg is a fleet watcher event: a relay cursor, peer file or bus
// of a known repo changed.
type fleetChangedMsg struct{}

// waitForFleetChange blocks on the fleet watcher like waitForBusChange; a
// closed channel ends the loop with no message.
func waitForFleetChange(w buswatch.Watcher) tea.Cmd {
	return func() tea.Msg {
		if _, ok := <-w.Events(); !ok {
			return nil
		}
		return fleetChangedMsg{}
	}
}

// Model is the root Bubble Tea model.
type Model struct {
	themePinned bool // CREW_DASH_THEME fixes the theme; theme reports are ignored
	now         func() time.Time
	ctx         context.Context
	loaders     Loaders

	snap   data.Snapshot
	digest data.BusDigest
	crew   []string
	repo   string // checkout the bus log belongs to, for the crew header
	load   [numSources]loadState
	// foreignPending is the local peers partial applied, final roster not yet.
	// rosterParts counts partials in the current flight; the live emit is first.
	foreignPending bool
	rosterParts    int

	fleetIn      vm.FleetInputs
	fleetStarted bool // the Fleet tab has been activated, so its source is live
	fleetGen     int
	fleetSettle  bool             // a fleetSettleMsg is pending
	fleetWatch   buswatch.Watcher // owned and closed by Run

	width, height int
	ready         bool

	status    string // last action outcome, shown above the help bar
	statusErr bool
	statusAt  time.Time

	active int // overviewTab at start
	views  [numTabs]view

	help help.Model
	keys KeyMap
}

// NewModel builds the root model with an empty Snapshot: every view renders
// its loading placeholder until Init's loaders land. now stamps "refreshed
// HH:MM:SS" and is injected so tests get a deterministic clock; live carries
// the Live tab's live-refresh seams (watcher, events path), already
// resolved/started by ui.Run.
func NewModel(deps Deps, now func() time.Time, live liveDeps) Model {
	ctx := deps.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	m := Model{
		now:     now,
		ctx:     ctx,
		loaders: deps.Load,
		snap: data.Snapshot{
			Now:    deps.Now,
			Roster: data.RosterSection{Crews: []data.RosterCrew{}},
		},
		crew:       deps.Crew,
		repo:       deps.Repo,
		fleetWatch: live.fleetWatcher,
		keys:       DefaultKeyMap(),
		help:       help.New(),
	}
	// Init starts only the sources the overview paints. Mark those in flight
	// here: a request before their results land must set again, not start a
	// duplicate subprocess. Retro, ratings, and settings start on tab entry.
	for _, s := range []source{srcBudget, srcRoster, srcBus} {
		m.load[s].inFlight = true
	}
	msg := m.snapshotMsg()
	lv := newLiveView(msg.roster, msg.budget, live, now)
	acts := actionDeps{ctx: ctx, runner: deps.Runner, crew: deps.Crew, inTmux: deps.InTmux}
	lv.acts = acts
	ov := newOverviewView(msg.in, now)
	ov.acts = acts
	ov.st.narrow = deps.Narrow
	fl := newFleetView(msg, now)
	fl.acts = acts
	fl.narrow = deps.Narrow
	m.views = [numTabs]view{
		overviewTab: ov,
		liveTab:     lv,
		boardTab:    newBoardView(msg.roster, now, acts),
		budgetTab:   newBudgetView(msg.budget),
		runsTab:     newRunsView(msg.runs),
		settingsTab: newSettingsView(msg.settings, settingsDeps{
			ctx: ctx, runner: deps.Runner, bin: deps.DispatchConfig,
			getenv: os.Getenv, exec: editorExec(os.Getenv),
		}),
		mapTab:   newMapView(msg.mapv, deps.Map, acts),
		fleetTab: fl,
	}
	return m
}

// editorExec is tea.ExecProcess, bracketed by theme-report toggles when the
// dash subscribes to them.
func editorExec(getenv func(string) string) func(*exec.Cmd, tea.ExecCallback) tea.Cmd {
	if !themeReportsWanted(getenv) {
		return tea.ExecProcess
	}
	return themeAwareExec(tea.ExecProcess, os.Stdout)
}

// snapshotMsg builds every view model from the current sources. The fleet
// view is built only once its source has landed.
func (m Model) snapshotMsg() snapshotMsg {
	msg := newSnapshotMsg(m.viewInputs(), m.loaded())
	if !m.load[srcFleet].loaded {
		return msg
	}
	in := m.fleetIn
	in.Snap.Budget, in.Snap.Settings = m.snap.Budget, m.snap.Settings
	in.NowMS = m.now().UnixMilli()
	msg.fleetIn = in
	msg.fleet = vm.BuildFleet(in)
	return msg
}

func (m Model) viewInputs() vm.Inputs {
	var keeps map[data.WorkerKey]string
	if m.loaders.ReapKeeps != nil {
		keeps = m.loaders.ReapKeeps()
	}
	return inputsOf(m.snap, m.digest, m.loaded(), m.now().UnixMilli(), m.crew, keeps, m.foreignPending)
}

func inputsOf(snap data.Snapshot, digest data.BusDigest, l [numSources]bool, nowMS int64, crew []string, keeps map[data.WorkerKey]string, foreignPending bool) vm.Inputs {
	return vm.Inputs{
		Snap: snap,
		Bus:  digest,
		Loaded: vm.Loaded{
			Settings: l[srcSettings], Budget: l[srcBudget],
			Retro: l[srcRetro], Ratings: l[srcRatings], Roster: l[srcRoster], Bus: l[srcBus],
			ForeignPending: foreignPending,
		},
		NowMS:     nowMS,
		Crew:      crew,
		ReapKeeps: keeps,
	}
}

func (m Model) loaded() [numSources]bool {
	var out [numSources]bool
	for i, st := range m.load {
		out[i] = st.loaded
	}
	return out
}

// request starts a load of s, or marks it to reload when the in-flight one
// lands.
func (m *Model) request(s source) tea.Cmd {
	st := &m.load[s]
	if st.inFlight {
		st.again = true
		return nil
	}
	st.inFlight = true
	if s == srcRoster {
		m.rosterParts = 0
		m.foreignPending = false
	}
	return m.loaders.cmd(m.ctx, s)
}

// requestAll refreshes the overview sources. Retro, ratings, and settings
// reload only once a tab has started them, so r on Overview does not launch
// a source the overview does not paint. Fleet reloads only after its tab
// has been opened.
func (m *Model) requestAll() tea.Cmd {
	cmds := make([]tea.Cmd, 0, numSources)
	for _, s := range []source{srcBudget, srcRoster, srcBus} {
		cmds = append(cmds, m.request(s))
	}
	if m.load[srcRetro].loaded || m.load[srcRetro].inFlight {
		cmds = append(cmds, m.request(srcRetro))
	}
	if m.load[srcRatings].loaded || m.load[srcRatings].inFlight {
		cmds = append(cmds, m.request(srcRatings))
	}
	if m.load[srcSettings].loaded || m.load[srcSettings].inFlight {
		cmds = append(cmds, m.request(srcSettings))
	}
	if m.fleetStarted {
		cmds = append(cmds, m.request(srcFleet))
	}
	return tea.Batch(cmds...)
}

// Init starts the overview loaders concurrently plus the live view's
// background watcher/ticker loop (see live.go's liveView.Init) — the
// only view with startup Cmds, so the root doesn't carry a general per-view
// Init in the shared `view` interface for the sake of one caller. Nothing
// here runs before the first View.
func (m Model) Init() tea.Cmd {
	cmds := make([]tea.Cmd, 0, 5)
	for _, s := range []source{srcBudget, srcRoster, srcBus} {
		cmds = append(cmds, m.loaders.cmd(m.ctx, s))
	}
	if lv, ok := m.views[liveTab].(liveView); ok {
		cmds = append(cmds, lv.Init())
	}
	if m.fleetWatch != nil {
		cmds = append(cmds, waitForFleetChange(m.fleetWatch))
	}
	cmds = append(cmds, tea.EnableMouseCellMotion)
	return tea.Batch(cmds...)
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	nm, cmd := m.update(msg)
	sync := nm.syncMapBox()
	return nm, tea.Batch(cmd, sync)
}

// mapBox is the body cells the Map view may use. A status line is always
// reserved so the image does not resize each time one appears.
func (m Model) mapBox() (w, h int) {
	footer := strings.Split(m.renderFooter(), "\n")
	return m.width, max0(m.height - len(m.headerLines()) - 1 - len(footer))
}

// syncMapBox tells the Map view its box while it is the active tab; the other
// tabs change the footer's height, so the box is recomputed on switching.
func (m *Model) syncMapBox() tea.Cmd {
	if m.active != mapTab || !m.ready {
		return nil
	}
	w, h := m.mapBox()
	nv, cmd := m.views[mapTab].(mapView).resize(w, h)
	m.views[mapTab] = nv
	return cmd
}

// handoffSelection is what a view being entered opens on: the worker the tab
// being left has selected (Live or Board), else Live's selection.
func (m Model) handoffSelection() data.Selection {
	if sel := m.views[m.active].Selection(); sel != nil {
		if _, ok := sel.(data.Worker); ok {
			return sel
		}
	}
	return m.views[liveTab].Selection()
}

// switchTab makes tab i active, running the leaving and entering views'
// hooks.
func (m *Model) switchTab(i int) tea.Cmd {
	if i == m.active {
		return nil
	}
	var leaveCmd, enterCmd tea.Cmd
	if h, ok := m.views[m.active].(tabHooks); ok {
		var nv view
		nv, leaveCmd = h.leave()
		m.views[m.active] = nv
	}
	first := m.handoffSelection()
	m.active = i
	sync := m.syncMapBox()
	fleetCmd := m.enterFleet()
	if h, ok := m.views[i].(tabHooks); ok {
		var nv view
		nv, enterCmd = h.enter(first)
		m.views[i] = nv
	}
	// A cmd left out of this batch is dropped: tab-enter loads have to ride
	// along with fleetCmd. Map and Overview both toggle mouse reporting, and
	// the leave must land before the enter, which a plain Batch does not
	// guarantee.
	return tea.Sequence(leaveCmd, tea.Batch(append([]tea.Cmd{sync, enterCmd, fleetCmd}, m.tabLoad(i)...)...))
}

// tabLoad starts the sources a tab paints that Init did not. Settings stays
// idle until a consumer tab is opened, and a later visit does not restart a
// load that is already running or done.
func (m *Model) tabLoad(i int) []tea.Cmd {
	switch i {
	case runsTab:
		return []tea.Cmd{m.request(srcRetro), m.request(srcRatings)}
	case settingsTab, budgetTab, fleetTab:
		st := m.load[srcSettings]
		if !st.loaded && !st.inFlight {
			return []tea.Cmd{m.request(srcSettings)}
		}
	}
	return nil
}

// enterFleet starts the Fleet source on first activation and a fresh tick
// chain on every one.
func (m *Model) enterFleet() tea.Cmd {
	if m.active != fleetTab {
		return nil
	}
	var load tea.Cmd
	if !m.fleetStarted {
		m.fleetStarted = true
		load = m.request(srcFleet)
	}
	m.fleetGen++
	return tea.Batch(load, m.fleetTick())
}

// requestFleetChange loads the fleet for a watcher change, or inside the
// cooldown (or while a load runs) defers one load to the window's end so the
// change is served, not lost, and bursts collapse into one collect.
func (m *Model) requestFleetChange() tea.Cmd {
	st := m.load[srcFleet]
	wait := fleetCooldown - m.now().Sub(st.at)
	if st.inFlight {
		wait = fleetCooldown
	}
	if wait <= 0 {
		return m.request(srcFleet)
	}
	if m.fleetSettle {
		return nil
	}
	m.fleetSettle = true
	return tea.Tick(wait, func(time.Time) tea.Msg { return fleetSettleMsg{} })
}

func (m Model) fleetTick() tea.Cmd {
	gen := m.fleetGen
	return tea.Tick(fleetTickEvery, func(time.Time) tea.Msg { return fleetTickMsg{gen: gen} })
}

func (m Model) update(msg tea.Msg) (Model, tea.Cmd) {
	if t, ok := themeReport(msg); ok {
		if !m.themePinned {
			applyPalette(t)
		}
		return m, nil
	}
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.ready = true
		// The Live, Board and Overview views keep the width for their reply prompt
		// and key handling.
		var cmds []tea.Cmd
		for _, i := range []int{liveTab, boardTab, overviewTab} {
			nv, cmd := m.views[i].Update(msg)
			m.views[i] = nv
			cmds = append(cmds, cmd)
		}
		return m, tea.Batch(cmds...)

	case sourceMsg:
		msg.apply(&m.snap)
		if msg.bus != nil {
			m.digest = *msg.bus
			if m.repo == "" {
				m.repo = m.digest.Repo
			}
		}
		if msg.fleet != nil {
			m.fleetIn = *msg.fleet
		}
		st := &m.load[msg.src]
		st.inFlight, st.loaded, st.at = false, true, m.now()
		if msg.src == srcRoster {
			m.foreignPending = false
		}
		cmds := m.broadcast()
		if st.again {
			st.again = false
			cmds = append(cmds, m.request(msg.src))
		}
		return m, tea.Batch(cmds...)

	case fleetPartialMsg:
		m.fleetIn = msg.in
		m.load[srcFleet].loaded = true
		return m, tea.Batch(append(m.broadcast(), msg.next)...)

	case rosterPartialMsg:
		m.snap.Roster = msg.sec
		m.load[srcRoster].loaded = true
		m.rosterParts++
		// The live partial still lists roster. The peers partial is the last
		// emit; foreign hosts stay pending until the final sourceMsg.
		if m.rosterParts >= 2 {
			m.foreignPending = true
		}
		return m, tea.Batch(append(m.broadcast(), msg.next)...)

	case fleetTickMsg:
		if m.active != fleetTab || msg.gen != m.fleetGen {
			return m, nil
		}
		return m, tea.Batch(m.request(srcFleet), m.fleetTick())

	case fleetChangedMsg:
		wait := waitForFleetChange(m.fleetWatch)
		if m.active != fleetTab || !m.fleetStarted {
			return m, wait
		}
		return m, tea.Batch(m.requestFleetChange(), wait)

	case fleetSettleMsg:
		m.fleetSettle = false
		if m.active != fleetTab {
			return m, nil
		}
		return m, m.request(srcFleet)

	case actionMsg:
		m.status, m.statusErr, m.statusAt = msg.text, msg.err, m.now()
		at := m.statusAt
		return m, tea.Tick(statusTTL, func(time.Time) tea.Msg { return clearStatusMsg{at: at} })

	case clearStatusMsg:
		if msg.at.Equal(m.statusAt) {
			m.status = ""
		}
		return m, nil

	case requestRosterMsg:
		return m, tea.Batch(m.request(srcRoster), m.request(srcBus))

	case rosterMsg:
		// The live view's background watcher/ticker loop must keep
		// running (and its results must land) regardless of which tab is
		// active — route straight to liveTab rather than m.active. The tick
		// also refreshes the Overview's ages.
		nv, cmd := m.views[liveTab].Update(msg)
		m.views[liveTab] = nv
		if _, ok := msg.(tickMsg); ok {
			ov, ocmd := m.views[overviewTab].Update(msg)
			m.views[overviewTab] = ov
			cmd = tea.Batch(cmd, ocmd)
		}
		return m, cmd

	case requestSettingsMsg:
		return m, m.request(srcSettings)

	case mapRenderedMsg:
		// A render lands whichever tab is active, like the roster messages.
		nv, cmd := m.views[mapTab].Update(msg)
		m.views[mapTab] = nv
		return m, cmd

	case settingsWriteMsg, editorDoneMsg, effectiveReadyMsg:
		// Write and editor results land whichever tab is active.
		nv, cmd := m.views[settingsTab].Update(msg)
		m.views[settingsTab] = nv
		return m, cmd

	case tea.MouseMsg:
		msg.Y -= len(m.headerLines())
		nv, cmd := m.views[m.active].Update(msg)
		m.views[m.active] = nv
		return m, cmd

	case tea.KeyMsg:
		return m.handleKey(msg)
	}

	nv, cmd := m.views[m.active].Update(msg)
	m.views[m.active] = nv
	return m, cmd
}

// broadcast forwards the current Snapshot to every view.
func (m *Model) broadcast() []tea.Cmd {
	msg := m.snapshotMsg()
	var cmds []tea.Cmd
	for i, v := range m.views {
		nv, cmd := v.Update(msg)
		m.views[i] = nv
		cmds = append(cmds, cmd)
	}
	return cmds
}

func (m Model) handleKey(msg tea.KeyMsg) (Model, tea.Cmd) {
	if !m.views[m.active].Capturing() {
		if key.Matches(msg, m.keys.Quit) {
			return m, tea.Quit
		}
		if cmd, handled := m.handleGlobalKey(msg); handled {
			return m, cmd
		}
	}

	nv, cmd := m.views[m.active].Update(msg)
	m.views[m.active] = nv
	return m, cmd
}

// handleGlobalKey acts on the keys every view shares unless the active view
// owns the key. `[`, `]` and `R` are never owned.
func (m *Model) handleGlobalKey(msg tea.KeyMsg) (tea.Cmd, bool) {
	switch {
	case key.Matches(msg, m.keys.PrevView):
		return m.switchTab((m.active - 1 + numTabs) % numTabs), true
	case key.Matches(msg, m.keys.NextView):
		return m.switchTab((m.active + 1) % numTabs), true
	case msg.String() == "R":
		return m.requestAll(), true
	}
	if owner, ok := m.views[m.active].(keyOwner); ok && owner.ownsKey(msg) {
		return nil, false
	}
	owner, _ := m.views[m.active].(tabOwner)
	ownsTab := owner != nil && owner.ownsTab()
	switch {
	case key.Matches(msg, m.keys.Help):
		m.help.ShowAll = !m.help.ShowAll
		return nil, true
	case key.Matches(msg, m.keys.Refresh):
		return m.requestAll(), true
	case key.Matches(msg, m.keys.Next) && !ownsTab:
		return m.switchTab((m.active + 1) % numTabs), true
	case key.Matches(msg, m.keys.Prev) && !ownsTab:
		return m.switchTab((m.active - 1 + numTabs) % numTabs), true
	}
	if i := tabIndex(msg.String()); i >= 0 {
		return m.switchTab(i), true
	}
	return nil, false
}

func (m Model) View() string {
	if !m.ready {
		return ""
	}

	footer := m.renderFooter()
	headerLines := m.headerLines()
	footerLines := strings.Split(footer, "\n")

	statusLines := m.statusLines()
	bodyH := max0(m.height - len(headerLines) - len(statusLines) - len(footerLines))
	bodyW := max0(m.width)
	body := m.views[m.active].View(bodyW, bodyH)
	bodyLines := normalizeFrame(body, bodyH, bodyW)

	all := make([]string, 0, m.height)
	all = append(all, headerLines...)
	all = append(all, bodyLines...)
	all = append(all, statusLines...)
	all = append(all, footerLines...)
	for len(all) < m.height {
		all = append(all, "")
	}
	if len(all) > m.height {
		all = all[:m.height]
	}
	return strings.Join(all, "\n")
}

// headerLines is the tab bar, plus the crew line on every single-crew tab; the
// Fleet tab spans crews and its drill-down draws its own breadcrumb.
func (m Model) headerLines() []string {
	lines := strings.Split(m.renderTabs(), "\n")
	if m.active != fleetTab {
		if h := m.crewHeader(); h != "" {
			lines = append(lines, h)
		}
	}
	return lines
}

// statusLines is the one-line action status, or nothing when unset.
func (m Model) statusLines() []string {
	if m.status == "" {
		return nil
	}
	line := truncateLine(cleanText(m.status), m.width)
	if m.statusErr {
		line = warnStyle.Render(line)
	}
	return []string{line}
}

// renderTabs marks the active tab with a leading "▸ " (and a blank "  " on
// every inactive one, so no tab's width shifts when the active one
// changes) — color alone is invisible under NO_COLOR/ASCII, where
// tabActiveStyle's bold+underline survives as no visual difference at all.
func (m Model) renderTabs() string {
	build := func(pad string, sep string) string {
		parts := make([]string, len(tabTitles))
		for i, t := range tabTitles {
			if i == m.active {
				parts[i] = tabActiveStyle.Render("▸ " + t)
				continue
			}
			parts[i] = tabInactiveStyle.Render(pad + t)
		}
		return strings.Join(parts, tabSepStyle.Render(sep))
	}
	line := build("  ", " │ ")
	if ansi.StringWidth(line) > m.width {
		line = build("", "│")
	}
	if ansi.StringWidth(line) > m.width {
		// Active tab only, with hints that [ and ] step through the rest.
		line = tabActiveStyle.Render("▸ "+tabTitles[m.active]) + tabSepStyle.Render("  [ ]")
	}
	return truncateLine(line, m.width)
}

func (m Model) overviewFilled() bool {
	return m.load[srcRoster].loaded && m.load[srcBudget].loaded && m.load[srcBus].loaded
}

// loadStatus is the footer's status text: the in-flight sources while any
// load is running, else when the latest one landed.
func (m Model) loadStatus() string {
	var inFlight []string
	var latest time.Time
	for s, st := range m.load {
		if st.inFlight && (source(s) != srcRoster || !m.foreignPending) {
			inFlight = append(inFlight, source(s).String())
		}
		if st.loaded && st.at.After(latest) {
			latest = st.at
		}
	}
	switch {
	case len(inFlight) > 0:
		return "loading " + strings.Join(inFlight, ", ") + "…"
	case latest.IsZero():
		return "loading…"
	}
	return "refreshed " + latest.Format("15:04:05")
}

func (m Model) renderFooter() string {
	status := "  " + m.loadStatus()

	// Reserve room for the status segment before letting bubbles/help
	// truncate the key list itself, so a narrow terminal drops help hints
	// before it drops the load status.
	h := m.help
	h.Width = max0(m.width - ansi.StringWidth(status))
	owner, _ := m.views[m.active].(tabOwner)
	digits, _ := m.views[m.active].(keyOwner)
	capturing := m.views[m.active].Capturing()
	keys := h.View(helpKeyMap{
		global:     m.keys,
		view:       m.views[m.active].Keys(),
		capturing:  capturing,
		ownsTab:    !capturing && owner != nil && owner.ownsTab(),
		ownsDigits: !capturing && digits != nil && digits.ownsKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}}),
	})
	// help can overshoot Width by one item; clip it so the status stays whole.
	keys = ansi.Truncate(keys, h.Width, "…")
	line := keys + statusStyle.Render(status)
	return truncateLine(line, m.width)
}

// helpKeyMap adapts the active view's flat Keys() list plus the root's global
// KeyMap into bubbles/help's key.Map interface. The view's keys come first so
// a narrow bar truncates the globals, and while the view is capturing the
// globals are omitted because they only type into its prompt.
type helpKeyMap struct {
	global     KeyMap
	view       []key.Binding
	capturing  bool
	ownsTab    bool // the view uses tab for its own selection
	ownsDigits bool // the view uses the digit keys for its own actions
}

func (k helpKeyMap) ShortHelp() []key.Binding {
	if k.capturing {
		return k.view
	}
	return append(slices.Clone(k.view), k.global.shortHelp(k.ownsTab, k.ownsDigits)...)
}

func (k helpKeyMap) FullHelp() [][]key.Binding {
	var rows [][]key.Binding
	if len(k.view) > 0 {
		rows = append(rows, k.view)
	}
	if k.capturing {
		return rows
	}
	return append(rows, k.global.fullHelp(k.ownsTab, k.ownsDigits)...)
}
