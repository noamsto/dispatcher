// Package approver holds the human approval key: a verifier file with an
// Ed25519 public key derived from a passphrase, and the signatures over allow
// requests that only the passphrase holder can make.
package approver

import (
	"bytes"
	"crypto/ed25519"
	"crypto/pbkdf2"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

const (
	MinIterations = 600_000
	MinPassphrase = 16

	// maxIterations bounds the KDF cost a tampered verifier can impose on the CLI.
	maxIterations = 10_000_000
	saltSize      = 16
	maxFileSize   = 4 << 10

	tagMagic   = "crew-approver"
	tagVersion = "v1"
	tagKDF     = "pbkdf2-sha256"
)

var ErrWrongPassphrase = errors.New("wrong passphrase")

var b64 = base64.StdEncoding.Strict()

type Verifier struct {
	Iterations int
	Salt       []byte
	Key        ed25519.PublicKey
}

func (v Verifier) validate() error {
	if v.Iterations < 1 || v.Iterations > maxIterations {
		return fmt.Errorf("approver: iterations %d out of range 1..%d", v.Iterations, maxIterations)
	}
	if len(v.Salt) < saltSize {
		return fmt.Errorf("approver: salt is %d bytes, want at least %d", len(v.Salt), saltSize)
	}
	if len(v.Key) != ed25519.PublicKeySize {
		return fmt.Errorf("approver: public key is %d bytes, want %d", len(v.Key), ed25519.PublicKeySize)
	}
	return nil
}

func Format(v Verifier) string {
	return fmt.Sprintf("%s %s %s %d %s %s\n", tagMagic, tagVersion, tagKDF,
		v.Iterations, b64.EncodeToString(v.Salt), b64.EncodeToString(v.Key))
}

func Parse(line []byte) (Verifier, error) {
	line, _ = bytes.CutSuffix(line, []byte("\n"))
	s := string(line)
	if strings.ContainsAny(s, "\r\n\t") {
		return Verifier{}, errors.New("approver: verifier is not a single line")
	}
	f := strings.Split(s, " ")
	if len(f) != 6 {
		return Verifier{}, fmt.Errorf("approver: verifier has %d fields, want 6", len(f))
	}
	if f[0] != tagMagic || f[1] != tagVersion || f[2] != tagKDF {
		return Verifier{}, fmt.Errorf("approver: unknown verifier tags %q %q %q", f[0], f[1], f[2])
	}
	iter, err := strconv.Atoi(f[3])
	if err != nil || strconv.Itoa(iter) != f[3] {
		return Verifier{}, fmt.Errorf("approver: bad iterations %q", f[3])
	}
	salt, err := b64.DecodeString(f[4])
	if err != nil {
		return Verifier{}, fmt.Errorf("approver: bad salt: %w", err)
	}
	key, err := b64.DecodeString(f[5])
	if err != nil {
		return Verifier{}, fmt.Errorf("approver: bad public key: %w", err)
	}
	v := Verifier{Iterations: iter, Salt: salt, Key: key}
	if err := v.validate(); err != nil {
		return Verifier{}, err
	}
	return v, nil
}

// Path resolves the verifier from the user database's home for the current
// uid. The environment is never consulted: a worker can start a supervisor with
// an environment of its choosing, and must not pick the key it pins.
func Path(lookupID func(string) (*user.User, error)) (string, error) {
	uid := strconv.Itoa(os.Getuid())
	u, err := lookupID(uid)
	if err != nil {
		return "", fmt.Errorf("approver: look up uid %s: %w", uid, err)
	}
	if !filepath.IsAbs(u.HomeDir) {
		return "", fmt.Errorf("approver: uid %s has no absolute home dir (%q)", uid, u.HomeDir)
	}
	return filepath.Join(u.HomeDir, ".config", "crew", "approver"), nil
}

func Load(path string) (Verifier, error) {
	// O_NONBLOCK keeps a FIFO planted at the path from hanging the open; the
	// checks then run on the opened file, so it cannot be swapped after them.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return Verifier{}, fmt.Errorf("approver: %w", err)
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return Verifier{}, fmt.Errorf("approver: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return Verifier{}, fmt.Errorf("approver: %s is not a regular file", path)
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return Verifier{}, fmt.Errorf("approver: %s is writable by group or other", path)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return Verifier{}, fmt.Errorf("approver: %s: no owner information", path)
	}
	if uid := int(st.Uid); uid != os.Getuid() && uid != 0 {
		return Verifier{}, fmt.Errorf("approver: %s is owned by uid %d", path, uid)
	}
	if fi.Size() > maxFileSize {
		return Verifier{}, fmt.Errorf("approver: %s is larger than %d bytes", path, maxFileSize)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxFileSize+1))
	if err != nil {
		return Verifier{}, fmt.Errorf("approver: %w", err)
	}
	if len(data) > maxFileSize {
		return Verifier{}, fmt.Errorf("approver: %s is larger than %d bytes", path, maxFileSize)
	}
	v, err := Parse(data)
	if err != nil {
		return Verifier{}, fmt.Errorf("%w (in %s)", err, path)
	}
	return v, nil
}

