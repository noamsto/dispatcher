package gc

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/bus"
)

const (
	gzName    = "events.jsonl.gz"
	gzTemp    = ".events.jsonl.gz.tmp"
	stampName = "archived"
)

// scratchNames are the fixed top-level names of an archived crew dir that only
// a live crew uses; isScratch adds the patterned ones.
var scratchNames = map[string]bool{
	"await.lock": true, ".relaunch.lock": true, "identity.lock": true, "nudge-wait": true,
	"pid": true, "pid.start": true, "pane": true, gzTemp: true,
}

func isScratch(name string) bool {
	return scratchNames[name] || strings.HasSuffix(name, ".lock.d") ||
		strings.HasPrefix(name, "stream.") || strings.HasPrefix(name, "roster-render.")
}

// archive moves each candidate still ended and unchanged since its sweep to
// archive/<id>, returning the ids it renamed. Under dry-run nothing moves.
func (p *pass) archive(cands []*crew) map[string]bool {
	moved := map[string]bool{}
	if len(cands) == 0 {
		return moved
	}
	if p.req.DryRun {
		for _, c := range cands {
			if !p.archiveTaken(c.id) {
				p.out("would archive %s", c.id)
			}
		}
		return moved
	}
	windows, err := listWindows(p.ctx, p.o.Tmux)
	if err != nil {
		p.errorf("tmux: %v; nothing archived", err)
		return moved
	}
	for _, c := range cands {
		if p.archiveOne(c, windows) {
			moved[c.id] = true
		}
	}
	return moved
}

// archiveOne re-runs the live and grace tests under the lock, then renames the
// crew dir and finalizes it; it reports whether the rename happened.
func (p *pass) archiveOne(c *crew, windows map[string]bool) bool {
	st, err := os.Lstat(c.dir)
	if err != nil || !st.IsDir() {
		return false
	}
	meta, err := bus.ReadMetaAt(c.dir, c.id)
	if err != nil {
		p.errorf("crews/%s: %v", c.id, err)
		return false
	}
	now, err := p.assess(c.id, c.dir, meta, windows)
	if err != nil {
		p.errorf("crews/%s: %v", c.id, err)
		return false
	}
	if now.live || p.inGrace(now) {
		return false
	}
	if now.log != c.log {
		p.kept(c.id, "log changed during sweep")
		return false
	}
	if p.archiveTaken(c.id) {
		return false
	}
	// A stamp a restore carried back must not date this archive: until finalize
	// writes a new one, the archive reads as unfinished and is never pruned.
	if err := os.Remove(filepath.Join(c.dir, stampName)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		p.errorf("crews/%s: %v", c.id, err)
		return false
	}
	if err := os.MkdirAll(p.o.State+"/archive", 0o755); err != nil {
		p.errorf("%v", err)
		return false
	}
	dst := bus.ArchiveDir(p.o.State, c.id)
	if err := os.Rename(c.dir, dst); err != nil {
		p.errorf("crews/%s: %v", c.id, err)
		return false
	}
	p.finish(c.id, dst)
	return true
}

// archiveTaken reports (and keeps the crew for) an archive/<id> in any form.
func (p *pass) archiveTaken(id string) bool {
	_, err := os.Lstat(bus.ArchiveDir(p.o.State, id))
	switch {
	case err == nil:
		p.kept(id, "archive/"+id+" exists")
		p.failed = true
	case !errors.Is(err, fs.ErrNotExist):
		p.errorf("archive/%s: %v", id, err)
	default:
		return false
	}
	return true
}

// finishArchives finalizes every archive/<id> with a meta.json that has no
// stamp (a pass that stopped mid-finalize) or still holds events.jsonl (a hand
// move, or a restore that carried a stale stamp), except those this pass just
// moved.
func (p *pass) finishArchives(moved map[string]bool) {
	entries, err := os.ReadDir(p.o.State + "/archive")
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			p.errorf("%v", err)
		}
		return
	}
	for _, e := range entries {
		id := e.Name()
		if !bus.ValidCrewID(id) || moved[id] || !e.IsDir() {
			continue
		}
		dir := bus.ArchiveDir(p.o.State, id)
		if _, err := bus.ReadMetaAt(dir, id); err != nil {
			continue
		}
		if !unfinished(dir) {
			continue
		}
		if p.req.DryRun {
			p.out("would archive %s", id)
			continue
		}
		p.finish(id, dir)
	}
}

func unfinished(dir string) bool {
	if _, err := os.Lstat(filepath.Join(dir, stampName)); errors.Is(err, fs.ErrNotExist) {
		return true
	}
	_, err := os.Lstat(filepath.Join(dir, logName))
	return !errors.Is(err, fs.ErrNotExist)
}

