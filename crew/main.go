// Command crew-go is the crew entrypoint: it routes `--help` and every
// subcommand, and reports bare `crew` and an unknown one as the grouped help on
// stderr. flake.nix installs it as `crew` behind a PATH wrapper that keeps
// argv[0].
package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/alecthomas/kong"
	"github.com/noamsto/dispatcher/crew/internal/adopt"
	"github.com/noamsto/dispatcher/crew/internal/ask"
	"github.com/noamsto/dispatcher/crew/internal/await"
	"github.com/noamsto/dispatcher/crew/internal/budgetcap"
	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/classes"
	"github.com/noamsto/dispatcher/crew/internal/cleanup"
	"github.com/noamsto/dispatcher/crew/internal/clef"
	"github.com/noamsto/dispatcher/crew/internal/clock"
	"github.com/noamsto/dispatcher/crew/internal/crews"
	"github.com/noamsto/dispatcher/crew/internal/entry"
	"github.com/noamsto/dispatcher/crew/internal/fleet"
	"github.com/noamsto/dispatcher/crew/internal/followups"
	"github.com/noamsto/dispatcher/crew/internal/gc"
	"github.com/noamsto/dispatcher/crew/internal/gh"
	"github.com/noamsto/dispatcher/crew/internal/git"
	"github.com/noamsto/dispatcher/crew/internal/gitguard"
	"github.com/noamsto/dispatcher/crew/internal/hold"
	"github.com/noamsto/dispatcher/crew/internal/hosts"
	"github.com/noamsto/dispatcher/crew/internal/identity"
	"github.com/noamsto/dispatcher/crew/internal/inbox"
	"github.com/noamsto/dispatcher/crew/internal/invisible"
	"github.com/noamsto/dispatcher/crew/internal/jsonval"
	"github.com/noamsto/dispatcher/crew/internal/log"
	"github.com/noamsto/dispatcher/crew/internal/merge"
	"github.com/noamsto/dispatcher/crew/internal/migrate"
	"github.com/noamsto/dispatcher/crew/internal/notes"
	"github.com/noamsto/dispatcher/crew/internal/nudge"
	"github.com/noamsto/dispatcher/crew/internal/overseer"
	"github.com/noamsto/dispatcher/crew/internal/ownerprompt"
	"github.com/noamsto/dispatcher/crew/internal/peer"
	"github.com/noamsto/dispatcher/crew/internal/piagentdir"
	"github.com/noamsto/dispatcher/crew/internal/policy"
	"github.com/noamsto/dispatcher/crew/internal/proc"
	"github.com/noamsto/dispatcher/crew/internal/prwatch"
	"github.com/noamsto/dispatcher/crew/internal/queue"
	"github.com/noamsto/dispatcher/crew/internal/rate"
	"github.com/noamsto/dispatcher/crew/internal/reap"
	"github.com/noamsto/dispatcher/crew/internal/recall"
	"github.com/noamsto/dispatcher/crew/internal/register"
	"github.com/noamsto/dispatcher/crew/internal/remote"
	"github.com/noamsto/dispatcher/crew/internal/reply"
	"github.com/noamsto/dispatcher/crew/internal/repomap"
	"github.com/noamsto/dispatcher/crew/internal/report"
	"github.com/noamsto/dispatcher/crew/internal/repos"
	"github.com/noamsto/dispatcher/crew/internal/resolve"
	"github.com/noamsto/dispatcher/crew/internal/retro"
	"github.com/noamsto/dispatcher/crew/internal/rolewatch"
	"github.com/noamsto/dispatcher/crew/internal/roster"
	"github.com/noamsto/dispatcher/crew/internal/rosterrender"
	"github.com/noamsto/dispatcher/crew/internal/routes"
	"github.com/noamsto/dispatcher/crew/internal/sender"
	"github.com/noamsto/dispatcher/crew/internal/sessions"
	"github.com/noamsto/dispatcher/crew/internal/soak"
	"github.com/noamsto/dispatcher/crew/internal/speclint"
	"github.com/noamsto/dispatcher/crew/internal/stack"
	"github.com/noamsto/dispatcher/crew/internal/stall"
	"github.com/noamsto/dispatcher/crew/internal/stall/probe"
	"github.com/noamsto/dispatcher/crew/internal/status"
	"github.com/noamsto/dispatcher/crew/internal/stream"
	"github.com/noamsto/dispatcher/crew/internal/style"
	"github.com/noamsto/dispatcher/crew/internal/sup"
	"github.com/noamsto/dispatcher/crew/internal/tmux"
	"github.com/noamsto/dispatcher/crew/internal/verify"
	"github.com/noamsto/dispatcher/crew/internal/watch"
	"github.com/noamsto/dispatcher/crew/internal/where"
)

// verifyDefaultTimeout bounds each acceptance item when --timeout is absent.
const verifyDefaultTimeout = 30 * time.Minute

const (
	sessionsUsage = "crew: sessions <branch> [--crew ID]"
	exitFailure   = 1
	exitOpen      = 2 // sessions prints [] where jq slurps zero inputs
	exitUsage     = 64
	// exitRemoteUsage is the refusal status of the remote-* transport commands.
	exitRemoteUsage = 2
	// exitRefused is a crew the resolver refuses (archived, index-only).
	exitRefused = 3
	// exitDeadlineKill is a child the probe's own deadline killed: 128+SIGKILL,
	// the status remote.reportStatus gives exec.CommandContext's default Cancel.
	exitDeadlineKill = 137
)

// isHelpFlag is the two spellings crew.sh's help preamble matched.
func isHelpFlag(s string) bool { return s == "--help" || s == "-h" }

// isSweepAll names the mode on a line kong could not parse, so its refusal still
// prints outside a repo.
func isSweepAll(a string) bool { return strings.HasPrefix(a, "--sweep-all") }

// isFleet names --fleet on a line kong could not parse, so its refusal still
// prints outside a repo.
func isFleet(a string) bool { return strings.HasPrefix(a, "--fleet") }

// arg is args[i], or "" when the caller passed fewer arguments.
func arg(args []string, i int) string {
	if i < len(args) {
		return args[i]
	}
	return ""
}

// routeHelp is crew.sh's help preamble (#812): `--help` as the command itself,
// and as the FIRST argument of one. Deliberately before the repo, crew-id and
// bus reads below, so `crew <sub> --help` answers in a bare temp dir. Only those
// positions count: `hold` takes an action and `fleet stream` a sub-subcommand,
// so their --help is one position deeper, and `crew status w1 working --help`
// keeps --help as the detail text. The screens are crew/internal/entry.
func routeHelp(sub string, args []string, stdout, stderr io.Writer) (int, bool) {
	rest := []string{}
	if len(args) > 1 {
		rest = args[1:]
	}
	switch sub {
	case "--help", "-h", "help":
		return entry.RunHelp(rest, stdout, stderr), true
	case "hold":
		if isHelpFlag(arg(args, 2)) {
			return entry.RunHelp([]string{"hold", arg(args, 1)}, stdout, stderr), true
		}
	case "fleet":
		if slices.Contains([]string{"stream", "watch", "load", "status", "queue", "prio"}, arg(args, 1)) && isHelpFlag(arg(args, 2)) {
			return entry.RunHelp([]string{"fleet"}, stdout, stderr), true
		}
	case "policy":
		if isHelpFlag(arg(args, 2)) {
			return entry.RunHelp([]string{"policy"}, stdout, stderr), true
		}
	case "queue":
		if isHelpFlag(arg(args, 2)) {
			return entry.RunHelp([]string{"queue"}, stdout, stderr), true
		}
	case "class":
		if isHelpFlag(arg(args, 2)) {
			return entry.RunHelp([]string{"class"}, stdout, stderr), true
		}
	case "trial":
		if isHelpFlag(arg(args, 2)) {
			return entry.RunHelp([]string{"trial"}, stdout, stderr), true
		}
	case "ci":
		if isHelpFlag(arg(args, 2)) {
			return entry.RunHelp([]string{"ci"}, stdout, stderr), true
		}
	case "budget":
		if isHelpFlag(arg(args, 2)) || isHelpFlag(arg(args, 3)) {
			return entry.RunHelp([]string{"budget"}, stdout, stderr), true
		}
	case "triage":
		if isHelpFlag(arg(args, 2)) {
			return entry.RunHelp([]string{"triage"}, stdout, stderr), true
		}
	case "route":
		if isHelpFlag(arg(args, 2)) {
			return entry.RunHelp([]string{"route"}, stdout, stderr), true
		}
	case "overseer":
		if isHelpFlag(arg(args, 2)) {
			return entry.RunHelp([]string{"overseer"}, stdout, stderr), true
		}
	case "sup":
		if isHelpFlag(arg(args, 1)) || isHelpFlag(arg(args, 2)) {
			return entry.RunHelp([]string{"sup"}, stdout, stderr), true
		}
	case "migrate":
		if isHelpFlag(arg(args, 2)) {
			return entry.RunHelp([]string{"migrate"}, stdout, stderr), true
		}
	case "index":
		if isHelpFlag(arg(args, 2)) {
			return entry.RunHelp([]string{"index"}, stdout, stderr), true
		}
	}
	if isHelpFlag(arg(args, 1)) {
		return entry.RunHelp([]string{sub}, stdout, stderr), true
	}
	return 0, false
}

// The kong root (#862). Every subcommand is a kong command: the converted ones
// bind typed fields (commands.go), and dash alone is registered around the
// passthrough command, so kong accepts the word and stops. Two measurements of
// kong v1.16.1 decide the shape.
//
//   - Kong splits the first word after a command name at `=`, so
//     `crew dash --crew=x` would reach dash as `--crew x`. Dash parses the
//     raw tail, not the capture; the split is pinned by
//     TestParseCrewSplitsLeadingEquals. The typed commands want that split:
//     `--flag=value` is `--flag value`.
//   - With the help flag off, the writers discarded and the exit func empty,
//     kong can neither print a screen nor end the process, so routeHelp and
//     helpTexts still decide when help prints and what it says.

// subcommands is every word crew admits: the forty the grammar types, then
// dash, which parses its own argv. It is the list the switch of #821 admitted,
// and crew/help_cli_test.go reads this literal to prove every subcommand has its own
// row in the grouped help; TestAdmittedSubcommands pins it against that
// revision and against what the grammar really admits.
var subcommands = []string{
	"id", "new", "engine-cmd", "occupants",
	"where", "identity", "resolve-target", "crews", "register", "deregister", "init", "log", "sessions", "inbox", "peek",
	"roster", "report", "retro", "soak", "rate", "fleet", "stack", "roster-render", "pi-agent-dir", "gh-rate-limit",
	"adopt", "index", "gc", "await", "ask", "dash", "git-baseline", "merge",
	"git-guard", "help", "hold", "msg", "flag", "nudge", "queue", "policy", "notes",
	"pr-watch", "reap", "reap-autosweep", "cleanup",
	"relay", "reply", "role-watch", "stall-watch", "status", "stream", "watch",
	"remote-run", "remote-exec", "dispatch-row", "peer-sync", "peer-claims", "decide", "decisions", "spec-lint", "followups", "class", "trial", "ci", "route", "overseer", "sup", "migrate", "completion", "hosts", "base", "verify", "recall", "repo-map", "triage", "budget",
}

// typedSubcommands are the subcommands whose argv root binds: every name but
// dash, which is registered as a dynamic passthrough command.
var typedSubcommands = map[string]bool{
	"engine-cmd": true, "id": true, "new": true, "occupants": true,
	"where": true, "identity": true, "resolve-target": true, "crews": true, "register": true,
	"deregister": true, "init": true, "log": true, "sessions": true, "inbox": true, "peek": true,
	"roster": true, "report": true, "retro": true, "soak": true, "rate": true, "fleet": true,
	"stack": true, "roster-render": true, "pi-agent-dir": true, "gh-rate-limit": true,
	"status": true, "msg": true, "flag": true, "reply": true, "hold": true, "queue": true, "policy": true, "notes": true,
	"nudge": true, "await": true, "ask": true, "watch": true, "relay": true, "stream": true,
	"git-guard": true, "git-baseline": true, "reap": true, "reap-autosweep": true, "cleanup": true,
	"adopt": true, "index": true, "gc": true, "merge": true, "pr-watch": true, "role-watch": true, "stall-watch": true, "help": true,
	"remote-run": true, "remote-exec": true, "dispatch-row": true, "peer-sync": true, "peer-claims": true, "decide": true, "decisions": true, "spec-lint": true,
	"followups": true, "class": true, "trial": true, "ci": true, "route": true, "overseer": true, "sup": true, "migrate": true, "completion": true, "hosts": true, "base": true, "verify": true, "recall": true, "repo-map": true, "triage": true, "budget": true,
}

// passthroughCmd is dash to kong: its name, then whatever words it wants, kept
// as the caller typed them — an unknown flag, a `--`
// separator and a `--help` that is detail text rather than a request, all of
// them reaching the arm that reads them.
type passthroughCmd struct {
	Args []string `arg:"" optional:"" passthrough:"" name:"args"`
}

// argvCmd is a converted subcommand whose argv is a list of words and nothing
// else. id, new and pi-agent-dir bind it and drop it, because their arms ignored argv and an
// empty kong command would refuse `crew id extra` where the arm printed the id.
// engine-cmd and occupants read the first word, which is data even when it is
// flag-shaped (`crew occupants --foo` looks a path up, it does not refuse).
//
// Binding is the gate a conversion passes rather than the default, and
// docs/crew-go-port.md ("kong, the root parser") says what it is measured
// against: no engine name and no worktree path survives half of a `=`.
type argvCmd struct {
	Args []string `arg:"" optional:"" passthrough:"all" name:"args"`
}

