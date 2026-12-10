package ui

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/noamsto/dispatcher/dash/internal/data"
)

// startCmds runs cmd and every Cmd of the BatchMsgs it yields in its own
// goroutine, as the Bubble Tea runtime does, sending each leaf message to
// out.
func startCmds(cmd tea.Cmd, out chan<- tea.Msg) {
	if cmd == nil {
		return
	}
	go func() {
		msg := cmd()
		// Sequence (a tab switch) and Batch both carry child Cmds. A child
		// that is not started here never reaches the runner.
		if cmds := subCmds(msg); cmds != nil {
			for _, c := range cmds {
				startCmds(c, out)
			}
			return
		}
		if _, ok := msg.(sourceMsg); ok {
			out <- msg
		}
	}()
}

func collectLoaders(r data.Runner, cfg data.Config) Loaders {
	return Loaders{
		Settings: func(ctx context.Context) data.SettingsSection { return data.CollectSettings(ctx, r, cfg) },
		Budget:   func(ctx context.Context) data.BudgetSection { return data.CollectBudget(ctx, r, cfg) },
		Retro:    func(ctx context.Context) data.RunsSection { return data.CollectRetro(ctx, r, cfg) },
		Ratings:  func(ctx context.Context) data.RunsSection { return data.CollectRatings(ctx, r, cfg) },
		Roster:   func(ctx context.Context) data.RosterSection { return data.CollectRoster(ctx, r, cfg) },
	}
}

func switchTab(t *testing.T, m Model, tab string) Model {
	t.Helper()
	nm, _ := m.Update(keyRune(rune(tab[0])))
	return nm.(Model)
}

func callLine(c data.FakeCall) string {
	return strings.Join(append([]string{c.Name}, c.Args...), " ")
}

func callsContain(calls []data.FakeCall, sub string) bool {
	for _, c := range calls {
		if strings.Contains(callLine(c), sub) {
			return true
		}
	}
	return false
}

// gatedStartup is the runner and model for the startup contract: retro,
// ratings, and settings stay blocked, as do the overview sources.
func gatedStartup(t *testing.T) (*data.FakeRunner, Model) {
	t.Helper()
	never := make(chan struct{})
	gated := func() data.FakeResponse { return data.FakeResponse{Wait: never} }
	r := &data.FakeRunner{Responses: map[string]data.FakeResponse{
		"crew retro --report --json":     gated(),
		"crew rate --report --json":      gated(),
		"dispatch-config --show-origin":  gated(),
		"dispatch-config --layers":       gated(),
		"crew crews":                     gated(),
		"refresh-budget --report --json": gated(),
	}}
	cfg := data.Config{Crew: []string{"crew"}, DispatchConfigBin: "dispatch-config", RefreshBudget: "refresh-budget"}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	loaders := collectLoaders(r, cfg)
	loaders.Bus = func(context.Context) data.BusDigest { <-never; return data.BusDigest{} }
	// Live does not own digit keys, so key 5 reaches the Runs tab.
	m := loadingModel(Deps{Ctx: ctx, Load: loaders, Now: 1})
	return r, m
}

func TestInitSkipsRetroRatingsSettings(t *testing.T) {
	r, m := gatedStartup(t)
	results := make(chan tea.Msg, 16)
	startCmds(m.Init(), results)

	deadline := time.Now().Add(500 * time.Millisecond)
	var calls []data.FakeCall
	for {
		calls = r.CallsSnapshot()
		if callsContain(calls, "crew crews") && callsContain(calls, "refresh-budget --report --json") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("startup calls missing crews or budget within 500ms: %v", calls)
		}
		time.Sleep(5 * time.Millisecond)
	}
	for _, bad := range []string{"retro", "rate", "dispatch-config"} {
		if callsContain(calls, bad) {
			t.Fatalf("Init called %s: %v", bad, calls)
		}
	}
}

