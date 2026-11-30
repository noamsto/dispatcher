package fleet

import (
	"context"
	"strconv"
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/frame"
	"github.com/noamsto/dispatcher/crew/internal/proc"
	"github.com/noamsto/dispatcher/crew/internal/supctl"
	"github.com/noamsto/dispatcher/crew/internal/tmux"
)

// UnsentInput reports whether a claude pane holds a draft typed and not sent,
// for the digest and stale-window reads the overseer slices build on it. The
// colored capture (`-e`) is what tells claude's prompt-suggestion ghost text
// from typed input; the plain one only locates the prompt box. A pane running
// a headless supervisor has no composer, so it never holds a draft.
func UnsentInput(ctx context.Context, c tmux.Client, pane string) bool {
	if headlessPane(ctx, c, pane) {
		return false
	}
	plain := tmux.Output(ctx, c, "capture-pane", "-p", "-t", pane)
	colored := tmux.Output(ctx, c, "capture-pane", "-e", "-p", "-t", pane)
	return frame.ClaudeUnsentInput(plain, colored)
}

// headlessPane reports whether pane's @crew_sup stamp is live in it.
func headlessPane(ctx context.Context, c tmux.Client, pane string) bool {
	pidText, stamp, _ := strings.Cut(tmux.Output(ctx, c, "display-message", "-p", "-t", pane, "#{pane_pid}\x1f#{@crew_sup}"), "\x1f")
	pid, _ := strconv.Atoi(pidText) // 0 never names a supervisor's parent
	_, ok := supctl.LiveStamp(stamp, pid, proc.OS{})
	return ok
}