// root is the grammar's typed subcommands.
type root struct {
	ID        argvCmd `cmd:"" name:"id" help:"Print this session's crew id."`
	New       argvCmd `cmd:"" name:"new" help:"Mint a crew id."`
	EngineCmd argvCmd `cmd:"" name:"engine-cmd" help:"Is this pane command an engine?"`
	Occupants argvCmd `cmd:"" name:"occupants" help:"The worker windows on a worktree."`

	Where      whereCmd      `cmd:"" name:"where" help:"Where a worker's pane is."`
	Identity   identityCmd   `cmd:"" name:"identity" help:"The codename a branch works under."`
	Resolve    resolveCmd    `cmd:"" name:"resolve-target" help:"What a target names on the bus."`
	Crews      crewsCmd      `cmd:"" name:"crews" help:"This repo's crews."`
	Register   registerCmd   `cmd:"" name:"register" help:"Claim this crew directory."`
	Deregister deregisterCmd `cmd:"" name:"deregister" help:"Release this crew directory."`
	Init       initCmd       `cmd:"" name:"init" help:"Create a crew directory and its log without claiming it."`
	Log        logCmd        `cmd:"" name:"log" help:"The crew's bus rows, invisible code points escaped (the bus log stays raw)."`
	Sessions   sessionsCmd   `cmd:"" name:"sessions" help:"A branch's sessions."`
	Inbox      inboxCmd      `cmd:"" name:"inbox" help:"Msgs addressed to one agent."`
	Peek       peekCmd       `cmd:"" name:"peek" help:"Msgs this session was not yet handed."`

	Roster       rosterCmd       `cmd:"" name:"roster" help:"This crew's workers. A blocked worker the dispatcher has replied to reads state answered until it re-stamps."`
	Report       reportCmd       `cmd:"" name:"report" help:"The crew's report."`
	Retro        retroCmd        `cmd:"" name:"retro" help:"The retro notes."`
	Soak         soakCmd         `cmd:"" name:"soak" help:"The headless soak report."`
	Rate         rateCmd         `cmd:"" name:"rate" help:"The ratings sweep and report."`
	Fleet        fleetCmd        `cmd:"" name:"fleet" help:"Every crew on the machine."`
	Stack        stackCmd        `cmd:"" name:"stack" help:"Cut points and rebase plans of a stack."`
	RosterRender rosterRenderCmd `cmd:"" name:"roster-render" help:"The per-crew diagram daemon."`
	PiAgentDir   argvCmd         `cmd:"" name:"pi-agent-dir" help:"The pi agent dir."`
	GHRateLimit  argvCmd         `cmd:"" name:"gh-rate-limit" help:"Name a GitHub rate limit in gh's stderr." hidden:""`

	Status statusCmd `cmd:"" name:"status" help:"Post a worker's state."`
	Msg    argvCmd   `cmd:"" name:"msg" help:"Post a message."`
	Flag   flagCmd   `cmd:"" name:"flag" help:"Report a problem without blocking."`
	Reply  replyCmd  `cmd:"" name:"reply" help:"Answer a worker as the dispatcher."`
	Hold   holdCmd   `cmd:"" name:"hold" help:"Queued dispatches waiting on a quota window."`
	Queue  queueCmd  `cmd:"" name:"queue" help:"Filed tasks not yet dispatched."`
	Policy policyCmd `cmd:"" name:"policy" help:"Standing per-repo owner policy for unattended runs."`
	Notes  notesCmd  `cmd:"" name:"notes" help:"Read or write a crew's durable standing notes."`
	Nudge  nudgeCmd  `cmd:"" name:"nudge" help:"Type into a lead's pane."`
	Await  awaitCmd  `cmd:"" name:"await" help:"Block until a msg answers an agent."`
	Ask    askCmd    `cmd:"" name:"ask" help:"Ask the dispatcher and block for its reply."`
	Watch  watchCmd  `cmd:"" name:"watch" help:"Park until a worker event qualifies."`
	Relay  relayCmd  `cmd:"" name:"relay" help:"Follow this bus and print watch batches, for a remote dispatcher."`
	Stream streamCmd `cmd:"" name:"stream" help:"The long-lived lane that pushes batches."`

	RemoteRun   remoteRunCmd   `cmd:"" name:"remote-run" help:"Run a command in the clone on a remote host."`
	RemoteExec  remoteExecCmd  `cmd:"" name:"remote-exec" help:"The ssh-side of remote-run: serve one request."`
	DispatchRow dispatchRowCmd `cmd:"" name:"dispatch-row" help:"The dispatch row of one session."`
	PeerSync    peerSyncCmd    `cmd:"" name:"peer-sync" help:"The ssh side of a peer sync: one exchange on stdin."`
	PeerClaims  peerClaimsCmd  `cmd:"" name:"peer-claims" help:"Print a peer host's live claim on an issue."`
	Decide      decideCmd      `cmd:"" name:"decide" help:"Announce a dispatcher decision to the peer hosts."`
	Decisions   decisionsCmd   `cmd:"" name:"decisions" help:"List the decisions announced here and by peer hosts."`
	Class       classCmd       `cmd:"" name:"class" help:"Revert or promote a model class default."`
	Hosts       hostsCmd       `cmd:"" name:"hosts" help:"Live map of every host: reachable, engines, load, repos."`
	Base        baseCmd        `cmd:"" name:"base" help:"Print the base ref this branch is compared against."`
	CI          ciCmd          `cmd:"" name:"ci" help:"Wait on a PR's CI checks."`
	Trial       trialCmd       `cmd:"" name:"trial" help:"Declare, stop or list routing trials."`
	Route       routeCmd       `cmd:"" name:"route" help:"Promote or revert a cohort's routed class."`
	Overseer    overseerCmd    `cmd:"" name:"overseer" help:"Post the overseer's message to a dispatcher."`
	Sup         supCmd         `cmd:"" name:"sup" help:"Supervise a headless engine child."`
	Migrate     migrateCmd     `cmd:"" name:"migrate" help:"Stop, snapshot and release a worker moving to another host."`

	SpecLint specLintCmd `cmd:"" name:"spec-lint" help:"Lint a dispatcher task spec."`
	Verify   verifyCmd   `cmd:"" name:"verify" help:"Run the task's runnable acceptance checks."`
	Recall   recallCmd   `cmd:"" name:"recall" help:"Print the past sessions and facts that match a task title."`
	Triage   triageCmd   `cmd:"" name:"triage" help:"Cheap local triage of an open issue."`
	Budget   budgetCmd   `cmd:"" name:"budget" help:"Set, clear or list the owner's dispatch budget ceilings."`
	RepoMap  repoMapCmd  `cmd:"" name:"repo-map" help:"Print a ranked map of the repo for a worker task."`

	GitGuard    gitGuardCmd    `cmd:"" name:"git-guard" help:"The git-config guard worktree-git.sh runs."`
	GitBaseline gitBaselineCmd `cmd:"" name:"git-baseline" help:"List or accept the git-config baseline."`

	Adopt adoptCmd `cmd:"" name:"adopt" help:"Re-attach to a crew already on disk."`
	Index indexCmd `cmd:"" name:"index" help:"The repo index of layout-2 crews."`
	Gc    gcCmd    `cmd:"" name:"gc" help:"Archive ended layout-2 crews; prune old archives when asked."`

	Merge mergeCmd `cmd:"" name:"merge" help:"Merge a PR only when head, base and ledger are green; checks the base does not require may still be running."`

	Followups followupsCmd `cmd:"" name:"followups" help:"Plan or apply a PR's follow-up batch."`

	PRWatch prWatchCmd `cmd:"" name:"pr-watch" help:"Park on a PR and post its change event to the bus."`

	StallWatch stallWatchCmd `cmd:"" name:"stall-watch" help:"The per-worker liveness watchdog."`
	RoleWatch  roleWatchCmd  `cmd:"" name:"role-watch" help:"Type lead assignments into a role pane."`

	Reap          reapCmd    `cmd:"" name:"reap" help:"Reclaim the windows and worktrees of landed workers."`
	ReapAutosweep argvCmd    `cmd:"" name:"reap-autosweep" help:"The detached ratings sweep reap starts."`
	Cleanup       cleanupCmd `cmd:"" name:"cleanup" help:"Review and clean up the stale worktrees reap keeps."`

	Help argvCmd `cmd:"" name:"help" help:"The grouped help."`

	Completion argvCmd `cmd:"" name:"completion" help:"Print a shell completion script." hidden:""`
}

// crewArgs is what the root parse resolves to: the word that named the
// subcommand, the raw tail dash parses, the bound fields of the typed
// subcommands, and the refusal a typed subcommand's argv earned, if any.
type crewArgs struct {
	sub     string
	argv    []string
	typed   root
	refusal *refusal
	cmd     string // kong's selected command path, "" when the parse failed
}

// newCrewParser builds the grammar: the converted subcommands as fields of
// root, and dash as a dynamic command on the capture.
func newCrewParser(r *root, capture *passthroughCmd) (*kong.Kong, error) {
	opts := []kong.Option{
		kong.Name("crew"),
		kong.NoDefaultHelp(),
		// A flag's value may start with `--`, as it did for the arms' own loops.
		kong.WithHyphenPrefixedParameters(true),
		kong.Writers(io.Discard, io.Discard),
		kong.Exit(func(int) {}),
		kong.NamedMapper("optwait", kong.MapperFunc(optWaitMapper)),
	}
	for _, name := range subcommands {
		if !typedSubcommands[name] {
			opts = append(opts, kong.DynamicCommand(name, "", "", capture))
		}
	}
	return kong.New(r, opts...)
}

// parseCrew selects the subcommand. ok is false for exactly the input the
// switch's default arm rejected — no words at all, or a first word that names
// nothing — and nothing of kong's own error reaches stderr on the way out.
//
// The parser is built per call because kong writes the capture into the struct
// it was handed, so one shared across calls would keep a previous call's argv on
// any path it did not take. Building it is reflection over every command.
func parseCrew(args []string) (crewArgs, bool) {
	var (
		r       root
		capture passthroughCmd
	)
	p, err := newCrewParser(&r, &capture)
	if err != nil {
		panic("crew: kong grammar: " + err.Error())
	}
	kctx, err := p.Parse(args)
	if err != nil {
		// An error inside a typed subcommand's argv is that subcommand's refusal;
		// everywhere else it is the unknown word the switch rejected.
		if len(args) > 0 && typedSubcommands[args[0]] {
			return crewArgs{sub: args[0], argv: args[1:], refusal: kongRefusal(refusalKey(args), err)}, true
		}
		return crewArgs{}, false
	}
	// The one token kong selects that no arm admitted: it swallows a leading
	// `--` and matches the word after it, so `crew -- id` would reach no arm and
	// exit 0 where the switch printed the list and exited 1.
	if !slices.Contains(subcommands, args[0]) {
		return crewArgs{}, false
	}
	// kong matched args[0] to a command, so the words it describes are the rest
	// of the argv — the tail the arms have always been handed.
	cmd := kctx.Command()
	key := refusalKey(args)
	// `fleet --all stream` selects the lane behind a table flag, which only the
	// selected command shows.
	if strings.HasPrefix(cmd, "fleet stream") {
		key = "fleet stream"
	}
	if strings.HasPrefix(cmd, "fleet watch") {
		key = "fleet watch"
	}
	if strings.HasPrefix(cmd, "fleet load") {
		key = "fleet load"
	}
	if strings.HasPrefix(cmd, "fleet status") {
		key = "fleet status"
	}
	if strings.HasPrefix(cmd, "fleet queue") {
		key = "fleet queue"
	}
	if strings.HasPrefix(cmd, "fleet prio") {
		key = "fleet prio"
	}
	return crewArgs{sub: args[0], argv: args[1:], typed: r, refusal: validate(key, &r), cmd: cmd}, true
}

// refusalKey names the wording and checks a typed argv is judged by: the
// subcommand, or its action word when the subcommand has one.
func refusalKey(args []string) string {
	if len(args) > 1 {
		switch {
		case args[0] == "hold" && slices.Contains([]string{"add", "list", "due", "park", "release"}, args[1]):
			return "hold " + args[1]
		case args[0] == "queue" && slices.Contains([]string{"add", "list", "drop"}, args[1]):
			return "queue " + args[1]
		case args[0] == "policy" && slices.Contains([]string{"set", "clear", "show", "list", "propose", "accept", "attach", "detach"}, args[1]):
			return "policy " + args[1]
		case args[0] == "notes" && slices.Contains([]string{"set", "show"}, args[1]):
			return "notes " + args[1]
		case args[0] == "overseer" && slices.Contains([]string{"msg", "status", "deliver", "trust"}, args[1]):
			return "overseer " + args[1]
		case args[0] == "sup" && slices.Contains([]string{"run", "status", "send", "interrupt", "show", "respond", "pause", "resume", "stop"}, args[1]):
			return "sup " + args[1]
		case args[0] == "migrate" && slices.Contains([]string{"stop", "snapshot", "mark"}, args[1]):
			return "migrate " + args[1]
		case args[0] == "index" && slices.Contains([]string{"add", "rebuild"}, args[1]):
			return "index " + args[1]
		case args[0] == "fleet" && args[1] == "stream":
			return "fleet stream"
		case args[0] == "fleet" && args[1] == "watch":
			return "fleet watch"
		case args[0] == "fleet" && args[1] == "load":
			return "fleet load"
		case args[0] == "fleet" && args[1] == "status":
			return "fleet status"
		case args[0] == "fleet" && args[1] == "queue":
			return "fleet queue"
		case args[0] == "fleet" && args[1] == "prio":
			return "fleet prio"
		}
	}
	return args[0]
}

// holdRequest is the typed hold call: the action is the word after `hold` in
// the command kong selected.
func holdRequest(p crewArgs) hold.Request {
	h := p.typed.Hold
	action := strings.Fields(p.cmd)[1]
	switch action {
	case "add":
		a := h.Add
		return hold.Request{Action: action, Crew: str(a.Crew), Add: hold.AddRequest{
			Engine: str(a.Engine), Window: str(a.Window), ResetsAt: str(a.ResetsAt),
			Agent: str(a.Agent), Ref: str(a.Ref), Branch: str(a.Branch),
			Tier: str(a.Tier), Model: str(a.Model), Effort: str(a.Effort),
			Plan: str(a.Plan), MCP: str(a.MCP), Shape: str(a.Shape), Spec: str(a.Spec),
			Prio: str(a.Prio), Draft: a.Draft, Fleet: a.Fleet, Title: a.Title,
		}}
	case "list":
		return hold.Request{Action: action, JSON: h.List.JSON, Crew: str(h.List.Crew)}
	case "due":
		return hold.Request{Action: action, JSON: h.Due.JSON, WithParked: h.Due.WithParked, Crew: str(h.Due.Crew)}
	case "park":
		return hold.Request{Action: action, Crew: str(h.Park.Crew), Default: h.Park.Default}
	default:
		return hold.Request{Action: action, Crew: str(h.Release.Crew), ID: h.Release.ID}
	}
}

// policyRequest is the typed policy call: the action is the word after
// `policy` in the command kong selected.
func policyRequest(p crewArgs) policy.Request {
	c := p.typed.Policy
	action := strings.Fields(p.cmd)[1]
	switch action {
	case "set":
		return policy.Request{Action: action, Name: c.Set.Name, Text: c.Set.Text}
	case "clear":
		return policy.Request{Action: action, Name: c.Clear.Name}
	case "show":
		return policy.Request{Action: action, Name: c.Show.Name, JSON: c.Show.JSON}
	case "propose":
		return policy.Request{Action: action, Name: c.Propose.Name, Text: c.Propose.Text}
	case "accept":
		return policy.Request{Action: action, IDs: c.Accept.IDs, Repos: derefAll(c.Accept.Repo)}
	case "attach":
		return policy.Request{Action: action, Preset: c.Attach.Preset, Until: str(c.Attach.Until), Repos: derefAll(c.Attach.Repo)}
	case "detach":
		return policy.Request{Action: action, Preset: c.Detach.Preset, Repos: derefAll(c.Detach.Repo)}
	default:
		return policy.Request{Action: action, JSON: c.List.JSON, Brief: c.List.Brief}
	}
}

// derefAll is the values a repeatable string flag was given.
func derefAll(vs []*string) []string {
	var out []string
	for _, v := range vs {
		if v != nil {
			out = append(out, *v)
		}
	}
	return out
}

