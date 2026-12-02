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
	dotHoldAt    = "0.85"
	keeperDur    = "3.6s"
	keeperValues = "0;0"
)

// oneShot is one finite animate that ends at oneShotSeconds, started age
// seconds ago. Negative begin and fill="freeze" let a viewer that samples
// SMIL join the animation mid-flight.
func oneShot(attr, values, keyTimes string, age float64) string {
	kt := ""
	if keyTimes != "" {
		kt = ` keyTimes="` + keyTimes + `"`
	}
	return fmt.Sprintf(`<animate attributeName="%s" values="%s"%s begin="-%ss" dur="%ss" repeatCount="1" fill="freeze"/>`,
		attr, values, kt, ageText(age), strconv.FormatFloat(oneShotSeconds, 'f', -1, 64))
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

// cardFade fades a card in to base, the opacity it rests at.
func cardFade(base, age float64) string {
	return oneShot("opacity", fmtNum(fadeFrom)+";"+fmtNum(base), "", age)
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

func reversed(route []point) []point {
	r := slices.Clone(route)
	slices.Reverse(r)
	return r
}

// writeDot draws one dot that runs route over the one-shot window and rests,
// invisible, at the route's end. keyTimes are the cumulative length fractions,
// so the dot moves at a steady pace.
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
		kts = append(kts, strconv.FormatFloat(math.Round(along[i]/total*1e4)/1e4, 'f', -1, 64))
	}
	end := route[len(route)-1]
	keyTimes := strings.Join(kts, ";")
	element(s, "circle", fmt.Sprintf(`id="%s" cx="%s" cy="%s" r="%d" fill="%s" opacity="0"`, id, fmtNum(end.x), fmtNum(end.y), dotRadius, fill),
		oneShot("cx", strings.Join(xs, ";"), keyTimes, age),
		oneShot("cy", strings.Join(ys, ";"), keyTimes, age),
		oneShot("opacity", "1;1;0", "0;"+dotHoldAt+";1", age))
}

// writeLoopKeeper draws an invisible element whose animation never ends, so a
// viewer that stops at the last finite animation keeps playing. Its begin is
// what smil.go's sampler skips it by.
func writeLoopKeeper(s *strings.Builder) {
	element(s, "rect", `id="loop-keeper" x="0" y="0" width="1" height="1" fill="none" opacity="0"`,
		fmt.Sprintf(`<animate attributeName="opacity" values="%s" begin="0s" dur="%s" repeatCount="indefinite"/>`, keeperValues, keeperDur))
}
