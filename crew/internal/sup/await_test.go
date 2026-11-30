package sup

import (
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/sup/event"
)

func toolStart(tool, id, cmd string) event.Event {
	return event.Event{Kind: event.KindToolStart, Tool: tool, ToolUseID: id, Detail: event.Detail{Kind: "bash", Command: cmd}}
}

func toolResult(id string) event.Event {
	return event.Event{Kind: event.KindToolResult, ToolUseID: id}
}

func TestAwaits(t *testing.T) {
	const await = `crew await "$CREW_WORKER_ID" --timeout 300`
	cases := []struct {
		name   string
		engine string
		evs    []event.Event
		want   bool
	}{
		{"claude open", "claude", []event.Event{toolStart("Bash", "a", await)}, true},
		{"claude closed by result", "claude", []event.Event{toolStart("Bash", "a", await), toolResult("a")}, false},
		{"other result keeps it open", "claude", []event.Event{toolStart("Bash", "a", await), toolResult("b")}, true},
		{"pi open", "pi", []event.Event{toolStart("bash", "a", await)}, true},
		{"claude lowercase tool", "claude", []event.Event{toolStart("bash", "a", await)}, false},
		{"pi uppercase tool", "pi", []event.Event{toolStart("Bash", "a", await)}, false},
		{"bare crew await", "claude", []event.Event{toolStart("Bash", "a", "crew await")}, true},
		{"crew awaitx", "claude", []event.Event{toolStart("Bash", "a", "crew awaitx")}, false},
		{"echo crew await", "claude", []event.Event{toolStart("Bash", "a", "echo crew await")}, false},
		{"leading whitespace", "claude", []event.Event{toolStart("Bash", "a", "  \n crew await x")}, true},
		{"env prefix", "claude", []event.Event{toolStart("Bash", "a", "env X=1 crew await x")}, false},
		{"unknown engine", "fake", []event.Event{toolStart("Bash", "a", await)}, false},
		{"reopened", "claude", []event.Event{toolStart("Bash", "a", await), toolResult("a"), toolStart("Bash", "b", await)}, true},
		{"empty", "claude", nil, false},
		{"closed by turn end", "claude", []event.Event{toolStart("Bash", "a", await), {Kind: event.KindTurnEnd}}, false},
		{"closed by exit", "claude", []event.Event{toolStart("Bash", "a", await), {Kind: event.KindExit}}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var a awaits
			for _, ev := range c.evs {
				a.observe(c.engine, ev)
			}
			if got := a.any(); got != c.want {
				t.Fatalf("awaitOpen = %v, want %v", got, c.want)
			}
		})
	}
}

func TestStatusAwaiting(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.Engine = "claude" })
	h.start(t)
	if h.call(t, Request{Verb: "status"}).Awaiting {
		t.Fatal("awaiting before any tool")
	}
	h.fake(0).emit(toolStart("Bash", "a", "crew await w --timeout 5"))
	eventually(t, "awaiting", func() bool { return h.call(t, Request{Verb: "status"}).Awaiting })
	h.fake(0).emit(toolResult("a"))
	eventually(t, "not awaiting", func() bool { return !h.call(t, Request{Verb: "status"}).Awaiting })
	// An interrupted await may never get its tool_result; the turn end closes it.
	h.fake(0).emit(toolStart("Bash", "b", "crew await w --timeout 5"))
	eventually(t, "awaiting again", func() bool { return h.call(t, Request{Verb: "status"}).Awaiting })
	h.fake(0).emit(event.Event{Kind: event.KindTurnEnd})
	eventually(t, "closed by turn end", func() bool { return !h.call(t, Request{Verb: "status"}).Awaiting })
}
