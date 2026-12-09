package ui

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"

	"github.com/noamsto/dispatcher/dash/internal/data"
)

func loadFullSnapshot(t *testing.T) data.Snapshot {
	t.Helper()
	raw, err := os.ReadFile("testdata/snapshot-full.json")
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	var snap data.Snapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		t.Fatalf("unmarshal fixture: %v", err)
	}
	return snap
}

func newTestRunsView(t *testing.T) runsView {
	t.Helper()
	return testRunsView(loadFullSnapshot(t), allLoaded)
}

func TestRunsDefaultSortIsTierEngineModel(t *testing.T) {
	v := newTestRunsView(t)
	if got := len(v.ratings); got != 3 {
		t.Fatalf("len(ratings) = %d, want 3", got)
	}
	want := []string{"deep", "standard", "trivial"}
	for i, w := range want {
		if v.ratings[i].Tier != w {
			t.Fatalf("ratings[%d].Tier = %q, want %q (full order: %+v)", i, v.ratings[i].Tier, w, v.ratings)
		}
	}
	if sortColumns[v.sortCol] != "tier" || v.desc {
		t.Fatalf("default sort = %q desc=%v, want tier asc", sortColumns[v.sortCol], v.desc)
	}
}

func TestRunsSortCyclingAndOrder(t *testing.T) {
	v := newTestRunsView(t)
	// s cycles tier -> engine -> model -> n -> pr% -> success -> burn.
	wantCycle := []string{"engine", "model", "n", "pr%", "success", "burn", "tier"}
	for _, want := range wantCycle {
		nv, _ := v.Update(keyRune('s'))
		v = nv.(runsView)
		if got := sortColumns[v.sortCol]; got != want {
			t.Fatalf("after s: sort column = %q, want %q", got, want)
		}
	}

	// Land on "n" and check ascending order: B(2) < C(4) < A(8).
	for sortColumns[v.sortCol] != "n" {
		nv, _ := v.Update(keyRune('s'))
		v = nv.(runsView)
	}
	wantAsc := []string{"standard", "trivial", "deep"} // n = 2, 4, 8
	for i, w := range wantAsc {
		if v.ratings[i].Tier != w {
			t.Fatalf("n asc[%d].Tier = %q, want %q", i, v.ratings[i].Tier, w)
		}
	}

	nv, _ := v.Update(keyRune('o'))
	v = nv.(runsView)
	if !v.desc {
		t.Fatalf("o did not flip to descending")
	}
	wantDesc := []string{"deep", "trivial", "standard"}
	for i, w := range wantDesc {
		if v.ratings[i].Tier != w {
			t.Fatalf("n desc[%d].Tier = %q, want %q", i, v.ratings[i].Tier, w)
		}
	}
}

func TestRunsRatingsMarkers(t *testing.T) {
	v := newTestRunsView(t)
	byTier := map[string]data.RatingGroup{}
	for _, g := range v.ratings {
		byTier[g.Tier] = g
	}

	deep := byTier["deep"]
	if got := renderAgg(deep.MergePct.K, deep.MergePct.N, optNumber(deep.MergePct.Value)); got != "87.5(7)" {
		t.Errorf("deep merge_pct marker = %q, want 87.5(7)", got)
	}
	if got := renderAgg(deep.N.K, deep.N.N, optNumber(deep.N.Value)); got != "8" {
		t.Errorf("deep n marker = %q, want 8 (no marker)", got)
	}

	standard := byTier["standard"]
	if got := renderAgg(standard.PrPct.K, standard.PrPct.N, optNumber(standard.PrPct.Value)); got != "100!" {
		t.Errorf("standard pr_pct marker = %q, want 100!", got)
	}
	if got := renderAgg(standard.MergePct.K, standard.MergePct.N, optNumber(standard.MergePct.Value)); got != "—" {
		t.Errorf("standard merge_pct marker = %q, want —", got)
	}

	trivial := byTier["trivial"]
	if got := renderAgg(trivial.BurnMedian.K, trivial.BurnMedian.N, optFmt1(trivial.BurnMedian.Value)); got != "0.8(3)!" {
		t.Errorf("trivial burn_median marker = %q, want 0.8(3)!", got)
	}
}

func TestRunsFocusSwitch(t *testing.T) {
	v := newTestRunsView(t)
	if v.focus != 0 {
		t.Fatalf("initial focus = %d, want 0 (ratings)", v.focus)
	}
	nv, _ := v.Update(keyRune('f'))
	v = nv.(runsView)
	if v.focus != 1 {
		t.Fatalf("after f: focus = %d, want 1 (runs list)", v.focus)
	}
	nv, _ = v.Update(keyRune('f'))
	v = nv.(runsView)
	if v.focus != 0 {
		t.Fatalf("after f f: focus = %d, want 0", v.focus)
	}
}

