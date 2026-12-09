package acp

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// readTool is the policy tool name of a contained fs/read_text_file.
const readTool = "fs/read_text_file"

// fsRead is a contained fs/read_text_file awaiting its verdict.
type fsRead struct {
	path        string // resolved: absolute, clean, no symlinks
	line, limit int    // 1-based first line and line count; 0: unset
	info        os.FileInfo
}

// contain resolves path and refuses it unless it names a regular file
// inside root, which must itself be resolved.
func contain(root, path string) (*fsRead, error) {
	if !filepath.IsAbs(path) {
		return nil, errors.New("path is not absolute")
	}
	resolved, err := filepath.EvalSymlinks(filepath.Clean(path))
	if err != nil {
		return nil, errors.New("path does not resolve")
	}
	rel, err := filepath.Rel(root, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return nil, errors.New("path is outside the worktree")
	}
	fi, err := os.Lstat(resolved)
	if err != nil || !fi.Mode().IsRegular() {
		return nil, errors.New("path is not a regular file")
	}
	return &fsRead{path: resolved, info: fi}, nil
}

// read returns the requested lines. The file must still be the one contain
// checked, so a swap after the check is refused rather than followed.
// O_NONBLOCK keeps a FIFO swapped in from blocking the open.
func (r *fsRead) read(limit int) (string, error) {
	f, err := os.OpenFile(r.path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", errors.New("cannot open the file")
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || !os.SameFile(fi, r.info) {
		return "", errors.New("the file changed after it was checked")
	}
	b, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil {
		return "", errors.New("cannot read the file")
	}
	if len(b) > limit {
		return "", fmt.Errorf("file is over %d bytes", limit)
	}
	lines := strings.SplitAfter(string(b), "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	from := min(max(r.line-1, 0), len(lines))
	to := len(lines)
	if r.limit > 0 {
		to = min(from+r.limit, to)
	}
	return strings.Join(lines[from:to], ""), nil
}
