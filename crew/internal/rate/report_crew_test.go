package rate

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/git/gittest"
)

// crewReport runs `--report --crew` over a store of three repos for a crew that
// names repos (common dirs) alpha and beta.
func crewReport(t *testing.T, repos []string, json bool) (string, int) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ratings.jsonl")
	store := strings.Join([]string{
		mergedRow("acme/alpha", "a1", "claude", "opus", "deep", ""),
		mergedRow("acme/alpha", "a2", "claude", "opus", "deep", ""),
		mergedRow("acme/beta", "b1", "claude", "sonnet", "standard", ""),
		mergedRow("acme/gamma", "g1", "claude", "haiku", "trivial", ""),
		mergedRow("", "u1", "claude", "haiku", "trivial", ""),
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(store), 0o644); err != nil {
		t.Fatal(err)
	}
	g := &gittest.Fake{Out: map[string]string{
		"-C /w/alpha config --get remote.origin.url": "https://github.com/acme/alpha.git",
		"-C /w/beta config --get remote.origin.url":  "git@github.com:acme/beta.git",
	}}
	var out, errb bytes.Buffer
	code := Run(Request{Report: true, JSON: json, Crew: "cr"}, bus.Paths{}, "", &out, &errb, Options{
		StorePath: path, Git: g,
		CrewRepos: func(string) ([]string, error) { return repos, nil },
	})
	if errb.Len() != 0 {
		t.Fatalf("stderr %q", errb.String())
	}
	return out.String(), code
}

func TestReportCrewKeepsOnlyTheDispatchedRepos(t *testing.T) {
	out, code := crewReport(t, []string{"/w/alpha/.git", "/w/beta/.git"}, true)
	groups := decodeGroups(t, out)
	if code != 0 || len(groups) != 2 || groups[0]["model"] != "opus" || groups[1]["model"] != "sonnet" {
		t.Errorf("code %d groups %v, want the opus and sonnet groups only", code, groups)
	}
	text, _ := crewReport(t, []string{"/w/alpha/.git", "/w/beta/.git"}, false)
	if got := lineWithPrefix(t, text, "Scoped to"); got != "Scoped to acme/alpha, acme/beta: 3 runs." {
		t.Errorf("footer = %q", got)
	}
}

func TestReportCrewWithNoReposIsEmptyNotTheLocatedRepo(t *testing.T) {
	out, code := crewReport(t, nil, true)
	if groups := decodeGroups(t, out); code != 0 || len(groups) != 0 {
		t.Errorf("code %d groups %v, want none", code, groups)
	}
	text, _ := crewReport(t, nil, false)
	if !strings.Contains(text, "no repos: no runs swept for this crew yet") {
		t.Errorf("text = %q", text)
	}
}

func TestCrewRefusals(t *testing.T) {
	const want = "crew: rate --crew takes only --report [--json]"
	for name, req := range map[string]Request{
		"no report": {Crew: "cr"},
		"pooled":    {Crew: "cr", Report: true, Pooled: true},
		"advise":    {Crew: "cr", Advise: true, Args: []string{"claude", "standard"}},
		"sweep-all": {Crew: "cr", SweepAll: true},
	} {
		if got := req.refusal(); got != want {
			t.Errorf("%s: refusal %q, want %q", name, got, want)
		}
	}
	if got := (Request{Crew: "cr", Report: true, JSON: true}).refusal(); got != "" {
		t.Errorf("--report --json --crew refused: %q", got)
	}
}
