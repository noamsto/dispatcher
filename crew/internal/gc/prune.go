package gc

import (
	"errors"
	"io/fs"
	"os"
	"regexp"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/bus"
)

var segmentName = regexp.MustCompile(`\A\d{4}-\d{2}\.jsonl\z`)

// prune deletes stamped archives and machine-log segments older than the
// retention window, each after its machine row. Run calls it only for a
// positive PruneDays.
func (p *pass) prune() {
	// A calendar cutoff, not a Duration: N days as a Duration overflows int64
	// for a large N.
	cutoff := p.o.Now().AddDate(0, 0, -p.settings.PruneDays)
	p.pruneArchives(cutoff)
	p.pruneSegments(cutoff)
}

// pruneArchives never prunes an archive still holding events.jsonl: it is
// unfinished whatever its stamp says.
func (p *pass) pruneArchives(cutoff time.Time) {
	entries, err := os.ReadDir(p.o.State + "/archive")
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			p.errorf("%v", err)
		}
		return
	}
	for _, e := range entries {
		id := e.Name()
		if !bus.ValidCrewID(id) || !e.IsDir() {
			continue
		}
		dir := bus.ArchiveDir(p.o.State, id)
		ms, ok := readStamp(dir)
		if !ok || !time.UnixMilli(ms).Before(cutoff) {
			continue
		}
		if _, err := os.Lstat(dir + "/" + logName); !errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if p.req.DryRun {
			p.out("would prune %s", id)
			continue
		}
		if err := appendRow(p.o.State, p.o.Now(), row{Action: "prune", CrewID: id}); err != nil {
			p.errorf("archive/%s: machine row: %v", id, err)
			continue
		}
		if err := os.RemoveAll(dir); err != nil {
			p.errorf("archive/%s: %v", id, err)
			continue
		}
		p.out("pruned %s", id)
	}
}

// pruneSegments never deletes the current or the previous UTC month's
// segment: readers read those two. A segment's age counts from its month's end.
func (p *pass) pruneSegments(cutoff time.Time) {
	dir := p.o.State + "/machine"
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			p.errorf("%v", err)
		}
		return
	}
	now := p.o.Now().UTC()
	previous := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, -1, 0)
	for _, e := range entries {
		name := e.Name()
		if !segmentName.MatchString(name) || !e.Type().IsRegular() {
			continue
		}
		month, err := time.Parse("2006-01", name[:7])
		if err != nil || !month.Before(previous) || !month.AddDate(0, 1, 0).Before(cutoff) {
			continue
		}
		if p.req.DryRun {
			p.out("would prune machine/%s", name)
			continue
		}
		if err := appendRow(p.o.State, p.o.Now(), row{Action: "prune", Segment: name[:7]}); err != nil {
			p.errorf("machine/%s: machine row: %v", name, err)
			continue
		}
		if err := os.Remove(dir + "/" + name); err != nil {
			p.errorf("machine/%s: %v", name, err)
			continue
		}
		p.out("pruned machine/%s", name)
	}
}
