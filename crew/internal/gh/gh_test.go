package gh_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/gh"
	"github.com/noamsto/dispatcher/crew/internal/gh/ghtest"
)

func TestExec(t *testing.T) {
	dir := t.TempDir()
	script := "#!/bin/sh\necho out\necho err >&2\nexit 3\n"
	stub := dir + "/gh"
	if out, err := exec.Command("sh", "-c", "printf '%s' \"$1\" > \"$2\" && chmod +x \"$2\"", "sh", script, stub).CombinedOutput(); err != nil {
		t.Fatalf("stub: %v: %s", err, out)
	}
	t.Setenv("PATH", dir)
	ctx := context.Background()
	if got, err := (gh.Exec{}).Run(ctx); got != "out" || err == nil {
		t.Errorf("Run = %q, %v; want stdout kept alongside the failure", got, err)
	}
	if got, _ := (gh.Exec{}).Combined(ctx); got != "out\nerr" {
		t.Errorf("Combined = %q, want stderr merged", got)
	}
	if !gh.Installed(ctx, gh.Exec{}) {
		t.Error("Installed = false with a gh on PATH")
	}
}

func TestMissing(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	_, err := gh.Exec{}.Run(context.Background())
	if !gh.Missing(err) || gh.Installed(context.Background(), gh.Exec{}) {
		t.Errorf("err = %v, want not found", err)
	}
}

func TestFakeCachedCalls(t *testing.T) {
	f := &ghtest.Fake{Func: func([]string) (string, error) { return "", nil }}
	_, _ = f.Run(context.Background(), "a")
	_, _ = f.Combined(gh.Cached(context.Background()), "b")
	if c := f.CachedCalls(); len(c) != 1 || c[0] != "b" {
		t.Errorf("CachedCalls = %v", c)
	}
}

func TestFake(t *testing.T) {
	f := &ghtest.Fake{Out: map[string]string{"pr list": "x"}}
	if got, err := f.Run(context.Background(), "pr", "list"); got != "x" || err != nil {
		t.Errorf("Run = %q, %v", got, err)
	}
	if _, err := f.Combined(context.Background(), "nope"); err == nil {
		t.Error("unmatched call succeeded")
	}
	if c := f.Calls(); len(c) != 2 || c[1] != "nope" {
		t.Errorf("Calls = %v", c)
	}
}

// stubBins puts a gh and a forged on a PATH of their own, each echoing its
// name and argv; forged is left out when withForged is false.
func stubBins(t *testing.T, withForged bool) {
	t.Helper()
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write("gh", "printf 'gh %s\\n' \"$*\"\n")
	if withForged {
		write("forged", "printf 'forged %s\\n' \"$*\"\n")
	}
	t.Setenv("PATH", dir)
}

