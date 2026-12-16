package policy

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/sup/capability"
	"github.com/noamsto/dispatcher/crew/internal/sup/event"
)

const (
	allowOnce    = event.Verdict("allow_once")
	allowSession = event.Verdict("allow_session")
	verdictDeny  = event.Verdict("deny")
)

// classifierDenial marks a tool result the claude auto-mode classifier denied.
const classifierDenial = "denied by the Claude Code auto mode classifier"

// knownReasonTypes are the decision_reason_type values known not to be a
// classifier ask; every other value, empty included, counts as one.
var knownReasonTypes = map[string]bool{"workingDir": true}

// decideTimeout bounds one Decide or Recheck: grant validation runs git and
// walks the granted tree. A var so tests can expire it.
var decideTimeout = 30 * time.Second

type kind = capability.ToolKind

const (
	kindUnknown = capability.ToolUnknown
	kindRead    = capability.ToolRead
	kindWrite   = capability.ToolWrite
	kindBash    = capability.ToolBash
	kindWeb     = capability.ToolWeb
	kindMCP     = capability.ToolMCP
	kindSession = capability.ToolSession
)

// toolKind classifies tool by schema. The mcp__ prefix counts only for an
// engine with a tool table, so a zero schema escalates everything.
func toolKind(schema capability.Policy, tool string) kind {
	if k, ok := schema.Tools[tool]; ok {
		return k
	}
	if schema.Tools != nil && strings.HasPrefix(tool, "mcp__") {
		return kindMCP
	}
	return kindUnknown
}

func escalate(format string, a ...any) Outcome {
	return Outcome{Escalate: true, Reason: fmt.Sprintf(format, a...)}
}

func allow(format string, a ...any) Outcome {
	return Outcome{Verdict: allowOnce, Reason: fmt.Sprintf(format, a...)}
}

func describe(t Target) string {
	if !t.OK {
		return fmt.Sprintf("%q (unresolvable)", t.Lexical)
	}
	return fmt.Sprintf("%s (resolved %s)", t.Lexical, t.Resolved)
}

// Decide answers r: protected targets and guards deny, the engine baseline
// allows, a plan exit is answered here, everything else escalates.
func (p *Policy) Decide(r *event.Request) Outcome {
	if r == nil || r.Engine != p.c.Engine {
		return escalate("engine mismatch")
	}
	if r.Class == event.ClassPlan {
		return p.planExit()
	}
	if r.Class == event.ClassQuestion {
		return escalate("answer request: %s", r.Class)
	}
	if r.Class != event.ClassPermission {
		return escalate("unknown class %q", r.Class)
	}
	k := toolKind(p.schema, r.Tool)
	if k == kindUnknown {
		return escalate("unknown tool %q", r.Tool)
	}
	ctx, cancel := context.WithTimeout(context.Background(), decideTimeout)
	defer cancel()
	out := p.decide(ctx, r, k)
	if err := ctx.Err(); err != nil && out.Verdict != verdictDeny {
		return escalate("decide: %v", err)
	}
	return out
}

// planExit answers a plan approval with no human. Leaving claude's plan mode
// restores the launch mode (gate VP, claude 2.1.346), so only an auto launch
// returns to the classifier; pi has no permission mode and executing returns
// to its every-call gate.
func (p *Policy) planExit() Outcome {
	switch p.c.Engine {
	case "claude":
		if p.c.LaunchMode == "auto" {
			return allow("plan exit: returns to auto")
		}
		return Outcome{Verdict: verdictDeny, Reason: fmt.Sprintf(
			"headless workers do not use plan mode (launched in %q, not auto): stay read-only, post blocked and wait for the dispatcher",
			p.c.LaunchMode)}
	case "pi":
		return allow("plan exit: execute returns to the every-call gate")
	}
	return Outcome{Verdict: verdictDeny, Reason: "plan exit: no unattended plan answer for engine " + p.c.Engine}
}

func (p *Policy) decide(ctx context.Context, r *event.Request, k kind) Outcome {
	ts, out, done := p.screen(ctx, r, k)
	if done {
		return out
	}
	if p.schema.ReasonTypes && !knownReasonTypes[r.DecisionReasonType] {
		return escalate("claude: classifier ask (decision_reason_type %q)", r.DecisionReasonType)
	}
	switch k {
	case kindRead:
		return p.readBaseline(ctx, r, ts)
	case kindWrite:
		return p.writeBaseline(ctx, r, ts)
	case kindBash:
		switch p.schema.BashBaseline {
		case capability.BashLexical:
			return allow("pi bash baseline")
		case capability.BashGrammar:
			return p.claudeBash(ctx, r)
		}
	case kindWeb:
		return escalate("web baseline: %s escalates", r.Tool)
	case kindMCP:
		if p.schema.MCPAllow {
			return allow("pi mcp baseline: %s", r.Tool)
		}
		return escalate("claude mcp baseline: %s escalates", r.Tool)
	case kindSession:
		return allow("pi session baseline: %s", r.Tool)
	case kindUnknown:
	}
	return escalate("unknown tool %q", r.Tool)
}

