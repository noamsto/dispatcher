package rosterrender

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
)

const (
	fadeFrom     = 0.3
	rippleOut    = 4.0
	rippleFrom   = 2.0
	rippleTo     = 10.0
	ripplePeak   = 0.9
	dotRadius    = 4
	trailWidth   = 3
	trailPeak    = 0.8
	dotRunFrac   = 0.75
	dotHoldAt    = "0.75"
	pingOut      = 16.0
	pingPen      = 3.0
	pingPeak     = 0.9
	slideFrom    = 24.0
	shakeAmp     = 6.0
	flashExtra   = 3.0
	checkR       = 11.0
	checkPop     = 1.25
	keeperDur    = "3.6s"
	keeperValues = "0;0"
)

// oneShot is one finite animate that ends at oneShotSeconds, started age
// seconds ago. Negative begin and fill="freeze" let a viewer that samples
// SMIL join the animation mid-flight.
func oneShot(attr, values, keyTimes string, age float64) string {
	return oneShotTag("animate", `attributeName="`+attr+`"`, values, keyTimes, age)
}

// oneShotTransform is oneShot on the transform attribute, typ translate or
// scale.
func oneShotTransform(typ, values, keyTimes string, age float64) string {
	return oneShotTag("animateTransform", `attributeName="transform" type="`+typ+`"`, values, keyTimes, age)
}

func oneShotTag(tag, target, values, keyTimes string, age float64) string {
	kt := ""
	if keyTimes != "" {
		kt = ` keyTimes="` + keyTimes + `"`
	}
	return fmt.Sprintf(`<%s %s values="%s"%s begin="-%ss" dur="%ss" repeatCount="1" fill="freeze"/>`,
		tag, target, values, kt, ageText(age), strconv.FormatFloat(oneShotSeconds, 'f', -1, 64))
}

func ageText(age float64) string {
	return strconv.FormatFloat(math.Round(age*1000)/1000, 'f', -1, 64)
}

// shotAge is the age of the card's live one-shot of kind.
func shotAge(shots []shot, kind shotKind) (float64, bool) {
	for _, sh := range shots {
		if sh.kind == kind {
			return sh.age, true
		}
	}
	return 0, false
}

// cardFade fades a card from one opacity to the one it rests at.
func cardFade(from, to, age float64) string {
	return oneShot("opacity", fmtNum(from)+";"+fmtNum(to), "", age)
}

// cardShake shakes a card sideways: three 450 ms swings that settle at 0 by
// 1.35 s, then a hold.
func cardShake(age float64) string {
	v := func(x float64) string { return fmtNum(x) + " 0" }
	return oneShotTransform("translate", strings.Join([]string{v(0), v(-shakeAmp), v(shakeAmp), v(0), v(0)}, ";"), "", age)
}

// cardFlash thickens a card's border by flashExtra and back: two swings of at
// least 450 ms.
func cardFlash(pen, age float64) string {
	return oneShot("stroke-width", strings.Join([]string{fmtNum(pen), fmtNum(pen + flashExtra), fmtNum(pen), fmtNum(pen)}, ";"), "0;0.25;0.5;1", age)
}

// slideIn is the animation that brings a card's detail text in from the right.
func slideIn(age float64) []string {
	return []string{
		oneShotTransform("translate", fmtNum(slideFrom)+" 0;0 0", "", age),
		oneShot("opacity", "0;1", "", age),
	}
}

// writeRipple draws the ring that spreads from the dispatcher box; it is
// invisible at rest.
func writeRipple(s *strings.Builder, disp rect, age float64) {
	r := rect{disp.x - rippleOut, disp.y - rippleOut, disp.w + 2*rippleOut, disp.h + 2*rippleOut}
	element(s, "rect", `id="ripple" `+rectAttrs(r, 14, "none", colSun, rippleTo, ` stroke-opacity="0"`),
		oneShot("stroke-width", fmtNum(rippleFrom)+";"+fmtNum(rippleTo), "", age),
		oneShot("stroke-opacity", fmtNum(ripplePeak)+";0", "", age))
}

// writeDots draws each live message dot running its card's connector route,
// into the card for a reply and out of it for a message the worker sent.
func writeDots(s *strings.Builder, g treeGeom) {
	for i, c := range g.cards {
		for _, sh := range c.n.shots {
			if sh.kind == shotMsgIn {
				writeDot(s, "dot-"+strconv.Itoa(i)+"-in", colSun, c.route, sh.age)
			}
			if sh.kind == shotMsgOut {
				writeDot(s, "dot-"+strconv.Itoa(i)+"-out", classColour(c.n.p.class, c.n.p.failed), reversed(c.route), sh.age)
			}
		}
	}
}

// writeBadges draws, after the cards, each live ping ring and check badge.
func writeBadges(s *strings.Builder, g treeGeom) {
	for i, c := range g.cards {
		col := classColour(c.n.p.class, c.n.p.failed)
		if age, ok := shotAge(c.n.shots, shotPhase); ok {
			writePing(s, i, c.r, col, age)
		}
		age, ok := shotAge(c.n.shots, shotPROpen)
		if merged, mok := shotAge(c.n.shots, shotMerged); mok && (!ok || merged < age) {
			age, ok = merged, true
		}
		if ok {
			writeCheck(s, i, c.r, col, age)
		}
	}
}

