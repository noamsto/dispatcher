package hosts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/lock"
)

const (
	exitFailure = 1
	exitUsage   = 2
	usage       = "usage: crew hosts [--json] | crew hosts --refresh [--json] [--quiet] | crew hosts --probe [--repo <abs-path>]...\n"
	lockPoll    = 100 * time.Millisecond
)

// Request is the parsed `crew hosts` command line.
type Request struct {
	JSON, Refresh, Quiet, Probe bool
	Repos                       []string
}

// Options injects the environment and what the refresh and probe touch.
type Options struct {
	Getenv  func(string) string
	Refresh RefreshOptions
	Probe   ProbeOptions
}

func say(w io.Writer, format string, args ...any) { _, _ = fmt.Fprintf(w, format, args...) }

// Run is `crew hosts`: the probe, a refresh, or a read of the cached map.
func Run(ctx context.Context, req Request, stdout, stderr io.Writer, o Options) int {
	if req.Probe && (req.Refresh || req.JSON || req.Quiet) || len(req.Repos) > 0 && !req.Probe {
		say(stderr, "%s", usage)
		return exitUsage
	}
	if req.Probe {
		b, _ := json.Marshal(RunProbe(ctx, o.Probe, req.Repos))
		say(stdout, "%s\n", b)
		return 0
	}

	path := Path(o.Getenv)
	if _, err := os.Stat(path); req.Refresh || err != nil {
		if rc := refreshCache(ctx, path, o, stderr); rc != 0 {
			return rc
		}
	}
	if req.Quiet {
		return 0
	}
	return printMap(path, req.JSON, stdout, stderr, o.Refresh.withDefaults().Now())
}

// refreshCache refreshes the cache under the lock. A refresh that cannot take
// the lock in time is skipped with a note and is not a failure.
func refreshCache(ctx context.Context, path string, o Options, stderr io.Writer) int {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		say(stderr, "crew hosts: %v\n", err)
		return exitFailure
	}
	ro := o.Refresh.withDefaults()
	lockDir := filepath.Join(dir, "host-map.lock")
	if !acquire(ctx, lockDir, ro.Timeout) {
		say(stderr, "crew hosts: another refresh holds the lock; skipped\n")
		return 0
	}
	defer lock.Release(lockDir)

	var prev *Map
	switch m, err := Read(path); {
	case err == nil:
		prev = &m
	case !errors.Is(err, os.ErrNotExist):
		say(stderr, "crew hosts: ignoring unreadable cache: %v\n", err)
	}
	next, err := Refresh(ctx, ro, prev)
	if err != nil {
		say(stderr, "crew hosts: %v\n", err)
		return exitFailure
	}
	if err := Write(path, next); err != nil {
		say(stderr, "crew hosts: %v\n", err)
		return exitFailure
	}
	if changes := Diff(prev, &next); len(changes) > 0 {
		if err := Post(bus.StateRoot(o.Getenv), ro.Now().UnixMilli(), Summary(changes)); err != nil {
			say(stderr, "crew hosts: posting the change msg: %v\n", err)
		}
	}
	return 0
}

func acquire(ctx context.Context, dir string, wait time.Duration) bool {
	owner := strconv.Itoa(os.Getpid())
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	for !lock.Acquire(dir, owner) {
		select {
		case <-time.After(lockPoll):
		case <-deadline.C:
			return false
		case <-ctx.Done():
			return false
		}
	}
	return true
}

func printMap(path string, asJSON bool, stdout, stderr io.Writer, now time.Time) int {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		say(stderr, "crew hosts: no host map yet\n")
		return 0
	}
	if err != nil {
		say(stderr, "crew hosts: %v\n", err)
		return exitFailure
	}
	if asJSON {
		_, _ = stdout.Write(data)
		return 0
	}
	var m Map
	if err := json.Unmarshal(data, &m); err != nil {
		say(stderr, "crew hosts: %s: %v\n", path, err)
		return exitFailure
	}
	_, _ = io.WriteString(stdout, render(m, now))
	return 0
}
