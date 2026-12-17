package main

import (
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/alecthomas/kong"

	"github.com/noamsto/dispatcher/crew/internal/ascii"
	"github.com/noamsto/dispatcher/crew/internal/budgetcap"
	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/cleanup"
	"github.com/noamsto/dispatcher/crew/internal/clef"
	"github.com/noamsto/dispatcher/crew/internal/fleet"
	"github.com/noamsto/dispatcher/crew/internal/followups"
	"github.com/noamsto/dispatcher/crew/internal/gitguard"
	"github.com/noamsto/dispatcher/crew/internal/hold"
	"github.com/noamsto/dispatcher/crew/internal/merge"
	"github.com/noamsto/dispatcher/crew/internal/notes"
	"github.com/noamsto/dispatcher/crew/internal/nudge"
	"github.com/noamsto/dispatcher/crew/internal/overseer"
	"github.com/noamsto/dispatcher/crew/internal/policy"
	"github.com/noamsto/dispatcher/crew/internal/queue"
	"github.com/noamsto/dispatcher/crew/internal/rate"
	"github.com/noamsto/dispatcher/crew/internal/recall"
	"github.com/noamsto/dispatcher/crew/internal/remote"
	"github.com/noamsto/dispatcher/crew/internal/repomap"
	"github.com/noamsto/dispatcher/crew/internal/resolve"
	"github.com/noamsto/dispatcher/crew/internal/retro"
	"github.com/noamsto/dispatcher/crew/internal/soak"
	"github.com/noamsto/dispatcher/crew/internal/speclint"
	"github.com/noamsto/dispatcher/crew/internal/stack"
	"github.com/noamsto/dispatcher/crew/internal/where"
)

// The typed commands (#862). Kong binds the flags, so `--flag value` and
// `--flag=value` are one spelling. A string flag whose bare or empty use is a
// refusal is a *string: with hyphen-prefixed parameters on, `--crew` at the end
// of argv binds "" rather than failing, so nil is absent and "" is given empty.

type whereCmd struct {
	Crew   *string `name:"crew"`
	Log    bool    `name:"log"`
	Dir    bool    `name:"dir"`
	JSON   bool    `name:"json"`
	Home   bool    `name:"home"`
	Target string  `arg:"" optional:"" name:"target"`
}

type identityCmd struct {
	Hash     *string `name:"hash"`
	Occupied bool    `name:"occupied"`
	CrewFlag *string `name:"crew"`
	Branch   string  `arg:"" optional:"" name:"branch"`
	Crew     string  `arg:"" optional:"" name:"crew"`
}

type resolveCmd struct {
	Crew   *string `name:"crew"`
	Target string  `arg:"" optional:"" name:"target"`
}

// reachesBeyondRepo is whether the line asks for more than this repo.
func (c crewsCmd) reachesBeyondRepo() bool {
	return c.Legacy && (c.AllRepos || c.Host != "" || c.AllHosts)
}

type crewsCmd struct {
	Mine     bool   `name:"mine" xor:"scope"`
	Home     bool   `name:"home" xor:"scope"`
	Legacy   bool   `name:"legacy" xor:"scope" help:"Live layout-1 crews of this repo — the phase 6 deletion gate."`
	AllRepos bool   `name:"all-repos" help:"With --legacy: every repo on this machine."`
	Host     string `name:"host" xor:"hosts" help:"With --legacy: ask this settings host."`
	AllHosts bool   `name:"all-hosts" xor:"hosts" help:"With --legacy: this host and every settings host."`
}

type registerCmd struct {
	Visiting *string `name:"visiting"`
	PID      string  `arg:"" optional:"" name:"pid"`
}

type deregisterCmd struct{}

type initCmd struct {
	ID string `arg:"" optional:"" name:"id"`
}

type indexAddCmd struct {
	Crew *string `name:"crew"`
}

type indexRebuildCmd struct{}

type indexCmd struct {
	Add     indexAddCmd     `cmd:"" name:"add"`
	Rebuild indexRebuildCmd `cmd:"" name:"rebuild"`
}

type gcCmd struct {
	DryRun bool `name:"dry-run"`
}

type logCmd struct {
	CrewFlag *string `name:"crew"`
	Crew     string  `arg:"" optional:"" name:"crew"`
}

type sessionsCmd struct {
	Crew   *string `name:"crew"`
	Branch string  `arg:"" optional:"" name:"branch"`
}

type inboxCmd struct {
	Since       *string `name:"since"`
	From        *string `name:"from"`
	Undelivered bool    `name:"undelivered"`
	CrewFlag    *string `name:"crew"`
	Agent       string  `arg:"" optional:"" name:"agent"`
	Crew        string  `arg:"" optional:"" name:"crew"`
}

// peekCmd is `crew peek`: inbox --undelivered under a name that says what a
// seam check is, with no flags to get wrong.
type peekCmd struct {
	CrewFlag *string `name:"crew"`
	Agent    string  `arg:"" optional:"" name:"agent"`
	Crew     string  `arg:"" optional:"" name:"crew"`
}

type rosterCmd struct {
	Live     bool    `name:"live"`
	Peers    bool    `name:"peers"`
	CrewFlag *string `name:"crew"`
	Crew     string  `arg:"" optional:"" name:"crew"`
}

type reportCmd struct {
	Crew string `arg:"" optional:"" name:"crew"`
}

type retroCmd struct {
	Report bool    `name:"report"`
	JSON   bool    `name:"json"`
	Draft  bool    `name:"draft"`
	All    bool    `name:"all"`
	Crew   *string `name:"crew"`
	Sweep  bool    `name:"sweep"`
	Apply  *string `name:"apply-digest"`
}

type soakCmd struct {
	Since   string   `name:"since"`
	Crew    []string `name:"crew"`
	Engine  []string `name:"engine"`
	SeamsOn bool     `name:"seams-on"`
	JSON    bool     `name:"json"`
}

// rateCmd.Root keeps every value whole (`sep:"none"`, so a comma stays in the
// path) and binds an empty one, which validate refuses.
type rateCmd struct {
	Report   bool       `name:"report"`
	JSON     bool       `name:"json"`
	Pooled   bool       `name:"pooled"`
	SweepAll bool       `name:"sweep-all"`
	Root     []*string  `name:"root" sep:"none"`
	Advise   bool       `name:"advise"`
	Crew     *string    `name:"crew"`
	Cohort   cohortFlag `name:"cohort"`
	Args     []string   `arg:"" optional:""`
}

// cohortFlag is --cohort: bare under --report, `--cohort k=v,...` under
// --advise. It is a bool flag to kong, so a bare use takes no value; the filter
// is taken here, from the next token when that token has an `=` (no engine or
// tier does) or from `--cohort=k=v`.
type cohortFlag struct {
	Set    bool
	Filter string
}

func (*cohortFlag) IsBool() bool { return true }

func (c *cohortFlag) Decode(ctx *kong.DecodeContext) error {
	c.Set = true
	if t := ctx.Scan.Peek(); t.Type == kong.UntypedToken || t.Type == kong.PositionalArgumentToken || t.Type == kong.FlagValueToken {
		if v, ok := t.Value.(string); ok && strings.Contains(v, "=") {
			c.Filter = v
			ctx.Scan.Pop()
		}
	}
	return nil
}

// fleetTableCmd is bare `crew fleet`: the hidden default command, so the table's
// flags sit on it rather than on fleet, where they would clash with the lane's
// own --crew. Its name is flag-shaped so no word selects it: `crew fleet table`
// stays the usage refusal it always was.
type fleetTableCmd struct {
	All  bool    `name:"all"`
	JSON bool    `name:"json"`
	Crew *string `name:"crew"`
}

type fleetCmd struct {
	Table  fleetTableCmd  `cmd:"" name:"-table" default:"withargs" hidden:""`
	Stream fleetStreamCmd `cmd:"" name:"stream"`
	Watch  fleetWatchCmd  `cmd:"" name:"watch"`
	Load   fleetLoadCmd   `cmd:"" name:"load"`
	Status fleetStatusCmd `cmd:"" name:"status"`
	Queue  fleetQueueCmd  `cmd:"" name:"queue"`
	Prio   fleetPrioCmd   `cmd:"" name:"prio"`
}

type fleetStatusCmd struct {
	JSON   bool `name:"json"`
	GH     bool `name:"gh"`
	MaxAge *int `name:"max-age"`
}

type fleetLoadCmd struct {
	JSON   bool     `name:"json"`
	Budget *int     `name:"budget"`
	Add    int      `name:"add"`
	Own    []string `name:"own" sep:"none"`
}

type fleetQueueCmd struct {
	JSON  bool     `name:"json"`
	Admit *int     `name:"admit"`
	Hold  *string  `name:"hold"`
	Crew  *string  `name:"crew"`
	Own   []string `name:"own" sep:"none"`
}

// fleetPrioCmd's repo is a passthrough so that what follows it is positional:
// kong reads a negative priority, -3, as a short flag otherwise.
type fleetPrioCmd struct {
	Repo string `arg:"" optional:"" passthrough:""`
	N    string `arg:"" optional:""`
}

// streamFlags are the flags `crew stream` and `crew fleet stream` share.
type streamFlags struct {
	Crew      *string `name:"crew"`
	States    *string `name:"states"`
	Park      *string `name:"park"`
	Heartbeat *string `name:"heartbeat"`
	Coalesce  *string `name:"coalesce"`
	Retry     *string `name:"retry"`
	Interval  *string `name:"interval"`
	Force     bool    `name:"force"`
	Status    bool    `name:"status"`
}

type streamCmd struct {
	streamFlags `embed:""`
	ReapEvery   *string `name:"reap-every"`
}

// valueFlag is a *string flag under the name a refusal gives it.
type valueFlag struct {
	name string
	v    *string
}

// valueFlags are the shared value flags in the order their refusals are judged.
func (f streamFlags) valueFlags() []valueFlag {
	return []valueFlag{
		{"--crew", f.Crew}, {"--states", f.States}, {"--park", f.Park}, {"--heartbeat", f.Heartbeat},
		{"--coalesce", f.Coalesce}, {"--retry", f.Retry}, {"--interval", f.Interval},
	}
}

