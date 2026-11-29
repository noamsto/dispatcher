package main

import (
	"fmt"
	"strings"
	"unicode"
)

// Catppuccin mocha, copied from crew/internal/rosterrender/palette.go.
const (
	colBG      = "#1e1e2e"
	colSun     = "#f9e2af"
	colWorking = "#a6e3a1"
	colBlocked = "#f38ba8"
	colPROpen  = "#89b4fa"
	colDone    = "#45475a"
	colFailed  = "#7f4a5a"
	colHolds   = "#fab387"
	colFill    = "#313244"
	colEdge    = "#585b70"
	colText    = "#cdd6f4"
	colDim     = "#6c7086"
	colLegend  = "#a6adc8"
	colWaiting = "#cba6f7"
	colPanel   = "#181825"
)

const (
	canvasW = 1600
	font    = "'Source Sans 3'"
	bold    = `font-weight="700"`
	endAt   = `text-anchor="end"`
	flowGap = 12
)

var stateColor = map[string]string{
	"working": colWorking, "blocked": colBlocked, "pr_open": colPROpen,
	"failed": colFailed, "done": colDone,
}

var stateLabel = map[string]string{
	"working": "working", "blocked": "blocked", "pr_open": "PR open",
	"failed": "failed", "done": "done",
}

var stateOrder = []string{"working", "blocked", "pr_open", "failed", "done"}

func stateText(state string) string {
	switch state {
	case "failed":
		return "#eba0ac"
	case "done":
		return colDim
	}
	return stateColor[state]
}

func tierPen(tier string) float64 {
	switch tier {
	case "trivial":
		return 2
	case "deep":
		return 4
	}
	return 3
}

func roleColor(state string) string {
	switch state {
	case "working":
		return colWorking
	case "waiting":
		return colWaiting
	case "blocked":
		return colBlocked
	case "failed":
		return colFailed
	}
	return colDim
}

type canvas struct{ b strings.Builder }

func (c *canvas) line(format string, a ...any) {
	fmt.Fprintf(&c.b, format, a...)
	c.b.WriteByte('\n')
}

func (c *canvas) String() string { return c.b.String() }

// el writes an element, self-closing unless it carries animation children.
func (c *canvas) el(name, attrs string, anims ...string) {
	if len(anims) == 0 {
		c.line("<%s %s/>", name, attrs)
		return
	}
	c.line("<%s %s>", name, attrs)
	for _, a := range anims {
		c.line("%s", a)
	}
	c.line("</%s>", name)
}

func animate(attr, values, dur string) string {
	return fmt.Sprintf(`<animate attributeName="%s" values="%s" dur="%s" repeatCount="indefinite"/>`, attr, values, dur)
}

func (c *canvas) rect(x, y, w, h, rx int, fill, stroke string, sw float64, extra string, anims ...string) {
	attrs := fmt.Sprintf(`x="%d" y="%d" width="%d" height="%d" rx="%d" fill="%s"`, x, y, w, h, rx, esc(fill))
	if stroke != "" {
		attrs += fmt.Sprintf(` stroke="%s" stroke-width="%g"`, esc(stroke), sw)
	}
	if extra != "" {
		attrs += " " + extra
	}
	c.el("rect", attrs, anims...)
}

func (c *canvas) circle(cx, cy, r int, fill string) {
	c.el("circle", fmt.Sprintf(`cx="%d" cy="%d" r="%d" fill="%s"`, cx, cy, r, esc(fill)))
}

func (c *canvas) text(x, y int, size float64, fill, s string, extra ...string) {
	attrs := fmt.Sprintf(`x="%d" y="%d" font-size="%g" fill="%s"`, x, y, size, esc(fill))
	for _, e := range extra {
		attrs += " " + e
	}
	c.line("<text %s>%s</text>", attrs, esc(s))
}

// path draws a plain polyline/elbow edge.
func (c *canvas) path(d, stroke string, sw float64, extra string, anims ...string) {
	attrs := fmt.Sprintf(`d="%s" fill="none" stroke="%s" stroke-width="%g"`, d, stroke, sw)
	if extra != "" {
		attrs += " " + extra
	}
	c.el("path", attrs, anims...)
}

var escaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")

func esc(s string) string {
	return escaper.Replace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s))
}

