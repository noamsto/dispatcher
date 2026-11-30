package policy

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"syscall"
	"testing"
)

func mkfile(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mkdir(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
}

func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

// pathWorld is a worktree, an immutable root and an outside dir under an
// isolated temp root, with the roots CheckPaths sees.
type pathWorld struct {
	root, wt, ro, out string
	roots             []Root
}

func newPathWorld(t *testing.T) pathWorld {
	root := isolate(t)
	w := pathWorld{root: root, wt: root + "/wt", ro: root + "/ro", out: root + "/out"}
	mkfile(t, w.wt+"/README.md")
	mkfile(t, w.wt+"/docs/x.md")
	mkfile(t, w.wt+"/.env")
	mkfile(t, w.wt+"/hlsrc.md")
	mkfile(t, w.ro+"/doc.md")
	mkfile(t, w.ro+"/sub/y.md")
	mkfile(t, w.out+"/o.md")
	w.roots = []Root{{w.wt, w.wt, false}, {w.ro, w.ro, true}}
	return w
}

func TestCheckPaths(t *testing.T) {
	w := newPathWorld(t)
	symlink(t, "README.md", w.wt+"/link")
	symlink(t, "docs", w.wt+"/ldir")
	symlink(t, w.out+"/o.md", w.wt+"/escape")
	if err := os.Link(w.wt+"/hlsrc.md", w.wt+"/hl"); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(w.ro+"/doc.md", w.ro+"/hl"); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(w.wt+"/fifo", 0o644); err != nil {
		t.Fatal(err)
	}
	// A root spelled through a symlink matches as spelled; components are
	// walked from its canonical form.
	symlink(t, w.wt, w.root+"/wtlink")
	spelledRoots := []Root{{w.root + "/wtlink", w.wt, false}}
	// Both roots match; the second's failure is the reason.
	lastRoots := []Root{{w.wt, w.wt, false}, {w.wt + "/link", w.wt + "/docs", false}}

	for _, tc := range []struct {
		cmd   string
		roots []Root
		want  string
	}{
		{"cat " + w.wt + "/README.md", nil, ""},
		{"head -n 5 " + w.wt + "/docs/x.md", nil, ""},
		{"wc -l " + w.wt + "/README.md", nil, ""},
		{"grep -n foo " + w.wt + "/README.md", nil, ""},
		{"rg -n foo " + w.wt + "/README.md", nil, ""},
		{"ls -l " + w.wt + "/docs", nil, ""},
		{"ls " + w.wt + "/README.md", nil, ""},
		{"cd " + w.wt + " && cat README.md", nil, ""},
		{"cd " + w.wt + " && cat docs/x.md | head -n 2", nil, ""},
		{"grep foo " + w.wt + "/README.md | head -n 5", nil, ""},
		{"grep -r foo " + w.ro, nil, ""},
		{"rg foo " + w.ro + "/sub", nil, ""},
		{"cat " + w.ro + "/hl", nil, ""},
		{"cat " + w.root + "/wtlink/README.md", spelledRoots, ""},

		{"cat README.md", nil, "path: a relative operand without a leading cd: README.md"},
		{"cat " + w.wt + "/README.md '&&' cat " + w.wt + "/README.md", nil, "path: a relative operand without a leading cd: &&"},
		{"cd " + w.wt + " && cat ../README.md", nil, "path: a . or .. component, // or a trailing /: ../README.md"},
		{"cat " + w.wt + "/docs/../README.md", nil, "path: a . or .. component, // or a trailing /: " + w.wt + "/docs/../README.md"},
		{"cat " + w.wt + "/./README.md", nil, "path: a . or .. component, // or a trailing /: " + w.wt + "/./README.md"},
		{"cat " + w.wt + "//README.md", nil, "path: a . or .. component, // or a trailing /: " + w.wt + "//README.md"},
		{"ls " + w.wt + "/docs/", nil, "path: a . or .. component, // or a trailing /: " + w.wt + "/docs/"},
		{"cd " + w.wt + "/ && cat README.md", nil, "path: a . or .. component, // or a trailing /: " + w.wt + "/"},
		{"cat " + w.wt + "/.env", nil, "path: a secret: " + w.wt + "/.env"},
		{"cat " + w.wt + "/.ENV.local", nil, "path: a secret: " + w.wt + "/.ENV.local"},
		{"cat " + w.wt + "/id_rsa", nil, "path: a secret: " + w.wt + "/id_rsa"},
		{"cat " + w.wt + "/.ssh/x", nil, "path: a secret: " + w.wt + "/.ssh/x"},
		{"cat " + w.out + "/o.md", nil, "path: not under an allowed root: " + w.out + "/o.md"},
		{"cat " + w.wt + "x/README.md", nil, "path: not under an allowed root: " + w.wt + "x/README.md"},
		{"cat " + w.wt + "/link", nil, "path: a symlink component: " + w.wt + "/link"},
		{"cat " + w.wt + "/ldir/x.md", nil, "path: a symlink component: " + w.wt + "/ldir/x.md"},
		{"cat " + w.wt + "/escape", nil, "path: a symlink component: " + w.wt + "/escape"},
		{"cat " + w.wt + "/missing.md", nil, "path: does not resolve to itself: " + w.wt + "/missing.md"},
		{"cat " + w.wt + "/docs", nil, "path: not a regular file: " + w.wt + "/docs"},
		{"cat " + w.wt + "/fifo", nil, "path: not a regular file: " + w.wt + "/fifo"},
		{"cd " + w.wt + "/README.md && cat x", nil, "path: not a directory: " + w.wt + "/README.md"},
		{"ls " + w.wt + "/fifo", nil, "path: not a regular file or directory: " + w.wt + "/fifo"},
		{"rg foo " + w.wt + "/docs", nil, "path: a directory walk outside an immutable root: " + w.wt + "/docs"},
		{"grep -r foo " + w.wt + "/README.md", nil, "path: a directory walk outside an immutable root: " + w.wt + "/README.md"},
		{"cat " + w.wt + "/hl", nil, "path: a hard-linked file: " + w.wt + "/hl"},
		{"cat " + w.root + "/wtlink/link", spelledRoots, "path: a symlink component: " + w.root + "/wtlink/link"},
		{"cat " + w.wt + "/link", lastRoots, "path: does not resolve to itself: " + w.wt + "/link"},
		{"rg foo " + w.wt + "/docs", []Root{{w.wt, w.wt, false}, {w.wt, w.wt, true}}, ""},
	} {
		c, err := ParseCommand(tc.cmd)
		if err != nil {
			t.Errorf("ParseCommand(%q): %v", tc.cmd, err)
			continue
		}
		roots := tc.roots
		if roots == nil {
			roots = w.roots
		}
		err = CheckPaths(c, roots)
		if tc.want == "" {
			if err != nil {
				t.Errorf("CheckPaths(%q): %v", tc.cmd, err)
			}
			continue
		}
		if err == nil || err.Error() != tc.want {
			t.Errorf("CheckPaths(%q) error = %v; want %q", tc.cmd, err, tc.want)
		}
	}
}

func TestPathLexClean(t *testing.T) {
	for p, want := range map[string]bool{
		"/a": true, "/a/b.c": true, "/a/..b": true,
		"": false, "/": false, "a": false, "/a/": false, "//a": false,
		"/a//b": false, "/a/./b": false, "/a/../b": false, "/a/.": false, "/a/..": false,
	} {
		if got := lexClean(p); got != want {
			t.Errorf("lexClean(%q) = %v; want %v", p, got, want)
		}
	}
}

func TestSecretPath(t *testing.T) {
	for p, want := range map[string]bool{
		"/w/.env": true, "/w/.env.local": true, "/w/.ENV": true, "/w/a.pem": true, "/w/A.KEY": true,
		"/w/id_rsa": true, "/w/aws-credentials.json": true, "/w/.netrc": true, "/w/my_Secret.txt": true,
		"/w/.ssh/config": true, "/w/.GnuPG/x": true, "/w/.aws/config": true, "/w/.kube/c": true,
		"/w/.docker/c": true, "/w/.password-store/x": true, "/w/keyrings/x": true,
		"/w/README.md": false, "/w/env": false, "/w/xid_rsa": false, "/w/key": false,
		"/w/.sshx/a": false, "/w/a.pem.txt": false,
	} {
		if got := secretPath(p); got != want {
			t.Errorf("secretPath(%q) = %v; want %v", p, got, want)
		}
	}
}

func TestPathTouches(t *testing.T) {
	root := isolate(t)
	mkdir(t, root+"/resolved/g")
	symlink(t, root+"/resolved", root+"/via")
	for _, tc := range []struct {
		touched []string
		line    string
		want    bool
	}{
		{[]string{root + "/resolved/g"}, root + "/resolved/g", true},
		{[]string{root + "/resolved/g/f"}, root + "/resolved/g", true},
		{[]string{root + "/resolved/gx"}, root + "/resolved/g", false},
		{[]string{root + "/resolved"}, root + "/resolved/g", false},
		{[]string{root + "/resolved/g/f"}, root + "/via/g", true},
		{[]string{root + "/via/g/f"}, root + "/via/g", true},
		{[]string{root + "/missing/f"}, root + "/missing", true},
		{nil, root + "/resolved/g", false},
	} {
		if got := Touches(tc.touched, tc.line); got != tc.want {
			t.Errorf("Touches(%q, %q) = %v; want %v", tc.touched, tc.line, got, tc.want)
		}
	}
}

// rootsWorld lays out a worktree, a crew dir with artifacts and grants for
// branch feat/x, a grant dir and an ro dir under an isolated root.
type rootsWorld struct {
	in               RootsInput
	art, grants, grt string
	ro               string
}

func newRootsWorld(t *testing.T) rootsWorld {
	root := isolate(t)
	crew := root + "/crew"
	w := rootsWorld{
		in: RootsInput{
			Home: os.Getenv("HOME"), Work: root + "/wt", CrewDir: crew, Branch: "feat/x",
		},
		art:    crew + "/artifacts/feat/x",
		grants: crew + "/grants/feat/x",
		grt:    root + "/grant",
		ro:     root + "/ro",
	}
	mkdir(t, w.in.Work)
	mkdir(t, w.art)
	mkdir(t, w.grt)
	mkdir(t, w.ro)
	w.in.RORoots = []string{w.ro}
	if err := os.MkdirAll(crew+"/grants/feat", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(w.grants, []byte(w.grt+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return w
}

func okValidate(line string) (string, error) { return filepath.EvalSymlinks(line) }

func TestBuildRoots(t *testing.T) {
	t.Run("all roots", func(t *testing.T) {
		w := newRootsWorld(t)
		got, err := BuildRoots(w.in, []string{w.grt + "/f"}, okValidate)
		if err != nil {
			t.Fatal(err)
		}
		want := []Root{
			{w.in.Work, w.in.Work, false},
			{w.art, w.art, false},
			{w.grt, w.grt, false},
			{w.ro, w.ro, true},
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("BuildRoots = %+v; want %+v", got, want)
		}
	})

	t.Run("HOME does not resolve", func(t *testing.T) {
		w := newRootsWorld(t)
		w.in.Home += "/missing"
		_, err := BuildRoots(w.in, nil, okValidate)
		if err == nil || err.Error() != "path: HOME does not resolve" {
			t.Errorf("error = %v", err)
		}
	})

	t.Run("untouched grant never reaches validate", func(t *testing.T) {
		w := newRootsWorld(t)
		called := false
		got, err := BuildRoots(w.in, []string{w.in.Work + "/a"}, func(string) (string, error) {
			called = true
			return "", errors.New("unexpected")
		})
		if err != nil {
			t.Fatal(err)
		}
		if called {
			t.Error("validate called for an untouched grant")
		}
		if hasCanon(got, w.grt) {
			t.Errorf("untouched grant became a root: %+v", got)
		}
	})

	t.Run("validate error drops the grant", func(t *testing.T) {
		w := newRootsWorld(t)
		got, err := BuildRoots(w.in, []string{w.grt}, func(string) (string, error) {
			return "", errors.New("no")
		})
		if err != nil {
			t.Fatal(err)
		}
		if hasCanon(got, w.grt) {
			t.Errorf("grant kept despite validate error: %+v", got)
		}
	})

	t.Run("unclean grant spelling matches as canonical", func(t *testing.T) {
		w := newRootsWorld(t)
		line := w.grt + "/"
		if err := os.WriteFile(w.grants, []byte("\n"+line+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		got, err := BuildRoots(w.in, []string{w.grt + "/f"}, func(l string) (string, error) {
			return filepath.Clean(l), nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got[2], Root{w.grt, w.grt, false}) {
			t.Errorf("grant root = %+v", got)
		}
	})

	for _, tc := range []struct {
		name    string
		mutate  func(t *testing.T, w *rootsWorld)
		dropped func(w rootsWorld) string
	}{
		{"artifacts dir that is a symlink is dropped", func(t *testing.T, w *rootsWorld) {
			replaceWithSymlink(t, w.art)
		}, func(w rootsWorld) string { return w.art }},
		{"symlinked branch parent dir drops artifacts", func(t *testing.T, w *rootsWorld) {
			replaceWithSymlink(t, filepath.Dir(w.art))
		}, func(w rootsWorld) string { return w.art }},
		{"symlinked branch parent dir drops grants", func(t *testing.T, w *rootsWorld) {
			replaceWithSymlink(t, filepath.Dir(w.grants))
		}, func(w rootsWorld) string { return w.grt }},
		{"grants file that is a symlink is ignored", func(t *testing.T, w *rootsWorld) {
			resolved := w.grants + ".resolved"
			if err := os.Rename(w.grants, resolved); err != nil {
				t.Fatal(err)
			}
			symlink(t, resolved, w.grants)
		}, func(w rootsWorld) string { return w.grt }},
		{"symlinked worktree is dropped", func(t *testing.T, w *rootsWorld) {
			link := filepath.Dir(w.in.Work) + "/wtlink"
			symlink(t, w.in.Work, link)
			w.in.Work = link
		}, func(w rootsWorld) string { return filepath.Dir(w.in.Work) + "/wt" }},
		{"worktree equal to HOME is dropped", func(t *testing.T, w *rootsWorld) {
			w.in.Work = w.in.Home
		}, func(w rootsWorld) string { return w.in.Home }},
		{"worktree that is an ancestor of HOME is dropped", func(t *testing.T, w *rootsWorld) {
			w.in.Work = filepath.Dir(w.in.Home)
		}, func(w rootsWorld) string { return w.in.Work }},
		{"ro root that is not a dir is dropped", func(t *testing.T, w *rootsWorld) {
			w.in.RORoots = []string{w.ro + "/missing"}
		}, func(w rootsWorld) string { return w.ro + "/missing" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newRootsWorld(t)
			tc.mutate(t, &w)
			got, err := BuildRoots(w.in, []string{w.grt + "/f"}, okValidate)
			if err != nil {
				t.Fatal(err)
			}
			if d := tc.dropped(w); hasCanon(got, d) {
				t.Errorf("%s kept: %+v", d, got)
			}
			if len(got) != 3 {
				t.Errorf("want the 3 other roots kept, got %+v", got)
			}
		})
	}
}

func hasCanon(roots []Root, canon string) bool {
	for _, r := range roots {
		if r.Canon == canon {
			return true
		}
	}
	return false
}

// replaceWithSymlink moves dir aside and puts a symlink to it in its place.
func replaceWithSymlink(t *testing.T, dir string) {
	t.Helper()
	resolved := dir + ".resolved"
	if err := os.Rename(dir, resolved); err != nil {
		t.Fatal(err)
	}
	symlink(t, resolved, dir)
}

func TestBranchDirsOKPath(t *testing.T) {
	root := isolate(t)
	mkdir(t, root+"/b/feat/x")
	for _, tc := range []struct {
		branch   string
		withLeaf bool
		want     bool
	}{
		{"feat/x", true, true},
		{"feat/x", false, true},
		{"feat/y", false, true},
		{"feat/y", true, false},
		{"other/x", false, false},
		{"feat//x", true, true},
		{"x", false, true},
		{"", false, false},
	} {
		if got := branchDirsOK(root+"/b", tc.branch, tc.withLeaf); got != tc.want {
			t.Errorf("branchDirsOK(%q, %v) = %v; want %v", tc.branch, tc.withLeaf, got, tc.want)
		}
	}
}