// fleetStreamCmd.ReapEvery is bound only to be refused with the lane's reason.
type fleetStreamCmd struct {
	streamFlags `embed:""`
	Rediscover  *string `name:"rediscover"`
	Overseer    bool    `name:"overseer"`
	Daemon      bool    `name:"daemon"`
	Follow      bool    `name:"follow"`
	ReapEvery   *string `name:"reap-every" hidden:""`
}

type fleetWatchCmd struct {
	Crew    *string `name:"crew"`
	Timeout *string `name:"timeout"`
	States  *string `name:"states"`
}

type stackCutCmd struct {
	Record bool   `name:"record"`
	Child  string `arg:"" optional:"" name:"child"`
	Oid    string `arg:"" optional:"" name:"oid"`
}

type stackAlignCmd struct {
	Top string `arg:"" optional:"" name:"top"`
}

type stackCmd struct {
	Cut   stackCutCmd   `cmd:"" name:"cut"`
	Align stackAlignCmd `cmd:"" name:"align"`
}

// rosterRenderCmd keeps interval and quiet as the caller's bytes: they are what
// the detached daemon is started with.
type rosterRenderCmd struct {
	Crew        *string `name:"crew"`
	Pane        *string `name:"pane"`
	Interval    *string `name:"interval"`
	Quiet       *string `name:"quiet"`
	Legend      *string `name:"legend"`
	Orientation *string `name:"orientation"`
	NoOpen      bool    `name:"no-open"`
	CardsOnly   bool    `name:"cards-only"`
	Once        bool    `name:"once"`
	Detach      bool    `name:"detach"`
	Map         bool    `name:"map"`
	Px          *string `name:"px"`
	Select      *string `name:"select"`
	SelectRepo  *string `name:"select-repo"`
	Out         *string `name:"out"`
	Zoom        *string `name:"zoom"`
	Center      *string `name:"center"`
	Frames      *string `name:"frames"`
}

type statusCmd struct {
	Restamp bool   `name:"restamp"`
	ToHost  string `name:"to-host"`
	From    string `arg:"" optional:"" name:"from"`
	State   string `arg:"" optional:"" name:"state"`
	Detail  string `arg:"" optional:"" name:"detail"`
	PR      string `arg:"" optional:"" name:"pr"`
}

type flagCmd struct {
	From   string `arg:"" optional:"" name:"from"`
	Kind   string `arg:"" optional:"" name:"kind"`
	Detail string `arg:"" optional:"" name:"detail"`
}

type replyCmd struct {
	Crew    *string `name:"crew"`
	NoNudge bool    `name:"no-nudge"`
	To      string  `arg:"" optional:"" name:"to"`
	Body    string  `arg:"" optional:"" name:"body"`
}

type holdReadCmd struct {
	JSON bool    `name:"json"`
	Crew *string `name:"crew"`
}

type holdDueCmd struct {
	JSON       bool    `name:"json"`
	WithParked bool    `name:"with-parked"`
	Crew       *string `name:"crew"`
}

type holdParkCmd struct {
	Crew    *string `name:"crew"`
	Default string  `arg:"" optional:"" name:"default"`
}

type holdReleaseCmd struct {
	Crew *string `name:"crew"`
	ID   string  `arg:"" optional:"" name:"id"`
}

// holdAddCmd.Title is the words kong leaves alone once it meets one that is no
// flag: a later `--draft` is part of the title.
type holdAddCmd struct {
	Engine   *string  `name:"engine"`
	Window   *string  `name:"window"`
	ResetsAt *string  `name:"resets-at"`
	Agent    *string  `name:"agent"`
	Ref      *string  `name:"ref"`
	Branch   *string  `name:"branch"`
	Tier     *string  `name:"tier"`
	Model    *string  `name:"model"`
	Effort   *string  `name:"effort"`
	Plan     *string  `name:"plan"`
	MCP      *string  `name:"mcp"`
	Shape    *string  `name:"shape"`
	Spec     *string  `name:"spec"`
	Prio     *string  `name:"prio"`
	Crew     *string  `name:"crew"`
	Draft    bool     `name:"draft"`
	Fleet    bool     `name:"fleet"`
	Title    []string `arg:"" optional:"" passthrough:"partial" name:"title"`
}

type holdCmd struct {
	Add     holdAddCmd     `cmd:"" name:"add"`
	List    holdReadCmd    `cmd:"" name:"list"`
	Due     holdDueCmd     `cmd:"" name:"due"`
	Park    holdParkCmd    `cmd:"" name:"park"`
	Release holdReleaseCmd `cmd:"" name:"release"`
}

type queueAddCmd struct {
	Ref    *string  `name:"ref"`
	Branch *string  `name:"branch"`
	Crew   *string  `name:"crew"`
	After  []string `name:"after" sep:"none"`
	Title  []string `arg:"" optional:"" passthrough:"partial" name:"title"`
}

type queueListCmd struct {
	JSON bool    `name:"json"`
	Crew *string `name:"crew"`
}

type queueDropCmd struct {
	Crew *string `name:"crew"`
	ID   string  `arg:"" optional:"" name:"id"`
}

type queueCmd struct {
	Add  queueAddCmd  `cmd:"" name:"add"`
	List queueListCmd `cmd:"" name:"list"`
	Drop queueDropCmd `cmd:"" name:"drop"`
}

type policySetCmd struct {
	Name string `arg:"" optional:"" name:"name"`
	Text string `arg:"" optional:"" name:"text"`
}

type policyClearCmd struct {
	Name string `arg:"" optional:"" name:"name"`
}

type policyShowCmd struct {
	JSON bool   `name:"json"`
	Name string `arg:"" optional:"" name:"name"`
}

type policyListCmd struct {
	JSON     bool    `name:"json"`
	Brief    bool    `name:"brief"`
	CrewFlag *string `name:"crew"`
}

type policyProposeCmd struct {
	Name string `arg:"" optional:"" name:"name"`
	Text string `arg:"" optional:"" name:"text"`
}

// policyAcceptCmd.Repo keeps every value whole (`sep:"none"`, so a comma stays
// in the path), as rateCmd.Root does.
type policyAcceptCmd struct {
	IDs  []string  `arg:"" optional:"" name:"id"`
	Repo []*string `name:"repo" sep:"none"`
}

type policyAttachCmd struct {
	Preset string    `arg:"" optional:"" name:"preset"`
	Until  *string   `name:"until"`
	Repo   []*string `name:"repo" sep:"none"`
}

type policyDetachCmd struct {
	Preset string    `arg:"" optional:"" name:"preset"`
	Repo   []*string `name:"repo" sep:"none"`
}

type policyCmd struct {
	Set     policySetCmd     `cmd:"" name:"set"`
	Clear   policyClearCmd   `cmd:"" name:"clear"`
	Show    policyShowCmd    `cmd:"" name:"show"`
	List    policyListCmd    `cmd:"" name:"list"`
	Propose policyProposeCmd `cmd:"" name:"propose"`
	Accept  policyAcceptCmd  `cmd:"" name:"accept"`
	Attach  policyAttachCmd  `cmd:"" name:"attach"`
	Detach  policyDetachCmd  `cmd:"" name:"detach"`
}

type notesSetCmd struct {
	Crew *string `name:"crew"`
	Path string  `arg:"" optional:"" name:"file"`
}

type notesShowCmd struct {
	Crew *string `name:"crew"`
}

type notesCmd struct {
	Set  notesSetCmd  `cmd:"" name:"set"`
	Show notesShowCmd `cmd:"" name:"show"`
}

type nudgeCmd struct {
	Crew   *string `name:"crew"`
	Wait   *string `name:"wait" type:"optwait"`
	Target string  `arg:"" optional:"" name:"target"`
}

type awaitCmd struct {
	From     *string `name:"from"`
	Timeout  *string `name:"timeout"`
	Interval *string `name:"interval"`
	Agent    string  `arg:"" optional:"" name:"agent"`
}

type askCmd struct {
	Permission bool    `name:"permission"`
	Timeout    *string `name:"timeout"`
	Interval   *string `name:"interval"`
	Agent      string  `arg:"" optional:"" name:"agent"`
	Question   string  `arg:"" optional:"" name:"question"`
}

type watchCmd struct {
	Since    *string `name:"since"`
	States   *string `name:"states"`
	Timeout  *string `name:"timeout"`
	Interval *string `name:"interval"`
	Crew     *string `name:"crew"`
	NoPRs    bool    `name:"no-prs"`
}

type relayCmd struct {
	Since     *string `name:"since"`
	States    *string `name:"states"`
	Interval  *string `name:"interval"`
	Heartbeat *string `name:"heartbeat"`
	Crew      *string `name:"crew"`
}

// remoteRunCmd.Env keeps every value whole (`sep:"none"`, so a comma stays in
// CREW_IDENTITY_AVOID's list). Argv is everything after the flags, `--` included
// or not, as the remote command.
type remoteRunCmd struct {
	Host       *string  `name:"host"`
	CrewScope  bool     `name:"crew-scope"`
	Env        []string `name:"env" sep:"none"`
	SpecFile   *string  `name:"spec-file"`
	MigrateDir *string  `name:"migrate-dir"`
	Argv       []string `arg:"" optional:"" passthrough:"all" name:"argv"`
}

// remoteExecCmd takes no argv: its request is the JSON on stdin.
type remoteExecCmd struct{}

type dispatchRowCmd struct {
	Crew    *string `name:"crew"`
	Session *string `name:"session"`
}

// peerSyncCmd takes no argv: its exchange is the JSON on stdin.
type peerSyncCmd struct{}

type peerClaimsCmd struct {
	Issue string `arg:"" optional:"" name:"issue"`
}

type decideCmd struct {
	Text string `arg:"" optional:"" name:"text"`
}

type classCmd struct {
	Revert  classRevertCmd  `cmd:"" name:"revert" help:"Restore a class's previous default and veto the reverted model."`
	Promote classPromoteCmd `cmd:"" name:"promote" help:"Set a class's default by hand."`
}

type classRevertCmd struct {
	Engine string `arg:"" name:"engine"`
	Class  string `arg:"" name:"class"`
}

type classPromoteCmd struct {
	Engine string `arg:"" name:"engine"`
	Class  string `arg:"" name:"class"`
	ID     string `arg:"" name:"id"`
}

type routeCmd struct {
	Promote routePromoteCmd `cmd:"" name:"promote" help:"Route a cohort to a class by hand."`
	Revert  routeRevertCmd  `cmd:"" name:"revert" help:"Undo a route's last change and veto the class."`
}

