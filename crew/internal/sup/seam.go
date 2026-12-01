package sup

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// Seams arms the supervisor as the lead-launcher's outer loop: it hands each
// engine child the CREW_LEAD_* contract and relaunches it fresh at a seam.
// The prompt fields are the files lead-launcher.sh takes, the text fields their
// contents, read once at startup.
type Seams struct {
	Launcher, CrewDir, Note, ExecutePrompt, ReviewPrompt, ExecuteText, ReviewText string
}

const (
	// markerMaxAge is the window either side of now a restart marker is fresh in.
	markerMaxAge = 120 * time.Second
	// markerMaxBytes bounds the marker read: its one line is "<epoch> <stage>".
	markerMaxBytes = 256
)

var seamEpoch = time.Date(2000, 1, 1, 0, 0, 0, 0, time.Local)

func (s *Seams) marker(pid int) string {
	return filepath.Join(s.CrewDir, "launch", "lead."+strconv.Itoa(pid)+".restart")
}

func (s *Seams) since(pid int) string {
	return filepath.Join(s.CrewDir, "launch", "lead."+strconv.Itoa(pid)+".since")
}

// env is the lead-launcher contract for one child, overriding any inherited value.
func (s *Seams) env(pid int, done []string) []string {
	return []string{
		"CREW_LEAD_LAUNCHER=" + s.Launcher,
		"CREW_LEAD_LAUNCHER_PID=" + strconv.Itoa(pid),
		"CREW_LEAD_RESTART=" + s.marker(pid),
		"CREW_LEAD_NOTE=" + s.Note,
		"CREW_LEAD_SINCE=" + s.since(pid),
		"CREW_LEAD_SEAMS=" + strings.Join(done, ","),
	}
}

// prepare runs before each fresh child (start and seam), never a resume. At
// 1s mtime granularity the previous session's note can tie the new stamp and
// a tie passes; dated far back it is strictly older than any stamp. A
// symlinked note is back-dated itself, never its target.
func (s *Seams) prepare(pid int) error {
	if err := os.MkdirAll(filepath.Dir(s.since(pid)), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(s.since(pid), nil, 0o600); err != nil {
		return err
	}
	now := time.Now()
	if err := os.Chtimes(s.since(pid), now, now); err != nil {
		return err
	}
	ts := []unix.Timespec{unix.NsecToTimespec(seamEpoch.UnixNano()), unix.NsecToTimespec(seamEpoch.UnixNano())}
	err := unix.UtimesNanoAt(unix.AT_FDCWD, s.Note, ts, unix.AT_SYMLINK_NOFOLLOW)
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	return err
}

// cleanup removes a leftover or finished run's marker and stamp.
func (s *Seams) cleanup(pid int) {
	_ = os.Remove(s.marker(pid))
	_ = os.Remove(s.since(pid))
}

// seamRefusal mirrors _seam_refusal in lead-launcher.sh: why stage may not
// relaunch after the stages in done, or "" when it may.
func seamRefusal(done []string, stage string) string {
	switch {
	case stage != "execute" && stage != "review":
		return fmt.Sprintf("unknown stage %s (execute or review)", shellQuote(stage))
	case slices.Contains(done, stage):
		return "already relaunched at the " + stage + " seam"
	case stage == "execute" && slices.Contains(done, "review"):
		return "execute seam after the review seam"
	}
	return ""
}

// shellQuote is bash's ${s@Q} for printable text.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// readMarker reads and deletes the restart marker at path. found is false when
// there is none; otherwise a non-empty why is the outer loop's stale-marker
// refusal, and stage is only meaningful when why is empty.
func readMarker(path string, now time.Time) (stage, why string, found bool) {
	fi, err := os.Lstat(path)
	if err != nil {
		return "", "", false
	}
	defer func() { _ = os.Remove(path) }()
	if !fi.Mode().IsRegular() {
		return "", "restart marker is not a regular file", true
	}
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return "", "restart marker is not a regular file", true
	}
	defer func() { _ = f.Close() }()
	body, _ := io.ReadAll(io.LimitReader(f, markerMaxBytes))
	line, _, _ := strings.Cut(string(body), "\n")
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return "", "stale restart marker (no timestamp)", true
	}
	ts, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil || ts < 0 {
		return "", "stale restart marker (no timestamp)", true
	}
	if age := now.Unix() - ts; age > int64(markerMaxAge/time.Second) || age < -int64(markerMaxAge/time.Second) {
		return "", fmt.Sprintf("stale restart marker (%ds old)", age), true
	}
	if len(fields) > 1 {
		stage = fields[1]
	}
	return stage, "", true
}

// writeLeadRecord mirrors _record_lead_session in launcher-common.sh: record
// `<engine> <sid>` at <crewDir>/leads/<branch>. Mkdir, a temp file and rename
// all follow a symlink planted at the leads dir, an intermediate dir or the
// record, so each is refused.
func writeLeadRecord(crewDir, branch, engine, sid string) error {
	rec := filepath.Join(crewDir, "leads", filepath.FromSlash(branch))
	parts := strings.Split(branch, "/")
	dir := filepath.Join(crewDir, "leads")
	for i := -1; i < len(parts)-1; i++ {
		if i >= 0 {
			dir = filepath.Join(dir, parts[i])
		}
		if fi, err := os.Lstat(dir); err == nil && !fi.IsDir() {
			return fmt.Errorf("%s is a symlink or not a directory", dir)
		}
	}
	if fi, err := os.Lstat(rec); err == nil && !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is a symlink or not a regular file", rec)
	}
	if err := os.MkdirAll(filepath.Dir(rec), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(rec), ".lead.")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(tmp, "%s %s\n", engine, sid)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), rec)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
	}
	return err
}
