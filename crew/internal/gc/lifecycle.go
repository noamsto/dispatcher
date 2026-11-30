package gc

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/crews"
	"github.com/noamsto/dispatcher/crew/internal/hold"
	"github.com/noamsto/dispatcher/crew/internal/lock"
	"github.com/noamsto/dispatcher/crew/internal/proc"
)

const logName = "events.jsonl"

// crew is one layout-2 crew as one read of its dir found it.
type crew struct {
	id, dir string
	meta    bus.Meta
	evs     []bus.Event
	log     logPrint
	live    bool
	ended   time.Time
}

// logPrint identifies a log's bytes; a missing log is the zero value.
type logPrint struct {
	present bool
	size    int64
	sum     [sha256.Size]byte
}

func readLogPrint(path string) (logPrint, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return logPrint{}, nil
	}
	if err != nil {
		return logPrint{}, err
	}
	return logPrint{present: true, size: int64(len(data)), sum: sha256.Sum256(data)}, nil
}

// scan is the ended crews under crews/ past grace, reporting the rest.
func (p *pass) scan(windows map[string]bool) []*crew {
	root := p.o.State + "/crews"
	entries, err := os.ReadDir(root)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			p.errorf("%v", err)
		}
		return nil
	}
	var cands []*crew
	for _, e := range entries {
		id := e.Name()
		if !bus.ValidCrewID(id) {
			continue
		}
		dir := bus.StoreDir(p.o.State, id)
		st, err := os.Lstat(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			p.errorf("crews/%s: %v", id, err)
			continue
		}
		if st.Mode()&fs.ModeSymlink != 0 {
			p.errorf("crews/%s is a symlink; skipped", id)
			continue
		}
		if !st.IsDir() {
			continue
		}
		meta, err := bus.ReadMetaAt(dir, id)
		if errors.Is(err, fs.ErrNotExist) {
			if _, err := os.Stat(bus.ArchiveDir(p.o.State, id) + "/meta.json"); err == nil {
				p.notef("crews/%s has no meta.json but archive/%s does: stray, left alone", id, id)
			}
			continue
		}
		if err != nil {
			p.errorf("crews/%s: %v", id, err)
			continue
		}
		c, err := p.assess(id, dir, meta, windows)
		if err != nil {
			p.errorf("crews/%s: %v", id, err)
			continue
		}
		if c.live {
			continue
		}
		if p.inGrace(c) {
			age := formatAge(p.o.Now().Sub(c.ended))
			p.kept(id, fmt.Sprintf("ended %s ago, grace %dd", age, p.settings.GraceDays))
			continue
		}
		cands = append(cands, c)
	}
	return cands
}

func (p *pass) inGrace(c *crew) bool {
	return p.o.Now().Sub(c.ended) < days(p.settings.GraceDays)
}

func days(n int) time.Duration { return time.Duration(n) * 24 * time.Hour }

func formatAge(d time.Duration) string {
	switch {
	case d >= 24*time.Hour:
		return strconv.Itoa(int(d/(24*time.Hour))) + "d"
	case d >= time.Hour:
		return strconv.Itoa(int(d/time.Hour)) + "h"
	case d > 0:
		return strconv.Itoa(int(d/time.Minute)) + "m"
	}
	return "0m"
}

// assess reads one crew's log, pid, holds and relay locks. The log's print is
// taken before its rows are decoded: a row appended in between then shows up
// as a changed print at the re-check, never as a print that covers rows the
// sweep did not see.
func (p *pass) assess(id, dir string, meta bus.Meta, windows map[string]bool) (*crew, error) {
	logPath := dir + "/" + logName
	fp, err := readLogPrint(logPath)
	if err != nil {
		return nil, err
	}
	evs, err := bus.ReadEvents(logPath)
	if err != nil && !errors.Is(err, bus.ErrNoLog) {
		return nil, err
	}
	c := &crew{id: id, dir: dir, meta: meta, evs: evs, log: fp}
	if c.live, err = p.live(c, windows); err != nil {
		return nil, err
	}
	c.ended = endedSince(c, logPath)
	return c, nil
}

