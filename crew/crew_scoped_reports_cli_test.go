package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// crewReports is outsideReads plus a layout-2 crew "cr" that dispatched into two
// repos of distinct origin slugs, a ratings store with rows for those two repos
// and a third, and one retro note per dispatched run.
type crewReports struct {
	*outsideReads
	commonA, commonB string
}

func gitOrigin(t *testing.T, repo, url string) {
	t.Helper()
	if out, err := exec.Command("git", "-C", repo, "config", "remote.origin.url", url).CombinedOutput(); err != nil {
		t.Fatalf("git config: %v\n%s", err, out)
	}
}

func newCrewReports(t *testing.T) *crewReports {
	t.Helper()
	o := newOutsideReads(t)
	gitOrigin(t, o.c1Repo(), "https://github.com/acme/alpha.git")
	repoB, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", repoB, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	gitOrigin(t, repoB, "https://github.com/acme/beta.git")
	commonB := filepath.Join(repoB, ".git")

	log := fmt.Sprintf(`{"ts":1700000001000,"crew_id":"cr","kind":"dispatch","branch":"feat/a","repo":%[1]q,"engine":"claude","model":"opus","tier":"deep"}
{"ts":1700000002000,"crew_id":"cr","kind":"dispatch","branch":"feat/b","repo":%[2]q,"engine":"claude","model":"sonnet","tier":"standard"}
{"ts":1700000003000,"crew_id":"cr","kind":"status","from":"worker:feat/a#s1-1","to":"dispatcher:cr","body":{"state":"done"}}
{"ts":1700000004000,"crew_id":"cr","kind":"status","from":"worker:feat/b#s1-1","to":"dispatcher:cr","body":{"state":"done"}}
{"ts":1700000005000,"crew_id":"cr","kind":"msg","from":"worker:feat/a#s1-1","to":"retro:cr","body":"{\"seam\":\"review\",\"tag\":\"other\",\"detail\":\"note in alpha\"}"}
{"ts":1700000006000,"crew_id":"cr","kind":"msg","from":"worker:feat/b#s1-1","to":"retro:cr","body":"{\"seam\":\"review\",\"tag\":\"other\",\"detail\":\"note in beta\"}"}
{"ts":1700000007000,"crew_id":"cr","kind":"msg","from":"dispatcher:cr","to":"retro:cr","body":"{\"seam\":\"review\",\"tag\":\"other\",\"detail\":\"dispatcher note\"}"}
`, o.common, commonB)
	o.crew(t, "cr", nil, log)

	row := func(repo, id, model, tier string) string {
		return fmt.Sprintf(`{"repo":%q,"run_id":%q,"engine":"claude","model":%q,"tier":%q,"outcome":"merged","reached_pr":true,"time_to_pr_ms":600000,"pr_state":"MERGED","time_to_merge_ms":900000,"blocked_count":0,"swept_at":1}`+"\n", repo, id, model, tier)
	}
	store := row("acme/alpha", "a1", "opus", "deep") + row("acme/beta", "b1", "sonnet", "standard") + row("acme/gamma", "g1", "haiku", "trivial")
	dir := filepath.Join(os.Getenv("XDG_DATA_HOME"), "crew")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ratings.jsonl"), []byte(store), 0o644); err != nil {
		t.Fatal(err)
	}
	return &crewReports{outsideReads: o, commonA: o.common, commonB: commonB}
}

func (o *outsideReads) c1Repo() string { return o.repo }

func (c *crewReports) rateGroups(t *testing.T, out string) []map[string]any {
	t.Helper()
	var groups []map[string]any
	if err := json.Unmarshal([]byte(out), &groups); err != nil {
		t.Fatalf("rate --json: %v\n%s", err, out)
	}
	return groups
}

func models(groups []map[string]any) []string {
	var m []string
	for _, g := range groups {
		m = append(m, fmt.Sprint(g["model"]))
	}
	return m
}

func TestRateReportCrewOutsideRepo(t *testing.T) {
	c := newCrewReports(t)
	c.forms(t, "cr", []string{"rate", "--report", "--json"}, false, func(t *testing.T, out string) {
		if got := strings.Join(models(c.rateGroups(t, out)), ","); got != "opus,sonnet" {
			t.Errorf("models %q, want only the two dispatched repos' (opus,sonnet)", got)
		}
	})
	t.Run("text footer names the repos", func(t *testing.T) {
		out, errOut, code := c.run("rate", "--report", "--crew", "cr")
		if code != 0 || errOut != "" {
			t.Fatalf("code %d stderr %q", code, errOut)
		}
		if !strings.Contains(out, "Scoped to acme/alpha, acme/beta: 2 runs.") {
			t.Errorf("footer missing from\n%s", out)
		}
	})
}

func TestRateReportCrewWithoutRepoRowsIsEmpty(t *testing.T) {
	c := newCrewReports(t)
	// c3 has neither a home repo nor a dispatch row.
	out, errOut, code := c.run("rate", "--report", "--json", "--crew", "c3")
	if code != 0 || errOut != "" {
		t.Fatalf("code %d stderr %q", code, errOut)
	}
	if g := c.rateGroups(t, out); len(g) != 0 {
		t.Errorf("groups %v, want none for a crew that touched no repo", g)
	}
}

func TestRateCrewRefusals(t *testing.T) {
	h, _, _ := newRateCLI(t)
	for _, args := range [][]string{
		{"rate", "--crew", "c1"},
		{"rate", "--report", "--pooled", "--crew", "c1"},
		{"rate", "--report", "--json", "--crew", "c1", "--pooled"},
	} {
		out, errOut, code := h.run(args...)
		if code != 1 || out != "" || !strings.Contains(errOut, "crew: rate") {
			t.Errorf("%v: code %d stdout %q stderr %q, want a rate refusal", args, code, out, errOut)
		}
	}
}

