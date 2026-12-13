package rosterrender

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func allTreeRenders() map[string]func() (string, tree, treeGeom) {
	out := map[string]func() (string, tree, treeGeom){}
	for _, f := range treeFixtures {
		for _, m := range []treeMode{modeTree, modeRepos} {
			out[fmt.Sprintf("%s/%d", f.name, m)] = func() (string, tree, treeGeom) { return f.renderAs(m, selection{}) }
		}
	}
	for _, f := range []treeFixture{manyRepos(5, 2), manyRepos(6, 2), manyRepos(9, 2), manyWorkers(13)} {
		out[f.name] = func() (string, tree, treeGeom) { return f.render(selection{}) }
	}
	return out
}

func TestWorkersFollowLayoutOrder(t *testing.T) {
	for name, render := range allTreeRenders() {
		_, tr, g := render()
		ws := tr.workers()
		if len(ws) != len(g.cards) {
			t.Fatalf("%s: %d workers, %d cards", name, len(ws), len(g.cards))
		}
		for i, c := range g.cards {
			if c.n != ws[i] {
				t.Errorf("%s: card %d is %s, workers()[%d] is %s", name, i, c.n.p.branch, i, ws[i].p.branch)
			}
		}
	}
}

func TestEveryCardIsInsideTheCanvasAndClear(t *testing.T) {
	for name, render := range allTreeRenders() {
		_, _, g := render()
		var rs []rect
		for _, c := range g.cards {
			rs = append(rs, c.r)
		}
		for _, w := range g.waits {
			rs = append(rs, w.r)
		}
		for i, r := range rs {
			if !r.inside(g.W, g.H) {
				t.Errorf("%s: card %d %+v outside the %g x %g canvas", name, i, r, g.W, g.H)
			}
			for j := i + 1; j < len(rs); j++ {
				if r.overlaps(rs[j]) {
					t.Errorf("%s: cards %d and %d overlap", name, i, j)
				}
			}
		}
		for _, grp := range g.groups {
			if !grp.r.inside(g.W, g.H) {
				t.Errorf("%s: group %q %+v outside the canvas", name, grp.title, grp.r)
			}
		}
	}
}

func TestEmptyRosterDrawsTheHeaderOnly(t *testing.T) {
	svg, _, g := drawTree(tree{}, legend{}, selection{})
	if g.H != g.hdr.h || g.hdr.h <= 0 || strings.Contains(svg, "dispatcher") {
		t.Errorf("height %g (hdr %g), dispatcher drawn: %v", g.H, g.hdr.h, strings.Contains(svg, "dispatcher"))
	}
	decodeSVG(t, svg)
}

var rowConnRe = regexp.MustCompile(`^M([\d.]+),([\d.]+) (?:H([\d.]+) )?V([\d.]+) H([\d.]+)$`)

func TestEveryRowHasAConnector(t *testing.T) {
	for _, f := range []treeFixture{treeFixtures[1], treeFixtures[2], manyRepos(6, 2)} {
		t.Run(f.name, func(t *testing.T) {
			svg, _, g := f.renderAs(modeRepos, selection{})
			if len(g.rows) < 2 {
				t.Fatalf("fixture has %d rows; it must have several", len(g.rows))
			}
			conns := map[string]xnode{}
			decodeSVG(t, svg).walk(func(n xnode) {
				if id := n.attr("id"); n.XMLName.Local == "path" && strings.HasPrefix(id, "row-conn-") {
					conns[id] = n
				}
			})
			if len(conns) != len(g.rows) {
				t.Fatalf("%d row connectors for %d rows", len(conns), len(g.rows))
			}
			var stroke, width string
			for i, row := range g.rows {
				p, ok := conns["row-conn-"+strconv.Itoa(i)]
				if !ok {
					t.Fatalf("row %d has no connector", i)
				}
				m := rowConnRe.FindStringSubmatch(p.attr("d"))
				if m == nil {
					t.Fatalf("row %d: unexpected path %q", i, p.attr("d"))
				}
				if m[1] != fmtNum(row.from.x) || m[2] != fmtNum(row.from.y) || m[4] != fmtNum(row.bus) || m[5] != fmtNum(row.lastCx) {
					t.Errorf("row %d: path %q does not run from %v to bus %g, last card %g", i, p.attr("d"), row.from, row.bus, row.lastCx)
				}
				if i == 0 {
					stroke, width = p.attr("stroke"), p.attr("stroke-width")
				}
				if p.attr("stroke") != stroke || p.attr("stroke-width") != width || p.attr("stroke-dasharray") != "" {
					t.Errorf("row %d: stroke %q/%q differs from row 0 (%q/%q)", i, p.attr("stroke"), p.attr("stroke-width"), stroke, width)
				}
			}
		})
	}
}

