package classes

import (
	"encoding/json"
	"strings"
	"testing"
)

func decodeRows(t *testing.T, lines ...string) []any {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(strings.Join(lines, "\n")))
	dec.UseNumber()
	var out []any
	for dec.More() {
		var v any
		if err := dec.Decode(&v); err != nil {
			t.Fatal(err)
		}
		out = append(out, v)
	}
	return out
}

func TestRated(t *testing.T) {
	const id = `"engine":"claude","model":"opus","tier":"standard"`
	tests := []struct {
		name string
		row  string
		want bool
	}{
		{"owned merged", `{` + id + `,"owns_pr":true,"pr_url":"u","pr_state":"MERGED"}`, true},
		{"owned closed", `{` + id + `,"owns_pr":true,"pr_url":"u","pr_state":"CLOSED"}`, true},
		{"duplicate of owned pr", `{` + id + `,"owns_pr":false,"pr_url":"u","pr_state":"MERGED"}`, false},
		{"owned open", `{` + id + `,"owns_pr":true,"pr_url":"u","pr_state":"OPEN"}`, false},
		{"owned unreconciled", `{` + id + `,"owns_pr":true,"pr_url":"u","pr_state":null}`, false},
		{"prless failed", `{` + id + `,"terminal_state":"failed"}`, true},
		{"prless failed empty url", `{` + id + `,"pr_url":"","terminal_state":"failed"}`, true},
		{"prless failed null url", `{` + id + `,"pr_url":null,"terminal_state":"failed"}`, true},
		{"failed but has pr", `{` + id + `,"pr_url":"u","terminal_state":"failed"}`, false},
		{"old failed outcome, done state", `{` + id + `,"outcome":"failed","terminal_state":"done"}`, false},
		{"prless running", `{` + id + `,"terminal_state":"running"}`, false},
		{"review", `{` + id + `,"task_kind":"review","owns_pr":true,"pr_state":"MERGED"}`, false},
		{"code mode trial", `{` + id + `,"code_mode":true,"owns_pr":true,"pr_url":"u","pr_state":"MERGED"}`, false},
		{"code mode unknown", `{` + id + `,"code_mode":"unknown","owns_pr":true,"pr_url":"u","pr_state":"MERGED"}`, false},
		{"code mode false", `{` + id + `,"code_mode":false,"owns_pr":true,"pr_url":"u","pr_state":"MERGED"}`, true},
		{"missing model", `{"engine":"claude","tier":"standard","owns_pr":true,"pr_state":"MERGED"}`, false},
		{"empty tier", `{"engine":"claude","model":"opus","tier":"","owns_pr":true,"pr_state":"MERGED"}`, false},
		{"non-string engine", `{"engine":1,"model":"opus","tier":"standard","owns_pr":true,"pr_state":"MERGED"}`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			row := decodeRows(t, tt.row)[0].(map[string]any)
			if got := Rated(row); got != tt.want {
				t.Fatalf("Rated(%s) = %v, want %v", tt.row, got, tt.want)
			}
		})
	}
}

func TestCollect(t *testing.T) {
	rows := decodeRows(t,
		`{"engine":"claude","model":"opus","tier":"standard","owns_pr":true,"pr_state":"MERGED","rework_count":2,"cost_proxy":3600000}`,
		`{"engine":"claude","model":"opus","tier":"standard","owns_pr":true,"pr_state":"MERGED","rework_count":null,"cost_proxy":null}`,
		`{"engine":"claude","model":"opus","tier":"standard","owns_pr":true,"pr_state":"CLOSED","rework_count":0,"cost_proxy":7200000}`,
		`{"engine":"claude","model":"opus","tier":"standard","terminal_state":"failed"}`,
		`{"engine":"claude","model":"opus","tier":"standard","owns_pr":true,"pr_state":"OPEN"}`,
		`{"engine":"claude","model":"opus","tier":"deep","owns_pr":true,"pr_state":"MERGED"}`,
		`{"engine":"cursor","model":"kimi-k3-high","tier":"deep","owns_pr":true,"pr_state":"MERGED"}`,
		`"not a row"`,
		`null`,
	)
	got := Collect(rows)
	if len(got) != 3 {
		t.Fatalf("Collect keys = %d, want 3: %v", len(got), got)
	}
	if g := got[Key{"grok", "deep", "kimi-k3-high"}]; g == nil || g.N != 1 || g.Merged != 1 {
		t.Fatalf("cursor-engine row keyed as %+v, want grok", g)
	}
	if _, ok := got[Key{"cursor", "deep", "kimi-k3-high"}]; ok {
		t.Fatal("Collect kept the deprecated cursor engine id")
	}
	s := got[Key{"claude", "standard", "opus"}]
	want := Stats{N: 4, Merged: 2, Failed: 1, Costed: 2, CostedMerged: 1, ReworkN: 2, ReworkSum: 2, CostMS: 10_800_000}
	if s == nil || *s != want {
		t.Fatalf("stats = %+v, want %+v", s, want)
	}
	if d := got[Key{"claude", "deep", "opus"}]; d == nil || d.N != 1 || d.Merged != 1 {
		t.Fatalf("deep stats = %+v", d)
	}

	if r, ok := s.MergeRate(); !ok || r != 0.5 {
		t.Fatalf("MergeRate = %v, %v", r, ok)
	}
	if r, ok := s.Rework(); !ok || r != 1 {
		t.Fatalf("Rework = %v, %v", r, ok)
	}
	if b, ok := s.BurnPerMergedHours(); ok {
		t.Fatalf("BurnPerMergedHours = %v with 2 of 4 runs costed, want unmeasured", b)
	}
}

