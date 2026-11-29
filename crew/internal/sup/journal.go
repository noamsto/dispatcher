package sup

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/sup/transcript"
)

// Journal file names inside a supervisor dir.
const (
	JournalFile     = "journal.jsonl"
	JournalPrevFile = "journal.1.jsonl"
)

// DefaultJournalCap is the size past which the journal rotates.
const DefaultJournalCap = 8 << 20

// Journal appends one scrubbed JSON row per line to journal.jsonl.
type Journal struct {
	worker string
	s      *transcript.Scrubber
	cap    int64
	path   string
	prev   string

	mu      sync.Mutex
	f       *os.File
	size    int64
	last    time.Time
	session string
}

// OpenJournal opens dir/journal.jsonl for append. capBytes <= 0 selects DefaultJournalCap.
func OpenJournal(dir, worker string, s *transcript.Scrubber, capBytes int64) (*Journal, error) {
	if capBytes <= 0 {
		capBytes = DefaultJournalCap
	}
	j := &Journal{
		worker: worker, s: s, cap: capBytes,
		path: filepath.Join(dir, JournalFile),
		prev: filepath.Join(dir, JournalPrevFile),
	}
	if err := j.open(); err != nil {
		return nil, err
	}
	fi, err := j.f.Stat()
	if err != nil {
		_ = j.f.Close()
		return nil, err
	}
	j.size = fi.Size()
	j.last = fi.ModTime()
	return j, nil
}

func (j *Journal) open() error {
	f, err := os.OpenFile(j.path, os.O_WRONLY|os.O_CREATE|os.O_APPEND|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return fmt.Errorf("journal: %w", err)
	}
	j.f = f
	return nil
}

// Row writes one row. The row is built as JSON and scrubbed as a whole; base
// keys win over same-named fields. Nothing is written when scrubbing fails.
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
	raw, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("journal: %w", err)
	}
	scrubbed, err := j.s.Scrub(raw)
	if err != nil {
		return fmt.Errorf("journal: %w", err)
	}
	line := append(bytes.Clone(scrubbed), '\n')

	j.mu.Lock()
	defer j.mu.Unlock()
	if session != "" {
		j.session = session
	}
	if j.size > 0 && j.size+int64(len(line)) > j.cap {
		if err := j.rotate(); err != nil {
			return err
		}
	}
	n, err := j.f.Write(line)
	j.size += int64(n)
	if err != nil {
		return fmt.Errorf("journal: %w", err)
	}
	j.last = now
	return nil
}

// rotate replaces journal.1.jsonl with the current journal and starts a new one.
func (j *Journal) rotate() error {
	if err := j.f.Close(); err != nil {
		return fmt.Errorf("journal: %w", err)
	}
	if err := os.Rename(j.path, j.prev); err != nil {
		return fmt.Errorf("journal: %w", err)
	}
	j.size = 0
	return j.open()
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
	return j.f.Close()
}
