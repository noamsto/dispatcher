// Package roster folds a crew bus into one row per branch. The jq halves of
// the arm are the original programs from adapters/core/crew.sh, run through
// gojq (roster_base.jq, roster_final.jq); the external reads — the tmux pane
// list, `git worktree list` and the identity pool — stay Go, as in the arm's
// loop between the two jq steps.
package roster

import (
	"context"
	_ "embed"
	"slices"
	"strconv"
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/engines"
	"github.com/noamsto/dispatcher/crew/internal/identity"
	"github.com/noamsto/dispatcher/crew/internal/jqrun"
	"github.com/noamsto/dispatcher/crew/internal/jsonval"
	"github.com/noamsto/dispatcher/crew/internal/proc"
	"github.com/noamsto/dispatcher/crew/internal/supctl"
	"github.com/noamsto/dispatcher/crew/internal/tmux"
)

//go:embed roster_base.jq
var baseProgram string

//go:embed roster_final.jq
var finalProgram string

// EngineCommands are the pane commands `_is_engine_cmd` accepts once a leading
// "." and a trailing "-wrapped" are stripped.
var EngineCommands = engines.ProcessNames()

// Probes are the external reads the arm makes, injected so a fold is a pure
// function of the bus and its scripted tmux.
type Probes struct {
	// Tmux answers the pane list (`list-panes`) and, with Live, the window
	// list. A tmux failure reads as no output.
	Tmux tmux.Client
	// Worktrees is the stdout of `git worktree list --porcelain`. A failure
	// is a *git.ExitError: the arm dies with git's status.
	Worktrees func() (string, error)
	// Live (`crew roster --live`) gives each row `live`: whether its branch
	// has a tmux window on this host. Unset leaves the rows as the bus alone
	// makes them.
	Live bool
}

// Windows is the set of branches stamped on a tmux window, empty when tmux
// fails.
func Windows(ctx context.Context, c tmux.Client) map[string]bool {
	out := tmux.Output(ctx, c, "list-windows", "-a", "-F", "#{@crew_branch}")
	return WindowBranches(out)
}

// CrewWindowBranches parses the stdout of
// `tmux list-windows -a -F '#{@crew_branch}\t#{@crew_id}'` into the branches
// this crew has a window for: a window stamped for another crew is not its.
// An unset @crew_id counts as any crew's, as it did before windows carried one.
func CrewWindowBranches(out, crew string) map[string]bool {
	branches := map[string]bool{}
	for line := range strings.SplitSeq(out, "\n") {
		branch, id, _ := strings.Cut(line, "\t")
		if branch != "" && (id == "" || id == crew) {
			branches[branch] = true
		}
	}
	return branches
}

// Fold is `crew roster <crew>` once the log exists: one row per branch, with
// age_s computed against nowSec (jq's `now`). A jq runtime error is returned
// as an error (main maps it to the jq-failure exit status), a failing
// worktree probe as its *git.ExitError.
func Fold(ctx context.Context, events []any, crew string, nowSec float64, p Probes) ([]map[string]any, error) {
	jqCrew := jsonval.ValidUTF8(crew)
	base, err := jqrun.RunAny(baseProgram, baseEvents(events, jqCrew), nowSec, map[string]any{"crew": jqCrew})
	if err != nil {
		return nil, err
	}
	rows, _ := base.([]any)
	// $(...) drops trailing newlines, so the here-doc over $live is exactly
	// these lines.
	panes := tmux.Output(ctx, p.Tmux, "list-panes", "-a", "-F", "#{pane_current_command}\t#{pane_pid}\t#{@crew_sup}\t#{pane_current_path}")
	live := strings.Split(strings.TrimRight(panes, "\n"), "\n")
	for _, row := range rows {
		if err := resolveExited(row, live, p.Worktrees); err != nil {
			return nil, err
		}
	}
	out, err := jqrun.RunAny(finalProgram, rows, nowSec, map[string]any{
		"m": identityMap(events, rows),
	})
	if err != nil {
		return nil, err
	}
	outRows, _ := out.([]any)
	folded := make([]map[string]any, 0, len(outRows))
	for _, r := range outRows {
		if row, ok := r.(map[string]any); ok {
			folded = append(folded, row)
		}
	}
	if p.Live {
		out := tmux.Output(ctx, p.Tmux, "list-windows", "-a", "-F", "#{@crew_branch}\t#{@crew_id}")
		windows := CrewWindowBranches(out, crew)
		for _, row := range folded {
			name, _ := row["branch"].(string)
			row["live"] = windows[name]
		}
	}
	return folded, nil
}

