package rosterrender

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/tmux"
)

// Probes are the side effects the loop cannot compute, injected so the daemon is
// testable without a terminal, an aeye install, or a second build to hop into. A
// nil field is a bug in Default, not a runtime case. The pid probes are not here:
// they come in as a proc.Table.
type Probes struct {
	// Tmux answers the role panes (`list-panes` with rolePaneFormat), the branch
	// stamps the liveness rule reads (exactly as `crew fleet` reads them) and
	// the pane pid probe.
	Tmux tmux.Client
	// AeyeHelp is `timeout 10 aeye --help`: stdout only, stderr dropped.
	AeyeHelp func(ctx context.Context) (string, error)
	// AeyePublish is `timeout 60 aeye publish-diagram <file> --pane <pane>
	// [--open]` with both streams dropped; its status is the arm's.
	AeyePublish func(ctx context.Context, file, pane string, open bool) error
	// Resvg rasterizes the finished svg to a PNG of exactly w x h pixels: the
	// diagram is scaled to fit and centred, the margins are transparent. It reads
	// its fonts from $AEYE_D2_FONT_DIR when that is set, like aeye's own resvg.
	Resvg func(ctx context.Context, svg []byte, w, h int) ([]byte, error)
	// InstalledCrew is `_rr_installed_crew` over the given PATH.
	InstalledCrew func(path string) string
	// SpawnDetached starts argv as a detached child — new session, stdin
	// /dev/null, stdout and stderr appended to logPath, the given environment —
	// and returns once the child outlives a short settle window. A child that
	// fails inside that window is the error.
	SpawnDetached func(argv, env []string, logPath string) error
	// Exec is the build hop: replace this process. It only returns on failure.
	Exec func(path string, argv, env []string) error
	// Sleep is the poll wait on the wall clock, cut short by a done ctx.
	Sleep func(ctx context.Context, d time.Duration) error
}

// Default wires the real tmux and aeye reads. Each aeye call takes the ctx of
// its caller, so a killed worker never leaves a `timeout 60 aeye` behind it.
func Default() Probes {
	return Probes{
		Tmux: tmux.Exec{},
		AeyeHelp: func(ctx context.Context) (string, error) {
			out, err := exec.CommandContext(ctx, "timeout", "10", "aeye", "--help").Output()
			return string(out), err
		},
		AeyePublish: func(ctx context.Context, file, pane string, open bool) error {
			args := []string{"timeout", "60", "aeye", "publish-diagram", file, "--pane", pane}
			if open {
				args = append(args, "--open")
			}
			return exec.CommandContext(ctx, args[0], args[1:]...).Run()
		},
		Resvg:         resvg,
		InstalledCrew: InstalledCrew,
		SpawnDetached: SpawnDetached,
		Exec: func(path string, argv, env []string) error {
			return syscall.Exec(path, argv, env)
		},
		Sleep: func(ctx context.Context, d time.Duration) error {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-t.C:
				return nil
			}
		},
	}
}

// resvgTimeout bounds one resvg run so a hung one cannot hold the loop.
const resvgTimeout = 30 * time.Second

// svgRootRe is the root element's opening tag.
var svgRootRe = regexp.MustCompile(`<svg\b[^>]*>`)

var (
	svgWidthRe  = regexp.MustCompile(`\swidth="[^"]*"`)
	svgHeightRe = regexp.MustCompile(`\sheight="[^"]*"`)
)

// sizeSVG sets the root element's width and height to w x h pixels and keeps
// its viewBox, so resvg fits the drawing into that box.
func sizeSVG(svg []byte, w, h int) []byte {
	m := svgRootRe.FindIndex(svg)
	if m == nil {
		return svg
	}
	tag := svgWidthRe.ReplaceAll(svg[m[0]:m[1]], []byte(fmt.Sprintf(` width="%dpx"`, w)))
	tag = svgHeightRe.ReplaceAll(tag, []byte(fmt.Sprintf(` height="%dpx"`, h)))
	return slices.Concat(svg[:m[0]], tag, svg[m[1]:])
}

func resvg(ctx context.Context, svg []byte, w, h int) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, resvgTimeout)
	defer cancel()
	var args []string
	if fonts := os.Getenv("AEYE_D2_FONT_DIR"); fonts != "" {
		args = append(args, "--skip-system-fonts", "--use-fonts-dir", fonts)
	}
	cmd := exec.CommandContext(ctx, "resvg", append(args, "-", "-c")...)
	cmd.Stdin = bytes.NewReader(sizeSVG(svg, w, h))
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return nil, fmt.Errorf("resvg: %w: %s", err, msg)
		}
		return nil, fmt.Errorf("resvg: %w", err)
	}
	return stdout.Bytes(), nil
}

