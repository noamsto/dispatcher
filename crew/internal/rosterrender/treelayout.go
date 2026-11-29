package rosterrender

import (
	"fmt"
	"strconv"
	"strings"
)

// The canvas is fixed; the height grows with the roster.
const (
	canvasW = 1600.0
	hdrH    = 72.0

	dispW = 200.0
	dispH = 46.0

	treeCardW, treeCardH       = 230.0, 90.0
	treeGapX, treeGapY         = 22.0, 50.0
	treeChipGap, treeChipH     = 8.0, 22.0
	treeChipPitch              = 28.0
	treeStackGap               = 44.0
	compactCardW, compactCardH = 212.0, 68.0
	compactGapX, compactGapY   = 16.0, 44.0
	compactChipH               = 20.0
	compactChipPitch           = 24.0
	compactStackGap            = 30.0
	waitTreeH, waitCompactH    = 72.0, 60.0

	groupPad    = 50.0 // a group box's width beyond its columns
	groupGap    = 24.0
	groupMargin = 30.0
	groupMaxCol = 6
	laneX       = 14.0 // the left lane the connectors of lower bands run down
	bandGap     = 48.0
	maxChips    = 6
	busRise     = 22.0 // a row's bus above its cards
)

type edgeKind int

const (
	edgeRow   edgeKind = iota // a row's full connector from its trunk's start
	edgeDrop                  // bus down to a worker card (card) or a waiting card (wait)
	edgeGroup                 // dispatcher to a group box
	edgeSpine                 // a worker's role chips
)

// edgeGeom is one connector. card and wait are -1 unless the edge leads to
// that worker or waiting card; row is the row's number for edgeRow.
type edgeGeom struct {
	kind       edgeKind
	d          string
	card, wait int
	row        int
	dim        bool // a connector to the waiting group
}

// rowGeom is one row of cards: its connector starts at from, runs along the
// trunk to bus and across to the last card's centre.
type rowGeom struct {
	from   point
	bus    float64
	lastCx float64
}

type point struct{ x, y float64 }

type chipGeom struct {
	r       rect
	label   string
	size    float64
	working bool
	more    bool
}

type treeCardGeom struct {
	n       *node
	r       rect
	compact bool
	chips   []chipGeom
}

type waitGeom struct {
	w *waitNode
	r rect
}

type stackGeom struct {
	x, y1, y2 float64
	label     string
}

type groupGeom struct {
	r             rect
	title, counts string
	waiting       bool
}

// treeGeom is every rectangle and connector of a tree. cards follows
// tree.workers().
type treeGeom struct {
	W, H      float64
	hdr, disp rect
	waitLabel point // the tree mode's caption over its waiting cards; zero when none
	groups    []groupGeom
	cards     []treeCardGeom
	waits     []waitGeom
	edges     []edgeGeom
	rows      []rowGeom
	stacks    []stackGeom
}

type layouter struct {
	t *tree
	g treeGeom
}

// unit is one grid cell: a root worker with its roles and stacked chain, or a
// waiting card. place draws it at x, y and says what it put there.
type unit struct {
	h     float64
	place func(x, y float64) edgeGeom
}

// layoutTree places the header, the dispatcher and every card on the fixed
// canvas.
func layoutTree(t tree) treeGeom {
	l := &layouter{t: &t}
	g := &l.g
	g.W = canvasW
	g.hdr = rect{0, 0, canvasW, hdrH}
	g.H = hdrH
	if len(t.groups) == 0 && len(t.waiting) == 0 {
		return *g
	}
	dy := hdrH + 22
	g.disp = rect{(canvasW - dispW) / 2, dy, dispW, dispH}
	if t.mode == modeRepos {
		l.repos()
	} else {
		l.single()
	}
	return l.g
}

func (l *layouter) single() {
	g := &l.g
	from := point{g.disp.x, g.disp.y + dispH/2}
	const trunk, x0 = 18.0, 40.0
	end := g.disp.y + dispH
	var units []unit
	for _, grp := range l.t.groups {
		for _, r := range grp.roots {
			units = append(units, l.treeUnit(r))
		}
	}
	if len(units) > 0 {
		end = l.grid(units, x0, end+60, canvasW-2*x0, treeCardW, treeGapX, treeGapY, from, trunk)
	}
	if units := l.waitUnits(waitTreeH); len(units) > 0 {
		g.waitLabel = point{x0, end + 44}
		end = l.grid(units, x0, end+44+40, canvasW-2*x0, treeCardW, treeGapX, treeGapY, from, trunk)
	}
	g.H = end + 36
}

