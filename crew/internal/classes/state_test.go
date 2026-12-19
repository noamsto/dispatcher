package classes

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode"

	"github.com/noamsto/dispatcher/crew/internal/drift"
)

const defaultsPath = "../../../adapters/core/defaults.json"

func readDefaults(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile(defaultsPath)
	if err != nil {
		drift.Missing(t, defaultsPath, err)
	}
	return raw
}

func TestSettingsDefaults(t *testing.T) {
	s, err := ParseSettings(readDefaults(t))
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		engine, class string
		want          []string
	}{
		{"pi", "standard", []string{"trivial", "standard", "deep"}},
		{"claude", "premium", []string{"deep"}},
		{"claude", "cheap", []string{"trivial"}},
		{"claude", "nonesuch", nil},
		{"nonesuch", "standard", nil},
	}
	for _, tc := range tests {
		if got := s.TiersOf(tc.engine, tc.class); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("TiersOf(%s,%s) = %v, want %v", tc.engine, tc.class, got, tc.want)
		}
	}
	if !s.AutoPromote("codex") {
		t.Error("AutoPromote(codex) = false, want true when absent")
	}
	if got, want := s.Engines(), []string{"agy", "claude", "codex", "grok", "pi"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Engines() = %v, want %v", got, want)
	}
	if len(s.Raw) == 0 {
		t.Error("Raw is empty")
	}
}

func TestSettingsParse(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		wantErr bool
		promote bool
	}{
		{"autoPromote false", `{"classes":{"codex":{"autoPromote":false}}}`, false, false},
		{"autoPromote true", `{"classes":{"codex":{"autoPromote":true}}}`, false, true},
		{"empty object", `{}`, false, true},
		{"array", `[]`, true, true},
		{"garbage", `garbage`, true, true},
		{"empty", ``, true, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s, err := ParseSettings([]byte(tc.raw))
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if err == nil && s.AutoPromote("codex") != tc.promote {
				t.Errorf("AutoPromote(codex) = %v, want %v", !tc.promote, tc.promote)
			}
		})
	}
}

func TestStatePaths(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		dir  string
	}{
		{"xdg", map[string]string{"XDG_DATA_HOME": "/x/data", "HOME": "/h"}, "/x/data/crew"},
		{"home fallback", map[string]string{"HOME": "/h"}, "/h/.local/share/crew"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			getenv := func(k string) string { return tc.env[k] }
			if got := DataDir(getenv); got != tc.dir {
				t.Errorf("DataDir = %q, want %q", got, tc.dir)
			}
			if got := StatePath(getenv); got != tc.dir+"/model-class-state.json" {
				t.Errorf("StatePath = %q", got)
			}
			if got := CatalogPath(getenv); got != tc.dir+"/model-catalog.json" {
				t.Errorf("CatalogPath = %q", got)
			}
		})
	}
}

func TestLoadUnusable(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	big := write("big.json", []byte(`{"claude":{"standard":{"default":"`+strings.Repeat("x", StateCap)+`"}}}`))
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(write("clean.json", []byte(`{"claude":{"standard":{"default":"sonnet"}}}`)), link); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name     string
		path     string
		wantWarn bool
	}{
		{"absent", filepath.Join(dir, "absent.json"), false},
		{"directory", dir, true},
		{"symlink", link, true},
		{"oversize", big, true},
		{"array", write("array.json", []byte(`[]`)), true},
		{"garbage", write("garbage.json", []byte(`garbage`)), true},
		{"null", write("null.json", []byte(`null`)), true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			st, usable, warns := Load(tc.path)
			if usable {
				t.Error("usable = true")
			}
			if len(st) != 0 {
				t.Errorf("state = %v, want empty", st)
			}
			wantN := 0
			if tc.wantWarn {
				wantN = 1
			}
			if len(warns) != wantN {
				t.Fatalf("warnings = %v, want %d", warns, wantN)
			}
			for _, w := range warns {
				if !strings.HasPrefix(w, "class-state: ") {
					t.Errorf("warning %q lacks prefix", w)
				}
			}
		})
	}
}

