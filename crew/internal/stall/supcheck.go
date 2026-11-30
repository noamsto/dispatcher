package stall

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/noamsto/dispatcher/crew/internal/proc"
	"github.com/noamsto/dispatcher/crew/internal/sup"
	"github.com/noamsto/dispatcher/crew/internal/supctl"
)

// SupProbes are --sup's reads of a headless worker's supervisor. A nil field
// is the real read.
type SupProbes struct {
	Dir          func(ctx context.Context) (string, error) // the supervisor dir
	Procs        proc.Table                                // liveness of the pid sup.json names
	JournalMTime func(dir string) (sec int64, ok bool)     // journal.jsonl's mtime, unix seconds
	Status       func(ctx context.Context, dir string) (supctl.Reply, error)
}

func (s SupProbes) withDefaults(crew, worker string) SupProbes {
	if s.Dir == nil {
		s.Dir = func(ctx context.Context) (string, error) {
			cwd, err := os.Getwd()
			if err != nil {
				return "", err
			}
			return sup.Locate(ctx, cwd, crew, worker)
		}
	}
	if s.Procs == nil {
		s.Procs = proc.OS{}
	}
	if s.JournalMTime == nil {
		s.JournalMTime = func(dir string) (int64, bool) {
			fi, err := os.Stat(filepath.Join(dir, sup.JournalFile))
			if err != nil {
				return 0, false
			}
			return fi.ModTime().Unix(), true
		}
	}
	if s.Status == nil {
		s.Status = supctl.Status
	}
	return s
}

// supState is the --sup watch's memory: the supervisor dir, resolved once, and
// when the supervisor was first seen gone.
type supState struct {
	dir    string
	goneAt int64
}

// supDir resolves the supervisor dir on first use. A dir that cannot be
// resolved is no evidence either way: it is logged once and the tick skipped.
func (w *watch) supDir() (string, bool) {
	if w.sc.dir != "" {
		return w.sc.dir, true
	}
	dir, err := w.o.Sup.Dir(w.ctx)
	if err != nil {
		if !w.shFailLogged {
			w.shFailLogged = true
			_, _ = fmt.Fprintf(w.stderr, "crew: stall-watch: supervisor dir: %v\n", err)
		}
		return "", false
	}
	w.sc.dir = dir
	return dir, true
}

// supAlive is the headless stand-in for the pane's engine: the supervisor
// process is the one sup.json recorded and its journal moved within --dead.
func (w *watch) supAlive(dir string) bool {
	if _, ok := supctl.LiveWorker(dir, w.o.Sup.Procs); !ok {
		return false
	}
	mtime, ok := w.o.Sup.JournalMTime(dir)
	return ok && w.now-mtime <= w.cfg.dead
}

// supCheck is the headless worker's dead: path. There is no frame to go quiet,
// so the supervisor going away for --dead is the evidence; like d3 it posts
// `failed` once and ends the watch, and an open episode or the worker's own
// `blocked` holds it back.
func (w *watch) supCheck() error {
	if !w.cfg.sup {
		return nil
	}
	dir, ok := w.supDir()
	if !ok {
		return nil
	}
	// The supervisor's own escalation posts `blocked` as the worker; only the
	// worker's own `blocked` vouches that nothing needs the supervisor.
	if w.suppressed && w.bus.source != "sup" || w.supAlive(dir) {
		w.sc.goneAt = 0
		return nil
	}
	if w.sc.goneAt == 0 {
		w.sc.goneAt = w.now
	}
	if w.now-w.sc.goneAt < w.cfg.dead {
		return nil
	}
	if err := w.refresh(); err != nil {
		return err
	}
	if holdsEpisode(w.bus.detail) {
		return nil
	}
	if err := w.post("failed", "dead: supervisor gone"); err != nil {
		return err
	}
	return exitCode(0)
}

// supIdle is the release's idle verdict for a headless worker: its supervisor
// reports it between turns with nothing pending, or has exited.
func (w *watch) supIdle() bool {
	dir, ok := w.supDir()
	if !ok {
		return false
	}
	if w.supExited(dir) {
		return true // a finished worker whose supervisor already exited runs nothing
	}
	if _, ok := supctl.LiveWorker(dir, w.o.Sup.Procs); !ok {
		return false
	}
	r, err := w.o.Sup.Status(w.ctx, dir)
	return err == nil && supctl.Idle(r)
}

// supExited reports clear evidence that the supervisor under dir is gone: no
// sup.json, its pid dead, or the pid now a different process. A sup.json the
// owner checks refuse, or a start token that cannot be read, is doubt, not exit.
func (w *watch) supExited(dir string) bool {
	sj, err := supctl.ReadSupJSON(dir, os.Getuid())
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	if err != nil {
		return false
	}
	if !w.o.Sup.Procs.Alive(sj.PID) {
		return true
	}
	start, ok := w.o.Sup.Procs.Start(sj.PID)
	return ok && start != "" && start != sj.Start
}
