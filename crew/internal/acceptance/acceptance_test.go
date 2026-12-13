package acceptance

import (
	"strings"
	"testing"
)

func intp(n int) *int { return &n }

func TestParse(t *testing.T) {
	cases := []struct {
		name   string
		item   string
		id     string
		kind   Kind
		cmd    string
		expect Expect
		reason string
		extra  bool
	}{
		{name: "passes", item: "AC1: `go test ./...` passes.", id: "AC1", kind: KindRunnable, cmd: "go test ./...", expect: Expect{Exit: intp(0)}},
		{name: "bold id and is clean", item: "**AC2**: `x` is clean", id: "AC2", kind: KindRunnable, cmd: "x", expect: Expect{Exit: intp(0)}},
		{name: "succeeds, case-insensitive", item: "AC1 `x` Succeeds", id: "AC1", kind: KindRunnable, cmd: "x", expect: Expect{Exit: intp(0)}},
		{name: "checkbox and prints nothing with exit", item: "[ ] AC3: `rg foo` prints nothing (exit 1).", id: "AC3", kind: KindRunnable, cmd: "rg foo", expect: Expect{Empty: true, Exit: intp(1)}},
		{name: "checked checkbox", item: "[x] AC3: `true` passes", id: "AC3", kind: KindRunnable, cmd: "true", expect: Expect{Exit: intp(0)}},
		{name: "prints nothing, any status", item: "AC4: `rg foo` prints nothing", id: "AC4", kind: KindRunnable, cmd: "rg foo", expect: Expect{Empty: true}},
		{name: "exits N", item: "AC5: `f` exits 2", id: "AC5", kind: KindRunnable, cmd: "f", expect: Expect{Exit: intp(2)}},
		{name: "trailing text", item: "AC5: `f` passes on a clean tree", id: "AC5", kind: KindRunnable, cmd: "f", expect: Expect{Exit: intp(0)}, extra: true},
		{name: "trailing requirement", item: "AC1: `make build` succeeds and the binary prints its version", id: "AC1", kind: KindRunnable, cmd: "make build", expect: Expect{Exit: intp(0)}, extra: true},
		{name: "trailing period only", item: "AC2: `x` passes.", id: "AC2", kind: KindRunnable, cmd: "x", expect: Expect{Exit: intp(0)}},
		{name: "trailing punctuation after exit", item: "AC3: `rg y` prints nothing (exit 1).", id: "AC3", kind: KindRunnable, cmd: "rg y", expect: Expect{Empty: true, Exit: intp(1)}},
		{name: "trailing text after exits N", item: "AC4: `f` exits 2 twice", id: "AC4", kind: KindRunnable, cmd: "f", expect: Expect{Exit: intp(2)}, extra: true},
		{name: "no verb", item: "AC6: `crew verify --help` prints usage", id: "AC6", kind: KindFree},
		{name: "pass is not passes", item: "AC6: `a` pass", id: "AC6", kind: KindFree},
		{name: "CI item is never runnable", item: "AC7: CI `check` passes", id: "AC7", kind: KindFree},
		{name: "CI text anywhere", item: "AC8: `gh run watch` passes on CI", id: "AC8", kind: KindFree},
		{name: "manual", item: "AC9 (manual: needs a human): PR body states X", id: "AC9", kind: KindManual, reason: "needs a human"},
		{name: "manual with colon id", item: "AC9: (manual: eyes) look", id: "AC9", kind: KindManual, reason: "eyes"},
		{name: "manual without reason", item: "AC10 (manual: ): x", id: "AC10", kind: KindFree},
		{name: "no id", item: "`true` passes", kind: KindFree},
		{name: "verb must follow the first span", item: "AC11: `a` and `b` pass", id: "AC11", kind: KindFree},
		{name: "text before the span", item: "AC12: run `x` passes", id: "AC12", kind: KindFree},
		{name: "conditional prose before the span", item: "AC14: On a host without X, `y` exits 0", id: "AC14", kind: KindFree},
		{name: "exit overflow", item: "AC13: `x` exits 99999999999999999999", id: "AC13", kind: KindFree},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			items := Parse("## Acceptance\n- " + tc.item + "\n")
			if len(items) != 1 {
				t.Fatalf("got %d items, want 1", len(items))
			}
			got := items[0]
			if got.Text != tc.item || got.ID != tc.id || got.Kind != tc.kind || got.Cmd != tc.cmd || got.Reason != tc.reason || got.Extra != tc.extra {
				t.Errorf("got %+v", got)
			}
			if got.Expect.String() != tc.expect.String() || (got.Expect.Exit == nil) != (tc.expect.Exit == nil) {
				t.Errorf("expect %q, want %q", got.Expect, tc.expect)
			}
		})
	}
}

