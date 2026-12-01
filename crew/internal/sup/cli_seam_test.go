package sup

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func seamFiles(t *testing.T) RunRequest {
	t.Helper()
	dir := t.TempDir()
	write := func(name, text string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	return RunRequest{
		LeadLauncher: write("launcher", ""), CrewDir: dir, Note: write("note", "n"),
		ExecutePromptFile: write("exec", "execute text"), ReviewPromptFile: write("review", "review text"),
	}
}

func TestSeamsFrom(t *testing.T) {
	if s, err := seamsFrom(RunRequest{}); s != nil || err != nil {
		t.Fatalf("no flags: got %v, %v", s, err)
	}

	full := seamFiles(t)
	s, err := seamsFrom(full)
	if err != nil {
		t.Fatal(err)
	}
	want := Seams{
		Launcher: full.LeadLauncher, CrewDir: full.CrewDir, Note: full.Note,
		ExecutePrompt: full.ExecutePromptFile, ReviewPrompt: full.ReviewPromptFile,
		ExecuteText: "execute text", ReviewText: "review text",
	}
	if *s != want {
		t.Fatalf("got %+v, want %+v", *s, want)
	}

	cases := []struct {
		name string
		edit func(*RunRequest)
		want string
	}{
		{"partial", func(r *RunRequest) { r.Note, r.ReviewPromptFile = "", "" }, "--note, --review-prompt-file"},
		{"relative launcher", func(r *RunRequest) { r.LeadLauncher = "rel/launcher" }, "--lead-launcher"},
		{"relative crew dir", func(r *RunRequest) { r.CrewDir = "rel" }, "--crew-dir"},
		{"relative note", func(r *RunRequest) { r.Note = "rel/note" }, "--note"},
		{"unreadable prompt", func(r *RunRequest) { r.ExecutePromptFile = filepath.Join(r.CrewDir, "missing") }, "--execute-prompt-file"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := seamFiles(t)
			c.edit(&req)
			if s, err := seamsFrom(req); s != nil || err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, %v; want error containing %q", s, err, c.want)
			}
		})
	}
}

func TestRunRunPartialSeamGroupIsUsage(t *testing.T) {
	fx := newE2E(t)
	code, stderr := runPolicy(t, fx, func(r *RunRequest, _ *RunOptions) { r.LeadLauncher = "/x/launcher" })
	if code != exitUsage || !strings.Contains(stderr, "--crew-dir") {
		t.Fatalf("code %d, stderr %q", code, stderr)
	}
	if _, err := os.Stat(fx.supDir); err == nil {
		t.Fatalf("%s created before the refusal", fx.supDir)
	}
}

func TestBusPosterRelaunch(t *testing.T) {
	log := filepath.Join(t.TempDir(), "log.jsonl")
	p := busPoster{log: log, crew: "c1", worker: "worker:feat/x#s1", branch: "feat/x", engine: "claude"}
	if err := p.Relaunch(context.Background(), "execute", "sess-1"); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 1 {
		t.Fatalf("rows: %q", lines)
	}
	var row map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &row); err != nil {
		t.Fatal(err)
	}
	if ts, ok := row["ts"].(float64); !ok || ts <= 0 {
		t.Fatalf("ts: %v", row["ts"])
	}
	delete(row, "ts")
	want := map[string]any{
		"crew_id": "c1", "kind": "relaunch", "branch": "feat/x", "worker_id": "worker:feat/x#s1",
		"engine": "claude", "stage": "execute", "engine_session": "sess-1",
	}
	if len(row) != len(want) {
		t.Fatalf("row %v, want %v", row, want)
	}
	for k, v := range want {
		if row[k] != v {
			t.Fatalf("%s: got %v, want %v", k, row[k], v)
		}
	}
}

func TestBusPosterExitedKeepsFailedLauncherRow(t *testing.T) {
	log := filepath.Join(t.TempDir(), "log.jsonl")
	p := busPoster{log: log, crew: "c1", worker: "worker:feat/x#s1", branch: "feat/x", engine: "claude"}
	if err := p.Status(context.Background(), "failed", "lead-launcher: bad marker", false); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Exited(context.Background()); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("Exited appended after failed:\n%s", after)
	}
}
