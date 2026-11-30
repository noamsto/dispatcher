package routes

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/classes"
	"github.com/noamsto/dispatcher/crew/internal/drift"
)

const (
	resolveScript = "../../../adapters/core/model-resolve.sh"
	defaultsPath  = "../../../adapters/core/defaults.json"
)

type fixture struct {
	t    *testing.T
	vars map[string]string
	env  classes.Env
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	if _, err := os.Stat(resolveScript); err != nil {
		drift.Missing(t, resolveScript, err)
	}
	settings, err := os.ReadFile(defaultsPath)
	if err != nil {
		drift.Missing(t, defaultsPath, err)
	}
	f := &fixture{t: t, vars: map[string]string{"XDG_DATA_HOME": t.TempDir()}}
	getenv := func(k string) string { return f.vars[k] }
	root := t.TempDir()
	f.env = classes.Env{
		Getenv:   getenv,
		Settings: func() ([]byte, error) { return settings, nil },
		Bash:     "bash",
		Script:   resolveScript,
		Now:      func() time.Time { return time.Unix(1795900000, 0) },
		CrewID:   "c1",
		Paths:    bus.Paths{Common: root + "/.git", Dir: root + "/.git/crew", Log: root + "/.git/crew/events.jsonl"},
	}
	return f
}

func (f *fixture) spec(cohort string) StartSpec {
	return StartSpec{Engine: "claude", Tier: "standard", Cohort: cohort, Arms: []string{"@cheap", "standard"}}
}

func (f *fixture) bytes(path string) string {
	f.t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil {
		f.t.Fatal(err)
	}
	return string(data)
}

func (f *fixture) busRows() []map[string]any {
	f.t.Helper()
	file, err := os.Open(f.env.Paths.Log)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	var out []map[string]any
	sc := bufio.NewScanner(file)
	for sc.Scan() {
		var row map[string]any
		if err := json.Unmarshal(sc.Bytes(), &row); err != nil {
			f.t.Fatal(err)
		}
		out = append(out, row)
	}
	if err := sc.Err(); err != nil {
		f.t.Fatal(err)
	}
	return out
}

func TestStartWritesAndAnnounces(t *testing.T) {
	f := newFixture(t)
	trial, err := Start(f.spec("spec_clean=true,plan=provided"), f.env)
	if err != nil {
		t.Fatal(err)
	}
	if trial.ID != "t-1795900000" || trial.Cohort != "plan=provided,spec_clean=true" || trial.State != Active {
		t.Errorf("trial = %+v", trial)
	}
	st, warnings := Load(StatePath(f.env.Getenv))
	if len(warnings) > 0 || len(st.Trials) != 1 {
		t.Fatalf("state = %+v, warnings %v", st, warnings)
	}
	got := st.Trials[0]
	if got.Arms[0] != "cheap" || got.Arms[1] != "standard" || got.PerArm != 5 || got.MaxDays != 60 || got.Repo != nil {
		t.Errorf("stored trial = %+v", got)
	}
	if got.ArmModels["cheap"] == "" || got.ArmModels["standard"] == "" {
		t.Errorf("arm_models = %v", got.ArmModels)
	}
	var msg, decision map[string]any
	for _, r := range f.busRows() {
		switch r["kind"] {
		case "msg":
			msg = r
		case "decision":
			decision = r
		}
	}
	if msg == nil || decision == nil {
		t.Fatalf("bus = %v, want a msg and a decision", f.busRows())
	}
	body, _ := msg["body"].(string)
	if msg["from"] != "crew:route" || msg["to"] != "dispatcher:c1" || decision["body"] != body {
		t.Errorf("msg = %v, decision = %v", msg, decision)
	}
	for _, want := range []string{"routing trial t-1795900000", "claude standard", "plan=provided,spec_clean=true", "cheap vs standard"} {
		if !contains(body, want) {
			t.Errorf("body %q lacks %q", body, want)
		}
	}
	if _, err := os.Stat(classes.StatePath(f.env.Getenv)); !os.IsNotExist(err) {
		t.Errorf("model-class-state.json exists after start (stat err %v)", err)
	}
}

func contains(s, sub string) bool { return strings.Contains(s, sub) }

// tierAdmits rewrites the claude standard tier's admits, so a test can check
// class admission on a tier routing covers.
func tierAdmits(admits ...string) func(map[string]any) {
	return func(cfg map[string]any) {
		kept := make([]any, 0, len(admits))
		for _, a := range admits {
			kept = append(kept, a)
		}
		cfg["tiers"].(map[string]any)["standard"].(map[string]any)["admits"] = kept
	}
}

