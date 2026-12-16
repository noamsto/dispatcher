package sup

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/proc"
	"github.com/noamsto/dispatcher/crew/internal/sup/approver"
	"github.com/noamsto/dispatcher/crew/internal/sup/capability"
	"github.com/noamsto/dispatcher/crew/internal/sup/event"
	"github.com/noamsto/dispatcher/crew/internal/sup/lock"
	"github.com/noamsto/dispatcher/crew/internal/sup/peer"
	"github.com/noamsto/dispatcher/crew/internal/sup/policy"
	"github.com/noamsto/dispatcher/crew/internal/sup/transcript"
	"github.com/noamsto/dispatcher/crew/internal/tmux"
	"github.com/noamsto/dispatcher/crew/internal/unread"
)

// Lock files inside a supervisor dir.
const (
	SupLockFile     = "sup.lock"
	SessionLockFile = "session.lock"
)

const (
	// DefaultGrace is how long a gracefully stopped child gets before SIGKILL.
	DefaultGrace = 15 * time.Second
	// DefaultHeartbeat is the journal heartbeat interval.
	DefaultHeartbeat = 30 * time.Second
	// DefaultResumeGrace is how soon after a resume a child's own exit counts
	// as a failed resume rather than the end of the worker.
	DefaultResumeGrace = 10 * time.Second

	postTimeout      = 10 * time.Second
	maxRequest       = 1 << 20
	acceptBackoffMin = 5 * time.Millisecond
	acceptBackoffMax = time.Second
)

// Supervisor states as status reports them.
const (
	stateRunning  = "running"
	statePaused   = "paused"
	stateTakeover = "takeover"
	stateStopping = "stopping"
)

// Config is one supervisor: its worker, the engine child it launches and the
// seams tests replace.
type Config struct {
	Crew       bus.Crew
	Worker     string // worker:<branch>[#s<n>] or role:<branch>:<role>
	Engine     string
	Caps       capability.Engine // zero Name selects Engine's registry entry; unregistered is pre-minted
	Opts       event.Options     // the first launch; Inherit is replaced by session.lock
	PromptFile string            // sent as the first user message when set
	Policy     Policy            // nil denies every request
	Gate       *GateCheck        // verified before every child launch when set
	Poster     Poster            // nil posts nothing
	Factory    func(event.Options) (event.Engine, error)
	Peers      peer.Source
	Proc       proc.Table
	Grace      time.Duration // zero selects DefaultGrace
	Budget     time.Duration // zero selects DefaultBudget
	Heartbeat  time.Duration // zero selects DefaultHeartbeat
	JournalCap int64         // zero selects DefaultJournalCap
	// ResumeGrace bounds the early exit of a resumed child that pauses the
	// worker instead of tearing it down; zero selects DefaultResumeGrace.
	ResumeGrace time.Duration
	// RestampEvery re-posts a lead's blocked row while a request is open;
	// zero selects DefaultRestamp.
	RestampEvery time.Duration
	// IdleAfter is how long a lead's turn may stay ended without a terminal
	// status before it is sent a continue; zero selects DefaultIdleAfter.
	IdleAfter time.Duration
	// IdleContinues is how many such continues precede a quiet: hold; zero
	// selects DefaultIdleContinues.
	IdleContinues int
	// DeliverEvery is how often a lead's delivery loop scans for overdue
	// msgs; zero selects DefaultDeliverEvery.
	DeliverEvery time.Duration
	Unread       time.Duration     // zero selects DefaultUnread
	Pane         string            // the pane stamped @crew_sup; "" stamps none
	Peek         func(event.Event) // sees every engine event, for the pane's read-only view; nil sees none
	Tmux         tmux.Client       // sets the stamp; required with Pane
	TmuxSocket   string            // the supervisor's tmux server socket, from $TMUX; "" outside tmux
	Seams        *Seams            // arms the fresh-seam relaunch; nil leaves it off
	// Approver verifies every allow; nil refuses them all, and ApproverWhy
	// says why there is none in the journal.
	Approver    ed25519.PublicKey
	ApproverWhy string
	// Scope is the push scope the scope verb reports, pinned at start.
	Scope policy.Scope

	wrapListener  func(*net.UnixListener) listener // test seam; nil serves the socket as bound
	scanUnread    func(unread.Request) string      // test seam; nil scans the bus log
	deliverClock  func() time.Time                 // test seam; nil is time.Now
	parentPID     func() int                       // test seam; nil is os.Getppid
	deliverTicker func(time.Duration) (<-chan time.Time, func())
	// faultTimer arms one continue retry. Nil becomes time.NewTimer in Serve.
	// Production calls it only when a retry is armed.
	faultTimer func(time.Duration) (<-chan time.Time, func())
	idleTimer  func(time.Duration) (<-chan time.Time, func()) // nil becomes time.NewTimer in Serve
}

// listener is the accept side of the control socket.
type listener interface {
	AcceptUnix() (*net.UnixConn, error)
	Close() error
}