type routePromoteCmd struct {
	Engine string `arg:"" name:"engine"`
	Tier   string `arg:"" name:"tier"`
	Cohort string `arg:"" name:"cohort"`
	Class  string `arg:"" name:"class"`
	Repo   bool   `name:"repo"`
}

type routeRevertCmd struct {
	Engine string `arg:"" name:"engine"`
	Tier   string `arg:"" name:"tier"`
	Cohort string `arg:"" name:"cohort"`
	Repo   bool   `name:"repo"`
}

type trialCmd struct {
	Start  trialStartCmd  `cmd:"" name:"start" help:"Declare a routing trial of two classes on a cohort."`
	Stop   trialStopCmd   `cmd:"" name:"stop" help:"End a routing trial."`
	Status trialStatusCmd `cmd:"" name:"status" help:"List routing trials."`

	Match   trialMatchCmd   `cmd:"" name:"match" hidden:""`
	Assign  trialAssignCmd  `cmd:"" name:"assign" hidden:""`
	Commit  trialCommitCmd  `cmd:"" name:"commit" hidden:""`
	Release trialReleaseCmd `cmd:"" name:"release" hidden:""`
	Held    trialHeldCmd    `cmd:"" name:"held" hidden:""`
}

type trialMatchCmd struct {
	Engine string `name:"engine"`
	Tier   string `name:"tier"`
	Cohort string `name:"dispatch-cohort"`
}

type trialAssignCmd struct {
	ID        string `arg:"" name:"id"`
	Branch    string `name:"branch"`
	Token     string `name:"token"`
	Cohort    string `name:"dispatch-cohort"`
	ArmModels string `name:"arm-models"`
	Ref       string `name:"ref"`
}

type trialCommitCmd struct {
	Token string `arg:"" name:"token"`
}

type trialReleaseCmd struct {
	Token string `arg:"" name:"token"`
}

type trialHeldCmd struct {
	Branch string `arg:"" name:"branch"`
	Token  string `name:"token"`
	Ref    string `name:"ref"`
}

type trialStartCmd struct {
	Engine  string     `arg:"" name:"engine"`
	Tier    string     `arg:"" name:"tier"`
	Cohort  cohortFlag `name:"cohort"`
	Arms    string     `name:"arms"`
	PerArm  int        `name:"per-arm"`
	MaxDays int        `name:"max-days"`
	Repo    bool       `name:"repo"`
}

type trialStopCmd struct {
	ID string `arg:"" name:"id"`
}

type trialStatusCmd struct {
	ID   string `arg:"" optional:"" name:"id"`
	JSON bool   `name:"json"`
}

type overseerCmd struct {
	Msg     overseerMsgCmd     `cmd:"" name:"msg" help:"Post the overseer's message to a dispatcher."`
	Status  overseerStatusCmd  `cmd:"" name:"status" help:"Answer a federated overseer's status pull (run over ssh)."`
	Deliver overseerDeliverCmd `cmd:"" name:"deliver" help:"Post a federated overseer's relayed message (run over ssh)."`
	Trust   overseerTrustCmd   `cmd:"" name:"trust" help:"Accept Claude Code's workspace-trust dialog in one crew pane."`
}

type overseerTrustCmd struct {
	Pane string `arg:"" optional:"" name:"pane"`
}

type overseerStatusCmd struct {
	Origin string  `name:"origin"`
	Since  *string `name:"since"`
}

type overseerDeliverCmd struct {
	Origin string `name:"origin"`
	Repo   string `arg:"" optional:"" name:"repo"`
	Crew   string `arg:"" optional:"" name:"crew"`
	Body   string `arg:"" optional:"" name:"body"`
}

type overseerMsgCmd struct {
	Host *string `name:"host"`
	Repo string  `arg:"" optional:"" name:"repo"`
	Crew string  `arg:"" optional:"" name:"crew"`
	Body string  `arg:"" optional:"" name:"body"`
}

type supCmd struct {
	Run       supRunCmd      `cmd:"" name:"run" help:"Supervise one engine child in the foreground."`
	Status    supVerbCmd     `cmd:"" name:"status" help:"Print a supervisor's state."`
	Send      supSendCmd     `cmd:"" name:"send" help:"Send text to the engine child."`
	Interrupt supVerbCmd     `cmd:"" name:"interrupt" help:"Interrupt the engine child's turn."`
	Show      supShowCmd     `cmd:"" name:"show" help:"Show one pending request."`
	Respond   supRespondCmd  `cmd:"" name:"respond" help:"Answer one pending request."`
	Pause     supPauseCmd    `cmd:"" name:"pause" help:"Hold the supervisor's decisions."`
	Resume    supResumeCmd   `cmd:"" name:"resume" help:"Release a pause."`
	Takeover  supTakeoverCmd `cmd:"" name:"takeover" help:"Pause the worker, open its engine's own TUI on the session in a new tmux window, and resume it when the TUI exits."`
	Session   supSessionCmd  `cmd:"" name:"session" help:"Print a worker's supervisor state and durable session fields; --probe also checks its locks."`
	Approver  supApproverCmd `cmd:"" name:"approver" help:"Manage this host's approver key."`
	Stop      supStopCmd     `cmd:"" name:"stop" help:"Tear the supervisor down."`
}

// supRunCmd takes the engine argv as its trailing positionals: kong ends flag
// parsing at `--`, so flag-shaped words after it reach Argv verbatim.
type supRunCmd struct {
	Crew          string        `name:"crew"`
	Worker        string        `name:"worker"`
	Engine        string        `name:"engine"`
	Work          string        `name:"work"`
	Session       string        `name:"session"`
	Resume        bool          `name:"resume"`
	PromptFile    string        `name:"prompt-file"`
	Policy        string        `name:"policy" help:"deny-all (default) or tool."`
	Branch        string        `name:"branch" help:"The worker's branch; --policy tool requires it."`
	RORoot        []string      `name:"ro-root" sep:"none" help:"An absolute dir the tool policy lets the worker read; repeatable."`
	TmpDir        string        `name:"tmpdir" help:"The worker's private temporary dir (its TMPDIR), absolute; the tool policy lets the worker write it while it is a 0700 dir the user owns."`
	LaunchMode    string        `name:"launch-mode" help:"The engine argv's --permission-mode, which it must equal; --policy tool allows a claude plan exit only from auto."`
	Slug          string        `name:"slug" help:"The owner/repo of the repo's locked-only dispatch config record; needs --push-url."`
	PushURL       string        `name:"push-url" help:"The push URL of that record; needs --slug."`
	Base          string        `name:"base" help:"The branch the worker's PR targets."`
	IdleAfter     time.Duration `name:"idle-after" help:"How long a lead's turn may stay ended with no terminal status before it is sent a continue (default 5m)."`
	IdleContinues int           `name:"idle-continues" help:"Continues an idle lead gets before a quiet: hold (default 2)."`
	Argv          []string      `arg:"" optional:"" name:"argv"`

	LeadLauncher      string `name:"lead-launcher" help:"Absolute path of the lead-launcher; arms fresh seams with the next four flags."`
	CrewDir           string `name:"crew-dir" help:"Absolute repo-local crew dir the lead-launcher uses."`
	Note              string `name:"note" help:"Absolute path of the seam note."`
	ExecutePromptFile string `name:"execute-prompt-file" help:"File holding the execute-stage relaunch prompt."`
	ReviewPromptFile  string `name:"review-prompt-file" help:"File holding the review-stage relaunch prompt."`
}

// The verbs' worker is optional only so a missing one reaches the usage
// refusal instead of kong's own.
type supVerbCmd struct {
	Crew   string `name:"crew"`
	Worker string `arg:"" optional:"" name:"worker"`
}

type supPauseCmd struct {
	Crew          string `name:"crew"`
	Takeover      bool   `name:"takeover" help:"Free the session for a take-over; prints the token that resume --after-takeover needs."`
	AfterTakeover string `name:"after-takeover" help:"Close a take-over whose TUI never took the session, leaving the worker paused."`
	Unconfirmed   bool   `name:"unconfirmed" help:"With --after-takeover: the TUI's exit was not confirmed; hold the worker with that caveat."`
	Worker        string `arg:"" optional:"" name:"worker"`
}

type supResumeCmd struct {
	Crew          string `name:"crew"`
	AfterTakeover string `name:"after-takeover" help:"The token a take-over pause printed."`
	Worker        string `arg:"" optional:"" name:"worker"`
}

type supTakeoverCmd struct {
	Crew   string `name:"crew"`
	NoWait bool   `name:"no-wait" help:"Return once the window is open instead of waiting for the TUI to exit."`
	Worker string `arg:"" name:"worker"`
}

type supApproverCmd struct {
	Init supApproverInitCmd `cmd:"" name:"init" help:"Set the approval passphrase for allows on this host."`
}

type supApproverInitCmd struct {
	Force bool `name:"force" help:"Replace an existing approver key."`
}

type supSessionCmd struct {
	Crew   string `name:"crew"`
	Probe  bool   `name:"probe" help:"Exit 3 when sup.lock or session.lock is held."`
	Ensure bool   `name:"ensure" help:"With --probe: create the sup dir and both lock files first."`
	Worker string `arg:"" name:"worker"`
}

type supSendCmd struct {
	Crew   string  `name:"crew"`
	Wait   *string `name:"wait" type:"optwait"`
	Worker string  `arg:"" optional:"" name:"worker"`
	Text   string  `arg:"" optional:"" name:"text"`
}

type supShowCmd struct {
	Crew   string `name:"crew"`
	Worker string `arg:"" optional:"" name:"worker"`
	Req    string `arg:"" optional:"" name:"req"`
}

type supRespondCmd struct {
	Crew        string   `name:"crew"`
	Digest      string   `name:"digest"`
	Reason      string   `name:"reason"`
	Answer      []string `name:"answer"`
	AnswersFile string   `name:"answers-file"`
	Worker      string   `arg:"" optional:"" name:"worker"`
	Req         string   `arg:"" optional:"" name:"req"`
	Verdict     string   `arg:"" optional:"" name:"verdict"`
}

type supStopCmd struct {
	Crew   string        `name:"crew"`
	Drain  bool          `name:"drain"`
	Grace  time.Duration `name:"grace"`
	Worker string        `arg:"" optional:"" name:"worker"`
}

