// Package grok drives Grok Build's `grok agent --no-leader stdio` through the
// shared ACP client. grok seeds auto mode and honours many inherited
// permission and config variables, so the adapter forces ask mode three ways:
// `--permission-mode default` on the argv, an environment that drops every
// GROK_*, CURSOR_* and XAI_* variable outside the auth allowlist and pins the
// approval switches off, and `_meta` with yoloMode and autoMode false on the
// session (docs/verification/2026-12-09-acp-v6-agy-grok.md). Ask mode still
// runs reads and calls covered by imported Claude allow rules unasked, so
// `crew sup run` refuses grok (capability.Engine.Refused).
package grok

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/sup/acp"
	"github.com/noamsto/dispatcher/crew/internal/sup/event"
)

// valueFlags are the only worker flags passed through, each with its value;
// grok has no --effort, so it becomes --reasoning-effort.
var valueFlags = map[string]string{
	"-m":                 "-m",
	"--model":            "--model",
	"--reasoning-effort": "--reasoning-effort",
	"--effort":           "--reasoning-effort",
}

// Args builds the child argv, binary first. Anything in o.Argv beyond the
// model and effort flags is refused, so no worker flag can loosen approvals.
func Args(o event.Options) ([]string, error) {
	if len(o.Argv) == 0 {
		return nil, errors.New("grok: Options.Argv is empty")
	}
	args := []string{o.Argv[0], "--permission-mode", "default", "agent"}
	rest := o.Argv[1:]
	for i := 0; i < len(rest); i++ {
		name, val, inline := strings.Cut(rest[i], "=")
		flag, ok := valueFlags[name]
		if !ok {
			return nil, fmt.Errorf("grok: %s: %w", name, event.ErrOwnedFlag)
		}
		if inline {
			if val == "" {
				return nil, fmt.Errorf("grok: %s needs a value", name)
			}
			args = append(args, flag+"="+val)
			continue
		}
		if i+1 == len(rest) || strings.HasPrefix(rest[i+1], "-") {
			return nil, fmt.Errorf("grok: %s needs a value", name)
		}
		i++
		args = append(args, flag, rest[i])
	}
	return append(args, "--no-leader", "stdio"), nil
}

// Env is event.ChildEnv without any GROK_*, CURSOR_* or XAI_* variable outside
// the auth allowlist, plus the switches that keep grok asking. A denylist by
// prefix fails closed when grok learns a new variable.
func Env(environ, extra []string) []string {
	return append(event.ChildEnv(keep(environ), keep(extra)),
		"GROK_AUTO_PERMISSION_MODE=false",
		"GROK_WORKTREE_INHERITS_MAIN_APPROVALS=false",
		"GROK_REMEMBER_TOOL_APPROVALS=false")
}

func keep(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		switch k {
		case "XAI_API_KEY", "GROK_AUTH", "GROK_AUTH_PATH":
		default:
			if strings.HasPrefix(k, "GROK_") || strings.HasPrefix(k, "CURSOR_") || strings.HasPrefix(k, "XAI_") {
				continue
			}
		}
		out = append(out, kv)
	}
	return out
}

// Flavor is grok's acp.Flavor. Config is nil: grok takes the model and
// effort on its argv.
func Flavor() acp.Flavor {
	return acp.Flavor{
		Name:     "grok",
		Args:     Args,
		Env:      Env,
		Meta:     map[string]any{"yoloMode": false, "autoMode": false},
		ToolName: toolName,
		Input:    input,
	}
}

// New returns an unstarted grok engine.
func New(o event.Options) (event.Engine, error) {
	return acp.New(Flavor(), o)
}

func toolName(tc acp.ToolCall) string {
	var meta struct {
		Tool struct {
			Name string `json:"name"`
		} `json:"x.ai/tool"`
	}
	if json.Unmarshal(tc.Meta, &meta) != nil {
		return ""
	}
	return meta.Tool.Name
}

// input hands policy {command, description} for a foreground Bash call, the
// only shape policy.BashInput accepts; any other input stays raw and escalates.
func input(tool string, raw json.RawMessage) json.RawMessage {
	if tool != "run_terminal_command" {
		return raw
	}
	var in map[string]json.RawMessage
	if json.Unmarshal(raw, &in) != nil || len(in) != 4 {
		return raw
	}
	var variant, command, description string
	var background bool
	// Exact, case-sensitive keys: a struct decode would drop unknown keys and
	// match COMMAND to command, handing policy a command the engine never runs.
	for key, dst := range map[string]any{"variant": &variant, "command": &command, "description": &description, "is_background": &background} {
		v, ok := in[key]
		if !ok || json.Unmarshal(v, dst) != nil {
			return raw
		}
	}
	if variant != "Bash" || background {
		return raw
	}
	out, err := json.Marshal(map[string]string{"command": command, "description": description})
	if err != nil {
		return raw
	}
	return out
}
