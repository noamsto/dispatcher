package repomap

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func write(t *testing.T, root, rel, body string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// fixture is a small repo with every supported language, committed.
func fixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	gitIn(t, root, "init", "-q")
	write(t, root, "core/core.go", "package core\n\n// Ledger is used everywhere.\ntype Ledger struct{}\n\nfunc (l *Ledger) AppendEntry() {}\n\nfunc NewLedger() *Ledger { return nil }\n\nfunc hidden() {}\n")
	write(t, root, "app/app.go", "package app\n\nimport \"x/core\"\n\nfunc RunApp() { l := core.NewLedger(); l.AppendEntry() }\n")
	write(t, root, "cli/cli.go", "package cli\n\nfunc RunCli() { NewLedger(); AppendEntry() }\n")
	write(t, root, "lonely/lonely.go", "package lonely\n\nfunc LonelyFunction() {}\n")
	write(t, root, "scripts/build.sh", "#!/usr/bin/env bash\nbuild_release_image() {\n  echo hi\n}\nfunction cleanup_workspace {\n  :\n}\n")
	write(t, root, "nix/pkg.nix", "{\n  buildThing = 1;\n}\n")
	write(t, root, "tools/tool.py", "class Parser:\n    pass\n\nasync def parse_everything():\n    pass\n")
	write(t, root, "web/app.ts", "export function renderPage() {}\nexport interface PageProps {}\nexport const DEFAULT_TITLE = 1\n")
	write(t, root, "docs/guide.md", "# Guide\n\n```\n# not a heading\n```\n\n## Install steps\n")
	write(t, root, ".gitignore", "ignored/\n")
	write(t, root, "ignored/skip.go", "package ignored\n\nfunc IgnoredFunction() {}\n")
	write(t, root, ".env", "package envfile\n\nfunc EnvLeak() {}\n")
	write(t, root, "deploy/.ssh/config.go", "package ssh\n\nfunc SshLeak() {}\n")
	write(t, root, "ID_ED25519.go", "package idk\n\nfunc KeyLeak() {}\n")
	write(t, root, "client_secret.go", "package cs\n\nfunc ClientSecretLeak() {}\n")
	gitIn(t, root, "add", "-A")
	gitIn(t, root, "commit", "-qm", "init")
	return root
}

