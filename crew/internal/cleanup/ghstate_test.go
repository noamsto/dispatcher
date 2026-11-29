package cleanup

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/gh"
	"github.com/noamsto/dispatcher/crew/internal/gh/ghtest"
	"github.com/noamsto/dispatcher/crew/internal/reap"
)

func TestGhStateReadsPRFresh(t *testing.T) {
	log := filepath.Join(t.TempDir(), "calls.log")
	ghtest.Bins(t, map[string]string{
		"forged": "echo \"forged $*\" >> " + log + "\necho MERGED\n",
		"gh":     "echo \"gh $*\" >> " + log + "\necho OPEN\n",
	})
	o := Options{Reap: reap.Options{Probes: reap.Probes{Gh: gh.Exec{}}}}
	if got := o.ghState(context.Background(), "pr", "7"); got != "MERGED" {
		t.Errorf("pr state = %q, want forged's answer", got)
	}
	if got := o.ghState(context.Background(), "issue", "7"); got != "OPEN" {
		t.Errorf("issue state = %q, want gh's answer", got)
	}
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	want := "forged pr view 7 --json state --jq .state --max-age 0\ngh issue view 7 --json state --jq .state"
	if got := strings.TrimSpace(string(raw)); got != want {
		t.Errorf("calls = %q, want %q", got, want)
	}
}
