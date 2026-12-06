package git_test

import (
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/git"
)

func TestOnGitHub(t *testing.T) {
	for origin, want := range map[string]bool{
		"":                                    true,
		"https://github.com/acme/alpha.git":   true,
		"  https://GitHub.com/acme/alpha\n":   true,
		"ssh://git@github.com/acme/alpha.git": true,
		"git@github.com:acme/alpha.git":       true,
		"https://gitlab.com/acme/alpha.git":   false,
		"ssh://git@gitlab.com/acme/alpha.git": false,
		"git@gitlab.com:acme/alpha.git":       false,
		"https://github.com.evil.io/a/b":      false,
		"ssh://git@ssh.github.com:443/a/b":    true,
		"git@github-work:acme/alpha.git":      true,
		"github.com:acme/alpha.git":           true,
		"/srv/git/alpha.git":                  false,
	} {
		if got := git.OnGitHub(origin); got != want {
			t.Errorf("OnGitHub(%q) = %v, want %v", origin, got, want)
		}
	}
}

func TestGitHubSlug(t *testing.T) {
	for origin, want := range map[string]string{
		"https://github.com/o/n.git":   "o/n",
		"git@github.com:o/n.git":       "o/n",
		"ssh://git@github.com/o/n.git": "o/n",
		"gh:o/n":                       "o/n",
		"https://github.com/o/n.git\n": "o/n",
	} {
		if got, ok := git.GitHubSlug(origin); !ok || got != want {
			t.Errorf("GitHubSlug(%q) = %q, %v; want %q, true", origin, got, ok, want)
		}
	}
	for _, origin := range []string{"https://gitlab.com/o/n", "", "https://github.com/o"} {
		if got, ok := git.GitHubSlug(origin); ok {
			t.Errorf("GitHubSlug(%q) = %q, true; want false", origin, got)
		}
	}
}