func gen(t *testing.T, o Options) Result {
	t.Helper()
	r, err := Generate(o)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestGenerateLanguages(t *testing.T) {
	r := gen(t, Options{Root: fixture(t), Budget: 4000})
	for _, want := range []string{
		"## core/core.go", "- struct Ledger", "- func (*Ledger) AppendEntry()", "- func NewLedger()",
		"- fn build_release_image", "- fn cleanup_workspace",
		"- attr buildThing", "- class Parser", "- def parse_everything",
		"- function renderPage", "- type PageProps", "- const DEFAULT_TITLE",
		"- # Guide", "- # Install steps",
	} {
		if !strings.Contains(r.Text, want) {
			t.Errorf("map lacks %q:\n%s", want, r.Text)
		}
	}
	for _, bad := range []string{"hidden", "not a heading"} {
		if strings.Contains(r.Text, bad) {
			t.Errorf("map holds %q:\n%s", bad, r.Text)
		}
	}
}

func TestGenerateSkipsIgnoredAndSecretFiles(t *testing.T) {
	r := gen(t, Options{Root: fixture(t), Budget: 4000})
	for _, bad := range []string{"ignored/", "IgnoredFunction", ".env", "EnvLeak", ".ssh", "SshLeak", "ID_ED25519", "KeyLeak", "client_secret", "ClientSecretLeak"} {
		if strings.Contains(r.Text, bad) {
			t.Errorf("map holds %q:\n%s", bad, r.Text)
		}
	}
}

func TestRankFavoursReferencedFiles(t *testing.T) {
	r := gen(t, Options{Root: fixture(t), Budget: 4000})
	core, lonely := strings.Index(r.Text, "## core/core.go"), strings.Index(r.Text, "## lonely/lonely.go")
	if core < 0 || lonely < 0 || core > lonely {
		t.Errorf("core.go (%d) should outrank lonely.go (%d):\n%s", core, lonely, r.Text)
	}
}

func TestSeedsLeadTheMap(t *testing.T) {
	root := fixture(t)
	r := gen(t, Options{Root: root, Budget: 4000, Seeds: []string{"lonely/lonely.go"}})
	if !strings.HasPrefix(r.Text, "## lonely/lonely.go") {
		t.Errorf("seed should lead:\n%s", r.Text)
	}
	if r.Seeds != 1 {
		t.Errorf("Seeds = %d; want 1", r.Seeds)
	}
	// A spec names the file by base name; an escaping path and a secret are ignored.
	r = gen(t, Options{Root: root, Budget: 4000, Spec: "edit `web/app.ts`, see ../../etc/passwd and .env"})
	if !strings.HasPrefix(r.Text, "## web/app.ts") || r.Seeds != 1 {
		t.Errorf("spec seed should lead (seeds %d):\n%s", r.Seeds, r.Text)
	}
	r = gen(t, Options{Root: root, Budget: 4000, Spec: "touch lonely.go please"})
	if !strings.HasPrefix(r.Text, "## lonely/lonely.go") {
		t.Errorf("base-name spec seed should lead:\n%s", r.Text)
	}
}

func TestBudgetTrimming(t *testing.T) {
	root := fixture(t)
	full := gen(t, Options{Root: root, Budget: 4000})
	small := gen(t, Options{Root: root, Budget: 60})
	if tokens(small.Text) > 60 {
		t.Errorf("map is %d tokens; budget 60:\n%s", tokens(small.Text), small.Text)
	}
	if small.Files == 0 || small.Files >= full.Files {
		t.Errorf("trimmed map holds %d files, full %d", small.Files, full.Files)
	}
	if tiny := gen(t, Options{Root: root, Budget: 2}); tiny.Text != "" {
		t.Errorf("a budget below one heading should give an empty map, got %q", tiny.Text)
	}
}

func TestCacheByTreeHash(t *testing.T) {
	root := fixture(t)
	cache := filepath.Join(t.TempDir(), "cache")
	first := gen(t, Options{Root: root, CacheDir: cache})
	if first.Cached {
		t.Fatal("first run cannot be cached")
	}
	second := gen(t, Options{Root: root, CacheDir: cache})
	if !second.Cached || second.Text != first.Text || second.Files != first.Files {
		t.Errorf("second run should hit the cache: %+v", second)
	}
	// A different budget or seed set is a different map.
	if gen(t, Options{Root: root, CacheDir: cache, Budget: 100}).Cached {
		t.Error("budget change must miss")
	}
	if gen(t, Options{Root: root, CacheDir: cache, Seeds: []string{"web/app.ts"}}).Cached {
		t.Error("seed change must miss")
	}
	// A dirty tree has no stable key: no hit, no write.
	write(t, root, "core/core.go", "package core\n\nfunc ExtraThing() {}\n")
	dirty := gen(t, Options{Root: root, CacheDir: cache})
	if dirty.Cached || !strings.Contains(dirty.Text, "ExtraThing") {
		t.Errorf("dirty tree must regenerate: %+v", dirty)
	}
	entries, _ := os.ReadDir(cache)
	n := len(entries)
	gen(t, Options{Root: root, CacheDir: cache})
	if after, _ := os.ReadDir(cache); len(after) != n {
		t.Error("a dirty tree must not write the cache")
	}
	// A new commit is a new tree.
	gitIn(t, root, "add", "-A")
	gitIn(t, root, "commit", "-qm", "more")
	if gen(t, Options{Root: root, CacheDir: cache}).Cached {
		t.Error("a new tree must miss")
	}
}

func TestRunWritesOutAndReports(t *testing.T) {
	root := fixture(t)
	out := filepath.Join(t.TempDir(), "sub", "REPO_MAP.md")
	var stdout, stderr bytes.Buffer
	if code := Run(Request{Root: root, Out: out}, "/nonexistent", &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if b, err := os.ReadFile(out); err != nil || !strings.Contains(string(b), "## core/core.go") {
		t.Errorf("out file: %v\n%s", err, b)
	}
	if stdout.Len() != 0 || !strings.Contains(stderr.String(), "crew: repo-map: ") || !strings.Contains(stderr.String(), "tokens") {
		t.Errorf("stdout %q stderr %q", stdout.String(), stderr.String())
	}
	if code := Run(Request{Root: t.TempDir()}, "", &stdout, &stderr); code != 1 {
		t.Errorf("non-repo root exits %d; want 1", code)
	}
	if code := Run(Request{Root: root, Spec: filepath.Join(root, "missing")}, "", &stdout, &stderr); code != 1 {
		t.Errorf("missing spec exits %d; want 1", code)
	}
}

func TestSkipsControlCharNamesAndSymlinkedDirs(t *testing.T) {
	root := fixture(t)
	write(t, root, "weird\nname.go", "package w\n\nfunc WeirdThing() {}\n")
	write(t, root, "real/inner.go", "package real\n\nfunc InnerThing() {}\n")
	outside := t.TempDir()
	write(t, outside, "out.go", "package out\n\nfunc OutsideThing() {}\n")
	gitIn(t, root, "add", "-A")
	gitIn(t, root, "commit", "-qm", "more")
	// A tracked directory later swapped for a link to somewhere else.
	if err := os.RemoveAll(filepath.Join(root, "real")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "real")); err != nil {
		t.Fatal(err)
	}
	r := gen(t, Options{Root: root, Budget: 4000})
	for _, bad := range []string{"WeirdThing", "weird", "InnerThing", "OutsideThing"} {
		if strings.Contains(r.Text, bad) {
			t.Errorf("map holds %q:\n%s", bad, r.Text)
		}
	}
}
