package rosterrender

import (
	"fmt"
	"math"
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
	// 3.6s, not 3s: with the 0.9s and 1.8s loops the shared period stays at
	// 3600ms, under smil.go's maxLoopMS, so the Map frames keep the crawl.
	heldDur        = "3.6s"
	glowDur        = "1.8s"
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
	var shotCards bool
	rippleAge := math.Inf(1)
	for _, c := range g.cards {
		shotCards = shotCards || len(c.n.shots) > 0
		if age, ok := shotAge(c.n.shots, shotLaunch); ok {
			rippleAge = min(rippleAge, age)
		}
	}
	if !math.IsInf(rippleAge, 1) {
		writeRipple(&s, g.disp, rippleAge)
	}
	for i, c := range g.cards {
		selected := sel.branch != "" && c.n.p.branch == sel.branch && (sel.repo == "" || c.n.p.repoLabel == sel.repo)
		writeWorker(&s, i, c, selected, g.orient)
	}
	writeDots(&s, g)
	writeBadges(&s, g)
	for i, w := range g.waits {
		writeWait(&s, i, w, t.mode == modeRepos)
	}
	if shotCards {
		writeLoopKeeper(&s)
	}
	writeTreeHeader(&s, t, g.hdr, hdr, g.orient)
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
	case edgeTrunk:
		if e.dim {
			element(s, "path", pathAttrs(e.d, colDim, rowStroke, waitingEdgeDsh))
			return
		}
		element(s, "path", pathAttrs(e.d, colLegend, rowStroke, ""))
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
	svgText(s, r.x+r.w/2, r.y+22, 16, colSun, "middle", "700", "dispatcher")
	svgText(s, r.x+r.w/2, r.y+41, 12, colLegend, "middle", "", fmt.Sprintf("%d workers · %d waiting", workers, waiting))
}

// cardType is the font and row positions of one card style.
type cardType struct {
	name, title, meta, detail float64
	nameY, titleY, metaY      float64
	detailY                   float64 // zero: no detail row
}

var (
	portraitRoomyCard    = cardType{name: 16.5, title: 16.5, meta: 10.5, detail: 11.5, nameY: 24, titleY: 47, metaY: 73, detailY: 96}
	portraitCompactCard  = cardType{name: 16.0, title: 16.5, meta: 10.5, nameY: 23, titleY: 46, metaY: 73}
	landscapeRoomyCard   = cardType{name: 15.0, title: 14.5, meta: 10.0, detail: 11.0, nameY: 25, titleY: 48, metaY: 76, detailY: 100}
	landscapeCompactCard = cardType{name: 15.0, title: 14.5, meta: 10.0, nameY: 24, titleY: 48, metaY: 77}
)

func cardTypeFor(orient orientation, compact bool) cardType {
	if orient == orientLandscape {
		if compact {
			return landscapeCompactCard
		}
		return landscapeRoomyCard
	}
	if compact {
		return portraitCompactCard
	}
	return portraitRoomyCard
}

