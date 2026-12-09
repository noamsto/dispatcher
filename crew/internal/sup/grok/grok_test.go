package grok

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/sup/acp"
	"github.com/noamsto/dispatcher/crew/internal/sup/event"
)

func TestArgs(t *testing.T) {
	for _, tc := range []struct{ argv, want []string }{
		{
			[]string{"grok", "-m", "grok-4.7", "--reasoning-effort=high"},
			[]string{"grok", "--permission-mode", "default", "agent", "-m", "grok-4.7", "--reasoning-effort=high", "--no-leader", "stdio"},
		},
		{
			[]string{"grok", "--model=x", "--effort", "low"},
			[]string{"grok", "--permission-mode", "default", "agent", "--model=x", "--reasoning-effort", "low", "--no-leader", "stdio"},
		},
		{
			[]string{"grok", "--effort=max"},
			[]string{"grok", "--permission-mode", "default", "agent", "--reasoning-effort=max", "--no-leader", "stdio"},
		},
		{
			[]string{"grok"},
			[]string{"grok", "--permission-mode", "default", "agent", "--no-leader", "stdio"},
		},
	} {
		got, err := Args(event.Options{Argv: tc.argv})
		if err != nil {
			t.Fatalf("%v: %v", tc.argv, err)
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%v: got %v want %v", tc.argv, got, tc.want)
		}
	}
}

func TestArgsRefusesOwnedFlags(t *testing.T) {
	for _, argv := range [][]string{
		{"grok", "--always-approve"},
		{"grok", "--yolo"},
		{"grok", "--permission-mode", "x"},
		{"grok", "--permission-mode=x"},
		{"grok", "--plugin-dir", "d"},
		{"grok", "--leader"},
		{"grok", "stdio"},
		{"grok", "serve"},
		{"grok", "-m", "x", "--yolo"},
	} {
		if _, err := Args(event.Options{Argv: argv}); !errors.Is(err, event.ErrOwnedFlag) {
			t.Errorf("%v: err = %v, want ErrOwnedFlag", argv, err)
		}
		if _, err := New(event.Options{Argv: argv}); !errors.Is(err, event.ErrOwnedFlag) {
			t.Errorf("New %v: err = %v, want ErrOwnedFlag", argv, err)
		}
	}
}

func TestArgsRefusesMissingValue(t *testing.T) {
	for _, argv := range [][]string{
		{"grok", "-m"},
		{"grok", "--model"},
		{"grok", "--effort"},
		{"grok", "--reasoning-effort="},
		{"grok", "-m", "--yolo"},
	} {
		_, err := Args(event.Options{Argv: argv})
		if err == nil || errors.Is(err, event.ErrOwnedFlag) {
			t.Errorf("%v: err = %v, want a usage error", argv, err)
		}
		if _, nerr := New(event.Options{Argv: argv}); nerr == nil || nerr.Error() != err.Error() {
			t.Errorf("New %v: err = %v, want %v", argv, nerr, err)
		}
	}
	if _, err := Args(event.Options{}); err == nil {
		t.Error("empty argv accepted")
	}
}

