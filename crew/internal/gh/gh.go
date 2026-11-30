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
	// Combined merges stderr into the result, as `gh … 2>&1`.
	Combined(ctx context.Context, args ...string) (string, error)
}

// Exec runs the gh on PATH. Run serves `pr view` and `pr list` from forged's
// shared cache when forged is installed.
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
	name := "gh"
	if prRead(args) {
		if _, err := e.lookPath("forged"); err == nil {
			name = "forged"
			args = append([]string{"pr"}, forgedArgs(ctx, args[1:])...)
		}
	}
	return run(ctx, name, args, false)
}

// Combined never routes through forged: forged may print its own error ahead
// of gh's, and callers parse this output.
func (Exec) Combined(ctx context.Context, args ...string) (string, error) {
	return run(ctx, "gh", args, true)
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
