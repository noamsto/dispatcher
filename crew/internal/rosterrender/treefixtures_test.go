package rosterrender

import (
	"fmt"
	"strconv"
)

// fixtureNow is the wall second the fixtures are drawn at; a worker's ts is
// fixtureNow minus its age.
const fixtureNow = 10_000.0

func agoMs(seconds float64) float64 { return (fixtureNow - seconds) * 1000 }

type treeFixture struct {
	name  string
	build func() (tree, legend)
}

func (f treeFixture) render(sel selection) (string, tree, treeGeom) {
	t, lg := f.build()
	return drawTree(t, lg, sel)
}

// renderAs draws the fixture in mode instead of the one its roster calls for.
func (f treeFixture) renderAs(mode treeMode, sel selection) (string, tree, treeGeom) {
	t, lg := f.build()
	t.mode = mode
	return drawTree(t, lg, sel)
}

func drawTree(t tree, _ legend, sel selection) (string, tree, treeGeom) {
	g := layoutTree(t)
	return renderTreeSVG(t, g, headerInfo{crew: "crew 1792528057-3929"}, sel), t, g
}

func fixtureLegend(done, failed int) legend {
	pct1, pct2 := 88.0, 21.0
	return legend{done: done, failed: failed, weight: 4, engines: []engineReading{
		{name: "claude", window: "7d", pct: &pct1}, {name: "codex"}, {name: "pi", window: "5h", pct: &pct2},
	}}
}

// buildFixture builds a tree from workers and waiting tasks, counting them in
// the legend.
func buildFixture(ps []planet, holds []queuedHold, queued []queuedTask) (tree, legend) {
	lg := fixtureLegend(0, 0)
	for _, p := range ps {
		switch {
		case p.failed:
			lg.failed++
		case p.class == classWorking:
			lg.working++
		case p.class == classBlocked:
			lg.blocked++
		case p.class == classPROpen:
			lg.prOpen++
		default:
			lg.done++
		}
	}
	lg.holds, lg.queued = len(holds), len(queued)
	t, _ := buildTree(ps, holds, queued, newSlotState(), lg, fixtureNow)
	return t, lg
}

// shotFixture marks the live one-shots of a fixture tree at fixtureNow.
func shotFixture(t tree, lg legend) (tree, legend) {
	markShots(&t, fixtureNow*1000)
	return t, lg
}

func fixtureWorker(i, issue int, repo, repoLabel, title, state, tier, engine, model string) planet {
	p := crewWorker("feat/"+strconv.Itoa(issue)+"-w"+strconv.Itoa(i), codenames[i%len(codenames)], state, agoMs(900+float64(i)*70))
	p.repo, p.repoLabel = repo, repoLabel
	p.title, p.tier, p.engine, p.model = title, tier, engine, model
	return p
}

var codenames = []string{
	"cobalt", "amber", "jade", "onyx", "coral", "indigo", "ruby", "topaz", "ivory", "slate",
	"olive", "saffron", "cedar", "willow", "quartz", "ember", "fern", "opal", "sable", "linen",
}

const (
	repoMain, labelMain = "r-main", "dispatcher"
	repoTmux, labelTmux = "r-tmux", "tmux-og"
)

func fixtureA() (tree, legend) {
	cobalt := fixtureWorker(0, 1881, repoMain, labelMain, "spike: roster diagram as an animated SVG", "working", "standard", "claude", "sonnet")
	cobalt.detail = "writing layout code"
	cobalt.moons = []moon{{role: "plan-critic"}, {role: "reviewer", working: true}, {role: "tests"}, {role: "verifier"}}
	amber := fixtureWorker(1, 1862, repoMain, labelMain, "crew status: port to Go", "pr_open", "standard", "claude", "haiku")
	amber.ci, amber.rounds, amber.detail = "pass", 1, "awaiting merge"
	jade := fixtureWorker(2, 1870, repoMain, labelMain, "fix watchdog prompt detection", "blocked", "trivial", "claude", "haiku")
	jade.detail, jade.waiting = "needs permission: git push", true
	cobalt.ev.launch, cobalt.ev.phase = agoMs(0.4), agoMs(0.7)
	jade.ev.blocked = agoMs(0.6)
	amber.ev.msgIn, amber.ev.prOpen = agoMs(0.9), agoMs(0.5)
	return shotFixture(buildFixture([]planet{cobalt, amber, jade}, nil, nil))
}