func TestStartRefusals(t *testing.T) {
	tests := []struct {
		name  string
		patch func(f *fixture, s *StartSpec)
		want  string
	}{
		{"non-claude engine", func(_ *fixture, s *StartSpec) { s.Engine = "codex" }, "O13"},
		{"unadmitted arm", func(f *fixture, s *StartSpec) {
			f.withSettings(tierAdmits("standard"))
			s.Arms = []string{"cheap", "premium"}
		}, "not admitted"},
		{"deep tier", func(_ *fixture, s *StartSpec) { s.Tier = "deep"; s.Arms = []string{"standard", "premium"} }, "standard and trivial tiers only"},
		{"worker session", func(f *fixture, _ *StartSpec) { f.vars["CREW_WORKER_ID"] = "w1" }, "CREW_WORKER_ID"},
		{"same arms", func(_ *fixture, s *StartSpec) { s.Arms = []string{"cheap", "@cheap"} }, "different"},
		{"unknown cohort key", func(_ *fixture, s *StartSpec) { s.Cohort = "color=red" }, "unknown key"},
		{"no crew", func(f *fixture, _ *StartSpec) { f.env.CrewID = "" }, "no crew id"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			spec := f.spec("plan=provided")
			tc.patch(f, &spec)
			_, err := Start(spec, f.env)
			if err == nil || !contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if _, statErr := os.Stat(StatePath(f.env.Getenv)); !os.IsNotExist(statErr) {
				t.Errorf("route-state written despite refusal")
			}
			if n := len(f.busRows()); n != 0 {
				t.Errorf("bus rows = %d, want 0", n)
			}
		})
	}
}

func TestStartRefusesOverlap(t *testing.T) {
	f := newFixture(t)
	if _, err := Start(f.spec("plan=provided"), f.env); err != nil {
		t.Fatal(err)
	}
	before := f.bytes(StatePath(f.env.Getenv))
	for _, cohort := range []string{"plan=provided,spec_clean=true", "spec_clean=false", "plan=provided"} {
		if _, err := Start(f.spec(cohort), f.env); err == nil || !contains(err.Error(), "overlaps") {
			t.Errorf("cohort %q: err = %v, want overlap", cohort, err)
		}
	}
	if f.bytes(StatePath(f.env.Getenv)) != before {
		t.Error("state changed by refused starts")
	}
	if _, err := Start(f.spec("plan=none"), f.env); err != nil {
		t.Errorf("disjoint cohort refused: %v", err)
	}
	repoSpec := f.spec("plan=provided")
	repoSpec.Repo = "o/r"
	if _, err := Start(repoSpec, f.env); err != nil {
		t.Errorf("same cohort in another scope refused: %v", err)
	}
}

func TestStartOverlapByState(t *testing.T) {
	for state, refused := range map[string]bool{
		Active: true, Paused: true, Evaluating: true,
		Stopped: false, Concluded: false, Inconclusive: false,
	} {
		t.Run(state, func(t *testing.T) {
			f := newFixture(t)
			path := StatePath(f.env.Getenv)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			seed := `{"trials":[{"id":"t-1","engine":"claude","tier":"standard","cohort":"plan=provided","repo":null,` +
				`"arms":["cheap","standard"],"state":"` + state + `"}]}`
			if err := os.WriteFile(path, []byte(seed), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := Start(f.spec("plan=provided"), f.env)
			if refused && (err == nil || !contains(err.Error(), "overlaps")) {
				t.Errorf("err = %v, want overlap", err)
			}
			if !refused && err != nil {
				t.Errorf("err = %v, want start", err)
			}
		})
	}
}

func TestGarbledStateIsUntouched(t *testing.T) {
	f := newFixture(t)
	path := StatePath(f.env.Getenv)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	garbled := `{"trials":[{"id":"t-1"},`
	for _, content := range []string{garbled, `{"trials":[{"id":"t-1"}]}`} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Start(f.spec("plan=provided"), f.env); !errors.Is(err, errUnusable) {
			t.Errorf("start over %q: err = %v, want unusable", content, err)
		}
		if _, err := Stop("t-1", f.env); !errors.Is(err, errUnusable) {
			t.Errorf("stop over %q: err = %v, want unusable", content, err)
		}
		if got := f.bytes(path); got != content {
			t.Errorf("file changed: %q", got)
		}
	}
}

