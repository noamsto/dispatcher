package sup

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"

	"github.com/noamsto/dispatcher/crew/internal/identity"
)

// ProtocolV is the control-socket protocol major, also recorded in sup.json.
const ProtocolV = 1

// Files inside a supervisor dir.
const (
	SessionFile = "session.json"
	SupFile     = "sup.json"
)

// maxSocketPath keeps sun_path under the smallest platform limit (104 on darwin).
const maxSocketPath = 100

// currentUID is the uid every owner check compares against; tests replace it.
var currentUID = os.Getuid

var (
	workerID = regexp.MustCompile(`^worker:([^\s:#]+)(?:#s[0-9]+)?$`)
	roleID   = regexp.MustCompile(`^role:[^\s:#]+:[^\s:#]+$`)
)

// SupRecord is the supervisor half of session.json.
type SupRecord struct {
	PID   int    `json:"pid"`
	Host  string `json:"host"`
	Start string `json:"start"`
	Ended bool   `json:"ended,omitempty"`
}

// Session is session.json: advisory, never read back by the supervisor.
type Session struct {
	Engine          string    `json:"engine"`
	Worker          string    `json:"worker"`
	LaunchSessionID string    `json:"launch_session_id"`
	SessionID       string    `json:"session_id"`
	Work            string    `json:"work"`
	Bin             string    `json:"bin"`
	Model           string    `json:"model,omitempty"`
	Effort          string    `json:"effort,omitempty"`
	Argv            []string  `json:"argv"`
	GatePath        string    `json:"gate_path,omitempty"`
	GateHash        string    `json:"gate_hash,omitempty"`
	Sup             SupRecord `json:"sup"`
}

// SupJSON is sup.json, the only socket pointer clients read.
type SupJSON struct {
	V      int    `json:"v"`
	PID    int    `json:"pid"`
	Start  string `json:"start"`
	Socket string `json:"socket"`
}

// WorkerKey maps a worker id to its supervisor dir name: `#s<n>` dropped, bytes
// outside [A-Za-z0-9._-] mapped to _, then "." and the cksum of the session-free
// id so ids that sanitize alike stay apart.
func WorkerKey(id string) (string, error) {
	if m := workerID.FindStringSubmatch(id); m != nil {
		id = "worker:" + m[1]
	} else if !roleID.MatchString(id) {
		return "", fmt.Errorf("worker id %q: want worker:<branch>[#s<n>] or role:<branch>:<role>", id)
	}
	var b strings.Builder
	for i := 0; i < len(id); i++ {
		c := id[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '_', c == '-':
			b.WriteByte(c)
		default:
			b.WriteByte('_')
		}
	}
	return b.String() + "." + strconv.FormatUint(uint64(identity.CKsum([]byte(id))), 10), nil
}

// SupDir is the supervisor dir of key under crewDir.
func SupDir(crewDir, key string) string {
	return filepath.Join(crewDir, "sup", key)
}

// PrepareDir creates dir and its parent 0700, or accepts an existing one only
// when checkDir does: the socket pointer, locks and session.json inside steer
// what clients and a later resume launch.
func PrepareDir(dir string) error {
	parent := filepath.Dir(dir)
	if err := os.MkdirAll(filepath.Dir(parent), 0o700); err != nil {
		return err
	}
	if err := prepare(parent); err != nil {
		return err
	}
	return prepare(dir)
}

func prepare(dir string) error {
	err := checkDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		if err := os.Mkdir(dir, 0o700); err != nil {
			return err
		}
		return checkDir(dir)
	}
	return err
}

// checkDir accepts dir only when it is a real directory (not a symlink) owned
// by this user and closed to group and others. It never creates anything.
func checkDir(dir string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s: not a directory (or a symlink)", dir)
	}
	if err := ownedByMe(dir, fi); err != nil {
		return err
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%s: mode %v is open to group or others; want 0700", dir, fi.Mode().Perm())
	}
	return nil
}

func ownedByMe(name string, fi os.FileInfo) error {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != currentUID() {
		return fmt.Errorf("%s: not owned by uid %d", name, currentUID())
	}
	return nil
}

// SocketDir returns the directory holding control sockets, creating and
// checking the 0700 crew/ and crew/sup/ dirs of the chosen root.
func SocketDir() (string, error) {
	root, err := socketRoot()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(root, "crew", "sup")
	if err := prepare(filepath.Dir(dir)); err != nil {
		return "", err
	}
	if err := prepare(dir); err != nil {
		return "", err
	}
	return dir, nil
}

// SocketPath returns the control-socket path for key under crewDir, creating
// and checking the 0700 crew/ and crew/sup/ dirs of the chosen root.
func SocketPath(crewDir, key string) (string, error) {
	dir, err := SocketDir()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(crewDir + "\x00" + key))
	path := filepath.Join(dir, hex.EncodeToString(sum[:])[:16]+".sock")
	if len(path) > maxSocketPath {
		return "", fmt.Errorf("socket path %s is %d bytes; limit %d", path, len(path), maxSocketPath)
	}
	return path, nil
}

// socketRoot is XDG_RUNTIME_DIR when it is a 0700 directory of ours, else the
// cache dir.
func socketRoot() (string, error) {
	if rt := os.Getenv("XDG_RUNTIME_DIR"); filepath.IsAbs(rt) {
		if fi, err := os.Stat(rt); err == nil && fi.IsDir() && ownedByMe(rt, fi) == nil && fi.Mode().Perm() == 0o700 {
			return rt, nil
		}
	}
	cache := os.Getenv("XDG_CACHE_HOME")
	if !filepath.IsAbs(cache) {
		home := os.Getenv("HOME")
		if !filepath.IsAbs(home) {
			return "", errors.New("no usable XDG_RUNTIME_DIR, XDG_CACHE_HOME or HOME for the supervisor socket")
		}
		cache = filepath.Join(home, ".cache")
	}
	if err := os.MkdirAll(cache, 0o700); err != nil {
		return "", err
	}
	return cache, nil
}

// WriteSession writes session.json atomically; a fresh temp file renamed into
// place never follows a planted symlink.
func WriteSession(dir string, s Session) error {
	return writeJSON(dir, SessionFile, s)
}

// WriteSupJSON writes sup.json atomically, stamping the protocol major.
func WriteSupJSON(dir string, s SupJSON) error {
	s.V = ProtocolV
	return writeJSON(dir, SupFile, s)
}

func writeJSON(dir, name string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, name+".*")
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	err = errors.Join(err, f.Chmod(0o600), f.Close())
	if err == nil {
		err = os.Rename(f.Name(), filepath.Join(dir, name))
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}

// ReadSupJSON reads sup.json only when it is a regular file (not a symlink)
// owned by this user, closed to group and others, with a matching major.
func ReadSupJSON(dir string) (SupJSON, error) {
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
	if err := ownedByMe(path, fi); err != nil {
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
