package prmon

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/ciwait"
)

type step struct {
	read      PRRead
	crewMerge bool
	want      []string // event kinds, in order
}

func open(mergeable, head string) PRRead {
	return PRRead{State: "OPEN", Mergeable: mergeable, HeadRefOid: head}
}

func withState(r PRRead, state string) PRRead {
	r.State = state
	return r
}

func failing(r PRRead, name string) PRRead {
	r.Rollup = ciwait.Rollup{{Typename: "CheckRun", Name: name, Status: "COMPLETED", Conclusion: "FAILURE"}}
	return r
}

func cr(id, author, at string) Review {
	return Review{ID: id, Author: author, State: "CHANGES_REQUESTED", SubmittedAt: at}
}

func withReviews(r PRRead, decision string, rs ...Review) PRRead {
	r.ReviewDecision = decision
	r.Reviews = rs
	return r
}

func at(i int) string {
	return time.Date(2026, 1, 1, 0, 0, i, 0, time.UTC).Format(time.RFC3339)
}

func kinds(evs []Event) []string {
	var out []string
	for _, e := range evs {
		out = append(out, e.Kind)
	}
	return out
}

func runSteps(t *testing.T, start *Record, steps []step) Record {
	t.Helper()
	rec := start
	var last Record
	for i, s := range steps {
		var evs []Event
		last, evs = Decide(rec, s.read, s.crewMerge)
		if got := kinds(evs); !reflect.DeepEqual(got, s.want) {
			t.Fatalf("step %d: events = %v, want %v", i, got, s.want)
		}
		rec = &last
	}
	return last
}

