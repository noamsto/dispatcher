// Package peer places a control-socket peer in the process tree: its uid,
// identity, controlling terminal, and whether it descends from the engine
// child. Every condition it cannot establish fails closed.
package peer

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"strconv"

	"github.com/noamsto/dispatcher/crew/internal/proc"
)

// chainBound is the ancestry walk's depth limit.
const chainBound = 64

// ErrUID is a peer running under another uid; it is refused for every verb.
var ErrUID = errors.New("uid")

// Placement is one peer as Place saw it. Descendant: the chain contains the
// supervisor's pid (the supervisor itself excepted), or the peer's process
// group is the child's. Err: any
// condition that left the peer unplaceable.
type Placement struct {
	UID, PID   int
	Start      string
	Comm, Args string
	TTY        bool
	Descendant bool
	Err        error
}

// Source reads a peer's kernel-side facts. OS is the real one per build tag.
type Source interface {
	Creds(c *net.UnixConn) (pid, uid int, pin Pin, err error) // pin nil when the OS has none
	PGID(pid int) (int, error)
	HasTTY(pid int) (bool, error)
	RequiresPin() bool // false where the OS has no pin, so a nil pin is expected
}

// Pin holds the peer process itself, so a recycled pid cannot stand in for it.
type Pin interface {
	Alive() bool
	Close() error
}

// OS is the real Source.
type OS struct{}

var _ Source = OS{}

// Place reads c's peer and walks its ancestry. Pin checks apply only to a
// decisionVerb, and a missing pin only where the Source requires one; a pin,
// when the Source returns one, is closed before Place returns.
func Place(t proc.Table, src Source, c *net.UnixConn, self, childPGID int, decisionVerb bool) Placement {
	pid, uid, pin, err := src.Creds(c)
	if pin != nil {
		defer func() { _ = pin.Close() }()
	}
	p := Placement{UID: uid, PID: pid}
	if err != nil {
		// An unread uid is refused like another uid: for every verb.
		p.Err = fmt.Errorf("credentials: %w: %w", ErrUID, err)
		return p
	}
	if uid != os.Getuid() {
		p.Err = ErrUID
		return p
	}
	start, ok := t.Start(pid)
	if !ok {
		p.Err = errors.New("start unreadable")
		return p
	}
	p.Start = start
	p.Comm, _ = t.Comm(pid)
	p.Args = t.Args(pid)
	tty, err := src.HasTTY(pid)
	p.TTY = tty && err == nil

	chain, err := proc.Chain(t, pid, chainBound)
	if err != nil {
		p.Err = err
		return p
	}
	// The supervisor calling itself (take-over hand-back in its own pane) heads
	// its own chain; SO_PEERCRED keeps a child from claiming that pid.
	p.Descendant = pid != self && slices.Contains(chain, self)
	if childPGID > 0 {
		pgid, err := src.PGID(pid)
		if err != nil {
			p.Err = fmt.Errorf("pgid: %w", err)
			return p
		}
		p.Descendant = p.Descendant || pgid == childPGID
	}
	if after, ok := t.Start(pid); !ok || after != start {
		p.Err = errors.New("start changed")
		return p
	}
	if !decisionVerb {
		return p
	}
	switch {
	case pin == nil && src.RequiresPin():
		p.Err = errors.New("no pidfd")
	case pin != nil && !pin.Alive():
		p.Err = errors.New("peer exited")
	}
	return p
}

// ttyNr is the tty_nr field of a /proc/<pid>/stat line. comm may hold spaces
// and ')', so fields count from the last ')': state ppid pgrp session tty_nr.
func ttyNr(stat []byte) (int, error) {
	i := bytes.LastIndexByte(stat, ')')
	if i < 0 {
		return 0, errors.New("stat: no ')'")
	}
	fields := bytes.Fields(stat[i+1:])
	if len(fields) < 5 {
		return 0, fmt.Errorf("stat: %d fields after comm, want 5", len(fields))
	}
	return strconv.Atoi(string(fields[4]))
}
