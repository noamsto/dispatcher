package rate

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"math"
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
	// hasUsage is set when the reader recognized usage-bearing content. An
	// empty transcript recognizes none, so its tokens stay unknown (absent),
	// never a zero that deflates the run.
	hasUsage bool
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

// readClaudeSession parses a claude session transcript in the run's half-open
// window [from, to) (unix ms). The transcript is untrusted content, so a line
// of the wrong shape is skipped; a torn line (invalid JSON) makes the whole
// read unknown rather than counting a partial usage.
func readClaudeSession(path string, from, to int64) (sessionRead, bool) {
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
		// A torn line anywhere makes the read unknown; the zero-length
		// ReadBytes at EOF is the file tail, not a line.
		if len(line) > 0 && !json.Valid(line) {
			return sessionRead{}, false
		}
		if bytes.Contains(line, []byte(`"assistant"`)) || bytes.Contains(line, []byte(`"cost-state"`)) {
			if !out.absorbClaude(line, seen, from, to) {
				return sessionRead{}, false
			}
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
// last USD snapshot. It reports false for a torn line.
func (s *sessionRead) absorbClaude(line []byte, seen map[string]bool, from, to int64) bool {
	var l claudeLine
	if json.Unmarshal(line, &l) != nil {
		return true // well-formed JSON of the wrong shape: skipped
	}
	switch l.Type {
	case "assistant":
		if l.Message.Model != "" {
			s.advisor.leadModels[l.Message.Model] = true
		}
		ts, tsOK := activityStamp(l.Timestamp)
		if tsOK {
			s.activity = append(s.activity, ts)
		}
		// A line without a timestamp cannot be placed, so it counts in every
		// window; the range check runs before the dedupe so an out-of-window
		// first occurrence cannot mask an in-window repeat of the same message.
		if tsOK && (ts < from || ts >= to) {
			return true
		}
		// Only usage that falls in the run's window marks the read as measured;
		// an out-of-window (or empty) transcript leaves tokens unknown and must
		// not subtract a dead gap.
		s.hasUsage = true
		key := l.Message.ID + "/" + l.RequestID
		if seen[key] {
			return true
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
	return true
}

// piUsage is a pi usage object, in the same keys for an assistant turn's
// message and an entry-level usage/compaction/branch_summary entry.
type piUsage struct {
	Input      int `json:"input"`
	Output     int `json:"output"`
	CacheRead  int `json:"cacheRead"`
	CacheWrite int `json:"cacheWrite"`
}

// piLine is one pi JSONL line: an assistant message carries the turn's usage
// under Message, an entry-level object carries it at the top level.
type piLine struct {
	Type      string  `json:"type"`
	Timestamp string  `json:"timestamp"`
	Usage     piUsage `json:"usage"`
	Message   struct {
		Role  string  `json:"role"`
		Usage piUsage `json:"usage"`
	} `json:"message"`
}

// readPiSession parses a pi session transcript in the run's half-open window
// [from, to) (unix ms): assistant messages carry one turn each, so no dedupe is
// needed. A torn line makes the whole read unknown.
func readPiSession(path string, from, to int64) (sessionRead, bool) {
	f, err := os.Open(path)
	if err != nil {
		return sessionRead{}, false
	}
	defer func() { _ = f.Close() }()

	var out sessionRead
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		// A torn line anywhere makes the read unknown.
		if len(line) > 0 && !json.Valid(line) {
			return sessionRead{}, false
		}
		if bytes.Contains(line, []byte(`"message"`)) || bytes.Contains(line, []byte(`"usage"`)) {
			if !out.absorbPi(line, from, to) {
				return sessionRead{}, false
			}
		}
		if errors.Is(err, io.EOF) {
			return out, true
		}
		if err != nil {
			return sessionRead{}, false
		}
	}
}

// absorbPi folds one pi line: an assistant message contributes its turn, a
// usage-bearing entry contributes its top-level usage object. It reports false
// for a torn line.
func (s *sessionRead) absorbPi(line []byte, from, to int64) bool {
	var l piLine
	if json.Unmarshal(line, &l) != nil {
		return true // well-formed JSON of the wrong shape: skipped
	}
	var usage piUsage
	switch {
	case l.Type == "message" && l.Message.Role == "assistant":
		usage = l.Message.Usage
	case l.Type == "usage" || l.Type == "compaction" || l.Type == "branch_summary":
		usage = l.Usage
	default:
		return true
	}
	ts, tsOK := activityStamp(l.Timestamp)
	if tsOK {
		s.activity = append(s.activity, ts)
	}
	if tsOK && (ts < from || ts >= to) {
		return true
	}
	// Only usage inside the run's window marks the read as measured; an
	// out-of-window (or empty) transcript leaves tokens unknown and must not
	// subtract a dead gap.
	s.hasUsage = true
	s.inputTokens += usage.Input
	s.outputTokens += usage.Output
	s.cacheReadTokens += usage.CacheRead
	s.cacheWriteTokens += usage.CacheWrite
	return true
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
func sessionReader(engine string) func(string, int64, int64) (sessionRead, bool) {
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
			// A symlink (or any non-regular entry) names a path elsewhere; only a
			// real transcript in the root may be indexed.
			if !d.Type().IsRegular() {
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

// claudeSubagentTranscripts lists a claude session's subagent transcripts:
// the *.jsonl files in <stem>/subagents, the directory claude writes beside the
// lead transcript (os.ReadDir returns them name-sorted). A session with no such
// directory has no subagents to read, which is not a failure. A directory that
// exists but cannot be listed, or that holds a non-regular *.jsonl entry, is a
// failure: the run's usage is then incomplete, and a symlink is never followed
// out of the transcript tree.
func claudeSubagentTranscripts(transcript string) ([]string, bool) {
	dir := filepath.Join(strings.TrimSuffix(transcript, ".jsonl"), "subagents")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, true
	}
	if err != nil {
		return nil, false
	}
	var paths []string
	for _, e := range entries {
		if filepath.Ext(e.Name()) != ".jsonl" {
			continue
		}
		// DirEntry.Type is lstat-based: only a real transcript in the directory
		// may be read, so a symlinked or directory-shaped entry fails the read
		// closed rather than counting what it points at.
		if !e.Type().IsRegular() {
			return nil, false
		}
		paths = append(paths, filepath.Join(dir, e.Name()))
	}
	return paths, true
}

// tokensFinal reports that a run's stored totals cannot move, so its
// transcripts need not be parsed again. All three must hold: the stored row
// carries totals under the current definition (token_src names it, so rows
// written before subagents were counted re-measure once); the run is terminal;
// and the stored window equals the folded one, so a run that just finished or
// whose window grew is measured again (its dead gap is taken only then).
func tokensFinal(rec, stored map[string]any) bool {
	if stored == nil {
		return false
	}
	if _, ok := stored["token_input"]; !ok {
		return false
	}
	if _, ok := stored["token_src"]; !ok {
		return false
	}
	switch fieldText(stored, "terminal_state") {
	case "done", "failed":
	default:
		switch fieldText(stored, "outcome") {
		case "done", "failed", "merged":
		default:
			return false
		}
	}
	// An unbounded window (no raw clock) can still gain turns, whatever the
	// outcome label says.
	if _, ok := asFloat(stored["wall_clock_raw_ms"]); !ok {
		return false
	}
	for _, k := range []string{"wall_clock_raw_ms", "window_end_ms"} {
		a, aok := asFloat(stored[k])
		b, bok := asFloat(rec[k])
		if aok != bok || a != b {
			return false
		}
	}
	return true
}

// carryMeasured copies a final run's stored measurement into the fresh record
// and re-derives the gap-dependent fields from the fresh fold, so a changed
// burn table still reprices cost_proxy (merge.jq's vanished-transcript restore
// would otherwise carry the stored, stale price). An advised run's stored
// advisor share is not repriced: it is restored as measured.
func carryMeasured(rec, stored map[string]any) {
	for k, v := range stored {
		if strings.HasPrefix(k, "token_") {
			rec[k] = v
		}
	}
	raw, rawOK := asFloat(rec["wall_clock_raw_ms"])
	dead, deadOK := asFloat(stored["dead_gap_ms"])
	if rawOK && deadOK {
		applyDeadGap(rec, raw, dead)
	}
}

// measureRuns replaces each run's transcript-derived unknowns: token totals,
// the dead-gap-adjusted wall clock, and the advisor usage. A run whose engine
// has no reader, whose transcript is missing, or that has no session at all
// keeps the fold's values — unknown never deflates a real run.
func measureRuns(records any, raws []any, stored []any, getenv func(string) string) {
	claudeRoot := transcriptRoot(getenv)
	piIndex := piSessionIndex(piSessionsRoot(getenv))
	storedByRun := map[string]map[string]any{}
	for _, row := range stored {
		if m, ok := row.(map[string]any); ok {
			storedByRun[fieldText(m, "run_id")] = m
		}
	}
	recs, _ := records.([]any)
	for _, r := range recs {
		rec, _ := r.(map[string]any)
		if prior := storedByRun[fieldText(rec, "run_id")]; tokensFinal(rec, prior) {
			carryMeasured(rec, prior)
			continue
		}
		sids := runSessions(rec, raws)
		if len(sids) == 0 {
			continue
		}
		engine := fieldText(rec, "engine")
		reader := sessionReader(engine)
		if reader == nil {
			continue
		}
		// Bind usage to the run's window: [t0, t0+raw). A missing raw clock is
		// unbounded, so no timestamped line is excluded.
		t0, _ := asFloat(rec["t0_ms"])
		from := int64(t0)
		to := int64(math.MaxInt64)
		if raw, ok := asFloat(rec["wall_clock_raw_ms"]); ok {
			to = from + int64(raw)
		}
		// A superseded run shares its engine_session with the later dispatch;
		// bound the window at the run's own next dispatch so it cannot read the
		// later run's turns.
		if end, ok := asFloat(rec["window_end_ms"]); ok && int64(end) < to {
			to = int64(end)
		}
		var reads []sessionRead
		// subReads is the run's subagent transcripts, read through the same
		// window. They feed the token sums, the activity and the subagent model
		// set only: a subagent's cost-state line is its own session's, so pooling
		// it would move the advisor's USD off the lead's numbers.
		var subReads []sessionRead
		subagents := map[string]bool{}
		subagentsUnknown := false
		// subagentsRead marks that at least one subagent transcript was read, so
		// the row can say which definition its totals hold.
		subagentsRead := false
		// allRead is the lead transcripts, which is what gates the advisor
		// measurement; tokensRead is leads plus subagents, since one unreadable
		// subagent file leaves the token totals incomplete. The two are separate
		// so a subagent problem costs the tokens and nothing else.
		allRead, tokensRead := true, true
		for _, sid := range sids {
			path, ok := findEngineSession(engine, claudeRoot, piIndex, sid)
			if !ok {
				allRead = false
				break
			}
			sr, ok := reader(path, from, to)
			if !ok {
				allRead = false
				break
			}
			reads = append(reads, sr)
			if engine == "claude" {
				subs, listed := claudeSubagentTranscripts(path)
				if !listed {
					subagentsUnknown, tokensRead = true, false
					continue
				}
				for _, subPath := range subs {
					subRead, ok := readClaudeSession(subPath, from, to)
					if !ok {
						subagentsUnknown, tokensRead = true, false
						continue
					}
					subReads = append(subReads, subRead)
					subagentsRead = true
					maps.Copy(subagents, subRead.advisor.leadModels)
				}
			}
		}
		if !allRead || len(reads) != len(sids) {
			continue
		}

		var input, output, cacheRead, cacheWrite int
		var activity []int64
		hasUsage := false
		advisorSessions := make([]advisorUsage, 0, len(reads))
		for _, sr := range reads {
			input += sr.inputTokens
			output += sr.outputTokens
			cacheRead += sr.cacheReadTokens
			cacheWrite += sr.cacheWriteTokens
			activity = append(activity, sr.activity...)
			hasUsage = hasUsage || sr.hasUsage
			advisorSessions = append(advisorSessions, sr.advisor)
		}
		for _, sr := range subReads {
			input += sr.inputTokens
			output += sr.outputTokens
			cacheRead += sr.cacheReadTokens
			cacheWrite += sr.cacheWriteTokens
			activity = append(activity, sr.activity...)
			hasUsage = hasUsage || sr.hasUsage
		}
		// An empty or fully out-of-window transcript recognized no usage: its
		// tokens stay absent, never a zero, and it must not subtract a dead gap
		// either. An unreadable subagent transcript is unknown the same way: no
		// partial sum, and no gap subtracted from an incomplete activity set.
		if hasUsage && tokensRead {
			rec["token_input"] = input
			rec["token_output"] = output
			rec["token_cache_read"] = cacheRead
			rec["token_cache_write"] = cacheWrite
			// The four totals mean lead+subagent only when the subagents were
			// there to read; a later reader must be able to tell the two apart.
			if subagentsRead {
				rec["token_src"] = "lead+sub"
			} else {
				rec["token_src"] = "lead"
			}
			adjustRunWall(rec, raws, activity)
		}

		if rec["advisor_burn"] == "unmeasured" && rec["outcome"] != "running" {
			applyAdvisorUsage(rec, pool(advisorSessions, subagents, subagentsUnknown))
		}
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
	applyDeadGap(rec, raw, float64(dead))
}

// applyDeadGap stamps the dead gap and re-derives the wall clock and the
// cost proxy from the freshly folded values.
func applyDeadGap(rec map[string]any, raw, dead float64) {
	adjusted := raw - dead
	if adjusted < 0 {
		adjusted = 0
	}
	rec["wall_clock_raw_ms"] = raw
	rec["dead_gap_ms"] = dead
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
