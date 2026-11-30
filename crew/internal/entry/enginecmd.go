package entry

import (
	"io"
	"strconv"

	"github.com/noamsto/dispatcher/crew/internal/roster"
)

// engineCmdUsage is the arm's `[ -n "${1:-}" ] ||` refusal.
const engineCmdUsage = "crew: engine-cmd <pane_current_command> [<pane_pid> <@crew_sup>]\n"

// RunEngineCmd is crew.sh's `engine-cmd` arm: whether tmux's
// `#{pane_current_command}` names an engine. It prints nothing on success; exit
// 0 is the answer. The table is roster's, pinned against `_is_engine_cmd` by
// TestEngineCommandsMatchCrewSh. Given exactly three arguments, the pane's pid
// and `@crew_sup` stamp follow, and a `crew` pane running its live headless
// supervisor is an engine too, and an unparsable pid only rules that out, so an
// engine name still answers 0; any other count reads the first only, as before.
func RunEngineCmd(args []string, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "" {
		say(stderr, "%s", engineCmdUsage)
		return exitFailure
	}
	ok := roster.IsEngineCmd(args[0])
	if len(args) == 3 {
		pid, _ := strconv.Atoi(args[1]) // 0 never names a supervisor's parent
		ok = roster.PaneRunsEngine(args[0], pid, args[2])
	}
	if ok {
		return 0
	}
	return exitFailure
}
