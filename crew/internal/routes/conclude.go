package routes

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/classes"
)

const dayMS = 24 * 60 * 60 * 1000

// settlement is where a committed run stands for the trial's fold.
type settlement int

const (
	unsettled settlement = iota // running, not yet rated, or holding an open PR
	unmerged
	merged
)

// settle reads a committed run's ratings row (nil when the sweep has not rated
// it). A run that owns a PR settles with the PR; one that does not settles
// unmerged once done, failed, reaped or superseded by a later dispatch on its
// branch, which is an outcome of its own only through the PR it owns.
func settle(row map[string]any) settlement {
	switch {
	case row == nil:
		return unsettled
	case row["owns_pr"] == true:
		switch row["pr_state"] {
		case "MERGED":
			return merged
		case "CLOSED":
			return unmerged
		}
		return unsettled
	case row["reaped"] == true, row["window_end_ms"] != nil, row["terminal_state"] == "done", row["terminal_state"] == "failed":
		return unmerged
	}
	return unsettled
}

// armFold is one arm's committed runs. Stats counts every run, an unsettled one
// as unmerged: it is only read once nothing is left to wait for.
type armFold struct {
	stats                  classes.Stats
	settled, shaky, merged int
	superseded             int
}

func (f *armFold) add(row map[string]any, s settlement) {
	if s == unsettled {
		f.shaky++
	} else {
		f.settled++
	}
	if s == merged {
		f.merged++
	}
	// A run that owns its PR settles by the PR; a later dispatch supersedes only one without.
	if row["owns_pr"] != true && row["window_end_ms"] != nil {
		f.superseded++
	}
	if row == nil {
		f.stats.N++
		f.stats.Failed++
		return
	}
	f.stats.Add(row)
}

// foldTrial joins the ratings rows to the trial's committed tokens; a row whose
// token is not committed is not evidence.
func foldTrial(t Trial, rows []any) map[string]*armFold {
	byToken := map[string]map[string]any{}
	for _, r := range rows {
		row, _ := r.(map[string]any)
		stamp, _ := row["trial"].(map[string]any)
		if token, _ := stamp["token"].(string); token != "" {
			byToken[token] = row
		}
	}
	out := map[string]*armFold{t.Arms[0]: {}, t.Arms[1]: {}}
	for _, a := range t.Committed {
		row := byToken[a.Token]
		out[a.Arm].add(row, settle(row))
	}
	return out
}

// Conclude settles every active or evaluating routing trial the ratings rows
// can decide: it marks a trial evaluating once each arm has per_arm settled
// runs, and concludes it when nothing is left running or holding an open PR, or
// at max_days. A winner at most as costly as the tier row's class is written as
// a route; an opted-out or costlier winner only prints the promote command. It
// never fails the sweep that runs it: problems are stderr lines, and a worker
// session or one without a crew to announce to does nothing.
func Conclude(rows []any, env classes.Env, stderr io.Writer) {
	env = env.WithDefaults()
	if env.Getenv("CREW_WORKER_ID") != "" {
		return
	}
	if _, err := env.Target(); err != nil {
		return
	}
	path := StatePath(env.Getenv)
	st, warnings := Load(path)
	if len(warnings) > 0 {
		for _, w := range warnings {
			say(stderr, "crew rate: %s\n", w)
		}
		say(stderr, "crew rate: route conclusion skipped: fix or remove %s\n", path)
		return
	}
	for _, t := range st.Trials {
		if t.State != Active && t.State != Evaluating {
			continue
		}
		var note string
		err := mutate(env, func(st *State, now int64) (string, error) {
			s, err := env.LoadSettings()
			if err != nil {
				return "", err
			}
			body, n, err := concludeTrial(st, t.ID, rows, s, now)
			note = n
			return body, err
		})
		var announce *AnnounceError
		switch {
		case err == nil:
		case errors.Is(err, errNoChange):
			continue
		case errors.As(err, &announce):
			say(stderr, "crew rate: route %s: warning: %v\n", classes.CleanID(t.ID), err)
		default:
			say(stderr, "crew rate: routing trial %s: %v\n", classes.CleanID(t.ID), err)
			if errors.Is(err, errBusy) || errors.Is(err, errUnusable) {
				return
			}
			continue
		}
		if note != "" {
			say(stderr, "%s\n", note)
		}
	}
}