type stopCause struct {
	reason string
	grace  time.Duration
	child  bool // the child exited on its own
}

// launchCause is why a child was launched; watch reads it to tell a resume
// that failed at start from a worker that ended.
type launchCause int

const (
	causeStart launchCause = iota
	causeResume
	causeResumeTakeover
	causeSeam // a fresh session at a seam, never a resume
)

// holdKind is the hold detail's lead for a resume launched by c.
func (c launchCause) holdKind() string {
	if c == causeResumeTakeover {
		return "takeover:"
	}
	return "paused:"
}

type server struct {
	cfg       Config
	dir       string
	sock      string
	self      int
	selfStart string
	journal   *Journal
	table     *escalations         // shared by every run, so ids outlive a pause
	scrub     *transcript.Scrubber // journal rules: work, sup, crew and home dirs
	workScrub *transcript.Scrubber // home only, so status still names the work dir
	supLock   *lock.Lock
	ln        listener
	childCtx  context.Context
	stopHB    func()
	notify    *notifier // nil unless a lead with a poster
	fault     *faultActor
	idle      *idleActor // nil unless notify is set
	stopNote  func()
	stopDeliv func()

	approverFP string // cfg.Approver's fingerprint; "" when none

	cmdMu sync.Mutex // serialises pause, resume and teardown

	mu          sync.Mutex
	run         *Run
	runCause    launchCause
	runStarted  time.Time
	sessLock    *lock.Lock
	state       string
	token       string
	unconfirmed bool // the paused state followed a take-over whose TUI exit was not confirmed
	childTake   bool // the open take-over was opened by the engine child, whose token was stranded
	planned     bool // the current child is being stopped on purpose
	launching   bool // a child may be running whose pid run does not hold yet
	pausing     bool // an Idle pause found the turn idle: sends are refused until it ends
	sending     int  // sends between beginSend and their run.Send returning
	stopping    bool
	closing     bool
	reading     map[*net.UnixConn]struct{}
	seamsDone   []string // stages relaunched at so far

	sessMu sync.Mutex
	sess   Session

	stopOnce sync.Once
	stopCh   chan stopCause
	finished chan struct{}
	result   error
	conns    sync.WaitGroup
}

// Serve runs the supervisor until ctx ends, SIGTERM, SIGHUP or SIGINT
// arrives, a client sends stop, or the child exits on its own, then tears
// down. It returns nil when the child was stopped (a non-zero exit status
// included) and an error when it could not be stopped or the supervisor could
// not start.
func (c Config) Serve(ctx context.Context) error {
	if c.Grace <= 0 {
		c.Grace = DefaultGrace
	}
	if c.Heartbeat <= 0 {
		c.Heartbeat = DefaultHeartbeat
	}
	if c.DeliverEvery <= 0 {
		c.DeliverEvery = DefaultDeliverEvery
	}
	if c.Unread <= 0 {
		c.Unread = DefaultUnread
	}
	if c.ResumeGrace <= 0 {
		c.ResumeGrace = DefaultResumeGrace
	}
	if c.scanUnread == nil {
		c.scanUnread = func(r unread.Request) string { return unread.Scan(r, unread.Any) }
	}
	if c.deliverClock == nil {
		c.deliverClock = time.Now
	}
	if c.Caps.Name == "" {
		// RunRun and policy.New gate the engine; the test harnesses' fake runs unregistered.
		c.Caps, _ = capability.Lookup(c.Engine)
	}
	if c.parentPID == nil {
		c.parentPID = os.Getppid
	}
	if c.deliverTicker == nil {
		c.deliverTicker = func(d time.Duration) (<-chan time.Time, func()) {
			tk := time.NewTicker(d)
			return tk.C, tk.Stop
		}
	}
	newTimer := func(d time.Duration) (<-chan time.Time, func()) {
		tm := time.NewTimer(d)
		return tm.C, func() { tm.Stop() }
	}
	if c.faultTimer == nil {
		c.faultTimer = newTimer
	}
	if c.idleTimer == nil {
		c.idleTimer = newTimer
	}
	if c.IdleAfter <= 0 {
		c.IdleAfter = DefaultIdleAfter
	}
	if c.IdleContinues <= 0 {
		c.IdleContinues = DefaultIdleContinues
	}
	key, err := WorkerKey(c.Worker)
	if err != nil {
		return err
	}
	if err := peer.SetSubreaper(); err != nil {
		return fmt.Errorf("subreaper: %w", err)
	}
	dir := SupDir(c.Crew.Dir, key)
	if err := PrepareDir(dir); err != nil {
		return err
	}
	supLock, err := lock.Acquire(filepath.Join(dir, SupLockFile))
	if errors.Is(err, lock.ErrHeld) {
		if sj, rerr := ReadSupJSON(dir); rerr == nil {
			return fmt.Errorf("supervisor running (pid %d)", sj.PID)
		}
		return errors.New("supervisor running")
	}
	if err != nil {
		return fmt.Errorf("%s: %w", SupLockFile, err)
	}
	s, err := c.open(dir, key, supLock)
	if err != nil {
		return errors.Join(err, supLock.Release())
	}
	return s.serve(ctx)
}

