package sup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/sup/event"
	"github.com/noamsto/dispatcher/crew/internal/sup/transcript"
)

// Journal file names inside a supervisor dir.
const (
	JournalFile     = "journal.jsonl"
	JournalPrevFile = "journal.1.jsonl"
)

// DefaultJournalCap is the size past which the journal rotates.
const DefaultJournalCap = 8 << 20

// Journal appends one scrubbed JSON row per line to journal.jsonl. A failed
// rotation or reopen never ends it: the next row reopens the file.
type Journal struct {
	worker string
	s      *transcript.Scrubber
	cap    int64
	path   string
	prev   string

	// Seams for failure tests.
	rename   func(oldpath, newpath string) error
	openFile func(name string, flag int, perm os.FileMode) (*os.File, error)

	mu      sync.Mutex
	f       *os.File // nil after a failed rotation until a row reopens it
	closed  bool
	size    int64
	last    time.Time
	session string
	dropped int64
	err     error // the first failure
}

// OpenJournal opens dir/journal.jsonl for append. capBytes <= 0 selects DefaultJournalCap.
func OpenJournal(dir, worker string, s *transcript.Scrubber, capBytes int64) (*Journal, error) {
	if capBytes <= 0 {
		capBytes = DefaultJournalCap
	}
	j := &Journal{
		worker: worker, s: s, cap: capBytes,
		path:   filepath.Join(dir, JournalFile),
		prev:   filepath.Join(dir, JournalPrevFile),
		rename: os.Rename, openFile: os.OpenFile,
	}
	fi, err := j.open()
	if err != nil {
		return nil, err
	}
	j.last = fi.ModTime()
	return j, nil
}

func (j *Journal) open() (os.FileInfo, error) {
	f, err := j.openFile(j.path, os.O_WRONLY|os.O_CREATE|os.O_APPEND|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, fmt.Errorf("journal: %w", err)
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("journal: %w", err)
	}
	j.f, j.size = f, fi.Size()
	return fi, nil
}

// Row writes one row. The row is built as JSON and scrubbed as a whole; base
// keys win over same-named fields. Nothing is written when scrubbing fails.
// A row that is not written counts in Dropped.
func (j *Journal) Row(kind, session, req string, fields map[string]any) error {
	m := make(map[string]any, len(fields)+5)
	for k, v := range fields {
		m[k] = v
	}
	now := time.Now().UTC()
	m["t"] = now.Format(time.RFC3339Nano)
	m["kind"] = kind
	m["worker"] = j.worker
	m["session"] = session
	if req != "" {
		m["req"] = req
	}

	line, err := j.line(m)

	j.mu.Lock()
	defer j.mu.Unlock()
	if session != "" {
		j.session = session
	}
	if err != nil {
		return j.drop(err)
	}
	if j.closed {
		return j.drop(fmt.Errorf("journal: %w", os.ErrClosed))
	}
	if j.f == nil {
		if _, err := j.open(); err != nil {
			return j.drop(err)
		}
	}
	if j.size > 0 && j.size+int64(len(line)) > j.cap {
		if err := j.rotate(); err != nil {
			j.fail(err)
			if j.f == nil {
				return j.drop(err)
			}
		}
	}
	n, err := j.f.Write(line)
	j.size += int64(n)
	if err != nil {
		return j.drop(fmt.Errorf("journal: %w", err))
	}
	j.last = now
	return nil
}

func (j *Journal) line(m map[string]any) ([]byte, error) {
	raw, err := json.Marshal(m)
	if err != nil {
		return nil, fmt.Errorf("journal: %w", err)
	}
	scrubbed, err := j.s.Scrub(raw)
	if err != nil {
		return nil, fmt.Errorf("journal: %w", err)
	}
	return append(bytes.Clone(scrubbed), '\n'), nil
}

// rotate replaces journal.1.jsonl with the current journal and starts a new
// one. It always tries to leave j.f open on j.path, rotated or not.
func (j *Journal) rotate() error {
	err := j.f.Close()
	j.f = nil
	if err == nil {
		err = j.rename(j.path, j.prev)
	}
	if err != nil {
		err = fmt.Errorf("journal: %w", err)
	}
	if _, oerr := j.open(); oerr != nil {
		return errors.Join(err, oerr)
	}
	return err
}

// fail keeps the first error; callers hold j.mu.
func (j *Journal) fail(err error) {
	if j.err == nil {
		j.err = err
	}
}

// drop counts an unwritten row and returns err; callers hold j.mu.
func (j *Journal) drop(err error) error {
	j.dropped++
	j.fail(err)
	return err
}

// Dropped is how many rows were not written.
func (j *Journal) Dropped() int64 {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.dropped
}

// Err is the first write, rotation or scrub failure, nil when there was none.
func (j *Journal) Err() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.err
}

// Frames journals what an engine adapter logs, except the raw protocol
// directions "in" and "out", as child_log rows: stderr lines and adapter notes.
// session is called per row and must not block on the engine's locks.
func (j *Journal) Frames(session func() string) event.FrameLog {
	return frameLog{j: j, session: session}
}

type frameLog struct {
	j       *Journal
	session func() string
}

func (l frameLog) Log(dir string, frame json.RawMessage) {
	if dir == "in" || dir == "out" {
		return
	}
	fields := map[string]any{"dir": dir}
	var s string
	switch {
	case json.Unmarshal(frame, &s) == nil:
		fields["text"] = clip(s)
	case len(frame) <= clipBytes && json.Valid(frame):
		fields["frame"] = frame
	default:
		fields["text"] = clip(string(frame))
	}
	_ = l.j.Row("child_log", l.session(), "", fields)
}

// Heartbeat writes a heartbeat row every interval until ctx is done.
func (j *Journal) Heartbeat(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			j.mu.Lock()
			session := j.session
			j.mu.Unlock()
			_ = j.Row("heartbeat", session, "", nil)
		}
	}
}

// NewestAge is the time since the last row was written.
func (j *Journal) NewestAge() time.Duration {
	j.mu.Lock()
	defer j.mu.Unlock()
	return time.Since(j.last)
}

func (j *Journal) Close() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.closed = true
	if j.f == nil {
		return nil
	}
	err := j.f.Close()
	j.f = nil
	return err
}