func TestRunsListNewestFirst(t *testing.T) {
	v := newTestRunsView(t)
	wantT0 := []int64{1789999500000, 1789998000000, 1789992000000, 1789990000000}
	if len(v.rows) != len(wantT0) {
		t.Fatalf("len(rows) = %d, want %d", len(v.rows), len(wantT0))
	}
	for i, want := range wantT0 {
		if v.rows[i].T0 != want {
			t.Fatalf("rows[%d].T0 = %d, want %d", i, v.rows[i].T0, want)
		}
	}
}

func TestRunsSelectionOnlyWhenListFocused(t *testing.T) {
	v := newTestRunsView(t)
	if sel := v.Selection(); sel != nil {
		t.Fatalf("Selection() with table focused = %+v, want nil", sel)
	}
	nv, _ := v.Update(keyRune('f'))
	v = nv.(runsView)
	sel, ok := v.Selection().(data.Run)
	if !ok {
		t.Fatalf("Selection() with list focused = %T, want data.Run", v.Selection())
	}
	if sel.Branch != "feat/584-crew-dash" || sel.T0 != 1789999500000 {
		t.Fatalf("Selection() = %+v, want the newest run row", sel)
	}
}

func TestRunsEnterOpensDetailAndEscReturns(t *testing.T) {
	v := newTestRunsView(t)
	nv, _ := v.Update(keyRune('f')) // focus the list
	v = nv.(runsView)

	nv, _ = v.Update(keyType(tea.KeyEnter))
	v = nv.(runsView)
	if !v.detail {
		t.Fatalf("enter did not open the detail pane")
	}
	out := v.View(80, 24)
	if !strings.Contains(out, "feat/584-crew-dash") {
		t.Fatalf("detail view missing branch header:\n%s", out)
	}
	if !strings.Contains(out, "deep/🧠 claude/opus") {
		t.Fatalf("detail view missing tier/engine/model:\n%s", out)
	}
	if !strings.Contains(out, "review · gate_thrash") {
		t.Fatalf("detail view missing a note's seam · tag line:\n%s", out)
	}

	nv, _ = v.Update(keyType(tea.KeyEsc))
	v = nv.(runsView)
	if v.detail {
		t.Fatalf("esc did not close the detail pane")
	}
}

func TestRunsDetailWrapsLongDetailWithinWidth(t *testing.T) {
	v := newTestRunsView(t)
	nv, _ := v.Update(keyRune('f'))
	v = nv.(runsView)
	nv, _ = v.Update(keyType(tea.KeyEnter))
	v = nv.(runsView)

	out := v.View(40, 24)
	for _, line := range strings.Split(out, "\n") {
		if w := ansi.StringWidth(line); w > 40 {
			t.Fatalf("detail line exceeds width 40 (%d): %q", w, line)
		}
	}
	if !strings.Contains(out, "eighty") {
		t.Fatalf("detail at width 40 should still contain a fragment of the long note (wrapped, not dropped):\n%s", out)
	}
}

func TestRunsEmptyStates(t *testing.T) {
	snap := loadFullSnapshot(t)
	snap.Runs.Retro.Rows = nil
	snap.Runs.Ratings = nil
	snap.Runs.RatingsGroups = nil
	v := testRunsView(snap, allLoaded)
	out := v.View(80, 24)
	if !strings.Contains(out, "no retro notes yet") {
		t.Errorf("empty retro should read \"no retro notes yet\":\n%s", out)
	}
	if !strings.Contains(out, "no runs swept for this repo yet") {
		t.Errorf("empty ratings should read \"no runs swept for this repo yet\":\n%s", out)
	}
}

func TestRunsSourceErrors(t *testing.T) {
	snap := loadFullSnapshot(t)
	retroErr := "exit 1"
	ratingsErr := "exit 2"
	snap.Runs.RetroError = &retroErr
	snap.Runs.RatingsError = &ratingsErr
	v := testRunsView(snap, allLoaded)
	out := v.View(80, 24)
	if !strings.Contains(out, "unavailable: exit 1") {
		t.Errorf("retro error should read unavailable: exit 1:\n%s", out)
	}
	if !strings.Contains(out, "unavailable: exit 2") {
		t.Errorf("ratings error should read unavailable: exit 2:\n%s", out)
	}
}