func TestParseOrderAndFilters(t *testing.T) {
	doc := "## Acceptance\n- AC1: `a` passes\n- AC2 (manual: eyes)\n- free text\n- AC4: `b` exits 1\n\n## Notes\n- AC5: `c` passes\n"
	items := Parse(doc)
	if len(items) != 4 {
		t.Fatalf("got %d items, want 4", len(items))
	}
	var run, man []string
	for _, it := range Runnable(items) {
		run = append(run, it.ID)
	}
	for _, it := range Manual(items) {
		man = append(man, it.ID)
	}
	if strings.Join(run, ",") != "AC1,AC4" || strings.Join(man, ",") != "AC2" {
		t.Errorf("runnable %v, manual %v", run, man)
	}
}

func TestParseContinuationIsExtra(t *testing.T) {
	cases := []struct {
		name  string
		doc   string
		extra []bool
	}{
		{name: "wrapped line", doc: "## Acceptance\n- AC1: `go test ./...` passes\n  and the README documents the new flag\n", extra: []bool{true}},
		{name: "sub-bullet", doc: "## Acceptance\n- AC2: `x` passes\n  - and the output names every file\n- AC3: `y` passes\n", extra: []bool{true, false}},
		{name: "next item follows", doc: "## Acceptance\n- AC1: `a` passes\n- AC2: `b` passes\n\n## Notes\nprose\n", extra: []bool{false, false}},
		{name: "requirement after fence", doc: "## Acceptance\n- AC1: `a` passes\n  ```\n  out\n  ```\n  and the README documents it\n", extra: []bool{true}},
		{name: "fence then next item", doc: "## Acceptance\n- AC1: `a` passes\n  ```\n  out\n  ```\n- AC2: `b` passes\n", extra: []bool{true, false}},
		{name: "blank then unindented prose", doc: "## Acceptance\n- AC1: `a` passes\n\nSome closing prose.\n", extra: []bool{false}},
		{name: "blank then indented paragraph", doc: "## Acceptance\n- AC1: `a` passes\n\n  and the README documents it\n", extra: []bool{true}},
		{name: "blank then unindented fence", doc: "## Acceptance\n- AC1: `a` passes\n\n```\nout\n```\n", extra: []bool{false}},
		{name: "unindented after indented paragraph", doc: "## Acceptance\n- AC1: `a` passes\n\n  more\nlazy\n", extra: []bool{true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			items := Parse(tc.doc)
			if len(items) != len(tc.extra) {
				t.Fatalf("got %d items, want %d", len(items), len(tc.extra))
			}
			for i, it := range items {
				if it.Kind != KindRunnable || it.Extra != tc.extra[i] {
					t.Errorf("item %d: got %+v, want runnable with Extra %v", i, it, tc.extra[i])
				}
			}
		})
	}
}

func TestExpectString(t *testing.T) {
	cases := []struct {
		e    Expect
		want string
	}{
		{Expect{Exit: intp(0)}, "exit 0"},
		{Expect{Empty: true}, "empty"},
		{Expect{Empty: true, Exit: intp(1)}, "empty, exit 1"},
		{Expect{Exit: intp(2)}, "exit 2"},
	}
	for _, tc := range cases {
		if got := tc.e.String(); got != tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
	}
}

func TestItemsHash(t *testing.T) {
	doc := func(header, cmd string) string {
		return header + "\n\n## Acceptance\n- AC1: `" + cmd + "` passes\n- AC2 (manual: eyes)\n- free text\n"
	}
	base := ItemsHash(Parse(doc("tier: standard", "go test")))
	if base != ItemsHash(Parse(doc("tier: deep\nengine: pi", "go test"))) {
		t.Error("a header edit changed the hash")
	}
	if base == ItemsHash(Parse(doc("tier: standard", "go vet"))) {
		t.Error("a command change kept the hash")
	}
	if base == ItemsHash(Parse(doc("tier: standard", "go test` passes and more `x"))) {
		t.Error("adding a trailing requirement kept the hash")
	}
	if ItemsHash(nil) == base {
		t.Error("an empty list hashes like a full one")
	}
}

func TestVerifiedIDs(t *testing.T) {
	doc := "## Acceptance\n- AC1: `a` passes\n- AC2: `b` passes and the log is tidy\n- AC3 (manual: eyes)\n- AC4 free text\n- AC5: `c` passes\n- ac5: the pane redraws\n- AC6: `d` exits 1.\n- AC7: `e` passes\n- AC7: `f` passes then more\n"
	if got := strings.Join(VerifiedIDs(Parse(doc)), ","); got != "AC1,AC6" {
		t.Errorf("VerifiedIDs = %q, want AC1,AC6", got)
	}
}
