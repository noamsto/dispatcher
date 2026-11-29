package rosterrender

import (
	"fmt"
	"regexp"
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
	if g.H != hdrH || strings.Contains(svg, "dispatcher") {
		t.Errorf("height %g, dispatcher drawn: %v", g.H, strings.Contains(svg, "dispatcher"))
	}
	decodeSVG(t, svg)
}

var rowConnRe = regexp.MustCompile(`^M([\d.]+),([\d.]+) (?:H([\d.]+) )?V([\d.]+) H([\d.]+)$`)

func TestEveryRowHasAConnector(t *testing.T) {
	for _, f := range []treeFixture{treeFixtures[1], treeFixtures[2], manyRepos(6, 2)} {
		t.Run(f.name, func(t *testing.T) {
			svg, tr, g := f.render(selection{})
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
			if tr.mode == modeTree {
				want := point{g.disp.x, g.disp.y + g.disp.h/2}
				for i, row := range g.rows {
					if row.from != want {
						t.Errorf("row %d starts at %v, not the dispatcher's anchor %v", i, row.from, want)
					}
				}
			}
		})
	}
}

func TestReposWrapAtFiveOrMoreRepos(t *testing.T) {
	for _, n := range []int{5, 6, 9} {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			svg, tr, g := manyRepos(n, 2).render(selection{})
			if tr.mode != modeRepos || len(g.groups) != n {
				t.Fatalf("mode %v, %d groups", tr.mode, len(g.groups))
			}
			if got := decodeSVG(t, svg).attr("viewBox"); !strings.HasPrefix(got, "0 0 1600 ") {
				t.Errorf("viewBox = %q", got)
			}
			bands := map[float64]bool{}
			for _, grp := range g.groups {
				bands[grp.r.y] = true
				if grp.r.x < 0 || grp.r.x+grp.r.w > canvasW {
					t.Errorf("group %q spans %g..%g", grp.title, grp.r.x, grp.r.x+grp.r.w)
				}
			}
			if n >= 6 && len(bands) < 2 {
				t.Errorf("%d groups in %d band", n, len(bands))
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