func TestRetroReportCrewOutsideRepo(t *testing.T) {
	c := newCrewReports(t)
	c.forms(t, "cr", []string{"retro", "--report", "--json"}, false, func(t *testing.T, out string) {
		var r retroReport
		if err := json.Unmarshal([]byte(out), &r); err != nil {
			t.Fatalf("retro --json: %v\n%s", err, out)
		}
		repos := map[string]any{}
		for _, row := range r.Rows {
			repos[fmt.Sprint(row["branch"])] = row["repo"]
		}
		want := map[string]any{
			"feat/a":        filepath.Dir(c.commonA),
			"feat/b":        filepath.Dir(c.commonB),
			"dispatcher:cr": nil,
		}
		if fmt.Sprint(repos) != fmt.Sprint(want) {
			t.Errorf("repo by branch %v, want %v", repos, want)
		}
	})
}

func TestCrewScopedReportsStillRefuseOtherModesOutsideRepo(t *testing.T) {
	c := newCrewReports(t)
	for _, args := range [][]string{
		{"rate", "--pooled", "--crew", "cr"},
		{"rate", "--advise", "claude", "standard", "--crew", "cr"},
		{"rate", "--crew", "cr"},
		{"retro", "--draft", "--crew", "cr"},
		{"retro", "--sweep"},
		{"retro", "--all", "--crew", "cr"},
	} {
		out, errOut, code := c.run(args...)
		if code == 0 || out != "" || !strings.Contains(errOut, "crew:") {
			t.Errorf("%v: code %d stdout %q stderr %q, want a refusal", args, code, out, errOut)
		}
	}
	for _, args := range [][]string{
		{"rate", "--pooled"},
		{"rate", "--advise", "claude", "standard"},
		{"retro", "--draft"},
		{"retro", "--sweep"},
		{"retro", "--all"},
	} {
		t.Setenv("CREW_ID", "cr")
		out, errOut, code := c.run(args...)
		if code == 0 || out != "" || errOut != "crew: not in a git repo\n" {
			t.Errorf("%v with CREW_ID: code %d stdout %q stderr %q, want not in a git repo", args, code, out, errOut)
		}
	}
}

func TestCrewScopedReportsLayout1OutsideRepoStaysRepoLocal(t *testing.T) {
	c := newCrewReports(t)
	for _, cmd := range [][]string{{"rate", "--report"}, {"retro", "--report"}} {
		out, errOut, code := c.run(append(cmd, "--crew", "not-a-registered-crew")...)
		if code != 1 || out != "" || errOut != "crew: crew not-a-registered-crew is repo-local (layout 1); run from its repo\n" {
			t.Errorf("%v: code %d stdout %q stderr %q", cmd, code, out, errOut)
		}
	}
}

func TestRateReportCrewLayout1InsideRepoEqualsNoCrew(t *testing.T) {
	h, seed, store := newRateCLI(t)
	seed.dispatch("feat/x", 1000, nil)
	row := fmt.Sprintf(`{"repo":%q,"run_id":"r1","engine":"claude","model":"opus","tier":"deep","outcome":"merged","reached_pr":true,"time_to_pr_ms":600000,"pr_state":"MERGED","time_to_merge_ms":900000,"blocked_count":0,"swept_at":1}`+"\n", filepath.Base(h.repo))
	row += `{"repo":"acme/other","run_id":"r2","engine":"claude","model":"haiku","tier":"trivial","outcome":"merged","reached_pr":true,"time_to_pr_ms":600000,"pr_state":"MERGED","time_to_merge_ms":900000,"blocked_count":0,"swept_at":1}` + "\n"
	if err := os.MkdirAll(filepath.Dir(store), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store, []byte(row), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, mode := range [][]string{{"rate", "--report", "--json"}, {"rate", "--report"}} {
		want, wantErr, wantCode := h.run(mode...)
		got, gotErr, gotCode := h.run(append(mode, "--crew", "c1")...)
		if wantCode != 0 || gotCode != 0 || wantErr != "" || gotErr != "" || got != want || !strings.Contains(want, "opus") || strings.Contains(want, "haiku") {
			t.Errorf("%v: --crew c1 gave (%d, %q, %q), no --crew gave (%d, %q, %q)", mode, gotCode, got, gotErr, wantCode, want, wantErr)
		}
	}
}

func TestRateReportCrewKeepsADispatchedRepoThatNoLongerResolves(t *testing.T) {
	c := newCrewReports(t)
	gone := filepath.Join(t.TempDir(), "gonerepo")
	log := fmt.Sprintf(`{"ts":1700000001000,"crew_id":"cd","kind":"dispatch","branch":"feat/a","repo":%q,"engine":"claude","model":"opus","tier":"deep"}`+"\n",
		filepath.Join(gone, ".git"))
	c.crew(t, "cd", nil, log)
	row := `{"repo":"gonerepo","run_id":"x1","engine":"claude","model":"haiku","tier":"trivial","outcome":"merged","reached_pr":true,"time_to_pr_ms":600000,"pr_state":"MERGED","time_to_merge_ms":900000,"blocked_count":0,"swept_at":1}` + "\n"
	store := filepath.Join(os.Getenv("XDG_DATA_HOME"), "crew", "ratings.jsonl")
	f, err := os.OpenFile(store, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(row); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	out, errOut, code := c.run("rate", "--report", "--json", "--crew", "cd")
	if code != 0 || errOut != "" {
		t.Fatalf("code %d stderr %q", code, errOut)
	}
	if got := strings.Join(models(c.rateGroups(t, out)), ","); got != "haiku" {
		t.Errorf("models %q, want the deleted repo's store row (haiku)", got)
	}
}
