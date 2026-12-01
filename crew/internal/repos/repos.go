// Package repos discovers the git repos on this machine that carry a crew bus:
// the registry dispatch appends to plus a bounded walk of the sweep roots.
package repos

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/lock"
)

// NoRepoLabel is the label fleet shows for a crew with no home repo.
const NoRepoLabel = "(no repo)"

// Status says whether a discovered candidate can be read as a bus.
type Status string

const (
	StatusOK    Status = "ok"
	StatusGone  Status = "gone"
	StatusNoBus Status = "no bus"
)

// Repo is one candidate git common dir and its status.
type Repo struct {
	Common string
	Status Status
}

// Options carry every outside read, so tests use temp dirs.
type Options struct {
	// Registry overrides RegistryPath(Env).
	Registry string
	// Roots are the raw --root values; empty falls back to $CREW_SWEEP_ROOTS,
	// then $HOME.
	Roots  []string
	Getenv func(string) string
	Stderr io.Writer
	// Prefix leads every stderr note, e.g. "crew: rate --sweep-all".
	Prefix string
	// Problems, when non-nil, collects discovery problems instead of writing
	// them to Stderr: a root that is not a directory (or, for the strict
	// caller, cannot be listed) and a registry that cannot be read. Each is a
	// message without the Prefix. Nil keeps today's stderr notes
	// byte-identical.
	Problems *[]string
}

const maxDepth = 6

var (
	busSuffix = bus.PathsFor("/.git").Log
	logTail   = bus.PathsFor("").Log
)

// RegistryPath is `${XDG_DATA_HOME:-$HOME/.local/share}/crew/repos`, the file
// dispatch appends each repo's git common dir to.
func RegistryPath(lookup func(string) string) string {
	if lookup == nil {
		lookup = os.Getenv
	}
	base := lookup("XDG_DATA_HOME")
	if base == "" {
		base = lookup("HOME") + "/.local/share"
	}
	return filepath.Join(base, "crew", "repos")
}

// ErrTempRegistry refuses a repo under the system temp dir: such a registry
// entry is test residue.
var ErrTempRegistry = errors.New("repo is under the system temp dir (set CREW_REGISTRY_ALLOW_TMP=1 to register it anyway)")

