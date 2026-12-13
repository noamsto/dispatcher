package rosterrender

import (
	"bytes"
	"errors"
	"fmt"
	"image/png"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/drift"
)

var modeNames = map[treeMode]string{modeTree: "tree", modeRepos: "repos"}

func TestTreeGolden(t *testing.T) {
	for _, f := range treeFixtures {
		for _, m := range []treeMode{modeTree, modeRepos} {
			name := modeNames[m] + "-" + f.name
			t.Run(name, func(t *testing.T) {
				got, _, _ := f.renderAs(m, selection{})
				path := filepath.Join("testdata", name+".svg")
				if *update {
					if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				want, err := os.ReadFile(path)
				if err != nil {
					t.Fatalf("%v (run with -update)", err)
				}
				if got != string(want) {
					t.Errorf("%s differs from the golden (run with -update to accept)", path)
				}
			})
		}
	}
}

func TestTreeSVGWellFormedWithEveryCard(t *testing.T) {
	renders := allTreeRenders()
	renders["b-landscape"] = func() (string, tree, treeGeom) {
		tr, _ := treeFixtures[1].build()
		g := layoutTreeFor(tr, orientLandscape)
		return renderTreeSVG(tr, g, headerInfo{crew: "crew 1792528057-3929"}, selection{}), tr, g
	}
	for name, render := range renders {
		svg, _, g := render()
		root := decodeSVG(t, svg)
		if want := "0 0 " + fmtNum(g.W) + " " + fmtNum(g.H); root.attr("viewBox") != want {
			t.Errorf("%s: viewBox = %q, want %q", name, root.attr("viewBox"), want)
		}
		groups := cardGroups(root)
		for i := range g.cards {
			if _, ok := groups["card-"+strconv.Itoa(i)]; !ok {
				t.Errorf("%s: card %d not drawn", name, i)
			}
		}
		if len(groups) != len(g.cards) {
			t.Errorf("%s: %d card groups for %d cards", name, len(groups), len(g.cards))
		}
	}
}

// animates counts the animate elements of svg by attribute.
func animates(t *testing.T, svg string) map[string]int {
	t.Helper()
	out := map[string]int{}
	decodeSVG(t, svg).walk(func(n xnode) {
		if n.XMLName.Local == "animate" {
			out[n.attr("attributeName")]++
		}
	})
	return out
}

// checkAnimationKinds fails on a banned construct and on an animate of an
// attribute outside the whitelist.
func checkAnimationKinds(t *testing.T, svg string) {
	t.Helper()
	for _, banned := range []string{"aeye-", "<filter", "foreignObject", "<script", "<style", "<animateTransform", "<set "} {
		if strings.Contains(svg, banned) {
			t.Errorf("svg contains %q", banned)
		}
	}
	decodeSVG(t, svg).walk(func(n xnode) {
		if n.XMLName.Local == "animate" && !slices.Contains([]string{"opacity", "stroke-dashoffset", "stroke-opacity", "stroke-width", "stroke", "fill", "transform", "r", "x", "cx", "cy"}, n.attr("attributeName")) {
			t.Errorf("animate of %q", n.attr("attributeName"))
		}
	})
}

func TestAnimationKinds(t *testing.T) {
	w := func(branch, state string, age float64) planet { return crewWorker(branch, branch, state, agoMs(age)) }
	var ps []planet
	for i := range 3 {
		ps = append(ps, w("feat/"+strconv.Itoa(10+i)+"-work", "working", 500+float64(i)))
	}
	for i := range 2 {
		ps = append(ps, w("feat/"+strconv.Itoa(20+i)+"-block", "blocked", 500+float64(i)))
	}
	for i := range 2 {
		ps = append(ps, w("feat/"+strconv.Itoa(30+i)+"-pr", "pr_open", 10+float64(i)))
	}
	stale := w("feat/40-stale", "working", 5)
	stale.stale = true
	staleBlocked := w("feat/41-stale", "blocked", 5)
	staleBlocked.stale = true
	ps = append(ps, stale, staleBlocked, w("feat/42-done", "done", 5), w("feat/43-failed", "failed", 5))

	tr, lg := buildFixture(ps, nil, nil)
	svg, _, _ := drawTree(tr, lg, selection{})
	got := animates(t, svg)
	want := map[string]int{"stroke-dashoffset": 3 * 2, "stroke-opacity": 2, "opacity": 2}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("animations = %v, want %v", got, want)
	}

	checkAnimationKinds(t, svg)
	shotTree, shotLegend := allShotsTree()
	shotSVG, _, _ := drawTree(shotTree, shotLegend, selection{})
	if !strings.Contains(shotSVG, `begin="-`) {
		t.Fatal("the one-shot roster draws no one-shot")
	}
	checkAnimationKinds(t, shotSVG)

	recent := w("feat/50-recent", "working", 5)
	tr, lg = buildFixture([]planet{recent}, nil, nil)
	svg, _, _ = drawTree(tr, lg, selection{})
	if got := animates(t, svg); got["stroke-dashoffset"] != 2 || got["opacity"] != 1 || len(got) != 2 {
		t.Errorf("a recent working worker animates %v, want a comet, a sweep and one glow", got)
	}
}

