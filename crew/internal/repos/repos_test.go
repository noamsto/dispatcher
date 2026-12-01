package repos

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func mkbus(t *testing.T, dir string) string {
	t.Helper()
	common := filepath.Join(dir, ".git")
	if err := os.MkdirAll(filepath.Join(common, "crew"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(common, "crew", "events.jsonl"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	return common
}

func envOf(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func discover(t *testing.T, o Options) ([]Repo, string) {
	t.Helper()
	var errb bytes.Buffer
	o.Stderr = &errb
	if o.Prefix == "" {
		o.Prefix = "crew: rate --sweep-all"
	}
	return Discover(o), errb.String()
}

func commons(rs []Repo) []string {
	out := []string{}
	for _, r := range rs {
		out = append(out, r.Common)
	}
	return out
}

func TestWalkFindsNestedAndWorktreesIgnoresHiddenAndDeep(t *testing.T) {
	root := t.TempDir()
	a := mkbus(t, filepath.Join(root, "a"))
	g := mkbus(t, filepath.Join(root, "g", "c"))
	w := mkbus(t, filepath.Join(root, ".worktrees", "w"))
	mkbus(t, filepath.Join(root, ".hidden", "x"))
	// .git/crew/events.jsonl is 3 deep below the repo dir: repo at depth 3
	// puts the file at depth 6, repo at depth 4 puts it at 7.
	deepOK := mkbus(t, filepath.Join(root, "d1", "d2", "d3"))
	mkbus(t, filepath.Join(root, "e1", "e2", "e3", "e4"))

	rs, errs := discover(t, Options{Roots: []string{root}, Registry: filepath.Join(root, "none"), Getenv: envOf(nil)})
	want := []string{w, a, deepOK, g}
	if got := commons(rs); !reflect.DeepEqual(got, want) {
		t.Fatalf("commons = %v, want %v", got, want)
	}
	for _, r := range rs {
		if r.Status != "ok" {
			t.Errorf("%s status %q", r.Common, r.Status)
		}
	}
	if errs != "" {
		t.Errorf("stderr = %q", errs)
	}
}

func TestRegistryOutsideRootDedupedSorted(t *testing.T) {
	root, other := t.TempDir(), t.TempDir()
	a := mkbus(t, filepath.Join(root, "a"))
	z := mkbus(t, filepath.Join(other, "z"))
	reg := filepath.Join(t.TempDir(), "repos")
	if err := os.WriteFile(reg, []byte(z+"\n"+a+"\n\n"+a+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	rs, _ := discover(t, Options{Roots: []string{root}, Registry: reg, Getenv: envOf(nil)})
	want := []string{a, z}
	if strings.Compare(z, a) < 0 {
		want = []string{z, a}
	}
	if got := commons(rs); !reflect.DeepEqual(got, want) {
		t.Fatalf("commons = %v, want %v", got, want)
	}
}

func TestStatusGoneAndNoBus(t *testing.T) {
	root := t.TempDir()
	nobus := filepath.Join(root, "nb", ".git")
	if err := os.MkdirAll(nobus, 0o755); err != nil {
		t.Fatal(err)
	}
	gone := filepath.Join(root, "missing", ".git")
	ok := mkbus(t, filepath.Join(root, "ok"))
	reg := filepath.Join(t.TempDir(), "repos")
	if err := os.WriteFile(reg, []byte(gone+"\n"+nobus+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	rs, _ := discover(t, Options{Roots: []string{t.TempDir()}, Registry: reg, Getenv: envOf(nil)})
	got := map[string]Status{}
	for _, r := range rs {
		got[r.Common] = r.Status
	}
	// The gone entry is pruned before it is listed.
	want := map[string]Status{nobus: "no bus"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	_ = ok
}

func TestNonDirRootWarnsAndNoneFoundNote(t *testing.T) {
	file := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	empty := t.TempDir()
	rs, errs := discover(t, Options{Roots: []string{file + "\n" + empty}, Registry: filepath.Join(empty, "none"), Getenv: envOf(nil)})
	if len(rs) != 0 {
		t.Fatalf("rs = %v", rs)
	}
	want := "crew: rate --sweep-all: " + file + " is not a directory\n" +
		"crew: rate --sweep-all: no repo with a crew bus found (roots: " + file + " " + empty + ")\n"
	if errs != want {
		t.Fatalf("stderr = %q, want %q", errs, want)
	}
}

func TestRootsResolution(t *testing.T) {
	home, r1, r2, flag := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	h := mkbus(t, filepath.Join(home, "h"))
	a := mkbus(t, filepath.Join(r1, "a"))
	b := mkbus(t, filepath.Join(r2, "b"))
	f := mkbus(t, filepath.Join(flag, "f"))
	reg := filepath.Join(home, "none")

	cases := []struct {
		name  string
		roots []string
		env   map[string]string
		want  []string
	}{
		{"home default", nil, map[string]string{"HOME": home}, []string{h}},
		{"env split", nil, map[string]string{"HOME": home, "CREW_SWEEP_ROOTS": r1 + ":" + r2}, []string{a, b}},
		{"flag overrides env", []string{flag}, map[string]string{"HOME": home, "CREW_SWEEP_ROOTS": r1}, []string{f}},
		{"flag with colon", []string{r1 + ":" + r2}, map[string]string{"HOME": home}, []string{a, b}},
		{"trailing colon", nil, map[string]string{"HOME": home, "CREW_SWEEP_ROOTS": r1 + ":"}, []string{a}},
	}
	for _, c := range cases {
		rs, errs := discover(t, Options{Roots: c.roots, Registry: reg, Getenv: envOf(c.env)})
		got := commons(rs)
		if len(c.want) > 1 && c.want[0] > c.want[1] {
			c.want[0], c.want[1] = c.want[1], c.want[0]
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %v want %v (stderr %q)", c.name, got, c.want, errs)
		}
	}
}

func TestUnreadableDirDoesNotAbort(t *testing.T) {
	root := t.TempDir()
	locked := filepath.Join(root, "a", "locked")
	if err := os.MkdirAll(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	b := mkbus(t, filepath.Join(root, "b"))

	rs, _ := discover(t, Options{Roots: []string{root}, Registry: filepath.Join(root, "none"), Getenv: envOf(nil)})
	if got := commons(rs); !reflect.DeepEqual(got, []string{b}) {
		t.Fatalf("commons = %v", got)
	}
}

func TestSymlinksNotFollowed(t *testing.T) {
	root, elsewhere := t.TempDir(), t.TempDir()
	mkbus(t, filepath.Join(elsewhere, "r"))
	if err := os.Symlink(filepath.Join(elsewhere, "r"), filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	rs, _ := discover(t, Options{Roots: []string{root}, Registry: filepath.Join(root, "none"), Getenv: envOf(nil)})
	if len(rs) != 0 {
		t.Fatalf("followed symlink: %v", rs)
	}
}

func TestRegistryPath(t *testing.T) {
	if got := RegistryPath(envOf(map[string]string{"HOME": "/h"})); got != "/h/.local/share/crew/repos" {
		t.Errorf("home: %s", got)
	}
	if got := RegistryPath(envOf(map[string]string{"HOME": "/h", "XDG_DATA_HOME": "/x"})); got != "/x/crew/repos" {
		t.Errorf("xdg: %s", got)
	}
}

func TestName(t *testing.T) {
	cases := []struct{ common, origin, want string }{
		{"/w/proj/.git", "https://github.com/acme/alpha.git", "acme/alpha"},
		{"/w/proj/.git", "https://github.com/acme/alpha", "acme/alpha"},
		{"/w/proj/.git", "git@github.com:acme/alpha.git", "acme/alpha"},
		{"/w/proj/.git", "ssh://git@host.example/acme/alpha.git", "acme/alpha"},
		{"/w/proj/.git", "", "proj"},
		{"/w/proj/.git", "/srv/local/repo", "proj"},
		{"/srv/name.git", "", "name"},
		{"/srv/bare", "", "bare"},
	}
	for _, c := range cases {
		if got := Name(c.common, c.origin); got != c.want {
			t.Errorf("Name(%q,%q) = %q, want %q", c.common, c.origin, got, c.want)
		}
	}
}

func TestLabelSanitizesTheNameItShows(t *testing.T) {
	const origin = "https://github.com/owner/my repo+x\u202e\u200b.git"
	if got, want := Label("/w/proj/.git", origin), "owner/my?repo?x??"; got != want {
		t.Errorf("Label = %q, want %q", got, want)
	}
	if got, want := Label("/w/proj/.git", "git@github.com:acme/alpha.git"), "acme/alpha"; got != want {
		t.Errorf("Label of a plain origin = %q, want %q", got, want)
	}
}

func TestValidIdent(t *testing.T) {
	for s, want := range map[string]bool{
		"acme/alpha":                 true,
		"worker:feat/x#s1-2":         true,
		"/git/a_b/.git":              true,
		"me@host.local":              true,
		strings.Repeat("a", 120):     true,
		"":                           false,
		strings.Repeat("a", 121):     false,
		"a b":                        false,
		"a?b":                        false,
		"a*":                         false,
		"$(id)":                      false,
		"x;y":                        false,
		"a\nb":                       false,
		"café":                       false,
		"name·x":                     false,
		"zero\u200bwidth":            false,
		"https://github.com/o/r/1":   true,
		"https://github.com/o/r?x=1": false,
	} {
		if got := ValidIdent(s); got != want {
			t.Errorf("ValidIdent(%q) = %v, want %v", s, got, want)
		}
		if want && Sanitize(s) != s {
			t.Errorf("Sanitize(%q) = %q: a valid identifier changes", s, Sanitize(s))
		}
	}
}

// Register is `_registry_add`: it makes the registry's directory, appends the
// line once, and treats an exact line already there as done.
func TestRegisterAppendsOnceAndCreatesTheDir(t *testing.T) {
	reg := filepath.Join(t.TempDir(), "nested", "crew", "repos")
	read := func() string {
		t.Helper()
		data, err := os.ReadFile(reg)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	if err := Register(reg, "/w/a/.git"); err != nil {
		t.Fatal(err)
	}
	if got := read(); got != "/w/a/.git\n" {
		t.Fatalf("registry %q", got)
	}
	for _, common := range []string{"/w/a/.git", "/w/b/.git", "/w/a/.git", "/w/b/.git"} {
		if err := Register(reg, common); err != nil {
			t.Fatal(err)
		}
	}
	if got := read(); got != "/w/a/.git\n/w/b/.git\n" {
		t.Errorf("registry %q, want each line once", got)
	}
	// A line that only contains the path is not the exact line.
	if err := Register(reg, "/w/a"); err != nil {
		t.Fatal(err)
	}
	if got := read(); got != "/w/a/.git\n/w/b/.git\n/w/a\n" {
		t.Errorf("registry %q, want the prefix path added", got)
	}
}

func TestRegisterReportsAnUnwritableRegistry(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Register(filepath.Join(blocker, "crew", "repos"), "/w/a/.git"); err == nil {
		t.Error("registering under a regular file succeeded")
	}
}

// Registered reads the registry alone: a bus the walk would find is no member.
func TestRegisteredIsTheRegistryOnly(t *testing.T) {
	root := t.TempDir()
	a := mkbus(t, filepath.Join(root, "a"))
	z := mkbus(t, filepath.Join(root, "z"))
	mkbus(t, filepath.Join(root, "walk-only"))
	gone := filepath.Join(root, "gone", ".git")
	data := t.TempDir()
	reg := filepath.Join(data, "crew", "repos")
	if err := os.MkdirAll(filepath.Dir(reg), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(reg, []byte(z+"\n"+gone+"\n\n"+a+"\n"+z+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	env := envOf(map[string]string{"XDG_DATA_HOME": data, "CREW_SWEEP_ROOTS": root, "HOME": root})
	want := []Repo{{a, StatusOK}, {z, StatusOK}}
	if got := Registered("", env); !reflect.DeepEqual(got, want) {
		t.Errorf("Registered = %v, want %v", got, want)
	}
	if got := Registered(filepath.Join(data, "absent"), env); len(got) != 0 {
		t.Errorf("a missing registry lists %v", got)
	}
}

func TestDiscoverPrunesGoneEntries(t *testing.T) {
	root := t.TempDir()
	live := mkbus(t, filepath.Join(root, "live"))
	gone := filepath.Join(root, "missing", ".git")
	reg := filepath.Join(root, "data", "crew", "repos")
	if err := os.MkdirAll(filepath.Dir(reg), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(reg, []byte(gone+"\n"+live+"\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	opts := Options{Registry: reg, Roots: []string{filepath.Join(root, "empty")}, Getenv: envOf(nil)}
	if err := os.Mkdir(opts.Roots[0], 0o755); err != nil {
		t.Fatal(err)
	}
	_, stderr := discover(t, opts)
	if want := "crew: rate --sweep-all: pruned " + gone + " (git dir gone)\n"; stderr != want {
		t.Errorf("stderr %q, want %q", stderr, want)
	}
	data, err := os.ReadFile(reg)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != live+"\n" {
		t.Fatalf("registry %q, want only the live entry", data)
	}
	info, err := os.Stat(reg)
	if err != nil || info.Mode().Perm() != 0o640 {
		t.Errorf("registry mode %v, err %v", info, err)
	}
	if left, _ := filepath.Glob(reg + ".tmp*"); len(left) != 0 {
		t.Errorf("temp files left: %v", left)
	}
	// Once per run: a later gone entry is not pruned by the second read.
	if err := os.WriteFile(reg, []byte(gone+"\n"+live+"\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	discover(t, opts)
	if data, _ := os.ReadFile(reg); string(data) != gone+"\n"+live+"\n" {
		t.Errorf("second discovery rewrote the registry: %q", data)
	}
}

func TestPruneKeepsUnreadableEntriesAndMissingRegistry(t *testing.T) {
	root := t.TempDir()
	Prune(filepath.Join(root, "absent", "repos"))
	if _, err := os.Stat(filepath.Join(root, "absent")); err == nil {
		t.Error("Prune created a missing registry's directory")
	}
	reg := filepath.Join(root, "repos")
	long := filepath.Join(root, strings.Repeat("x", 5000), ".git") // ENAMETOOLONG, not ErrNotExist
	if err := os.WriteFile(reg, []byte(long+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if dropped := Prune(reg); len(dropped) != 0 {
		t.Errorf("Prune dropped %v", dropped)
	}
	if data, _ := os.ReadFile(reg); string(data) != long+"\n" {
		t.Errorf("registry %q, want the unreadable entry kept", data)
	}
}

func TestRegisterRefusesTempDir(t *testing.T) {
	t.Setenv("CREW_REGISTRY_ALLOW_TMP", "")
	root := t.TempDir()
	reg := filepath.Join(root, "data", "crew", "repos")
	common := filepath.Join(os.TempDir(), "repo", ".git")
	if err := Register(reg, common); !errors.Is(err, ErrTempRegistry) {
		t.Fatalf("err %v, want ErrTempRegistry", err)
	}
	if _, err := os.Stat(reg); err == nil {
		t.Error("refused Register wrote the registry")
	}
	// A sibling that only shares the prefix is not under the temp dir.
	if err := Register(reg, "/tmpx/repo/.git"); err != nil {
		t.Errorf("prefix sibling refused: %v", err)
	}
	t.Setenv("CREW_REGISTRY_ALLOW_TMP", "1")
	if err := Register(reg, common); err != nil {
		t.Fatal(err)
	}
	if got := registryLines(reg); !slices.Contains(got, common) {
		t.Errorf("registry %v lacks %s", got, common)
	}
}

func TestIndexProblem(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	good := mkbus(t, filepath.Join(dir, "r"))
	notGit := filepath.Join(dir, "plain")
	if err := os.MkdirAll(notGit, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(filepath.Join(dir, "r"), link); err != nil {
		t.Fatal(err)
	}
	for in, want := range map[string]string{
		good:                        "",
		"rel/.git":                  "not an absolute path",
		filepath.Join(dir, "gone"):  "gone",
		filepath.Join(link, ".git"): "not a resolved path",
		notGit:                      "not a .git dir",
		file:                        "not a directory",
	} {
		if got := IndexProblem(in); got != want {
			t.Errorf("IndexProblem(%q) = %q, want %q", in, got, want)
		}
	}
	if os.Geteuid() == 0 {
		t.Log("running as root; the unreadable-parent case is not exercised")
		return
	}
	locked := filepath.Join(dir, "locked")
	if err := os.Mkdir(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(locked, 0o755) }()
	if got := IndexProblem(filepath.Join(locked, "r", ".git")); !strings.HasPrefix(got, "cannot be read: ") {
		t.Errorf("IndexProblem under an unreadable parent = %q, want a %q prefix", got, "cannot be read: ")
	}
}

func TestDiscoverProblems(t *testing.T) {
	root := t.TempDir()
	valid := mkbus(t, filepath.Join(root, "a"))
	missing := filepath.Join(root, "nope")
	// A registry that is a directory makes os.ReadFile fail (EISDIR).
	reg := filepath.Join(root, "regdir")
	if err := os.Mkdir(reg, 0o755); err != nil {
		t.Fatal(err)
	}
	opts := Options{
		Registry: reg,
		Roots:    []string{root, missing},
		Getenv:   envOf(nil),
		Prefix:   "crew: rate --sweep-all",
	}

	var problems []string
	collect := opts
	collect.Problems = &problems
	if got := commons(Discover(collect)); !reflect.DeepEqual(got, []string{valid}) {
		t.Fatalf("commons = %v, want %v", got, []string{valid})
	}
	if len(problems) != 2 {
		t.Fatalf("problems = %v, want 2", problems)
	}
	if want := "registry " + reg + " cannot be read: "; !strings.HasPrefix(problems[0], want) {
		t.Errorf("registry problem = %q, want prefix %q", problems[0], want)
	}
	if want := missing + " is not a directory"; problems[1] != want {
		t.Errorf("root problem = %q, want %q", problems[1], want)
	}

	var errb bytes.Buffer
	plain := opts
	plain.Stderr = &errb
	if got := commons(Discover(plain)); !reflect.DeepEqual(got, []string{valid}) {
		t.Fatalf("plain commons = %v, want %v", got, []string{valid})
	}
	if len(problems) != 2 {
		t.Errorf("plain Discover appended %v, want nothing", problems[2:])
	}
	if want := opts.Prefix + ": registry " + reg + " cannot be read: "; strings.Contains(errb.String(), want) {
		t.Errorf("stderr = %q, want it not to contain %q", errb.String(), want)
	}
	if want := opts.Prefix + ": " + missing + " is not a directory\n"; !strings.Contains(errb.String(), want) {
		t.Errorf("stderr = %q, want it to contain %q", errb.String(), want)
	}
}

func TestDiscoverStrictUnreadableRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root; an unreadable directory is still readable")
	}
	root := t.TempDir()
	if err := os.Chmod(root, 0); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(root, 0o755) }()

	var problems []string
	opts := Options{
		Registry: filepath.Join(t.TempDir(), "none"),
		Roots:    []string{root},
		Getenv:   envOf(nil),
		Problems: &problems,
	}
	if rs := Discover(opts); len(rs) != 0 {
		t.Fatalf("rs = %v, want none", rs)
	}
	if len(problems) != 1 {
		t.Fatalf("problems = %v, want 1", problems)
	}
	if want := root + " cannot be read: "; !strings.HasPrefix(problems[0], want) {
		t.Errorf("problem = %q, want prefix %q", problems[0], want)
	}

	var errb bytes.Buffer
	plain := opts
	plain.Problems = nil
	plain.Stderr = &errb
	if rs := Discover(plain); len(rs) != 0 {
		t.Fatalf("plain rs = %v, want none", rs)
	}
	if len(problems) != 1 {
		t.Errorf("plain Discover appended %v, want nothing", problems[1:])
	}
	if strings.Contains(errb.String(), "cannot be read") {
		t.Errorf("plain stderr = %q, want no root note", errb.String())
	}
}

func TestDiscoverStrictSymlinkRoot(t *testing.T) {
	real := t.TempDir()
	mkbus(t, filepath.Join(real, "r"))
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}

	var problems []string
	opts := Options{
		Registry: filepath.Join(t.TempDir(), "none"),
		Roots:    []string{link},
		Getenv:   envOf(nil),
		Problems: &problems,
	}
	if rs := Discover(opts); len(rs) != 0 {
		t.Fatalf("rs = %v, want none", rs)
	}
	if len(problems) != 1 {
		t.Fatalf("problems = %v, want 1", problems)
	}
	if want := link + " is a symlink the sweep does not follow"; problems[0] != want {
		t.Errorf("problem = %q, want %q", problems[0], want)
	}

	var errb bytes.Buffer
	plain := opts
	plain.Problems = nil
	plain.Stderr = &errb
	if rs := Discover(plain); len(rs) != 0 {
		t.Fatalf("plain rs = %v, want none", rs)
	}
	if len(problems) != 1 {
		t.Errorf("plain Discover appended %v, want nothing", problems[1:])
	}
	if strings.Contains(errb.String(), "symlink") {
		t.Errorf("plain stderr = %q, want no symlink note", errb.String())
	}
}
