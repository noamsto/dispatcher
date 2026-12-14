package policy

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/drift"
	"github.com/noamsto/dispatcher/crew/internal/sup/event"
)

type guardEv struct {
	HookEventName string            `json:"hook_event_name"`
	ToolName      string            `json:"tool_name"`
	ToolInput     map[string]string `json:"tool_input"`
	Cwd           string            `json:"cwd"`
}

func TestGuardEvents(t *testing.T) {
	ev := func(tool string, in map[string]string) guardEv {
		return guardEv{HookEventName: "PreToolUse", ToolName: tool, ToolInput: in, Cwd: "/w"}
	}
	tests := []struct {
		name      string
		engine    string
		tool      string
		input     string
		spellings []string
		want      []guardEv
	}{
		{"claude bash", "claude", "Bash", `{"command":"cat .env","description":"d"}`, []string{"/ignored"},
			[]guardEv{ev("Bash", map[string]string{"command": "cat .env"})}},
		{"pi bash", "pi", "bash", `{"command":"ls","timeout":5}`, nil,
			[]guardEv{ev("Bash", map[string]string{"command": "ls"})}},
		{"claude read fans out per distinct spelling", "claude", "Read", `{"file_path":"link"}`, []string{"/w/link", "/w/.env", "/w/link"},
			[]guardEv{ev("Read", map[string]string{"file_path": "/w/link"}), ev("Read", map[string]string{"file_path": "/w/.env"})}},
		{"pi read", "pi", "read", `{"path":"@a"}`, []string{"/w/a"},
			[]guardEv{ev("Read", map[string]string{"file_path": "/w/a"})}},
		{"pi ls", "pi", "ls", `{}`, []string{"/w"},
			[]guardEv{ev("Read", map[string]string{"file_path": "/w"})}},
		{"pi find", "pi", "find", `{"pattern":"*.env","path":"d"}`, []string{"/w/d"},
			[]guardEv{ev("Read", map[string]string{"file_path": "/w/d"})}},
		{"claude grep", "claude", "Grep", `{"pattern":"KEY","path":"d","glob":"*.env","output_mode":"content"}`, []string{"/w/d", "/r/d"},
			[]guardEv{
				ev("Grep", map[string]string{"pattern": "KEY", "path": "/w/d", "glob": "*.env", "output_mode": "content"}),
				ev("Grep", map[string]string{"pattern": "KEY", "path": "/r/d", "glob": "*.env", "output_mode": "content"}),
			}},
		{"claude grep without pattern", "claude", "Grep", `{"path":"d"}`, []string{"/w/d"},
			[]guardEv{ev("Grep", map[string]string{"path": "/w/d"})}},
		{"pi grep prints content", "pi", "grep", `{"pattern":"KEY","glob":"*.env"}`, []string{"/w"},
			[]guardEv{ev("Grep", map[string]string{"pattern": "KEY", "path": "/w", "glob": "*.env", "output_mode": "content"})}},
		{"claude glob becomes grep glob", "claude", "Glob", `{"pattern":"**/.env*","path":"d"}`, []string{"/w/d"},
			[]guardEv{ev("Grep", map[string]string{"path": "/w/d", "glob": "**/.env*"})}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &event.Request{Engine: tt.engine, Tool: tt.tool, Input: json.RawMessage(tt.input)}
			events, guarded, err := GuardEvents(r, tt.spellings, "/w")
			if err != nil || !guarded {
				t.Fatalf("GuardEvents = guarded %v, err %v", guarded, err)
			}
			var got []guardEv
			for _, b := range events {
				var raw map[string]json.RawMessage
				if err := json.Unmarshal(b, &raw); err != nil {
					t.Fatal(err)
				}
				if string(raw["hook_event_name"]) != `"PreToolUse"` {
					t.Fatalf("event %s lacks hook_event_name PreToolUse", b)
				}
				var g guardEv
				if err := json.Unmarshal(b, &g); err != nil {
					t.Fatal(err)
				}
				got = append(got, g)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("events = %+v\nwant %+v", got, tt.want)
			}
		})
	}
}

