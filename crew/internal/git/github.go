package git

import (
	neturl "net/url"
	"strings"
	"unicode"
)

// OnGitHub is whether origin names a github.com remote, in its https, ssh or
// scp-like form. An empty origin is not known to be elsewhere.
func OnGitHub(origin string) bool {
	origin = firstLine(origin)
	if origin == "" {
		return true
	}
	var host string
	if u, err := neturl.Parse(origin); err == nil && u.Host != "" {
		host = u.Hostname()
	} else if h, _, ok := strings.Cut(origin, ":"); ok {
		host = h
		if _, after, found := strings.Cut(h, "@"); found {
			host = after
		}
	} else {
		return false
	}
	host = strings.ToLower(host)
	// A dotless host is an ssh config alias, which may well be GitHub.
	return host == "github.com" || strings.HasSuffix(host, ".github.com") || !strings.Contains(host, ".")
}

// GitHubSlug is owner/name of a github.com origin, and false for any other.
// It is not RepoSlug, which keeps the `ssh://` of `ssh://git@host/…`.
func GitHubSlug(origin string) (string, bool) {
	origin = firstLine(origin)
	if origin == "" || !OnGitHub(origin) {
		return "", false
	}
	path := strings.TrimSuffix(origin, ".git")
	if _, rest, ok := strings.Cut(path, "://"); ok {
		_, path, _ = strings.Cut(rest, "/")
	} else if _, rest, ok := strings.Cut(path, ":"); ok {
		path = rest
	}
	if strings.Count(path, "/") != 1 {
		return "", false
	}
	return path, true
}

// firstLine is the first line of s with control characters removed.
func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, line)
}
