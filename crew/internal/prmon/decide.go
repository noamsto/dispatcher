package prmon

import (
	"slices"
	"strings"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/ciwait"
	"github.com/noamsto/dispatcher/crew/internal/invisible"
)

// ID is "owner/name#N" with owner/name lowercased.
type ID string

// Target is one watched PR.
type Target struct {
	ID     ID
	Repo   string // owner/name as in the pr_url (lowercased)
	Number int
	URL    string
	Worker string // pr_open row's from
	Common string // resolved clone git common dir
}

// Review is the part of a PR review the monitor reads; bodies are never kept.
type Review struct {
	ID          string
	Author      string
	State       string
	SubmittedAt string
}

// PRRead is one `pr view` result.
type PRRead struct {
	State          string // OPEN|MERGED|CLOSED
	Mergeable      string // MERGEABLE|CONFLICTING|UNKNOWN|""
	HeadRefOid     string
	HeadRefName    string
	BaseRefName    string
	Rollup         ciwait.Rollup
	ReviewDecision string
	Reviews        []Review
}

// Record is the persisted per-PR dedupe state.
type Record struct {
	Worker           string   `json:"worker"`
	Common           string   `json:"common"`
	LastState        string   `json:"last_state"`
	ConflictHead     string   `json:"conflict_head"`
	MergeableEvent   string   `json:"mergeable_event"` // "conflict" | "conflict_resolved" | ""
	FailedHead       string   `json:"failed_head"`
	ChangesRequested []string `json:"changes_requested"` // review keys, newest last, capped
	ReviewFloor      string   `json:"review_floor"`      // RFC3339 submittedAt of the newest trimmed key
	Terminal         bool     `json:"terminal"`
	Seen             bool     `json:"seen"`                // a read has been applied; !Seen = first sight
	NotFound         int      `json:"not_found,omitempty"` // consecutive reads that found no such PR
}

// Event is one bus row to post. Kind is conflict, conflict_resolved,
// check_failed, changes_requested, merged or closed.
type Event struct{ Kind, Head, Detail string }

const maxReviewKeys = 100

// Decide applies one read to rec (nil rec or !rec.Seen is first sight: it
// keeps Worker/Common and sets Seen) and returns the events to post and the
// updated record. crewMerged reports a crew-merge marker for the PR.
func Decide(rec *Record, r PRRead, crewMerged bool) (Record, []Event) {
	var out Record
	first := rec == nil || !rec.Seen
	if rec != nil {
		out = *rec
		out.ChangesRequested = slices.Clone(rec.ChangesRequested)
	}
	wasOpen := !first && rec.LastState == "OPEN"
	out.Seen = true
	out.LastState = r.State

	if r.State != "OPEN" {
		out.Terminal = true
		switch {
		case !wasOpen:
			return out, nil
		case r.State == "MERGED" && !crewMerged:
			return out, []Event{{"merged", r.HeadRefOid, "merged outside crew merge"}}
		case r.State == "CLOSED":
			return out, []Event{{"closed", r.HeadRefOid, "closed"}}
		}
		return out, nil
	}

	var evs []Event
	head := r.HeadRefOid
	switch {
	case ciwait.Conflicting(r.Mergeable):
		if out.MergeableEvent != "conflict" || out.ConflictHead != head {
			out.MergeableEvent, out.ConflictHead = "conflict", head
			base := "its base"
			if r.BaseRefName != "" {
				base = invisible.Escape(r.BaseRefName)
			}
			evs = append(evs, Event{"conflict", head, "conflicts with " + base})
		}
	case r.Mergeable == "MERGEABLE" && out.MergeableEvent == "conflict":
		out.MergeableEvent = "conflict_resolved"
		evs = append(evs, Event{"conflict_resolved", head, "no longer conflicts"})
	}

	if names := ciwait.FailedChecks(r.Rollup, nil); len(names) > 0 && out.FailedHead != head {
		out.FailedHead = head
		for i, n := range names {
			names[i] = invisible.Escape(n)
		}
		detail := "check " + names[0] + " failed"
		if len(names) > 1 {
			detail = "checks " + strings.Join(names, ", ") + " failed"
		}
		evs = append(evs, Event{"check_failed", head, detail})
	}

	return out, append(evs, decideReviews(&out, r, first)...)
}

// decideReviews records the read's CHANGES_REQUESTED reviews in rec and
// returns the changes_requested events they fire.
func decideReviews(rec *Record, r PRRead, first bool) []Event {
	var crs []Review
	for _, v := range r.Reviews {
		if v.State == "CHANGES_REQUESTED" {
			crs = append(crs, v)
		}
	}
	slices.SortStableFunc(crs, func(a, b Review) int {
		return parseTime(a.SubmittedAt).Compare(parseTime(b.SubmittedAt))
	})

	var fire []Review
	if first {
		if r.ReviewDecision == "CHANGES_REQUESTED" && len(crs) > 0 {
			fire = crs[len(crs)-1:]
		}
	} else {
		for _, v := range crs {
			if !slices.Contains(rec.ChangesRequested, reviewKey(v)) && after(v.SubmittedAt, rec.ReviewFloor) {
				fire = append(fire, v)
			}
		}
	}

	times := make(map[string]string, len(crs))
	for _, v := range crs {
		k := reviewKey(v)
		times[k] = v.SubmittedAt
		if !slices.Contains(rec.ChangesRequested, k) {
			rec.ChangesRequested = append(rec.ChangesRequested, k)
		}
	}
	if over := len(rec.ChangesRequested) - maxReviewKeys; over > 0 {
		for _, k := range rec.ChangesRequested[:over] {
			if t, ok := times[k]; ok && (rec.ReviewFloor == "" || after(t, rec.ReviewFloor)) {
				rec.ReviewFloor = t
			}
		}
		rec.ChangesRequested = rec.ChangesRequested[over:]
	}

	var evs []Event
	for _, v := range fire {
		evs = append(evs, Event{"changes_requested", r.HeadRefOid, "changes requested by " + invisible.Escape(v.Author)})
	}
	return evs
}

func reviewKey(v Review) string {
	if v.ID != "" {
		return v.ID
	}
	return v.Author + "@" + v.SubmittedAt
}

func parseTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339, s)
	return t
}

// after reports whether submittedAt is later than floor; an empty floor
// accepts anything and an unparsable time is never newer.
func after(submittedAt, floor string) bool {
	if floor == "" {
		return true
	}
	t, err := time.Parse(time.RFC3339, submittedAt)
	if err != nil {
		return false
	}
	f, err := time.Parse(time.RFC3339, floor)
	return err == nil && t.After(f)
}
