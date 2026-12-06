package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func hostsEnv(t *testing.T) env {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("GIT_CEILING_DIRECTORIES", dir)
	t.Setenv("HOME", dir)
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("TMUX", "")
	return env{getwd: func() (string, error) { return dir, nil }, probes: noTouchProbes()}
}

// TestHostsProbeRefusals: every argv the far probe does not accept exits 2
// with nothing on stdout, whatever kong bound.
func TestHostsProbeRefusals(t *testing.T) {
	for _, args := range [][]string{
		{"hosts", "--probe", "--repo=/a"},
		{"hosts", "--probe", "/a"},
		{"hosts", "--probe", "--refresh"},
		{"hosts", "--probe", "--repo", "rel"},
		{"hosts", "--probe", "--repo"},
		{"hosts", "--repo", "/a"},
	} {
		e := hostsEnv(t)
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), args, &stdout, &stderr, e)
		if code != 2 || stdout.Len() != 0 {
			t.Errorf("crew %v = %d, stdout %q, stderr %q; want exit 2 and no stdout", args, code, stdout.String(), stderr.String())
		}
	}
}

// TestHostsProbeNamesRepo: the probe prints one JSON doc whose repo row sees
// the directory.
func TestHostsProbeNamesRepo(t *testing.T) {
	e := hostsEnv(t)
	repo := t.TempDir()
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"hosts", "--probe", "--repo", repo}, &stdout, &stderr, e)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr.String())
	}
	var doc struct {
		Repos []struct {
			Exists bool `json:"exists"`
		} `json:"repos"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &doc); err != nil {
		t.Fatalf("%v\n%s", err, stdout.String())
	}
	if len(doc.Repos) != 1 || !doc.Repos[0].Exists {
		t.Errorf("repos %+v, want one that exists", doc.Repos)
	}
}
