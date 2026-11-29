package proc_test

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/proc"
	"github.com/noamsto/dispatcher/crew/internal/proc/proctest"
)

// chainTable is pid 1 plus the parent links, every pid with a readable start.
func chainTable(parents map[int]int) *proctest.Table {
	t := proctest.New(map[int]bool{1: true}, parents)
	for pid, p := range t.Procs {
		p.Start = "s" + strconv.Itoa(pid)
		t.Procs[pid] = p
	}
	return t
}

// deep is a parent chain base+n → … → base+1 → 1, returning the leaf pid.
func deep(parents map[int]int, base, n int) int {
	parents[base+1] = 1
	for i := 2; i <= n; i++ {
		parents[base+i] = base + i - 1
	}
	return base + n
}

func wantRefused(t *testing.T, err error, reason string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), reason) {
		t.Fatalf("err = %v, want refusal naming %q", err, reason)
	}
}

func TestChainReachesInit(t *testing.T) {
	tab := chainTable(map[int]int{300: 200, 200: 1})
	got, err := proc.Chain(tab, 300, 64)
	if err != nil {
		t.Fatalf("Chain: %v", err)
	}
	if want := []int{300, 200, 1}; !slices.Equal(got, want) {
		t.Fatalf("chain = %v, want %v", got, want)
	}
}

func TestChainInitItself(t *testing.T) {
	got, err := proc.Chain(chainTable(map[int]int{}), 1, 64)
	if err != nil || !slices.Equal(got, []int{1}) {
		t.Fatalf("Chain(1) = %v, %v, want [1], nil", got, err)
	}
}

func TestChainDeepWithinBound(t *testing.T) {
	parents := map[int]int{}
	sup := deep(parents, 1000, 5)
	leaf := deep(parents, 2000, 40)
	parents[2001] = sup
	got, err := proc.Chain(chainTable(parents), leaf, 64)
	if err != nil {
		t.Fatalf("Chain: %v", err)
	}
	if len(got) != 46 || got[0] != leaf || got[len(got)-1] != 1 || !slices.Contains(got, sup) {
		t.Fatalf("chain = %v, want 46 hops from %d through %d to 1", got, leaf, sup)
	}
}

func TestChainBeyondBoundRefuses(t *testing.T) {
	parents := map[int]int{}
	leaf := deep(parents, 1000, 70)
	_, err := proc.Chain(chainTable(parents), leaf, 64)
	wantRefused(t, err, "not reached")
}

func TestChainFailedParentRefuses(t *testing.T) {
	tab := chainTable(map[int]int{300: 200, 200: 100, 100: 1})
	p := tab.Procs[100]
	p.Parent = 0
	tab.Procs[100] = p
	got, err := proc.Chain(tab, 300, 64)
	if err == nil || !strings.Contains(err.Error(), "parent unreadable") {
		t.Fatalf("chain accepted a failed Parent read: got %v, %v; want parent unreadable", got, err)
	}
}

func TestChainMissingStartRefuses(t *testing.T) {
	tab := chainTable(map[int]int{300: 200, 200: 100, 100: 1})
	p := tab.Procs[200]
	p.Start = ""
	tab.Procs[200] = p
	_, err := proc.Chain(tab, 300, 64)
	wantRefused(t, err, "start unreadable")
}

func TestChainMissingInitStartRefuses(t *testing.T) {
	tab := chainTable(map[int]int{300: 1})
	delete(tab.Procs, 1)
	_, err := proc.Chain(tab, 300, 64)
	wantRefused(t, err, "start unreadable")
}

func TestChainCycleRefuses(t *testing.T) {
	tab := chainTable(map[int]int{300: 200, 200: 100, 100: 200})
	_, err := proc.Chain(tab, 300, 64)
	wantRefused(t, err, "revisits")
}
