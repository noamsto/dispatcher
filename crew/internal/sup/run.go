package sup

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/noamsto/dispatcher/crew/internal/sup/event"
	"github.com/noamsto/dispatcher/crew/internal/sup/liveness"
)

// DefaultBudget is how long an escalated request is held: the 24 cycles of
// 300 s a held `crew await` waits.
const DefaultBudget = 24 * 300 * time.Second

// Deny reasons for requests the supervisor answers itself.
const (
	ReasonBudget      = event.ReasonBudget
	ReasonChildGone   = event.ReasonChildGone
	ReasonDenyBreak   = "deny circuit breaker"
	ReasonInterrupted = event.ReasonInterrupted
	ReasonPaused      = event.ReasonPaused
	ReasonStopping    = event.ReasonStopping
)

// clipBytes bounds text and tool payloads in journal rows.
const clipBytes = 2048

var (
	ErrTimeout        = errors.New("timed out waiting for event")
	ErrExited         = errors.New("engine exited before the event arrived")
	ErrUnknownRequest = errors.New("unknown request")
)

// EscState is where an escalated request stands.
type EscState string

const (
	EscPending  EscState = "pending"
	EscAnswered EscState = "answered"
	EscExpired  EscState = "expired"
)

// Escalation is a request the policy escalated, under the id the supervisor
// issued for it. Settled requests stay in the table for the supervisor's life.
type Escalation struct {
	ID     string
	Req    *event.Request
	Class  event.Class
	Reason string // the policy's reason for escalating
	Issued time.Time
	State  EscState
	// Set once the request leaves EscPending: the verdict the engine was sent
	// (deny when a respond failed and fell back) and why.
	Verdict      event.Verdict
	SettleReason string
	Settled      time.Time
}

// SettledError refuses a decision for a request that is no longer pending.
type SettledError struct {
	State   EscState
	Verdict event.Verdict
	At      time.Time
}

func (e *SettledError) Error() string {
	at := e.At.UTC().Format(time.RFC3339)
	if e.State == EscExpired {
		return "expired (at " + at + ")"
	}
	return fmt.Sprintf("already answered (%s at %s)", e.Verdict, at)
}

type escEntry struct {
	Escalation
	run   *Run // the run whose engine asked; the answer goes through it
	timer *time.Timer
}

// escalations is the table of issued ids. A server shares one across the Runs
// of a supervisor's life, so an id from an exited run still reports expired
// and an id is never issued twice.
type escalations struct {
	mu    sync.Mutex
	table map[string]*escEntry
}

func newEscalations() *escalations {
	return &escalations{table: map[string]*escEntry{}}
}

// newID returns an unused 8-hex id; callers hold t.mu.
func (t *escalations) newID() string {
	for {
		var b [4]byte
		_, _ = rand.Read(b[:]) // crypto/rand.Read never fails
		id := hex.EncodeToString(b[:])
		if _, taken := t.table[id]; !taken {
			return id
		}
	}
}

// open lists every pending escalation in the table, whichever run asked,
// oldest first.
func (t *escalations) open() []Escalation {
	t.mu.Lock()
	var out []Escalation
	for _, e := range t.table {
		if e.State == EscPending {
			out = append(out, e.Escalation)
		}
	}
	t.mu.Unlock()
	slices.SortFunc(out, oldestFirst)
	return out
}

func oldestFirst(a, b Escalation) int {
	return cmp.Or(a.Issued.Compare(b.Issued), strings.Compare(a.ID, b.ID))
}

// Run owns one started engine. Every event is recorded and journaled; engine
// requests go to Policy off the event pump, so a slow decision or a held
// escalation never stalls other events.
type Run struct {
	Engine  event.Engine
	Name    string            // registry engine name: picks the shell tool `crew await` runs in
	Policy  Policy            // nil denies every request (DenyAll)
	Journal *Journal          // required
	Mon     *liveness.Monitor // optional; Start creates one with no silence limit
	Budget  time.Duration     // escalation hold; zero selects DefaultBudget
	Table   *escalations      // optional, shared across runs; Start creates one
	// OnChange, when set, runs after an escalation is issued, answered or
	// expired, with the table unlocked.
	OnChange func()

	mu       sync.Mutex
	events   []event.Event
	cursor   int
	notify   chan struct{}
	finished bool
	done     chan struct{}
	awaits   awaits

	// Guarded by Table.mu.
	npending int
	closed   bool // the event stream ended: new escalations expire at once
}

