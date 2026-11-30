package policy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// isolate points every home/state/runtime/cache/git-config lookup at a fresh
// temp root and returns that root.
func isolate(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, kv := range [][2]string{
		{"HOME", "home"},
		{"XDG_STATE_HOME", "state"},
		{"XDG_RUNTIME_DIR", "run"},
		{"XDG_CACHE_HOME", "cache"},
	} {
		dir := filepath.Join(root, kv[1])
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv(kv[0], dir)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, k := range []string{"HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR", "XDG_CACHE_HOME"} {
		v, err := filepath.EvalSymlinks(os.Getenv(k))
		if err != nil || !strings.HasPrefix(v, root+string(filepath.Separator)) {
			t.Fatalf("%s=%q does not resolve under %s", k, os.Getenv(k), root)
		}
	}
	return root
}
