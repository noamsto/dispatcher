// Package transcript scrubs engine frames and journal rows before they reach
// disk, and redacts secret tokens from what a human is shown.
package transcript

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// Scrubber rewrites frames before they reach disk. Each path rule replaces its
// prefix with its placeholder in a single pass, so placeholders are never
// rescanned and nested directories take the longest matching rule.
type Scrubber struct {
	Paths []PathRule
}

// PathRule maps an absolute directory prefix to the placeholder written in its place.
type PathRule struct {
	Prefix      string
	Placeholder string
}

// wordStart captures what precedes a token so a prefix such as "sk-" only
// matches at a word start (Go regexp has no lookbehind); replacements keep ${1}.
// A percent-escape also counts as a boundary: "token%3Dsk-..." is a URL-encoded "token=sk-...".
const wordStart = `(^|[^A-Za-z0-9_]|%[0-9A-Fa-f]{2})`

// jwtStart keeps a URL host visible in show: a JWT's dots let it swallow a
// whole hostname, so "//", "@" and "." do not start one, while a lone "/" (a
// URL path) and a literal escape such as "\n" still do. A JWT-shaped host
// elsewhere can still be redacted; the redaction count and the confirmation
// warning cover that case.
const jwtStart = `(^/?|[^A-Za-z0-9_/@.]|[^/]/|\\[nrt]|%[0-9A-Fa-f]{2})`

const jwtBody = `eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+`

var (
	secretValueRes = []*regexp.Regexp{
		regexp.MustCompile(wordStart + `sk-ant-[A-Za-z0-9_-]+`),
		regexp.MustCompile(wordStart + `sk-or-[A-Za-z0-9_-]+`),
		regexp.MustCompile(wordStart + `sk-[A-Za-z0-9_-]{20,}`),
		regexp.MustCompile(wordStart + `gh[pousr]_[A-Za-z0-9]{20,}`),
		regexp.MustCompile(wordStart + `github_pat_[A-Za-z0-9_]+`),
		regexp.MustCompile(wordStart + `AIza[0-9A-Za-z_-]{30,}`),
	}
	journalJWTRe  = regexp.MustCompile(jwtBody)
	shownJWTRe    = regexp.MustCompile(jwtStart + jwtBody)
	jwtUserinfoRe = regexp.MustCompile(`(//)` + jwtBody + `((?::[^/?#@\s"<>\\^\x60{|}]*)?@)`)
	bearerRe      = regexp.MustCompile(`Bearer( |%20)[A-Za-z0-9._~+/=-]+`)
	envLineRe     = regexp.MustCompile(`(?m)^([A-Z][A-Z0-9_]*(?:KEY|TOKEN|SECRET|PASSWORD)[A-Z0-9_]*)=.*$`)
	emailRe       = regexp.MustCompile(`[^\s"@]+@[^\s"@]+\.[a-z]{2,}`)
	secretKeyRe   = regexp.MustCompile(`(?i)(api[-_]?key|token|secret|authorization|password|cookie|credential)`)

	currentUser = sync.OnceValues(user.Current)
	hostRe      = sync.OnceValue(func() *regexp.Regexp {
		h, err := os.Hostname()
		if err != nil || h == "" {
			return nil
		}
		return regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(h) + `\b`)
	})
)

// Scrub returns raw with paths, secrets and env-like fields removed, re-encoded
// compactly. It fails closed: a frame that cannot be decoded is not written.
func (s *Scrubber) Scrub(raw json.RawMessage) (json.RawMessage, error) {
	u, err := currentUser()
	if err != nil {
		return nil, fmt.Errorf("scrub: current user: %w", err)
	}
	p := pass{paths: s.pathRules(), host: hostRe()}
	if u.Username != "" {
		p.user = regexp.MustCompile(`\b` + regexp.QuoteMeta(u.Username) + `\b`)
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("scrub: decode frame: %w", err)
	}
	return marshal(p.walk(reduceFrame(v)))
}