func fixtureB() (tree, legend) {
	cobalt := fixtureWorker(0, 1881, repoMain, labelMain, "spike: roster diagram as an animated SVG", "working", "standard", "claude", "sonnet")
	cobalt.detail, cobalt.ts = "writing layout code", agoMs(12)
	cobalt.moons = []moon{{role: "plan-critic"}, {role: "reviewer"}}
	amber := fixtureWorker(1, 1870, repoMain, labelMain, "fix watchdog prompt detection", "blocked", "standard", "claude", "opus")
	amber.detail = "needs permission: git push"
	jade := fixtureWorker(2, 1862, repoMain, labelMain, "crew status: port to Go", "pr_open", "standard", "claude", "haiku")
	jade.ci, jade.rounds, jade.detail = "pass", 1, "awaiting merge"
	onyx := fixtureWorker(3, 1855, repoMain, labelMain, "bats: shard slow suites", "failed", "standard", "claude", "sonnet")
	onyx.ci, onyx.rounds, onyx.detail = "fail", 2, "tests red after rebase"
	coral := fixtureWorker(4, 1859, repoMain, labelMain, "local lane: slot pinning probe", "working", "deep", "pi", "qwen3.6")
	coral.host, coral.detail = "strata", "reading lemond logs"
	coral.moons = []moon{{role: "reviewer", working: true}}
	indigo := fixtureWorker(5, 1864, repoMain, labelMain, "stacked: link and rebase layers", "pr_open", "standard", "claude", "sonnet")
	indigo.ci, indigo.rounds, indigo.detail = "pending", 1, "CI running"
	indigo.prURL = "https://github.com/o/r/pull/1901"
	ruby := fixtureWorker(6, 1866, repoMain, labelMain, "stacked: merge bottom-up helper", "working", "standard", "claude", "haiku")
	ruby.base, ruby.detail = indigo.branch, "editing merge.go"
	topaz := fixtureWorker(7, 1873, repoMain, labelMain, "typo in retro skill", "working", "trivial", "claude", "haiku")
	topaz.detail, topaz.ci = "running targeted bats", "none"
	ivory := fixtureWorker(8, 1851, repoMain, labelMain, "roster: show budget strip", "done", "trivial", "claude", "haiku")
	ivory.ci, ivory.detail = "pass", "merged"
	slate := fixtureWorker(9, 1877, repoMain, labelMain, "overseer: capacity notice parsing", "blocked", "standard", "pi", "qwen3.6")
	slate.host, slate.detail, slate.stale = "strata", "waiting for acceptance waiver", true
	ruby.ev.msgOut = agoMs(0.6)
	topaz.ev.msgIn = agoMs(1.2)
	onyx.ev.failed = agoMs(0.5)
	ivory.ev.done, ivory.ev.merged = agoMs(1.0), agoMs(0.7)
	return shotFixture(buildFixture(
		[]planet{cobalt, amber, jade, onyx, coral, indigo, ruby, topaz, ivory, slate},
		[]queuedHold{{id: "h1", label: "1890", engine: "claude", window: "5h"}},
		[]queuedTask{
			{id: "q1", label: "1893", repo: repoMain, repoLabel: labelMain, after: []string{"1881"}},
			{id: "q2", label: "1894", repo: repoMain, repoLabel: labelMain},
		}))
}

