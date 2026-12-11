package capability

import (
	"slices"
	"strings"
	"testing"
)

func TestNames(t *testing.T) {
	if got, want := Names(), []string{"agy", "claude", "grok", "pi"}; !slices.Equal(got, want) {
		t.Fatalf("Names() = %v, want %v", got, want)
	}
	got := Names()
	got[0] = "mutated"
	if Names()[0] != "agy" {
		t.Fatal("Names() returned the registry's own slice")
	}
}

func TestStartable(t *testing.T) {
	if got, want := Startable(), []string{"claude", "pi"}; !slices.Equal(got, want) {
		t.Fatalf("Startable() = %v, want %v", got, want)
	}
	got := Startable()
	got[0] = "mutated"
	if Startable()[0] != "claude" {
		t.Fatal("Startable() returned a shared slice")
	}
}

func TestLookup(t *testing.T) {
	claude, ok := Lookup("claude")
	if !ok {
		t.Fatal("claude not registered")
	}
	if claude.BashTool != "Bash" || claude.SessionIDSource != PreMinted || !claude.Takeover ||
		claude.Gate || claude.AskResult != AskQuotedPairs {
		t.Errorf("claude = %+v", claude)
	}
	pi, ok := Lookup("pi")
	if !ok {
		t.Fatal("pi not registered")
	}
	if pi.BashTool != "bash" || !pi.Gate || pi.AskResult != AskPlain || pi.SessionIDSource != PreMinted {
		t.Errorf("pi = %+v", pi)
	}
	if claude.Refused != "" || pi.Refused != "" {
		t.Errorf("claude and pi must not be refused: %q %q", claude.Refused, pi.Refused)
	}
	if got := pi.Policy.Tools["todo"]; got != ToolSession {
		t.Errorf("pi Tools[%q] = %v, want %v", "todo", got, ToolSession)
	}
	if got, ok := pi.Policy.FileTools["todo"]; ok {
		t.Errorf("pi FileTools[%q] = %v, want absent", "todo", got)
	}
	if got, ok := pi.Policy.GuardTools["todo"]; ok {
		t.Errorf("pi GuardTools[%q] = %v, want absent", "todo", got)
	}
	grok, ok := Lookup("grok")
	if !ok {
		t.Fatal("grok not registered")
	}
	if grok.SessionIDSource != ServerMinted || grok.BashTool != "run_terminal_command" || grok.Takeover ||
		grok.Gate || grok.AskResult != AskPlain || !strings.Contains(grok.Refused, "secret-read guard") || grok.Policy.SessionGrants != GrantsOnce {
		t.Errorf("grok = %+v", grok)
	}
	for tool, want := range map[string]ToolKind{"Delete": ToolWrite, "list_dir": ToolRead, "fs/read_text_file": ToolRead} {
		if got := grok.Policy.Tools[tool]; got != want {
			t.Errorf("grok Tools[%q] = %v, want %v", tool, got, want)
		}
	}
	for tool, want := range map[string]string{"grep": "Grep", "glob": "Glob"} {
		if got := grok.Policy.GuardTools[tool]; got != want {
			t.Errorf("grok GuardTools[%q] = %q, want %q", tool, got, want)
		}
	}
	agy, ok := Lookup("agy")
	if !ok {
		t.Fatal("agy not registered")
	}
	if agy.SessionIDSource != ServerMinted || !strings.Contains(agy.Refused, "cannot gate file edits") || agy.Takeover {
		t.Errorf("agy = %+v", agy)
	}
	for tool, want := range map[string]string{"run_command": "Bash", "read_file": "Read"} {
		if got := agy.Policy.GuardTools[tool]; got != want {
			t.Errorf("agy GuardTools[%q] = %q, want %q", tool, got, want)
		}
	}
}

