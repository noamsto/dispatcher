package sup

import (
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/sup/event"
)

// bashTool is the shell tool's name per engine; a name the engine does not
// use never matches.
var bashTool = map[string]string{"claude": "Bash", "pi": "bash"}

// awaits tracks the worker's open `crew await` shell calls: a tool_start whose
// command begins with `crew await` and has no tool_result yet. Wrapped forms
// (`env X=1 crew await`, `echo crew await`) do not count. A turn end or exit
// closes them all, since an interrupted tool may never get its result.
type awaits struct {
	open map[string]struct{}
}

func (a *awaits) observe(engine string, ev event.Event) {
	switch ev.Kind {
	case event.KindToolStart:
		tool, ok := bashTool[engine]
		if !ok || ev.Tool != tool || !isAwait(ev.Detail.Command) {
			return
		}
		if a.open == nil {
			a.open = map[string]struct{}{}
		}
		a.open[ev.ToolUseID] = struct{}{}
	case event.KindToolResult:
		delete(a.open, ev.ToolUseID)
	case event.KindTurnEnd, event.KindExit:
		clear(a.open)
	case event.KindInit, event.KindTurnStart, event.KindText, event.KindPermission,
		event.KindRetry, event.KindError, event.KindUnknownRequest:
	}
}

func (a *awaits) any() bool { return len(a.open) > 0 }

func isAwait(cmd string) bool {
	cmd = strings.TrimLeft(cmd, " \t\r\n")
	return cmd == "crew await" || strings.HasPrefix(cmd, "crew await ")
}