type migrateCmd struct {
	Stop     migrateStopCmd     `cmd:"" name:"stop" help:"Kill a worker's windows and wait for its engine to exit."`
	Snapshot migrateSnapshotCmd `cmd:"" name:"snapshot" help:"Save a worker's uncommitted state as a patch."`
	Mark     migrateMarkCmd     `cmd:"" name:"mark" help:"Release a worker's branch to another host."`
}

type migrateStopCmd struct {
	Crew    *string `name:"crew"`
	Timeout int     `name:"timeout" default:"30"`
	Branch  string  `arg:"" name:"branch"`
}

type migrateSnapshotCmd struct {
	Crew   *string `name:"crew"`
	Branch string  `arg:"" name:"branch"`
}

type migrateMarkCmd struct {
	Crew   *string `name:"crew"`
	ToHost string  `name:"to-host"`
	Mode   string  `name:"mode"`
	Tip    string  `name:"tip"`
	Tree   string  `name:"tree"`
	Dir    string  `name:"dir"`
	Patch  string  `name:"patch"`
	Branch string  `arg:"" name:"branch"`
}

type decisionsCmd struct {
	JSON  bool    `name:"json"`
	Since *string `name:"since"`
	All   bool    `name:"all"`
}

// specLintCmd.Issue keeps each value whole; validate checks them as issue numbers.
type specLintCmd struct {
	Issue        []string `name:"issue" sep:"none"`
	NoHostChecks bool     `name:"no-host-checks"`
	JSON         bool     `name:"json"`
	Tier         string   `name:"tier"`
	File         string   `arg:"" optional:"" name:"file"`
}

type recallCmd struct {
	Repo  string `name:"repo"`
	Title string `name:"title"`
}

type repoMapCmd struct {
	Root     string   `name:"root"`
	Budget   *int     `name:"budget"`
	Seed     []string `name:"seed"`
	Spec     string   `name:"spec"`
	CacheDir string   `name:"cache-dir"`
	Out      string   `name:"out"`
}

type budgetCmd struct {
	Cap budgetCapCmd `cmd:"" name:"cap" help:"Set, clear or list the owner's per-engine dispatch ceiling."`
}

type budgetCapCmd struct {
	Target string `arg:"" optional:"" name:"target"`
	Value  string `arg:"" optional:"" name:"value"`
	Pace   *int   `name:"pace"`
}

type triageCmd struct {
	Small triageSmallCmd `cmd:"" name:"small" help:"Ask Clef whether an open issue is small and mechanical."`
}

type triageSmallCmd struct {
	Repo  string `name:"repo"`
	Issue string `arg:"" optional:"" name:"issue"`
}

type verifyCmd struct {
	Timeout string `name:"timeout"`
}

type reapCmd struct {
	Quiet   bool    `name:"quiet"`
	DryRun  bool    `name:"dry-run"`
	NoWait  bool    `name:"no-wait"`
	Fleet   bool    `name:"fleet"`
	JSON    bool    `name:"json"`
	Idle    *string `name:"idle"`
	Discard *string `name:"discard"`
	// StaleAfter is --stale-after.
	StaleAfter *string `name:"stale-after"`
}

type cleanupCmd struct {
	Fleet        bool    `name:"fleet"`
	List         bool    `name:"list"`
	JSON         bool    `name:"json"`
	PruneArchive bool    `name:"prune-archive"`
	Auto         bool    `name:"auto"`
	Ask          bool    `name:"ask"`
	DryRun       bool    `name:"dry-run"`
	Repo         *string `name:"repo"`
	OlderThan    *string `name:"older-than"`
}

type prWatchCmd struct {
	Repo     *string `name:"repo"`
	Timeout  *string `name:"timeout"`
	Interval *string `name:"interval"`
	PR       string  `arg:"" optional:"" name:"pr"`
}

type baseCmd struct {
	Ref bool `name:"ref" xor:"one" help:"Print only the base ref."`
	SHA bool `name:"sha" xor:"one" help:"Print only the merge-base sha."`
}

type ciCmd struct {
	Wait ciWaitCmd `cmd:"" name:"wait" help:"Block until a PR's required checks pass, fail or time out."`
}

type ciWaitCmd struct {
	Repo     *string  `name:"repo"`
	Timeout  *string  `name:"timeout"`
	Interval *string  `name:"interval"`
	Head     *string  `name:"head"`
	Ignore   []string `name:"ignore" sep:"none"`
	PR       string   `arg:"" optional:"" name:"pr"`
}

type mergeCmd struct {
	DryRun     bool     `name:"dry-run"`
	AllowNoCI  bool     `name:"allow-no-ci"`
	NoLedger   bool     `name:"no-ledger"`
	NoWait     bool     `name:"no-wait"`
	WaiveCheck []string `name:"waive-check" sep:"none"`
	Crew       *string  `name:"crew"`
	Policy     *string  `name:"policy"`
	Repo       *string  `name:"repo"`
	PR         string   `arg:"" optional:"" name:"pr"`
}

type followupsCmd struct {
	Entries *string `name:"entries"`
	Apply   bool    `name:"apply"`
	Draft   bool    `name:"draft"`
	Crew    *string `name:"crew"`
	Tracker *string `name:"tracker"`
	PR      string  `arg:"" optional:"" name:"pr"`
}

type roleWatchCmd struct {
	Role          string  `arg:"" optional:"" name:"role"`
	Pane          string  `name:"pane"`
	Branch        *string `name:"branch"`
	Engine        string  `name:"engine" default:"claude"`
	Interval      string  `name:"interval" default:"2"`
	DeferNotice   string  `name:"defer-notice" default:"60"`
	SubmitRetries string  `name:"submit-retries" default:"3"`
}

type stallWatchCmd struct {
	Target        string  `arg:"" optional:"" name:"target"`
	Pane          *string `name:"pane"`
	Engine        *string `name:"engine"`
	Grace         *string `name:"grace"`
	Interval      *string `name:"interval"`
	Stall         *string `name:"stall"`
	Window        *string `name:"window"`
	Idle          *string `name:"idle"`
	Dead          *string `name:"dead"`
	MaxLife       *string `name:"max-life"`
	Load          *string `name:"load"`
	Release       *string `name:"release"`
	BgWait        *string `name:"bg-wait"`
	Launch        *string `name:"launch"`
	Unread        *string `name:"unread"`
	RunawayHits   *string `name:"runaway-hits"`
	RunawayTokens *string `name:"runaway-tokens"`
	BudgetRefresh *string `name:"budget-refresh"`
	NoBudget      bool    `name:"no-budget"`
	NoNudge       bool    `name:"no-nudge"`
	Sup           bool    `name:"sup"`
}

type adoptCmd struct {
	Force    bool   `name:"force"`
	Reattach bool   `name:"reattach"`
	ID       string `arg:"" optional:"" name:"id"`
	PID      string `arg:"" optional:"" name:"pid"`
}

type gitBaselineCmd struct {
	Accept bool `name:"accept"`
}

// guardDirCmd is a git-guard op that takes the common dir and nothing else.
type guardDirCmd struct {
	Common string `arg:"" name:"common"`
}

type guardCheckCmd struct {
	Common string `arg:"" name:"common"`
	Gitdir string `arg:"" optional:"" name:"gitdir"`
}

type guardShowURLCmd struct {
	URL  string `arg:"" name:"url"`
	Mode string `arg:"" optional:"" name:"mode"`
}

type guardShowKeyCmd struct {
	Key string `arg:"" name:"key"`
}

type guardShowPairCmd struct {
	Key     string   `arg:"" name:"key"`
	Value   string   `arg:"" name:"value"`
	Aliases []string `arg:"" optional:"" name:"aliases"`
}

type guardCanonCmd struct {
	Root string `arg:"" name:"root"`
	Rec  string `arg:"" name:"rec"`
}

// gitGuardCmd's ops take paths and config text from worktree-git.sh, never a
// dash-led word: kong reads one as an unknown flag, the guard's usage line.
type gitGuardCmd struct {
	Check     guardCheckCmd    `cmd:"" name:"check"`
	CheckCwd  guardDirCmd      `cmd:"" name:"check-cwd"`
	Init      guardDirCmd      `cmd:"" name:"init"`
	Commondir guardDirCmd      `cmd:"" name:"commondir"`
	Pairs     guardDirCmd      `cmd:"" name:"pairs"`
	Union     guardDirCmd      `cmd:"" name:"union"`
	ShowURL   guardShowURLCmd  `cmd:"" name:"show-url"`
	ShowKey   guardShowKeyCmd  `cmd:"" name:"show-key"`
	ShowPair  guardShowPairCmd `cmd:"" name:"show-pair"`
	Canon     guardCanonCmd    `cmd:"" name:"canon"`
}

// refusal is the stderr line and exit status a typed subcommand's argv earned.
type refusal struct {
	msg  string
	code int
}

const (
	identityUsage     = "crew: identity <branch> [crew]"
	identityHashUsage = "crew: identity --hash <name>"
	identitySignature = "usage: crew identity <branch> [crew]"
	rateRootUsage     = "crew: rate --root needs a directory"
	gitBaselineUsage  = "usage: crew git-baseline [--accept]"
	remoteRunUsage    = "usage: crew remote-run --host H [--crew-scope] [--env K=V]... [--spec-file F] [--migrate-dir D] -- <argv>..."
	dispatchRowUsage  = "usage: crew dispatch-row --session S [--crew ID]"
	peerClaimsUsage   = "usage: crew peer-claims <issue>"
	decideUsage       = `usage: crew decide "<text>"`
	decisionsUsage    = "usage: crew decisions [--json] [--since <ms|duration> | --all]"
	classUsage        = "usage: crew class revert <engine> <class> | crew class promote <engine> <class> <id>"
	trialUsage        = "usage: crew trial start <engine> <tier> --cohort k=v,... --arms <class>,<class> [--per-arm N] [--max-days D] [--repo] | crew trial stop <id> | crew trial status [<id>] [--json]"
	routeUsage        = "usage: crew route promote <engine> <tier> <cohort> <class> [--repo] | crew route revert <engine> <tier> <cohort> [--repo]"
	migrateUsage      = "usage: crew migrate stop [--crew C] <branch> [--timeout S] | crew migrate snapshot [--crew C] <branch> | crew migrate mark [--crew C] <branch> --to-host H --mode coop|now --tip T --tree S --dir D [--patch P]"
	verifyUsage       = "usage: crew verify [--timeout <duration>]"
	recallUsage       = recall.Usage
	repoMapUsage      = repomap.Usage
	triageUsage       = clef.Usage
	budgetUsage       = budgetcap.Usage
	specLintUsage     = "usage: crew spec-lint <file> [--issue N]... [--no-host-checks] [--tier <tier>]"
	indexUsage        = "usage: crew index add --crew <id> | crew index rebuild"
	gcUsage           = "usage: crew gc [--dry-run]"
	baseUsage         = "usage: crew base [--ref | --sha]"
	ciUsage           = "usage: crew ci wait <N> [--repo owner/name] [--timeout D] [--interval D] [--head SHA] [--ignore NAME]..."
	supUsage          = "usage: crew sup <run|status|send|interrupt|show|respond|approver|pause|resume|stop> ... (crew sup --help)"
)

