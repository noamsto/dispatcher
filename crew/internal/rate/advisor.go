package rate

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

var sessionIDPattern = regexp.MustCompile(`^[A-Za-z0-9-]+$`)

// advisorUsage is what one claude transcript says about its advisor.
type advisorUsage struct {
	calls, inputTokens, outputTokens int
	advisorModel                     string
	cost                             map[string]float64 // last cost-state, model id -> USD
	leadModels                       map[string]bool    // every model the main transcript's assistant turns ran on
	hasCost                          bool               // the transcript carried a cost-state line
	mixed                            bool               // the advisor model changed within the session
}

type transcriptLine struct {
	Type      string `json:"type"`
	RequestID string `json:"requestId"`
	Message   struct {
		ID    string `json:"id"`
		Model string `json:"model"`
		Usage struct {
			Iterations []struct {
				Type         string `json:"type"`
				Model        string `json:"model"`
				InputTokens  int    `json:"input_tokens"`
				OutputTokens int    `json:"output_tokens"`
			} `json:"iterations"`
		} `json:"usage"`
	} `json:"message"`
	ModelUsage map[string]struct {
		CostUSD float64 `json:"costUSD"`
	} `json:"modelUsage"`
}

// readAdvisorUsage parses only the advisor iterations and the cost-state line;
// the transcript is untrusted content, so a line of the wrong shape is skipped.
func readAdvisorUsage(path string) (advisorUsage, bool) {
	f, err := os.Open(path)
	if err != nil {
		return advisorUsage{}, false
	}
	defer func() { _ = f.Close() }()

	u := advisorUsage{cost: map[string]float64{}, leadModels: map[string]bool{}}
	seen := map[string]bool{}
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		if bytes.Contains(line, []byte(`"assistant"`)) || bytes.Contains(line, []byte(`"cost-state"`)) {
			u.absorb(line, seen)
		}
		if errors.Is(err, io.EOF) {
			return u, true
		}
		if err != nil {
			return advisorUsage{}, false
		}
	}
}

// absorb counts each (message id, request id) once: claude writes one line per
// content block and every line repeats the message's usage.
func (u *advisorUsage) absorb(line []byte, seen map[string]bool) {
	var l transcriptLine
	if json.Unmarshal(line, &l) != nil {
		return
	}
	switch l.Type {
	case "assistant":
		if l.Message.Model != "" {
			u.leadModels[l.Message.Model] = true
		}
		key := l.Message.ID + "/" + l.RequestID
		if seen[key] {
			return
		}
		seen[key] = true
		for _, it := range l.Message.Usage.Iterations {
			if it.Type != "advisor_message" {
				continue
			}
			u.calls++
			u.inputTokens += it.InputTokens
			u.outputTokens += it.OutputTokens
			switch {
			case it.Model == "":
			case u.advisorModel == "":
				u.advisorModel = it.Model
			case u.advisorModel != it.Model:
				u.mixed = true
			}
		}
	case "cost-state":
		u.hasCost = true
		u.cost = map[string]float64{}
		for model, mu := range l.ModelUsage {
			u.cost[model] = mu.CostUSD
		}
	}
}

type subagentLine struct {
	Type    string `json:"type"`
	Message struct {
		Model string `json:"model"`
	} `json:"message"`
}

// subagentModels is the set of models the session's subagents ran on, from
// <projectdir>/<sid>/subagents/*.jsonl. A subagents dir that exists but cannot
// be read in full reports !ok: its models are unknown.
func subagentModels(transcript string) (map[string]bool, bool) {
	dir := filepath.Join(strings.TrimSuffix(transcript, ".jsonl"), "subagents")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, true
	}
	if err != nil {
		return nil, false
	}
	models := map[string]bool{}
	for _, e := range entries {
		if filepath.Ext(e.Name()) != ".jsonl" {
			continue
		}
		if !readSubagentModels(filepath.Join(dir, e.Name()), models) {
			return nil, false
		}
	}
	return models, true
}

func readSubagentModels(path string, models map[string]bool) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		var l subagentLine
		if json.Unmarshal(line, &l) == nil && l.Type == "assistant" && l.Message.Model != "" {
			models[l.Message.Model] = true
		}
		if errors.Is(err, io.EOF) {
			return true
		}
		if err != nil {
			return false
		}
	}
}

// findTranscript looks for <root>/<project>/<sid>.jsonl; the sid comes off the
// bus, so it must not be able to leave root.
func findTranscript(root, sid string) (string, bool) {
	if root == "" || !sessionIDPattern.MatchString(sid) {
		return "", false
	}
	dirs, err := os.ReadDir(root)
	if err != nil {
		return "", false
	}
	for _, d := range dirs {
		p := filepath.Join(root, d.Name(), sid+".jsonl")
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
			return p, true
		}
	}
	return "", false
}

func transcriptRoot(getenv func(string) string) string {
	if r := getenv("CREW_CLAUDE_PROJECTS"); r != "" {
		return r
	}
	if home := getenv("HOME"); home != "" {
		return filepath.Join(home, ".claude", "projects")
	}
	return ""
}

