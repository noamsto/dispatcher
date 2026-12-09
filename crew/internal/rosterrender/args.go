package rosterrender

import (
	"cmp"
	"fmt"
	"strconv"
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/bus"
)

// The arm's refusals, in its order. Every one is exit 64, like `stream`.
const (
	errInterval     = "crew: --interval must be a positive integer number of seconds"
	errQuiet        = "crew: --quiet must be a non-negative integer number of seconds"
	errLegend       = "crew: --legend must be full, counts or none"
	errCrewRequired = "crew: roster-render: --crew is required"
	errOnceDetach   = "crew: roster-render: --once and --detach are mutually exclusive"
	errCardsOnly    = "crew: roster-render: --cards-only draws nothing: it takes no --once, --pane or --no-open"
	errCrewID       = "crew: invalid crew id — expected only letters, digits, '.', '_' and '-'"
	errOrientation  = "crew: roster-render: --orientation must be auto, portrait or landscape"
)

// The map mode's refusals.
const (
	errMapConflict = "crew: roster-render: --map and %s are mutually exclusive"
	errMapRequires = "crew: roster-render: --map requires %s"
	errMapOnly     = "crew: roster-render: --px, --select, --select-repo, --out, --zoom, --center and --frames need --map"
	errMapPx       = "crew: roster-render: --px must be WxH with each side from 64 to 4096 pixels"
	errMapZoom     = "crew: roster-render: --zoom must be a number from 1 to 16"
	errMapCenter   = "crew: roster-render: --center must be FX,FY with each from 0 to 1"
	errMapFrames   = "crew: roster-render: --frames must be an integer from 2 to 16"
)

const (
	minMapPx = 64
	maxMapPx = 4096

	minZoom, maxZoom     = 1.0, 16.0
	minFrames, maxFrames = 2, 16
)

const (
	defaultInterval = 2
	defaultQuiet    = 1800
)

// legendMode is a --legend value. The board draws no legend, so the value is
// only checked: an older daemon re-execs with its own --legend after a build
// hop, and launchers may still pass one.
type legendMode string

const (
	legendFull   legendMode = "full"
	legendCounts legendMode = "counts"
	legendNone   legendMode = "none"
)

// orientation is a --orientation value.
type orientation int

const (
	orientAuto orientation = iota
	orientPortrait
	orientLandscape
)

func (o orientation) String() string {
	switch o {
	case orientAuto:
		return "auto"
	case orientPortrait:
		return "portrait"
	case orientLandscape:
		return "landscape"
	default:
		return "auto"
	}
}

func parseOrientation(s string) (orientation, bool) {
	switch s {
	case "", "auto":
		return orientAuto, true
	case "portrait":
		return orientPortrait, true
	case "landscape":
		return orientLandscape, true
	default:
		return orientAuto, false
	}
}

// call is one parsed invocation. intervalText and quietText stay the caller's
// bytes as well as their values: they are what `--detach` and the build hop hand
// the daemon, exactly as the arm passed "$rr_interval" and "$rr_quiet".
type call struct {
	crew         string
	intervalText string
	quietText    string
	interval     int64
	quiet        int64
	pane         string
	orient       orientation
	orientText   string
	noOpen, once bool
	detach       bool
	cardsOnly    bool

	mapMode      bool
	pxW, pxH     int
	selectBranch string
	selectRepo   string
	out          string
	// zoom and the centre (canvas fractions) are the view window; centred is
	// whether --center was given. frames is 0 for a still.
	zoom, fx, fy float64
	centred      bool
	frames       int
}

// Request is `crew roster-render`'s flags as the caller typed them. An empty
// string is a flag never passed: a given-empty one is refused before it gets here.
type Request struct {
	Crew, Pane, Interval, Quiet, Legend, Orientation string
	NoOpen, Once, Detach, CardsOnly                  bool
	// Map is the one-shot map render: Px is WxH, Out the PNG's path and Select
	// the branch to ring, narrowed to the repo lane SelectRepo when given.
	Map                         bool
	Px, Select, SelectRepo, Out string
	// Zoom, Center ("FX,FY") and Frames are the map's view window and flow
	// animation frame count.
	Zoom, Center, Frames string
}

