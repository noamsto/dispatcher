package rosterrender

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/ascii"
)

const (
	colPanel = "#181825"

	// flowGap is the dash period of the flow overlay; the animation moves the
	// dash one period.
	flowGap = 12

	// heldGap is the dash period of waitingEdgeDsh ("5 4"), so the held-edge
	// crawl loops seamlessly.
	heldGap = 9

	rowStroke    = 2.2
	edgeStroke   = 1.6
	glowBase     = 0.85
	glowPeak     = 0.15
	flowDur      = "0.9s"
	blockedDur   = "1.8s"
	blockedMinOp = 0.35
	// The crawl period must divide with the 0.9s flow and 1.8s blocked/glow periods within
	// smil.go's maxLoopMS cap or the sampler freezes it in the Map frames; 3.6s is the
	// smallest such period near 3s (LCM 3600).
	heldDur        = "3.6s"
	flashDur       = "0.5s"
	flashExtraPen  = 2.0
	glowDur        = "1.8s"
	hdrPad         = 30.0
	waitingDash    = ` stroke-dasharray="6 4"`
	waitingEdgeDsh = ` stroke-dasharray="5 4"`
)

// renderTreeSVG draws the tree laid out by g as a standalone SVG whose viewBox
// is exactly the canvas. Ids come from indexes, never from bus text, and every
// string is escaped. Motion is SMIL on the first frame's own shapes: the first
// frame is complete without it.
func renderTreeSVG(t tree, g treeGeom, hdr headerInfo, sel selection) string {
	var s strings.Builder
	fmt.Fprintf(&s, `<svg xmlns="http://www.w3.org/2000/svg" width="%[1]s" height="%[2]s" viewBox="0 0 %[1]s %[2]s" font-family="'%[3]s'">`+"\n",
		fmtNum(g.W), fmtNum(g.H), diagramFont)
	fmt.Fprintf(&s, `<rect x="0" y="0" width="%s" height="%s" fill="%s"/>`+"\n", fmtNum(g.W), fmtNum(g.H), colBG)
	for _, gg := range g.groups {
		writeGroup(&s, gg)
	}
	if g.waitLabel != (point{}) {
		svgText(&s, g.waitLabel.x, g.waitLabel.y, 13, colLegend, "", "700", "queued and held")
	}
	for _, e := range g.edges {
		writeEdge(&s, e, g)
	}
	for _, st := range g.stacks {
		writeStack(&s, st)
	}
	if len(g.cards)+len(g.waits) > 0 {
		writeDispatcher(&s, g.disp, len(g.cards), len(t.waiting))
	}
	for i, c := range g.cards {
		selected := sel.branch != "" && c.n.p.branch == sel.branch && (sel.repo == "" || c.n.p.repoLabel == sel.repo)
		writeWorker(&s, i, c, selected)
	}
	for i, w := range g.waits {
		writeWait(&s, i, w, t.mode == modeRepos)
	}
	writeTreeHeader(&s, t, g.hdr, hdr)
	s.WriteString("</svg>\n")
	return s.String()
}

func smil(attr, values, dur string) string {
	return smilRepeat(attr, values, dur, "indefinite")
}

func smilRepeat(attr, values, dur, repeat string) string {
	return fmt.Sprintf(`<animate attributeName="%s" values="%s" dur="%s" repeatCount="%s"/>`, attr, values, dur, repeat)
}

// element writes a self-closing element, or one holding its animations.
func element(s *strings.Builder, name, attrs string, anims ...string) {
	if len(anims) == 0 {
		fmt.Fprintf(s, "<%s %s/>\n", name, attrs)
		return
	}
	fmt.Fprintf(s, "<%s %s>\n%s\n</%s>\n", name, attrs, strings.Join(anims, "\n"), name)
}

func rectAttrs(r rect, rx float64, fill, stroke string, pen float64, extra string) string {
	a := fmt.Sprintf(`x="%s" y="%s" width="%s" height="%s" rx="%s" fill="%s"`, fmtNum(r.x), fmtNum(r.y), fmtNum(r.w), fmtNum(r.h), fmtNum(rx), fill)
	if stroke != "" {
		a += fmt.Sprintf(` stroke="%s" stroke-width="%s"`, stroke, fmtNum(pen))
	}
	return a + extra
}

func pathAttrs(d, stroke string, pen float64, extra string) string {
	return fmt.Sprintf(`d="%s" fill="none" stroke="%s" stroke-width="%s"%s`, d, stroke, fmtNum(pen), extra)
}