func TestGuardEventsErrors(t *testing.T) {
	tests := []struct {
		name, engine, tool, input string
		spellings                 []string
	}{
		{"bash missing command", "claude", "Bash", `{"description":"x"}`, nil},
		{"bash empty command", "pi", "bash", `{"command":""}`, nil},
		{"bash non-string command", "claude", "Bash", `{"command":["rm"]}`, nil},
		{"bash null input", "claude", "Bash", ``, nil},
		{"input not an object", "claude", "Bash", `"cat .env"`, nil},
		{"read without spellings", "claude", "Read", `{"file_path":"x"}`, nil},
		{"read with empty spelling", "pi", "read", `{"path":""}`, []string{""}},
		{"grep non-string glob", "claude", "Grep", `{"pattern":"k","glob":7}`, []string{"/w"}},
		{"glob non-string pattern", "claude", "Glob", `{"pattern":{}}`, []string{"/w"}},
		{"unknown engine", "codex", "Bash", `{"command":"ls"}`, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &event.Request{Engine: tt.engine, Tool: tt.tool, Input: json.RawMessage(tt.input)}
			events, guarded, err := GuardEvents(r, tt.spellings, "/w")
			if err == nil || !guarded || events != nil {
				t.Fatalf("GuardEvents = %q, guarded %v, err %v; want guarded error", events, guarded, err)
			}
		})
	}
}

func TestGuardEventsUnguarded(t *testing.T) {
	for _, r := range []*event.Request{
		{Engine: "claude", Tool: "Write", Input: json.RawMessage(`{"file_path":".env"}`)},
		{Engine: "claude", Tool: "WebFetch"},
		{Engine: "pi", Tool: "edit"},
		{Engine: "pi", Tool: "Bash"},
	} {
		events, guarded, err := GuardEvents(r, []string{"/w/.env"}, "/w")
		if err != nil || guarded || events != nil {
			t.Fatalf("%s %s: GuardEvents = %q, %v, %v; want unguarded", r.Engine, r.Tool, events, guarded, err)
		}
	}
}

func guardPolicy(t *testing.T, g Guards) *Policy {
	t.Helper()
	c := testContext(t)
	c.WorkerID = "worker:x"
	c.Guards = g
	p, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRunGuards(t *testing.T) {
	bash := bashPath(t)
	pass := writeStub(t, `[[ ${CREW_WORKER_ID:-} == worker:x ]] || { echo "worker id $CREW_WORKER_ID" >&2; exit 1; }`)
	deny := writeStub(t, "echo '"+denyJSON+"'")
	env := []string{"PATH=" + os.Getenv("PATH"), "CREW_WORKER_ID=stale"}
	bashReq := &event.Request{Engine: "claude", Tool: "Bash", Input: json.RawMessage(`{"command":"ls"}`)}
	readReq := &event.Request{Engine: "pi", Tool: "read", Input: json.RawMessage(`{"path":"a"}`)}
	tests := []struct {
		name      string
		g         Guards
		r         *event.Request
		spellings []string
		deny      bool
		reason    string
	}{
		{"bash both pass", Guards{SecretRead: pass, TmuxServer: pass, PublicLeak: pass, Bash: bash, Env: env}, bashReq, nil, false, ""},
		{"bash tmux denies", Guards{SecretRead: pass, TmuxServer: deny, Bash: bash, Env: env}, bashReq, nil, true, "tmux-server-guard: no secrets"},
		{"bash tmux unset", Guards{SecretRead: pass, Bash: bash, Env: env}, bashReq, nil, true, "tmux-server-guard: guard not configured"},
		{"bash secret unset", Guards{TmuxServer: pass, Bash: bash, Env: env}, bashReq, nil, true, "secret-read-guard: guard not configured"},
		{"read runs only secret guard", Guards{SecretRead: pass, TmuxServer: deny, Bash: bash, Env: env}, readReq, []string{"/w/a"}, false, ""},
		{"read secret denies", Guards{SecretRead: deny, Bash: bash, Env: env}, readReq, []string{"/w/a"}, true, "secret-read-guard: no secrets"},
		{"read secret unset", Guards{Bash: bash, Env: env}, readReq, []string{"/w/a"}, true, "secret-read-guard: guard not configured"},
		{"read without path", Guards{SecretRead: pass, Bash: bash, Env: env}, readReq, nil, true, "guard input: read request has no path"},
		{"unguarded", Guards{}, &event.Request{Engine: "pi", Tool: "write"}, nil, false, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			deny, reason := guardPolicy(t, tt.g).runGuards(context.Background(), tt.r, tt.spellings)
			if deny != tt.deny || reason != tt.reason {
				t.Fatalf("runGuards = %v %q, want %v %q", deny, reason, tt.deny, tt.reason)
			}
		})
	}
}

