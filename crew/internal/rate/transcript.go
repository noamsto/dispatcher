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
	"sort"
	"strings"
	"time"
)

// deadGapMs is the shortest silence that counts as host-off: half an hour with
// neither a bus event nor a transcript line on the run.
const deadGapMs = 30 * 60 * 1000

// sessionRead is what one engine transcript says about its run: the advisor
// usage claude records, the session's token totals, and when it was active.
type sessionRead struct {
	advisor                           advisorUsage
	inputTokens, outputTokens         int
	cacheReadTokens, cacheWriteTokens int
	activity                          []int64 // unix ms
}

// claudeLine is one claude JSONL line. Every assistant line repeats the
// message's usage, so totals dedupe on (message.id, requestId).
type claudeLine struct {
	Type      string `json:"type"`
	RequestID string `json:"requestId"`
	Timestamp string `json:"timestamp"`
	Message   struct {
		ID    string `json:"id"`
		Model string `json:"model"`
		Usage struct {
			InputTokens              int `json:"input_tokens"`
			OutputTokens             int `json:"output_tokens"`
			CacheReadInputTokens     int `json:"cache_read_input_tokens"`
			CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
			Iterations               []struct {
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

// readClaudeSession parses a claude session transcript. The transcript is
// untrusted content, so a line of the wrong shape is skipped.
func readClaudeSession(path string) (sessionRead, bool) {
	f, err := os.Open(path)
	if err != nil {
		return sessionRead{}, false
	}
	defer func() { _ = f.Close() }()

	out := sessionRead{advisor: advisorUsage{cost: map[string]float64{}, leadModels: map[string]bool{}}}
	seen := map[string]bool{}
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		if bytes.Contains(line, []byte(`"assistant"`)) || bytes.Contains(line, []byte(`"cost-state"`)) {
			out.absorbClaude(line, seen)
		}
		if errors.Is(err, io.EOF) {
			return out, true
		}
		if err != nil {
			return sessionRead{}, false
		}
	}
}

// absorbClaude folds one line into the session: assistant turns contribute
// tokens (once per message) and activity, cost-state lines carry the advisor's
// last USD snapshot.
func (s *sessionRead) absorbClaude(line []byte, seen map[string]bool) {
	var l claudeLine
	if json.Unmarshal(line, &l) != nil {
		return
	}
	switch l.Type {
	case "assistant":
		if l.Message.Model != "" {
			s.advisor.leadModels[l.Message.Model] = true
		}
		if ts, ok := activityStamp(l.Timestamp); ok {
			s.activity = append(s.activity, ts)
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
			s.advisor.calls++
			s.advisor.inputTokens += it.InputTokens
			s.advisor.outputTokens += it.OutputTokens
			switch {
			case it.Model == "":
			case s.advisor.advisorModel == "":
				s.advisor.advisorModel = it.Model
			case s.advisor.advisorModel != it.Model:
				s.advisor.mixed = true
			}
		}
		s.inputTokens += l.Message.Usage.InputTokens
		s.outputTokens += l.Message.Usage.OutputTokens
		s.cacheReadTokens += l.Message.Usage.CacheReadInputTokens
		s.cacheWriteTokens += l.Message.Usage.CacheCreationInputTokens
	case "cost-state":
		s.advisor.hasCost = true
		s.advisor.cost = map[string]float64{}
		for model, mu := range l.ModelUsage {
			s.advisor.cost[model] = mu.CostUSD
		}
	}
}

// piLine is one pi JSONL line: an assistant message carries the turn's usage
// totals.
type piLine struct {
	Type      string `json:"type"`
	Timestamp string `json:"timestamp"`
	Message   struct {
		Role  string `json:"role"`
		Usage struct {
			Input      int `json:"input"`
			Output     int `json:"output"`
			CacheRead  int `json:"cacheRead"`
			CacheWrite int `json:"cacheWrite"`
		} `json:"usage"`
	} `json:"message"`
}

// readPiSession parses a pi session transcript: assistant messages carry one
// turn each, so no dedupe is needed.
func readPiSession(path string) (sessionRead, bool) {
	f, err := os.Open(path)
	if err != nil {
		return sessionRead{}, false
	}
	defer func() { _ = f.Close() }()

	var out sessionRead
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		if bytes.Contains(line, []byte(`"message"`)) {
			out.absorbPi(line)
		}
		if errors.Is(err, io.EOF) {
			return out, true
		}
		if err != nil {
			return sessionRead{}, false
		}
	}
}

func (s *sessionRead) absorbPi(line []byte) {
	var l piLine
	if json.Unmarshal(line, &l) != nil || l.Type != "message" || l.Message.Role != "assistant" {
		return
	}
	if ts, ok := activityStamp(l.Timestamp); ok {
		s.activity = append(s.activity, ts)
	}
	s.inputTokens += l.Message.Usage.Input
	s.outputTokens += l.Message.Usage.Output
	s.cacheReadTokens += l.Message.Usage.CacheRead
	s.cacheWriteTokens += l.Message.Usage.CacheWrite
}

func activityStamp(s string) (int64, bool) {
	if s == "" {
		return 0, false
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return 0, false
	}
	return t.UnixMilli(), true
}

// sessionReader is the transcript reader for an engine. nil means the engine's
// usage is unknown: no tokens and no gap subtraction, never a zero.
func sessionReader(engine string) func(string) (sessionRead, bool) {
	switch engine {
	case "claude":
		return readClaudeSession
	case "pi":
		return readPiSession
	}
	return nil
}

// piSessionsRoot lists the pi session roots in probe order. CREW_PI_SESSIONS
// overrides everything; otherwise the dispatcher worker dir is searched before
// the ambient ones, so a worker's session wins over a same-named ambient one.
func piSessionsRoot(getenv func(string) string) []string {
	if r := getenv("CREW_PI_SESSIONS"); r != "" {
		return []string{r}
	}
	home := getenv("HOME")
	var roots []string
	seen := map[string]bool{}
	add := func(r string) {
		if r == "" || seen[r] {
			return
		}
		seen[r] = true
		roots = append(roots, r)
	}
	if home != "" {
		add(filepath.Join(home, ".pi", "dispatcher-worker", "sessions"))
	}
	if d := getenv("PI_CODING_AGENT_DIR"); d != "" {
		add(filepath.Join(d, "sessions"))
	}
	if home != "" {
		add(filepath.Join(home, ".pi", "agent", "sessions"))
	}
	return roots
}

// piSessionIndex maps every session id under the pi roots to its transcript,
// so a sweep walks the roots once instead of once per record. The sid is the
// basename suffix after the last underscore (<session file>_<sid>.jsonl); a
// name that is not a valid sid is ignored.
func piSessionIndex(roots []string) map[string]string {
	idx := map[string]string{}
	for _, root := range roots {
		_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil // an unreadable subtree's sessions are unknown
			}
			if d.IsDir() || !strings.HasSuffix(d.Name(), ".jsonl") {
				return nil
			}
			stem := strings.TrimSuffix(d.Name(), ".jsonl")
			i := strings.LastIndex(stem, "_")
			if i < 0 {
				return nil
			}
			sid := stem[i+1:]
			if !sessionIDPattern.MatchString(sid) {
				return nil
			}
			if _, ok := idx[sid]; !ok {
				idx[sid] = path
			}
			return nil
		})
	}
	return idx
}

