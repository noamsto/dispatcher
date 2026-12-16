package wtgit

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/drift"
)

// dispatch makes the dir worker_tmpdir_path names and reap removes the one
// TmpDirPath names, so the two must agree byte for byte.
func TestTmpDirPathMatchesShell(t *testing.T) {
	const lib = "../../../adapters/core/claude-worker-settings.sh"
	if _, err := os.Stat(lib); err != nil {
		drift.Missing(t, lib, err)
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		drift.Missing(t, "bash", err)
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(root, "wt")
	if err := os.Mkdir(wt, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(wt, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", filepath.Join(root, "home"))
	for _, cache := range []string{"", "relative", filepath.Join(root, "cache")} {
		t.Setenv("XDG_CACHE_HOME", cache)
		for _, w := range []string{wt, link, filepath.Join(root, "gone")} {
			out, err := exec.Command(bash, "-c", `. "$1" && worker_tmpdir_path "$2"`, "_", lib, w).Output()
			if err != nil {
				t.Fatalf("worker_tmpdir_path %s: %v", w, err)
			}
			if got := TmpDirPath(w); string(out) != got {
				t.Errorf("XDG_CACHE_HOME=%q wt=%s: shell %q, Go %q", cache, w, out, got)
			}
		}
	}
	if TmpDirPath(wt) != TmpDirPath(link) || TmpDirPath(wt) == TmpDirPath(filepath.Join(root, "gone")) {
		t.Error("TmpDirPath is not keyed by the worktree's realpath")
	}
}

func TestRemoveTmpDir(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "tmp")
	if err := os.MkdirAll(filepath.Join(dir, "a", "b"), 0o700); err != nil {
		t.Fatal(err)
	}
	RemoveTmpDir(dir)
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Fatalf("tmp dir survived: %v", err)
	}

	target := filepath.Join(root, "target")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "keep"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, dir); err != nil {
		t.Fatal(err)
	}
	RemoveTmpDir(dir)
	if _, err := os.Stat(filepath.Join(target, "keep")); err != nil {
		t.Fatalf("a symlinked tmp dir's target lost its file: %v", err)
	}
	if _, err := os.Lstat(dir); err != nil {
		t.Fatalf("the planted symlink was removed: %v", err)
	}
}
