package tmuxcards

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// Options are the window-scoped user options a worker's lead window carries, in
// the order the writer sets them. Their names are the contract with tmux-og.
var Options = []string{
	"@crew_phase", "@crew_phase_step", "@crew_ac", "@crew_model_short",
	"@crew_tier", "@crew_alert",
}

const SummaryOption = "@crew_summary"

type Row struct {
	Crew, Branch, State, Detail, Model, Tier string
	// Local is false for a worker on another host, which has no window here.
	Local bool
}

// Card is one worker's window values; an empty field is unset.
type Card struct {
	Phase, PhaseStep, AC, ModelShort, Tier, Alert string
}

func (c Card) Values() map[string]string {
	return map[string]string{
		"@crew_phase": c.Phase, "@crew_phase_step": c.PhaseStep, "@crew_ac": c.AC,
		"@crew_model_short": c.ModelShort, "@crew_tier": c.Tier, "@crew_alert": c.Alert,
	}
}

func (d *Digest) CardOf(r Row) Card {
	k := key{r.Crew, r.Branch}
	var c Card
	c.ModelShort = ModelShort(r.Model)
	c.Tier = TierShort(r.Tier)
	c.Phase, c.PhaseStep = d.phaseOf(k, r.State, r.Detail)
	if done, total, ok := LedgerCount(d.ledger[k]); ok {
		c.AC = fmt.Sprintf("%d/%d", done, total)
	}
	c.Alert = d.alertOf(k)
	return c
}

// phaseOf is the phase the card shows: the terminal state for a finished worker,
// else the current stage with its 1-based step. An empty phase is unset.
func (d *Digest) phaseOf(k key, state, detail string) (string, string) {
	if WordsOwnPhase(state) {
		return state, ""
	}
	idx := slices.Index(PhaseNames, d.lastStage(k, state, detail))
	if idx < 0 {
		return "", ""
	}
	return PhaseNames[idx], fmt.Sprintf("%d/%d", idx+1, len(PhaseNames))
}

// WordsOwnPhase reports the states the card words as its own phase, with no step:
// a finished worker's card says `done`, not the stage it last reached.
// `rosterrender.stampCards` reads this same list to decide which of its cuts an
// undrawn worker's card survives — a state added here gains a phase word and a
// card that outlives its row's liveness, so the two readings change together.
func WordsOwnPhase(state string) bool { return slices.Contains(terminalCardStates, state) }

var terminalCardStates = []string{"pr_open", "done", "failed"}

// lastStage is the dash's current stage: the newest stage mark, else the stage
// the detail names, else the newest subagent or role stage, whichever ran later.
func (d *Digest) lastStage(k key, state, detail string) string {
	if marks := d.stages[k]; len(marks) > 0 {
		return marks[len(marks)-1].name
	}
	last := ""
	if state == "working" {
		last = StageOfDetail(detail)
	}
	var subStage string
	var subTS int64
	for _, sub := range d.subs[k] {
		st := stageOfSubagent(sub)
		if st == "" {
			continue
		}
		if ts := max(sub.startTS, sub.endTS); subStage == "" || ts >= subTS {
			subStage, subTS = st, ts
		}
	}
	var roleStage, bestRole string
	var roleTS int64
	for rk, r := range d.roles {
		if rk.crew != k.crew || rk.branch != k.branch || r == nil {
			continue
		}
		st := stageOfRole(rk.role)
		if st == "" {
			continue
		}
		ts := max(r.ts, r.verdictTS)
		if roleStage == "" || ts > roleTS || (ts == roleTS && rk.role > bestRole) {
			bestRole, roleStage, roleTS = rk.role, st, ts
		}
	}
	if last != "" {
		return last
	}
	switch {
	case subStage != "" && (roleStage == "" || subTS >= roleTS):
		return subStage
	case roleStage != "":
		return roleStage
	}
	return ""
}

// alertOf is the alert class while the newest status row is blocked: a watchdog
// row's reserved prefix word, `sup` for a supervisor row, `ask` for the worker's
// own question.
func (d *Digest) alertOf(k key) string {
	st, ok := d.status[k]
	if !ok || st.State != "blocked" {
		return ""
	}
	switch st.Source {
	case "watchdog":
		word, _, found := strings.Cut(st.Detail, ":")
		if found && alertWordRe.MatchString(word) {
			return word
		}
		return ""
	case "sup":
		return "sup"
	default:
		return "ask"
	}
}

var alertWordRe = regexp.MustCompile(`\A[a-z]+\z`)

var familyWords = []string{"haiku", "sonnet", "opus", "fable", "neon", "hydrogen", "kimi", "grok"}

// vendorWords are the vendor names dropped from a model id that has no family
// word, when they lead its last path segment.
var vendorWords = []string{"deepseek", "qwen", "mistral", "meta", "llama", "moonshot", "glm"}

var modelTokenSplit = func(r rune) bool { return r == '-' || r == '/' || r == '.' || r == '_' }

// ModelShort is the model's family word, or for an id with none, its last path
// segment without a leading vendor word, clipped to ten cells.
func ModelShort(model string) string {
	if model == "" {
		return ""
	}
	for tok := range strings.FieldsFuncSeq(strings.ToLower(model), modelTokenSplit) {
		if slices.Contains(familyWords, tok) {
			return tok
		}
	}
	last := model[strings.LastIndex(model, "/")+1:]
	if vendor, rest, found := strings.Cut(last, "-"); found && slices.Contains(vendorWords, strings.ToLower(vendor)) {
		last = rest
	}
	if r := []rune(last); len(r) > 10 {
		last = string(r[:10])
	}
	// The id is bus text: anything outside plain id characters (tmux style markup,
	// control characters) would reach the status line, so it stays unset instead.
	if !modelShortRe.MatchString(last) {
		return ""
	}
	return last
}

var modelShortRe = regexp.MustCompile(`\A[A-Za-z0-9._-]+\z`)

// TierShort is the card's tier word; "" for a tier the card does not name.
func TierShort(tier string) string {
	switch tier {
	case "trivial":
		return "triv"
	case "standard":
		return "std"
	case "deep":
		return "deep"
	default:
		return ""
	}
}

type Hot struct {
	Engine string
	Pct    float64
}

// hotPct is the used share from which a budget window reaches the summary.
const hotPct = 85

const maxHot = 2

var liveStates = []string{"working", "blocked", "answered", "dispatched"}

// Summary is the dispatcher window's line: the live agents, the blocked ones and
// up to two budget windows at or past hotPct. "" when there is nothing to say.
func Summary(rows []Row, hot []Hot) string {
	agents, blocked := 0, 0
	for _, r := range rows {
		if slices.Contains(liveStates, r.State) {
			agents++
		}
		if r.State == "blocked" {
			blocked++
		}
	}
	var hots []Hot
	for _, h := range hot {
		if h.Pct >= hotPct {
			hots = append(hots, h)
		}
	}
	if agents == 0 && len(hots) == 0 {
		return ""
	}
	sort.SliceStable(hots, func(i, j int) bool { return hots[i].Pct > hots[j].Pct })
	parts := []string{fmt.Sprintf("%d agents", agents)}
	if blocked > 0 {
		parts = append(parts, fmt.Sprintf("%d blocked", blocked))
	}
	for _, h := range hots[:min(len(hots), maxHot)] {
		parts = append(parts, fmt.Sprintf("%s %d%%", h.Engine, int(math.Round(h.Pct))))
	}
	return strings.Join(parts, " · ")
}