// concludeTrial moves trial id forward as far as rows allow. It returns the
// announcement, and a stderr line when the winner needs the owner.
func concludeTrial(st *State, id string, rows []any, s classes.Settings, now int64) (body, note string, err error) {
	i := slices.IndexFunc(st.Trials, func(t Trial) bool { return t.ID == id })
	if i < 0 || (st.Trials[i].State != Active && st.Trials[i].State != Evaluating) {
		return "", "", errNoChange
	}
	t := &st.Trials[i]
	if len(rows) == 0 {
		// An unreadable or empty store says nothing; max-days must not read it as no runs.
		return "", "", errNoChange
	}
	folds := foldTrial(*t, rows)
	a, b := t.Arms[0], t.Arms[1]
	maxed := now >= t.StartedTS+int64(t.MaxDays)*dayMS
	ready := folds[a].settled >= t.PerArm && folds[b].settled >= t.PerArm
	label := fmt.Sprintf("routing trial %s (%s %s, cohort %s)", classes.CleanID(t.ID), t.Engine, t.Tier, t.Cohort)
	switch {
	case !ready && !maxed:
		return "", "", errNoChange
	case !ready:
		t.State = Inconclusive
		return fmt.Sprintf("%s inconclusive at max-days: settled runs %s %d, %s %d, each arm needs %d; no route changes",
			label, classes.CleanID(a), folds[a].settled, classes.CleanID(b), folds[b].settled, t.PerArm), "", nil
	case folds[a].shaky+folds[b].shaky > 0 && !maxed:
		if t.State == Evaluating {
			return "", "", errNoChange
		}
		t.State = Evaluating
		return fmt.Sprintf("%s evaluating: waiting for %d running or open-PR runs; no more assignments",
			label, folds[a].shaky+folds[b].shaky), "", nil
	}

	sa, sb := folds[a].stats, folds[b].stats
	failA, failB := classes.Guardrails(sa, sb), classes.Guardrails(sb, sa)
	var winner, loser string
	switch {
	case len(failA) == 0 && len(failB) > 0:
		winner, loser = a, b
	case len(failB) == 0 && len(failA) > 0:
		winner, loser = b, a
	case len(failA) == 0:
		// Both pass, so merge rate and rework tie and burn is measured for both.
		ba, _ := sa.BurnPerMergedHours()
		bb, _ := sb.BurnPerMergedHours()
		wa, _ := classes.ClassWeight(a)
		wb, _ := classes.ClassWeight(b)
		winner, loser = a, b
		if cmp.Or(cmp.Compare(bb, ba), cmp.Compare(wb, wa)) < 0 {
			winner, loser = b, a
		}
	default:
		// Neither passes: nothing changes, and the trial ends without a winner.
		t.State = Inconclusive
		return fmt.Sprintf("%s inconclusive: neither arm passes the guardrails (%s: %s; %s: %s); no route changes",
			label, classes.CleanID(a), classes.CleanID(strings.Join(failA, ", ")), classes.CleanID(b), classes.CleanID(strings.Join(failB, ", "))), "", nil
	}
	t.State = Concluded
	stats := map[string]classes.Stats{a: sa, b: sb}
	why := fmt.Sprintf("trial %s: %s", classes.CleanID(t.ID), classes.Numbers(stats[winner], stats[loser]))
	w := classes.CleanID(winner)
	if t.Tier == "deep" {
		return fmt.Sprintf("%s concluded: %s won (%s); no route written: deep is not routed", label, w, why),
			fmt.Sprintf("crew rate: route %s %s %s: %s won trial %s; deep is not routed", t.Engine, t.Tier, t.Cohort, w, classes.CleanID(t.ID)), nil
	}
	promote := fmt.Sprintf("crew route promote %s %s %s %s", t.Engine, t.Tier, t.Cohort, w)
	proposed := func(reason string) (string, string, error) {
		return fmt.Sprintf("%s concluded: %s won (%s); no route written: %s; owner: %s", label, w, why, reason, promote),
			fmt.Sprintf("crew rate: route %s %s %s: %s won trial %s; %s — %s", t.Engine, t.Tier, t.Cohort, w, classes.CleanID(t.ID), reason, promote), nil
	}

	tierClass := s.Classes[t.Engine].Tiers[t.Tier].Class
	repo := ""
	if t.Repo != nil {
		repo = *t.Repo
	}
	m := st.scope(repo)
	key := routeKey(t.Engine, t.Tier, t.Cohort)
	r := m[key]
	ww, wok := classes.ClassWeight(winner)
	tw, tok := classes.ClassWeight(tierClass)
	switch other, clash := overlapping(m, key); {
	case !s.AutoRoute(t.Engine, t.Tier):
		return proposed("auto-routing is off")
	case !wok || !tok || ww > tw:
		return proposed("it costs more than the tier class " + classes.CleanID(tierClass))
	case r.IsVetoed(winner):
		return proposed("the class is vetoed for this cohort")
	case clash:
		return proposed("conflicting route " + other + " at equal specificity")
	}
	merge, _ := stats[loser].MergeRate()
	rework, _ := stats[winner].Rework()
	from := cmp.Or(r.Default, tierClass)
	if from != winner {
		r.Push(classes.Change{From: from, To: winner, TS: now, By: "auto", Why: why})
	}
	r.Default, r.Trial, r.Suspended, r.Stale, r.Since = winner, t.ID, nil, false, now
	r.Baseline = &Baseline{Source: "trial", LoserMerge: merge, WinnerRework: rework}
	m[key] = r
	return fmt.Sprintf("route %s %s %s%s: %s → %s (auto): %s; undo: crew route revert %s %s %s",
		t.Engine, t.Tier, t.Cohort, repoNote(repo), classes.CleanID(from), w, why, t.Engine, t.Tier, t.Cohort), "", nil
}

func say(w io.Writer, format string, args ...any) { _, _ = fmt.Fprintf(w, format, args...) }
