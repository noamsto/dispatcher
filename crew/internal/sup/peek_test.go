package sup

import (
	"strings"
	"testing"
	"time"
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
	if !strings.Contains(out.String(), "turn 1 ended") {
		t.Fatalf("unmuted view wrote %q", out.String())
	}
}

func TestPeekSkipsQuietEvents(t *testing.T) {
	for _, ev := range []event.Event{
		{Kind: event.KindInit, SessionID: "s"},
		{Kind: event.KindToolResult, Tool: "Bash", Text: "ok"},
		{Kind: event.KindPermission},
	} {
		if s := (&peekView{}).render(ev); s != "" {
			t.Fatalf("%s rendered %q, want nothing", ev.Kind, s)
		}
	}
}

func fixedView(out *e2eBuf, color, live bool) (*peekView, *time.Time) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	return &peekView{w: out, color: color, live: live, now: func() time.Time { return now }}, &now
}

func tool(name, id string, d event.Detail) event.Event {
	return event.Event{Kind: event.KindToolStart, Tool: name, ToolUseID: id, Detail: d}
}

func TestPeekCollapsesReadRuns(t *testing.T) {
	out := &e2eBuf{}
	v, _ := fixedView(out, false, false)
	for _, p := range []string{"/x/a.go", "/x/b.go", "/x/c.go"} {
		v.event(tool("Read", "", event.Detail{Path: p}))
	}
	if out.String() != "" {
		t.Fatalf("run written before it ended: %q", out.String())
	}
	v.event(tool("Bash", "", event.Detail{Command: "ls"}))
	want := "→ Read 3 files: a.go, b.go, c.go\n→ Bash ls\n"
	if out.String() != want {
		t.Fatalf("got %q, want %q", out.String(), want)
	}
}

func TestPeekRunFlushesOnTick(t *testing.T) {
	out := &e2eBuf{}
	v, now := fixedView(out, false, false)
	v.event(tool("Read", "", event.Detail{Path: "/x/a.go"}))
	*now = now.Add(2 * time.Second)
	v.tick(*now)
	if out.String() != "→ Read a.go\n" {
		t.Fatalf("got %q", out.String())
	}
}

func TestPeekHeredocLine(t *testing.T) {
	out := &e2eBuf{}
	v, _ := fixedView(out, false, false)
	v.event(tool("Bash", "", event.Detail{Command: "python3 - <<'EOF'\n# note\n\nimport os\nprint(1)\nEOF"}))
	if want := "→ Bash python3 - ▸ import os\n"; out.String() != want {
		t.Fatalf("got %q, want %q", out.String(), want)
	}
}

func TestPeekCountdown(t *testing.T) {
	out := &e2eBuf{}
	v, now := fixedView(out, false, true)
	v.event(tool("Bash", "t1", event.Detail{Command: "sleep 600"}))
	if out.String() != "waiting 10:00" {
		t.Fatalf("start: %q", out.String())
	}
	*now = now.Add(20 * time.Second)
	v.tick(*now)
	if !strings.HasSuffix(out.String(), peekClear+"waiting 9:40") {
		t.Fatalf("tick: %q", out.String())
	}
	v.event(event.Event{Kind: event.KindToolResult, Tool: "Bash", ToolUseID: "t1"})
	if !strings.HasSuffix(out.String(), peekClear+"✓ waited 10:00\n") {
		t.Fatalf("end: %q", out.String())
	}
}

func TestPeekCountdownNeedsATerminal(t *testing.T) {
	out := &e2eBuf{}
	v, _ := fixedView(out, false, false)
	v.event(tool("Bash", "t1", event.Detail{Command: "sleep 600"}))
	if out.String() != "→ Bash sleep 600\n" {
		t.Fatalf("got %q", out.String())
	}
}

