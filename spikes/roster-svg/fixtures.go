package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

var accents = []string{
	"#f5c2e7", "#cba6f7", "#fab387", "#f9e2af", "#94e2d5", "#89dceb", "#74c7ec",
	"#89b4fa", "#b4befe", "#f2cdcd", "#a6e3a1", "#eba0ac", "#f5e0dc", "#f38ba8",
	"#e6c3ff", "#c6f6d5", "#ffd6a5", "#bde0fe", "#ffc8dd", "#d0f4de",
}

var codenames = []string{
	"cobalt", "amber", "jade", "onyx", "coral", "indigo", "ruby", "topaz", "ivory", "slate",
	"olive", "saffron", "cedar", "willow", "quartz", "ember", "fern", "opal", "sable", "linen",
}

const mainRepo = "noamsto/dispatcher"

func slug(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case b.Len() > 0 && !strings.HasSuffix(b.String(), "-"):
			b.WriteByte('-')
		}
	}
	return strings.TrimRight(b.String(), "-")
}

// mk builds a worker; the codename index picks the accent colour.
func mk(i, issue int, repo, title, state, tier, engine, model string) Worker {
	return Worker{
		Repo: repo, Branch: fmt.Sprintf("feat/%d-%s", issue, slug(title)),
		Codename: codenames[i], Color: accents[i%len(accents)],
		Issue: fmt.Sprintf("#%d", issue), Title: title, State: state,
		Tier: tier, Engine: engine, Model: model, ChangedAgoS: 900 + i*70,
	}
}

func fixtureA() *Snapshot {
	cobalt := mk(0, 1881, mainRepo, "spike: roster diagram as an animated SVG", "working", "standard", "claude", "sonnet")
	cobalt.Activity = "writing layout code"
	cobalt.Roles = []Role{
		{"plan-critic", "claude", "done"},
		{"reviewer", "claude", "working"},
		{"tests", "pi", "idle"},
		{"verifier", "codex", "waiting"},
	}
	amber := mk(1, 1862, mainRepo, "crew status: port to Go", "pr_open", "standard", "claude", "haiku")
	amber.CI, amber.Rounds, amber.Activity = "pass", 1, "awaiting merge"
	jade := mk(2, 1870, mainRepo, "fix watchdog prompt detection", "blocked", "trivial", "claude", "haiku")
	jade.Activity = "needs permission: git push"
	return &Snapshot{
		Crew: "1792609524-3929",
		Strip: []StripEntry{
			{"claude", "5h", 34}, {"claude", "7d", 20},
		},
		Budget:  &Budget{5, 20},
		Workers: []Worker{cobalt, amber, jade},
	}
}

func fixtureB() *Snapshot {
	cobalt := mk(0, 1881, mainRepo, "spike: roster diagram as an animated SVG", "working", "standard", "claude", "sonnet")
	cobalt.Activity, cobalt.ChangedAgoS = "writing layout code", 12
	cobalt.Roles = []Role{{"plan-critic", "claude", "done"}, {"reviewer", "claude", "idle"}}

	amber := mk(1, 1870, mainRepo, "fix watchdog prompt detection", "blocked", "standard", "claude", "opus")
	amber.Activity = "needs permission: git push"

	jade := mk(2, 1862, mainRepo, "crew status: port to Go", "pr_open", "standard", "claude", "haiku")
	jade.CI, jade.Rounds, jade.Activity = "pass", 1, "awaiting merge"

	onyx := mk(3, 1855, mainRepo, "bats: shard slow suites", "failed", "standard", "claude", "sonnet")
	onyx.CI, onyx.Rounds, onyx.Activity = "fail", 2, "tests red after rebase"

	coral := mk(4, 1859, mainRepo, "local lane: slot pinning probe", "working", "deep", "pi", "qwen3.6")
	coral.Host, coral.Activity = "strata", "reading lemond logs"
	coral.Roles = []Role{{"reviewer", "claude", "waiting"}}

	indigo := mk(5, 1864, mainRepo, "stacked: link and rebase layers", "pr_open", "standard", "claude", "sonnet")
	indigo.CI, indigo.Rounds, indigo.Activity = "pending", 1, "CI running"

	ruby := mk(6, 1866, mainRepo, "stacked: merge bottom-up helper", "working", "standard", "claude", "haiku")
	ruby.Base, ruby.Activity = indigo.Branch, "editing merge.go"

	topaz := mk(7, 1873, mainRepo, "typo in retro skill", "working", "trivial", "claude", "haiku")
	topaz.Activity = "running targeted bats"

	ivory := mk(8, 1851, mainRepo, "roster: show budget strip", "done", "trivial", "claude", "haiku")
	ivory.CI, ivory.Activity = "pass", "merged"

	slate := mk(9, 1877, mainRepo, "overseer: capacity notice parsing", "blocked", "standard", "pi", "qwen3.6")
	slate.Host, slate.Activity = "strata", "waiting for acceptance waiver"

	return &Snapshot{
		Crew: "1792609524-3929",
		Strip: []StripEntry{
			{"claude", "5h", 62}, {"claude", "7d", 41}, {"codex", "5h", 23},
		},
		Budget:  &Budget{14, 20},
		Workers: []Worker{cobalt, amber, jade, onyx, coral, indigo, ruby, topaz, ivory, slate},
		Holds:   []Hold{{"#1890", "migrate roster to go templates", "claude 5h"}},
		Queued: []Queued{
			{"#1893", "retro: summarise batch cost", []string{"#1881"}},
			{"#1894", "docs: crew roster-render options", nil},
		},
	}
}