func TestStopAndStatus(t *testing.T) {
	f := newFixture(t)
	trial, err := Start(f.spec("plan=provided"), f.env)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Stop("t-nope", f.env); err == nil {
		t.Error("stop of an unknown id succeeded")
	}
	if _, err := Stop(trial.ID, f.env); err != nil {
		t.Fatal(err)
	}
	if _, err := Stop(trial.ID, f.env); err == nil || !contains(err.Error(), "already stopped") {
		t.Errorf("second stop: %v", err)
	}
	got, _, err := Status(trial.ID, f.env)
	if err != nil || len(got) != 1 || got[0].State != Stopped {
		t.Fatalf("status = %+v, %v", got, err)
	}
	all, _, err := Status("", f.env)
	if err != nil || len(all) != 1 {
		t.Errorf("status all = %+v, %v", all, err)
	}
	if n := len(f.busRows()); n != 4 {
		t.Errorf("bus rows = %d, want 4 (msg and decision for start and stop)", n)
	}
	// A stopped trial no longer claims its cohort.
	if _, err := Start(f.spec("plan=provided"), f.env); err != nil {
		t.Errorf("restart after stop: %v", err)
	}
	if _, err := os.Stat(classes.StatePath(f.env.Getenv)); !os.IsNotExist(err) {
		t.Errorf("model-class-state.json exists (stat err %v)", err)
	}
}

func TestSavePreservesRoutes(t *testing.T) {
	f := newFixture(t)
	path := StatePath(f.env.Getenv)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"trials":[],"routes":{"claude/standard/plan=provided":{"default":"cheap","suspended":{"why":"x"},"baseline":null,"stale":false}},"repo_routes":{"o/r":{"claude/standard/spec_clean=true":{"default":"standard","baseline":null,"suspended":null,"stale":true}}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Start(f.spec("plan=provided"), f.env); err != nil {
		t.Fatal(err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal([]byte(f.bytes(path)), &doc); err != nil {
		t.Fatal(err)
	}
	st := f.load()
	if r := st.Routes["claude/standard/plan=provided"]; r.Default != "cheap" || !r.suspended() || !strings.Contains(string(r.Suspended), `"why"`) {
		t.Errorf("routes = %+v", st.Routes)
	}
	if r := st.RepoRoutes["o/r"]["claude/standard/spec_clean=true"]; r.Default != "standard" || r.suspended() || !r.Stale {
		t.Errorf("repo_routes = %+v", st.RepoRoutes)
	}
}

func TestLoadValidatesRoutes(t *testing.T) {
	f := newFixture(t)
	path := StatePath(f.env.Getenv)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, doc := range map[string]string{
		"unknown field":   `{"routes":{"claude/standard/plan=provided":{"default":"cheap","extra":1}}}`,
		"bad key":         `{"routes":{"claude/standard":{"default":"cheap"}}}`,
		"control char":    `{"routes":{"claude/standard/plan=provided":{"default":"che\u0007ap"}}}`,
		"baseline source": `{"routes":{"claude/standard/plan=provided":{"default":"cheap","baseline":{"source":"x","loser_merge":1,"winner_rework":0}}}}`,
		"repo not object": `{"repo_routes":{"o/r":[1]}}`,
		"routes array":    `{"routes":[1]}`,
	} {
		if err := os.WriteFile(path, []byte(doc), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, warnings := Load(path); len(warnings) == 0 {
			t.Errorf("%s: no warning", name)
		}
		if _, err := Start(f.spec("plan=provided"), f.env); !errors.Is(err, errUnusable) {
			t.Errorf("%s: Start err = %v, want errUnusable", name, err)
		}
	}
}

func TestSavePreservesUnknownKeys(t *testing.T) {
	f := newFixture(t)
	path := StatePath(f.env.Getenv)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"trials":[],"schema":2}`), 0o644); err != nil {
		t.Fatal(err)
	}
	trial, err := Start(f.spec("plan=provided"), f.env)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Stop(trial.ID, f.env); err != nil {
		t.Fatal(err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal([]byte(f.bytes(path)), &doc); err != nil {
		t.Fatal(err)
	}
	if string(doc["schema"]) != "2" {
		t.Errorf("schema = %s, want 2", doc["schema"])
	}
}