// RedactTokens returns raw with only the secret token spans inside its string
// literals replaced: no paths, keys, env lines, emails or frame shapes are
// touched, so a human reading it sees the input a digest of raw binds. A
// literal without a token keeps its exact bytes. It also returns how many
// spans it redacted, since a redaction can hide part of what will run.
// Invalid JSON is refused.
func (*Scrubber) RedactTokens(raw json.RawMessage) (json.RawMessage, int, error) {
	if !json.Valid(raw) {
		return nil, 0, fmt.Errorf("redact: invalid JSON")
	}
	total := 0
	out := make([]byte, 0, len(raw))
	for i := 0; i < len(raw); {
		if raw[i] != '"' {
			out = append(out, raw[i])
			i++
			continue
		}
		end := i + 1
		for raw[end] != '"' {
			if raw[end] == '\\' {
				end++
			}
			end++
		}
		lit := raw[i : end+1]
		i = end + 1
		var s string
		if err := json.Unmarshal(lit, &s); err != nil {
			return nil, 0, fmt.Errorf("redact: %w", err)
		}
		red, n := redactTokens(s, redactShownJWT)
		if n == 0 {
			out = append(out, lit...)
			continue
		}
		total += n
		enc, err := marshal(red)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, enc...)
	}
	return out, total, nil
}

// redactTokens returns s with its secret token spans replaced and their count;
// jwt replaces and counts the JWT spans.
func redactTokens(s string, jwt func(string) (string, int)) (string, int) {
	n := 0
	for _, re := range secretValueRes {
		n += len(re.FindAllStringIndex(s, -1))
		s = re.ReplaceAllString(s, "${1}[redacted]")
	}
	s, m := jwt(s)
	n += m + len(bearerRe.FindAllStringIndex(s, -1))
	return bearerRe.ReplaceAllString(s, "Bearer${1}[redacted]"), n
}

// redactJournalJWT matches a JWT anywhere: over-redacting the journal is the
// safe failure.
func redactJournalJWT(s string) (string, int) {
	return journalJWTRe.ReplaceAllLiteralString(s, "[redacted]"), len(journalJWTRe.FindAllStringIndex(s, -1))
}

// redactShownJWT also redacts a JWT used as URL userinfo, and repeats the
// anchored rule because a JWT in the next path segment needs the byte before
// its "/", which the previous match consumed.
func redactShownJWT(s string) (string, int) {
	n := len(jwtUserinfoRe.FindAllStringIndex(s, -1))
	s = jwtUserinfoRe.ReplaceAllString(s, "${1}[redacted]${2}")
	for {
		m := len(shownJWTRe.FindAllStringIndex(s, -1))
		if m == 0 {
			return s, n
		}
		n += m
		s = shownJWTRe.ReplaceAllString(s, "${1}[redacted]")
	}
}

// pathRules returns the rules with empty prefixes dropped and the rest cleaned
// (a trailing slash would never meet the boundary check), longest prefix first.
func (s *Scrubber) pathRules() pathRules {
	var rules pathRules
	for _, r := range s.Paths {
		if r.Prefix != "" {
			r.Prefix = filepath.Clean(r.Prefix)
			rules = append(rules, r)
		}
	}
	slices.SortStableFunc(rules, func(a, b PathRule) int { return cmp.Compare(len(b.Prefix), len(a.Prefix)) })
	return rules
}

// pathRules rewrites in one pass. A prefix only matches on a path boundary, so
// "/tmp" does not match inside "/tmp.x", and emitted placeholders are never rescanned.
type pathRules []PathRule

const pathChars = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789._-"