// open takes session.lock and everything else that must exist before the
// child starts.
func (c Config) open(dir, key string, supLock *lock.Lock) (*server, error) {
	sessLock, err := lock.Acquire(filepath.Join(dir, SessionLockFile))
	if errors.Is(err, lock.ErrHeld) {
		return nil, errors.New("session busy")
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", SessionLockFile, err)
	}
	fail := func(err error) (*server, error) { return nil, errors.Join(err, sessLock.Release()) }
	sock, err := SocketPath(c.Crew.Dir, key)
	if err != nil {
		return fail(err)
	}
	self := os.Getpid()
	start, ok := c.Proc.Start(self)
	if !ok {
		return fail(errors.New("own start token unreadable"))
	}
	home := os.Getenv("HOME")
	if !filepath.IsAbs(home) {
		home = ""
	}
	scrub := &transcript.Scrubber{Paths: []transcript.PathRule{
		{Prefix: c.Opts.Work, Placeholder: "$WORK"},
		{Prefix: dir, Placeholder: "$SUP"},
		{Prefix: c.Crew.Dir, Placeholder: "$CREW"},
		{Prefix: home, Placeholder: "$HOME"},
	}}
	j, err := OpenJournal(dir, c.Worker, scrub, c.JournalCap)
	if err != nil {
		return fail(err)
	}
	host, _ := os.Hostname()
	var bin string
	if len(c.Opts.Argv) > 0 {
		bin = c.Opts.Argv[0]
	}
	s := &server{
		cfg: c, dir: dir, sock: sock, self: self, selfStart: start,
		journal:   j,
		table:     newEscalations(),
		scrub:     scrub,
		workScrub: &transcript.Scrubber{Paths: []transcript.PathRule{{Prefix: home, Placeholder: "$HOME"}}},
		supLock:   supLock,
		sessLock:  sessLock,
		reading:   map[*net.UnixConn]struct{}{},
		stopCh:    make(chan stopCause, 1),
		finished:  make(chan struct{}),
		stopHB:    func() {},
		stopNote:  func() {},
		stopDeliv: func() {},
		sess: Session{
			Engine: c.Engine, Worker: c.Worker,
			LaunchSessionID: c.Opts.SessionID, SessionID: c.Opts.SessionID,
			Work: c.Opts.Work, Bin: bin,
			Model: flagValue(c.Opts.Argv, "--model"), Effort: flagValue(c.Opts.Argv, "--effort"),
			Argv: c.Opts.Argv, GatePath: c.Opts.GatePath,
			Sup: SupRecord{PID: self, Host: host, Start: start},
		},
	}
	if len(c.Approver) > 0 {
		s.approverFP = approver.Fingerprint(c.Approver)
	}
	s.notify = newNotifier(c.Worker, c.Poster, s.table, scrub, c.RestampEvery, s.row)
	if s.notify != nil {
		s.idle = newIdleActor(c.IdleAfter, c.IdleContinues, c.idleTimer, s.idleFire,
			func() { s.notify.clearHoldIf(s.childCtx, quietPrefix) })
	}
	return s, nil
}

// flagValue is the last value of flag in argv, in `--flag v` or `--flag=v` form.
func flagValue(argv []string, flag string) string {
	var v string
	for i, a := range argv {
		if a == flag && i+1 < len(argv) {
			v = argv[i+1]
		} else if rest, ok := strings.CutPrefix(a, flag+"="); ok {
			v = rest
		}
	}
	return v
}

func (s *server) serve(ctx context.Context) error {
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGINT)
	defer signal.Stop(sigs)

	// The child outlives ctx: teardown stops it in order, and cancelling its
	// context afterwards only reaps a child teardown could not stop.
	childCtx, cancelChild := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelChild()
	s.childCtx = childCtx
	startReaper(childCtx, s.waitsOn)

	// launch's tap starts inside start and enqueues from the first event.
	s.fault = newFaultActor(
		s.cfg.Engine,
		time.Now,
		s.cfg.faultTimer,
		s.faultSend,
		s.faultHold,
		s.faultClear,
		s.faultHoldDetail,
	)
	if testServer != nil {
		testServer(s)
	}
	if err := s.start(); err != nil {
		return errors.Join(err, s.teardown(stopCause{reason: "start failed: " + err.Error(), grace: s.cfg.Grace}))
	}
	hbCtx, cancelHB := context.WithCancel(childCtx)
	hbDone := make(chan struct{})
	go func() {
		defer close(hbDone)
		s.journal.Heartbeat(hbCtx, s.cfg.Heartbeat)
	}()
	s.stopHB = func() {
		cancelHB()
		<-hbDone
	}
	noteCtx, cancelNote := context.WithCancel(childCtx)
	noteDone := make(chan struct{})
	go func() {
		defer close(noteDone)
		s.notify.run(noteCtx)
	}()
	s.stopNote = func() {
		cancelNote()
		<-noteDone
	}
	if strings.HasPrefix(s.cfg.Worker, "worker:") {
		delivCtx, cancelDeliv := context.WithCancel(childCtx)
		delivDone := make(chan struct{})
		go func() {
			defer close(delivDone)
			s.deliverLoop(delivCtx)
		}()
		s.stopDeliv = func() {
			cancelDeliv()
			<-delivDone
		}
	}
	acceptDone := make(chan struct{})
	go func() {
		defer close(acceptDone)
		s.accept()
	}()

	var cause stopCause
	select {
	case <-ctx.Done():
		cause = stopCause{reason: "context: " + context.Cause(ctx).Error()}
	case sig := <-sigs:
		cause = stopCause{reason: "signal: " + sig.String()}
	case cause = <-s.stopCh:
	}
	if cause.grace <= 0 {
		cause.grace = s.cfg.Grace
	}
	err := s.teardown(cause)
	<-acceptDone
	s.conns.Wait()
	return err
}