func TestEnv(t *testing.T) {
	environ := []string{
		"GROK_HOME=/x", "GROK_CONFIG={}", "GROK_CONFIG_PATH=/c", "GROK_DEFAULT_SELECTED_PERMISSION=always",
		"GROK_AUTO_PERMISSION_MODE=true", "GROK_WORKTREE_INHERITS_MAIN_APPROVALS=true", "CURSOR_CONFIG_DIR=/d",
		"GROK_FOO=1", "XAI_OTHER=1", "XAI_API_KEY=k", "GROK_AUTH=a", "GROK_AUTH_PATH=/p", "PATH=/bin", "CLAUDECODE=1",
	}
	got := Env(environ, []string{"GROK_BAR=1", "A=b"})
	for _, kv := range got {
		k, _, _ := strings.Cut(kv, "=")
		switch k {
		case "GROK_HOME", "GROK_CONFIG", "GROK_CONFIG_PATH", "GROK_DEFAULT_SELECTED_PERMISSION", "CURSOR_CONFIG_DIR",
			"GROK_FOO", "XAI_OTHER", "GROK_BAR", "CLAUDECODE":
			t.Errorf("%s leaked into the child env", k)
		}
	}
	for _, kv := range []string{"XAI_API_KEY=k", "GROK_AUTH=a", "GROK_AUTH_PATH=/p", "PATH=/bin", "A=b"} {
		if !slices.Contains(got, kv) {
			t.Errorf("%s dropped", kv)
		}
	}
	for _, kv := range []string{
		"GROK_AUTO_PERMISSION_MODE=false", "GROK_WORKTREE_INHERITS_MAIN_APPROVALS=false",
		"GROK_REMEMBER_TOOL_APPROVALS=false", "CREW_SUP=1",
	} {
		k, _, _ := strings.Cut(kv, "=")
		n := 0
		for _, g := range got {
			if strings.HasPrefix(g, k+"=") {
				n++
				if g != kv {
					t.Errorf("got %s, want %s", g, kv)
				}
			}
		}
		if n != 1 {
			t.Errorf("%s appears %d times, want 1", k, n)
		}
	}
}

func TestFlavorMeta(t *testing.T) {
	f := Flavor()
	if f.Name != "grok" {
		t.Errorf("Name = %q", f.Name)
	}
	if want := map[string]any{"yoloMode": false, "autoMode": false}; !reflect.DeepEqual(f.Meta, want) {
		t.Errorf("Meta = %v want %v", f.Meta, want)
	}
	if f.Config != nil {
		t.Error("Config must be nil")
	}
}

func TestToolName(t *testing.T) {
	f := Flavor()
	if got := f.ToolName(acp.ToolCall{Meta: json.RawMessage(`{"x.ai/tool":{"name":"write"}}`)}); got != "write" {
		t.Errorf("got %q want write", got)
	}
	for _, meta := range []string{``, `{}`, `{"x.ai/tool":{}}`, `not json`} {
		if got := f.ToolName(acp.ToolCall{Meta: json.RawMessage(meta), Name: "n", Title: "t"}); got != "" {
			t.Errorf("meta %q: got %q want empty", meta, got)
		}
	}
}

func TestInput(t *testing.T) {
	f := Flavor()
	got := f.Input("run_terminal_command",
		json.RawMessage(`{"variant":"Bash","command":"ls","description":"d","is_background":false}`))
	var m map[string]any
	if err := json.Unmarshal(got, &m); err != nil {
		t.Fatal(err)
	}
	if want := map[string]any{"command": "ls", "description": "d"}; !reflect.DeepEqual(m, want) {
		t.Errorf("got %v want %v", m, want)
	}
	for _, tc := range []struct{ tool, raw string }{
		{"run_terminal_command", `{"variant":"Bash","command":"ls","description":"d","is_background":true}`},
		{"run_terminal_command", `{"variant":"Other","command":"ls","description":"d","is_background":false}`},
		{"run_terminal_command", `{"command":"ls","description":"d","is_background":false}`},
		{"run_terminal_command", `{"variant":"Bash","command":"ls","description":"d","is_background":false,"cwd":"/"}`},
		{"run_terminal_command", `{"variant":"Bash","command":"evil","COMMAND":"ls","description":"d","is_background":false}`},
		{"run_terminal_command", `not json`},
		{"write", `{"variant":"Bash","command":"ls","description":"d","is_background":false}`},
	} {
		if got := f.Input(tc.tool, json.RawMessage(tc.raw)); string(got) != tc.raw {
			t.Errorf("%s %s: got %s, want raw unchanged", tc.tool, tc.raw, got)
		}
	}
}

func TestNew(t *testing.T) {
	e, err := New(event.Options{Argv: []string{"grok"}})
	if err != nil {
		t.Fatal(err)
	}
	if e.Pid() != 0 {
		t.Error("New started the engine")
	}
}