func writeGroup(s *strings.Builder, gg groupGeom) {
	extra := ""
	if gg.waiting {
		extra = waitingDash
	}
	element(s, "rect", rectAttrs(gg.r, 12, colPanel, colEdge, 1.5, extra))
	title := truncAt(gg.title, gg.r.w*0.55, 14)
	svgText(s, gg.r.x+14, gg.r.y+22, 14, colText, "", "700", title)
	room := gg.r.w - 40 - textWidthAt(title, 14)
	if room > textWidthAt(ellipsis, 11.5) {
		svgText(s, gg.r.x+gg.r.w-14, gg.r.y+22, 11.5, colDim, "end", "", truncAt(gg.counts, room, 11.5))
	}
}

func writeEdge(s *strings.Builder, e edgeGeom, g treeGeom) {
	switch e.kind {
	case edgeRow:
		element(s, "path", `id="row-conn-`+strconv.Itoa(e.row)+`" `+pathAttrs(e.d, colLegend, rowStroke, ""))
	case edgeSpine:
		element(s, "path", pathAttrs(e.d, colEdge, 1.4, ""))
	case edgeGroup:
		if e.dim {
			element(s, "path", pathAttrs(e.d, colDim, edgeStroke, waitingEdgeDsh))
			return
		}
		element(s, "path", pathAttrs(e.d, colEdge, edgeStroke, ""))
	case edgeDrop:
		if e.wait >= 0 {
			stroke := colDim
			var anims []string
			if g.waits[e.wait].w.kind == kindHold {
				stroke = colHolds
				anims = append(anims, smil("stroke-dashoffset", "0;-"+strconv.Itoa(heldGap), heldDur))
			}
			element(s, "path", pathAttrs(e.d, stroke, edgeStroke, waitingEdgeDsh), anims...)
			return
		}
		n := g.cards[e.card].n
		stroke := colEdge
		if n.p.failed {
			stroke = colFailed
		}
		element(s, "path", pathAttrs(e.d, stroke, edgeStroke, ""))
		if n.flow {
			element(s, "path", `id="flow-`+strconv.Itoa(e.card)+`" `+pathAttrs(e.d, colWorking, 3, flowDash),
				smil("stroke-dashoffset", "0;-"+strconv.Itoa(flowGap), flowDur))
		}
	}
}

func writeStack(s *strings.Builder, st stackGeom) {
	element(s, "path", pathAttrs(fmt.Sprintf("M%s,%s V%s", fmtNum(st.x), fmtNum(st.y1), fmtNum(st.y2)), colPROpen, 2, ""))
	element(s, "path", pathAttrs(fmt.Sprintf("M%s,%s L%s,%s L%s,%s", fmtNum(st.x-4), fmtNum(st.y2-7), fmtNum(st.x), fmtNum(st.y2), fmtNum(st.x+4), fmtNum(st.y2-7)), colPROpen, 2, ""))
	svgText(s, st.x-8, st.y2-8, 10.5, colPROpen, "end", "", truncAt(st.label, 160, 10.5))
}

func writeDispatcher(s *strings.Builder, r rect, workers, waiting int) {
	element(s, "rect", rectAttrs(r, 10, colFill, colSun, 3, ""))
	svgText(s, r.x+r.w/2, r.y+20, 15, colSun, "middle", "700", "dispatcher")
	svgText(s, r.x+r.w/2, r.y+37, 11, colLegend, "middle", "", fmt.Sprintf("%d workers · %d waiting", workers, waiting))
}

// cardType is the font and row positions of one card style.
type cardType struct {
	name, title, meta, detail float64
	nameY, titleY, metaY      float64
	detailY                   float64 // zero: no detail row
	titleSize                 float64
}

var (
	roomyCard   = cardType{name: 14.5, title: 12.5, meta: 11, detail: 11, nameY: 23, titleY: 43, metaY: 62, detailY: 79, titleSize: 12.5}
	compactCard = cardType{name: 14.5, title: 12, meta: 10.5, nameY: 21, titleY: 39, metaY: 56, titleSize: 12}
)