func writeWorker(s *strings.Builder, idx int, c treeCardGeom, selected bool, orient orientation) {
	p := c.n.p
	ct := cardTypeFor(orient, c.compact)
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
	// One flash for the younger of the two events that cause it.
	flashAge, flash := shotAge(c.n.shots, shotPROpen)
	if failedAge, ok := shotAge(c.n.shots, shotFailed); ok && (!flash || failedAge < flashAge) {
		flashAge, flash = failedAge, true
	}
	if flash {
		anims = append(anims, cardFlash(pen, flashAge))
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
	// The head and the state pill share the identity row; the pill gives way
	// first.
	state := stateWord(p.state)
	head := cardHead(p)
	inner := r.w - 2*padX
	nameX := r.x + padX + 17
	avail := inner - 17
	pillW := textWidthAt(state, 11) + 14
	if avail-pillW-8 >= textWidthAt(ellipsis, ct.name) {
		avail -= pillW + 8
		pillX := r.x + r.w - padX - pillW
		pillY := r.y + ct.nameY - 14
		element(s, "rect", rectAttrs(rect{pillX, pillY, pillW, 20}, 6, colPanel, stateCol, 1.2, ""))
		svgText(s, pillX+pillW/2, r.y+ct.nameY, 11, stateCol, "middle", "700", state)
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
	badges := []string{orQ(clean(p.tier)), orQ(p.engine), orQ(p.model)}
	if c.compact && p.rounds > 0 {
		badges = append(badges, "r"+strconv.Itoa(p.rounds))
	}
	const badgeGap = 5.0
	curX := r.x + padX
	maxRight := r.x + r.w - padX - ciW
	for _, b := range badges {
		rem := maxRight - curX
		badgeW := textWidthAt(b, ct.meta) + 12
		if badgeW > rem {
			if rem-12 < textWidthAt(ellipsis, ct.meta) {
				break
			}
			b = truncAt(b, rem-12, ct.meta)
			badgeW = rem
		}
		element(s, "rect", rectAttrs(rect{curX, r.y + ct.metaY - 14, badgeW, 19}, 5, colPanel, colEdge, 1, ""))
		svgText(s, curX+6, r.y+ct.metaY-1, ct.meta, colLegend, "", "", b)
		curX += badgeW + badgeGap
	}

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
		text := func() {
			svgText(s, r.x+padX, r.y+ct.detailY, ct.detail, colDim, "", "", truncAt(detail, inner-roundW, ct.detail))
		}
		if age, ok := shotAge(c.n.shots, shotPhase); ok {
			fmt.Fprintf(s, `<g id="slide-%d">`+"\n%s\n", idx, strings.Join(slideIn(age), "\n"))
			text()
			s.WriteString("</g>\n")
		} else {
			text()
		}
	}
	if p.host != "" {
		label := truncAt("@"+p.host, inner-12, 10.5)
		w := textWidthAt(label, 10.5) + 12
		element(s, "rect", rectAttrs(rect{r.x + padX, r.y - 8, w, 16}, 8, colWaiting, "", 0, ""))
		svgText(s, r.x+padX+6, r.y+4, 10.5, colBG, "", "700", label)
	}
	if age, ok := shotAge(c.n.shots, shotLaunch); ok {
		base := 1.0
		if dim {
			base = dimOpacity
		}
		s.WriteString(cardFade(fadeFrom, base, age) + "\n")
	}
	for _, k := range []shotKind{shotDone, shotFailed} {
		if age, ok := shotAge(c.n.shots, k); ok {
			s.WriteString(cardFade(1, dimOpacity, age) + "\n")
		}
	}
	if age, ok := shotAge(c.n.shots, shotBlocked); ok {
		s.WriteString(cardShake(age) + "\n")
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
	id := truncAt(n.id, 0.4*r.w, 12.5)
	svgText(s, r.x+12, r.y+20, 13.5, col, "", "700", word)
	svgText(s, r.x+r.w-12, r.y+20, 12.5, colText, "end", "700", id)
	label := n.label
	if n.kind == kindTask && ascii.IsDigits(label) {
		label = "#" + label
	}
	svgText(s, r.x+12, r.y+40, 14.0, colText, "", "", truncAt(label, r.w-24, 14.0))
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
	svgText(s, r.x+12, r.y+57, 11.0, colLegend, "", "", truncAt(note, r.w-24, 11.0))
	s.WriteString("</g>\n")
}

// writeTreeHeader draws the header bar: the crew and what the picture does not
// draw on row 1, live count pills on row 2, and budget mini-bar pills below.
func writeTreeHeader(s *strings.Builder, t tree, r rect, hdr headerInfo, orient orientation) {
	element(s, "rect", rectAttrs(r, 0, colFill, "", 0, ""))
	pad := metricsFor(orient).hdrPad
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
	avail := r.w - 2*pad
	size := 22.0
	if w := textWidthAt(left, size); w > avail {
		size = max(14.0, size*(avail-0.5)/w)
	}
	svgText(s, pad, 33, size, colText, "", "700", truncAt(left, avail, size))

	x := pad
	const countPillY, countPillH, countPillGap = 48.0, 24.0, 8.0
	lg := t.counts
	for _, e := range []struct {
		n     int
		col   string
		label string
	}{
		{lg.working, colWorking, "working"}, {lg.blocked, colBlocked, "blocked"}, {lg.prOpen, colPROpen, "PR open"},
		{lg.failed, colFailed, "failed"}, {lg.done, colDone, "done"}, {lg.holds, colHolds, "held"}, {lg.queued, colDim, "queued"},
	} {
		if e.n <= 0 {
			continue
		}
		label := strconv.Itoa(e.n) + " " + e.label
		pw := textWidthAt(label, 12) + 30
		if x+pw > r.w-pad {
			break
		}
		element(s, "rect", rectAttrs(rect{x, countPillY, pw, countPillH}, 12, colPanel, e.col, 1.2, ""))
		element(s, "circle", fmt.Sprintf(`cx="%s" cy="%s" r="4.5" fill="%s"`, fmtNum(x+11), fmtNum(countPillY+12), e.col))
		svgText(s, x+20, countPillY+16, 12, colText, "", "700", label)
		x += pw + countPillGap
	}

	pills := budgetPills(lg)
	bx, by := pad, 82.0
	used := 0.0
	for i, bp := range pills {
		if i > 0 && used+budgetPillGap+bp.w > avail {
			by += budgetPillH + budgetRowGap
			bx = pad
			used = bp.w
		} else {
			if i > 0 {
				bx += budgetPillGap
				used += budgetPillGap
			}
			used += bp.w
		}
		barCol := budgetBarColour(bp.pct)
		element(s, "rect", rectAttrs(rect{bx, by, bp.w, budgetPillH}, 6, colPanel, colEdge, 1, ""))
		if bp.label == "crew" {
			svgText(s, bx+8, by+14, 11, barCol, "", "700", bp.label+" "+bp.val)
		} else {
			svgText(s, bx+8, by+14, 11, colLegend, "", "", bp.label)
			svgText(s, bx+bp.w-8, by+14, 11, barCol, "end", "700", bp.val)
		}
		trackW := bp.w - 16
		element(s, "rect", rectAttrs(rect{bx + 8, by + 20, trackW, 4}, 2, colBG, "", 0, ""))
		if fillW := trackW * min(max(bp.pct/100, 0), 1); fillW > 0 {
			element(s, "rect", rectAttrs(rect{bx + 8, by + 20, fillW, 4}, 2, barCol, "", 0, ""))
		}
		bx += bp.w
	}
}
