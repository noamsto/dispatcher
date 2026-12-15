package soak

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/clock"
	"github.com/noamsto/dispatcher/crew/internal/drift"
)

// lowered keeps the fixtures small; TestDefaultThresholds runs the real ones.
var lowered = Thresholds{Days: 1, Runs: 3, Remote: 1, Migrated: 1, Resumed: 1, Fresh: 1, Takeovers: 1, PiEscalation: 0.2}

func fixedNow(t *testing.T, day string) clock.Clock {
	t.Helper()
	at, err := time.Parse("2006-01-02", day)
	if err != nil {
		t.Fatal(err)
	}
	return clock.Clock{Now: func() time.Time { return at }}
}

// state lays out a layout-2 state root: one crew per entry, its log the
// concatenated text of the named testdata files (or the literal lines).
func state(t *testing.T, crews map[string][]string) bus.Paths {
	t.Helper()
	root := t.TempDir()
	for id, parts := range crews {
		dir := bus.StoreDir(root, id)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dir+"/meta.json", []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
		var log strings.Builder
		for _, p := range parts {
			if strings.HasPrefix(p, "{") {
				log.WriteString(p + "\n")
				continue
			}
			b, err := os.ReadFile(filepath.Join("testdata", p))
			if err != nil {
				t.Fatal(err)
			}
			log.Write(b)
		}
		if err := os.WriteFile(dir+"/events.jsonl", []byte(log.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return bus.Paths{State: root}
}

func run(t *testing.T, req Request, paths bus.Paths, th Thresholds) (Report, string, int) {
	t.Helper()
	if req.Since == "" {
		req.Since = "2026-12-01"
	}
	var out, errb bytes.Buffer
	code := Run(req, paths, &out, &errb, Options{Clock: fixedNow(t, "2026-12-03"), Thresholds: th})
	var rep Report
	if req.JSON && code == 0 {
		if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
			t.Fatalf("json: %v\n%s", err, out.String())
		}
	}
	return rep, out.String() + errb.String(), code
}

func verdicts(e EngineReport) map[string]string {
	m := map[string]string{}
	for _, c := range e.Criteria {
		m[c.Name] = c.Verdict
	}
	return m
}

func one(t *testing.T, parts ...string) EngineReport {
	t.Helper()
	rep, text, code := run(t, Request{JSON: true}, state(t, map[string][]string{"A": parts}), lowered)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, text)
	}
	return rep.Engines["claude"]
}

func TestPassFlipReady(t *testing.T) {
	rep, _, code := run(t, Request{JSON: true}, state(t, map[string][]string{"A": {"pass.jsonl"}}), lowered)
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	c := rep.Engines["claude"]
	want := Counts{Sessions: 4, Runs: 4, Remote: 1, Migrated: 1, Resumed: 1, FreshSessions: 1, FreshRuns: 1,
		Escalations: 1, Takeovers: 1, PanePrompts: 2, PaneSessions: 1}
	if c.Counts != want {
		t.Errorf("claude counts = %+v, want %+v", c.Counts, want)
	}
	if !c.FlipReady {
		t.Errorf("claude should be flip-ready: %+v", c.Criteria)
	}
	for _, cr := range c.Criteria {
		if cr.Verdict != "pass" {
			t.Errorf("claude %s = %s (%s)", cr.Name, cr.Verdict, cr.Detail)
		}
	}
	pi := rep.Engines["pi"]
	if pi.FlipReady || verdicts(pi)["run-counts"] != "insufficient" {
		t.Errorf("pi has one run and must not be flip-ready: %+v", pi)
	}
	if pi.Counts.Sessions != 1 || pi.Counts.Runs != 1 {
		t.Errorf("pi counts = %+v", pi.Counts)
	}
}

