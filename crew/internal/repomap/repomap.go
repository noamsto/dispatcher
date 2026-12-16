// Package repomap is `crew repo-map`: a compact, ranked map of a repo's files
// and their top-level definitions, generated fresh for each dispatch so it
// cannot go stale. Files are ranked with PageRank over a "file A mentions a
// name file B defines" graph, personalized toward the files the task names
// (the aider repo-map algorithm), then filled into a token budget.
//
// Definitions come from go/parser for Go and from line-anchored patterns for
// the other languages: a ranked hint map does not need tree-sitter precision,
// and a pure-Go extractor adds no cgo or vendor hash to the crew build.
package repomap

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/noamsto/dispatcher/crew/internal/sup/policy"
)

const (
	// Usage is the one-line signature.
	Usage = "usage: crew repo-map [--root <dir>] [--budget <tokens>] [--seed <path>]... [--spec <file>] [--cache-dir <dir>] [--out <file>]"

	// DefaultBudget is the default map size in tokens.
	DefaultBudget = 3000

	formatVersion = "1"
	maxFileBytes  = 512 << 10
	minNameLen    = 4
	maxDefFiles   = 5 // a name defined in more files than this is noise
	seedBoost     = 100.0
	prIterations  = 30
	prDamping     = 0.85
	maxDefsPerFil = 40
	maxShownDefs  = 12
)

// Options is one generation request.
type Options struct {
	Root     string   // the worktree; defaults to the current directory
	Budget   int      // token budget; <= 0 means DefaultBudget
	Seeds    []string // repo-relative paths that personalize the ranking
	Spec     string   // task text; the repo files it names are added to Seeds
	CacheDir string   // when set, a map is cached here by tree hash
}

// Result is the map and how it was produced.
type Result struct {
	Text   string
	Files  int // files in the map
	Seeds  int // seed files that personalized the ranking
	Cached bool
}

// Generate returns the map for the worktree at opts.Root.
func Generate(opts Options) (Result, error) {
	root := cmp.Or(opts.Root, ".")
	budget := opts.Budget
	if budget <= 0 {
		budget = DefaultBudget
	}
	paths, err := listFiles(root)
	if err != nil {
		return Result{}, err
	}
	seeds := cleanSeeds(opts.Seeds)
	seeds = append(seeds, specSeeds(opts.Spec, paths)...)
	slices.Sort(seeds)
	seeds = slices.Compact(seeds)

	cachePath := ""
	if opts.CacheDir != "" {
		if key, ok := cacheKey(root, budget, seeds); ok {
			cachePath = filepath.Join(opts.CacheDir, key+".md")
			if b, err := os.ReadFile(cachePath); err == nil {
				return Result{Text: string(b), Files: countFiles(b), Seeds: len(seeds), Cached: true}, nil
			}
		}
	}

	rootReal, err := filepath.EvalSymlinks(root)
	if err != nil {
		return Result{}, err
	}
	var files []*fileInfo
	for _, p := range paths {
		if fi := analyze(root, rootReal, p); fi != nil {
			files = append(files, fi)
		}
	}
	ranks := rank(files, seeds)
	text, n := render(files, ranks, budget)

	if cachePath != "" {
		if err := os.MkdirAll(opts.CacheDir, 0o700); err == nil {
			tmp := cachePath + fmt.Sprintf(".%d.tmp", os.Getpid())
			if os.WriteFile(tmp, []byte(text), 0o600) == nil && os.Rename(tmp, cachePath) != nil {
				_ = os.Remove(tmp)
			}
		}
	}
	return Result{Text: text, Files: n, Seeds: len(seeds)}, nil
}