func TestLoadSurrogateEscapes(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string // "" means unusable
	}{
		{"lone high", `\ud800`, ""},
		{"high before non-surrogate", `\ud800\u0041`, ""},
		{"lone low matches jq", `\udc00`, "\uFFFD"},
		{"pair", `\ud800\udc00`, "\U00010000"},
		{"escaped backslash", `\\ud800`, `\ud800`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "state.json")
			data := `{"claude":{"standard":{"default":"` + tc.body + `"}}}`
			if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
				t.Fatal(err)
			}
			st, usable, warns := Load(p)
			if tc.want == "" {
				if usable || len(st) != 0 || len(warns) != 1 {
					t.Fatalf("usable = %v, state = %v, warnings = %v; want unusable with one warning", usable, st, warns)
				}
				return
			}
			if !usable || len(warns) != 0 {
				t.Fatalf("usable = %v, warnings = %v; want usable with none", usable, warns)
			}
			if got := st["claude"]["standard"].Default; got != tc.want {
				t.Errorf("Default = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestLoadDropsBadEntries(t *testing.T) {
	tests := []struct {
		name string
		body string
		want State
	}{
		{
			"engine not an object",
			`{"claude":3,"pi":{"standard":{"default":"a"}}}`,
			State{"pi": {"standard": {Default: "a"}}},
		},
		{
			"null engine",
			`{"claude":null,"pi":{"standard":{"default":"a"}}}`,
			State{"pi": {"standard": {Default: "a"}}},
		},
		{
			"class entry not an object",
			`{"pi":{"standard":{"default":"a"},"premium":"x"}}`,
			State{"pi": {"standard": {Default: "a"}}},
		},
		{
			"null class entry",
			`{"pi":{"standard":{"default":"a"},"premium":null}}`,
			State{"pi": {"standard": {Default: "a"}}},
		},
		{
			"non-string default",
			`{"pi":{"standard":{"default":"a"},"premium":{"default":7}}}`,
			State{"pi": {"standard": {Default: "a"}}},
		},
		{
			"null default",
			`{"pi":{"standard":{"default":"a"},"premium":{"default":null}}}`,
			State{"pi": {"standard": {Default: "a"}}},
		},
		{
			"history item missing to",
			`{"pi":{"standard":{"default":"a","history":[{"from":"x","ts":1,"by":"auto"},{"from":"x","to":"a","ts":2,"by":"auto"}]}}}`,
			State{"pi": {"standard": {Default: "a", History: []Change{{From: "x", To: "a", TS: 2, By: "auto"}}}}},
		},
		{
			"history item missing from",
			`{"pi":{"standard":{"default":"a","history":[{"to":"x","ts":1,"by":"auto"},{"from":"x","to":"a","ts":2,"by":"auto"}]}}}`,
			State{"pi": {"standard": {Default: "a", History: []Change{{From: "x", To: "a", TS: 2, By: "auto"}}}}},
		},
		{
			"non-string vetoed item",
			`{"pi":{"standard":{"default":"a","vetoed":["b",4,"c"]}}}`,
			State{"pi": {"standard": {Default: "a", Vetoed: []string{"b", "c"}}}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "s.json")
			if err := os.WriteFile(p, []byte(tc.body), 0o644); err != nil {
				t.Fatal(err)
			}
			st, usable, warns := Load(p)
			if !usable {
				t.Fatalf("usable = false, warnings %v", warns)
			}
			if len(warns) != 1 {
				t.Errorf("warnings = %v, want exactly 1", warns)
			}
			for _, w := range warns {
				if !strings.HasPrefix(w, "class-state: ") {
					t.Errorf("warning %q lacks prefix", w)
				}
			}
			if !reflect.DeepEqual(st, tc.want) {
				t.Errorf("state = %+v, want %+v", st, tc.want)
			}
		})
	}
}

