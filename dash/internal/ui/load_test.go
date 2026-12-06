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
		if batch, ok := msg.(tea.BatchMsg); ok {
			for _, c := range batch {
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
	for len(r.CallsSnapshot()) < 6 {
		if time.Now().After(deadline) {
			t.Fatalf("collectors did not all reach the runner: %v", r.CallsSnapshot())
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
	if !strings.Contains(m.View(), "loading settings, budget, retro, ratings, roster, bus…") {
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

	seen := map[source]bool{}
	timeout := time.After(time.Second)
	for len(seen) < int(numSources)-1 { // the fleet source waits for its tab
		select {
		case s := <-started:
			seen[s] = true
		case <-timeout:
			t.Fatalf("only %d of %d loaders started before any was released: %v", len(seen), numSources-1, seen)
		}
	}
	close(release)
	for range numSources - 1 {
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
