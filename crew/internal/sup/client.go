package sup

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/sup/approver"
	"github.com/noamsto/dispatcher/crew/internal/supctl"
)

// Locate returns the supervisor dir of worker, resolving the crew from
// crewFlag, the checkout's task doc and CREW_ID like the other crew commands.
func Locate(ctx context.Context, cwd, crewFlag, worker string) (string, error) {
	key, err := WorkerKey(worker)
	if err != nil {
		return "", err
	}
	id, err := bus.ResolveCrewID(ctx, cwd, bus.Lookup{Flag: crewFlag, EnvFirst: true})
	if err != nil {
		return "", err
	}
	paths, err := bus.Locate(ctx, cwd)
	if err != nil {
		return "", err
	}
	c, err := paths.Crew(id)
	if err != nil {
		return "", err
	}
	return SupDir(c.Dir, key), nil
}

func socketOf(dir string) (string, error) { return supctl.SocketOf(dir, currentUID()) }

func Call(ctx context.Context, sock string, req Request) (Reply, error) {
	return supctl.Call(ctx, sock, req)
}

// TTYOpener opens the human's terminal; the allow flow reads its confirmation there.
type TTYOpener func() (io.ReadWriteCloser, error)

func openDevTTY() (io.ReadWriteCloser, error) { return os.OpenFile("/dev/tty", os.O_RDWR, 0) }

// errNoConfirm is the local refusal when the human's approval could not be obtained.
var errNoConfirm = errors.New("no human confirmation")

// confirmAllow shows the held request, checks the caller's digest against it
// and the supervisor's pinned approver key against the local verifier, then
// derives the key from a passphrase read on the terminal and sends req signed.
// Every local refusal returns before anything is sent.
func confirmAllow(ctx context.Context, sock string, req Request, tty TTYOpener, approverPath func() (string, error)) (Reply, error) {
	shown, err := Call(ctx, sock, Request{Verb: "show", Req: req.Req})
	if err != nil {
		return shown, err
	}
	if !shown.OK {
		return shown, nil
	}
	if shown.Show == nil {
		return Reply{}, errors.New("supervisor sent no request to show")
	}
	if req.Digest != shown.Show.Digest {
		return Reply{}, fmt.Errorf("digest mismatch: request %s shows %s", req.Req, shown.Show.Digest)
	}
	path, err := approverPath()
	if err != nil {
		return Reply{}, fmt.Errorf("%w: %v", errNoConfirm, err)
	}
	v, err := approver.Load(path)
	if err != nil {
		return Reply{}, fmt.Errorf("%w: no approver key at %s (%v): run crew sup approver init on this host", errNoConfirm, path, err)
	}
	if shown.Show.Approver == "" {
		return Reply{}, fmt.Errorf("%w: this supervisor started without an approver key; take over the worker to approve in its TUI", errNoConfirm)
	}
	if fp := approver.Fingerprint(v.Key); shown.Show.Approver != fp {
		return Reply{}, fmt.Errorf("%w: approver key mismatch: supervisor pinned %s, %s holds %s", errNoConfirm, shown.Show.Approver, path, fp)
	}
	t, err := tty()
	if err != nil {
		return Reply{}, fmt.Errorf("%w: no terminal: %v", errNoConfirm, err)
	}
	defer func() { _ = t.Close() }()
	var warn string
	if n := shown.Show.Redacted; n > 0 {
		warn = fmt.Sprintf("warning: %d secret-shaped span(s) are redacted below; the redacted text may hide part of what will run"+
			" — inspect the request yourself before typing the passphrase\n", n)
	}
	if _, err := fmt.Fprintf(t, "%s %s (%s)\n%sinput: %s\ndigest: %s\npassphrase to %s: ",
		shown.Show.Class, shown.Show.Tool, req.Req, warn, shown.Show.Input, shown.Show.Digest, req.Verdict); err != nil {
		return Reply{}, fmt.Errorf("%w: %v", errNoConfirm, err)
	}
	pass, err := readHidden(t)
	if pass == "" {
		if err != nil {
			return Reply{}, fmt.Errorf("%w: %v", errNoConfirm, err)
		}
		return Reply{}, errNoConfirm
	}
	priv, err := approver.Derive([]byte(pass), v)
	if errors.Is(err, approver.ErrWrongPassphrase) {
		return Reply{}, fmt.Errorf("%w: wrong passphrase", errNoConfirm)
	}
	if err != nil {
		return Reply{}, err
	}
	req.Approval = base64.StdEncoding.EncodeToString(ed25519.Sign(priv, approver.Message(req.Req, req.Digest, req.Verdict)))
	return Call(ctx, sock, req)
}
