package sup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func isolate(t *testing.T) (home, run string) {
	t.Helper()
	home = t.TempDir()
	// sun_path is capped at 100 bytes; t.TempDir under a long test name or sandbox TMPDIR overflows it.
	run, err := os.MkdirTemp("/tmp", "sup")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(run) })
	if err := os.Chmod(run, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))
	t.Setenv("XDG_RUNTIME_DIR", run)
	return home, run
}

func TestKeyCollisionsAndSession(t *testing.T) {
	a, err := WorkerKey("worker:feat/a-b")
	if err != nil {
		t.Fatal(err)
	}
	b, err := WorkerKey("worker:feat_a-b")
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Fatalf("keys collide: %s", a)
	}
	if !strings.HasPrefix(a, "worker_feat_a-b.") || !strings.HasPrefix(b, "worker_feat_a-b.") {
		t.Fatalf("unexpected sanitize: %s %s", a, b)
	}
	s, err := WorkerKey("worker:feat/a-b#s3")
	if err != nil || s != a {
		t.Fatalf("#s not dropped: %q %v want %q", s, err, a)
	}
	// Real session ids are s<start>-<pid> (bus.IsSessionID).
	if s, err := WorkerKey("worker:feat/a-b#s1796044525-2658742"); err != nil || s != a {
		t.Fatalf("real session id not dropped: %q %v want %q", s, err, a)
	}
	if _, err := WorkerKey("role:feat/x:reviewer"); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "worker:", "worker:a b", "role:x", "role:a:b:c", "feat/x", "worker:a#sx", "worker:a#s1-", "worker:a#s1-2-3"} {
		if _, err := WorkerKey(bad); err == nil {
			t.Errorf("WorkerKey(%q) accepted", bad)
		}
	}
}

func TestSocketPathXDGRuntimeUsed(t *testing.T) {
	_, run := isolate(t)
	p, err := SocketPath("/crew", "k")
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(p) != filepath.Join(run, "crew", "sup") || !strings.HasSuffix(p, ".sock") {
		t.Fatalf("path %s", p)
	}
	for _, d := range []string{filepath.Join(run, "crew"), filepath.Dir(p)} {
		if fi, err := os.Stat(d); err != nil || fi.Mode().Perm() != 0o700 {
			t.Fatalf("%s: %v %v", d, fi, err)
		}
	}
}

