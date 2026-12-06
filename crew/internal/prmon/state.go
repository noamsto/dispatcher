package prmon

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/bus"
)

const (
	stateVersion  = 1
	maxStateBytes = 1 << 20
	maxStatePRs   = 2000
)

// State is the persisted monitor state: how far the bus was read and the
// dedupe record of every PR seen.
type State struct {
	V      int              `json:"v"`
	Cursor bus.OffsetCursor `json:"cursor"`
	PRs    map[ID]*Record   `json:"prs"`
}

func emptyState() State { return State{V: stateVersion, PRs: map[ID]*Record{}} }

// Load reads the state file at path. A missing file is empty state; an
// unreadable, oversized, wrong-version or over-full one is empty state and an
// error, so the caller can report it and start fresh.
func Load(path string) (State, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return emptyState(), nil
	}
	if err != nil {
		return emptyState(), err
	}
	if len(data) > maxStateBytes {
		return emptyState(), fmt.Errorf("%s: larger than %d bytes", path, maxStateBytes)
	}
	var s State
	if err := json.Unmarshal(data, &s); err != nil {
		return emptyState(), fmt.Errorf("%s: %w", path, err)
	}
	if s.V != stateVersion {
		return emptyState(), fmt.Errorf("%s: unsupported version %d", path, s.V)
	}
	if len(s.PRs) > maxStatePRs {
		return emptyState(), fmt.Errorf("%s: more than %d entries", path, maxStatePRs)
	}
	if s.PRs == nil {
		s.PRs = map[ID]*Record{}
	}
	return s, nil
}

// Save writes s to path through a temp file renamed over it, so a reader never
// sees a half-written file. It drops the oldest terminal records first until
// the file would pass Load, and fails without writing when open records alone
// are too many.
func Save(path string, s State) error {
	s.V = stateVersion
	s.PRs = trimTerminal(s.PRs)
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if len(s.PRs) > maxStatePRs || len(data) > maxStateBytes {
		return fmt.Errorf("%s: state exceeds its bounds with no terminal record left to drop", path)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".prmon.")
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

// trimTerminal is prs, or a copy without the oldest terminal records when it
// has too many entries or bytes. Oldest is the smallest PR number: numbers
// only grow within a repo, and ties break by ID.
func trimTerminal(prs map[ID]*Record) map[ID]*Record {
	total := len(`{"v":1,"cursor":{"gen":"","off":0},"prs":{}}`) + 64
	sizes := make(map[ID]int, len(prs))
	for id, r := range prs {
		b, err := json.Marshal(r)
		if err != nil {
			continue
		}
		sizes[id] = len(b) + len(id) + 4
		total += sizes[id]
	}
	if len(prs) <= maxStatePRs && total <= maxStateBytes {
		return prs
	}
	var terminal []ID
	for id, r := range prs {
		if r != nil && r.Terminal {
			terminal = append(terminal, id)
		}
	}
	slices.SortFunc(terminal, func(a, b ID) int {
		if c := prNumber(a) - prNumber(b); c != 0 {
			return c
		}
		return strings.Compare(string(a), string(b))
	})
	out := maps.Clone(prs)
	for _, id := range terminal {
		if len(out) <= maxStatePRs && total <= maxStateBytes {
			break
		}
		delete(out, id)
		total -= sizes[id]
	}
	return out
}

func prNumber(id ID) int {
	_, n, _ := strings.Cut(string(id), "#")
	v, _ := strconv.Atoi(n)
	return v
}
