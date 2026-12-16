package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestTriageSmallCLI runs the whole subcommand against a fake gh and a fake
// dispatch-config naming a fake Clef.
func TestTriageSmallCLI(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"answers":{"small_mechanical":{"type":"noul","noul":0.8}}}`))
	}))
	defer srv.Close()
	repo, _ := repoWithLog(t, nil, 0)
	stubs := t.TempDir()
	gh := "#!/bin/sh\necho '{\"title\":\"t\",\"body\":\"b\",\"labels\":[]}'\n"
	if err := os.WriteFile(filepath.Join(stubs, "gh"), []byte(gh), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", stubs+string(os.PathListSeparator)+os.Getenv("PATH"))
	cfg := filepath.Join(t.TempDir(), "dispatch-config")
	script := "#!/bin/sh\necho '{\"clef\":{\"url\":\"" + srv.URL + "\",\"timeoutSeconds\":5}}'\n"
	if err := os.WriteFile(cfg, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DISPATCH_CONFIG_BIN", cfg)

	stdout, stderr, code := runCrew(t, repo, "triage", "small", "5", "--repo", "o/n")
	if code != 0 || strings.TrimSpace(stdout) != "small: true score=0.8000 threshold=0.52" {
		t.Errorf("code %d stdout %q stderr %q", code, stdout, stderr)
	}

	// A configured endpoint nothing serves: unavailable, exit 3.
	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close()
	script = "#!/bin/sh\necho '{\"clef\":{\"url\":\"" + deadURL + "\",\"timeoutSeconds\":5}}'\n"
	if err := os.WriteFile(cfg, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, code = runCrew(t, repo, "triage", "small", "5")
	if code != 3 || !strings.HasPrefix(stdout, "small: unavailable ") {
		t.Errorf("code %d stdout %q stderr %q", code, stdout, stderr)
	}
}
