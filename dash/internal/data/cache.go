package data

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// fileStamp is one path watched by an mtime cache. An empty path is never stored.
type fileStamp struct {
	path  string
	mtime time.Time
}

func stampFresh(s fileStamp) bool {
	if s.path == "" {
		return false
	}
	fi, err := os.Stat(s.path)
	if err != nil {
		return false
	}
	return fi.ModTime().Equal(s.mtime)
}

func stampOf(path string) (fileStamp, bool) {
	if path == "" {
		return fileStamp{}, false
	}
	fi, err := os.Stat(path)
	if err != nil {
		return fileStamp{}, false
	}
	return fileStamp{path: path, mtime: fi.ModTime()}, true
}

// pathObs is one watched path at a moment. ok is false when it did not stat.
type pathObs struct {
	path  string
	mtime time.Time
	ok    bool
}

func observePath(path string) pathObs {
	s, ok := stampOf(path)
	if !ok {
		return pathObs{path: path}
	}
	return pathObs{path: path, mtime: s.mtime, ok: true}
}

func (a pathObs) matches(b pathObs) bool {
	if a.path != b.path || a.ok != b.ok {
		return false
	}
	return !a.ok || a.mtime.Equal(b.mtime)
}

func fileStampsEqual(a, b []fileStamp) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].path != b[i].path || !a[i].mtime.Equal(b[i].mtime) {
			return false
		}
	}
	return true
}

// observeGap runs after the first mtime observation of a cache store and
// before the second. Production leaves it nil. A test sets it to change a
// watched file in that gap.
var observeGap func()

func runObserveGap() {
	if observeGap != nil {
		observeGap()
	}
}

// SettingsCache holds one successful settings section and the mtimes of the
// layer files that produced it. A stat error or a changed mtime is a miss.
// Failures are not stored.
type SettingsCache struct {
	mu    sync.Mutex
	entry *settingsEntry
}

type settingsEntry struct {
	sec    SettingsSection
	stamps []fileStamp
}

func NewSettingsCache() *SettingsCache { return &SettingsCache{} }

