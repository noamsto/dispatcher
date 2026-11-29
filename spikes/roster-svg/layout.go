package main

import (
	"fmt"
	"slices"
)

// node is a worker with the stacked PRs built on its branch.
type node struct {
	wk   Worker
	kids []*node
}

func forest(s *Snapshot) []*node {
	type key struct{ repo, branch string }
	byKey := map[key]*node{}
	for _, w := range s.Workers {
		byKey[key{w.Repo, w.Branch}] = &node{wk: w}
	}
	var roots []*node
	for _, w := range s.Workers {
		n := byKey[key{w.Repo, w.Branch}]
		if p, ok := byKey[key{w.Repo, w.Base}]; ok && w.Base != "" {
			p.kids = append(p.kids, n)
			continue
		}
		roots = append(roots, n)
	}
	return roots
}

// unit is one grid cell: a root worker with its roles and stacked chain, or a
// waiting node. state drives the edge style.
type unit struct {
	h     int
	state string
	draw  func(c *canvas, x, y int)
}

// grid lays units into rows of equal-width cells. Each row hangs off a bus
// that branches from a vertical trunk at trunkX; trunk and drops are drawn
// first so cards cover their ends. It returns the bottom y and the last bus y.
func grid(c *canvas, units []unit, x0, y0, avail, cw, gapX, gapY, trunkX, startY int) (endY, lastBus int) {
	perRow := max(1, (avail+gapX)/(cw+gapX))
	prev, y := startY, y0
	for i := 0; i < len(units); i += perRow {
		row := units[i:min(i+perRow, len(units))]
		rowH := 0
		for _, u := range row {
			rowH = max(rowH, u.h)
		}
		bus := y - 22
		c.path(fmt.Sprintf("M%d,%d V%d", trunkX, prev, bus), colEdge, 1.6, "")
		lastCx := x0 + (len(row)-1)*(cw+gapX) + cw/2
		c.path(fmt.Sprintf("M%d,%d H%d", trunkX, bus, lastCx), colEdge, 1.6, "")
		for j, u := range row {
			cx := x0 + j*(cw+gapX) + cw/2
			edge(c, fmt.Sprintf("M%d,%d H%d V%d", trunkX, bus, cx, y), u.state)
		}
		for j, u := range row {
			u.draw(c, x0+j*(cw+gapX), y)
		}
		prev, y = bus, y+rowH+gapY
	}
	return y - gapY, prev
}

func waitingUnits(s *Snapshot, h int) []unit {
	var us []unit
	for _, hd := range s.Holds {
		us = append(us, unit{h, "held", nil})
		us[len(us)-1].draw = func(c *canvas, x, y int) { waitCard(c, x, y, cardW(), h, "held", hd.ID, hd.Title, holdNote(hd)) }
	}
	for _, q := range s.Queued {
		us = append(us, unit{h, "queued", nil})
		us[len(us)-1].draw = func(c *canvas, x, y int) { waitCard(c, x, y, cardW(), h, "queued", q.ID, q.Title, queuedNote(q)) }
	}
	return us
}

// curCW is the card width of the direction being rendered; waiting nodes match.
var curCW = 230

func cardW() int { return curCW }

// stackedEdge draws the base-to-child edge with an arrowhead and label.
func stackedEdge(c *canvas, ex, y1, y2 int) {
	c.path(fmt.Sprintf("M%d,%d V%d", ex, y1, y2), colPROpen, 2, "")
	c.path(fmt.Sprintf("M%d,%d L%d,%d L%d,%d", ex-4, y2-7, ex, y2, ex+4, y2-7), colPROpen, 2, "")
	c.text(ex-8, y2-8, 10.5, colPROpen, "stacked PR", endAt)
}

// ---- tree ----

func treeH(n *node) int {
	h := treeCardH
	if rs := visibleRoles(n.wk.Roles); len(rs) > 0 {
		h += 8 + len(rs)*28
	}
	for _, k := range n.kids {
		h += 44 + treeH(k)
	}
	return h
}

