package policy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// hookWaitDelay bounds Wait after the guard exits or is killed: a grandchild
// that left the process group can hold stdout open indefinitely.
const hookWaitDelay = time.Second

const stderrClip = 200

// Hook is one guard script run under bash with a claude PreToolUse event on
// stdin.
type Hook struct {
	Name, Script, Bash string
	Env                []string
	Timeout            time.Duration
}

// HookResult is a guard's verdict; the zero value is a deny.
type HookResult struct {
	Pass   bool
	Reason string
}

// Run runs the guard and fails closed: only exit 0 with empty stdout and empty
// stderr passes.
func (h Hook) Run(ctx context.Context, eventJSON []byte) HookResult {
	if h.Script == "" {
		return h.deny("guard not configured")
	}
	if h.Bash == "" {
		return h.deny("no shell configured")
	}
	if _, err := os.Stat(h.Script); err != nil {
		return h.deny(fmt.Sprintf("script %s: %v", h.Script, err))
	}
	f, err := os.Open(h.Script)
	if err != nil {
		return h.deny(fmt.Sprintf("script %s: %v", h.Script, err))
	}
	_ = f.Close()

	timeout := h.Timeout
	if timeout <= 0 {
		timeout = DefaultHookTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, h.Bash, h.Script)
	cmd.Stdin = bytes.NewReader(eventJSON)
	cmd.Env = h.Env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = hookWaitDelay
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()

	if ctxErr := ctx.Err(); ctxErr != nil {
		if errors.Is(ctxErr, context.DeadlineExceeded) {
			return h.deny(withStderr(fmt.Sprintf("timed out after %s", timeout), stderr.Bytes()))
		}
		return h.deny(withStderr("canceled", stderr.Bytes()))
	}
	if reason, ok := denyVerdict(stdout.Bytes()); ok {
		if reason == "" {
			return h.deny("denied")
		}
		return h.deny(reason)
	}
	var exitErr *exec.ExitError
	switch {
	case errors.Is(runErr, exec.ErrWaitDelay):
		return h.deny(withStderr("output left open after exit", stderr.Bytes()))
	case errors.As(runErr, &exitErr) && exitErr.ExitCode() >= 0:
		return h.deny(withStderr(fmt.Sprintf("exit %d", exitErr.ExitCode()), stderr.Bytes()))
	case runErr != nil:
		return h.deny(withStderr(runErr.Error(), stderr.Bytes()))
	case len(bytes.TrimSpace(stdout.Bytes())) > 0:
		return h.deny(withStderr("stdout is not a deny verdict", stderr.Bytes()))
	case len(bytes.TrimSpace(stderr.Bytes())) > 0:
		return h.deny(withStderr("wrote to stderr", stderr.Bytes()))
	}
	return HookResult{Pass: true}
}

func (h Hook) deny(why string) HookResult {
	return HookResult{Reason: h.Name + ": " + why}
}

// denyVerdict reports whether stdout is exactly one JSON object carrying a
// claude PreToolUse deny, and its reason.
func denyVerdict(stdout []byte) (string, bool) {
	dec := json.NewDecoder(bytes.NewReader(stdout))
	var v struct {
		Output struct {
			Decision string `json:"permissionDecision"`
			Reason   string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	var raw json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		return "", false
	}
	if err := dec.Decode(new(json.RawMessage)); !errors.Is(err, io.EOF) {
		return "", false
	}
	if t := bytes.TrimSpace(raw); len(t) == 0 || t[0] != '{' {
		return "", false
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return "", false
	}
	if v.Output.Decision != "deny" {
		return "", false
	}
	return v.Output.Reason, true
}

// withStderr appends the first stderr line, clipped, as context.
func withStderr(why string, stderr []byte) string {
	line, _, _ := strings.Cut(strings.TrimSpace(string(stderr)), "\n")
	line = strings.TrimSpace(line)
	if line == "" {
		return why
	}
	if len(line) > stderrClip {
		line = strings.ToValidUTF8(line[:stderrClip], "")
	}
	return why + " (stderr: " + line + ")"
}