// wording is how one subcommand phrases the two grammar failures kong reports
// by prefix: the offending token is handed in bare. A subcommand with one usage
// line for every grammar failure sets all instead.
type wording struct {
	unknownFlag func(flag string) string
	extra       func(word string) string
	all         string
	code        int
}

// plain builds the `crew: <sub>: …` phrasing the arms without a custom one share.
func plain(sub string) wording {
	return wording{
		unknownFlag: func(f string) string { return fmt.Sprintf("crew: %s: unknown flag '%s'", sub, f) },
		extra:       func(w string) string { return fmt.Sprintf("crew: %s: unexpected argument '%s'", sub, w) },
		code:        exitFailure,
	}
}

// hostsCmd is `crew hosts`: the cached host map, its refresh, or the per-host
// probe the refresh runs over ssh.
type hostsCmd struct {
	JSON    bool     `name:"json" help:"Print the map as JSON."`
	Refresh bool     `name:"refresh" help:"Probe every host and rewrite the cache."`
	Quiet   bool     `name:"quiet" help:"With --refresh, print nothing."`
	Probe   bool     `name:"probe" help:"Probe this host and print one JSON doc (run over ssh by --refresh)."`
	Repo    []string `name:"repo" sep:"none" help:"With --probe, an absolute repo path to check."`
}

const hostsUsage = "usage: crew hosts [--json] [--refresh [--quiet]]"

// usageWording is plain with the usage line appended to each grammar failure.
func usageWording(sub, usage string) wording {
	return wording{
		unknownFlag: func(f string) string { return fmt.Sprintf("crew: %s: unknown flag '%s' (%s)", sub, f, usage) },
		extra:       func(w string) string { return fmt.Sprintf("crew: %s: unexpected argument '%s' (%s)", sub, w, usage) },
		code:        exitRemoteUsage,
	}
}

var wordings = map[string]wording{
	"where": {
		unknownFlag: func(f string) string {
			return fmt.Sprintf("crew: where: unknown flag '%s' (%s)", f, where.Usage)
		},
		extra: func(string) string { return "crew: where: one target only (" + where.Usage + ")" },
		code:  exitFailure,
	},
	"resolve-target": {
		unknownFlag: func(f string) string { return fmt.Sprintf("crew: resolve-target: unknown flag '%s'", f) },
		extra:       func(string) string { return "crew: resolve-target: one target only" },
		code:        exitFailure,
	},
	"identity": {
		unknownFlag: func(f string) string {
			return fmt.Sprintf("crew: identity: unknown flag '%s' (%s)", f, identitySignature)
		},
		extra: func(string) string { return identityUsage },
		code:  exitFailure,
	},
	"sessions": {
		unknownFlag: func(string) string { return sessionsUsage },
		extra:       func(string) string { return sessionsUsage },
		code:        exitFailure,
	},
	"crews": {
		unknownFlag: func(f string) string { return fmt.Sprintf("crew: crews: unknown arg '%s'", f) },
		extra:       func(w string) string { return fmt.Sprintf("crew: crews: unknown arg '%s'", w) },
		code:        exitUsage,
	},
	"status": {
		unknownFlag: func(f string) string {
			return fmt.Sprintf("crew: status: unknown arg '%s' (use -- before a detail that starts with dashes)", f)
		},
		extra: func(w string) string { return fmt.Sprintf("crew: status: unexpected argument '%s'", w) },
		code:  exitFailure,
	},
	"flag": {
		unknownFlag: func(f string) string {
			return fmt.Sprintf("crew: flag: unknown arg '%s' (use -- before a detail that starts with dashes)", f)
		},
		extra: func(w string) string { return fmt.Sprintf("crew: flag: unexpected argument '%s'", w) },
		code:  exitFailure,
	},
	"reply": {
		unknownFlag: func(f string) string {
			return fmt.Sprintf("crew: reply: unknown arg '%s' (use -- before a body that starts with dashes)", f)
		},
		extra: func(w string) string { return fmt.Sprintf("crew: reply: unexpected argument '%s'", w) },
		code:  exitFailure,
	},
	"hold":  {all: hold.Usage, code: exitFailure},
	"class": {all: classUsage, code: exitFailure},
	"trial": {all: trialUsage, code: exitFailure},
	"ci":    {all: ciUsage, code: exitFailure},
	"base":  {all: baseUsage, code: exitFailure},
	"route": {all: routeUsage, code: exitFailure},
	"hold add": {
		unknownFlag: func(f string) string { return fmt.Sprintf("crew: hold add: unknown arg '%s'", f) },
		extra:       func(w string) string { return fmt.Sprintf("crew: hold add: unknown arg '%s'", w) },
		code:        exitFailure,
	},
	"hold list":    {all: hold.ListUsage, code: exitFailure},
	"hold due":     {all: hold.DueUsage, code: exitFailure},
	"hold park":    {all: hold.ParkUsage, code: exitFailure},
	"hold release": {all: hold.ReleaseUsage, code: exitFailure},
	"queue":        {all: queue.Usage, code: exitFailure},
	"queue add": {
		unknownFlag: func(f string) string {
			return fmt.Sprintf("crew: queue add: unknown arg '%s' (usage: %s)", f, strings.TrimPrefix(queue.AddUsage, "crew: "))
		},
		extra: func(w string) string {
			return fmt.Sprintf("crew: queue add: unknown arg '%s' (usage: %s)", w, strings.TrimPrefix(queue.AddUsage, "crew: "))
		},
		code: exitFailure,
	},
	"queue list":     {all: queue.ListUsage, code: exitFailure},
	"queue drop":     {all: queue.DropUsage, code: exitFailure},
	"policy":         {all: policy.Usage, code: exitFailure},
	"policy set":     {all: policy.SetUsage, code: exitFailure},
	"policy clear":   {all: policy.ClearUsage, code: exitFailure},
	"policy show":    {all: policy.ShowUsage, code: exitFailure},
	"policy list":    {all: policy.ListUsage, code: exitFailure},
	"policy propose": {all: policy.ProposeUsage, code: exitFailure},
	"policy accept":  {all: policy.AcceptUsage, code: exitFailure},
	"policy attach":  {all: policy.AttachUsage, code: exitFailure},
	"policy detach":  {all: policy.DetachUsage, code: exitFailure},
	"notes":          {all: notes.Usage, code: exitFailure},
	"notes set":      {all: notes.SetUsage, code: exitFailure},
	"notes show":     {all: notes.ShowUsage, code: exitFailure},
	"nudge": {
		unknownFlag: func(f string) string {
			return fmt.Sprintf("crew: nudge: unknown flag '%s' (usage: %s)", f, nudge.Usage)
		},
		extra: func(string) string { return "crew: nudge: one target only (usage: " + nudge.Usage + ")" },
		code:  exitFailure,
	},
	"overseer":         {all: overseer.MsgUsage, code: exitFailure},
	"overseer msg":     {all: overseer.MsgUsage, code: exitFailure},
	"overseer status":  {all: overseer.StatusUsage, code: exitFailure},
	"overseer deliver": {all: overseer.DeliverUsage, code: exitFailure},
	"overseer trust":   {all: overseer.TrustUsage, code: exitFailure},
	"sup":              {all: supUsage, code: exitUsage},
	"migrate":          {all: migrateUsage, code: exitFailure},
	"index":            {all: indexUsage, code: exitFailure},
	"index add":        {all: indexUsage, code: exitFailure},
	"index rebuild":    {all: indexUsage, code: exitFailure},
	"gc":               {all: gcUsage, code: exitFailure},
	"migrate stop":     {all: migrateUsage, code: exitFailure},
	"migrate snapshot": {all: migrateUsage, code: exitFailure},
	"migrate mark":     {all: migrateUsage, code: exitFailure},
	"await": {
		unknownFlag: func(f string) string { return fmt.Sprintf("crew: await: unknown arg '%s'", f) },
		extra:       func(w string) string { return fmt.Sprintf("crew: await: unknown arg '%s'", w) },
		code:        exitFailure,
	},
	"ask": {
		unknownFlag: func(f string) string { return fmt.Sprintf("crew: ask: unknown arg '%s'", f) },
		extra:       func(w string) string { return fmt.Sprintf("crew: ask: unknown arg '%s'", w) },
		code:        exitFailure,
	},
	"watch": {
		unknownFlag: func(f string) string { return fmt.Sprintf("crew: watch: unknown arg '%s'", f) },
		extra:       func(w string) string { return fmt.Sprintf("crew: watch: unknown arg '%s'", w) },
		code:        exitFailure,
	},
	"relay": {
		unknownFlag: func(f string) string { return fmt.Sprintf("crew: relay: unknown arg '%s'", f) },
		extra:       func(w string) string { return fmt.Sprintf("crew: relay: unknown arg '%s'", w) },
		code:        exitFailure,
	},
	"remote-run": {
		unknownFlag: func(f string) string {
			return fmt.Sprintf("crew: remote-run: unknown flag '%s' (%s)", f, remoteRunUsage)
		},
		extra: func(w string) string {
			return fmt.Sprintf("crew: remote-run: unexpected argument '%s' (%s)", w, remoteRunUsage)
		},
		code: exitRemoteUsage,
	},
	"remote-exec": {
		unknownFlag: func(f string) string { return fmt.Sprintf("crew: remote-exec: unknown flag '%s'", f) },
		extra:       func(w string) string { return fmt.Sprintf("crew: remote-exec: takes no arguments (got '%s')", w) },
		code:        exitRemoteUsage,
	},
	"dispatch-row": {
		unknownFlag: func(f string) string {
			return fmt.Sprintf("crew: dispatch-row: unknown flag '%s' (%s)", f, dispatchRowUsage)
		},
		extra: func(w string) string {
			return fmt.Sprintf("crew: dispatch-row: unexpected argument '%s' (%s)", w, dispatchRowUsage)
		},
		code: exitRemoteUsage,
	},
	"peer-sync": {
		unknownFlag: func(f string) string { return fmt.Sprintf("crew: peer-sync: unknown flag '%s'", f) },
		extra:       func(w string) string { return fmt.Sprintf("crew: peer-sync: takes no arguments (got '%s')", w) },
		code:        exitRemoteUsage,
	},
	"peer-claims": {
		unknownFlag: func(f string) string {
			return fmt.Sprintf("crew: peer-claims: unknown flag '%s' (%s)", f, peerClaimsUsage)
		},
		extra: func(w string) string {
			return fmt.Sprintf("crew: peer-claims: unexpected argument '%s' (%s)", w, peerClaimsUsage)
		},
		code: exitRemoteUsage,
	},
	"decide":    usageWording("decide", decideUsage),
	"decisions": usageWording("decisions", decisionsUsage),
	"spec-lint": {all: specLintUsage, code: exitRemoteUsage},
	"verify":    {all: verifyUsage, code: exitRemoteUsage},
	"recall":    {all: recallUsage, code: exitRemoteUsage},
	"repo-map":  {all: repoMapUsage, code: exitRemoteUsage},
	"triage":    {all: triageUsage, code: clef.ExitUsage},
	"budget":    {all: budgetUsage, code: exitFailure},
	"stream": {
		unknownFlag: func(f string) string { return fmt.Sprintf("crew: stream: unknown arg '%s'", f) },
		extra:       func(w string) string { return fmt.Sprintf("crew: stream: unknown arg '%s'", w) },
		code:        exitUsage,
	},
	"fleet stream": {
		unknownFlag: func(f string) string { return fmt.Sprintf("crew: fleet stream: unknown arg '%s'", f) },
		extra:       func(w string) string { return fmt.Sprintf("crew: fleet stream: unknown arg '%s'", w) },
		code:        exitUsage,
	},
	"fleet watch": {
		unknownFlag: func(f string) string { return fmt.Sprintf("crew: fleet watch: unknown arg '%s'", f) },
		extra:       func(w string) string { return fmt.Sprintf("crew: fleet watch: unknown arg '%s'", w) },
		code:        exitUsage,
	},
	"hosts":  usageWording("hosts", hostsUsage),
	"roster": plain("roster"),
	"report": plain("report"),
	"retro":  {all: retro.Usage, code: exitFailure},
	"soak":   {all: soak.Usage, code: exitFailure},
	"rate":   {all: rate.Usage, code: exitFailure},
	"fleet":  {all: fleet.Usage, code: exitFailure},
	// fleet load answers 3 for a refusal, so its grammar errors stay 1.
	"fleet load":   {all: fleet.LoadUsage, code: exitFailure},
	"fleet status": {all: fleet.StatusUsage, code: exitFailure},
	"fleet queue":  {all: fleet.QueueUsage, code: exitFailure},
	"fleet prio":   {all: fleet.PrioUsage, code: exitFailure},
	// stack.Usage ends in the newline run adds back.
	"stack": {all: strings.TrimSuffix(stack.Usage, "\n"), code: exitFailure},
	"roster-render": {
		unknownFlag: func(f string) string { return "crew: roster-render: unknown arg '" + f + "'" },
		extra:       func(w string) string { return "crew: roster-render: unknown arg '" + w + "'" },
		code:        exitUsage,
	},
	"inbox":      plain("inbox"),
	"peek":       plain("peek"),
	"register":   plain("register"),
	"deregister": plain("deregister"),
	"init":       plain("init"),
	"log":        plain("log"),
	"adopt":      plain("adopt"),
	"pr-watch": {
		unknownFlag: func(f string) string { return fmt.Sprintf("pr-watch: unknown arg '%s'", f) },
		extra:       func(w string) string { return fmt.Sprintf("pr-watch: unknown arg '%s'", w) },
		code:        exitFailure,
	},
	"merge": {
		unknownFlag: func(f string) string { return fmt.Sprintf("crew: merge: unknown flag '%s' (%s)", f, merge.Usage) },
		extra: func(w string) string {
			return fmt.Sprintf("crew: merge: unexpected argument '%s' (%s)", w, merge.Usage)
		},
		code: exitFailure,
	},
	"cleanup": {
		unknownFlag: func(f string) string { return fmt.Sprintf("crew: cleanup: unknown flag '%s' (%s)", f, cleanup.Usage) },
		extra: func(w string) string {
			return fmt.Sprintf("crew: cleanup: unexpected argument '%s' (%s)", w, cleanup.Usage)
		},
		code: exitFailure,
	},
	"followups": {
		unknownFlag: func(f string) string {
			return fmt.Sprintf("crew: followups: unknown flag '%s' (%s)", f, followups.Usage)
		},
		extra: func(w string) string {
			return fmt.Sprintf("crew: followups: unexpected argument '%s' (%s)", w, followups.Usage)
		},
		code: exitFailure,
	},
	"stall-watch": {
		unknownFlag: func(f string) string { return fmt.Sprintf("crew: stall-watch: unknown arg '%s'", f) },
		extra:       func(w string) string { return fmt.Sprintf("crew: stall-watch: unknown arg '%s'", w) },
		code:        exitFailure,
	},
	"role-watch": {
		unknownFlag: func(f string) string { return fmt.Sprintf("dispatch: --role-watch: unexpected argument '%s'", f) },
		extra:       func(w string) string { return fmt.Sprintf("dispatch: --role-watch: unexpected argument '%s'", w) },
		code:        exitFailure,
	},
	"git-baseline": {all: gitBaselineUsage, code: exitFailure},
	"git-guard":    {all: gitguard.GuardUsage, code: exitUsage},
	"reap": {
		unknownFlag: reapUnknown,
		extra:       reapUnknown,
		code:        exitFailure,
	},
}

