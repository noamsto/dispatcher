package fleet

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/supctl/supctltest"
	"github.com/noamsto/dispatcher/crew/internal/tmux/tmuxtest"
)

func TestLocalModelUseCountsEnginePanes(t *testing.T) {
	rows := []string{
		"lemonade/q\x1fpi\x1f0\x1f",
		"lemonade/q\x1f.pi-wrapped\x1f0\x1f",
		"lemonade/q\x1fbash\x1f0\x1f",
		"other/m\x1fclaude\x1f0\x1f",
		"\x1fpi\x1f0\x1f",
	}
	var gotFormat string
	c := &tmuxtest.Fake{Func: func(args []string) (string, error) {
		if len(args) > 3 && args[0] == "list-panes" && args[1] == "-a" {
			gotFormat = args[3]
			return strings.Join(rows, "\n"), nil
		}
		return "", tmuxtest.ErrNoServer
	}}
	got := localModelUse(context.Background(), c, map[string]int{"lemonade/q": 2, "ollama/x": 1})
	want := []LocalModel{{"lemonade/q", 2, 2}, {"ollama/x", 1, 0}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
	if gotFormat != localModelFormat {
		t.Errorf("format %q", gotFormat)
	}
}

func TestLocalModelUseNoServer(t *testing.T) {
	c := &tmuxtest.Fake{Func: func([]string) (string, error) { return "", tmuxtest.ErrNoServer }}
	got := localModelUse(context.Background(), c, map[string]int{"a/b": 3})
	if want := []LocalModel{{"a/b", 3, 0}}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestResolveLocalModels(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "dispatch-config")
	script := "#!/bin/sh\ncat <<'EOF'\n" +
		`{"localModels":{"a/b":{},"c/d":{"maxConcurrent":2.7},"e/f":{"maxConcurrent":4}}}` + "\nEOF\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := ResolveLocalModels(context.Background(), bin, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]int{"a/b": 1, "c/d": 2, "e/f": 4}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestLoadDocLocalModelsJSON(t *testing.T) {
	f := newLoadFixture(t)
	run := func() string {
		var out bytes.Buffer
		Load(context.Background(), LoadRequest{JSON: true, Budget: new(8)}, &out, &bytes.Buffer{}, f.opts)
		return out.String()
	}
	if out := run(); !strings.Contains(out, `"local_models":[]`) {
		t.Errorf("nil LocalModels: %s", out)
	}
	f.opts.LocalModels = func(context.Context) (map[string]int, error) { return map[string]int{"a/b": 2}, nil }
	f.panes = append(f.panes, "a/b\x1fpi\x1f0\x1f")
	if out := run(); !strings.Contains(out, `"local_models":[{"id":"a/b","max_concurrent":2,"in_use":1}]`) {
		t.Errorf("entries: %s", out)
	}
	var stderr bytes.Buffer
	f.opts.Stderr = &stderr
	f.opts.LocalModels = func(context.Context) (map[string]int, error) { return nil, errors.New("boom") }
	if out := run(); !strings.Contains(out, `"local_models":[]`) {
		t.Errorf("erroring LocalModels: %s", out)
	}
	if !strings.Contains(stderr.String(), "boom") {
		t.Errorf("error not noted: %q", stderr.String())
	}
}

func TestLocalModelUsePaneRunsEngine(t *testing.T) {
	stamp, pid, kill := supctltest.Fixture(t)
	tests := []struct {
		name  string
		cmd   string
		pid   int
		stamp string
		stale bool
		want  int
	}{
		{"engine command", "pi", pid, "", false, 1},
		{"crew with live stamp", "crew", pid, stamp, false, 1},
		{"crew with copied stamp", "crew", pid + 1, stamp, false, 0},
		{"crew without stamp", "crew", pid, "", false, 0},
		{"crew with stale stamp", "crew", pid, stamp, true, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.stale {
				kill()
			}
			row := strings.Join([]string{"a/b", tt.cmd, strconv.Itoa(tt.pid), tt.stamp}, "\x1f")
			c := &tmuxtest.Fake{Func: func([]string) (string, error) { return row, nil }}
			got := localModelUse(t.Context(), c, map[string]int{"a/b": 2})
			if got[0].InUse != tt.want {
				t.Errorf("in use %d, want %d", got[0].InUse, tt.want)
			}
		})
	}
}

// A row in the format before the pane pid and stamp were appended is a pane
// with neither: an engine by its command only.
func TestLocalModelUseOldShapeRow(t *testing.T) {
	for cmd, want := range map[string]int{"pi": 1, "crew": 0} {
		row := "a/b\x1f" + cmd
		c := &tmuxtest.Fake{Func: func([]string) (string, error) { return row, nil }}
		if got := localModelUse(t.Context(), c, map[string]int{"a/b": 2}); got[0].InUse != want {
			t.Errorf("%s: in use %d, want %d", cmd, got[0].InUse, want)
		}
	}
}