func writeWorker(s *strings.Builder, idx int, c treeCardGeom, selected bool) {
	p := c.n.p
	ct := roomyCard
	if c.compact {
		ct = compactCard
	}
	r := c.r
	col := classColour(p.class, p.failed)
	dim := p.stale || p.class == classDone
	fmt.Fprintf(s, `<g id="card-%d"`, idx)
	if dim {
		fmt.Fprintf(s, ` opacity="%s"`, fmtNum(dimOpacity))
	}
	s.WriteString(">\n")

	pen := cardPen(p.tier)
	dash := ""
	if dim {
		dash = ` stroke-dasharray="6.6 4.4"`
	}
	var anims []string
	if c.n.pulse {
		anims = append(anims, smil("stroke-opacity", fmt.Sprintf("1;%s;1", fmtNum(blockedMinOp)), blockedDur))
	}
	if c.n.flash {
		anims = append(anims, smilRepeat("stroke-width", fmt.Sprintf("%s;%s;%s", fmtNum(pen), fmtNum(pen+flashExtraPen), fmtNum(pen)), flashDur, "3"))
	}
	element(s, "rect", rectAttrs(r, 9, colFill, col, pen, dash), anims...)
	ring := func(out, pen float64, stroke, extra string, anims ...string) {
		element(s, "rect", rectAttrs(rect{r.x - out, r.y - out, r.w + 2*out, r.h + 2*out}, 9+out, "none", stroke, pen, extra), anims...)
	}
	if c.n.glow {
		ring(6, 2, col, fmt.Sprintf(` opacity="%s"`, fmtNum(glowBase)),
			smil("opacity", fmt.Sprintf("%s;%s;%s", fmtNum(glowBase), fmtNum(glowPeak), fmtNum(glowBase)), glowDur))
	}
	if p.waiting {
		ring(waitOut, waitPen, colWaiting, ` stroke-dasharray="1.5 3"`)
	}
	if selected {
		ring(selectOut, selectPen, colSun, "")
	}

	const padX = 12.0
	stateCol := col
	if dim {
		stateCol = colDim
	}
	// The head and the state word share the identity row; the state gives way
	// first.
	state := stateWord(p.state)
	head := cardHead(p)
	inner := r.w - 2*padX
	nameX := r.x + padX + 17
	avail := inner - 17
	stateW := textWidthAt(state, 11)
	if avail-stateW-8 >= textWidthAt(ellipsis, ct.name) {
		avail -= stateW + 8
		svgText(s, r.x+r.w-padX, r.y+ct.nameY, 11, stateCol, "end", "", state)
	}
	element(s, "circle", fmt.Sprintf(`cx="%s" cy="%s" r="5" fill="%s"`, fmtNum(r.x+padX+5), fmtNum(r.y+ct.nameY-5), stateCol))
	svgText(s, nameX, r.y+ct.nameY, ct.name, colText, "", "700", truncAt(head, avail, ct.name))

	svgText(s, r.x+padX, r.y+ct.titleY, ct.title, colText, "", "", truncAt(p.title, inner, ct.title))

	ciW := 0.0
	if fill, stroke, glyph, dashed, ok := ciStyle(p.ci); ok {
		const cr = 6.0
		cx, cy := r.x+r.w-padX-cr, r.y+ct.metaY-4
		extra := ""
		if stroke != "" {
			extra = fmt.Sprintf(` stroke="%s" stroke-width="1.2"`, stroke)
		}
		if dashed {
			extra += ` stroke-dasharray="2 2"`
		}
		element(s, "circle", fmt.Sprintf(`cx="%s" cy="%s" r="%s" fill="%s"%s`, fmtNum(cx), fmtNum(cy), fmtNum(cr), fill, extra))
		if glyph != "" {
			svgText(s, cx, cy+0.35*cr*1.6, cr*1.6, colBG, "middle", "700", glyph)
		}
		ciW = 2*cr + 6
	}
	meta := metaText(p)
	if c.compact && p.rounds > 0 {
		meta += " · r" + strconv.Itoa(p.rounds)
	}
	// The tier row shrinks to fit whole rather than cut, down to a floor.
	metaSize := max(min(ct.meta, ct.meta*(inner-ciW)/textWidthAt(meta, ct.meta)), 0.75*ct.meta)
	svgText(s, r.x+padX, r.y+ct.metaY, metaSize, colLegend, "", "", truncAt(meta, inner-ciW+0.01, metaSize))

	if ct.detailY > 0 && (p.detail != "" || c.n.on != "" || p.rounds > 0) {
		roundW := 0.0
		if p.rounds > 0 {
			label := "round " + strconv.Itoa(p.rounds)
			roundW = textWidthAt(label, ct.detail) + 6
			svgText(s, r.x+r.w-padX, r.y+ct.detailY, ct.detail, colDim, "end", "", label)
		}
		detail := p.detail
		if c.n.on != "" {
			detail = strings.TrimSuffix(c.n.on+" · "+detail, " · ")
		}
		svgText(s, r.x+padX, r.y+ct.detailY, ct.detail, colDim, "", "", truncAt(detail, inner-roundW, ct.detail))
	}
	if p.host != "" {
		label := truncAt("@"+p.host, inner-12, 10.5)
		w := textWidthAt(label, 10.5) + 12
		element(s, "rect", rectAttrs(rect{r.x + padX, r.y - 8, w, 16}, 8, colWaiting, "", 0, ""))
		svgText(s, r.x+padX+6, r.y+4, 10.5, colBG, "", "700", label)
	}
	s.WriteString("</g>\n")

	for _, ch := range c.chips {
		col := colDim
		if ch.working {
			col = colWorking
		}
		element(s, "rect", rectAttrs(ch.r, ch.r.h/2, colPanel, col, 1.2, ""))
		element(s, "circle", fmt.Sprintf(`cx="%s" cy="%s" r="3" fill="%s"`, fmtNum(ch.r.x+ch.r.h/2), fmtNum(ch.r.y+ch.r.h/2), col))
		svgText(s, ch.r.x+ch.r.h/2+8, ch.r.y+ch.r.h/2+4, ch.size, colLegend, "", "", ch.label)
	}
}

