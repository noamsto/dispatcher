package sup

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/proc"
	"github.com/noamsto/dispatcher/crew/internal/remote"
	"github.com/noamsto/dispatcher/crew/internal/sup/approver"
	"github.com/noamsto/dispatcher/crew/internal/sup/capability"
	"github.com/noamsto/dispatcher/crew/internal/sup/event"
	"github.com/noamsto/dispatcher/crew/internal/sup/peer"
	"github.com/noamsto/dispatcher/crew/internal/sup/policy"
	"github.com/noamsto/dispatcher/crew/internal/tmux"
)

// Exit codes of the entry points.
const (
	exitOK      = 0
	exitRefused = 1
	exitBusy    = 3
	exitUsage   = 64
)

// RunRequest is `crew sup run`.
type RunRequest struct {
	Crew       string
	Worker     string
	Engine     string
	Work       string
	Session    string
	Resume     bool
	PromptFile string
	Argv       []string
	Policy     string // "", "deny-all" or "tool"; "" is deny-all
	Branch     string
	RORoots    []string
	TmpDir     string // the worker's private TMPDIR, a writable root under --policy tool
	LaunchMode string // the child's permission mode; the policy allows a claude plan exit only from auto
	// The push scope dispatch read from its locked-only repos record, and the
	// PR base; slug and push URL go together.
	Slug, PushURL, Base string
	// IdleAfter and IdleContinues tune a lead's idle recovery; zero selects the defaults.
	IdleAfter     time.Duration
	IdleContinues int

	// The fresh-seam group arms the lead-launcher's outer loop; all or none.
	LeadLauncher, CrewDir, Note, ExecutePromptFile, ReviewPromptFile string
}

// Build holds the paths and hash the crew-go build pins.
type Build struct{ GatePath, GateSHA256, SecretReadGuard, TmuxServerGuard, PublicLeakGuard, Bash, Flock string }

// RunOptions are the seams of RunRun; zero values select the real ones.
type RunOptions struct {
	Policy     Policy // wins over RunRequest.Policy when set; a test seam, no flag sets it
	Proc       proc.Table
	Peers      peer.Source
	Getwd      func() (string, error)
	Build      Build
	Getenv     func(string) string
	Environ    func() []string
	GrantRoots func(context.Context) ([]string, error)
	Tmux       tmux.Client // stamps $TMUX_PANE

	ApproverPath func() (string, error) // the approver verifier's path; nil is the owner's

	Input     io.Reader    // pane key source; nil reads stdin when it is a terminal
	OnPaneKey func([]byte) // replaces the in-place take-over's key handler; a test seam
}

func say(w io.Writer, format string, a ...any) { _, _ = fmt.Fprintf(w, format, a...) }

