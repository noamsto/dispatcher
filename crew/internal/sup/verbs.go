package sup

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/sup/approver"
	"github.com/noamsto/dispatcher/crew/internal/sup/event"
	"github.com/noamsto/dispatcher/crew/internal/sup/liveness"
	"github.com/noamsto/dispatcher/crew/internal/sup/lock"
	"github.com/noamsto/dispatcher/crew/internal/sup/peer"
	"github.com/noamsto/dispatcher/crew/internal/sup/transcript"
)

// turnPoll is how often a verb waiting for turn_end re-reads the history.
const turnPoll = 10 * time.Millisecond

func refused(msg string) Reply { return Reply{Error: msg} }

// decisionVerb reports the verbs whose peer must be pinned and placed outside
// the child's tree: resume and respond, which settle or resume work and are
// journaled with the peer on every call, and show, which feeds a decision and
// is journaled only when refused.
func decisionVerb(verb string) bool {
	return verb == "resume" || verb == "respond" || verb == "show"
}

// handle places the peer, refuses another uid for every verb, then runs the
// verb; a decision verb's refusal here is journaled with its peer too.
func (s *server) handle(c *net.UnixConn, req Request) Reply {
	p := peer.Place(s.cfg.Proc, s.cfg.Peers, c, s.self, s.childPGID(), decisionVerb(req.Verb))
	refuse := func(msg string) Reply {
		if decisionVerb(req.Verb) {
			f := peerFields(p, req.Verb)
			f["error"] = msg
			_ = s.journal.Row("refused", s.sessionID(), req.Req, f)
		}
		return refused(msg)
	}
	if errors.Is(p.Err, peer.ErrUID) {
		return refuse("peer refused: uid")
	}
	if req.V != ProtocolV {
		return refuse("unsupported protocol version")
	}
	switch req.Verb {
	case "status":
		return s.status()
	case "send":
		return s.send(req, p)
	case "interrupt":
		return s.interrupt()
	case "pause":
		return s.pause(req, p)
	case "resume":
		return s.resume(req, p)
	case "stop":
		return s.stop(req, p)
	case "show":
		return s.show(req, p)
	case "respond":
		return s.respond(req, p)
	case "scope":
		return s.scope()
	}
	return refused(fmt.Sprintf("unknown verb %q", req.Verb))
}

func (s *server) status() Reply {
	s.mu.Lock()
	run, state, unconfirmed := s.run, s.state, s.unconfirmed
	if s.stopping {
		state = stateStopping
	}
	s.mu.Unlock()
	rep := Reply{
		OK: true, State: state, Turn: string(liveness.StatusIdle), Engine: s.cfg.Engine,
		SessionID:      s.sessionID(),
		Work:           homePlaceholder(s.cfg.Opts.Work, s.home),
		JournalAgeS:    int(s.journal.NewestAge().Seconds()),
		JournalDropped: s.journal.Dropped(),
		Unconfirmed:    unconfirmed && state == statePaused,
		Tmux:           s.cfg.TmuxSocket,
		Pane:           s.cfg.Pane,
		Approver:       s.approverFP,
	}
	if err := s.journal.Err(); err != nil {
		rep.JournalError = scrubText(s.scrub, err.Error())
	}
	if run == nil {
		return rep
	}
	if state == stateRunning {
		rep.Turn = turn(run.Mon.Status())
	}
	rep.Awaiting = run.AwaitOpen()
	now := time.Now()
	for _, e := range run.Pending() {
		rep.Pending = append(rep.Pending, Pending{
			Req: e.ID, Class: string(e.Class), Tool: e.Req.Tool,
			Summary: scrubText(s.scrub, clip(summary(e.Req))),
			AgeS:    int(now.Sub(e.Issued).Seconds()),
		})
	}
	return rep
}

// scope reports the push scope pinned at start. Read-only and secret-free, it
// is open to the child and its descendants: handle's uid check is its only gate.
func (s *server) scope() Reply {
	sc := s.cfg.Scope
	return Reply{OK: true, Scope: &Scope{
		Branch: workerBranch(s.cfg.Worker), WorkerID: s.cfg.Worker, CrewID: s.cfg.Crew.ID,
		Slug: sc.Slug, PushURL: sc.PushURL, Base: sc.Base,
	}}
}

func turn(st liveness.Status) string {
	switch st {
	case liveness.StatusActive, liveness.StatusStale:
		return string(st)
	case liveness.StatusIdle, liveness.StatusExited:
	}
	return string(liveness.StatusIdle)
}

