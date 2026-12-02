package rosterrender

import (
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
			if !slices.Equal(got, a.want) {
				t.Errorf("%s %s values %v, want %v", tc.id, a.attr, got, a.want)
			}
			if rest := dot.num(t, a.attr); rest != a.want[len(a.want)-1] {
				t.Errorf("%s rest %s = %g, want %g", tc.id, a.attr, rest, a.want[len(a.want)-1])
			}
			kt := floats(t, an.attr("keyTimes"))
			if len(kt) != len(got) || kt[0] != 0 || kt[len(kt)-1] != 1 || !slices.IsSorted(kt) {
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
			if math.Abs(kt[i]-run/total) > 1e-3 {
				t.Errorf("%s keyTimes[%d] = %g, want %g", tc.id, i, kt[i], run/total)
			}
		}
		op := animateOf(dot, "opacity")
		if op.attr("values") != "1;1;0" || op.attr("keyTimes") != "0;0.85;1" || op.attr("begin") != "-0.2s" {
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
