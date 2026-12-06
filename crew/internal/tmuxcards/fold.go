// Package tmuxcards derives the per-worker card a tmux window shows (phase,
// acceptance, model, tier, alert) and the dispatcher window's crew summary. The
// phase and acceptance rules are the dash Overview's: a change to either lands in
// dash/internal/data/digest.go and dash/internal/view/overview.go too, and the
// parity tests here pin the same bus rows to the same values.
package tmuxcards

import (
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	fieldMax = 64
	labelMax = 80
	runsCap  = 16
)

// PhaseNames is the dash's phase list, in order.
var PhaseNames = []string{"spec", "plan", "execute", "gate", "review", "ship"}

var terminalStates = []string{"done", "failed", "exited", "reaped", "migrated"}

type key struct{ crew, branch string }

type roleKey struct{ crew, branch, role string }

type stageMark struct {
	name string
	ts   int64
}

type subRun struct {
	id, agentID, state, label, agent string
	startTS, endTS                   int64
}

type roleRun struct {
	state, detail string
	ts, verdictTS int64
}

// StatusRow is a worker's newest status row. A watchdog row counts here too:
// the card's alert reads it, though the phase fold ignores it.
type StatusRow struct {
	State, Detail, Source string
}

// Digest is the bus folded into what a card needs, per worker and per role.
type Digest struct {
	stages    map[key][]stageMark
	ledger    map[key]string
	status    map[key]StatusRow
	lastState map[key]string
	subs      map[key][]subRun
	roles     map[roleKey]*roleRun
}

// Fold reads the bus docs in order, following the dash BusScanner's apply rules.
func Fold(docs []any) *Digest {
	d := &Digest{
		stages:    map[key][]stageMark{},
		ledger:    map[key]string{},
		status:    map[key]StatusRow{},
		lastState: map[key]string{},
		subs:      map[key][]subRun{},
		roles:     map[roleKey]*roleRun{},
	}
	for _, doc := range docs {
		if ev, ok := doc.(map[string]any); ok {
			d.apply(ev)
		}
	}
	return d
}

func (d *Digest) apply(ev map[string]any) {
	ts := int64Field(ev["ts"])
	crew, _ := ev["crew_id"].(string)
	from, _ := ev["from"].(string)
	kind, _ := ev["kind"].(string)
	to, _ := ev["to"].(string)
	body := bodyObject(ev["body"])
	state, _ := body["state"].(string)
	detail, _ := body["detail"].(string)

	switch {
	case strings.HasPrefix(from, "worker:"):
		branch, _, _ := strings.Cut(strings.TrimPrefix(from, "worker:"), "#")
		k := key{crew, branch}
		if kind == "status" {
			source, _ := body["source"].(string)
			d.status[k] = StatusRow{State: state, Detail: detail, Source: source}
		}
		d.applyWorker(k, ts, kind, state, detail, body["source"] == "watchdog")
		if kind == "msg" && crew != "" && to == "subagent:"+crew {
			d.applySubagent(k, ts, body)
		}
	case strings.HasPrefix(from, "role:"):
		i := strings.LastIndex(strings.TrimPrefix(from, "role:"), ":")
		if i < 0 {
			return
		}
		rest := strings.TrimPrefix(from, "role:")
		d.applyRole(roleKey{crew, rest[:i], rest[i+1:]}, kind, state, detail, ts, body)
	}
}

func (d *Digest) applyRole(k roleKey, kind, state, detail string, ts int64, body map[string]any) {
	role := d.roles[k]
	if role == nil {
		role = &roleRun{}
		d.roles[k] = role
	}
	switch kind {
	case "status":
		role.state, role.detail, role.ts = state, detail, ts
	case "msg":
		if v, _ := body["verdict"].(string); v != "" {
			role.verdictTS = ts
		}
	}
}

func (d *Digest) applyWorker(k key, ts int64, kind, state, detail string, watchdog bool) {
	if watchdog || kind != "status" {
		return
	}
	if state == "pr_open" {
		d.ledger[k] = detail
	}
	if stage := StageOfDetail(detail); state == "working" && stage != "" {
		if (stage == "spec" || stage == "plan") && slices.Contains(terminalStates, d.lastState[k]) {
			delete(d.ledger, k)
			delete(d.stages, k)
			for rk := range d.roles {
				if rk.crew == k.crew && rk.branch == k.branch {
					delete(d.roles, rk)
				}
			}
			delete(d.subs, k)
		}
		marks := d.stages[k]
		if n := len(marks); n == 0 || marks[n-1].name != stage {
			d.stages[k] = append(marks, stageMark{name: stage, ts: ts})
		}
	}
	d.lastState[k] = state
}

func (d *Digest) applySubagent(k key, ts int64, body map[string]any) {
	phase, _ := body["subagent"].(string)
	if phase != "spawn" && phase != "finish" {
		return
	}
	str := func(name string, max int) string { return clipRunes(body[name], max) }
	id, agentID := str("id", fieldMax), str("agent_id", fieldMax)
	runs := d.subs[k]
	i := -1
	if id != "" {
		i = slices.IndexFunc(runs, func(r subRun) bool { return r.id == id })
	}
	if i < 0 && agentID != "" {
		i = slices.IndexFunc(runs, func(r subRun) bool { return r.agentID == agentID })
	}
	if phase == "spawn" {
		d.spawnRun(k, runs, i, ts, id, agentID, body)
		return
	}
	d.finishRun(k, runs, i, ts, id, agentID, body)
}

