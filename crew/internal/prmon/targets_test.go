package prmon

import (
	"reflect"
	"strings"
	"testing"
)

func dispatch(crew, branch, worker, repo string, ts float64) map[string]any {
	row := map[string]any{"ts": ts, "crew_id": crew, "kind": "dispatch", "branch": branch}
	if worker != "" {
		row["worker_id"] = worker
	}
	if repo != "" {
		row["repo"] = repo
	}
	return row
}

func prOpen(crew, from, url string, ts float64) map[string]any {
	return map[string]any{
		"ts": ts, "crew_id": crew, "from": from, "to": "dispatcher:" + crew, "kind": "status",
		"body": map[string]any{"state": "pr_open", "pr_url": url},
	}
}

func origins(m map[string]string) (func(string) string, *int) {
	calls := 0
	return func(common string) string {
		calls++
		return m[common]
	}, &calls
}

func TestTargetsTwoRepos(t *testing.T) {
	var x Index
	x.Add([]map[string]any{
		dispatch("c1", "feat/a", "worker:feat/a#s1-1", "/a/.git", 1),
		dispatch("c1", "feat/b", "worker:feat/b#s1-1", "/b/.git", 2),
		prOpen("c1", "worker:feat/a#s1-1", "https://github.com/o/a/pull/7", 3),
		prOpen("c1", "worker:feat/b#s1-1", "https://github.com/O/B/pull/7", 4),
	}, "c1")
	origin, _ := origins(map[string]string{
		"/a/.git": "https://github.com/o/a.git",
		"/b/.git": "ssh://git@github.com/o/b.git",
	})
	got, skips := x.Targets(origin, "")
	if len(skips) != 0 {
		t.Fatalf("skips = %v", skips)
	}
	want := map[ID]Target{
		"o/a#7": {ID: "o/a#7", Repo: "o/a", Number: 7, URL: "https://github.com/o/a/pull/7", Worker: "worker:feat/a#s1-1", Common: "/a/.git"},
		"o/b#7": {ID: "o/b#7", Repo: "o/b", Number: 7, URL: "https://github.com/O/B/pull/7", Worker: "worker:feat/b#s1-1", Common: "/b/.git"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("targets = %+v\nwant %+v", got, want)
	}
}

func TestTargetsSkipsForeignRepoURL(t *testing.T) {
	var x Index
	x.Add([]map[string]any{
		dispatch("c1", "feat/a", "worker:feat/a#s1-1", "/a/.git", 1),
		prOpen("c1", "worker:feat/a#s1-1", "https://github.com/evil/other/pull/1", 2),
	}, "c1")
	origin, _ := origins(map[string]string{"/a/.git": "https://github.com/o/a.git"})
	got, skips := x.Targets(origin, "")
	if len(got) != 0 || len(skips) != 1 {
		t.Fatalf("targets = %v, skips = %v; want none and one skip", got, skips)
	}
}

func TestTargetsWorkerIDBeatsNewerBranchDispatch(t *testing.T) {
	var x Index
	x.Add([]map[string]any{
		dispatch("c1", "feat/a", "worker:feat/a#s1-1", "/a/.git", 1),
		dispatch("c1", "feat/a", "worker:feat/a#s2-1", "/b/.git", 5),
		prOpen("c1", "worker:feat/a#s1-1", "https://github.com/o/a/pull/7", 6),
	}, "c1")
	origin, _ := origins(map[string]string{
		"/a/.git": "https://github.com/o/a.git",
		"/b/.git": "https://github.com/o/b.git",
	})
	got, _ := x.Targets(origin, "")
	if got["o/a#7"].Common != "/a/.git" {
		t.Fatalf("targets = %+v", got)
	}
}

func TestTargetsBranchFallbackNewestWins(t *testing.T) {
	var x Index
	x.Add([]map[string]any{
		dispatch("c1", "feat/a", "worker:feat/a#s1-1", "/old/.git", 1),
		dispatch("c1", "feat/a", "worker:feat/a#s2-1", "/a/.git", 2),
		prOpen("c1", "worker:feat/a#s9-1", "https://github.com/o/a/pull/7", 3),
	}, "c1")
	origin, _ := origins(map[string]string{
		"/old/.git": "https://github.com/o/old.git",
		"/a/.git":   "https://github.com/o/a.git",
	})
	got, _ := x.Targets(origin, "")
	if got["o/a#7"].Common != "/a/.git" {
		t.Fatalf("targets = %+v", got)
	}
}

func TestTargetsFallbackCommonForRepolessDispatch(t *testing.T) {
	var x Index
	x.Add([]map[string]any{
		dispatch("c1", "feat/a", "worker:feat/a#s1-1", "", 1),
		prOpen("c1", "worker:feat/a#s1-1", "https://github.com/o/a/pull/7", 2),
	}, "c1")
	origin, _ := origins(map[string]string{"/fb/.git": "git@github.com:o/a.git"})
	if got, _ := x.Targets(origin, "/fb/.git"); got["o/a#7"].Common != "/fb/.git" {
		t.Fatalf("targets = %+v", got)
	}
	if got, skips := x.Targets(origin, ""); len(got) != 0 || len(skips) != 1 {
		t.Fatalf("no fallback: targets = %v, skips = %v", got, skips)
	}
}

func TestTargetsNoDispatchSkipped(t *testing.T) {
	var x Index
	x.Add([]map[string]any{prOpen("c1", "worker:feat/a#s1-1", "https://github.com/o/a/pull/7", 1)}, "c1")
	origin, _ := origins(nil)
	if got, skips := x.Targets(origin, "/fb/.git"); len(got) != 0 || len(skips) != 1 {
		t.Fatalf("targets = %v, skips = %v", got, skips)
	}
}

func TestTargetsNonGitHubOriginSkipped(t *testing.T) {
	var x Index
	x.Add([]map[string]any{
		dispatch("c1", "feat/a", "worker:feat/a#s1-1", "/a/.git", 1),
		prOpen("c1", "worker:feat/a#s1-1", "https://github.com/o/a/pull/7", 2),
	}, "c1")
	origin, _ := origins(map[string]string{"/a/.git": "https://gitlab.com/o/a.git"})
	if got, skips := x.Targets(origin, ""); len(got) != 0 || len(skips) != 1 {
		t.Fatalf("targets = %v, skips = %v", got, skips)
	}
}

func TestTargetsOtherCrewAndMalformedIgnored(t *testing.T) {
	var x Index
	x.Add([]map[string]any{
		dispatch("c2", "feat/a", "worker:feat/a#s1-1", "/a/.git", 1),
		prOpen("c2", "worker:feat/a#s1-1", "https://github.com/o/a/pull/7", 2),
		{"crew_id": "c1", "kind": "status", "from": "worker:x#s1-1", "body": "pr_open"},
		{"crew_id": "c1", "kind": "status", "from": "worker:x#s1-1", "body": map[string]any{"state": "pr_open", "pr_url": "https://example.com/o/a/pull/7"}},
		{"crew_id": "c1", "kind": "status", "from": "worker:x#s1-1", "body": map[string]any{"state": "pr_open", "pr_url": "https://github.com/o/a/pull/7/files"}},
		{"crew_id": "c1", "kind": "dispatch", "branch": 3},
		nil,
	}, "c1")
	dispatches, candidates := x.Size()
	if dispatches != 0 || candidates != 0 {
		t.Fatalf("Size = %d, %d; want 0, 0", dispatches, candidates)
	}
}

func TestTargetsNewestPROpenWins(t *testing.T) {
	var x Index
	x.Add([]map[string]any{
		dispatch("c1", "feat/a", "worker:feat/a#s1-1", "/a/.git", 1),
		dispatch("c1", "feat/a", "worker:feat/a#s2-1", "/a/.git", 2),
		prOpen("c1", "worker:feat/a#s1-1", "https://github.com/o/a/pull/7", 3),
		prOpen("c1", "worker:feat/a#s2-1", "https://github.com/o/a/pull/7", 4),
	}, "c1")
	origin, _ := origins(map[string]string{"/a/.git": "https://github.com/o/a.git"})
	if got, _ := x.Targets(origin, ""); got["o/a#7"].Worker != "worker:feat/a#s2-1" {
		t.Fatalf("targets = %+v", got)
	}
}

func TestTargetsCachesOnlySuccessfulOrigins(t *testing.T) {
	var x Index
	x.Add([]map[string]any{
		dispatch("c1", "feat/a", "worker:feat/a#s1-1", "/a/.git", 1),
		prOpen("c1", "worker:feat/a#s1-1", "https://github.com/o/a/pull/7", 2),
		dispatch("c1", "feat/b", "worker:feat/b#s1-1", "/b/.git", 3),
		prOpen("c1", "worker:feat/b#s1-1", "https://github.com/o/b/pull/8", 4),
	}, "c1")
	origin, calls := origins(map[string]string{"/a/.git": "https://github.com/o/a.git"})
	x.Targets(origin, "")
	if *calls != 2 {
		t.Fatalf("first scan: %d origin calls, want 2", *calls)
	}
	got, _ := x.Targets(origin, "")
	if *calls != 3 {
		t.Fatalf("second scan: %d origin calls, want 3 (only the failed one retried)", *calls)
	}
	if _, ok := got["o/b#8"]; ok {
		t.Fatalf("o/b#8 resolved without an origin: %v", got)
	}
}

func TestTargetsRetriedAfterTransientSkip(t *testing.T) {
	var x Index
	x.Add([]map[string]any{
		dispatch("c1", "feat/a", "worker:feat/a#s1-1", "/a/.git", 1),
		prOpen("c1", "worker:feat/a#s1-1", "https://github.com/o/a/pull/7", 2),
	}, "c1")
	m := map[string]string{}
	origin, _ := origins(m)
	if got, _ := x.Targets(origin, ""); len(got) != 0 {
		t.Fatalf("targets = %v", got)
	}
	m["/a/.git"] = "https://github.com/o/a.git\n"
	if got, _ := x.Targets(origin, ""); len(got) != 1 {
		t.Fatalf("targets = %v after origin recovered", got)
	}
}

func TestIndexReset(t *testing.T) {
	var x Index
	x.Add([]map[string]any{
		dispatch("c1", "feat/a", "worker:feat/a#s1-1", "/a/.git", 1),
		prOpen("c1", "worker:feat/a#s1-1", "https://github.com/o/a/pull/7", 2),
	}, "c1")
	if d, c := x.Size(); d != 1 || c != 1 {
		t.Fatalf("Size = %d, %d; want 1, 1", d, c)
	}
	x.Reset()
	if d, c := x.Size(); d != 0 || c != 0 {
		t.Fatalf("after Reset Size = %d, %d; want 0, 0", d, c)
	}
	origin, _ := origins(nil)
	got, skips := x.Targets(origin, "")
	if len(got) != 0 || len(skips) != 0 || strings.Contains(strings.Join(skips, ""), "o/a") {
		t.Fatalf("targets = %v, skips = %v", got, skips)
	}
}
