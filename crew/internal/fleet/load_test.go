package fleet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/clock"
	"github.com/noamsto/dispatcher/crew/internal/git"
	"github.com/noamsto/dispatcher/crew/internal/supctl/supctltest"
	"github.com/noamsto/dispatcher/crew/internal/tmux/tmuxtest"
)

const loadNow = 1700000000

type loadFixture struct {
	t     *testing.T
	root  string
	panes []string
	env   map[string]string
	cmds  map[string]string
	opts  LoadOptions
}

func newLoadFixture(t *testing.T) *loadFixture {
	t.Helper()
	f := &loadFixture{t: t, root: t.TempDir(), env: map[string]string{}, cmds: map[string]string{"nproc": "4"}}
	f.opts = LoadOptions{
		Getenv:   func(k string) string { return f.env[k] },
		Registry: filepath.Join(f.root, "registry"),
		Tmux: &tmuxtest.Fake{Func: func(args []string) (string, error) {
			if len(args) > 1 && args[0] == "list-panes" && args[1] == "-a" {
				return strings.Join(f.panes, "\n"), nil
			}
			return "", tmuxtest.ErrNoServer
		}},
		Git:        git.Exec{},
		Clock:      clock.Clock{Now: func() time.Time { return time.Unix(loadNow, 0) }},
		BudgetFile: filepath.Join(f.root, "engine-budget.json"),
		Cmd: func(_ context.Context, name string, args ...string) (string, error) {
			if out, ok := f.cmds[strings.Join(append([]string{name}, args...), " ")]; ok {
				return out, nil
			}
			return "", errors.New("no such command")
		},
	}
	f.env["DISPATCH_LOADAVG_FILE"] = filepath.Join(f.root, "loadavg")
	f.loadavg("0.00 0.00 0.00 1/1 1\n")
	return f
}

