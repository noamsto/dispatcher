package ui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/noamsto/dispatcher/dash/internal/data"
)

func pinAlertSnapshot(t *testing.T, engine string, windows []data.Window) data.Snapshot {
	t.Helper()
	snap := withAllEnginesEnabled(loadSnapshot(t))
	snap.Budget.Report = &data.BudgetReport{
		FetchedEpoch: snap.Now - 600,
		Engines: map[string]*data.EngineBudget{
			engine: {Source: "oauth_usage", Windows: windows},
		},
		AnthropicCredit: &data.AnthropicCredit{BalanceUSD: 162.95, SpentUSD: 188.18, RemainingUSD: 0, UsedPct: 115.5},
		GeminiBudget:    &data.GeminiBudget{TargetUSD: 40, SpentUSD: 46, RemainingUSD: 0, UsedPct: 115},
	}
	return snap
}

func piPinSnapshot(t *testing.T) data.Snapshot {
	adv := ptrStr("binding window; holdable: wait past the reset")
	return pinAlertSnapshot(t, "pi", []data.Window{
		{Key: "1d", UsedPct: 50, ResetsInS: ptrI64(3600)},
		{Key: "7d", UsedPct: 96, ResetsInS: ptrI64(7200), Verdict: adv},
	})
}

func claudePinSnapshot(t *testing.T) data.Snapshot {
	adv := ptrStr("binding window; holdable: wait past the reset")
	return pinAlertSnapshot(t, "claude", []data.Window{
		{Key: "7d", UsedPct: 96, ResetsInS: ptrI64(3600), Verdict: adv},
		{Key: "5h", UsedPct: 90, ResetsInS: ptrI64(600), Verdict: adv},
	})
}

func TestBudgetCursorStaysVisibleInTallPiBox(t *testing.T) {
	asciiProfile(t)
	nv, _ := testBudgetViewHost(piPinSnapshot(t), allLoaded).Update(keyRune('G'))
	for _, h := range []int{6, 8} {
		if out := ansi.Strip(nv.(budgetView).View(80, h)); !strings.Contains(out, "›") {
			t.Fatalf("cursor scrolled off at 80x%d:\n%s", h, out)
		}
	}
}

func TestBudgetBottomPinKeepsTitleAndAlertsAtFitHeight(t *testing.T) {
	asciiProfile(t)
	nv, _ := testBudgetViewHost(claudePinSnapshot(t), allLoaded).Update(keyRune('G'))
	out := ansi.Strip(nv.(budgetView).View(80, 21))
	for _, want := range []string{"╭─ " + engineLabel("claude"), "7d", "EXHAUSTED", "›"} {
		if !strings.Contains(out, want) {
			t.Fatalf("%q not visible after G at 80x21:\n%s", want, out)
		}
	}
}

func TestBudgetCursorVisibleAtEveryHeightAndPosition(t *testing.T) {
	asciiProfile(t)
	snaps := map[string]data.Snapshot{"pi": piPinSnapshot(t), "claude": claudePinSnapshot(t)}
	for name, snap := range snaps {
		for h := 6; h <= 40; h++ {
			m := testBudgetViewHost(snap, allLoaded)
			step := func(key tea.Msg) {
				nv, _ := m.Update(key)
				m = nv.(budgetView)
			}
			for i := 0; i < len(m.sel); i++ {
				if out := m.View(80, h); !strings.Contains(out, "›") {
					t.Fatalf("%s: cursor lost at h=%d pos=%d:\n%s", name, h, i, ansi.Strip(out))
				}
				step(keyRune('j'))
			}
			step(keyRune('G'))
			if out := m.View(80, h); !strings.Contains(out, "›") {
				t.Fatalf("%s: cursor lost after G at h=%d:\n%s", name, h, ansi.Strip(out))
			}
		}
	}
}
