package rosterrender

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

type layoutMetrics struct {
	canvasW      float64
	hdrPad       float64
	hdrBaseH     float64
	dispW        float64
	dispH        float64
	treeCardW    float64
	treeCardH    float64
	treeGapX     float64
	treeGapY     float64
	compactCardW float64
	compactCardH float64
	compactGapX  float64
	compactGapY  float64
	waitTreeH    float64
	waitCompactH float64
	groupPad     float64
	groupGap     float64
	groupMargin  float64
	bandGap      float64
	groupMaxCol  int
	stackGroups  bool
}

func metricsFor(orient orientation) layoutMetrics {
	if orient == orientLandscape {
		return layoutMetrics{
			canvasW:      1120.0,
			hdrPad:       30.0,
			hdrBaseH:     84.0,
			dispW:        240.0,
			dispH:        52.0,
			treeCardW:    252.0,
			treeCardH:    114.0,
			treeGapX:     16.0,
			treeGapY:     44.0,
			compactCardW: 236.0,
			compactCardH: 96.0,
			compactGapX:  14.0,
			compactGapY:  38.0,
			waitTreeH:    82.0,
			waitCompactH: 74.0,
			groupPad:     40.0,
			groupGap:     20.0,
			groupMargin:  24.0,
			bandGap:      40.0,
			groupMaxCol:  6,
			stackGroups:  false,
		}
	}
	return layoutMetrics{
		canvasW:      760.0,
		hdrPad:       24.0,
		hdrBaseH:     86.0,
		dispW:        240.0,
		dispH:        52.0,
		treeCardW:    336.0,
		treeCardH:    106.0,
		treeGapX:     24.0,
		treeGapY:     30.0,
		compactCardW: 324.0,
		compactCardH: 88.0,
		compactGapX:  16.0,
		compactGapY:  26.0,
		waitTreeH:    70.0,
		waitCompactH: 66.0,
		groupPad:     48.0,
		groupGap:     20.0,
		groupMargin:  24.0,
		bandGap:      20.0,
		groupMaxCol:  2,
		stackGroups:  true,
	}
}

const (
	treeChipGap, treeChipH = 8.0, 22.0
	treeChipPitch          = 28.0
	treeStackGap           = 44.0
	compactChipH           = 20.0
	compactChipPitch       = 24.0
	compactStackGap        = 30.0

	trunkGap    = 56.0 // the tree mode's trunk lane between the two card columns
	trunkMargin = 16.0 // the canvas margin beside the outer columns

	laneX    = 12.0 // the left lane the connectors of lower bands run down
	maxChips = 6
	busRise  = 22.0 // a row's bus above its cards
)

type edgeKind int

const (
	edgeRow   edgeKind = iota // a row's full connector from its trunk's start
	edgeDrop                  // bus down to a worker card (card) or a waiting card (wait)
	edgeGroup                 // dispatcher to a group box
	edgeSpine                 // a worker's role chips
	edgeTrunk                 // the tree mode's trunk down from the dispatcher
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
	route   []point // the connector path from its source to the card's edge (a side in tree mode, the top in repos)
}

type waitGeom struct {
	w *waitNode
	r rect
}

type stackGeom struct {
	x, y1, y2 float64
	label     string
}

func (s stackGeom) route() []point { return []point{{s.x, s.y1}, {s.x, s.y2}} }

type groupGeom struct {
	r             rect
	title, counts string
	waiting       bool
}

// treeGeom is every rectangle and connector of a tree. cards follows
// tree.workers().
type treeGeom struct {
	orient    orientation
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
	m layoutMetrics
	g treeGeom
}

type budgetPillSpec struct {
	label string
	val   string
	pct   float64
	w     float64
}

const (
	budgetPillFont = 11.5
	budgetPillH    = 28.0
	budgetPillGap  = 10.0
	budgetRowGap   = 8.0
)

