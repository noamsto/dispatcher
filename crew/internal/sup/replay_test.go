package sup

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/sup/claude"
	"github.com/noamsto/dispatcher/crew/internal/sup/event"
	"github.com/noamsto/dispatcher/crew/internal/sup/parity"
	"github.com/noamsto/dispatcher/crew/internal/sup/pi"
)

const (
	replayFileEnv   = "SUP_TEST_REPLAY_FILE"
	replayRecordEnv = "SUP_TEST_REPLAY_RECORD"
	replayReplyWait = 2 * time.Second
)

type replayRec struct {
	Dir   string          `json:"dir"`
	Frame json.RawMessage `json:"frame"`
}

type replayInFrame struct {
	Type      string `json:"type"`
	RequestID string `json:"request_id"`
	ID        string `json:"id"`
	Method    string `json:"method"`
	Title     string `json:"title"`
	Request   struct {
		Subtype string `json:"subtype"`
	} `json:"request"`
}

// replayRequestID is the id of an engine frame the supervisor must answer.
func replayRequestID(f replayInFrame) string {
	switch f.Type {
	case "control_request":
		return f.RequestID
	case "extension_ui_request":
		switch f.Method {
		case "select", "confirm", "input", "editor":
			return f.ID
		}
	}
	return ""
}

// TestHelperReplay is a re-exec helper, not a test: it plays the engine side
// of the transcript named by replayFileEnv. Each in frame goes to stdout in
// order; after an engine request it waits for the supervisor's stdin line
// naming the request id. Every supervisor line is appended to replayRecordEnv.
func TestHelperReplay(t *testing.T) {
	path := os.Getenv(replayFileEnv)
	if path == "" {
		t.Skip("helper process only")
	}
	if err := replayPlay(path, os.Getenv(replayRecordEnv)); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func replayPlay(path, record string) error {
	in, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	rf, err := os.OpenFile(record, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = rf.Close() }()

	var (
		mu    sync.Mutex
		lines []string
		eof   bool
	)
	write := func(s string) {
		mu.Lock()
		defer mu.Unlock()
		_, _ = rf.WriteString(s + "\n")
	}
	go func() {
		br := bufio.NewReaderSize(os.Stdin, 1<<20)
		for {
			line, err := br.ReadString('\n')
			if line = strings.TrimSpace(line); line != "" {
				write(line)
				mu.Lock()
				lines = append(lines, line)
				mu.Unlock()
			}
			if err != nil {
				mu.Lock()
				eof = true
				mu.Unlock()
				return
			}
		}
	}()
	// seen reports whether a supervisor line names id, and whether stdin ended.
	seen := func(id string) (found, ended bool) {
		mu.Lock()
		defer mu.Unlock()
		for _, l := range lines {
			if strings.Contains(l, id) {
				return true, eof
			}
		}
		return false, eof
	}

	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var rec replayRec
		if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
			return err
		}
		if rec.Dir != "in" {
			continue
		}
		var buf bytes.Buffer
		if err := json.Compact(&buf, rec.Frame); err != nil {
			return err
		}
		buf.WriteByte('\n')
		if _, err := os.Stdout.Write(buf.Bytes()); err != nil {
			return nil // the supervisor is gone
		}
		var f replayInFrame
		_ = json.Unmarshal(rec.Frame, &f)
		id := replayRequestID(f)
		if id == "" {
			continue
		}
		deadline := time.Now().Add(replayReplyWait)
		for {
			found, ended := seen(id)
			if found || ended {
				break
			}
			if time.Now().After(deadline) {
				write(`{"replay_timeout":"` + id + `"}`)
				break
			}
			time.Sleep(2 * time.Millisecond)
		}
	}
	return sc.Err()
}

// replayExpect is one engine request in a transcript and the answer shape the
// supervisor owes it.
type replayExpect struct {
	id   string
	kind string // claude-tool, claude-other, pi-perm, pi-ask, pi-plan, pi-reason, pi-other
}

