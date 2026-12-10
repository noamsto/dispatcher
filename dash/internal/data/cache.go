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

// Put stores sec only when it succeeded and named layers. Mtimes are recorded
// for a non-empty base, the user path when that layer is present, and locked
// when it is set and non-empty. A path that cannot be stat'd is not stored,
// so the next read falls through to dispatch-config.
func (c *SettingsCache) Put(sec SettingsSection) {
	if c == nil || sec.Error != nil || sec.Layers == nil {
		return
	}
	stamps, ok := layerStamps(sec.Layers)
	if !ok {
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
// path and crew crews exited 0. Pid stamps are the paths stampSince used:
// <crewsDir>/<id>/pid when that file exists, otherwise the crew where --dir
// directory. A path absent here is omitted and is not itself a miss.
func (c *CrewListCache) Put(ctx context.Context, r Runner, cfg Config, stdout []byte, crewsDir string, ids []string, locs map[string]*DispatcherLoc) {
	if c == nil || crewsDir == "" {
		return
	}
	eventsPath := filepath.Join(filepath.Dir(crewsDir), "events.jsonl")
	events, ok := stampOf(eventsPath)
	if !ok {
		// The log is required on Get. Store the path so a missing file misses
		// instead of becoming a hit with nothing to stat.
		events = fileStamp{path: eventsPath}
	}
	watched := listedCrewIDs(stdout, ids)
	pids := pidStamps(ctx, r, cfg, crewsDir, ids, locs)
	layout2 := layout2Stamps(watched)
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

func pidStamps(ctx context.Context, r Runner, cfg Config, crewsDir string, ids []string, locs map[string]*DispatcherLoc) []fileStamp {
	var stamps []fileStamp
	for _, id := range ids {
		loc := locs[id]
		if loc == nil || loc.Where != "here" || id == "" {
			continue
		}
		if s, ok := stampOf(filepath.Join(crewsDir, id, "pid")); ok {
			stamps = append(stamps, s)
			continue
		}
		dir, err := cfg.Dirs.Resolve(ctx, r, cfg, "/", id)
		if err != nil || dir == "" {
			continue
		}
		if s, ok := stampOf(dir); ok {
			stamps = append(stamps, s)
		}
	}
	return stamps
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
