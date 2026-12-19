package rosterrender

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/budgetcap"
	engLabels "github.com/noamsto/dispatcher/crew/internal/engines"
)

// The cache trust bounds mirror fleet.budgetSummary: a cache older than two hours
// or more than five minutes ahead of the wall clock tells nothing.
const (
	maxBudgetAge  = 7200
	maxBudgetSkew = 300
)

// readEngineWindows is each engine's most-used live quota window from the quota
// cache: claude, codex, cursor and pi always, then any other engine the cache
// names. What the cache cannot vouch for reads as unknown (nil pct), never zero:
// a missing, unparsable, stale or future-dated cache, an engine entry that is null
// or holds only pi's `anthropic` credit estimate, or one with no window still
// ahead of its reset.
func readEngineWindows(path string, now int64) []engineReading {
	var cache struct {
		Fetched any            `json:"fetched_epoch"`
		Engines map[string]any `json:"engines"`
	}
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &cache)
	}
	fetched, haveEpoch := cache.Fetched.(float64)
	trusted := haveEpoch && fetched >= float64(now-maxBudgetAge) && fetched <= float64(now+maxBudgetSkew)

	names := slices.Clone(engines)
	var extra []string
	for name := range cache.Engines {
		canon := engLabels.Canonical(name)
		if !slices.Contains(names, name) && !slices.Contains(names, canon) {
			extra = append(extra, name)
		}
	}
	sort.Strings(extra)
	names = append(names, extra...)

	caps, _ := budgetcap.Load(filepath.Join(filepath.Dir(path), "budget-caps.json"))
	out := make([]engineReading, 0, len(names))
	for _, name := range names {
		r := engineReading{name: name, cap: lowestCap(caps, name)}
		en, ok := cache.Engines[name].(map[string]any)
		if !ok && name == "grok" {
			en, ok = cache.Engines["cursor"].(map[string]any)
		}
		if ok && trusted {
			r.window, r.pct = bestWindow(en, now)
		}
		out = append(out, r)
	}
	return out
}

// bestWindow is the highest-used window still ahead of its reset, ties to the
// first name.
func bestWindow(en map[string]any, now int64) (string, *float64) {
	if _, has := en["anthropic"]; has && len(en) == 1 {
		return "", nil
	}
	windows, _ := en["windows"].(map[string]any)
	if pools, ok := en["pools"].(map[string]any); ok {
		merged := make(map[string]any, len(windows)+len(pools))
		for k, v := range windows {
			merged[k] = v
		}
		for poolKey, raw := range pools {
			pool, _ := raw.(map[string]any)
			wins, _ := pool["windows"].(map[string]any)
			for key, w := range wins {
				win, _ := w.(map[string]any)
				if idle, ok := win["idle"].(bool); ok && idle {
					continue
				}
				merged[poolWindowName(poolKey, key)] = w
			}
		}
		windows = merged
	}
	keys := make([]string, 0, len(windows))
	for k := range windows {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var (
		name string
		best *float64
	)
	for _, k := range keys {
		win, _ := windows[k].(map[string]any)
		pct, ok := win["used_pct"].(float64)
		if !ok {
			continue
		}
		if resets, ok := win["resets_at"].(float64); ok && resets <= float64(now) {
			continue
		}
		if best == nil || pct > *best {
			name, best = k, &pct
		}
	}
	return name, best
}

// poolWindowName joins pool and window with ":", a form the federated far
// wire's identifier check accepts.
func poolWindowName(pool, window string) string {
	return pool + ":" + window
}

// lowestCap is the tightest owner dispatch ceiling set for an engine or, for
// agy, any of its pools; nil when none is set (an explicit off is none).
func lowestCap(caps map[string]budgetcap.Cap, engine string) *int {
	var low *int
	for k, c := range caps {
		if c.Pct == nil {
			continue
		}
		canon := engLabels.Canonical(engine)
		var key string
		if i := strings.IndexByte(k, ':'); i >= 0 {
			key = engLabels.Canonical(k[:i]) + k[i:]
		} else {
			key = engLabels.Canonical(k)
		}
		if key != canon && !strings.HasPrefix(key, canon+":") {
			continue
		}
		if low == nil || *c.Pct < *low {
			low = c.Pct
		}
	}
	return low
}