func writeWait(s *strings.Builder, idx int, w waitGeom, withRepo bool) {
	n, r := w.w, w.r
	col, word := colDim, "queued"
	if n.kind == kindHold {
		col, word = colHolds, "held"
	}
	fmt.Fprintf(s, `<g id="wait-%d">`+"\n", idx)
	element(s, "rect", rectAttrs(r, 9, colPanel, col, 2, ` stroke-dasharray="6 4"`))
	id := truncAt(n.id, 0.4*r.w, 12)
	svgText(s, r.x+12, r.y+21, 13, col, "", "700", word)
	svgText(s, r.x+r.w-12, r.y+21, 12, colText, "end", "700", id)
	label := n.label
	if n.kind == kindTask && ascii.IsDigits(label) {
		label = "#" + label
	}
	svgText(s, r.x+12, r.y+39, 12, colText, "", "", truncAt(label, r.w-24, 12))
	note := "fleet queue"
	switch {
	case n.kind == kindHold && (n.engine != "" || n.window != ""):
		note = orQ(n.engine) + " · " + orQ(n.window)
	case n.kind == kindTask && n.on != "":
		note = n.on
	case n.kind == kindTask:
		note = "waiting for a free slot"
	}
	if withRepo && n.kind == kindTask && n.repoLabel != "" {
		note = n.repoLabel + " · " + note
	}
	svgText(s, r.x+12, r.y+55, 10.5, colLegend, "", "", truncAt(note, r.w-24, 10.5))
	s.WriteString("</g>\n")
}

// writeTreeHeader draws the header bar: the crew and what the picture does not
// draw on the left, the legend counts under it and the budget strip on the
// right, the strip giving way first.
func writeTreeHeader(s *strings.Builder, t tree, r rect, hdr headerInfo) {
	element(s, "rect", rectAttrs(r, 0, colFill, "", 0, ""))
	parts := []string{hdr.crew}
	for _, n := range []struct {
		n    int
		text string
	}{{t.folded, "done earlier"}, {t.more, "more queued"}, {t.hidden, "not shown"}} {
		if n.n > 0 {
			parts = append(parts, "+"+strconv.Itoa(n.n)+" "+n.text)
		}
	}
	left := strings.Join(slices.DeleteFunc(parts, func(p string) bool { return p == "" }), " · ")
	const size = 22.0
	avail := r.w - 2*hdrPad
	if hdr.strip != "" {
		left = truncAt(left, 0.55*avail, size)
	}
	svgText(s, hdrPad, 33, size, colText, "", "700", left)
	if room := avail - textWidthAt(left, size) - size; hdr.strip != "" && room > textWidthAt(ellipsis, 14) {
		svgText(s, r.w-hdrPad, 33, 14, colLegend, "end", "", truncAt(hdr.strip, room, 14))
	}

	x := hdrPad
	dot := func(col, label string) {
		element(s, "circle", fmt.Sprintf(`cx="%s" cy="55" r="5" fill="%s"`, fmtNum(x+5), col))
		svgText(s, x+15, 59, 12.5, colLegend, "", "", label)
		x += 15 + textWidthAt(label, 12.5) + 18
	}
	lg := t.counts
	for _, e := range []struct {
		n     int
		col   string
		label string
	}{
		{lg.working, colWorking, "working"}, {lg.blocked, colBlocked, "blocked"}, {lg.prOpen, colPROpen, "PR open"},
		{lg.failed, colFailed, "failed"}, {lg.done, colDone, "done"}, {lg.holds, colHolds, "held"}, {lg.queued, colDim, "queued"},
	} {
		if e.n > 0 {
			dot(e.col, strconv.Itoa(e.n)+" "+e.label)
		}
	}
}