func TestCriterionVerdicts(t *testing.T) {
	for _, tc := range []struct {
		name, file, criterion, want string
	}{
		{"unread fails", "unread.jsonl", "lost-directives", "fail"},
		{"q2b candidate needs a human", "q2b.jsonl", "lost-directives", "needs-human"},
		{"lock violation fails", "lock.jsonl", "lock-violations", "fail"},
		{"unprefixed block fails", "q4a.jsonl", "unexplained-blocked", "fail"},
		{"unknown request needs a human", "unknown.jsonl", "unexplained-blocked", "needs-human"},
		{"supervisor gone needs a human", "dead.jsonl", "unexplained-blocked", "needs-human"},
		{"escalations over the pane bound fail", "esc-claude.jsonl", "escalation-rate", "fail"},
		{"failed take-over needs a human", "takeover-failed.jsonl", "takeover-round-trips", "needs-human"},
		{"open take-over needs a human", "takeover-open.jsonl", "takeover-round-trips", "needs-human"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := one(t, "pass.jsonl", tc.file)
			if got := verdicts(c)[tc.criterion]; got != tc.want {
				t.Errorf("%s = %s, want %s (%+v)", tc.criterion, got, tc.want, c.Counts)
			}
			if c.FlipReady {
				t.Errorf("a %s must block flip-ready", tc.want)
			}
		})
	}
}

func TestUnreadIsItsOwnCriterion(t *testing.T) {
	c := one(t, "pass.jsonl", "unread.jsonl")
	if c.Counts.Unread != 1 || c.Counts.Q4a != 0 {
		t.Errorf("unread %d q4a %d, want 1 and 0", c.Counts.Unread, c.Counts.Q4a)
	}
	if c.Counts.Runs != 4 {
		t.Errorf("a post-pr_open watchdog row must not end the run: %+v", c.Counts)
	}
}

func TestSupQuietHoldIsKnown(t *testing.T) {
	if c := one(t, "pass.jsonl", "quiet.jsonl"); c.Counts.Q4a != 0 {
		t.Errorf("q4a %d, want a sup quiet: hold not counted as unexplained", c.Counts.Q4a)
	}
}

func TestReapRowsDoNotEndRuns(t *testing.T) {
	c := one(t, "pass.jsonl", "reap-after-done.jsonl")
	want := Counts{Sessions: 4, Runs: 4, Remote: 1, Migrated: 1, Resumed: 1, FreshSessions: 1, FreshRuns: 1,
		Escalations: 1, Takeovers: 1, PanePrompts: 2, PaneSessions: 1}
	if c.Counts != want {
		t.Errorf("counts = %+v, want %+v", c.Counts, want)
	}
}

func TestRemoteCountsFromTheDispatchRow(t *testing.T) {
	c := one(t, "pass.jsonl", "remote-route.jsonl")
	if c.Counts.Remote != 2 || c.Counts.Sessions != 5 || c.Counts.Runs != 4 {
		t.Errorf("a dispatch row with remote:true and no status rows is remote: %+v", c.Counts)
	}
}

func TestTakeoverEpisodes(t *testing.T) {
	c := one(t, "pass.jsonl", "takeover-failed.jsonl")
	if c.Counts.FailedTakeovers != 1 {
		t.Errorf("restamps of one failed resume count once: %+v", c.Counts)
	}
	c = one(t, "pass.jsonl", "takeover-refused.jsonl")
	if c.Counts.OpenTakeovers != 0 || c.Counts.Takeovers != 1 {
		t.Errorf("a refusal or failed pause opens nothing: %+v", c.Counts)
	}
	c = one(t, "pass.jsonl", "takeover-lockhold.jsonl")
	if c.Counts.OpenTakeovers != 0 || c.Counts.Takeovers != 1 {
		t.Errorf("a TUI that could not take the lock is no round trip: %+v", c.Counts)
	}
	c = one(t, "pass.jsonl", "takeover-reopen.jsonl")
	if c.Counts.FailedTakeovers != 2 {
		t.Errorf("a fresh take-over resets the episode's failed mark: %+v", c.Counts)
	}
	c = one(t, "pass.jsonl", "takeover-open.jsonl")
	if c.Counts.OpenTakeovers != 1 || c.Counts.Takeovers != 1 {
		t.Errorf("a sup: start row is not the hand-back: %+v", c.Counts)
	}
}