// Register adds common to the registry the way dispatch's `_registry_add` does,
// waiting up to about a second for the registry lock so it does not race Prune,
// then appending anyway. Paths under the system temp dir are refused unless
// $CREW_REGISTRY_ALLOW_TMP is set.
func Register(registry, common string) error {
	if os.Getenv("CREW_REGISTRY_ALLOW_TMP") == "" && underTemp(common) {
		return ErrTempRegistry
	}
	if slices.Contains(registryLines(registry), common) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(registry), 0o755); err != nil {
		return err
	}
	dir, owner := registry+".lock.d", strconv.Itoa(os.Getpid())
	for range 50 {
		if lock.Acquire(dir, owner) {
			defer lock.Release(dir)
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if slices.Contains(registryLines(registry), common) {
		return nil
	}
	f, err := os.OpenFile(registry, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(common + "\n"); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func underTemp(path string) bool {
	path = filepath.Clean(path)
	for _, base := range []string{os.TempDir(), "/tmp"} {
		if rel, err := filepath.Rel(filepath.Clean(base), path); err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
			return true
		}
	}
	return false
}

// pruned records the registries this process has already pruned.
var pruned sync.Map

// pruneOnce prunes registry the first time this process reads it.
func pruneOnce(registry string) []string {
	if _, done := pruned.LoadOrStore(registry, true); done {
		return nil
	}
	return Prune(registry)
}

// Prune drops registry entries whose git dir no longer exists, rewriting the
// file atomically under the registry lock. An entry that cannot be stat'ed for
// any other reason is kept, and a held lock skips the prune. It returns the
// entries it dropped.
func Prune(registry string) []string {
	if _, err := os.Stat(registry); err != nil {
		return nil
	}
	dir := registry + ".lock.d"
	if !lock.Acquire(dir, strconv.Itoa(os.Getpid())) {
		return nil
	}
	defer lock.Release(dir)
	lines := registryLines(registry)
	kept := lines[:0:0]
	var dropped []string
	for _, c := range lines {
		if _, err := os.Stat(c); errors.Is(err, os.ErrNotExist) {
			dropped = append(dropped, c)
			continue
		}
		kept = append(kept, c)
	}
	if len(kept) == len(lines) {
		return nil
	}
	info, err := os.Stat(registry)
	if err != nil {
		return nil
	}
	tmp := registry + ".tmp" + strconv.Itoa(os.Getpid())
	body := strings.Join(kept, "\n")
	if body != "" {
		body += "\n"
	}
	if err := os.WriteFile(tmp, []byte(body), info.Mode().Perm()); err != nil {
		_ = os.Remove(tmp)
		return nil
	}
	if err := os.Chmod(tmp, info.Mode().Perm()); err != nil || os.Rename(tmp, registry) != nil {
		_ = os.Remove(tmp)
		return nil
	}
	return dropped
}

// problem reports a discovery problem: it collects the Prefix-less message in
// o.Problems when set, else writes today's note to stderr.
func (o Options) problem(stderr io.Writer, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	if o.Problems != nil {
		*o.Problems = append(*o.Problems, msg)
		return
	}
	say(stderr, "%s: %s\n", o.Prefix, msg)
}

// Discover returns every registry or walk candidate, byte-sorted and
// deduplicated, each tagged with its status.
func Discover(o Options) []Repo {
	lookup := o.Getenv
	if lookup == nil {
		lookup = os.Getenv
	}
	stderr := o.Stderr
	if stderr == nil {
		stderr = io.Discard
	}
	registry := o.Registry
	if registry == "" {
		registry = RegistryPath(lookup)
	}
	for _, c := range pruneOnce(registry) {
		say(stderr, "%s: pruned %s (git dir gone)\n", o.Prefix, c)
	}

	roots := strings.Join(o.Roots, "\n")
	if roots == "" {
		roots = lookup("CREW_SWEEP_ROOTS")
	}
	if roots == "" {
		roots = lookup("HOME")
	}
	// The bash `$(…)` that built this list strips trailing newlines.
	roots = strings.TrimRight(strings.ReplaceAll(roots, ":", "\n"), "\n")
	rootList := strings.Split(roots, "\n")

	seen := map[string]bool{}
	var found []string
	add := func(c string) {
		if c == "" || seen[c] {
			return
		}
		seen[c] = true
		found = append(found, c)
	}
	lines, problem := readRegistry(registry)
	if problem != "" && o.Problems != nil {
		o.problem(stderr, "%s", problem)
	}
	for _, c := range lines {
		add(c)
	}
	for _, root := range rootList {
		if info, err := os.Stat(root); err != nil || !info.IsDir() {
			o.problem(stderr, "%s is not a directory", root)
			continue
		}
		if o.Problems != nil {
			// The gate must fail when it could not look, so probe the root the
			// way walk will: it Lstats (never following a symlink) and readdirs.
			fi, err := os.Lstat(root)
			switch {
			case err != nil:
				o.problem(stderr, "%s cannot be read: %v", root, err)
				continue
			case !fi.IsDir():
				o.problem(stderr, "%s is a symlink the sweep does not follow", root)
				continue
			}
			if _, err := os.ReadDir(root); err != nil {
				o.problem(stderr, "%s cannot be read: %v", root, err)
				continue
			}
		}
		walk(root, add)
	}
	sort.Strings(found)

	if len(found) == 0 {
		say(stderr, "%s: no repo with a crew bus found (roots: %s)\n", o.Prefix, strings.Join(rootList, " "))
	}
	out := make([]Repo, 0, len(found))
	for _, c := range found {
		out = append(out, Repo{Common: c, Status: statusOf(c)})
	}
	return out
}

// Registered is every repo the registry lists, byte-sorted and deduplicated,
// each tagged with its status: the walk's roots are the caller's, the registry
// is the machine's. registry "" reads RegistryPath(getenv).
func Registered(registry string, getenv func(string) string) []Repo {
	if registry == "" {
		registry = RegistryPath(getenv)
	}
	_ = pruneOnce(registry)
	commons := registryLines(registry)
	slices.Sort(commons)
	commons = slices.Compact(commons)
	out := make([]Repo, 0, len(commons))
	for _, c := range commons {
		out = append(out, Repo{Common: c, Status: statusOf(c)})
	}
	return out
}

// registryLines is the registry's entries in file order; a missing file has
// none.
func registryLines(registry string) []string {
	lines, _ := readRegistry(registry)
	return lines
}

// readRegistry is registryLines plus why the registry could not be read, ""
// when it could. A missing file has no entries and is not a problem.
func readRegistry(registry string) ([]string, string) {
	data, err := os.ReadFile(registry)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ""
		}
		return nil, fmt.Sprintf("registry %s cannot be read: %v", registry, err)
	}
	var lines []string
	for line := range strings.SplitSeq(string(data), "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines, ""
}

func statusOf(common string) Status {
	if info, err := os.Stat(common); err != nil || !info.IsDir() {
		return StatusGone
	}
	if info, err := os.Stat(bus.PathsFor(common).Log); err != nil || !info.Mode().IsRegular() {
		return StatusNoBus
	}
	return StatusOK
}

// walk mirrors `find root -mindepth 1 -maxdepth 6 \( -name '.*' ! -name .git
// ! -name .worktrees -prune \) -o -path '*/.git/crew/events.jsonl' -print`,
// reporting each hit's git common dir. Like find it never follows symlinks,
// root included, and an unreadable directory is skipped, not fatal.
func walk(root string, add func(string)) {
	if info, err := os.Lstat(root); err != nil || !info.IsDir() {
		return
	}
	var visit func(dir string, depth int)
	visit = func(dir string, depth int) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, e := range entries {
			name := e.Name()
			if strings.HasPrefix(name, ".") && name != ".git" && name != ".worktrees" {
				continue
			}
			path := dir + "/" + name
			if strings.HasSuffix(dir, "/") {
				path = dir + name
			}
			if strings.HasSuffix(path, busSuffix) {
				add(strings.TrimSuffix(path, logTail))
			}
			if e.IsDir() && depth < maxDepth {
				visit(path, depth+1)
			}
		}
	}
	visit(root, 1)
}

