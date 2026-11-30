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
// supervisor is an engine too; any other count reads the first only, as before.
func RunEngineCmd(args []string, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "" {
		say(stderr, "%s", engineCmdUsage)
		return exitFailure
	}
	if len(args) == 3 {
		pid, err := strconv.Atoi(args[1])
		if err == nil && roster.PaneRunsEngine(args[0], pid, args[2]) {
			return 0
		}
		return exitFailure
	}
	if roster.IsEngineCmd(args[0]) {
		return 0
	}
	return exitFailure
}