// RunRun supervises one engine child in the foreground until teardown.
func RunRun(ctx context.Context, req RunRequest, stdout, stderr io.Writer, o RunOptions) int {
	_ = stdout
	if o.Proc == nil {
		o.Proc = proc.OS{}
	}
	if o.Peers == nil {
		o.Peers = peer.OS{}
	}
	if o.Getwd == nil {
		o.Getwd = os.Getwd
	}
	if o.Getenv == nil {
		o.Getenv = os.Getenv
	}
	if o.Environ == nil {
		o.Environ = os.Environ
	}
	if o.GrantRoots == nil {
		o.GrantRoots = grantRoots(o.Getenv)
	}
	if o.Tmux == nil {
		o.Tmux = tmux.Exec{}
	}
	if o.ApproverPath == nil {
		o.ApproverPath = defaultApproverPath
	}
	for _, f := range []struct{ name, v string }{
		{"--crew", req.Crew}, {"--worker", req.Worker}, {"--engine", req.Engine},
		{"--work", req.Work},
	} {
		if f.v == "" {
			say(stderr, "crew: sup run: %s is required\n", f.name)
			return exitUsage
		}
	}
	if _, err := WorkerKey(req.Worker); err != nil {
		say(stderr, "crew: sup run: %v\n", err)
		return exitUsage
	}
	caps, engine, ok := engineFor(req.Engine)
	if !ok {
		say(stderr, "crew: sup run: --engine must be %s (got %q)\n", strings.Join(capability.Startable(), " or "), req.Engine)
		return exitUsage
	}
	if caps.Refused != "" {
		say(stderr, "crew: sup run: %s: refused: %s\n", caps.Name, caps.Refused)
		return exitRefused
	}
	if msg := sessionUsage(caps, req.Session, req.Resume); msg != "" {
		say(stderr, "crew: sup run: %s\n", msg)
		return exitUsage
	}
	if len(req.Argv) == 0 {
		say(stderr, "crew: sup run: no engine command after --\n")
		return exitUsage
	}
	if msg := policyUsage(req); msg != "" {
		say(stderr, "crew: sup run: %s\n", msg)
		return exitUsage
	}
	seams, err := seamsFrom(req)
	if err != nil {
		say(stderr, "crew: sup run: %v\n", err)
		return exitUsage
	}
	opts := event.Options{Argv: req.Argv, Work: req.Work, SessionID: req.Session, Resume: req.Resume}
	if _, err := engine.Args(opts); err != nil {
		say(stderr, "crew: sup run: %v\n", err)
		return exitRefused
	}
	if req.PromptFile != "" {
		if err := readableFile(req.PromptFile); err != nil {
			say(stderr, "crew: sup run: --prompt-file: %v\n", err)
			return exitRefused
		}
	}
	var gate *GateCheck
	if caps.Gate {
		gate = &GateCheck{Path: o.Build.GatePath, SHA256: o.Build.GateSHA256}
		if err := gate.Verify(); err != nil {
			say(stderr, "crew: sup run: pi gate: %v\n", err)
			return exitRefused
		}
		opts.GatePath = gate.Path
	}

	cwd, err := o.Getwd()
	if err != nil {
		say(stderr, "crew: sup run: %v\n", err)
		return exitRefused
	}
	if !filepath.IsAbs(opts.Work) {
		opts.Work = filepath.Join(cwd, opts.Work)
	}
	paths, err := bus.Locate(ctx, opts.Work)
	if err != nil {
		say(stderr, "crew: sup run: %v\n", err)
		return exitRefused
	}
	crew, err := paths.Crew(req.Crew)
	if err != nil {
		say(stderr, "crew: sup run: %v\n", err)
		return exitRefused
	}
	approverFile, approverErr := o.ApproverPath()
	if approverErr != nil {
		approverFile = ""
	}
	pol := o.Policy
	if pol == nil {
		if pol, err = selectPolicy(ctx, req, opts.Work, crew, approverFile, o, stderr); err != nil {
			say(stderr, "crew: sup run: %v\n", err)
			return exitRefused
		}
	}
	key, why := pinApprover(approverFile, approverErr)
	cfg := Config{
		Crew: crew, Worker: req.Worker, Engine: req.Engine, Caps: caps, Opts: opts, PromptFile: req.PromptFile,
		Policy: pol, Poster: busPoster{
			log: crew.Log, crew: crew.ID, worker: req.Worker, branch: workerBranch(req.Worker), engine: req.Engine,
		},
		Factory: engine.New, Peers: o.Peers, Proc: o.Proc, Gate: gate,
		Pane: o.Getenv("TMUX_PANE"), Tmux: o.Tmux, Seams: seams,
		TmuxSocket: tmuxSocketOf(o.Getenv("TMUX")),
		Approver:   key, ApproverWhy: why,
		Scope:     scopeOf(req),
		IdleAfter: req.IdleAfter, IdleContinues: req.IdleContinues,
	}
	var notice string
	if why != "" {
		notice = "no approver key (" + why + ") — allows need a take-over"
	}
	peek, stopPane := startPane(ctx, req, stderr, o, paneSetup{caps: caps, crewID: crew.ID, work: opts.Work, log: crew.Log, notice: notice})
	if peek == nil && why != "" {
		say(stderr, "crew: sup run: no approver key (%s); allows need a take-over\n", why)
	}
	defer stopPane()
	cfg.Peek = peek
	if err := cfg.Serve(ctx); err != nil {
		say(stderr, "crew: sup run: %v\n", err)
		return exitRefused
	}
	return exitOK
}

func defaultApproverPath() (string, error) { return approver.Path(user.LookupId) }

// pinApprover loads the verifier's key once, at start. Any failure leaves the
// supervisor without a key, so allows need a take-over; it is never a start failure.
func pinApprover(path string, err error) (ed25519.PublicKey, string) {
	if err == nil {
		var v approver.Verifier
		if v, err = approver.Load(path); err == nil {
			return v.Key, ""
		}
	}
	return nil, err.Error()
}

