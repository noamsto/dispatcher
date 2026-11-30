package policy

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/noamsto/dispatcher/crew/internal/sup/event"
)

// Target is one path a request names. OK is false when the path is
// unresolvable; Resolved may then be empty.
type Target struct {
	Lexical  string
	Resolved string
	OK       bool
}

// fileTools maps each engine's file tools to whether a missing path defaults
// to Work, as the engine itself does.
var fileTools = map[string]map[string]bool{
	"claude": {
		"Read": false, "Write": false, "Edit": false, "MultiEdit": false, "NotebookEdit": false,
		"Grep": true, "Glob": true,
	},
	"pi": {
		"read": true, "write": false, "edit": false, "ls": true, "grep": true, "find": true,
	},
}

var pathKeys = map[string][]string{
	"claude": {"file_path", "notebook_path", "path"},
	"pi":     {"path"},
}

// targets collects every path r names, deduplicated by lexical form. Non-file
// tools name none.
func (p *Policy) targets(r *event.Request) []Target {
	defaultWork, ok := fileTools[r.Engine][r.Tool]
	if !ok {
		return nil
	}
	var out []Target
	seen := map[string]bool{}
	add := func(t Target) {
		if seen[t.Lexical] {
			return
		}
		seen[t.Lexical] = true
		out = append(out, t)
	}
	paths, valid := inputPaths(r.Input, pathKeys[r.Engine])
	switch {
	case !valid:
		add(Target{})
	case len(paths) == 0 && defaultWork:
		add(resolve(p.lexWork))
	case len(paths) == 0:
		add(Target{})
	}
	for _, s := range append(paths, r.BlockedPath, r.Detail.Path) {
		if s == "" {
			continue
		}
		for _, t := range p.normalize(r.Engine, s) {
			add(t)
		}
	}
	return out
}

// inputPaths returns the non-empty string values of keys in input; valid is
// false when input is not an object or a key holds a non-string.
func inputPaths(input json.RawMessage, keys []string) (paths []string, valid bool) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(input, &obj); err != nil || obj == nil {
		return nil, false
	}
	valid = true
	for _, k := range keys {
		v, ok := obj[k]
		if !ok {
			continue
		}
		var s string
		if err := json.Unmarshal(v, &s); err != nil {
			valid = false
			continue
		}
		if s != "" {
			paths = append(paths, s)
		}
	}
	return paths, valid
}

// normalize turns s into the targets to judge. Both the uncleaned join and its
// lexically cleaned form are judged: the kernel resolves ".." physically, but
// pi's path.resolve (and possibly claude's) collapses it before the open.
// The raw string and the engine's own spelling of it are judged alike, so
// whichever one the engine opens, the strictest verdict holds.
func (p *Policy) normalize(engine, s string) []Target {
	spelled := []string{s}
	switch engine {
	case "pi":
		spelled = nil
		for _, raw := range []string{s, trimJS(s)} {
			ps, ok := p.piSpelling(raw)
			if !ok {
				return []Target{{Lexical: ps}}
			}
			spelled = append(spelled, ps)
		}
	case "claude":
		spelled = append(spelled, p.expandHome(trimJS(s)))
	}
	var ts []Target
	for _, s := range spelled {
		if s == "" {
			ts = append(ts, Target{})
			continue
		}
		if !filepath.IsAbs(s) {
			s = p.lexWork + "/" + s
		}
		ts = append(ts, resolve(s))
		if c := filepath.Clean(s); c != s {
			ts = append(ts, resolve(c))
		}
	}
	return ts
}

// trimJS is JavaScript's String.prototype.trim, which claude's file tools
// apply to a path; unicode.IsSpace adds U+0085, which only widens what is
// judged.
func trimJS(s string) string {
	return strings.TrimFunc(s, func(r rune) bool { return unicode.IsSpace(r) || r == '\ufeff' })
}

func (p *Policy) expandHome(s string) string {
	switch {
	case s == "~":
		return p.c.Home
	case strings.HasPrefix(s, "~/"):
		return p.c.Home + s[1:]
	}
	return s
}

// piSpelling mirrors the spelling half of pi's normalizePath; ok is false for
// a file URL pi would refuse.
func (p *Policy) piSpelling(s string) (string, bool) {
	s = strings.Map(func(r rune) rune {
		if r == ' ' || (r >= ' ' && r <= ' ') || r == ' ' || r == ' ' || r == '　' {
			return ' '
		}
		return r
	}, s)
	s = strings.TrimPrefix(s, "@")
	if strings.HasPrefix(s, "file://") {
		u, err := url.Parse(s)
		if err != nil || (u.Host != "" && u.Host != "localhost") ||
			strings.Contains(strings.ToLower(s), "%2f") || !filepath.IsAbs(u.Path) {
			return s, false
		}
		s = u.Path
	}
	return p.expandHome(s), true
}

// resolve resolves the absolute, uncleaned path physically. A missing leaf
// resolves its nearest existing ancestor and re-appends the missing tail.
func resolve(path string) Target {
	t := Target{Lexical: path}
	r, err := filepath.EvalSymlinks(path)
	if err == nil {
		t.Resolved, t.OK = r, true
		return t
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return t
	}
	comps := strings.Split(path, "/")
	for n := len(comps); n > 1; n-- {
		// cur is missing per EvalSymlinks; if it still exists it is a
		// dangling link.
		if _, err := os.Lstat(strings.Join(comps[:n], "/")); err == nil {
			return t
		}
		parent := strings.Join(comps[:n-1], "/")
		if parent == "" {
			parent = "/"
		}
		r, err := filepath.EvalSymlinks(parent)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return t
		}
		tail := comps[n-1:]
		for i, c := range tail {
			if c == "." || c == ".." || (c == "" && i != len(tail)-1) {
				return t
			}
		}
		t.Resolved, t.OK = filepath.Join(r, strings.Join(tail, "/")), true
		return t
	}
	return t
}