func TestFirstFrameIsComplete(t *testing.T) {
	svg, _, _ := treeFixtures[1].render(selection{})
	root := decodeSVG(t, svg)
	var flows, rings int
	root.walk(func(n xnode) {
		switch id := n.attr("id"); {
		case strings.HasPrefix(id, "comet-"):
			flows++
			if n.attr("stroke-dashoffset") == "" || len(n.paths()) != cometLayerCount {
				t.Errorf("%s has no static offset or layers", id)
			}
		case n.XMLName.Local == "rect" && id != "ripple" && id != "loop-keeper" && len(n.Nodes) == 1 && n.Nodes[0].attr("attributeName") == "opacity":
			rings++
			if o, err := strconv.ParseFloat(n.attr("opacity"), 64); err != nil || o <= 0 {
				t.Errorf("glow ring opacity %q", n.attr("opacity"))
			}
		}
	})
	if flows == 0 || rings == 0 {
		t.Errorf("fixture b draws %d flows and %d glow rings", flows, rings)
	}

	tr, lg := allShotsTree()
	shotSVG, _, _ := drawTree(tr, lg, selection{})
	var effects int
	decodeSVG(t, shotSVG).walk(func(n xnode) {
		id := n.attr("id")
		if id != "ripple" && !strings.HasPrefix(id, "msg-") {
			return
		}
		effects++
		if n.attr("opacity") != "0" && n.attr("stroke-opacity") != "0" {
			t.Errorf("%s is visible at rest", id)
		}
	})
	if effects == 0 {
		t.Error("the one-shot roster draws no message comet or ripple")
	}
}

func TestAnimationCapsNewestFirst(t *testing.T) {
	var ps []planet
	for i := range 11 {
		ps = append(ps, crewWorker("feat/"+strconv.Itoa(100+i)+"-w", "w", "working", agoMs(1000+float64(i)*10)))
	}
	tr, lg := buildFixture(ps, nil, nil)
	svg, _, g := drawTree(tr, lg, selection{})
	if n := animates(t, svg)["stroke-dashoffset"]; n != 2*maxAnimated {
		t.Fatalf("%d dashoffset animates, want %d (comet and sweep per flow)", n, 2*maxAnimated)
	}
	var flowing []string
	decodeSVG(t, svg).walk(func(n xnode) {
		if id, ok := strings.CutPrefix(n.attr("id"), "comet-"); ok {
			i, _ := strconv.Atoi(id)
			flowing = append(flowing, g.cards[i].n.p.branch)
		}
	})
	slices.Sort(flowing)
	var want []string
	for i := range maxAnimated {
		want = append(want, "feat/"+strconv.Itoa(100+i)+"-w")
	}
	if !slices.Equal(flowing, want) {
		t.Errorf("flowing = %v, want the newest %v", flowing, want)
	}

	var pulsing, glowing []planet
	for i := range 12 {
		b := crewWorker("feat/"+strconv.Itoa(200+i)+"-b", "b", "blocked", agoMs(1000))
		g := crewWorker("feat/"+strconv.Itoa(300+i)+"-g", "g", "pr_open", agoMs(5))
		pulsing, glowing = append(pulsing, b), append(glowing, g)
	}
	tr, lg = buildFixture(append(pulsing, glowing...), nil, nil)
	svg, _, _ = drawTree(tr, lg, selection{})
	got := animates(t, svg)
	if got["stroke-opacity"] != maxAnimated || got["opacity"] != maxAnimated {
		t.Errorf("animations = %v, want %d pulses and %d glows", got, maxAnimated, maxAnimated)
	}
}

