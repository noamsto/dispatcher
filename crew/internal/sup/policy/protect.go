package policy

import (
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/sup/capability"
)

// spellings returns path cleaned and, when it resolves, its physical form.
func spellings(path string) []string {
	out := []string{filepath.Clean(path)}
	if t := resolve(out[0]); t.OK && t.Resolved != out[0] {
		out = append(out, t.Resolved)
	}
	return out
}

// under reports whether path is at or under root, comparing exactly.
func under(path, root string) bool {
	path, root = filepath.Clean(path), filepath.Clean(root)
	if root == "/" {
		return strings.HasPrefix(path, "/")
	}
	return path == root || strings.HasPrefix(path, root+"/")
}

// underFold is under with both sides ASCII-lowercased: on a case-insensitive
// filesystem a case variant names the same file, and folding only widens a deny.
func underFold(path, root string) bool {
	return under(strings.ToLower(path), strings.ToLower(root))
}

func underAnyFold(path string, roots []string) bool {
	for _, r := range roots {
		if underFold(path, r) {
			return true
		}
	}
	return false
}

// supShape reports whether path holds the adjacent components crew/sup or
// crew/crews/<any>/sup, the sup dirs of every layout-1 and layout-2 crew.
func supShape(path string) bool {
	comps := strings.Split(strings.ToLower(filepath.Clean(path)), "/")
	for i := 0; i+1 < len(comps); i++ {
		if comps[i] != "crew" {
			continue
		}
		if comps[i+1] == "sup" {
			return true
		}
		if comps[i+1] == "crews" && i+3 < len(comps) && comps[i+3] == "sup" {
			return true
		}
	}
	return false
}

// protectedAny returns the rule that denies every file tool, read included,
// on this one spelling of a path.
func (p *Policy) protectedAny(path string) (string, bool) {
	for _, r := range []struct{ rule, root string }{
		{"sup root", p.supRoot},
		{"socket dir", p.c.SocketDir},
		{"policy root", p.policyRoot},
	} {
		if underAnyFold(path, spellings(r.root)) {
			return r.rule, true
		}
	}
	if supShape(path) {
		return "sup shape", true
	}
	return "", false
}

// protectedWrite returns the rule that denies a write or edit on this one
// spelling of a path.
func (p *Policy) protectedWrite(path string) (string, bool) {
	if rule, ok := p.protectedAny(path); ok {
		return rule, true
	}
	for _, r := range p.c.RORoots {
		if underAnyFold(path, spellings(r)) {
			return "read-only root", true
		}
	}
	if p.c.ApproverFile != "" && underAnyFold(path, spellings(p.c.ApproverFile)) {
		return "approver file", true
	}
	for _, wt := range []string{p.work, p.lexWork} {
		for _, name := range capability.WorktreeProtected() {
			if underFold(path, filepath.Join(wt, name)) {
				return "worktree " + name, true
			}
		}
	}
	if name, ok := p.workerDirConfig(path); ok {
		return "worker dir " + name, true
	}
	if !underAnyFold(path, p.crewDirs()) {
		return "", false
	}
	// The carve-out is exact: folding would widen an allow.
	for _, a := range p.artifactsSpellings() {
		if under(path, a) {
			return "", false
		}
	}
	return "crew dir", true
}

// workerDirConfig returns the engine config name (a worktree-protected one,
// such as .claude) that path passes through below the worker's artifacts dir
// or TMPDIR. Both are writable without a decision, and claude loads skills,
// commands and agents from the .claude of every --add-dir, which the artifacts
// dir is; config planted there would outlive the call that wrote it.
func (p *Policy) workerDirConfig(path string) (string, bool) {
	roots := p.artifactsSpellings()
	if p.c.TmpDir != "" {
		roots = append(roots, spellings(p.c.TmpDir)...)
	}
	lower := strings.ToLower(filepath.Clean(path))
	for _, r := range roots {
		r = strings.ToLower(filepath.Clean(r))
		rest, ok := strings.CutPrefix(lower, r+"/")
		if !ok {
			continue
		}
		for c := range strings.SplitSeq(rest, "/") {
			for _, name := range capability.WorktreeProtected() {
				if c == strings.ToLower(name) {
					return name, true
				}
			}
		}
	}
	return "", false
}