func (d *Digest) spawnRun(k key, runs []subRun, i int, ts int64, id, agentID string, body map[string]any) {
	str := func(name string, max int) string { return clipRunes(body[name], max) }
	if i < 0 {
		if id == "" {
			return
		}
		runs = appendRun(runs, subRun{id: id, state: "running", startTS: ts})
		i = len(runs) - 1
	}
	r := &runs[i]
	// A finished run got there first: the spawn only fills the gaps it left.
	merge := mergeNonEmpty
	if r.state != "running" {
		merge = fillEmpty
	}
	merge(&r.agentID, agentID)
	merge(&r.label, str("label", labelMax))
	merge(&r.agent, str("agent", fieldMax))
	d.subs[k] = runs
}

func (d *Digest) finishRun(k key, runs []subRun, i int, ts int64, id, agentID string, body map[string]any) {
	state := "done"
	if outcome, _ := body["outcome"].(string); outcome == "error" || outcome == "aborted" {
		state = "failed"
	}
	if i < 0 {
		// A finish can reach the bus before its spawn: keep it finished, so the
		// late spawn only fills the fields it left empty.
		if id == "" {
			return
		}
		runs = appendRun(runs, subRun{id: id, agentID: agentID, state: state, startTS: ts, endTS: ts})
		d.subs[k] = runs
		return
	}
	if runs[i].state != "running" {
		return
	}
	runs[i].state, runs[i].endTS = state, ts
	mergeNonEmpty(&runs[i].agentID, agentID)
}

// appendRun adds r, first evicting the oldest finished run (else the oldest) once
// the worker is at the cap.
func appendRun(runs []subRun, r subRun) []subRun {
	if len(runs) < runsCap {
		return append(runs, r)
	}
	victim := max(slices.IndexFunc(runs, func(x subRun) bool { return x.state != "running" }), 0)
	return append(slices.Delete(runs, victim, victim+1), r)
}

// StageOfDetail maps a status detail to a phase name, or "" when unrecognized.
func StageOfDetail(detail string) string {
	s := strings.TrimSpace(strings.ToLower(detail))
	s = strings.TrimSpace(strings.TrimSuffix(s, " (auto)"))
	if s == "" {
		return ""
	}
	if rest, ok := strings.CutPrefix(s, "awaiting "); ok {
		fields := strings.Fields(strings.TrimSpace(rest))
		if len(fields) == 0 {
			return ""
		}
		return stageOfRole(strings.Trim(fields[0], ":;,.-"))
	}
	if strings.HasPrefix(s, "fast gate") {
		return "gate"
	}
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return ""
	}
	switch strings.TrimRight(fields[0], ":;,.-") {
	case "spec", "specifying":
		return "spec"
	case "plan", "planning":
		return "plan"
	case "execute", "executing", "implement", "implementing", "commit":
		return "execute"
	case "gate", "test", "testing", "tests", "verify", "verifying", "ci":
		return "gate"
	case "review", "reviewing":
		return "review"
	case "ship", "shipping", "deslop", "pr", "push":
		return "ship"
	default:
		return ""
	}
}

var ledgerItemRe = regexp.MustCompile(`^(\S+) (\w+)\(`)

var ledgerIDRe = regexp.MustCompile(`^[A-Za-z]+(\d+)-(\d+)$`)

// LedgerCount is the acceptance count of a pr_open ledger detail: done is the
// items passed or waived, total every item, with a range id (AC3-5) counting each
// of its numbers. ok is false when the detail holds no ledger item.
func LedgerCount(detail string) (done, total int, ok bool) {
	for item := range strings.SplitSeq(detail, "; ") {
		m := ledgerItemRe.FindStringSubmatch(strings.TrimSpace(item))
		if m == nil {
			continue
		}
		n := 1
		if r := ledgerIDRe.FindStringSubmatch(m[1]); r != nil {
			lo, _ := strconv.Atoi(r[1])
			hi, _ := strconv.Atoi(r[2])
			if hi >= lo {
				n = hi - lo + 1
			}
		}
		total += n
		if m[2] == "pass" || m[2] == "waived" {
			done += n
		}
	}
	return done, total, total > 0
}

func stageOfRole(role string) string {
	switch r := strings.ToLower(strings.TrimSpace(role)); r {
	case "spec-critic":
		return "spec"
	case "plan-critic":
		return "plan"
	case "reviewer", "refuter":
		return "review"
	default:
		if strings.HasSuffix(r, "-reviewer") {
			return "review"
		}
		return ""
	}
}

func stageOfSubagentName(name string) string {
	if i := strings.LastIndex(name, ":"); i >= 0 {
		name = name[i+1:]
	}
	if st := stageOfRole(name); st != "" {
		return st
	}
	switch name {
	case "execute", "execute-light", "execute-escalated":
		return "execute"
	case "test-runner":
		return "gate"
	default:
		return ""
	}
}

func stageOfSubagent(r subRun) string {
	if agent := strings.ToLower(strings.TrimSpace(r.agent)); agent != "" {
		if st := stageOfSubagentName(agent); st != "" {
			return st
		}
	}
	if fields := strings.Fields(strings.ToLower(r.label)); len(fields) > 0 {
		return stageOfSubagentName(strings.Trim(fields[0], ":;,.-"))
	}
	return ""
}

func mergeNonEmpty(dst *string, v string) {
	if v != "" {
		*dst = v
	}
}

func fillEmpty(dst *string, v string) {
	if *dst == "" {
		*dst = v
	}
}

func clipRunes(v any, n int) string {
	s, _ := v.(string)
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// bodyObject is the event body as an object, decoding it first when the bus
// carries it as a JSON-encoded string.
func bodyObject(v any) map[string]any {
	switch b := v.(type) {
	case map[string]any:
		return b
	case string:
		var m map[string]any
		if json.Unmarshal([]byte(b), &m) == nil {
			return m
		}
	}
	return map[string]any{}
}

func int64Field(v any) int64 {
	f, _ := v.(float64)
	return int64(f)
}
