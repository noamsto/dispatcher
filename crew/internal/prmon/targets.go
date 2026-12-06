package prmon

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/git"
)

var prURL = regexp.MustCompile(`^https://github\.com/([^/]+)/([^/]+)/pull/([0-9]+)$`)

type dispatchRow struct {
	repo string // the clone's git common dir; empty on a row without one
	ts   float64
}

type candidate struct {
	target Target // Common unset until resolved
	branch string
}

// Index folds a crew's bus rows into the dispatch index and the pr_open
// candidates, and resolves candidates to targets. The zero value is ready.
type Index struct {
	byWorker   map[string]dispatchRow
	byBranch   map[string]dispatchRow
	candidates map[ID]candidate
	origins    map[string]string // successful origin lookups by common dir
}

// Add folds rows in log order; rows of other crews and malformed rows are skipped.
func (x *Index) Add(rows []map[string]any, crew string) {
	for _, row := range rows {
		if str(row, "crew_id") != crew {
			continue
		}
		switch str(row, "kind") {
		case "dispatch":
			x.addDispatch(row)
		case "status":
			x.addPROpen(row)
		}
	}
}

func (x *Index) addDispatch(row map[string]any) {
	branch := str(row, "branch")
	if branch == "" {
		return
	}
	ts, _ := row["ts"].(float64)
	d := dispatchRow{repo: str(row, "repo"), ts: ts}
	if x.byBranch == nil {
		x.byBranch = map[string]dispatchRow{}
		x.byWorker = map[string]dispatchRow{}
	}
	if old, ok := x.byBranch[branch]; !ok || ts >= old.ts {
		x.byBranch[branch] = d
	}
	if w := str(row, "worker_id"); w != "" {
		x.byWorker[w] = d
	}
}

func (x *Index) addPROpen(row map[string]any) {
	body, _ := row["body"].(map[string]any)
	if str(body, "state") != "pr_open" {
		return
	}
	m := prURL.FindStringSubmatch(str(body, "pr_url"))
	if m == nil {
		return
	}
	n, err := strconv.Atoi(m[3])
	if err != nil || n <= 0 {
		return
	}
	from := str(row, "from")
	repo := strings.ToLower(m[1] + "/" + m[2])
	t := Target{ID: ID(fmt.Sprintf("%s#%d", repo, n)), Repo: repo, Number: n, URL: m[0], Worker: from}
	if x.candidates == nil {
		x.candidates = map[ID]candidate{}
	}
	x.candidates[t.ID] = candidate{target: t, branch: workerBranch(from)}
}

// Size is how many dispatch rows and pr_open candidates the index holds.
func (x *Index) Size() (dispatches, candidates int) {
	return len(x.byBranch), len(x.candidates)
}

// Reset forgets every row, for a replaced log. Origin lookups stay: they
// describe clones, not the log.
func (x *Index) Reset() {
	x.byWorker, x.byBranch, x.candidates = nil, nil, nil
}

// Targets resolves every candidate to the clone its worker was dispatched
// into: by worker id, else by the newest dispatch of its branch. A dispatch
// without a repo falls back to fallbackCommon. The clone's origin must name
// the pr_url's repo; any other candidate is skipped with a reason. Nothing
// is remembered about a skip, so a transient failure is retried next call.
func (x *Index) Targets(origin func(common string) string, fallbackCommon string) (map[ID]Target, []string) {
	out := map[ID]Target{}
	var skips []string
	ids := make([]ID, 0, len(x.candidates))
	for id := range x.candidates {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		c := x.candidates[id]
		common, reason := x.resolve(c, origin, fallbackCommon)
		if reason != "" {
			skips = append(skips, fmt.Sprintf("%s: %s", id, reason))
			continue
		}
		c.target.Common = common
		out[id] = c.target
	}
	return out, skips
}

func (x *Index) resolve(c candidate, origin func(string) string, fallbackCommon string) (common, reason string) {
	d, ok := x.byWorker[c.target.Worker]
	if !ok {
		d, ok = x.byBranch[c.branch]
	}
	if !ok {
		return "", "no dispatch row for the worker or its branch"
	}
	common = d.repo
	if common == "" {
		common = fallbackCommon
	}
	if common == "" {
		return "", "dispatch row has no repo"
	}
	o := x.origins[common]
	if o == "" {
		o = origin(common)
		if o != "" {
			if x.origins == nil {
				x.origins = map[string]string{}
			}
			x.origins[common] = o
		}
	}
	slug, ok := git.GitHubSlug(o)
	if !ok {
		return "", "origin of " + common + " is not a github.com remote"
	}
	if !strings.EqualFold(slug, c.target.Repo) {
		return "", "origin of " + common + " is " + slug
	}
	return common, ""
}

func workerBranch(worker string) string {
	branch := strings.TrimPrefix(worker, "worker:")
	if i := strings.LastIndex(branch, "#s"); i >= 0 {
		branch = branch[:i]
	}
	return branch
}

func str(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}
