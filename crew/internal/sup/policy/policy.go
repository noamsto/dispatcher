// Package policy is the headless tool-permission policy a crew supervisor
// consults for every engine request. It is distinct from crew/internal/policy,
// which holds the owner's standing policies.
package policy

import (
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/sup/capability"
	"github.com/noamsto/dispatcher/crew/internal/sup/event"
)

// DefaultHookTimeout bounds a guard child when Guards.Timeout is zero.
const DefaultHookTimeout = 10 * time.Second

// Outcome is a policy's answer to a request. When Escalate is false, Verdict
// is allow_once, allow_session or deny; when true, a human answers via respond.
type Outcome struct {
	Verdict  event.Verdict
	Escalate bool
	Reason   string
}

// Guards are the build-time guard scripts run for guarded requests.
type Guards struct {
	SecretRead string        // "" denies every guarded request
	TmuxServer string        // "" denies bash requests
	PublicLeak string        // "" denies bash requests
	Bash       string        // shell that runs the guard scripts
	Env        []string      // full env for the guard child; CREW_WORKER_ID is overridden to WorkerID and CREW_SUP to 1
	Timeout    time.Duration // 0 means DefaultHookTimeout
}

// Context is everything the policy needs, supplied by the caller; the package
// never reads the process environment.
type Context struct {
	Engine  string // a capability registry name
	Work    string // absolute; New resolves it and keeps both spellings
	Branch  string
	CrewDir string // bus.Crew.Dir: the crew's own dir, holding its sup dirs
	// RepoCrewDir is bus.Crew.RepoDir, the repo's <common>/crew that dispatch
	// keeps artifacts and grants in; in neither layout is it CrewDir.
	RepoCrewDir string
	SocketDir   string
	StateRoot   string // the crew state root; PolicyRoot and CrewsRoot derive from it
	Home        string
	GrantRoots  []string
	RORoots     []string // absolute existing dirs, immutable
	// TmpDir is the worker's private temporary dir dispatch made and exported
	// as its TMPDIR, "" for none; a writable root only while it is a real dir
	// the user owns with no group or other access.
	TmpDir   string
	WorkerID string
	Guards   Guards
	Git      string   // "" means "git"
	Environ  []string // env for git subprocesses
	// LaunchMode is the permission mode the child was launched in (claude's
	// --permission-mode); a claude plan exit is allowed only from "auto".
	LaunchMode string
	// Scope is the push scope dispatch read from its locked-only repos record;
	// only that record is trusted, since every git config is worker-writable.
	Scope Scope

	ApproverFile string // the human's approver verifier; "" protects nothing
}

// Scope is the repo and push URL a worker may push to, and its PR base. Slug
// and PushURL are both empty for a repo with no record.
type Scope struct{ Slug, PushURL, Base string }

// Policy decides engine requests against a Context.
type Policy struct {
	c      Context
	schema capability.Policy

	work    string // Work with symlinks resolved
	lexWork string // Work as supplied, cleaned

	artifactsDir string
	grantsFile   string
	supRoot      string
	policyRoot   string
	crewsRoot    string

	mu          sync.Mutex
	recent      []string        // the last tool result texts, oldest first
	writeGrants map[string]bool // GrantsWriteDirs session write grants: resolved dirs
}

// New validates c and derives the policy's roots.
func New(c Context) (*Policy, error) {
	eng, ok := capability.Lookup(c.Engine)
	if !ok {
		return nil, fmt.Errorf("crew sup policy: unknown engine %q", c.Engine)
	}
	if c.Branch == "" {
		return nil, errors.New("crew sup policy: empty branch")
	}
	if (c.Scope.Slug == "") != (c.Scope.PushURL == "") {
		return nil, errors.New("crew sup policy: a push scope needs both slug and push URL")
	}
	abs := []struct{ name, path string }{
		{"work", c.Work}, {"crew dir", c.CrewDir}, {"repo crew dir", c.RepoCrewDir}, {"state root", c.StateRoot},
		{"home", c.Home}, {"socket dir", c.SocketDir},
	}
	for _, a := range abs {
		if !filepath.IsAbs(a.path) {
			return nil, fmt.Errorf("crew sup policy: %s %q is not absolute", a.name, a.path)
		}
	}
	for _, r := range c.RORoots {
		if !filepath.IsAbs(r) {
			return nil, fmt.Errorf("crew sup policy: read-only root %q is not absolute", r)
		}
	}
	if c.TmpDir != "" && !filepath.IsAbs(c.TmpDir) {
		return nil, fmt.Errorf("crew sup policy: tmp dir %q is not absolute", c.TmpDir)
	}
	work, err := filepath.EvalSymlinks(c.Work)
	if err != nil {
		return nil, fmt.Errorf("crew sup policy: work %q: %w", c.Work, err)
	}
	p := &Policy{
		c:            c,
		schema:       eng.Policy,
		work:         work,
		lexWork:      filepath.Clean(c.Work),
		artifactsDir: filepath.Join(c.RepoCrewDir, "artifacts", c.Branch),
		grantsFile:   filepath.Join(c.RepoCrewDir, "grants", c.Branch),
		supRoot:      filepath.Join(c.CrewDir, "sup"),
		policyRoot:   filepath.Join(c.StateRoot, "policy"),
		crewsRoot:    filepath.Join(c.StateRoot, "crews"),
	}
	if err := p.workBroad(); err != nil {
		return nil, err
	}
	if err := p.workProtected(); err != nil {
		return nil, err
	}
	return p, nil
}

// workBroad refuses a Work that is the filesystem root, Home, or contains Home.
func (p *Policy) workBroad() error {
	homes := []string{filepath.Clean(p.c.Home)}
	if h, err := filepath.EvalSymlinks(p.c.Home); err == nil {
		homes = append(homes, h)
	}
	for _, w := range []string{p.work, p.lexWork} {
		if w == string(filepath.Separator) {
			return errors.New("crew sup policy: work is the filesystem root")
		}
		for _, h := range homes {
			if contains(w, h) {
				return fmt.Errorf("crew sup policy: work %q is or contains home", w)
			}
		}
	}
	return nil
}

// contains reports whether dir equals or is an ancestor of path.
func contains(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	if err != nil {
		return false
	}
	return filepath.IsLocal(rel)
}

// workProtected refuses a Work at or under a protected root.
// Unlike a write target, Work gets no artifacts carve-out: it is refused
// anywhere under either crew dir.
func (p *Policy) workProtected() error {
	crew := p.crewDirs()
	for _, w := range []string{p.work, p.lexWork} {
		if rule, ok := p.protectedWrite(w); ok {
			return fmt.Errorf("crew sup policy: work %q is under a protected root (%s)", w, rule)
		}
		if underAnyFold(w, crew) {
			return fmt.Errorf("crew sup policy: work %q is under the crew dir", w)
		}
	}
	return nil
}
