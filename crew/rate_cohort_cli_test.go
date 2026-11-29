package main

import (
	"slices"
	"testing"
)

// TestRateCohortFlagBinds: --cohort is bare under --report and takes its
// k=v list as the next word or after `=` under --advise, without eating the
// engine and tier positionals.
func TestRateCohortFlagBinds(t *testing.T) {
	for _, tc := range []struct {
		name       string
		args       []string
		set        bool
		filter     string
		positional []string
	}{
		{"bare under report", []string{"rate", "--report", "--cohort"}, true, "", nil},
		{"bare before json", []string{"rate", "--report", "--cohort", "--json"}, true, "", nil},
		{"spaced value", []string{"rate", "--advise", "claude", "standard", "--cohort", "plan=provided,spec_clean=true"}, true, "plan=provided,spec_clean=true", []string{"claude", "standard"}},
		{"value first", []string{"rate", "--advise", "--cohort", "plan=provided", "claude", "standard"}, true, "plan=provided", []string{"claude", "standard"}},
		{"equals value", []string{"rate", "--advise", "--cohort=plan=provided", "claude", "standard"}, true, "plan=provided", []string{"claude", "standard"}},
		{"absent", []string{"rate", "--report"}, false, "", nil},
	} {
		p, ok := parseCrew(tc.args)
		c := p.typed.Rate
		if !ok || p.refusal != nil || c.Cohort.Set != tc.set || c.Cohort.Filter != tc.filter || !slices.Equal(c.Args, tc.positional) {
			t.Errorf("%s: ok %v, refusal %+v, rate %+v", tc.name, ok, p.refusal, c)
		}
	}
}