func TestReposWrapAtFiveOrMoreRepos(t *testing.T) {
	for _, n := range []int{5, 6, 9} {
		for _, tc := range []struct {
			name     string
			orient   orientation
			prefix   string
			minBands int
			exact    bool
		}{
			{"landscape", orientLandscape, "0 0 1120 ", 2, false},
			{"portrait", orientPortrait, "0 0 760 ", n, true},
		} {
			t.Run(fmt.Sprintf("%d/%s", n, tc.name), func(t *testing.T) {
				tr, _ := manyRepos(n, 2).build()
				g := layoutTreeFor(tr, tc.orient)
				svg := renderTreeSVG(tr, g, headerInfo{crew: "crew 1792528057-3929"}, selection{})
				if tr.mode != modeRepos || len(g.groups) != n {
					t.Fatalf("mode %v, %d groups", tr.mode, len(g.groups))
				}
				if got := decodeSVG(t, svg).attr("viewBox"); !strings.HasPrefix(got, tc.prefix) {
					t.Errorf("viewBox = %q, want prefix %q", got, tc.prefix)
				}
				bands := map[float64]bool{}
				for _, grp := range g.groups {
					bands[grp.r.y] = true
					if grp.r.x < 0 || grp.r.x+grp.r.w > g.W {
						t.Errorf("group %q spans %g..%g (canvasW=%g)", grp.title, grp.r.x, grp.r.x+grp.r.w, g.W)
					}
				}
				if tc.exact && len(bands) != tc.minBands {
					t.Errorf("%d groups in %d bands, want %d", n, len(bands), tc.minBands)
				} else if !tc.exact && len(bands) < tc.minBands {
					t.Errorf("%d groups in %d bands, want >= %d", n, len(bands), tc.minBands)
				}
				anchor := fmt.Sprintf("M%s,%s V", fmtNum(g.disp.x+g.disp.w/2), fmtNum(g.disp.y+g.disp.h))
				conns := 0
				for _, e := range g.edges {
					if e.kind != edgeGroup {
						continue
					}
					conns++
					if !strings.HasPrefix(e.d, anchor) {
						t.Errorf("group connector %q does not start at the dispatcher", e.d)
					}
				}
				if conns != n {
					t.Errorf("%d group connectors for %d groups", conns, n)
				}
			})
		}
	}
}

func matrixFixture(workers, repos int) (tree, legend) {
	ps := make([]planet, 0, workers)
	for i := range workers {
		r := i % repos
		p := fixtureWorker(i, 3000+i, "repo"+strconv.Itoa(r), "repo-"+strconv.Itoa(r),
			"work item "+strconv.Itoa(i), "working", "standard", "claude", "sonnet")
		p.stale = true
		ps = append(ps, p)
	}
	holds := []queuedHold{{id: "h1", label: "3900", engine: "claude", window: "5h"}}
	var queued []queuedTask
	for r := max(0, workers); r < repos; r++ {
		queued = append(queued, queuedTask{
			id: "q" + strconv.Itoa(r), label: strconv.Itoa(3901 + r),
			repo: "repo" + strconv.Itoa(r), repoLabel: "repo-" + strconv.Itoa(r),
		})
	}
	if len(queued) == 0 {
		r := repos - 1
		queued = append(queued, queuedTask{
			id: "q1", label: "3901",
			repo: "repo" + strconv.Itoa(r), repoLabel: "repo-" + strconv.Itoa(r),
		})
	}
	return buildFixture(ps, holds, queued)
}