func (e replayExpect) decided() bool {
	switch e.kind {
	case "claude-tool", "pi-perm", "pi-ask", "pi-plan":
		return true
	}
	return false
}

func replayRequests(t *testing.T, engine, file string) []replayExpect {
	t.Helper()
	f, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var out []replayExpect
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var rec replayRec
		if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
			t.Fatal(err)
		}
		if rec.Dir != "in" {
			continue
		}
		var fr replayInFrame
		_ = json.Unmarshal(rec.Frame, &fr)
		id := replayRequestID(fr)
		if id == "" {
			continue
		}
		kind := "claude-other"
		switch {
		case engine == "claude" && fr.Request.Subtype == "can_use_tool":
			kind = "claude-tool"
		case engine == "claude":
		case fr.Method == "input" && fr.Title == "hsup-deny-reason":
			kind = "pi-reason"
		case fr.Method == "select" && strings.HasPrefix(fr.Title, "hsup-permission "):
			kind = "pi-perm"
		case fr.Method == "select" && strings.HasPrefix(fr.Title, "hsup-ask "):
			kind = "pi-ask"
		case fr.Method == "select" && fr.Title == "Plan mode - what next?":
			kind = "pi-plan"
		default:
			kind = "pi-other"
		}
		out = append(out, replayExpect{id: id, kind: kind})
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

type replaySupLine struct {
	Type      string  `json:"type"`
	ID        string  `json:"id"`
	Value     *string `json:"value"`
	Cancelled bool    `json:"cancelled"`
	Response  struct {
		Subtype   string `json:"subtype"`
		RequestID string `json:"request_id"`
		Error     string `json:"error"`
		Response  struct {
			Behavior     string          `json:"behavior"`
			Message      string          `json:"message"`
			UpdatedInput json.RawMessage `json:"updatedInput"`
		} `json:"response"`
	} `json:"response"`
}

func replaySupLines(t *testing.T, record string) (lines []string, timeouts []string) {
	t.Helper()
	b, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if l == "" {
			continue
		}
		var m struct {
			Timeout string `json:"replay_timeout"`
		}
		if json.Unmarshal([]byte(l), &m) == nil && m.Timeout != "" {
			timeouts = append(timeouts, m.Timeout)
			continue
		}
		lines = append(lines, l)
	}
	return lines, timeouts
}

// replayHarness runs the supervisor over the real adapter for engine with the
// replay helper as the engine binary.
func replayHarness(t *testing.T, engine, file string, policy Policy) (*supHarness, string) {
	t.Helper()
	record := filepath.Join(t.TempDir(), "supervisor-lines")
	h := newHarness(t, func(c *Config) {
		c.Engine = engine
		c.Policy = policy
		c.Factory = claude.New
		if engine == "pi" {
			c.Factory = pi.New
		}
		// The adapters append their own flags; after "--" the test binary
		// leaves them alone.
		c.Opts.Argv = []string{os.Args[0], "-test.run=^TestHelperReplay$", "--"}
		c.Opts.Env = []string{replayFileEnv + "=" + file, replayRecordEnv + "=" + record}
	})
	return h, record
}

func replayFiles(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(replayDir(t), "*.jsonl"))
	if err != nil || len(files) != 32 {
		t.Fatalf("transcripts = %d files, err %v; want 32", len(files), err)
	}
	return files
}

func replayEngine(file string) string {
	return strings.SplitN(filepath.Base(file), "-", 2)[0]
}

