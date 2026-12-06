package hosts

import (
	"reflect"
	"testing"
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
