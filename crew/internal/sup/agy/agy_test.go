package agy

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/sup/acp"
	"github.com/noamsto/dispatcher/crew/internal/sup/event"
)

func TestArgs(t *testing.T) {
	base := []string{"agy", "acp", "--stdio", "--disable-telemetry", "--process-per-session"}
	for _, tc := range []struct {
		name string
		argv []string
		want []string
	}{
		{"bare", []string{"agy"}, base},
		{"path argv0", []string{"/bin/agy"}, append([]string{"/bin/agy"}, base[1:]...)},
		{"flags are consumed", []string{"agy", "--model", "m", "--effort=high"}, base},
	} {
		got, err := Args(event.Options{Argv: tc.argv})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
	if _, err := Args(event.Options{}); err == nil {
		t.Error("empty Argv accepted")
	}
}

func TestConfig(t *testing.T) {
	for _, tc := range []struct {
		name string
		argv []string
		want [][2]string
	}{
		{"none", []string{"agy"}, nil},
		{"model", []string{"agy", "--model", "m"}, [][2]string{{"model", "m"}}},
		{"model equals", []string{"agy", "--model=m"}, [][2]string{{"model", "m"}}},
		{"effort", []string{"agy", "--effort", "high"}, [][2]string{{"thought_level", "high"}}},
		{"effort equals", []string{"agy", "--effort=high"}, [][2]string{{"thought_level", "high"}}},
		{"both, effort first", []string{"agy", "--effort", "high", "--model=m"},
			[][2]string{{"model", "m"}, {"thought_level", "high"}}},
	} {
		got, err := Flavor().Config(event.Options{Argv: tc.argv})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
}

func TestArgsRefuses(t *testing.T) {
	for _, argv := range [][]string{
		{"agy", "--yolo"},
		{"agy", "positional"},
		{"agy", "--model"},
		{"agy", "--effort"},
		{"agy", "--model", "m", "--effort"},
	} {
		if _, err := Args(event.Options{Argv: argv}); err == nil {
			t.Errorf("Args %v accepted", argv)
		}
		if _, err := Flavor().Config(event.Options{Argv: argv}); err == nil {
			t.Errorf("Config %v accepted", argv)
		}
		if _, err := New(event.Options{Argv: argv}); err == nil {
			t.Errorf("New %v accepted", argv)
		}
	}
}

func TestToolName(t *testing.T) {
	tc := acp.ToolCall{ID: "1", Title: "Run", Kind: "execute", Name: "run_command", RawInput: json.RawMessage(`{}`)}
	if got := Flavor().ToolName(tc); got != "run_command" {
		t.Errorf("ToolName = %q, want run_command", got)
	}
	if got := Flavor().ToolName(acp.ToolCall{ID: "2", Title: "x"}); got != "" {
		t.Errorf("ToolName without a name = %q, want empty", got)
	}
}