// rolePanes is the stdout of `tmux list-panes -a -F` with rolePaneFormat. A
// tmux failure is the arm's `|| true`: no rows.
func (o Options) rolePanes(ctx context.Context) string {
	return tmux.Output(ctx, o.Probes.Tmux, "list-panes", "-a", "-F", rolePaneFormat)
}

// detectOrientation queries tmux for the aeye carousel pane in pane's window
// and chooses landscape when its pixel width exceeds its pixel height. Missing
// or non-positive cell sizes fall back to 1:2; missing pane, tmux errors, or no
// aeye pane fall back to portrait.
func detectOrientation(ctx context.Context, tc tmux.Client, pane string) orientation {
	if pane == "" || tc == nil {
		return orientPortrait
	}
	out := tmux.Output(ctx, tc, "list-panes", "-t", pane, "-F",
		"#{pane_current_command}|#{pane_width}|#{pane_height}|#{window_cell_width}|#{window_cell_height}")
	if out == "" {
		return orientPortrait
	}
	for line := range strings.SplitSeq(out, "\n") {
		fields := strings.Split(line, "|")
		if len(fields) < 3 || fields[0] != "aeye" {
			continue
		}
		w, errW := strconv.Atoi(fields[1])
		h, errH := strconv.Atoi(fields[2])
		if errW != nil || errH != nil || w <= 0 || h <= 0 {
			continue
		}
		cellW, cellH := 1, 2
		if len(fields) >= 5 {
			cw, errCW := strconv.Atoi(fields[3])
			ch, errCH := strconv.Atoi(fields[4])
			if errCW == nil && errCH == nil && cw > 0 && ch > 0 {
				cellW, cellH = cw, ch
			}
		}
		if w*cellW > h*cellH {
			return orientLandscape
		}
		return orientPortrait
	}
	return orientPortrait
}

func resolveOrientation(ctx context.Context, o Options, cdir string, req orientation) orientation {
	if req == orientPortrait || req == orientLandscape {
		return req
	}
	pane := record(cdir, filePane)
	if !paneIDRe.MatchString(pane) {
		pane = ""
	}
	return detectOrientation(ctx, o.Probes.Tmux, pane)
}

const (
	// settleWindow is how long SpawnDetached watches a new child for an early
	// death before leaving it to run.
	settleWindow = 400 * time.Millisecond
	// maxLogBytes is the size past which a spawn starts the log afresh, so the
	// append-only log stays bounded across spawns.
	maxLogBytes = 256 << 10
	// tailLines and tailBytes bound the log excerpt in a failed spawn's error.
	tailLines = 10
	tailBytes = 2048
)

// SpawnDetached starts argv in its own session, so the daemon has no
// controlling terminal and outlives whoever started it, with stdout and stderr
// appended to logPath so a failure is not lost. A child that exits non-zero or
// by signal within settleWindow is an error carrying the log's tail; one that
// exits 0 there is success (a renderer that finds the lock held exits 0 by
// design); one still running afterwards is left to run and reaped in the
// background.
func SpawnDetached(argv, env []string, logPath string) error {
	return spawnDetached(argv, env, logPath, settleWindow)
}

// spawnDetached carries SpawnDetached's body with the settle window as a parameter.
func spawnDetached(argv, env []string, logPath string, settle time.Duration) error {
	in, err := os.Open(os.DevNull)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	flags := os.O_APPEND | os.O_CREATE | os.O_WRONLY
	if st, err := os.Stat(logPath); err == nil && st.Size() > maxLogBytes {
		flags = os.O_TRUNC | os.O_CREATE | os.O_WRONLY
	}
	log, err := os.OpenFile(logPath, flags, 0o644)
	if err != nil {
		return err
	}
	defer func() { _ = log.Close() }()
	off, err := log.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t := time.NewTimer(settle)
	defer t.Stop()
	select {
	case err := <-done:
		if err == nil {
			return nil
		}
		if tail := logTail(logPath, off); tail != "" {
			return fmt.Errorf("renderer exited early: %w: %s", err, tail)
		}
		return fmt.Errorf("renderer exited early: %w", err)
	case <-t.C:
		return nil
	}
}

// logTail is the last few lines the log gained past off, bounded in lines and
// bytes; earlier runs' output is not this child's.
func logTail(path string, off int64) string {
	b, err := os.ReadFile(path)
	if err != nil || int64(len(b)) <= off {
		return ""
	}
	b = b[off:]
	if len(b) > tailBytes {
		b = b[len(b)-tailBytes:]
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) > tailLines {
		lines = lines[len(lines)-tailLines:]
	}
	return strings.Join(lines, "\n")
}
