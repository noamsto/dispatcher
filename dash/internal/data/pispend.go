package data

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// PiPaths locates pi's worker agent dir and crew's model catalog; an empty
// field resolves to the default under $HOME / $XDG_DATA_HOME.
type PiPaths struct {
	AgentDir, Catalog string
}

func (p PiPaths) resolve() PiPaths {
	home, _ := os.UserHomeDir()
	if p.AgentDir == "" {
		p.AgentDir = filepath.Join(home, ".pi", "dispatcher-worker")
	}
	if p.Catalog == "" {
		xdg := os.Getenv("XDG_DATA_HOME")
		if xdg == "" {
			xdg = filepath.Join(home, ".local", "share")
		}
		p.Catalog = filepath.Join(xdg, "crew", "model-catalog.json")
	}
	return p
}

var sidRe = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

// costEntry is one session file's running sum; offset is the end of the last
// complete line consumed.
type costEntry struct {
	info   os.FileInfo
	offset int64
	sum    float64
}

// sidEntry caches a session lookup; path "" is a remembered miss.
type sidEntry struct {
	path string
	at   time.Time
}

// sidMissTTL bounds how often a still-missing session is re-globbed.
const sidMissTTL = 30 * time.Second

type catalogEntry struct {
	size   int64
	mtime  time.Time
	prices map[string]PiPrice
}

var piCache = struct {
	sync.Mutex
	cost    map[string]*costEntry
	sids    map[string]sidEntry
	catalog map[string]catalogEntry
}{cost: map[string]*costEntry{}, sids: map[string]sidEntry{}, catalog: map[string]catalogEntry{}}

// piSessionCost sums message.usage.cost.total over a pi session's message
// lines, reading only the bytes appended since the previous call.
func piSessionCost(path string) (float64, bool) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, false
	}

	piCache.Lock()
	defer piCache.Unlock()
	e := piCache.cost[path]
	if e != nil && info.Size() == e.offset && os.SameFile(e.info, info) {
		return e.sum, true
	}
	f, err := os.Open(path)
	if err != nil {
		return 0, false
	}
	defer func() { _ = f.Close() }()
	if e == nil || info.Size() < e.offset || !os.SameFile(e.info, info) {
		e = &costEntry{}
		piCache.cost[path] = e
	}
	e.info = info
	if _, err := f.Seek(e.offset, io.SeekStart); err != nil {
		return 0, false
	}
	r := bufio.NewReaderSize(f, 64<<10)
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			break // EOF: a trailing partial line stays unconsumed
		}
		e.offset += int64(len(line))
		e.sum += lineCost(line)
	}
	return e.sum, true
}