// The public-leak guard runs on every bash request and fails closed.
func TestRunGuardsPublicLeakFailsClosed(t *testing.T) {
	bash := bashPath(t)
	pass := writeStub(t, "exit 0")
	env := []string{"PATH=" + os.Getenv("PATH")}
	missing := filepath.Join(t.TempDir(), "public-leak-guard.sh")
	tests := []struct {
		name    string
		leak    string
		timeout time.Duration
		reason  string // prefix
	}{
		{"unset", "", 0, "public-leak-guard: guard not configured"},
		{"missing script", missing, 0, "public-leak-guard: script " + missing + ": "},
		{"deny verdict", writeStub(t, "echo '"+denyJSON+"'"), 0, "public-leak-guard: no secrets"},
		{"non-zero exit", writeStub(t, "exit 1"), 0, "public-leak-guard: exit 1"},
		{"jq missing", writeStub(t, `echo "public-leak-guard: jq not found; guard NOT enforcing" >&2; exit 1`), 0, "public-leak-guard: exit 1 (stderr: public-leak-guard: jq not found"},
		{"scan skipped", writeStub(t, `echo "public-leak-guard: betterleaks not found; secret scan skipped" >&2`), 0, "public-leak-guard: wrote to stderr (stderr: public-leak-guard: betterleaks not found"},
		{"timeout", writeStub(t, "sleep 5"), 200 * time.Millisecond, "public-leak-guard: timed out after 200ms"},
	}
	for _, engine := range []struct{ name, tool string }{{"claude", "Bash"}, {"pi", "bash"}} {
		r := &event.Request{Engine: engine.name, Tool: engine.tool, Input: json.RawMessage(`{"command":"gh pr create --body x"}`)}
		for _, tt := range tests {
			t.Run(engine.name+"/"+tt.name, func(t *testing.T) {
				g := Guards{SecretRead: pass, TmuxServer: pass, PublicLeak: tt.leak, Bash: bash, Env: env, Timeout: tt.timeout}
				deny, reason := guardPolicy(t, g).runGuards(context.Background(), r, nil)
				if !deny || !strings.HasPrefix(reason, tt.reason) {
					t.Fatalf("runGuards = %v %q, want deny prefixed %q", deny, reason, tt.reason)
				}
			})
		}
	}
}

// The supervisor's own env lacks CREW_SUP=1 (only the engine child gets it),
// yet the guards judge a supervised tool call.
func TestRunGuardsSetsCrewSup(t *testing.T) {
	bash := bashPath(t)
	want := writeStub(t, `[[ ${CREW_SUP-unset} == 1 ]] || { echo "CREW_SUP=${CREW_SUP-unset}" >&2; exit 1; }`)
	r := &event.Request{Engine: "claude", Tool: "Bash", Input: json.RawMessage(`{"command":"ls"}`)}
	for _, inherited := range []string{"", "CREW_SUP=0"} {
		env := []string{"PATH=" + os.Getenv("PATH")}
		if inherited != "" {
			env = append(env, inherited)
		}
		g := Guards{SecretRead: want, TmuxServer: want, PublicLeak: want, Bash: bash, Env: env}
		if deny, reason := guardPolicy(t, g).runGuards(context.Background(), r, nil); deny {
			t.Fatalf("Guards.Env with %q: runGuards denied %q, want CREW_SUP=1 in the guard env", inherited, reason)
		}
	}
}

func TestRunGuardsBashNeedsWorkerID(t *testing.T) {
	bash := bashPath(t)
	pass := writeStub(t, "exit 0")
	c := testContext(t)
	c.Guards = Guards{SecretRead: pass, TmuxServer: pass, PublicLeak: pass, Bash: bash}
	p, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	r := &event.Request{Engine: "claude", Tool: "Bash", Input: json.RawMessage(`{"command":"ls"}`)}
	if deny, reason := p.runGuards(context.Background(), r, nil); !deny || reason != "tmux-server-guard: no worker id" {
		t.Fatalf("runGuards = %v %q, want worker id deny", deny, reason)
	}
}

