package required_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/gh"
	"github.com/noamsto/dispatcher/crew/internal/gh/ghtest"
	"github.com/noamsto/dispatcher/crew/internal/required"
)

const (
	rulesIn = "api --paginate repos/o/r/rules/branches/main?per_page=100"
	protIn  = "api repos/o/r/branches/main/protection/required_status_checks"

	ruleset = `[{"type":"pull_request","parameters":{}},{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"check"},{"context":"lint"}]}}]`
)

func notFound(msg string) error {
	return &gh.RunError{Err: errors.New("exit status 1"), Stderr: "gh: " + msg + " (HTTP 404)"}
}

func fake(rules, prot func() (string, error)) *ghtest.Fake {
	return &ghtest.Fake{Func: func(args []string) (string, error) {
		switch strings.Join(args, " ") {
		case rulesIn:
			return rules()
		case protIn:
			return prot()
		}
		return "", fmt.Errorf("no answer for %v", args)
	}}
}

func ok(s string) func() (string, error) { return func() (string, error) { return s, nil } }
func fail(err error) func() (string, error) {
	return func() (string, error) { return "", err }
}

func TestContexts(t *testing.T) {
	unprotected := notFound("Branch not protected")
	tests := []struct {
		name  string
		g     *ghtest.Fake
		base  string
		want  []string
		fails string
	}{
		{name: "ruleset only", g: fake(ok(ruleset), fail(unprotected)), base: "main", want: []string{"check", "lint"}},
		{name: "protection contexts", g: fake(ok(`[]`), ok(`{"contexts":["ci/x"],"checks":[]}`)), base: "main", want: []string{"ci/x"}},
		{name: "protection checks", g: fake(ok(`[]`), ok(`{"contexts":[],"checks":[{"context":"build","app_id":1}]}`)), base: "main", want: []string{"build"}},
		{name: "union", g: fake(ok(ruleset), ok(`{"contexts":["ci/x"],"checks":[{"context":"build"}]}`)), base: "main", want: []string{"check", "lint", "ci/x", "build"}},
		{name: "checks not enabled", g: fake(ok(ruleset), fail(notFound("Required status checks not enabled"))), base: "main", want: []string{"check", "lint"}},
		{name: "paginated arrays", g: fake(ok(ruleset+"\n"+`[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"more"}]}}]`), fail(unprotected)), base: "main", want: []string{"check", "lint", "more"}},
		{name: "nothing required", g: fake(ok(`[]`), fail(unprotected)), base: "main", fails: "no required status checks found for main"},
		{name: "workflows rule", g: fake(ok(`[{"type":"workflows","parameters":{}}]`+"\n"+ruleset), fail(unprotected)), base: "main", fails: "workflows"},
		{name: "code scanning rule", g: fake(ok(`[{"type":"code_scanning","parameters":{}}]`+"\n"+ruleset), fail(unprotected)), base: "main", fails: "code_scanning"},
		{name: "protection 403", g: fake(ok(ruleset), fail(&gh.RunError{Err: errors.New("exit status 1"), Stderr: "gh: Resource not accessible (HTTP 403)"})), base: "main", fails: "403"},
		{name: "protection 404 of another kind", g: fake(ok(ruleset), fail(notFound("Not Found"))), base: "main", fails: "Not Found"},
		{name: "rules error", g: fake(fail(errors.New("boom")), fail(unprotected)), base: "main", fails: "boom"},
		{name: "bad rules json", g: fake(ok(`{nope`), fail(unprotected)), base: "main", fails: "rules"},
		{name: "bad protection json", g: fake(ok(`[]`), ok(`{nope`)), base: "main", fails: "protection"},
		{name: "slash escaped", g: &ghtest.Fake{Out: map[string]string{
			"api --paginate repos/o/r/rules/branches/feat%2Fx?per_page=100":     `[]`,
			"api repos/o/r/branches/feat%2Fx/protection/required_status_checks": `{"contexts":["c"]}`,
		}}, base: "feat/x", want: []string{"c"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := required.Contexts(t.Context(), tt.g, "o/r", tt.base)
			if tt.fails != "" {
				if err == nil || !strings.Contains(err.Error(), tt.fails) {
					t.Fatalf("err = %v, want it to contain %q", err, tt.fails)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(tt.want) {
				t.Errorf("set = %v, want %v", got, tt.want)
			}
			for _, w := range tt.want {
				if !got[w] {
					t.Errorf("set = %v, lacks %q", got, w)
				}
			}
		})
	}
}