// baseEvents is the part of the log roster_base.jq reads for crew: every
// select in it is scoped to $crew except the per-branch reap rows. Each fold
// would otherwise scan the whole machine's log, which dominates a fleet read
// with many crews. A non-object entry is kept so the program still sees it.
func baseEvents(events []any, crew string) []any {
	out := make([]any, 0, len(events))
	for _, e := range events {
		doc, ok := e.(map[string]any)
		if !ok || doc["crew_id"] == crew || doc["kind"] == "reap" {
			out = append(out, e)
		}
	}
	return out
}

// identityMap is the arm's `for br in $(jq -r '.[].branch'); do ... done`
// loop: one entry per resolved row's branch, recorded identity when a
// dispatch left one, else the pool identity. The unquoted `$(...)`
// word-splits, so a branch holding a space, tab or newline never keys
// itself (and the empty word is dropped): such rows get no entry. Words
// holding glob characters are not mirrored — git refuses those names.
func identityMap(events, rows []any) map[string]any {
	recorded := identity.RecordedAll(events)
	m := map[string]any{}
	for _, r := range rows {
		row, _ := r.(map[string]any)
		branch, isStr := row["branch"].(string)
		if !isStr || branch == "" || strings.ContainsAny(branch, " \t\n") {
			continue
		}
		if _, seen := m[branch]; seen {
			continue
		}
		m[branch] = identity.For(recorded, branch).Value()
	}
	return m
}

// resolveExited turns a false `exited` back into the row's previous state when
// an engine pane sits in the branch's worktree. It reads `.state` and
// `.branch` through `$(jq -r ...)`, which drops trailing newlines. A row that
// is not an object is left alone.
func resolveExited(r any, live []string, worktrees func() (string, error)) error {
	row, ok := r.(map[string]any)
	if !ok {
		return nil
	}
	st, _ := row["state"].(string)
	branch, _ := row["branch"].(string)
	branch = strings.TrimRight(branch, "\n")
	if strings.TrimRight(st, "\n") != "exited" || branch == "" {
		return nil
	}
	porcelain, err := worktrees()
	if err != nil {
		return err
	}
	wt := WorktreePath(porcelain, branch)
	if wt == "" || !slices.ContainsFunc(live, func(pane string) bool { return paneIsEngineAt(pane, wt) }) {
		return nil
	}
	if prev := row["prev_state"]; prev != nil && prev != false {
		row["state"] = prev
	} else {
		row["state"] = "working"
	}
	row["exit_suspect"] = true
	return nil
}

// WorktreePath mirrors the awk program
//
//	/^worktree /{p=$2} $0=="branch "b{print p}
//
// whose output `$(...)` joins and trims: several worktrees on one branch give
// a multi-line value that never equals a pane path.
func WorktreePath(porcelain, branch string) string {
	want := "branch refs/heads/" + branch
	var p string
	var hits []string
	for line := range strings.SplitSeq(porcelain, "\n") {
		if strings.HasPrefix(line, "worktree ") {
			p = secondField(line)
		}
		if line == want {
			hits = append(hits, p)
		}
	}
	return strings.TrimRight(strings.Join(hits, "\n"), "\n")
}

// secondField is awk's `$2` under the default FS: blank- and tab-separated.
func secondField(line string) string {
	f := strings.FieldsFunc(line, func(r rune) bool { return r == ' ' || r == '\t' })
	if len(f) < 2 {
		return ""
	}
	return f[1]
}

// paneIsEngineAt reads one `command \t pid \t @crew_sup \t path` row: the path
// is the rest after the third tab and must equal the worktree exactly. An empty
// @crew_sup keeps its field, so the split is on a fixed count, not whitespace.
func paneIsEngineAt(pane, worktree string) bool {
	f := strings.SplitN(pane, "\t", 4)
	if len(f) != 4 || f[3] != worktree {
		return false
	}
	pid, _ := strconv.Atoi(f[1]) // 0 never names a supervisor's parent
	return PaneRunsEngine(f[0], pid, f[2])
}

// IsEngineCmd is `_is_engine_cmd`: an engine command, with the nix wrapper's
// leading dot and `-wrapped` suffix stripped.
func IsEngineCmd(cmd string) bool {
	return slices.Contains(EngineCommands, baseCmd(cmd))
}

func baseCmd(cmd string) string {
	return strings.TrimSuffix(strings.TrimPrefix(cmd, "."), "-wrapped")
}

// PaneRunsEngine reports whether a pane hosts an engine: its foreground command
// is one, or it is `crew` running the headless supervisor its @crew_sup stamp
// names as a live child of the pane.
func PaneRunsEngine(cmd string, panePID int, stamp string) bool {
	if IsEngineCmd(cmd) {
		return true
	}
	if baseCmd(cmd) != "crew" {
		return false
	}
	_, ok := supctl.LiveStamp(stamp, panePID, proc.OS{})
	return ok
}