// TestRunsRatingsWrongShapeIsUnavailable checks that a wrong-shape (but
// valid) Ratings payload decode-fails, rather than silently rendering as "no
// runs swept". Unmarshaling into data.RunsSection directly (rather than
// setting RatingsError by hand) exercises the same decode path Collect uses.
func TestRunsRatingsWrongShapeIsUnavailable(t *testing.T) {
	var runs data.RunsSection
	raw := []byte(`{"retro":null,"retro_error":null,"ratings":{"groups":[]},"ratings_error":null}`)
	if err := json.Unmarshal(raw, &runs); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if runs.RatingsError == nil {
		t.Fatalf("expected the RunsSection decode itself to set RatingsError")
	}

	snap := loadFullSnapshot(t)
	snap.Runs = runs
	v := testRunsView(snap, allLoaded)
	out := v.View(80, 24)
	if !strings.Contains(out, "unavailable: unparseable crew rate output:") {
		t.Fatalf("wrong-shape ratings should read unavailable: unparseable crew rate output: ...:\n%s", out)
	}
}

// TestRunsRowTagInjectionIsCleaned checks that a retro note's Tag does not
// carry a raw terminal escape or bidi override into the aggregated tag
// summary tagCounts renders on the "Runs (newest first)" row list. The
// Ascii color profile makes the rendered frame itself style-free, so any
// surviving ESC/U+202E must have come from the (uncleaned) data.
func TestRunsRowTagInjectionIsCleaned(t *testing.T) {
	orig := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.Ascii)
	defer lipgloss.SetColorProfile(orig)

	snap := loadFullSnapshot(t)
	snap.Runs.Retro.Rows[0].Notes[0].Tag = "tag\x1b]0;x\x07\u202e"
	v := testRunsView(snap, allLoaded)
	out := v.View(80, 24)
	if strings.ContainsRune(out, 0x1b) {
		t.Errorf("rendered rows list contains a raw ESC from an injected tag:\n%q", out)
	}
	if strings.ContainsRune(out, 0x202e) {
		t.Errorf("rendered rows list contains U+202E from an injected tag:\n%q", out)
	}
}

// TestRunsNoteSeamInjectionIsCleaned checks that a retro note's Seam (and
// Tag) does not carry a raw terminal escape or bidi override from untrusted
// bus data into the rendered detail pane. The Ascii color profile makes the
// rendered frame itself style-free, so any surviving ESC/U+202E must have
// come from the (uncleaned) data.
func TestRunsNoteSeamInjectionIsCleaned(t *testing.T) {
	orig := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.Ascii)
	defer lipgloss.SetColorProfile(orig)

	snap := loadFullSnapshot(t)
	for i := range snap.Runs.Retro.Rows {
		for j := range snap.Runs.Retro.Rows[i].Notes {
			snap.Runs.Retro.Rows[i].Notes[j].Seam = "\x1b]0;pwned\x07seam\u202e"
			snap.Runs.Retro.Rows[i].Notes[j].Tag = "tag\x1b[31m\u202e"
		}
	}
	v := testRunsView(snap, allLoaded)
	nv, _ := v.Update(keyRune('f'))
	v = nv.(runsView)
	nv, _ = v.Update(keyType(tea.KeyEnter))
	v = nv.(runsView)
	out := v.View(80, 24)
	if strings.ContainsRune(out, 0x1b) {
		t.Errorf("rendered detail pane contains a raw ESC from an injected note:\n%q", out)
	}
	if strings.ContainsRune(out, 0x202e) {
		t.Errorf("rendered detail pane contains U+202E from an injected note:\n%q", out)
	}
}

const injectedErr = "boom\x1b]0;pwned\x07\x1b[31m\u202e"

func requireNoControl(t *testing.T, out string) {
	t.Helper()
	if strings.ContainsRune(out, 0x1b) {
		t.Errorf("output contains a raw ESC:\n%q", out)
	}
	if strings.ContainsRune(out, 0x07) {
		t.Errorf("output contains BEL:\n%q", out)
	}
	if strings.ContainsRune(out, 0x202e) {
		t.Errorf("output contains U+202E:\n%q", out)
	}
}

func TestRunsErrorLinesInjectionIsCleaned(t *testing.T) {
	orig := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.Ascii)
	defer lipgloss.SetColorProfile(orig)

	msg := injectedErr
	cases := map[string]func(*data.Snapshot){
		"retro":   func(s *data.Snapshot) { s.Runs.RetroError = &msg },
		"ratings": func(s *data.Snapshot) { s.Runs.RatingsError = &msg },
	}
	for name, set := range cases {
		t.Run(name, func(t *testing.T) {
			snap := loadFullSnapshot(t)
			set(&snap)
			out := testRunsView(snap, allLoaded).View(120, 24)
			requireNoControl(t, out)
			if !strings.Contains(out, "unavailable: boom") {
				t.Errorf("missing %q:\n%q", "unavailable: boom", out)
			}
		})
	}
}

