package policy

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// PathKind is the check CheckPaths holds an operand to.
type PathKind int

const (
	KindFile PathKind = iota
	KindDir
	KindFileOrDir
	KindWalk
	KindFileOrWalk // a directory is a walk, anything else a file
)

// Operand is a path a read command names, as spelled (possibly relative to
// Command.Base).
type Operand struct {
	Path string
	Kind PathKind
}

// Command is a parsed read command: Base is the leading cd's operand or "",
// Operands every path operand, the cd operand first.
type Command struct {
	Base     string
	Operands []Operand
}

// BashInput returns the command of a claude Bash input that is exactly
// command plus an optional description, both printable ASCII. The error texts
// keep permission-check's transcript wording so its cases compare verbatim.
func BashInput(input json.RawMessage) (string, error) {
	errShape := errors.New("transcript: input is not command plus optional description")
	var v any
	if err := json.Unmarshal(input, &v); err != nil {
		return "", errShape
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return "", errShape
	}
	for k := range obj {
		if k != "command" && k != "description" {
			return "", errShape
		}
	}
	cmd, ok := obj["command"].(string)
	if !ok {
		return "", errShape
	}
	desc := ""
	if d, has := obj["description"]; has {
		if desc, ok = d.(string); !ok {
			return "", errShape
		}
	}
	if !printable(cmd) || !printable(desc) {
		return "", errors.New("transcript: command or description is not printable ASCII")
	}
	return cmd, nil
}

// printable mirrors jq's `explode | all(. >= 32 and . <= 126)`: a non-ASCII
// code point has every byte above 126, so a byte scan decides the same.
func printable(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 32 || s[i] > 126 {
			return false
		}
	}
	return true
}

type token struct {
	text   string
	quoted bool // a quote char appeared in the word
	sep    bool
}

// lex scans cmd byte by byte (the shell runs under LC_ALL=C), so a quoted
// "&&" stays a word.
func lex(s string) ([]token, error) {
	var toks []token
	var w strings.Builder
	inword, quoted := false, false
	endWord := func() {
		if !inword {
			return
		}
		toks = append(toks, token{text: w.String(), quoted: quoted})
		w.Reset()
		inword, quoted = false, false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\'':
			j := strings.IndexByte(s[i+1:], '\'')
			if j < 0 {
				return nil, errors.New("lex: unterminated single quote")
			}
			w.WriteString(s[i+1 : i+1+j])
			inword, quoted = true, true
			i += j + 1
		case c == ' ':
			endWord()
		case c == ';':
			endWord()
			toks = append(toks, token{text: ";", sep: true})
		case c == '|':
			if i+1 < len(s) && (s[i+1] == '|' || s[i+1] == '&') {
				return nil, errors.New("lex: || and |& are not allowed")
			}
			endWord()
			toks = append(toks, token{text: "|", sep: true})
		case c == '&':
			if i+1 >= len(s) || s[i+1] != '&' {
				return nil, errors.New("lex: a lone & is not allowed")
			}
			endWord()
			toks = append(toks, token{text: "&&", sep: true})
			i++
		case wordByte(c):
			w.WriteByte(c)
			inword = true
		default:
			return nil, errors.New("lex: a character outside the allowed set")
		}
	}
	endWord()
	return toks, nil
}

func wordByte(c byte) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' ||
		strings.IndexByte("_./,:=@%+-", c) >= 0
}

// ParseCommand checks cmd against the read grammar: simple commands joined by
// `;`, `|` and `&&`, an optional leading `cd <abs> &&`, each command checked
// against its flag table. Error texts are permission-check's refusals.
func ParseCommand(cmd string) (Command, error) {
	toks, err := lex(cmd)
	if err != nil {
		return Command{}, err
	}
	type span struct {
		start, end int
		sep        string // the separator after the command, "" at the end
	}
	var spans []span
	s := 0
	for i := 0; i <= len(toks); i++ {
		if i < len(toks) && !toks[i].sep {
			continue
		}
		if i <= s {
			return Command{}, errors.New("grammar: empty command")
		}
		sep := ""
		if i < len(toks) {
			sep = toks[i].text
		}
		spans = append(spans, span{s, i - 1, sep})
		s = i + 1
	}

	var c Command
	for k, sp := range spans {
		prev := ""
		if k > 0 {
			prev = spans[k-1].sep
		}
		if toks[sp.start].quoted {
			return Command{}, errors.New("grammar: a quoted command word")
		}
		if toks[sp.start].text == "cd" {
			if k != 0 {
				return Command{}, errors.New("grammar: cd only as the first command")
			}
			if sp.sep != "&&" {
				return Command{}, errors.New("grammar: cd must be followed by &&")
			}
			if sp.end != sp.start+1 {
				return Command{}, errors.New("grammar: cd takes exactly one operand")
			}
			c.Base = toks[sp.end].text
			if !strings.HasPrefix(c.Base, "/") {
				return Command{}, errors.New("grammar: the cd operand is not absolute")
			}
			c.Operands = append(c.Operands, Operand{c.Base, KindDir})
			continue
		}
		// A failed cd skips its && chain but not what follows a `;`, which
		// would then resolve relative operands against an unknown cwd.
		if c.Base != "" && sp.sep == ";" {
			return Command{}, errors.New("grammar: ; after a leading cd")
		}
		words := make([]string, 0, sp.end-sp.start+1)
		for _, t := range toks[sp.start : sp.end+1] {
			words = append(words, t.text)
		}
		ops, err := simpleCommand(words, prev == "|")
		if err != nil {
			return Command{}, err
		}
		c.Operands = append(c.Operands, ops...)
	}
	return c, nil
}