func (rs pathRules) replace(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		if r, ok := rs.match(s, i); ok {
			b.WriteString(r.Placeholder)
			i += len(r.Prefix)
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

// match requires a boundary on both sides: the previous byte must not be a
// path character, so a fragment ending "/tmp" cannot start a rule on "/var/tmp/x".
// A previous "/" is allowed so "//work/x" and "file:///work/x" still match.
func (rs pathRules) match(s string, i int) (PathRule, bool) {
	if i > 0 && strings.IndexByte(pathChars, s[i-1]) >= 0 {
		return PathRule{}, false
	}
	for _, r := range rs {
		rest, found := strings.CutPrefix(s[i:], r.Prefix)
		if found && (rest == "" || strings.IndexByte(pathChars, rest[0]) < 0) {
			return r, true
		}
	}
	return PathRule{}, false
}

type pass struct {
	paths pathRules
	user  *regexp.Regexp // nil when the OS user name is empty
	host  *regexp.Regexp // nil when the hostname is unknown
}

func (p pass) walk(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, val := range t {
			switch {
			case dropKey(k):
				delete(t, k)
			case inventoryKeys[k] && isCollection(val):
				t[k] = fmt.Sprintf("[dropped: %d]", collectionLen(val))
			case secretKey(k):
				t[k] = "[redacted]"
			default:
				t[k] = p.walk(val)
			}
		}
		return t
	case []any:
		for i, e := range t {
			t[i] = p.walk(e)
		}
		return t
	case string:
		return p.str(t)
	}
	return v
}

func (p pass) str(s string) string {
	s, _ = redactTokens(p.paths.replace(s), redactJournalJWT)
	s = envLineRe.ReplaceAllString(s, "${1}=[redacted]")
	s = emailRe.ReplaceAllLiteralString(s, "[email]")
	if p.host != nil {
		s = p.host.ReplaceAllLiteralString(s, "$HOST")
	}
	if p.user != nil {
		s = p.user.ReplaceAllLiteralString(s, "$USER")
	}
	return s
}

// secretKey reports whether k names a credential. Token counters such as
// input_tokens are usage numbers, not secrets.
func secretKey(k string) bool {
	lk := strings.ToLower(k)
	if strings.HasSuffix(lk, "tokens") || strings.HasSuffix(lk, "token_count") || strings.HasSuffix(lk, "tokencount") {
		return false
	}
	return secretKeyRe.MatchString(k)
}

// inventoryKeys name claude frame fields that list the owner's installed
// commands, skills, agents, plugins or MCP servers.
var inventoryKeys = map[string]bool{
	"slash_commands": true, "skills": true, "agents": true, "plugins": true,
	"mcp_servers": true, "output_style": true, "commands": true,
}

func isCollection(v any) bool {
	switch v.(type) {
	case []any, map[string]any:
		return true
	}
	return false
}

func collectionLen(v any) int {
	switch t := v.(type) {
	case []any:
		return len(t)
	case map[string]any:
		return len(t)
	}
	return 0
}

func dropKey(k string) bool {
	switch k {
	case "account", "authStatus", "credential_expires_at", "email", "env", "environment":
		return true
	}
	return strings.HasSuffix(k, "_dir") || strings.HasSuffix(k, "Dir")
}

// reduceFrame keeps only the fields the transcript needs from the claude frames
// that carry an owner's inventory, account or rate-limit detail.
func reduceFrame(v any) any {
	m, ok := v.(map[string]any)
	if !ok {
		return v
	}
	switch m["type"] {
	case "system":
		if m["subtype"] == "init" {
			return reduceInit(m)
		}
	case "control_response":
		if payload, ok := initReplyPayload(m); ok {
			return reduceInitReply(m, payload)
		}
	case "rate_limit_event":
		if info, ok := m["rate_limit_info"].(map[string]any); ok {
			m["rate_limit_info"] = pick(info, "status", "rateLimitType", "resetsAt")
		}
	}
	return v
}

func reduceInit(m map[string]any) map[string]any {
	out := pick(m, "type", "subtype", "session_id", "model", "permissionMode", "claude_code_version", "capabilities")
	if tools, ok := m["tools"].([]any); ok {
		out["tools_count"] = len(tools)
	}
	return out
}

// initReplyPayload finds the initialize reply's body, which claude nests one
// level inside the control_response's response.
func initReplyPayload(m map[string]any) (map[string]any, bool) {
	resp, ok := m["response"].(map[string]any)
	if !ok {
		return nil, false
	}
	payload := resp
	if inner, ok := resp["response"].(map[string]any); ok {
		payload = inner
	}
	_, hasAccount := payload["account"]
	_, hasCommands := payload["commands"]
	return payload, hasAccount || hasCommands
}

func reduceInitReply(m map[string]any, payload map[string]any) map[string]any {
	resp := m["response"].(map[string]any)
	out := pick(m, "type")
	out["response"] = pick(resp, "subtype", "request_id")
	commands, _ := payload["commands"].([]any)
	out["commands_count"] = len(commands)
	return out
}

func pick(m map[string]any, keys ...string) map[string]any {
	out := make(map[string]any, len(keys))
	for _, k := range keys {
		if v, ok := m[k]; ok {
			out[k] = v
		}
	}
	return out
}

// marshal encodes compactly without HTML escaping and without the trailing newline.
func marshal(v any) (json.RawMessage, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, fmt.Errorf("scrub: encode frame: %w", err)
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte{'\n'}), nil
}
