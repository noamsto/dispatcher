package rosterrender

import (
	"encoding/xml"
	"errors"
	"io"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func drawShots(ps []planet, nowMS float64) (string, treeGeom) {
	tr, lg := buildFixture(ps, nil, nil)
	markShots(&tr, nowMS)
	svg, _, g := drawTree(tr, lg, selection{})
	return svg, g
}

// allShotsTree is a roster carrying every one-shot kind that exists.
func allShotsTree() (tree, legend) {
	ps := []planet{
		shotWorker("feat/1-a", eventTimes{launch: shotNowMS - 300, msgIn: shotNowMS - 200, msgOut: shotNowMS - 500}),
		shotWorker("feat/2-b", eventTimes{launch: shotNowMS - 700}),
	}
	tr, lg := buildFixture(ps, nil, nil)
	markShots(&tr, shotNowMS)
	return tr, lg
}

func animateOf(n xnode, attr string) xnode {
	for _, c := range n.Nodes {
		if c.XMLName.Local == "animate" && c.attr("attributeName") == attr {
			return c
		}
	}
	return xnode{}
}

func elementByID(t *testing.T, svg, id string) (xnode, bool) {
	t.Helper()
	var found xnode
	var ok bool
	decodeSVG(t, svg).walk(func(n xnode) {
		if n.attr("id") == id {
			found, ok = n, true
		}
	})
	return found, ok
}

func floats(t *testing.T, list string) []float64 {
	t.Helper()
	var out []float64
	for _, f := range strings.Split(list, ";") {
		v, err := strconv.ParseFloat(f, 64)
		if err != nil {
			t.Fatalf("%q: %v", list, err)
		}
		out = append(out, v)
	}
	return out
}

func wantOneShot(t *testing.T, a xnode, values, begin string) {
	t.Helper()
	if a.attr("values") != values || a.attr("begin") != begin || a.attr("dur") != "1.8s" || a.attr("repeatCount") != "1" || a.attr("fill") != "freeze" {
		t.Errorf("animate %v, want values %q begin %q dur 1.8s repeatCount 1 freeze", a, values, begin)
	}
}

func TestLaunchFadesInAndRipples(t *testing.T) {
	svg, _ := drawShots([]planet{shotWorker("feat/1-a", eventTimes{launch: shotNowMS - 350})}, shotNowMS)
	card, ok := elementByID(t, svg, "card-0")
	if !ok {
		t.Fatal("no card-0")
	}
	wantOneShot(t, animateOf(card, "opacity"), "0.3;1", "-0.35s")
	if last := card.Nodes[len(card.Nodes)-1]; last.XMLName.Local != "animate" || card.Nodes[0].XMLName.Local != "rect" {
		t.Errorf("card children: first %s, last %s, want the border rect first and the fade last", card.Nodes[0].XMLName.Local, last.XMLName.Local)
	}
	ripple, ok := elementByID(t, svg, "ripple")
	if !ok {
		t.Fatal("no ripple")
	}
	if ripple.attr("stroke-opacity") != "0" || ripple.attr("stroke-width") != "10" || ripple.attr("stroke") != colSun {
		t.Errorf("ripple at rest: %v", ripple)
	}
	wantOneShot(t, animateOf(ripple, "stroke-width"), "2;10", "-0.35s")
	wantOneShot(t, animateOf(ripple, "stroke-opacity"), "0.9;0", "-0.35s")

	done := crewWorker("feat/1-a", "feat/1-a", "done", agoMs(30))
	done.ev = eventTimes{launch: shotNowMS - 350}
	svg, _ = drawShots([]planet{done}, shotNowMS)
	card, _ = elementByID(t, svg, "card-0")
	wantOneShot(t, animateOf(card, "opacity"), "0.3;0.55", "-0.35s")

	svg, _ = drawShots([]planet{
		shotWorker("feat/1-a", eventTimes{launch: shotNowMS - 900}),
		shotWorker("feat/2-b", eventTimes{launch: shotNowMS - 100}),
	}, shotNowMS)
	if n := strings.Count(svg, `id="ripple"`); n != 1 {
		t.Fatalf("%d ripples, want 1", n)
	}
	ripple, _ = elementByID(t, svg, "ripple")
	wantOneShot(t, animateOf(ripple, "stroke-width"), "2;10", "-0.1s")
}

func TestMessageDotRunsTheRoute(t *testing.T) {
	svg, g := drawShots([]planet{shotWorker("feat/1-a", eventTimes{msgIn: shotNowMS - 200, msgOut: shotNowMS - 200})}, shotNowMS)
	route := g.cards[0].route
	if len(route) < 2 {
		t.Fatalf("route %v", route)
	}
	var xs, ys []float64
	for _, p := range route {
		xs, ys = append(xs, p.x), append(ys, p.y)
	}
	for _, tc := range []struct {
		id   string
		rev  bool
		fill string
	}{{"dot-0-in", false, colSun}, {"dot-0-out", true, colWorking}} {
		dot, ok := elementByID(t, svg, tc.id)
		if !ok {
			t.Fatalf("no %s", tc.id)
		}
		wx, wy := slices.Clone(xs), slices.Clone(ys)
		if tc.rev {
			slices.Reverse(wx)
			slices.Reverse(wy)
		}
		if dot.attr("r") != "4" || dot.attr("opacity") != "0" || dot.attr("fill") != tc.fill {
			t.Errorf("%s at rest: %v", tc.id, dot)
		}
		for _, a := range []struct {
			attr string
			want []float64
		}{{"cx", wx}, {"cy", wy}} {
			an := animateOf(dot, a.attr)
			if an.attr("begin") != "-0.2s" || an.attr("repeatCount") != "1" || an.attr("fill") != "freeze" {
				t.Errorf("%s %s animate: %v", tc.id, a.attr, an)
			}
			got := floats(t, an.attr("values"))
			want := append(slices.Clone(a.want), a.want[len(a.want)-1])
			if !slices.Equal(got, want) {
				t.Errorf("%s %s values %v, want %v", tc.id, a.attr, got, want)
			}
			if rest := dot.num(t, a.attr); rest != a.want[len(a.want)-1] {
				t.Errorf("%s rest %s = %g, want %g", tc.id, a.attr, rest, a.want[len(a.want)-1])
			}
			kt := floats(t, an.attr("keyTimes"))
			if len(kt) != len(got) || kt[0] != 0 || kt[len(kt)-1] != 1 || kt[len(kt)-2] != 0.75 || !slices.IsSorted(kt) {
				t.Errorf("%s %s keyTimes %v", tc.id, a.attr, kt)
			}
		}
		kt := floats(t, animateOf(dot, "cx").attr("keyTimes"))
		var total float64
		pts := make([]point, len(wx))
		for i := range wx {
			pts[i] = point{wx[i], wy[i]}
			if i > 0 {
				total += math.Hypot(pts[i].x-pts[i-1].x, pts[i].y-pts[i-1].y)
			}
		}
		var run float64
		for i := 1; i < len(pts); i++ {
			run += math.Hypot(pts[i].x-pts[i-1].x, pts[i].y-pts[i-1].y)
			if math.Abs(kt[i]-0.75*run/total) > 1e-3 {
				t.Errorf("%s keyTimes[%d] = %g, want %g", tc.id, i, kt[i], run/total)
			}
		}
		op := animateOf(dot, "opacity")
		if op.attr("values") != "1;1;0" || op.attr("keyTimes") != "0;0.75;1" || op.attr("begin") != "-0.2s" {
			t.Errorf("%s opacity animate: %v", tc.id, op)
		}
	}

	g.cards[0].route = nil
	var sb strings.Builder
	g.cards[0].n.shots = []shot{{shotMsgIn, 0.2}, {shotMsgOut, 0.2}}
	writeDots(&sb, g)
	if sb.Len() != 0 {
		t.Errorf("a card without a route drew %q", sb.String())
	}
}

func TestMessageTrailLeadsTheDot(t *testing.T) {
	svg, g := drawShots([]planet{shotWorker("feat/1-a", eventTimes{msgIn: shotNowMS - 200, msgOut: shotNowMS - 200})}, shotNowMS)
	route := g.cards[0].route
	var total float64
	for i := 1; i < len(route); i++ {
		total += math.Hypot(route[i].x-route[i-1].x, route[i].y-route[i-1].y)
	}
	for _, tc := range []struct {
		suffix string
		rev    bool
		fill   string
	}{{"0-in", false, colSun}, {"0-out", true, colWorking}} {
		path := route
		if tc.rev {
			path = reversed(route)
		}
		var d strings.Builder
		for i, p := range path {
			op := " L "
			if i == 0 {
				op = "M "
			}
			d.WriteString(op + fmtNum(p.x) + " " + fmtNum(p.y))
		}
		l, gap, hidden := fmtNum(total), fmtNum(total+1), fmtNum(total-1)
		trail, ok := elementByID(t, svg, "trail-"+tc.suffix)
		if !ok {
			t.Fatalf("no trail-%s", tc.suffix)
		}
		if trail.XMLName.Local != "path" || trail.attr("d") != d.String() || trail.attr("fill") != "none" ||
			trail.attr("stroke") != tc.fill || trail.attr("stroke-width") != "3" || trail.attr("stroke-linecap") != "round" ||
			trail.attr("stroke-dasharray") != l+" "+gap || trail.attr("stroke-dashoffset") != hidden || trail.attr("stroke-opacity") != "0" {
			t.Errorf("trail-%s at rest: %v (want d %q, length %s)", tc.suffix, trail, d.String(), l)
		}
		off, op := animateOf(trail, "stroke-dashoffset"), animateOf(trail, "stroke-opacity")
		if off.attr("values") != hidden+";0;0" || off.attr("keyTimes") != "0;0.75;1" || off.attr("begin") != "-0.2s" {
			t.Errorf("trail-%s dashoffset animate: %v", tc.suffix, off)
		}
		if op.attr("values") != "0.8;0.8;0" || op.attr("keyTimes") != "0;0.75;1" || op.attr("begin") != "-0.2s" {
			t.Errorf("trail-%s opacity animate: %v", tc.suffix, op)
		}
		if a, b := strings.Index(svg, `id="trail-`+tc.suffix+`"`), strings.Index(svg, `id="dot-`+tc.suffix+`"`); a < 0 || b < 0 || a > b {
			t.Errorf("trail-%s is not drawn before its dot (%d, %d)", tc.suffix, a, b)
		}
	}
}

func TestOneShotPastItsWindowEmitsNothing(t *testing.T) {
	quiet, _ := drawShots([]planet{shotWorker("feat/1-a", eventTimes{})}, shotNowMS)
	for name, ev := range map[string]eventTimes{
		"launch": {launch: shotNowMS - 1800},
		"msgIn":  {msgIn: shotNowMS - 1800},
		"msgOut": {msgOut: shotNowMS - 1800},
	} {
		got, _ := drawShots([]planet{shotWorker("feat/1-a", ev)}, shotNowMS)
		if got != quiet {
			t.Errorf("%s at age 1.8 changed the svg", name)
		}
	}
}

var beginRe = regexp.MustCompile(`begin="-([0-9.]+)s"`)

func TestOneShotBeginShiftsWithTheClock(t *testing.T) {
	ps := []planet{
		shotWorker("feat/1-a", eventTimes{launch: shotNowMS - 300, msgIn: shotNowMS - 200, msgOut: shotNowMS - 500}),
		shotWorker("feat/2-b", eventTimes{msgIn: shotNowMS - 700}),
	}
	a, _ := drawShots(ps, shotNowMS)
	b, _ := drawShots(ps, shotNowMS+1000)
	am, bm := beginRe.FindAllStringSubmatch(a, -1), beginRe.FindAllStringSubmatch(b, -1)
	if len(am) == 0 || len(am) != len(bm) {
		t.Fatalf("%d and %d begins", len(am), len(bm))
	}
	for i := range am {
		x, _ := strconv.ParseFloat(am[i][1], 64)
		y, _ := strconv.ParseFloat(bm[i][1], 64)
		if math.Abs(y-x-1) > 1e-9 {
			t.Errorf("begin %d moved %g -> %g, want exactly 1 s", i, x, y)
		}
	}
	if got := beginRe.ReplaceAllString(b, `begin="-X"`); got != beginRe.ReplaceAllString(a, `begin="-X"`) {
		t.Error("the svgs differ beyond the begin values")
	}
	if !strings.Contains(a, `begin="0s"`) || !strings.Contains(b, `begin="0s"`) {
		t.Error("the keeper's begin moved or is missing")
	}
}

func TestLoopKeeper(t *testing.T) {
	svg, _ := drawShots([]planet{shotWorker("feat/1-a", eventTimes{msgIn: shotNowMS - 100})}, shotNowMS)
	if n := strings.Count(svg, `id="loop-keeper"`); n != 1 {
		t.Fatalf("%d keepers, want 1", n)
	}
	k, _ := elementByID(t, svg, "loop-keeper")
	a := animateOf(k, "opacity")
	if k.XMLName.Local != "rect" || k.attr("opacity") != "0" || a.attr("values") != "0;0" || a.attr("begin") != "0s" || a.attr("dur") != "3.6s" || a.attr("repeatCount") != "indefinite" {
		t.Errorf("keeper %v", k)
	}
	svg, _ = drawShots([]planet{shotWorker("feat/1-a", eventTimes{})}, shotNowMS)
	if strings.Contains(svg, "loop-keeper") {
		t.Error("a keeper without a one-shot")
	}
}

func TestOneShotsLeaveTheMapPeriodAlone(t *testing.T) {
	ps := func(ev eventTimes) []planet {
		return []planet{shotWorker("feat/1-a", ev), crewWorker("feat/2-b", "feat/2-b", "working", agoMs(0.5))}
	}
	with, _ := drawShots(ps(eventTimes{launch: shotNowMS - 300, msgIn: shotNowMS - 200}), shotNowMS)
	without, _ := drawShots(ps(eventTimes{}), shotNowMS)
	if smilPeriodMS(without) == 0 {
		t.Fatal("the roster has no flow")
	}
	if a, b := smilPeriodMS(with), smilPeriodMS(without); a != b {
		t.Errorf("period %d with one-shots, %d without", a, b)
	}
	dot, ok := elementByID(t, sampleSMIL(with, 900), "dot-0-in")
	if !ok || dot.attr("opacity") != "0" {
		t.Errorf("sampled dot %v", dot)
	}
}

// shotAnim is a one-shot animate and the element it animates.
type shotAnim struct{ parent, a xnode }

// key names the animate as "<parent id, or rect>|<tag>|<attribute or type>".
func (sa shotAnim) key() string {
	owner := sa.parent.attr("id")
	if owner == "" {
		owner = sa.parent.XMLName.Local
	}
	what := sa.a.attr("attributeName")
	if sa.a.XMLName.Local == "animateTransform" {
		what = sa.a.attr("type")
	}
	return owner + "|" + sa.a.XMLName.Local + "|" + what
}

func oneShotAnims(root xnode) []shotAnim {
	var out []shotAnim
	root.walk(func(n xnode) {
		for _, c := range n.Nodes {
			if strings.HasPrefix(c.attr("begin"), "-") {
				out = append(out, shotAnim{n, c})
			}
		}
	})
	return out
}

func shotKeys(sas []shotAnim) []string {
	var keys []string
	for _, sa := range sas {
		keys = append(keys, sa.key())
	}
	slices.Sort(keys)
	return keys
}

// swings are the durations of the moves between consecutive values.
func swings(t *testing.T, a xnode) []float64 {
	t.Helper()
	n := len(strings.Split(a.attr("values"), ";"))
	kt := make([]float64, n)
	if s := a.attr("keyTimes"); s != "" {
		kt = floats(t, s)
	} else {
		for i := range kt {
			kt[i] = float64(i) / float64(n-1)
		}
	}
	var out []float64
	for i := 1; i < len(kt); i++ {
		out = append(out, (kt[i]-kt[i-1])*oneShotSeconds)
	}
	return out
}

func lastValue(a xnode) string {
	vs := strings.Split(a.attr("values"), ";")
	return vs[len(vs)-1]
}

var shotKinds = []struct {
	name  string
	state string
	ev    func(ts float64) eventTimes
	want  []string
}{
	{"launch", "working", func(ts float64) eventTimes { return eventTimes{launch: ts} },
		[]string{"card-0|animate|opacity", "ripple|animate|stroke-opacity", "ripple|animate|stroke-width"}},
	{"msgIn", "working", func(ts float64) eventTimes { return eventTimes{msgIn: ts} },
		[]string{"dot-0-in|animate|cx", "dot-0-in|animate|cy", "dot-0-in|animate|opacity",
			"trail-0-in|animate|stroke-dashoffset", "trail-0-in|animate|stroke-opacity"}},
	{"msgOut", "working", func(ts float64) eventTimes { return eventTimes{msgOut: ts} },
		[]string{"dot-0-out|animate|cx", "dot-0-out|animate|cy", "dot-0-out|animate|opacity",
			"trail-0-out|animate|stroke-dashoffset", "trail-0-out|animate|stroke-opacity"}},
	{"phase", "working", func(ts float64) eventTimes { return eventTimes{phase: ts} },
		[]string{
			"ping-0|animate|height", "ping-0|animate|stroke-opacity", "ping-0|animate|width", "ping-0|animate|x", "ping-0|animate|y",
			"slide-0|animate|opacity", "slide-0|animateTransform|translate",
		}},
	{"blocked", "working", func(ts float64) eventTimes { return eventTimes{blocked: ts} },
		[]string{"card-0|animateTransform|translate"}},
	{"prOpen", "pr_open", func(ts float64) eventTimes { return eventTimes{prOpen: ts} },
		[]string{"check-0|animate|opacity", "check-0|animateTransform|scale", "rect|animate|stroke-width"}},
	{"failed", "failed", func(ts float64) eventTimes { return eventTimes{failed: ts} },
		[]string{"card-0|animate|opacity", "rect|animate|stroke-width"}},
	{"done", "done", func(ts float64) eventTimes { return eventTimes{done: ts} },
		[]string{"card-0|animate|opacity"}},
	{"merged", "done", func(ts float64) eventTimes { return eventTimes{merged: ts} },
		[]string{"check-0|animate|opacity", "check-0|animateTransform|scale"}},
}

func shotTree(state string, ev eventTimes) []planet {
	p := crewWorker("feat/1-a", "feat/1-a", state, agoMs(30))
	p.ev = ev
	return []planet{p}
}

func TestShotKinds(t *testing.T) {
	effectIDs := []string{`id="ripple"`, `id="dot-`, `id="trail-`, `id="ping-`, `id="slide-`, `id="check-`}
	for _, k := range shotKinds {
		t.Run(k.name, func(t *testing.T) {
			ps := shotTree(k.state, k.ev(shotNowMS-400))
			svg, _ := drawShots(ps, shotNowMS)
			sas := oneShotAnims(decodeSVG(t, svg))
			want := slices.Sorted(slices.Values(k.want))
			if got := shotKeys(sas); !slices.Equal(got, want) {
				t.Fatalf("animates %v, want %v", got, want)
			}
			for _, sa := range sas {
				if sa.a.attr("begin") != "-0.4s" {
					t.Errorf("%s begin %q, want -0.4s", sa.key(), sa.a.attr("begin"))
				}
				if sa.a.attr("dur") != "1.8s" || sa.a.attr("repeatCount") != "1" || sa.a.attr("fill") != "freeze" {
					t.Errorf("%s is not a frozen 1.8 s one-shot: %v", sa.key(), sa.a)
				}
			}

			old, _ := drawShots(ps, shotNowMS+1400)
			if strings.Contains(old, `begin="-`) {
				t.Errorf("an event 1.8 s old still animates")
			}
			for _, id := range effectIDs {
				if strings.Contains(old, id) {
					t.Errorf("an event 1.8 s old still draws %s", id)
				}
			}

			later, _ := drawShots(ps, shotNowMS+1000)
			for _, sa := range oneShotAnims(decodeSVG(t, later)) {
				if sa.a.attr("begin") != "-1.4s" {
					t.Errorf("%s begin %q one second later, want -1.4s", sa.key(), sa.a.attr("begin"))
				}
			}
			if n := len(oneShotAnims(decodeSVG(t, later))); n != len(sas) {
				t.Errorf("%d animates one second later, want %d", n, len(sas))
			}

			for _, sa := range sas {
				restsAtItsEnd(t, sa)
				for i, d := range swings(t, sa.a) {
					if strings.HasPrefix(sa.parent.attr("id"), "dot-") && (sa.a.attr("attributeName") == "cx" || sa.a.attr("attributeName") == "cy") {
						continue
					}
					if d < 0.45-1e-9 {
						t.Errorf("%s swing %d lasts %g s, want at least 0.45", sa.key(), i, d)
					}
				}
			}
		})
	}
}

// restsAtItsEnd checks R2: the animate's frozen end value is the element's
// plain attribute, so a renderer that ignores animation draws the rest state.
func restsAtItsEnd(t *testing.T, sa shotAnim) {
	t.Helper()
	end := lastValue(sa.a)
	if sa.a.XMLName.Local == "animateTransform" {
		if sa.parent.attr("transform") != "" {
			t.Errorf("%s: the animated element has a plain transform %q", sa.key(), sa.parent.attr("transform"))
		}
		want := map[string]string{"translate": "0 0", "scale": "1"}[sa.a.attr("type")]
		if end != want {
			t.Errorf("%s ends at %q, want the identity %q", sa.key(), end, want)
		}
		return
	}
	attr := sa.a.attr("attributeName")
	if attr == "stroke-dashoffset" && strings.HasPrefix(sa.parent.attr("id"), "trail-") {
		return // the trail rests hidden by stroke-opacity, which is checked
	}
	plain := 1.0
	if sa.parent.attr(attr) != "" {
		plain = sa.parent.num(t, attr)
	}
	if got := floats(t, end)[0]; math.Abs(got-plain) > 1e-9 {
		t.Errorf("%s ends at %g, but the plain %s is %g", sa.key(), got, attr, plain)
	}
}

func TestShotPingOnCompactCard(t *testing.T) {
	ps := shotTree("working", eventTimes{phase: shotNowMS - 400})
	tr, _ := buildFixture(ps, nil, nil)
	tr.mode = modeRepos
	markShots(&tr, shotNowMS)
	g := layoutTree(tr)
	if len(g.cards) != 1 || !g.cards[0].compact {
		t.Fatalf("want one compact card, got %+v", g.cards)
	}
	svg := renderTreeSVG(tr, g, headerInfo{}, selection{})
	if !strings.Contains(svg, `id="ping-0"`) {
		t.Error("a compact card draws no ping")
	}
	if strings.Contains(svg, `id="slide-`) {
		t.Error("a compact card slides a detail row it does not have")
	}
}

// smilBudget counts the SMIL elements and the encoding/xml tokens of svg,
// tokens exactly as aeye's parseSVGDoc does (non-strict RawToken loop).
func smilBudget(t *testing.T, svg string) (anims, tokens int) {
	t.Helper()
	for _, el := range []string{"<animate ", "<animateTransform ", "<set "} {
		anims += strings.Count(svg, el)
	}
	dec := xml.NewDecoder(strings.NewReader(svg))
	dec.Strict = false
	for {
		_, err := dec.RawToken()
		if errors.Is(err, io.EOF) {
			return anims, tokens
		}
		if err != nil {
			t.Fatal(err)
		}
		tokens++
	}
}

// TestSMILBudget holds the worst drawn roster under aeye's smilMaxAnims (256)
// and smilMaxTokens (20000) so the diagram keeps animating. The worst case is
// maxPlanets workers in tree mode (roomy cards carry the most elements), the
// newest maxAnimated working with flow and glow, maxAnimated blocked pulses,
// and every kind of one-shot on maxAnimated roomy cards; node.shots is set
// directly because the shared cap never yields that from a bus.
func TestSMILBudget(t *testing.T) {
	build := func(mode treeMode, withShots bool) string {
		var ps []planet
		for i := range maxPlanets {
			state, age := "pr_open", 500.0+float64(i)
			switch {
			case i < maxAnimated:
				state, age = "working", 1+float64(i)
			case i < 2*maxAnimated:
				state, age = "blocked", 1+float64(i)
			}
			ps = append(ps, crewWorker("feat/"+strconv.Itoa(100+i)+"-w", "w", state, agoMs(age)))
		}
		tr, _ := buildFixture(ps, nil, nil)
		tr.mode = mode
		if withShots {
			var all []shot
			for k := shotLaunch; k <= shotMerged; k++ {
				all = append(all, shot{kind: k, age: 0.4})
			}
			for _, n := range tr.workers()[:maxAnimated] {
				n.shots = all
			}
		}
		return renderTreeSVG(tr, layoutTreeFor(tr, orientPortrait), headerInfo{crew: "c"}, selection{})
	}
	for _, c := range []struct {
		name      string
		mode      treeMode
		withShots bool
	}{
		{"baseline tree", modeTree, false},
		{"baseline repos", modeRepos, false},
		{"worst case", modeTree, true},
	} {
		anims, tokens := smilBudget(t, build(c.mode, c.withShots))
		t.Logf("%s: %d animates, %d tokens", c.name, anims, tokens)
		if anims >= 256 || tokens >= 20000 {
			t.Errorf("%s: %d animates (< 256), %d tokens (< 20000)", c.name, anims, tokens)
		}
	}
}

func TestWorkingCardWithFalseExitedStaysBright(t *testing.T) {
	for _, ev := range []eventTimes{{failed: shotNowMS - 400}, {done: shotNowMS - 400}} {
		svg, _ := drawShots(shotTree("working", ev), shotNowMS)
		if strings.Contains(svg, `values="1;0.55"`) {
			t.Errorf("a working card fades: %+v", ev)
		}
		if strings.Contains(svg, `begin="-`) {
			t.Errorf("a working card animates a one-shot for %+v", ev)
		}
	}
}
