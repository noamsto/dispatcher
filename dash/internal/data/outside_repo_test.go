package data

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// outsideRepoRunner serves crew "sup" spanning two repos from a cwd outside any
// repo: git fails, the crew's dir and layout-2 log come from crew where.
func outsideRepoRunner(t *testing.T) (r *FakeRunner, log string) {
	t.Helper()
	dir := t.TempDir()
	log = filepath.Join(dir, "events.jsonl")
	rows := `{"ts":1,"kind":"dispatch","crew_id":"sup","branch":"feat/a","repo":"/w/dispatcher/.git"}` + "\n" +
		`{"ts":2,"kind":"dispatch","crew_id":"sup","branch":"feat/b","repo":"/w/nix-config/.git"}` + "\n" +
		`{"ts":3,"kind":"dispatch","crew_id":"sup","branch":"feat/c","repo":"/w/aeye/.git","host":"tp-g6"}` + "\n" +
		`{"ts":4,"kind":"dispatch","crew_id":"sup","branch":"feat/d","repo":"/w/hookyard/.git"}` + "\n"
	if err := os.WriteFile(log, []byte(rows), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pane"), []byte("%5\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r = allOKRunner(t)
	r.Responses[gitKey] = FakeResponse{Stderr: []byte("fatal: not a git repository\n"), Err: FakeExitError{Code: 128}}
	r.Responses["crew crews"] = FakeResponse{Stdout: []byte(scopeHeader + "sup\t0\t0\t4\t1\tyes\n")}
	r.Responses["crew where --dir --crew sup"] = FakeResponse{Stdout: []byte(dir + "\n")}
	r.Responses["crew where --json --crew sup"] = FakeResponse{Stdout: []byte(`{"crew_id":"sup","layout":2,"dir":"` + dir + `","log":"` + log + `","repo_dir":null}`)}
	r.Responses["crew roster sup --peers"] = FakeResponse{Stdout: []byte(`[
{"name":"a","branch":"feat/a","state":"working"},
{"name":"b","branch":"feat/b","state":"exited"},
{"name":"c","branch":"feat/c","host":"tp-g6","state":"working"},
{"name":"d","branch":"feat/d","state":"working"}]`)}
	r.Responses["crew hold list --crew sup --json"] = FakeResponse{Stdout: []byte("[]")}
	r.Responses["crew queue list --crew sup --json"] = FakeResponse{Stdout: []byte("[]")}
	r.Responses["crew stream --crew sup --status"] = FakeResponse{Stdout: []byte(`{"state":"alive"}`)}
	stubRosterLive(r)
	return r, log
}

func TestCollectRosterOutsideRepoScopesCrew(t *testing.T) {
	for _, source := range []string{"env", "pane"} {
		t.Run(source, func(t *testing.T) {
			r, _ := outsideRepoRunner(t)
			cfg := baseConfig()
			cfg.Dirs = NewCrewDirs()
			if source == "env" {
				cfg.CrewID, cfg.CrewIDSource = "sup", "env"
			} else {
				cfg.Pane = "%9"
				tmuxPane(r, "", 0, "%9", "%5")
			}
			got := CollectRoster(context.Background(), r, cfg)
			if got.Scope.Crew != "sup" || got.Scope.Err != "" || !got.Scope.Known {
				t.Fatalf("scope = %+v, want crew sup with no error", got.Scope)
			}
			if len(got.Crews) != 1 {
				t.Fatalf("crews = %d, want 1", len(got.Crews))
			}
			c := got.Crews[0]
			if c.HoldsError != nil || c.QueuedError != nil || c.WorkersError != nil {
				t.Errorf("errors holds=%v queued=%v workers=%v", c.HoldsError, c.QueuedError, c.WorkersError)
			}
			want := map[string]string{"feat/a": "dispatcher", "feat/b": "nix-config", "feat/c": "aeye", "feat/d": "hookyard"}
			for _, w := range c.Workers {
				branch, _ := w["branch"].(string)
				if repo, _ := w["repo"].(string); repo != want[branch] {
					t.Errorf("%s repo = %q, want %q", branch, repo, want[branch])
				}
				if branch == "feat/c" && w["host"] != "tp-g6" {
					t.Errorf("remote row lost its host: %v", w)
				}
			}
		})
	}
}

func TestPaneCrewOutsideRepo(t *testing.T) {
	r, _ := outsideRepoRunner(t)
	cfg := baseConfig()
	cfg.Dirs = NewCrewDirs()
	cfg.Pane = "%9"
	tmuxPane(r, "", time.Now().Unix()-10, "%9", "%5")
	if got := PaneCrew(context.Background(), r, cfg); got != "sup" {
		t.Errorf("PaneCrew = %q, want sup", got)
	}
}