func treeDraw(c *canvas, n *node, x, y, cw int) {
	treeCard(c, x, y, cw, treeCardH, n.wk)
	by := y + treeCardH
	if rs := visibleRoles(n.wk.Roles); len(rs) > 0 {
		spine := x + 16
		c.path(fmt.Sprintf("M%d,%d V%d", spine, by, by+8+(len(rs)-1)*28+11), colEdge, 1.4, "")
		for i, r := range rs {
			cy := by + 8 + i*28
			c.path(fmt.Sprintf("M%d,%d H%d", spine, cy+11, x+28), colEdge, 1.4, "")
			chip(c, x+28, cy, cw-28-34, 22, r, fit(chipLabel(r, false), 11.5, false, float64(cw-28-34-40)), 11.5)
		}
		by += 8 + len(rs)*28
	}
	for _, k := range n.kids {
		stackedEdge(c, x+cw-16, y+treeCardH, by+44)
		treeDraw(c, k, x, by+44, cw)
		by += 44 + treeH(k)
	}
}

func renderTree(s *Snapshot) string {
	curCW = 230
	const cw, gapX = 230, 22
	var hdr, body canvas
	hh := header(&hdr, s)
	dy := hh + 22
	dw := 200
	dx := (canvasW - dw) / 2
	dispatcherNode(&body, dx, dy, dw, 46, s)
	trunk := 18
	startY := dy + 23
	body.path(fmt.Sprintf("M%d,%d H%d", dx, startY, trunk), colEdge, 1.6, "")
	var units []unit
	for _, r := range forest(s) {
		units = append(units, unit{treeH(r), r.wk.State, func(c *canvas, x, y int) { treeDraw(c, r, x, y, cw) }})
	}
	end, bus := grid(&body, units, 40, dy+46+60, canvasW-80, cw, gapX, 50, trunk, startY)
	if w := waitingUnits(s, 72); len(w) > 0 {
		body.text(40, end+44, 13, colLegend, "queued and held", bold)
		end, _ = grid(&body, w, 40, end+44+40, canvasW-80, cw, gapX, 50, trunk, bus)
	}
	return assemble(end+36, &hdr, &body)
}

// ---- repos ----

func chipRows(roles []Role, maxw int) [][]Role {
	var rows [][]Role
	var cur []Role
	used := 0
	for _, r := range visibleRoles(roles) {
		w := chipW(chipLabel(r, true), 10.5, 20) + 6
		if len(cur) > 0 && used+w > maxw {
			rows = append(rows, cur)
			cur, used = nil, 0
		}
		cur = append(cur, r)
		used += w
	}
	if len(cur) > 0 {
		rows = append(rows, cur)
	}
	return rows
}

func compactH(n *node, cw int) int {
	h := compactCardH
	if rows := chipRows(n.wk.Roles, cw-34); len(rows) > 0 {
		h += 6 + len(rows)*24
	}
	for _, k := range n.kids {
		h += 30 + compactH(k, cw)
	}
	return h
}

func compactDraw(c *canvas, n *node, x, y, cw int) {
	compactCard(c, x, y, cw, compactCardH, n.wk)
	by := y + compactCardH
	if rows := chipRows(n.wk.Roles, cw-34); len(rows) > 0 {
		for i, row := range rows {
			cx := x + 8
			for _, r := range row {
				l := chipLabel(r, true)
				w := chipW(l, 10.5, 20)
				chip(c, cx, by+6+i*24, w, 20, r, l, 10.5)
				cx += w + 6
			}
		}
		by += 6 + len(rows)*24
	}
	for _, k := range n.kids {
		stackedEdge(c, x+cw-14, y+compactCardH, by+30)
		compactDraw(c, k, x, by+30, cw)
		by += 30 + compactH(k, cw)
	}
}

type group struct {
	name    string
	units   []unit
	waiting bool
	counts  string
}

func countsText(ws []Worker) string {
	n := map[string]int{}
	for _, w := range ws {
		n[w.State]++
	}
	s := ""
	for _, st := range stateOrder {
		if n[st] > 0 {
			if s != "" {
				s += " · "
			}
			s += fmt.Sprintf("%d %s", n[st], stateLabel[st])
		}
	}
	return s
}

