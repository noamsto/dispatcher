// Package gh is the one seam to the gh binary.
package gh

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"slices"
	"strings"
)

// Client runs `gh args…`. Both methods return the output with trailing
// newlines stripped, kept on failure as `$(… || true)` keeps it, and the exit
// status as an error. A gh that is not installed returns an error wrapping
// exec.ErrNotFound (see Missing), except a `pr view|list` routed through
// forged, which reports it as forged's exit status; Missing and Installed
// still work because `--version` always goes to gh.
type Client interface {
	// Run drops stderr from the result; a failure carries it in a *RunError.
	Run(ctx context.Context, args ...string) (string, error)
	// Combined returns stdout alone when `pr view|list` goes through forged and
	// succeeds; on failure, stderr then stdout. Any other call merges stderr
	// into the result, as `gh … 2>&1`.
	Combined(ctx context.Context, args ...string) (string, error)
}

// Exec runs the gh on PATH. Run and Combined serve `pr view` and `pr list`
// from forged's shared cache when forged is installed.
type Exec struct {
	// LookPath finds a binary; nil is exec.LookPath.
	LookPath func(string) (string, error)
}

type cachedKey struct{}

// Cached marks ctx as tolerating a read served from forged's cache. Every
// other forged-routed read is forced fresh, so an unmarked caller is safe.
func Cached(ctx context.Context) context.Context {
	return context.WithValue(ctx, cachedKey{}, true)
}

// IsCached reports whether ctx was marked by Cached.
func IsCached(ctx context.Context) bool { return ctx.Value(cachedKey{}) != nil }

func (e Exec) Run(ctx context.Context, args ...string) (string, error) {
	if name, fargs, ok := e.forged(ctx, args); ok {
		return run(ctx, name, fargs, false)
	}
	return run(ctx, "gh", args, false)
}

// Combined keeps forged's own error line out of parsed output: on success only
// stdout is returned, on failure stderr then stdout with the raw exit error.
func (e Exec) Combined(ctx context.Context, args ...string) (string, error) {
	name, fargs, ok := e.forged(ctx, args)
	if !ok {
		return run(ctx, "gh", args, true)
	}
	cmd := exec.CommandContext(ctx, name, fargs...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if err == nil {
		return strings.TrimRight(stdout.String(), "\n"), nil
	}
	return strings.TrimRight(stderr.String()+stdout.String(), "\n"), err
}

// forged is the forged command line for args when it serves them.
func (e Exec) forged(ctx context.Context, args []string) (string, []string, bool) {
	if !prRead(args) {
		return "", nil, false
	}
	if _, err := e.lookPath("forged"); err != nil {
		return "", nil, false
	}
	return "forged", append([]string{"pr"}, forgedArgs(ctx, args[1:])...), true
}

func (e Exec) lookPath(name string) (string, error) {
	if e.LookPath != nil {
		return e.LookPath(name)
	}
	return exec.LookPath(name)
}

func prRead(args []string) bool {
	return len(args) >= 2 && args[0] == "pr" && (args[1] == "view" || args[1] == "list")
}

// forgedArgs is the `pr` subcommand's arguments, with `--max-age 0` ahead of
// any `--` separator unless ctx is Cached.
func forgedArgs(ctx context.Context, args []string) []string {
	if IsCached(ctx) {
		return args
	}
	at := slices.Index(args, "--")
	if at < 0 {
		at = len(args)
	}
	out := slices.Clone(args[:at])
	out = append(out, "--max-age", "0")
	return append(out, args[at:]...)
}

func run(ctx context.Context, name string, args []string, merge bool) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var buf, errBuf bytes.Buffer
	cmd.Stdout = &buf
	if merge {
		cmd.Stderr = &buf
	} else {
		cmd.Stderr = &errBuf
	}
	err := cmd.Run()
	out := strings.TrimRight(buf.String(), "\n")
	if err != nil && !merge {
		err = &RunError{Err: err, Stderr: errBuf.String()}
	}
	return out, err
}

// Missing reports that err is gh not being installed.
func Missing(err error) bool { return errors.Is(err, exec.ErrNotFound) }

// Installed is `command -v gh`: a no-op call that starts gh.
func Installed(ctx context.Context, c Client) bool {
	_, err := c.Run(ctx, "--version")
	return !Missing(err)
}

// ForgedInstalled is `command -v forged`: reads through the gh seam are then
// served from forged's cache instead of hitting GitHub.
func ForgedInstalled() bool {
	_, err := exec.LookPath("forged")
	return err == nil
}