func (f *loadFixture) loadavg(s string) {
	f.t.Helper()
	if err := os.WriteFile(f.env["DISPATCH_LOADAVG_FILE"], []byte(s), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

// pane adds one list-panes row.
func (f *loadFixture) pane(cmd, name, branch, role, path string) {
	f.paneIn(cmd, name, branch, role, path, "")
}

// paneIn is pane with the window's @crew_dir stamp.
func (f *loadFixture) paneIn(cmd, name, branch, role, path, crewDir string) {
	f.panes = append(f.panes, strings.Join([]string{cmd, name, branch, role, path, "0", "", crewDir}, "\x1f"))
}

// worktree makes a directory whose WORKER_TASK.md carries tier ("" writes none).
func (f *loadFixture) worktree(name, tier string) string {
	f.t.Helper()
	dir := filepath.Join(f.root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		f.t.Fatal(err)
	}
	if tier != "" {
		if err := os.WriteFile(filepath.Join(dir, "WORKER_TASK.md"), []byte("tier: "+tier+"\nkind: implement\n"), 0o644); err != nil {
			f.t.Fatal(err)
		}
	}
	return dir
}

// repo makes a git repo with a bus of lines and returns its checkout.
func (f *loadFixture) repo(name, tier string, lines ...string) string {
	f.t.Helper()
	dir := f.worktree(name, tier)
	if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
		f.t.Skipf("git init: %v\n%s", err, out)
	}
	bus := filepath.Join(dir, ".git", "crew")
	if err := os.MkdirAll(bus, 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bus, "events.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		f.t.Fatal(err)
	}
	return dir
}

func (f *loadFixture) budgetCache(body string) {
	f.t.Helper()
	if err := os.WriteFile(f.opts.BudgetFile, []byte(body), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *loadFixture) load(req LoadRequest) (LoadDoc, int, string, string) {
	f.t.Helper()
	req.JSON = true
	var stdout, stderr bytes.Buffer
	code := Load(context.Background(), req, &stdout, &stderr, f.opts)
	var doc LoadDoc
	if stdout.Len() > 0 {
		if err := json.Unmarshal(stdout.Bytes(), &doc); err != nil {
			f.t.Fatalf("stdout is not a LoadDoc: %v\n%s", err, stdout.String())
		}
	}
	return doc, code, stdout.String(), stderr.String()
}

func TestLoadTierWeights(t *testing.T) {
	f := newLoadFixture(t)
	for _, tc := range []struct{ name, tier string }{
		{"amber", "trivial"}, {"birch", "standard"}, {"cedar", "deep"}, {"dune", ""}, {"elm", "wat"},
	} {
		f.pane("claude", tc.name, "feat/"+tc.name, "", f.worktree("wt-"+tc.name, tc.tier))
	}
	doc, code, _, _ := f.load(LoadRequest{Budget: new(20)})
	if code != ExitFits {
		t.Fatalf("exit %d", code)
	}
	weights := map[string]int{}
	tiers := map[string]string{}
	for _, l := range doc.Leads {
		weights[l.Name], tiers[l.Name] = l.Weight, l.Tier
	}
	want := map[string]int{"amber": 1, "birch": 2, "cedar": 3, "dune": 2, "elm": 2}
	for n, w := range want {
		if weights[n] != w {
			t.Errorf("%s weighs %d, want %d (%v)", n, weights[n], w, weights)
		}
	}
	if tiers["dune"] != "standard" || tiers["amber"] != "trivial" || tiers["cedar"] != "deep" {
		t.Errorf("tiers %v", tiers)
	}
	if doc.Weight != 10 || doc.Free == nil || *doc.Free != 10 || doc.Budget != 20 || doc.Pending != 0 {
		t.Errorf("doc %+v", doc)
	}
	if doc.Leads[0].Name != "cedar" {
		t.Errorf("heaviest first, got %v", doc.Leads)
	}
}

func TestLoadSkipsWhatIsNotALiveLead(t *testing.T) {
	f := newLoadFixture(t)
	live := f.worktree("wt-live", "deep")
	f.pane("claude", "amber", "feat/1-a", "", live)
	f.pane("claude", "amber", "feat/1-a", "reviewer", live)
	f.pane("claude", "amber", "feat/1-a", "plan-critic", live)
	f.pane("claude", "birch", "feat/2-b", "lead", f.worktree("wt-lead", "trivial"))
	f.pane("fish", "cedar", "feat/3-c", "", live)
	f.pane("claude", "", "", "", live)
	f.pane("claude", "dune", "feat/4-d", "", filepath.Join(f.root, "gone"))
	f.pane("claude", "elm", "feat/5-e", "", live+" (deleted)")
	f.pane("pi", "fern", "feat/6-f", "", f.worktree("wt-pi", "standard"))
	f.pane(".claude-wrapped", "gale", "feat/7-g", "", f.worktree("wt-wrapped", "trivial"))

	doc, _, _, _ := f.load(LoadRequest{Budget: new(20)})
	var names []string
	for _, l := range doc.Leads {
		names = append(names, l.Name)
	}
	if got := strings.Join(names, ","); got != "amber,fern,birch,gale" {
		t.Errorf("leads %s, want amber,fern,birch,gale", got)
	}
	if doc.Weight != 3+2+1+1 {
		t.Errorf("weight %d", doc.Weight)
	}
}

func TestLoadFinishedLeadsCountZero(t *testing.T) {
	f := newLoadFixture(t)
	wt := f.repo("repo", "deep",
		`{"ts":1,"kind":"status","from":"worker:feat/amber-x#s1","body":{"state":"working"}}`,
		`{"ts":2,"kind":"status","from":"worker:feat/amber-x#s1","body":{"state":"done"}}`,
		`{"ts":3,"kind":"status","from":"worker:feat/birch-x#s2","body":{"state":"pr_open"}}`,
		`{"ts":4,"kind":"msg","from":"worker:feat/birch-x#s2","body":{"state":"done"}}`,
		`{"ts":5,"kind":"status","from":"worker:feat/cedar-x#s3","body":"junk"}`,
		`{"ts":6,"kind":"status","from":"worker:feat/cedar-x#s3","body":{"state":"failed"}}`,
		`{"ts":7,"kind":"status","from":"worker:feat/dune-x#s4","body":{"state":"exited"}}`,
		`{"ts":8,"kind":"status","from":"worker:feat/elm-x#s5","body":{"state":"reaped"}}`,
		`{"ts":9,"kind":"status","from":"worker:feat/fern-x#s6","body":{"state":"done"}}`,
		`{"ts":10,"kind":"status","from":"worker:feat/fern-x#s7","body":"junk"}`,
		`{"ts":11,"kind":"status","from":"dispatcher:c1","body":{"state":"done"}}`,
	)
	for _, n := range []string{"amber", "birch", "cedar", "dune", "elm", "fern", "gale"} {
		f.pane("claude", n, "feat/"+n+"-x", "", wt)
	}
	doc, _, _, _ := f.load(LoadRequest{Budget: new(20)})
	var names []string
	for _, l := range doc.Leads {
		names = append(names, l.Name)
	}
	// fern's newest row has no state, which replaces its earlier done.
	if got := strings.Join(names, ","); got != "birch,fern,gale" {
		t.Errorf("live leads %s, want birch,fern,gale", got)
	}
	if doc.Leads[0].Repo != "repo" {
		t.Errorf("repo %q", doc.Leads[0].Repo)
	}
}

// A finished worker whose directory outlived its worktree weighs nothing: its
// bus is read through the window's @crew_dir stamp. An unfinished one still weighs.
func TestLoadFinishedLeadWithoutWorktreeCountsZero(t *testing.T) {
	f := newLoadFixture(t)
	repo := f.repo("repo", "deep",
		`{"ts":1,"kind":"status","from":"worker:feat/amber-x#s1","body":{"state":"done"}}`,
		`{"ts":2,"kind":"status","from":"worker:feat/birch-x#s2","body":{"state":"working"}}`,
	)
	crewDir := filepath.Join(repo, ".git", "crew")
	husk := f.worktree("husk-amber", "deep")
	husk2 := f.worktree("husk-birch", "deep")
	f.paneIn("claude", "amber", "feat/amber-x", "", husk, crewDir)
	f.paneIn("claude", "birch", "feat/birch-x", "", husk2, crewDir)
	doc, _, _, _ := f.load(LoadRequest{Budget: new(20)})
	if len(doc.Leads) != 1 || doc.Leads[0].Name != "birch" || doc.Weight != 3 {
		t.Errorf("leads %+v weight %d, want only birch at 3", doc.Leads, doc.Weight)
	}
}

func TestLoadPaneInWorktreeSubdirectoryWeighsItsTier(t *testing.T) {
	f := newLoadFixture(t)
	wt := f.repo("repo", "deep")
	sub := filepath.Join(wt, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	f.pane("claude", "amber", "feat/a", "", sub)
	doc, _, _, _ := f.load(LoadRequest{Budget: new(20)})
	if doc.Weight != 3 {
		t.Errorf("weight %d, want 3", doc.Weight)
	}
}

func TestLoadAverageAgainstCores(t *testing.T) {
	f := newLoadFixture(t)
	for _, tc := range []struct {
		avg  string
		over bool
		why  string
	}{
		{"4.50 3.00 2.00 1/1 1\n", true, "1-minute load average 4.50 is above the 4 cores"},
		{"4.00 3.00 2.00 1/1 1\n", false, ""},
		{"9.00 3.00 2.00 1/1 1\n", true, "1-minute load average 9.00 is above the 4 cores"},
	} {
		f.loadavg(tc.avg)
		doc, code, _, stderr := f.load(LoadRequest{Budget: new(8), Add: 1})
		if doc.LoadOver != tc.over || doc.Cores == nil || *doc.Cores != 4 {
			t.Errorf("%q: %+v", tc.avg, doc)
		}
		if tc.over != (code == ExitRefused) || strings.TrimSpace(stderr) != tc.why {
			t.Errorf("%q: exit %d stderr %q", tc.avg, code, stderr)
		}
	}

	f.loadavg("garbage\n")
	doc, code, _, _ := f.load(LoadRequest{Budget: new(8), Add: 1})
	if code != ExitFits || doc.Load1 != nil || doc.Cores != nil || doc.LoadOver {
		t.Errorf("garbage load average: exit %d %+v", code, doc)
	}

	f.loadavg("4.50 3.00 2.00 1/1 1\n")
	delete(f.cmds, "nproc")
	doc, code, _, _ = f.load(LoadRequest{Budget: new(8), Add: 1})
	if code != ExitFits || doc.Cores != nil {
		t.Errorf("no core count must skip the check: exit %d %+v", code, doc)
	}
	f.cmds["sysctl -n hw.ncpu"] = "2"
	doc, code, _, _ = f.load(LoadRequest{Budget: new(8), Add: 1})
	if code != ExitRefused || doc.Cores == nil || *doc.Cores != 2 {
		t.Errorf("hw.ncpu fallback: exit %d %+v", code, doc)
	}
}

func TestLoadAverageSources(t *testing.T) {
	f := newLoadFixture(t)
	f.env["DISPATCH_LOADAVG_FILE"] = filepath.Join(f.root, "missing")
	f.cmds["sysctl -n vm.loadavg"] = "{ 7.25 1.00 1.00 }"
	doc, _, _, _ := f.load(LoadRequest{Budget: new(8)})
	if doc.Load1 == nil || *doc.Load1 != 7.25 || !doc.LoadOver {
		t.Errorf("sysctl fallback: %+v", doc)
	}
}

func TestLoadRefusalNamesTheHeaviestThree(t *testing.T) {
	f := newLoadFixture(t)
	for _, tc := range []struct{ name, tier string }{
		{"amber", "deep"}, {"birch", "deep"}, {"cedar", "trivial"}, {"dune", "trivial"},
	} {
		f.pane("claude", tc.name, "feat/"+tc.name, "", f.worktree("wt-"+tc.name, tc.tier))
	}
	_, code, stdout, stderr := f.load(LoadRequest{Budget: new(8), Add: 2})
	if code != ExitRefused {
		t.Fatalf("exit %d", code)
	}
	want := "live lead weight 8 + this standard dispatch (2) exceeds fleetBudget 8 — heaviest: amber (?, deep), birch (?, deep), cedar (?, trivial)"
	if strings.TrimSpace(stderr) != want {
		t.Errorf("why %q, want %q", stderr, want)
	}
	if !strings.HasPrefix(stdout, "{") {
		t.Errorf("--json keeps the document on stdout, got %q", stdout)
	}

	// Without --json the reason is stdout, and a trivial dispatch still fits.
	var out, errb bytes.Buffer
	code = Load(context.Background(), LoadRequest{Budget: new(10), Add: 3}, &out, &errb, f.opts)
	if code != ExitRefused || strings.TrimSpace(out.String()) != strings.Replace(want, "weight 8 + this standard dispatch (2) exceeds fleetBudget 8", "weight 8 + this deep dispatch (3) exceeds fleetBudget 10", 1) || errb.Len() != 0 {
		t.Errorf("exit %d stdout %q stderr %q", code, out.String(), errb.String())
	}
	code = Load(context.Background(), LoadRequest{Budget: new(10), Add: 1}, &out, &errb, f.opts)
	if code != ExitFits {
		t.Errorf("trivial dispatch at weight 8 of 10 should fit, exit %d", code)
	}
}

func TestLoadRefusalWithNoLeadsNamesNobody(t *testing.T) {
	f := newLoadFixture(t)
	_, code, _, stderr := f.load(LoadRequest{Budget: new(2), Add: 3})
	if code != ExitRefused || strings.TrimSpace(stderr) != "live lead weight 0 + this deep dispatch (3) exceeds fleetBudget 2" {
		t.Errorf("exit %d %q", code, stderr)
	}
}

// A fleet hold released in the last 120 s weighs as pending until its branch
// has a lead pane; a quota hold's release, an older release and a hold still
// waiting weigh nothing, and neither does a repo outside the registry.
func TestLoadPendingIsRecentlyReleasedFleetHolds(t *testing.T) {
	f := newLoadFixture(t)
	ms := func(agoS int64) int64 { return (loadNow - agoS) * 1000 }
	dir := f.repo("repo", "",
		fleetAddRow(ms(500), "c1", "deep", "feat/deep", "normal", 3),
		releaseRow(ms(60), "c1", "deep"),
		fleetAddRow(ms(500), "c1", "old", "feat/old", "normal", 2),
		releaseRow(ms(130), "c1", "old"),
		fleetAddRow(ms(500), "c1", "waiting", "feat/waiting", "normal", 1),
		holdRowJSON(ms(500), "c1", map[string]any{"id": "quota", "wait": map[string]any{"engine": "claude", "window": "5h", "resets_at": 1}, "task": map[string]any{"branch": "feat/quota"}}),
		releaseRow(ms(10), "c1", "quota"),
	)
	if doc, _, _, _ := f.load(LoadRequest{Budget: new(5)}); doc.Pending != 0 {
		t.Errorf("an unregistered repo weighs pending %d", doc.Pending)
	}
	if err := os.WriteFile(f.opts.Registry, []byte(filepath.Join(dir, ".git")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	doc, _, _, _ := f.load(LoadRequest{Budget: new(5)})
	if doc.Pending != 3 || doc.Free == nil || *doc.Free != 2 {
		t.Errorf("pending %d free %v, want 3 and 2", doc.Pending, doc.Free)
	}
	_, code, _, stderr := f.load(LoadRequest{Budget: new(5), Add: 3})
	if code != ExitRefused || strings.TrimSpace(stderr) != "live lead weight 0 + pending 3 + this deep dispatch (3) exceeds fleetBudget 5" {
		t.Errorf("exit %d %q", code, stderr)
	}
	f.pane("fish", "dune", "feat/deep", "", filepath.Join(f.root, "gone"))
	if doc, code, _, _ := f.load(LoadRequest{Budget: new(5), Add: 3}); doc.Pending != 0 || code != ExitFits {
		t.Errorf("with the branch's lead pane up: pending %d, exit %d", doc.Pending, code)
	}
}

func TestLoadBudgetZeroDisablesBothChecks(t *testing.T) {
	f := newLoadFixture(t)
	for _, n := range []string{"amber", "birch", "cedar", "dune"} {
		f.pane("claude", n, "feat/"+n, "", f.worktree("wt-"+n, "deep"))
	}
	f.loadavg("9.00 9.00 9.00 1/1 1\n")
	doc, code, _, stderr := f.load(LoadRequest{Budget: new(0), Add: 3})
	if code != ExitFits || stderr != "" {
		t.Errorf("exit %d %q", code, stderr)
	}
	if doc.Budget != 0 || doc.Free != nil || doc.Weight != 12 || !doc.LoadOver {
		t.Errorf("doc %+v", doc)
	}
}

func TestLoadOwnedBranchIsNoNewLead(t *testing.T) {
	f := newLoadFixture(t)
	for _, n := range []string{"amber", "birch", "cedar"} {
		f.pane("claude", n, "feat/"+n, "", f.worktree("wt-"+n, "deep"))
	}
	// A pane whose engine has died still owns its branch.
	f.pane("fish", "dune", "feat/dune", "", f.worktree("wt-dune", "deep"))
	// A role pane does not.
	f.pane("claude", "elm", "feat/elm", "reviewer", f.worktree("wt-elm", "deep"))
	for branch, want := range map[string]int{"feat/amber": ExitFits, "feat/dune": ExitFits, "feat/elm": ExitRefused, "feat/new": ExitRefused} {
		_, code, _, _ := f.load(LoadRequest{Budget: new(8), Add: 2, Own: []string{"feat/other", branch}})
		if code != want {
			t.Errorf("own %s: exit %d, want %d", branch, code, want)
		}
	}
	_, code, _, _ := f.load(LoadRequest{Budget: new(8), Add: 2})
	if code != ExitRefused {
		t.Errorf("no --own: exit %d", code)
	}
}

func TestLoadWithoutAddNeverRefuses(t *testing.T) {
	f := newLoadFixture(t)
	f.pane("claude", "amber", "feat/a", "", f.worktree("wt-a", "deep"))
	f.loadavg("9.00 9.00 9.00 1/1 1\n")
	_, code, _, _ := f.load(LoadRequest{Budget: new(1)})
	if code != ExitFits {
		t.Errorf("exit %d", code)
	}
}

func TestLoadBudgetSources(t *testing.T) {
	f := newLoadFixture(t)
	f.opts.Budget = func(context.Context) (int, error) { return 5, nil }
	if doc, _, _, _ := f.load(LoadRequest{}); doc.Budget != 5 {
		t.Errorf("settings budget %d", doc.Budget)
	}
	if doc, _, _, _ := f.load(LoadRequest{Budget: new(3)}); doc.Budget != 3 {
		t.Errorf("--budget %d", doc.Budget)
	}
	f.opts.Budget = func(context.Context) (int, error) { return 0, errors.New("boom") }
	_, code, _, stderr := f.load(LoadRequest{})
	if code != ExitError || !strings.Contains(stderr, "crew: fleet load: boom") {
		t.Errorf("exit %d %q", code, stderr)
	}
	// --budget never asks the settings.
	if _, code, _, _ := f.load(LoadRequest{Budget: new(3)}); code != ExitFits {
		t.Errorf("exit %d", code)
	}
}

func TestResolveBudget(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		settings string
		want     int
	}{
		{`{}`, 8}, {`{"fleetBudget":0}`, 0}, {`{"fleetBudget":1e1}`, 10}, {`{"fleetBudget":2.9}`, 2}, {`{"fleetBudget":99999999}`, 1000000},
	} {
		bin := filepath.Join(dir, "dispatch-config")
		if err := os.WriteFile(bin, []byte("#!/bin/sh\nprintf '%s\\n' '"+tc.settings+"'\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		got, err := ResolveBudget(context.Background(), bin, &bytes.Buffer{})
		if err != nil || got != tc.want {
			t.Errorf("%s: %d, %v; want %d", tc.settings, got, err, tc.want)
		}
	}
	if _, err := ResolveBudget(context.Background(), filepath.Join(dir, "absent"), &bytes.Buffer{}); err == nil {
		t.Error("a missing dispatch-config must error")
	}
}

// A helper that backgrounds a child holding the pipe must not keep the read
// past its deadline.
func TestStatusReadsBoundedByWaitDelay(t *testing.T) {
	sleep, _ := exec.LookPath("sleep")
	dir := t.TempDir()
	bin := filepath.Join(dir, "dispatch-config")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+sleep+" 30 &\nwait\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, run := range map[string]func(context.Context) error{
		"ResolveBudget": func(ctx context.Context) error { _, err := ResolveBudget(ctx, bin, io.Discard); return err },
		"runCmd":        func(ctx context.Context) error { _, err := runCmd(ctx, bin); return err },
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		start := time.Now()
		err := run(ctx)
		cancel()
		if err == nil || time.Since(start) > 5*time.Second {
			t.Errorf("%s: err %v after %v", name, err, time.Since(start))
		}
	}
}

func budgetJSON(fetchedAgo int, engines string) string {
	return fmt.Sprintf(`{"fetched_epoch":%d,"engines":%s}`, loadNow-fetchedAgo, engines)
}

func TestLoadBudgetCacheSummary(t *testing.T) {
	f := newLoadFixture(t)
	f.budgetCache(budgetJSON(60, fmt.Sprintf(`{
	  "claude": {"windows": {"7d": {"used_pct": 96.5, "resets_at": null}, "5h": {"used_pct": 99, "resets_at": %d}, "old": {"used_pct": 99, "resets_at": %d}, "low": {"used_pct": 40, "resets_at": null}}, "limit_reached": null},
	  "codex": {"windows": null, "limit_reached": {"rate_limit_reached_type": "primary"}},
	  "cursor": {"windows": {"month": {"used_pct": 10, "resets_at": 1}}, "limit_reached": {"reason": "cap", "resets_at": %d}},
	  "pi": {"anthropic": {"credit": 1}}
	}`, loadNow+100, loadNow-100, loadNow+100)))
	doc, _, _, _ := f.load(LoadRequest{Budget: new(8)})

	claude := doc.Engines["claude"]
	if claude.InBudget || strings.Join(claude.HotWindows, ",") != "5h,7d" || claude.LimitReached {
		t.Errorf("claude %+v (a window already reset is not hot)", claude)
	}
	if codex := doc.Engines["codex"]; codex.InBudget || !codex.LimitReached || len(codex.HotWindows) != 0 {
		t.Errorf("codex %+v", codex)
	}
	if grok := doc.Engines["grok"]; grok.InBudget || !grok.LimitReached {
		t.Errorf("grok %+v", grok)
	}
	if _, extra := doc.Engines["cursor"]; extra {
		t.Errorf("old cache key cursor leaked as its own engine: %+v", doc.Engines)
	}
	// pi holds only the credit estimate: no quota window, so no reading.
	if pi := doc.Engines["pi"]; !pi.InBudget || pi.LimitReached || pi.HotWindows == nil {
		t.Errorf("pi %+v", pi)
	}
	if doc.BudgetAgeS == nil || *doc.BudgetAgeS != 60 {
		t.Errorf("age %v", doc.BudgetAgeS)
	}
}

func TestHotWindowsWalksAgyPools(t *testing.T) {
	const now = int64(1_800_000_000)
	var en map[string]any
	// gemini is the cold pool and the only one with a limit object. claude_gpt
	// is the hot pool. A past 5h and an idle 5h are both at 99 and must not
	// join the hot name: the walk is the composite of the live 96 window.
	raw := `{
		"pools": {
			"gemini": {
				"windows": {
					"7d": {"used_pct": 10},
					"5h": {"used_pct": 99, "resets_at": 1799999999}
				},
				"limit_reached": {"reason": "7d remaining 0%"}
			},
			"claude_gpt": {
				"windows": {
					"7d": {"used_pct": 96},
					"5h": {"used_pct": 99, "idle": true}
				},
				"limit_reached": null
			}
		}
	}`
	if err := json.Unmarshal([]byte(raw), &en); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(hotWindows(en, now), ","); got != "claude_gpt:7d" {
		t.Fatalf("hot %q, want the 96 pool's composite claude_gpt:7d", got)
	}
	if !limitReached("agy", en, now) {
		t.Fatal("limitReached want true for the pool whose limit_reached is an object")
	}
	pools := en["pools"].(map[string]any)
	gemini := pools["gemini"].(map[string]any)
	gemini["limit_reached"] = nil
	if limitReached("agy", en, now) {
		t.Fatal("limitReached want false when no pool has a limit object")
	}
}

func TestLoadBudgetCacheReadsCursorAsGrok(t *testing.T) {
	f := newLoadFixture(t)
	f.budgetCache(budgetJSON(0, fmt.Sprintf(`{"cursor": {"windows": {"month": {"used_pct": 10, "resets_at": 1}}, "limit_reached": {"reason": "cap", "resets_at": %d}}}`, loadNow+100)))
	doc, _, _, _ := f.load(LoadRequest{Budget: new(8)})
	if grok := doc.Engines["grok"]; grok.InBudget || !grok.LimitReached {
		t.Errorf("cursor cache row as grok: %+v", grok)
	}
	if _, extra := doc.Engines["cursor"]; extra {
		t.Errorf("cursor leaked as its own engine: %+v", doc.Engines)
	}

	f.budgetCache(budgetJSON(0, fmt.Sprintf(`{"grok": {"limit_reached": {"reason": "cap", "resets_at": %d}}, "cursor": {"windows": {"month": {"used_pct": 10}}}}`, loadNow+100)))
	doc, _, _, _ = f.load(LoadRequest{Budget: new(8)})
	if grok := doc.Engines["grok"]; grok.InBudget || !grok.LimitReached {
		t.Errorf("grok should win over cursor: %+v", grok)
	}
}

func TestLoadBudgetCacheCursorLimitPastItsResetIsClear(t *testing.T) {
	f := newLoadFixture(t)
	f.budgetCache(budgetJSON(0, fmt.Sprintf(`{"cursor": {"limit_reached": {"reason": "cap", "resets_at": %d}}, "pi": {"limit_reached": {"reason": "credit"}}}`, loadNow-1)))
	doc, _, _, _ := f.load(LoadRequest{Budget: new(8)})
	if c := doc.Engines["grok"]; !c.InBudget {
		t.Errorf("grok %+v", c)
	}
	if p := doc.Engines["pi"]; p.InBudget || !p.LimitReached {
		t.Errorf("pi %+v", p)
	}
}

func TestLoadBudgetCacheUnknownFailsOpen(t *testing.T) {
	hot := `{"claude": {"windows": {"7d": {"used_pct": 99, "resets_at": null}}}}`
	for _, tc := range []struct {
		name  string
		cache string
		age   *int
	}{
		{"missing", "", nil},
		{"unparsable", "{not json", nil},
		{"no epoch", `{"engines": ` + hot + `}`, nil},
		{"epoch not a number", `{"fetched_epoch":"x","engines": ` + hot + `}`, nil},
		{"over 2h old", budgetJSON(7201, hot), new(7201)},
		{"over 300s ahead", budgetJSON(-301, hot), new(0)},
		{"null entry", budgetJSON(0, `{"claude": null}`), new(0)},
	} {
		f := newLoadFixture(t)
		if tc.cache != "" {
			f.budgetCache(tc.cache)
		}
		doc, code, _, _ := f.load(LoadRequest{Budget: new(8), Add: 1})
		if code != ExitFits {
			t.Errorf("%s: a blind cache must not refuse, exit %d", tc.name, code)
		}
		for _, name := range budgetEngines {
			if e := doc.Engines[name]; !e.InBudget || e.LimitReached || len(e.HotWindows) != 0 || e.HotWindows == nil {
				t.Errorf("%s: %s %+v, want in budget", tc.name, name, e)
			}
		}
		switch {
		case tc.age == nil && doc.BudgetAgeS != nil:
			t.Errorf("%s: age %d, want null", tc.name, *doc.BudgetAgeS)
		case tc.age != nil && (doc.BudgetAgeS == nil || *doc.BudgetAgeS != *tc.age):
			t.Errorf("%s: age %v, want %d", tc.name, doc.BudgetAgeS, *tc.age)
		}
	}
}

func TestLoadBudgetCacheAtTheEdgeOfTrust(t *testing.T) {
	hot := `{"claude": {"windows": {"7d": {"used_pct": 95, "resets_at": null}}}}`
	for _, ago := range []int{7200, -300} {
		f := newLoadFixture(t)
		f.budgetCache(budgetJSON(ago, hot))
		doc, _, _, _ := f.load(LoadRequest{Budget: new(8)})
		if doc.Engines["claude"].InBudget {
			t.Errorf("a cache %d s old is still trusted at its limit", ago)
		}
	}
}

func TestLoadJSONShape(t *testing.T) {
	f := newLoadFixture(t)
	var stdout bytes.Buffer
	Load(context.Background(), LoadRequest{JSON: true, Budget: new(8)}, &stdout, &bytes.Buffer{}, f.opts)
	var raw map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"budget", "weight", "pending", "free", "leads", "load1", "cores", "load_over", "engines", "budget_age_s"} {
		if _, ok := raw[k]; !ok {
			t.Errorf("missing key %s in %s", k, stdout.String())
		}
	}
	if leads, ok := raw["leads"].([]any); !ok || len(leads) != 0 {
		t.Errorf("leads must be an empty array, got %v", raw["leads"])
	}
}

func TestLoadTextOutput(t *testing.T) {
	f := newLoadFixture(t)
	f.pane("claude", "amber", "feat/a", "", f.worktree("wt-a", "deep"))
	var out bytes.Buffer
	if code := Load(context.Background(), LoadRequest{Budget: new(8)}, &out, &bytes.Buffer{}, f.opts); code != ExitFits {
		t.Fatalf("exit %d", code)
	}
	for _, want := range []string{"fleetBudget 8  live lead weight 3  pending 0  free 5", "load 0.00 on 4 cores", "amber", "feat/a"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in\n%s", want, out.String())
		}
	}
}

func TestLoadCleansWorkerText(t *testing.T) {
	f := newLoadFixture(t)
	f.pane("claude", "a\x1b]0;x\acd", "feat/\x1b[2Jb", "", f.worktree("wt-a", "deep"))
	doc, _, _, _ := f.load(LoadRequest{Budget: new(8)})
	if l := doc.Leads[0]; l.Name != "a?]0;x?cd" || l.Branch != "feat/?[2Jb" {
		t.Errorf("lead %+v", l)
	}
	_, _, stdout, _ := f.load(LoadRequest{Budget: new(8)})
	if strings.Contains(stdout, "\x1b") {
		t.Errorf("escape in %q", stdout)
	}
}

func TestLoadTierOnlyFromARegularFile(t *testing.T) {
	f := newLoadFixture(t)
	dir := f.worktree("wt-a", "")
	// A directory and a symlink to a device are not task docs; reading either
	// must neither hang nor weigh deep.
	if err := os.Mkdir(filepath.Join(dir, "WORKER_TASK.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, w := tierOf(dir); w != 2 {
		t.Errorf("directory weighs %d", w)
	}
	dev := f.worktree("wt-b", "")
	if err := os.Symlink("/dev/zero", filepath.Join(dev, "WORKER_TASK.md")); err != nil {
		t.Fatal(err)
	}
	if _, w := tierOf(dev); w != 2 {
		t.Errorf("device weighs %d", w)
	}
}

func TestLoadLeadPaneRunsEngine(t *testing.T) {
	stamp, pid, kill := supctltest.Fixture(t)
	tests := []struct {
		name  string
		cmd   string
		pid   int
		stamp string
		stale bool
		want  int
	}{
		{"engine command", "claude", pid, "", false, 1},
		{"crew with live stamp", "crew", pid, stamp, false, 1},
		{"crew with copied stamp", "crew", pid + 1, stamp, false, 0},
		{"crew without stamp", "crew", pid, "", false, 0},
		{"crew with stale stamp", "crew", pid, stamp, true, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.stale {
				kill()
			}
			f := newLoadFixture(t)
			f.panes = append(f.panes, strings.Join([]string{tt.cmd, "amber", "feat/1-a", "", f.worktree("wt", "standard"), strconv.Itoa(tt.pid), tt.stamp}, "\x1f"))
			doc, _, _, _ := f.load(LoadRequest{Budget: new(20)})
			if len(doc.Leads) != tt.want {
				t.Errorf("leads %d, want %d", len(doc.Leads), tt.want)
			}
		})
	}
}

// A row in the format before the pane pid and stamp were appended is a pane
// with neither: an engine by its command only.
func TestLoadLeadPaneOldShapeRow(t *testing.T) {
	for cmd, want := range map[string]int{"claude": 1, "crew": 0} {
		f := newLoadFixture(t)
		f.panes = append(f.panes, strings.Join([]string{cmd, "amber", "feat/1-a", "", f.worktree("wt", "standard")}, "\x1f"))
		doc, _, _, _ := f.load(LoadRequest{Budget: new(20)})
		if len(doc.Leads) != want {
			t.Errorf("%s: leads %d, want %d", cmd, len(doc.Leads), want)
		}
	}
}

func TestLoadBudgetAgyInBudgetUntilEveryPoolIsExhausted(t *testing.T) {
	for _, tc := range []struct {
		name, pools string
		inBudget    bool
		hot         []string
	}{
		{"one hot pool leaves room", `{"gemini": {"windows": {"7d": {"used_pct": 97}}}, "claude_gpt": {"windows": {"7d": {"used_pct": 10}}}}`, true, []string{"gemini:7d"}},
		{"every pool hot", `{"gemini": {"windows": {"7d": {"used_pct": 97}}}, "claude_gpt": {"windows": {"7d": {"used_pct": 98}}}}`, false, []string{"claude_gpt:7d", "gemini:7d"}},
		{"hot pool beside a limited one", `{"gemini": {"windows": {"7d": {"used_pct": 97}}}, "claude_gpt": {"windows": {"7d": {"used_pct": 10}}, "limit_reached": {"reason": "cap"}}}`, false, []string{"gemini:7d"}},
		{"idle window at 100% still exhausts like dispatch.sh", `{"gemini": {"windows": {"5h": {"used_pct": 100, "idle": true}}}, "claude_gpt": {"windows": {"7d": {"used_pct": 98}}}}`, false, []string{"claude_gpt:7d"}},
		{"no pools", `{}`, true, []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newLoadFixture(t)
			f.budgetCache(budgetJSON(0, `{"agy": {"pools": `+tc.pools+`}}`))
			doc, _, _, _ := f.load(LoadRequest{Budget: new(8)})
			a := doc.Engines["agy"]
			if a.InBudget != tc.inBudget || !slices.Equal(a.HotWindows, tc.hot) {
				t.Errorf("agy %+v, want in_budget %v hot %v", a, tc.inBudget, tc.hot)
			}
		})
	}
}

func TestFarLoadKeepsAgyHotWindows(t *testing.T) {
	var l farLoad
	raw := `{"engines":{"agy":{"in_budget":true,"hot_windows":["gemini:7d","claude_gpt:7d"],"limit_reached":false}}}`
	if err := json.Unmarshal([]byte(raw), &l); err != nil {
		t.Fatal(err)
	}
	got := l.project().Engines["agy"].HotWindows
	if !slices.Equal(got, []string{"gemini:7d", "claude_gpt:7d"}) {
		t.Errorf("hot windows %q, want both kept across the far wire", got)
	}
}

func TestConfigJSONMemoIsScopedToItsContext(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dispatch-config")
	count := filepath.Join(dir, "count")
	script := "#!/bin/sh\necho x >> " + count + "\nprintf '{}\\n'\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	runs := func() int {
		b, _ := os.ReadFile(count)
		return strings.Count(string(b), "x")
	}
	ctx := withConfigMemo(context.Background())
	for range 3 {
		if _, err := configJSON(ctx, bin, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	if got := runs(); got != 1 {
		t.Fatalf("runs within one pass = %d, want 1", got)
	}
	if _, err := configJSON(context.Background(), bin, io.Discard); err != nil {
		t.Fatal(err)
	}
	if got := runs(); got != 2 {
		t.Fatalf("a context without a memo must run it: runs = %d, want 2", got)
	}
}
