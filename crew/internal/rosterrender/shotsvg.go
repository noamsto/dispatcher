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

// writeMsgComets draws each live message comet running its card's connector
// route, into the card for a reply and out of it for a message the worker
// sent.
func writeMsgComets(s *strings.Builder, g treeGeom) {
	for i, c := range g.cards {
		for _, sh := range c.n.shots {
			id := "msg-" + strconv.Itoa(i)
			if sh.kind == shotMsgIn {
				writeMsgComet(s, id+"-in", colSun, c.route, sh.age)
				writeArrivalPulse(s, id+"-in-pulse", c.r, 9, colSun, sh.age)
			}
			if sh.kind == shotMsgOut {
				writeMsgComet(s, id+"-out", colText, reversed(c.route), sh.age)
				box, rx := g.disp, 10.0
				if len(c.route) > 0 {
					box, rx = arrivalBox(g, c.route[0])
				}
				writeArrivalPulse(s, id+"-out-pulse", box, rx, colText, sh.age)
			}
		}
	}
}

// arrivalBox is the box the reversed route ends on: the one holding the
// route's start point p, with the corner radius its pulse follows.
func arrivalBox(g treeGeom, p point) (rect, float64) {
	const tol = 0.5
	holds := func(r rect) bool {
		return p.x >= r.x-tol && p.x <= r.x+r.w+tol && p.y >= r.y-tol && p.y <= r.y+r.h+tol
	}
	if holds(g.disp) {
		return g.disp, 10
	}
	for _, c := range g.cards {
		if holds(c.r) {
			return c.r, 9
		}
	}
	for _, gr := range g.groups {
		if holds(gr.r) {
			return gr.r, 12
		}
	}
	return g.disp, 10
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

// writeMsgComet draws one comet that runs route over the first three quarters
// (dotHoldAt) of the one-shot window, then fades and rests, invisible, at the
// route's end.
func writeMsgComet(s *strings.Builder, id, col string, route []point, age float64) {
	if len(route) < 2 {
		return
	}
	r, t, _, _ := cometLayers(route)
	if r == 0 {
		return
	}
	writeCometLayers(s, fmt.Sprintf(`id="%s" stroke="%s" opacity="0" stroke-dashoffset="%s"`, id, col, fmtNum(t-r)), col, route, 9,
		oneShot("opacity", "1;1;0", "0;"+dotHoldAt+";1", age),
		oneShot("stroke-dashoffset", fmtNum(t-1)+";"+fmtNum(t-r)+";"+fmtNum(t-r), "0;"+dotHoldAt+";1", age))
}

// writeArrivalPulse draws the ring that swells around box as the comet
// arrives; it rests invisible.
func writeArrivalPulse(s *strings.Builder, id string, box rect, rx float64, col string, age float64) {
	r := rect{box.x - rippleOut, box.y - rippleOut, box.w + 2*rippleOut, box.h + 2*rippleOut}
	element(s, "rect", fmt.Sprintf(`id="%s" `, id)+rectAttrs(r, rx+rippleOut, "none", col, 2, ` stroke-opacity="0"`),
		oneShot("stroke-opacity", "0;0;0.9;0", "0;0.5;0.75;1", age),
		oneShot("stroke-width", "2;2;6;2", "0;0.5;0.75;1", age))
}

// writeLoopKeeper stretches aeye's loop from the always-on 1.8 s to 3.6 s
// while a one-shot is drawn, so a 1.8 s effect is followed by 1.8 s of rest
// before the loop wraps and the expiry redraw lands in that rest. Its begin is
// what smil.go's sampler skips it by.
func writeLoopKeeper(s *strings.Builder) {
	element(s, "rect", `id="loop-keeper" x="0" y="0" width="1" height="1" fill="none" opacity="0"`,
		fmt.Sprintf(`<animate attributeName="opacity" values="%s" begin="0s" dur="%s" repeatCount="indefinite"/>`, keeperValues, keeperDur))
}
