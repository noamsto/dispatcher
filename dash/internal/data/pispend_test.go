package data

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const fixtureTotal = 0.079

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func copyFixture(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/pi-session.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func rawStr(s string) json.RawMessage { b, _ := json.Marshal(s); return b }

func piRows() []SettingRow {
	return []SettingRow{
		{Path: []string{"modelMap", "pi", "standard", "default"}, Value: rawStr("openrouter/deepseek/deepseek-v4.1-flash")},
		{Path: []string{"modelMap", "pi", "standard", "models"}, Value: json.RawMessage(`["openrouter/deepseek/deepseek-v4.1-flash","openrouter/x/unpriced","local/skip","openrouter/glob/*"]`)},
		{Path: []string{"modelMap", "pi", "trivial", "default"}, Value: rawStr("openrouter/deepseek/deepseek-v4.1-flash")},
	}
}

func writeCatalog(t *testing.T, dir string) string {
	t.Helper()
	p := filepath.Join(dir, "model-catalog.json")
	c := `{"pi":{"models":[{"id":"openrouter/deepseek/deepseek-v4.1-flash","price":{"in":1e-7,"out":4e-7,"cacheRead":2.5e-8}}]}}`
	if err := os.WriteFile(p, []byte(c), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPiSessionCost(t *testing.T) {
	got, ok := piSessionCost("testdata/pi-session.jsonl")
	if !ok || !near(got, fixtureTotal) {
		t.Fatalf("got %v %v want %v", got, ok, fixtureTotal)
	}
	if _, ok := piSessionCost("testdata/nope.jsonl"); ok {
		t.Fatal("missing file should not be ok")
	}
}

func TestPiSessionCostIncremental(t *testing.T) {
	p := copyFixture(t, t.TempDir(), "s.jsonl")
	if got, _ := piSessionCost(p); !near(got, fixtureTotal) {
		t.Fatalf("base %v", got)
	}
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"type":"message","message":{"usage":{"cost":{"total":0.5}}}}` + "\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"type":"message","message":{"usage":{"cost":{"total":0.25}}`); err != nil { // partial
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if got, _ := piSessionCost(p); !near(got, fixtureTotal+0.5) {
		t.Fatalf("grown %v", got)
	}
	if err := os.WriteFile(p, []byte(`{"type":"message","message":{"usage":{"cost":{"total":0.2}}}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, _ := piSessionCost(p); !near(got, 0.2) {
		t.Fatalf("truncated %v", got)
	}
}

func TestFindPiSession(t *testing.T) {
	dir := t.TempDir()
	p := copyFixture(t, dir, "sessions/--w--/2026_sid-1.jsonl")
	if got := findPiSession(dir, "sid-1"); got != p {
		t.Fatalf("got %q want %q", got, p)
	}
	if findPiSession(dir, "../x") != "" || findPiSession(dir, "nope") != "" {
		t.Fatal("expected no match")
	}
}

func TestPiSessionCostUnchangedSkipsRead(t *testing.T) {
	p := copyFixture(t, t.TempDir(), "s.jsonl")
	if got, _ := piSessionCost(p); !near(got, fixtureTotal) {
		t.Fatalf("base %v", got)
	}
	if err := os.Chmod(p, 0); err != nil {
		t.Fatal(err)
	}
	if got, ok := piSessionCost(p); !ok || !near(got, fixtureTotal) {
		t.Fatalf("unchanged file must return the cached sum without opening: %v %v", got, ok)
	}
}

func TestFindPiSessionCachesMiss(t *testing.T) {
	dir := t.TempDir()
	if findPiSession(dir, "sid-m") != "" {
		t.Fatal("expected miss")
	}
	p := copyFixture(t, dir, "sessions/--w--/2026_sid-m.jsonl")
	if findPiSession(dir, "sid-m") != "" {
		t.Fatal("miss should be cached within the TTL")
	}
	key := dir + "\x00sid-m"
	piCache.Lock()
	piCache.sids[key] = sidEntry{at: time.Now().Add(-2 * sidMissTTL)}
	piCache.Unlock()
	if got := findPiSession(dir, "sid-m"); got != p {
		t.Fatalf("expired miss should re-glob: %q", got)
	}
}

func TestCatalogPricesCached(t *testing.T) {
	p := writeCatalog(t, t.TempDir())
	if got := catalogPrices(p); len(got) != 1 {
		t.Fatalf("first %+v", got)
	}
	piCache.Lock()
	e := piCache.catalog[p]
	e.prices = map[string]PiPrice{"sentinel": {}}
	piCache.catalog[p] = e
	piCache.Unlock()
	if _, ok := catalogPrices(p)["sentinel"]; !ok {
		t.Fatal("unchanged file should reuse the cached parse")
	}
}

func TestPiPrices(t *testing.T) {
	cat := writeCatalog(t, t.TempDir())
	workers := map[string]PiUpstream{
		"old": {Provider: "Old", PaneModel: "openrouter/deepseek/deepseek-v4.1-flash", At: 1},
		"new": {Provider: "Novita", Model: "deepseek/deepseek-v4.1-flash", At: 9},
		"oth": {Provider: "Other", Model: "x/unpriced", At: 5},
	}
	got := piPrices(piRows(), cat, workers)
	if len(got) != 2 {
		t.Fatalf("rows %+v", got)
	}
	p := got[0]
	if p.ID != "openrouter/deepseek/deepseek-v4.1-flash" || len(p.DefaultFor) != 2 ||
		p.DefaultFor[0] != "trivial" || p.DefaultFor[1] != "standard" {
		t.Fatalf("default row %+v", p)
	}
	if p.In == nil || !near(*p.In, 0.1) || !near(*p.Out, 0.4) || !near(*p.CacheRead, 0.025) {
		t.Fatalf("prices %+v", p)
	}
	if p.Provider != "Novita" {
		t.Fatalf("provider %q", p.Provider)
	}
	u := got[1]
	if u.ID != "openrouter/x/unpriced" || u.In != nil || u.Provider != "Other" {
		t.Fatalf("unpriced %+v", u)
	}
	if nocat := piPrices(piRows(), filepath.Join(t.TempDir(), "none"), nil); len(nocat) != 2 || nocat[0].In != nil {
		t.Fatalf("no catalog %+v", nocat)
	}
}

func piSnap() *Snapshot {
	pi := &EngineBudget{Workers: map[string]PiUpstream{"feat/a": {Provider: "Novita", Crew: "c1", At: 3}}}
	worker := func(branch, engine, sid string) map[string]any {
		w := map[string]any{"branch": branch, "engine": engine}
		if sid != "" {
			w["engine_session"] = sid
		}
		return w
	}
	crew := "c1"
	return &Snapshot{
		Settings: SettingsSection{Rows: piRows()},
		Budget:   BudgetSection{Report: &BudgetReport{Engines: map[string]*EngineBudget{"pi": pi}}},
		Roster: RosterSection{Crews: []RosterCrew{
			{ID: "c1", Workers: []map[string]any{worker("feat/a", "pi", "sid-1"), worker("feat/c", "claude", "sid-1")}},
			{ID: "c2", Workers: []map[string]any{worker("feat/a", "pi", "sid-gone")}},
		}},
		Runs: RunsSection{Retro: &RetroReport{Rows: []RetroRow{
			{Crew: &crew, Branch: "feat/a", Engine: "pi"},
			{Crew: &crew, Branch: "feat/c", Engine: "claude"},
		}}},
	}
}

func TestEnrichPi(t *testing.T) {
	dir := t.TempDir()
	copyFixture(t, dir, "sessions/--w--/2026_sid-1.jsonl")
	paths := PiPaths{AgentDir: dir, Catalog: writeCatalog(t, t.TempDir())}
	snap := piSnap()
	EnrichPi(snap, paths)
	EnrichPi(snap, paths) // idempotent

	w := snap.Budget.Report.PiWorkers
	if len(w) != 2 {
		t.Fatalf("workers %+v", w)
	}
	a := w[PiWorkerKey{"c1", "feat/a"}]
	if a.Provider != "Novita" || a.CostUSD == nil || !near(*a.CostUSD, fixtureTotal) {
		t.Fatalf("c1 a %+v", a)
	}
	if b := w[PiWorkerKey{"c2", "feat/a"}]; b.CostUSD != nil || b.Provider != "" {
		t.Fatalf("c2 a should have no cost or c1's provider: %+v", b)
	}
	if _, ok := w[PiWorkerKey{"c1", "feat/c"}]; ok {
		t.Fatal("claude worker leaked in")
	}
	rows := snap.Runs.Retro.Rows
	if rows[0].Pi == nil || !near(*rows[0].Pi.CostUSD, fixtureTotal) || rows[1].Pi != nil {
		t.Fatalf("retro %+v %+v", rows[0].Pi, rows[1].Pi)
	}
	if len(snap.Budget.Report.PiPrices) != 2 {
		t.Fatalf("prices %+v", snap.Budget.Report.PiPrices)
	}

	rep := snap.Budget.Report
	snap.Budget.Report = nil
	EnrichPi(snap, paths)
	if rep.PiWorkers == nil {
		t.Fatal("old report must not be touched")
	}
	if snap.Runs.Retro.Rows[0].Pi == nil {
		t.Fatal("nil report does no enrichment, leaving retro as is")
	}
}

func TestEnrichPiNilCrewMatch(t *testing.T) {
	dir := t.TempDir()
	copyFixture(t, dir, "sessions/--w--/2026_sid-1.jsonl")
	snap := piSnap()
	snap.Roster.Crews = snap.Roster.Crews[:1]
	snap.Runs.Retro.Rows = []RetroRow{{Branch: "feat/a", Engine: "pi"}}
	EnrichPi(snap, PiPaths{AgentDir: dir, Catalog: filepath.Join(dir, "none")})
	if snap.Runs.Retro.Rows[0].Pi == nil {
		t.Fatal("unique branch should match a nil crew")
	}
}