func (p *pass) finish(id, dir string) {
	if err := finalize(p.o.State, dir, id, p.o.Now()); err != nil {
		p.errorf("archive/%s: %v", id, err)
		return
	}
	p.out("archived %s", id)
}

// finalize folds the log into the .gz, removes scratch, stamps the archive and
// writes the machine row, in that order; each step is safe to repeat.
func finalize(state, dir, id string, now time.Time) error {
	// Once the fold removes the log, a stale stamp would date this archive for
	// pruning; dropped first, the archive stays unfinished until a stamp lands.
	if _, err := os.Lstat(filepath.Join(dir, logName)); err == nil {
		if err := os.Remove(filepath.Join(dir, stampName)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("stale stamp: %w", err)
		}
	}
	if err := foldLog(dir); err != nil {
		return fmt.Errorf("fold log: %w", err)
	}
	if err := removeScratch(dir); err != nil {
		return fmt.Errorf("remove scratch: %w", err)
	}
	if err := writeStamp(dir, now); err != nil {
		return fmt.Errorf("stamp: %w", err)
	}
	if err := appendRow(state, now, row{Action: "archive", CrewID: id}); err != nil {
		return fmt.Errorf("machine row: %w", err)
	}
	return nil
}

// foldLog appends events.jsonl to events.jsonl.gz as one new gzip member whose
// header comment is the log's sha256, then removes the log. A .gz whose last
// member already carries that sum is a fold that crashed before the remove, so
// it is not written twice.
func foldLog(dir string) error {
	logPath := filepath.Join(dir, logName)
	data, err := os.ReadFile(logPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	sum := sha256.Sum256(data)
	tag := hex.EncodeToString(sum[:])
	gzPath := filepath.Join(dir, gzName)
	old, err := os.ReadFile(gzPath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	last := ""
	if len(old) > 0 {
		if last, err = lastComment(old); err != nil {
			return fmt.Errorf("%s: %w", gzName, err)
		}
	}
	if last != tag {
		if err := writeGz(dir, old, data, tag); err != nil {
			return err
		}
	}
	return os.Remove(logPath)
}

// lastComment is the header comment of gz's last member.
func lastComment(gz []byte) (string, error) {
	r := bytes.NewReader(gz)
	zr, err := gzip.NewReader(r)
	if err != nil {
		return "", err
	}
	for {
		zr.Multistream(false)
		comment := zr.Comment
		if _, err := io.Copy(io.Discard, zr); err != nil {
			return "", err
		}
		switch err := zr.Reset(r); {
		case errors.Is(err, io.EOF):
			return comment, nil
		case err != nil:
			return "", err
		}
	}
}

// writeGz writes old followed by a new member holding data to the fixed temp
// name and renames it over the .gz.
func writeGz(dir string, old, data []byte, tag string) error {
	tmp := filepath.Join(dir, gzTemp)
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(old); err != nil {
		_ = f.Close()
		return err
	}
	zw := gzip.NewWriter(f)
	zw.Comment = tag
	if _, err := zw.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := zw.Close(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, gzName))
}

// removeScratch removes the scratch set from dir and dir/relay, nothing else.
func removeScratch(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if isScratch(e.Name()) {
			if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
				return err
			}
		}
	}
	relay := filepath.Join(dir, "relay")
	entries, err = os.ReadDir(relay)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".lock.d") {
			if err := os.RemoveAll(filepath.Join(relay, e.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

// writeStamp writes the archived stamp, ms epoch, by temp + rename.
func writeStamp(dir string, now time.Time) error {
	f, err := os.CreateTemp(dir, ".archived.")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.WriteString(strconv.FormatInt(now.UnixMilli(), 10) + "\n"); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, filepath.Join(dir, stampName)); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// readStamp is the archived stamp's ms epoch; false when absent or unparsable.
func readStamp(dir string) (int64, bool) {
	data, err := os.ReadFile(filepath.Join(dir, stampName))
	if err != nil {
		return 0, false
	}
	ms, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	return ms, err == nil
}

// row is a machine-log gc row.
type row struct {
	TS      int64  `json:"ts"`
	Kind    string `json:"kind"`
	Action  string `json:"action"`
	CrewID  string `json:"crew_id,omitempty"`
	Segment string `json:"segment,omitempty"`
}

func appendRow(state string, now time.Time, r row) error {
	r.TS, r.Kind = now.UnixMilli(), "gc"
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(state+"/machine", 0o755); err != nil {
		return err
	}
	return bus.Append(bus.MachineLogPath(state, now), string(data))
}
