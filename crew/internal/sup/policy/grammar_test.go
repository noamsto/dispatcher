package policy

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestBashInput(t *testing.T) {
	const shape = "transcript: input is not command plus optional description"
	const ascii = "transcript: command or description is not printable ASCII"
	for _, tc := range []struct {
		in, cmd, err string
	}{
		{`{"command":"cat /x"}`, "cat /x", ""},
		{`{"command":"cat /x","description":"Read x"}`, "cat /x", ""},
		{`{"command":"cat /x","description":""}`, "cat /x", ""},
		{`{"command":"cat /x","timeout":5}`, "", shape},
		{`{"command":"cat /x","run_in_background":false}`, "", shape},
		{`{"description":"d"}`, "", shape},
		{`{"command":5}`, "", shape},
		{`{"command":null}`, "", shape},
		{`{"command":"cat /x","description":null}`, "", shape},
		{`["cat /x"]`, "", shape},
		{`"cat /x"`, "", shape},
		{`null`, "", shape},
		{`not json`, "", shape},
		{`{"command":"cat /x\n"}`, "", ascii},
		{`{"command":"cat /x\t"}`, "", ascii},
		{`{"command":"cat /x","description":"café"}`, "", ascii},
		{`{"command":"cat /x\u007f"}`, "", ascii},
	} {
		got, err := BashInput(json.RawMessage(tc.in))
		if tc.err == "" {
			if err != nil || got != tc.cmd {
				t.Errorf("BashInput(%s) = %q, %v; want %q", tc.in, got, err, tc.cmd)
			}
			continue
		}
		if err == nil || err.Error() != tc.err {
			t.Errorf("BashInput(%s) error = %v; want %q", tc.in, err, tc.err)
		}
	}
}

func TestParseCommandAllowed(t *testing.T) {
	f := func(p string) Operand { return Operand{p, KindFile} }
	for _, tc := range []struct {
		cmd  string
		want Command
	}{
		{"cat /w/README.md", Command{Operands: []Operand{f("/w/README.md")}}},
		{"cat /w/a /w/b", Command{Operands: []Operand{f("/w/a"), f("/w/b")}}},
		{"head -n 5 /w/a", Command{Operands: []Operand{f("/w/a")}}},
		{"tail -n 10 /w/a", Command{Operands: []Operand{f("/w/a")}}},
		{"wc -l /w/a", Command{Operands: []Operand{f("/w/a")}}},
		{"grep -n foo /w/a", Command{Operands: []Operand{{"/w/a", KindFileOrWalk}}}},
		{"grep -r foo /ro", Command{Operands: []Operand{{"/ro", KindWalk}}}},
		{"grep -A 2 -e '-x' /w/a", Command{Operands: []Operand{{"/w/a", KindFileOrWalk}}}},
		{"grep -- -x /w/a", Command{Operands: []Operand{{"/w/a", KindFileOrWalk}}}},
		{"rg -n foo /w/a", Command{Operands: []Operand{{"/w/a", KindFileOrWalk}}}},
		{"rg -g '*.md' -t go 'a b' /w", Command{Operands: []Operand{{"/w", KindFileOrWalk}}}},
		{"rg --no-heading -m 3 foo /w/a", Command{Operands: []Operand{{"/w/a", KindFileOrWalk}}}},
		{"ls -l /w/docs", Command{Operands: []Operand{{"/w/docs", KindFileOrDir}}}},
		{"ls -1 -a -d -h /w", Command{Operands: []Operand{{"/w", KindFileOrDir}}}},
		{"cd /w && cat README.md", Command{Base: "/w", Operands: []Operand{{"/w", KindDir}, f("README.md")}}},
		{"cd /w && cat a && cat b", Command{Base: "/w", Operands: []Operand{{"/w", KindDir}, f("a"), f("b")}}},
		{"grep foo /w/a | head -n 5", Command{Operands: []Operand{{"/w/a", KindFileOrWalk}}}},
		{"head /w/a | wc -l", Command{Operands: []Operand{f("/w/a")}}},
		{"cat /w/a | grep -c x | wc -l", Command{Operands: []Operand{f("/w/a")}}},
		{"cat /w/a;cat /w/b", Command{Operands: []Operand{f("/w/a"), f("/w/b")}}},
		{"cat /w/a && cat /w/b", Command{Operands: []Operand{f("/w/a"), f("/w/b")}}},
		{"cat '/w/a b'", Command{Operands: []Operand{f("/w/a b")}}},
		{"cat /w/x'&&'y", Command{Operands: []Operand{f("/w/x&&y")}}},
	} {
		got, err := ParseCommand(tc.cmd)
		if err != nil {
			t.Errorf("ParseCommand(%q): %v", tc.cmd, err)
			continue
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("ParseCommand(%q) = %+v; want %+v", tc.cmd, got, tc.want)
		}
	}
}