// realGuards returns the shipped guard scripts and an env holding only PATH, a
// temp HOME and CREW_WORKER_ID; TMUX is never set.
func realGuards(t *testing.T) Guards {
	t.Helper()
	core := filepath.Join("..", "..", "..", "..", "adapters", "core")
	g := Guards{Bash: bashPath(t), Timeout: 30 * time.Second}
	for _, s := range []struct {
		dst  *string
		name string
	}{{&g.SecretRead, "secret-read-guard.sh"}, {&g.TmuxServer, "tmux-server-guard.sh"}, {&g.PublicLeak, "public-leak-guard.sh"}} {
		p, err := filepath.Abs(filepath.Join(core, s.name))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(p); err != nil {
			drift.Missing(t, p, err)
		}
		*s.dst = p
	}
	if _, err := exec.LookPath("jq"); err != nil {
		drift.Missing(t, "jq", errors.New("not on PATH"))
	}
	g.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}
	return g
}

func TestRunGuardsReal(t *testing.T) {
	g := realGuards(t)
	p := guardPolicy(t, g)
	dir := t.TempDir()
	envFile := filepath.Join(dir, ".env")
	readme := filepath.Join(dir, "README.md")
	if err := os.WriteFile(envFile, []byte("FAKE=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(readme, []byte("# fake\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name      string
		r         *event.Request
		spellings []string
		deny      string // reason prefix from the guard itself; "" means pass
	}{
		{"read .env", &event.Request{Engine: "claude", Tool: "Read", Input: json.RawMessage(`{}`)}, []string{envFile}, "secret-read-guard: Reading "},
		{"pi read .env via a second spelling", &event.Request{Engine: "pi", Tool: "read"}, []string{readme, envFile}, "secret-read-guard: Reading "},
		{"cat .env", &event.Request{Engine: "claude", Tool: "Bash", Input: json.RawMessage(`{"command":"cat ` + envFile + `"}`)}, nil, "secret-read-guard: This prints credential-file content"},
		{"tmux kill-server", &event.Request{Engine: "pi", Tool: "bash", Input: json.RawMessage(`{"command":"tmux kill-server"}`)}, nil, "tmux-server-guard: This tmux command reaches the live tmux server"},
		{"tmux new-window", &event.Request{Engine: "pi", Tool: "bash", Input: json.RawMessage(`{"command":"tmux new-window"}`)}, nil, "tmux-server-guard: This tmux command opens a pane"},
		{"crew sup respond", &event.Request{Engine: "claude", Tool: "Bash", Input: json.RawMessage(`{"command":"crew sup respond w r1 deny --reason x"}`)}, nil, "tmux-server-guard: This runs 'crew sup respond'"},
		{"read README", &event.Request{Engine: "claude", Tool: "Read"}, []string{readme}, ""},
		{"plain bash", &event.Request{Engine: "claude", Tool: "Bash", Input: json.RawMessage(`{"command":"ls -la"}`)}, nil, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			deny, reason := p.runGuards(context.Background(), tt.r, tt.spellings)
			if tt.deny == "" {
				if deny {
					t.Fatalf("runGuards denied %q, want pass", reason)
				}
				return
			}
			if !deny || !strings.HasPrefix(reason, tt.deny) {
				t.Fatalf("runGuards = %v %q, want deny prefixed %q", deny, reason, tt.deny)
			}
		})
	}
}

// The secret guard passes silently on an event without hook_event_name, so a
// translation that dropped it would turn every guarded read into a pass.
func TestRealSecretGuardNeedsEventName(t *testing.T) {
	g := realGuards(t)
	h := Hook{Name: secretGuardName, Script: g.SecretRead, Bash: g.Bash, Env: g.Env, Timeout: g.Timeout}
	events, _, err := GuardEvents(&event.Request{Engine: "claude", Tool: "Read"}, []string{"/w/.env"}, "/w")
	if err != nil {
		t.Fatal(err)
	}
	if res := h.Run(context.Background(), events[0]); !strings.HasPrefix(res.Reason, secretGuardName+": Reading ") {
		t.Fatalf("guard on a GuardEvents Read = %+v, want its own deny", res)
	}
}
