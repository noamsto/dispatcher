package policy

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/sup/capability"
	"github.com/noamsto/dispatcher/crew/internal/sup/event"
)

type decideFixture struct {
	root, work, crew, ro, grant, artifacts, outside string
	c                                               Context
}

// newDecideFixture builds a layout-1 crew at <root>/repo/.git/crew with a
// worktree at <root>/wt, a read-only root, a validated grant and guards that
// pass.
func newDecideFixture(t *testing.T, engine string) decideFixture {
	t.Helper()
	root := isolate(t)
	j := filepath.Join
	f := decideFixture{
		root:    root,
		work:    j(root, "wt"),
		crew:    j(root, "repo", ".git", "crew"),
		ro:      j(root, "ro"),
		grant:   j(root, "grants", "ok"),
		outside: j(root, "outside"),
	}
	f.artifacts = j(f.crew, "artifacts", "feat", "x")
	for _, d := range []string{f.work, f.ro, f.grant, f.outside, f.artifacts, j(f.crew, "sup", "k"),
		j(f.crew, "grants", "feat"), j(root, "state", "crew"), j(root, "config")} {
		mkdir(t, d)
	}
	for _, p := range []string{j(f.work, "README.md"), j(f.ro, "doc.md"), j(f.grant, "g.txt"), j(f.outside, "o.txt"),
		j(f.artifacts, "a.md")} {
		mkfile(t, p)
	}
	if err := os.WriteFile(j(f.crew, "grants", "feat", "x"), []byte(f.grant+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bash := bashPath(t)
	pass := writeStub(t, "exit 0")
	f.c = Context{
		Engine:      engine,
		Work:        f.work,
		Branch:      "feat/x",
		CrewDir:     f.crew,
		RepoCrewDir: f.crew,
		SocketDir:   j(root, "run", "crew", "sup"),
		StateRoot:   j(root, "state", "crew"),
		Home:        j(root, "home"),
		GrantRoots:  []string{j(root, "grants")},
		RORoots:     []string{f.ro},
		WorkerID:    "worker:feat/x#s1",
		Guards: Guards{
			SecretRead: pass, TmuxServer: pass, PublicLeak: pass, Bash: bash,
			Env:     []string{"PATH=" + os.Getenv("PATH"), "HOME=" + j(root, "home")},
			Timeout: 10 * time.Second,
		},
		Environ: []string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + j(root, "home"),
			"XDG_CONFIG_HOME=" + j(root, "config"),
			"GIT_CONFIG_GLOBAL=/dev/null",
			"GIT_CONFIG_NOSYSTEM=1",
		},
	}
	return f
}

func (f decideFixture) policy(t *testing.T) *Policy {
	t.Helper()
	p, err := New(f.c)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func (f decideFixture) denyGuards(t *testing.T) decideFixture {
	t.Helper()
	deny := writeStub(t, "echo '"+denyJSON+"'")
	f.c.Guards.SecretRead, f.c.Guards.TmuxServer, f.c.Guards.PublicLeak = deny, deny, deny
	return f
}

func permReq(engine, tool string, input map[string]any) *event.Request {
	raw, err := json.Marshal(input)
	if err != nil {
		panic(err)
	}
	return &event.Request{ID: "r1", Engine: engine, Class: event.ClassPermission, Tool: tool, Input: raw}
}

// claudeReq is a claude permission request claude itself raised for a working
// directory check, the only decision_reason_type that is not a classifier ask.
func claudeReq(tool string, input map[string]any) *event.Request {
	r := permReq("claude", tool, input)
	r.DecisionReasonType = "workingDir"
	return r
}

func reasonType(r *event.Request, rt string) *event.Request {
	r.DecisionReasonType = rt
	return r
}

func pathIn(p string) map[string]any { return map[string]any{"path": p} }

func filePath(p string) map[string]any { return map[string]any{"file_path": p} }

func bashReq(engine, cmd, reasonType string) *event.Request {
	tool := "Bash"
	if engine == "pi" {
		tool = "bash"
	}
	r := permReq(engine, tool, map[string]any{"command": cmd})
	r.DecisionReasonType = reasonType
	return r
}

func verdictOf(o Outcome) string {
	if o.Escalate {
		return "escalate"
	}
	return string(o.Verdict)
}

func wantOutcome(t *testing.T, name string, o Outcome, want, reason string) {
	t.Helper()
	if verdictOf(o) != want || !strings.Contains(o.Reason, reason) {
		t.Errorf("%s: Decide = %s %q, want %s containing %q", name, verdictOf(o), o.Reason, want, reason)
	}
}

func TestDecideBaseline(t *testing.T) {
	type tc struct {
		name, want, reason string
		r                  *event.Request
	}
	j := filepath.Join
	cl := newDecideFixture(t, "claude")
	claudeCases := []tc{
		{"read worktree", "allow_once", "read baseline", claudeReq("Read", filePath(j(cl.work, "README.md")))},
		{"read ro root", "allow_once", "read baseline", claudeReq("Read", filePath(j(cl.ro, "doc.md")))},
		{"read artifacts", "allow_once", "read baseline", claudeReq("Read", filePath(j(cl.artifacts, "a.md")))},
		{"read grant", "allow_once", "read baseline", claudeReq("Read", filePath(j(cl.grant, "g.txt")))},
		{"read outside", "escalate", j(cl.outside, "o.txt"), claudeReq("Read", filePath(j(cl.outside, "o.txt")))},
		{"grep no path is work", "allow_once", cl.work, claudeReq("Grep", map[string]any{"pattern": "x"})},
		{"glob relative", "allow_once", "read baseline", claudeReq("Glob", map[string]any{"pattern": "*.md"})},
		{"read relative", "allow_once", j(cl.work, "README.md"), claudeReq("Read", filePath("README.md"))},
		{"write worktree", "allow_once", "write baseline", claudeReq("Write", filePath(j(cl.work, "n.go")))},
		{"write artifacts", "allow_once", "write baseline", claudeReq("Write", filePath(j(cl.artifacts, "n.md")))},
		{"write grant", "allow_once", "write baseline", claudeReq("Edit", filePath(j(cl.grant, "g.txt")))},
		{"write outside", "escalate", "not under a writable root", claudeReq("Write", filePath(j(cl.outside, "n")))},
		{"edit ro root", "deny", "read-only root", claudeReq("Edit", filePath(j(cl.ro, "doc.md")))},
		{"edit worktree .claude", "deny", "worktree .claude", claudeReq("Edit", filePath(j(cl.work, ".claude", "s.json")))},
		{"read sup root", "deny", "sup root", claudeReq("Read", filePath(j(cl.crew, "sup", "k", "sup.json")))},
		{"write empty path", "escalate", "no usable path", claudeReq("Write", filePath(""))},
		{"bash grammar", "allow_once", "claude bash baseline", bashReq("claude", "cat "+j(cl.work, "README.md"), "workingDir")},
		{"bash ro root walk", "allow_once", "claude bash baseline", bashReq("claude", "grep -r x "+cl.ro, "workingDir")},
		{"bash other reason", "escalate", "classifier ask", bashReq("claude", "cat "+j(cl.work, "README.md"), "other")},
		{"bash empty reason", "escalate", "classifier ask", bashReq("claude", "cat "+j(cl.work, "README.md"), "")},
		{"bash timeout key", "escalate", "transcript:", func() *event.Request {
			r := claudeReq("Bash", map[string]any{"command": "cat " + j(cl.work, "README.md"), "timeout": 5})
			r.DecisionReasonType = "workingDir"
			return r
		}()},
		{"bash outside", "escalate", "path:", bashReq("claude", "cat "+j(cl.outside, "o.txt"), "workingDir")},
		{"bash refused grammar", "escalate", "claude bash", bashReq("claude", "rm "+j(cl.work, "README.md"), "workingDir")},
		{"webfetch", "escalate", "web baseline", claudeReq("WebFetch", map[string]any{"url": "https://x"})},
		{"websearch", "escalate", "web baseline", claudeReq("WebSearch", map[string]any{"query": "x"})},
		{"mcp", "escalate", "claude mcp", claudeReq("mcp__s__t", map[string]any{})},
		{"unknown tool", "escalate", "unknown tool", claudeReq("Task", map[string]any{})},
		{"write empty reason", "escalate", "classifier ask", reasonType(claudeReq("Write", filePath(j(cl.work, "n.go"))), "")},
		{"write other reason", "escalate", "classifier ask", reasonType(claudeReq("Write", filePath(j(cl.work, "n.go"))), "other")},
		{"read other reason", "escalate", "classifier ask", reasonType(claudeReq("Read", filePath(j(cl.work, "README.md"))), "other")},
		{"protected beats classifier ask", "deny", "worktree .claude", reasonType(claudeReq("Write", filePath(j(cl.work, ".claude", "s.json"))), "other")},
		{"tilde write", "escalate", "not under a writable root", claudeReq("Write", filePath("~/x"))},
		{"tilde read", "escalate", "not under an allowed root", claudeReq("Read", filePath("~/x"))},
		{"padded write outside", "escalate", "not under a writable root", claudeReq("Write", filePath(" "+j(cl.outside, "n")))},
	}
	// The bash empty-reason row also covers an absent decision_reason_type,
	// which decodes to "".
	cp := cl.policy(t)
	for _, c := range claudeCases {
		wantOutcome(t, "claude "+c.name, cp.Decide(c.r), c.want, c.reason)
	}

	pi := newDecideFixture(t, "pi")
	piCases := []tc{
		{"read outside", "allow_once", "pi read baseline", permReq("pi", "read", pathIn(j(pi.outside, "o.txt")))},
		{"ls no path", "allow_once", pi.work, permReq("pi", "ls", map[string]any{})},
		{"find", "allow_once", "pi read baseline", permReq("pi", "find", map[string]any{"pattern": "*.md"})},
		{"grep", "allow_once", "pi read baseline", permReq("pi", "grep", map[string]any{"pattern": "x", "path": "."})},
		{"read sup root", "deny", "sup root", permReq("pi", "read", pathIn(j(pi.crew, "sup", "k")))},
		{"write worktree", "allow_once", "write baseline", permReq("pi", "write", pathIn(j(pi.work, "n.go")))},
		{"write relative", "allow_once", j(pi.work, "n.go"), permReq("pi", "write", pathIn("n.go"))},
		{"write artifacts", "allow_once", "write baseline", permReq("pi", "edit", pathIn(j(pi.artifacts, "a.md")))},
		{"write grant", "allow_once", "write baseline", permReq("pi", "write", pathIn(j(pi.grant, "n")))},
		{"write outside", "escalate", "not under a writable root", permReq("pi", "write", pathIn(j(pi.outside, "n")))},
		{"edit ro root", "deny", "read-only root", permReq("pi", "edit", pathIn(j(pi.ro, "doc.md")))},
		{"write crew dir", "deny", "crew dir", permReq("pi", "write", pathIn(j(pi.crew, "grants", "feat", "x")))},
		{"write no path", "escalate", "no usable path", permReq("pi", "write", map[string]any{})},
		{"bash", "allow_once", "pi bash baseline", bashReq("pi", "ls -la", "")},
		{"bash protected lexical", "deny", ".claude", bashReq("pi", "cat .claude/settings.json", "")},
		{"bash no command", "deny", "pi bash", permReq("pi", "bash", map[string]any{})},
		{"fetch_content", "escalate", "web baseline", permReq("pi", "fetch_content", map[string]any{"url": "https://x"})},
		{"web_search", "escalate", "web baseline", permReq("pi", "web_search", map[string]any{"query": "x"})},
		{"mcp", "allow_once", "pi mcp", permReq("pi", "mcp__s__t", map[string]any{})},
		{"todo", "allow_once", "pi session baseline", permReq("pi", "todo", map[string]any{"action": "create", "subject": "x"})},
		{"subagent", "allow_once", "pi session baseline: subagent", permReq("pi", "subagent", map[string]any{"agent": "scout", "task": "x"})},
		{"unknown tool", "escalate", "unknown tool", permReq("pi", "browser", map[string]any{})},
	}
	pp := pi.policy(t)
	for _, c := range piCases {
		wantOutcome(t, "pi "+c.name, pp.Decide(c.r), c.want, c.reason)
	}
}

func TestDecideApproverFile(t *testing.T) {
	for _, engine := range []string{"claude", "pi"} {
		f := newDecideFixture(t, engine)
		file := filepath.Join(f.work, "approver")
		mkfile(t, file)
		f.c.ApproverFile = file
		p := f.policy(t)
		write, edit, read := "Write", "Edit", "Read"
		in := filePath
		if engine == "pi" {
			write, edit, read, in = "write", "edit", "read", pathIn
		}
		mk := func(tool string) *event.Request {
			if engine == "claude" {
				return claudeReq(tool, in(file))
			}
			return permReq(engine, tool, in(file))
		}
		wantOutcome(t, engine+" write", p.Decide(mk(write)), "deny", "approver file")
		wantOutcome(t, engine+" edit", p.Decide(mk(edit)), "deny", "approver file")
		wantOutcome(t, engine+" read", p.Decide(mk(read)), "allow_once", "read baseline")
		if engine == "pi" {
			wantOutcome(t, "pi bash", p.Decide(bashReq("pi", "printf x > "+file, "")), "deny", "protected target")
		}
	}
}

func TestDecideRequestShape(t *testing.T) {
	f := newDecideFixture(t, "claude")
	p := f.policy(t)
	readme := filePath(filepath.Join(f.work, "README.md"))
	q := claudeReq("AskUserQuestion", map[string]any{})
	q.Class = event.ClassQuestion
	odd := claudeReq("Read", readme)
	odd.Class = "elicitation"
	for name, tc := range map[string]struct {
		r      *event.Request
		reason string
	}{
		"nil request":     {nil, "engine mismatch"},
		"engine mismatch": {permReq("pi", "read", pathIn(filepath.Join(f.work, "README.md"))), "engine mismatch"},
		"question":        {q, "answer request"},
		"unknown class":   {odd, "unknown class"},
	} {
		wantOutcome(t, name, p.Decide(tc.r), "escalate", tc.reason)
	}
}

func TestDecidePlanExit(t *testing.T) {
	for _, tc := range []struct {
		engine, tool, mode, want, reason string
	}{
		{"claude", "ExitPlanMode", "auto", "allow_once", "plan exit: returns to auto"},
		{"claude", "ExitPlanMode", "default", "deny", `launched in "default", not auto`},
		{"claude", "ExitPlanMode", "", "deny", "post blocked"},
		{"pi", "plan", "", "allow_once", "plan exit: execute returns to the every-call gate"},
	} {
		f := newDecideFixture(t, tc.engine)
		f.c.LaunchMode = tc.mode
		r := permReq(tc.engine, tc.tool, map[string]any{})
		r.Class = event.ClassPlan
		wantOutcome(t, tc.engine+" "+tc.mode, f.policy(t).Decide(r), tc.want, tc.reason)
	}
}

func TestDecideOrder(t *testing.T) {
	f := newDecideFixture(t, "claude").denyGuards(t)
	p := f.policy(t)
	symlink(t, filepath.Join(f.root, "nope", "x"), filepath.Join(f.work, "dangle"))
	for name, tc := range map[string]struct {
		r            *event.Request
		want, reason string
	}{
		"guard denies read":         {claudeReq("Read", filePath(filepath.Join(f.work, "README.md"))), "deny", "secret-read-guard: no secrets"},
		"guard denies bash":         {bashReq("claude", "cat "+filepath.Join(f.work, "README.md"), "workingDir"), "deny", "no secrets"},
		"protected beats guard":     {claudeReq("Read", filePath(filepath.Join(f.crew, "sup", "k", "sup.json"))), "deny", "protected target sup root"},
		"unresolvable before guard": {claudeReq("Read", filePath(filepath.Join(f.work, "dangle"))), "escalate", "unresolvable"},
		"write runs no guard":       {claudeReq("Write", filePath(filepath.Join(f.work, "n"))), "allow_once", "write baseline"},
	} {
		wantOutcome(t, name, p.Decide(tc.r), tc.want, tc.reason)
	}

	pi := newDecideFixture(t, "pi").denyGuards(t)
	wantOutcome(t, "pi bash guard", pi.policy(t).Decide(bashReq("pi", "ls", "")), "deny", "no secrets")
}

func TestDecideRecentClassifierDenial(t *testing.T) {
	f := newDecideFixture(t, "claude")
	p := f.policy(t)
	r := bashReq("claude", "cat "+filepath.Join(f.work, "README.md"), "workingDir")
	wantOutcome(t, "before", p.Decide(r), "allow_once", "claude bash baseline")

	p.Observe(event.Event{Kind: event.KindText, Text: "x " + classifierDenial})
	wantOutcome(t, "text is not a tool result", p.Decide(r), "allow_once", "claude bash baseline")

	p.Observe(event.Event{Kind: event.KindToolResult, Text: "Permission " + classifierDenial + "."})
	wantOutcome(t, "denied", p.Decide(r), "escalate", "classifier denial")
	for i := 1; i <= 4; i++ {
		p.Observe(event.Event{Kind: event.KindToolResult, Text: "ok"})
		wantOutcome(t, "still in window", p.Decide(r), "escalate", "classifier denial")
	}
	p.Observe(event.Event{Kind: event.KindToolResult, Text: "ok"})
	wantOutcome(t, "aged out", p.Decide(r), "allow_once", "claude bash baseline")

	pi := newDecideFixture(t, "pi").policy(t)
	pi.Observe(event.Event{Kind: event.KindToolResult, Text: classifierDenial})
	wantOutcome(t, "pi bash ignores the window", pi.Decide(bashReq("pi", "ls", "")), "allow_once", "pi bash baseline")
}

func TestDecideClaudeHomeSpelling(t *testing.T) {
	f := newDecideFixture(t, "claude")
	f.c.Home = f.ro
	p := f.policy(t)
	for _, s := range []string{"~/doc.md", " ~/doc.md", "\ufeff~/doc.md\n"} {
		wantOutcome(t, "claude write "+s, p.Decide(claudeReq("Write", filePath(s))), "deny", "read-only root")
	}
}

func TestDecideExpiredContext(t *testing.T) {
	old := decideTimeout
	decideTimeout = 0
	t.Cleanup(func() { decideTimeout = old })
	f := newDecideFixture(t, "claude")
	p := f.policy(t)
	w := claudeReq("Write", filePath(filepath.Join(f.grant, "g.txt")))
	wantOutcome(t, "grant write", p.Decide(w), "escalate", "context deadline exceeded")
	wantOutcome(t, "protected still denies", p.Decide(claudeReq("Write", filePath(filepath.Join(f.crew, "sup", "k", "x")))),
		"deny", "sup root")
	if err := p.Recheck(w, event.Decision{Verdict: allowOnce}); err == nil {
		t.Fatal("Recheck passed with an expired context")
	}
	if _, err := grantOK(t.Context(), f.grant, p.grantEnv()); err != nil {
		t.Fatalf("grant does not validate with a live context: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := AddDirOK(ctx, f.grant, p.grantEnv()); !errors.Is(err, context.Canceled) {
		t.Fatalf("AddDirOK with a cancelled context = %v, want context.Canceled", err)
	}
}

func TestGrantPiWrite(t *testing.T) {
	f := newDecideFixture(t, "pi")
	p := f.policy(t)
	j := filepath.Join
	shared := j(f.outside, "crew")
	mkdir(t, shared)
	write := func(p string) *event.Request { return permReq("pi", "write", pathIn(p)) }

	wantOutcome(t, "before grant", p.Decide(write(j(shared, "n"))), "escalate", "not under a writable root")
	if v := p.Grant(write(j(shared, "n")), allowSession); v != allowSession {
		t.Fatalf("Grant = %q, want allow_session", v)
	}
	wantOutcome(t, "granted dir", p.Decide(write(j(shared, "other"))), "allow_once", "write baseline")
	wantOutcome(t, "under granted dir", p.Decide(permReq("pi", "edit", pathIn(j(shared, "d", "e")))), "allow_once", "write baseline")
	wantOutcome(t, "protected inside grant", p.Decide(write(j(shared, "sup", "x"))), "deny", "sup shape")
	wantOutcome(t, "sibling not granted", p.Decide(write(j(f.outside, "n"))), "escalate", "not under a writable root")
}

func TestGrantPiRefusals(t *testing.T) {
	f := newDecideFixture(t, "pi")
	p := f.policy(t)
	j := filepath.Join
	sub := j(f.outside, "sub")
	glob := j(f.outside, "g[1]")
	mkdir(t, sub)
	mkdir(t, glob)
	symlink(t, sub, j(f.work, "lnk"))
	for name, tc := range map[string]struct {
		r       *event.Request
		applied event.Verdict
		want    event.Verdict
	}{
		"read records nothing":  {permReq("pi", "read", pathIn(j(sub, "x"))), allowSession, allowOnce},
		"bash records nothing":  {bashReq("pi", "ls", ""), allowSession, allowOnce},
		"root dir":              {permReq("pi", "write", pathIn("/n")), allowSession, allowOnce},
		"dotdot":                {permReq("pi", "write", pathIn(sub+"/../sub/n")), allowSession, allowOnce},
		"glob dir":              {permReq("pi", "write", pathIn(j(glob, "n"))), allowSession, allowOnce},
		"lexical != resolved":   {permReq("pi", "write", pathIn(j(f.work, "lnk", "n"))), allowSession, allowOnce},
		"no path":               {permReq("pi", "write", map[string]any{}), allowSession, allowOnce},
		"allow_once unchanged":  {permReq("pi", "write", pathIn(j(sub, "n"))), allowOnce, allowOnce},
		"deny unchanged":        {permReq("pi", "write", pathIn(j(sub, "n"))), verdictDeny, verdictDeny},
		"mcp session downgrade": {permReq("pi", "mcp__s__t", map[string]any{}), allowSession, allowOnce},
	} {
		if v := p.Grant(tc.r, tc.applied); v != tc.want {
			t.Errorf("%s: Grant = %q, want %q", name, v, tc.want)
		}
	}
	if len(p.writeGrants) != 0 {
		t.Fatalf("refused grants recorded %v", p.writeGrants)
	}
	for _, target := range []string{j(sub, "y"), "/n", j(glob, "n"), j(f.outside, "n")} {
		wantOutcome(t, "after refusals "+target, p.Decide(permReq("pi", "write", pathIn(target))), "escalate", "not under a writable root")
	}
}

func TestGrantClaudeUnchanged(t *testing.T) {
	f := newDecideFixture(t, "claude")
	p := f.policy(t)
	for _, r := range []*event.Request{
		claudeReq("Write", filePath(filepath.Join(f.outside, "n"))),
		claudeReq("Read", filePath(filepath.Join(f.outside, "o.txt"))),
		bashReq("claude", "ls", "other"),
	} {
		for _, v := range []event.Verdict{allowSession, allowOnce} {
			if got := p.Grant(r, v); got != v {
				t.Errorf("%s Grant(%q) = %q, want unchanged", r.Tool, v, got)
			}
		}
	}
	if len(p.writeGrants) != 0 {
		t.Fatalf("claude grant recorded %v", p.writeGrants)
	}
}

func TestRecheckLinkSwap(t *testing.T) {
	f := newDecideFixture(t, "pi")
	p := f.policy(t)
	dst := filepath.Join(f.outside, "real")
	mkdir(t, dst)
	link := filepath.Join(f.work, "lnk")
	symlink(t, dst, link)
	r := permReq("pi", "write", pathIn(filepath.Join(link, "n")))
	wantOutcome(t, "before swap", p.Decide(r), "escalate", "not under a writable root")
	if err := p.Recheck(r, event.Decision{Verdict: allowOnce}); err != nil {
		t.Fatalf("Recheck before swap = %v", err)
	}

	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	symlink(t, filepath.Join(f.crew, "sup", "k"), link)
	for _, v := range []event.Verdict{allowOnce, allowSession} {
		if err := p.Recheck(r, event.Decision{Verdict: v}); err == nil || !strings.Contains(err.Error(), "protected target sup root") {
			t.Fatalf("Recheck(%s) after swap = %v, want protected", v, err)
		}
	}
	if err := p.Recheck(r, event.Decision{Verdict: verdictDeny, Reason: "no"}); err != nil {
		t.Fatalf("Recheck(deny) = %v, want nil", err)
	}

	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	symlink(t, filepath.Join(f.root, "gone", "x"), link)
	if err := p.Recheck(r, event.Decision{Verdict: allowOnce}); err == nil || !strings.Contains(err.Error(), "unresolvable") {
		t.Fatalf("Recheck with a dangling link = %v, want unresolvable", err)
	}

	plan := permReq("pi", "plan", map[string]any{})
	plan.Class = event.ClassPlan
	if err := p.Recheck(plan, event.Decision{Verdict: allowOnce}); err != nil {
		t.Fatalf("Recheck(plan approval) = %v, want nil", err)
	}
}

func TestRecheckGuardAndLexical(t *testing.T) {
	f := newDecideFixture(t, "pi")
	p := f.policy(t)
	if err := p.Recheck(bashReq("pi", "cat .pi/x", ""), event.Decision{Verdict: allowOnce}); err == nil {
		t.Fatal("Recheck passed a pi bash naming .pi/")
	}
	d := newDecideFixture(t, "pi").denyGuards(t).policy(t)
	if err := d.Recheck(permReq("pi", "read", pathIn("README.md")), event.Decision{Verdict: allowOnce}); err == nil ||
		!strings.Contains(err.Error(), "no secrets") {
		t.Fatalf("Recheck with a denying guard = %v", err)
	}
}

func TestUnregisteredEngineFailsClosed(t *testing.T) {
	if _, err := New(newDecideFixture(t, "gemini").c); err == nil {
		t.Fatal("New accepted an unregistered engine")
	}
	r := &event.Request{Engine: "gemini", Tool: "bash", Input: json.RawMessage(`{"command":"ls"}`)}
	if _, guarded, err := GuardEvents(r, nil, "/w"); !guarded || err == nil {
		t.Fatalf("GuardEvents(agy) guarded=%v err=%v, want guarded and an error", guarded, err)
	}
	for _, tool := range []string{"Write", "mcp__x__y"} {
		if k := toolKind(capability.Policy{}, tool); k != kindUnknown {
			t.Fatalf("toolKind(zero schema, %q) = %v, want kindUnknown", tool, k)
		}
	}
}

func TestEngineMismatchNotJudged(t *testing.T) {
	f := newDecideFixture(t, "claude")
	p := f.policy(t)
	r := permReq("pi", "read", pathIn(filepath.Join(f.work, "README.md")))
	if err := p.Recheck(r, event.Decision{Verdict: allowOnce}); err == nil || !strings.Contains(err.Error(), "engine mismatch") {
		t.Fatalf("Recheck(pi request on claude policy) = %v, want engine mismatch", err)
	}
	if got := p.Grant(r, allowSession); got != allowOnce {
		t.Fatalf("Grant(pi request on claude policy) = %s, want %s", got, allowOnce)
	}
}