func TestSocketPathFallbackWhenRuntimeOpen(t *testing.T) {
	_, run := isolate(t)
	if err := os.Chmod(run, 0o755); err != nil {
		t.Fatal(err)
	}
	// /tmp, not TMPDIR: a nix-shell TMPDIR pushes the socket path past the 100-byte cap.
	cache, err := os.MkdirTemp("/tmp", "sc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(cache) })
	t.Setenv("XDG_CACHE_HOME", cache)
	p, err := SocketPath("/crew", "k")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(p, filepath.Join(cache, "crew", "sup")) {
		t.Fatalf("fallback not used: %s", p)
	}
}

func TestSocketPathNoRootRefused(t *testing.T) {
	isolate(t)
	t.Setenv("XDG_RUNTIME_DIR", "")
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("HOME", "")
	if _, err := SocketPath("/crew", "k"); err == nil {
		t.Fatal("no XDG and no HOME accepted")
	}
}

func TestSocketPathSymlinkedSupRefused(t *testing.T) {
	_, run := isolate(t)
	if err := os.Mkdir(filepath.Join(run, "crew"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(run, "crew", "sup")); err != nil {
		t.Fatal(err)
	}
	if _, err := SocketPath("/crew", "k"); err == nil {
		t.Fatal("symlinked crew/sup accepted")
	}
}

func TestSocketPathTooLongRefused(t *testing.T) {
	_, run := isolate(t)
	long := filepath.Join(run, strings.Repeat("x", 90))
	if err := os.Mkdir(long, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_RUNTIME_DIR", long)
	_, err := SocketPath("/crew", "k")
	if err == nil || !strings.Contains(err.Error(), long) {
		t.Fatalf("want error naming path, got %v", err)
	}
}

func TestSocketPathOwnerSeam(t *testing.T) {
	isolate(t)
	// /tmp, not TMPDIR: a long sandbox TMPDIR would trip the socket-path length cap first.
	cache, err := os.MkdirTemp("/tmp", "sc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(cache) })
	t.Setenv("XDG_CACHE_HOME", cache)
	old := currentUID
	t.Cleanup(func() { currentUID = old })
	currentUID = func() int { return os.Getuid() + 1 }
	// XDG_RUNTIME_DIR is not "ours" now, so the cache fallback is taken and its
	// own owner check then refuses.
	_, err = SocketPath("/crew", "k")
	if err == nil || !strings.Contains(err.Error(), "not owned by uid") {
		t.Fatalf("want owner refusal, got %v", err)
	}
}

func TestStatePrepareDir(t *testing.T) {
	isolate(t)
	crew := filepath.Join(t.TempDir(), "crew")
	dir := SupDir(crew, "k.1")
	if err := PrepareDir(dir); err != nil {
		t.Fatal(err)
	}
	if err := PrepareDir(dir); err != nil {
		t.Fatalf("second prepare: %v", err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := PrepareDir(dir); err == nil {
		t.Fatal("0755 dir accepted")
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Dir(dir), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := PrepareDir(dir); err == nil {
		t.Fatal("open sup/ accepted")
	}
}

func TestSessionAndSupJSONRoundTrip(t *testing.T) {
	isolate(t)
	dir := t.TempDir()
	if err := WriteSession(dir, Session{Engine: "claude", Worker: "worker:x", Argv: []string{"claude"}}); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(filepath.Join(dir, SessionFile)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("session.json: %v %v", fi, err)
	}
	if err := WriteSupJSON(dir, SupJSON{PID: 7, Start: "s", Socket: "/x.sock"}); err != nil {
		t.Fatal(err)
	}
	got, err := ReadSupJSON(dir)
	if err != nil || got.V != ProtocolV || got.PID != 7 || got.Socket != "/x.sock" {
		t.Fatalf("got %+v %v", got, err)
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 2 {
		t.Fatalf("temp files left behind: %v", ents)
	}
}

func TestSupJSONRefusals(t *testing.T) {
	isolate(t)
	write := func(dir, body string, mode os.FileMode) string {
		p := filepath.Join(dir, SupFile)
		if err := os.WriteFile(p, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	t.Run("symlink", func(t *testing.T) {
		dir := t.TempDir()
		target := write(t.TempDir(), `{"v":1}`, 0o600)
		if err := os.Symlink(target, filepath.Join(dir, SupFile)); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadSupJSON(dir); err == nil {
			t.Fatal("symlink accepted")
		}
	})
	t.Run("mode", func(t *testing.T) {
		dir := t.TempDir()
		write(dir, `{"v":1}`, 0o644)
		if _, err := ReadSupJSON(dir); err == nil {
			t.Fatal("0644 accepted")
		}
	})
	t.Run("major", func(t *testing.T) {
		dir := t.TempDir()
		write(dir, `{"v":2}`, 0o600)
		if _, err := ReadSupJSON(dir); err == nil {
			t.Fatal("wrong major accepted")
		}
	})
	t.Run("owner", func(t *testing.T) {
		dir := t.TempDir()
		write(dir, `{"v":1}`, 0o600)
		old := currentUID
		t.Cleanup(func() { currentUID = old })
		currentUID = func() int { return os.Getuid() + 1 }
		if _, err := ReadSupJSON(dir); err == nil {
			t.Fatal("foreign owner accepted")
		}
	})
}

func TestSocketDirIsSocketPathDir(t *testing.T) {
	_, run := isolate(t)
	d, err := SocketDir()
	if err != nil {
		t.Fatal(err)
	}
	p, err := SocketPath("/crew", "k")
	if err != nil {
		t.Fatal(err)
	}
	if d != filepath.Join(run, "crew", "sup") || filepath.Dir(p) != d {
		t.Fatalf("SocketDir %s, SocketPath %s", d, p)
	}
}