var originRE = regexp.MustCompile(`^(?:https?://[^/]+/|ssh://(?:[^@/]+@)?[^/]+/|[^@/:]+@[^:/]+:)([^/]+)/([^/]+?)(?:\.git)?/?$`)

// Name labels a repo `owner/name` from its origin URL, else by its checkout
// directory (or, for a bare common dir, the dir name minus `.git`).
func Name(common, originURL string) string {
	if m := originRE.FindStringSubmatch(originURL); m != nil {
		return m[1] + "/" + m[2]
	}
	base := filepath.Base(common)
	if base == ".git" {
		return filepath.Base(filepath.Dir(common))
	}
	return strings.TrimSuffix(base, ".git")
}

// senderCap bounds a sender, crew id, branch or repo label on an overseer line.
const senderCap = 120

// Sanitize keeps the sender charset of s, any other rune a `?`, at most
// senderCap bytes.
func Sanitize(s string) string {
	var b strings.Builder
	for _, r := range s {
		if b.Len() == senderCap {
			break
		}
		if senderRune(r) {
			b.WriteRune(r)
		} else {
			b.WriteByte('?')
		}
	}
	return b.String()
}

// ValidIdent is whether s is an identifier Sanitize leaves as it is: not
// empty, at most senderCap bytes, all of the sender charset.
func ValidIdent(s string) bool {
	if s == "" || len(s) > senderCap {
		return false
	}
	for _, r := range s {
		if !senderRune(r) {
			return false
		}
	}
	return true
}

func senderRune(r rune) bool {
	return 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' || strings.ContainsRune(":/#._@-", r)
}

// Label is Name as an overseer line or status row shows it, so a repo is
// addressed by the label it displays.
func Label(common, originURL string) string {
	return Sanitize(Name(common, originURL))
}

// say writes to a stream whose failure is not worth failing the command over.
func say(w io.Writer, format string, args ...any) { _, _ = fmt.Fprintf(w, format, args...) }

// IndexProblem is why an index header's common dir is not a repo to read, ""
// when it is: the index is state any crew wrote, so its path is checked before
// anything runs in or reads below it.
func IndexProblem(common string) string {
	if !filepath.IsAbs(common) {
		return "not an absolute path"
	}
	fi, err := os.Stat(common)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "gone"
		}
		return "cannot be read: " + err.Error()
	}
	if !fi.IsDir() {
		return "not a directory"
	}
	if tag, err := bus.RepoTag(common); err != nil || tag != common {
		return "not a resolved path"
	}
	if filepath.Base(common) != ".git" {
		return "not a .git dir"
	}
	return ""
}