// Start starts the engine and begins pumping its events.
func (r *Run) Start(ctx context.Context) error {
	if r.Mon == nil {
		r.Mon = &liveness.Monitor{}
	}
	if r.Policy == nil {
		r.Policy = DenyAll{}
	}
	if r.Budget <= 0 {
		r.Budget = DefaultBudget
	}
	r.notify = make(chan struct{})
	r.done = make(chan struct{})
	if r.Table == nil {
		r.Table = newEscalations()
	}
	if err := r.Engine.Start(ctx); err != nil {
		return err
	}
	go r.pump()
	return nil
}

func (r *Run) pump() {
	defer close(r.done)
	for ev := range r.Engine.Events() {
		r.record(ev)
		if ev.Kind == event.KindPermission && ev.Req != nil {
			go r.decide(ev.Req)
		}
	}
	r.Table.mu.Lock()
	r.closed = true
	r.Table.mu.Unlock()
	r.ExpireAll(ReasonChildGone)
	r.mu.Lock()
	r.finished = true
	r.wake()
	r.mu.Unlock()
}

// record keeps ev for the run's life, so the raw frame, which nothing reads
// back, is dropped first.
func (r *Run) record(ev event.Event) {
	ev.Raw = nil
	if o, ok := r.Policy.(Observer); ok {
		o.Observe(ev)
	}
	r.Mon.Observe(ev)
	r.mu.Lock()
	r.events = append(r.events, ev)
	r.awaits.observe(r.Name, ev)
	r.wake()
	r.mu.Unlock()
	r.row(string(ev.Kind), "", eventFields(ev))
}

// wake releases every WaitFor sleeper; callers hold r.mu.
func (r *Run) wake() {
	close(r.notify)
	r.notify = make(chan struct{})
}

// row journals one row. A journal write failure must not stop the
// supervisor, so it is dropped.
func (r *Run) row(kind, req string, fields map[string]any) {
	_ = r.Journal.Row(kind, r.Engine.SessionID(), req, fields)
}

func eventFields(ev event.Event) map[string]any {
	m := map[string]any{}
	set := func(k, v string) {
		if v != "" {
			m[k] = clip(v)
		}
	}
	set("tool", ev.Tool)
	set("tool_use_id", ev.ToolUseID)
	set("text", ev.Text)
	set("session_id", ev.SessionID)
	set("detail_kind", ev.Detail.Kind)
	set("command", ev.Detail.Command)
	set("path", ev.Detail.Path)
	set("url", ev.Detail.URL)
	set("server", ev.Detail.Server)
	if ev.IsError {
		m["is_error"] = true
	}
	if ev.Req != nil {
		m["engine_id"] = ev.Req.ID
		m["class"] = ev.Req.Class
		set("tool", ev.Req.Tool)
	}
	return m
}

func clip(s string) string {
	if len(s) <= clipBytes {
		return s
	}
	n := clipBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…[clipped]"
}

func (r *Run) decide(req *event.Request) {
	out := r.Policy.Decide(req)
	if out.Escalate {
		r.escalate(req, out.Reason)
		return
	}
	_, _ = r.deliver(req, "", event.Decision{Verdict: out.Verdict, Reason: out.Reason}, "policy")
}

// deliver sends d for req (id is the issued id, empty for a policy decision)
// and journals it as a decision row unless the escalation path journals it.
// A child left without an answer waits forever, so a failed respond falls back
// to one deny. It returns the decision the engine was last sent.
func (r *Run) deliver(req *event.Request, id string, d event.Decision, source string) (event.Decision, error) {
	if source != "" {
		r.row("decision", id, decisionFields(req, d, source))
	}
	err := r.Engine.Respond(req, d)
	if err == nil {
		return d, nil
	}
	r.record(event.Event{Kind: event.KindError, At: time.Now(), Text: "respond: " + err.Error(), IsError: true})
	fb := event.Decision{Verdict: "deny", Reason: "supervisor error: " + err.Error()}
	r.row("decision", id, decisionFields(req, fb, "fallback"))
	if ferr := r.Engine.Respond(req, fb); ferr != nil {
		r.record(event.Event{Kind: event.KindError, At: time.Now(), Text: "respond fallback: " + ferr.Error(), IsError: true})
	}
	return fb, err
}

