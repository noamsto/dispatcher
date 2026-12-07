// Package ownerprompt opens a command in a popup on the owner's attached tmux
// client, the channel only the owner's keystrokes answer. Every session runs
// as the owner's uid, so a hostile same-uid process could still inject keys:
// the popup narrows the channel, it does not seal it.
package ownerprompt

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/tmux"
)

// ErrNoClient means there is no tmux client to open a popup on.
var ErrNoClient = errors.New("no attached tmux client")

// startWindow is how long Start waits for tmux to reject the popup.
const startWindow = 500 * time.Millisecond

// holdScript runs its arguments, then keeps the popup open until Enter.
const holdScript = `"$@"; printf '\n[press Enter to close] '; read -r _`

// Prompt is a command to run in the popup, followed by a press-Enter hold.
type Prompt struct {
	Title, Dir string
	Argv       []string
}

// Options carries the tmux seams.
type Options struct {
	Tmux tmux.Client
	// Start runs `tmux args...`, returning its failure if it exits non-zero
	// within a short window, else nil without waiting for the popup to close.
	Start func(ctx context.Context, args ...string) error
}

// Open shows p on the owner's client and returns that client's name. It does
// not wait for the owner to answer.
func Open(ctx context.Context, o Options, p Prompt) (string, error) {
	client, err := ownerClient(ctx, o.Tmux)
	if err != nil {
		return "", err
	}
	// Explicit argv so the owner's default-shell never parses the command.
	args := []string{
		"display-popup", "-c", client, "-E", "-T", p.Title, "-d", p.Dir,
		"-w", "90%", "-h", "90%", "sh", "-c", holdScript, "sh",
	}
	if err := o.Start(ctx, append(args, p.Argv...)...); err != nil {
		return "", err
	}
	return client, nil
}

// ownerClient is the attached, non-control-mode client with the newest activity.
func ownerClient(ctx context.Context, c tmux.Client) (string, error) {
	out, err := c.Run(ctx, "list-clients", "-F",
		"#{client_name}\t#{client_activity}\t#{client_control_mode}")
	if err != nil {
		if tmux.NoServer(err) {
			return "", fmt.Errorf("%w (no tmux server)", ErrNoClient)
		}
		return "", fmt.Errorf("%w (list-clients: %v)", ErrNoClient, err)
	}
	var best string
	var bestAt int64 = -1
	for line := range strings.SplitSeq(out, "\n") {
		f := strings.Split(line, "\t")
		if len(f) != 3 || f[2] != "0" {
			continue
		}
		at, err := strconv.ParseInt(f[1], 10, 64)
		if err != nil {
			continue
		}
		if at > bestAt {
			best, bestAt = f[0], at
		}
	}
	if best == "" {
		return "", ErrNoClient
	}
	return best, nil
}

// StartDetached is the production Start: tmux in its own session, not bound to
// ctx, with stdio on /dev/null so a caller's pipe is not held open until the
// popup closes.
func StartDetached(_ context.Context, args ...string) error {
	_, err := startCmd("tmux", args...)
	return err
}

func startCmd(name string, args ...string) (*os.Process, error) {
	cmd := exec.Command(name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return cmd.Process, err
	case <-time.After(startWindow):
		return cmd.Process, nil
	}
}