// allocCols splits totalCols across groups by unit count, one column minimum.
func allocCols(groups []group, totalCols int) []int {
	cols := make([]int, len(groups))
	for i := range cols {
		cols[i] = 1
	}
	for rem := totalCols - len(groups); rem > 0; rem-- {
		best, bestScore := -1, 0.0
		for i, g := range groups {
			if cols[i] >= len(g.units) {
				continue
			}
			if sc := float64(len(g.units)) / float64(cols[i]); sc > bestScore {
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

func renderRepos(s *Snapshot) string {
	const cw, gapX, pad = 212, 16, 40
	curCW = cw
	var hdr, body canvas
	hh := header(&hdr, s)

	var groups []group
	idx := map[string]int{}
	for _, r := range forest(s) {
		i, ok := idx[r.wk.Repo]
		if !ok {
			i = len(groups)
			idx[r.wk.Repo] = i
			groups = append(groups, group{name: r.wk.Repo})
		}
		groups[i].units = append(groups[i].units, unit{compactH(r, cw), r.wk.State, func(c *canvas, x, y int) { compactDraw(c, r, x, y, cw) }})
	}
	for i := range groups {
		var ws []Worker
		for _, w := range s.Workers {
			if w.Repo == groups[i].name {
				ws = append(ws, w)
			}
		}
		groups[i].counts = countsText(ws)
	}
	if w := waitingUnits(s, 60); len(w) > 0 {
		groups = append(groups, group{name: "queued and held", units: w, waiting: true,
			counts: fmt.Sprintf("%d held · %d queued", len(s.Holds), len(s.Queued))})
	}
	cols := allocCols(groups, 6)

	dy := hh + 22
	dw := 200
	dcx := canvasW / 2
	dispatcherNode(&body, dcx-dw/2, dy, dw, 46, s)
	gy := dy + 46 + 56
	bus := dy + 46 + 24

	type placed struct {
		x, w int
		draw canvas
		end  int
	}
	// A waiting group keeps its own height; repo groups share the tallest.
	var ps []placed
	x := 30
	for i, g := range groups {
		w := cols[i]*(cw+gapX) - gapX + pad
		p := placed{x: x, w: w}
		p.end, _ = grid(&p.draw, g.units, x+30, gy+34+36, cols[i]*(cw+gapX)-gapX, cw, gapX, 44, x+14, gy+34)
		ps = append(ps, p)
		x += w + 24
	}
	end := 0
	for i, p := range ps {
		if !groups[i].waiting {
			end = max(end, p.end)
		}
	}
	end += 16
	for i, p := range ps {
		if groups[i].waiting {
			ps[i].end = p.end + 16
			end = max(end, ps[i].end)
		} else {
			ps[i].end = end
		}
	}
	var gcx []int
	for i, p := range ps {
		g := groups[i]
		extra := ""
		if g.waiting {
			extra = `stroke-dasharray="7 5"`
		}
		body.rect(p.x, gy, p.w, p.end-gy, 12, colPanel, colEdge, 1.5, extra)
		body.text(p.x+14, gy+22, 14, colText, g.name, bold)
		body.text(p.x+p.w-14, gy+22, 11.5, colDim, fit(g.counts, 11.5, false, float64(p.w-40-int(tw(g.name, 14, true)))), endAt)
		body.line("%s", trimNL(p.draw.String()))
		gcx = append(gcx, p.x+p.w/2)
	}
	// Group edges are drawn last-but-under: they only touch the group tops.
	body.path(fmt.Sprintf("M%d,%d V%d", dcx, dy+46, bus), colEdge, 1.6, "")
	if slices.Min(gcx) != slices.Max(gcx) {
		body.path(fmt.Sprintf("M%d,%d H%d", slices.Min(gcx), bus, slices.Max(gcx)), colEdge, 1.6, "")
	}
	for i, cx := range gcx {
		stroke, ex := colEdge, ""
		if groups[i].waiting {
			stroke, ex = colDim, `stroke-dasharray="5 4"`
		}
		body.path(fmt.Sprintf("M%d,%d V%d", cx, bus, gy), stroke, 1.6, ex)
	}
	return assemble(end+36, &hdr, &body)
}

func trimNL(s string) string {
	for len(s) > 0 && s[len(s)-1] == '\n' {
		s = s[:len(s)-1]
	}
	return s
}

// ---- lanes ----

func renderLanes(s *Snapshot) string {
	var hdr, body canvas
	hh := header(&hdr, s)
	ch := 52
	if len(s.Workers) > 12 {
		ch = 46
	}
	pitch := ch + 14
	const trunk, cardX, rootW, indent = 236, 300, 500, 36

	type row struct {
		n      *node
		parent *row
		y      int
		kind   string
		id     string
		title  string
		note   string
	}
	var rows []*row
	y := hh + 28
	var add func(n *node, parent *row)
	add = func(n *node, parent *row) {
		r := &row{n: n, parent: parent, y: y}
		rows = append(rows, r)
		y += pitch
		for _, k := range n.kids {
			add(k, r)
		}
	}
	for _, r := range forest(s) {
		add(r, nil)
	}
	waitLabelY := 0
	if len(s.Holds)+len(s.Queued) > 0 {
		waitLabelY = y + 14
		y += 34
		for _, h := range s.Holds {
			rows = append(rows, &row{y: y, kind: "held", id: h.ID, title: h.Title, note: holdNote(h)})
			y += pitch
		}
		for _, q := range s.Queued {
			rows = append(rows, &row{y: y, kind: "queued", id: q.ID, title: q.Title, note: queuedNote(q)})
			y += pitch
		}
	}

	dy := rows[0].y + ch/2 - 23
	dispatcherNode(&body, 30, dy, 180, 46, s)
	lastRoot := 0
	for i, r := range rows {
		if r.parent == nil {
			lastRoot = i
		}
	}
	startY := rows[0].y + ch/2
	body.path(fmt.Sprintf("M210,%d H%d V%d", startY, trunk, rows[lastRoot].y+ch/2), colEdge, 1.6, "")
	if waitLabelY > 0 {
		body.text(cardX, waitLabelY+8, 13, colLegend, "queued and held", bold)
	}
	for _, r := range rows {
		cy := r.y + ch/2
		switch {
		case r.n == nil:
			edge(&body, fmt.Sprintf("M%d,%d H%d", trunk, cy, cardX), r.kind)
			waitCard(&body, cardX, r.y, rootW, ch, r.kind, r.id, r.title, "")
			body.text(cardX+rootW-12-int(tw(r.id, 12, true))-14, r.y+ch*80/100, 11, colLegend, r.note, endAt)
		case r.parent == nil:
			edge(&body, fmt.Sprintf("M%d,%d H%d", trunk, cy, cardX), r.n.wk.State)
			laneCard(&body, cardX, r.y, rootW, ch, r.n.wk)
			laneRoles(&body, r.n.wk, cardX+rootW, cy)
		default:
			pcy := r.parent.y + ch
			stroke := colPROpen
			ex := cardX + 22
			body.path(fmt.Sprintf("M%d,%d V%d H%d", ex, pcy, cy, cardX+indent), stroke, 2, "")
			body.path(fmt.Sprintf("M%d,%d L%d,%d L%d,%d", cardX+indent-7, cy-4, cardX+indent, cy, cardX+indent-7, cy+4), stroke, 2, "")
			body.text(ex+8, pcy+11, 9.5, colPROpen, "stacked PR")
			laneCard(&body, cardX+indent, r.y, rootW-indent, ch, r.n.wk)
			laneRoles(&body, r.n.wk, cardX+rootW, cy)
		}
	}
	return assemble(y+16, &hdr, &body)
}

// laneRoles lays role chips inline to the right of a lane card.
func laneRoles(c *canvas, wk Worker, x, cy int) {
	rs := visibleRoles(wk.Roles)
	if len(rs) == 0 {
		return
	}
	c.path(fmt.Sprintf("M%d,%d H%d", x, cy, x+14), colEdge, 1.4, "")
	cx := x + 14
	for _, r := range rs {
		l := chipLabel(r, false)
		w := chipW(l, 11.5, 24)
		chip(c, cx, cy-12, w, 24, r, l, 11.5)
		cx += w + 6
	}
}

var directions = map[string]func(*Snapshot) string{
	"tree": renderTree, "lanes": renderLanes, "repos": renderRepos,
}

var directionNames = []string{"tree", "lanes", "repos"}

func render(dir string, s *Snapshot) (string, error) {
	f, ok := directions[dir]
	if !ok {
		return "", fmt.Errorf("unknown direction %q (want tree|lanes|repos)", dir)
	}
	if len(s.Workers)+len(s.Holds)+len(s.Queued) == 0 {
		var hdr, body canvas
		return assemble(header(&hdr, s), &hdr, &body), nil
	}
	return f(s), nil
}
