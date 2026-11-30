package bus

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"syscall"
)

// LogEpoch is the epoch of the log at path; a missing log's is "".
func LogEpoch(path string) (string, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	return Epoch(f)
}

// Epoch names one incarnation of a log: its inode and first line, so a
// truncate-and-rewrite and a rename-replace each give a new epoch while appends
// keep it. A log without a complete first line has an unknown epoch, "", so the
// first row landing never reads as a reset. It reads with ReadAt, leaving f's
// offset alone.
func Epoch(f *os.File) (string, error) {
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	buf := make([]byte, LineMax+1) // a line of LineMax bytes ends its newline at the next byte
	n, err := f.ReadAt(buf, 0)
	if err != nil && err != io.EOF {
		return "", err
	}
	first, _, ok := bytes.Cut(buf[:n], []byte("\n"))
	if !ok {
		return "", nil
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "%d\n%s", st.Sys().(*syscall.Stat_t).Ino, first))
	return hex.EncodeToString(sum[:16]), nil
}
