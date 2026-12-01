package ui

import (
	"strings"
	"testing"

	"github.com/noamsto/dispatcher/dash/internal/data"
)

func TestOverviewRowsShowRepoOutsideRepo(t *testing.T) {
	asciiProfile(t)
	snap := loadSnapshot(t)
	snap.Roster = data.RosterSection{
		Scope: data.Scope{Crew: "sup", Source: "env", Known: true, Crews: 1},
		Crews: []data.RosterCrew{{
			ID:         "sup",
			Lane:       &data.LaneStatus{State: "alive"},
			Dispatcher: &data.DispatcherLoc{Where: "here"},
			Workers: []map[string]any{
				{"branch": "feat/a", "name": "alpha", "state": "working", "repo": "nix-config"},
				{"branch": "feat/c", "name": "gamma", "state": "working", "repo": "aeye", "host": "tp-g6"},
			},
			Holds:  []map[string]any{},
			Queued: []data.QueuedTask{},
		}},
	}
	m := sized(loadedModel(snap, Deps{Repo: "dispatcher"}), 120, 40)
	m.active = overviewTab
	out := stripped(m.View())
	for _, want := range []string{"crew › dispatcher sup", "nix-config", "aeye", "tp-g6"} {
		if !strings.Contains(out, want) {
			t.Errorf("view lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "scope probe failed") {
		t.Errorf("header reports a failed scope probe:\n%s", out)
	}
}