func budgetPills(lg legend) []budgetPillSpec {
	var out []budgetPillSpec
	for _, e := range lg.engines {
		if e.pct == nil {
			continue
		}
		label := strings.Join(slices.DeleteFunc([]string{clean(e.name), clean(e.window)}, func(p string) bool { return p == "" }), " ")
		val := strconv.FormatFloat(*e.pct, 'f', 0, 64) + "%"
		w := max(textWidthAt(label, budgetPillFont)+textWidthAt(val, budgetPillFont)+28, 108)
		out = append(out, budgetPillSpec{label: label, val: val, pct: *e.pct, w: w})
	}
	if lg.budget != nil && *lg.budget > 0 {
		label := "crew"
		val := strconv.Itoa(lg.weight) + "/" + strconv.Itoa(*lg.budget)
		pct := float64(lg.weight) * 100 / float64(*lg.budget)
		w := max(textWidthAt(label, budgetPillFont)+textWidthAt(val, budgetPillFont)+28, 108)
		out = append(out, budgetPillSpec{label: label, val: val, pct: pct, w: w})
	}
	return out
}

func headerHeight(t tree, m layoutMetrics) float64 {
	pills := budgetPills(t.counts)
	if len(pills) == 0 {
		return m.hdrBaseH
	}
	maxW := m.canvasW - 2*m.hdrPad
	rows := 1
	used := 0.0
	for i, p := range pills {
		if i > 0 && used+budgetPillGap+p.w > maxW {
			rows++
			used = p.w
			continue
		}
		if i > 0 {
			used += budgetPillGap
		}
		used += p.w
	}
	return m.hdrBaseH + float64(rows)*(budgetPillH+budgetRowGap) + 4.0
}

// unit is one grid cell: a root worker with its roles and stacked chain, or a
// waiting card. place draws it at x, y and says what it put there.
type unit struct {
	h     float64
	place func(x, y float64) edgeGeom
}

// layoutTree places the header, the dispatcher and every card on the portrait
// canvas.
func layoutTree(t tree) treeGeom {
	return layoutTreeFor(t, orientPortrait)
}

func layoutTreeFor(t tree, orient orientation) treeGeom {
	if orient == orientAuto {
		orient = orientPortrait
	}
	m := metricsFor(orient)
	l := &layouter{t: &t, m: m}
	g := &l.g
	g.orient = orient
	g.W = m.canvasW
	hh := headerHeight(t, m)
	g.hdr = rect{0, 0, m.canvasW, hh}
	g.H = hh
	if len(t.groups) == 0 && len(t.waiting) == 0 {
		return *g
	}
	dy := hh + 20
	g.disp = rect{(m.canvasW - m.dispW) / 2, dy, m.dispW, m.dispH}
	if t.mode == modeRepos {
		l.repos()
	} else {
		l.single()
	}
	return l.g
}

func (l *layouter) single() {
	g, m := &l.g, l.m
	cx := g.disp.x + m.dispW/2
	dispBottom := g.disp.y + m.dispH
	cw := min(m.treeCardW, (m.canvasW-2*trunkMargin-trunkGap)/2)
	end, lastBy := dispBottom, dispBottom
	var units []unit
	for _, grp := range l.t.groups {
		for _, r := range grp.roots {
			units = append(units, l.treeUnit(r))
		}
	}
	if len(units) > 0 {
		end, lastBy = l.trunk(units, dispBottom+44, cw, m.treeCardH/2)
		g.edges = append(g.edges, trunkEdge(cx, dispBottom, lastBy, false))
	}
	if units := l.waitUnits(m.waitTreeH); len(units) > 0 {
		g.waitLabel = point{cx - trunkGap/2 - cw, end + 44}
		var waitBy float64
		end, waitBy = l.trunk(units, end+44+20, cw, m.waitTreeH/2)
		g.edges = append(g.edges, trunkEdge(cx, lastBy, waitBy, true))
	}
	g.H = end + 36
}

func trunkEdge(cx, from, to float64, dim bool) edgeGeom {
	return edgeGeom{kind: edgeTrunk, d: fmt.Sprintf("M%s,%s V%s", fmtNum(cx), fmtNum(from), fmtNum(to)), card: -1, wait: -1, dim: dim}
}