// grid lays units into rows of equal-width cells. Each row has its own
// connector from `from` along the trunk, drawn identically for every row.
func (l *layouter) grid(units []unit, x0, y0, avail, cw, gapX, gapY float64, from point, trunk float64) float64 {
	g := &l.g
	perRow := max(1, int((avail+gapX)/(cw+gapX)))
	y := y0
	for i := 0; i < len(units); i += perRow {
		row := units[i:min(i+perRow, len(units))]
		rowH := 0.0
		for _, u := range row {
			rowH = max(rowH, u.h)
		}
		bus := y - busRise
		lastCx := x0 + float64(len(row)-1)*(cw+gapX) + cw/2
		g.rows = append(g.rows, rowGeom{from, bus, lastCx})
		var d string
		if from.x == trunk {
			d = fmt.Sprintf("M%s,%s V%s H%s", fmtNum(from.x), fmtNum(from.y), fmtNum(bus), fmtNum(lastCx))
		} else {
			d = fmt.Sprintf("M%s,%s H%s V%s H%s", fmtNum(from.x), fmtNum(from.y), fmtNum(trunk), fmtNum(bus), fmtNum(lastCx))
		}
		g.edges = append(g.edges, edgeGeom{kind: edgeRow, d: d, card: -1, wait: -1, row: len(g.rows) - 1})
		for j, u := range row {
			x := x0 + float64(j)*(cw+gapX)
			e := u.place(x, y)
			e.d = fmt.Sprintf("M%s,%s V%s", fmtNum(x+cw/2), fmtNum(bus), fmtNum(y))
			g.edges = append(g.edges, e)
		}
		y += rowH + gapY
	}
	return y - gapY
}

func (l *layouter) waitUnits(h float64) []unit {
	cw := treeCardW
	if l.t.mode == modeRepos {
		cw = compactCardW
	}
	var us []unit
	for i := range l.t.waiting {
		us = append(us, unit{h, func(x, y float64) edgeGeom {
			l.g.waits = append(l.g.waits, waitGeom{&l.t.waiting[i], rect{x, y, cw, h}})
			return edgeGeom{kind: edgeDrop, card: -1, wait: len(l.g.waits) - 1}
		}})
	}
	return us
}

func (l *layouter) treeUnit(n *node) unit {
	return unit{treeH(n), func(x, y float64) edgeGeom {
		return edgeGeom{kind: edgeDrop, card: l.placeTree(n, x, y), wait: -1}
	}}
}

func (l *layouter) compactUnit(n *node) unit {
	return unit{compactH(n), func(x, y float64) edgeGeom {
		return edgeGeom{kind: edgeDrop, card: l.placeCompact(n, x, y), wait: -1}
	}}
}

// roleChip is one role pane's chip text; the last of an overlong list is `+N
// more`.
type roleChip struct {
	label   string
	working bool
	more    bool
}

func roleChips(p planet) []roleChip {
	var out []roleChip
	for i, m := range p.moons {
		if i == maxChips-1 && len(p.moons) > maxChips {
			out = append(out, roleChip{label: "+" + strconv.Itoa(len(p.moons)-maxChips+1) + " more", more: true})
			break
		}
		out = append(out, roleChip{label: clean(m.role), working: m.working})
	}
	return out
}

func treeH(n *node) float64 {
	h := treeCardH
	if rs := roleChips(n.p); len(rs) > 0 {
		h += treeChipGap + float64(len(rs))*treeChipPitch
	}
	for _, k := range n.kids {
		h += treeStackGap + treeH(k)
	}
	return h
}