// notesRequest is the typed notes call: the action is the word after `notes`
// in the command kong selected.
func notesRequest(p crewArgs) notes.Request {
	n := p.typed.Notes
	action := strings.Fields(p.cmd)[1]
	if action == "set" {
		return notes.Request{Set: true, Crew: str(n.Set.Crew), Path: n.Set.Path}
	}
	return notes.Request{Show: true, Crew: str(n.Show.Crew)}
}

// queueRequest is the typed queue call: the action is the word after `queue`
// in the command kong selected.
func queueRequest(p crewArgs) queue.Request {
	q := p.typed.Queue
	action := strings.Fields(p.cmd)[1]
	switch action {
	case "add":
		a := q.Add
		return queue.Request{Action: action, Crew: str(a.Crew), Ref: str(a.Ref), Branch: str(a.Branch), After: a.After, Title: a.Title}
	case "list":
		return queue.Request{Action: action, JSON: q.List.JSON, Crew: str(q.List.Crew)}
	default:
		return queue.Request{Action: action, Crew: str(q.Drop.Crew), ID: q.Drop.ID}
	}
}

// guardRequest is the typed git-guard call: the op is the word after
// `git-guard` in the command kong selected.
func guardRequest(p crewArgs) gitguard.GuardRequest {
	g := p.typed.GitGuard
	req := gitguard.GuardRequest{Op: strings.Fields(p.cmd)[1]}
	switch req.Op {
	case "check":
		req.Dir, req.Gitdir = g.Check.Common, g.Check.Gitdir
	case "check-cwd":
		req.Dir = g.CheckCwd.Common
	case "init":
		req.Dir = g.Init.Common
	case "commondir":
		req.Dir = g.Commondir.Common
	case "pairs":
		req.Dir = g.Pairs.Common
	case "union":
		req.Dir = g.Union.Common
	case "show-url":
		req.URL, req.Mode = g.ShowURL.URL, g.ShowURL.Mode
	case "show-key":
		req.Key = g.ShowKey.Key
	case "show-pair":
		req.Key, req.Value, req.Aliases = g.ShowPair.Key, g.ShowPair.Value, g.ShowPair.Aliases
	case "canon":
		req.Root, req.Rec = g.Canon.Root, g.Canon.Rec
	}
	return req
}

// stallRequest is the typed stall-watch call.
func stallRequest(p crewArgs) stall.Request {
	c := p.typed.StallWatch
	return stall.Request{
		Target: c.Target, Pane: c.Pane, Engine: c.Engine, Grace: c.Grace, Interval: c.Interval,
		Release: c.Release, BudgetRefresh: c.BudgetRefresh, Stall: c.Stall, Window: c.Window,
		Idle: c.Idle, Dead: c.Dead, MaxLife: c.MaxLife, Load: c.Load, BgWait: c.BgWait,
		Launch: c.Launch, Unread: c.Unread, RunawayHits: c.RunawayHits, RunawayTokens: c.RunawayTokens,
		NoBudget: c.NoBudget, NoNudge: c.NoNudge, Sup: c.Sup,
	}
}

// repoOptional reports whether a call may run outside a repo against the state
// root alone: the crew lifecycle commands, which resolve layout-2 crews there,
// and policy accept, attach and detach given --repo, which look in the named
// checkouts instead.
func repoOptional(p crewArgs) bool {
	switch p.sub {
	case "register", "deregister", "init", "crews", "index", "notes", "hosts", "soak":
		return true
	case "where":
		return p.typed.Where.Log || p.typed.Where.Dir || p.typed.Where.JSON || p.typed.Where.Home
	case "policy":
		c := p.typed.Policy
		for _, v := range []struct {
			cmd   string
			repos []*string
		}{{"policy accept", c.Accept.Repo}, {"policy attach", c.Attach.Repo}, {"policy detach", c.Detach.Repo}} {
			if (p.cmd == v.cmd || strings.HasPrefix(p.cmd, v.cmd+" ")) && len(v.repos) > 0 {
				return true
			}
		}
	}
	return false
}

// stateOnly reports whether a call may run outside a repo because it needs no
// repo path: remote-run in crew scope, and relay or dispatch-row naming a
// layout-2 crew under the state root. reply, merge, watch, stream, nudge, hold
// due, the read verbs (roster, log, inbox, policy list, hold list, queue list,
// queue drop), roster-render and where (outside its path modes) qualify the
// same way.
func stateOnly(p crewArgs, state string) bool {
	var crew *string
	if id, reads := outsideCrew(p); reads {
		return state != "" && layout2(state, id)
	}
	switch p.sub {
	case "remote-run":
		return p.typed.RemoteRun.CrewScope
	case "relay":
		crew = p.typed.Relay.Crew
	case "dispatch-row":
		crew = p.typed.DispatchRow.Crew
	case "reply":
		crew = p.typed.Reply.Crew
	case "merge":
		crew = p.typed.Merge.Crew
	case "watch":
		crew = p.typed.Watch.Crew
	case "stream":
		crew = p.typed.Stream.Crew
	case "roster-render":
		crew = p.typed.RosterRender.Crew
	case "nudge":
		crew = p.typed.Nudge.Crew
	case "where":
		if repoOptional(p) {
			return false
		}
		crew = p.typed.Where.Crew
	default:
		return false
	}
	if crew == nil || state == "" {
		return false
	}
	return layout2(state, *crew)
}

func layout2(state, id string) bool {
	bc, err := bus.StatePaths(state).Crew(id)
	return err == nil && bc.Layout == 2
}

var errNoHomeRepo = errors.New("no home repo")

// homePaths is the bus of the repo a layout-2 crew was registered in, resolving
// crews under state, so a call outside any repo sees the same paths the crew's
// dispatch stamped. It wraps errNoHomeRepo when the crew has no home repo.
func homePaths(state, crew string) (bus.Paths, error) {
	m, err := bus.ReadMeta(state, crew)
	if err != nil {
		return bus.Paths{}, err
	}
	if m.HomeRepo == nil {
		return bus.Paths{}, fmt.Errorf("crew %s has no home repo: %w", crew, errNoHomeRepo)
	}
	return bus.PathsFor(*m.HomeRepo).WithState(state), nil
}

// runIndexAdd is `crew index add --crew <id>`: it lists a layout-2 crew in this
// repo's index. A layout-1 crew is never indexed, so it is a silent no-op.
func runIndexAdd(ctx context.Context, id string, paths bus.Paths, stderr io.Writer) int {
	bc, err := paths.Crew(id)
	switch {
	case bus.IsRefusal(err):
		say(stderr, "crew: %v\n", err)
		return exitRefused
	case errors.Is(err, bus.ErrNotRepo):
		say(stderr, "crew: not in a git repo\n")
		return exitFailure
	case err != nil:
		say(stderr, "crew: index: %v\n", err)
		return exitFailure
	case bc.Layout == 1:
		return 0
	case paths.Common == "":
		say(stderr, "crew: not in a git repo\n")
		return exitFailure
	}
	tag, err := bus.RepoTag(paths.Common)
	if err == nil {
		_, err = bus.IndexAdd(paths.State, tag, remote.CloneSlug(ctx, paths.Common), id, clock.FromEnv().Now())
	}
	if err != nil {
		say(stderr, "crew: index: %v\n", err)
		return exitFailure
	}
	return 0
}

// runGc is `crew gc`: one pass over the state root, sweeping each crew's
// ratings into its own repo before the crew is archived.
func runGc(ctx context.Context, dryRun bool, e env, stdout, stderr io.Writer) int {
	state := bus.StateRoot(os.Getenv)
	procs := e.proc
	if procs == nil {
		procs = proc.OS{}
	}
	return gc.Run(ctx, gc.Request{DryRun: dryRun}, stdout, stderr, gc.Options{
		State:    state,
		Now:      e.now,
		Proc:     procs,
		Tmux:     tmux.Exec{},
		Settings: readGcSettings,
		Sweep: func(ctx context.Context, repo string, rows []bus.Event) error {
			// Without an origin the rows cannot fold to the slug the store keys them by.
			workdir := filepath.Dir(repo)
			if git.Output(ctx, git.Exec{}, "", "-C", workdir, "config", "--get", "remote.origin.url") == "" {
				return fmt.Errorf("%s: no origin remote", workdir)
			}
			return rate.SweepEvents(bus.PathsFor(repo).WithState(state), rows, workdir, stderr, rate.Options{})
		},
		SlugOf: func(common string) string { return remote.CloneSlug(ctx, common) },
		Getenv: os.Getenv,
	})
}

// runIndexRebuild is `crew index rebuild`: every repo index under the state
// root, regenerated from the crews' own logs.
func runIndexRebuild(ctx context.Context, stderr io.Writer) int {
	state := bus.StateRoot(os.Getenv)
	if state == "" {
		say(stderr, "crew: index: neither XDG_STATE_HOME nor HOME is set\n")
		return exitFailure
	}
	if err := bus.IndexRebuild(state, func(common string) string { return remote.CloneSlug(ctx, common) }); err != nil {
		say(stderr, "crew: index: %v\n", err)
		return exitFailure
	}
	return 0
}

// runRoleWatch is the typed role-watch call.
func runRoleWatch(ctx context.Context, e env, cwd string, c roleWatchCmd, stderr io.Writer) int {
	paths, locateErr := bus.Locate(ctx, cwd)
	return rolewatch.Run(ctx, rolewatch.Request{
		Role: c.Role, Pane: c.Pane, Branch: str(c.Branch), Engine: c.Engine,
		Interval: c.Interval, DeferNotice: c.DeferNotice, SubmitRetries: c.SubmitRetries,
	}, rolewatch.Options{
		Tmux:   tmux.Exec{},
		Clock:  rolewatch.NewClock(os.Getenv),
		Stderr: stderr,
		CurrentBranch: func() (string, error) {
			out, err := git.Exec{}.Run(ctx, cwd, "branch", "--show-current")
			var ee *git.ExitError
			if errors.As(err, &ee) {
				err = errors.New(strings.TrimSpace(ee.Stderr))
			}
			return strings.TrimSpace(out), err
		},
		Paths:  paths,
		LogErr: locateErr,
		Post: func(ctx context.Context, crew, from, to, body string) {
			status.RunMsg(ctx, status.MsgRequest{From: from, To: to, Body: body}, paths, io.Discard, status.Options{
				Dir:       cwd,
				CrewID:    func() string { return crew },
				Clock:     clock.FromEnv(),
				Sender:    senderProbes(e.proc),
				Tmux:      tmux.Exec{},
				PeerHosts: e.peerHosts,
			})
		},
		CrewID: func() string { return e.crewID(ctx, cwd, "", true) },
		PID:    os.Getpid(),
		Rand:   func() int { return rand.IntN(32768) },
	})
}

// env is everything run reads from the process, so tests can supply their own.
type env struct {
	getwd  func() (string, error)
	probes func(ctx context.Context, cwd string) roster.Probes
	proc   proc.Table  // the process table the pid reads go through
	stdin  io.Reader   // remote-exec's request
	clock  clock.Clock // the fold's clock (jq's `now`); nil Now is the wall clock
	// peerHosts is the settings loader behind every peer read; nil reads no peer.
	peerHosts func() (map[string]remote.Host, error)
	// windowCrew reads @crew_id of the caller's tmux window; nil looks nowhere,
	// so tests never read the pane they run in.
	windowCrew func(context.Context) string
}

// crewID is the caller's crew: flag, then the task doc and env, then the
// window. An invalid id is still returned so each arm keeps its own refusal.
func (e env) crewID(ctx context.Context, cwd, flag string, envFirst bool) string {
	id, _ := bus.ResolveCrewID(ctx, cwd, bus.Lookup{Flag: flag, EnvFirst: envFirst, Window: e.windowCrew})
	return id
}

// now is the env clock when one is set, else the wall clock.
func (e env) now() time.Time {
	if e.clock.Now != nil {
		return e.clock.Now()
	}
	return time.Now()
}

// nowSec is jq's `now`: the env clock when one is set, in fractional seconds.
func (e env) nowSec() float64 {
	now := e.now()
	return float64(now.Unix()) + float64(now.Nanosecond()/1000)/1e6
}

