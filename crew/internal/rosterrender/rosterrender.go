package rosterrender

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/noamsto/dispatcher/crew/internal/ascii"
	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/clock"
	"github.com/noamsto/dispatcher/crew/internal/entry"
	"github.com/noamsto/dispatcher/crew/internal/gh"
	"github.com/noamsto/dispatcher/crew/internal/git"
	"github.com/noamsto/dispatcher/crew/internal/proc"
	"github.com/noamsto/dispatcher/crew/internal/repos"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

const (
	exitOK      = 0
	exitFailure = 1
	exitUsage   = 64
)

// Options is everything Run reads beyond the bus.
type Options struct {
	// Probes are the tmux, aeye and process-spawn reads.
	Probes Probes
	// Proc answers whether the dispatcher pane is this process's ancestor.
	Proc proc.Table
	// Git reads the worktree list the row fold resolves `exited` rows from.
	Git git.Client
	// Clock is `_clock_now_f`, which drives the render timers so the suite can
	// force a sweep or a rebuild. The poll interval deliberately stays off it, so
	// a test can never sleep for hours, and `crew roster`'s ages stay on the wall
	// clock because that fold's child read `jq now`.
	Clock  clock.Clock
	Stderr io.Writer // every diagnostic, the arm's and the daemon's own
	// Stdout is where `--map` prints its geometry; the daemon never writes to it.
	Stdout io.Writer
	// RosterDir is $CREW_ROSTER_DIR.
	RosterDir string
	// Self is the build this process was started as — the arm's `readlink -f
	// "$0"`, which for a ported arm is the crew script the delegation exported as
	// CREW_SELF. Unset, the binary this process is running stands in for it.
	Self string
	// Path is $PATH, the walk the installed-crew lookup reads. StartPath is
	// $CREW_RR_START_PATH, the PATH this daemon started with before any wrapper
	// prefix; unset means this process's own PATH is what was recorded.
	StartPath string
	Path      string
	// PID is this process's id.
	PID int
	// Discover lists the repos that may carry the crew's rows; the roster joins
	// each whose bus has one. Nil draws the local bus alone.
	Discover func(stderr io.Writer) []repos.Repo
	// Gh looks up the CI state of open PRs. Nil asks GitHub nothing and draws only
	// the states already cached.
	Gh gh.Client
	// Forged is whether forged is on PATH. When set, refreshCI reads every wanted
	// PR each pass through forged's cache instead of gating on a per-PR TTL file.
	Forged bool
	// BudgetFile is the engine quota cache the header's budget strip reads.
	// Empty draws every engine as unknown.
	BudgetFile string
	// Budget resolves the fleet budget. Nil, or an error, draws it as unknown.
	Budget func(ctx context.Context) (int, error)

	// disc remembers the joined repos and the resolved budget between passes; Run
	// sets it for every mode.
	disc *discovery
}

// wallSec is the arm's `date +%s`, the `now` every pass compares against, and
// wallTime the same clock for the diagram name's local-timezone stamp.
func (o Options) wallSec() int64 { return o.Clock.Now().Unix() }

// clockSec is the arm's `clock_now_f`: the virtual clock when CREW_CLOCK is set.
// The two are deliberately different reads, as they are in the arm — a test drives
// the timers through CREW_CLOCK while `now` stays real.
func (o Options) clockSec() int64 {
	return int64(o.Clock.NowF())
}

// say is the arm's `echo … >&2`: a line its caller cannot act on.
func say(w io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(w, format, args...)
}

