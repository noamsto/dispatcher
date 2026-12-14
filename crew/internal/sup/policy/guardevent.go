package policy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/sup/capability"
	"github.com/noamsto/dispatcher/crew/internal/sup/event"
)

// guardTool maps a request to the claude tool name the guards judge it as,
// "" for a kind no guard covers, and returns its engine's schema.
func guardTool(r *event.Request) (string, capability.Policy, error) {
	e, ok := capability.Lookup(r.Engine)
	if !ok {
		return "", capability.Policy{}, fmt.Errorf("unknown engine %q", r.Engine)
	}
	return e.Policy.GuardTools[r.Tool], e.Policy, nil
}

// GuardEvents translates r into the claude PreToolUse events the guards read.
// Read kinds yield one event per distinct spelling, since the secret guard
// matches the path string and never resolves links. A guarded kind whose input
// cannot be translated is an error: both guards pass an empty value silently.
func GuardEvents(r *event.Request, spellings []string, work string) (events [][]byte, guarded bool, err error) {
	tool, schema, err := guardTool(r)
	if err != nil {
		return nil, true, err
	}
	if tool == "" {
		return nil, false, nil
	}
	in, err := inputObject(r.Input)
	if err != nil {
		return nil, true, err
	}
	if tool == "Bash" {
		cmd, ok, err := inputString(in, "command")
		if err != nil {
			return nil, true, err
		}
		if !ok || cmd == "" {
			return nil, true, errors.New("bash request has no command")
		}
		ev, err := guardEvent("Bash", map[string]string{"command": cmd}, work)
		if err != nil {
			return nil, true, err
		}
		return [][]byte{ev}, true, nil
	}

	paths, err := distinctSpellings(spellings)
	if err != nil {
		return nil, true, err
	}
	base := map[string]string{}
	evTool := tool
	switch tool {
	case "Grep":
		keys := []string{"pattern", "glob"}
		if schema.GrepOutputMode {
			keys = append(keys, "output_mode")
		} else {
			// pi grep always prints matching lines; claude's default mode lists files.
			base["output_mode"] = "content"
		}
		for _, k := range keys {
			if err := copyString(in, k, k, base); err != nil {
				return nil, true, err
			}
		}
	case "Glob":
		evTool = "Grep"
		if err := copyString(in, "pattern", "glob", base); err != nil {
			return nil, true, err
		}
	}
	pathKey := "path"
	if evTool == "Read" {
		pathKey = "file_path"
	}
	for _, p := range paths {
		ti := make(map[string]string, len(base)+1)
		for k, v := range base {
			ti[k] = v
		}
		ti[pathKey] = p
		ev, err := guardEvent(evTool, ti, work)
		if err != nil {
			return nil, true, err
		}
		events = append(events, ev)
	}
	return events, true, nil
}

func guardEvent(tool string, input map[string]string, work string) ([]byte, error) {
	return json.Marshal(map[string]any{
		"hook_event_name": "PreToolUse",
		"tool_name":       tool,
		"tool_input":      input,
		"cwd":             work,
	})
}

func inputObject(raw json.RawMessage) (map[string]json.RawMessage, error) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return map[string]json.RawMessage{}, nil
	}
	var in map[string]json.RawMessage
	if err := json.Unmarshal(raw, &in); err != nil || in == nil {
		return nil, errors.New("tool input is not a JSON object")
	}
	return in, nil
}

// inputString reads key as a string; absent or null is not ok, any other
// non-string is an error.
func inputString(in map[string]json.RawMessage, key string) (string, bool, error) {
	raw, ok := in[key]
	if !ok || string(raw) == "null" {
		return "", false, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", false, fmt.Errorf("tool input %q is not a string", key)
	}
	return s, true, nil
}

func copyString(in map[string]json.RawMessage, from, to string, dst map[string]string) error {
	s, ok, err := inputString(in, from)
	if err != nil {
		return err
	}
	if ok {
		dst[to] = s
	}
	return nil
}

func distinctSpellings(spellings []string) ([]string, error) {
	if len(spellings) == 0 {
		return nil, errors.New("read request has no path")
	}
	seen := make(map[string]bool, len(spellings))
	var out []string
	for _, s := range spellings {
		if s == "" {
			return nil, errors.New("read request has an empty path")
		}
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out, nil
}

const (
	secretGuardName     = "secret-read-guard"
	tmuxGuardName       = "tmux-server-guard"
	publicLeakGuardName = "public-leak-guard"
)

// runGuards runs the guards covering r over every spelling and denies on the
// first guard that does not pass.
func (p *Policy) runGuards(ctx context.Context, r *event.Request, spellings []string) (deny bool, reason string) {
	events, guarded, err := GuardEvents(r, spellings, p.c.Work)
	if err != nil {
		return true, "guard input: " + err.Error()
	}
	if !guarded {
		return false, ""
	}
	g := p.c.Guards
	env := make([]string, 0, len(g.Env)+2)
	for _, kv := range g.Env {
		if !strings.HasPrefix(kv, "CREW_WORKER_ID=") && !strings.HasPrefix(kv, "CREW_SUP=") {
			env = append(env, kv)
		}
	}
	// Only the engine child inherits CREW_SUP=1; the guards judge its calls.
	env = append(env, "CREW_WORKER_ID="+p.c.WorkerID, "CREW_SUP=1")
	hooks := []Hook{{Name: secretGuardName, Script: g.SecretRead, Bash: g.Bash, Env: env, Timeout: g.Timeout}}
	if tool, _, _ := guardTool(r); tool == "Bash" {
		// The tmux guard exits 0 before judging anything without a worker id.
		if p.c.WorkerID == "" {
			return true, tmuxGuardName + ": no worker id"
		}
		// Hook.Run denies on any stderr, so the leak guard's "secret scan
		// skipped" notice (betterleaks missing or failing) is a deny.
		hooks = append(hooks,
			Hook{Name: tmuxGuardName, Script: g.TmuxServer, Bash: g.Bash, Env: env, Timeout: g.Timeout},
			Hook{Name: publicLeakGuardName, Script: g.PublicLeak, Bash: g.Bash, Env: env, Timeout: g.Timeout},
		)
	}
	for _, ev := range events {
		for _, h := range hooks {
			if res := h.Run(ctx, ev); !res.Pass {
				return true, res.Reason
			}
		}
	}
	return false, ""
}