// start runs the start order from session.json on; the locks are held.
func (s *server) start() error {
	prev := prevSupervisor(s.dir, s.cfg.Proc)
	if err := s.persist("", false); err != nil {
		return err
	}
	if s.cfg.Seams != nil {
		// A recycled pid may have left a marker and stamp at our paths.
		s.cfg.Seams.cleanup(s.self)
	}
	run, err := s.launch(s.cfg.Opts.SessionID, s.cfg.Opts.Resume, causeStart)
	if err != nil {
		return err
	}
	if err := s.fillSessionID(run); err != nil {
		return err
	}
	if s.cfg.PromptFile != "" {
		b, err := os.ReadFile(s.cfg.PromptFile)
		if err != nil {
			return err
		}
		if err := run.Send(string(b)); err != nil {
			return fmt.Errorf("prompt: %w", err)
		}
	}
	// Journaled before the socket binds, so the key every allow is verified
	// against is on record before the first allow can arrive.
	if s.approverFP != "" {
		s.row("approver", map[string]any{"fingerprint": s.approverFP})
	} else {
		s.row("approver", map[string]any{"fingerprint": "none", "why": s.cfg.ApproverWhy})
	}
	// A stale socket here is our own: only the sup.lock holder binds this path.
	if err := os.Remove(s.sock); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: s.sock, Net: "unix"})
	if err != nil {
		return err
	}
	s.ln = ln
	if s.cfg.wrapListener != nil {
		s.ln = s.cfg.wrapListener(ln)
	}
	if err := os.Chmod(s.sock, 0o600); err != nil {
		return err
	}
	if err := WriteSupJSON(s.dir, SupJSON{PID: s.self, Start: s.selfStart, Socket: s.sock}); err != nil {
		return err
	}
	if s.cfg.Pane != "" {
		s.stampPane()
	}
	s.row("start", map[string]any{
		"engine": s.cfg.Engine, "pid": s.self, "child_pid": run.Engine.Pid(), "resume": s.cfg.Opts.Resume,
	})
	s.notify.start(s.childCtx, s.cfg.Engine, s.sessionID(), s.self, s.sess.Sup.Host, prev)
	return nil
}

// fillSessionID takes a server-minted session's id from the child, which
// reports it once Start returns; the tap may already have recorded it.
func (s *server) fillSessionID(run *Run) error {
	if s.sessionID() == "" {
		s.sessionSeen(run.Engine.(*tap).childSessionID())
	}
	s.sessMu.Lock()
	defer s.sessMu.Unlock()
	if s.sess.SessionID == "" {
		return errors.New("child reported no valid session id")
	}
	if s.sess.LaunchSessionID != "" {
		return nil
	}
	s.sess.LaunchSessionID = s.sess.SessionID
	return WriteSession(s.dir, s.sess)
}

// stampPane points the pane's @crew_sup at sup.json, so pane checks see the
// engine behind the supervisor. A failed stamp is journaled: the worker runs
// on, and those checks see a bare pane.
func (s *server) stampPane() {
	if err := s.stampOwnPane(); err != nil {
		s.row("error", map[string]any{"text": "pane stamp: " + err.Error()})
	}
}

// stampOwnPane stamps the pane only when its process is this supervisor's
// parent, as supctl.LiveStamp requires: TMUX_PANE reaches the engine's
// children, so a supervisor nested under a lead would otherwise overwrite
// the lead's live stamp with one that can never be live there.
func (s *server) stampOwnPane() error {
	path, err := filepath.Abs(filepath.Join(s.dir, SupFile))
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(s.childCtx, postTimeout)
	defer cancel()
	out, err := s.cfg.Tmux.Run(ctx, "display-message", "-p", "-t", s.cfg.Pane, "#{pane_pid}")
	if err != nil {
		return err
	}
	if pid, err := strconv.Atoi(strings.TrimSpace(out)); err != nil || pid != s.cfg.parentPID() {
		return fmt.Errorf("pane %s is not this supervisor's parent", s.cfg.Pane)
	}
	_, err = s.cfg.Tmux.Run(ctx, "set-option", "-p", "-t", s.cfg.Pane, "@crew_sup", path)
	return err
}