func TestDecide(t *testing.T) {
	many := func(n int) []Review {
		var rs []Review
		for i := 1; i <= n; i++ {
			rs = append(rs, cr(fmt.Sprintf("r%03d", i), "bob", at(i)))
		}
		return rs
	}
	cases := []struct {
		name  string
		start *Record
		steps []step
	}{
		{"first sight mergeable", nil, []step{{read: open("MERGEABLE", "a")}}},
		{"first sight conflicting", nil, []step{{read: open("CONFLICTING", "a"), want: []string{"conflict"}}}},
		{"conflicting twice same head", nil, []step{
			{read: open("CONFLICTING", "a"), want: []string{"conflict"}},
			{read: open("CONFLICTING", "a")},
		}},
		{"conflict resolved conflict", nil, []step{
			{read: open("CONFLICTING", "a"), want: []string{"conflict"}},
			{read: open("MERGEABLE", "a"), want: []string{"conflict_resolved"}},
			{read: open("CONFLICTING", "a"), want: []string{"conflict"}},
		}},
		{"conflict unknown conflict", nil, []step{
			{read: open("CONFLICTING", "a"), want: []string{"conflict"}},
			{read: open("UNKNOWN", "a")},
			{read: open("", "a")},
			{read: open("CONFLICTING", "a")},
		}},
		{"mergeable unknown mergeable", nil, []step{
			{read: open("MERGEABLE", "a")},
			{read: open("UNKNOWN", "a")},
			{read: open("MERGEABLE", "a")},
		}},
		{"mergeable unknown conflicting", nil, []step{
			{read: open("MERGEABLE", "a")},
			{read: open("UNKNOWN", "a")},
			{read: open("CONFLICTING", "a"), want: []string{"conflict"}},
		}},
		{"new head while conflicting", nil, []step{
			{read: open("CONFLICTING", "a"), want: []string{"conflict"}},
			{read: open("CONFLICTING", "b"), want: []string{"conflict"}},
		}},
		{"failed check per head", nil, []step{
			{read: failing(open("MERGEABLE", "a"), "build"), want: []string{"check_failed"}},
			{read: failing(open("MERGEABLE", "a"), "build")},
			{read: failing(open("MERGEABLE", "b"), "build"), want: []string{"check_failed"}},
		}},
		{"unseen record behaves as nil", &Record{Worker: "w1", Common: "/c"}, []step{
			{read: withReviews(open("CONFLICTING", "a"), "APPROVED", cr("r1", "bob", at(1))), want: []string{"conflict"}},
		}},
		{"first sight old CR approved", nil, []step{
			{read: withReviews(open("MERGEABLE", "a"), "APPROVED", cr("r1", "bob", at(1)))},
			{read: withReviews(open("MERGEABLE", "a"), "APPROVED", cr("r1", "bob", at(1)))},
		}},
		{"first sight CR decision posts newest", nil, []step{
			{read: withReviews(open("MERGEABLE", "a"), "CHANGES_REQUESTED",
				cr("r1", "ann", at(1)), cr("r2", "bob", at(2))), want: []string{"changes_requested"}},
			{read: withReviews(open("MERGEABLE", "a"), "CHANGES_REQUESTED",
				cr("r1", "ann", at(1)), cr("r2", "bob", at(2)))},
		}},
		{"later new CR posts once", nil, []step{
			{read: withReviews(open("MERGEABLE", "a"), "APPROVED", cr("r1", "ann", at(1)))},
			{read: withReviews(open("MERGEABLE", "a"), "CHANGES_REQUESTED", cr("r1", "ann", at(1)), cr("r2", "bob", at(2))),
				want: []string{"changes_requested"}},
			{read: withReviews(open("MERGEABLE", "a"), "CHANGES_REQUESTED", cr("r1", "ann", at(1)), cr("r2", "bob", at(2)))},
		}},
		{"empty id keys on author and time", nil, []step{
			{read: withReviews(open("MERGEABLE", "a"), "APPROVED")},
			{read: withReviews(open("MERGEABLE", "a"), "CHANGES_REQUESTED", cr("", "bob", at(1))), want: []string{"changes_requested"}},
			{read: withReviews(open("MERGEABLE", "a"), "CHANGES_REQUESTED", cr("", "bob", at(1)))},
			{read: withReviews(open("MERGEABLE", "a"), "CHANGES_REQUESTED", cr("", "bob", at(1)), cr("", "ann", at(1))),
				want: []string{"changes_requested"}},
		}},
		{"commented and approved never fire", nil, []step{
			{read: open("MERGEABLE", "a")},
			{read: withReviews(open("MERGEABLE", "a"), "APPROVED",
				Review{ID: "c1", Author: "bob", State: "COMMENTED", SubmittedAt: at(1)},
				Review{ID: "c2", Author: "bob", State: "APPROVED", SubmittedAt: at(2)})},
		}},
		{"capped reviews never refire", nil, []step{
			{read: withReviews(open("MERGEABLE", "a"), "APPROVED", many(120)...)},
			{read: withReviews(open("MERGEABLE", "a"), "APPROVED", many(120)...)},
			{read: withReviews(open("MERGEABLE", "a"), "CHANGES_REQUESTED", many(121)...), want: []string{"changes_requested"}},
			{read: withReviews(open("MERGEABLE", "a"), "CHANGES_REQUESTED", many(121)...)},
		}},
		{"merged without marker", nil, []step{
			{read: open("MERGEABLE", "a")},
			{read: withState(open("MERGEABLE", "a"), "MERGED"), want: []string{"merged"}},
			{read: withState(open("MERGEABLE", "a"), "MERGED")},
		}},
		{"merged with marker", nil, []step{
			{read: open("MERGEABLE", "a")},
			{read: withState(open("MERGEABLE", "a"), "MERGED"), crewMerge: true},
		}},
		{"first sight terminal", nil, []step{
			{read: withState(open("MERGEABLE", "a"), "MERGED")},
		}},
		{"first sight closed", nil, []step{
			{read: withState(open("MERGEABLE", "a"), "CLOSED")},
		}},
		{"open to closed", nil, []step{
			{read: open("MERGEABLE", "a")},
			{read: withState(open("MERGEABLE", "a"), "CLOSED"), want: []string{"closed"}},
		}},
		{"no review events on terminal read", nil, []step{
			{read: open("MERGEABLE", "a")},
			{read: withReviews(withState(open("MERGEABLE", "a"), "CLOSED"), "CHANGES_REQUESTED", cr("r1", "bob", at(1))),
				want: []string{"closed"}},
		}},
		{"no conflict or check events on terminal read", nil, []step{
			{read: open("MERGEABLE", "a")},
			{read: failing(withState(open("CONFLICTING", "a"), "MERGED"), "build"), want: []string{"merged"}},
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { runSteps(t, c.start, c.steps) })
	}
}

func TestDecideRecord(t *testing.T) {
	t.Run("keeps worker and common and sets seen", func(t *testing.T) {
		got, _ := Decide(&Record{Worker: "w1", Common: "/c"}, open("MERGEABLE", "a"), false)
		if got.Worker != "w1" || got.Common != "/c" || !got.Seen || got.LastState != "OPEN" {
			t.Fatalf("record = %+v", got)
		}
	})
	t.Run("conflict then resolved", func(t *testing.T) {
		rec, _ := Decide(nil, open("CONFLICTING", "a"), false)
		if rec.MergeableEvent != "conflict" || rec.ConflictHead != "a" {
			t.Fatalf("after conflict: %+v", rec)
		}
		rec, _ = Decide(&rec, open("MERGEABLE", "a"), false)
		if rec.MergeableEvent != "conflict_resolved" {
			t.Fatalf("after resolved: %+v", rec)
		}
	})
	t.Run("failed head recorded", func(t *testing.T) {
		rec, _ := Decide(nil, failing(open("MERGEABLE", "a"), "build"), false)
		if rec.FailedHead != "a" {
			t.Fatalf("record = %+v", rec)
		}
	})
	t.Run("terminal", func(t *testing.T) {
		for _, state := range []string{"MERGED", "CLOSED"} {
			for _, crewMerged := range []bool{false, true} {
				rec, _ := Decide(&Record{Seen: true, LastState: "OPEN"}, withState(open("", "a"), state), crewMerged)
				if !rec.Terminal || rec.LastState != state {
					t.Fatalf("%s crewMerged=%v: %+v", state, crewMerged, rec)
				}
			}
		}
		rec, _ := Decide(nil, withState(open("", "a"), "MERGED"), false)
		if !rec.Terminal {
			t.Fatalf("first sight terminal: %+v", rec)
		}
	})
	t.Run("only CR keys recorded, capped at 100 with floor", func(t *testing.T) {
		var rs []Review
		for i := 1; i <= 120; i++ {
			rs = append(rs, cr(fmt.Sprintf("r%03d", i), "bob", at(i)))
		}
		rs = append(rs, Review{ID: "ok", Author: "bob", State: "APPROVED", SubmittedAt: at(130)})
		rec, _ := Decide(nil, withReviews(open("MERGEABLE", "a"), "APPROVED", rs...), false)
		if len(rec.ChangesRequested) != 100 || rec.ChangesRequested[0] != "r021" || rec.ChangesRequested[99] != "r120" {
			t.Fatalf("keys = %d first %q last %q", len(rec.ChangesRequested), rec.ChangesRequested[0], rec.ChangesRequested[99])
		}
		if rec.ReviewFloor != at(20) {
			t.Fatalf("floor = %q, want %q", rec.ReviewFloor, at(20))
		}
	})
	t.Run("empty id key", func(t *testing.T) {
		rec, _ := Decide(nil, withReviews(open("MERGEABLE", "a"), "APPROVED", cr("", "bob", at(1))), false)
		if want := []string{"bob@" + at(1)}; !reflect.DeepEqual(rec.ChangesRequested, want) {
			t.Fatalf("keys = %v, want %v", rec.ChangesRequested, want)
		}
	})
	t.Run("does not mutate input", func(t *testing.T) {
		in := &Record{Seen: true, LastState: "OPEN", ChangesRequested: []string{"r1"}}
		Decide(in, withReviews(open("MERGEABLE", "a"), "CHANGES_REQUESTED", cr("r2", "bob", at(2))), false)
		if !reflect.DeepEqual(in.ChangesRequested, []string{"r1"}) {
			t.Fatalf("input mutated: %v", in.ChangesRequested)
		}
	})
}

func TestDecideReviewFloor(t *testing.T) {
	seen := func(floor string, keys ...string) *Record {
		return &Record{Seen: true, LastState: "OPEN", ChangesRequested: keys, ReviewFloor: floor}
	}
	cases := []struct {
		name string
		rec  *Record
		rev  Review
		want int
	}{
		{"newer than floor fires", seen(at(5)), cr("x", "bob", at(6)), 1},
		{"older than floor silent", seen(at(5)), cr("x", "bob", at(4)), 0},
		{"equal to floor silent", seen(at(5)), cr("x", "bob", at(5)), 0},
		{"kept silent", seen(at(5), "x"), cr("x", "bob", at(9)), 0},
		{"unparsable silent", seen(at(5)), cr("x", "bob", "not a time"), 0},
		{"no floor fires", seen(""), cr("x", "bob", at(1)), 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, evs := Decide(c.rec, withReviews(open("MERGEABLE", "a"), "CHANGES_REQUESTED", c.rev), false)
			if len(evs) != c.want {
				t.Fatalf("events = %v, want %d", evs, c.want)
			}
		})
	}
}