func reapUnknown(tok string) string {
	return "crew: reap takes --quiet, --dry-run, --no-wait, --fleet, --json, --idle S, --stale-after S and --discard BRANCH (got '" + tok + "')"
}

// kongRefusal maps kong's error for the refusal key (a subcommand, or `hold <action>`
// and `fleet stream`) onto the subcommand's wording. The two
// prefixes are kong's own text, pinned by TestKongErrorClassification; anything
// else (a bad bool value) keeps kong's sentence under the subcommand's name.
func kongRefusal(sub string, err error) *refusal {
	w, ok := wordings[sub]
	if !ok {
		w = plain(sub)
	}
	text := err.Error()
	// kong appends a suggestion to some of its messages.
	text, _, _ = strings.Cut(text, ", did you mean")
	// A trailing --root binds no value, unlike the *string flags, which bind "".
	if sub == "rate" && strings.HasPrefix(text, "--root: missing value") {
		return &refusal{rateRootUsage, exitFailure}
	}
	// A trailing --after binds no value either: it is a slice, not a *string.
	if sub == "queue add" && strings.HasPrefix(text, "--after: missing value") {
		return &refusal{"crew: --after needs a value", exitFailure}
	}
	if w.all != "" {
		return &refusal{w.all, w.code}
	}
	if flag, ok := strings.CutPrefix(text, "unknown flag "); ok {
		return &refusal{w.unknownFlag(flag), w.code}
	}
	if word, ok := strings.CutPrefix(text, "unexpected argument "); ok {
		return &refusal{w.extra(word), w.code}
	}
	return &refusal{fmt.Sprintf("crew: %s: %s", sub, text), w.code}
}

// optWaitMapper binds `--wait`: a value only when `--wait=V`, or the next
// token is all digits, as the old arm took it. Any other next token, a flag
// or a word, stays for kong, and a bare `--wait` binds "" (the default wait).
func optWaitMapper(ctx *kong.DecodeContext, target reflect.Value) error {
	v := ""
	switch t := ctx.Scan.Peek(); {
	case t.Type == kong.FlagValueToken:
		v = ctx.Scan.Pop().String()
	case t.Type == kong.UntypedToken && ascii.IsDigits(t.String()):
		v = ctx.Scan.Pop().String()
	}
	target.Set(reflect.ValueOf(&v))
	return nil
}

// given is a *string flag that was passed with an empty or missing value.
func given(s *string) bool { return s != nil && *s == "" }

// crewNaming refuses a --crew with no value, or one that names a different crew
// than the positional.
func crewNaming(flag *string, positional string) *refusal {
	switch {
	case given(flag):
		return &refusal{"crew: --crew needs a value", exitFailure}
	case flag != nil && positional != "" && *flag != positional:
		return &refusal{"crew: conflicting crew ids", exitFailure}
	}
	return nil
}

// validSinceMS is a millisecond cursor: digits only, within int64.
func validSinceMS(s string) bool {
	_, err := strconv.ParseInt(s, 10, 64)
	return err == nil && ascii.IsDigits(s)
}