func main() {
	// The entry path crew.sh used to export for its children, derived from how
	// this process was invoked when its caller left it unset.
	entry.EnsureSelf(entry.DefaultSelfProbes(), os.Args[0])
	e := env{
		getwd:      os.Getwd,
		probes:     probes,
		proc:       proc.OS{},
		stdin:      os.Stdin,
		windowCrew: bus.WindowCrewID(os.Getenv, tmux.Exec{}),
		peerHosts: func() (map[string]remote.Host, error) {
			return remote.Load(context.Background(), remote.ConfigBin(), io.Discard)
		},
	}
	os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr, e))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer, e env) int {
	sub := ""
	if len(args) > 0 {
		sub = args[0]
	}
	if code, routed := routeHelp(sub, args, stdout, stderr); routed {
		return code
	}
	parsed, ok := parseCrew(args)
	if !ok {
		// Bare `crew` and an unknown subcommand: the grouped list on stderr, not
		// the one 2,000-character line (#812). Exit is 1 whatever it printed.
		_ = entry.RunHelp(nil, stderr, stderr)
		return exitFailure
	}
	sub, args = parsed.sub, parsed.argv

	// fleet and rate --sweep-all read every repo on the machine, so they run
	// before Locate and outside any repo, and their refusals print before it too.
	switch sub {
	case "hosts":
		// The far probe runs from $HOME and reads no bus.
		if parsed.refusal != nil {
			return refuse(stderr, parsed.refusal)
		}
		return runHosts(ctx, parsed, stdout, stderr)
	case "fleet":
		if parsed.refusal != nil {
			return refuse(stderr, parsed.refusal)
		}
		return runFleet(ctx, parsed, stdout, stderr, e)
	case "rate":
		// --sweep-all resolves the repos it discovers and reads neither paths nor
		// cwd; the sweep and --report fall through to the Locate below, which is
		// the outside-a-repo refusal the bash preamble kept for them.
		if parsed.typed.Rate.SweepAll || (parsed.refusal != nil && slices.ContainsFunc(parsed.argv, isSweepAll)) {
			if parsed.refusal != nil {
				return refuse(stderr, parsed.refusal)
			}
			return rate.Run(rateRequest(parsed.typed.Rate), bus.Paths{}, "", stdout, stderr, rate.Options{})
		}
	case "crews":
		if parsed.typed.Crews.reachesBeyondRepo() || (parsed.refusal != nil && slices.ContainsFunc(parsed.argv, isCrewsScope)) {
			if parsed.refusal != nil {
				return refuse(stderr, parsed.refusal)
			}
			return runCrewsLegacyScope(ctx, parsed.typed.Crews, stdout, stderr, e)
		}
	case "class":
		// A worker is refused before anything is located or read.
		if line := classes.WorkerRefusal(os.Getenv); line != "" {
			say(stderr, "%s\n", line)
			return exitFailure
		}
	case "budget":
		// Refused before anything is located or read, like class.
		if line := budgetcap.WorkerRefusal(os.Getenv); line != "" {
			say(stderr, "%s\n", line)
			return exitFailure
		}
		// The caps are a machine-wide state file, so it runs before Locate.
		if parsed.refusal != nil {
			return refuse(stderr, parsed.refusal)
		}
		return runBudgetCap(ctx, parsed.typed.Budget.Cap, e.now(), stdout, stderr)
	case "trial":
		// Refused before anything is located or read, like class.
		if line := classes.WorkerRefusal(os.Getenv); line != "" {
			say(stderr, "crew: trial:%s\n", strings.TrimPrefix(line, "crew: class:"))
			return exitFailure
		}
	case "route":
		// Refused before anything is located or read, like class.
		if line := classes.WorkerRefusal(os.Getenv); line != "" {
			say(stderr, "crew: route:%s\n", strings.TrimPrefix(line, "crew: class:"))
			return exitFailure
		}
	case "reap":
		// --fleet reads every repo on the machine, so it runs before Locate
		// and outside any repo, like fleet and rate --sweep-all.
		if !parsed.typed.Reap.Fleet && (parsed.refusal == nil || !slices.ContainsFunc(parsed.argv, isFleet)) {
			break
		}
		if parsed.refusal != nil {
			return refuse(stderr, parsed.refusal)
		}
		c := parsed.typed.Reap
		return reap.RunFleet(ctx, reap.Request{
			Quiet: c.Quiet, DryRun: c.DryRun, NoWait: c.NoWait, JSON: c.JSON, Idle: str(c.Idle), Discard: str(c.Discard), StaleAfter: str(c.StaleAfter),
		}, stdout, stderr, reapOptions(ctx, e), reap.FleetOptions{})
	case "cleanup":
		// --fleet and --repo pick their own repos, and --list/--json are open to
		// workers anywhere, so it runs before Locate.
		if parsed.refusal != nil {
			return refuse(stderr, parsed.refusal)
		}
		c := parsed.typed.Cleanup
		cwd, _ := e.getwd()
		co := cleanupOptions(ctx, e)
		co.Style = style.Detect(os.Getenv, stdout)
		return cleanup.Run(ctx, cleanup.Request{
			Fleet: c.Fleet, List: c.List, JSON: c.JSON, PruneArchive: c.PruneArchive, Auto: c.Auto, Ask: c.Ask, DryRun: c.DryRun, Repo: str(c.Repo), OlderThan: str(c.OlderThan),
		}, cwd, stdout, stderr, co)
	case "index":
		// rebuild is machine-wide, so it runs before Locate and outside any
		// repo; add falls through to the repo-optional gate below.
		if parsed.refusal != nil {
			return refuse(stderr, parsed.refusal)
		}
		if parsed.cmd == "index rebuild" {
			return runIndexRebuild(ctx, stderr)
		}
	case "gc":
		// Machine-wide like index rebuild: it runs before Locate, outside any repo.
		if parsed.refusal != nil {
			return refuse(stderr, parsed.refusal)
		}
		return runGc(ctx, parsed.typed.Gc.DryRun, e, stdout, stderr)
	case "sup":
		// Crew resolution happens inside sup, so it runs before Locate.
		if parsed.refusal != nil {
			return refuse(stderr, parsed.refusal)
		}
		return runSup(ctx, parsed, e, stdout, stderr)
	case "overseer":
		// It picks its own bus, so it runs before Locate and outside any repo.
		if parsed.refusal != nil {
			return refuse(stderr, parsed.refusal)
		}
		c := parsed.typed.Overseer
		o := overseerOptions(e, stderr)
		switch strings.Fields(parsed.cmd)[1] {
		case "status":
			var since *int64
			if c.Status.Since != nil {
				n, _ := strconv.ParseInt(*c.Status.Since, 10, 64) // validated as digits within int64
				since = &n
			}
			return overseer.RunStatus(ctx, overseer.StatusRequest{Origin: c.Status.Origin, Since: since}, stdout, stderr, o)
		case "deliver":
			d := c.Deliver
			return overseer.RunDeliver(ctx, overseer.DeliverRequest{Origin: d.Origin, Repo: d.Repo, Crew: d.Crew, Body: d.Body}, stdout, stderr, o)
		case "trust":
			return overseer.RunTrust(ctx, c.Trust.Pane, stdout, stderr, o)
		default:
			m := c.Msg
			return overseer.RunMsg(ctx, overseer.MsgRequest{Repo: m.Repo, Crew: m.Crew, Body: m.Body, Host: str(m.Host)}, stdout, stderr, o)
		}
	}

	// completion prints a script from the grammar alone, so it runs in the build
	// sandbox, where there is no repo and no working directory to read.
	if sub == "completion" {
		return runCompletion(parsed.typed.Completion.Args, stdout, stderr)
	}

	// remote-exec is what sshd starts in the remote user's $HOME, so it runs
	// before the working directory and the repo are read: Serve changes into the
	// clone its request names and never trusts its own cwd.
	if sub == "remote-exec" {
		if parsed.refusal != nil {
			return refuse(stderr, parsed.refusal)
		}
		return remote.Serve(e.stdin, stdout, stderr, remote.DefaultServeOptions())
	}

	// occupants reads tmux and a path it is given, so it needs no repo.
	if sub == "occupants" {
		return reap.RunOccupants(ctx, parsed.typed.Occupants.Args, stdout, stderr, reap.DefaultProbes(), os.Getenv("TMUX_PANE"))
	}

	// help, id, new, engine-cmd, dash and pi-agent-dir are the arms crew.sh runs ahead of its
	// repo check: no bus, and no working directory either — a worktree reaped out
	// from under a live shell leaves bash printing a shell-init warning and
	// answering anyway, and dispatch-resume reads `engine-cmd`'s exit as a verdict.
	if sub == "id" {
		// getwd failing is bash's `git rev-parse … || true` evidence: no toplevel,
		// so the env answers.
		dir, _ := e.getwd()
		return entry.RunID(stdout, stderr, entry.IDOptions{
			CrewID: func() string { return e.crewID(ctx, dir, "", false) },
		})
	}
	switch sub {
	case "help":
		return entry.RunHelp(parsed.typed.Help.Args, stdout, stderr)
	case "new":
		return entry.RunNew(stdout, entry.NewOptions{Clock: clock.FromEnv(), PID: os.Getpid()})
	case "engine-cmd":
		return entry.RunEngineCmd(parsed.typed.EngineCmd.Args, stderr)
	case "dash":
		return entry.RunDash(args, stderr, entry.DefaultDashOptions())
	case "pi-agent-dir":
		return piagentdir.Run(stdout, stderr, piagentdir.DefaultOptions())
	case "gh-rate-limit":
		return runGHRateLimit(ctx, e.stdin, stdout, stderr)
	}

	cwd, err := e.getwd()
	if err != nil {
		say(stderr, "crew: %v\n", err)
		return exitFailure
	}

	// The git-config guard takes explicit dirs and git-baseline finds its own
	// common dir, so neither reads the bus. getwd keeps a logical $PWD that
	// names the cwd: refusals print the path the caller typed.
	switch sub {
	case "git-guard", "git-baseline":
		if parsed.refusal != nil {
			return refuse(stderr, parsed.refusal)
		}
		if sub == "git-guard" {
			return gitguard.RunGuard(guardRequest(parsed), cwd, stdout, stderr)
		}
		return gitguard.RunBaseline(parsed.typed.GitBaseline.Accept, cwd, gitguard.BaselineOptions{
			IsTTY: func() bool { return bus.IsTerminal(0) },
			In:    os.Stdin,
		}, stdout, stderr)
	}

	// role-watch refuses its own argv, and a missing bus or branch, with
	// dispatch's lines and exit codes.
	if sub == "role-watch" {
		if parsed.refusal != nil {
			return refuse(stderr, parsed.refusal)
		}
		return runRoleWatch(ctx, e, cwd, parsed.typed.RoleWatch, stderr)
	}

	// merge --repo <path> runs as if the caller stood in <path>: the bus, its
	// policy and the git Dir all resolve there, so a cross-repo dispatcher need
	// not cd. Refused before any bus lookup, so a bad path names itself.
	if sub == "merge" {
		if repo := str(parsed.typed.Merge.Repo); repo != "" {
			if git.Toplevel(ctx, git.Exec{}, repo) == "" {
				say(stderr, "crew: merge: --repo %s is not a git work tree\n", repo)
				return exitFailure
			}
			abs, aerr := filepath.Abs(repo)
			if aerr != nil {
				say(stderr, "crew: merge: --repo %s: %v\n", repo, aerr)
				return exitFailure
			}
			if cerr := os.Chdir(abs); cerr != nil {
				say(stderr, "crew: merge: --repo %s: %v\n", repo, cerr)
				return exitFailure
			}
			cwd = abs
		}
	}

	paths, err := bus.Locate(ctx, cwd)
	located := err == nil
	if err != nil {
		// register reaches its arm even with no state root, so CREW_LAYOUT=2
		// refuses in its own words.
		state := bus.StateRoot(os.Getenv)
		if !repoOptional(parsed) && !stateOnly(parsed, state) || state == "" && sub != "register" {
			say(stderr, "%s", notInRepoMessage(parsed, state))
			return exitFailure
		}
		paths = bus.StatePaths(state)
	}

	if parsed.refusal != nil {
		return refuse(stderr, parsed.refusal)
	}

	// Outside a repo these run against the crew's home repo, so gh, the window
	// scan and the fleet holds see what they see from inside it.
	var home bus.Paths
	if !located && stateOnly(parsed, paths.State) {
		var crew string
		switch sub {
		case "reply":
			crew = str(parsed.typed.Reply.Crew)
		case "merge":
			crew = str(parsed.typed.Merge.Crew)
		case "nudge":
			crew = str(parsed.typed.Nudge.Crew)
		case "where":
			crew = str(parsed.typed.Where.Crew)
		case "hold":
			crew = str(parsed.typed.Hold.Due.Crew)
		case "roster-render":
			crew = str(parsed.typed.RosterRender.Crew)
		}
		if crew != "" {
			var herr error
			home, herr = homePaths(paths.State, crew)
			// A crew with no home repo, a visiting one included, has its windows found by crew id.
			tolerated := sub == "reply" || sub == "hold" || (errors.Is(herr, errNoHomeRepo) && (sub == "nudge" || sub == "where" || sub == "roster-render"))
			if herr != nil && !tolerated {
				say(stderr, "crew: %s: %v\n", sub, herr)
				return exitFailure
			}
			switch {
			case herr != nil:
			case sub == "merge":
				if err := os.Chdir(home.Common); err != nil {
					say(stderr, "crew: merge: %v\n", err)
					return exitFailure
				}
				cwd, paths = home.Common, home
			case sub == "nudge" || sub == "hold" || sub == "where" || sub == "roster-render":
				paths = home
			}
		}
	}

	// reap prints its lines as it goes and runs the ratings sweep as a detached
	// child of this binary, so it writes straight to stdout like stream.
	if sub == "reap" || sub == "reap-autosweep" {
		o := reapOptions(ctx, e)
		if sub == "reap-autosweep" {
			return reap.RunAutosweep(paths, cwd, o)
		}
		c := parsed.typed.Reap
		return reap.Run(ctx, reap.Request{
			Quiet: c.Quiet, DryRun: c.DryRun, NoWait: c.NoWait, JSON: c.JSON, Idle: str(c.Idle), Discard: str(c.Discard), StaleAfter: str(c.StaleAfter),
		}, paths, cwd, stdout, stderr, o)
	}

	// stack cut/align read the bus and the anchored git of the repo they are
	// called in, and change the process's cwd to the trusted one first, like reap.
	if sub == "stack" {
		st := parsed.typed.Stack
		req := stack.Request{Record: st.Cut.Record, Child: st.Cut.Child, Oid: st.Cut.Oid, Top: st.Align.Top}
		return stack.Run(ctx, req, paths, cwd, stdout, stderr, stack.Options{
			Probes: stack.DefaultProbes(),
			CrewID: func(ctx context.Context, cwd string) string { return e.crewID(ctx, cwd, "", false) },
		})
	}

	// crews emits TSV, reads the log with its own torn-line tolerance, and
	// --mine never reads it at all, so it stays off the shared fold path.
	if sub == "crews" {
		out := bufio.NewWriterSize(stdout, 64<<10)
		options := crews.Options{
			Proc:  e.proc,
			Clock: clock.FromEnv(),
		}
		if parsed.typed.Crews.Legacy {
			return flush(out, stderr, crews.RunLegacy(paths, out, stderr, options))
		}
		code := crews.Run(ctx, parsed.typed.Crews.Mine, parsed.typed.Crews.Home, paths, out, stderr, options)
		return flush(out, stderr, code)
	}

	// inbox prints lines too, but it reads its own arguments (the arm's crew and
	// --since ordering) and raises the delivered marks of whatever it printed,
	// so it owns its run rather than sharing log's fold call.
	if sub == "inbox" {
		out := bufio.NewWriterSize(stdout, 64<<10)
		in := parsed.typed.Inbox
		crew, _ := readCrew(parsed)
		code := inbox.Run(inbox.Request{
			Me: in.Agent, Crew: crew, Since: str(in.Since), From: str(in.From), Undelivered: in.Undelivered,
		}, paths, out, stderr, inbox.Options{
			CrewID: func() string { return e.crewID(ctx, cwd, "", false) },
			Flush:  out.Flush,
			Hosts:  sender.NewOverseerHosts(overseerProbes(e)),
		})
		return flush(out, stderr, code)
	}

	// peek is inbox --undelivered: the delivered marks are the per-session cursor,
	// shared with await, so neither repeats what the other handed over.
	if sub == "peek" {
		out := bufio.NewWriterSize(stdout, 64<<10)
		pk := parsed.typed.Peek
		crew, _ := readCrew(parsed)
		code := inbox.Run(inbox.Request{Me: pk.Agent, Crew: crew, Undelivered: true}, paths, out, stderr, inbox.Options{
			CrewID: func() string { return e.crewID(ctx, cwd, "", false) },
			Flush:  out.Flush,
			Hosts:  sender.NewOverseerHosts(overseerProbes(e)),
		})
		return flush(out, stderr, code)
	}

	// await blocks on the bus with its own clock (`CREW_CLOCK`), and raises the
	// delivered marks of whatever it printed once that is on the wire, so it owns
	// its run like inbox does.
	if sub == "await" {
		aw := parsed.typed.Await
		out := bufio.NewWriterSize(stdout, 64<<10)
		code := await.Run(await.Request{Me: aw.Agent, From: str(aw.From), Timeout: str(aw.Timeout), Interval: str(aw.Interval)}, paths, out, stderr, await.Options{
			CrewID: func() string { return e.crewID(ctx, cwd, "", false) },
			Flush:  out.Flush,
			Hosts:  sender.NewOverseerHosts(overseerProbes(e)),
			Clock:  clock.FromEnv(),
		})
		return flush(out, stderr, code)
	}

	// ask posts the blocked question, then waits like await, so it shares await's
	// clock and flush; its rows are real-time stamped like status and msg.
	if sub == "ask" {
		a := parsed.typed.Ask
		out := bufio.NewWriterSize(stdout, 64<<10)
		crewID := func() string { return e.crewID(ctx, cwd, "", false) }
		code := ask.Run(ctx, ask.Request{Agent: a.Agent, Question: a.Question, Permission: a.Permission, Timeout: str(a.Timeout), Interval: str(a.Interval)}, paths, out, stderr, ask.Options{
			CrewID: crewID,
			Flush:  out.Flush,
			Hosts:  sender.NewOverseerHosts(overseerProbes(e)),
			Clock:  clock.FromEnv(),
			Status: status.Options{
				Dir:       cwd,
				Clock:     clock.FromEnv(),
				Sender:    senderProbes(e.proc),
				Tmux:      tmux.Exec{},
				PeerHosts: e.peerHosts,
			},
		})
		return flush(out, stderr, code)
	}

	// watch parks on the bus with its own clock and its own lock, and prints one
	// batch value rather than lines, so it owns its run like await does. Its
	// cursor file moves once that value is on the wire.
	if sub == "watch" {
		w := parsed.typed.Watch
		out := bufio.NewWriterSize(stdout, 64<<10)
		code := watch.Run(watch.Request{
			Since: w.Since, States: str(w.States), Timeout: str(w.Timeout), Interval: str(w.Interval), Crew: str(w.Crew), NoPRs: w.NoPRs,
		}, paths, out, stderr, watch.Options{
			CrewID: func() string { return e.crewID(ctx, cwd, "", false) },
			Flush:  out.Flush,
			Hosts:  sender.NewOverseerHosts(overseerProbes(e)),
			Clock:  clock.FromEnv(),
		})
		return flush(out, stderr, code)
	}

	// relay follows the bus for as long as its reader keeps the pipe open: it
	// holds no lock and writes no cursor, and ends quietly when a write fails.
	if sub == "relay" {
		r := parsed.typed.Relay
		out := bufio.NewWriterSize(stdout, 64<<10)
		// Relay flushes every line itself, and a failed flush is its exit 0.
		return watch.Relay(watch.RelayRequest{
			Since: r.Since, States: str(r.States), Interval: str(r.Interval), Heartbeat: str(r.Heartbeat), Crew: str(r.Crew),
		}, paths, out, stderr, watch.Options{
			CrewID: func() string { return e.crewID(ctx, cwd, "", false) },
			Flush:  out.Flush,
			Hosts:  sender.NewOverseerHosts(overseerProbes(e)),
			Clock:  clock.FromEnv(),
		})
	}

	// remote-run sends one command to the clone of this repo on a remote host.
	if sub == "remote-run" {
		c := parsed.typed.RemoteRun
		return remoteRun(ctx, e, remote.Call{
			Host: str(c.Host), Cwd: cwd, CrewScope: c.CrewScope, Env: c.Env, SpecFile: str(c.SpecFile), MigrateDir: str(c.MigrateDir),
			Argv: remoteArgv(c.Argv),
		}, stdout, stderr)
	}
	if sub == "dispatch-row" {
		c := parsed.typed.DispatchRow
		crew := e.crewID(ctx, cwd, str(c.Crew), false)
		return remote.DispatchRow(crewPaths(paths, crew).Log, crew, str(c.Session), stdout, stderr)
	}
	// peer-sync runs inside the clone remote-exec put it in, so the repo-located
	// paths are the clone's. The dialer quotes only stderr's first line, so
	// dispatch-config's own stderr must not come ahead of the refusal.
	if sub == "peer-sync" {
		return peer.Serve(e.stdin, stdout, stderr, peer.ServeOptions{
			Paths: paths,
			Hosts: func() (map[string]remote.Host, error) { return remote.Load(ctx, remote.ConfigBin(), io.Discard) },
		})
	}
	if sub == "peer-claims" {
		line, err := peer.Claims(peer.StoreFor(paths), parsed.typed.PeerClaims.Issue, time.Now())
		if err != nil {
			say(stderr, "crew: peer-claims: %v\n", err)
			return exitFailure
		}
		if line != "" {
			say(stdout, "%s\n", line)
		}
		return 0
	}

	if sub == "decide" {
		return status.RunDecide(ctx, parsed.typed.Decide.Text, paths, stderr, status.Options{
			Dir:       cwd,
			CrewID:    func() string { return e.crewID(ctx, cwd, "", false) },
			Clock:     clock.FromEnv(),
			Sender:    senderProbes(e.proc),
			Tmux:      tmux.Exec{},
			PeerHosts: e.peerHosts,
		})
	}
	if sub == "class" {
		ce := classEnv(ctx, e, cwd, paths)
		var code int
		if strings.Fields(parsed.cmd)[1] == "revert" {
			c := parsed.typed.Class.Revert
			code = classes.Revert(c.Engine, c.Class, ce, stderr)
		} else {
			c := parsed.typed.Class.Promote
			code = classes.Promote(c.Engine, c.Class, c.ID, ce, stderr)
		}
		routes.MarkStale(ce, stderr)
		return code
	}
	if sub == "trial" {
		return runTrial(ctx, parsed, classEnv(ctx, e, cwd, paths), paths, stdout, stderr)
	}
	if sub == "route" {
		return runRoute(ctx, parsed, classEnv(ctx, e, cwd, paths), paths, stderr)
	}
	if sub == "migrate" {
		return runMigrate(ctx, parsed, e, paths, cwd, stdout, stderr)
	}
	if sub == "decisions" {
		c := parsed.typed.Decisions
		now := e.now()
		since := now.Add(-decisionsWindow).UnixMilli()
		if c.All {
			since = 0
		} else if c.Since != nil {
			since, _ = parseSince(c.Since, now)
		}
		return printDecisions(paths, since, c.All, c.JSON, stdout, stderr)
	}

	// spec-lint reads a spec file and the repo's origin refs, never the bus.
	if sub == "spec-lint" {
		c := parsed.typed.SpecLint
		issues := make([]string, len(c.Issue))
		for i, n := range c.Issue {
			issues[i], _ = speclint.ParseIssue(n)
		}
		return speclint.Run(ctx, speclint.Request{File: c.File, Issues: issues, NoHostChecks: c.NoHostChecks, JSON: c.JSON, Tier: c.Tier}, cwd, stdout, stderr, speclint.DefaultOptions())
	}

	// recall asks deja and priors about a task title for dispatch, never the bus.
	if sub == "recall" {
		c := parsed.typed.Recall
		root := ""
		if filepath.Base(paths.Common) == ".git" {
			root = filepath.Dir(paths.Common)
		}
		return recall.Run(ctx, recall.Request{Repo: c.Repo, Title: c.Title, Root: root}, stdout, stderr, recall.Options{})
	}

	// repo-map reads a worktree, never the bus.
	if sub == "repo-map" {
		return repomap.Run(repomap.Request{
			Root: parsed.typed.RepoMap.Root, Budget: parsed.typed.RepoMap.Budget, Seeds: parsed.typed.RepoMap.Seed,
			Spec: parsed.typed.RepoMap.Spec, CacheDir: parsed.typed.RepoMap.CacheDir, Out: parsed.typed.RepoMap.Out,
		}, cwd, stdout, stderr)
	}

	// triage reads one issue and asks the local Clef; it never touches the bus.
	if sub == "triage" {
		c := parsed.typed.Triage.Small
		return clef.Run(ctx, clef.Request{Issue: c.Issue, Repo: c.Repo}, stdout, stderr, clef.Options{GH: gh.Exec{}, Settings: readClefSettings(ctx)})
	}

	if sub == "verify" {
		d := verifyDefaultTimeout
		if t := parsed.typed.Verify.Timeout; t != "" {
			d, _ = time.ParseDuration(t)
		}
		ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
		defer stop()
		return verify.Run(ctx, verify.Request{Timeout: d}, verify.Options{
			Dir:    cwd,
			CrewID: func() string { return e.crewID(ctx, cwd, "", false) },
			Paths:  paths,
			Clock:  clock.FromEnv(),
		}, stdout, stderr)
	}

	// stream runs for as long as the lane lives and prints one protocol line at
	// a time, so it writes straight to stdout: a buffered line would wait for a
	// batch that may never come. It re-enters the crew script for its children,
	// which is why it takes the environment's CREW_SELF through Options.
	if sub == "stream" {
		return stream.Run(streamRequest(parsed.typed.Stream.streamFlags, parsed.typed.Stream.ReapEvery), paths, stdout, stderr, stream.Options{
			CrewID: func() string { return e.crewID(ctx, cwd, "", false) },
			Clock:  clock.FromEnv(),
			Proc:   e.proc,
		})
	}

	// roster-render is the per-crew diagram daemon. It replaces the process for a
	// newer installed build, so it takes the environment's CREW_SELF as its own
	// identity the way stream takes it for its children.
	if sub == "roster-render" {
		rr := parsed.typed.RosterRender
		req := rosterrender.Request{
			Crew: str(rr.Crew), Pane: str(rr.Pane), Interval: str(rr.Interval), Quiet: str(rr.Quiet), Legend: str(rr.Legend),
			Orientation: str(rr.Orientation),
			NoOpen:      rr.NoOpen, Once: rr.Once, Detach: rr.Detach, CardsOnly: rr.CardsOnly,
			Map: rr.Map, Px: str(rr.Px), Select: str(rr.Select), SelectRepo: str(rr.SelectRepo), Out: str(rr.Out),
			Zoom: str(rr.Zoom), Center: str(rr.Center), Frames: str(rr.Frames),
		}
		var ghc gh.Client
		if !rr.Map && gh.Installed(ctx, gh.Exec{}) {
			ghc = gh.Exec{}
		}
		return rosterrender.Run(ctx, req, paths, rosterrender.Options{
			Probes:    rosterrender.Default(),
			Proc:      e.proc,
			Git:       git.Exec{},
			Clock:     clock.FromEnv(),
			Stdout:    stdout,
			Stderr:    stderr,
			RosterDir: os.Getenv("CREW_ROSTER_DIR"),
			Self:      os.Getenv("CREW_SELF"),
			StartPath: os.Getenv("CREW_RR_START_PATH"),
			Path:      os.Getenv("PATH"),
			PID:       os.Getpid(),
			Discover: func(w io.Writer) []repos.Repo {
				return repos.Discover(repos.Options{Getenv: os.Getenv, Stderr: w, Prefix: "crew: roster-render"})
			},
			Gh:         ghc,
			Forged:     gh.ForgedInstalled(),
			BudgetFile: budgetFile(),
			Budget: func(ctx context.Context) (int, error) {
				ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
				defer cancel()
				return fleet.ResolveBudget(ctx, fleet.ConfigBin(), io.Discard)
			},
		})
	}

	// hold reads its own action and flags, prints either TSV or one JSON value,
	// and appends to the bus itself, so it owns its run like inbox does.
	if sub == "hold" {
		return hold.Run(ctx, holdRequest(parsed), paths, stdout, stderr, hold.Options{
			CrewID: func() string { return e.crewID(ctx, cwd, "", false) },
			Clock:  clock.FromEnv(),
			Sender: senderProbes(e.proc),
			FleetDue: func(ctx context.Context, common, crew string, record bool) (hold.FleetVerdict, error) {
				return fleet.Due(ctx, common, crew, record, fleetQueueOptions(e, stderr))
			},
			FleetBudget: func(ctx context.Context) (int, error) {
				return fleet.ResolveBudget(ctx, fleet.ConfigBin(), stderr)
			},
			EnrollRepo: func(common string) error {
				return repos.Register(repos.RegistryPath(os.Getenv), common)
			},
		})
	}

	// queue reads its own action and flags and appends to the bus itself, as hold does.
	if sub == "queue" {
		return queue.Run(ctx, queueRequest(parsed), paths, stdout, stderr, queue.Options{
			CrewID: func() string { return e.crewID(ctx, cwd, "", false) },
			Clock:  clock.FromEnv(),
			Sender: senderProbes(e.proc),
		})
	}

	if sub == "policy" {
		o := policy.DefaultOptions()
		o.Sender = senderProbes(e.proc)
		o.Defaults = func() ([]string, error) { return readPolicyDefaults(ctx) }
		if located && parsed.cmd == "policy list" && parsed.typed.Policy.List.CrewFlag != nil {
			say(stderr, "crew: policy list: --crew is for use outside a repo\n")
			return exitFailure
		}
		if crew, _ := outsideCrew(parsed); !located && parsed.cmd == "policy list" {
			return runPolicyListOutside(ctx, policyRequest(parsed), paths.State, crew, o, stdout, stderr)
		}
		return policy.Run(ctx, policyRequest(parsed), paths.Common, stdout, stderr, o)
	}

	// notes is the super agent's durable per-crew standing notes: it reads and
	// writes one file in the crew's store dir, so it owns its run like policy.
	if sub == "notes" {
		return notes.Run(notesRequest(parsed), paths, stdout, stderr, notes.Options{
			CrewID: func() string { return e.crewID(ctx, cwd, "", false) },
			Getenv: os.Getenv,
			Stdin:  os.Stdin,
		})
	}

	// soak reads every crew's log on this host, so it owns its run like crews
	// does and works outside a repo.
	if sub == "soak" {
		c := parsed.typed.Soak
		return soak.Run(soak.Request{Since: c.Since, Crews: c.Crew, Engines: c.Engine, SeamsOn: c.SeamsOn, JSON: c.JSON}, paths, stdout, stderr, soak.Options{})
	}

	// retro folds the whole bus with no crew filter, and prints the TSV rows, the
	// padded report or one JSON object, so it owns its run like hold does. --draft
	// is the one crew-filtered shape, and it reads its codenames off the roster's
	// own rows.
	if sub == "retro" {
		c := parsed.typed.Retro
		crew := str(c.Crew)
		if id, reads := outsideCrew(parsed); !located && reads {
			crew = id
		}
		return retro.Run(retro.Request{Report: c.Report, JSON: c.JSON, Draft: c.Draft, All: c.All, Crew: crew, Sweep: c.Sweep, Apply: c.Apply}, paths, stdout, stderr, retro.Options{
			Ctx:    ctx,
			GH:     gh.Exec{},
			Clock:  clock.FromEnv(),
			Guard:  retro.ExecGuard(ctx, bashBin, cmp.Or(os.Getenv("PUBLIC_LEAK_GUARD"), publicLeakGuard), cwd, os.Getenv),
			CrewID: func() string { return e.crewID(ctx, cwd, "", false) },
			Roster: func(docs []any, crew string) []map[string]any {
				rows, err := roster.Fold(ctx, docs, crew, e.nowSec(), e.probes(ctx, cwd))
				if err != nil {
					// The draft still prints, but the names lose the roster's suffix.
					say(stderr, "crew: retro: roster: %v\n", err)
					return nil
				}
				return rows
			},
		})
	}

	// rate's two repo-keyed modes: the sweep of this repo, and the store rollup.
	if sub == "rate" {
		req := rateRequest(parsed.typed.Rate)
		if id, reads := outsideCrew(parsed); !located && reads {
			req.Crew = id
		}
		// A layout-1 crew is its repo's: the located scope is its report.
		if _, report := readCrew(parsed); report && req.Crew != "" {
			if bc, err := paths.Crew(req.Crew); err == nil && bc.Layout == 1 {
				req.Crew = ""
			}
		}
		return rate.Run(req, paths, cwd, stdout, stderr, rate.Options{
			CrewRepos:  func(crew string) ([]string, error) { return crewRepos(paths.State, crew) },
			Style:      style.Detect(os.Getenv, stdout),
			ClassCheck: func(rows []any, w io.Writer) { ratingsCheck(rows, classEnv(ctx, e, cwd, paths), w) },
			ClassReport: func(rows []any) []string {
				return classes.ReportLines(rows, classEnv(ctx, e, cwd, paths))
			},
			TrialReport: func(rows []any) []string {
				return routes.ReportLines(rows, classEnv(ctx, e, cwd, paths))
			},
			RouteReport: func([]any) []string {
				return routes.RouteReportLines(classEnv(ctx, e, cwd, paths))
			},
		})
	}

	// reply resolves its target against the bus, then appends one row itself, so
	// it owns its run like hold does — and it prints nothing on success.
	if sub == "reply" {
		c := parsed.typed.Reply
		crewID := func() string { return e.crewID(ctx, cwd, "", false) }
		return reply.Run(ctx, reply.Request{Crew: str(c.Crew), To: c.To, Body: c.Body, NoNudge: c.NoNudge}, paths, stderr, reply.Options{
			CrewID: crewID,
			Clock:  clock.FromEnv(),
			Proc:   e.proc,
			Sender: senderProbes(e.proc),
			Remote: func(host, crew string, argv []string, crewScope bool) int {
				if crewScope {
					return remoteCrew(ctx, e, paths.State, cwd, "reply", crew)(host, argv, stdout, stderr)
				}
				return remoteAs(ctx, e, cmp.Or(home.Common, cwd), crew)(host, argv, stdout, stderr)
			},
			Nudge: reply.DetachedNudge(),
		})
	}

	// nudge resolves its own target, runs its own frame checks and posts its own rows,
	// its unread scan in process through internal/unread (docs/crew-go-port.md).
	if sub == "nudge" {
		n := parsed.typed.Nudge
		req, _ := nudge.NewRequest(str(n.Crew), n.Target, n.Wait)
		crewID := sync.OnceValue(func() string { return e.crewID(ctx, cwd, str(n.Crew), false) })
		o := nudge.Default(paths, stderr, os.Getpid(), crewID)
		o.Sender = senderProbes(e.proc)
		o.Remote = func(host string, argv []string, crewScope bool) int {
			crew := cmp.Or(req.Crew, crewID())
			if crewScope {
				return remoteCrew(ctx, e, paths.State, cwd, "nudge", crew)(host, argv, stdout, stderr)
			}
			return remoteAs(ctx, e, cwd, crew)(host, argv, stdout, stderr)
		}
		return nudge.Run(ctx, req, paths, stdout, stderr, o)
	}

	// The two target readers own their run the way hold does: neither is a fold
	// over every event.
	if sub == "resolve-target" {
		return resolve.Run(resolve.Request{Crew: str(parsed.typed.Resolve.Crew), Target: parsed.typed.Resolve.Target}, paths, stdout, stderr)
	}
	// pr-watch runs the standalone pr-watch binary as a child and posts the event it
	// printed, so it owns its run the way watch does rather than folding the bus.
	if sub == "pr-watch" {
		c := parsed.typed.PRWatch
		return prwatch.Run(ctx, prwatch.Request{PR: c.PR, Repo: c.Repo, Timeout: c.Timeout, Interval: c.Interval}, paths, stdout, stderr, prwatch.Options{
			CrewID: func() string { return e.crewID(ctx, cwd, "", false) },
			Clock:  clock.FromEnv(),
		})
	}
	if sub == "base" {
		return runBase(ctx, parsed.typed.Base, cwd, stdout, stderr)
	}
	if sub == "ci" {
		return runCIWait(ctx, parsed.typed.CI.Wait, cwd, stdout, stderr)
	}
	if sub == "followups" {
		c := parsed.typed.Followups
		return followups.Run(ctx, followups.Request{PR: c.PR, Entries: str(c.Entries), Apply: c.Apply, Draft: c.Draft, Crew: str(c.Crew), Tracker: str(c.Tracker)}, paths, stdout, stderr, followups.Options{GH: gh.Exec{}, Clock: clock.FromEnv()})
	}
	if sub == "merge" {
		c := parsed.typed.Merge
		return merge.Run(ctx, merge.Request{PR: c.PR, DryRun: c.DryRun, AllowNoCI: c.AllowNoCI, NoLedger: c.NoLedger, NoWait: c.NoWait, Crew: str(c.Crew), Policy: str(c.Policy), WaiveChecks: c.WaiveCheck}, paths, stdout, stderr, merge.Options{
			GH: gh.Exec{}, Git: git.Exec{}, Dir: cwd,
			CrewID:    func() string { return e.crewID(ctx, cwd, "", false) },
			Reply:     reply.Options{Clock: clock.FromEnv(), Proc: e.proc, Sender: senderProbes(e.proc)},
			Mergeable: merge.MergeableWait{Every: 5 * time.Second, Bound: 60 * time.Second, After: time.After},
			Policy: func(name string) (policy.Grant, error) {
				o := policy.DefaultOptions()
				o.Sender = senderProbes(e.proc)
				o.Defaults = func() ([]string, error) { return readPolicyDefaults(ctx) }
				g, warnings, err := policy.ResolveMerge(paths.Common, name, o)
				for _, w := range warnings {
					_, _ = fmt.Fprintf(stderr, "crew: policy: %s\n", w)
				}
				return g, err
			},
		})
	}
	if sub == "where" {
		w := parsed.typed.Where
		if w.Log || w.Dir || w.JSON || w.Home {
			// No window lookup: these modes never read tmux.
			return where.RunPath(where.PathRequest{Crew: str(w.Crew), Log: w.Log, JSON: w.JSON, Home: w.Home}, paths, stdout, stderr, func() string {
				id, _ := bus.ResolveCrewID(ctx, cwd, bus.Lookup{})
				return id
			})
		}
		crewID := func() string { return e.crewID(ctx, cwd, "", false) }
		return where.Run(ctx, where.Request{Crew: str(w.Crew), Target: w.Target}, paths, stdout, stderr, where.Options{
			CrewID: crewID,
			Tmux:   tmux.Exec{},
			Remote: func(host, crew string, argv []string, out io.Writer, crewScope bool) int {
				if crewScope {
					return remoteCrew(ctx, e, paths.State, cwd, "where", crew)(host, argv, out, stderr)
				}
				return remoteAs(ctx, e, cwd, crew)(host, argv, out, stderr)
			},
		})
	}
	// identity answers the codename a branch works under.
	if sub == "identity" {
		id := parsed.typed.Identity
		crew := id.Crew
		if id.CrewFlag != nil {
			crew = *id.CrewFlag
		}
		return identity.Run(ctx, identity.Request{Branch: id.Branch, Crew: crew, Hash: str(id.Hash), Occupied: id.Occupied}, paths, stdout, stderr, identity.Options{
			CrewID: func() string { return e.crewID(ctx, cwd, "", false) },
			Tmux:   tmux.Exec{},
			Getenv: os.Getenv,
		})
	}

	// adopt records the caller's own identity in pidfile.log: `$$`, `$PPID` and
	// `$PWD`, which crew.sh's exec leaves ours.
	if sub == "adopt" {
		c := parsed.typed.Adopt
		return adopt.Run(ctx, adopt.Request{ID: c.ID, PID: c.PID, Force: c.Force, Reattach: c.Reattach}, paths, stdout, stderr, adopt.Options{
			Proc:  e.proc,
			Clock: clock.FromEnv(),
			PID:   os.Getpid(),
			PPID:  os.Getppid(),
			Pwd:   cwd,
		})
	}

	// status and msg append one row each as the caller; the stamp is real time,
	// never CREW_CLOCK, as jq's `now` was.
	if sub == "status" || sub == "msg" || sub == "flag" {
		// msg's words are data: the first three are from, to and body, the rest ignored.
		words := parsed.typed.Msg.Args
		word := func(i int) string {
			if i < len(words) {
				return words[i]
			}
			return ""
		}
		o := status.Options{
			Dir:       cwd,
			CrewID:    func() string { return e.crewID(ctx, cwd, "", false) },
			Clock:     clock.FromEnv(),
			Sender:    senderProbes(e.proc),
			Tmux:      tmux.Exec{},
			PeerHosts: e.peerHosts,
		}
		if sub == "status" {
			c := parsed.typed.Status
			return status.RunStatus(ctx, status.StatusRequest{From: c.From, State: c.State, Detail: c.Detail, PR: c.PR, Restamp: c.Restamp, ToHost: c.ToHost}, paths, stderr, o)
		}
		if sub == "flag" {
			c := parsed.typed.Flag
			return status.RunFlag(ctx, status.FlagRequest{From: c.From, Kind: c.Kind, Detail: c.Detail}, paths, stderr, o)
		}
		return status.RunMsg(ctx, status.MsgRequest{From: word(0), To: word(1), Body: word(2)}, paths, stderr, o)
	}

	if sub == "init" {
		return register.Init(parsed.typed.Init.ID, paths, stdout, stderr, register.Options{
			CrewID:   func() string { return e.crewID(ctx, cwd, "", false) },
			Clock:    clock.FromEnv(),
			Hostname: os.Hostname,
			Slug:     func(common string) string { return remote.CloneSlug(ctx, common) },
		})
	}

	// register and deregister record the caller's own identity like adopt does.
	if sub == "register" || sub == "deregister" {
		o := register.Options{
			CrewID:   func() string { return e.crewID(ctx, cwd, "", false) },
			Proc:     e.proc,
			Clock:    clock.FromEnv(),
			PID:      os.Getpid(),
			PPID:     os.Getppid(),
			Pwd:      cwd,
			Getenv:   os.Getenv,
			Hostname: os.Hostname,
			Slug:     func(common string) string { return remote.CloneSlug(ctx, common) },
		}
		if v := parsed.typed.Register.Visiting; sub == "register" && v != nil {
			o.CrewID = func() string { return e.crewID(ctx, cwd, "", true) }
			return register.RunVisiting(*v, paths, stderr, o)
		}
		return register.Run(sub, parsed.typed.Register.PID, paths, stderr, o)
	}

	if sub == "index" {
		return runIndexAdd(ctx, *parsed.typed.Index.Add.Crew, paths, stderr)
	}

	// stall-watch is a long-lived watch with its own flags: it reads the bus and
	// the pane itself, and SIGTERM/SIGINT end it through ctx so the budget
	// refresh lock is released.
	if sub == "stall-watch" {
		ctx, stop := stall.NotifySignals(ctx)
		defer stop()
		return stall.Run(ctx, stallRequest(parsed), paths, stderr, stall.Options{
			// Anchor, don't discover: dispatch hands a watchdog its crew in the
			// env, and its cwd is a worktree whose WORKER_TASK.md the watched
			// worker can rewrite.
			CrewID: func() string { return e.crewID(ctx, cwd, "", true) },
			Clock:  clock.FromEnv(),
			Sender: senderProbes(e.proc),
			NewProbes: func(pane string) probe.Probes {
				return probe.Default(probe.Env{
					Getenv: os.Getenv, Pane: pane, Dir: paths.Common, Stderr: stderr,
					Bash:           bashBin,
					BudgetLib:      cmp.Or(os.Getenv("BUDGET_GATE_LIB"), budgetGateLib),
					LocalModelsLib: cmp.Or(os.Getenv("LOCAL_MODELS_LIB"), localModelsLib),
				})
			},
			Release: func(ctx context.Context, branch, session, state string, tsMS, grace int64) (int, error) {
				return reap.ReleaseWindows(ctx, reap.Deps{
					Paths: paths,
					Say:   func(string) {}, Note: func(string) {},
					P: reap.DefaultProbes(),
				}, branch, session, state, tsMS, grace, false)
			},
			BudgetFile: budgetFile(),
			PID:        os.Getpid(),
		})
	}

	// log and report print lines rather than one JSON value, and each reads the
	// bus with its arm's tolerance (log keeps jq -c's torn-tail prefix, report
	// has none), so they own their read too.
	if sub == "log" || sub == "report" {
		crew, _ := readCrew(parsed)
		if sub == "report" {
			crew = parsed.typed.Report.Crew
		}
		if crew == "" {
			crew = e.crewID(ctx, cwd, "", false)
		}
		out := bufio.NewWriterSize(stdout, 64<<10)
		var code int
		if sub == "log" {
			code = log.Run(crew, crewPaths(paths, crew), out, stderr)
		} else {
			code = report.Run(crew, crewPaths(paths, crew), out, stderr, report.Options{
				Clock: clock.FromEnv(),
			})
		}
		return flush(out, stderr, code)
	}

	var (
		branch, crew string
		pretty       bool
	)
	if sub == "sessions" {
		branch, crew = parsed.typed.Sessions.Branch, str(parsed.typed.Sessions.Crew)
	} else {
		pretty = true
		named, _ := readCrew(parsed)
		crew = e.crewID(ctx, cwd, named, false)
	}

	out := bufio.NewWriterSize(stdout, 64<<10)
	logPath := crewPaths(paths, crew).Log
	events, err := bus.ReadEvents(logPath)
	if errors.Is(err, bus.ErrNoLog) {
		if sub == "sessions" {
			say(out, "[]\n")
		}
		return flush(out, stderr, 0)
	}

	var rosterRows []map[string]any
	v, code := fold(sub, events, err, logPath, stderr, func(docs []any) (any, error) {
		nowSec := e.nowSec()
		if sub == "sessions" {
			return sessions.Fold(docs, branch, crew, nowSec)
		}
		p := e.probes(ctx, cwd)
		if !located && sub == "roster" {
			p.Worktrees = homeWorktrees(ctx, paths.State, crew)
		}
		p.Live = parsed.typed.Roster.Live
		var err error
		rosterRows, err = roster.Fold(ctx, docs, crew, nowSec, p)
		return rosterRows, err
	})
	if code == exitOpen && sub == "sessions" {
		// jq slurps zero inputs when it cannot open the file, so the program
		// runs on [] and prints its result before exiting 2.
		v = []any{}
	} else if code != 0 {
		return code
	}

	// --live is the form a dispatcher routes to this host: it answers for this
	// host alone, so hosts never ask each other.
	if sub == "roster" && !parsed.typed.Roster.Live {
		merged := roster.MergeRemote(ctx, rosterRows, events, crew, func(ctx context.Context, host string, argv []string, so, se io.Writer) int {
			if !located {
				return remoteCrew(ctx, e, paths.State, cwd, "roster", crew)(host, argv, so, se)
			}
			return remoteAs(ctx, e, cwd, crew)(host, argv, so, se)
		})
		v = merged
	}
	if sub == "roster" && parsed.typed.Roster.Peers && !located {
		say(stderr, "crew: roster: --peers needs a repo; peer rows skipped\n")
	} else if sub == "roster" && parsed.typed.Roster.Peers {
		peerRows, err := peer.RosterRows(peer.StoreFor(paths), e.peerHosts, e.now())
		if err != nil {
			say(stderr, "crew: roster: peer settings: %v\n", err)
		}
		peerRows, dropped := peer.DropLocal(peerRows, events)
		if dropped > 0 {
			say(stderr, "crew: roster: %d peer rows dropped (a local crew id or branch)\n", dropped)
		}
		v = append(v.([]map[string]any), peerRows...) // after the merge, so a host never relays its peers
	}

	if sub == "roster" || sub == "sessions" {
		v = invisible.Value(v)
	}
	if err := jsonval.Encode(out, v, pretty); err != nil {
		say(stderr, "crew: %v\n", err)
		return exitFailure
	}
	if sub == "sessions" && code == 0 {
		say(out, "\n") // the arm's `printf '\n'` after jq -c
	}
	return flush(out, stderr, code)
}

