package ui

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/noamsto/dispatcher/dash/internal/data"
)

var update = flag.Bool("update", false, "update golden files")

// Tab indexes in the root model's view order.
const (
	goldenTabLive     = liveTab
	goldenTabBoard    = boardTab
	goldenTabBudget   = budgetTab
	goldenTabRuns     = runsTab
	goldenTabSettings = settingsTab
)

func checkGolden(t *testing.T, name, got string, w, h int) {
	t.Helper()
	assertWidth(t, got, w, h)
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatalf("write golden %s: %v", path, err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden %s: %v (run with -update to generate)", path, err)
	}
	if got != string(want) {
		t.Fatalf("golden %s mismatch:\n--- got ---\n%s\n--- want ---\n%s", path, got, string(want))
	}
}

// goldenSizes checks prefix_{80x24,160x40}.golden for the model build()
// returns, rendered on the given tab.
func goldenSizes(t *testing.T, prefix string, build func() Model, active int) {
	t.Helper()
	goldenSizesAt(t, prefix, build, active, [][2]int{{80, 24}, {160, 40}})
}

func goldenSizesAt(t *testing.T, prefix string, build func() Model, active int, sizes [][2]int) {
	t.Helper()
	asciiProfile(t)
	for _, sz := range sizes {
		w, h := sz[0], sz[1]
		m := sized(build(), w, h)
		m.active = active
		checkGolden(t, fmt.Sprintf("%s_%dx%d.golden", prefix, w, h), m.View(), w, h)
	}
}

func TestGoldenLive(t *testing.T) {
	snap := loadFullSnapshot(t)
	snap.Roster.Crews[0].Workers = append(snap.Roster.Crews[0].Workers, map[string]any{
		"branch": "feat/700-pi-lane", "state": "working", "name": "jade", "age_s": 60,
		"engine": "pi", "model": "deepseek-v4.1-flash", "tier": "trivial",
	})
	snap.Budget.Report.PiWorkers = map[data.PiWorkerKey]data.PiWorkerSpend{
		{Crew: "c1", Branch: "feat/700-pi-lane"}: {Provider: "DeepInfra", CostUSD: ptrF64(0.079)},
	}
	goldenSizes(t, "live", func() Model { return testModel(snap) }, goldenTabLive)
}

func TestGoldenLiveLoading(t *testing.T) {
	snap := loadFullSnapshot(t)
	goldenSizes(t, "live_loading", func() Model { return loadingModel(Deps{Now: snap.Now}) }, goldenTabLive)
}

// TestGoldenLiveMany and TestGoldenLiveManyEnd80x24 check that the Live body
// windows to h instead of letting normalizeFrame silently clip rows past it.
// The "many" fixture (3 crews, 18 workers, holds) overflows a 24-row frame,
// so the cursor-at-top and cursor-at-last-worker frames necessarily differ.
func TestGoldenLiveMany(t *testing.T) {
	snap := loadManySnapshot(t)
	goldenSizes(t, "live_many", func() Model { return testModel(snap) }, goldenTabLive)
}

func TestGoldenLiveManyEnd80x24(t *testing.T) {
	asciiProfile(t)
	m := sized(testModel(loadManySnapshot(t)), 80, 24)
	m.active = goldenTabLive
	nm, _ := m.Update(keyRune('G'))
	out := nm.(Model).View()
	checkGolden(t, "live_many_end_80x24.golden", out, 80, 24)

	if !strings.Contains(out, "›") {
		t.Errorf("cursor marker › not visible after moving to the last worker:\n%s", out)
	}
}

func TestGoldenLiveCrewErr(t *testing.T) {
	snap := loadCrewErrSnapshot(t)
	goldenSizes(t, "live_crewerr", func() Model { return testModel(snap) }, goldenTabLive)
}

func TestGoldenBudget(t *testing.T) {
	goldenSizes(t, "budget", func() Model { return newTestModel(t) }, goldenTabBudget)
}