func TestClaudeEscalationNeedsPaneBaseline(t *testing.T) {
	d := `{"ts":1796100000000,"crew_id":"A","kind":"dispatch","branch":"b","worker_id":"worker:b/f#s1","engine":"claude","lane":"headless","host":"halo"}`
	e := `{"ts":1796100001000,"crew_id":"A","from":"worker:b/f#s1","to":"dispatcher:A","kind":"status","body":{"state":"blocked","detail":"permission: x [req 22222221]","source":"sup"}}`
	done := `{"ts":1796100002000,"crew_id":"A","from":"worker:b/f#s1","to":"dispatcher:A","kind":"status","body":{"state":"done","detail":"","source":"worker"}}`
	c := one(t, d, e, done)
	var got Criterion
	for _, cr := range c.Criteria {
		if cr.Name == "escalation-rate" {
			got = cr
		}
	}
	if got.Verdict != "insufficient" || !strings.Contains(got.Detail, "no pane baseline") {
		t.Errorf("escalation-rate = %+v", got)
	}
}

func TestPendingHuman(t *testing.T) {
	c := one(t, "pass.jsonl", "q2b.jsonl")
	if c.FlipReady || !c.PendingHuman {
		t.Errorf("needs-human only: flip %v pending %v", c.FlipReady, c.PendingHuman)
	}
	if c := one(t, "pass.jsonl", "lock.jsonl"); c.PendingHuman {
		t.Error("a fail is not pending human review")
	}
	if c := one(t, "pass.jsonl"); c.PendingHuman {
		t.Error("a pass is not pending")
	}
	_, text, _ := run(t, Request{}, state(t, map[string][]string{"A": {"pass.jsonl", "q2b.jsonl"}}), lowered)
	if !strings.Contains(text, "flip-ready: no (pending human review)") {
		t.Errorf("text:\n%s", text)
	}
}

func TestShortRunsHidePendingHuman(t *testing.T) {
	rep, text, _ := run(t, Request{JSON: true}, state(t, map[string][]string{"A": {"pass.jsonl", "q2b.jsonl"}}), DefaultThresholds)
	c := rep.Engines["claude"]
	if c.FlipReady || c.PendingHuman {
		t.Errorf("an insufficient criterion means not pending human: flip %v pending %v\n%s", c.FlipReady, c.PendingHuman, text)
	}
	v := verdicts(c)
	if v["lost-directives"] != "needs-human" || v["run-counts"] != "insufficient" {
		t.Errorf("lost-directives %q run-counts %q\n%s", v["lost-directives"], v["run-counts"], text)
	}
}