// runSessions lists the engine sessions the run's branch used inside its
// window: the dispatch plus any relaunch or resume.
func runSessions(rec map[string]any, raws []any) []string {
	t0, _ := asFloat(rec["t0_ms"])
	end, bounded := asFloat(rec["window_end_ms"])
	var sids []string
	seen := map[string]bool{}
	for _, ev := range raws {
		switch fieldText(ev, "kind") {
		case "dispatch", "relaunch", "resume":
		default:
			continue
		}
		ts, _ := asFloat(field(ev, "ts"))
		sid := fieldText(ev, "engine_session")
		if fieldText(ev, "branch") != rec["branch"] || ts < t0 || (bounded && ts >= end) || sid == "" || seen[sid] {
			continue
		}
		seen[sid] = true
		sids = append(sids, sid)
	}
	return sids
}

// advisorRun is the usage pooled over a run's sessions. costed is set only when
// the advisor's USD can be attributed to the advisor alone.
type advisorRun struct {
	calls, inputTokens, outputTokens int
	advisorModel                     string
	advisorUSD, leadUSD              float64
	costed                           bool
}

// pool folds the sessions into one run. The cost-state is session-wide, so
// cost is attributable only when every session agrees on the advisor's model
// and no session (lead or subagent) ran on it.
func pool(sessions []advisorUsage, subagents map[string]bool, subagentsUnknown bool) advisorRun {
	var run advisorRun
	attributable := !subagentsUnknown
	for _, u := range sessions {
		run.calls += u.calls
		run.inputTokens += u.inputTokens
		run.outputTokens += u.outputTokens
		if !u.hasCost || u.mixed {
			attributable = false
		}
		switch {
		case u.advisorModel == "":
		case run.advisorModel == "":
			run.advisorModel = u.advisorModel
		case run.advisorModel != u.advisorModel:
			attributable = false
		}
	}
	if run.advisorModel == "" {
		return run
	}
	if subagents[run.advisorModel] {
		attributable = false
	}
	haveAdvisorCost := false
	for _, u := range sessions {
		if u.leadModels[run.advisorModel] {
			attributable = false
		}
		usd, ok := u.cost[run.advisorModel]
		haveAdvisorCost = haveAdvisorCost || ok
		run.advisorUSD += usd
		// The dispatch row holds an alias, which never matches a full id, so
		// the lead is whatever else the transcript billed.
		for _, m := range slices.Sorted(maps.Keys(u.cost)) {
			if m != run.advisorModel {
				run.leadUSD += u.cost[m]
			}
		}
	}
	run.costed = attributable && haveAdvisorCost && run.leadUSD > 0
	return run
}

// measureAdvisor replaces "unmeasured" on advised runs with the usage read from
// their claude transcripts. A run with any session lacking a readable
// transcript stays unmeasured, so a merge carries an earlier full measurement.
func measureAdvisor(records any, raws []any, getenv func(string) string) {
	root := transcriptRoot(getenv)
	recs, _ := records.([]any)
	for _, r := range recs {
		rec, _ := r.(map[string]any)
		if rec["advisor_burn"] != "unmeasured" || rec["outcome"] == "running" {
			continue
		}
		sids := runSessions(rec, raws)
		if len(sids) == 0 {
			continue
		}
		var sessions []advisorUsage
		subagents := map[string]bool{}
		unknown := false
		for _, sid := range sids {
			path, ok := findTranscript(root, sid)
			if !ok {
				break
			}
			u, ok := readAdvisorUsage(path)
			if !ok {
				break
			}
			sessions = append(sessions, u)
			sub, ok := subagentModels(path)
			unknown = unknown || !ok
			maps.Copy(subagents, sub)
		}
		if len(sessions) == len(sids) {
			applyAdvisorUsage(rec, pool(sessions, subagents, unknown))
		}
	}
}

func applyAdvisorUsage(rec map[string]any, u advisorRun) {
	rec["advisor_calls"] = u.calls
	rec["advisor_input_tokens"] = u.inputTokens
	rec["advisor_output_tokens"] = u.outputTokens
	rec["advisor_model"] = nil
	rec["advisor_cost_usd"] = nil
	rec["advisor_burn"] = "partial"
	if u.calls == 0 {
		rec["advisor_cost_usd"] = 0.0
		rec["advisor_burn"] = "measured"
		return
	}
	rec["advisor_model"] = u.advisorModel
	if !u.costed {
		return
	}
	rec["advisor_cost_usd"] = u.advisorUSD
	proxy, ok := asFloat(rec["cost_proxy"])
	if !ok {
		return
	}
	// Scale the advisor's USD into the proxy's class-weighted unit by the
	// lead's proxy-per-USD from the same transcripts.
	share := u.advisorUSD * proxy / u.leadUSD
	rec["advisor_cost_proxy"] = share
	rec["cost_proxy"] = proxy + share
	rec["advisor_burn"] = "measured"
}
