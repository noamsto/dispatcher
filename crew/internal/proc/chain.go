package proc

import "fmt"

// Chain is pid's ancestry, pid first and 1 last, at most bound pids long.
// Unlike AncestorsOf it never returns a partial chain: an unreadable start
// token or parent, a revisited pid, or not reaching pid 1 within bound is an
// error. Parent reports a parent of 0 as unreadable, so a pid-namespace root
// other than 1 is refused too.
func Chain(t Table, pid, bound int) ([]int, error) {
	seen := map[int]bool{}
	var chain []int
	for cur := pid; len(chain) < bound; {
		if _, ok := t.Start(cur); !ok {
			return nil, fmt.Errorf("proc chain: pid %d start unreadable", cur)
		}
		if seen[cur] {
			return nil, fmt.Errorf("proc chain: revisits pid %d", cur)
		}
		seen[cur] = true
		chain = append(chain, cur)
		if cur == 1 {
			return chain, nil
		}
		parent, ok := t.Parent(cur)
		if !ok {
			return nil, fmt.Errorf("proc chain: pid %d parent unreadable", cur)
		}
		cur = parent
	}
	return nil, fmt.Errorf("proc chain: pid 1 not reached from %d within %d pids", pid, bound)
}
