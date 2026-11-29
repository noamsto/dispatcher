package classes

import "testing"

func TestAutoRoute(t *testing.T) {
	for name, tc := range map[string]struct {
		doc  string
		want bool
	}{
		"absent":                  {`{"classes":{"claude":{"tiers":{"standard":{}}}}}`, true},
		"engine off":              {`{"classes":{"claude":{"autoRoute":false,"tiers":{"standard":{}}}}}`, false},
		"tier off":                {`{"classes":{"claude":{"tiers":{"standard":{"autoRoute":false}}}}}`, false},
		"tier on over engine off": {`{"classes":{"claude":{"autoRoute":false,"tiers":{"standard":{"autoRoute":true}}}}}`, true},
		"tier off over engine on": {`{"classes":{"claude":{"autoRoute":true,"tiers":{"standard":{"autoRoute":false}}}}}`, false},
	} {
		s, err := ParseSettings([]byte(tc.doc))
		if err != nil {
			t.Fatal(err)
		}
		if got := s.AutoRoute("claude", "standard"); got != tc.want {
			t.Errorf("%s: AutoRoute = %v, want %v", name, got, tc.want)
		}
	}
}

func TestClassWeight(t *testing.T) {
	for class, want := range map[string]int{"cheap": 1, "standard": 2, "premium": 4} {
		if got, ok := ClassWeight(class); !ok || got != want {
			t.Errorf("ClassWeight(%s) = %d, %v", class, got, ok)
		}
	}
	if _, ok := ClassWeight("bogus"); ok {
		t.Error("ClassWeight(bogus) is ok")
	}
}

func TestRecent(t *testing.T) {
	row := func(t0 float64, model string) any {
		return map[string]any{"engine": "claude", "tier": "standard", "model": model, "owns_pr": true, "pr_state": "MERGED", "t0_ms": t0}
	}
	rows := []any{row(100, "m"), row(50, "m"), row(200, "other"), row(300, "m")}
	if got := Recent(rows, Key{"claude", "standard", "m"}, 100); got.N != 2 || got.Merged != 2 || got.Measured() {
		t.Errorf("Recent = %+v", got)
	}
	if got := Recent(rows, Key{"claude", "standard", "none"}, 0); got.N != 0 {
		t.Errorf("Recent of an absent model = %+v", got)
	}
}
