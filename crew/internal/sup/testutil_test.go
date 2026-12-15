package sup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/sup/event"
)

// fakeEngine answers each Send with TurnStart, then by message: "ask" raises a
// permission request (r1, r2, ...) and holds the turn until Respond, "weird"
// raises an unknown_request, "hold" stays open, "log" logs a stderr frame;
// anything else emits Text "echo:<msg>" and TurnEnd.
type fakeEngine struct {
	opts   event.Options
	events chan event.Event
	pid    int

	mu        sync.Mutex
	closed    bool
	responded []event.Decision
	interrupt int
	sent      []string
	asked     int

	noTurnStart bool  // Send emits no TurnStart, as claude's stream does
	failRespond int   // Respond fails this many times before succeeding
	stuck       bool  // Close and Kill leave the event stream open
	closeErr    error // Close ends the stream but reports this, like a non-zero exit

	// SessionID has its own lock so the pump's journal rows never wait on mu
	// while Respond holds it to emit.
	smu       sync.Mutex
	sessionID string
}

func newFake(o event.Options) *fakeEngine {
	return &fakeEngine{opts: o, events: make(chan event.Event, 64), sessionID: o.SessionID}
}

// emitLocked sends ev unless the stream is closed; callers hold f.mu.
func (f *fakeEngine) emitLocked(ev event.Event) {
	if f.closed {
		return
	}
	ev.At = time.Now()
	f.events <- ev
}

func (f *fakeEngine) emit(evs ...event.Event) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, ev := range evs {
		f.emitLocked(ev)
	}
}

func (f *fakeEngine) Start(context.Context) error {
	f.emit(event.Event{Kind: event.KindInit, SessionID: f.SessionID()})
	return nil
}

func (f *fakeEngine) Events() <-chan event.Event { return f.events }

func (f *fakeEngine) Send(text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, text)
	if !f.noTurnStart {
		f.emitLocked(event.Event{Kind: event.KindTurnStart})
	}
	switch text {
	case "hold":
	case "ask":
		f.asked++
		f.emitLocked(event.Event{Kind: event.KindPermission, Req: &event.Request{
			ID: fmt.Sprintf("r%d", f.asked), Engine: "fake", Class: event.ClassPermission, Tool: "Bash",
			Detail: event.Detail{Kind: "bash", Command: "touch x"},
			Input:  []byte(`{"command":"touch x"}`),
		}})
	case "log":
		// Logged under f.mu, as adapters log frames under their own locks.
		if f.opts.Frames != nil {
			f.opts.Frames.Log("stderr", json.RawMessage(`"boom on stderr"`))
		}
		f.emitLocked(event.Event{Kind: event.KindTurnEnd})
	case "weird":
		f.emitLocked(event.Event{Kind: event.KindUnknownRequest, Text: "hook_callback"})
		f.emitLocked(event.Event{Kind: event.KindTurnEnd})
	default:
		f.emitLocked(event.Event{Kind: event.KindText, Text: "echo:" + text})
		f.emitLocked(event.Event{Kind: event.KindTurnEnd})
	}
	return nil
}

func (f *fakeEngine) Interrupt() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.interrupt++
	f.emitLocked(event.Event{Kind: event.KindTurnEnd, IsError: true, Text: "aborted"})
	return nil
}

func (f *fakeEngine) Respond(r *event.Request, d event.Decision) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return errors.New("engine closed")
	}
	f.responded = append(f.responded, d)
	if f.failRespond > 0 {
		f.failRespond--
		return errors.New("respond broke")
	}
	f.emitLocked(event.Event{Kind: event.KindText, Text: "decided:" + string(d.Verdict)})
	f.emitLocked(event.Event{Kind: event.KindTurnEnd})
	return nil
}

func (f *fakeEngine) decisions() []event.Decision {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]event.Decision(nil), f.responded...)
}

func (f *fakeEngine) SessionID() string {
	f.smu.Lock()
	defer f.smu.Unlock()
	return f.sessionID
}

func (f *fakeEngine) setSession(id string) {
	f.smu.Lock()
	f.sessionID = id
	f.smu.Unlock()
}

func (f *fakeEngine) setStuck(v bool) {
	f.mu.Lock()
	f.stuck = v
	f.mu.Unlock()
}

func (f *fakeEngine) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed || f.stuck {
		return nil
	}
	f.events <- event.Event{Kind: event.KindExit, At: time.Now()}
	f.closed = true
	close(f.events)
	return f.closeErr
}

func (f *fakeEngine) Kill() error { return errors.Join(f.Close()) }
func (f *fakeEngine) Wait() error { return nil }
func (f *fakeEngine) Pid() int    { return f.pid }

// eventually polls cond until it holds or the deadline passes.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