// charW is a rough Source Sans advance in em units.
func charW(r rune) float64 {
	switch {
	case strings.ContainsRune("iljtfI.,:;'|! ", r):
		return 0.30
	case strings.ContainsRune("mwMW@", r):
		return 0.80
	case unicode.IsUpper(r):
		return 0.58
	}
	return 0.50
}

func tw(s string, size float64, isBold bool) float64 {
	var w float64
	for _, r := range s {
		w += charW(r)
	}
	if isBold {
		w *= 1.06
	}
	return w * size
}

// fit truncates s with an ellipsis so its estimated width stays under max.
func fit(s string, size float64, isBold bool, max float64) string {
	if tw(s, size, isBold) <= max {
		return s
	}
	rs := []rune(s)
	for len(rs) > 0 && tw(string(rs)+"…", size, isBold) > max {
		rs = rs[:len(rs)-1]
	}
	return strings.TrimRight(string(rs), " ") + "…"
}

// edgeStyle is the resting look of an edge into a unit of the given state.
func edgeStyle(state string) (stroke, extra string) {
	switch state {
	case "queued":
		return colDim, `stroke-dasharray="5 4"`
	case "held":
		return colHolds, `stroke-dasharray="5 4"`
	case "failed":
		return colFailed, ""
	}
	return colEdge, ""
}

// edge draws one orthogonal edge, plus the flowing-dash overlay when the
// target is working.
func edge(c *canvas, d, state string) {
	stroke, extra := edgeStyle(state)
	c.path(d, stroke, 1.6, extra)
	if state == "working" {
		c.path(d, colWorking, 3, `stroke-dasharray="0.01 12" stroke-linecap="round"`,
			animate("stroke-dashoffset", fmt.Sprintf("0;-%d", flowGap), "0.9s"))
	}
}

// workerBox draws the card border, the glow ring for a fresh change and the
// pulse for a blocked worker.
func workerBox(c *canvas, x, y, w, h int, wk Worker) {
	col := stateColor[wk.State]
	sw := tierPen(wk.Tier)
	if wk.ChangedAgoS >= 0 && wk.ChangedAgoS < 60 {
		c.rect(x-6, y-6, w+12, h+12, 13, "none", col, 2, `opacity="0.85"`,
			animate("opacity", "0.85;0.15;0.85", "1.8s"))
	}
	if wk.State == "blocked" {
		c.rect(x, y, w, h, 9, colFill, col, sw, "",
			animate("stroke-width", fmt.Sprintf("%g;%g;%g", sw, sw+2, sw), "3s"))
		return
	}
	c.rect(x, y, w, h, 9, colFill, col, sw, "")
}

func pill(c *canvas, x, y int, label, fill, textFill string) int {
	w := int(tw(label, 10.5, true)) + 12
	c.rect(x, y, w, 16, 8, fill, "", 0, "")
	c.text(x+6, y+12, 10.5, textFill, label, bold)
	return w
}

func hostPill(c *canvas, x, y int, host string) int {
	return pill(c, x, y, "@"+host, colWaiting, colBG)
}

func ciColor(ci string) string {
	switch ci {
	case "pass":
		return colWorking
	case "fail":
		return colBlocked
	}
	return colSun
}

func ciLabel(ci string) string {
	switch ci {
	case "pass":
		return "CI pass"
	case "fail":
		return "CI fail"
	}
	return "CI run"
}

// ciBadge draws a right-aligned badge ending at xr and returns its width.
func ciBadge(c *canvas, xr, y int, ci string) int {
	if ci == "" {
		return 0
	}
	l := ciLabel(ci)
	w := int(tw(l, 10.5, true)) + 12
	c.rect(xr-w, y, w, 16, 8, colBG, ciColor(ci), 1.2, "")
	c.text(xr-w+6, y+12, 10.5, ciColor(ci), l, bold)
	return w
}

func metaText(wk Worker, withRounds bool) string {
	s := wk.Tier + " · " + wk.Engine + "/" + wk.Model
	if withRounds && wk.Rounds > 0 {
		s += fmt.Sprintf(" · r%d", wk.Rounds)
	}
	return s
}

func titleText(wk Worker) string { return wk.Issue + " " + wk.Title }

// nameLine draws the colour dot and codename at card-relative position.
func nameLine(c *canvas, x, base int, wk Worker) {
	c.circle(x+5, base-5, 5, wk.Color)
	c.text(x+17, base, 14.5, wk.Color, wk.Codename, bold)
}

