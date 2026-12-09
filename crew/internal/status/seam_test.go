package status

import "testing"

func TestReviewSeamPosted(t *testing.T) {
	const crew, from = "c1", "worker:feat/x#s1-1"
	reviewer := "role:feat/x:reviewer#s1-1"
	seam := msgRow(from, "review:c1", `{"seam":"review","review_mode":"full"}`)
	verdict := func(v string) string {
		return msgRow(reviewer, "worker:feat/x", `{"seam":"review","verdict":"`+v+`"}`)
	}
	tests := []struct {
		name   string
		engine string
		lines  []string
		want   bool
	}{
		{"claude with a full seam", "claude", []string{seam}, true},
		{"nil log", "claude", nil, false},
		{"empty log", "claude", []string{}, false},
		{"pi seam then reject", "pi", []string{seam, verdict("reject")}, false},
		{"pi seam then accept", "pi", []string{seam, verdict("accept")}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ReviewSeamPosted(tt.lines, crew, from, tt.engine)
			if err != nil || got != tt.want {
				t.Errorf("ReviewSeamPosted = %v, %v; want %v", got, err, tt.want)
			}
		})
	}
}