func turnOpen(run *Run) bool {
	st := run.Mon.Status()
	return st == liveness.StatusActive || st == liveness.StatusStale
}

func summary(r *event.Request) string {
	for _, v := range []string{r.Detail.Command, r.Detail.Path, r.Detail.URL, r.Detail.Domain, r.Detail.Server} {
		if v != "" {
			return v
		}
	}
	return r.Tool
}

// homePlaceholder rewrites a leading home dir to $HOME and nothing else: the
// reply's Work must stay a path takeover can stat, so the user name inside a
// path outside home (a worker TMPDIR under /home/<user>) is left alone.
func homePlaceholder(work, home string) string {
	if home == "" {
		return work
	}
	if rest, ok := strings.CutPrefix(work, home); ok && (rest == "" || rest[0] == '/') {
		return "$HOME" + rest
	}
	return work
}

// scrubText passes one string through sc; an unscrubbable string is dropped
// rather than shown raw.
func scrubText(sc *transcript.Scrubber, text string) string {
	raw, err := json.Marshal(text)
	if err != nil {
		return ""
	}
	out, err := sc.Scrub(raw)
	if err != nil {
		return ""
	}
	var v string
	if json.Unmarshal(out, &v) != nil {
		return ""
	}
	return v
}

// running returns the live run, or why work cannot be sent to it now.
func (s *server) running() (*Run, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.stopping:
		return nil, errors.New("supervisor stopping")
	case s.state == statePaused:
		return nil, errors.New("session paused")
	case s.state == stateTakeover:
		return nil, errors.New("takeover open")
	}
	return s.run, nil
}