// crewDirs returns the spellings of the crew's own dir and the repo crew dir.
func (p *Policy) crewDirs() []string {
	return append(spellings(p.c.CrewDir), spellings(p.c.RepoCrewDir)...)
}

// artifactsSpellings returns the branch's artifacts dir under each spelling
// of the repo crew dir. The physical form is derived from the crew dir's, not
// resolved itself, so an artifacts dir swapped for a link cannot carve out the
// link's target.
func (p *Policy) artifactsSpellings() []string {
	var out []string
	for _, c := range spellings(p.c.RepoCrewDir) {
		out = append(out, filepath.Join(c, "artifacts", p.c.Branch))
	}
	return out
}

// protectTargets returns the first protected spelling among ts: each target's
// lexical form and, when it resolved, its physical form.
func (p *Policy) protectTargets(ts []Target, write bool) (string, bool) {
	check := p.protectedAny
	if write {
		check = p.protectedWrite
	}
	for _, t := range ts {
		resolved, ss := "unresolvable", []string{t.Lexical}
		if t.OK {
			resolved = t.Resolved
			ss = append(ss, t.Resolved)
		}
		for _, s := range ss {
			if s == "" {
				continue
			}
			if rule, ok := check(s); ok {
				return fmt.Sprintf("protected target %s: %s (resolved %s)", rule, t.Lexical, resolved), true
			}
		}
	}
	return "", false
}

// boundary reports whether c separates shell words or path components.
func boundary(c byte) bool {
	return strings.IndexByte(" \t\n'\"=;|&()<>`/{},*?[]\\", c) >= 0
}

// wordAt reports whether needle occurs in s with a boundary (or the string's
// edge) before it and, when after is set, after it too.
func wordAt(s, needle string, after bool) bool {
	for i := 0; ; {
		j := strings.Index(s[i:], needle)
		if j < 0 {
			return false
		}
		start, end := i+j, i+j+len(needle)
		if (start == 0 || boundary(s[start-1])) && (!after || end == len(s) || boundary(s[end])) {
			return true
		}
		i = start + 1
	}
}

// flagNameAt is wordAt with after set, the left edge of leftEdge and endsAt's
// `$` right edge.
func flagNameAt(s, needle string) bool {
	for i := 0; ; {
		j := strings.Index(s[i:], needle)
		if j < 0 {
			return false
		}
		start, end := i+j, i+j+len(needle)
		if leftEdge(s, start) && rightEdge(s, end) {
			return true
		}
		i = start + 1
	}
}

// endsAt reports whether needle occurs in s ending at the string's edge, a
// boundary, or a `$` that starts a quote or expansion, whatever precedes it.
func endsAt(s, needle string) bool {
	for i := 0; ; {
		j := strings.Index(s[i:], needle)
		if j < 0 {
			return false
		}
		end := i + j + len(needle)
		if end == len(s) || boundary(s[end]) || s[end] == '$' {
			return true
		}
		i += j + 1
	}
}

// rightEdge reports whether the name ending at end is followed by the string's
// edge, a boundary or a `$` that starts a quote or expansion.
func rightEdge(s string, end int) bool {
	return end == len(s) || boundary(s[end]) || s[end] == '$'
}

// leftEdge reports whether the name starting at start has a boundary (or the
// string's edge) before it, or is glued to a short flag as in `cp -t.grok` or
// to a `$var` that may expand to nothing.
func leftEdge(s string, start int) bool {
	if start == 0 || boundary(s[start-1]) {
		return true
	}
	k := start - 1
	for k >= 0 && (s[k] >= 'a' && s[k] <= 'z' || s[k] >= '0' && s[k] <= '9' || s[k] == '_') {
		k--
	}
	if k >= 0 && k < start-1 && s[k] == '$' {
		return true
	}
	if start >= 2 && s[start-2] == '$' && strings.ContainsRune("@*#?$!-", rune(s[start-1])) {
		return true
	}
	k = start - 1
	for k >= 0 && s[k] >= 'a' && s[k] <= 'z' {
		k--
	}
	if k == start-1 || k < 0 {
		return false
	}
	return s[k] == '-' && (k == 0 || boundary(s[k-1]))
}