// screen runs the checks that hold at decide and answer time alike: protected
// targets, unresolvable paths and guards. done reports that out decides r.
func (p *Policy) screen(ctx context.Context, r *event.Request, k kind) (ts []Target, out Outcome, done bool) {
	file := k == kindRead || k == kindWrite
	if file {
		ts = p.targets(r)
		if reason, deny := p.protectTargets(ts, k == kindWrite); deny {
			return ts, Outcome{Verdict: verdictDeny, Reason: reason}, true
		}
		for _, t := range ts {
			if t.Lexical == "" {
				return ts, escalate("%s: no usable path", r.Tool), true
			}
			if !t.OK {
				return ts, escalate("unresolvable path: %s", describe(t)), true
			}
		}
	}
	if k == kindBash && p.schema.BashBaseline == capability.BashLexical {
		cmd, err := bashCommand(r)
		if err != nil {
			return ts, Outcome{Verdict: verdictDeny, Reason: "pi bash: " + err.Error()}, true
		}
		if reason, deny := p.piBashLexical(cmd); deny {
			return ts, Outcome{Verdict: verdictDeny, Reason: reason}, true
		}
	}
	var spellings []string
	if k == kindRead {
		for _, t := range ts {
			spellings = append(spellings, t.Lexical, t.Resolved)
		}
	}
	if k == kindRead || k == kindBash {
		if deny, reason := p.runGuards(ctx, r, spellings); deny {
			return ts, Outcome{Verdict: verdictDeny, Reason: reason}, true
		}
	}
	return ts, Outcome{}, false
}

func bashCommand(r *event.Request) (string, error) {
	in, err := inputObject(r.Input)
	if err != nil {
		return "", err
	}
	cmd, ok, err := inputString(in, "command")
	if err != nil {
		return "", err
	}
	if !ok || cmd == "" {
		return "", errors.New("no command")
	}
	return cmd, nil
}

func (p *Policy) grantEnv() GrantEnv {
	return GrantEnv{
		Home:       p.c.Home,
		StateHome:  filepath.Dir(p.c.StateRoot),
		GrantRoots: p.c.GrantRoots,
		CrewDir:    p.c.RepoCrewDir,
		Git:        p.c.Git,
		Environ:    p.c.Environ,
	}
}

// roots is the per-call root set: grants are validated only when touched.
func (p *Policy) roots(ctx context.Context, touched []string) ([]Root, error) {
	in := RootsInput{
		Home: p.c.Home, Work: p.c.Work, CrewDir: p.c.RepoCrewDir, Branch: p.c.Branch, TmpDir: p.c.TmpDir,
		RORoots: p.c.RORoots,
	}
	e := p.grantEnv()
	return BuildRoots(in, touched, func(line string) (string, error) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		canon, err := grantOK(ctx, line, e)
		if err == nil {
			err = ctx.Err()
		}
		return canon, err
	})
}

func targetsTouched(ts []Target) []string {
	var out []string
	for _, t := range ts {
		out = append(out, t.Lexical, t.Resolved)
	}
	return out
}

func (p *Policy) readBaseline(ctx context.Context, r *event.Request, ts []Target) Outcome {
	switch p.schema.ReadBaseline {
	case capability.ReadAnywhere:
		return allow("pi read baseline: %s", describe(ts[0]))
	case capability.ReadRoots:
	}
	roots, err := p.roots(ctx, targetsTouched(ts))
	if err != nil {
		return escalate("read baseline: %v", err)
	}
	for _, t := range ts {
		if !underCanon(t.Resolved, roots, true) {
			return escalate("read baseline: not under an allowed root: %s", describe(t))
		}
	}
	return allow("read baseline: under an allowed root: %s", describe(ts[0]))
}

func (p *Policy) writeBaseline(ctx context.Context, r *event.Request, ts []Target) Outcome {
	roots, err := p.roots(ctx, targetsTouched(ts))
	if err != nil {
		return escalate("write baseline: %v", err)
	}
	for _, t := range ts {
		if underCanon(t.Resolved, roots, false) {
			continue
		}
		if p.schema.SessionGrants == capability.GrantsWriteDirs && p.writeGranted(t.Resolved) {
			continue
		}
		return escalate("write baseline: not under a writable root: %s", describe(t))
	}
	return allow("write baseline: under a writable root: %s", describe(ts[0]))
}

// underCanon reports whether path lies under some root's canonical form,
// skipping immutable roots unless immutableOK.
func underCanon(path string, roots []Root, immutableOK bool) bool {
	for _, root := range roots {
		if root.Immutable && !immutableOK {
			continue
		}
		if under(path, root.Canon) {
			return true
		}
	}
	return false
}

func (p *Policy) claudeBash(ctx context.Context, r *event.Request) Outcome {
	if p.recentDenial() {
		return escalate("claude bash: a recent tool result is a classifier denial")
	}
	cmd, err := BashInput(r.Input)
	if err != nil {
		return escalate("claude bash: %v", err)
	}
	c, err := ParseCommand(cmd)
	if err != nil {
		return escalate("claude bash: %v", err)
	}
	roots, err := p.roots(ctx, CommandTouched(c))
	if err != nil {
		return escalate("claude bash: %v", err)
	}
	if err := CheckPaths(c, roots); err != nil {
		return escalate("claude bash: %v", err)
	}
	return allow("claude bash baseline: read grammar and paths pass")
}

// Recheck re-runs the screen at answer time for an allow: a path may have been
// swapped for a link into a protected root since Decide.
func (p *Policy) Recheck(r *event.Request, d event.Decision) error {
	if d.Verdict != allowOnce && d.Verdict != allowSession {
		return nil
	}
	if r.Engine != p.c.Engine {
		return errors.New("engine mismatch")
	}
	if r.Class != event.ClassPermission {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), decideTimeout)
	defer cancel()
	_, out, done := p.screen(ctx, r, toolKind(p.schema, r.Tool))
	if done {
		return errors.New(out.Reason)
	}
	return ctx.Err()
}