func TestSVGCarriesEverySignal(t *testing.T) {
	svg, _, _ := treeFixtures[1].render(selection{branch: "feat/1862-w2"})
	for _, want := range []string{
		`stroke="` + colSun + `" stroke-width="` + fmtNum(selectPen) + `"`, // selection ring
		`fill="` + colWorking + `"/>`,                                      // ci pass badge
		`stroke-dasharray="2 2"`,                                           // ci none badge
		">round 2</text>",
		">@strata</text>",
		">reviewer</text>",
		">stacked on #1901</text>",
		">on #1901 · editing merge.go</text>",
		">after #1881</text>",
		">claude · 5h</text>",
		">held</text>", ">queued</text>", ">queued and held</text>",
		">claude 7d</text>", ">88%</text>", ">pi 5h</text>", ">21%</text>",
		">crew 1792528057-3929</text>",
		">4 working</text>",
		`opacity="0.55"`, // stale and done dimmed
		`font-family="'Source Sans 3'"`,
		">dispatcher</text>", ">10 workers · 3 waiting</text>",
	} {
		if !strings.Contains(svg, want) {
			t.Errorf("fixture b lacks %s", want)
		}
	}
	waiting, _, _ := treeFixtures[0].render(selection{})
	if !strings.Contains(waiting, `stroke="`+colWaiting+`" stroke-width="`+fmtNum(waitPen)+`"`) {
		t.Error("a worker blocked on a human has no waiting ring")
	}
}

func TestHeaderSaysWhatIsNotDrawn(t *testing.T) {
	tr, _ := buildTree([]planet{worker("a", "working")}, nil, nil, newSlotState(), legend{done: 3, working: 1}, fixtureNow)
	tr.more, tr.hidden = 2, 1
	svg, _, _ := drawTree(tr, legend{}, selection{})
	if !strings.Contains(svg, ">crew 1792528057-3929 · +3 done earlier · +2 more queued · +1 not shown</text>") {
		t.Errorf("header note missing:\n%s", svg[:900])
	}
}

func TestSelection(t *testing.T) {
	ring := `stroke="` + colSun + `" stroke-width="` + fmtNum(selectPen) + `"`
	f := treeFixtures[2]
	for _, tc := range []struct {
		sel  selection
		want int
	}{
		{selection{}, 0},
		{selection{branch: "feat/1800-w0"}, 1},
		{selection{branch: "feat/1800-w0", repo: labelMain}, 1},
		{selection{branch: "feat/1800-w0", repo: labelTmux}, 0},
	} {
		svg, _, _ := f.render(tc.sel)
		if got := strings.Count(svg, ring); got != tc.want {
			t.Errorf("select %+v: %d rings, want %d", tc.sel, got, tc.want)
		}
	}
}

// hostileTree is every free-text field at its longest, full of markup.
func hostileTree(n int, repos bool) treeFixture {
	long := strings.Repeat(`<b>&"'W</b> `, 20)
	w24 := strings.Repeat("W", 24)
	return treeFixture{"hostile", func() (tree, legend) {
		var ps []planet
		for i := range n {
			p := crewWorker("feat/"+strconv.Itoa(300+i)+"-h", w24, []string{"working", "blocked", "pr_open", "needs_human_review"}[i%4], agoMs(1000+float64(i)))
			p.title, p.detail = long, long
			p.issue, p.host = w24, w24
			p.tier, p.engine, p.model = "WWWWWWWWWWWW", w24, w24
			p.ci, p.rounds = "fail", 12
			p.moons = []moon{{role: "WWWWWWWWWWWW", working: true}, {role: "reviewer"}, {role: "plan-critic"}, {role: "WWWWWWWWWWWW"}, {role: "a"}, {role: "b"}, {role: "c"}}
			if repos && i%2 == 1 {
				p.repo, p.repoLabel = "other", "other"
			}
			ps = append(ps, p)
		}
		return buildFixture(ps,
			[]queuedHold{{id: w24, label: w24, engine: w24, window: w24}},
			[]queuedTask{{id: w24, label: w24, repo: "r", after: []string{"300", "301"}}})
	}}
}

func TestEscapesHostileText(t *testing.T) {
	svg, _, _ := hostileTree(3, false).render(selection{})
	decodeSVG(t, svg)
	if strings.Contains(svg, "<b>") || strings.Contains(svg, `"'W`) {
		t.Error("free text reached the svg unescaped")
	}
	if !strings.Contains(svg, "&lt;b&gt;&amp;&quot;&apos;W") {
		t.Error("escaped free text missing")
	}
	if strings.Contains(svg, `id="card-<`) || strings.Contains(svg, "WWWWWWWWWWWW\"") {
		t.Error("bus text reached an id or attribute")
	}
}