// crewPaths is paths with the log of crew, where crew names a valid one; an
// empty or invalid crew only filters the repo log, as it always has.
func crewPaths(paths bus.Paths, crew string) bus.Paths {
	if c, err := paths.Crew(crew); err == nil {
		paths.Log = c.Log
	}
	return paths
}

// remoteAs runs a command on a remote host in this checkout's clone, as crew.
func remoteAs(ctx context.Context, e env, cwd, crew string) func(host string, argv []string, stdout, stderr io.Writer) int {
	return func(host string, argv []string, stdout, stderr io.Writer) int {
		return remoteRun(ctx, e, remote.Call{Host: host, Cwd: cwd, Env: []string{"CREW_ID=" + crew}, Argv: argv}, stdout, stderr)
	}
}

// remoteCrew runs a command on a remote host in crew scope, outside any clone,
// as crew. The host admits it only for a crew visiting from this host, which it
// knows by the home_host this crew's meta records, so a crew without one sends
// nothing.
func remoteCrew(ctx context.Context, e env, state, cwd, verb, crew string) func(host string, argv []string, stdout, stderr io.Writer) int {
	return func(host string, argv []string, stdout, stderr io.Writer) int {
		m, err := bus.ReadMeta(state, crew)
		if err != nil || m.HomeHost == "" {
			say(stderr, "crew: %s: crew %s has no readable home_host in its meta.json\n", verb, crew)
			return exitFailure
		}
		vars := []string{"CREW_ID=" + crew, "DISPATCH_ORIGIN_HOST=" + m.HomeHost}
		return remoteRun(ctx, e, remote.Call{Host: host, Cwd: cwd, CrewScope: true, Env: vars, Argv: argv}, stdout, stderr)
	}
}