// launch starts a child on sid holding session.lock; callers hold cmdMu or
// have not started serving yet.
func (s *server) launch(sid string, resume bool, by launchCause) (*Run, error) {
	if s.cfg.Gate != nil {
		if err := s.cfg.Gate.Verify(); err != nil {
			return nil, fmt.Errorf("pi gate: %w", err)
		}
	}
	s.mu.Lock()
	sl := s.sessLock
	done := slices.Clone(s.seamsDone)
	s.launching = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.launching = false
		s.mu.Unlock()
	}()
	o := s.cfg.Opts
	o.SessionID, o.Resume = sid, resume
	if seams := s.cfg.Seams; seams != nil {
		// A marker left at launch lost the race to a planned stop; the new
		// child never wrote it.
		s.dropMarker()
		// A resume continues the session the note belongs to; re-stamping would
		// back-date a note the lead already wrote.
		if by == causeStart || by == causeSeam {
			if err := seams.prepare(s.self); err != nil {
				return nil, fmt.Errorf("seam stamp: %w", err)
			}
		}
		o.Env = append(slices.Clone(o.Env), seams.env(s.self, done)...)
	}
	o.Inherit = []*os.File{sl.File()}
	o.Frames = s.journal.Frames(s.sessionID)
	eng, err := s.cfg.Factory(o)
	if err != nil {
		return nil, err
	}
	run := &Run{
		Name:    s.cfg.Engine,
		Engine:  &tap{Engine: eng, ch: make(chan event.Event), seen: s.sessionSeen, sid: s.sessionID, fault: s.fault, idle: s.idle, blocked: s.denyBreak, peek: s.peekHook()},
		Policy:  s.cfg.Policy,
		Journal: s.journal,
		Budget:  s.cfg.Budget,
		Table:   s.table,
		// A nil notifier's changed is a no-op.
		OnChange: s.notify.changed,
	}
	if err := run.Start(s.childCtx); err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.run, s.state, s.token, s.childTake, s.planned = run, stateRunning, "", false, false
	// Set before watch starts: a child that dies at once must find its cause.
	s.runCause, s.runStarted = by, time.Now()
	s.mu.Unlock()
	go s.watch(run)
	return run, nil
}

// tap forwards the engine's events, reporting each init's session id so
// session.json follows a session the child forked. SessionID is the
// supervisor's validated id, never the child's raw report.
type tap struct {
	event.Engine
	ch    chan event.Event
	seen  func(string)
	sid   func() string
	fault *faultActor
	idle  *idleActor
	// blocked runs off the tap's goroutine: the hold's bus post can be slow.
	blocked func(string)
	peek    func(event.Event) // nil when no pane view
}

func (t *tap) SessionID() string { return t.sid() }

func (t *tap) childSessionID() string { return t.Engine.SessionID() }

func (t *tap) Start(ctx context.Context) error {
	if err := t.Engine.Start(ctx); err != nil {
		return err
	}
	go func() {
		defer close(t.ch)
		for ev := range t.Engine.Events() {
			if ev.Kind == event.KindInit && ev.SessionID != "" {
				t.seen(ev.SessionID)
			}
			t.fault.enqueue(ev)
			t.idle.observe(ev)
			if ev.Kind == event.KindBlocked {
				go t.blocked(ev.Text)
			}
			if t.peek != nil {
				t.peek(ev)
			}
			t.ch <- ev
		}
	}()
	return nil
}

func (t *tap) Events() <-chan event.Event { return t.ch }

// peekHook is cfg.Peek fed copies of each event with every string the view
// can show scrubbed as the journal scrubs them, or nil with no view.
func (s *server) peekHook() func(event.Event) {
	if s.cfg.Peek == nil {
		return nil
	}
	sc := func(v string) string {
		if v == "" {
			return v
		}
		return scrubText(s.scrub, v)
	}
	return func(ev event.Event) {
		ev.Raw = nil
		ev.Text, ev.Tool = sc(ev.Text), sc(ev.Tool)
		ev.Detail.Command, ev.Detail.Path, ev.Detail.URL = sc(ev.Detail.Command), sc(ev.Detail.Path), sc(ev.Detail.URL)
		if ev.Req != nil {
			r := *ev.Req
			r.Tool = sc(r.Tool)
			ev.Req = &r
		}
		s.cfg.Peek(ev)
	}
}

// testServer, when set, sees the server once its fault actor exists.
var testServer func(*server)

// faultSend delivers a continue to the run that is live when it is called.
// The run does not exist yet when the actor is constructed. A run that is
// not live is an error and is not journaled.
func (s *server) faultSend(text string) error {
	run, sent, err := s.beginSend()
	if err != nil {
		return errors.New("not running")
	}
	defer sent()
	if run == nil {
		return errors.New("not running")
	}
	if err := run.Send(text); err != nil {
		s.row("error", map[string]any{"text": "fault send: " + err.Error()})
		return err
	}
	return nil
}