// TestTextStaysInsideItsCard checks every text of a card against the card's box
// with the same conservative width estimate the emitter cuts by.
func TestTextStaysInsideItsCard(t *testing.T) {
	const slack = 0.5
	for _, n := range []int{1, 6, 13} {
		for _, repos := range []bool{false, true} {
			for _, mode := range []treeMode{modeTree, modeRepos} {
				for _, orient := range []orientation{orientPortrait, orientLandscape} {
					t.Run(fmt.Sprintf("%d/%v/%d/%s", n, repos, mode, orient), func(t *testing.T) {
						tr, _ := hostileTree(n, repos).build()
						tr.mode = mode
						g := layoutTreeFor(tr, orient)
						svg := renderTreeSVG(tr, g, headerInfo{crew: "crew 1792528057-3929"}, selection{})
						root := decodeSVG(t, svg)
						var boxes int
						root.walk(func(g xnode) {
							id := g.attr("id")
							if g.XMLName.Local != "g" || !strings.HasPrefix(id, "card-") && !strings.HasPrefix(id, "wait-") {
								return
							}
							boxes++
							box := g.Nodes[0]
							bx, by, bw, bh := box.num(t, "x"), box.num(t, "y"), box.num(t, "width"), box.num(t, "height")
							g.walk(func(e xnode) {
								if e.XMLName.Local != "text" {
									return
								}
								x, y, w := e.num(t, "x"), e.num(t, "y"), textWidthAt(e.Text, e.num(t, "font-size"))
								lo, hi := x, x+w
								switch e.attr("text-anchor") {
								case "end":
									lo, hi = x-w, x
								case "middle":
									lo, hi = x-w/2, x+w/2
								}
								if lo < bx-slack || hi > bx+bw+slack || y < by || y > by+bh {
									t.Errorf("%s: %q spans x %.1f..%.1f at y %.1f, card %.1f..%.1f x %.1f..%.1f", id, e.Text, lo, hi, y, bx, bx+bw, by, by+bh)
								}
							})
						})
						if boxes == 0 {
							t.Error("no cards drawn")
						}
					})
				}
			}
		}
	}
}

func TestIdentityAndTierLinesWhole(t *testing.T) {
	var ps []planet
	for i := range 6 {
		p := crewWorker("feat/"+strconv.Itoa(400+i)+"-w", "ember", "working", agoMs(1000))
		p.issue, p.model = "1234", "claude-sonnet-5-5"
		ps = append(ps, p)
	}
	for _, mode := range []treeMode{modeTree, modeRepos} {
		tr, lg := buildFixture(ps, nil, nil)
		tr.mode = mode
		svg, _, _ := drawTree(tr, lg, selection{})
		var texts []string
		decodeSVG(t, svg).walk(func(n xnode) {
			if n.XMLName.Local == "text" {
				texts = append(texts, n.Text)
			}
		})
		for _, p := range ps {
			for _, want := range []string{cardHead(p), p.tier, p.engine, p.model} {
				if !slices.Contains(texts, want) {
					t.Errorf("mode %d: %q is not drawn whole", mode, want)
				}
			}
		}
	}
}

