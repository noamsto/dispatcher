package rosterrender

import (
	"fmt"
	"regexp"
	"strings"
)

// viewState is the window of the canvas a zoomed map shows, in canvas units
// (x, y, w, h), and the same view echoed as canvas fractions: its centre fx, fy
// and its size fw, fh.
type viewState struct {
	x, y, w, h     float64
	fx, fy, fw, fh float64
}

// viewWindow is the part of a gW x gH canvas that fills a pxW x pxH image at
// zoom, centred on the fractions fx, fy. Zoom 1 is the fit box resvg draws
// the whole canvas in. The centre is clamped so the window stays inside the
// canvas; an axis the window covers is pinned to the middle.
func viewWindow(gW, gH float64, pxW, pxH int, zoom, fx, fy float64) viewState {
	s := min(float64(pxW)/gW, float64(pxH)/gH) * zoom
	v := viewState{w: float64(pxW) / s, h: float64(pxH) / s}
	v.fw, v.fh = v.w/gW, v.h/gH
	v.fx, v.x = clampAxis(fx, v.fw, gW)
	v.fy, v.y = clampAxis(fy, v.fh, gH)
	return v
}

// clampAxis returns the centre fraction and window origin on one axis for a
// window of frac of the canvas length.
func clampAxis(centre, frac, length float64) (float64, float64) {
	if frac >= 1 {
		return 0.5, (length - frac*length) / 2
	}
	centre = min(max(centre, frac/2), 1-frac/2)
	return centre, (centre - frac/2) * length
}

var viewBoxRe = regexp.MustCompile(`viewBox="[^"]*"`)

// cropSVG points the root's viewBox at the window, so the rasterizer draws just
// that part at full size.
func cropSVG(svg string, v viewState) string {
	box := fmt.Sprintf(`viewBox="%s %s %s %s"`, fmtNum(v.x), fmtNum(v.y), fmtNum(v.w), fmtNum(v.h))
	loc := viewBoxRe.FindStringIndex(svg)
	if loc == nil {
		return svg
	}
	var b strings.Builder
	b.WriteString(svg[:loc[0]])
	b.WriteString(box)
	b.WriteString(svg[loc[1]:])
	return b.String()
}