// denyBreak journals an adapter's circuit-breaker hold, denies the live run's
// pending escalations and holds the worker unless another hold stands.
func (s *server) denyBreak(text string) {
	text = scrubText(s.scrub, text)
	s.row("deny_break", map[string]any{"text": text})
	s.mu.Lock()
	run := s.run
	s.mu.Unlock()
	if run != nil {
		run.ExpireAll(ReasonDenyBreak)
	}
	s.notify.setHoldIfFree(s.childCtx, text)
}

func (s *server) faultHold(detail string) {
	s.notify.setHold(context.Background(), detail, "", false)
}

func (s *server) faultClear() {
	s.notify.clearHold(context.Background())
}

func (s *server) faultHoldDetail() string {
	n := s.notify
	if n == nil {
		return ""
	}
	n.mu.Lock()
	d := n.hold
	n.mu.Unlock()
	return d
}

// watch tears down when run's child exits without pause or teardown asking,
// except that an armed child that left a restart marker relaunches at the
// seam, and a resumed child exiting within ResumeGrace pauses the worker.
// It decides under s.mu alone and never waits on cmdMu while planned is set:
// a pause or teardown holding cmdMu owns that exit.
func (s *server) watch(run *Run) {
	<-run.Done()
	s.mu.Lock()
	unplanned := s.run == run && !s.planned
	early := s.runCause != causeStart && s.runCause != causeSeam && time.Since(s.runStarted) < s.cfg.ResumeGrace
	by := s.runCause
	s.mu.Unlock()
	switch {
	case !unplanned:
	case s.cfg.Seams != nil && s.markerExists():
		s.freshSeam(run)
	case early:
		s.resumeExited(run, by)
	default:
		s.requestStop(stopCause{reason: "child exited", child: true})
	}
}

// resumeExited pauses the worker after a resumed child exited at start;
// sup.lock, the socket and sup.json stay.
func (s *server) resumeExited(run *Run, by launchCause) {
	s.cmdMu.Lock()
	defer s.cmdMu.Unlock()
	s.mu.Lock()
	if s.run != run || s.planned || s.stopping {
		s.mu.Unlock()
		return
	}
	s.planned = true
	sl := s.sessLock
	s.sessLock = nil
	s.state, s.token, s.childTake = statePaused, "", false
	s.mu.Unlock()
	run.ExpireAll(ReasonPaused)
	var rerr error
	if sl != nil {
		rerr = sl.Release()
	}
	exit := "exit 0"
	if err := run.Engine.Wait(); err != nil {
		exit = err.Error()
	}
	exit = scrubText(s.scrub, exit)
	fields := map[string]any{"child_error": exit}
	if rerr != nil {
		fields["error"] = SessionLockFile + ": " + rerr.Error()
	}
	s.row("resume_failed", fields)
	s.notify.setHold(s.childCtx, by.holdKind()+" resume failed: child exited at start: "+exit, "", false)
}

func (s *server) markerExists() bool {
	_, err := os.Lstat(s.cfg.Seams.marker(s.self))
	return err == nil
}

// dropMarker removes a restart marker an armed child left, so a marker that
// lost the race to a planned stop never fires later.
func (s *server) dropMarker() {
	if s.cfg.Seams != nil {
		_ = os.Remove(s.cfg.Seams.marker(s.self))
	}
}

// freshSeam relaunches the lead fresh at the seam its restart marker names,
// under lead-launcher.sh's outer-loop rules. sup.lock and session.lock stay
// held throughout: the server's own session.lock handle passes to the new
// child (I9).
func (s *server) freshSeam(run *Run) {
	s.cmdMu.Lock()
	defer s.cmdMu.Unlock()
	s.mu.Lock()
	if s.run != run || s.planned || s.stopping {
		s.mu.Unlock()
		return
	}
	done := slices.Clone(s.seamsDone)
	s.mu.Unlock()
	exited := stopCause{reason: "child exited", child: true}
	stage, why, found := readMarker(s.cfg.Seams.marker(s.self), time.Now())
	if !found {
		s.requestStop(exited)
		return
	}
	if why == "" {
		why = seamRefusal(done, stage)
	}
	if why != "" {
		s.row("error", map[string]any{"text": "seam refused: " + why})
		s.post("failed", func(ctx context.Context, p Poster) error {
			return p.Status(ctx, "failed", "lead-launcher: "+why, false)
		})
		s.requestStop(exited)
		return
	}
	text := s.cfg.Seams.ExecuteText
	if stage == "review" {
		text = s.cfg.Seams.ReviewText
	}
	var sid string
	switch s.cfg.Caps.SessionIDSource {
	case capability.PreMinted:
		sid = newSessionUUID()
	case capability.ServerMinted:
	}
	// Taken before launch: the tap may record the new child's id before launch returns.
	prev := s.sessionID()
	s.mu.Lock()
	s.seamsDone = append(s.seamsDone, stage)
	s.mu.Unlock()
	next, err := s.launch(sid, false, causeSeam)
	if err != nil {
		s.row("error", map[string]any{"text": "relaunch: " + err.Error()})
		s.requestStop(exited)
		return
	}
	if sid == "" {
		sid = next.Engine.(*tap).childSessionID()
		if why := s.relaunchRefusal(prev, sid); why != "" {
			s.row("error", map[string]any{"text": "relaunch: " + why})
			s.requestStop(stopCause{reason: "relaunch: " + why})
			return
		}
		s.sessionSeen(sid)
	}
	if err := s.persistSeam(sid); err != nil {
		s.row("error", map[string]any{"text": "session.json: " + err.Error()})
	}
	if err := writeLeadRecord(s.cfg.Seams.CrewDir, workerBranch(s.cfg.Worker), s.cfg.Engine, sid); err != nil {
		s.row("error", map[string]any{"text": "lead record: " + err.Error()})
	}
	s.post("relaunch", func(ctx context.Context, p Poster) error { return p.Relaunch(ctx, stage, sid) })
	s.row("relaunch", map[string]any{"stage": stage, "session": sid})
	if err := next.Send(text); err != nil {
		s.row("error", map[string]any{"text": "relaunch prompt: " + err.Error()})
		s.requestStop(stopCause{reason: "relaunch prompt: " + err.Error()})
	}
}

