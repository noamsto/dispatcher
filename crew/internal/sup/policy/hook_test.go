package policy

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const denyJSON = `{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"no secrets"}}`

func bashPath(t *testing.T) string {
	t.Helper()
	b, err := exec.LookPath("bash")
	if err != nil {
		t.Skipf("bash not on PATH: %v", err)
	}
	return b
}

func writeStub(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "guard.sh")
	if err := os.WriteFile(p, []byte("#!/usr/bin/env bash\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

func stubHook(t *testing.T, body string) Hook {
	t.Helper()
	return Hook{
		Name:    "stub-guard",
		Script:  writeStub(t, body),
		Bash:    bashPath(t),
		Env:     []string{"PATH=" + os.Getenv("PATH")},
		Timeout: 5 * time.Second,
	}
}

func TestHookRunDenies(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{"non-zero exit", "exit 3", "stub-guard: exit 3"},
		{"non-zero exit carries stderr", "echo 'jq not found; guard NOT enforcing' >&2; exit 1", "stub-guard: exit 1 (stderr: jq not found; guard NOT enforcing)"},
		{"garbage stdout", "echo hello", "stub-guard: stdout is not a deny verdict"},
		{"allow decision", `echo '{"hookSpecificOutput":{"permissionDecision":"allow"}}'`, "stub-guard: stdout is not a deny verdict"},
		{"ask decision", `echo '{"hookSpecificOutput":{"permissionDecision":"ask"}}'`, "stub-guard: stdout is not a deny verdict"},
		{"two deny objects", "echo '" + denyJSON + "'; echo '" + denyJSON + "'", "stub-guard: stdout is not a deny verdict"},
		{"deny then garbage", "echo '" + denyJSON + "x'", "stub-guard: stdout is not a deny verdict"},
		{"deny array", "echo '[" + denyJSON + "]'", "stub-guard: stdout is not a deny verdict"},
		{"stderr only", "echo oops >&2", "stub-guard: wrote to stderr (stderr: oops)"},
		{"deny exit 0", "echo '" + denyJSON + "'", "stub-guard: no secrets"},
		{"deny exit 2", "echo '" + denyJSON + "'; exit 2", "stub-guard: no secrets"},
		{"deny with stderr", "echo '" + denyJSON + "'; echo noise >&2", "stub-guard: no secrets"},
		{"deny without reason", `echo '{"hookSpecificOutput":{"permissionDecision":"deny"}}'`, "stub-guard: denied"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := stubHook(t, tt.body).Run(context.Background(), []byte(`{}`))
			if res.Pass || res.Reason != tt.want {
				t.Fatalf("Run = %+v, want deny %q", res, tt.want)
			}
		})
	}
}

func TestHookRunClipsStderr(t *testing.T) {
	res := stubHook(t, "printf '%0300d\\nsecond\\n' 0 >&2; exit 1").Run(context.Background(), nil)
	want := "stub-guard: exit 1 (stderr: " + strings.Repeat("0", stderrClip) + ")"
	if res.Pass || res.Reason != want {
		t.Fatalf("Run = %+v, want %q", res, want)
	}
}

func TestHookRunPasses(t *testing.T) {
	h := stubHook(t, `in=$(cat); [[ $in == '{"x":1}' ]] || { echo "bad stdin" >&2; exit 1; }; echo; echo "  "`)
	if res := h.Run(context.Background(), []byte(`{"x":1}`)); !res.Pass {
		t.Fatalf("Run = %+v, want pass", res)
	}
}

func TestHookRunPassesEnvVerbatim(t *testing.T) {
	h := stubHook(t, `[[ ${CREW_WORKER_ID:-} == worker:x && -z ${OTHER:-} ]] || exit 1`)
	h.Env = append(h.Env, "CREW_WORKER_ID=worker:x")
	t.Setenv("OTHER", "leak")
	if res := h.Run(context.Background(), nil); !res.Pass {
		t.Fatalf("Run = %+v, want pass", res)
	}
}

func TestHookRunConfigDenies(t *testing.T) {
	bash := bashPath(t)
	unreadable := writeStub(t, "exit 0")
	if err := os.Chmod(unreadable, 0); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		h    Hook
		want string
	}{
		{"empty script", Hook{Name: "g", Bash: bash}, "g: guard not configured"},
		{"empty bash", Hook{Name: "g", Script: writeStub(t, "exit 0")}, "g: no shell configured"},
		{"missing script", Hook{Name: "g", Script: filepath.Join(t.TempDir(), "nope.sh"), Bash: bash}, "g: script "},
		{"missing bash", Hook{Name: "g", Script: writeStub(t, "exit 0"), Bash: filepath.Join(t.TempDir(), "bash")}, "g: "},
	}
	if os.Geteuid() != 0 {
		tests = append(tests, struct {
			name string
			h    Hook
			want string
		}{"unreadable script", Hook{Name: "g", Script: unreadable, Bash: bash}, "g: script " + unreadable})
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := tt.h.Run(context.Background(), nil)
			if res.Pass || !strings.HasPrefix(res.Reason, tt.want) {
				t.Fatalf("Run = %+v, want deny prefixed %q", res, tt.want)
			}
		})
	}
}

func TestHookZeroResultDenies(t *testing.T) {
	if (HookResult{}).Pass {
		t.Fatal("zero HookResult passes")
	}
}

func TestHookRunTimeout(t *testing.T) {
	h := stubHook(t, "sleep 30")
	h.Timeout = 200 * time.Millisecond
	start := time.Now()
	res := h.Run(context.Background(), nil)
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("Run took %s, want the 200ms timeout to kill the group", d)
	}
	if res.Pass || res.Reason != "stub-guard: timed out after 200ms" {
		t.Fatalf("Run = %+v, want timeout deny", res)
	}
}

func TestHookRunDetachedGrandchild(t *testing.T) {
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skipf("setsid not on PATH: %v", err)
	}
	pidFile := filepath.Join(t.TempDir(), "pid")
	h := stubHook(t, `setsid sleep 30 & echo $! >`+pidFile+`; exit 0`)
	t.Cleanup(func() {
		b, err := os.ReadFile(pidFile)
		if err != nil {
			return
		}
		if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && pid > 1 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	start := time.Now()
	res := h.Run(context.Background(), nil)
	if d := time.Since(start); d > h.Timeout+hookWaitDelay {
		t.Fatalf("Run took %s, want under timeout+WaitDelay", d)
	}
	if res.Pass || res.Reason != "stub-guard: output left open after exit" {
		t.Fatalf("Run = %+v, want deny %q", res, "stub-guard: output left open after exit")
	}
}