// layoutOne is a repo bus: crews A and B share the one repo log.
func layoutOne(t *testing.T, log ...string) bus.Paths {
	t.Helper()
	common := t.TempDir()
	paths := bus.PathsFor(common)
	for _, id := range []string{"A", "B"} {
		if err := os.MkdirAll(paths.CrewDir(id), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var b strings.Builder
	for _, f := range log {
		raw, err := os.ReadFile(filepath.Join("testdata", f))
		if err != nil {
			t.Fatal(err)
		}
		b.Write(raw)
	}
	if err := os.WriteFile(paths.Log, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	return paths
}

func TestLayoutOneSharedLogCountsOnce(t *testing.T) {
	paths := layoutOne(t, "pass.jsonl", "crew-b.jsonl")
	rep, text, code := run(t, Request{JSON: true}, paths, lowered)
	if code != 0 {
		t.Fatalf("exit %d %s", code, text)
	}
	if got := rep.Engines["claude"].Counts.Sessions; got != 4 {
		t.Errorf("claude sessions = %d, want 4 (the log read once)", got)
	}
	if got := rep.Engines["pi"].Counts.Sessions; got != 2 {
		t.Errorf("pi sessions = %d, want 2", got)
	}
	rep, text, code = run(t, Request{JSON: true, Crews: []string{"B"}}, paths, lowered)
	if code != 0 || rep.Engines["claude"].Counts.Sessions != 0 || rep.Engines["pi"].Counts.Sessions != 1 {
		t.Errorf("--crew B on a shared log reads only B's rows: %d %s %+v", code, text, rep.Engines)
	}
	if _, text, code := run(t, Request{JSON: true, Crews: []string{"typo"}}, paths, lowered); code != 1 || !strings.Contains(text, "typo") {
		t.Errorf("unknown crew in a repo: exit %d %q", code, text)
	}
}

func TestNeedsHumanCountIsNonzero(t *testing.T) {
	c := one(t, "pass.jsonl", "q2b.jsonl")
	if c.Counts.Q2b != 1 {
		t.Errorf("q2b = %d, want 1", c.Counts.Q2b)
	}
	c = one(t, "pass.jsonl", "dead.jsonl")
	if c.Counts.Q4b != 1 {
		t.Errorf("q4b = %d, want 1", c.Counts.Q4b)
	}
}

func TestPiEscalationBound(t *testing.T) {
	rep, _, _ := run(t, Request{JSON: true}, state(t, map[string][]string{"A": {"pass.jsonl", "esc-pi.jsonl"}}), lowered)
	if got := verdicts(rep.Engines["pi"])["escalation-rate"]; got != "fail" {
		t.Errorf("pi 1 escalation over 1 session = %s, want fail", got)
	}
}

func TestEscalationsAreDeduplicatedPerRequest(t *testing.T) {
	// pass.jsonl posts the same [req abcd1234] row twice.
	if got := one(t, "pass.jsonl").Counts.Escalations; got != 1 {
		t.Errorf("escalations = %d, want 1", got)
	}
}

func TestZeroToleranceIsInsufficientBeforeTheRunCounts(t *testing.T) {
	rep, _, _ := run(t, Request{JSON: true}, state(t, map[string][]string{"A": {"pass.jsonl"}}), Thresholds{Days: 14, Runs: 40, Remote: 3, Migrated: 3, Resumed: 3, Fresh: 5, Takeovers: 5, PiEscalation: 0.2})
	v := verdicts(rep.Engines["claude"])
	if v["run-counts"] != "insufficient" || v["lock-violations"] != "insufficient" {
		t.Errorf("verdicts = %v", v)
	}
	if rep.Engines["claude"].FlipReady {
		t.Error("not flip-ready before the window")
	}
}

func TestSinceFiltersRows(t *testing.T) {
	c := one(t, "pass.jsonl", "before-since.jsonl")
	if c.Counts.Sessions != 4 || c.Counts.Unread != 0 {
		t.Errorf("rows before --since leaked: %+v", c.Counts)
	}
	rep, _, _ := run(t, Request{JSON: true, Since: "2026-12-02"}, state(t, map[string][]string{"A": {"pass.jsonl"}}), lowered)
	if len(rep.Crews) != 0 || rep.Engines["claude"].Counts.Sessions != 0 {
		t.Errorf("a later --since keeps nothing: %+v", rep)
	}
}

func TestResumedSessionCountsOnce(t *testing.T) {
	c := one(t, "pass.jsonl")
	if c.Counts.Sessions != 4 || c.Counts.Resumed != 1 {
		t.Errorf("c4's dispatch and resume are one session: %+v", c.Counts)
	}
}

func TestResumeWhosePrevPredatesSince(t *testing.T) {
	c := one(t, "pass.jsonl", "old-resume.jsonl")
	if c.Counts.Sessions != 5 || c.Counts.Runs != 5 {
		t.Errorf("the resume heads its own chain: %+v", c.Counts)
	}
	if c.Counts.Resumed != 1 {
		t.Errorf("an ended prev outside the window is not a kill: %+v", c.Counts)
	}
}

func TestCrewNarrowing(t *testing.T) {
	paths := state(t, map[string][]string{
		"A": {"pass.jsonl"}, "B": {"crew-b.jsonl"}, "C": {"before-since.jsonl"},
	})
	rep, _, _ := run(t, Request{JSON: true}, paths, lowered)
	if !slices.Equal(rep.Crews, []string{"A", "B"}) {
		t.Errorf("crews = %v, want the two with rows in the window", rep.Crews)
	}
	if got := rep.Engines["pi"].Counts.Sessions; got != 2 {
		t.Errorf("pi sessions summed over crews = %d, want 2", got)
	}
	rep, _, _ = run(t, Request{JSON: true, Crews: []string{"B"}}, paths, lowered)
	if !slices.Equal(rep.Crews, []string{"B"}) || rep.Engines["pi"].Counts.Sessions != 1 || rep.Engines["claude"].Counts.Sessions != 0 {
		t.Errorf("--crew B = %+v", rep)
	}
	if _, text, code := run(t, Request{JSON: true, Crews: []string{"nope"}}, paths, lowered); code != 1 || !strings.Contains(text, "nope") {
		t.Errorf("unknown crew: exit %d %q", code, text)
	}
}

func TestDocJQMatchesProgram(t *testing.T) {
	const doc = "../../../docs/headless-workers-redesign.md"
	raw, err := os.ReadFile(doc)
	if err != nil {
		drift.Missing(t, doc, err)
	}
	_, sec, ok := strings.Cut(string(raw), "### 5.3 Soak criteria")
	if !ok {
		t.Fatal("no section 5.3")
	}
	sec, _, _ = strings.Cut(sec, "\n### 5.4")
	_, block, ok := strings.Cut(sec, "```jq\n")
	if !ok {
		t.Fatal("no jq block in 5.3")
	}
	block, _, ok = strings.Cut(block, "\n```")
	if !ok {
		t.Fatal("unterminated jq block in 5.3")
	}
	if strings.TrimSpace(block) != strings.TrimSpace(program) {
		t.Error("the jq block in 5.3 differs from soak.jq")
	}
}

func TestJSONShape(t *testing.T) {
	var out, errb bytes.Buffer
	paths := state(t, map[string][]string{"A": {"pass.jsonl"}})
	code := Run(Request{Since: "2026-12-01", JSON: true}, paths, &out, &errb, Options{Clock: fixedNow(t, "2026-12-03"), Thresholds: lowered})
	if code != 0 {
		t.Fatalf("exit %d %s", code, errb.String())
	}
	var raw map[string]any
	if err := json.Unmarshal(out.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"since", "days", "crews", "thresholds", "engines"} {
		if _, ok := raw[k]; !ok {
			t.Errorf("missing %q in %v", k, raw)
		}
	}
	if raw["days"].(float64) != 2 {
		t.Errorf("days = %v", raw["days"])
	}
	eng := raw["engines"].(map[string]any)
	if len(eng) != 2 {
		t.Errorf("engines = %v, want claude and pi", eng)
	}
	claude := eng["claude"].(map[string]any)
	for _, k := range []string{"counts", "criteria", "flip_ready"} {
		if _, ok := claude[k]; !ok {
			t.Errorf("claude missing %q", k)
		}
	}
	var names []string
	for _, c := range claude["criteria"].([]any) {
		names = append(names, c.(map[string]any)["name"].(string))
	}
	want := []string{"run-counts", "lost-directives", "lock-violations", "unexplained-blocked", "escalation-rate", "takeover-round-trips"}
	if !slices.Equal(names, want) {
		t.Errorf("criteria = %v", names)
	}
}

func TestTextReport(t *testing.T) {
	paths := state(t, map[string][]string{"A": {"pass.jsonl"}})
	_, text, code := run(t, Request{}, paths, lowered)
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	for _, want := range []string{"engine claude", "engine pi", "flip-ready: yes", "flip-ready: no", "since 2026-12-01", "run-counts"} {
		if !strings.Contains(text, want) {
			t.Errorf("text lacks %q:\n%s", want, text)
		}
	}
}

func TestFreshSeamsJudgedOnlyWhenPresentOrForced(t *testing.T) {
	plain := `{"ts":1796100000000,"crew_id":"A","kind":"dispatch","branch":"b","worker_id":"worker:b/f#s1","engine":"claude","lane":"headless","host":"halo"}`
	done := `{"ts":1796100001000,"crew_id":"A","from":"worker:b/f#s1","to":"dispatcher:A","kind":"status","body":{"state":"done","detail":"","source":"worker"}}`
	th := Thresholds{Days: 1, Runs: 1, Fresh: 1}
	check := func(req Request) string {
		req.JSON = true
		rep, _, _ := run(t, req, state(t, map[string][]string{"A": {plain, done}}), th)
		return verdicts(rep.Engines["claude"])["run-counts"]
	}
	if got := check(Request{}); got != "pass" {
		t.Errorf("no fresh dispatches, seams not asked: %s, want pass", got)
	}
	if got := check(Request{SeamsOn: true}); got != "insufficient" {
		t.Errorf("--seams-on with no fresh run: %s, want insufficient", got)
	}
}

func TestEngineFlag(t *testing.T) {
	rep, _, _ := run(t, Request{JSON: true, Engines: []string{"pi"}}, state(t, map[string][]string{"A": {"pass.jsonl"}}), lowered)
	if _, ok := rep.Engines["claude"]; ok || len(rep.Engines) != 1 {
		t.Errorf("--engine pi = %v", rep.Engines)
	}
}

func TestBadSince(t *testing.T) {
	if _, text, code := run(t, Request{Since: "yesterday"}, state(t, nil), lowered); code != 1 || !strings.Contains(text, "--since") {
		t.Errorf("exit %d %q", code, text)
	}
}

func TestDefaultThresholds(t *testing.T) {
	var log []string
	row := func(ts int, from, kind, state, detail, src string) string {
		return fmt.Sprintf(`{"ts":%d,"crew_id":"A","from":%q,"kind":%q,"body":{"state":%q,"detail":%q,"source":%q}}`, ts, from, kind, state, detail, src)
	}
	const base = 1796100000000
	for i := range 40 {
		w := fmt.Sprintf("worker:b/n%d#s%d", i, i)
		extra, host := "", "halo"
		if i < 3 {
			host, extra = "far", `,"remote":true`
		}
		if i >= 3 && i < 6 {
			extra = `,"migrated_from":"worker:b/x#s0"`
		}
		ts := base + i*1000
		log = append(log, fmt.Sprintf(`{"ts":%d,"crew_id":"A","kind":"dispatch","branch":"b","worker_id":%q,"engine":"claude","lane":"headless","host":%q%s}`, ts, w, host, extra))
		log = append(log, row(ts+1, w, "status", "working", fmt.Sprintf("sup: start claude e pid %d@halo", 1000+i), "sup"))
		switch {
		case i >= 6 && i < 9:
			w2 := fmt.Sprintf("worker:b/n%d#r%d", i, i)
			log = append(log, fmt.Sprintf(`{"ts":%d,"crew_id":"A","kind":"resume","branch":"b","worker_id":%q,"prev_worker_id":%q,"engine":"claude","lane":"headless"}`, ts+2, w2, w))
			log = append(log, row(ts+3, w2, "status", "working", fmt.Sprintf("sup: start claude e pid %d@halo prev %d@halo gone", 2000+i, 1000+i), "sup"))
			log = append(log, row(ts+4, w2, "status", "done", "", "worker"))
		case i >= 9 && i < 14:
			log = append(log, row(ts+2, w, "status", "blocked", "takeover: %7 since 2026-12-01T10:00Z", "sup"))
			log = append(log, row(ts+3, w, "status", "working", "sup: resumed after takeover", "sup"))
			log = append(log, row(ts+4, w, "status", "pr_open", "", "worker"))
		default:
			log = append(log, row(ts+4, w, "status", "pr_open", "", "worker"))
		}
	}
	log = append(log, fmt.Sprintf(`{"ts":%d,"crew_id":"A","kind":"dispatch","branch":"b","worker_id":"worker:b/p#s0","engine":"claude","lane":"pane","host":"halo"}`, base))
	paths := state(t, map[string][]string{"A": log})
	var out, errb bytes.Buffer
	code := Run(Request{Since: "2026-12-01", JSON: true, Engines: []string{"claude"}}, paths, &out, &errb,
		Options{Clock: fixedNow(t, "2026-12-16")})
	if code != 0 {
		t.Fatalf("exit %d %s", code, errb.String())
	}
	var rep Report
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	c := rep.Engines["claude"]
	if !c.FlipReady {
		t.Errorf("40 runs over 15 days with the thresholds met must be flip-ready: %+v %+v", c.Counts, c.Criteria)
	}
	if c.Counts.Runs != 40 || c.Counts.Remote != 3 || c.Counts.Migrated != 3 || c.Counts.Resumed != 3 || c.Counts.Takeovers != 5 {
		t.Errorf("counts = %+v", c.Counts)
	}
	if rep.Thresholds != DefaultThresholds {
		t.Errorf("thresholds = %+v", rep.Thresholds)
	}
}
