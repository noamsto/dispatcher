package sup

import (
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/noamsto/dispatcher/crew/internal/sup/event"
)

const (
	peekTextLines = 12
	peekLineRunes = 200
	peekTick      = time.Second
	// peekRunIdle is how long a collapsed run of read-only calls waits for
	// another before it is written.
	peekRunIdle = time.Second
	// peekClear erases a line the view is still redrawing.
	peekClear = "\r\x1b[K"
)

// peekView renders the supervisor's engine events into its own pane, read
// only: it holds a writer and nothing that reaches the engine. Every string
// is sanitised first, so engine or tool text cannot drive the terminal; the
// escape sequences in a line are the view's own, written around sanitised text.
type peekView struct {
	mu    sync.Mutex
	w     io.Writer
	muted bool
	ch    chan string // nil writes inline

	color bool // style lines; false is plain text
	live  bool // the pane is a terminal: redraw a line in place
	now   func() time.Time

	rm      sync.Mutex // guards the render state below
	run     peekRun
	wait    peekWait
	turn    int
	turnNow atomic.Int64 // turn, readable without rm
	turnAt  time.Time
	started time.Time
	bar     *statusBar
}

// peekRun is consecutive calls of one read-only tool, written as one line.
type peekRun struct {
	tool string
	args []string
	at   time.Time
}

// peekWait is a `sleep N` shown as a countdown on the pane's last line.
type peekWait struct {
	id    string
	until time.Time
	total time.Duration
	shown string
}

// peekQueue bounds the lines waiting for the pane; more are dropped, so a
// stalled terminal never stalls the event forwarding that feeds the view.
const peekQueue = 256

// newPeekView starts the writer that drains the queue into w and ticks the
// countdown and the status bar; stop ends it and restores the terminal.
func newPeekView(w io.Writer, color, live bool, bar *statusBar) (v *peekView, stop func()) {
	v = &peekView{w: w, ch: make(chan string, peekQueue), color: color, live: live, bar: bar}
	v.started = time.Now()
	quit, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(peekTick)
		defer t.Stop()
		for {
			select {
			case s := <-v.ch:
				v.flush(s)
			case <-t.C:
				v.tick(v.clock())
			case <-quit:
				return
			}
		}
	}()
	return v, func() {
		close(quit)
		<-done
		v.flush(v.settle())
		v.mu.Lock()
		defer v.mu.Unlock()
		if !v.muted && v.bar != nil {
			_, _ = io.WriteString(v.w, v.bar.off())
		}
	}
}

// mute stops rendering while a TUI owns the pane; lines queued or written
// after it returns are dropped. The status bar gives the pane back.
func (v *peekView) mute(on bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.muted == on {
		return
	}
	v.muted = on
	if v.bar == nil {
		return
	}
	if on {
		_, _ = io.WriteString(v.w, v.bar.off())
		return
	}
	_, _ = io.WriteString(v.w, v.bar.on()+v.bar.bottom())
	_, _ = io.WriteString(v.w, v.bar.draw(v.barText(v.clock())))
}

// say writes one controller line, prefixed so it stands apart from the engine's.
func (v *peekView) say(format string, a ...any) {
	v.rm.Lock()
	defer v.rm.Unlock()
	v.write(v.settleLocked() + v.dim("» "+sanitize(fmt.Sprintf(format, a...))) + "\n")
}

// event renders ev and queues it while holding rm, so lines built by the
// writer's tick or by say cannot be queued out of order with it.
func (v *peekView) event(ev event.Event) {
	v.rm.Lock()
	defer v.rm.Unlock()
	v.write(v.renderLocked(ev))
}

func (v *peekView) write(s string) {
	if s == "" {
		return
	}
	if v.ch == nil {
		v.flush(s)
		return
	}
	select {
	case v.ch <- s:
	default:
	}
}

// flush writes s and redraws the pinned bar under it.
func (v *peekView) flush(s string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.muted {
		return
	}
	if v.bar == nil {
		_, _ = io.WriteString(v.w, s)
		return
	}
	text := v.barText(v.clock())
	_, _ = io.WriteString(v.w, v.bar.fit()+s+v.bar.draw(text))
}

// tick advances what changes with time: the countdown, a run that has waited
// long enough, the status bar's clock.
func (v *peekView) tick(now time.Time) {
	v.rm.Lock()
	var out string
	if len(v.run.args) > 0 && now.Sub(v.run.at) >= peekRunIdle {
		out += v.flushRunLocked()
	}
	out += v.waitTickLocked(now)
	v.write(out)
	v.rm.Unlock()
	if v.bar != nil && out == "" {
		v.flush("")
	}
}