func TestReplayDefaultDeny(t *testing.T) {
	for _, file := range replayFiles(t) {
		name := strings.TrimSuffix(filepath.Base(file), ".jsonl")
		t.Run(name, func(t *testing.T) {
			engine := replayEngine(file)
			want := replayRequests(t, engine, file)
			h, record := replayHarness(t, engine, file, DenyAll{})

			// The helper may finish before sup.json is polled, so run Serve
			// without the harness's start wait.
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- h.cfg.Serve(ctx) }()
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("Serve: %v", err)
				}
			case <-time.After(20 * time.Second):
				cancel()
				t.Fatal("Serve did not return after the replay ended")
			}

			lines, timeouts := replaySupLines(t, record)
			if len(timeouts) > 0 {
				t.Errorf("supervisor never answered %v", timeouts)
			}
			for _, w := range want {
				replayCheckAnswer(t, w, lines)
			}

			if rows := h.rows(t, "escalate"); len(rows) != 0 {
				t.Errorf("escalate rows under DenyAll: %v", rows)
			}
			wantDecided := map[string]int{}
			for _, w := range want {
				if w.decided() {
					wantDecided[w.id]++
				}
			}
			gotDecided := map[string]int{}
			for _, r := range h.rows(t, "decision") {
				id, _ := r["engine_id"].(string)
				gotDecided[id]++
				if r["verdict"] != "deny" || r["reason"] != DefaultDenyReason || r["source"] != "policy" {
					t.Errorf("decision row %v, want a policy deny with the default reason", r)
				}
			}
			if fmt.Sprint(gotDecided) != fmt.Sprint(wantDecided) {
				t.Errorf("decision rows by request = %v, want %v", gotDecided, wantDecided)
			}
		})
	}
}

// replayCheckAnswer asserts the supervisor answered w exactly once, in the
// shape DenyAll owes it.
func replayCheckAnswer(t *testing.T, w replayExpect, lines []string) {
	t.Helper()
	var named []replaySupLine
	for _, l := range lines {
		if !strings.Contains(l, w.id) {
			continue
		}
		var s replaySupLine
		if err := json.Unmarshal([]byte(l), &s); err != nil {
			t.Fatalf("supervisor line %q: %v", l, err)
		}
		named = append(named, s)
	}
	if len(named) != 1 {
		t.Errorf("request %s (%s) answered %d times, want once", w.id, w.kind, len(named))
		return
	}
	got := named[0]
	switch w.kind {
	case "claude-tool":
		r := got.Response
		if got.Type != "control_response" || r.RequestID != w.id || r.Subtype != "success" ||
			r.Response.Behavior != "deny" || r.Response.Message != DefaultDenyReason {
			t.Errorf("can_use_tool %s answered %+v, want deny with the default reason", w.id, got)
		}
	case "claude-other":
		if got.Type != "control_response" || got.Response.RequestID != w.id || got.Response.Subtype != "error" {
			t.Errorf("unsupported request %s answered %+v, want an error response", w.id, got)
		}
	case "pi-perm":
		if got.Type != "extension_ui_response" || got.ID != w.id || got.Value == nil || *got.Value != "deny" {
			t.Errorf("permission select %s answered %+v, want value deny", w.id, got)
		}
	case "pi-ask", "pi-other":
		if got.Type != "extension_ui_response" || got.ID != w.id || !got.Cancelled {
			t.Errorf("%s %s answered %+v, want cancelled", w.kind, w.id, got)
		}
	case "pi-plan":
		if got.Type != "extension_ui_response" || got.ID != w.id || got.Value == nil || !strings.HasPrefix(*got.Value, "Stay") {
			t.Errorf("plan select %s answered %+v, want the Stay option", w.id, got)
		}
	case "pi-reason":
		if got.Type != "extension_ui_response" || got.ID != w.id || got.Value == nil || *got.Value != DefaultDenyReason {
			t.Errorf("deny-reason input %s answered %+v, want the default reason", w.id, got)
		}
	}
}

// replayEscalate escalates every request to a human.
type replayEscalate struct{}

func (replayEscalate) Decide(*event.Request) Outcome {
	return Outcome{Escalate: true, Reason: "replay: ask a human"}
}