func TestStatsDerived(t *testing.T) {
	if r, ok := (Stats{N: 4, Merged: 3}).MergeRate(); !ok || r != 0.75 {
		t.Fatalf("MergeRate = %v, %v", r, ok)
	}
	if _, ok := (Stats{}).MergeRate(); ok {
		t.Fatal("MergeRate with N == 0 should be unavailable")
	}
	if _, ok := (Stats{N: 2, Failed: 2, Costed: 2, CostMS: 5}).BurnPerMergedHours(); ok {
		t.Fatal("BurnPerMergedHours with no merged runs should be unavailable")
	}
	if b, ok := (Stats{N: 4, Merged: 2, Costed: 4, CostedMerged: 2, CostMS: 3 * hourMS}).BurnPerMergedHours(); !ok || b != 1.5 {
		t.Fatalf("BurnPerMergedHours fully costed = %v, %v; want 1.5", b, ok)
	}
	for _, costed := range []int{0, 1, 4} {
		if _, ok := (Stats{N: 6, Merged: 6, Costed: costed, CostedMerged: costed, CostMS: float64(costed) * hourMS}).BurnPerMergedHours(); ok {
			t.Fatalf("BurnPerMergedHours with %d of 6 runs costed should be unavailable", costed)
		}
	}
	if b, ok := (Stats{N: 6, Merged: 6, Costed: 5, CostedMerged: 5, CostMS: 5 * hourMS}).BurnPerMergedHours(); !ok || b != 1 {
		t.Fatalf("BurnPerMergedHours with 5 of 6 costed = %v, %v; want 1, true", b, ok)
	}
	if _, ok := (Stats{N: 2}).Rework(); ok {
		t.Fatal("Rework with ReworkN == 0 should be unavailable")
	}
}

func TestBurnDividesByCostedMergedRuns(t *testing.T) {
	var lines []string
	for range 5 {
		lines = append(lines, `{"engine":"claude","model":"opus","tier":"standard","owns_pr":true,"pr_state":"MERGED","cost_proxy":3600000}`)
	}
	lines = append(lines,
		`{"engine":"claude","model":"opus","tier":"standard","owns_pr":true,"pr_state":"MERGED","cost_proxy":null}`,
		`{"engine":"claude","model":"opus","tier":"standard","owns_pr":true,"pr_state":"CLOSED","cost_proxy":3600000}`,
	)
	s := Collect(decodeRows(t, lines...))[Key{"claude", "standard", "opus"}]
	if b, ok := s.BurnPerMergedHours(); !ok || b != 1.2 {
		t.Fatalf("BurnPerMergedHours = %v, %v; want 1.2 (6h over 5 costed merged runs)", b, ok)
	}
}

func TestFloorCostedRunsPassFullyCostedRequirement(t *testing.T) {
	var rows []any
	for range 3 {
		rows = append(rows, map[string]any{
			"engine": "claude", "model": "fable-6", "tier": "standard",
			"owns_pr": true, "pr_state": "MERGED", "cost_proxy": float64(4 * 900000),
		})
	}
	s := Collect(rows)[Key{"claude", "standard", "fable-6"}]
	if b, ok := s.BurnPerMergedHours(); !ok || b != 1 {
		t.Fatalf("BurnPerMergedHours = %v, %v; want 1, true", b, ok)
	}
}

func TestFloorClass(t *testing.T) {
	raw := []byte(`{"classes":{"claude":{"cheap":["haiku*"],"standard":["x*"],"premium":["x-*",{"glob":"big?"}]}}}`)
	for _, tc := range []struct {
		engine, model, class string
		weight               int
	}{
		{"claude", "x-1", "premium", 4},
		{"claude", "xy", "standard", 2},
		{"claude", "haiku-9", "cheap", 1},
		{"claude", "big1", "premium", 4},
		{"claude", "other", "", 0},
		{"codex", "x-1", "", 0},
	} {
		class, w, ok := FloorClass(raw, tc.engine, tc.model)
		if class != tc.class || w != tc.weight || ok != (tc.class != "") {
			t.Errorf("FloorClass(%s, %s) = %q, %d, %v", tc.engine, tc.model, class, w, ok)
		}
	}
	if _, _, ok := FloorClass([]byte(`nope`), "claude", "x"); ok {
		t.Error("malformed settings must not match")
	}
}

func TestCollectAcceptsFloat64(t *testing.T) {
	rows := []any{map[string]any{
		"engine": "claude", "model": "opus", "tier": "standard",
		"owns_pr": true, "pr_state": "MERGED",
		"rework_count": float64(3), "cost_proxy": float64(1800000),
	}}
	s := Collect(rows)[Key{"claude", "standard", "opus"}]
	if s == nil || s.ReworkSum != 3 || s.Costed != 1 || s.CostMS != 1800000 {
		t.Fatalf("stats = %+v", s)
	}
}