// Run is the arm, flag for flag and refusal for refusal. It moves the process to
// the git common dir before anything else resolves a path, so a worktree reaped
// while the daemon lives cannot take the bus down with it.
func Run(ctx context.Context, req Request, paths bus.Paths, o Options) int {
	c, msg, code := check(req)
	if msg != "" {
		say(o.Stderr, "%s\n", msg)
		return code
	}
	o.disc = &discovery{}
	if c.mapMode {
		return runMap(ctx, c, paths, o)
	}
	bc, err := paths.Crew(c.crew)
	if bus.IsRefusal(err) {
		say(o.Stderr, "crew: %v\n", err)
		return exitUsage
	}
	if err != nil {
		say(o.Stderr, "%s\n", errCrewID)
		return exitUsage
	}
	cdir := bc.Dir
	if err := os.MkdirAll(cdir, 0o755); err != nil {
		say(o.Stderr, "crew: roster-render: %v\n", err)
		return exitFailure
	}
	if o.StartPath == "" {
		o.StartPath = o.Path
	}
	// Resolved before the cd, exactly as the arm resolved `_rr_self` before its
	// own: `_rr_target` and every child resolve the bus from here on. A layout-2
	// crew can resolve outside any repo, where there is no common dir to enter;
	// its own dir is durable and always exists.
	dir := paths.Common
	if bc.Layout == 2 {
		dir = cdir
	}
	if err := os.Chdir(dir); err != nil {
		say(o.Stderr, "crew: roster-render: %v\n", err)
		return exitFailure
	}

	// The pane record is written before any lock, so a new dispatcher pane
	// retargets a renderer that is already running. Anchor, never discover.
	if c.pane != "" {
		panePID, err := o.Probes.Tmux.Run(ctx, "display-message", "-p", "-t", c.pane, "#{pane_pid}")
		if err == nil && panePIDMatches(c.pane, panePID) && proc.IsAncestor(o.Proc, pidOf(panePID)) {
			_ = put(filepath.Join(cdir, filePane), c.pane+"\n", o.Stderr)
		} else {
			say(o.Stderr,
				"crew: roster-render: --pane '%s' is not this caller's pane — ignored\n", c.pane)
		}
	}

	// What the daemon, and every later build hop, is started with: the arm's
	// `rr_daemon_args`, --crew first.
	daemon := []string{"--crew", c.crew, "--interval", c.intervalText, "--quiet", c.quietText}
	if c.noOpen {
		daemon = append(daemon, "--no-open")
	}
	if c.cardsOnly {
		daemon = append(daemon, "--cards-only")
	}
	if c.orientText != "" {
		daemon = append(daemon, "--orientation", c.orient.String())
	}

	switch {
	case c.detach:
		// The pane was validated above and the daemon reads it back from the
		// record, because a detached child can be reparented before it thinks
		// about ancestry. Returns as soon as the child is started.
		env := append(envFor(o.StartPath, o.Self), "CREW_ID="+c.crew)
		if err := o.Probes.SpawnDetached(detachArgv(o.Self, daemon), env, filepath.Join(cdir, "roster-render.log")); err != nil {
			say(o.Stderr, "crew: roster-render: %v\n", err)
			return exitFailure
		}
		return exitOK
	case c.once:
		// `_rr_pass` with no role argument lists them itself.
		roles := roleRows(o.rolePanes(ctx), paths.Dir, c.crew)
		if _, _, _, err := passOrient(ctx, o, paths, cdir, c.crew, c.noOpen, roles, c.orient, false); err != nil {
			say(o.Stderr, "crew: roster-render: %v\n", err)
			return exitFailure
		}
		return exitOK
	default:
		return o.daemon(ctx, paths, cdir, c, daemon)
	}
}

// mapOut is `--map`'s stdout: the image's size, where it is, and each worker card
// in layout order, which is the keyboard order.
type mapOut struct {
	V       int         `json:"v"`
	W       int         `json:"w"`
	H       int         `json:"h"`
	PNG     string      `json:"png"`
	Planets []mapPlanet `json:"planets"`
	// View is the window actually drawn, after clamping.
	View mapView `json:"view"`
	// Frames lists every animation frame, the first being PNG, and PeriodMS the
	// loop's length (the LCM of the SVG's animation durations, capped at 4000
	// ms); both are absent when nothing animates. The frame count is the
	// requested one scaled with the period (framesFor).
	Frames   []string `json:"frames,omitempty"`
	PeriodMS int      `json:"period_ms,omitempty"`
}

// mapView is the echoed view window: zoom, the centre as canvas fractions and
// the window's size as canvas fractions.
type mapView struct {
	Zoom float64 `json:"zoom"`
	FX   float64 `json:"fx"`
	FY   float64 `json:"fy"`
	FW   float64 `json:"fw"`
	FH   float64 `json:"fh"`
}

// baseLoopMS is the loop the requested frame count is for; a longer loop gets
// proportionally more frames, so motion keeps its pace, up to maxSampledFrames.
// --frames stays capped at maxFrames: the scaled count is internal and the
// viewer reads len(frames).
const baseLoopMS, maxSampledFrames = 1800, 32

// framesFor is how many frames to sample for a loop of periodMS when
// requested frames were asked for: never fewer than requested.
func framesFor(requested, periodMS int) int {
	return min(max(requested, (requested*periodMS+baseLoopMS-1)/baseLoopMS), maxSampledFrames)
}

// renderFrames rasterizes n samples of the animated svg across one period in
// parallel, at most maxParallelFrames at a time, and returns them only if every
// one succeeded.
func renderFrames(ctx context.Context, o Options, svg string, period int, crop *viewState, w, h, n int) ([][]byte, error) {
	const maxParallelFrames = 4
	pngs := make([][]byte, n)
	errs := make([]error, n)
	sem := make(chan struct{}, maxParallelFrames)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			frame := sampleSMIL(svg, float64(period)*float64(i)/float64(n))
			if crop != nil {
				frame = cropSVG(frame, *crop)
			}
			pngs[i], errs[i] = o.Probes.Resvg(ctx, []byte(frame), w, h)
		}()
	}
	wg.Wait()
	return pngs, errors.Join(errs...)
}