// validate is each subcommand's semantic checks. They run after kong's grammar
// errors, in a fixed order rather than argv position.
func validate(sub string, r *root) *refusal {
	fail := func(msg string) *refusal { return &refusal{msg, exitFailure} }
	switch sub {
	case "role-watch":
		c := r.RoleWatch
		for _, f := range []struct{ name, val string }{
			{"--engine", c.Engine}, {"--interval", c.Interval},
			{"--defer-notice", c.DeferNotice}, {"--submit-retries", c.SubmitRetries},
		} {
			if f.val == "" {
				return fail("dispatch: --role-watch: " + f.name + " needs a value")
			}
		}
		if given(c.Branch) {
			return fail("dispatch: --role-watch: --branch needs a value")
		}
	case "crews":
		c := r.Crews
		if !c.Legacy && (c.AllRepos || c.Host != "" || c.AllHosts) {
			return &refusal{"crew: crews: --all-repos, --host and --all-hosts need --legacy", exitUsage}
		}
		if c.Host != "" && !remote.HostNameRe.MatchString(c.Host) {
			return &refusal{"crew: crews: invalid host name '" + c.Host + "'", exitUsage}
		}
	case "where":
		c := r.Where
		if given(c.Crew) {
			return fail("crew: where: --crew needs an id (" + where.Usage + ")")
		}
		if c.Home {
			if c.Log || c.Dir || c.JSON {
				return fail("crew: where: --home excludes --log, --dir and --json (" + where.Usage + ")")
			}
			if c.Target != "" {
				return fail("crew: where: --home takes no target (" + where.Usage + ")")
			}
			return nil
		}
		if c.JSON {
			if c.Log || c.Dir {
				return fail("crew: where: --json excludes --log and --dir (" + where.Usage + ")")
			}
			if c.Target != "" {
				return fail("crew: where: --json takes no target (" + where.Usage + ")")
			}
			return nil
		}
		if c.Log || c.Dir {
			if c.Log && c.Dir || c.Target != "" {
				return fail("crew: where: --log and --dir take no target (" + where.Usage + ")")
			}
			return nil
		}
		if c.Target == "" {
			return fail("crew: where: " + where.Usage)
		}
	case "resolve-target":
		c := r.Resolve
		if given(c.Crew) {
			return fail("crew: resolve-target: --crew needs an id")
		}
		if c.Target == "" {
			return fail(resolve.Usage)
		}
	case "identity":
		c := r.Identity
		if c.Hash != nil {
			if *c.Hash == "" {
				return fail(identityHashUsage)
			}
			return nil
		}
		if given(c.CrewFlag) {
			return fail("crew: identity: --crew needs an id")
		}
		if c.Occupied && c.Branch != "" {
			return &refusal{"crew: identity: --occupied takes no branch", exitOpen}
		}
		if c.Branch == "" && !c.Occupied {
			return fail(identityUsage)
		}
	case "sessions":
		c := r.Sessions
		if given(c.Crew) {
			return fail("crew: --crew needs a value")
		}
		if c.Branch == "" {
			return fail(sessionsUsage)
		}
	case "log", "roster":
		flag, pos := r.Log.CrewFlag, r.Log.Crew
		if sub == "roster" {
			flag, pos = r.Roster.CrewFlag, r.Roster.Crew
		}
		if ref := crewNaming(flag, pos); ref != nil {
			return ref
		}
	case "inbox":
		c := r.Inbox
		if ref := crewNaming(c.CrewFlag, c.Crew); ref != nil {
			return ref
		}
		// Only a worker id promises a session: a branch-only one matches no message
		// the caller could be waiting for, and #290's marks are per session.
		if strings.HasPrefix(c.Agent, "worker:") && !bus.IsSessionID(c.Agent) {
			return fail(fmt.Sprintf(
				"crew: inbox: '%s' has no session suffix — pass the session id ($CREW_WORKER_ID); a branch-only worker id matches no message", c.Agent))
		}
		if given(c.Since) {
			return fail("crew: --since needs a value")
		}
		if given(c.From) {
			return fail("crew: --from needs a value")
		}
		// Marks exist only for a session; the suffix check above covers any worker id.
		if c.Undelivered && !strings.HasPrefix(c.Agent, "worker:") {
			return fail("crew: inbox: --undelivered needs a worker session id ($CREW_WORKER_ID)")
		}
	case "peek":
		c := r.Peek
		if ref := crewNaming(c.CrewFlag, c.Crew); ref != nil {
			return ref
		}
		// Marks exist only for a session: a branch-only id or a non-worker has none.
		if !strings.HasPrefix(c.Agent, "worker:") || !bus.IsSessionID(c.Agent) {
			return fail("crew: peek: needs a worker session id ($CREW_WORKER_ID)")
		}
	case "reap":
		c := r.Reap
		if given(c.Idle) {
			return fail("crew: --idle needs a value in seconds")
		}
		if given(c.Discard) {
			return fail("crew: --discard needs a branch")
		}
		if c.Idle != nil && !ascii.IsDigits(*c.Idle) {
			return fail("crew: --idle must be a non-negative integer number of seconds")
		}
		if given(c.StaleAfter) {
			return fail("crew: --stale-after needs a value in seconds")
		}
		if c.StaleAfter != nil && !ascii.IsDigits(*c.StaleAfter) {
			return fail("crew: --stale-after must be a non-negative integer number of seconds")
		}
		if c.Fleet && c.Discard != nil {
			return fail("crew: reap: --discard cannot be combined with --fleet")
		}
		if c.JSON && !c.DryRun {
			return fail("crew: reap: --json needs --dry-run")
		}
		if c.JSON && c.Discard != nil {
			return fail("crew: reap: --json cannot be combined with --discard")
		}
	case "reply":
		if given(r.Reply.Crew) {
			return fail("crew: --crew needs a value")
		}
	case "nudge":
		c := r.Nudge
		if given(c.Crew) {
			return fail("crew: nudge: --crew needs an id (usage: " + nudge.Usage + ")")
		}
		if _, ok := nudge.NewRequest("", c.Target, c.Wait); !ok {
			return fail("crew: nudge: one target only (usage: " + nudge.Usage + ")")
		}
	case "await":
		c := r.Await
		for _, f := range []struct {
			name string
			v    *string
		}{{"--from", c.From}, {"--timeout", c.Timeout}, {"--interval", c.Interval}} {
			if given(f.v) {
				return fail(fmt.Sprintf("crew: %s needs a value", f.name))
			}
		}
	case "ask":
		c := r.Ask
		for _, f := range []struct {
			name string
			v    *string
		}{{"--timeout", c.Timeout}, {"--interval", c.Interval}} {
			if given(f.v) {
				return fail(fmt.Sprintf("crew: %s needs a value", f.name))
			}
		}
	case "watch":
		c := r.Watch
		for _, f := range []struct {
			name string
			v    *string
		}{{"--since", c.Since}, {"--states", c.States}, {"--timeout", c.Timeout}, {"--interval", c.Interval}, {"--crew", c.Crew}} {
			if given(f.v) {
				return fail(fmt.Sprintf("crew: %s needs a value", f.name))
			}
		}
	case "relay":
		c := r.Relay
		for _, f := range []struct {
			name string
			v    *string
		}{{"--since", c.Since}, {"--states", c.States}, {"--interval", c.Interval}, {"--heartbeat", c.Heartbeat}, {"--crew", c.Crew}} {
			if given(f.v) {
				return fail(fmt.Sprintf("crew: %s needs a value", f.name))
			}
		}
	case "remote-run":
		if h := r.RemoteRun.Host; h == nil || *h == "" {
			return &refusal{remoteRunUsage, exitRemoteUsage}
		}
	case "dispatch-row":
		c := r.DispatchRow
		if given(c.Crew) || c.Session == nil || *c.Session == "" {
			return &refusal{dispatchRowUsage, exitRemoteUsage}
		}
	case "peer-claims":
		if n := r.PeerClaims.Issue; n == "" || strings.Trim(n, "0123456789") != "" {
			return &refusal{peerClaimsUsage, exitRemoteUsage}
		}
	case "decide":
		if r.Decide.Text == "" {
			return &refusal{decideUsage, exitRemoteUsage}
		}
	case "decisions":
		c := r.Decisions
		if _, ok := parseSince(c.Since, time.Now()); !ok || (c.All && c.Since != nil) {
			return &refusal{decisionsUsage, exitRemoteUsage}
		}
	case "spec-lint":
		c := r.SpecLint
		if c.File == "" || slices.ContainsFunc(c.Issue, func(n string) bool { _, ok := speclint.ParseIssue(n); return !ok }) ||
			(c.Tier != "" && !slices.Contains([]string{"trivial", "standard", "deep"}, c.Tier)) {
			return &refusal{specLintUsage, exitRemoteUsage}
		}
	case "recall":
		if !recall.ValidRepo(r.Recall.Repo) || strings.TrimSpace(r.Recall.Title) == "" {
			return &refusal{recallUsage, exitRemoteUsage}
		}
	case "budget":
		c := r.Budget.Cap
		listing := c.Target == "" || c.Target == "list"
		if (listing && (c.Value != "" || c.Pace != nil)) || (!listing && c.Value == "") {
			return &refusal{budgetUsage, exitFailure}
		}
	case "triage":
		if r.Triage.Small.Issue == "" {
			return &refusal{triageUsage, clef.ExitUsage}
		}
	case "repo-map":
		if b := r.RepoMap.Budget; b != nil && *b <= 0 {
			return &refusal{repoMapUsage, exitRemoteUsage}
		}
	case "verify":
		if t := r.Verify.Timeout; t != "" {
			if d, err := time.ParseDuration(t); err != nil || d <= 0 {
				return &refusal{verifyUsage, exitRemoteUsage}
			}
		}
	case "hold add":
		c := r.Hold.Add
		for _, f := range []struct {
			name string
			v    *string
		}{
			{"--engine", c.Engine}, {"--window", c.Window}, {"--resets-at", c.ResetsAt},
			{"--agent", c.Agent}, {"--ref", c.Ref}, {"--branch", c.Branch},
			{"--tier", c.Tier}, {"--model", c.Model}, {"--effort", c.Effort},
			{"--plan", c.Plan}, {"--mcp", c.MCP}, {"--shape", c.Shape},
			{"--spec", c.Spec}, {"--prio", c.Prio}, {"--crew", c.Crew},
		} {
			if given(f.v) {
				return fail(fmt.Sprintf("crew: %s needs a value", f.name))
			}
		}
		if len(c.Title) > 0 && c.Title[0] == "--" {
			return fail("crew: hold add: unknown arg '--'")
		}
	case "hold list", "hold due", "hold park", "hold release":
		var crew *string
		switch sub {
		case "hold list":
			crew = r.Hold.List.Crew
		case "hold due":
			crew = r.Hold.Due.Crew
		case "hold park":
			crew = r.Hold.Park.Crew
		default:
			if r.Hold.Release.ID == "" {
				return fail(hold.ReleaseUsage)
			}
			crew = r.Hold.Release.Crew
		}
		if given(crew) {
			return fail("crew: --crew needs a value")
		}
		if due := r.Hold.Due; sub == "hold due" && due.WithParked && !due.JSON {
			return fail(hold.DueUsage)
		}
	case "queue add":
		c := r.Queue.Add
		for _, f := range []struct {
			name string
			v    *string
		}{{"--ref", c.Ref}, {"--branch", c.Branch}, {"--crew", c.Crew}} {
			if given(f.v) {
				return fail(fmt.Sprintf("crew: %s needs a value", f.name))
			}
		}
		if slices.Contains(c.After, "") {
			return fail("crew: --after needs a value")
		}
		if len(c.Title) > 0 && c.Title[0] == "--" {
			return fail("crew: queue add: unknown arg '--'")
		}
	case "queue list", "queue drop":
		crew := r.Queue.List.Crew
		if sub == "queue drop" {
			if r.Queue.Drop.ID == "" {
				return fail(queue.DropUsage)
			}
			crew = r.Queue.Drop.Crew
		}
		if given(crew) {
			return fail("crew: --crew needs a value")
		}
	case "policy set":
		if c := r.Policy.Set; c.Name == "" || c.Text == "" {
			return fail(policy.SetUsage)
		}
	case "policy clear":
		if r.Policy.Clear.Name == "" {
			return fail(policy.ClearUsage)
		}
	case "policy show":
		if r.Policy.Show.Name == "" {
			return fail(policy.ShowUsage)
		}
	case "policy list":
		c := r.Policy.List
		if ref := crewNaming(c.CrewFlag, ""); ref != nil {
			return ref
		}
		if c.JSON && c.Brief {
			return fail(policy.ListUsage)
		}
	case "policy propose":
		if c := r.Policy.Propose; c.Name == "" || c.Text == "" {
			return fail(policy.ProposeUsage)
		}
	case "policy accept":
		if len(r.Policy.Accept.IDs) == 0 {
			return fail(policy.AcceptUsage)
		}
		for _, d := range r.Policy.Accept.Repo {
			if given(d) {
				return fail(policy.AcceptUsage)
			}
		}
	case "policy attach":
		c := r.Policy.Attach
		if c.Preset == "" || given(c.Until) {
			return fail(policy.AttachUsage)
		}
		for _, d := range c.Repo {
			if given(d) {
				return fail(policy.AttachUsage)
			}
		}
	case "policy detach":
		c := r.Policy.Detach
		if c.Preset == "" {
			return fail(policy.DetachUsage)
		}
		for _, d := range c.Repo {
			if given(d) {
				return fail(policy.DetachUsage)
			}
		}
	case "notes set":
		if r.Notes.Set.Path == "" {
			return fail(notes.SetUsage)
		}
		if given(r.Notes.Set.Crew) {
			return fail("crew: --crew needs a value")
		}
	case "notes show":
		if given(r.Notes.Show.Crew) {
			return fail("crew: --crew needs a value")
		}
	case "rate":
		if !r.Rate.Advise && len(r.Rate.Args) > 0 {
			return fail(rate.Usage)
		}
		for _, d := range r.Rate.Root {
			if given(d) {
				return fail(rateRootUsage)
			}
		}
	case "stream":
		c := r.Stream
		for _, f := range append(c.valueFlags(), valueFlag{"--reap-every", c.ReapEvery}) {
			if given(f.v) {
				return &refusal{fmt.Sprintf("crew: %s needs a value", f.name), exitUsage}
			}
		}
	case "fleet":
		if given(r.Fleet.Table.Crew) {
			return fail(fleet.Usage)
		}
	case "fleet load":
		c := r.Fleet.Load
		if t := r.Fleet.Table; t.All || t.JSON || t.Crew != nil {
			return fail(fleet.LoadUsage)
		}
		if (c.Budget != nil && *c.Budget < 0) || c.Add < 0 || slices.Contains(c.Own, "") {
			return fail(fleet.LoadUsage)
		}
	case "fleet status":
		if t := r.Fleet.Table; t.All || t.JSON || t.Crew != nil {
			return fail(fleet.StatusUsage)
		}
		if m := r.Fleet.Status.MaxAge; m != nil && *m < 0 {
			return fail(fleet.StatusUsage)
		}
	case "fleet queue":
		c := r.Fleet.Queue
		if t := r.Fleet.Table; t.All || t.JSON || t.Crew != nil {
			return fail(fleet.QueueUsage)
		}
		if (c.Admit != nil && *c.Admit < 1) || (c.Admit == nil && (c.Hold != nil || len(c.Own) > 0)) ||
			slices.Contains(c.Own, "") || given(c.Hold) || given(c.Crew) {
			return fail(fleet.QueueUsage)
		}
	case "fleet prio":
		c := r.Fleet.Prio
		if t := r.Fleet.Table; t.All || t.JSON || t.Crew != nil || c.Repo == "" || c.N == "" {
			return fail(fleet.PrioUsage)
		}
	case "fleet stream":
		// `fleet --all stream` selects the lane with the table's flags bound.
		if t := r.Fleet.Table; t.All || t.JSON || t.Crew != nil {
			return fail(fleet.Usage)
		}
		c := r.Fleet.Stream
		if c.ReapEvery != nil {
			return &refusal{"crew: fleet stream: --reap-every is not supported — the fleet lane does not reap (each repo's own stream or dispatch does)", exitUsage}
		}
		for _, f := range append(c.valueFlags(), valueFlag{"--rediscover", c.Rediscover}) {
			if given(f.v) {
				return &refusal{fmt.Sprintf("crew: %s needs a value", f.name), exitUsage}
			}
		}
	case "fleet watch":
		if t := r.Fleet.Table; t.All || t.JSON || t.Crew != nil {
			return fail(fleet.Usage)
		}
		c := r.Fleet.Watch
		for _, f := range []valueFlag{{"--crew", c.Crew}, {"--timeout", c.Timeout}, {"--states", c.States}} {
			if given(f.v) {
				return &refusal{fmt.Sprintf("crew: %s needs a value", f.name), exitUsage}
			}
		}
	case "merge":
		c := r.Merge
		if c.PR == "" || given(c.Crew) || given(c.Policy) || given(c.Repo) {
			return fail(merge.Usage)
		}
	case "sup respond":
		if c := r.Sup.Respond; len(c.Answer) > 0 && c.AnswersFile != "" {
			return &refusal{"crew: sup respond: --answer and --answers-file cannot be combined (" + supUsage + ")", exitUsage}
		}
		for _, a := range r.Sup.Respond.Answer {
			if k, _, ok := strings.Cut(a, "="); !ok || k == "" {
				return &refusal{fmt.Sprintf("crew: sup respond: --answer %q is not k=v (%s)", a, supUsage), exitUsage}
			}
		}
	case "overseer msg":
		if c := r.Overseer.Msg; c.Repo == "" || c.Crew == "" || c.Body == "" || given(c.Host) {
			return fail(overseer.MsgUsage)
		}
	case "overseer status":
		c := r.Overseer.Status
		if c.Origin == "" || (c.Since != nil && !validSinceMS(*c.Since)) {
			return fail(overseer.StatusUsage)
		}
	case "overseer deliver":
		if c := r.Overseer.Deliver; c.Origin == "" || c.Repo == "" || c.Crew == "" || c.Body == "" {
			return fail(overseer.DeliverUsage)
		}
	case "overseer trust":
		if r.Overseer.Trust.Pane == "" {
			return fail(overseer.TrustUsage)
		}
	case "register":
		c := r.Register
		if given(c.Visiting) {
			return fail("crew: register: --visiting needs an origin host (usage: crew register --visiting <origin-host>)")
		}
		if c.Visiting != nil && c.PID != "" {
			return fail("crew: register: --visiting takes no pid (usage: crew register --visiting <origin-host>)")
		}
	case "index add":
		if c := r.Index.Add; c.Crew == nil || *c.Crew == "" {
			return fail("crew: index: --crew needs an id (" + indexUsage + ")")
		}
	case "migrate stop":
		if c := r.Migrate.Stop; given(c.Crew) || c.Timeout < 0 {
			return fail(migrateUsage)
		}
	case "migrate snapshot":
		if given(r.Migrate.Snapshot.Crew) {
			return fail(migrateUsage)
		}
	case "migrate mark":
		if c := r.Migrate.Mark; given(c.Crew) || c.ToHost == "" || c.Mode == "" || c.Tip == "" || c.Tree == "" || c.Dir == "" {
			return fail(migrateUsage)
		}
	case "cleanup":
		c := r.Cleanup
		if given(c.Repo) || given(c.OlderThan) || (c.Fleet && c.Repo != nil) || (!c.PruneArchive && !c.Auto && c.OlderThan != nil) ||
			(c.DryRun && !c.Auto) || (c.Auto && (c.PruneArchive || c.Repo != nil || c.List || c.JSON)) ||
			(c.PruneArchive && (c.Fleet || c.Repo != nil || c.List || c.JSON)) ||
			(c.Ask && (c.List || c.JSON || c.PruneArchive || c.Auto || c.DryRun || c.OlderThan != nil)) {
			return fail(cleanup.Usage)
		}
		if c.OlderThan != nil {
			if _, err := cleanup.ParseAge(*c.OlderThan); err != nil {
				return fail("crew: cleanup: " + err.Error())
			}
		}
	case "followups":
		c := r.Followups
		if c.PR == "" || given(c.Entries) || given(c.Crew) || given(c.Tracker) || (c.Entries == nil && !c.Draft) ||
			(c.Draft && (c.Entries != nil || c.Apply || c.Tracker != nil)) || (!c.Draft && c.Crew != nil) ||
			(c.Tracker != nil && *c.Tracker != "github" && *c.Tracker != "linear") {
			return fail(followups.Usage)
		}
	case "stack":
		c := r.Stack
		if (c.Cut.Child == "" && c.Align.Top == "") || (c.Cut.Oid != "" && !c.Cut.Record) {
			return fail(strings.TrimSuffix(stack.Usage, "\n"))
		}
	case "roster-render":
		c := r.RosterRender
		for _, f := range []struct {
			name string
			v    *string
		}{
			{"--crew", c.Crew}, {"--pane", c.Pane}, {"--interval", c.Interval}, {"--quiet", c.Quiet}, {"--legend", c.Legend},
			{"--orientation", c.Orientation},
			{"--px", c.Px}, {"--select", c.Select}, {"--select-repo", c.SelectRepo}, {"--out", c.Out},
			{"--zoom", c.Zoom}, {"--center", c.Center}, {"--frames", c.Frames},
		} {
			if given(f.v) {
				return &refusal{fmt.Sprintf("crew: %s needs a value", f.name), exitUsage}
			}
		}
	}
	return nil
}

// str is a *string flag's value, "" when absent.
func str(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