func decisionFields(req *event.Request, d event.Decision, source string) map[string]any {
	return map[string]any{
		"engine_id": req.ID, "class": req.Class, "tool": req.Tool,
		"verdict": d.Verdict, "reason": d.Reason, "source": source,
	}
}

func (r *Run) escalate(req *event.Request, reason string) {
	t := r.Table
	t.mu.Lock()
	id := t.newID()
	e := &escEntry{run: r, Escalation: Escalation{
		ID: id, Req: req, Class: req.Class, Reason: reason, Issued: time.Now(), State: EscPending,
	}}
	t.table[id] = e
	r.npending++
	closed := r.closed
	if !closed {
		e.timer = time.AfterFunc(r.Budget, func() { r.expire(id, ReasonBudget) })
	}
	r.Mon.SetPending(r.npending)
	t.mu.Unlock()

	r.row("escalate", id, map[string]any{
		"engine_id": req.ID, "class": req.Class, "tool": req.Tool, "input": req.Input, "reason": reason,
	})
	r.changed()
	if closed {
		r.expire(id, ReasonChildGone)
	}
}

// claim moves a pending escalation to st with verdict d, exactly once. The
// entry may belong to another run sharing the table; its own run is updated.
func (r *Run) claim(id string, st EscState, d event.Decision) (*escEntry, error) {
	t := r.Table
	t.mu.Lock()
	defer t.mu.Unlock()
	e, ok := t.table[id]
	if !ok {
		return nil, ErrUnknownRequest
	}
	if e.State != EscPending {
		return nil, &SettledError{State: e.State, Verdict: e.Verdict, At: e.Settled}
	}
	if e.timer != nil {
		e.timer.Stop()
	}
	e.State, e.Verdict, e.SettleReason, e.Settled = st, d.Verdict, d.Reason, time.Now()
	e.run.npending--
	e.run.Mon.SetPending(e.run.npending)
	return e, nil
}

// applied records the decision the engine was actually sent and snapshots e.
// The table outlives runs, so the closed entry lets go of its run and timer
// (whose callback holds the run too).
func (r *Run) applied(e *escEntry, d event.Decision) Escalation {
	r.Table.mu.Lock()
	defer r.Table.mu.Unlock()
	e.Verdict, e.SettleReason = d.Verdict, d.Reason
	e.run, e.timer = nil, nil
	return e.Escalation
}

// Settle answers the escalation id with d, exactly once. It does not check d
// against the class or re-run the policy; the caller does, and journals the
// answer row with the answering peer. A settled or expired id returns a
// *SettledError carrying the recorded verdict and time; an id never issued
// returns ErrUnknownRequest. When the engine respond fails, the request is
// denied once instead and the error is returned with the deny recorded.
func (r *Run) Settle(id string, d event.Decision) (Escalation, error) {
	e, err := r.claim(id, EscAnswered, d)
	if err != nil {
		return Escalation{}, err
	}
	sent, err := e.run.deliver(e.Req, id, d, "")
	settled := r.applied(e, sent)
	r.changed()
	return settled, err
}

func (r *Run) expire(id, reason string) {
	d := event.Decision{Verdict: "deny", Reason: reason}
	e, err := r.claim(id, EscExpired, d)
	if err != nil {
		return
	}
	e.run.row("expired", id, map[string]any{
		"engine_id": e.Req.ID, "class": e.Class, "tool": e.Req.Tool, "verdict": d.Verdict, "reason": reason,
	})
	sent, _ := e.run.deliver(e.Req, id, d, "")
	r.applied(e, sent)
	r.changed()
}

func (r *Run) changed() {
	if r.OnChange != nil {
		r.OnChange()
	}
}

// ExpireAll denies every pending escalation of this run with reason and
// journals each as expired; interrupt, pause, stop and child exit call it
// before the child stops. Other runs' entries in a shared table are untouched.
func (r *Run) ExpireAll(reason string) {
	var ids []string
	for _, e := range r.pending() {
		ids = append(ids, e.ID)
	}
	for _, id := range ids {
		r.expire(id, reason)
	}
}