func TestRunsTabStartsRetroAndRatings(t *testing.T) {
	r, m := gatedStartup(t)
	results := make(chan tea.Msg, 16)
	startCmds(m.Init(), results)

	deadline := time.Now().Add(500 * time.Millisecond)
	var before []data.FakeCall
	stableSince := time.Now()
	settled := false
	for {
		snap := r.CallsSnapshot()
		if len(snap) == len(before) && len(snap) > 0 && time.Since(stableSince) >= 50*time.Millisecond {
			settled = true
			break
		}
		if len(snap) != len(before) {
			before = snap
			stableSince = time.Now()
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !settled {
		t.Fatalf("startup calls did not settle within 500ms: %v", before)
	}
	beforeN := len(before)

	nm, cmd := m.Update(keyRune('5'))
	if nm.(Model).active != runsTab {
		t.Fatalf("key 5 active = %d, want runs", nm.(Model).active)
	}
	startCmds(cmd, results)

	deadline = time.Now().Add(500 * time.Millisecond)
	var delta []data.FakeCall
	for {
		calls := r.CallsSnapshot()
		if len(calls) >= beforeN {
			delta = calls[beforeN:]
		}
		if callsContain(delta, "retro") && callsContain(delta, "rate") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("entering Runs did not call retro and rate: %v", delta)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// awaitCmd runs cmd until it returns or bound elapses. A batch is not expanded.
func awaitCmd(cmd tea.Cmd, bound time.Duration) (tea.Msg, bool) {
	if cmd == nil {
		return nil, false
	}
	done := make(chan tea.Msg, 1)
	go func() { done <- cmd() }()
	select {
	case msg := <-done:
		return msg, true
	case <-time.After(bound):
		return nil, false
	}
}

// expandCmds runs cmd and the commands inside any batch it returns. A command
// that is still blocked at bound is dropped; the live tick is one of those
// when bound is under a second.
func expandCmds(cmd tea.Cmd, bound time.Duration) []tea.Msg {
	msg, ok := awaitCmd(cmd, bound)
	if !ok || msg == nil {
		return nil
	}
	cmds := subCmds(msg)
	if cmds == nil {
		return []tea.Msg{msg}
	}
	type item struct{ msgs []tea.Msg }
	ch := make(chan item, len(cmds))
	for _, c := range cmds {
		go func(c tea.Cmd) { ch <- item{expandCmds(c, bound)} }(c)
	}
	var out []tea.Msg
	for range cmds {
		out = append(out, (<-ch).msgs...)
	}
	return out
}

func TestOverviewFilledWhileDeferredBlocked(t *testing.T) {
	fleetWait := make(chan struct{})
	never := make(chan struct{})
	t.Cleanup(func() {
		close(never)
		select {
		case <-fleetWait:
		default:
			close(fleetWait)
		}
	})
	gated := data.FakeResponse{Wait: never}
	const crews = "crew_id\tlast_event_s\tfirst_event_s\tworkers\tpid\talive\n" +
		"c1\t0\t0\t1\t1\tyes\n" +
		"f1\t0\t0\t2\t\t\u2014\n" +
		"d1\t0\t0\t1\t\tno\n" +
		"i1\t0\t0\t0\t\tno\n"
	const home = "crew_id\tlast_event_s\tfirst_event_s\tworkers\tpid\talive\n" +
		"c1\t0\t0\t1\t1\tyes\n"
	r := &data.FakeRunner{Responses: map[string]data.FakeResponse{
		"crew retro --report --json":            gated,
		"crew rate --report --json":             gated,
		"dispatch-config --show-origin":         gated,
		"dispatch-config --layers":              gated,
		"crew fleet status --json --max-age 60": {Wait: fleetWait},
		"refresh-budget --report --json":        {Stdout: []byte(`{}`)},
		"crew crews":                            {Stdout: []byte(crews)},
		"crew crews --home":                     {Stdout: []byte(home)},
		"crew roster --live c1":                 {Stdout: []byte(`[{"branch":"feat/local"}]`)},
		"crew roster c1 --peers":                {Stdout: []byte(`[{"branch":"feat/local"}]`)},
		"crew hold list --crew c1 --json":       {Stdout: []byte("[]")},
		"crew queue list --crew c1 --json":      {Stdout: []byte("[]")},
		"crew stream --crew c1 --status":        {Stdout: []byte(`{"state":"alive"}`)},
	}}
	cfg := data.Config{
		Crew:              []string{"crew"},
		DispatchConfigBin: "dispatch-config",
		RefreshBudget:     "refresh-budget",
		Git:               "git",
		Now:               1790000000,
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	loaders := collectLoaders(r, cfg)
	loaders.RosterStream = func(ctx context.Context, emit func(data.RosterSection)) data.RosterSection {
		return data.CollectRosterStream(ctx, r, cfg, emit)
	}
	loaders.Bus = func(context.Context) data.BusDigest { return data.BusDigest{} }
	now := func() time.Time { return time.Unix(cfg.Now, 0).UTC() }
	m := NewModel(Deps{Ctx: ctx, Load: loaders, Now: cfg.Now}, now, liveDeps{})

	// Under a second, so the live age tick stays blocked and is not applied.
	msgs := expandCmds(m.Init(), 500*time.Millisecond)
	var partial rosterPartialMsg
	for _, msg := range msgs {
		if p, ok := msg.(rosterPartialMsg); ok && p.next != nil {
			partial = p
			continue
		}
		nm, _ := m.Update(msg)
		m = nm.(Model)
	}
	if partial.next == nil {
		t.Fatal("no roster partial")
	}
	nm, _ := m.Update(partial)
	m = nm.(Model)
	if m.foreignPending {
		t.Fatal("foreign pending after the live partial")
	}

	second, ok := awaitCmd(partial.next, 2*time.Second)
	if !ok {
		t.Fatal("peers partial did not arrive while fleet status is held")
	}
	peers, ok := second.(rosterPartialMsg)
	if !ok || peers.next == nil {
		t.Fatalf("message after the live partial = %T, want a roster partial", second)
	}
	// peers.next waits on fleet status and then delivers the final section,
	// which clears foreignPending. Leave that command unrun.
	nm, _ = m.Update(peers)
	m = nm.(Model)
	if !m.foreignPending {
		t.Fatal("peers partial did not mark foreign hosts pending")
	}

	m = sized(m, 120, 40)
	if !m.overviewFilled() {
		t.Fatalf("overviewFilled = false, roster %v budget %v bus %v",
			m.load[srcRoster].loaded, m.load[srcBudget].loaded, m.load[srcBus].loaded)
	}
	view := m.View()
	for _, ban := range []string{"loading retro", "loading ratings", "loading settings", "loading roster", "loading fleet"} {
		if strings.Contains(view, ban) {
			t.Errorf("view contains %q:\n%s", ban, view)
		}
	}
	if !strings.Contains(view, "loading other hosts…") {
		t.Fatalf("view lacks loading other hosts…:\n%s", view)
	}
}

func TestFirstViewBeforeAnySourceReturns(t *testing.T) {
	never := make(chan struct{})
	gated := func() data.FakeResponse { return data.FakeResponse{Wait: never} }
	r := &data.FakeRunner{Responses: map[string]data.FakeResponse{
		"dispatch-config --show-origin":  gated(),
		"dispatch-config --layers":       gated(),
		"refresh-budget --report --json": gated(),
		"crew retro --report --json":     gated(),
		"crew rate --report --json":      gated(),
		"crew crews":                     gated(),
	}}
	cfg := data.Config{Crew: []string{"crew"}, DispatchConfigBin: "dispatch-config", RefreshBudget: "refresh-budget"}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	loaders := collectLoaders(r, cfg)
	loaders.Bus = func(context.Context) data.BusDigest { <-never; return data.BusDigest{} }
	m := sized(loadingModel(Deps{Ctx: ctx, Load: loaders, Now: 1}), 80, 24)
	results := make(chan tea.Msg, 16)
	startCmds(m.Init(), results)

	deadline := time.Now().Add(2 * time.Second)
	for {
		calls := r.CallsSnapshot()
		if callsContain(calls, "crew crews") && callsContain(calls, "refresh-budget --report --json") &&
			!callsContain(calls, "retro") && !callsContain(calls, "rate") && !callsContain(calls, "dispatch-config") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("startup snapshot = %v", calls)
		}
		time.Sleep(5 * time.Millisecond)
	}

	for tab, want := range map[string][]string{
		"2": {"loading budget…", "loading roster…"},
		"3": {"loading roster…"},
		"4": {"loading budget…"},
		"5": {"loading ratings…", "loading retro…"},
		"6": {"loading settings…"},
	} {
		frame := switchTab(t, m, tab).View()
		for _, w := range want {
			if !strings.Contains(frame, w) {
				t.Errorf("tab %s frame lacks %q:\n%s", tab, w, frame)
			}
		}
	}
	if !strings.Contains(m.View(), "loading budget, roster, bus…") {
		t.Errorf("footer does not list the in-flight sources:\n%s", m.View())
	}
	select {
	case msg := <-results:
		t.Fatalf("a source returned before the gate opened: %T", msg)
	default:
	}
}

func TestAllLoadersStartConcurrently(t *testing.T) {
	started := make(chan source, numSources)
	release := make(chan struct{})
	block := func(s source) {
		started <- s
		<-release
	}
	loaders := Loaders{
		Settings: func(context.Context) data.SettingsSection { block(srcSettings); return data.SettingsSection{} },
		Budget:   func(context.Context) data.BudgetSection { block(srcBudget); return data.BudgetSection{} },
		Retro:    func(context.Context) data.RunsSection { block(srcRetro); return data.RunsSection{} },
		Ratings:  func(context.Context) data.RunsSection { block(srcRatings); return data.RunsSection{} },
		Roster:   func(context.Context) data.RosterSection { block(srcRoster); return data.RosterSection{} },
		Bus:      func(context.Context) data.BusDigest { block(srcBus); return data.BusDigest{} },
	}
	results := make(chan tea.Msg, 16)
	startCmds(loadingModel(Deps{Load: loaders}).Init(), results)

	overview := []source{srcBudget, srcRoster, srcBus}
	seen := map[source]bool{}
	timeout := time.After(time.Second)
	for len(seen) < len(overview) {
		select {
		case s := <-started:
			seen[s] = true
		case <-timeout:
			t.Fatalf("only %d of %d overview loaders started before any was released: %v", len(seen), len(overview), seen)
		}
	}
	for _, s := range overview {
		if !seen[s] {
			t.Fatalf("overview loader %s did not start: %v", s, seen)
		}
	}
	close(release)
	for range overview {
		select {
		case <-results:
		case <-time.After(time.Second):
			t.Fatalf("loaders did not finish after release")
		}
	}
}

func TestRequestWhileInFlightSetsAgain(t *testing.T) {
	loads := map[source]int{}
	count := func(s source) { loads[s]++ }
	loaders := Loaders{
		Settings: func(context.Context) data.SettingsSection { count(srcSettings); return data.SettingsSection{} },
		Budget:   func(context.Context) data.BudgetSection { count(srcBudget); return data.BudgetSection{} },
		Retro:    func(context.Context) data.RunsSection { count(srcRetro); return data.RunsSection{} },
		Ratings:  func(context.Context) data.RunsSection { count(srcRatings); return data.RunsSection{} },
		Roster:   func(context.Context) data.RosterSection { count(srcRoster); return data.RosterSection{} },
		Bus:      func(context.Context) data.BusDigest { count(srcBus); return data.BusDigest{} },
	}
	snap := loadSnapshot(t)
	m := loadedModel(snap, Deps{Now: snap.Now, Load: loaders})

	nm, first := m.Update(keyRune('r'))
	m = nm.(Model)
	msgs := flattenCmd(first)
	if len(msgs) != int(numSources)-1 { // fleet is requested only once its tab opened
		t.Fatalf("r started %d loads, want %d", len(msgs), numSources-1)
	}
	nm, second := m.Update(keyRune('r'))
	m = nm.(Model)
	if second != nil {
		t.Fatalf("second r while in flight returned a Cmd, want nil")
	}
	if !m.load[srcRoster].again {
		t.Fatalf("second r did not set again")
	}

	var rosterMsg sourceMsg
	for _, msg := range msgs {
		if sm := msg.(sourceMsg); sm.src == srcRoster {
			rosterMsg = sm
		}
	}
	nm, rerun := m.Update(rosterMsg)
	m = nm.(Model)
	again := flattenCmd(rerun)
	if len(again) != 1 || again[0].(sourceMsg).src != srcRoster {
		t.Fatalf("landing roster re-issued %v, want exactly one roster load", again)
	}
	if loads[srcRoster] != 2 {
		t.Fatalf("roster loaded %d times, want 2 (initial r + one again)", loads[srcRoster])
	}
	if m.load[srcRoster].again {
		t.Fatalf("again not cleared after re-issue")
	}
	if !m.load[srcRoster].inFlight {
		t.Fatalf("re-issued roster load not marked in flight")
	}
}

func TestBusDebounceRequestWhileInFlightSetsAgain(t *testing.T) {
	snap := loadSnapshot(t)
	m := loadedModel(snap, Deps{Now: snap.Now})

	nm, cmd := m.Update(requestRosterMsg{})
	m = nm.(Model)
	if cmd == nil || !m.load[srcRoster].inFlight {
		t.Fatalf("requestRosterMsg did not start a roster load")
	}
	nm, cmd = m.Update(requestRosterMsg{})
	m = nm.(Model)
	if cmd != nil || !m.load[srcRoster].again {
		t.Fatalf("requestRosterMsg in flight: cmd = %v, again = %v; want nil, true", cmd != nil, m.load[srcRoster].again)
	}
}

func TestRefreshIsNonBlocking(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	wait := func() { <-release }
	loaders := Loaders{
		Settings: func(context.Context) data.SettingsSection { wait(); return data.SettingsSection{} },
		Budget:   func(context.Context) data.BudgetSection { wait(); return data.BudgetSection{} },
		Retro:    func(context.Context) data.RunsSection { wait(); return data.RunsSection{} },
		Ratings:  func(context.Context) data.RunsSection { wait(); return data.RunsSection{} },
		Roster:   func(context.Context) data.RosterSection { wait(); return data.RosterSection{} },
		Bus:      func(context.Context) data.BusDigest { wait(); return data.BusDigest{} },
	}
	snap := loadSnapshot(t)
	m := sized(loadedModel(snap, Deps{Now: snap.Now, Load: loaders}), 80, 24)

	done := make(chan tea.Cmd, 1)
	go func() {
		_, cmd := m.Update(keyRune('r'))
		done <- cmd
	}()
	select {
	case cmd := <-done:
		if cmd == nil {
			t.Fatalf("r returned no Cmd")
		}
	case <-time.After(time.Second):
		t.Fatalf("r blocked on the loaders")
	}
}

func TestRunsPlaceholdersAreIndependent(t *testing.T) {
	snap := loadFullSnapshot(t)
	m := sized(loadingModel(Deps{Now: snap.Now}), 80, 24)
	nm, _ := m.Update(sourceMsg{src: srcRatings, apply: func(s *data.Snapshot) {
		s.Runs.Ratings, s.Runs.RatingsGroups, s.Runs.RatingsError = snap.Runs.Ratings, snap.Runs.RatingsGroups, snap.Runs.RatingsError
	}})
	frame := switchTab(t, nm.(Model), "5").View()
	if !strings.Contains(frame, "loading retro…") {
		t.Errorf("retro pane lacks its placeholder:\n%s", frame)
	}
	if strings.Contains(frame, "loading ratings…") {
		t.Errorf("ratings pane still shows a placeholder after landing:\n%s", frame)
	}
}

func TestSettingsCursorSurvivesOtherSourceLanding(t *testing.T) {
	snap := loadSnapshot(t)
	var nm tea.Model = switchTab(t, sized(testModel(snap), 120, 40), "6")
	nm, _ = nm.Update(keyRune('j'))
	nm, _ = nm.Update(keyRune('j'))
	nm, _ = nm.Update(sourceMsg{src: srcRoster, apply: func(s *data.Snapshot) { s.Roster = snap.Roster }})
	if got := nm.(Model).views[settingsTab].(settingsView).cursor; got != 2 {
		t.Fatalf("an unrelated source landing moved the settings cursor: %d, want 2", got)
	}
}

func TestLoadersPiEnrichment(t *testing.T) {
	dir := t.TempDir()
	sess := filepath.Join(dir, "sessions", "--w--", "2026_sid-1.jsonl")
	if err := os.MkdirAll(filepath.Dir(sess), 0o755); err != nil {
		t.Fatal(err)
	}
	line := `{"type":"message","message":{"usage":{"cost":{"total":0.25}}}}` + "\n"
	if err := os.WriteFile(sess, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
	paths := data.PiPaths{AgentDir: dir, Catalog: filepath.Join(dir, "none.json")}
	report := func() *data.BudgetReport {
		return &data.BudgetReport{Engines: map[string]*data.EngineBudget{
			"pi": {Workers: map[string]data.PiUpstream{"feat/a": {Provider: "Novita", Crew: "c1", At: 1}}},
		}}
	}
	var warmed []string
	l := Loaders{
		Pi:            func(s *data.Snapshot) { data.EnrichPi(s, paths) },
		PiWarmRoster:  func(r data.RosterSection) { warmed = append(warmed, "roster:"+r.Crews[0].ID) },
		PiWarmCatalog: func() { warmed = append(warmed, "catalog") },
		Settings: func(context.Context) data.SettingsSection {
			return data.SettingsSection{Rows: []data.SettingRow{{
				Path:  []string{"modelMap", "pi", "standard", "default"},
				Value: json.RawMessage(`"openrouter/x/y"`),
			}}}
		},
		Budget: func(context.Context) data.BudgetSection { return data.BudgetSection{Report: report()} },
		Roster: func(context.Context) data.RosterSection {
			return data.RosterSection{Crews: []data.RosterCrew{{ID: "c1", Workers: []map[string]any{
				{"branch": "feat/a", "engine": "pi", "engine_session": "sid-1"},
			}}}}
		},
	}
	var snap data.Snapshot
	ctx := context.Background()
	for _, s := range []source{srcSettings, srcBudget, srcRoster} {
		l.collect(ctx, s)(&snap)
	}
	check := func(when string) {
		t.Helper()
		rep := snap.Budget.Report
		w := rep.PiWorkers[data.PiWorkerKey{Crew: "c1", Branch: "feat/a"}]
		if len(rep.PiPrices) != 1 || w.CostUSD == nil || *w.CostUSD != 0.25 || w.Provider != "Novita" {
			t.Fatalf("%s: prices %+v workers %+v", when, rep.PiPrices, rep.PiWorkers)
		}
	}
	check("after roster")
	if got := strings.Join(warmed, ","); got != "catalog,catalog,roster:c1" {
		t.Fatalf("warm hooks ran %q", got)
	}
	l.collect(ctx, srcBudget)(&snap)
	check("after second budget")
}
