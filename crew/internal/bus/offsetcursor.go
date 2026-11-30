package bus

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
)

// OffsetCursor is a position in a log: the byte offset just past a complete
// line, and the epoch of the log incarnation it was taken in.
type OffsetCursor struct {
	Gen string `json:"gen"`
	Off int64  `json:"off"`
}

// ReadOffsetCursor reads the cursor file at path; a missing or unparsable one
// is not ok.
func ReadOffsetCursor(path string) (OffsetCursor, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return OffsetCursor{}, false
	}
	var c OffsetCursor
	if json.Unmarshal(data, &c) != nil || c.Off < 0 {
		return OffsetCursor{}, false
	}
	return c, true
}

// WriteOffsetCursor renames one temp file beside path over it, so a reader never
// sees a half-written cursor and a failed write leaves the old one in place.
func WriteOffsetCursor(dir, path string, c OffsetCursor) error {
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".offset-cursor.")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(append(data, '\n'))
	cerr := tmp.Close()
	err = errors.Join(werr, cerr)
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
	}
	return err
}

// Resume is where to read the log at log from for cursor c. reset is true, and
// from 0, when the log is a different incarnation (both epochs known and
// unequal) or is shorter than the cursor. An unknown epoch on either side is
// never a change, so the first row landing in an empty log is not a reset. A
// missing log keeps the cursor.
func Resume(log string, c OffsetCursor) (from int64, reset bool, err error) {
	f, err := os.Open(log)
	if errors.Is(err, fs.ErrNotExist) {
		return c.Off, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	defer func() { _ = f.Close() }()
	gen, err := Epoch(f)
	if err != nil {
		return 0, false, err
	}
	st, err := f.Stat()
	if err != nil {
		return 0, false, err
	}
	if (c.Gen != "" && gen != "" && c.Gen != gen) || st.Size() < c.Off {
		return 0, true, nil
	}
	return c.Off, false, nil
}

// Position is the log's current epoch and the end of its last complete line;
// a missing or empty log is the zero cursor.
func Position(log string) (OffsetCursor, error) {
	f, err := os.Open(log)
	if errors.Is(err, fs.ErrNotExist) {
		return OffsetCursor{}, nil
	}
	if err != nil {
		return OffsetCursor{}, err
	}
	defer func() { _ = f.Close() }()
	gen, err := Epoch(f)
	if err != nil {
		return OffsetCursor{}, err
	}
	off, err := lastLineEnd(f)
	if err != nil {
		return OffsetCursor{}, err
	}
	return OffsetCursor{Gen: gen, Off: off}, nil
}

// lastLineEnd is the offset just past the last newline in f, found by reading
// backwards in LineMax chunks so a poll costs the torn tail, not the log.
func lastLineEnd(f *os.File) (int64, error) {
	st, err := f.Stat()
	if err != nil {
		return 0, err
	}
	buf := make([]byte, LineMax)
	for end := st.Size(); end > 0; {
		start := max(end-int64(len(buf)), 0)
		chunk := buf[:end-start]
		if _, err := f.ReadAt(chunk, start); err != nil {
			return 0, err
		}
		if i := bytes.LastIndexByte(chunk, '\n'); i >= 0 {
			return start + int64(i) + 1, nil
		}
		end = start
	}
	return 0, nil
}