func cleanSeeds(in []string) []string {
	var out []string
	for _, s := range in {
		s = path.Clean(filepath.ToSlash(strings.TrimSpace(s)))
		if s == "." || s == "" || strings.HasPrefix(s, "../") || path.IsAbs(s) {
			continue
		}
		out = append(out, s)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// cacheKey is the tree hash plus every input that shapes the output. A dirty
// tracked tree (or untracked files) has no stable tree hash, so it skips the cache.
func cacheKey(root string, budget int, seeds []string) (string, bool) {
	if out, err := git(root, "status", "--porcelain", "--untracked-files=no"); err != nil || len(bytes.TrimSpace(out)) != 0 {
		return "", false
	}
	tree, err := git(root, "rev-parse", "HEAD^{tree}")
	if err != nil {
		return "", false
	}
	h := sha256.Sum256(fmt.Appendf(nil, "%s\x00%d\x00%s", formatVersion, budget, strings.Join(seeds, "\x00")))
	return strings.TrimSpace(string(tree)) + "-" + hex.EncodeToString(h[:6]), true
}

func git(root string, args ...string) ([]byte, error) {
	cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// listFiles is the tracked files: the map describes the dispatched commit, so a
// scratch file in the worktree (the task doc, a build output) never enters it.
func listFiles(root string) ([]string, error) {
	out, err := git(root, "ls-files", "-z", "--cached")
	if err != nil {
		return nil, err
	}
	var paths []string
	for p := range strings.SplitSeq(string(out), "\x00") {
		if p != "" && !isSecretPath(p) && strings.IndexFunc(p, unicode.IsControl) < 0 {
			paths = append(paths, p)
		}
	}
	slices.Sort(paths)
	return slices.Compact(paths), nil
}

// isSecretPath is the read guard's rule plus key containers it misses: such
// files never reach the map, not even their names.
func isSecretPath(p string) bool {
	l := strings.ToLower(p)
	return policy.SecretPath(p) || strings.HasSuffix(l, ".p12") || strings.HasSuffix(l, ".pfx")
}

type def struct {
	name string // the identifier the file defines
	line string // the signature rendered into the map
}

type fileInfo struct {
	path string
	lang string
	defs []def
	refs map[string]int // identifier -> occurrences
}

var identRE = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*`)

func analyze(root, rootReal, p string) *fileInfo {
	lang := langOf(p)
	if lang == "" {
		return nil
	}
	full := filepath.Join(root, p)
	st, err := os.Lstat(full)
	if err != nil || !st.Mode().IsRegular() || st.Size() > maxFileBytes {
		return nil
	}
	// A tracked directory swapped for a symlink would read outside the repo.
	if real, err := filepath.EvalSymlinks(full); err != nil || !strings.HasPrefix(real, rootReal+string(filepath.Separator)) {
		return nil
	}
	src, err := os.ReadFile(full)
	if err != nil || bytes.IndexByte(src, 0) >= 0 {
		return nil
	}
	fi := &fileInfo{path: p, lang: lang, refs: map[string]int{}}
	if lang == "go" {
		fi.defs = goDefs(src)
	} else {
		fi.defs = regexDefs(lang, string(src))
	}
	if len(fi.defs) > maxDefsPerFil {
		fi.defs = fi.defs[:maxDefsPerFil]
	}
	for _, id := range identRE.FindAllString(string(src), -1) {
		if lang == "md" {
			break // prose words are not references
		}
		if len(id) >= minNameLen {
			fi.refs[id]++
		}
	}
	return fi
}

// rank returns each file's PageRank. An edge A→B carries weight for each name
// A mentions that B defines; seeds personalize the teleport vector.
func rank(files []*fileInfo, seeds []string) []float64 {
	n := len(files)
	if n == 0 {
		return nil
	}
	definers := map[string][]int{}
	for i, f := range files {
		seen := map[string]bool{}
		for _, d := range f.defs {
			if len(d.name) >= minNameLen && !seen[d.name] {
				seen[d.name] = true
				definers[d.name] = append(definers[d.name], i)
			}
		}
	}
	type edge struct {
		to int
		w  float64
	}
	out := make([][]edge, n)
	outW := make([]float64, n)
	for i, f := range files {
		agg := map[int]float64{}
		for name, c := range f.refs {
			ds := definers[name]
			if len(ds) == 0 || len(ds) > maxDefFiles {
				continue
			}
			for _, j := range ds {
				if j != i && files[j].lang == f.lang {
					agg[j] += nameWeight(name) * float64(min(c, 5)) / float64(len(ds))
				}
			}
		}
		for j, w := range agg {
			out[i] = append(out[i], edge{j, w})
			outW[i] += w
		}
	}

	tele := make([]float64, n)
	seeded := false
	for i, f := range files {
		if slices.Contains(seeds, f.path) {
			tele[i] = seedBoost
			seeded = true
		} else {
			tele[i] = 1
		}
	}
	if !seeded {
		for i := range tele {
			tele[i] = 1
		}
	}
	var sum float64
	for _, v := range tele {
		sum += v
	}
	for i := range tele {
		tele[i] /= sum
	}

	pr := slices.Clone(tele)
	for range prIterations {
		next := make([]float64, n)
		var dangling float64
		for i := range files {
			if outW[i] == 0 {
				dangling += pr[i]
				continue
			}
			for _, e := range out[i] {
				next[e.to] += prDamping * pr[i] * e.w / outW[i]
			}
		}
		for i := range next {
			next[i] += (1-prDamping)*tele[i] + prDamping*dangling*tele[i]
		}
		pr = next
	}
	return pr
}

// render fills the budget with files in rank order; each file is its path plus
// its definition signatures. Seeds carry most of the teleport mass, so they rank first.
func render(files []*fileInfo, ranks []float64, budget int) (string, int) {
	order := make([]int, len(files))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int {
		if c := cmp.Compare(ranks[b], ranks[a]); c != 0 {
			return c
		}
		return cmp.Compare(files[a].path, files[b].path)
	})

	var sb strings.Builder
	used, n := 0, 0
	for _, i := range order {
		f := files[i]
		if len(f.defs) == 0 {
			continue
		}
		block := fileBlock(f, budget-used)
		if block == "" {
			break
		}
		sb.WriteString(block)
		used += tokens(block)
		n++
	}
	return sb.String(), n
}

// fileBlock is f's entry trimmed to the remaining token budget; empty when not
// even the heading fits.
func fileBlock(f *fileInfo, remaining int) string {
	head := "## " + f.path + "\n"
	if tokens(head) > remaining {
		return ""
	}
	var sb strings.Builder
	sb.WriteString(head)
	used := tokens(head)
	shown := slices.Clone(f.defs)
	// Constants and vars are the least useful lines, so they go last.
	slices.SortStableFunc(shown, func(a, b def) int { return btoi(isValue(a)) - btoi(isValue(b)) })
	for _, d := range shown[:min(len(shown), maxShownDefs)] {
		line := "- " + d.line + "\n"
		if used+tokens(line) > remaining {
			break
		}
		sb.WriteString(line)
		used += tokens(line)
	}
	return sb.String()
}

// tokens estimates tokens at four bytes each, the usual rule of thumb.
func tokens(s string) int { return (len(s) + 3) / 4 }

func countFiles(b []byte) int {
	n := bytes.Count(b, []byte("\n## "))
	if bytes.HasPrefix(b, []byte("## ")) {
		n++
	}
	return n
}

var pathTokenRE = regexp.MustCompile("[A-Za-z0-9_./@+-]+")

// specSeeds is the tracked or untracked repo files a task text names, by full
// repo-relative path or by an unambiguous base name containing a dot.
func specSeeds(spec string, paths []string) []string {
	if spec == "" {
		return nil
	}
	set := make(map[string]bool, len(paths))
	byBase := map[string][]string{}
	for _, p := range paths {
		set[p] = true
		byBase[path.Base(p)] = append(byBase[path.Base(p)], p)
	}
	var out []string
	for _, tok := range pathTokenRE.FindAllString(spec, -1) {
		tok = strings.TrimLeft(strings.TrimRight(tok, ".,;:"), "./")
		switch {
		case set[tok]:
			out = append(out, tok)
		case !strings.Contains(tok, "/") && strings.Contains(tok, ".") && len(byBase[tok]) == 1:
			out = append(out, byBase[tok][0])
		}
	}
	return out
}

// nameWeight favours identifiers that are specific to one thing (long, or
// snake/camel/kebab-cased) over short lowercase words like "text" or "list"
// that every file defines or mentions.
func nameWeight(name string) float64 {
	if len(name) >= 8 || strings.ContainsAny(name, "_-") {
		return 10
	}
	for _, r := range name[1:] {
		if r >= 'A' && r <= 'Z' {
			return 10
		}
	}
	return 0.1
}

func isValue(d def) bool {
	return strings.HasPrefix(d.line, "const ") || strings.HasPrefix(d.line, "var ")
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}
