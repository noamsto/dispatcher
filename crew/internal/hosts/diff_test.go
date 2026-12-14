package hosts

import (
	"reflect"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/remote"
)

func hostRow(name string, reachable bool, engines ...Engine) Host {
	h := Host{Name: name, Reachable: reachable, Engines: engines}
	if engines == nil {
		h.Engines = []Engine{}
	}
	return h
}

func mapOf(rows ...Host) *Map { return &Map{Hosts: rows} }

func eng(name string, inBudget *bool) Engine { return Engine{Name: name, InBudget: inBudget} }

func TestDiffNoChange(t *testing.T) {
	m := mapOf(hostRow("a", true, eng("claude", ptr(true))), hostRow("b", false))
	if got := Diff(m, m); len(got) != 0 {
		t.Errorf("changes = %+v", got)
	}
}

func TestDiffReachability(t *testing.T) {
	down := hostRow("mbp", false)
	down.Error = ptr("ssh: refused")
	got := Diff(mapOf(hostRow("mbp", true)), mapOf(down))
	want := []Change{{Host: "mbp", Change: "down", Error: "ssh: refused"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("down = %+v", got)
	}
	got = Diff(mapOf(down), mapOf(hostRow("mbp", true)))
	want = []Change{{Host: "mbp", Change: "up"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("up = %+v", got)
	}
}

func TestDiffEngines(t *testing.T) {
	prev := mapOf(hostRow("tp", true, eng("claude", ptr(true)), eng("pi", ptr(false))))
	next := mapOf(hostRow("tp", true, eng("claude", ptr(false)), eng("pi", ptr(true)), eng("codex", nil)))
	got := Diff(prev, next)
	want := []Change{
		{Host: "tp", Change: "exhausted", Engine: "claude"},
		{Host: "tp", Change: "restored", Engine: "pi"},
		{Host: "tp", Change: "installed", Engine: "codex"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("changes = %+v", got)
	}
	got = Diff(next, mapOf(hostRow("tp", true, eng("claude", ptr(false)), eng("pi", ptr(true)))))
	want = []Change{{Host: "tp", Change: "removed", Engine: "codex"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("removed = %+v", got)
	}
}

func TestDiffEnginesNeedBothProbed(t *testing.T) {
	broken := hostRow("tp", true)
	broken.Error = ptr("probe exited 1")
	prev := mapOf(hostRow("tp", true, eng("claude", ptr(true))))
	if got := Diff(prev, mapOf(broken)); len(got) != 0 {
		t.Errorf("next errored: %+v", got)
	}
	if got := Diff(mapOf(broken), prev); len(got) != 0 {
		t.Errorf("prev errored: %+v", got)
	}
}

func TestDiffNullNoChange(t *testing.T) {
	prev := mapOf(hostRow("h", true, eng("claude", ptr(false)), eng("pi", nil)))
	next := mapOf(hostRow("h", true, eng("claude", nil), eng("pi", ptr(true))))
	if got := Diff(prev, next); len(got) != 0 {
		t.Errorf("changes = %+v", got)
	}
}

func TestDiffNoPrev(t *testing.T) {
	if got := Diff(nil, mapOf(hostRow("a", true))); len(got) != 0 {
		t.Errorf("changes = %+v", got)
	}
}

func TestDiffHostAddedRemoved(t *testing.T) {
	if got := Diff(mapOf(hostRow("a", true)), mapOf(hostRow("b", false))); len(got) != 0 {
		t.Errorf("changes = %+v", got)
	}
}

func TestDiffEngineChangeAcrossFailedProbe(t *testing.T) {
	engines := []Engine{eng("claude", ptr(true)), eng("pi", ptr(true))}
	a := hostRow("h", true, engines...)
	down := hostRow("h", false)
	down.Error = ptr("ssh failed")
	down.LastGoodEngines = engines
	c := hostRow("h", true, eng("claude", ptr(true)))
	got := Diff(mapOf(a), mapOf(down))
	want := []Change{{Host: "h", Change: "down", Error: "ssh failed"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("down = %+v", got)
	}
	got = Diff(mapOf(down), mapOf(c))
	want = []Change{{Host: "h", Change: "up"}, {Host: "h", Change: "removed", Engine: "pi"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("up then removed = %+v", got)
	}
	noGood := hostRow("h", false)
	noGood.Error = ptr("ssh failed")
	got = Diff(mapOf(noGood), mapOf(c))
	want = []Change{{Host: "h", Change: "up"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("up only = %+v", got)
	}
}

func TestNewRowCarriesLastGoodEngines(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	engines := []Engine{eng("claude", ptr(true)), eng("pi", ptr(true))}
	before := Host{Name: "h", Reachable: true, LastSeenAt: ptr("2026-12-05T08:00:00Z"), LastSeenEpoch: ptr(int64(42)), Engines: engines}
	row := newRow("h", false, remote.Host{}, unreachable("ssh failed"), now, before)
	if !reflect.DeepEqual(row.LastGoodEngines, engines) {
		t.Errorf("first failure = %+v", row.LastGoodEngines)
	}
	failed := Host{Name: "h", Error: ptr("ssh failed"), LastGoodEngines: engines, LastSeenAt: before.LastSeenAt, LastSeenEpoch: before.LastSeenEpoch}
	row = newRow("h", false, remote.Host{}, unreachable("ssh failed again"), now, failed)
	if !reflect.DeepEqual(row.LastGoodEngines, engines) {
		t.Errorf("second failure = %+v", row.LastGoodEngines)
	}
	row = newRow("h", false, remote.Host{}, unreachable("ssh failed"), now, Host{})
	if row.LastGoodEngines != nil {
		t.Errorf("never probed = %+v", row.LastGoodEngines)
	}
	doc := emptyProbe()
	doc.Engines = engines
	good := Host{Name: "h", Reachable: true, LastSeenAt: before.LastSeenAt, LastSeenEpoch: before.LastSeenEpoch, Engines: engines}
	row = newRow("h", false, remote.Host{}, probeResult{doc: doc, reachable: true}, now, good)
	if row.LastGoodEngines != nil {
		t.Errorf("error-free row = %+v", row.LastGoodEngines)
	}
	doc = emptyProbe()
	doc.Error = ptr("dispatch --engines failed: exit status 1")
	row = newRow("h", false, remote.Host{}, probeResult{doc: doc, reachable: true}, now, good)
	if !reflect.DeepEqual(row.LastGoodEngines, engines) {
		t.Errorf("enumeration failure = %+v", row.LastGoodEngines)
	}
}

func TestSummary(t *testing.T) {
	got := Summary([]Change{
		{Host: "mbp", Change: "down", Error: "ssh: refused"},
		{Host: "nas", Change: "up"},
		{Host: "tp-g6", Change: "installed", Engine: "codex"},
		{Host: "tp-g6", Change: "removed", Engine: "pi"},
		{Host: "halo", Change: "exhausted", Engine: "claude"},
		{Host: "halo", Change: "restored", Engine: "pi"},
		{Host: "mbp", Change: "down", Error: "x); halo up; nas down (y"},
	})
	want := `host map: mbp down "ssh: refused"; nas up; tp-g6 +codex; tp-g6 -pi; halo claude exhausted; halo pi restored; mbp down "x); halo up; nas down (y" — a report; crew hosts for detail`
	if got != want {
		t.Errorf("summary = %q", got)
	}
}