func TestPeekTurnSeparator(t *testing.T) {
	out := &e2eBuf{}
	v, now := fixedView(out, false, false)
	start := *now
	v.event(event.Event{Kind: event.KindTurnStart, At: start})
	v.event(event.Event{Kind: event.KindTurnEnd, At: start.Add(4*time.Minute + 12*time.Second)})
	want := "── turn 1 ──\n── turn 1 ended · " + start.Add(4*time.Minute+12*time.Second).Local().Format("15:04") + " · 4m12s ──\n"
	if out.String() != want {
		t.Fatalf("got %q, want %q", out.String(), want)
	}
}

func TestPeekColor(t *testing.T) {
	events := []event.Event{
		{Kind: event.KindText, Text: "hi"},
		tool("Bash", "", event.Detail{Command: "ls"}),
		{Kind: event.KindToolResult, Tool: "Bash", Text: "boom", IsError: true},
	}
	plain := &e2eBuf{}
	v, _ := fixedView(plain, false, false)
	v.say("note")
	for _, ev := range events {
		v.event(ev)
	}
	if strings.Contains(plain.String(), "\x1b") {
		t.Fatalf("NO_COLOR output has escapes: %q", plain.String())
	}
	col := &e2eBuf{}
	v, _ = fixedView(col, true, false)
	for _, ev := range events {
		v.event(ev)
	}
	s := col.String()
	for _, want := range []string{"\x1b[2m→ ", "\x1b[36mBash", "\x1b[31m✗ Bash: boom"} {
		if !strings.Contains(s, want) {
			t.Fatalf("colour output lacks %q: %q", want, s)
		}
	}
	if !strings.Contains(s, "  hi\n") || strings.Contains(s, "\x1b[2m  hi") {
		t.Fatalf("assistant text is styled: %q", s)
	}
}

func TestPeekStatusBar(t *testing.T) {
	out := &e2eBuf{}
	rows := 24
	bar := &statusBar{size: func() (int, int) { return rows, 80 }, stage: func() string { return "implement" }}
	_, _ = out.Write([]byte(bar.on()))
	v, now := fixedView(out, false, true)
	v.bar = bar
	v.started = *now
	*now = now.Add(75 * time.Second)
	v.event(event.Event{Kind: event.KindTurnStart, At: *now})
	s := out.String()
	for _, want := range []string{"\x1b[1;23r", "\x1b[24;1H\x1b[2K implement · 1:15 · turn 1"} {
		if !strings.Contains(s, want) {
			t.Fatalf("bar output lacks %q: %q", want, s)
		}
	}
	rows = 30
	v.event(event.Event{Kind: event.KindExit})
	if !strings.Contains(out.String(), "\x1b[1;29r") || !strings.Contains(out.String(), "\x1b[30;1H\x1b[2K") {
		t.Fatalf("resize not followed: %q", out.String())
	}
	before := out.String()
	v.mute(true)
	if got := strings.TrimPrefix(out.String(), before); !strings.Contains(got, "\x1b[r") {
		t.Fatalf("mute kept the region: %q", got)
	}
	before = out.String()
	v.tick(*now)
	v.event(event.Event{Kind: event.KindExit})
	if out.String() != before {
		t.Fatalf("muted view drew: %q", strings.TrimPrefix(out.String(), before))
	}
	v.mute(false)
	if !strings.Contains(strings.TrimPrefix(out.String(), before), "\x1b[1;29r") {
		t.Fatalf("unmute did not restore the region")
	}
}

func TestStageIn(t *testing.T) {
	log := `{"from":"worker:w","kind":"status","body":{"state":"working","detail":"plan"}}
{"from":"worker:other","kind":"status","body":{"state":"working","detail":"ship"}}
{"from":"worker:w","kind":"status","body":{"state":"working","detail":"implement"}}
{"from":"worker:w","kind":"status","body":{"state":"blocked","detail":"ask"}}
not json`
	if got := stageIn([]byte(log), "worker:w"); got != "implement" {
		t.Fatalf("stage %q", got)
	}
}

func TestNewPeekViewStopJoins(t *testing.T) {
	out := &e2eBuf{}
	_, stop := newPeekView(out, false, false, nil)
	stop()
}