// trunk lays units into two columns either side of the trunk that runs down
// from the dispatcher's bottom centre, the left column first. Each unit gets a
// branch from the trunk to its inner side, branchDY below its top. It returns
// the section's bottom and its last branch's y.
func (l *layouter) trunk(units []unit, y0, cw, branchDY float64) (end, lastBy float64) {
	g, m := &l.g, l.m
	cx := g.disp.x + m.dispW/2
	top := g.disp.y + m.dispH
	y := y0
	for i := 0; i < len(units); i += 2 {
		row := units[i:min(i+2, len(units))]
		rowH := 0.0
		for _, u := range row {
			rowH = max(rowH, u.h)
		}
		by := y + branchDY
		for j, u := range row {
			x, edgeX := cx+trunkGap/2, cx+trunkGap/2
			if j == 0 {
				x = cx - trunkGap/2 - cw
				edgeX = x + cw
			}
			e := u.place(x, y)
			if e.card >= 0 {
				g.cards[e.card].route = []point{{cx, top}, {cx, by}, {edgeX, by}}
			}
			e.d = fmt.Sprintf("M%s,%s H%s", fmtNum(cx), fmtNum(by), fmtNum(edgeX))
			g.edges = append(g.edges, e)
		}
		lastBy = by
		y += rowH + m.treeGapY
	}
	return y - m.treeGapY, lastBy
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
			if e.card >= 0 {
				cx := x + cw/2
				route := []point{from}
				if from.x != trunk {
					route = append(route, point{trunk, from.y})
				}
				g.cards[e.card].route = append(route, point{trunk, bus}, point{cx, bus}, point{cx, y})
			}
			e.d = fmt.Sprintf("M%s,%s V%s", fmtNum(x+cw/2), fmtNum(bus), fmtNum(y))
			g.edges = append(g.edges, e)
		}
		y += rowH + gapY
	}
	return y - gapY
}