// treeCard is the roomy card: name, state, title, meta+CI, activity+rounds.
func treeCard(c *canvas, x, y, w, h int, wk Worker) {
	workerBox(c, x, y, w, h, wk)
	nameLine(c, x+12, y+23, wk)
	c.text(x+w-12, y+23, 11, stateText(wk.State), stateLabel[wk.State], endAt)
	c.text(x+12, y+43, 12.5, colText, fit(titleText(wk), 12.5, false, float64(w-24)))
	bw := ciBadge(c, x+w-12, y+50, wk.CI)
	c.text(x+12, y+62, 11, colLegend, fit(metaText(wk, false), 11, false, float64(w-30-bw)))
	if wk.Activity != "" || wk.Rounds > 0 {
		rw := 0
		if wk.Rounds > 0 {
			l := fmt.Sprintf("round %d", wk.Rounds)
			rw = int(tw(l, 11, false)) + 6
			c.text(x+w-12, y+79, 11, colDim, l, endAt)
		}
		c.text(x+12, y+79, 11, colDim, fit(wk.Activity, 11, false, float64(w-30-rw)), `font-style="italic"`)
	}
	if wk.Host != "" {
		hostPill(c, x+12, y-8, wk.Host)
	}
}

const treeCardH = 90

// compactCard is the dense card for grouped multi-column layouts.
func compactCard(c *canvas, x, y, w, h int, wk Worker) {
	workerBox(c, x, y, w, h, wk)
	nameLine(c, x+12, y+21, wk)
	c.text(x+w-12, y+21, 11, stateText(wk.State), stateLabel[wk.State], endAt)
	c.text(x+12, y+39, 12, colText, fit(titleText(wk), 12, false, float64(w-24)))
	bw := ciBadge(c, x+w-12, y+44, wk.CI)
	c.text(x+12, y+56, 10.5, colLegend, fit(metaText(wk, true), 10.5, false, float64(w-30-bw)))
	if wk.Host != "" {
		hostPill(c, x+12, y-8, wk.Host)
	}
}

const compactCardH = 68

// laneCard is the wide single-row card.
func laneCard(c *canvas, x, y, w, h int, wk Worker) {
	workerBox(c, x, y, w, h, wk)
	l1, l2 := y+h*42/100, y+h*80/100
	nameLine(c, x+12, l1, wk)
	c.text(x+29, l2, 11, stateText(wk.State), stateLabel[wk.State])
	rw := 0
	if wk.CI != "" {
		rw = ciBadge(c, x+w-12, y+h*42/100-12, wk.CI)
	}
	if wk.Host != "" {
		hw := int(tw("@"+wk.Host, 10.5, true)) + 12
		hostPill(c, x+w-12-hw, y+h*80/100-12, wk.Host)
		rw = max(rw, hw)
	}
	cx := x + 140
	maxw := float64(w - 140 - 24 - rw)
	c.text(cx, l1, 13, colText, fit(titleText(wk), 13, false, maxw))
	meta := metaText(wk, true)
	if wk.Activity != "" {
		meta += " · " + wk.Activity
	}
	c.text(cx, l2, 11, colLegend, fit(meta, 11, false, maxw))
}

// waitCard is the dashed node of a queued or held task.
func waitCard(c *canvas, x, y, w, h int, kind, id, title, note string) {
	col := colDim
	if kind == "held" {
		col = colHolds
	}
	c.rect(x, y, w, h, 9, colPanel, col, 2, `stroke-dasharray="6 4"`)
	c.text(x+12, y+21, 13, col, kind, bold)
	c.text(x+w-12, y+21, 12, colText, id, bold, endAt)
	c.text(x+12, y+39, 12, colText, fit(title, 12, false, float64(w-24)))
	if h > 52 {
		c.text(x+12, y+55, 10.5, colLegend, fit(note, 10.5, false, float64(w-24)))
	}
}

func holdNote(h Hold) string { return "until " + h.Window + " frees up" }

func queuedNote(q Queued) string {
	if len(q.After) == 0 {
		return "waiting for a free slot"
	}
	return "after " + strings.Join(q.After, ", ")
}

// chipLabel returns the text a role chip shows.
func chipLabel(r Role, short bool) string {
	if short {
		return r.Name
	}
	return r.Name + " · " + r.Engine
}

func chipW(label string, size float64, h int) int { return int(tw(label, size, false)) + h + 10 }