func (replayEscalate) Recheck(*event.Request, event.Decision) error { return nil }

// replayRecordedResult is the ask tool's result the transcript recorded after
// the answer reached the engine.
func replayRecordedResult(t *testing.T, engine, file string) string {
	t.Helper()
	f, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var rec struct {
			Dir   string `json:"dir"`
			Frame struct {
				Type     string `json:"type"`
				ToolName string `json:"toolName"`
				Message  struct {
					Content json.RawMessage `json:"content"`
				} `json:"message"`
				Result struct {
					Content []struct {
						Text string `json:"text"`
					} `json:"content"`
				} `json:"result"`
			} `json:"frame"`
		}
		if json.Unmarshal(sc.Bytes(), &rec) != nil || rec.Dir != "in" {
			continue
		}
		fr := rec.Frame
		if engine == "pi" && fr.Type == "tool_execution_end" && fr.ToolName == "ask_user" && len(fr.Result.Content) > 0 {
			return fr.Result.Content[0].Text
		}
		if engine == "claude" && fr.Type == "user" {
			var blocks []struct {
				Type    string `json:"type"`
				Content string `json:"content"`
			}
			if json.Unmarshal(fr.Message.Content, &blocks) != nil {
				continue
			}
			for _, b := range blocks {
				if b.Type == "tool_result" && strings.Contains(b.Content, "answered") {
					return b.Content
				}
			}
		}
	}
	t.Fatalf("no ask tool result in %s", file)
	return ""
}

func TestReplayAsk(t *testing.T) {
	for _, name := range []string{"claude-ask", "pi-ask"} {
		t.Run(name, func(t *testing.T) {
			file := filepath.Join(replayDir(t), name+".jsonl")
			engine := replayEngine(file)
			h, record := replayHarness(t, engine, file, replayEscalate{})
			h.start(t)

			var id string
			eventually(t, "escalate row", func() bool {
				rows := h.rows(t, "escalate")
				if len(rows) == 0 {
					return false
				}
				id, _ = rows[0]["req"].(string)
				return id != ""
			})
			rep, err := Call(context.Background(), h.sock, Request{
				Verb: "respond", Req: id, Verdict: "answer", Answers: map[string]string{"answer": "Teal"},
			})
			if err != nil || !rep.OK || rep.Applied != "answer" {
				t.Fatalf("respond = %+v, %v", rep, err)
			}
			if err := h.wait(t); err != nil {
				t.Fatalf("Serve: %v", err)
			}

			lines, timeouts := replaySupLines(t, record)
			if len(timeouts) > 0 {
				t.Errorf("supervisor never answered %v", timeouts)
			}
			want := replayRequests(t, engine, file)
			if len(want) != 1 {
				t.Fatalf("%s has %d requests, want 1", name, len(want))
			}
			var sent []string
			for _, l := range lines {
				if strings.Contains(l, want[0].id) {
					sent = append(sent, l)
				}
			}
			if len(sent) != 1 || !strings.Contains(sent[0], "Teal") {
				t.Errorf("engine got %q, want one answer naming Teal", sent)
			}

			answers := h.rows(t, "answer")
			if len(answers) != 1 || answers[0]["verdict"] != "answer" || answers[0]["req"] != id {
				t.Fatalf("answer rows = %v", answers)
			}
			if a, _ := answers[0]["answers"].(map[string]any); a["answer"] != "Teal" {
				t.Errorf("answer row answers = %v, want Teal", answers[0]["answers"])
			}
			result := replayRecordedResult(t, engine, file)
			if !parity.AnswerMatches(engine, result, "Teal") {
				t.Errorf("recorded ask result %q does not carry Teal", result)
			}
		})
	}
}

// replayDir is absolute: the helper runs in the supervisor's work dir.
func replayDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs(filepath.Join("testdata", "transcripts"))
	if err != nil {
		t.Fatal(err)
	}
	return dir
}
