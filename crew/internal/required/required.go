// Package required reads the status checks a base branch requires before a
// pull request may merge: repository rulesets and classic branch protection.
package required

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/gh"
)

// ErrNoneRequired means neither source names a required check; a caller treats
// that like an unreadable answer.
var ErrNoneRequired = errors.New("no required status checks found")

// Set is the required check contexts, keyed by context.
type Set map[string]bool

// Contexts is the union of the contexts the rulesets and the classic branch
// protection of base require. repo is the API path segment of the repository
// (owner/name, or the {owner}/{repo} placeholders). Any failure to read either
// source is an error: a caller must then treat every check as required.
func Contexts(ctx context.Context, g gh.Client, repo, base string) (Set, error) {
	b := url.PathEscape(base)
	set := Set{}

	out, err := g.Run(ctx, "api", "--paginate", "repos/"+repo+"/rules/branches/"+b+"?per_page=100")
	if err != nil {
		return nil, fmt.Errorf("read rules of %s: %w%s", base, err, stderrOf(err))
	}
	if err := addRules(set, out); err != nil {
		return nil, fmt.Errorf("unreadable rules of %s: %w", base, err)
	}

	out, err = g.Run(ctx, "api", "repos/"+repo+"/branches/"+b+"/protection/required_status_checks")
	if err != nil {
		if unprotected(err) {
			return nonEmpty(set, base)
		}
		return nil, fmt.Errorf("read protection of %s: %w%s", base, err, stderrOf(err))
	}
	var prot struct {
		Contexts []string `json:"contexts"`
		Checks   []struct {
			Context string `json:"context"`
		} `json:"checks"`
	}
	if err := json.Unmarshal([]byte(out), &prot); err != nil {
		return nil, fmt.Errorf("unreadable protection of %s: %w", base, err)
	}
	for _, c := range prot.Contexts {
		set[c] = true
	}
	for _, c := range prot.Checks {
		set[c.Context] = true
	}
	return nonEmpty(set, base)
}

func nonEmpty(set Set, base string) (Set, error) {
	if len(set) == 0 {
		return nil, fmt.Errorf("%w for %s", ErrNoneRequired, base)
	}
	return set, nil
}

// addRules adds the contexts of every required_status_checks rule in out, one
// JSON array per page.
func addRules(set Set, out string) error {
	dec := json.NewDecoder(strings.NewReader(out))
	for {
		var rules []struct {
			Type       string `json:"type"`
			Parameters struct {
				Checks []struct {
					Context string `json:"context"`
				} `json:"required_status_checks"`
			} `json:"parameters"`
		}
		if err := dec.Decode(&rules); errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return err
		}
		for _, r := range rules {
			if r.Type == "workflows" || r.Type == "code_scanning" {
				return fmt.Errorf("a %s rule requires checks the status contexts do not name", r.Type)
			}
			if r.Type != "required_status_checks" {
				continue
			}
			for _, c := range r.Parameters.Checks {
				set[c.Context] = true
			}
		}
	}
}

// unprotected reports the two 404s that mean the branch has no classic
// required checks; any other failure, even a 404, is not an empty answer.
func unprotected(err error) bool {
	var re *gh.RunError
	if !errors.As(err, &re) {
		return false
	}
	return strings.Contains(re.Stderr, "Branch not protected") || strings.Contains(re.Stderr, "Required status checks not enabled")
}

func stderrOf(err error) string {
	var re *gh.RunError
	if !errors.As(err, &re) {
		return ""
	}
	return " (" + strings.TrimSpace(re.Stderr) + ")"
}