// beginSend is running for a send: it refuses while an Idle pause decides,
// and counts the send until the returned func runs, after run.Send has opened
// the turn, so that pause never finds the turn idle with a send in flight.
func (s *server) beginSend() (*Run, func(), error) {
	run, err := s.running()
	if err != nil {
		return nil, nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pausing {
		return nil, nil, errors.New("pause in progress")
	}
	s.sending++
	return run, func() {
		s.mu.Lock()
		s.sending--
		s.mu.Unlock()
	}, nil
}

func (s *server) send(req Request, p peer.Placement) Reply {
	origin := "cli"
	if p.Err != nil || p.Descendant {
		origin = "child"
	}
	return s.sendAs(origin, req.Text, req.Wait, p.Descendant)
}

// sendAs delivers text. origin child is both a descendant and a place
// error. During a quota or auth hold only a descendant is answered OK
// without sending; a place error is refused. cli clears the hold and sends.
// During a permission hold a descendant is likewise answered OK without sending.
func (s *server) sendAs(origin, text string, wait bool, descendant bool) Reply {
	run, sent, err := s.beginSend()
	if err != nil {
		return refused("send: " + err.Error())
	}
	defer sent()
	proceed, gen := true, uint64(0)
	if s.fault != nil {
		proceed, gen = s.fault.allowSend(origin)
	}
	if !proceed {
		if descendant {
			return Reply{OK: true, Origin: "child"}
		}
		return refused("send: quota or auth hold")
	}
	if descendant && s.notify.holdIs("permission:") {
		return Reply{OK: true, Origin: "child"}
	}
	delivered := "between-turn"
	if turnOpen(run) {
		delivered = "mid-turn"
	}
	mark := run.Mark()
	if err := run.Send(text); err != nil {
		return refused("send: " + err.Error())
	}
	if s.fault != nil {
		s.fault.finishSend(gen)
	}
	s.notify.clearHoldIf(s.childCtx, "permission:")
	// Work from outside the worker ends an idle stretch; the lead's own tree
	// cannot lift its quiet: hold.
	if origin != "child" {
		s.notify.clearHoldIf(s.childCtx, quietPrefix)
		s.idle.reset()
	}
	_ = s.journal.Row("send", s.sessionID(), "", map[string]any{"origin": origin, "delivered": delivered})
	rep := Reply{OK: true, Delivered: delivered, Origin: origin}
	if !wait {
		return rep
	}
	end, err := s.waitTurnEnd(run, mark, 0, false)
	rep.Text = run.TextSince(mark)
	switch {
	case err != nil:
		rep.OK, rep.Error = false, "send: "+err.Error()
	case end.IsError:
		rep.OK, rep.Error = false, "send: turn ended in error: "+end.Text
	}
	return rep
}

// waitTurnEnd waits for a turn_end recorded at or after mark or, with idleOK,
// for the turn to be closed already; timeout 0 waits until the run ends. It
// polls the history instead of Run.WaitFor, whose shared cursor would let
// concurrent waiters consume each other's turn_end.
func (s *server) waitTurnEnd(run *Run, mark int, timeout time.Duration, idleOK bool) (event.Event, error) {
	tick := time.NewTicker(turnPoll)
	defer tick.Stop()
	var deadline <-chan time.Time
	if timeout > 0 {
		t := time.NewTimer(timeout)
		defer t.Stop()
		deadline = t.C
	}
	for {
		done := closed(run.Done())
		evs := run.EventsSince(mark)
		for _, ev := range evs {
			if ev.Kind == event.KindTurnEnd {
				return ev, nil
			}
		}
		mark += len(evs)
		if done {
			return event.Event{}, ErrExited
		}
		if idleOK && !turnOpen(run) {
			return event.Event{}, nil
		}
		select {
		case <-tick.C:
		case <-run.Done():
		case <-deadline:
			return event.Event{}, ErrTimeout
		case <-s.finished:
			return event.Event{}, ErrExited
		}
	}
}

func (s *server) interrupt() Reply {
	s.mu.Lock()
	run, state, stopping := s.run, s.state, s.stopping
	s.mu.Unlock()
	if stopping {
		return refused("interrupt: supervisor stopping")
	}
	if state != stateRunning || !turnOpen(run) {
		return Reply{OK: true, Turn: string(liveness.StatusIdle)}
	}
	mark := run.Mark()
	if err := run.Interrupt(); err != nil {
		return refused("interrupt: " + err.Error())
	}
	if _, err := s.waitTurnEnd(run, mark, s.cfg.Grace, true); err != nil {
		return refused("interrupt: no turn_end: " + err.Error())
	}
	return Reply{OK: true, Turn: turn(run.Mon.Status())}
}

// refusedTurnOpen refuses an Idle pause while the child's turn runs.
const refusedTurnOpen = "turn open"

// windowMax bounds a take-over's window name in bytes.
const windowMax = 64

// plainWindow reports a window name the hold row can carry: printable ASCII,
// at most windowMax bytes.
func plainWindow(w string) bool {
	if len(w) > windowMax {
		return false
	}
	for i := range len(w) {
		if w[i] < 0x20 || w[i] > 0x7e {
			return false
		}
	}
	return true
}

// pause stops the child and releases session.lock; sup.lock stays held. A
// take-over is also accepted from paused, where the child is already stopped,
// and moves to takeover only when no other process holds session.lock.
func (s *server) pause(req Request, p peer.Placement) Reply {
	takeover := req.Takeover
	f := peerFields(p, "pause")
	f["takeover"], f["window"] = takeover, clip(req.Window)
	s.row("pause", f)
	if takeover && !plainWindow(req.Window) {
		return refused("bad window")
	}
	s.cmdMu.Lock()
	defer s.cmdMu.Unlock()
	if req.AfterTakeover != "" {
		return s.closeTakeover(req.AfterTakeover, req.Unconfirmed)
	}
	s.mu.Lock()
	run, state, stopping := s.run, s.state, s.stopping
	s.mu.Unlock()
	switch {
	case stopping:
		return refused("pause: supervisor stopping")
	case state == statePaused && !takeover:
		return refused("already paused")
	case state == stateTakeover:
		return refused("takeover open")
	}
	if req.Idle && state == stateRunning {
		s.mu.Lock()
		busy := s.sending > 0 || turnOpen(run)
		s.pausing = !busy
		s.mu.Unlock()
		if busy {
			return refused(refusedTurnOpen)
		}
		defer func() {
			s.mu.Lock()
			s.pausing = false
			s.mu.Unlock()
		}()
	}

	var note string
	sid := s.sessionID()
	var perr error
	if state == stateRunning {
		run.ExpireAll(ReasonPaused)
		if turnOpen(run) {
			mark := run.Mark()
			if run.Engine.Interrupt() == nil {
				_, _ = s.waitTurnEnd(run, mark, s.cfg.Grace, true)
			}
		}
		s.mu.Lock()
		s.planned = true
		s.mu.Unlock()
		if err := run.Shutdown(s.cfg.Grace); err != nil {
			if !closed(run.Done()) {
				// The child may still be writing the session: keep session.lock.
				s.mu.Lock()
				s.planned = false
				s.mu.Unlock()
				return refused("pause: child not stopped: " + err.Error())
			}
			note = "child exited with error: " + err.Error()
		}
		sid = run.Engine.SessionID()
		perr = s.persist(sid, false)
	}
	s.dropMarker()

	s.mu.Lock()
	sl := s.sessLock
	s.sessLock = nil
	s.state, s.token = statePaused, ""
	s.mu.Unlock()
	var rerr error
	if sl != nil {
		rerr = sl.Release()
	}
	if err := errors.Join(perr, rerr); err != nil {
		if takeover {
			s.holdPauseFailed(err)
		}
		return Reply{State: statePaused, SessionID: sid, Text: note, Error: "pause: " + err.Error()}
	}
	if !takeover {
		return Reply{OK: true, State: statePaused, SessionID: sid, Text: note}
	}
	return s.openTakeover(sid, req.Window, note, p.Descendant, req.InPlace)
}

// openTakeover moves a paused worker to takeover once session.lock is free:
// a grandchild that kept the child's inherited fd would make the TUI's own
// lock fail, so the probe refuses here, where the hold can name the lock.
func (s *server) openTakeover(sid, window, note string, byChild, inPlace bool) Reply {
	since := time.Now().UTC().Format("2006-01-02T15:04Z")
	probe, err := lock.Acquire(filepath.Join(s.dir, SessionLockFile))
	if errors.Is(err, lock.ErrHeld) {
		s.notify.setHold(s.childCtx, "takeover: refused, session.lock held; paused since "+since, "", true)
		return refused("session busy: session.lock held by another process; worker stays paused")
	}
	if err == nil {
		err = probe.Release()
	}
	if err != nil {
		err = fmt.Errorf("%s: %w", SessionLockFile, err)
		s.holdPauseFailed(err)
		return refused("pause: " + err.Error())
	}
	s.mu.Lock()
	s.state, s.token, s.childTake, s.unconfirmed = stateTakeover, newToken(), byChild, false
	rep := Reply{OK: true, State: s.state, SessionID: sid, Token: s.token, Text: note}
	s.mu.Unlock()
	detail := "takeover: " + window + " since " + since
	if inPlace {
		detail = "takeover: " + window + " in place since " + since + "; hands back once idle and unwatched"
	}
	s.notify.setHold(s.childCtx, detail, window, true)
	return rep
}

// holdPauseFailed names a take-over pause that stopped the child but could not
// open the take-over, so the paused worker shows on the bus.
func (s *server) holdPauseFailed(err error) {
	since := time.Now().UTC().Format("2006-01-02T15:04Z")
	s.notify.setHold(s.childCtx, "takeover: pause failed: "+scrubText(s.scrub, err.Error())+"; paused since "+since, "", true)
}

// closeTakeover ends a take-over whose TUI never took session.lock, or whose
// exit the wrapper could not confirm (unconfirmed): with the matching token,
// takeover moves to paused, which a plain resume leaves.
func (s *server) closeTakeover(tok string, unconfirmed bool) Reply {
	s.mu.Lock()
	if s.state != stateTakeover || subtle.ConstantTimeCompare([]byte(tok), []byte(s.token)) != 1 {
		s.mu.Unlock()
		return refused("takeover token mismatch")
	}
	s.state, s.token, s.childTake, s.unconfirmed = statePaused, "", false, unconfirmed
	s.mu.Unlock()
	since := time.Now().UTC().Format("2006-01-02T15:04Z")
	why := "TUI could not take session.lock"
	if unconfirmed {
		why = "TUI exit not confirmed"
	}
	s.notify.setHold(s.childCtx, "takeover: "+why+"; paused since "+since, "", true)
	return Reply{OK: true, State: statePaused, SessionID: s.sessionID()}
}

func newToken() string {
	var b [8]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never fails
	return hex.EncodeToString(b[:])
}

// resume relaunches the child on the latest session id. It is decision-changing:
// every call is journaled with its peer, and every refusal too.
func (s *server) resume(req Request, p peer.Placement) Reply {
	s.row("peer", peerFields(p, req.Verb))
	refuse := func(msg string) Reply {
		f := peerFields(p, req.Verb)
		f["error"] = msg
		s.row("refused", f)
		return refused(msg)
	}
	if p.Err != nil || p.Descendant {
		return refuse("peer refused")
	}
	s.cmdMu.Lock()
	defer s.cmdMu.Unlock()
	s.mu.Lock()
	state, stopping, token, childTake := s.state, s.stopping, s.token, s.childTake
	s.mu.Unlock()
	ttyResume := req.AfterTakeover == "" && childTake && p.TTY
	switch {
	case stopping:
		return refuse("resume: supervisor stopping")
	case req.AfterTakeover != "" && state != stateTakeover:
		// A stale take-over's token never resumes a later plain pause.
		return refuse("takeover token mismatch")
	case state == stateRunning:
		return refuse("not paused")
	case state == stateTakeover && ttyResume:
		// An engine-opened take-over strands its token; a terminal peer recovers it.
		f := peerFields(p, req.Verb)
		f["takeover_tty_resume"] = true
		s.row("peer", f)
	case state == stateTakeover && subtle.ConstantTimeCompare([]byte(req.AfterTakeover), []byte(token)) != 1:
		return refuse("takeover token mismatch")
	}
	by := causeResume
	if state == stateTakeover {
		by = causeResumeTakeover
	}
	sl, err := lock.Acquire(filepath.Join(s.dir, SessionLockFile))
	if errors.Is(err, lock.ErrHeld) {
		return refuse("session busy")
	}
	if err != nil {
		return refuse(fmt.Sprintf("%s: %v", SessionLockFile, err))
	}
	s.mu.Lock()
	s.sessLock = sl
	s.mu.Unlock()
	sid := s.sessionID()
	run, err := s.launch(sid, true, by)
	if err != nil {
		s.mu.Lock()
		s.sessLock = nil
		s.state, s.token, s.childTake = statePaused, "", false
		s.mu.Unlock()
		s.notify.setHold(s.childCtx, by.holdKind()+" resume failed: "+scrubText(s.scrub, err.Error()), "", false)
		return refuse(errors.Join(fmt.Errorf("resume: %w", err), sl.Release()).Error())
	}
	s.notify.clearHold(s.childCtx)
	s.mu.Lock()
	s.unconfirmed = false
	s.mu.Unlock()
	if by == causeResumeTakeover && s.idle != nil {
		// The resumed child starts no turn: a lead handed back between turns
		// gets the usual continue instead of idling until a msg arrives.
		s.idle.arm()
	}
	rep := Reply{OK: true, State: stateRunning, SessionID: run.Engine.SessionID()}
	if err := s.persist(sid, false); err != nil {
		rep.OK, rep.Error = false, "resume: "+err.Error()
	}
	return rep
}

// peerFields is the peer identity every decision-changing call journals.
func peerFields(p peer.Placement, verb string) map[string]any {
	check := "ok"
	switch {
	case p.Err != nil:
		check = "refused: " + p.Err.Error()
	case p.Descendant:
		check = "refused: descendant"
	}
	return map[string]any{
		"verb": verb, "peer_pid": p.PID, "peer_start": p.Start, "peer_comm": p.Comm, "peer_args": p.Args,
		"peer_tty": p.TTY, "descendant": p.Descendant, "check": check,
	}
}

func (s *server) current() *Run {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.run
}

// digest binds an allow to the exact request show printed.
func digest(r *event.Request) string {
	sum := sha256.Sum256([]byte(r.ID + "\x00" + r.Tool + "\x00" + string(r.Input)))
	return hex.EncodeToString(sum[:])
}

// show reports a held request in full, only secret token spans redacted, so a
// human judges exactly what the digest binds an allow to. Any placed peer
// outside the child's tree may read it: the child's own request grants
// nothing without the approver's signature.
func (s *server) show(req Request, p peer.Placement) Reply {
	refuse := func(msg string) Reply {
		f := peerFields(p, req.Verb)
		f["error"] = msg
		_ = s.journal.Row("refused", s.sessionID(), req.Req, f)
		return refused(msg)
	}
	if p.Err != nil || p.Descendant {
		return refuse("peer refused")
	}
	e, ok := s.current().Lookup(req.Req)
	if !ok {
		return refuse("unknown request")
	}
	in, n, err := s.scrub.RedactTokens(e.Req.Input)
	if err != nil {
		return refuse("show: " + err.Error())
	}
	return Reply{OK: true, Show: &Show{
		Class: string(e.Class), Tool: e.Req.Tool, Input: in, EngineID: e.Req.ID, Digest: digest(e.Req), Redacted: n,
		Approver: s.approverFP,
	}}
}

// verdictApplier is an engine that may apply a verdict other than the one
// requested: claude downgrades an allow_session it cannot scope.
type verdictApplier interface {
	AppliedVerdict(*event.Request, event.Decision) event.Verdict
}

// verdictFits is the class table: the policy answers a plan exit itself, so a
// human may only deny one; answer fits only a question.
func verdictFits(c event.Class, v event.Verdict) bool {
	switch c {
	case event.ClassPermission:
		return v == "allow_once" || v == "allow_session" || v == "deny"
	case event.ClassQuestion:
		return v == "answer" || v == "deny"
	case event.ClassPlan:
		return v == "deny"
	}
	return false
}

// respond settles an escalation with a human's decision. Refusals run in a
// fixed order; every call is journaled with its peer, every refusal too.
func (s *server) respond(req Request, p peer.Placement) Reply {
	row := func(kind string, f map[string]any) { _ = s.journal.Row(kind, s.sessionID(), req.Req, f) }
	row("peer", peerFields(p, req.Verb))
	refuse := func(msg string) Reply {
		f := peerFields(p, req.Verb)
		f["error"] = msg
		row("refused", f)
		return refused(msg)
	}
	if p.Descendant || p.Err != nil {
		return refuse("peer refused")
	}
	s.mu.Lock()
	stopping := s.stopping
	s.mu.Unlock()
	if stopping {
		return refuse("respond: supervisor stopping")
	}
	run := s.current()
	e, known := run.Lookup(req.Req)
	if !known {
		return refuse("unknown request")
	}
	if e.State != EscPending {
		return refuse((&SettledError{State: e.State, Verdict: e.Verdict, At: e.Settled}).Error())
	}
	d := event.Decision{Verdict: event.Verdict(req.Verdict), Reason: req.Reason, Answers: req.Answers}
	allow := d.Verdict == "allow_once" || d.Verdict == "allow_session"
	switch {
	case !verdictFits(e.Class, d.Verdict):
		return refuse("verdict not valid for this class")
	case d.Verdict == "deny" && d.Reason == "":
		return refuse("reason required")
	case allow && subtle.ConstantTimeCompare([]byte(req.Digest), []byte(digest(e.Req))) != 1:
		return refuse("digest mismatch")
	case allow && len(s.cfg.Approver) == 0:
		return refuse("no human confirmation: this supervisor has no approver key")
	case allow && !approver.Verify(s.cfg.Approver, req.Req, req.Digest, req.Verdict, req.Approval):
		// The digest case above makes req.Digest the digest of the request
		// this supervisor holds, so the signature covers exactly that.
		return refuse("no human confirmation")
	}
	if err := run.Policy.Recheck(e.Req, d); err != nil {
		return refuse("policy: " + err.Error())
	}

	applied := d.Verdict
	eng := run.Engine
	if t, ok := eng.(*tap); ok {
		eng = t.Engine
	}
	if a, ok := eng.(verdictApplier); ok {
		applied = a.AppliedVerdict(e.Req, d)
	}
	esc, err := run.Settle(req.Req, d)
	if esc.ID == "" {
		// Answered or expired since the checks above.
		return refuse(err.Error())
	}
	if err == nil && allow {
		if g, ok := run.Policy.(Granter); ok {
			applied = g.Grant(e.Req, applied)
		}
	}
	f := peerFields(p, req.Verb)
	f["engine_id"], f["class"], f["tool"] = e.Req.ID, e.Class, e.Req.Tool
	f["verdict"], f["reason"] = d.Verdict, d.Reason
	if len(d.Answers) > 0 {
		f["answers"] = d.Answers
	}
	rep := Reply{OK: true, Applied: string(applied)}
	if err != nil {
		// The engine respond failed and the request was denied instead.
		rep = Reply{Error: "respond: " + err.Error(), Applied: string(esc.Verdict)}
		f["error"] = err.Error()
	}
	f["applied"] = rep.Applied
	row("answer", f)
	return rep
}

// stop tears down, after the open turn ends when draining, and replies once
// teardown is complete. Any same-uid peer may stop the worker; its peer row is
// evidence of who did, not a gate.
func (s *server) stop(req Request, p peer.Placement) Reply {
	s.row("peer", peerFields(p, req.Verb))
	grace := s.cfg.Grace
	if req.GraceMS > 0 {
		grace = time.Duration(req.GraceMS) * time.Millisecond
	}
	if req.Drain {
		s.mu.Lock()
		run, state, stopping := s.run, s.state, s.stopping
		s.mu.Unlock()
		if !stopping && state == stateRunning && turnOpen(run) {
			_, _ = s.waitTurnEnd(run, run.Mark(), grace, true)
		}
	}
	s.requestStop(stopCause{reason: "stop verb", grace: grace})
	<-s.finished
	if s.result != nil {
		return refused("stop: " + s.result.Error())
	}
	return Reply{OK: true, State: stateStopping}
}
