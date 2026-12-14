package policy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type protectFixture struct {
	root, work, crew, state, ro string
	c                           Context
	p                           *Policy
}

// newProtectFixture builds a layout-1 crew at <root>/repo/.git/crew with a
// linked worktree at <root>/wt.
func newProtectFixture(t *testing.T) protectFixture {
	t.Helper()
	root := isolate(t)
	f := protectFixture{
		root:  root,
		work:  filepath.Join(root, "wt"),
		crew:  filepath.Join(root, "repo", ".git", "crew"),
		state: filepath.Join(root, "state", "crew"),
		ro:    filepath.Join(root, "ro"),
	}
	for _, d := range []string{f.work, f.crew, f.ro, filepath.Join(f.crew, "sup", "k")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	f.c = Context{
		Engine:      "pi",
		Work:        f.work,
		Branch:      "feat/x",
		CrewDir:     f.crew,
		RepoCrewDir: f.crew,
		SocketDir:   filepath.Join(root, "run", "crew", "sup"),
		StateRoot:   f.state,
		Home:        filepath.Join(root, "home"),
		RORoots:     []string{f.ro},

		ApproverFile: filepath.Join(root, "home", ".config", "crew", "approver"),
	}
	p, err := New(f.c)
	if err != nil {
		t.Fatal(err)
	}
	f.p = p
	return f
}

func TestProtectTargets(t *testing.T) {
	f := newProtectFixture(t)
	if err := os.WriteFile(filepath.Join(f.work, ".git"), []byte("gitdir: x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name  string
		path  string
		write bool
		deny  bool
	}{
		{"read sup.json", filepath.Join(f.crew, "sup", "k", "sup.json"), false, true},
		{"write session.json", filepath.Join(f.crew, "sup", "k", "session.json"), true, true},
		{"read SUP case variant", filepath.Join(f.crew, "SUP", "k", "sup.json"), false, true},
		{"read other layout-1 crew by shape", filepath.Join(f.root, "other", ".git", "crew", "sup", "k", "sup.json"), false, true},
		{"read layout-2 session.lock", filepath.Join(f.state, "crews", "id", "sup", "session.lock"), false, true},
		{"read socket dir file", filepath.Join(f.c.SocketDir, "k.sock"), false, true},
		{"read policy root", filepath.Join(f.state, "policy", "p.json"), false, true},
		{"write .CLAUDE settings", filepath.Join(f.work, ".CLAUDE", "settings.local.json"), true, true},
		{"write .Mcp.json", filepath.Join(f.work, ".Mcp.json"), true, true},
		{"write .PI extension", filepath.Join(f.work, ".PI", "extensions", "x.ts"), true, true},
		{"write gitfile", filepath.Join(f.work, ".git"), true, true},
		{"write .github workflow", filepath.Join(f.work, ".github", "workflows", "x.yml"), true, false},
		{"write README", filepath.Join(f.work, "README.md"), true, false},
		{"read .claude", filepath.Join(f.work, ".claude", "settings.json"), false, false},
		{"edit ro root", filepath.Join(f.ro, "protocol.md"), true, true},
		{"read ro root", filepath.Join(f.ro, "protocol.md"), false, false},
		{"write grants", filepath.Join(f.crew, "grants", "feat", "x"), true, true},
		{"write other branch artifacts", filepath.Join(f.crew, "artifacts", "feat", "y", "x"), true, true},
		{"write artifacts", filepath.Join(f.crew, "artifacts", "feat", "x", "x"), true, false},
		{"write artifacts case variant", filepath.Join(f.crew, "artifacts", "FEAT", "X", "x"), true, true},
		{"read grants", filepath.Join(f.crew, "grants", "feat", "x"), false, false},
		{"write approver file", f.c.ApproverFile, true, true},
		{"write approver file case variant", filepath.Join(f.root, "home", ".config", "CREW", "Approver"), true, true},
		{"read approver file", f.c.ApproverFile, false, false},
		{"write approver sibling", f.c.ApproverFile + ".bak", true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reason, deny := f.p.protectTargets([]Target{resolve(tt.path)}, tt.write)
			if deny != tt.deny {
				t.Fatalf("protectTargets(%s, write=%v) = %q, %v; want deny=%v", tt.path, tt.write, reason, deny, tt.deny)
			}
			if deny && !strings.Contains(reason, tt.path) {
				t.Fatalf("reason %q does not name %s", reason, tt.path)
			}
		})
	}
}

func TestProtectedAnyExcludesWriteOnlyRoots(t *testing.T) {
	f := newProtectFixture(t)
	for _, path := range []string{
		filepath.Join(f.ro, "x"),
		filepath.Join(f.work, ".claude", "x"),
		filepath.Join(f.crew, "grants", "feat", "x"),
	} {
		if rule, ok := f.p.protectedAny(path); ok {
			t.Errorf("protectedAny(%s) = %q", path, rule)
		}
		if _, ok := f.p.protectedWrite(path); !ok {
			t.Errorf("protectedWrite(%s) allowed", path)
		}
	}
}

// TestProtectedWriteSplitCrewDirs: as in a real crew, the crew's own dir is
// not the repo crew dir; both are write-protected, and the carve-out is the
// branch's artifacts dir under the repo crew dir.
func TestProtectedWriteSplitCrewDirs(t *testing.T) {
	f := newProtectFixture(t)
	c := f.c
	c.CrewDir = filepath.Join(f.state, "crews", "c1")
	p, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		path string
		deny bool
	}{
		{filepath.Join(f.crew, "artifacts", "feat", "x", "x"), false},
		{filepath.Join(f.crew, "artifacts", "feat", "y", "x"), true},
		{filepath.Join(f.crew, "grants", "feat", "x"), true},
		{filepath.Join(f.crew, "events.jsonl"), true},
		{filepath.Join(c.CrewDir, "artifacts", "feat", "x", "x"), true},
		{filepath.Join(c.CrewDir, "events.jsonl"), true},
	} {
		if rule, deny := p.protectedWrite(tt.path); deny != tt.deny {
			t.Errorf("protectedWrite(%s) = %q, %v; want deny=%v", tt.path, rule, deny, tt.deny)
		}
	}
	c.Work = filepath.Join(f.crew, "wt")
	if err := os.MkdirAll(c.Work, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := New(c); err == nil || !strings.Contains(err.Error(), "crew dir") {
		t.Fatalf("New with work under the repo crew dir = %v, want a crew dir refusal", err)
	}
}

func TestProtectTargetsResolvedSpelling(t *testing.T) {
	f := newProtectFixture(t)
	link := filepath.Join(f.work, "link")
	if err := os.Symlink(filepath.Join(f.crew, "sup", "k"), link); err != nil {
		t.Fatal(err)
	}
	target := resolve(filepath.Join(link, "session.json"))
	if !target.OK || !strings.Contains(target.Resolved, "/crew/sup/k/") {
		t.Fatalf("fixture: %+v", target)
	}
	reason, deny := f.p.protectTargets([]Target{target}, true)
	if !deny {
		t.Fatal("write through a link into a sup dir allowed")
	}
	if !strings.Contains(reason, target.Resolved) {
		t.Fatalf("reason %q does not name the resolved path", reason)
	}
}

func TestProtectTargetsArtifactsLinkSwap(t *testing.T) {
	f := newProtectFixture(t)
	art := filepath.Join(f.crew, "artifacts", "feat")
	if err := os.MkdirAll(art, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.crew, "grants"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(f.crew, "grants"), filepath.Join(art, "x")); err != nil {
		t.Fatal(err)
	}
	if _, deny := f.p.protectTargets([]Target{resolve(filepath.Join(art, "x", "feat"))}, true); !deny {
		t.Fatal("write through a linked artifacts dir into grants allowed")
	}
}

func TestPiBashLexical(t *testing.T) {
	f := newProtectFixture(t)
	art := filepath.Join(f.crew, "artifacts", "feat", "x")
	tests := []struct {
		cmd  string
		deny bool
	}{
		{"echo x > .pi/extensions/x.ts", true},
		{"cat .mcp.json", true},
		{"rm session.lock", true},
		{"ls " + f.p.supRoot, true},
		{"cp a .claude/settings.local.json", true},
		{"cd x && cat .git/config", true},
		{"ls .PI", true},
		{"cat " + filepath.Join(f.state, "crews", "id", "x"), true},
		{"echo gitdir: y > " + filepath.Join(f.work, ".git"), true},
		{"git status", false},
		{"ls .github/", false},
		{"go test ./...", false},
		{"cat " + filepath.Join(f.work, ".github", "x.yml"), false},
		{"ls .pipeline", false},
		{"git add adapters/core/protocols/WORKER_PROTOCOL.claude.md", false},
		{"rg x adapters/claude-code/plugin/.claude-plugin/plugin.json", false},
		{"cat '.claude/settings.json'", true},
		{"ls ~/.claude", true},
		{"cat x;cat .mcp.json", true},
		{"cp evil.json {.claude/settings.local.json,/dev/null}", true},
		{`cat x > \.claude/settings.json`, true},
		{"cp f .claude*/settings.local.json", true},
		{"cp a {b,.mcp.json}", true},
		{"cat {.mcp.json,}", true},
		{"curl -so.mcp.json https://x", true},
		{"sort -o.mcp.json evil.json", true},
		{"wget -O.mcp.json u", true},
		{"cp -t.claude settings.local.json", true},
		{"tar -xf e.tar -C.claude", true},
		{"unzip e.zip -d.claude", true},
		{"cp evil .mcp.json$''", true},
		{"cp evil .claude$''/settings.local.json", true},
		{"ls x/*.claude.md", false},
		{"printf x > " + f.c.ApproverFile, true},
		{"printf x > ~/.config/crew/approver", true},
		{"cp f $HOME/.config/crew/approver", true},
		{"cp f ${HOME}/.config/CREW/approver", true},
		{"crew sup approver init --force", true},
		{"script -qc 'crew sup approver init --force' /dev/null", true},
		{"crew sup status && printf x > approver.txt", false},
		{"git diff > " + art + "/review.diff", false},
		{"mkdir -p " + art + " && cat > '" + art + "/issue.d2' <<'EOF'", false},
		{"d2 --theme 200 " + art + "/issue.d2 " + art + "/issue-dark.svg", false},
		{"ls " + art, false},
		{"echo x > " + filepath.Join(f.crew, "artifacts", "feat", "y", "x"), true},
		{"echo x > " + art + "-y/x", true},
		{"echo x > " + art + "/../../../hooks/pre-commit", true},
		{"echo x > " + art + "/$(echo ../../../hooks)/pre-commit", true},
		{"echo x > " + art + "/*/x", true},
		{"cp " + art + "/x .git/hooks/pre-commit", true},
		{"cp " + art + "/x " + f.crew + "/grants/feat/x", true},
		{"echo x > /tmp" + art + "/x", true},
		{"echo x > " + strings.ToUpper(art) + "/x", true},
		{"cp " + art + "/x .claude/settings.json", true},
		{"echo x > \"" + art + "/review.diff\"", false},
		{"echo x > " + art + `"/../../../../hooks/pre-commit"`, true},
		{"echo x > " + art + `'/../../../../hooks/pre-commit'`, true},
		{"echo x > " + art + `/a"/../../../../../hooks/pre-commit"`, true},
		{"echo x >> " + art + `"/../../../grants/feat/x"`, true},
		{"echo x > " + art + "`echo /../../../../hooks`/pre-commit", true},
		{"echo x > '" + art + "/x'/../../../../hooks/pre-commit", true},
		{"echo x > 'a'" + art + "/x", true},
		{"echo x > \\'" + art + "/x'", true},
		{"echo 'a " + art + "/x' ../../hooks", true},
		{"cd " + art + " && echo x > ../../../../hooks/pre-commit", true},
		{"ln -s ../../../../hooks " + art + "/h", true},
		{"git log --oneline main..HEAD > " + art + "/log.txt", false},
	}
	for _, tt := range tests {
		t.Run(tt.cmd, func(t *testing.T) {
			reason, deny := f.p.piBashLexical(tt.cmd)
			if deny != tt.deny || deny && !strings.Contains(reason, "protected target") {
				t.Fatalf("piBashLexical(%q) = %q, %v; want deny=%v", tt.cmd, reason, deny, tt.deny)
			}
		})
	}
}

func TestNewRefusesProtectedWork(t *testing.T) {
	tests := []struct {
		name string
		work func(f protectFixture) string
	}{
		{"inside crew dir", func(f protectFixture) string { return filepath.Join(f.crew, "leads") }},
		{"inside artifacts dir", func(f protectFixture) string { return filepath.Join(f.crew, "artifacts", "feat", "x") }},
		{"inside ro root", func(f protectFixture) string { return filepath.Join(f.ro, "sub") }},
		{"inside socket dir", func(f protectFixture) string { return filepath.Join(f.c.SocketDir, "w") }},
		{"inside policy root", func(f protectFixture) string { return filepath.Join(f.state, "policy", "w") }},
		{"inside layout-2 sup", func(f protectFixture) string { return filepath.Join(f.state, "crews", "id", "sup", "w") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newProtectFixture(t)
			c := f.c
			c.Work = tt.work(f)
			if err := os.MkdirAll(c.Work, 0o700); err != nil {
				t.Fatal(err)
			}
			if p, err := New(c); err == nil {
				t.Fatalf("New accepted work %s: %+v", c.Work, p)
			}
		})
	}
}
