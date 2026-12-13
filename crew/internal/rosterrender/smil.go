package rosterrender

import (
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// maxLoopMS caps the sampled loop: an animation that would push the common
// period past it is frozen at its first value.
const maxLoopMS = 4000

var (
	// animatedRe is an element whose first children are <animate>s: the whole
	// element when they are all its children, else just its open tag and them
	// (a comet group holds its layer paths after its one animate).
	animatedRe = regexp.MustCompile(`<([a-z]+)((?: [^<>]*)?)>\s*((?:<animate [^<>]*/>\s*)+)(?:</([a-z]+)>)?`)
	animateRe  = regexp.MustCompile(`<animate [^<>]*/>`)
	attrRe     = regexp.MustCompile(`([a-zA-Z][a-zA-Z-]*)="([^"]*)"`)
)

// smilAnim is one <animate> as element() writes it. Only a single number with
// an s or ms duration and numeric values can be sampled; colours, multi-number
// lists and transforms freeze at their first value. An <animate> without values,
// with a finite repeatCount, or with from, to, by, keyTimes, calcMode, begin,
// additive, accumulate, end or repeatDur, cannot be sampled correctly: it is
// dropped and leaves the base attribute alone (first is empty).
type smilAnim struct {
	attr   string
	first  string
	values []float64
	durMS  int
	live   bool // sampled over the loop rather than frozen
}

func parseAnim(tag string) smilAnim {
	var a smilAnim
	var values, dur string
	for _, m := range attrRe.FindAllStringSubmatch(tag, -1) {
		switch m[1] {
		case "from", "to", "by", "keyTimes", "calcMode", "begin", "additive", "accumulate", "end", "repeatDur":
			return smilAnim{}
		case "repeatCount":
			if m[2] != "indefinite" {
				return smilAnim{}
			}
		case "attributeName":
			a.attr = m[2]
		case "values":
			values = m[2]
		case "dur":
			dur = m[2]
		}
	}
	parts := strings.Split(values, ";")
	a.first = strings.TrimSpace(parts[0])
	for _, p := range parts {
		v, err := strconv.ParseFloat(strings.TrimSpace(p), 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return a
		}
		a.values = append(a.values, v)
	}
	a.durMS = durMS(dur)
	a.live = a.durMS > 0
	return a
}

// durMS reads "1.8s" or "900ms" as whole milliseconds, 0 when it is neither.
func durMS(dur string) int {
	unit, scale := "s", 1000.0
	if strings.HasSuffix(dur, "ms") {
		unit, scale = "ms", 1
	}
	num, ok := strings.CutSuffix(dur, unit)
	if !ok {
		return 0
	}
	v, err := strconv.ParseFloat(num, 64)
	if err != nil || math.IsNaN(v) || v <= 0 || v*scale > maxLoopMS*1000 {
		return 0
	}
	return int(math.Round(v * scale))
}

func gcd(a, b int) int {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

// fitLoop folds the sampleable durations shortest first into one period,
// marking every animation that would exceed maxLoopMS as frozen. It returns 0
// when nothing is left animating.
func fitLoop(anims []smilAnim) int {
	order := make([]int, 0, len(anims))
	for i, a := range anims {
		if a.live {
			order = append(order, i)
		}
	}
	slices.SortStableFunc(order, func(x, y int) int { return anims[x].durMS - anims[y].durMS })
	period, kept := 1, 0
	for _, i := range order {
		d := anims[i].durMS
		l := period / gcd(period, d) * d
		if d > maxLoopMS || l > maxLoopMS {
			anims[i].live = false
			continue
		}
		period = l
		kept++
	}
	if kept == 0 {
		return 0
	}
	return period
}

func animsIn(svg string) [][]smilAnim {
	var out [][]smilAnim
	for _, m := range animatedRe.FindAllStringSubmatch(svg, -1) {
		if m[4] != "" && m[1] != m[4] || strings.HasSuffix(strings.TrimSpace(m[2]), "/") {
			continue
		}
		var as []smilAnim
		for _, tag := range animateRe.FindAllString(m[3], -1) {
			as = append(as, parseAnim(tag))
		}
		out = append(out, as)
	}
	return out
}

func flatten(groups [][]smilAnim) []smilAnim {
	var all []smilAnim
	for _, g := range groups {
		all = append(all, g...)
	}
	return all
}

// smilPeriodMS is the loop the SVG's animations share: the LCM of their
// durations, folded shortest first and capped at maxLoopMS, 0 when nothing
// can be sampled.
func smilPeriodMS(svg string) int {
	return fitLoop(flatten(animsIn(svg)))
}

// sampleSMIL returns the SVG as it looks tMS into the loop: each animation's
// attribute is set on its parent, present or not, to the linear interpolation
// of its evenly spaced values, and the <animate> children are removed. Frozen
// animations (over the loop cap, or colour and multi-value ones) keep their
// first value; unsampleable ones (see smilAnim) leave the parent untouched.
func sampleSMIL(svg string, tMS float64) string {
	all := flatten(animsIn(svg))
	fitLoop(all)
	next := 0
	return animatedRe.ReplaceAllStringFunc(svg, func(el string) string {
		m := animatedRe.FindStringSubmatch(el)
		if m[4] != "" && m[1] != m[4] || strings.HasSuffix(strings.TrimSpace(m[2]), "/") {
			return el
		}
		attrs := strings.TrimSpace(m[2])
		sampled := false
		for range animateRe.FindAllString(m[3], -1) {
			a := all[next]
			next++
			if a.first != "" {
				attrs = setAttr(attrs, a.attr, a.valueAt(tMS))
				sampled = true
			}
		}
		if m[4] == "" {
			return "<" + m[1] + " " + attrs + ">"
		}
		if !sampled {
			return "<" + m[1] + " " + attrs + "/>"
		}
		return "<" + m[1] + " " + attrs + "></" + m[4] + ">"
	})
}

func (a smilAnim) valueAt(tMS float64) string {
	if !a.live || len(a.values) < 2 {
		return a.first
	}
	phase := math.Mod(tMS, float64(a.durMS)) / float64(a.durMS)
	pos := phase * float64(len(a.values)-1)
	k := min(int(pos), len(a.values)-2)
	v := a.values[k] + (a.values[k+1]-a.values[k])*(pos-float64(k))
	return strconv.FormatFloat(math.Round(v*1e4)/1e4, 'f', -1, 64)
}

func setAttr(attrs, name, value string) string {
	re := regexp.MustCompile(`(^|\s)` + regexp.QuoteMeta(name) + `="[^"]*"`)
	set := name + `="` + value + `"`
	if re.MatchString(attrs) {
		return re.ReplaceAllStringFunc(attrs, func(s string) string {
			return s[:len(s)-len(strings.TrimLeft(s, " \t\n"))] + set
		})
	}
	if attrs == "" {
		return set
	}
	return attrs + " " + set
}