func TestOrientationLayoutMatrix(t *testing.T) {
	for _, workers := range []int{1, 4, 12} {
		for _, repos := range []int{1, 2, 3} {
			t.Run(fmt.Sprintf("w%d/r%d", workers, repos), func(t *testing.T) {
				tr, _ := matrixFixture(workers, repos)
				ratios := map[orientation]float64{}
				for _, orient := range []orientation{orientPortrait, orientLandscape} {
					t.Run(orient.String(), func(t *testing.T) {
						g := layoutTreeFor(tr, orient)
						svg := renderTreeSVG(tr, g, headerInfo{crew: "crew 1792528057-3929"}, selection{})
						decodeSVG(t, svg)

						wantW := 760.0
						if orient == orientLandscape {
							wantW = 1120.0
						}
						if g.W != wantW {
							t.Errorf("g.W = %g, want %g", g.W, wantW)
						}
						ws := tr.workers()
						if len(g.cards) != len(ws) {
							t.Fatalf("len(g.cards) = %d, want %d", len(g.cards), len(ws))
						}
						for i, c := range g.cards {
							if c.n != ws[i] {
								t.Errorf("card %d is %s, want %s", i, c.n.p.branch, ws[i].p.branch)
							}
						}
						var rs []rect
						for _, c := range g.cards {
							rs = append(rs, c.r)
						}
						for _, w := range g.waits {
							rs = append(rs, w.r)
						}
						for i, r := range rs {
							if !r.inside(g.W, g.H) {
								t.Errorf("rect %d %+v outside %g x %g", i, r, g.W, g.H)
							}
							for j := i + 1; j < len(rs); j++ {
								if r.overlaps(rs[j]) {
									t.Errorf("rects %d and %d overlap: %+v vs %+v", i, j, r, rs[j])
								}
							}
						}
						for _, grp := range g.groups {
							if !grp.r.inside(g.W, g.H) {
								t.Errorf("group %q %+v outside %g x %g", grp.title, grp.r, g.W, g.H)
							}
						}
						ratios[orient] = g.H / g.W
					})
				}
				if workers > 1 && ratios[orientPortrait] <= ratios[orientLandscape] {
					t.Errorf("portrait ratio %g <= landscape ratio %g", ratios[orientPortrait], ratios[orientLandscape])
				}
			})
		}
	}
}

func TestCardRoutes(t *testing.T) {
	cases := []struct {
		name string
		f    treeFixture
		mode treeMode
	}{
		{"tree", treeFixtures[0], modeTree},
		{"tree-many", manyWorkers(5), modeTree},
		{"repos", treeFixtures[2], modeRepos},
		{"tree-stacked", treeFixtures[1], modeTree},
		{"repos-stacked", treeFixtures[1], modeRepos},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, tr, g := tc.f.renderAs(tc.mode, selection{})
			stacked := map[*node]bool{}
			for _, c := range g.cards {
				for _, k := range c.n.kids {
					stacked[k] = true
				}
			}
			roots, kids := 0, 0
			for i, c := range g.cards {
				if stacked[c.n] {
					kids++
					ok := false
					for _, s := range g.stacks {
						if slices.Equal(c.route, []point{{s.x, s.y1}, {s.x, s.y2}}) {
							ok = true
						}
					}
					if !ok {
						t.Errorf("stacked card %d route %v is no stack connector", i, c.route)
					}
					continue
				}
				roots++
				if tr.mode == modeTree {
					checkTrunkRoute(t, g, i)
					continue
				}
				checkRootRoute(t, g, i)
			}
			if roots == 0 || (tc.f.name == "b" && kids == 0) {
				t.Errorf("%d root and %d stacked cards checked", roots, kids)
			}
		})
	}
}