// framePath is where animation frame i lives: next to out, which is frame 0.
func framePath(out string, i int) string {
	if i == 0 {
		return out
	}
	return fmt.Sprintf("%s.%d.png", strings.TrimSuffix(out, ".png"), i)
}

// runMap is one render of the crew's tree to a PNG, with the worker cards' places
// on stdout. It runs before the crew dir or the working directory is touched
// and writes nothing but the PNG: no lock, no records, no publish, and the slot
// sequence is read but not saved, so the daemon's own diagram keeps its places.
// It never asks GitHub either, so it draws the CI states the daemon cached.
func runMap(ctx context.Context, c call, paths bus.Paths, o Options) int {
	o.Gh = nil
	fail := func(err error) int {
		say(o.Stderr, "crew: roster-render: %v\n", err)
		return exitFailure
	}
	out, err := filepath.Abs(c.out)
	if err != nil {
		return fail(err)
	}
	bc, err := paths.Crew(c.crew)
	if err != nil {
		say(o.Stderr, "%s\n", errCrewID)
		return exitUsage
	}
	fr, err := buildFrame(ctx, o, paths, bc.Dir, c.crew, roleRows(o.rolePanes(ctx), paths.Dir, c.crew), false)
	if err != nil {
		return fail(err)
	}
	orient := c.orient
	if orient == orientAuto {
		if c.pxW >= c.pxH {
			orient = orientLandscape
		} else {
			orient = orientPortrait
		}
	}
	g := layoutTreeFor(fr.b, orient)
	hdr := headerInfo{crew: c.crew}
	sel := selection{branch: c.selectBranch, repo: c.selectRepo}
	v := viewWindow(g.W, g.H, c.pxW, c.pxH, c.zoom, c.fx, c.fy)
	var crop *viewState
	planets := mapGeometry(fr.b, g, c.pxW, c.pxH)
	if c.zoom != 1 || c.centred {
		crop = &v
		planets = mapGeometryView(fr.b, g, c.pxW, v)
	}
	mo := mapOut{
		V: 1, W: c.pxW, H: c.pxH, PNG: out, Planets: planets,
		View: mapView{Zoom: c.zoom, FX: round4(v.fx), FY: round4(v.fy), FW: round4(v.fw), FH: round4(v.fh)},
	}
	svg := renderTreeSVG(fr.b, g, hdr, sel)
	var pngs [][]byte
	if period := smilPeriodMS(svg); c.frames > 0 && period > 0 {
		pngs, err = renderFrames(ctx, o, svg, period, crop, c.pxW, c.pxH, framesFor(c.frames, period))
		for i := range pngs {
			mo.Frames = append(mo.Frames, framePath(out, i))
		}
		mo.PeriodMS = period
	} else {
		if crop != nil {
			svg = cropSVG(svg, *crop)
		}
		var png []byte
		if png, err = o.Probes.Resvg(ctx, []byte(svg), c.pxW, c.pxH); err == nil {
			pngs = [][]byte{png}
		}
	}
	if err != nil {
		return fail(err)
	}
	for i, png := range pngs {
		if err := put(framePath(out, i), string(png), io.Discard); err != nil {
			for j := range i {
				_ = os.Remove(framePath(out, j))
			}
			return fail(err)
		}
	}
	data, err := json.Marshal(mo)
	if err != nil {
		return fail(err)
	}
	say(o.Stdout, "%s\n", data)
	return exitOK
}

// detachArgv names the entry the detached daemon re-enters. A worker entered
// directly, with no entry in front of it, starts its own binary instead.
func detachArgv(self string, daemon []string) []string {
	if self == "" {
		if exe, err := os.Executable(); err == nil {
			return append([]string{exe, "roster-render"}, daemon...)
		}
		self = "crew"
	}
	return entry.EntryArgv(self, append([]string{"roster-render"}, daemon...)...)
}

// panePIDRe is the arm's `^%[0-9]+$`: a pane id, not a window or session target.
var paneIDRe = regexp.MustCompile(`\A%[0-9]+\z`)

// panePIDMatches is the shape check on both the target and the pid read from it.
func panePIDMatches(pane, pid string) bool {
	return paneIDRe.MatchString(pane) && ascii.IsDigits(strings.TrimSpace(pid))
}

// pidOf is the numeric read the ancestry check takes.
func pidOf(pid string) int {
	n, _ := strconv.Atoi(strings.TrimSpace(pid))
	return n
}
