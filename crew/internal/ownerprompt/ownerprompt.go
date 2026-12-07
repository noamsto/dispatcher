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

// holdScript runs its arguments, then keeps the popup open until Enter. The
// popup grabs focus while the owner may be mid-typing, so it first drops
// typed-ahead input and waits for an empty line before running anything.
const holdScript = `sleep 1; if [ -t 0 ]; then s=$(stty -g); stty -icanon min 0 time 0; cat >/dev/null; stty "$s"; fi; ` +
	`printf 'press Enter to start '; while :; do read -r l || exit 1; [ -z "$l" ] && break; done; ` +
	`"$@"; printf '\n[press Enter to close] '; read -r _`

// Prompt is a command to run in the popup, followed by a press-Enter hold.
type Prompt struct {
	Title, Dir string
	Argv       []string
}

// Options carries the tmux seams.
type Options struct {
	Tmux tmux.Client
	// Start runs `tmux args...` and returns nil once it is still running after
	// a short window, without waiting for the popup to close. tmux blocks
	// while it shows a popup, so any exit within the window, even 0, is an
	// error: the popup was refused or never shown.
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
	// -T and -d are tmux formats, where #(...) runs a command in the server.
	esc := func(s string) string { return strings.ReplaceAll(s, "#", "##") }
	args := []string{
		"display-popup", "-c", client, "-E", "-T", esc(p.Title), "-d", esc(p.Dir),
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
		if err == nil {
			err = errors.New("tmux returned before the popup closed: none was shown (the client may already have a popup open)")
		}
		return cmd.Process, err
	case <-time.After(startWindow):
		return cmd.Process, nil
	}
}