func checkRootRoute(t *testing.T, g treeGeom, i int) {
	t.Helper()
	c := g.cards[i]
	cx := c.r.x + c.r.w/2
	bus := c.r.y - busRise
	r := c.route
	if len(r) < 4 {
		t.Fatalf("card %d: route %v too short", i, r)
	}
	var row *rowGeom
	for j := range g.rows {
		if g.rows[j].bus == bus && g.rows[j].from == r[0] {
			row = &g.rows[j]
		}
	}
	if row == nil {
		t.Fatalf("card %d: route starts at %v, no row with bus %g starts there", i, r[0], bus)
	}
	trunk := r[0].x
	if last := r[len(r)-1]; last != (point{cx, c.r.y}) {
		t.Errorf("card %d: route ends at %v, want %v", i, last, point{cx, c.r.y})
	}
	for j := 1; j < len(r); j++ {
		if r[j].x != r[j-1].x && r[j].y != r[j-1].y {
			t.Errorf("card %d: segment %v -> %v is not axis-parallel", i, r[j-1], r[j])
		}
	}
	for _, want := range []point{{trunk, bus}, {cx, bus}} {
		if !slices.Contains(r, want) {
			t.Errorf("card %d: route %v misses %v", i, r, want)
		}
	}
}

func checkTrunkRoute(t *testing.T, g treeGeom, i int) {
	t.Helper()
	c := g.cards[i]
	r := c.route
	if len(r) != 3 {
		t.Fatalf("card %d: route %v, want 3 points", i, r)
	}
	if want := (point{g.disp.x + g.disp.w/2, g.disp.y + g.disp.h}); r[0] != want {
		t.Errorf("card %d: route starts at %v, want the dispatcher's bottom centre %v", i, r[0], want)
	}
	last := r[len(r)-1]
	left := c.r.x+c.r.w < r[0].x
	if (left && last.x != c.r.x+c.r.w) || (!left && last.x != c.r.x) || last.y <= c.r.y || last.y >= c.r.y+c.r.h {
		t.Errorf("card %d: route ends at %v, off the card %+v's inner side", i, last, c.r)
	}
	for j := 1; j < len(r); j++ {
		if r[j].x != r[j-1].x && r[j].y != r[j-1].y {
			t.Errorf("card %d: segment %v -> %v is not axis-parallel", i, r[j-1], r[j])
		}
	}
}

func trunkFixtures() []treeFixture {
	fs := []treeFixture{}
	for _, n := range []int{1, 2, 3, 6, 9} {
		fs = append(fs, manyWorkers(n))
	}
	fs = append(fs, treeFixture{"workers-1-waits", func() (tree, legend) {
		p := fixtureWorker(0, 3000, repoMain, labelMain, "work item 0", "working", "standard", "claude", "haiku")
		return buildFixture([]planet{p},
			[]queuedHold{{id: "h1", label: "1890", engine: "claude", window: "5h"}},
			[]queuedTask{{id: "q1", label: "1893", repo: repoMain, repoLabel: labelMain}})
	}}, treeFixture{"waits-only", func() (tree, legend) {
		return buildFixture(nil,
			[]queuedHold{{id: "h1", label: "1890", engine: "claude", window: "5h"}},
			[]queuedTask{{id: "q1", label: "1893", repo: repoMain, repoLabel: labelMain}})
	}}, treeFixtures[1])
	return fs
}