// Lookup returns the escalation issued as id, by this or any run sharing the table.
func (r *Run) Lookup(id string) (Escalation, bool) {
	r.Table.mu.Lock()
	defer r.Table.mu.Unlock()
	e, ok := r.Table.table[id]
	if !ok {
		return Escalation{}, false
	}
	return e.Escalation, true
}

// Pending lists this run's pending escalations, oldest first.
func (r *Run) Pending() []Escalation {
	out := r.pending()
	slices.SortFunc(out, oldestFirst)
	return out
}

func (r *Run) pending() []Escalation {
	r.Table.mu.Lock()
	defer r.Table.mu.Unlock()
	var out []Escalation
	for _, e := range r.Table.table {
		if e.run == r && e.State == EscPending {
			out = append(out, e.Escalation)
		}
	}
	return out
}

// AwaitOpen reports whether the worker is inside a `crew await` shell call.
func (r *Run) AwaitOpen() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.awaits.any()
}

func (r *Run) Events() []event.Event {
	return r.EventsSince(0)
}

// EventsSince copies the events recorded at or after mark.
func (r *Run) EventsSince(mark int) []event.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]event.Event(nil), r.events[min(mark, len(r.events)):]...)
}

// Mark is an index into the event history for TextSince.
func (r *Run) Mark() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.events)
}

// TextSince joins the Text events recorded at or after mark.
func (r *Run) TextSince(mark int) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var b strings.Builder
	for _, ev := range r.events[min(mark, len(r.events)):] {
		if ev.Kind == event.KindText {
			b.WriteString(ev.Text)
		}
	}
	return b.String()
}

// WaitFor consumes events in order, skipping those that fail pred, and returns
// the first that matches. Events consumed here are not seen by later calls.
func (r *Run) WaitFor(pred func(event.Event) bool, timeout time.Duration) (event.Event, error) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		r.mu.Lock()
		var ev event.Event
		have := r.cursor < len(r.events)
		if have {
			ev = r.events[r.cursor]
			r.cursor++
		}
		ch, finished := r.notify, r.finished
		r.mu.Unlock()

		switch {
		case have:
			if pred(ev) {
				return ev, nil
			}
		case finished:
			return event.Event{}, ErrExited
		default:
			select {
			case <-ch:
			case <-timer.C:
				return event.Event{}, ErrTimeout
			}
		}
	}
}

func (r *Run) WaitKind(k event.Kind, timeout time.Duration) (event.Event, error) {
	return r.WaitFor(func(e event.Event) bool { return e.Kind == k }, timeout)
}

// SkipPending discards events recorded so far so the next WaitFor sees only new ones.
func (r *Run) SkipPending() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cursor = len(r.events)
}

// Send is a user message; it opens a turn for liveness purposes.
func (r *Run) Send(text string) error {
	r.Mon.Begin()
	return r.Engine.Send(text)
}

// Interrupt denies every pending escalation, then interrupts the engine.
func (r *Run) Interrupt() error {
	r.ExpireAll(ReasonInterrupted)
	return r.Engine.Interrupt()
}

// Turn discards pending events, sends text and waits for the turn to end.
func (r *Run) Turn(text string, timeout time.Duration) (event.Event, error) {
	r.SkipPending()
	if err := r.Send(text); err != nil {
		return event.Event{}, err
	}
	return r.WaitKind(event.KindTurnEnd, timeout)
}

func (r *Run) Done() <-chan struct{} { return r.done }

// Shutdown denies pending escalations (a no-op after a pause or interrupt
// already did), closes the engine gracefully and kills it when grace elapses.
func (r *Run) Shutdown(grace time.Duration) error {
	r.ExpireAll(ReasonStopping)
	res := make(chan error, 1)
	go func() { res <- r.Engine.Close() }()
	var err error
	select {
	case err = <-res:
	case <-time.After(grace):
		kerr := r.Engine.Kill()
		select {
		case cerr := <-res:
			err = errors.Join(kerr, cerr)
		case <-time.After(grace):
			err = errors.Join(kerr, errors.New("shutdown: engine did not exit after kill"))
		}
	}
	select {
	case <-r.done:
	case <-time.After(grace):
		err = errors.Join(err, errors.New("shutdown: event stream still open"))
	}
	return err
}