func TestParseCommandRefusals(t *testing.T) {
	const F = "/w/README.md"
	for _, tc := range []struct{ cmd, want string }{
		// lex
		{"cat /w/*.md", "lex: a character outside the allowed set"},
		{"rg x /w/?", "lex: a character outside the allowed set"},
		{"cd ~ && cat x", "lex: a character outside the allowed set"},
		{"cat " + F + " > o", "lex: a character outside the allowed set"},
		{"cat $(echo " + F + ")", "lex: a character outside the allowed set"},
		{`cat "` + F + `"`, "lex: a character outside the allowed set"},
		{"cat\t" + F, "lex: a character outside the allowed set"},
		{"cat /w/caf\xc3\xa9", "lex: a character outside the allowed set"},
		{"cat '" + F, "lex: unterminated single quote"},
		{"cat " + F + " || true", "lex: || and |& are not allowed"},
		{"cat " + F + " |& wc -l", "lex: || and |& are not allowed"},
		{"cat " + F + " &", "lex: a lone & is not allowed"},
		{"cat " + F + " & cat " + F, "lex: a lone & is not allowed"},
		// grammar
		{"", "grammar: empty command"},
		{"cat " + F + " ;", "grammar: empty command"},
		{"; cat " + F, "grammar: empty command"},
		{"cat " + F + " | | wc", "grammar: empty command"},
		{"c'at' " + F, "grammar: a quoted command word"},
		{"'cd' /w && cat x", "grammar: a quoted command word"},
		{"cd /w/a && cd /w && cat ../x", "grammar: cd only as the first command"},
		{"cd /w ; cat README.md", "grammar: cd must be followed by &&"},
		{"cd /w | cat README.md", "grammar: cd must be followed by &&"},
		{"cd && cat x", "grammar: cd takes exactly one operand"},
		{"cd /a /b && cat x", "grammar: cd takes exactly one operand"},
		{"cd - && cat x", "grammar: the cd operand is not absolute"},
		{"cd w && cat x", "grammar: the cd operand is not absolute"},
		{"cd /w && cat a ; cat README.md", "grammar: ; after a leading cd"},
		{"RIPGREP_CONFIG_PATH=./r rg x " + F, "grammar: command not allowed: RIPGREP_CONFIG_PATH=./r"},
		{"find /w", "grammar: command not allowed: find"},
		{"diff " + F + " " + F, "grammar: command not allowed: diff"},
		{"/bin/cat " + F, "grammar: command not allowed: /bin/cat"},
		{"env cat " + F, "grammar: command not allowed: env"},
		{"cat " + F + " | sh", "grammar: command not allowed: sh"},
		{"rg -E utf8 notes.md", "grammar: flag not allowed: rg -E"},
		{"rg -r x pat " + F, "grammar: flag not allowed: rg -r"},
		{"rg '-r' x " + F, "grammar: flag not allowed: rg -r"},
		{"rg -'-pre=x' p " + F, "grammar: flag not allowed: rg --pre=x"},
		{"rg -z x " + F, "grammar: flag not allowed: rg -z"},
		{"rg -L p " + F, "grammar: flag not allowed: rg -L"},
		{"rg --hostname-bin=x p " + F, "grammar: flag not allowed: rg --hostname-bin=x"},
		{"head -n5 " + F, "grammar: flag not allowed: head -n5"},
		{"head -ni " + F, "grammar: flag not allowed: head -ni"},
		{"cat -n " + F, "grammar: flag not allowed: cat -n"},
		{"ls -R /w", "grammar: flag not allowed: ls -R"},
		{"head -n x " + F, "grammar: head -n needs a number"},
		{"head -n", "grammar: head -n needs a number"},
		{"grep -C '' foo " + F, "grammar: grep -C needs a number"},
		{"rg -m -1 foo " + F, "grammar: rg -m needs a number"},
		{"grep -e", "grammar: grep -e needs a pattern"},
		{"rg -g -x p " + F, "grammar: rg -g needs a value"},
		{"rg -t", "grammar: rg -t needs a value"},
		{"cat " + F + " -n", "grammar: an operand starts with -: cat -n"},
		{"cat -", "grammar: an operand starts with -: cat -"},
		{"grep foo " + F + " -r", "grammar: an operand starts with -: grep -r"},
		{"grep -- foo -", "grammar: - (stdin) is not an operand"},
		{"grep -n", "grammar: grep names no pattern"},
		{"rg", "grammar: rg names no pattern"},
		{"rg p", "grammar: the first pipeline stage names no file"},
		{"cat", "grammar: the first pipeline stage names no file"},
		{"cat " + F + " | cat", "grammar: cat cannot be a later pipeline stage"},
		{"cat " + F + " | ls", "grammar: ls cannot be a later pipeline stage"},
		{"cat " + F + " | head -n 1 " + F, "grammar: a file operand in a later pipeline stage"},
		{"cat " + F + " | grep -r foo", "grammar: grep -r in a later pipeline stage"},
		{"cat " + F + " | grep foo ; wc -l", "grammar: the first pipeline stage names no file"},
	} {
		_, err := ParseCommand(tc.cmd)
		if err == nil || err.Error() != tc.want {
			t.Errorf("ParseCommand(%q) error = %v; want %q", tc.cmd, err, tc.want)
		}
	}
}

func TestGrammarCommandTouched(t *testing.T) {
	for _, tc := range []struct {
		c    Command
		want []string
	}{
		{Command{Operands: []Operand{{"/a", KindFile}, {"rel", KindFile}}}, []string{"/a"}},
		{Command{Base: "/w", Operands: []Operand{{"/w", KindDir}, {"rel", KindFile}, {"/b", KindFile}}},
			[]string{"/w", "/w/rel", "/b"}},
	} {
		if got := CommandTouched(tc.c); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("CommandTouched(%+v) = %q; want %q", tc.c, got, tc.want)
		}
	}
}