func richBudgetSnapshot(t *testing.T) data.Snapshot {
	t.Helper()
	snap := withEngines(loadSnapshot(t), "claude", "cursor", "pi", "agy")
	snap.Budget.Report = &data.BudgetReport{
		FetchedEpoch: snap.Now - 600,
		Engines: map[string]*data.EngineBudget{
			"claude": {
				Source: "oauth_usage",
				Windows: []data.Window{
					{
						Key:       "7d",
						UsedPct:   96,
						AheadPts:  ptrI64(3),
						ResetsInS: ptrI64(12*3600 + 18*60),
						Verdict:   ptrStr("binding window; holdable: inside the window's last 15%, wait past the reset"),
					},
				},
			},
			"codex": nil,
			"cursor": {
				Source:   "usage_summary",
				PlanType: ptrStr("Premium"),
				Windows: []data.Window{
					{
						Key:       "7d",
						UsedPct:   71.2,
						AheadPts:  ptrI64(35),
						ResetsInS: ptrI64(4*86400 + 11*3600),
					},
				},
			},
			"pi": {
				Source:               "openrouter_key",
				SpendUSD:             ptrF64(19.02),
				TargetUSD:            ptrF64(30.00),
				TargetSource:         ptrStr("config"),
				ElapsedPct:           ptrF64(15.7),
				KeyLimitUSD:          ptrF64(40),
				KeyLimitRemainingUSD: ptrF64(20.98),
				ProjectedMonthEndUSD: ptrF64(121.28),
				Projection:           ptrStr("pi projected $121.28 at month end, over the $30.00 monthly target — size pi fan-out down"),
				Windows: []data.Window{
					{
						Key:       "month",
						UsedPct:   63.4,
						AheadPts:  ptrI64(48),
						ResetsInS: ptrI64(26*86400 + 3*3600),
					},
				},
			},
			"agy": {
				Source: "agy_usage",
				Windows: []data.Window{
					{Key: "7d", Pool: ptrStr("gemini"), UsedPct: 36.3, AheadPts: ptrI64(-7), ResetsInS: ptrI64(3*86400 + 23*3600)},
					{Key: "5h", Pool: ptrStr("gemini"), UsedPct: 8.5, ResetsInS: ptrI64(3*3600 + 11*60)},
					{Key: "7d", Pool: ptrStr("claude_gpt"), UsedPct: 50, AheadPts: ptrI64(7), ResetsInS: ptrI64(4 * 86400)},
				},
			},
		},
		AnthropicCredit: &data.AnthropicCredit{
			BalanceUSD:   162.95,
			SpentUSD:     188.18,
			RemainingUSD: 0,
			UsedPct:      115.5,
			Expired:      false,
		},
	}
	snap.Budget.Report.PiPrices = []data.PiPrice{
		{ID: "openrouter/deepseek/deepseek-v4.1-flash", DefaultFor: []string{"trivial", "standard", "deep"}, Provider: "DeepInfra", In: ptrF64(0.28), Out: ptrF64(0.42), CacheRead: ptrF64(0.028)},
		{ID: "openrouter/z-ai/glm-5.3-flash", In: ptrF64(0.3), Out: ptrF64(1.2)},
		{ID: "openrouter/qwen/qwen3.8-flash"},
	}
	return snap
}

func TestGoldenBudgetRich(t *testing.T) {
	snap := richBudgetSnapshot(t)
	goldenSizesAt(t, "budget_rich", func() Model { return testModel(snap) }, goldenTabBudget, [][2]int{{60, 40}, {80, 40}, {160, 40}})
}

func TestGoldenBudgetPositiveCredit(t *testing.T) {
	snap := loadSnapshot(t)
	snap.Budget.Report.AnthropicCredit = &data.AnthropicCredit{
		BalanceUSD:   50,
		SpentUSD:     30,
		RemainingUSD: 20,
		UsedPct:      60,
		Expired:      false,
	}
	snap.Budget.Report.GeminiBudget = &data.GeminiBudget{
		TargetUSD:    40,
		SpentUSD:     46,
		RemainingUSD: 0,
		UsedPct:      115,
	}
	goldenSizesAt(t, "budget_credit", func() Model { return testModel(snap) }, goldenTabBudget, [][2]int{{80, 40}, {160, 40}})
}

func TestGoldenRuns(t *testing.T) {
	snap := loadFullSnapshot(t)
	goldenSizes(t, "runs", func() Model { return testModel(snap) }, goldenTabRuns)
}

func TestGoldenRunsDetail80x24(t *testing.T) {
	asciiProfile(t)
	m := sized(testModel(loadFullSnapshot(t)), 80, 24)
	m.active = goldenTabRuns
	nm, _ := m.Update(keyRune('f'))
	nm, _ = nm.Update(keyType(tea.KeyEnter))
	checkGolden(t, "runs_detail_80x24.golden", nm.(Model).View(), 80, 24)
}

func TestGoldenSettings(t *testing.T) {
	goldenSizesAt(t, "settings", func() Model { return newTestModel(t) }, goldenTabSettings, [][2]int{{80, 24}, {120, 40}})
}

func TestGoldenLiveQueued(t *testing.T) {
	snap := loadQueuedSnapshot(t)
	goldenSizes(t, "live_queued", func() Model { return testModel(snap) }, goldenTabLive)
}

func TestQueuedAttentionLine(t *testing.T) {
	asciiProfile(t)
	out := sized(testModel(loadQueuedSnapshot(t)), 160, 40).View()
	for _, want := range []string{"1 hold · 2 queued", "queued q1: #12 — Add retries after q0,#9", "queued q2: Tidy docs", "crew c3: queued unavailable: queue boom"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}