func TestRouting(t *testing.T) {
	tests := []struct {
		name       string
		withForged bool
		ctx        context.Context
		args       []string
		want       string
	}{
		{"pr view to forged", true, context.Background(), []string{"pr", "view", "7", "--json", "state"}, "forged pr view 7 --json state --max-age 0"},
		{"pr list to forged", true, context.Background(), []string{"pr", "list", "--state", "open"}, "forged pr list --state open --max-age 0"},
		{"no forged falls back to gh", false, context.Background(), []string{"pr", "view", "7"}, "gh pr view 7"},
		{"pr edit stays gh", true, context.Background(), []string{"pr", "edit", "7"}, "gh pr edit 7"},
		{"pr merge stays gh", true, context.Background(), []string{"pr", "merge", "7"}, "gh pr merge 7"},
		{"pr create stays gh", true, context.Background(), []string{"pr", "create"}, "gh pr create"},
		{"pr comment stays gh", true, context.Background(), []string{"pr", "comment", "7"}, "gh pr comment 7"},
		{"api stays gh", true, context.Background(), []string{"api", "repos/o/r"}, "gh api repos/o/r"},
		{"issue view stays gh", true, context.Background(), []string{"issue", "view", "3"}, "gh issue view 3"},
		{"label stays gh", true, context.Background(), []string{"label", "list"}, "gh label list"},
		{"version stays gh", true, context.Background(), []string{"--version"}, "gh --version"},
		{"max-age precedes separator", true, context.Background(), []string{"pr", "view", "--", "7"}, "forged pr view --max-age 0 -- 7"},
		{"cached view omits max-age", true, gh.Cached(context.Background()), []string{"pr", "view", "7", "--json", "state"}, "forged pr view 7 --json state"},
		{"cached list omits max-age", true, gh.Cached(context.Background()), []string{"pr", "list", "--state", "open"}, "forged pr list --state open"},
		{"cached separator untouched", true, gh.Cached(context.Background()), []string{"pr", "view", "--", "7"}, "forged pr view -- 7"},
		{"gh route never gets max-age", false, context.Background(), []string{"pr", "view", "7"}, "gh pr view 7"},
		{"gh api never gets max-age", true, context.Background(), []string{"api", "x"}, "gh api x"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stubBins(t, tt.withForged)
			got, err := gh.Exec{}.Run(tt.ctx, tt.args...)
			if err != nil || got != tt.want {
				t.Errorf("Run = %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}

func TestCombinedRouting(t *testing.T) {
	tests := []struct {
		name       string
		withForged bool
		ctx        context.Context
		args       []string
		want       string
	}{
		{"pr view to forged", true, context.Background(), []string{"pr", "view", "7"}, "forged pr view 7 --max-age 0"},
		{"pr list to forged", true, context.Background(), []string{"pr", "list", "--head", "b"}, "forged pr list --head b --max-age 0"},
		{"cached view omits max-age", true, gh.Cached(context.Background()), []string{"pr", "view", "7"}, "forged pr view 7"},
		{"no forged falls back to gh", false, context.Background(), []string{"pr", "view", "7"}, "gh pr view 7"},
		{"pr merge stays gh", true, context.Background(), []string{"pr", "merge", "7"}, "gh pr merge 7"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stubBins(t, tt.withForged)
			got, err := gh.Exec{}.Combined(tt.ctx, tt.args...)
			if err != nil || got != tt.want {
				t.Errorf("Combined = %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}

func stubForged(t *testing.T, body string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "forged"), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
}

func TestCombinedForgedStderrDroppedOnSuccess(t *testing.T) {
	stubForged(t, "echo 'forged: daemon down' >&2\necho '{\"state\":\"OPEN\"}'\n")
	got, err := gh.Exec{}.Combined(context.Background(), "pr", "view", "7")
	if err != nil || got != `{"state":"OPEN"}` {
		t.Errorf("Combined = %q, %v; want only the JSON", got, err)
	}
}

func TestCombinedForgedFailureKeepsStderr(t *testing.T) {
	stubForged(t, "echo err >&2\necho out\nexit 4\n")
	got, err := gh.Exec{}.Combined(context.Background(), "pr", "view", "7")
	var ee *exec.ExitError
	if !errors.As(err, &ee) || got != "err\nout" {
		t.Errorf("Combined = %q, %v; want stderr then stdout and an exit error", got, err)
	}
}

func TestCachedSurvivesDerivedContext(t *testing.T) {
	stubBins(t, true)
	ctx, cancel := context.WithTimeout(gh.Cached(context.Background()), time.Minute)
	defer cancel()
	got, err := gh.Exec{}.Run(ctx, "pr", "view", "7")
	if err != nil || got != "forged pr view 7" {
		t.Errorf("Run = %q, %v; want no --max-age through a derived ctx", got, err)
	}
}

func TestLookPathStub(t *testing.T) {
	stubBins(t, true)
	noForged := gh.Exec{LookPath: func(string) (string, error) { return "", exec.ErrNotFound }}
	if got, _ := noForged.Run(context.Background(), "pr", "view", "7"); got != "gh pr view 7" {
		t.Errorf("Run = %q, want gh when the lookup finds no forged", got)
	}
}

func TestMissingWithInjectedLookPath(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	e := gh.Exec{LookPath: func(string) (string, error) { return "", exec.ErrNotFound }}
	_, err := e.Run(context.Background(), "pr", "view", "7")
	if !gh.Missing(err) || !errors.Is(err, exec.ErrNotFound) {
		t.Errorf("err = %v, want not found", err)
	}
}

func TestIsCached(t *testing.T) {
	ctx := context.Background()
	if gh.IsCached(ctx) || !gh.IsCached(gh.Cached(ctx)) {
		t.Fatal("IsCached does not follow Cached")
	}
}