// chip draws a role pane pill: state dot, then the label.
func chip(c *canvas, x, y, w, h int, r Role, label string, size float64) {
	col := roleColor(r.State)
	c.rect(x, y, w, h, h/2, colPanel, col, 1.2, "")
	c.circle(x+h/2, y+h/2, 3, col)
	c.text(x+h/2+8, y+h/2+4, size, colLegend, label)
}

const maxChips = 6

// visibleRoles trims roles to maxChips, with a synthetic "+N" entry.
func visibleRoles(roles []Role) []Role {
	if len(roles) <= maxChips {
		return roles
	}
	out := append([]Role(nil), roles[:maxChips-1]...)
	return append(out, Role{Name: fmt.Sprintf("+%d more", len(roles)-maxChips+1), State: "idle"})
}

// header draws the title, state legend and budget strip; returns its height.
func header(c *canvas, s *Snapshot) int {
	c.rect(0, 0, canvasW, 72, 0, colFill, "", 0, "")
	c.text(30, 33, 22, colText, "Crew roster", bold)
	c.text(30+int(tw("Crew roster", 22, true))+14, 33, 14, colDim, s.Crew)
	counts := map[string]int{}
	for _, w := range s.Workers {
		counts[w.State]++
	}
	x := 30
	legend := func(col, label string) {
		c.circle(x+5, 55, 5, col)
		c.text(x+15, 59, 12.5, colLegend, label)
		x += 15 + int(tw(label, 12.5, false)) + 18
	}
	for _, st := range stateOrder {
		if counts[st] > 0 {
			legend(stateColor[st], fmt.Sprintf("%d %s", counts[st], stateLabel[st]))
		}
	}
	if len(s.Holds) > 0 {
		legend(colHolds, fmt.Sprintf("%d held", len(s.Holds)))
	}
	if len(s.Queued) > 0 {
		legend(colDim, fmt.Sprintf("%d queued", len(s.Queued)))
	}
	type bar struct {
		label string
		val   string
		frac  float64
	}
	var bars []bar
	for _, e := range s.Strip {
		bars = append(bars, bar{e.Engine + " " + e.Window, fmt.Sprintf("%.0f%%", e.Pct), e.Pct / 100})
	}
	if s.Budget != nil && s.Budget.Max > 0 {
		bars = append(bars, bar{"crew", fmt.Sprintf("%d/%d", s.Budget.Weight, s.Budget.Max), float64(s.Budget.Weight) / float64(s.Budget.Max)})
	}
	const bw, gap = 150, 22
	bx := canvasW - 30 - len(bars)*(bw+gap) + gap
	for _, b := range bars {
		col := colWorking
		if b.frac >= 0.9 {
			col = colBlocked
		} else if b.frac >= 0.7 {
			col = colHolds
		}
		c.text(bx, 29, 12, colLegend, b.label)
		c.text(bx+bw, 29, 12, colText, b.val, bold, endAt)
		c.rect(bx, 38, bw, 7, 3, colBG, "", 0, "")
		c.rect(bx, 38, max(7, int(float64(bw)*min(b.frac, 1))), 7, 3, col, "", 0, "")
		bx += bw + gap
	}
	return 72
}

// assemble wraps header and body into the final document.
func assemble(h int, hdr, body *canvas) string {
	var out canvas
	out.line(`<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="%d" viewBox="0 0 %d %d" font-family="%s">`, canvasW, h, canvasW, h, font)
	out.rect(0, 0, canvasW, h, 0, colBG, "", 0, "")
	out.line("%s", strings.TrimRight(body.String(), "\n"))
	out.line("%s", strings.TrimRight(hdr.String(), "\n"))
	out.line("</svg>")
	lines := strings.Split(out.String(), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t")
	}
	return strings.Join(lines, "\n")
}

// dispatcherNode draws the root node.
func dispatcherNode(c *canvas, x, y, w, h int, s *Snapshot) {
	c.rect(x, y, w, h, 10, colFill, colSun, 3, "")
	c.text(x+w/2, y+20, 15, colSun, "dispatcher", bold, `text-anchor="middle"`)
	c.text(x+w/2, y+37, 11, colLegend,
		fmt.Sprintf("%d workers · %d waiting", len(s.Workers), len(s.Holds)+len(s.Queued)), `text-anchor="middle"`)
}
