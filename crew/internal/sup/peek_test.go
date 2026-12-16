package sup

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/noamsto/dispatcher/crew/internal/sup/event"
)

// hostile carries what a terminal acts on: CSI, OSC 52 (clipboard), a DCS, a
// device-attributes query whose answer-back would arrive as pane input, a C1
// CSI, DEL, a bell and an invalid byte.
const hostile = "a\x1b[2J\x1b]52;c;cHduZWQ=\x07\x1bP+q\x1b\\\x1b[c\u009b31mb\x7f\x07\xffc"

func TestPeekSanitizeLeavesNoControls(t *testing.T) {
	got := sanitize(hostile + "\ttab\nnl é")
	for _, r := range got {
		if (r < 0x20 && r != '\n' && r != '\t') || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			t.Fatalf("sanitize left control %U in %q", r, got)
		}
	}
	if !strings.HasSuffix(got, "\ttab\nnl é") {
		t.Fatalf("sanitize changed plain text: %q", got)
	}
}

func TestPeekRendersEveryFieldSanitized(t *testing.T) {
	out := &e2eBuf{}
	v := &peekView{w: out}
	for _, ev := range []event.Event{
		{Kind: event.KindText, Text: hostile + "\nsecond " + hostile},
		{Kind: event.KindToolStart, Tool: "Bash" + hostile, Detail: event.Detail{Command: hostile}},
		{Kind: event.KindToolStart, Tool: "Read", Detail: event.Detail{Path: hostile}},
		{Kind: event.KindToolStart, Tool: "WebFetch", Detail: event.Detail{URL: hostile}},
		{Kind: event.KindToolResult, Tool: "Bash", Text: hostile, IsError: true},
		{Kind: event.KindError, Text: hostile},
		{Kind: event.KindRetry, Text: hostile},
		{Kind: event.KindBlocked, Text: hostile},
		{Kind: event.KindPermission, Req: &event.Request{Class: event.ClassPermission, Tool: hostile}},
	} {
		v.event(ev)
	}
	v.say("state %s", hostile)
	s := out.String()
	if strings.ContainsAny(s, "\x1b\x07\x7f\u009b") {
		t.Fatalf("rendered a control byte:\n%q", s)
	}
	for _, want := range []string{"→ Bash", "→ Read", "→ WebFetch", "✗ Bash", "! error", "! retry", "! blocked", "? permission", "» state"} {
		if !strings.Contains(s, want) {
			t.Fatalf("view lacks %q:\n%s", want, s)
		}
	}
}

func TestPeekBoundsText(t *testing.T) {
	out := &e2eBuf{}
	v := &peekView{w: out}
	v.event(event.Event{Kind: event.KindText, Text: strings.Repeat("line\n", 40)})
	v.event(event.Event{Kind: event.KindToolStart, Tool: "Bash", Detail: event.Detail{Command: strings.Repeat("é", 1000)}})
	lines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	if len(lines) != peekTextLines+2 {
		t.Fatalf("lines = %d, want %d text lines, the ellipsis and the tool line", len(lines), peekTextLines+2)
	}
	if last := lines[len(lines)-1]; utf8.RuneCountInString(last) > peekLineRunes+len("→ ") {
		t.Fatalf("tool line is %d bytes", len(last))
	}
}

func TestPeekMutedWritesNothing(t *testing.T) {
	out := &e2eBuf{}
	v := &peekView{w: out}
	v.mute(true)
	v.event(event.Event{Kind: event.KindText, Text: "hidden"})
	v.say("hidden")
	if out.String() != "" {
		t.Fatalf("muted view wrote %q", out.String())
	}
	v.mute(false)
	v.event(event.Event{Kind: event.KindTurnEnd})
	if !strings.Contains(out.String(), "turn ended") {
		t.Fatalf("unmuted view wrote %q", out.String())
	}
}

func TestPeekSkipsQuietEvents(t *testing.T) {
	for _, ev := range []event.Event{
		{Kind: event.KindInit, SessionID: "s"},
		{Kind: event.KindToolResult, Tool: "Bash", Text: "ok"},
		{Kind: event.KindPermission},
	} {
		if s := peekLine(ev); s != "" {
			t.Fatalf("%s rendered %q, want nothing", ev.Kind, s)
		}
	}
}
