package sup

import (
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/sup/event"
)

// bashTool is the shell tool's name per engine; a name the engine does not
// use never matches.
var bashTool = map[string]string{"claude": "Bash", "pi": "bash"}

// awaitOpen reports whether the worker is inside a `crew await` shell call:
// a tool_start whose command begins with `crew await` and has no tool_result
// yet. Wrapped forms (`env X=1 crew await`, `echo crew await`) do not count.
func awaitOpen(engine string, evs []event.Event) bool {
	tool, ok := bashTool[engine]
	if !ok {
		return false
	}
	open := map[string]bool{}
	for _, ev := range evs {
		switch ev.Kind {
		case event.KindToolStart:
			if ev.Tool == tool && isAwait(ev.Detail.Command) {
				open[ev.ToolUseID] = true
			}
		case event.KindToolResult:
			delete(open, ev.ToolUseID)
		case event.KindInit, event.KindTurnStart, event.KindText, event.KindPermission, event.KindTurnEnd,
			event.KindRetry, event.KindError, event.KindExit, event.KindUnknownRequest:
		}
	}
	return len(open) > 0
}

func isAwait(cmd string) bool {
	cmd = strings.TrimLeft(cmd, " \t\r\n")
	return cmd == "crew await" || strings.HasPrefix(cmd, "crew await ")
}