func TestTrunkTwoColumns(t *testing.T) {
	for _, n := range []int{1, 2, 3, 6, 9} {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			_, _, g := manyWorkers(n).renderAs(modeTree, selection{})
			trunkX := g.disp.x + g.disp.w/2
			if len(g.cards) != n {
				t.Fatalf("%d cards, want %d", len(g.cards), n)
			}
			for i, c := range g.cards {
				if i%2 == 0 && c.r.x+c.r.w >= trunkX {
					t.Errorf("card %d %+v is not left of the trunk %g", i, c.r, trunkX)
				}
				if i%2 == 1 && c.r.x <= trunkX {
					t.Errorf("card %d %+v is not right of the trunk %g", i, c.r, trunkX)
				}
				if i%2 == 1 && c.r.y != g.cards[i-1].r.y {
					t.Errorf("card %d y %g differs from its row mate's %g", i, c.r.y, g.cards[i-1].r.y)
				}
				if i >= 2 && i%2 == 0 && c.r.y <= g.cards[i-1].r.y {
					t.Errorf("card %d starts no lower than the row above", i)
				}
			}
			if n%2 == 1 && g.cards[n-1].r.x+g.cards[n-1].r.w >= trunkX {
				t.Errorf("odd last card %+v is not on the left", g.cards[n-1].r)
			}
			for i, c := range g.cards {
				if c.route[0].x != trunkX {
					t.Errorf("card %d route leaves the trunk at x %g, want %g", i, c.route[0].x, trunkX)
				}
			}
		})
	}
}

type seg struct{ x1, y1, x2, y2 float64 }

// pathSegs reads an M/H/V path into axis-parallel segments.
func pathSegs(t *testing.T, d string) []seg {
	t.Helper()
	var out []seg
	var cur point
	f := strings.Fields(strings.NewReplacer("M", " M", "H", " H", "V", " V").Replace(d))
	for _, tok := range f {
		v, err := strconv.ParseFloat(strings.NewReplacer("M", "", "H", "", "V", "", ",", " ").Replace(tok[1:]), 64)
		switch tok[0] {
		case 'M':
			xy := strings.Split(tok[1:], ",")
			if len(xy) != 2 {
				t.Fatalf("bad M in %q", d)
			}
			x, _ := strconv.ParseFloat(xy[0], 64)
			y, _ := strconv.ParseFloat(xy[1], 64)
			cur = point{x, y}
		case 'H':
			if err != nil {
				t.Fatalf("bad H in %q", d)
			}
			out = append(out, seg{cur.x, cur.y, v, cur.y})
			cur.x = v
		case 'V':
			if err != nil {
				t.Fatalf("bad V in %q", d)
			}
			out = append(out, seg{cur.x, cur.y, cur.x, v})
			cur.y = v
		default:
			t.Fatalf("unsupported %q in %q", tok, d)
		}
	}
	return out
}

func (s seg) crosses(r rect) bool {
	x1, x2 := min(s.x1, s.x2), max(s.x1, s.x2)
	y1, y2 := min(s.y1, s.y2), max(s.y1, s.y2)
	return x1 < r.x+r.w && x2 > r.x && y1 < r.y+r.h && y2 > r.y
}

func TestNoConnectorCrossesACard(t *testing.T) {
	for _, f := range trunkFixtures() {
		t.Run(f.name, func(t *testing.T) {
			_, _, g := f.renderAs(modeTree, selection{})
			var rs []rect
			for _, c := range g.cards {
				rs = append(rs, c.r)
			}
			for _, w := range g.waits {
				rs = append(rs, w.r)
			}
			var segs []seg
			for _, e := range g.edges {
				if e.kind == edgeSpine {
					continue
				}
				segs = append(segs, pathSegs(t, e.d)...)
			}
			for _, s := range g.stacks {
				segs = append(segs, seg{s.x, s.y1, s.x, s.y2})
			}
			if len(segs) == 0 {
				t.Fatal("no connectors")
			}
			for _, s := range segs {
				for _, r := range rs {
					if s.crosses(r) {
						t.Errorf("segment %+v crosses card %+v", s, r)
					}
				}
			}
		})
	}
}

func TestTreeRoutesFromDispatcherBottom(t *testing.T) {
	for _, f := range trunkFixtures() {
		t.Run(f.name, func(t *testing.T) {
			_, _, g := f.renderAs(modeTree, selection{})
			stacked := map[*node]bool{}
			for _, c := range g.cards {
				for _, k := range c.n.kids {
					stacked[k] = true
				}
			}
			for i, c := range g.cards {
				if !stacked[c.n] {
					checkTrunkRoute(t, g, i)
				}
			}
		})
	}
}
