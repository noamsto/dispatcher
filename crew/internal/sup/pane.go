package sup

import (
	"context"
	"io"
	"os"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"
)

const (
	paneCtrlT       = 0x14
	paneNoticeEvery = 30 * time.Second
	paneNotice      = "pane input is not delivered: the worker blocks and the dispatcher handles the request; C-t takes over for steering\n"
)

// takeoverFn is the default C-t hook's take-over; tests swap it.
var takeoverFn = RunTakeover

// paneKeys consumes the bytes typed into the supervisor pane. Nothing typed
// reaches the engine; only C-t acts, and only by calling hook.
type paneKeys struct {
	hook   func()
	notice io.Writer
	now    func() time.Time

	busy atomic.Bool
	last time.Time
}

func (p *paneKeys) read(r io.Reader) {
	buf := make([]byte, 256)
	for {
		n, err := r.Read(buf)
		other := false
		for _, b := range buf[:n] {
			if b != paneCtrlT {
				other = true
				continue
			}
			if p.busy.CompareAndSwap(false, true) {
				go func() {
					defer p.busy.Store(false)
					p.hook()
				}()
			}
		}
		if other && (p.last.IsZero() || p.now().Sub(p.last) >= paneNoticeEvery) {
			p.last = p.now()
			say(p.notice, "%s", paneNotice)
		}
		if err != nil {
			return
		}
	}
}

// paneHook is the hook C-t runs: the CLI take-over, without waiting.
func paneHook(ctx context.Context, req RunRequest, stderr io.Writer, o RunOptions) func() {
	if o.OnTakeoverKey != nil {
		return o.OnTakeoverKey
	}
	return func() {
		takeoverFn(ctx, TakeoverRequest{Crew: req.Crew, Worker: req.Worker, NoWait: true},
			stderr, stderr, TakeoverOptions{Flock: o.Build.Flock})
	}
}

// startPaneKeys starts the key reader over o.Input, or over stdin when that is
// a terminal, and returns the func that restores the terminal.
func startPaneKeys(ctx context.Context, req RunRequest, stderr io.Writer, o RunOptions) func() {
	p := &paneKeys{hook: paneHook(ctx, req, stderr, o), notice: stderr, now: time.Now}
	if o.Input != nil {
		go p.read(o.Input)
		return func() {}
	}
	restore, err := paneRawMode(int(os.Stdin.Fd()))
	if err != nil {
		return func() {}
	}
	go p.read(os.Stdin)
	return restore
}

// paneRawMode turns off canonical mode and echo on fd, keeping ISIG so C-c
// still tears the supervisor down, and returns the func that restores it.
func paneRawMode(fd int) (func(), error) {
	saved, err := unix.IoctlGetTermios(fd, ioctlGetTermios)
	if err != nil {
		return nil, err
	}
	raw := *saved
	raw.Lflag &^= unix.ICANON | unix.ECHO
	raw.Cc[unix.VMIN] = 1
	raw.Cc[unix.VTIME] = 0
	if err := unix.IoctlSetTermios(fd, ioctlSetTermios, &raw); err != nil {
		return nil, err
	}
	return func() { _ = unix.IoctlSetTermios(fd, ioctlSetTermios, saved) }, nil
}