func fixtureC() (tree, legend) {
	titles := []string{
		"crew status: port to Go", "fix watchdog prompt detection", "bats: shard slow suites",
		"roster: show budget strip", "overseer: capacity notice parsing", "stacked: link and rebase layers",
		"local lane: slot pinning probe", "retro: summarise batch cost", "docs: crew roster-render options",
		"dash: keyboard focus ring", "pane injection steps", "policy list: JSON output",
	}
	states := []string{"working", "pr_open", "working", "blocked", "pr_open", "done", "working", "failed", "pr_open", "working"}
	cis := []string{"pass", "pending", "fail"}
	tiers := []string{"standard", "trivial", "deep", "standard"}
	engines := [][2]string{{"claude", "sonnet"}, {"claude", "haiku"}, {"claude", "opus"}, {"pi", "qwen3.6"}}
	acts := []string{"editing files", "running targeted bats", "reading logs", "writing tests", "rebasing on main"}
	var ps []planet
	for i := range 20 {
		repo, label := repoMain, labelMain
		if i >= 10 {
			repo, label = repoTmux, labelTmux
		}
		e := engines[i%len(engines)]
		p := fixtureWorker(i, 1800+i*3, repo, label, titles[i%len(titles)], states[i%len(states)], tiers[i%len(tiers)], e[0], e[1])
		p.detail = acts[i%len(acts)]
		switch p.state {
		case "pr_open", "failed", "done":
			p.ci = cis[i%len(cis)]
			if p.state == "failed" {
				p.ci = "fail"
			}
			if p.state == "done" {
				p.ci, p.detail = "pass", "merged"
			}
		}
		p.rounds = i % 3
		if i%6 == 1 {
			p.ts = agoMs(20 + float64(i))
		}
		if i%7 == 0 {
			p.moons = []moon{{role: "plan-critic"}, {role: "reviewer", working: true}}
		}
		if e[0] == "pi" && i%2 == 1 {
			p.host = "strata"
		}
		switch i {
		case 2:
			p.ev.launch = agoMs(0.4)
		case 0:
			p.ev.phase = agoMs(0.5)
		case 1:
			p.ev.prOpen = agoMs(0.6)
		case 3:
			p.ev.blocked = agoMs(0.7)
		case 5:
			p.ev.done = agoMs(0.8)
		case 7:
			p.ev.failed = agoMs(0.9)
		case 4, 12:
			p.ev.msgIn = agoMs(0.3)
		}
		if i%10 == 3 {
			p.base = ps[i-1].branch
		}
		ps = append(ps, p)
	}
	return shotFixture(buildFixture(ps,
		[]queuedHold{{id: "h1", label: "1890", engine: "claude", window: "5h"}},
		[]queuedTask{{id: "q1", label: "1893", repo: repoMain, repoLabel: labelMain, after: []string{"1800"}}}))
}

var treeFixtures = []treeFixture{{"a", fixtureA}, {"b", fixtureB}, {"c", fixtureC}}

// manyRepos is n repos of perRepo working workers each, the roster that makes
// the repo boxes wrap into bands.
func manyRepos(n, perRepo int) treeFixture {
	return treeFixture{fmt.Sprintf("repos-%d", n), func() (tree, legend) {
		var ps []planet
		for r := range n {
			for i := range perRepo {
				p := fixtureWorker(r*perRepo+i, 2000+r*10+i, "repo"+strconv.Itoa(r), "repo-"+strconv.Itoa(r), "work item "+strconv.Itoa(i), "working", "standard", "claude", "haiku")
				p.stale = true // keep the motion cap out of the way
				ps = append(ps, p)
			}
		}
		return buildFixture(ps, nil, nil)
	}}
}

// manyWorkers is one repo of n working workers.
func manyWorkers(n int) treeFixture {
	return treeFixture{fmt.Sprintf("workers-%d", n), func() (tree, legend) {
		var ps []planet
		for i := range n {
			ps = append(ps, fixtureWorker(i, 3000+i, repoMain, labelMain, "work item "+strconv.Itoa(i), "working", "standard", "claude", "haiku"))
		}
		return buildFixture(ps, nil, nil)
	}}
}
