// Package style renders optional ANSI colour and width-aware wrapping for
// crew's human-facing output. The zero Style is off and passes text through.
package style

import (
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/noamsto/dispatcher/crew/internal/bus"
)

// Style carries the colour decision and terminal width for one writer.
type Style struct {
	On    bool
	Width int
}

// Catppuccin Mocha, matching dash/internal/ui/theme.go.
const (
	dim    = "#7f849c"
	teal   = "#94e2d5"
	purple = "#b4befe"
	amber  = "#f9e2af"
	red    = "#f38ba8"
	green  = "#a6e3a1"
	blue   = "#89b4fa"
)

const reset = "\x1b[0m"

func decide(getenv func(string) string, tty bool) bool {
	if getenv("NO_COLOR") != "" {
		return false
	}
	switch getenv("CREW_COLOR") {
	case "never":
		return false
	case "always":
		return true
	}
	return tty
}

// Detect decides colour for w. Only an *os.File can be a terminal; Width is
// set only when it is one.
func Detect(getenv func(string) string, w io.Writer) Style {
	f, ok := w.(*os.File)
	if !ok {
		return Style{}
	}
	tty := bus.IsTerminal(f.Fd())
	s := Style{On: decide(getenv, tty)}
	if tty {
		s.Width = bus.TermWidth(f.Fd())
		if s.Width <= 0 {
			s.Width = 80
		}
	}
	return s
}

func (s Style) paint(sgr, text string) string {
	if !s.On {
		return text
	}
	return "\x1b[" + sgr + "m" + text + reset
}

func (s Style) hex(h, text string) string {
	v, _ := strconv.ParseUint(strings.TrimPrefix(h, "#"), 16, 32)
	return s.paint(fmt.Sprintf("38;2;%d;%d;%d", v>>16&0xff, v>>8&0xff, v&0xff), text)
}

func (s Style) Bold(t string) string   { return s.paint("1", t) }
func (s Style) Dim(t string) string    { return s.hex(dim, t) }
func (s Style) Green(t string) string  { return s.hex(green, t) }
func (s Style) Red(t string) string    { return s.hex(red, t) }
func (s Style) Yellow(t string) string { return s.hex(amber, t) }
func (s Style) Blue(t string) string   { return s.hex(blue, t) }
func (s Style) Teal(t string) string   { return s.hex(teal, t) }

// Codename renders s bold in the worker's tmux colour ("colourN").
func (s Style) Codename(tmuxColour, text string) string {
	n, ok := strings.CutPrefix(tmuxColour, "colour")
	if _, err := strconv.Atoi(n); !ok || err != nil {
		return s.Bold(text)
	}
	return s.paint("1;38;5;"+n, text)
}

// Wrap word-wraps text to width runes. With breakSlash a path may break after
// '/'. Tokens longer than width are hard-split. width<=0 returns one line.
func Wrap(text string, width int, breakSlash bool) []string {
	if width <= 0 {
		return []string{text}
	}
	var lines []string
	cur, curW := "", 0
	flush := func() {
		if curW > 0 {
			lines = append(lines, cur)
		}
		cur, curW = "", 0
	}
	for _, word := range strings.Fields(text) {
		pieces := []string{word}
		if breakSlash {
			pieces = splitAfterSlash(word)
		}
		for i, p := range pieces {
			sep := 0
			if i == 0 && curW > 0 {
				sep = 1
			}
			n := utf8.RuneCountInString(p)
			if curW+sep+n <= width {
				if sep == 1 {
					cur += " "
				}
				cur += p
				curW += sep + n
				continue
			}
			flush()
			for n > width {
				r := []rune(p)
				lines = append(lines, string(r[:width]))
				p, n = string(r[width:]), n-width
			}
			cur, curW = p, n
		}
	}
	flush()
	if len(lines) == 0 {
		return []string{""}
	}
	return lines
}

func splitAfterSlash(w string) []string {
	var out []string
	for {
		i := strings.IndexByte(w, '/')
		if i < 0 || i == len(w)-1 {
			return append(out, w)
		}
		out = append(out, w[:i+1])
		w = w[i+1:]
	}
}

// Hang renders label padded to labelW followed by value; when s.Width is set,
// value wraps and continuation lines hang under the value column.
func (s Style) Hang(label string, labelW int, value string) string {
	pad := max(labelW-utf8.RuneCountInString(label), 0)
	head := label + strings.Repeat(" ", pad)
	if s.Width <= 0 {
		return head + value
	}
	w := max(s.Width-labelW, 1)
	return head + strings.Join(Wrap(value, w, true), "\n"+strings.Repeat(" ", labelW))
}

// StateWord colours a lifecycle or PR state word by meaning.
func (s Style) StateWord(word string) string {
	switch word {
	case "CLOSED", "failed", "blocked":
		return s.Red(word)
	case "MERGED":
		return s.hex(purple, word)
	case "open", "OPEN", "working":
		return s.Green(word)
	case "pr_open":
		return s.Blue(word)
	case "exited", "done":
		return s.Dim(word)
	}
	return word
}

var diffstatRE = regexp.MustCompile(`^(.*\|\s+\d+\s+)([+-]+)$`)

// Diffstat colours the +/- graph of a `file | N +++---` line and dims the
// summary line.
func (s Style) Diffstat(line string) string {
	if !s.On {
		return line
	}
	if m := diffstatRE.FindStringSubmatch(line); m != nil {
		var b strings.Builder
		b.WriteString(m[1])
		g := m[2]
		for len(g) > 0 {
			n := len(g) - len(strings.TrimLeft(g, g[:1]))
			run := g[:n]
			if run[0] == '+' {
				b.WriteString(s.Green(run))
			} else {
				b.WriteString(s.Red(run))
			}
			g = g[n:]
		}
		return b.String()
	}
	if strings.Contains(line, " changed") {
		return s.Dim(line)
	}
	return line
}

// StatusLetters colours the XY columns of a porcelain status line.
func (s Style) StatusLetters(line string) string {
	if !s.On || len(line) < 3 {
		return line
	}
	if line[:2] == "??" {
		return s.Red("?") + s.Red("?") + line[2:]
	}
	return s.letter(line[0], true) + s.letter(line[1], false) + line[2:]
}

func (s Style) letter(c byte, staged bool) string {
	t := string(c)
	switch c {
	case 'D':
		return s.Red(t)
	case 'A', 'R', 'C':
		return s.Green(t)
	case 'M':
		if staged {
			return s.Green(t)
		}
		return s.Yellow(t)
	}
	return t
}
