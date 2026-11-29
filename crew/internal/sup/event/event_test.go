package event

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestChildEnv(t *testing.T) {
	environ := []string{
		"CLAUDECODE=1", "CLAUDE_CODE_CHILD_SESSION=1", "CLAUDE_CODE_ENTRYPOINT=cli",
		"CLAUDE_CODE_SESSION_ID=abc", "CLAUDE_CODE_EXECPATH=/x", "CLAUDE_CODE_SSE_PORT=9",
		"CREW_SUP=0", "CREW_WORKER_ID=worker:b#s1", "CREW_ID=c", "TMUX=/t,1,0", "TMUX_PANE=%1",
		"CREW_LEAD_X=y", "CLAUDE_CODE_SUBAGENT_EFFORT=low", "PATH=/bin",
	}
	got := ChildEnv(environ, []string{"A=b", "CREW_SUP=2"})

	for _, k := range []string{"CLAUDECODE", "CLAUDE_CODE_CHILD_SESSION", "CLAUDE_CODE_ENTRYPOINT",
		"CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_EXECPATH", "CLAUDE_CODE_SSE_PORT"} {
		if hasKey(got, k) {
			t.Errorf("%s not stripped", k)
		}
	}
	for _, kv := range []string{"CREW_WORKER_ID=worker:b#s1", "CREW_ID=c", "TMUX=/t,1,0", "TMUX_PANE=%1",
		"CREW_LEAD_X=y", "CLAUDE_CODE_SUBAGENT_EFFORT=low", "PATH=/bin", "A=b"} {
		if !slices.Contains(got, kv) {
			t.Errorf("%s missing from %v", kv, got)
		}
	}
	n := 0
	for _, kv := range got {
		if strings.HasPrefix(kv, "CREW_SUP=") {
			n++
		}
	}
	if n != 1 || !slices.Contains(got, "CREW_SUP=1") {
		t.Errorf("want exactly one CREW_SUP=1, got %v", got)
	}
}

func TestErrOwnedFlagWraps(t *testing.T) {
	err := fmt.Errorf("--session-id: %w", ErrOwnedFlag)
	if !errors.Is(err, ErrOwnedFlag) {
		t.Fatal("wrapped error does not match ErrOwnedFlag")
	}
}

func hasKey(env []string, k string) bool {
	return slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(kv, k+"=") })
}