// findEngineSession locates a run's session for its engine: claude transcript
// trees by sid, pi through the sweep's index.
func findEngineSession(engine, claudeRoot string, piIndex map[string]string, sid string) (string, bool) {
	switch engine {
	case "claude":
		return findTranscript(claudeRoot, sid)
	case "pi":
		path, ok := piIndex[sid]
		return path, ok
	}
	return "", false
}

// measureRuns replaces each run's transcript-derived unknowns: token totals,
// the dead-gap-adjusted wall clock, and the advisor usage. A run whose engine
// has no reader, whose transcript is missing, or that has no session at all
// keeps the fold's values — unknown never deflates a real run.
func measureRuns(records any, raws []any, getenv func(string) string) {
	claudeRoot := transcriptRoot(getenv)
	piIndex := piSessionIndex(piSessionsRoot(getenv))
	recs, _ := records.([]any)
	for _, r := range recs {
		rec, _ := r.(map[string]any)
		sids := runSessions(rec, raws)
		if len(sids) == 0 {
			continue
		}
		engine := fieldText(rec, "engine")
		reader := sessionReader(engine)
		if reader == nil {
			continue
		}
		var reads []sessionRead
		subagents := map[string]bool{}
		subagentsUnknown := false
		allRead := true
		for _, sid := range sids {
			path, ok := findEngineSession(engine, claudeRoot, piIndex, sid)
			if !ok {
				allRead = false
				break
			}
			sr, ok := reader(path)
			if !ok {
				allRead = false
				break
			}
			reads = append(reads, sr)
			if engine == "claude" {
				sub, ok := subagentModels(path)
				subagentsUnknown = subagentsUnknown || !ok
				maps.Copy(subagents, sub)
			}
		}
		if !allRead || len(reads) != len(sids) {
			continue
		}

		var input, output, cacheRead, cacheWrite int
		var activity []int64
		advisorSessions := make([]advisorUsage, 0, len(reads))
		for _, sr := range reads {
			input += sr.inputTokens
			output += sr.outputTokens
			cacheRead += sr.cacheReadTokens
			cacheWrite += sr.cacheWriteTokens
			activity = append(activity, sr.activity...)
			advisorSessions = append(advisorSessions, sr.advisor)
		}
		rec["token_input"] = input
		rec["token_output"] = output
		rec["token_cache_read"] = cacheRead
		rec["token_cache_write"] = cacheWrite

		if rec["advisor_burn"] == "unmeasured" && rec["outcome"] != "running" {
			applyAdvisorUsage(rec, pool(advisorSessions, subagents, subagentsUnknown))
		}

		adjustRunWall(rec, raws, activity)
	}
}

