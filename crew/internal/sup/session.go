package sup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/noamsto/dispatcher/crew/internal/proc"
	"github.com/noamsto/dispatcher/crew/internal/sup/capability"
	"github.com/noamsto/dispatcher/crew/internal/sup/lock"
	"github.com/noamsto/dispatcher/crew/internal/supctl"
)

// maxSessionFile caps the session.json read; the worker's child can write it.
const maxSessionFile = 1 << 20

var (
	durableModel  = regexp.MustCompile(`^[A-Za-z0-9][][A-Za-z0-9._/@:=,-]*$`)
	durableEffort = regexp.MustCompile(`^(low|medium|high|xhigh|max|ultra)$`)
	durableGate   = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Durable is the part of session.json a caller may trust to be shaped: every
// field is empty unless it passed its shape check.
type Durable struct {
	Engine    string `json:"engine,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	Model     string `json:"model,omitempty"`
	Effort    string `json:"effort,omitempty"`
	GateHash  string `json:"gate_hash,omitempty"`
}

// ReadDurable reads dir's session.json only when it is a regular file (not a
// symlink) owned by us and closed to group and others, and keeps the fields
// that pass their shape. A missing file yields no fields.
func ReadDurable(dir string) (Durable, error) {
	path := filepath.Join(dir, SessionFile)
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, os.ErrNotExist) {
		return Durable{}, nil
	}
	if err != nil {
		return Durable{}, err
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return Durable{}, err
	}
	if !fi.Mode().IsRegular() {
		return Durable{}, fmt.Errorf("%s: not a regular file", path)
	}
	if err := supctl.OwnedBy(path, fi, currentUID()); err != nil {
		return Durable{}, err
	}
	if fi.Mode().Perm() != 0o600 {
		return Durable{}, fmt.Errorf("%s: mode %v; want 0600", path, fi.Mode().Perm())
	}
	b, err := io.ReadAll(io.LimitReader(f, maxSessionFile+1))
	if err != nil {
		return Durable{}, err
	}
	if len(b) > maxSessionFile {
		return Durable{}, fmt.Errorf("%s: larger than %d bytes", path, maxSessionFile)
	}
	var s Session
	if err := json.Unmarshal(b, &s); err != nil {
		return Durable{}, fmt.Errorf("%s: %w", path, err)
	}
	var d Durable
	keep := func(dst *string, v string, re *regexp.Regexp) {
		if re.MatchString(v) {
			*dst = v
		}
	}
	if caps, ok := capability.Lookup(s.Engine); ok {
		d.Engine = s.Engine
		if durableSessionID(caps, s.SessionID) {
			d.SessionID = s.SessionID
		}
	}
	keep(&d.Model, s.Model, durableModel)
	keep(&d.Effort, s.Effort, durableEffort)
	keep(&d.GateHash, s.GateHash, durableGate)
	return d, nil
}

// durableSessionID reports whether id is a session id of caps' shape.
// Pre-minted ids are lowercase only: the remote migrate checker and the shell
// scripts reject uppercase.
func durableSessionID(caps capability.Engine, id string) bool {
	if !caps.ValidSessionID(id) {
		return false
	}
	switch caps.SessionIDSource {
	case capability.PreMinted:
		return id == strings.ToLower(id)
	case capability.ServerMinted:
	}
	return true
}

// SessionRequest is `crew sup session`.
type SessionRequest struct {
	Crew   string
	Worker string
	Probe  bool
	Ensure bool
}

// SessionOptions are the seams of RunSession; zero values select the real ones.
type SessionOptions struct {
	Getwd func() (string, error)
	Proc  proc.Table
}

type sessionReport struct {
	Dir   string `json:"dir"`
	State string `json:"state"`
	Durable
}

// RunSession prints the worker's supervisor state and the shaped durable
// fields of its session.json as one JSON object. With Probe it also checks
// that neither lock is held; Ensure creates the dir and lock files first.
func RunSession(ctx context.Context, req SessionRequest, stdout, stderr io.Writer, o SessionOptions) int {
	if o.Getwd == nil {
		o.Getwd = os.Getwd
	}
	if o.Proc == nil {
		o.Proc = proc.OS{}
	}
	fail := func(format string, a ...any) int {
		say(stderr, "crew: sup session: "+format+"\n", a...)
		return exitRefused
	}
	if req.Ensure && !req.Probe {
		say(stderr, "crew: sup session: --ensure needs --probe\n")
		return exitUsage
	}
	cwd, err := o.Getwd()
	if err != nil {
		return fail("%v", err)
	}
	dir, err := Locate(ctx, cwd, req.Crew, req.Worker)
	if err != nil {
		return fail("%v", err)
	}
	if req.Ensure {
		if err := PrepareDir(dir); err != nil {
			return fail("%v", err)
		}
	}
	rep := sessionReport{Dir: dir, State: "none"}
	if _, err := os.Lstat(dir); err == nil {
		if err := checkDir(dir); err != nil {
			return fail("%v", err)
		}
		if rep.Durable, err = ReadDurable(dir); err != nil {
			say(stderr, "crew: sup session: ignoring session.json: %v\n", err)
			rep.Durable = Durable{}
		}
		rep.State = supervisorState(ctx, dir, o.Proc)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fail("%v", err)
	}
	if req.Probe && rep.State != "none" {
		if code := probeLocks(dir, req.Ensure, stderr); code != exitOK {
			return code
		}
	}
	b, err := json.Marshal(rep)
	if err != nil {
		return fail("%v", err)
	}
	say(stdout, "%s\n", b)
	return exitOK
}

// supervisorState is "free" without a live supervisor, else its own state;
// one that does not answer counts as running.
func supervisorState(ctx context.Context, dir string, t proc.Table) string {
	if _, live := supctl.LiveWorker(dir, t); !live {
		return "free"
	}
	r, err := supctl.Status(ctx, dir)
	if err != nil || !r.OK {
		return "running"
	}
	switch r.State {
	case "paused", "takeover", "stopping":
		return r.State
	}
	return "running"
}

// probeLocks takes and drops sup.lock then session.lock without blocking. A
// lock file that does not exist counts as free and is only created by ensure.
func probeLocks(dir string, ensure bool, stderr io.Writer) int {
	for _, name := range []string{SupLockFile, SessionLockFile} {
		path := filepath.Join(dir, name)
		if !ensure {
			if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
				continue
			}
		}
		l, err := lock.Acquire(path)
		switch {
		case errors.Is(err, lock.ErrHeld) && name == SupLockFile:
			if sj, err := ReadSupJSON(dir); err == nil && sj.PID > 0 {
				say(stderr, "crew: sup session: supervisor running (pid %d)\n", sj.PID)
			} else {
				say(stderr, "crew: sup session: supervisor running\n")
			}
			return exitBusy
		case errors.Is(err, lock.ErrHeld):
			say(stderr, "crew: sup session: session busy\n")
			return exitBusy
		case err != nil:
			say(stderr, "crew: sup session: %v\n", err)
			return exitRefused
		}
		_ = l.Release()
	}
	return exitOK
}
