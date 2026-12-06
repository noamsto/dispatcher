package prmon

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var markerPart = regexp.MustCompile(`^[a-z0-9._-]+$`)

// markerPath is where crew merge records that it merged the PR, so the monitor
// does not report that merge. Every part is validated because the path is
// built from a PR URL.
func markerPath(state, repo string, n int) (string, error) {
	if !filepath.IsAbs(state) {
		return "", fmt.Errorf("state root %q is not absolute", state)
	}
	if n <= 0 {
		return "", fmt.Errorf("invalid PR number %d", n)
	}
	parts := strings.Split(strings.ToLower(repo), "/")
	if len(parts) != 2 {
		return "", fmt.Errorf("invalid repo %q", repo)
	}
	for _, p := range parts {
		if p == "." || p == ".." || !markerPart.MatchString(p) {
			return "", fmt.Errorf("invalid repo %q", repo)
		}
	}
	return filepath.Join(state, "prmon", "merged", parts[0], parts[1], strconv.Itoa(n)), nil
}

// MarkCrewMerge records that crew merge is about to merge the PR.
func MarkCrewMerge(state, repo string, n int) error {
	path, err := markerPath(state, repo, n)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, nil, 0o644)
}

// UnmarkCrewMerge removes the marker; a missing one is not an error.
func UnmarkCrewMerge(state, repo string, n int) {
	if path, err := markerPath(state, repo, n); err == nil {
		_ = os.Remove(path)
	}
}

// CrewMerged reports whether crew merge marked the PR.
func CrewMerged(state, repo string, n int) bool {
	path, err := markerPath(state, repo, n)
	if err != nil {
		return false
	}
	_, err = os.Stat(path)
	return err == nil
}

// ConsumeCrewMerge reports whether crew merge marked the PR and removes the
// marker.
func ConsumeCrewMerge(state, repo string, n int) bool {
	path, err := markerPath(state, repo, n)
	if err != nil {
		return false
	}
	return os.Remove(path) == nil
}