func (l *layouter) placeTree(n *node, x, y float64) int {
	g := &l.g
	idx := len(g.cards)
	g.cards = append(g.cards, treeCardGeom{n: n, r: rect{x, y, treeCardW, treeCardH}})
	by := y + treeCardH
	if rs := roleChips(n.p); len(rs) > 0 {
		spine := x + 16
		last := by + treeChipGap + float64(len(rs)-1)*treeChipPitch + treeChipH/2
		g.edges = append(g.edges, edgeGeom{kind: edgeSpine, d: fmt.Sprintf("M%s,%s V%s", fmtNum(spine), fmtNum(by), fmtNum(last)), card: -1, wait: -1})
		const size = 11.5
		w := treeCardW - 28 - 34
		for i, r := range rs {
			cy := by + treeChipGap + float64(i)*treeChipPitch
			g.edges = append(g.edges, edgeGeom{kind: edgeSpine, d: fmt.Sprintf("M%s,%s H%s", fmtNum(spine), fmtNum(cy+treeChipH/2), fmtNum(x+28)), card: -1, wait: -1})
			g.cards[idx].chips = append(g.cards[idx].chips, chipGeom{
				r: rect{x + 28, cy, w, treeChipH}, label: truncAt(r.label, w-treeChipH/2-16, size), size: size, working: r.working, more: r.more,
			})
		}
		by += treeChipGap + float64(len(rs))*treeChipPitch
	}
	for _, k := range n.kids {
		g.stacks = append(g.stacks, stackGeom{x + treeCardW - 16, y + treeCardH, by + treeStackGap, stackLabel(k)})
		l.placeTree(k, x, by+treeStackGap)
		by += treeStackGap + treeH(k)
	}
	return idx
}

func stackLabel(k *node) string { return "stacked " + k.on }

// chipRows wraps the role chips into rows of at most maxw.
func chipRows(p planet, cw float64) [][]chipGeom {
	const size = 10.5
	var rows [][]chipGeom
	var cur []chipGeom
	used := 0.0
	for _, r := range roleChips(p) {
		label := truncAt(r.label, cw-60, size)
		c := chipGeom{r: rect{0, 0, textWidthAt(label, size) + compactChipH + 10, compactChipH}, label: label, size: size, working: r.working, more: r.more}
		if len(cur) > 0 && used+c.r.w+6 > cw-34 {
			rows = append(rows, cur)
			cur, used = nil, 0
		}
		cur = append(cur, c)
		used += c.r.w + 6
	}
	if len(cur) > 0 {
		rows = append(rows, cur)
	}
	return rows
}

func compactH(n *node) float64 {
	h := compactCardH
	if rows := chipRows(n.p, compactCardW); len(rows) > 0 {
		h += 6 + float64(len(rows))*compactChipPitch
	}
	for _, k := range n.kids {
		h += compactStackGap + compactH(k)
	}
	return h
}

func (l *layouter) placeCompact(n *node, x, y float64) int {
	g := &l.g
	idx := len(g.cards)
	g.cards = append(g.cards, treeCardGeom{n: n, r: rect{x, y, compactCardW, compactCardH}, compact: true})
	by := y + compactCardH
	if rows := chipRows(n.p, compactCardW); len(rows) > 0 {
		for i, row := range rows {
			cx := x + 8
			for _, c := range row {
				c.r.x, c.r.y = cx, by+6+float64(i)*compactChipPitch
				g.cards[idx].chips = append(g.cards[idx].chips, c)
				cx += c.r.w + 6
			}
		}
		by += 6 + float64(len(rows))*compactChipPitch
	}
	for _, k := range n.kids {
		g.stacks = append(g.stacks, stackGeom{x + compactCardW - 14, y + compactCardH, by + compactStackGap, stackLabel(k)})
		l.placeCompact(k, x, by+compactStackGap)
		by += compactStackGap + compactH(k)
	}
	return idx
}

type boxSpec struct {
	title, counts string
	waiting       bool
	units         []unit
}

// allocCols splits total columns across groups by unit count, one column
// minimum and groupMaxCol maximum.
func allocCols(units []int, total int) []int {
	cols := make([]int, len(units))
	for i := range cols {
		cols[i] = 1
	}
	for rem := total - len(units); rem > 0; rem-- {
		best, bestScore := -1, 0.0
		for i, n := range units {
			if cols[i] >= min(n, groupMaxCol) {
				continue
			}
			if sc := float64(n) / float64(cols[i]); sc > bestScore {
				best, bestScore = i, sc
			}
		}
		if best < 0 {
			break
		}
		cols[best]++
	}
	return cols
}