// check is the arm's refusals that follow its flag loop, in that order: a
// bad interval beats a missing crew, and a bad legend follows the quiet window. msg is the stderr line and code its status
// when the arguments themselves fail.
func check(r Request) (call, string, int) {
	if r.Map {
		return checkMap(r)
	}
	if r.Px != "" || r.Select != "" || r.SelectRepo != "" || r.Out != "" ||
		r.Zoom != "" || r.Center != "" || r.Frames != "" {
		return call{}, errMapOnly, exitUsage
	}
	c := call{crew: r.Crew, pane: r.Pane, noOpen: r.NoOpen, once: r.Once, detach: r.Detach, cardsOnly: r.CardsOnly}
	// The arm's initialisers: a flag the caller never passed still reaches the
	// daemon with the default's own bytes.
	intervalText, quietText := cmp.Or(r.Interval, strconv.Itoa(defaultInterval)), cmp.Or(r.Quiet, strconv.Itoa(defaultQuiet))
	var interval, quiet int64

	// The arm tests the digits and then the sign, both against the same message.
	var ok bool
	if interval, ok = positive(intervalText); !ok || interval <= 0 {
		return c, errInterval, exitUsage
	}
	// All the arm did with the interval is `sleep "$rr_interval"`, which waits out
	// any value. Here it becomes a time.Duration, and past maxSleepInterval that
	// product wraps negative, turning a bad flag into a loop that hammers tmux with
	// no pause at all. Refusing is the nearest honest answer.
	if interval > maxSleepInterval {
		return c, errInterval, exitUsage
	}
	if quiet, ok = positive(quietText); !ok {
		return c, errQuiet, exitUsage
	}
	if legend := legendMode(cmp.Or(r.Legend, string(legendCounts))); legend != legendFull && legend != legendCounts && legend != legendNone {
		return c, errLegend, exitUsage
	}
	if c.crew == "" {
		return c, errCrewRequired, exitUsage
	}
	if c.once && c.detach {
		return c, errOnceDetach, exitUsage
	}
	if c.cardsOnly && (c.once || c.pane != "" || c.noOpen) {
		return c, errCardsOnly, exitUsage
	}
	// Last, like the arm's `case`, which is bus.ValidCrewID's inverse.
	if !bus.ValidCrewID(c.crew) {
		return c, errCrewID, exitUsage
	}
	orient, ok := parseOrientation(r.Orientation)
	if !ok {
		return c, errOrientation, exitUsage
	}

	c.interval, c.quiet = interval, quiet
	c.intervalText, c.quietText = strconv.FormatInt(interval, 10), strconv.FormatInt(quiet, 10)
	c.orient, c.orientText = orient, r.Orientation
	return c, "", exitOK
}

func checkMap(r Request) (call, string, int) {
	c := call{mapMode: true, crew: r.Crew, selectBranch: r.Select, selectRepo: r.SelectRepo, out: r.Out}
	for _, f := range []struct {
		name string
		set  bool
	}{
		{"--once", r.Once}, {"--detach", r.Detach}, {"--pane", r.Pane != ""},
		{"--no-open", r.NoOpen}, {"--cards-only", r.CardsOnly}, {"--interval", r.Interval != ""}, {"--quiet", r.Quiet != ""},
		{"--legend", r.Legend != ""},
	} {
		if f.set {
			return c, fmt.Sprintf(errMapConflict, f.name), exitUsage
		}
	}
	switch {
	case c.crew == "":
		return c, errCrewRequired, exitUsage
	case !bus.ValidCrewID(c.crew):
		return c, errCrewID, exitUsage
	case r.Px == "":
		return c, fmt.Sprintf(errMapRequires, "--px"), exitUsage
	case c.out == "":
		return c, fmt.Sprintf(errMapRequires, "--out"), exitUsage
	}
	w, h, ok := parsePx(r.Px)
	if !ok {
		return c, errMapPx, exitUsage
	}
	c.pxW, c.pxH = w, h
	c.zoom, c.fx, c.fy = 1, 0.5, 0.5
	if r.Zoom != "" {
		if c.zoom, ok = parseFloatIn(r.Zoom, minZoom, maxZoom); !ok {
			return c, errMapZoom, exitUsage
		}
	}
	if r.Center != "" {
		xs, ys, found := strings.Cut(r.Center, ",")
		var okX, okY bool
		c.fx, okX = parseFloatIn(xs, 0, 1)
		c.fy, okY = parseFloatIn(ys, 0, 1)
		if !found || !okX || !okY {
			return c, errMapCenter, exitUsage
		}
		c.centred = true
	}
	if r.Frames != "" {
		n, ok := positive(r.Frames)
		if !ok || n < minFrames || n > maxFrames {
			return c, errMapFrames, exitUsage
		}
		c.frames = int(n)
	}
	orient, ok := parseOrientation(r.Orientation)
	if !ok {
		return c, errOrientation, exitUsage
	}
	c.orient, c.orientText = orient, r.Orientation
	return c, "", exitOK
}

func parseFloatIn(s string, lo, hi float64) (float64, bool) {
	v, err := strconv.ParseFloat(s, 64)
	return v, err == nil && v >= lo && v <= hi
}

func parsePx(s string) (w, h int, ok bool) {
	ws, hs, found := strings.Cut(s, "x")
	if !found {
		return 0, 0, false
	}
	wn, okW := positive(ws)
	hn, okH := positive(hs)
	if !okW || !okH || min(wn, hn) < minMapPx || max(wn, hn) > maxMapPx {
		return 0, 0, false
	}
	return int(wn), int(hn), true
}

// positive is bash's digit `case` plus the decimal read. A digit string too big for
// an int64 fails bash's `[ "$v" -gt 0 ]` the way a non-digit does — `[` reports
// "integer expression expected", and the arm's `||` refused with its own message —
// so it is refused rather than clamped to a bound.
func positive(s string) (int64, bool) {
	if s == "" {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}
