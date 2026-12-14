package policy

import (
	"os"
	"path/filepath"
	"testing"
)

func testContext(t *testing.T) Context {
	t.Helper()
	root := isolate(t)
	work := filepath.Join(root, "work")
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	return Context{
		Engine:      "claude",
		Work:        work,
		Branch:      "feat/x",
		CrewDir:     filepath.Join(root, "state", "crew", "crews", "c1"),
		RepoCrewDir: filepath.Join(root, "repo", ".git", "crew"),
		SocketDir:   filepath.Join(root, "run"),
		StateRoot:   filepath.Join(root, "state", "crew"),
		Home:        filepath.Join(root, "home"),
	}
}

func TestNewRefuses(t *testing.T) {
	tests := []struct {
		name string
		edit func(*Context)
	}{
		{"work root", func(c *Context) { c.Work = "/" }},
		{"work is home", func(c *Context) { c.Work = c.Home }},
		{"work ancestor of home", func(c *Context) { c.Work = filepath.Dir(c.Home) }},
		{"unknown engine", func(c *Context) { c.Engine = "codex" }},
		{"relative work", func(c *Context) { c.Work = "work" }},
		{"relative crew dir", func(c *Context) { c.CrewDir = "crew" }},
		{"relative repo crew dir", func(c *Context) { c.RepoCrewDir = "" }},
		{"relative state root", func(c *Context) { c.StateRoot = "" }},
		{"relative home", func(c *Context) { c.Home = "" }},
		{"relative socket dir", func(c *Context) { c.SocketDir = "run" }},
		{"relative ro root", func(c *Context) { c.RORoots = []string{"ro"} }},
		{"missing work", func(c *Context) { c.Work = filepath.Join(c.Work, "nope") }},
		{"empty branch", func(c *Context) { c.Branch = "" }},
		{"slug without push url", func(c *Context) { c.Scope = Scope{Slug: "acme/widget"} }},
		{"push url without slug", func(c *Context) { c.Scope = Scope{PushURL: "git@github.com:acme/widget.git"} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := testContext(t)
			tt.edit(&c)
			if p, err := New(c); err == nil {
				t.Fatalf("New accepted %+v: %+v", tt.name, p)
			}
		})
	}
}

// TestNewPinsScope: the scope dispatch passed is kept as given, with or without
// a repo record.
func TestNewPinsScope(t *testing.T) {
	for _, s := range []Scope{
		{Slug: "acme/widget", PushURL: "git@github.com:acme/widget.git", Base: "main"},
		{Base: "feat/parent"},
		{},
	} {
		c := testContext(t)
		c.Scope = s
		p, err := New(c)
		if err != nil {
			t.Fatal(err)
		}
		if p.c.Scope != s {
			t.Errorf("scope = %+v, want %+v", p.c.Scope, s)
		}
	}
}

func TestNewRefusesWorkSymlinkToHome(t *testing.T) {
	c := testContext(t)
	link := filepath.Join(filepath.Dir(c.Work), "link")
	if err := os.Symlink(c.Home, link); err != nil {
		t.Fatal(err)
	}
	c.Work = link
	if _, err := New(c); err == nil {
		t.Fatal("New accepted a work symlink to home")
	}
}

func TestNewDerivesRoots(t *testing.T) {
	c := testContext(t)
	link := filepath.Join(filepath.Dir(c.Work), "link")
	if err := os.Symlink(c.Work, link); err != nil {
		t.Fatal(err)
	}
	c.Work = link
	p, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	for name, got := range map[string][2]string{
		"work":         {p.work, mustResolve(t, link)},
		"lexWork":      {p.lexWork, link},
		"artifactsDir": {p.artifactsDir, filepath.Join(c.RepoCrewDir, "artifacts", "feat/x")},
		"grantsFile":   {p.grantsFile, filepath.Join(c.RepoCrewDir, "grants", "feat/x")},
		"supRoot":      {p.supRoot, filepath.Join(c.CrewDir, "sup")},
		"policyRoot":   {p.policyRoot, filepath.Join(c.StateRoot, "policy")},
		"crewsRoot":    {p.crewsRoot, filepath.Join(c.StateRoot, "crews")},
	} {
		if got[0] != got[1] {
			t.Errorf("%s = %q, want %q", name, got[0], got[1])
		}
	}
}

func mustResolve(t *testing.T, path string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return r
}