func TestRendersThroughResvg(t *testing.T) {
	resvg, err := exec.LookPath("resvg")
	if err != nil {
		drift.Missing(t, "resvg", err)
	}
	fonts := os.Getenv("AEYE_D2_FONT_DIR")
	if fonts == "" {
		drift.Missing(t, "AEYE_D2_FONT_DIR", errors.New("not set"))
	}
	renders := allTreeRenders()
	renders["b-landscape"] = func() (string, tree, treeGeom) {
		tr, _ := treeFixtures[1].build()
		g := layoutTreeFor(tr, orientLandscape)
		return renderTreeSVG(tr, g, headerInfo{crew: "crew 1792528057-3929"}, selection{}), tr, g
	}
	for name, render := range renders {
		t.Run(strings.ReplaceAll(name, "/", "-"), func(t *testing.T) {
			svg, _, _ := render()
			dir := t.TempDir()
			in, out := filepath.Join(dir, "tree.svg"), filepath.Join(dir, "tree.png")
			if err := os.WriteFile(in, []byte(svg), 0o644); err != nil {
				t.Fatal(err)
			}
			// The carousel's resvg: one font directory, no system fonts, no generic families.
			cmd := exec.Command(resvg, "--skip-system-fonts", "--use-fonts-dir", fonts, "--font-family", diagramFont,
				"--serif-family", diagramFont, "--sans-serif-family", diagramFont, in, out)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			if err := cmd.Run(); err != nil {
				t.Fatalf("resvg: %v\n%s", err, stderr.String())
			}
			if s := strings.TrimSpace(stderr.String()); s != "" {
				t.Errorf("resvg warned:\n%s", s)
			}
			data, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			img, err := png.Decode(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			if b := img.Bounds(); b.Dx() == 0 || b.Dy() == 0 {
				t.Errorf("png is %v", b)
			}
		})
	}
}

func TestQueuedTasksNameTheirRepoInReposMode(t *testing.T) {
	f := treeFixtures[1]
	svg, tr, _ := f.renderAs(modeRepos, selection{})
	found := false
	for _, w := range tr.waiting {
		if w.kind != kindTask || w.repoLabel == "" {
			continue
		}
		found = true
		if !strings.Contains(svg, escText(w.repoLabel+" · ")) {
			t.Errorf("queued task %s does not name its repo %q", w.id, w.repoLabel)
		}
	}
	if !found {
		t.Fatal("fixture has no queued task with a repo label")
	}
	treeSVG, _, _ := f.renderAs(modeTree, selection{})
	if strings.Contains(treeSVG, escText(tr.waiting[len(tr.waiting)-1].repoLabel+" · waiting")) {
		t.Error("tree mode prefixes the repo on a single-repo crew")
	}
}

func TestBlockedCardBreathes(t *testing.T) {
	tr, lg := buildFixture([]planet{crewWorker("feat/1-b", "b", "blocked", agoMs(1000))}, nil, nil)
	svg, _, _ := drawTree(tr, lg, selection{})
	_, card := cardWith(t, svg, "#1")
	var breath xnode
	card.walk(func(n xnode) {
		if n.XMLName.Local == "animate" && n.attr("attributeName") == "stroke-opacity" {
			breath = n
		}
	})
	if breath.attr("dur") != "1.8s" || breath.attr("repeatCount") != "indefinite" {
		t.Errorf("blocked breath = dur %q repeat %q, want 1.8s indefinite", breath.attr("dur"), breath.attr("repeatCount"))
	}
	if card.animates("stroke-width") != 0 {
		t.Error("a blocked card still pulses its stroke width")
	}
}

func TestHeldEdgeCrawlsAndQueuedDoesNot(t *testing.T) {
	ps := []planet{worker("feat/1-a", "working")}
	hold := []queuedHold{{id: "h0", label: "100", engine: "claude", window: "7d"}}
	queued := []queuedTask{{id: "q0", label: "200", repo: "r", after: []string{"1"}}}
	for _, tc := range []struct {
		name  string
		holds []queuedHold
		tasks []queuedTask
		want  int
	}{
		{"held", hold, nil, 1},
		{"queued", nil, queued, 0},
	} {
		tr, lg := buildFixture(ps, tc.holds, tc.tasks)
		svg, _, _ := drawTree(tr, lg, selection{})
		got, dashed := 0, 0
		decodeSVG(t, svg).walk(func(n xnode) {
			if n.XMLName.Local == "path" && n.attr("stroke-dasharray") == "5 4" {
				dashed++
				got += n.animates("stroke-dashoffset")
				n.walk(func(c xnode) {
					if c.XMLName.Local == "animate" && c.attr("dur") != "1.8s" {
						t.Errorf("%s: held crawl dur %q, want 1.8s", tc.name, c.attr("dur"))
					}
				})
			}
		})
		if dashed == 0 {
			t.Errorf("%s: no dashed edge drawn", tc.name)
		}
		if got != tc.want {
			t.Errorf("%s: %d crawling edges, want %d", tc.name, got, tc.want)
		}
	}
}

func TestHeldCrawlStaysLiveWithFlow(t *testing.T) {
	ps := []planet{worker("feat/1-a", "working")}
	hold := []queuedHold{{id: "h0", label: "100", engine: "claude", window: "7d"}}
	tr, lg := buildFixture(ps, hold, nil)
	svg, _, _ := drawTree(tr, lg, selection{})
	if !strings.Contains(svg, `id="comet-`) {
		t.Error("the working card draws no comet")
	}
	if got := smilPeriodMS(svg); got != 1800 {
		t.Errorf("smilPeriodMS = %d, want 1800", got)
	}
}

func TestFreshStateDrawsNoFlash(t *testing.T) {
	for _, state := range []string{"pr_open", "failed"} {
		tr, lg := buildFixture([]planet{crewWorker("feat/1-a", "a", state, agoMs(10))}, nil, nil)
		svg, _, _ := drawTree(tr, lg, selection{})
		_, card := cardWith(t, svg, "#1")
		card.walk(func(n xnode) {
			if n.XMLName.Local == "animate" && n.attr("attributeName") == "stroke-width" {
				t.Errorf("%s: a 10 s-old card draws a stroke-width animate", state)
			}
		})
	}
}

func TestEffectiveTitleSizeAt1100px(t *testing.T) {
	for _, workers := range []int{1, 4, 12} {
		for _, repos := range []int{1, 2, 3} {
			for _, orient := range []orientation{orientPortrait, orientLandscape} {
				t.Run(fmt.Sprintf("w%d/r%d/%s", workers, repos, orient), func(t *testing.T) {
					tr, _ := matrixFixture(workers, repos)
					g := layoutTreeFor(tr, orient)
					svg := renderTreeSVG(tr, g, headerInfo{crew: "crew 1792528057-3929"}, selection{})
					scale := 1100.0 / g.W
					if orient == orientPortrait {
						scale = min(1100.0/g.W, 1200.0/g.H)
					}
					root := decodeSVG(t, svg)
					checked := 0
					for _, cg := range cardGroups(root) {
						cg.walk(func(n xnode) {
							if n.XMLName.Local == "text" && strings.HasPrefix(n.Text, "work item ") {
								checked++
								eff := n.num(t, "font-size") * scale
								if eff < 14.0 {
									t.Errorf("effective title size %.2fpx (< 14.0px) for g=%gx%g scale=%.3f", eff, g.W, g.H, scale)
								}
							}
						})
					}
					if checked != workers {
						t.Errorf("checked %d card titles, want %d", checked, workers)
					}
				})
			}
		}
	}
}

func TestCometRunsTheWholeRoute(t *testing.T) {
	ps := []planet{
		crewWorker("feat/1-a", "a", "working", agoMs(500)),
		crewWorker("feat/2-b", "b", "blocked", agoMs(500)),
		crewWorker("feat/3-c", "c", "pr_open", agoMs(500)),
	}
	tr, lg := buildFixture(ps, nil, nil)
	svg, _, g := drawTree(tr, lg, selection{})
	if strings.Contains(svg, `id="flow-`) {
		t.Error("the flow overlay is still drawn")
	}
	root := decodeSVG(t, svg)
	byID := map[string]xnode{}
	root.walk(func(n xnode) {
		if id := n.attr("id"); id != "" {
			byID[id] = n
		}
	})
	var flows int
	for i, c := range g.cards {
		i := strconv.Itoa(i)
		tint, hasTint := byID["route-"+i]
		comet, hasComet := byID["comet-"+i]
		sweep, hasSweep := byID["sweep-"+i]
		if !c.n.flow {
			if hasTint || hasComet || hasSweep {
				t.Errorf("card %s is not flowing but draws a route, comet or sweep", i)
			}
			continue
		}
		flows++
		if !hasTint || !hasComet || !hasSweep {
			t.Fatalf("card %s: tint %v, comet %v, sweep %v", i, hasTint, hasComet, hasSweep)
		}
		r, tl, period, lens := cometLayers(c.route)
		if tint.attr("d") != routeD(c.route) || tint.attr("stroke") != colWorking || tint.attr("stroke-opacity") != "0.2" || tint.attr("stroke-width") != "3.5" {
			t.Errorf("route-%s: %v", i, tint)
		}
		if comet.attr("stroke-dashoffset") != fmtNum(tl-1) {
			t.Errorf("comet-%s rests at %q, want %s", i, comet.attr("stroke-dashoffset"), fmtNum(tl-1))
		}
		an := animateOf(comet, "stroke-dashoffset")
		if an.attr("values") != fmtNum(tl-1)+";"+fmtNum(tl-r) || an.attr("repeatCount") != "indefinite" || an.attr("dur") != cometDur {
			t.Errorf("comet-%s animate: %v", i, an)
		}
		if n := comet.animates("stroke-dashoffset"); n != 1 {
			t.Errorf("comet-%s has %d dashoffset animates, want 1", i, n)
		}
		layers := comet.paths()
		if len(layers) != cometLayerCount {
			t.Fatalf("comet-%s has %d layers", i, len(layers))
		}
		for k, l := range layers {
			want := "0 " + fmtNum(tl-lens[k]) + " " + fmtNum(lens[k]) + " " + fmtNum(period-tl)
			if l.attr("d") != routeD(c.route) || l.attr("stroke-dasharray") != want || l.attr("id") != "" || l.attr("stroke-dashoffset") != "" {
				t.Errorf("comet-%s layer %d: %v (want dasharray %q)", i, k, l, want)
			}
		}
		// A layer's dash spans [a-off, a+l-off] along the path for the dasharray
		// "0 a l b" and the group's dashoffset off, so its head is a+l-off.
		first, last, ok := strings.Cut(an.attr("values"), ";")
		if !ok {
			t.Fatalf("comet-%s animate values %q", i, an.attr("values"))
		}
		restOff, err := strconv.ParseFloat(comet.attr("stroke-dashoffset"), 64)
		if err != nil || restOff != tl-1 {
			t.Errorf("comet-%s base dashoffset %q", i, comet.attr("stroke-dashoffset"))
		}
		for k, l := range layers {
			f := strings.Fields(l.attr("stroke-dasharray"))
			if len(f) != 4 {
				t.Fatalf("comet-%s layer %d dasharray %q", i, k, l.attr("stroke-dasharray"))
			}
			var nums [4]float64
			for j, v := range f {
				if nums[j], err = strconv.ParseFloat(v, 64); err != nil {
					t.Fatal(err)
				}
			}
			a, dl, b := nums[1], nums[2], nums[3]
			if dl < 1 {
				t.Errorf("comet-%s layer %d draws %g px, want >= 1", i, k, dl)
			}
			p := a + dl + b
			for _, c := range []struct {
				off  string
				want float64
			}{{first, 1}, {last, r}} {
				off, _ := strconv.ParseFloat(c.off, 64)
				if head := math.Mod(a+dl-off+2*p, p); math.Abs(head-c.want) > 1e-3 {
					t.Errorf("comet-%s layer %d head at offset %s is %g, want %g", i, k, c.off, head, c.want)
				}
			}
		}
		sw := sweep
		if sw.num(t, "x") != c.r.x || sw.num(t, "y") != c.r.y || sw.num(t, "width") != c.r.w || sw.num(t, "height") != c.r.h {
			t.Errorf("sweep-%s is not the card rect: %v", i, sw)
		}
	}
	if flows == 0 {
		t.Fatal("no flowing card")
	}
}

// TestCometTailFadesSmoothly pins the comet's look: ten tail layers whose
// stacked alpha rises in small steps toward the head, a soft halo, and a short
// pale core that is the last, topmost layer.
func TestCometTailFadesSmoothly(t *testing.T) {
	const head = 9.0
	for _, length := range []float64{4, 30, 56, 100, 320, 700} {
		route := []point{{0, 0}, {0, length}}
		_, tail, _, lens := cometLayers(route)
		var sb strings.Builder
		sb.WriteString(`<svg xmlns="http://www.w3.org/2000/svg">`)
		writeCometLayers(&sb, `id="c" stroke="`+colWorking+`" stroke-dashoffset="0"`, colWorking, route, head)
		sb.WriteString("</svg>")
		layers := decodeSVG(t, sb.String()).Nodes[0].paths()
		if len(layers) != cometLayerCount {
			t.Fatalf("route %g: %d layers, want %d", length, len(layers), cometLayerCount)
		}
		for k, l := range lens {
			if l < 1 || l > tail {
				t.Errorf("route %g: layer %d is %g long, want 1 to %g", length, k, l, tail)
			}
		}
		if tail < 28 {
			continue
		}
		num := func(k int, name string) float64 {
			t.Helper()
			v, err := strconv.ParseFloat(layers[k].attr(name), 64)
			if err != nil {
				t.Fatalf("route %g layer %d %s: %v", length, k, name, err)
			}
			return v
		}
		const tails, haloA, haloB, core = cometTailLayers, cometTailLayers, cometTailLayers + 1, cometLayerCount - 1
		if layers[0].attr("stroke-dasharray") != "0 0 "+fmtNum(tail)+" "+fmtNum(length+1) {
			t.Errorf("route %g: layer 0 dasharray %q is not the full tail", length, layers[0].attr("stroke-dasharray"))
		}
		prev, alpha := 0.0, 0.0
		for k := range tails {
			if k > 0 && lens[k] >= lens[k-1] {
				t.Errorf("route %g: layer %d (%g px) is not shorter than layer %d (%g px)", length, k, lens[k], k-1, lens[k-1])
			}
			alpha = 1 - (1-alpha)*(1-num(k, "stroke-opacity"))
			if alpha < prev || alpha-prev > 0.12 {
				t.Errorf("route %g: layer %d cumulative alpha %.3f after %.3f, want a rise of at most 0.12", length, k, alpha, prev)
			}
			prev = alpha
		}
		if alpha < 0.8 || alpha > 0.9 {
			t.Errorf("route %g: tail alpha at the head %.3f, want about 0.85", length, alpha)
		}
		widest := 0.0
		for k := range tails {
			widest = max(widest, num(k, "stroke-width"))
		}
		if num(haloA, "stroke-width") != head+3 || num(haloB, "stroke-width") != head+8 || num(haloB, "stroke-width") <= num(haloA, "stroke-width") || num(haloA, "stroke-width") <= widest {
			t.Errorf("route %g: halo widths %g and %g, want %g and %g, the widest", length, num(haloA, "stroke-width"), num(haloB, "stroke-width"), head+3, head+8)
		}
		if lens[haloA] != min(tail, 34) || lens[haloB] != 22 || lens[core] != 14 || lens[haloA] > tail || lens[haloB] >= lens[haloA] || lens[core] >= lens[haloB] {
			t.Errorf("route %g: halos %g and %g px and core %g px, want min(tail, 34), 22 and 14", length, lens[haloA], lens[haloB], lens[core])
		}
		if num(core, "stroke-width") != head || num(core, "stroke-width") < widest {
			t.Errorf("route %g: core width %g, want %g and >= every tail width %g", length, num(core, "stroke-width"), head, widest)
		}
		if num(haloA, "stroke-opacity") != 0.2 || num(haloB, "stroke-opacity") != 0.14 || num(core, "stroke-opacity") != 1 {
			t.Errorf("route %g: halo opacities %g and %g, core %g, want 0.2, 0.14 and 1", length, num(haloA, "stroke-opacity"), num(haloB, "stroke-opacity"), num(core, "stroke-opacity"))
		}
		if c := layers[core].attr("stroke"); c != mixWhite(colWorking, 0.8) || c == colWorking {
			t.Errorf("route %g: core stroke %q, want the route colour mixed toward white", length, c)
		}
		for k := range core {
			if layers[k].attr("stroke") != "" {
				t.Errorf("route %g: layer %d overrides stroke %q", length, k, layers[k].attr("stroke"))
			}
		}
	}
}

func TestMixWhite(t *testing.T) {
	for _, tc := range []struct {
		in   string
		f    float64
		want string
	}{
		{"#000000", 0, "#000000"},
		{"#000000", 1, "#ffffff"},
		{"#a6e3a1", 0.8, "#edf9ec"},
	} {
		if got := mixWhite(tc.in, tc.f); got != tc.want {
			t.Errorf("mixWhite(%s, %g) = %s, want %s", tc.in, tc.f, got, tc.want)
		}
	}
}

// TestShortRouteCometLayersDrawAPixel pins the 1 px floor on the routes short
// enough to need it, such as a compact stacked card's 30 px arrow.
func TestShortRouteCometLayersDrawAPixel(t *testing.T) {
	for _, length := range []float64{4, 10, 30, 33} {
		_, tail, _, lens := cometLayers([]point{{0, 0}, {0, length}})
		for i, l := range lens {
			if l < 1 || l > tail {
				t.Errorf("route %g: layer %d is %g long, want 1 to %g", length, i, l, tail)
			}
		}
	}
}

func TestSweepCirclesAWorkingCard(t *testing.T) {
	tr, lg := buildFixture([]planet{crewWorker("feat/1-a", "a", "working", agoMs(500))}, nil, nil)
	svg, _, g := drawTree(tr, lg, selection{})
	sw, ok := elementByID(t, svg, "sweep-0")
	if !ok {
		t.Fatal("no sweep-0")
	}
	r := g.cards[0].r
	perim := 2*(r.w+r.h) - 8*9 + 2*math.Pi*9
	var sum float64
	for _, v := range strings.Fields(sw.attr("stroke-dasharray")) {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil {
			t.Fatal(err)
		}
		sum += f
	}
	if math.Abs(sum-perim) > 0.01 {
		t.Errorf("dasharray %q sums to %g, want the perimeter %g", sw.attr("stroke-dasharray"), sum, perim)
	}
	if sw.attr("rx") != "9" || sw.attr("fill") != "none" || sw.attr("stroke") != colText || sw.attr("stroke-width") != "3" {
		t.Errorf("sweep-0: %v", sw)
	}
	an := animateOf(sw, "stroke-dashoffset")
	if an.attr("values") != "0;-"+fmtNum(perim) || an.attr("dur") != sweepDur || an.attr("repeatCount") != "indefinite" {
		t.Errorf("sweep animate: %v (want 0;-%s)", an, fmtNum(perim))
	}
}