func (l *layouter) waitUnits(h float64) []unit {
	cw := l.m.treeCardW
	if l.t.mode == modeRepos {
		cw = l.m.compactCardW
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
	return unit{l.treeH(n), func(x, y float64) edgeGeom {
		return edgeGeom{kind: edgeDrop, card: l.placeTree(n, x, y), wait: -1}
	}}
}

func (l *layouter) compactUnit(n *node) unit {
	return unit{l.compactH(n), func(x, y float64) edgeGeom {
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

func (l *layouter) treeH(n *node) float64 {
	h := l.m.treeCardH
	if rs := roleChips(n.p); len(rs) > 0 {
		h += treeChipGap + float64(len(rs))*treeChipPitch
	}
	for _, k := range n.kids {
		h += treeStackGap + l.treeH(k)
	}
	return h
}

func (l *layouter) placeTree(n *node, x, y float64) int {
	g, m := &l.g, l.m
	idx := len(g.cards)
	g.cards = append(g.cards, treeCardGeom{n: n, r: rect{x, y, m.treeCardW, m.treeCardH}})
	by := y + m.treeCardH
	if rs := roleChips(n.p); len(rs) > 0 {
		spine := x + 16
		last := by + treeChipGap + float64(len(rs)-1)*treeChipPitch + treeChipH/2
		g.edges = append(g.edges, edgeGeom{kind: edgeSpine, d: fmt.Sprintf("M%s,%s V%s", fmtNum(spine), fmtNum(by), fmtNum(last)), card: -1, wait: -1})
		const size = 11.5
		w := m.treeCardW - 28 - 34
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
		s := stackGeom{x + m.treeCardW - 16, y + m.treeCardH, by + treeStackGap, stackLabel(k)}
		g.stacks = append(g.stacks, s)
		g.cards[l.placeTree(k, x, by+treeStackGap)].route = s.route()
		by += treeStackGap + l.treeH(k)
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

func (l *layouter) compactH(n *node) float64 {
	h := l.m.compactCardH
	if rows := chipRows(n.p, l.m.compactCardW); len(rows) > 0 {
		h += 6 + float64(len(rows))*compactChipPitch
	}
	for _, k := range n.kids {
		h += compactStackGap + l.compactH(k)
	}
	return h
}

func (l *layouter) placeCompact(n *node, x, y float64) int {
	g, m := &l.g, l.m
	idx := len(g.cards)
	g.cards = append(g.cards, treeCardGeom{n: n, r: rect{x, y, m.compactCardW, m.compactCardH}, compact: true})
	by := y + m.compactCardH
	if rows := chipRows(n.p, m.compactCardW); len(rows) > 0 {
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
		s := stackGeom{x + m.compactCardW - 14, y + m.compactCardH, by + compactStackGap, stackLabel(k)}
		g.stacks = append(g.stacks, s)
		g.cards[l.placeCompact(k, x, by+compactStackGap)].route = s.route()
		by += compactStackGap + l.compactH(k)
	}
	return idx
}

type boxSpec struct {
	title, counts string
	waiting       bool
	units         []unit
}

// allocCols splits total columns across groups by unit count, one column
// minimum and maxCol maximum.
func allocCols(units []int, total, maxCol int) []int {
	cols := make([]int, len(units))
	for i := range cols {
		cols[i] = 1
	}
	for rem := total - len(units); rem > 0; rem-- {
		best, bestScore := -1, 0.0
		for i, n := range units {
			if cols[i] >= min(n, maxCol) {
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
	g, m := &l.g, l.m
	cw, gapX := m.compactCardW, m.compactGapX
	usable := m.canvasW - 2*m.groupMargin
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
		boxes = append(boxes, boxSpec{title: "queued and held", counts: strconv.Itoa(held) + " held · " + strconv.Itoa(tasks) + " queued", waiting: true, units: l.waitUnits(m.waitCompactH)})
	}

	width := func(cols int) float64 { return float64(cols)*(cw+gapX) - gapX + m.groupPad }
	var bands [][]int
	if m.stackGroups {
		for i := range boxes {
			bands = append(bands, []int{i})
		}
	} else {
		// Bands: as many groups as fit one column wide each.
		var cur []int
		used := 0.0
		for i := range boxes {
			w := width(1)
			if len(cur) > 0 && used+m.groupGap+w > usable {
				bands = append(bands, cur)
				cur, used = nil, 0
			}
			if len(cur) > 0 {
				used += m.groupGap
			}
			cur = append(cur, i)
			used += w
		}
		bands = append(bands, cur)
	}

	dcx := g.disp.x + m.dispW/2
	dbottom := g.disp.y + m.dispH
	bus0 := dbottom + 24
	gy := dbottom + 56
	end := gy
	for bi, band := range bands {
		first := len(g.groups)
		bandEnd := gy
		var centres []float64
		if m.stackGroups {
			b := boxes[band[0]]
			x := m.groupMargin
			w := usable
			cols := min(max(len(b.units), 1), m.groupMaxCol)
			g.groups = append(g.groups, groupGeom{r: rect{x, gy, w, 0}, title: b.title, counts: b.counts, waiting: b.waiting})
			from := point{x + 12, gy + 30}
			avail := float64(cols)*(cw+gapX) - gapX
			bandEnd = max(bandEnd, l.grid(b.units, x+24, gy+54, avail, cw, gapX, m.compactGapY, from, from.x))
			centres = append(centres, x+w/2)
			bandEnd += 12
		} else {
			n := float64(len(band))
			total := int((usable - m.groupGap*(n-1) + gapX*n - m.groupPad*n) / (cw + gapX))
			counts := make([]int, len(band))
			for k, i := range band {
				counts[k] = len(boxes[i].units)
			}
			cols := allocCols(counts, total, m.groupMaxCol)
			x := m.groupMargin
			for k, i := range band {
				b := boxes[i]
				w := width(cols[k])
				g.groups = append(g.groups, groupGeom{r: rect{x, gy, w, 0}, title: b.title, counts: b.counts, waiting: b.waiting})
				from := point{x + 12, gy + 36}
				avail := float64(cols[k])*(cw+gapX) - gapX
				bandEnd = max(bandEnd, l.grid(b.units, x+26, gy+36+36, avail, cw, gapX, m.compactGapY, from, from.x))
				centres = append(centres, x+w/2)
				x += w + m.groupGap
			}
			bandEnd += 16
		}
		busK := gy - m.bandGap/2
		for k := range band {
			g.groups[first+k].r.h = bandEnd - gy
			d := fmt.Sprintf("M%s,%s V%s H%s V%s", fmtNum(dcx), fmtNum(dbottom), fmtNum(bus0), fmtNum(centres[k]), fmtNum(gy))
			if bi > 0 {
				d = fmt.Sprintf("M%s,%s V%s H%s V%s H%s V%s", fmtNum(dcx), fmtNum(dbottom), fmtNum(bus0), fmtNum(laneX), fmtNum(busK), fmtNum(centres[k]), fmtNum(gy))
			}
			g.edges = append(g.edges, edgeGeom{kind: edgeGroup, d: d, card: -1, wait: -1, dim: g.groups[first+k].waiting})
		}
		end = bandEnd
		gy = bandEnd + m.bandGap
	}
	g.H = end + 36
}
