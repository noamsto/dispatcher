// Package gc is `crew gc`: it archives ended layout-2 crews and, only when the
// owner has set a retention window, prunes old archives and machine-log segments.
package gc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/proc"
	"github.com/noamsto/dispatcher/crew/internal/tmux"
)

// Settings are the dispatcher settings' crewGc: GraceDays is how long a crew
// must have been ended before it is archived, PruneDays the retention window
// after which archives and machine-log segments are deleted (0 = never).
type Settings struct{ GraceDays, PruneDays int }

// Request is one `crew gc` invocation.
type Request struct{ DryRun bool }

// Options are Run's seams.
type Options struct {
	State    string // state root (bus.StateRoot)
	Now      func() time.Time
	Proc     proc.Table
	Tmux     tmux.Client
	Settings func(context.Context) (Settings, error)
	// Sweep folds one repo's rows of a crew into ratings; checkout from the repo's common dir is the caller's job.
	Sweep  func(ctx context.Context, repo string, rows []bus.Event) error
	SlugOf func(common string) string
	Getenv func(string) string // for the test fence; os.Getenv in production
}

// pass is one Run's state: failed is the error flag behind exit 1.
type pass struct {
	ctx            context.Context
	req            Request
	o              Options
	settings       Settings
	stdout, stderr io.Writer
	failed         bool
}

// Run is one gc pass. A pass-wide failure (guard, settings, tmux, lock) exits 1
// before anything changes; a per-crew failure sets exit 1 and moves on. The
// sweeps run before gc.lock.d is taken, so `crew index add`'s short wait is
// never starved by minutes of gh reconcile; every move, delete and index
// rewrite runs under the lock after a liveness re-check.
func Run(ctx context.Context, req Request, stdout, stderr io.Writer, o Options) int {
	if o.State == "" {
		_, _ = fmt.Fprintln(stderr, "crew gc: neither XDG_STATE_HOME nor HOME is set")
		return 1
	}
	if testing.Testing() {
		if err := fence(o.State, o.Getenv("CREW_GC_TEST_ROOT")); err != nil {
			_, _ = fmt.Fprintf(stderr, "crew gc: %v\n", err)
			return 1
		}
	}
	settings, err := o.Settings(ctx)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "crew gc: settings: %v\n", err)
		return 1
	}
	windows, err := listWindows(ctx, o.Tmux)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "crew gc: tmux: %v\n", err)
		return 1
	}
	p := &pass{ctx: ctx, req: req, o: o, settings: settings, stdout: stdout, stderr: stderr}
	cands := p.sweep(p.scan(windows))
	if _, err := os.Stat(o.State); errors.Is(err, fs.ErrNotExist) {
		return p.code()
	}
	release, err := bus.AcquireGCLock(o.State)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "crew gc: %v\n", err)
		return 1
	}
	defer release()
	moved := p.archive(cands)
	p.finishArchives(moved)
	if settings.PruneDays > 0 {
		p.prune()
	}
	if !req.DryRun {
		if err := bus.IndexRebuildLocked(o.State, o.SlugOf); err != nil {
			p.errorf("index rebuild: %v", err)
		}
	}
	return p.code()
}

func (p *pass) code() int {
	if p.failed {
		return 1
	}
	return 0
}

func (p *pass) errorf(format string, a ...any) {
	p.notef(format, a...)
	p.failed = true
}

func (p *pass) notef(format string, a ...any) {
	_, _ = fmt.Fprintf(p.stderr, "crew gc: "+format+"\n", a...)
}

func (p *pass) out(format string, a ...any) {
	_, _ = fmt.Fprintf(p.stdout, format+"\n", a...)
}

func (p *pass) kept(id, reason string) { p.out("kept %s: %s", id, reason) }

// fence refuses a state root outside root, the test binary's CREW_GC_TEST_ROOT,
// so no gc test can move or delete real crew state.
func fence(state, root string) error {
	resolved := resolveExisting(state)
	refuse := fmt.Errorf("refusing: state root %s resolves outside the test root", resolved)
	if root == "" {
		return refuse
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return refuse
	}
	rel, err := filepath.Rel(realRoot, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return refuse
	}
	return nil
}

// resolveExisting is path with its deepest existing ancestor resolved through
// symlinks and the rest re-appended.
func resolveExisting(path string) string {
	path, _ = filepath.Abs(path)
	rest := ""
	for {
		if real, err := filepath.EvalSymlinks(path); err == nil {
			return filepath.Join(real, rest)
		}
		parent := filepath.Dir(path)
		if parent == path {
			return filepath.Join(path, rest)
		}
		rest = filepath.Join(filepath.Base(path), rest)
		path = parent
	}
}

// listWindows is the @crew_id of every tmux window on this host; no server
// means no windows.
func listWindows(ctx context.Context, c tmux.Client) (map[string]bool, error) {
	out, err := c.Run(ctx, "list-windows", "-a", "-F", "#{@crew_id}")
	if tmux.NoServer(err) {
		return map[string]bool{}, nil
	}
	if err != nil {
		return nil, err
	}
	set := map[string]bool{}
	for _, id := range strings.Split(out, "\n") {
		if id != "" {
			set[id] = true
		}
	}
	return set, nil
}
