package rosterrender

import "math"

// mapPlanet is one worker card of the map in pixels of the rendered PNG, y
// down. hw and hh are the half extents of its card; r is the circle around it,
// for readers that predate the rectangle.
type mapPlanet struct {
	Branch string `json:"branch"`
	Name   string `json:"name"`
	Repo   string `json:"repo,omitempty"`
	// Home marks a worker from the bus the renderer was run in; set only when
	// the drawn workers span more than one repo, as Repo is.
	Home bool    `json:"home,omitempty"`
	Cx   float64 `json:"cx"`
	Cy   float64 `json:"cy"`
	HW   float64 `json:"hw"`
	HH   float64 `json:"hh"`
	R    float64 `json:"r"`
	// FX and FY are the card's centre as fractions of the whole canvas, whatever
	// the view.
	FX float64 `json:"fx"`
	FY float64 `json:"fy"`
}

// mapGeometry places every worker card of t, laid out by g, in a pngW x
// pngH image of its svg, in layout order. The viewBox is exactly the canvas,
// which resvg scales to fit the image and centres. Holds and queued tasks have
// no worker to select, so they are left out.
func mapGeometry(t tree, g treeGeom, pngW, pngH int) []mapPlanet {
	s := min(float64(pngW)/g.W, float64(pngH)/g.H)
	return placeCards(t, g, s, (float64(pngW)-g.W*s)/2, (float64(pngH)-g.H*s)/2)
}

// mapGeometryView is mapGeometry for an image of just the window v: cards are
// placed in the cropped image, so one outside the window lies outside it.
func mapGeometryView(t tree, g treeGeom, pngW int, v viewState) []mapPlanet {
	s := float64(pngW) / v.w
	return placeCards(t, g, s, -v.x*s, -v.y*s)
}

// placeCards puts canvas point (x, y) at (ox+x*s, oy+y*s) in the image.
func placeCards(t tree, g treeGeom, s, ox, oy float64) []mapPlanet {
	workers := t.workers()
	repos := map[string]bool{}
	for _, n := range workers {
		repos[n.p.repo] = true
	}
	out := []mapPlanet{}
	for i, c := range g.cards {
		p := workers[i].p
		mp := mapPlanet{Branch: p.branch, Name: p.name}
		if len(repos) > 1 {
			mp.Repo, mp.Home = p.repoLabel, p.home
		}
		hw, hh := c.r.w/2, c.r.h/2
		mp.Cx, mp.Cy = round2(ox+(c.r.x+hw)*s), round2(oy+(c.r.y+hh)*s)
		mp.HW, mp.HH, mp.R = round2(hw*s), round2(hh*s), round2(math.Hypot(hw, hh)*s)
		mp.FX, mp.FY = round4((c.r.x+hw)/g.W), round4((c.r.y+hh)/g.H)
		out = append(out, mp)
	}
	return out
}

func round4(v float64) float64 { return math.Round(v*10000) / 10000 }

func round2(v float64) float64 { return math.Round(v*100) / 100 }