// writePing draws the ring that expands from a card's edge as it changes
// phase; its plain attributes are the rest geometry, invisible.
func writePing(s *strings.Builder, idx int, r rect, col string, age float64) {
	rest := rect{r.x - pingOut, r.y - pingOut, r.w + 2*pingOut, r.h + 2*pingOut}
	pair := func(from, to float64) string { return fmtNum(from) + ";" + fmtNum(to) }
	element(s, "rect", fmt.Sprintf(`id="ping-%d" `, idx)+rectAttrs(rest, 9, "none", col, pingPen, ` stroke-opacity="0"`),
		oneShot("x", pair(r.x, rest.x), "", age),
		oneShot("y", pair(r.y, rest.y), "", age),
		oneShot("width", pair(r.w, rest.w), "", age),
		oneShot("height", pair(r.h, rest.h), "", age),
		oneShot("stroke-opacity", fmtNum(pingPeak)+";0", "", age))
}

// writeCheck draws the check badge that pops on a card's top-left corner and
// fades; it rests hidden. The static translate group is the badge's base
// position, since a SMIL sampler adds the scale onto a transform attribute
// only.
func writeCheck(s *strings.Builder, idx int, r rect, col string, age float64) {
	fmt.Fprintf(s, `<g transform="translate(%s %s)">`+"\n", fmtNum(r.x), fmtNum(r.y))
	fmt.Fprintf(s, `<g id="check-%d" opacity="0">`+"\n", idx)
	s.WriteString(oneShotTransform("scale", "0;"+fmtNum(checkPop)+";1;1", "0;0.25;0.5;1", age) + "\n")
	s.WriteString(oneShot("opacity", "1;1;1;0", "0;0.25;0.75;1", age) + "\n")
	fmt.Fprintf(s, `<circle r="%s" fill="%s"/>`+"\n", fmtNum(checkR), col)
	s.WriteString(`<path d="M-5 0 L-1.5 3.5 L5 -3.5" stroke="#fff" stroke-width="2.4" fill="none"/>` + "\n")
	s.WriteString("</g>\n</g>\n")
}

func reversed(route []point) []point {
	r := slices.Clone(route)
	slices.Reverse(r)
	return r
}

// writeDot draws one dot that runs route over the first dotRunFrac of the
// one-shot window, then fades and rests, invisible, at the route's end.
// keyTimes are the cumulative length fractions scaled to the run, so the dot
// moves at a steady pace.
func writeDot(s *strings.Builder, id, fill string, route []point, age float64) {
	if len(route) < 2 {
		return
	}
	var total float64
	along := make([]float64, len(route))
	for i := 1; i < len(route); i++ {
		total += math.Hypot(route[i].x-route[i-1].x, route[i].y-route[i-1].y)
		along[i] = total
	}
	if total == 0 {
		return
	}
	var xs, ys, kts []string
	for i, p := range route {
		xs, ys = append(xs, fmtNum(p.x)), append(ys, fmtNum(p.y))
		kts = append(kts, strconv.FormatFloat(math.Round(along[i]/total*dotRunFrac*1e4)/1e4, 'f', -1, 64))
	}
	end := route[len(route)-1]
	xs, ys, kts = append(xs, fmtNum(end.x)), append(ys, fmtNum(end.y)), append(kts, "1")
	keyTimes := strings.Join(kts, ";")
	// The viewer samples only a few frames per run; the trail grows behind the
	// dot so each frame shows the travel so far. The gap is one past the length
	// so the next dash never wraps onto the end of the path. The hidden offset
	// leaves a 1 px dash at the start, under the dot: resvg warns "path dashing
	// failed" when nothing at all would be drawn.
	length, gap, hidden := fmtNum(total), fmtNum(total+1), fmtNum(total-1)
	var d strings.Builder
	for i, p := range route {
		op := " L "
		if i == 0 {
			op = "M "
		}
		d.WriteString(op + fmtNum(p.x) + " " + fmtNum(p.y))
	}
	element(s, "path", fmt.Sprintf(`id="trail-%s" d="%s" fill="none" stroke="%s" stroke-width="%d" stroke-linecap="round" stroke-dasharray="%s %s" stroke-dashoffset="%s" stroke-opacity="0"`,
		strings.TrimPrefix(id, "dot-"), d.String(), fill, trailWidth, length, gap, hidden),
		oneShot("stroke-dashoffset", hidden+";0;0", "0;"+dotHoldAt+";1", age),
		oneShot("stroke-opacity", fmtNum(trailPeak)+";"+fmtNum(trailPeak)+";0", "0;"+dotHoldAt+";1", age))
	element(s, "circle", fmt.Sprintf(`id="%s" cx="%s" cy="%s" r="%d" fill="%s" opacity="0"`, id, fmtNum(end.x), fmtNum(end.y), dotRadius, fill),
		oneShot("cx", strings.Join(xs, ";"), keyTimes, age),
		oneShot("cy", strings.Join(ys, ";"), keyTimes, age),
		oneShot("opacity", "1;1;0", "0;"+dotHoldAt+";1", age))
}

// writeLoopKeeper keeps aeye's loop at 3.6 s while a one-shot is drawn, so a
// 1.8 s effect is followed by 1.8 s of rest before the loop wraps and the
// expiry redraw lands in that rest. Its begin is what smil.go's sampler skips
// it by.
func writeLoopKeeper(s *strings.Builder) {
	element(s, "rect", `id="loop-keeper" x="0" y="0" width="1" height="1" fill="none" opacity="0"`,
		fmt.Sprintf(`<animate attributeName="opacity" values="%s" begin="0s" dur="%s" repeatCount="indefinite"/>`, keeperValues, keeperDur))
}
