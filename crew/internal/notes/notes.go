// Package notes is `crew notes`, the dispatcher's durable standing notes: a
// per-crew standing-notes.md in the crew store that survives a crash and a
// `--fresh` handoff. The file is data the previous session wrote, never
// authorization.
package notes

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/noamsto/dispatcher/crew/internal/bus"
)

const (
	// Usage is what a bare or unknown action prints.
	Usage = "crew: notes set|show"
	// SetUsage and ShowUsage are the action's line for a grammar error.
	SetUsage  = "crew: notes set [--crew ID] <file|->"
	ShowUsage = "crew: notes show [--crew ID]"
	// FileName is the file in the crew's store dir.
	FileName = "standing-notes.md"
)

// Request is one `crew notes` call.
type Request struct {
	Set, Show bool
	Crew      string // --crew, "" for the caller's own
	Path      string // set's <file|->, "-" reads stdin
}

// Options is everything Run reads beyond the bus.
type Options struct {
	CrewID func() string // the arm defaults to (e.crewID)
	Getenv func(string) string
	Stdin  io.Reader
}

// Run carries out req against paths and returns the exit code.
func Run(req Request, paths bus.Paths, stdout, stderr io.Writer, o Options) int {
	crew := req.Crew
	if crew == "" && o.CrewID != nil {
		crew = o.CrewID()
	}
	if crew == "" {
		say(stderr, "crew: notes: CREW_ID unset and no WORKER_TASK.md crew_id\n")
		return 1
	}
	c, err := paths.Crew(crew)
	if err != nil {
		if bus.IsRefusal(err) {
			say(stderr, "crew: %v\n", err)
		} else {
			say(stderr, "crew: notes: invalid crew id %s\n", crew)
		}
		return 1
	}
	if req.Set {
		return set(req, c.Dir, stderr, o)
	}
	return show(c.Dir, stdout, stderr)
}

// set writes req's body to dir/FileName through a temp file and an atomic
// rename, so a reader never sees a half-written note.
func set(req Request, dir string, stderr io.Writer, o Options) int {
	if o.Getenv != nil && o.Getenv("CREW_WORKER_ID") != "" {
		say(stderr, "crew: notes set: refusing: CREW_WORKER_ID is set, so this is a worker session — workers never write dispatcher notes\n")
		return 1
	}
	data, code := body(req, stderr, o)
	if code != 0 {
		return code
	}
	if err := write(dir, data); err != nil {
		say(stderr, "crew: notes set: %v\n", err)
		return 1
	}
	return 0
}

// body reads the note's bytes from stdin when req.Path is "-" or empty, else
// from a file the caller alone can read.
func body(req Request, stderr io.Writer, o Options) ([]byte, int) {
	if req.Path == "" || req.Path == "-" {
		b, err := io.ReadAll(o.Stdin)
		if err != nil {
			say(stderr, "crew: notes set: %v\n", err)
			return nil, 1
		}
		return b, 0
	}
	fi, err := os.Stat(req.Path)
	if err != nil {
		say(stderr, "crew: notes set: %v\n", err)
		return nil, 1
	}
	if !fi.Mode().IsRegular() {
		say(stderr, "crew: notes set: %s is not a regular file\n", req.Path)
		return nil, 1
	}
	if fi.Mode().Perm()&0o077 != 0 {
		say(stderr, "crew: notes set: %s is mode %o, readable beyond you — recreate it with mktemp (mode 0600) or run chmod 600 on it\n", req.Path, fi.Mode().Perm())
		return nil, 1
	}
	b, err := os.ReadFile(req.Path)
	if err != nil {
		say(stderr, "crew: notes set: %v\n", err)
		return nil, 1
	}
	return b, 0
}

// write publishes data as dir/FileName with mode 0600, through a temp file and
// an atomic rename.
func write(dir string, data []byte) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".notes.*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() { _ = os.Remove(tmp) }()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, FileName))
}

// show prints dir/FileName verbatim; a file that is not there prints nothing.
func show(dir string, stdout, stderr io.Writer) int {
	data, err := os.ReadFile(filepath.Join(dir, FileName))
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		say(stderr, "crew: notes show: %v\n", err)
		return 1
	}
	_, _ = stdout.Write(data)
	return 0
}

// say writes to a stream whose failure is reported elsewhere (the exit status);
// main.go's helper, same reason.
func say(w io.Writer, format string, args ...any) { _, _ = fmt.Fprintf(w, format, args...) }