// relaunchRefusal is why a server-minted relaunch's child id cannot be the
// fresh session; "" takes it.
func (s *server) relaunchRefusal(prev, sid string) string {
	switch {
	case sid == "":
		return "child reported no session id"
	case !s.cfg.Caps.ValidSessionID(sid):
		return "child session id is not " + s.cfg.Caps.SessionIDShape() + ": " + clip(sid)
	case sid == prev:
		return "child kept the last session id " + clip(sid)
	}
	return ""
}

// post runs f against the poster within postTimeout and journals its error; a
// nil poster posts nothing.
func (s *server) post(what string, f func(context.Context, Poster) error) {
	if s.cfg.Poster == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(s.childCtx), postTimeout)
	defer cancel()
	if err := f(ctx, s.cfg.Poster); err != nil {
		s.row("error", map[string]any{"text": what + " post: " + err.Error()})
	}
}

// newSessionUUID is a random (v4) session id in the pre-minted shape.
func newSessionUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never fails
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func (s *server) requestStop(c stopCause) {
	s.stopOnce.Do(func() {
		s.mu.Lock()
		s.stopping = true
		s.mu.Unlock()
		s.stopCh <- c
	})
}

// sessionSeen takes a new child-reported session id only in the engine's shape
// RunRun accepts: it becomes the value of --resume or --session-id.
func (s *server) sessionSeen(id string) {
	s.sessMu.Lock()
	if id == s.sess.SessionID {
		s.sessMu.Unlock()
		return
	}
	if !s.cfg.Caps.ValidSessionID(id) {
		s.sessMu.Unlock()
		s.row("error", map[string]any{"text": "child session id is not " + s.cfg.Caps.SessionIDShape() + ", kept the last one: " + clip(id)})
		return
	}
	s.sess.SessionID = id
	err := WriteSession(s.dir, s.sess)
	s.sessMu.Unlock()
	if err != nil {
		s.row("error", map[string]any{"text": "session.json: " + err.Error()})
	}
}

// persist writes session.json with sid as the latest session id (empty keeps
// the last one) and the supervisor record's ended mark.
func (s *server) persist(sid string, ended bool) error {
	s.sessMu.Lock()
	defer s.sessMu.Unlock()
	if sid != "" {
		s.sess.SessionID = sid
	}
	s.sess.Sup.Ended = ended
	return WriteSession(s.dir, s.sess)
}

// persistSeam records sid as a seam's fresh session, launched and latest.
func (s *server) persistSeam(sid string) error {
	s.sessMu.Lock()
	defer s.sessMu.Unlock()
	s.sess.LaunchSessionID, s.sess.SessionID, s.sess.Sup.Ended = sid, sid, false
	return WriteSession(s.dir, s.sess)
}