func TestLoadVetoOnlyEntry(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s.json")
	if err := os.WriteFile(p, []byte(`{"pi":{"standard":{"vetoed":["x"]}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	st, usable, warns := Load(p)
	want := State{"pi": {"standard": {Vetoed: []string{"x"}}}}
	if !usable || len(warns) != 0 || !reflect.DeepEqual(st, want) {
		t.Errorf("Load = %+v, usable %v, warnings %v; want %+v, usable, none", st, usable, warns, want)
	}
}

func TestLoadKeysAreExact(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s.json")
	body := `{"pi":{"standard":{"DEFAULT":"x","Vetoed":["y"],"History":[{"from":"a","to":"b"}]},` +
		`"premium":{"default":"p","history":[{"FROM":"a","to":"b"},{"from":"a","To":"b"}]}}}`
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	st, usable, warns := Load(p)
	if !usable {
		t.Fatalf("usable = false, warnings %v", warns)
	}
	if want := (State{"pi": {"standard": {}, "premium": {Default: "p"}}}); !reflect.DeepEqual(st, want) {
		t.Errorf("state = %+v, want %+v", st, want)
	}
	if len(warns) != 2 {
		t.Errorf("warnings = %v, want the two dropped history items", warns)
	}
	if err := Save(p, st); err != nil {
		t.Fatal(err)
	}
	out, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), `"x"`) {
		t.Errorf("saved %s, wrote the DEFAULT value as a default", out)
	}
}

func TestLoadFIFODoesNotBlock(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s.json")
	if err := syscall.Mkfifo(p, 0o644); err != nil {
		t.Fatal(err)
	}
	type result struct {
		usable bool
		warns  []string
	}
	done := make(chan result, 1)
	go func() {
		_, usable, warns := Load(p)
		done <- result{usable, warns}
	}()
	select {
	case r := <-done:
		if r.usable || len(r.warns) != 1 {
			t.Errorf("usable = %v, warnings %v; want unusable with one warning", r.usable, r.warns)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Load blocked on a FIFO")
	}
}

func TestLoadWarningsEscapeKeys(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s.json")
	if err := os.WriteFile(p, []byte(`{"co\ndex\u001b[31m":{"stan\u202edard\n":{"default":7}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, warns := Load(p)
	if len(warns) != 1 {
		t.Fatalf("warnings = %q, want 1", warns)
	}
	if strings.ContainsFunc(warns[0], func(r rune) bool { return unicode.IsControl(r) || r == '\u202e' }) {
		t.Errorf("warning %q carries raw control or bidi characters", warns[0])
	}
}

func TestLoadCleanFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s.json")
	if err := os.WriteFile(p, []byte(`{"claude":{"standard":{"default":"sonnet"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	st, usable, warns := Load(p)
	if !usable || len(warns) != 0 {
		t.Fatalf("usable=%v warns=%v", usable, warns)
	}
	if st["claude"]["standard"].Default != "sonnet" {
		t.Errorf("state = %+v", st)
	}
}

func TestLoadCursorAlias(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s.json")
	if err := os.WriteFile(p, []byte(`{"cursor":{"standard":{"default":"grok-4.7-medium-fast"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	st, usable, warns := Load(p)
	if !usable || len(warns) != 0 {
		t.Fatalf("usable=%v warns=%v", usable, warns)
	}
	if _, ok := st["cursor"]; ok {
		t.Errorf("state kept the cursor key: %+v", st)
	}
	if got := st["grok"]["standard"].Default; got != "grok-4.7-medium-fast" {
		t.Errorf("Default = %q, want grok-4.7-medium-fast", got)
	}
}

func TestLoadGrokWinsOverCursor(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s.json")
	body := `{"grok":{"standard":{"default":"grok-4.7-medium"}},"cursor":{"standard":{"default":"grok-4.7-medium-fast"}}}`
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	st, usable, warns := Load(p)
	if !usable || len(warns) != 0 {
		t.Fatalf("usable=%v warns=%v", usable, warns)
	}
	if got := st["grok"]["standard"].Default; got != "grok-4.7-medium" {
		t.Errorf("Default = %q, want grok-4.7-medium", got)
	}
}

func TestSaveWritesGrok(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s.json")
	if err := Save(p, State{"cursor": {"standard": {Default: "grok-4.7-medium-fast"}}}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"cursor"`) {
		t.Errorf("saved %s, want grok", raw)
	}
	if !strings.Contains(string(raw), `"grok"`) {
		t.Errorf("saved %s, want grok", raw)
	}
}

func TestTiersOfCursorAlias(t *testing.T) {
	s, err := ParseSettings([]byte(`{"classes":{"cursor":{"tiers":{"standard":{"class":"standard"}}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := s.TiersOf("cursor", "standard"), []string{"standard"}; !reflect.DeepEqual(got, want) {
		t.Errorf("TiersOf(cursor,standard) = %v, want %v", got, want)
	}
	if got, want := s.Engines(), []string{"grok"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Engines() = %v, want %v", got, want)
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "crew")
	p := filepath.Join(dir, "s.json")
	want := State{"pi": {"standard": {
		Default: "b",
		History: []Change{{From: "a", To: "b", TS: 5, By: "promote", Why: "trial"}},
		Vetoed:  []string{"c"},
	}}}
	if err := Save(p, want); err != nil {
		t.Fatal(err)
	}
	got, usable, warns := Load(p)
	if !usable || len(warns) != 0 {
		t.Fatalf("usable=%v warns=%v", usable, warns)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("round trip = %+v, want %+v", got, want)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "s.json" {
		t.Errorf("dir holds %v, want only s.json", entries)
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o644 {
		t.Errorf("mode = %v, want 0644", fi.Mode().Perm())
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(raw) || !strings.HasSuffix(string(raw), "\n") {
		t.Errorf("file is not newline-terminated JSON: %q", raw)
	}
}

func TestSaveReplacesByRename(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s.json")
	if err := Save(p, State{"pi": {"standard": {Default: "a"}}}); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := Save(p, State{"pi": {"standard": {Default: "b"}}}); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(before, after) {
		t.Error("Save rewrote the file in place; want rename over it")
	}
	st, _, _ := Load(p)
	if st["pi"]["standard"].Default != "b" {
		t.Errorf("state = %+v", st)
	}
}

func TestSaveFailureLeavesNoTemp(t *testing.T) {
	dir := t.TempDir()
	// A non-empty directory at the target makes the final rename fail.
	p := filepath.Join(dir, "s.json")
	if err := os.Mkdir(p, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p, "keep"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Save(p, State{}); err == nil {
		t.Fatal("Save over a non-empty directory succeeded")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Errorf("dir holds %v, want only the target directory", entries)
	}
}

func TestPush(t *testing.T) {
	var e Entry
	for i := 0; i < 12; i++ {
		e.Push(Change{From: "o", To: "n", TS: int64(i), By: "auto"})
	}
	if len(e.History) != HistoryKeep {
		t.Fatalf("history len = %d, want %d", len(e.History), HistoryKeep)
	}
	if e.History[0].TS != 2 || e.History[HistoryKeep-1].TS != 11 {
		t.Errorf("history kept %d..%d, want 2..11", e.History[0].TS, e.History[HistoryKeep-1].TS)
	}

	e = Entry{Vetoed: []string{"a", "b", "c"}}
	e.Push(Change{From: "x", To: "b", TS: 1, By: "promote"})
	if want := []string{"a", "c"}; !reflect.DeepEqual(e.Vetoed, want) {
		t.Errorf("Vetoed = %v, want %v", e.Vetoed, want)
	}
}

func TestVetoed(t *testing.T) {
	e := Entry{Vetoed: []string{"a", "b"}}
	for id, want := range map[string]bool{"a": true, "b": true, "c": false, "": false} {
		if got := e.IsVetoed(id); got != want {
			t.Errorf("IsVetoed(%q) = %v, want %v", id, got, want)
		}
	}
}