func fixtureC() *Snapshot {
	titles := []string{
		"crew status: port to Go", "fix watchdog prompt detection", "bats: shard slow suites",
		"roster: show budget strip", "overseer: capacity notice parsing", "stacked: link and rebase layers",
		"local lane: slot pinning probe", "retro: summarise batch cost", "docs: crew roster-render options",
		"dash: keyboard focus ring", "pane injection steps", "policy list: JSON output",
	}
	states := []string{"working", "pr_open", "working", "blocked", "pr_open", "done", "working", "failed", "pr_open", "working"}
	ci := []string{"pass", "pending", "fail"}
	tiers := []string{"standard", "trivial", "deep", "standard"}
	engines := [][2]string{{"claude", "sonnet"}, {"claude", "haiku"}, {"claude", "opus"}, {"pi", "qwen3.6"}}
	acts := []string{"editing files", "running targeted bats", "reading logs", "writing tests", "rebasing on main"}
	repos := []string{mainRepo, "noamsto/tmux-og"}
	var ws []Worker
	for i := range 20 {
		repo := repos[i/10]
		e := engines[i%len(engines)]
		w := mk(i, 1800+i*3, repo, titles[i%len(titles)], states[i%len(states)], tiers[i%len(tiers)], e[0], e[1])
		w.Activity = acts[i%len(acts)]
		switch w.State {
		case "pr_open", "failed", "done":
			w.CI = ci[i%len(ci)]
			if w.State == "failed" {
				w.CI = "fail"
			}
			if w.State == "done" {
				w.CI, w.Activity = "pass", "merged"
			}
		}
		w.Rounds = i % 3
		if i%6 == 1 {
			w.ChangedAgoS = 20 + i
		}
		if i%7 == 0 {
			w.Roles = []Role{{"plan-critic", "claude", "done"}, {"reviewer", "claude", "working"}}
		}
		if e[0] == "pi" && i%2 == 1 {
			w.Host = "strata"
		}
		if i%10 == 3 {
			w.Base = ws[i-1].Branch
		}
		ws = append(ws, w)
	}
	return &Snapshot{
		Crew: "1792609524-3929",
		Strip: []StripEntry{
			{"claude", "5h", 78}, {"claude", "7d", 55}, {"pi", "5h", 21},
		},
		Budget:  &Budget{19, 20},
		Workers: ws,
		Holds:   []Hold{{"#1890", "migrate roster to go templates", "claude 5h"}},
		Queued:  []Queued{{"#1893", "retro: summarise batch cost", []string{"#1800"}}},
	}
}

var fixtureNames = []string{"a", "b", "c"}

func fixtureFor(name string) *Snapshot {
	switch name {
	case "a":
		return fixtureA()
	case "b":
		return fixtureB()
	}
	return fixtureC()
}

// writeFixtures regenerates fixtures/{a,b,c}.json; run prettier over them after.
func writeFixtures(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, n := range fixtureNames {
		data, err := json.MarshalIndent(fixtureFor(n), "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, n+".json"), append(data, '\n'), 0o644); err != nil {
			return err
		}
	}
	return nil
}