func (c *SettingsCache) Get() (SettingsSection, bool) {
	if c == nil {
		return SettingsSection{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entry == nil {
		return SettingsSection{}, false
	}
	for _, s := range c.entry.stamps {
		if !stampFresh(s) {
			return SettingsSection{}, false
		}
	}
	return c.entry.sec, true
}

// Put stores sec only when it succeeded and the layer mtimes taken just after
// unmarshal (priorOK) still match a stat immediately before storing. A path
// that no longer stats, or any mtime that moved, is not stored. priorOK is
// false when those paths could not be stat'd the first time. Nil is a no-op.
func (c *SettingsCache) Put(sec SettingsSection, prior []fileStamp, priorOK bool) {
	if c == nil || sec.Error != nil || sec.Layers == nil || !priorOK {
		return
	}
	runObserveGap()
	stamps, ok := layerStamps(sec.Layers)
	if !ok || !fileStampsEqual(prior, stamps) {
		return
	}
	c.mu.Lock()
	c.entry = &settingsEntry{sec: sec, stamps: stamps}
	c.mu.Unlock()
}

func layerStamps(layers *Layers) ([]fileStamp, bool) {
	var paths []string
	if layers.Base != "" {
		paths = append(paths, layers.Base)
	}
	if layers.User.Present && layers.User.Path != "" {
		paths = append(paths, layers.User.Path)
	}
	if layers.Locked != nil && *layers.Locked != "" {
		paths = append(paths, *layers.Locked)
	}
	stamps := make([]fileStamp, 0, len(paths))
	for _, path := range paths {
		s, ok := stampOf(path)
		if !ok {
			return nil, false
		}
		stamps = append(stamps, s)
	}
	return stamps, true
}

// CrewListCache holds one successful `crew crews` stdout. Get does not call
// rosterCrewsDir. A stored crews dir of "" is never written.
type CrewListCache struct {
	mu    sync.Mutex
	entry *crewListEntry
}

type crewListEntry struct {
	stdout  []byte
	at      time.Time
	events  fileStamp
	pids    []fileStamp
	ids     []string
	layout2 map[string]time.Time
}

func NewCrewListCache() *CrewListCache { return &CrewListCache{} }

func (c *CrewListCache) Get() ([]byte, bool) {
	if c == nil {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.entry
	if e == nil {
		return nil, false
	}
	// The stored run itself expires. A crews-dir mtime is not a hit.
	if time.Since(e.at) > time.Second {
		return nil, false
	}
	if !stampFresh(e.events) {
		return nil, false
	}
	for _, p := range e.pids {
		if !stampFresh(p) {
			return nil, false
		}
	}
	if !layout2Fresh(e.ids, e.layout2) {
		return nil, false
	}
	return append([]byte(nil), e.stdout...), true
}

// Put records the run only after rosterCrewsDir has returned a non-empty
// path and crew crews exited 0. The events log and the pid paths are stat'd
// as soon as each path is known, then again immediately before storing. A
// changed mtime, or a path that stat'd the first time and no longer does, is
// not stored. Pid paths are the ones stampSince used: <crewsDir>/<id>/pid
// when that file exists, otherwise the crew where --dir directory. A path
// absent here is omitted and is not itself a miss. Nil is a no-op.
func (c *CrewListCache) Put(ctx context.Context, r Runner, cfg Config, stdout []byte, crewsDir string, ids []string, locs map[string]*DispatcherLoc) {
	if c == nil || crewsDir == "" {
		return
	}
	eventsPath := filepath.Join(filepath.Dir(crewsDir), "events.jsonl")
	eventsFirst := observePath(eventsPath)
	pidsFirst := pidObservations(ctx, r, cfg, crewsDir, ids, locs)
	watched := listedCrewIDs(stdout, ids)
	layout2 := layout2Stamps(watched)
	runObserveGap()
	eventsNow := observePath(eventsPath)
	pids, ok := restatObs(pidsFirst)
	if !eventsFirst.matches(eventsNow) || !ok {
		return
	}
	events := fileStamp{path: eventsPath}
	if eventsNow.ok {
		events = fileStamp{path: eventsNow.path, mtime: eventsNow.mtime}
	}
	c.mu.Lock()
	c.entry = &crewListEntry{
		stdout:  append([]byte(nil), stdout...),
		at:      time.Now(),
		events:  events,
		pids:    pids,
		ids:     watched,
		layout2: layout2,
	}
	c.mu.Unlock()
}

func listedCrewIDs(stdout []byte, extra []string) []string {
	rows := parseCrewRows(stdout)
	ids := make([]string, 0, len(rows)+len(extra))
	seen := map[string]struct{}{}
	for _, row := range rows {
		if row.id == "" {
			continue
		}
		if _, ok := seen[row.id]; ok {
			continue
		}
		seen[row.id] = struct{}{}
		ids = append(ids, row.id)
	}
	for _, id := range extra {
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	return ids
}

func pidObservations(ctx context.Context, r Runner, cfg Config, crewsDir string, ids []string, locs map[string]*DispatcherLoc) []pathObs {
	var out []pathObs
	for _, id := range ids {
		loc := locs[id]
		if loc == nil || loc.Where != "here" || id == "" {
			continue
		}
		if o := observePath(filepath.Join(crewsDir, id, "pid")); o.ok {
			out = append(out, o)
			continue
		}
		dir, err := cfg.Dirs.Resolve(ctx, r, cfg, "/", id)
		if err != nil || dir == "" {
			continue
		}
		if o := observePath(dir); o.ok {
			out = append(out, o)
		}
	}
	return out
}

func restatObs(first []pathObs) ([]fileStamp, bool) {
	out := make([]fileStamp, 0, len(first))
	for _, o := range first {
		n := observePath(o.path)
		if !o.matches(n) || !n.ok {
			return nil, false
		}
		out = append(out, fileStamp{path: n.path, mtime: n.mtime})
	}
	return out, true
}

// crewStateDir is XDG_STATE_HOME/crew when that variable is absolute, else
// $HOME/.local/state/crew.
func crewStateDir() string {
	state := os.Getenv("XDG_STATE_HOME")
	if filepath.IsAbs(state) {
		return filepath.Join(state, "crew")
	}
	home := os.Getenv("HOME")
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".local", "state", "crew")
}

func layout2Stamps(ids []string) map[string]time.Time {
	state := crewStateDir()
	if state == "" {
		return nil
	}
	out := map[string]time.Time{}
	for _, id := range ids {
		logPath := filepath.Join(state, "crews", id, "events.jsonl")
		if _, err := os.Stat(filepath.Join(state, "crews", id, "meta.json")); err != nil {
			continue
		}
		s, ok := stampOf(logPath)
		if !ok {
			continue
		}
		out[id] = s.mtime
	}
	return out
}

func layout2Fresh(ids []string, recorded map[string]time.Time) bool {
	state := crewStateDir()
	if state == "" {
		return true
	}
	for _, id := range ids {
		meta := filepath.Join(state, "crews", id, "meta.json")
		if _, err := os.Stat(meta); err != nil {
			continue
		}
		fi, err := os.Stat(filepath.Join(state, "crews", id, "events.jsonl"))
		if err != nil {
			return false
		}
		want, ok := recorded[id]
		if !ok || !fi.ModTime().Equal(want) {
			return false
		}
	}
	return true
}