func TestValidSessionID(t *testing.T) {
	uuid := "0f339409-4709-45ef-84a9-95c22b0bf549"
	preMinted := Engine{SessionIDSource: PreMinted}
	serverMinted := Engine{SessionIDSource: ServerMinted}
	rows := []struct {
		name   string
		engine Engine
		id     string
		want   bool
	}{
		{"pre-minted uuid", preMinted, uuid, true},
		{"pre-minted upper", preMinted, strings.ToUpper(uuid), true},
		{"pre-minted slug", preMinted, "sess_1", false},
		{"pre-minted empty", preMinted, "", false},
		{"pre-minted traversal", preMinted, "../x", false},
		{"server-minted slug", serverMinted, "sess_ABC.123", true},
		{"server-minted uuid", serverMinted, uuid, true},
		{"server-minted 128", serverMinted, strings.Repeat("a", 128), true},
		{"server-minted empty", serverMinted, "", false},
		{"server-minted dot-leading", serverMinted, ".hidden", false},
		{"server-minted slash", serverMinted, "a/b", false},
		{"server-minted space", serverMinted, "a b", false},
		{"server-minted 129", serverMinted, strings.Repeat("a", 129), false},
		{"server-minted traversal", serverMinted, "../x", false},
		{"server-minted dash-leading", serverMinted, "-x", false},
	}
	for _, r := range rows {
		if got := r.engine.ValidSessionID(r.id); got != r.want {
			t.Errorf("%s: ValidSessionID(%q) = %v, want %v", r.name, r.id, got, r.want)
		}
	}
}

func TestSessionIDShape(t *testing.T) {
	if got := (Engine{SessionIDSource: PreMinted}).SessionIDShape(); got != "a UUID" {
		t.Errorf("pre-minted shape = %q", got)
	}
	if got := (Engine{SessionIDSource: ServerMinted}).SessionIDShape(); got != "a session id" {
		t.Errorf("server-minted shape = %q", got)
	}
}

func TestWorktreeProtected(t *testing.T) {
	want := []string{".agents", ".claude", ".cursor", ".gemini", ".git", ".grok", ".mcp.json", ".pi"}
	if got := WorktreeProtected(); !slices.Equal(got, want) {
		t.Fatalf("WorktreeProtected() = %v, want %v", got, want)
	}
}

func TestEntryInvariants(t *testing.T) {
	for _, name := range Names() {
		e, _ := Lookup(name)
		p := e.Policy
		if len(p.Tools) == 0 {
			t.Errorf("%s: empty Tools", name)
		}
		if len(p.PathKeys) == 0 {
			t.Errorf("%s: empty PathKeys", name)
		}
		for tool := range p.FileTools {
			if _, ok := p.Tools[tool]; !ok {
				t.Errorf("%s: FileTools key %q not in Tools", name, tool)
			}
		}
		for tool := range p.GuardTools {
			if _, ok := p.Tools[tool]; !ok {
				t.Errorf("%s: GuardTools key %q not in Tools", name, tool)
			}
		}
		for tool, k := range p.Tools {
			if (k == ToolRead || k == ToolWrite) && !hasKey(p.FileTools, tool) {
				t.Errorf("%s: %q is %v but not in FileTools", name, tool, k)
			}
			if (k == ToolRead || k == ToolBash) && p.GuardTools[tool] == "" {
				t.Errorf("%s: %q is %v but not in GuardTools", name, tool, k)
			}
		}
	}
}

func hasKey[V any](m map[string]V, k string) bool {
	_, ok := m[k]
	return ok
}

// TestToolSessionOnlyPi pins pi's session tools to exactly todo and pins that
// no other engine declares a ToolSession tool, so a new entry cannot quietly
// gain an allow without a request.
func TestToolSessionOnlyPi(t *testing.T) {
	for _, name := range Names() {
		if name == "pi" {
			continue
		}
		e, _ := Lookup(name)
		for tool, k := range e.Policy.Tools {
			if k == ToolSession {
				t.Errorf("%s: Tools[%q] = %v, want no ToolSession (only pi declares one)", name, tool, k)
			}
		}
	}
	p, _ := Lookup("pi")
	var sessions []string
	for tool, k := range p.Policy.Tools {
		if k == ToolSession {
			sessions = append(sessions, tool)
		}
	}
	slices.Sort(sessions)
	if want := []string{"todo"}; !slices.Equal(sessions, want) {
		t.Errorf("pi Tools with ToolSession = %v, want %v", sessions, want)
	}
}

func TestZeroEngineIsPreMinted(t *testing.T) {
	if (Engine{}).SessionIDSource != PreMinted {
		t.Fatal("zero Engine must be PreMinted")
	}
}