// sessionUsage is the misuse of --session for caps; "" is ok.
func sessionUsage(caps capability.Engine, session string, resume bool) string {
	if session == "" {
		switch caps.SessionIDSource {
		case capability.PreMinted:
			return "--session is required"
		case capability.ServerMinted:
			if resume {
				return "--session is required with --resume"
			}
		}
		return ""
	}
	if !caps.ValidSessionID(session) {
		return fmt.Sprintf("--session %q is not %s", session, caps.SessionIDShape())
	}
	if caps.SessionIDSource == capability.ServerMinted && !resume {
		return "--session needs --resume for a server-minted engine, which mints its own id"
	}
	return ""
}

// policyUsage is the flag misuse of --policy, --branch, --ro-root, --tmpdir,
// --launch-mode and the push scope flags --slug, --push-url and --base.
func policyUsage(req RunRequest) string {
	switch req.Policy {
	case "", "deny-all":
		if req.Branch != "" || len(req.RORoots) > 0 || req.TmpDir != "" || req.LaunchMode != "" || req.Slug != "" || req.PushURL != "" || req.Base != "" {
			return "--branch, --ro-root, --tmpdir, --launch-mode, --slug, --push-url and --base need --policy tool"
		}
	case "tool":
		if req.Branch == "" {
			return "--policy tool requires --branch"
		}
		if req.TmpDir != "" && !filepath.IsAbs(req.TmpDir) {
			return fmt.Sprintf("--tmpdir %q is not absolute", req.TmpDir)
		}
		if b := workerBranch(req.Worker); req.Branch != b {
			return fmt.Sprintf("--branch %q is not the branch of --worker %q", req.Branch, req.Worker)
		}
		// The policy allows a claude plan exit on this claim, so it must be
		// the mode the argv really launches in.
		if m := argvPermissionMode(req.Argv); req.LaunchMode != "" && req.LaunchMode != m {
			return fmt.Sprintf("--launch-mode %q is not the engine argv's --permission-mode %q", req.LaunchMode, m)
		}
		return scopeUsage(req)
	default:
		return fmt.Sprintf("--policy must be deny-all or tool (got %q)", req.Policy)
	}
	return ""
}

