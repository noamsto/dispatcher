package sup

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/bus"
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

// Call sends req to the socket at sock; see supctl.Call.
func Call(ctx context.Context, sock string, req Request) (Reply, error) {
	return supctl.Call(ctx, sock, req)
}

// TTYOpener opens the human's terminal; the allow flow reads its confirmation there.
type TTYOpener func() (io.ReadWriteCloser, error)

func openDevTTY() (io.ReadWriteCloser, error) { return os.OpenFile("/dev/tty", os.O_RDWR, 0) }

// errNoConfirm is the local refusal when no human typed yes.
var errNoConfirm = errors.New("no human confirmation")

// confirmAllow shows the held request, checks the caller's digest against it,
// has a human confirm on the terminal, then sends req with Confirmed set.
func confirmAllow(ctx context.Context, sock string, req Request, tty TTYOpener) (Reply, error) {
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
	t, err := tty()
	if err != nil {
		return Reply{}, fmt.Errorf("%w: no terminal: %v", errNoConfirm, err)
	}
	defer func() { _ = t.Close() }()
	var warn string
	if n := shown.Show.Redacted; n > 0 {
		warn = fmt.Sprintf("warning: %d secret-shaped span(s) are redacted below; the redacted text may hide part of what will run"+
			" — inspect the request yourself before typing yes\n", n)
	}
	if _, err := fmt.Fprintf(t, "%s %s (%s)\n%sinput: %s\ndigest: %s\ntype yes to %s: ",
		shown.Show.Class, shown.Show.Tool, req.Req, warn, shown.Show.Input, shown.Show.Digest, req.Verdict); err != nil {
		return Reply{}, fmt.Errorf("%w: %v", errNoConfirm, err)
	}
	line, err := bufio.NewReader(t).ReadString('\n')
	if strings.TrimSpace(line) != "yes" {
		if err != nil {
			return Reply{}, fmt.Errorf("%w: %v", errNoConfirm, err)
		}
		return Reply{}, errNoConfirm
	}
	req.Confirmed = true
	return Call(ctx, sock, req)
}