func Fingerprint(key ed25519.PublicKey) string {
	sum := sha256.Sum256(key)
	return hex.EncodeToString(sum[:8])
}

func New(passphrase []byte, iterations int, rand io.Reader) (Verifier, ed25519.PrivateKey, error) {
	if len(passphrase) < MinPassphrase {
		return Verifier{}, nil, fmt.Errorf("approver: passphrase is shorter than %d bytes", MinPassphrase)
	}
	if iterations < MinIterations || iterations > maxIterations {
		return Verifier{}, nil, fmt.Errorf("approver: iterations %d out of range %d..%d", iterations, MinIterations, maxIterations)
	}
	salt := make([]byte, saltSize)
	if _, err := io.ReadFull(rand, salt); err != nil {
		return Verifier{}, nil, fmt.Errorf("approver: salt: %w", err)
	}
	priv, err := derive(passphrase, salt, iterations)
	if err != nil {
		return Verifier{}, nil, err
	}
	return Verifier{Iterations: iterations, Salt: salt, Key: priv.Public().(ed25519.PublicKey)}, priv, nil
}

// Derive refuses a verifier below MinIterations so a weakened file cannot make
// the passphrase cheap to brute-force from a captured signature.
func Derive(passphrase []byte, v Verifier) (ed25519.PrivateKey, error) {
	if err := v.validate(); err != nil {
		return nil, err
	}
	if v.Iterations < MinIterations {
		return nil, fmt.Errorf("approver: verifier iterations %d below minimum %d", v.Iterations, MinIterations)
	}
	priv, err := derive(passphrase, v.Salt, v.Iterations)
	if err != nil {
		return nil, err
	}
	if subtle.ConstantTimeCompare(priv.Public().(ed25519.PublicKey), v.Key) != 1 {
		return nil, ErrWrongPassphrase
	}
	return priv, nil
}

func derive(passphrase, salt []byte, iterations int) (ed25519.PrivateKey, error) {
	seed, err := pbkdf2.Key(sha256.New, string(passphrase), salt, iterations, ed25519.SeedSize)
	if err != nil {
		return nil, fmt.Errorf("approver: derive: %w", err)
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

func Message(req, digest, verdict string) []byte {
	return []byte("crew-sup-allow\x00v1\x00" + req + "\x00" + digest + "\x00" + verdict)
}

func Verify(key ed25519.PublicKey, req, digest, verdict, sigB64 string) bool {
	if len(key) != ed25519.PublicKeySize {
		return false
	}
	sig, err := b64.DecodeString(sigB64)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return false
	}
	return ed25519.Verify(key, Message(req, digest, verdict), sig)
}

func Write(path string, v Verifier, force bool) error {
	if err := v.validate(); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("approver: %w", err)
	}
	di, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("approver: %w", err)
	}
	if di.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("approver: %s is writable by group or other", dir)
	}
	if _, err := os.Lstat(path); err == nil {
		if !force {
			return fmt.Errorf("approver: %s exists", path)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("approver: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".approver-*")
	if err != nil {
		return fmt.Errorf("approver: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.WriteString(Format(v)); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("approver: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("approver: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("approver: %w", err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("approver: %w", err)
	}
	return nil
}