var (
	scopeSlug = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*/[A-Za-z0-9._-]+$`)
	// Printable ASCII without spaces, not starting with -: dispatch-config's
	// push_url rule, which the home-manager option type can match byte for byte.
	scopeWord = regexp.MustCompile(`^[!-,.-~][!-~]*$`)
)

// scopeUsage is the misuse of the push scope flags.
func scopeUsage(req RunRequest) string {
	switch {
	case (req.Slug == "") != (req.PushURL == ""):
		return "--slug and --push-url go together"
	case req.Slug != "" && !scopeSlug.MatchString(req.Slug):
		return fmt.Sprintf("--slug %q is not owner/repo", req.Slug)
	case req.PushURL != "" && !scopeWord.MatchString(req.PushURL):
		return fmt.Sprintf("--push-url %q is not printable ASCII without spaces, or starts with -", req.PushURL)
	case req.Base != "" && !scopeWord.MatchString(req.Base):
		return fmt.Sprintf("--base %q is not printable ASCII without spaces, or starts with -", req.Base)
	}
	return ""
}

// argvPermissionMode is the value of the last --permission-mode in argv, or "".
func argvPermissionMode(argv []string) string {
	mode := ""
	for i, a := range argv {
		if v, ok := strings.CutPrefix(a, "--permission-mode="); ok {
			mode = v
		} else if a == "--permission-mode" && i+1 < len(argv) {
			mode = argv[i+1]
		}
	}
	return mode
}

// seamsFrom reads the fresh-seam flag group: nil when none is set, an error
// when it is partial, a path is relative or a prompt file is unreadable.
func seamsFrom(req RunRequest) (*Seams, error) {
	flags := []struct{ name, v string }{
		{"--lead-launcher", req.LeadLauncher}, {"--crew-dir", req.CrewDir}, {"--note", req.Note},
		{"--execute-prompt-file", req.ExecutePromptFile}, {"--review-prompt-file", req.ReviewPromptFile},
	}
	var missing []string
	for _, f := range flags {
		if f.v == "" {
			missing = append(missing, f.name)
		}
	}
	if len(missing) == len(flags) {
		return nil, nil
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("the fresh-seam flags are all or none; missing %s", strings.Join(missing, ", "))
	}
	for _, f := range flags[:3] {
		if !filepath.IsAbs(f.v) {
			return nil, fmt.Errorf("%s %q is not absolute", f.name, f.v)
		}
	}
	execText, err := os.ReadFile(req.ExecutePromptFile)
	if err != nil {
		return nil, fmt.Errorf("--execute-prompt-file: %w", err)
	}
	reviewText, err := os.ReadFile(req.ReviewPromptFile)
	if err != nil {
		return nil, fmt.Errorf("--review-prompt-file: %w", err)
	}
	return &Seams{
		Launcher: req.LeadLauncher, CrewDir: req.CrewDir, Note: req.Note,
		ExecutePrompt: req.ExecutePromptFile, ReviewPrompt: req.ReviewPromptFile,
		ExecuteText: string(execText), ReviewText: string(reviewText),
	}, nil
}

// workerBranch is the branch a worker or role id names, "" for neither.
func workerBranch(id string) string {
	if m := workerID.FindStringSubmatch(id); m != nil {
		return m[1]
	}
	if roleID.MatchString(id) {
		return strings.Split(id, ":")[1]
	}
	return ""
}

// selectPolicy builds the policy --policy names over the absolute work dir.
func selectPolicy(ctx context.Context, req RunRequest, work string, crew bus.Crew, approverFile string, o RunOptions, stderr io.Writer) (Policy, error) {
	if req.Policy != "tool" {
		return DenyAll{}, nil
	}
	// The worker id regex admits these, and the branch names the artifacts dir.
	if strings.HasPrefix(req.Branch, "/") || slices.ContainsFunc(strings.Split(req.Branch, "/"), func(c string) bool {
		return c == "" || c == "." || c == ".."
	}) {
		return nil, fmt.Errorf("--branch %q has an empty, . or .. component", req.Branch)
	}
	for _, r := range req.RORoots {
		if !filepath.IsAbs(r) {
			return nil, fmt.Errorf("--ro-root %q is not absolute", r)
		}
		if fi, err := os.Stat(r); err != nil || !fi.IsDir() {
			return nil, fmt.Errorf("--ro-root %q is not an existing directory", r)
		}
	}
	// bus.StateRoot silently falls back to HOME past a relative XDG_STATE_HOME,
	// which other tools may still honour.
	if x := o.Getenv("XDG_STATE_HOME"); x != "" && !filepath.IsAbs(x) {
		return nil, fmt.Errorf("XDG_STATE_HOME %q is not absolute", x)
	}
	home := o.Getenv("HOME")
	if !filepath.IsAbs(home) {
		return nil, fmt.Errorf("HOME %q is not absolute", home)
	}
	sock, err := SocketDir()
	if err != nil {
		return nil, err
	}
	roots, err := o.GrantRoots(ctx)
	if err != nil {
		say(stderr, "crew: sup run: grant roots: %v; granting none\n", err)
		roots = nil
	}
	env := o.Environ()
	p, err := policy.New(policy.Context{
		Engine: req.Engine, Work: work, Branch: req.Branch, CrewDir: crew.Dir, RepoCrewDir: crew.RepoDir, SocketDir: sock,
		StateRoot: bus.StateRoot(o.Getenv), Home: home, GrantRoots: roots, RORoots: req.RORoots, TmpDir: req.TmpDir,
		WorkerID: req.Worker, LaunchMode: req.LaunchMode, Scope: scopeOf(req), ApproverFile: approverFile,
		Guards: policy.Guards{
			SecretRead: o.Build.SecretReadGuard, TmuxServer: o.Build.TmuxServerGuard, PublicLeak: o.Build.PublicLeakGuard,
			Bash: o.Build.Bash, Env: env,
		},
		Git: "git", Environ: env,
	})
	if err != nil {
		return nil, err
	}
	return Unattended{p}, nil
}

// scopeOf is the push scope the run's flags name.
func scopeOf(req RunRequest) policy.Scope {
	return policy.Scope{Slug: req.Slug, PushURL: req.PushURL, Base: req.Base}
}

// grantRoots reads DISPATCH_GRANT_ROOTS, else dispatch-config's grantRoots.
func grantRoots(getenv func(string) string) func(context.Context) ([]string, error) {
	return func(ctx context.Context) ([]string, error) {
		if v := getenv("DISPATCH_GRANT_ROOTS"); v != "" {
			return slices.DeleteFunc(strings.Split(v, ":"), func(s string) bool { return s == "" }), nil
		}
		bin := remote.ConfigBin()
		out, err := exec.CommandContext(ctx, bin).Output()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", bin, err)
		}
		var settings struct {
			GrantRoots []string `json:"grantRoots"`
		}
		if err := json.Unmarshal(out, &settings); err != nil {
			return nil, fmt.Errorf("%s: %w", bin, err)
		}
		return settings.GrantRoots, nil
	}
}

func readableFile(path string) error {
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s: not a regular file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	return f.Close()
}

// busPoster appends a lead's status rows: dispatch-notify's exited row and
// the supervisor's own rows in `crew status`'s body shape.
type busPoster struct{ log, crew, worker, branch, engine string }

func (p busPoster) Exited(ctx context.Context) error {
	if state, _ := p.NewestOwn(ctx); slices.Contains([]string{"done", "failed", "exited", "migrated"}, state) {
		return nil
	}
	type body struct {
		State string `json:"state"`
	}
	return p.append(bus.KindStatus, body{"exited"})
}

func (p busPoster) Status(_ context.Context, state, detail string, restamp bool) error {
	return p.append(bus.KindStatus, struct {
		State   string `json:"state"`
		Detail  string `json:"detail,omitempty"`
		Source  string `json:"source"`
		Restamp bool   `json:"restamp,omitempty"`
	}{state, detail, supSource, restamp})
}

func (p busPoster) Msg(_ context.Context, text string) error {
	return p.append(bus.KindMsg, text)
}

// Relaunch appends the flat relaunch row lead-launcher.sh's outer loop appends.
func (p busPoster) Relaunch(_ context.Context, stage, sid string) error {
	row, err := json.Marshal(struct {
		TS            int64  `json:"ts"`
		CrewID        string `json:"crew_id"`
		Kind          string `json:"kind"`
		Branch        string `json:"branch"`
		WorkerID      string `json:"worker_id"`
		Engine        string `json:"engine"`
		Stage         string `json:"stage"`
		EngineSession string `json:"engine_session"`
	}{time.Now().UnixMilli(), p.crew, "relaunch", p.branch, p.worker, p.engine, stage, sid})
	if err != nil {
		return err
	}
	return bus.Append(p.log, string(row))
}

func (p busPoster) append(kind bus.Kind, body any) error {
	row, err := json.Marshal(struct {
		TS     int64    `json:"ts"`
		CrewID string   `json:"crew_id"`
		From   string   `json:"from"`
		To     string   `json:"to"`
		Kind   bus.Kind `json:"kind"`
		Body   any      `json:"body"`
	}{time.Now().UnixMilli(), p.crew, p.worker, "dispatcher:" + p.crew, kind, body})
	if err != nil {
		return err
	}
	return bus.Append(p.log, string(row))
}

func (p busPoster) NewestOwn(context.Context) (state, source string) {
	events, _ := bus.ReadEventsTolerant(p.log)
	for _, ev := range events {
		m, ok := ev.Doc.(map[string]any)
		if !ok || ev.CrewID != p.crew || ev.Kind != bus.KindStatus || m["from"] != p.worker {
			continue
		}
		b, _ := m["body"].(map[string]any)
		state, _ = b["state"].(string)
		source, _ = b["source"].(string)
	}
	return state, source
}

// VerbRequest is one of `crew sup status|send|interrupt|show|respond|pause|resume|stop`.
type VerbRequest struct {
	Verb    string
	Worker  string
	Crew    string
	Text    string
	Wait    bool
	Req     string
	Verdict string
	Digest  string
	Reason  string
	Answers map[string]string
	Drain   bool
	Grace   time.Duration

	Takeover      bool   // pause: hold the worker for a take-over
	AfterTakeover string // resume, or pause after a failed take-over: the take-over token
	Unconfirmed   bool   // pause --after-takeover: the TUI's exit was not confirmed
}

// VerbOptions are the seams of RunVerb; zero values select the real ones.
type VerbOptions struct {
	Getwd        func() (string, error)
	TTY          TTYOpener
	ApproverPath func() (string, error) // the approver verifier's path; nil is the owner's
}

// RunVerb calls one verb on the worker's supervisor and prints the reply.
func RunVerb(ctx context.Context, req VerbRequest, stdout, stderr io.Writer, o VerbOptions) int {
	if o.Getwd == nil {
		o.Getwd = os.Getwd
	}
	if o.TTY == nil {
		o.TTY = openDevTTY
	}
	if o.ApproverPath == nil {
		o.ApproverPath = defaultApproverPath
	}
	if msg := verbUsage(req); msg != "" {
		say(stderr, "crew: sup %s: %s\n", req.Verb, msg)
		return exitUsage
	}
	cwd, err := o.Getwd()
	if err != nil {
		say(stderr, "crew: sup %s: %v\n", req.Verb, err)
		return exitRefused
	}
	dir, err := Locate(ctx, cwd, req.Crew, req.Worker)
	if err != nil {
		say(stderr, "crew: sup %s: %v\n", req.Verb, err)
		return exitRefused
	}
	sock, err := socketOf(dir)
	if err != nil {
		say(stderr, "crew: sup %s: %v\n", req.Verb, err)
		return exitRefused
	}
	wire := Request{
		Verb: req.Verb, Text: req.Text, Wait: req.Wait, Req: req.Req, Verdict: req.Verdict,
		Digest: req.Digest, Reason: req.Reason, Answers: req.Answers, Drain: req.Drain,
		GraceMS: int(req.Grace.Milliseconds()), Takeover: req.Takeover, AfterTakeover: req.AfterTakeover, Unconfirmed: req.Unconfirmed,
	}
	var rep Reply
	if req.Verb == "respond" && (req.Verdict == "allow_once" || req.Verdict == "allow_session") {
		rep, err = confirmAllow(ctx, sock, wire, o.TTY, o.ApproverPath)
	} else {
		rep, err = Call(ctx, sock, wire)
	}
	if err != nil {
		say(stderr, "crew: sup %s: %v\n", req.Verb, err)
		return exitRefused
	}
	if !rep.OK {
		say(stderr, "crew: sup %s: %s\n", req.Verb, rep.Error)
		return exitRefused
	}
	printReply(stdout, req.Verb, rep)
	return exitOK
}

func verbUsage(req VerbRequest) string {
	switch req.Verb {
	case "status", "interrupt", "pause", "resume", "stop", "send", "show", "respond":
	default:
		return fmt.Sprintf("unknown verb %q", req.Verb)
	}
	switch {
	case req.Worker == "":
		return "a worker id is required"
	case req.Verb == "send" && req.Text == "":
		return "message text is required"
	case (req.Verb == "show" || req.Verb == "respond") && req.Req == "":
		return "a request id is required"
	case req.Verb == "respond" && !slices.Contains([]string{"allow_once", "allow_session", "deny", "answer"}, req.Verdict):
		return "verdict must be allow_once, allow_session, deny or answer"
	case req.Takeover && req.AfterTakeover != "":
		return "--takeover and --after-takeover exclude each other"
	case req.Unconfirmed && req.AfterTakeover == "":
		return "--unconfirmed requires --after-takeover"
	case req.AfterTakeover != "" && !takeoverToken.MatchString(req.AfterTakeover):
		return "--after-takeover must be a 16-digit lowercase hex token"
	}
	return ""
}

func approverField(w io.Writer, fp string) {
	if fp == "" {
		fp = "none"
	}
	say(w, "approver: %s\n", fp)
}

func printReply(w io.Writer, verb string, r Reply) {
	field := func(k, v string) {
		if v != "" {
			say(w, "%s: %s\n", k, v)
		}
	}
	switch verb {
	case "show":
		if r.Show == nil {
			return
		}
		approverField(w, r.Show.Approver)
		field("class", r.Show.Class)
		field("tool", r.Show.Tool)
		field("engine_id", r.Show.EngineID)
		field("digest", r.Show.Digest)
		if r.Show.Redacted > 0 {
			field("redacted", strconv.Itoa(r.Show.Redacted))
		}
		field("input", string(r.Show.Input))
		return
	case "send":
		field("delivered", r.Delivered)
		field("origin", r.Origin)
		field("text", r.Text)
		return
	case "respond":
		field("applied", r.Applied)
		return
	case "status":
		approverField(w, r.Approver)
		field("state", r.State)
		field("turn", r.Turn)
		field("engine", r.Engine)
		field("session_id", r.SessionID)
		field("work", r.Work)
		if r.JournalAgeS > 0 {
			say(w, "journal_age_s: %d\n", r.JournalAgeS)
		}
		if r.JournalDropped > 0 {
			say(w, "journal_dropped: %d\n", r.JournalDropped)
		}
		field("journal_error", r.JournalError)
		for _, p := range r.Pending {
			say(w, "pending: %s %s %s age=%ds %s\n", p.Req, p.Class, p.Tool, p.AgeS, p.Summary)
		}
		return
	}
	field("token", r.Token)
	field("state", r.State)
	if r.Token == "" && r.State == "" {
		say(w, "ok\n")
	}
}