func groupCounts(grp group) string {
	var n [4]int
	failed := 0
	var walk func(*node)
	walk = func(x *node) {
		switch x.p.class {
		case classWorking:
			n[0]++
		case classBlocked:
			n[1]++
		case classPROpen:
			n[2]++
		default:
			n[3]++
			if x.p.failed {
				failed++
			}
		}
		for _, k := range x.kids {
			walk(k)
		}
	}
	for _, r := range grp.roots {
		walk(r)
	}
	var parts []string
	for i, label := range []string{"working", "blocked", "PR open", "done"} {
		if n[i] > 0 {
			parts = append(parts, strconv.Itoa(n[i])+" "+label)
		}
	}
	if failed > 0 {
		parts = append(parts, strconv.Itoa(failed)+" failed")
	}
	return strings.Join(parts, " · ")
}

func (l *layouter) repos() {
	g := &l.g
	const cw, gapX, usable = compactCardW, compactGapX, canvasW - 2*groupMargin
	var boxes []boxSpec
	for _, grp := range l.t.groups {
		b := boxSpec{title: grp.label, counts: groupCounts(grp)}
		if b.title == "" {
			b.title = grp.repo
		}
		for _, r := range grp.roots {
			b.units = append(b.units, l.compactUnit(r))
		}
		boxes = append(boxes, b)
	}
	if len(l.t.waiting) > 0 {
		held, tasks := 0, 0
		for _, w := range l.t.waiting {
			if w.kind == kindHold {
				held++
			} else {
				tasks++
			}
		}
		boxes = append(boxes, boxSpec{title: "queued and held", counts: strconv.Itoa(held) + " held · " + strconv.Itoa(tasks) + " queued", waiting: true, units: l.waitUnits(waitCompactH)})
	}

	// Bands: as many groups as fit one column wide each.
	width := func(cols int) float64 { return float64(cols)*(cw+gapX) - gapX + groupPad }
	var bands [][]int
	var cur []int
	used := 0.0
	for i := range boxes {
		w := width(1)
		if len(cur) > 0 && used+groupGap+w > usable {
			bands = append(bands, cur)
			cur, used = nil, 0
		}
		if len(cur) > 0 {
			used += groupGap
		}
		cur = append(cur, i)
		used += w
	}
	bands = append(bands, cur)

	dcx := g.disp.x + dispW/2
	dbottom := g.disp.y + dispH
	bus0 := dbottom + 24
	gy := dbottom + 56
	end := gy
	for bi, band := range bands {
		n := float64(len(band))
		total := int((usable - groupGap*(n-1) + gapX*n - groupPad*n) / (cw + gapX))
		counts := make([]int, len(band))
		for k, i := range band {
			counts[k] = len(boxes[i].units)
		}
		cols := allocCols(counts, total)
		first := len(g.groups)
		x := groupMargin
		bandEnd := gy
		var centres []float64
		for k, i := range band {
			b := boxes[i]
			w := width(cols[k])
			g.groups = append(g.groups, groupGeom{r: rect{x, gy, w, 0}, title: b.title, counts: b.counts, waiting: b.waiting})
			from := point{x + 14, gy + 34}
			bandEnd = max(bandEnd, l.grid(b.units, x+30, gy+34+36, float64(cols[k])*(cw+gapX)-gapX, cw, gapX, compactGapY, from, from.x))
			centres = append(centres, x+w/2)
			x += w + groupGap
		}
		bandEnd += 16
		busK := gy - 24
		for k := range band {
			g.groups[first+k].r.h = bandEnd - gy
			d := fmt.Sprintf("M%s,%s V%s H%s V%s", fmtNum(dcx), fmtNum(dbottom), fmtNum(bus0), fmtNum(centres[k]), fmtNum(gy))
			if bi > 0 {
				d = fmt.Sprintf("M%s,%s V%s H%s V%s H%s V%s", fmtNum(dcx), fmtNum(dbottom), fmtNum(bus0), fmtNum(laneX), fmtNum(busK), fmtNum(centres[k]), fmtNum(gy))
			}
			g.edges = append(g.edges, edgeGeom{kind: edgeGroup, d: d, card: -1, wait: -1, dim: g.groups[first+k].waiting})
		}
		end = bandEnd
		gy = bandEnd + bandGap
	}
	g.H = end + 36
}