var digits = regexp.MustCompile(`^[0-9]+$`)

// simpleCommand checks one command, words[0] its name. After the first
// operand, GNU getopt and rg still read a `-x` word as a flag; rather than
// model that permutation, a later word starting with `-` is refused unless it
// follows `--`. `-` (stdin) is never an operand.
func simpleCommand(words []string, later bool) ([]Operand, error) {
	cmd := words[0]
	switch cmd {
	case "cat", "head", "tail", "wc", "grep", "rg", "ls":
	default:
		return nil, fmt.Errorf("grammar: command not allowed: %s", cmd)
	}
	last := len(words) - 1
	flagsDone, operandSeen, haveE, pattern, recursive := false, false, false, false, false
	var paths []string
	for i := 1; i <= last; i++ {
		w := words[i]
		if !flagsDone && !operandSeen && len(w) >= 2 && w[0] == '-' {
			switch cmd + " " + w {
			case "grep --", "rg --":
				flagsDone = true
			case "wc -l", "wc -c", "wc -w",
				"ls -l", "ls -a", "ls -1", "ls -d", "ls -h",
				"grep -n", "grep -i", "grep -l", "grep -L", "grep -c", "grep -w", "grep -F", "grep -E", "grep -H", "grep -h", "grep -s",
				"rg -n", "rg -i", "rg -l", "rg -c", "rg -w", "rg -F", "rg -H", "rg -s", "rg --no-heading":
			case "grep -r":
				recursive = true
			case "head -n", "tail -n",
				"grep -A", "grep -B", "grep -C", "grep -m",
				"rg -A", "rg -B", "rg -C", "rg -m":
				if i >= last || !digits.MatchString(words[i+1]) {
					return nil, fmt.Errorf("grammar: %s %s needs a number", cmd, w)
				}
				i++
			case "grep -e", "rg -e":
				if i >= last {
					return nil, fmt.Errorf("grammar: %s -e needs a pattern", cmd)
				}
				i++
				haveE = true
			case "rg -g", "rg -t":
				if i >= last || strings.HasPrefix(words[i+1], "-") {
					return nil, fmt.Errorf("grammar: rg %s needs a value", w)
				}
				i++
			default:
				return nil, fmt.Errorf("grammar: flag not allowed: %s %s", cmd, w)
			}
			continue
		}
		if strings.HasPrefix(w, "-") && !flagsDone {
			return nil, fmt.Errorf("grammar: an operand starts with -: %s %s", cmd, w)
		}
		operandSeen = true
		if (cmd == "grep" || cmd == "rg") && !haveE && !pattern {
			pattern = true
			continue
		}
		if w == "-" {
			return nil, errors.New("grammar: - (stdin) is not an operand")
		}
		paths = append(paths, w)
	}

	if (cmd == "grep" || cmd == "rg") && !haveE && !pattern {
		return nil, fmt.Errorf("grammar: %s names no pattern", cmd)
	}
	if later {
		if cmd == "cat" || cmd == "ls" {
			return nil, fmt.Errorf("grammar: %s cannot be a later pipeline stage", cmd)
		}
		if len(paths) > 0 {
			return nil, errors.New("grammar: a file operand in a later pipeline stage")
		}
		if recursive {
			return nil, errors.New("grammar: grep -r in a later pipeline stage")
		}
		return nil, nil
	}
	if len(paths) == 0 {
		return nil, errors.New("grammar: the first pipeline stage names no file")
	}

	kind := KindFile
	switch cmd {
	case "grep":
		kind = KindFileOrWalk
		if recursive {
			kind = KindWalk
		}
	case "rg":
		kind = KindFileOrWalk
	case "ls":
		kind = KindFileOrDir
	}
	ops := make([]Operand, 0, len(paths))
	for _, p := range paths {
		ops = append(ops, Operand{p, kind})
	}
	return ops, nil
}
