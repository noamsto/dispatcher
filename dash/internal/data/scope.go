package data

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Scope is the crew a dash run is narrowed to. Crew is empty exactly when
// Source is "" or "none". Source is flag, env, window, pane or none; the fleet
// drill-down sets "fleet" itself.
type Scope struct {
	Crew   string
	Source string
	Known  bool
	Crews  int
	// Super is true when Crew is the super agent's own crew.
	Super bool
	// Err is why the pane probe could not run; empty when it ran, even if it
	// found no dispatcher.
	Err string
}

// resolveScope picks the crew to scope to: an explicit id first, then the
// crew whose dispatcher pane shares the dash's tmux window.
func resolveScope(ctx context.Context, r Runner, cfg Config, rows []crewRow) Scope {
	sc := explicitScope(cfg)
	if sc.Crew == "" && cfg.Pane != "" {
		sc = paneScope(ctx, r, cfg, rows)
	}
	if sc.Crew == "" {
		return Scope{Source: "none", Err: sc.Err}
	}
	sc.Super = cfg.SuperCrew()
	for _, row := range rows {
		if row.id == sc.Crew {
			sc.Known = true
		}
	}
	// A layout-2 crew lives in crew state, so a repo's crews rows omit it.
	if !sc.Known {
		if b, err := ResolveCrewBus(ctx, r, cfg, sc.Crew); err == nil && b.Layout == 2 && b.Dir != "" {
			sc.Known = true
		}
	}
	return sc
}

func explicitScope(cfg Config) Scope {
	if cfg.CrewID == "" {
		return Scope{}
	}
	return Scope{Crew: cfg.CrewID, Source: cfg.CrewIDSource}
}

// paneScope reads the window's @crew_id, else matches the window's other
// panes against each crew's recorded dispatcher pane file.
func paneScope(ctx context.Context, r Runner, cfg Config, rows []crewRow) Scope {
	out, errb, err := r.Run(ctx, "tmux", "display-message", "-p", "-t", cfg.Pane, "#{@crew_id}\t#{start_time}")
	if err != nil {
		return Scope{Err: "tmux display-message: " + firstLineOrExit(errb, exitCode(err))}
	}
	crew, start, _ := strings.Cut(strings.TrimRight(string(out), "\n"), "\t")
	if crew != "" {
		return Scope{Crew: crew, Source: "window"}
	}
	started, err := strconv.ParseInt(start, 10, 64)
	if err != nil {
		return Scope{Err: "tmux display-message: unparseable start_time"}
	}
	out, errb, err = r.Run(ctx, "tmux", "list-panes", "-t", cfg.Pane, "-F", "#{pane_id}")
	if err != nil {
		return Scope{Err: "tmux list-panes: " + firstLineOrExit(errb, exitCode(err))}
	}
	// Outside a repo there is no layout-1 crews dir; each crew's dir then
	// comes from crew where, which resolves layout-2 crews from crew state.
	crewsDir, repoRoot, gitErr := "", "/", ""
	if events, err := EventsPath(ctx, r, cfg.Git); err == nil {
		crewsDir = filepath.Join(filepath.Dir(events), "crews")
		repoRoot = strings.TrimSuffix(filepath.Dir(filepath.Dir(events)), "/.git")
	} else {
		gitErr = err.Error()
	}
	panes := map[string]bool{}
	for _, id := range strings.Fields(string(out)) {
		if id != cfg.Pane {
			panes[id] = true
		}
	}
	var best string
	var bestMod int64
	for _, row := range rows {
		file := filepath.Join(crewsDir, row.id, "pane")
		b, err := os.ReadFile(file)
		if err != nil || crewsDir == "" {
			dir, derr := cfg.Dirs.Resolve(ctx, r, cfg, repoRoot, row.id)
			if derr != nil {
				continue
			}
			file = filepath.Join(dir, "pane")
			if b, err = os.ReadFile(file); err != nil {
				continue
			}
		}
		if !panes[strings.TrimSpace(string(b))] {
			continue
		}
		fi, err := os.Stat(file)
		if err != nil {
			continue
		}
		mod := fi.ModTime().Unix()
		if mod < started || mod < bestMod || (mod == bestMod && row.id < best) {
			continue
		}
		best, bestMod = row.id, mod
	}
	if best == "" {
		return Scope{Err: gitErr}
	}
	return Scope{Crew: best, Source: "pane"}
}

// PaneCrew is the crew whose dispatcher pane shares the dash's tmux window,
// "" when cfg.Pane is unset or nothing matches. Unlike resolveScope it reads
// the crew list itself, for callers that must pick a bus before collecting.
func PaneCrew(ctx context.Context, r Runner, cfg Config) string {
	if cfg.Pane == "" {
		return ""
	}
	out, _, err := r.Run(ctx, cfg.Crew[0], crewArgs(cfg, "crews")...)
	if err != nil {
		return ""
	}
	return paneScope(ctx, r, cfg, parseCrewRows(out)).Crew
}