// teardown runs in this order: stopping, escalation rows stopped (so the
// denials below post no working), delivery stopped, open requests denied, child stopped,
// session.lock released, socket and sup.json removed, session.json ended,
// stop journaled, exited posted, sup.lock closed last.
func (s *server) teardown(c stopCause) error {
	s.mu.Lock()
	s.stopping = true
	s.mu.Unlock()
	s.cmdMu.Lock()
	defer s.cmdMu.Unlock()

	s.mu.Lock()
	run, running := s.run, s.state == stateRunning
	s.state, s.planned = stateStopping, true
	s.mu.Unlock()
	s.stopNote()
	s.stopDeliv()

	var err error
	var childErr string
	if run != nil && running {
		reason := ReasonStopping
		if c.child {
			reason = ReasonChildGone
		}
		run.ExpireAll(reason)
		serr := run.Shutdown(c.grace)
		if !closed(run.Done()) {
			err = fmt.Errorf("child not stopped: %w", serr)
		} else if serr != nil {
			childErr = serr.Error()
		}
	}
	clean := err == nil

	s.mu.Lock()
	sl := s.sessLock
	s.sessLock = nil
	s.mu.Unlock()
	if sl != nil {
		err = errors.Join(err, sl.Release())
	}

	s.mu.Lock()
	s.closing = true
	for conn := range s.reading {
		_ = conn.SetReadDeadline(time.Now())
	}
	s.mu.Unlock()
	if s.ln != nil {
		_ = s.ln.Close()
	}
	err = errors.Join(err, removeIfExists(s.sock), removeIfExists(filepath.Join(s.dir, SupFile)))

	var sid string
	if run != nil {
		sid = run.Engine.SessionID()
	}
	err = errors.Join(err, s.persist(sid, clean))
	if s.cfg.Seams != nil {
		s.cfg.Seams.cleanup(s.self)
	}

	fields := map[string]any{"reason": c.reason, "clean": clean}
	if childErr != "" {
		fields["child_error"] = childErr
	}
	if err != nil {
		fields["error"] = err.Error()
	}
	if n := s.journal.Dropped(); n > 0 {
		fields["journal_dropped"] = n
	}
	if jerr := s.journal.Err(); jerr != nil {
		fields["journal_error"] = jerr.Error()
	}
	s.row("stop", fields)

	if s.cfg.Poster != nil && strings.HasPrefix(s.cfg.Worker, "worker:") {
		pctx, cancel := context.WithTimeout(context.WithoutCancel(s.childCtx), postTimeout)
		if perr := s.cfg.Poster.Exited(pctx); perr != nil {
			s.row("error", map[string]any{"text": "exited post: " + perr.Error()})
		}
		cancel()
	}

	s.stopHB()
	err = errors.Join(err, s.journal.Close(), s.supLock.Release())
	s.result = err
	close(s.finished)
	return err
}

func removeIfExists(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func closed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// accept serves connections until teardown closes the listener. A failed
// accept (EMFILE, ECONNABORTED) is journaled and retried with a backoff.
func (s *server) accept() {
	var backoff time.Duration
	for {
		c, err := s.ln.AcceptUnix()
		if err == nil {
			backoff = 0
			s.conns.Add(1)
			go s.serveConn(c)
			continue
		}
		s.mu.Lock()
		closing := s.closing
		s.mu.Unlock()
		if closing || errors.Is(err, net.ErrClosed) {
			return
		}
		backoff = min(max(2*backoff, acceptBackoffMin), acceptBackoffMax)
		s.row("error", map[string]any{"text": fmt.Sprintf("accept: %v (retry in %v)", err, backoff)})
		time.Sleep(backoff)
	}
}

// serveConn reads one request line, answers one reply line and closes.
func (s *server) serveConn(c *net.UnixConn) {
	defer s.conns.Done()
	defer func() { _ = c.Close() }()
	var rep Reply
	req, err := s.readRequest(c)
	if err != nil {
		rep = refused("bad request: " + err.Error())
	} else {
		rep = s.handle(c, req)
	}
	rep.V = ProtocolV
	_ = json.NewEncoder(c).Encode(rep)
}

// readRequest decodes the request line; teardown unblocks a peer that never
// sends one by expiring the read.
func (s *server) readRequest(c *net.UnixConn) (Request, error) {
	var req Request
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return req, errors.New("supervisor stopping")
	}
	s.reading[c] = struct{}{}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.reading, c)
		s.mu.Unlock()
	}()
	err := json.NewDecoder(io.LimitReader(c, maxRequest)).Decode(&req)
	return req, err
}

func (s *server) row(kind string, fields map[string]any) {
	_ = s.journal.Row(kind, s.sessionID(), "", fields)
}

// sessionID is the latest valid child-reported session id. It takes only
// sessMu, which is never held while waiting on an engine, so adapters may
// call it through Frames under their own locks.
func (s *server) sessionID() string {
	s.sessMu.Lock()
	defer s.sessMu.Unlock()
	return s.sess.SessionID
}

// waitsOn reports the children something in this process waits on itself, which
// the reaper must skip: the engine child, any child while a launch has not
// recorded its pid yet, and children in our own process group. The engine runs
// in its own session, so no orphan from its tree can be in our group; only a
// child this process started without Setsid is.
func (s *server) waitsOn(pid int) bool {
	s.mu.Lock()
	own := s.launching || s.run != nil && s.run.Engine.Pid() == pid
	s.mu.Unlock()
	if own || paneChild.owns(pid) {
		return true
	}
	pgid, err := syscall.Getpgid(pid)
	return err != nil || pgid == syscall.Getpgrp()
}

// childPGID is the last child's process group (Setsid makes it the child's
// pid); a dead child's group still marks its leftover descendants.
func (s *server) childPGID() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.run == nil {
		return 0
	}
	return s.run.Engine.Pid()
}
