package sup

import (
	"fmt"
	"io"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/noamsto/dispatcher/crew/internal/sup/event"
)

const (
	peekTextLines = 12
	peekLineRunes = 200
)

// peekView renders the supervisor's engine events into its own pane, read
// only: it holds a writer and nothing that reaches the engine. Every string
// is sanitised first, so engine or tool text cannot drive the terminal.
type peekView struct {
	mu    sync.Mutex
	w     io.Writer
	muted bool
	ch    chan string // nil writes inline
}

// peekQueue bounds the lines waiting for the pane; more are dropped, so a
// stalled terminal never stalls the event forwarding that feeds the view.
const peekQueue = 256

// newPeekView starts the writer that drains the queue into w; stop ends it.
func newPeekView(w io.Writer) (v *peekView, stop func()) {
	v = &peekView{w: w, ch: make(chan string, peekQueue)}
	quit, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case s := <-v.ch:
				v.flush(s)
			case <-quit:
				return
			}
		}
	}()
	return v, func() {
		close(quit)
		<-done
	}
}

// mute stops rendering while a TUI owns the pane; lines queued or written
// after it returns are dropped.
func (v *peekView) mute(on bool) {
	v.mu.Lock()
	v.muted = on
	v.mu.Unlock()
}

// say writes one controller line, prefixed so it stands apart from the engine's.
func (v *peekView) say(format string, a ...any) {
	v.write("» " + sanitize(fmt.Sprintf(format, a...)) + "\n")
}

func (v *peekView) event(ev event.Event) {
	if s := peekLine(ev); s != "" {
		v.write(s)
	}
}

func (v *peekView) write(s string) {
	if v.ch == nil {
		v.flush(s)
		return
	}
	select {
	case v.ch <- s:
	default:
	}
}

func (v *peekView) flush(s string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if !v.muted {
		_, _ = io.WriteString(v.w, s)
	}
}

// peekLine is ev as the pane shows it, newline-terminated, or "" for events
// the view skips.
func peekLine(ev event.Event) string {
	switch ev.Kind {
	case event.KindText:
		return peekText(ev.Text)
	case event.KindToolStart:
		arg := ev.Detail.Command
		if arg == "" {
			arg = ev.Detail.Path
		}
		if arg == "" {
			arg = ev.Detail.URL
		}
		return "→ " + peekClip(strings.TrimSpace(ev.Tool+" "+firstLine(arg))) + "\n"
	case event.KindToolResult:
		if !ev.IsError {
			return ""
		}
		return "✗ " + peekClip(ev.Tool+": "+firstLine(ev.Text)) + "\n"
	case event.KindTurnStart:
		return "── turn ──\n"
	case event.KindTurnEnd:
		return "── turn ended ──\n"
	case event.KindPermission:
		if ev.Req == nil {
			return ""
		}
		return "? " + peekClip(string(ev.Req.Class)+" "+ev.Req.Tool) + "\n"
	case event.KindRetry, event.KindError, event.KindBlocked:
		return "! " + peekClip(string(ev.Kind)+": "+firstLine(ev.Text)) + "\n"
	case event.KindExit:
		return "── engine exited ──\n"
	case event.KindInit, event.KindUnknownRequest:
	}
	return ""
}

// peekText keeps the first peekTextLines lines of an assistant message.
func peekText(text string) string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	var b strings.Builder
	for i, l := range lines {
		if i == peekTextLines {
			b.WriteString("  …\n")
			break
		}
		b.WriteString("  " + peekClip(l) + "\n")
	}
	return b.String()
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return s
}

// peekClip is s sanitised, on one line, and at most peekLineRunes runes.
func peekClip(s string) string {
	return clipRunes(sanitize(oneLine(s)), peekLineRunes)
}

// sanitize replaces every byte or rune a terminal could act on (C0 controls
// but tab and newline, DEL, C1 controls, invalid UTF-8) with U+FFFD, so no
// escape, OSC or DCS sequence survives. A query's answer-back would arrive as
// pane input, which the controller reads as a keypress.
func sanitize(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && n <= 1:
			b.WriteRune(utf8.RuneError)
		case r == '\n' || r == '\t':
			b.WriteRune(r)
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f):
			b.WriteRune(utf8.RuneError)
		default:
			b.WriteString(s[i : i+n])
		}
		i += n
	}
	return b.String()
}