// relativeAgents reports whether s names `.agents` where the word's prefix can
// reach the worktree's own config; the cwd is the worktree, and only an exact
// home anchor, an absolute path elsewhere or a plain nested source dir is
// someone else's.
func (p *Policy) relativeAgents(s string) bool {
	const name = ".agents"
	for i := 0; ; {
		j := strings.Index(s[i:], name)
		if j < 0 {
			return false
		}
		start, end := i+j, i+j+len(name)
		i = start + 1
		if !leftEdge(s, start) || !rightEdge(s, end) {
			continue
		}
		pre := ""
		if start == 0 || boundary(s[start-1]) {
			w := start
			for w > 0 && !strings.ContainsRune(" \t\n;|&<>=", rune(s[w-1])) {
				w--
			}
			pre = strings.NewReplacer(`"`, "", `'`, "").Replace(s[w:start])
		}
		// The rev in `main:dir/` is not part of the path.
		rel := pre[strings.LastIndex(pre, ":")+1:]
		switch {
		case pre == "~/" || pre == "$home/" || pre == "${home}/":
		case strings.HasPrefix(pre, "/") && !p.absReachesWork(pre):
		case plainNestedDir(rel):
		default:
			return true
		}
	}
}

// absReachesWork reports whether the absolute prefix can name the worktree's
// own dir: `..`, /proc and any expansion or glob hide the target, and
// path.Clean undoes `//` and `/./`.
func (p *Policy) absReachesWork(pre string) bool {
	if hasDotDot(pre) || strings.ContainsAny(pre, "$*?[]{}\\`~(),") {
		return true
	}
	c := path.Clean(pre)
	return c == "/proc" || strings.HasPrefix(c, "/proc/") ||
		c == strings.ToLower(p.work) || c == strings.ToLower(p.lexWork)
}

// plainNestedDir reports whether pre is a literal relative source dir below the
// cwd; anything with an expansion, quote residue, a bare `.` prefix, a leading
// `/` or a flag prefix such as `-t./` is not.
func plainNestedDir(pre string) bool {
	if strings.HasPrefix(pre, "-") || strings.HasPrefix(pre, "/") {
		return false
	}
	for _, r := range pre {
		letter, digit := r >= 'a' && r <= 'z', r >= '0' && r <= '9'
		if !letter && !digit && !strings.ContainsRune("_./-", r) {
			return false
		}
	}
	return !hasDotDot(pre) && path.Clean(pre) != "."
}

func hasDotDot(p string) bool {
	return slices.Contains(strings.Split(p, "/"), "..")
}

// maskArtifacts replaces each shell word that is the branch's artifacts dir or
// a plain path below it, bare or wholly in one pair of quotes, with a neutral
// token, so the needles (`.git/` above all) do not refuse the worker's own
// artifacts dir. The match is exact, as the write carve-out's is; a word with
// `..`, an expansion, a glob or a glued quote keeps its text, and so its
// refusal. A command with a `..` component anywhere is left whole: from the
// artifacts dir, `cd` or a relative link climbs into the git dir.
func (p *Policy) maskArtifacts(cmd string) string {
	if wordAt(cmd, "..", true) {
		return cmd
	}
	for _, a := range p.artifactsSpellings() {
		var b strings.Builder
		done := 0
		for from := 0; ; {
			k := strings.Index(cmd[from:], a)
			if k < 0 {
				break
			}
			i := from + k
			start, end := artifactsWord(cmd, i, len(a))
			if end < 0 {
				from = i + 1
				continue
			}
			b.WriteString(cmd[done:start])
			b.WriteString("ARTIFACTS_DIR")
			done, from = end, end
		}
		b.WriteString(cmd[done:])
		cmd = b.String()
	}
	return cmd
}