// remoteRun is every call to a remote host. The remote takes the request as the
// dispatcher's, since ssh carries neither this env nor this pane, so the sender
// check runs here for every argv, read or write, as the crew the call names.
func remoteRun(ctx context.Context, e env, c remote.Call, stdout, stderr io.Writer) int {
	crew := e.crewID(ctx, c.Cwd, "", false)
	for _, kv := range c.Env {
		if v, ok := strings.CutPrefix(kv, "CREW_ID="); ok {
			crew = v
		}
	}
	if reason := sender.Check(ctx, "dispatcher:"+crew, crew, senderProbes(e.proc)); reason != "" {
		say(stderr, "crew: remote-run: %s\n", reason)
		return exitRemoteUsage
	}
	return remote.Run(ctx, c, stdout, stderr)
}

// remoteArgv is remote-run's command: the words after the flags, without the
// `--` that ended them.
func remoteArgv(words []string) []string {
	if len(words) > 0 && words[0] == "--" {
		return words[1:]
	}
	return words
}

// streamRequest is the typed stream call; an absent flag is "", the default.
func streamRequest(f streamFlags, reapEvery *string) stream.Request {
	return stream.Request{
		Crew: str(f.Crew), States: str(f.States), Park: str(f.Park), Heartbeat: str(f.Heartbeat),
		Coalesce: str(f.Coalesce), Retry: str(f.Retry), Interval: str(f.Interval), ReapEvery: str(reapEvery),
		Force: f.Force, Status: f.Status,
	}
}

