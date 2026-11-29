package parity

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// spikeOracle is the spike's F5 check: a substring test on the lowercased result.
func spikeOracle(result string) bool {
	return strings.Contains(strings.ToLower(result), "teal")
}

func TestAnswerNotQuestion(t *testing.T) {
	const result = `User has answered your questions: "Is teal nice?"="Red".`
	if AnswerMatches("claude", result, "teal") {
		t.Error("AnswerMatches(teal) = true, want false: teal is only in the question")
	}
	if !AnswerMatches("claude", result, "red") {
		t.Error("AnswerMatches(red) = false, want true")
	}
	if !spikeOracle(result) {
		t.Error("spike oracle = false, want true (documents the F5 regression)")
	}
}

func TestAnswerMatchesMultiAndEscapes(t *testing.T) {
	const result = `Your questions have been answered: "A?"="x", "say \"hi\""="Teal". Done.`
	if !AnswerMatches("claude", result, "teal") {
		t.Error("second pair not matched")
	}
	if AnswerMatches("claude", result, "hi") {
		t.Error("question fragment matched as answer")
	}
	if AnswerMatches("claude", "no pairs, teal", "teal") {
		t.Error("unpaired text matched")
	}
}

func TestPiAnswer(t *testing.T) {
	if !AnswerMatches("pi", "  Teal\n", "teal") {
		t.Error("pi value not matched")
	}
	if AnswerMatches("pi", "Teal or red", "teal") {
		t.Error("pi substring matched")
	}
}

// recordedResult returns the ask tool_result text from a recorded transcript.
func recordedResult(t *testing.T, file, engine string) string {
	t.Helper()
	raw, err := os.ReadFile("../testdata/transcripts/" + file)
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.SplitSeq(string(raw), "\n") {
		var rec struct {
			Dir   string `json:"dir"`
			Frame struct {
				Type    string `json:"type"`
				Message struct {
					Content []struct {
						Type    string `json:"type"`
						Content string `json:"content"`
					} `json:"content"`
				} `json:"message"`
				ToolName string `json:"toolName"`
				Result   struct {
					Content []struct {
						Text string `json:"text"`
					} `json:"content"`
				} `json:"result"`
			} `json:"frame"`
		}
		if json.Unmarshal([]byte(line), &rec) != nil || rec.Dir != "in" {
			continue
		}
		f := rec.Frame
		if engine == "pi" && f.Type == "tool_execution_end" && f.ToolName == "ask_user" && len(f.Result.Content) > 0 {
			return f.Result.Content[0].Text
		}
		if engine == "claude" && f.Type == "user" {
			for _, b := range f.Message.Content {
				if b.Type == "tool_result" && strings.Contains(b.Content, "answered") {
					return b.Content
				}
			}
		}
	}
	t.Fatalf("no ask tool_result in %s", file)
	return ""
}

func TestRecordedTranscripts(t *testing.T) {
	for _, c := range []struct{ file, engine string }{
		{"claude-ask.jsonl", "claude"},
		{"pi-ask.jsonl", "pi"},
	} {
		t.Run(c.engine, func(t *testing.T) {
			result := recordedResult(t, c.file, c.engine)
			if !AnswerMatches(c.engine, result, "Teal") {
				t.Errorf("recorded result %q does not match Teal", result)
			}
			if AnswerMatches(c.engine, result, "Red") {
				t.Errorf("recorded result %q matches Red", result)
			}
		})
	}
}