// settle writes out what the view still holds back: a pending run, a live
// countdown. The caller emits it ahead of whatever it writes next.
func (v *peekView) settle() string {
	v.rm.Lock()
	defer v.rm.Unlock()
	return v.settleLocked()
}

func (v *peekView) settleLocked() string {
	return v.flushRunLocked() + v.endWaitLocked(v.clock())
}

// render is ev as the pane shows it.
func (v *peekView) render(ev event.Event) string {
	v.rm.Lock()
	defer v.rm.Unlock()
	return v.renderLocked(ev)
}

func (v *peekView) renderLocked(ev event.Event) string {
	now := ev.At
	if now.IsZero() {
		now = v.clock()
	}
	if ev.Kind == event.KindToolResult && v.wait.id != "" && ev.ToolUseID == v.wait.id {
		return v.endWaitLocked(now)
	}
	if ev.Kind == event.KindToolStart {
		if tool, arg, ok := readOnlyCall(ev); ok {
			out := v.endWaitLocked(now)
			if v.run.tool != "" && v.run.tool != tool {
				out += v.flushRunLocked()
			}
			v.run.tool, v.run.at = tool, now
			v.run.args = append(v.run.args, arg)
			return out
		}
	}
	out := v.flushRunLocked() + v.endWaitLocked(now)
	switch ev.Kind {
	case event.KindText:
		return out + peekText(ev.Text)
	case event.KindToolStart:
		if secs, ok := sleepSeconds(ev); ok && v.live {
			v.wait = peekWait{id: ev.ToolUseID, until: now.Add(secs), total: secs}
			return out + v.waitLineLocked(now)
		}
		return out + v.toolLine(ev)
	case event.KindToolResult:
		if !ev.IsError {
			return out
		}
		return out + v.paint("31", "✗ "+peekClip(ev.Tool+": "+firstLine(ev.Text))) + "\n"
	case event.KindTurnStart:
		v.turn++
		v.turnNow.Store(int64(v.turn))
		v.turnAt = now
		return out + v.dim("── turn "+strconv.Itoa(v.turn)+" ──") + "\n"
	case event.KindTurnEnd:
		if v.turnAt.IsZero() {
			v.turn++
			v.turnNow.Store(int64(v.turn))
		}
		sep := fmt.Sprintf("── turn %d ended · %s", v.turn, now.Local().Format("15:04"))
		if !v.turnAt.IsZero() {
			sep += " · " + peekDuration(now.Sub(v.turnAt))
		}
		v.turnAt = time.Time{}
		return out + v.dim(sep+" ──") + "\n"
	case event.KindPermission:
		if ev.Req == nil {
			return out
		}
		return out + v.paint("35", "? "+peekClip(string(ev.Req.Class)+" "+ev.Req.Tool)) + "\n"
	case event.KindRetry, event.KindError, event.KindBlocked:
		return out + v.paint("33", "! "+peekClip(string(ev.Kind)+": "+firstLine(ev.Text))) + "\n"
	case event.KindExit:
		return out + v.dim("── engine exited ──") + "\n"
	case event.KindInit, event.KindUnknownRequest:
	}
	return out
}

// toolLine is `→ Tool arg`: dim, with the tool name in its accent.
func (v *peekView) toolLine(ev event.Event) string {
	arg := ev.Detail.Command
	if arg == "" {
		arg = ev.Detail.Path
	}
	if arg == "" {
		arg = ev.Detail.URL
	}
	if ev.Detail.Command != "" {
		arg = heredocLine(arg)
	} else {
		arg = firstLine(arg)
	}
	tool := peekClip(ev.Tool)
	rest := peekClip(strings.TrimSpace(ev.Tool + " " + arg))
	if !v.color {
		return "→ " + rest + "\n"
	}
	rest = strings.TrimPrefix(rest, tool)
	return "\x1b[2m→ \x1b[0m\x1b[" + toolAccent(ev.Tool) + "m" + tool + "\x1b[0m\x1b[2m" + rest + "\x1b[0m\n"
}

func (v *peekView) flushRunLocked() string {
	r := v.run
	v.run = peekRun{}
	switch len(r.args) {
	case 0:
		return ""
	case 1:
		return v.toolLine(event.Event{Tool: r.tool, Detail: event.Detail{Path: r.args[0]}})
	}
	unit := "calls"
	if strings.EqualFold(r.tool, "read") {
		unit = "files"
	}
	list := strings.Join(r.args, ", ")
	return v.toolLine(event.Event{Tool: r.tool, Detail: event.Detail{Path: fmt.Sprintf("%d %s: %s", len(r.args), unit, list)}})
}

func (v *peekView) waitLineLocked(now time.Time) string {
	left := max(v.wait.until.Sub(now), 0)
	s := "waiting " + peekClock(left)
	v.wait.shown = s
	return v.dim(s)
}