// live is the §3.2 retention table's live test, in its order.
func (p *pass) live(c *crew, windows map[string]bool) (bool, error) {
	pidfile := c.dir + "/pid"
	text, _ := crews.PidFileText(pidfile)
	if alive := crews.PidAlive(p.o.Proc, p.o.Now(), pidfile, text); alive != nil && *alive {
		return true, nil
	}
	if windows[c.id] || len(openDispatches(c.evs, c.id)) > 0 {
		return true, nil
	}
	docs := make([]any, len(c.evs))
	for i, ev := range c.evs {
		docs[i] = ev.Doc
	}
	held, err := hold.Outstanding(docs, c.id)
	if err != nil {
		return false, fmt.Errorf("holds: %w", err)
	}
	if h, ok := held.([]any); ok && len(h) > 0 {
		return true, nil
	}
	return relayHeld(c.dir, p.o.Proc)
}

// relayHeld reports whether a relay lock of the crew is held by a live pid.
func relayHeld(dir string, procs proc.Table) (bool, error) {
	entries, err := os.ReadDir(filepath.Join(dir, "relay"))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, e := range entries {
		if !e.IsDir() || !strings.HasSuffix(e.Name(), ".lock.d") {
			continue
		}
		if holder := lock.Holder(filepath.Join(dir, "relay", e.Name())); lock.ValidHolder(holder) {
			pid, _ := strconv.Atoi(holder)
			if procs.Alive(pid) {
				return true, nil
			}
		}
	}
	return false, nil
}

// openDispatches is each branch the crew dispatched with no later reap or
// release row for it, sorted. Later is a greater ts; an equal ts goes by file
// order.
func openDispatches(evs []bus.Event, id string) []string {
	type mark struct {
		ts float64
		at int
	}
	dispatched := map[string]mark{}
	closed := map[string]mark{}
	for i, ev := range evs {
		if ev.Branch == "" {
			continue
		}
		m := mark{rowTS(ev), i}
		var seen map[string]mark
		switch {
		case ev.Kind == bus.KindDispatch && ev.CrewID == id:
			seen = dispatched
		case ev.Kind == bus.KindReap || ev.Kind == bus.KindRelease:
			seen = closed
		default:
			continue
		}
		if old, ok := seen[ev.Branch]; !ok || m.ts >= old.ts {
			seen[ev.Branch] = m
		}
	}
	var open []string
	for b, d := range dispatched {
		c, ok := closed[b]
		if !ok || c.ts < d.ts || c.ts == d.ts && c.at < d.at {
			open = append(open, b)
		}
	}
	slices.Sort(open)
	return open
}

// dispatchRepos is the distinct repo of the crew's own dispatch rows, sorted.
func dispatchRepos(evs []bus.Event, id string) []string {
	var repos []string
	for _, ev := range evs {
		if ev.Kind != bus.KindDispatch || ev.CrewID != id {
			continue
		}
		obj, _ := ev.Doc.(map[string]any)
		if repo, _ := obj["repo"].(string); repo != "" && !slices.Contains(repos, repo) {
			repos = append(repos, repo)
		}
	}
	slices.Sort(repos)
	return repos
}

// endedSince is the newest of meta.created, the newest row ts and the log's
// mtime: every term is at or after the crew's last activity.
func endedSince(c *crew, logPath string) time.Time {
	ms := c.meta.Created
	for _, ev := range c.evs {
		ms = max(ms, int64(rowTS(ev)))
	}
	if st, err := os.Stat(logPath); err == nil {
		ms = max(ms, st.ModTime().UnixMilli())
	}
	return time.UnixMilli(ms)
}

func rowTS(ev bus.Event) float64 {
	obj, _ := ev.Doc.(map[string]any)
	n, _ := obj["ts"].(json.Number)
	ts, _ := n.Float64()
	return ts
}

// sweep is the candidates whose every dispatch repo swept clean; the rest are
// kept. Under dry-run nothing is swept.
func (p *pass) sweep(cands []*crew) []*crew {
	var ok []*crew
	for _, c := range cands {
		if p.sweepCrew(c) {
			ok = append(ok, c)
		}
	}
	return ok
}

func (p *pass) sweepCrew(c *crew) bool {
	repos := dispatchRepos(c.evs, c.id)
	for _, repo := range repos {
		_, err := os.Stat(repo)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			p.kept(c.id, "repo gone: "+repo)
		case err != nil:
			p.kept(c.id, fmt.Sprintf("repo %s: %v", repo, err))
		default:
			continue
		}
		p.failed = true
		return false
	}
	if p.req.DryRun {
		return true
	}
	for _, repo := range repos {
		rows, _ := bus.CrewRepoRows(c.evs, c.id, repo)
		if err := p.o.Sweep(p.ctx, repo, rows); err != nil {
			p.kept(c.id, "sweep: "+err.Error())
			p.failed = true
			return false
		}
	}
	return true
}
