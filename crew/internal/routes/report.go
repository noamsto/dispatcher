package routes

import (
	"fmt"
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/classes"
)

// ArmTally is one arm's committed runs as `crew rate --report` and `crew trial
// status` show them. Settlement is conclusion's, so the counts agree with the
// verdict the trial will reach.
type ArmTally struct {
	Arm, Model                             string
	Committed, Settled, Merged, Superseded int
	// Fails is the guardrails this arm fails against the other. It is read only
	// once conclusion would judge the trial: every arm has per_arm settled runs,
	// and nothing is left running or max-days has passed.
	Fails []string
}

// Tally counts each arm of t against the ratings rows, in Arms order, at now.
func Tally(t Trial, rows []any, now int64) []ArmTally {
	folds := foldTrial(t, rows)
	a, b := t.Arms[0], t.Arms[1]
	sa, sb := folds[a].stats, folds[b].stats
	ready := folds[a].settled >= t.PerArm && folds[b].settled >= t.PerArm
	maxed := now >= t.StartedTS+int64(t.MaxDays)*dayMS
	var fails [2][]string
	if ready && (folds[a].shaky+folds[b].shaky == 0 || maxed) {
		fails = [2][]string{classes.Guardrails(sa, sb), classes.Guardrails(sb, sa)}
	}
	return []ArmTally{
		newArmTally(t, a, folds[a], fails[0]),
		newArmTally(t, b, folds[b], fails[1]),
	}
}

func newArmTally(t Trial, arm string, f *armFold, fails []string) ArmTally {
	return ArmTally{
		Arm: arm, Model: t.ArmModels[arm],
		Committed: f.settled + f.shaky, Settled: f.settled, Merged: f.merged, Superseded: f.superseded,
		Fails: fails,
	}
}

// Line is the arm's counts, then the guardrails it fails.
func (a ArmTally) Line() string {
	line := fmt.Sprintf("%s %s: committed %d, settled %d, merged %d, superseded %d",
		classes.CleanID(a.Arm), classes.CleanID(a.Model), a.Committed, a.Settled, a.Merged, a.Superseded)
	if len(a.Fails) > 0 {
		line += "; fails " + classes.CleanID(strings.Join(a.Fails, ", "))
	}
	return line
}

// ReportLines is the "Routing trials" section `crew rate --report` appends: each
// trial with its per-arm counts. It is nil with no trials, so the report is
// unchanged for an owner who declared none.
func ReportLines(rows []any, env classes.Env) []string {
	env = env.WithDefaults()
	st, warnings := Load(StatePath(env.Getenv))
	if len(warnings) > 0 {
		return []string{"Routing trials: unavailable (" + strings.TrimPrefix(warnings[0], warnPrefix) + ")"}
	}
	if len(st.Trials) == 0 {
		return nil
	}
	now := env.Now().UnixMilli()
	out := []string{"Routing trials:"}
	for _, t := range st.Trials {
		out = append(out, fmt.Sprintf("  %s %s %s cohort %s, %s, refused %d",
			classes.CleanID(t.ID), t.Engine, t.Tier, classes.CleanID(t.Cohort), t.State, t.Refused))
		for _, a := range Tally(t, rows, now) {
			out = append(out, "    "+a.Line())
		}
	}
	return out
}