func (v *peekView) waitTickLocked(now time.Time) string {
	if v.wait.total == 0 {
		return ""
	}
	if !now.Before(v.wait.until) {
		return v.endWaitLocked(now)
	}
	return peekClear + v.waitLineLocked(now)
}

// endWaitLocked replaces a live countdown with the line that says it ended.
func (v *peekView) endWaitLocked(now time.Time) string {
	if v.wait.total == 0 {
		return ""
	}
	total := v.wait.total
	v.wait = peekWait{}
	return peekClear + v.dim("✓ waited "+peekClock(total)) + "\n"
}

// barText is the pinned line's text.
func (v *peekView) barText(now time.Time) string {
	return v.bar.text(now.Sub(v.started), int(v.turnNow.Load()))
}

func (v *peekView) clock() time.Time {
	if v.now != nil {
		return v.now()
	}
	return time.Now()
}

func (v *peekView) dim(s string) string { return v.paint("2", s) }

func (v *peekView) paint(code, s string) string {
	if !v.color {
		return s
	}
	return "\x1b[" + code + "m" + s + "\x1b[0m"
}

// toolAccent is the SGR colour of a tool's name.
func toolAccent(tool string) string {
	switch strings.ToLower(tool) {
	case "bash":
		return "36"
	case "read", "grep", "glob", "ls", "find":
		return "34"
	case "edit", "write", "multiedit", "notebookedit":
		return "33"
	case "webfetch", "websearch":
		return "35"
	}
	return "2"
}

// readOnlyCall reports a call that collapses into a run, and its short argument.
func readOnlyCall(ev event.Event) (tool, arg string, ok bool) {
	switch strings.ToLower(ev.Tool) {
	case "read", "grep", "glob", "ls", "find":
	default:
		return "", "", false
	}
	switch {
	case ev.Detail.Path != "":
		arg = filepath.Base(firstLine(ev.Detail.Path))
	case ev.Detail.Command != "":
		arg = firstLine(ev.Detail.Command)
	case ev.Detail.URL != "":
		arg = firstLine(ev.Detail.URL)
	}
	return peekClip(ev.Tool), peekClip(arg), true
}

var (
	heredocMark = regexp.MustCompile(`\s*<<-?\s*(?:'([^']+)'|"([^"]+)"|\\?([A-Za-z_][A-Za-z0-9_]*))`)
	sleepCmd    = regexp.MustCompile(`^sleep\s+(\d+)([smh]?)$`)
)

// heredocLine is a bash command on one line: for a heredoc, the command
// without its marker and the first meaningful body line.
func heredocLine(cmd string) string {
	lines := strings.Split(strings.TrimSpace(cmd), "\n")
	first := lines[0]
	m := heredocMark.FindStringSubmatchIndex(first)
	if m == nil {
		return strings.TrimSpace(first)
	}
	delim := ""
	for i := 2; i <= 6; i += 2 {
		if m[i] >= 0 {
			delim = first[m[i]:m[i+1]]
		}
	}
	head := strings.TrimSpace(first[:m[0]] + first[m[1]:])
	for _, l := range lines[1:] {
		t := strings.TrimSpace(l)
		if t == delim {
			break
		}
		if t == "" || (strings.HasPrefix(t, "#") && !strings.HasPrefix(t, "#!")) {
			continue
		}
		return head + " ▸ " + t
	}
	return head
}

// sleepSeconds reports a bare `sleep N` command and how long it waits.
func sleepSeconds(ev event.Event) (time.Duration, bool) {
	m := sleepCmd.FindStringSubmatch(strings.TrimSpace(ev.Detail.Command))
	if m == nil || !strings.EqualFold(ev.Tool, "bash") {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	if err != nil || n <= 0 {
		return 0, false
	}
	unit := time.Second
	switch m[2] {
	case "m":
		unit = time.Minute
	case "h":
		unit = time.Hour
	}
	return time.Duration(n) * unit, true
}

// peekClock is d as m:ss, or h:mm:ss from an hour.
func peekClock(d time.Duration) string {
	s := int(d.Round(time.Second) / time.Second)
	if s >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", s/3600, s%3600/60, s%60)
	}
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}

// peekDuration is a turn's length: 4m12s, 38s, 1h02m.
func peekDuration(d time.Duration) string {
	s := int(d.Round(time.Second) / time.Second)
	switch {
	case s >= 3600:
		return fmt.Sprintf("%dh%02dm", s/3600, s%3600/60)
	case s >= 60:
		return fmt.Sprintf("%dm%02ds", s/60, s%60)
	}
	return fmt.Sprintf("%ds", s)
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
