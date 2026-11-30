// Package supctl is the leaf client of a supervisor's control socket: the wire
// types, sup.json, the owner checks that guard both, and Call.
package supctl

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
	"syscall"
)

// ProtocolV is the control-socket protocol major, also recorded in sup.json.
const ProtocolV = 1

// SupFile is the socket pointer inside a supervisor dir.
const SupFile = "sup.json"

// SupJSON is sup.json, the only socket pointer clients read.
type SupJSON struct {
	V      int    `json:"v"`
	PID    int    `json:"pid"`
	Start  string `json:"start"`
	Socket string `json:"socket"`
}

// CheckDir accepts dir only when it is a real directory (not a symlink) owned
// by uid and closed to group and others. It never creates anything.
func CheckDir(dir string, uid int) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s: not a directory (or a symlink)", dir)
	}
	if err := OwnedBy(dir, fi, uid); err != nil {
		return err
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%s: mode %v is open to group or others; want 0700", dir, fi.Mode().Perm())
	}
	return nil
}

// OwnedBy reports an error unless fi is owned by uid.
func OwnedBy(name string, fi os.FileInfo, uid int) error {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != uid {
		return fmt.Errorf("%s: not owned by uid %d", name, uid)
	}
	return nil
}

// ReadSupJSON reads sup.json only when it is a regular file (not a symlink)
// owned by uid, closed to group and others, with a matching major.
func ReadSupJSON(dir string, uid int) (SupJSON, error) {
	var s SupJSON
	path := filepath.Join(dir, SupFile)
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return s, err
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return s, err
	}
	if !fi.Mode().IsRegular() {
		return s, fmt.Errorf("%s: not a regular file", path)
	}
	if err := OwnedBy(path, fi, uid); err != nil {
		return s, err
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return s, fmt.Errorf("%s: mode %v is open to group or others; want 0600", path, fi.Mode().Perm())
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return s, fmt.Errorf("%s: %w", path, err)
	}
	if s.V != ProtocolV {
		return s, fmt.Errorf("%s: protocol v%d, want v%d", path, s.V, ProtocolV)
	}
	return s, nil
}

// SocketOf reads sup.json under dir and returns its socket path only when the
// socket is owned by uid and closed to group and others, inside a dir that is too.
func SocketOf(dir string, uid int) (string, error) {
	sj, err := ReadSupJSON(dir, uid)
	if errors.Is(err, os.ErrNotExist) {
		return "", errors.New("no supervisor running")
	}
	if err != nil {
		return "", err
	}
	if err := CheckDir(filepath.Dir(sj.Socket), uid); err != nil {
		return "", err
	}
	fi, err := os.Lstat(sj.Socket)
	if err != nil {
		return "", err
	}
	if fi.Mode().Type() != os.ModeSocket {
		return "", fmt.Errorf("%s: not a socket", sj.Socket)
	}
	if err := OwnedBy(sj.Socket, fi, uid); err != nil {
		return "", err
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