func runFleet(ctx context.Context, p crewArgs, stdout, stderr io.Writer, e env) int {
	// The lane prints one protocol line at a time for as long as it lives, so it
	// writes straight to stdout like stream.
	if strings.HasPrefix(p.cmd, "fleet stream") {
		s := p.typed.Fleet.Stream
		req := stream.FleetRequest{Request: streamRequest(s.streamFlags, nil), Rediscover: str(s.Rediscover), Overseer: s.Overseer, Daemon: s.Daemon, Follow: s.Follow}
		return stream.RunFleet(req, stdout, stderr, stream.FleetOptions{
			Options: stream.Options{Clock: clock.FromEnv(), Proc: e.proc},
			Git:     git.Exec{},
			Host:    peer.SelfName,
			// The overseer lane's status is offline: no gh, no remote-worker probes;
			// it federates with partner hosts.
			CollectStatus: func(ctx context.Context, stderr io.Writer, hostSince func(host string) (int64, bool)) fleet.StatusDoc {
				return fleet.CollectStatus(ctx, fleet.StatusRequest{}, stderr, overseerStatusOptions(e, stderr, hostSince))
			},
		})
	}
	if strings.HasPrefix(p.cmd, "fleet watch") {
		w := p.typed.Fleet.Watch
		out := bufio.NewWriterSize(stdout, 64<<10)
		code := stream.RunFleetWatch(stream.FleetWatchRequest{Crew: str(w.Crew), States: str(w.States), Timeout: str(w.Timeout)}, out, stderr, stream.FleetWatchOptions{
			Watch: watch.Options{
				Flush: out.Flush,
				Hosts: sender.NewOverseerHosts(overseerProbes(e)),
				Clock: clock.FromEnv(),
			},
			Proc: e.proc,
			Git:  git.Exec{},
		})
		return flush(out, stderr, code)
	}
	if strings.HasPrefix(p.cmd, "fleet load") {
		return runFleetLoad(ctx, p.typed.Fleet.Load, stdout, stderr)
	}
	if strings.HasPrefix(p.cmd, "fleet queue") {
		q := p.typed.Fleet.Queue
		req := fleet.QueueRequest{JSON: q.JSON, Hold: str(q.Hold), Crew: str(q.Crew), Own: q.Own}
		if q.Admit != nil {
			req.Admit = *q.Admit
		}
		return fleet.Queue(ctx, req, stdout, stderr, fleetQueueOptions(e, stderr))
	}
	if strings.HasPrefix(p.cmd, "fleet prio") {
		pr := p.typed.Fleet.Prio
		return fleet.Prio(ctx, fleet.PrioRequest{Repo: pr.Repo, N: pr.N}, stdout, stderr, fleetQueueOptions(e, stderr))
	}
	o := fleet.Options{
		Tmux:      tmux.Exec{},
		Git:       git.Exec{},
		Clock:     clock.FromEnv(),
		PeerHosts: e.peerHosts,
		Remote:    fleetRemote(e),
	}
	if strings.HasPrefix(p.cmd, "fleet status") {
		s := p.typed.Fleet.Status
		req := fleet.StatusRequest{JSON: s.JSON, GH: s.GH}
		if s.MaxAge == nil || *s.MaxAge == 0 {
			return runFleetStatus(ctx, req, o, e, stdout, stderr)
		}
		scan := func(out, errw io.Writer) int { return runFleetStatus(ctx, req, o, e, out, errw) }
		return fleet.CachedStatus(ctx, req, time.Duration(*s.MaxAge)*time.Second, stdout, stderr, statusCacheOptions(), scan)
	}
	c := p.typed.Fleet.Table
	return fleet.Run(ctx, fleet.Request{All: c.All, JSON: c.JSON, Crew: str(c.Crew)}, stdout, stderr, o)
}

// fleetRemote asks a repo's remote workers for themselves, as `crew roster`
// does: through remote-run, which runs the sender check, from the checkout of
// the repo whose bus is being read.
func fleetRemote(e env) func(dir, crew string) roster.Capture {
	return func(dir, crew string) roster.Capture {
		return func(ctx context.Context, host string, argv []string, stdout, stderr io.Writer) int {
			return remoteAs(ctx, e, dir, crew)(host, argv, stdout, stderr)
		}
	}
}

func fleetQueueOptions(e env, stderr io.Writer) fleet.QueueOptions {
	return fleet.QueueOptions{
		LoadOptions: fleet.LoadOptions{
			Getenv:     os.Getenv,
			Tmux:       tmux.Exec{},
			Git:        git.Exec{},
			Clock:      clock.FromEnv(),
			BudgetFile: budgetFile(),
			Stderr:     stderr,
		},
		Proc:     e.proc,
		Settings: fleetSettings(stderr),
		Sender:   senderProbes(e.proc),
	}
}

func localModels(stderr io.Writer) func(context.Context) (map[string]int, error) {
	return func(ctx context.Context) (map[string]int, error) {
		return fleet.ResolveLocalModels(ctx, fleet.ConfigBin(), stderr)
	}
}

func fleetSettings(stderr io.Writer) func(context.Context) (fleet.QueueSettings, error) {
	return func(ctx context.Context) (fleet.QueueSettings, error) {
		return fleet.ResolveQueueSettings(ctx, fleet.ConfigBin(), stderr)
	}
}

// statusCacheOptions is the shared cache under $XDG_CACHE_HOME/crew, else
// ~/.cache/crew; with neither set there is no cache home and no caching.
func statusCacheOptions() fleet.CacheOptions {
	base := os.Getenv("XDG_CACHE_HOME")
	if base == "" {
		home := os.Getenv("HOME")
		if home == "" {
			return fleet.CacheOptions{}
		}
		base = filepath.Join(home, ".cache")
	}
	return fleet.CacheOptions{Dir: filepath.Join(base, "crew"), User: strconv.Itoa(os.Getuid()), Variant: fleet.ScanVariant(os.Environ())}
}

func runFleetStatus(ctx context.Context, req fleet.StatusRequest, o fleet.Options, e env, stdout, stderr io.Writer) int {
	so := statusOptions(o, e, stderr)
	so.Gh = gh.Exec{}
	return fleet.Status(ctx, req, stdout, stderr, so)
}

// statusOptions is the production fleet.StatusOptions, without a gh client:
// --gh asks for one.
func statusOptions(o fleet.Options, e env, stderr io.Writer) fleet.StatusOptions {
	so := fleet.StatusOptions{
		Options:    o,
		Proc:       e.proc,
		Host:       peer.SelfName,
		BudgetFile: budgetFile(),
		Budget: func(ctx context.Context) (int, error) {
			return fleet.ResolveBudget(ctx, fleet.ConfigBin(), stderr)
		},
		LocalModels:   localModels(stderr),
		Settings:      fleetSettings(stderr),
		Sender:        overseerProbes(e),
		Federate:      remote.RunHost,
		OverseerProbe: overseerProbe(e, remote.Run),
	}
	so.Getenv = os.Getenv
	return so
}

// overseerStatusOptions is the lane's status read: the production options with
// no remote-worker probe, and its per-host floor the live lane's hostSince
// hook.
func overseerStatusOptions(e env, stderr io.Writer, hostSince func(host string) (int64, bool)) fleet.StatusOptions {
	o := fleet.Options{Tmux: tmux.Exec{}, Git: git.Exec{}, Clock: clock.FromEnv()}
	so := statusOptions(o, e, stderr)
	so.OverseerProbe = nil
	so.HostSince = hostSince
	return so
}

func runFleetLoad(ctx context.Context, c fleetLoadCmd, stdout, stderr io.Writer) int {
	o := fleet.LoadOptions{
		Getenv:     os.Getenv,
		Tmux:       tmux.Exec{},
		Git:        git.Exec{},
		Clock:      clock.FromEnv(),
		BudgetFile: budgetFile(),
		Stderr:     stderr,
	}
	// Only the JSON document carries local_models; the table does not read it.
	if c.JSON {
		o.LocalModels = localModels(stderr)
	}
	if c.Budget == nil {
		o.Budget = func(ctx context.Context) (int, error) {
			return fleet.ResolveBudget(ctx, fleet.ConfigBin(), stderr)
		}
	}
	return fleet.Load(ctx, fleet.LoadRequest{JSON: c.JSON, Budget: c.Budget, Add: c.Add, Own: c.Own}, stdout, stderr, o)
}

// runHosts is `crew hosts`. A probe takes its argv from the raw words, not
// kong's binding, so `--repo=/a` and relative paths are refused as the far side
// reads them.
func runHosts(ctx context.Context, p crewArgs, stdout, stderr io.Writer) int {
	c := p.typed.Hosts
	req := hosts.Request{JSON: c.JSON, Refresh: c.Refresh, Quiet: c.Quiet, Probe: c.Probe, Repos: c.Repo}
	if c.Probe {
		repos, err := hosts.ParseProbeArgs(slices.DeleteFunc(slices.Clone(p.argv), func(a string) bool { return a == "--probe" }))
		if err != nil {
			say(stderr, "crew: hosts: %v\n%s\n", err, hostsUsage)
			return exitRemoteUsage
		}
		req = hosts.Request{Probe: true, Repos: repos}
	}
	probeOpts := hosts.ProbeOptions{
		Self: peer.SelfName,
		Load: func(ctx context.Context) fleet.LoadDoc {
			return fleet.Measure(ctx, fleet.LoadOptions{
				Getenv:      os.Getenv,
				Tmux:        tmux.Exec{},
				Git:         git.Exec{},
				Clock:       clock.FromEnv(),
				BudgetFile:  budgetFile(),
				Stderr:      io.Discard,
				LocalModels: localModels(io.Discard),
			})
		},
		BudgetFile: budgetFile(),
	}
	return hosts.Run(ctx, req, stdout, stderr, hosts.Options{
		Getenv: os.Getenv,
		Refresh: hosts.RefreshOptions{
			Self: peer.SelfName,
			Hosts: func(ctx context.Context) (map[string]remote.Host, error) {
				return remote.Load(ctx, remote.ConfigBin(), stderr)
			},
			LocalProbe: func(ctx context.Context, repos []string) hosts.ProbeDoc {
				return hosts.RunProbe(ctx, probeOpts, repos)
			},
		},
		Probe: probeOpts,
	})
}

// The Nix build sets these with -X: the pinned bash and the two libs
// stall-watch's budget and local-model probes source. BUDGET_GATE_LIB and
// LOCAL_MODELS_LIB override the libs, as they do for dispatch.sh. publicLeakGuard
// is the guard `crew retro --sweep` runs on issue text; PUBLIC_LEAK_GUARD
// overrides it there, never for `crew sup run`, which pins the build value.
var (
	bashBin         = "bash"
	flockBin        = "flock"
	budgetGateLib   string
	publicLeakGuard string
	localModelsLib  string
	// modelResolveScript is model-resolve.sh, baked by flake.nix; the class
	// check and `crew class` run it. MODEL_RESOLVE_SCRIPT overrides it.
	modelResolveScript string
	// The pi gate, its sha256 and the guard scripts `crew sup run` pins. No
	// env override: a security boundary takes only build values.
	supGatePath     string
	supGateSHA256   string
	secretReadGuard string
	tmuxServerGuard string
)

