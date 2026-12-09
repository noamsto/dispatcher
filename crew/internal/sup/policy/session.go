package policy

import (
	"path/filepath"
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/sup/capability"
	"github.com/noamsto/dispatcher/crew/internal/sup/event"
)

// recentResults is how many tool results the classifier-denial window holds.
const recentResults = 5

// Observe keeps the last few tool results for the classifier-denial window.
func (p *Policy) Observe(ev event.Event) {
	if ev.Kind != event.KindToolResult {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.recent = append(p.recent, ev.Text)
	if len(p.recent) > recentResults {
		p.recent = p.recent[len(p.recent)-recentResults:]
	}
}

func (p *Policy) recentDenial() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, text := range p.recent {
		if strings.Contains(text, classifierDenial) {
			return true
		}
	}
	return false
}

// Grant returns the verdict a settled allow applies. An engine that keeps its
// own session rules gets its verdict unchanged; under GrantsWriteDirs a write
// allow_session records the targets' parent dirs, and any allow_session it
// cannot scope applies once.
func (p *Policy) Grant(r *event.Request, applied event.Verdict) event.Verdict {
	if r.Engine != p.c.Engine {
		return allowOnce
	}
	switch p.schema.SessionGrants {
	case capability.GrantsEngine:
		return applied
	case capability.GrantsOnce:
		if applied == allowSession {
			return allowOnce
		}
		return applied
	case capability.GrantsWriteDirs:
	}
	if applied != allowSession {
		return applied
	}
	if toolKind(p.schema, r.Tool) != kindWrite {
		return allowOnce
	}
	ts := p.targets(r)
	if len(ts) == 0 {
		return allowOnce
	}
	dirs := make([]string, 0, len(ts))
	for _, t := range ts {
		dir, ok := grantDir(t)
		if !ok {
			return allowOnce
		}
		dirs = append(dirs, dir)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.writeGrants == nil {
		p.writeGrants = map[string]bool{}
	}
	for _, d := range dirs {
		p.writeGrants[d] = true
	}
	return allowSession
}

// grantDir is t's resolved parent dir, refused as claude's session rules
// refuse one: a lexical spelling that is relative, holds "..", or differs from
// the resolved one, and a dir that is "/" or holds a backslash or glob char.
func grantDir(t Target) (string, bool) {
	if !t.OK || !filepath.IsAbs(t.Lexical) {
		return "", false
	}
	for _, c := range strings.Split(t.Lexical, "/") {
		if c == ".." {
			return "", false
		}
	}
	dir := filepath.Dir(t.Resolved)
	if dir == "/" || strings.ContainsAny(dir, `\*?[]{}`) || filepath.Dir(t.Lexical) != dir {
		return "", false
	}
	return dir, true
}

func (p *Policy) writeGranted(path string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for d := range p.writeGrants {
		if under(path, d) {
			return true
		}
	}
	return false
}
