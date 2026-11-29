package style

import (
	"bytes"
	"strings"
	"testing"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestDecide(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		tty  bool
		want bool
	}{
		{"tty default", nil, true, true},
		{"pipe default", nil, false, false},
		{"always on pipe", map[string]string{"CREW_COLOR": "always"}, false, true},
		{"never on tty", map[string]string{"CREW_COLOR": "never"}, true, false},
		{"no_color on tty", map[string]string{"NO_COLOR": "1"}, true, false},
		{"no_color beats always", map[string]string{"NO_COLOR": "1", "CREW_COLOR": "always"}, false, false},
	}
	for _, c := range cases {
		if got := decide(env(c.env), c.tty); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

func TestDetectNonFile(t *testing.T) {
	s := Detect(env(map[string]string{"CREW_COLOR": "always"}), &bytes.Buffer{})
	if s.On || s.Width != 0 {
		t.Fatalf("non-file writer must give zero Style, got %+v", s)
	}
}

func TestZeroStyleIsIdentity(t *testing.T) {
	var s Style
	for _, f := range []func(string) string{s.Bold, s.Dim, s.Green, s.Red, s.Yellow, s.Blue, s.Teal, s.StateWord, s.Diffstat, s.StatusLetters} {
		if got := f("CLOSED a | 3 ++-"); got != "CLOSED a | 3 ++-" {
			t.Errorf("off style changed input: %q", got)
		}
	}
	if got := s.Codename("colour33", "x"); got != "x" {
		t.Errorf("Codename off: %q", got)
	}
}

func TestColors(t *testing.T) {
	s := Style{On: true}
	if got := s.Bold("x"); got != "\x1b[1mx\x1b[0m" {
		t.Errorf("Bold: %q", got)
	}
	if got := s.Red("x"); got != "\x1b[38;2;243;139;168mx\x1b[0m" {
		t.Errorf("Red: %q", got)
	}
	if got := s.Codename("colour33", "x"); got != "\x1b[1;38;5;33mx\x1b[0m" {
		t.Errorf("Codename: %q", got)
	}
	if got := s.Codename("weird", "x"); got != "\x1b[1mx\x1b[0m" {
		t.Errorf("Codename unknown: %q", got)
	}
}

func TestWrap(t *testing.T) {
	cases := []struct {
		in    string
		w     int
		slash bool
		want  []string
	}{
		{"aaa bbb ccc", 7, false, []string{"aaa bbb", "ccc"}},
		{"aaa bbb ccc", 0, false, []string{"aaa bbb ccc"}},
		{"abcdefghij", 4, false, []string{"abcd", "efgh", "ij"}},
		{"see a/b/c/d", 8, true, []string{"see a/b/", "c/d"}},
		{"see a/b/c/d", 8, false, []string{"see", "a/b/c/d"}},
		{"", 5, false, []string{""}},
	}
	for _, c := range cases {
		got := Wrap(c.in, c.w, c.slash)
		if strings.Join(got, "|") != strings.Join(c.want, "|") {
			t.Errorf("Wrap(%q,%d,%v)=%q want %q", c.in, c.w, c.slash, got, c.want)
		}
	}
}

func TestHang(t *testing.T) {
	s := Style{On: true, Width: 14}
	got := s.Hang("ab", 4, "one two three")
	want := "ab  one two\n    three"
	if got != want {
		t.Errorf("Hang on: %q want %q", got, want)
	}
	var off Style
	if got := off.Hang("ab", 4, "one two three"); got != "ab  one two three" {
		t.Errorf("Hang off: %q", got)
	}
}

func TestStateWord(t *testing.T) {
	s := Style{On: true}
	for _, w := range []string{"CLOSED", "MERGED", "open", "OPEN", "exited", "failed", "done", "working", "blocked", "pr_open"} {
		if got := s.StateWord(w); got == w || !strings.Contains(got, w) {
			t.Errorf("%s not coloured: %q", w, got)
		}
	}
	if got := s.StateWord("other"); got != "other" {
		t.Errorf("unknown changed: %q", got)
	}
}

func TestDiffstat(t *testing.T) {
	s := Style{On: true}
	got := s.Diffstat(" a.go | 5 ++---")
	if !strings.Contains(got, s.Green("++")) || !strings.Contains(got, s.Red("---")) {
		t.Errorf("graph not coloured: %q", got)
	}
	sum := " 1 file changed, 2 insertions(+)"
	if got := s.Diffstat(sum); got != s.Dim(sum) {
		t.Errorf("summary: %q", got)
	}
	if got := s.Diffstat("random"); got != "random" {
		t.Errorf("other: %q", got)
	}
}

func TestStatusLetters(t *testing.T) {
	s := Style{On: true}
	got := s.StatusLetters("A  new.go")
	if !strings.HasPrefix(got, s.Green("A")) || !strings.HasSuffix(got, "new.go") {
		t.Errorf("A: %q", got)
	}
	got = s.StatusLetters(" M x.go")
	if !strings.Contains(got, s.Yellow("M")) {
		t.Errorf("M: %q", got)
	}
	got = s.StatusLetters(" D x.go")
	if !strings.Contains(got, s.Red("D")) {
		t.Errorf("D: %q", got)
	}
	got = s.StatusLetters("?? u.go")
	if !strings.Contains(got, s.Red("?")) || !strings.HasSuffix(got, "u.go") {
		t.Errorf("??: %q", got)
	}
}
