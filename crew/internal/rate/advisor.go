package rate

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
)

var sessionIDPattern = regexp.MustCompile(`^[A-Za-z0-9-]+$`)

// advisorUsage is what one claude transcript says about its advisor.
type advisorUsage struct {
	calls, inputTokens, outputTokens int
	advisorModel                     string
	cost                             map[string]float64 // last cost-state, model id -> USD
}

type transcriptLine struct {
	Type    string `json:"type"`
	Message struct {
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

	u := advisorUsage{cost: map[string]float64{}}
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		if bytes.Contains(line, []byte("advisor_message")) || bytes.Contains(line, []byte(`"cost-state"`)) {
			u.absorb(line)
		}
		if errors.Is(err, io.EOF) {
			return u, true
		}
		if err != nil {
			return advisorUsage{}, false
		}
	}
}

func (u *advisorUsage) absorb(line []byte) {
	var l transcriptLine
	if json.Unmarshal(line, &l) != nil {
		return
	}
	switch l.Type {
	case "assistant":
		for _, it := range l.Message.Usage.Iterations {
			if it.Type != "advisor_message" {
				continue
			}
			u.calls++
			u.inputTokens += it.InputTokens
			u.outputTokens += it.OutputTokens
			if u.advisorModel == "" {
				u.advisorModel = it.Model
			}
		}
	case "cost-state":
		u.cost = map[string]float64{}
		for model, mu := range l.ModelUsage {
			u.cost[model] = mu.CostUSD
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

// measureAdvisor replaces "unmeasured" on advised runs with the usage read from
// their claude transcripts. A run with no readable transcript stays unmeasured.
func measureAdvisor(records any, raws []any, getenv func(string) string) {
	root := transcriptRoot(getenv)
	recs, _ := records.([]any)
	for _, r := range recs {
		rec, _ := r.(map[string]any)
		if rec["advisor_burn"] != "unmeasured" || rec["outcome"] == "running" {
			continue
		}
		var total advisorUsage
		total.cost = map[string]float64{}
		readable := false
		for _, sid := range runSessions(rec, raws) {
			path, ok := findTranscript(root, sid)
			if !ok {
				continue
			}
			u, ok := readAdvisorUsage(path)
			if !ok {
				continue
			}
			readable = true
			total.calls += u.calls
			total.inputTokens += u.inputTokens
			total.outputTokens += u.outputTokens
			if total.advisorModel == "" {
				total.advisorModel = u.advisorModel
			}
			for m, c := range u.cost {
				total.cost[m] += c
			}
		}
		if readable {
			applyAdvisorUsage(rec, total)
		}
	}
}

func applyAdvisorUsage(rec map[string]any, u advisorUsage) {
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

	// Lead cost comes from the transcript's other models: the dispatch row
	// holds an alias, which never matches a full id.
	advisorUSD, ok := u.cost[u.advisorModel]
	leadUSD := 0.0
	for m, c := range u.cost {
		if m != u.advisorModel {
			leadUSD += c
		}
	}
	if !ok || leadUSD <= 0 {
		return
	}
	rec["advisor_cost_usd"] = advisorUSD
	proxy, ok := asFloat(rec["cost_proxy"])
	if !ok {
		return
	}
	// Scale the advisor's USD into the proxy's class-weighted unit by the
	// lead's proxy-per-USD from the same transcript.
	rec["cost_proxy"] = proxy + advisorUSD*proxy/leadUSD
	rec["advisor_burn"] = "measured"
}