// reapOptions is the production reap.Options: the OS probes, this process, and
// the ratings sweep as a detached child of this binary. The machine-wide
// --fleet run and a repo-keyed reap share it.
func reapOptions(ctx context.Context, e env) reap.Options {
	self, _ := os.Executable()
	return reap.Options{
		Probes:      reap.DefaultProbes(),
		PID:         os.Getpid(),
		Self:        self,
		RemoteProbe: remoteProbe(e),
		RateRun: func(_ []string, p bus.Paths, c string, so, se io.Writer) int {
			return rate.Run(rate.Request{}, p, c, so, se, rate.Options{
				ClassCheck: func(rows []any, w io.Writer) { ratingsCheck(rows, classEnv(ctx, env{proc: proc.OS{}}, c, p), w) },
			})
		},
	}
}

// remoteProbe is reap's host check: the read `crew roster` makes of a remote
// worker's host. Only ssh's own 255, or this call's deadline killing ssh
// (hostDown's exitDeadlineKill), says the host is down; any other status, a
// refusal before ssh included (even one that hit the deadline), is not proof.
func remoteProbe(e env) func(ctx context.Context, dir, host, crew string) bool {
	return func(ctx context.Context, dir, host, crew string) bool {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		rc := remoteAs(ctx, e, dir, crew)(host, []string{"crew", "roster", "--live", "--", crew}, io.Discard, io.Discard)
		return !hostDown(rc, ctx.Err() != nil)
	}
}

// hostDown reads a remote call's status: only ssh's own 255, or a deadline that
// killed ssh (exitDeadlineKill), says the host is down; every other status — a
// refusal before ssh (2), ssh that never started (126), a missing ssh (127), or
// one that answered 0 or 1 as the deadline expired — is local, whatever the
// clock says.
func hostDown(rc int, timedOut bool) bool {
	return rc == 255 || (timedOut && rc == exitDeadlineKill)
}

// cleanupOptions is `crew cleanup`'s production wiring: reap's probes, the
// process environment, a terminal check on the real stdin and stdout, and the
// cleanup.* settings from dispatch-config.
func cleanupOptions(ctx context.Context, e env) cleanup.Options {
	return cleanup.Options{
		Reap:        reapOptions(ctx, e),
		Getenv:      os.Getenv,
		Stdin:       e.stdin,
		Interactive: func() bool { return bus.IsTerminal(0) && bus.IsTerminal(1) },
		Settings:    readCleanupSettings,
		Popup:       ownerprompt.Options{Tmux: tmux.Exec{}, Start: ownerprompt.StartDetached},
	}
}

// runMigrate is the typed migrate call: the action is the word after `migrate`
// in the command kong selected, and the crew is --crew, else this session's.
func runMigrate(ctx context.Context, p crewArgs, e env, paths bus.Paths, cwd string, stdout, stderr io.Writer) int {
	m := p.typed.Migrate
	o := migrate.Options{
		Tmux: tmux.Exec{}, Proc: e.proc, Git: git.Exec{}, Sender: senderProbes(e.proc),
		Now: e.now, Sleep: time.Sleep, Append: bus.Append,
	}
	switch strings.Fields(p.cmd)[1] {
	case "stop":
		c := m.Stop
		req := migrate.StopRequest{Request: migrate.Request{Crew: e.crewID(ctx, cwd, str(c.Crew), false), Branch: c.Branch}, Timeout: c.Timeout}
		return migrate.Stop(ctx, req, paths, cwd, stdout, stderr, o)
	case "snapshot":
		c := m.Snapshot
		req := migrate.Request{Crew: e.crewID(ctx, cwd, str(c.Crew), false), Branch: c.Branch}
		return migrate.Snapshot(ctx, req, paths, cwd, stdout, stderr, o)
	default:
		c := m.Mark
		req := migrate.MarkRequest{
			Request: migrate.Request{Crew: e.crewID(ctx, cwd, str(c.Crew), false), Branch: c.Branch},
			ToHost:  c.ToHost, Mode: c.Mode, Tip: c.Tip, Tree: c.Tree, Dir: c.Dir, Patch: c.Patch,
		}
		return migrate.Mark(ctx, req, paths, cwd, stdout, stderr, o)
	}
}

// classEnv is the production classes.Env: the baked resolver, this crew's id
// and bus. Getenv, Settings and Now take the classes defaults.
func classEnv(ctx context.Context, e env, cwd string, paths bus.Paths) classes.Env {
	return classes.Env{
		Bash:   bashBin,
		Script: cmp.Or(os.Getenv("MODEL_RESOLVE_SCRIPT"), modelResolveScript),
		CrewID: e.crewID(ctx, cwd, "", false),
		Paths:  paths,
		Sender: senderProbes(e.proc),
	}
}

// budgetFile is `${XDG_DATA_HOME:-$HOME/.local/share}/crew/engine-budget.json`.
func budgetFile() string {
	data := os.Getenv("XDG_DATA_HOME")
	if data == "" {
		data = os.Getenv("HOME") + "/.local/share"
	}
	return data + "/crew/engine-budget.json"
}

// say writes to a stream whose failure is reported elsewhere (out, through
// flush) or has nowhere to go (stderr).
func say(w io.Writer, format string, args ...any) { _, _ = fmt.Fprintf(w, format, args...) }

// flush writes out what is buffered and keeps code unless the write fails.
func flush(out *bufio.Writer, stderr io.Writer, code int) int {
	if err := out.Flush(); err != nil {
		say(stderr, "crew: %v\n", err)
		return exitFailure
	}
	return code
}

// refuse prints a typed subcommand's refusal and returns its status.
func refuse(stderr io.Writer, r *refusal) int {
	say(stderr, "%s\n", r.msg)
	return r.code
}

// rateRequest is the typed flags rate.Run takes.
func rateRequest(c rateCmd) rate.Request {
	roots := make([]string, len(c.Root))
	for i, d := range c.Root {
		roots[i] = *d
	}
	return rate.Request{Report: c.Report, JSON: c.JSON, Pooled: c.Pooled, SweepAll: c.SweepAll, Roots: roots, Advise: c.Advise, Crew: str(c.Crew), Args: c.Args, Cohort: c.Cohort.Set, CohortFilter: c.Cohort.Filter}
}

// fold runs the subcommand's fold over the read events, or maps the read or
// fold error to its stderr line and exit status.
func fold(sub string, events []bus.Event, readErr error, log string, stderr io.Writer, f func([]any) (any, error)) (any, int) {
	var v any
	err := readErr
	if err == nil {
		docs := make([]any, len(events))
		for i, e := range events {
			docs[i] = e.Doc
		}
		v, err = f(docs)
	}
	if err == nil {
		return v, 0
	}
	var exit *git.ExitError
	if errors.As(err, &exit) {
		say(stderr, "%s", exit.Stderr)
		return v, exit.Code
	}
	// Every other outcome — a bus it cannot read, or a fold that failed on a row
	// it cannot use — maps through bus.JQFailure to jq's message and status for
	// the same file (2 unreadable, 5 corrupt or type error).
	msg, code := bus.JQFailure(err)
	say(stderr, "crew: %s: %s: %v\n", sub, log, msg)
	return v, code
}

// senderProbes are the real reads behind the sender check: the caller's env, its
// pid ancestry, and every pane's stamps.
func senderProbes(t proc.Table) sender.Probes {
	return sender.Probes{Getenv: os.Getenv, Tmux: tmux.Exec{}, Proc: t, Self: peer.SelfName}
}

func probes(ctx context.Context, cwd string) roster.Probes {
	return roster.Probes{
		Tmux:      tmux.Exec{},
		Worktrees: func() (string, error) { return git.Worktrees(ctx, git.Exec{}, cwd, "") },
	}
}

// respondAnswersFile reads a JSON object of question to option. Keys and values
// pass through verbatim, so worker-written text never needs shell quoting, and
// no error echoes them: the caller prints these messages to a terminal.
func respondAnswersFile(path string) (map[string]string, error) {
	// O_NOFOLLOW: the file is the caller's private one, never a symlink swapped
	// under it. O_NONBLOCK keeps open from hanging on a FIFO before Stat refuses it.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, errors.Unwrap(err)
	}
	defer func() { _ = f.Close() }()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return nil, errors.New("is not a regular file")
	}
	const maxAnswersFile = 1 << 20
	data, err := io.ReadAll(io.LimitReader(f, maxAnswersFile+1))
	if err != nil {
		return nil, errors.New("cannot be read")
	}
	if len(data) > maxAnswersFile {
		return nil, errors.New("is larger than 1 MiB")
	}
	var raw map[string]*string
	if json.Unmarshal(data, &raw) != nil {
		return nil, errors.New("is not a JSON object of string answers")
	}
	if len(raw) == 0 {
		return nil, errors.New("holds no answers")
	}
	answers := make(map[string]string, len(raw))
	for k, v := range raw {
		if k == "" {
			return nil, errors.New("has an empty question")
		}
		if v == nil {
			return nil, errors.New("has an answer that is not a string")
		}
		answers[k] = *v
	}
	return answers, nil
}

func runSup(ctx context.Context, parsed crewArgs, e env, stdout, stderr io.Writer) int {
	c := parsed.typed.Sup
	verb := strings.Fields(parsed.cmd)[1]
	if verb == "run" {
		r := c.Run
		return sup.RunRun(ctx, sup.RunRequest{
			Crew: r.Crew, Worker: r.Worker, Engine: r.Engine, Work: r.Work, Session: r.Session,
			Resume: r.Resume, PromptFile: r.PromptFile, Argv: r.Argv,
			Policy: r.Policy, Branch: r.Branch, RORoots: r.RORoot, TmpDir: r.TmpDir, LaunchMode: r.LaunchMode,
			Slug: r.Slug, PushURL: r.PushURL, Base: r.Base,
			IdleAfter: r.IdleAfter, IdleContinues: r.IdleContinues,
			LeadLauncher: r.LeadLauncher, CrewDir: r.CrewDir, Note: r.Note,
			ExecutePromptFile: r.ExecutePromptFile, ReviewPromptFile: r.ReviewPromptFile,
		}, stdout, stderr, sup.RunOptions{Proc: e.proc, Getwd: e.getwd, Build: sup.Build{
			GatePath: supGatePath, GateSHA256: supGateSHA256,
			SecretReadGuard: secretReadGuard, TmuxServerGuard: tmuxServerGuard, PublicLeakGuard: publicLeakGuard,
			Bash: bashBin, Flock: flockBin,
		}})
	}
	if verb == "takeover" {
		t := c.Takeover
		return sup.RunTakeover(ctx, sup.TakeoverRequest{Crew: t.Crew, Worker: t.Worker, NoWait: t.NoWait},
			stdout, stderr, sup.TakeoverOptions{Getwd: e.getwd, Flock: flockBin})
	}
	if verb == "approver" {
		return sup.RunApproverInit(ctx, sup.ApproverInitRequest{Force: c.Approver.Init.Force}, stdout, stderr, sup.ApproverInitOptions{})
	}
	if verb == "session" {
		s := c.Session
		return sup.RunSession(ctx, sup.SessionRequest{Crew: s.Crew, Worker: s.Worker, Probe: s.Probe, Ensure: s.Ensure},
			stdout, stderr, sup.SessionOptions{Getwd: e.getwd, Proc: e.proc})
	}
	req := sup.VerbRequest{Verb: verb}
	switch verb {
	case "status":
		req.Crew, req.Worker = c.Status.Crew, c.Status.Worker
	case "interrupt":
		req.Crew, req.Worker = c.Interrupt.Crew, c.Interrupt.Worker
	case "pause":
		req.Crew, req.Worker, req.Takeover, req.AfterTakeover = c.Pause.Crew, c.Pause.Worker, c.Pause.Takeover, c.Pause.AfterTakeover
		req.Unconfirmed = c.Pause.Unconfirmed
	case "resume":
		req.Crew, req.Worker, req.AfterTakeover = c.Resume.Crew, c.Resume.Worker, c.Resume.AfterTakeover
	case "send":
		s := c.Send
		req.Crew, req.Worker, req.Text, req.Wait = s.Crew, s.Worker, s.Text, s.Wait != nil
	case "show":
		s := c.Show
		req.Crew, req.Worker, req.Req = s.Crew, s.Worker, s.Req
	case "respond":
		r := c.Respond
		req.Crew, req.Worker, req.Req, req.Verdict = r.Crew, r.Worker, r.Req, r.Verdict
		req.Digest, req.Reason = r.Digest, r.Reason
		if len(r.Answer) > 0 {
			req.Answers = make(map[string]string, len(r.Answer))
		}
		for _, a := range r.Answer {
			k, v, _ := strings.Cut(a, "=")
			req.Answers[k] = v
		}
		if r.AnswersFile != "" {
			answers, err := respondAnswersFile(r.AnswersFile)
			if err != nil {
				say(stderr, "crew: sup respond: --answers-file %s: %v\n", r.AnswersFile, err)
				return exitUsage
			}
			req.Answers = answers
		}
	case "stop":
		s := c.Stop
		req.Crew, req.Worker, req.Drain, req.Grace = s.Crew, s.Worker, s.Drain, s.Grace
	}
	return sup.RunVerb(ctx, req, stdout, stderr, sup.VerbOptions{Getwd: e.getwd})
}

// isCrewsScope names --all-repos, --host or --all-hosts on a line kong could
// not parse, so its refusal still prints outside a repo.
func isCrewsScope(a string) bool {
	return strings.HasPrefix(a, "--all-repos") || strings.HasPrefix(a, "--host") || strings.HasPrefix(a, "--all-hosts")
}

// runCrewsLegacyScope is `crews --legacy` with --all-repos, --host or
// --all-hosts: it reads every repo on the machine (or asks settings hosts to),
// so it runs before Locate and outside any repo.
func runCrewsLegacyScope(ctx context.Context, c crewsCmd, stdout, stderr io.Writer, e env) int {
	out := bufio.NewWriterSize(stdout, 64<<10)
	state := bus.StateRoot(os.Getenv)
	options := crews.Options{Proc: e.proc, Clock: clock.FromEnv(), State: state}
	local := func(w, errW io.Writer) int {
		var problems []string
		found := repos.Discover(repos.Options{
			Getenv:   os.Getenv,
			Stderr:   errW,
			Prefix:   "crew: crews --legacy",
			Problems: &problems,
		})
		var indexed []string
		if state != "" {
			hdrs, idxProblems, err := bus.IndexReposStrict(state)
			if err != nil {
				problems = append(problems, err.Error())
			}
			problems = append(problems, idxProblems...)
			for _, h := range hdrs {
				indexed = append(indexed, h.Common)
			}
		}
		return crews.RunLegacyAllRepos(found, indexed, problems, w, errW, options)
	}
	if c.Host == "" && !c.AllHosts {
		return flush(out, stderr, local(out, stderr))
	}
	code := crews.RunLegacyHosts(ctx, crews.HostsRequest{Host: c.Host, All: c.AllHosts}, out, stderr, crews.HostsOptions{
		Run: remote.RunHost,
		Hosts: func(ctx context.Context) ([]string, error) {
			hosts, err := remote.Load(ctx, remote.ConfigBin(), stderr)
			if err != nil {
				return nil, err
			}
			return slices.Sorted(maps.Keys(hosts)), nil
		},
		Self:  peer.SelfName,
		Local: local,
	})
	return flush(out, stderr, code)
}
