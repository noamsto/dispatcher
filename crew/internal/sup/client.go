package sup

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/noamsto/dispatcher/crew/internal/bus"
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

// socketOf reads sup.json under dir and returns its socket path only when the
// socket is ours and closed to group and others, inside a dir that is too.
func socketOf(dir string) (string, error) {
	sj, err := ReadSupJSON(dir)
	if errors.Is(err, os.ErrNotExist) {
		return "", errors.New("no supervisor running")
	}
	if err != nil {
		return "", err
	}
	if err := checkDir(filepath.Dir(sj.Socket)); err != nil {
		return "", err
	}
	fi, err := os.Lstat(sj.Socket)
	if err != nil {
		return "", err
	}
	if fi.Mode().Type() != os.ModeSocket {
		return "", fmt.Errorf("%s: not a socket", sj.Socket)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != currentUID() {
		return "", fmt.Errorf("%s: not owned by uid %d", sj.Socket, currentUID())
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("%s: mode %v is open to group or others", sj.Socket, fi.Mode().Perm())
	}
	return sj.Socket, nil
}

// Call writes req as one line to the socket at sock and reads the one-line
// reply. A refusal is a Reply with OK false, not an error.
func Call(ctx context.Context, sock string, req Request) (Reply, error) {
	var rep Reply
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", sock)
	if err != nil {
		return rep, err
	}
	defer func() { _ = conn.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	req.V = ProtocolV
	b, err := json.Marshal(req)
	if err != nil {
		return rep, err
	}
	if _, err := conn.Write(append(b, '\n')); err != nil {
		return rep, err
	}
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		if ctx.Err() != nil {
			return rep, ctx.Err()
		}
		return rep, fmt.Errorf("supervisor closed without a reply: %w", err)
	}
	if err := json.Unmarshal(line, &rep); err != nil {
		return rep, fmt.Errorf("bad reply: %w", err)
	}
	if rep.V != ProtocolV {
		return Reply{}, fmt.Errorf("supervisor speaks protocol v%d, want v%d", rep.V, ProtocolV)
	}
	return rep, nil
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
