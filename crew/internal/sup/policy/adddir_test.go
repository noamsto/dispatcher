package policy

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// grantFixture is one AddDirOK input shared with the shell parity test.
type grantFixture struct {
	name string
	dir  string
	env  GrantEnv
	ok   bool
}

type grantTree struct {
	root, home, grants, repo string
	env                      GrantEnv
}

func mkdirs(t *testing.T, dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func grantLink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

func gitT(t *testing.T, args ...string) {
	t.Helper()
	if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func newGrantTree(t *testing.T) grantTree {
	t.Helper()
	root := isolate(t)
	g := grantTree{root: root, home: filepath.Join(root, "home"), grants: filepath.Join(root, "grants")}
	g.repo = filepath.Join(g.grants, "repo")
	g.env = GrantEnv{
		Home:       g.home,
		StateHome:  filepath.Join(g.grants, "st"),
		GrantRoots: []string{g.grants, filepath.Join(g.home, ".gnupg")},
		CrewDir:    filepath.Join(g.grants, "proj", "crew"),
		Environ: []string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + g.home,
			"XDG_CONFIG_HOME=" + filepath.Join(root, "config"),
			"GIT_CONFIG_GLOBAL=/dev/null",
			"GIT_CONFIG_NOSYSTEM=1",
		},
	}
	mkdirs(t, g.grants, filepath.Join(root, "outside"), filepath.Join(root, "config"),
		filepath.Join(g.grants, "ok"),
		filepath.Join(g.grants, "proj", "crew", "sub"),
		filepath.Join(g.grants, "st", "crew", "x"),
		filepath.Join(g.home, ".gnupg", "sub"),
		filepath.Join(g.grants, "kubestore", "sub"),
		filepath.Join(g.home, ".ssh"),
		filepath.Join(g.grants, "hoptarget", "x"),
		filepath.Join(g.grants, "hp"), filepath.Join(g.grants, "end2"),
		filepath.Join(g.grants, "withgit", ".git"),
		filepath.Join(g.grants, "withclaude", "a", ".claude"),
	)
	grantLink(t, filepath.Join(g.grants, "kubestore"), filepath.Join(g.home, ".kube"))
	grantLink(t, filepath.Join(g.grants, "hoptarget"), filepath.Join(g.home, ".ssh", "l"))
	grantLink(t, "../end2", filepath.Join(g.grants, "hp", "mid"))
	grantLink(t, filepath.Join(g.grants, "hp", "mid", "f"), filepath.Join(g.home, ".ssh", "l2"))

	gitT(t, "init", "-q", g.repo)
	mkdirs(t, filepath.Join(g.repo, "sub"), filepath.Join(g.repo, "other"), filepath.Join(g.repo, "incdir"),
		filepath.Join(g.repo, "hl"), filepath.Join(g.repo, "lk"), filepath.Join(g.repo, "sl"), filepath.Join(g.repo, "hldir"))
	gitT(t, "-C", g.repo, "config", "core.hooksPath", "sub")
	gitT(t, "-C", g.repo, "config", "include.path", "../incdir/x.cfg")
	gitT(t, "-C", g.repo, "config", "--add", "include.path", ":(optional)~/inc.cfg")
	gitT(t, "-C", g.repo, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "--allow-empty", "-m", "init")
	gitT(t, "-C", g.repo, "worktree", "add", "-q", filepath.Join(g.grants, "wt"))
	mkdirs(t, filepath.Join(g.grants, "wt", "d"))
	cfg := filepath.Join(g.repo, ".git", "config")
	for _, l := range []string{filepath.Join(g.repo, "hl", "cfg"), filepath.Join(g.repo, "hldir", "cfg")} {
		if err := os.Link(cfg, l); err != nil {
			t.Fatal(err)
		}
	}
	grantLink(t, "../.git", filepath.Join(g.repo, "lk", "l"))
	grantLink(t, "../hldir", filepath.Join(g.repo, "sl", "l"))
	return g
}

func grantFixtures(t *testing.T) []grantFixture {
	g := newGrantTree(t)
	noRoots := g.env
	noRoots.GrantRoots = nil
	j := filepath.Join
	return []grantFixture{
		{"inside root", j(g.grants, "ok"), g.env, true},
		{"outside root", j(g.root, "outside"), g.env, false},
		{"no roots", j(g.grants, "ok"), noRoots, false},
		{"equal to HOME", g.home, g.env, false},
		{"ancestor of HOME", g.root, g.env, false},
		{"inside crew dir", j(g.grants, "proj", "crew", "sub"), g.env, false},
		{"above crew dir", j(g.grants, "proj"), g.env, false},
		{"inside state crew dir", j(g.grants, "st", "crew", "x"), g.env, false},
		{"above state crew dir", j(g.grants, "st"), g.env, false},
		{"under ~/.gnupg", j(g.home, ".gnupg", "sub"), g.env, false},
		{"via symlinked ~/.kube", j(g.grants, "kubestore", "sub"), g.env, false},
		{"inside ~/.ssh link target", j(g.grants, "hoptarget", "x"), g.env, false},
		{"holds ~/.ssh link hop", j(g.grants, "hp"), g.env, false},
		{"holds .git", j(g.grants, "withgit"), g.env, false},
		{"holds .claude", j(g.grants, "withclaude"), g.env, false},
		{"repo subdir", j(g.repo, "other"), g.env, true},
		{"core.hooksPath dir", j(g.repo, "sub"), g.env, false},
		{"repo hooks dir", j(g.repo, ".git", "hooks"), g.env, false},
		{"include target dir", j(g.repo, "incdir"), g.env, false},
		{"hard link to .git/config", j(g.repo, "hl"), g.env, false},
		{"symlink to .git", j(g.repo, "lk"), g.env, false},
		{"symlink to dir holding hard link", j(g.repo, "sl"), g.env, false},
		{"linked worktree subdir", j(g.grants, "wt", "d"), g.env, true},
		{"linked worktree root", j(g.grants, "wt"), g.env, false},
	}
}

func TestAddDirOK(t *testing.T) {
	for _, f := range grantFixtures(t) {
		got, err := AddDirOK(context.Background(), f.dir, f.env)
		if f.ok != (err == nil) {
			t.Errorf("%s: AddDirOK(%s) = %q, %v; want ok=%v", f.name, f.dir, got, err, f.ok)
			continue
		}
		if f.ok && got != f.dir {
			t.Errorf("%s: canonical %q, want %q", f.name, got, f.dir)
		}
	}
}

func TestAddDirOKCanonicalizes(t *testing.T) {
	g := newGrantTree(t)
	link := filepath.Join(g.grants, "okl")
	grantLink(t, "ok", link)
	got, err := AddDirOK(context.Background(), link+"/", g.env)
	if err != nil || got != filepath.Join(g.grants, "ok") {
		t.Fatalf("AddDirOK = %q, %v", got, err)
	}
}

func TestGrantOK(t *testing.T) {
	g := newGrantTree(t)
	ok := filepath.Join(g.grants, "ok")
	grantLink(t, "ok", filepath.Join(g.grants, "okl"))
	if got, err := grantOK(context.Background(), ok, g.env); err != nil || got != ok {
		t.Fatalf("grantOK(%s) = %q, %v", ok, got, err)
	}
	for name, line := range map[string]string{
		"trailing slash": ok + "/",
		"dotdot":         filepath.Join(g.grants, "proj") + "/../ok",
		"symlinked dir":  filepath.Join(g.grants, "okl"),
		"control char":   ok + "\x01",
	} {
		if got, err := grantOK(context.Background(), line, g.env); err == nil {
			t.Errorf("%s: grantOK(%q) = %q, want refusal", name, line, got)
		}
	}
}

func TestSymlinkChainHops(t *testing.T) {
	root := isolate(t)
	mkdirs(t, filepath.Join(root, "a", "b"))
	grantLink(t, "a/b", filepath.Join(root, "l"))
	grantLink(t, "../x", filepath.Join(root, "a", "b", "up"))
	got, err := symlinkChainHops(root + "/l/up/y")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{root + "/l", root + "/a/b/up", root + "/a/b", root + "/a/x/y"}
	if len(got) != len(want) {
		t.Fatalf("hops %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("hops %q, want %q", got, want)
		}
	}
	grantLink(t, "c1", filepath.Join(root, "c2"))
	grantLink(t, "c2", filepath.Join(root, "c1"))
	if _, err := symlinkChainHops(root + "/c1"); err == nil {
		t.Fatal("cycle: want budget error")
	}
}

func TestRealpathM(t *testing.T) {
	root := isolate(t)
	grantLink(t, "b", filepath.Join(root, "a"))
	grantLink(t, "a", filepath.Join(root, "b"))
	grantLink(t, "nowhere/x", filepath.Join(root, "dang"))
	grantLink(t, ".", filepath.Join(root, "dot"))
	grantLink(t, "grow/y", filepath.Join(root, "grow"))
	if err := os.WriteFile(filepath.Join(root, "f"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for in, want := range map[string]string{
		root + "/a/x":        root + "/a/x",
		root + "/dang/../y":  root + "/nowhere/y",
		root + "/f/x/..":     root + "/f",
		root + "/dot/dot/x":  root + "/x",
		root + "/missing/..": root,
		"//x":                "/x",
		"/..":                "/",
	} {
		if got, err := realpathM(in); err != nil || got != want {
			t.Errorf("realpathM(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if got, err := realpathM(root + "/grow/z"); err == nil {
		t.Errorf("growing chain: realpathM = %q, want error", got)
	}
}

func TestFindCancelledContext(t *testing.T) {
	root := t.TempDir()
	mkdirs(t, filepath.Join(root, "a", "b"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	calls := 0
	err := find(ctx, root, findOpts{maxDepth: -1}, func(string, fs.FileInfo, int) (bool, error) {
		calls++
		return false, nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("find = %v; want context.Canceled", err)
	}
	if calls != 0 {
		t.Fatalf("visit called %d times under a cancelled ctx", calls)
	}
}