// artifactsWord returns the bounds of the word holding the n-byte artifacts
// dir at cmd[i:], quotes included, or end -1 when that word is not the dir or
// a plain path below it. A quote right before the dir opens the word only
// when no quote is open before it, and the same quote must close it.
func artifactsWord(cmd string, i, n int) (start, end int) {
	const sep = " \t\n;|&<>()"
	start, q := i, byte(0)
	if st := quoteState(cmd[:i]); st != 0 {
		if cmd[i-1] != st || quoteState(cmd[:i-1]) != 0 {
			return i, -1
		}
		start, q = i-1, st
	}
	if start > 0 && !strings.ContainsRune(sep+"=", rune(cmd[start-1])) {
		return i, -1
	}
	end = i + n
	for end < len(cmd) && !strings.ContainsRune(sep, rune(cmd[end])) {
		end++
	}
	tail := cmd[i+n : end]
	if q != 0 {
		if !strings.HasSuffix(tail, string(q)) {
			return i, -1
		}
		tail = tail[:len(tail)-1]
	}
	if !plainTail(tail) {
		return i, -1
	}
	return start, end
}

// quoteState returns the quote open at the end of s: `'`, `"` or 0 for none.
// A backslash outside single quotes escapes the next byte.
func quoteState(s string) byte {
	var q byte
	for j := 0; j < len(s); j++ {
		switch c := s[j]; {
		case c == '\\' && q != '\'':
			j++
		case q == 0 && (c == '\'' || c == '"'):
			q = c
		case c == q:
			q = 0
		}
	}
	return q
}

// plainTail reports whether tail is empty or a literal `/…` path with no `..`
// component.
func plainTail(tail string) bool {
	if tail == "" {
		return true
	}
	if tail[0] != '/' || hasDotDot(tail) {
		return false
	}
	for _, r := range tail {
		letter := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
		if !letter && (r < '0' || r > '9') && !strings.ContainsRune("_./+-", r) {
			return false
		}
	}
	return true
}

// piBashLexical returns why a pi bash command names a protected target. It is
// a best-effort string match, not a boundary: a shell reaches any path the uid
// can, however it is spelled.
func (p *Policy) piBashLexical(cmd string) (string, bool) {
	s := strings.ToLower(p.maskArtifacts(cmd))
	var needles []string
	for _, root := range []string{p.supRoot, p.c.SocketDir, p.policyRoot} {
		needles = append(needles, spellings(root)...)
	}
	for _, c := range spellings(p.crewsRoot) {
		needles = append(needles, c+"/")
	}
	if p.c.ApproverFile != "" {
		needles = append(needles, spellings(p.c.ApproverFile)...)
	}
	// The bare suffix catches the ~, $HOME and ${HOME} spellings of the
	// default verifier; `crew sup approver` is the route that rewrites it.
	needles = append(needles, "crew/sup", "/crew/crews/", "session.lock", "sup.lock", ".pi/", ".claude/", ".gemini/", ".cursor/", ".grok/",
		".config/crew/approver", "crew sup approver")
	for _, n := range needles {
		if strings.Contains(s, strings.ToLower(n)) {
			return fmt.Sprintf("pi bash names a protected target: %s", n), true
		}
	}
	// The allows (.claude.md, .claude-plugin) differ from the names only after
	// them, so a flag or quote glued before the name must not hide it.
	for _, n := range []string{".claude", ".mcp.json"} {
		if endsAt(s, n) {
			return "pi bash names a protected target: " + n, true
		}
	}
	if wordAt(s, ".pi", true) {
		return "pi bash names a protected target: .pi", true
	}
	for _, n := range []string{".gemini", ".cursor", ".grok"} {
		if flagNameAt(s, n) {
			return "pi bash names a protected target: " + n, true
		}
	}
	if p.relativeAgents(s) {
		return "pi bash names a protected target: .agents", true
	}
	if wordAt(s, ".git/", false) {
		return "pi bash names a protected target: .git/", true
	}
	for _, wt := range []string{p.work, p.lexWork} {
		if gitfile := strings.ToLower(wt + "/.git"); wordAt(s, gitfile, true) {
			return fmt.Sprintf("pi bash names a protected target: %s", wt+"/.git"), true
		}
		if agents := strings.ToLower(wt + "/.agents"); wordAt(s, agents, true) {
			return fmt.Sprintf("pi bash names a protected target: %s", wt+"/.agents"), true
		}
	}
	return "", false
}