func lineCost(line []byte) float64 {
	var l struct {
		Type    string `json:"type"`
		Message struct {
			Usage struct {
				Cost struct {
					Total any `json:"total"`
				} `json:"cost"`
			} `json:"usage"`
		} `json:"message"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(line), &l); err != nil || l.Type != "message" {
		return 0
	}
	total, _ := l.Message.Usage.Cost.Total.(float64)
	return total
}

// findPiSession returns the newest regular session file for sid, or "".
func findPiSession(agentDir, sid string) string {
	if !sidRe.MatchString(sid) {
		return ""
	}
	key := agentDir + "\x00" + sid
	piCache.Lock()
	cached, ok := piCache.sids[key]
	piCache.Unlock()
	if ok && cached.path == "" && time.Since(cached.at) < sidMissTTL {
		return ""
	}
	if cached.path != "" {
		if fi, err := os.Stat(cached.path); err == nil && fi.Mode().IsRegular() {
			return cached.path
		}
	}
	matches, _ := filepath.Glob(filepath.Join(agentDir, "sessions", "*", "*_"+sid+".jsonl"))
	best := ""
	var bestMod int64
	for _, m := range matches {
		fi, err := os.Stat(m)
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		if mod := fi.ModTime().UnixNano(); best == "" || mod > bestMod {
			best, bestMod = m, mod
		}
	}
	piCache.Lock()
	piCache.sids[key] = sidEntry{path: best, at: time.Now()}
	piCache.Unlock()
	return best
}

var piTiers = []string{"trivial", "standard", "deep"}

// piPrices lists the pi model ids from the settings rows with their catalog
// prices in $/million tokens.
func piPrices(rows []SettingRow, catalogPath string, workers map[string]PiUpstream) []PiPrice {
	defaults := map[string]string{}
	models := map[string][]string{}
	for _, r := range rows {
		if len(r.Path) != 4 || r.Path[0] != "modelMap" || r.Path[1] != "pi" {
			continue
		}
		switch r.Path[3] {
		case "default":
			var s string
			if json.Unmarshal(r.Value, &s) == nil {
				defaults[r.Path[2]] = s
			}
		case "models":
			var l []string
			if json.Unmarshal(r.Value, &l) == nil {
				models[r.Path[2]] = l
			}
		}
	}

	var out []PiPrice
	idx := map[string]int{}
	add := func(id, tier string) {
		if id == "" || strings.ContainsAny(id, "*?[") {
			return
		}
		i, ok := idx[id]
		if !ok {
			i = len(out)
			idx[id] = i
			out = append(out, PiPrice{ID: id})
		}
		if tier != "" {
			out[i].DefaultFor = append(out[i].DefaultFor, tier)
		}
	}
	for _, t := range piTiers {
		add(defaults[t], t)
	}
	for _, t := range piTiers {
		for _, id := range models[t] {
			if strings.HasPrefix(id, "openrouter/") {
				add(id, "")
			}
		}
	}
	if len(out) == 0 {
		return nil
	}

	cat := catalogPrices(catalogPath)
	for i := range out {
		p := &out[i]
		if c, ok := cat[p.ID]; ok {
			p.In, p.Out, p.CacheRead = c.In, c.Out, c.CacheRead
		}
		var at int64
		for _, w := range workers {
			if (w.PaneModel == p.ID || "openrouter/"+w.Model == p.ID) && (p.Provider == "" || w.At > at) {
				p.Provider, at = w.Provider, w.At
			}
		}
	}
	return out
}

// catalogPrices parses the catalog, reusing the last parse while the file's
// size and mtime are unchanged.
func catalogPrices(path string) map[string]PiPrice {
	fi, err := os.Stat(path)
	if err != nil {
		return nil
	}
	piCache.Lock()
	c, ok := piCache.catalog[path]
	piCache.Unlock()
	if ok && c.size == fi.Size() && c.mtime.Equal(fi.ModTime()) {
		return c.prices
	}
	prices := parseCatalog(path)
	piCache.Lock()
	piCache.catalog[path] = catalogEntry{size: fi.Size(), mtime: fi.ModTime(), prices: prices}
	piCache.Unlock()
	return prices
}

func parseCatalog(path string) map[string]PiPrice {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var c struct {
		Pi struct {
			Models []struct {
				ID    string `json:"id"`
				Price *struct {
					In        *float64 `json:"in"`
					Out       *float64 `json:"out"`
					CacheRead *float64 `json:"cacheRead"`
				} `json:"price"`
			} `json:"models"`
		} `json:"pi"`
	}
	if json.Unmarshal(b, &c) != nil {
		return nil
	}
	perM := func(v *float64) *float64 {
		if v == nil {
			return nil
		}
		m := *v * 1e6
		return &m
	}
	out := map[string]PiPrice{}
	for _, m := range c.Pi.Models {
		if m.Price != nil {
			out[m.ID] = PiPrice{In: perM(m.Price.In), Out: perM(m.Price.Out), CacheRead: perM(m.Price.CacheRead)}
		}
	}
	return out
}

// WarmPiRoster resolves the session files and reads the costs of the roster's
// pi workers, so a later EnrichPi on the UI goroutine only stats.
func WarmPiRoster(roster RosterSection, p PiPaths) {
	p = p.resolve()
	for _, crew := range roster.Crews {
		for _, w := range crew.Workers {
			if eng, _ := w["engine"].(string); eng != "pi" {
				continue
			}
			sid, _ := w["engine_session"].(string)
			if path := findPiSession(p.AgentDir, sid); path != "" {
				piSessionCost(path)
			}
		}
	}
}

// WarmPiCatalog parses the model catalog into the cache.
func WarmPiCatalog(p PiPaths) { catalogPrices(p.resolve().Catalog) }

// EnrichPi recomputes the pi-derived fields from the snapshot's current
// settings, budget, roster and retro. It is idempotent and does nothing
// without a budget report, which holds the derived fields.
func EnrichPi(snap *Snapshot, p PiPaths) {
	rep := snap.Budget.Report
	if rep == nil {
		return
	}
	p = p.resolve()
	var upstream map[string]PiUpstream
	if eb := rep.Engines["pi"]; eb != nil {
		upstream = eb.Workers
	}
	rep.PiPrices = piPrices(snap.Settings.Rows, p.Catalog, upstream)

	rep.PiWorkers = nil
	for _, crew := range snap.Roster.Crews {
		for _, w := range crew.Workers {
			if eng, _ := w["engine"].(string); eng != "pi" {
				continue
			}
			sid, ok := w["engine_session"].(string)
			if !ok {
				continue
			}
			branch, _ := w["branch"].(string)
			var spend PiWorkerSpend
			if u := upstream[branch]; u.Crew == crew.ID {
				spend.Provider = u.Provider
			}
			if path := findPiSession(p.AgentDir, sid); path != "" {
				if c, ok := piSessionCost(path); ok {
					spend.CostUSD = &c
				}
			}
			if rep.PiWorkers == nil {
				rep.PiWorkers = map[PiWorkerKey]PiWorkerSpend{}
			}
			rep.PiWorkers[PiWorkerKey{Crew: crew.ID, Branch: branch}] = spend
		}
	}

	retro := snap.Runs.Retro
	if retro == nil {
		return
	}
	byBranch := map[string][]PiWorkerKey{}
	for k := range rep.PiWorkers {
		byBranch[k.Branch] = append(byBranch[k.Branch], k)
	}
	for i := range retro.Rows {
		row := &retro.Rows[i]
		row.Pi = nil
		if row.Engine != "pi" {
			continue
		}
		var key PiWorkerKey
		switch {
		case row.Crew != nil:
			key = PiWorkerKey{Crew: *row.Crew, Branch: row.Branch}
		case len(byBranch[row.Branch]) == 1:
			key = byBranch[row.Branch][0]
		default:
			continue
		}
		if s, ok := rep.PiWorkers[key]; ok {
			row.Pi = &s
		}
	}
}