func TestRunsBranchInjectionIsCleaned(t *testing.T) {
	orig := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.Ascii)
	defer lipgloss.SetColorProfile(orig)

	snap := loadFullSnapshot(t)
	for i := range snap.Runs.Retro.Rows {
		snap.Runs.Retro.Rows[i].Branch = "feat/inj\x1b]0;pwned\x07\x1b[31m\u202e"
	}
	v := testRunsView(snap, allLoaded)
	out := v.View(120, 24)
	if !strings.Contains(out, "feat/inj") {
		t.Fatalf("list should render the injected branch:\n%s", out)
	}
	requireNoControl(t, out)

	nv, _ := v.Update(keyRune('f'))
	v = nv.(runsView)
	nv, _ = v.Update(keyType(tea.KeyEnter))
	v = nv.(runsView)
	if !v.detail {
		t.Fatalf("enter should open the detail pane")
	}
	out = v.View(120, 24)
	if !strings.Contains(out, "feat/inj") {
		t.Fatalf("detail pane should render the injected branch:\n%s", out)
	}
	requireNoControl(t, out)
}

func TestRunsRowFieldsInjectionAreCleaned(t *testing.T) {
	orig := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.Ascii)
	defer lipgloss.SetColorProfile(orig)

	snap := loadFullSnapshot(t)
	for i := range snap.Runs.Retro.Rows {
		r := &snap.Runs.Retro.Rows[i]
		r.Tier, r.Engine, r.Model, r.Outcome = "t"+injectedErr, "e"+injectedErr, "m"+injectedErr, "o"+injectedErr
		crew := "c" + injectedErr
		r.Crew = &crew
	}
	for i := range snap.Runs.RatingsGroups {
		snap.Runs.RatingsGroups[i].Model = "m" + injectedErr
	}
	v := testRunsView(snap, allLoaded)
	requireNoControl(t, v.View(160, 40))

	nv, _ := v.Update(keyRune('f'))
	v = nv.(runsView)
	nv, _ = v.Update(keyType(tea.KeyEnter))
	v = nv.(runsView)
	requireNoControl(t, v.View(160, 40))
}

func TestRunsRepoColumnOnlyWhenMultipleRepos(t *testing.T) {
	str := func(s string) *string { return &s }
	snapWith := func(repos ...*string) data.Snapshot {
		snap := loadFullSnapshot(t)
		snap.Runs.Retro = &data.RetroReport{}
		for i, r := range repos {
			snap.Runs.Retro.Rows = append(snap.Runs.Retro.Rows, data.RetroRow{
				Kind: "run", Repo: r, Branch: "br" + string(rune('a'+i)), T0: int64(100 - i),
			})
		}
		return snap
	}
	render := func(snap data.Snapshot, w int) []string {
		lines := testRunsView(snap, allLoaded).rowsLines(w, 10)
		for i := range lines {
			lines[i] = ansi.Strip(lines[i])
		}
		return lines[1:] // drop the title
	}

	two := strings.Join(render(snapWith(str("/w/alpha"), str("/w/beta")), 100), "\n")
	for _, want := range []string{"alpha", "beta"} {
		if !strings.Contains(two, want) {
			t.Errorf("two repos: output lacks %q:\n%s", want, two)
		}
	}
	if strings.Contains(two, "/w/") {
		t.Errorf("two repos: label is not the base name:\n%s", two)
	}
	for name, snap := range map[string]data.Snapshot{
		"one repo": snapWith(str("/w/alpha"), str("/w/alpha")),
		"no repo":  snapWith(nil, nil),
		"single":   snapWith(str("/w/alpha")),
	} {
		if out := strings.Join(render(snap, 100), "\n"); strings.Contains(out, "alpha") {
			t.Errorf("%s: repo column shown:\n%s", name, out)
		}
	}

	t.Run("long path keeps the branch visible", func(t *testing.T) {
		long := str("/very/long/absolute/path/to/a-repository-with-a-long-name")
		for _, l := range render(snapWith(long, str("/w/beta")), 60) {
			if !strings.Contains(l, "br") {
				t.Errorf("branch cut off: %q", l)
			}
			if ansi.StringWidth(l) > 60 {
				t.Errorf("line wider than 60: %q", l)
			}
		}
	})

	t.Run("mixed nil and non-nil rows align", func(t *testing.T) {
		lines := render(snapWith(str("/w/alpha"), nil, str("/w/beta")), 100)
		if len(lines) != 3 {
			t.Fatalf("lines = %q", lines)
		}
		col := -1
		for _, l := range lines {
			at := strings.Index(l, "br")
			if col >= 0 && at != col {
				t.Errorf("branch column %d vs %d in %q", at, col, lines)
			}
			col = at
		}
	})
}