func TestDecideEventShape(t *testing.T) {
	r := failing(open("CONFLICTING", "abc"), "bu\u200bild")
	r = withReviews(r, "CHANGES_REQUESTED", cr("r1", "bo\u200bb", at(1)))
	_, evs := Decide(nil, r, false)
	want := []Event{
		{"conflict", "abc", "conflicts with its base"},
		{"check_failed", "abc", `check bu\u{200B}ild failed`},
		{"changes_requested", "abc", `changes requested by bo\u{200B}b`},
	}
	if !reflect.DeepEqual(evs, want) {
		t.Fatalf("events = %+v, want %+v", evs, want)
	}

	r = open("CONFLICTING", "abc")
	r.BaseRefName = "ma\u200bin"
	r.Rollup = ciwait.Rollup{
		{Typename: "CheckRun", Name: "build", Status: "COMPLETED", Conclusion: "FAILURE"},
		{Typename: "CheckRun", Name: "lint", Status: "COMPLETED", Conclusion: "TIMED_OUT"},
	}
	_, evs = Decide(nil, r, false)
	want = []Event{
		{"conflict", "abc", `conflicts with ma\u{200B}in`},
		{"check_failed", "abc", "checks build, lint failed"},
	}
	if !reflect.DeepEqual(evs, want) {
		t.Fatalf("events = %+v, want %+v", evs, want)
	}

	rec, _ := Decide(nil, open("CONFLICTING", "abc"), false)
	_, evs = Decide(&rec, open("MERGEABLE", "abc"), false)
	if want := []Event{{"conflict_resolved", "abc", "no longer conflicts"}}; !reflect.DeepEqual(evs, want) {
		t.Fatalf("resolved = %+v", evs)
	}
	rec, _ = Decide(nil, open("MERGEABLE", "abc"), false)
	_, evs = Decide(&rec, withState(open("MERGEABLE", "abc"), "MERGED"), false)
	if want := []Event{{"merged", "abc", "merged outside crew merge"}}; !reflect.DeepEqual(evs, want) {
		t.Fatalf("merged = %+v", evs)
	}
	_, evs = Decide(&rec, withState(open("MERGEABLE", "abc"), "CLOSED"), false)
	if want := []Event{{"closed", "abc", "closed"}}; !reflect.DeepEqual(evs, want) {
		t.Fatalf("closed = %+v", evs)
	}
}