// adjustRunWall subtracts every >30 min silence between the run's t0 and its
// raw wall clock. Activity is the bus events on the run's branch, the
// transcripts' timestamps, and the endpoints themselves.
func adjustRunWall(rec map[string]any, raws []any, transcript []int64) {
	t0, t0OK := asFloat(rec["t0_ms"])
	raw, rawOK := asFloat(rec["wall_clock_raw_ms"])
	if !t0OK || !rawOK {
		return
	}
	start, end := t0, t0+raw
	points := []int64{int64(start), int64(end)}
	for _, ts := range transcript {
		if ts >= int64(start) && ts <= int64(end) {
			points = append(points, ts)
		}
	}
	branch := fieldText(rec, "branch")
	for _, ev := range raws {
		var evBranch string
		// dispatch/relaunch/resume carry the branch; status/msg rows carry only
		// `from`, which records.jq's $byb derives the branch from.
		switch fieldText(ev, "kind") {
		case "dispatch", "relaunch", "resume":
			evBranch = fieldText(ev, "branch")
		default:
			evBranch = branchFrom(fieldText(ev, "from"))
		}
		if evBranch != branch {
			continue
		}
		ts, ok := asFloat(field(ev, "ts"))
		if !ok || ts < start || ts > end {
			continue
		}
		points = append(points, int64(ts))
	}
	sort.Slice(points, func(i, j int) bool { return points[i] < points[j] })
	uniq := points[:0]
	for i, p := range points {
		if i == 0 || p != points[i-1] {
			uniq = append(uniq, p)
		}
	}
	var dead int64
	for i := 1; i < len(uniq); i++ {
		if gap := uniq[i] - uniq[i-1]; gap > deadGapMs {
			dead += gap
		}
	}
	adjusted := raw - float64(dead)
	if adjusted < 0 {
		adjusted = 0
	}
	rec["wall_clock_raw_ms"] = raw
	rec["dead_gap_ms"] = float64(dead)
	rec["wall_clock_ms"] = adjusted
	if raw <= 0 {
		return
	}
	if proxy, ok := asFloat(rec["cost_proxy"]); ok {
		rec["cost_proxy"] = proxy * adjusted / raw
	}
}

// branchFrom is records.jq's `$byb` derivation for rows without a top-level
// branch: `from | ltrimstr("worker:") | sub("#[^#]*$";"")`.
func branchFrom(from string) string {
	b := strings.TrimPrefix(from, "worker:")
	if i := strings.LastIndex(b, "#"); i >= 0 {
		b = b[:i]
	}
	return b
}
