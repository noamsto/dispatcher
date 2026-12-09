// Package agy drives `agy acp --stdio` through the shared ACP client. agy is
// registered but `crew sup run` refuses it (capability.Engine.Refused):
// docs/verification/2026-12-09-acp-v6-agy-grok.md (V6) saw agy edit a file
// outside the session cwd without asking. The adapter exists so that refusal
// is the only thing to lift.
package agy

import (
	"errors"
	"fmt"
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/sup/acp"
	"github.com/noamsto/dispatcher/crew/internal/sup/event"
)

// Flavor is agy's ACP flavor.
func Flavor() acp.Flavor {
	return acp.Flavor{
		Name:     "agy",
		Args:     Args,
		Env:      event.ChildEnv,
		Config:   config,
		ToolName: func(tc acp.ToolCall) string { return tc.Name },
	}
}

// New returns an unstarted agy engine.
func New(o event.Options) (event.Engine, error) { return acp.New(Flavor(), o) }

// Args builds the child argv, binary first. The worker argv may only carry
// --model and --effort; config applies them after the session starts.
func Args(o event.Options) ([]string, error) {
	if len(o.Argv) == 0 {
		return nil, errors.New("agy: Options.Argv is empty")
	}
	if _, err := flags(o.Argv[1:]); err != nil {
		return nil, err
	}
	return []string{o.Argv[0], "acp", "--stdio", "--disable-telemetry", "--process-per-session"}, nil
}

func config(o event.Options) ([][2]string, error) {
	if len(o.Argv) == 0 {
		return nil, errors.New("agy: Options.Argv is empty")
	}
	f, err := flags(o.Argv[1:])
	if err != nil {
		return nil, err
	}
	var pairs [][2]string
	if f["--model"] != "" {
		pairs = append(pairs, [2]string{"model", f["--model"]})
	}
	if f["--effort"] != "" {
		pairs = append(pairs, [2]string{"thought_level", f["--effort"]})
	}
	return pairs, nil
}

// flags parses --model and --effort, with a space or `=`; anything else is
// refused.
func flags(argv []string) (map[string]string, error) {
	got := map[string]string{}
	for i := 0; i < len(argv); i++ {
		name, val, hasVal := strings.Cut(argv[i], "=")
		if name != "--model" && name != "--effort" {
			return nil, fmt.Errorf("agy: %s: %w", argv[i], event.ErrOwnedFlag)
		}
		if !hasVal {
			i++
			if i == len(argv) {
				return nil, fmt.Errorf("agy: %s needs a value", name)
			}
			val = argv[i]
		}
		if val == "" {
			return nil, fmt.Errorf("agy: %s needs a value", name)
		}
		got[name] = val
	}
	return got, nil
}
