package rate

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/clock"
	"github.com/noamsto/dispatcher/crew/internal/gh/ghtest"
	"github.com/noamsto/dispatcher/crew/internal/git"
	"github.com/noamsto/dispatcher/crew/internal/git/gittest"
)

// fixture is an in-process sweep: a bus, a checkout whose git answers are
// scripted, a stubbed gh, and a store under a temp XDG root. The bats suite
// covers the same surface end to end through the bash arm; what lives here is
// the part a shell test cannot reach — a dead lock holder, an off-repo pr_url
// with a call log to inspect, the exact argv gh is handed.
type fixture struct {
	t          *testing.T
	paths      bus.Paths
	store      string
	calls      []string
	gh         func(args string) (string, bool)
	git        func(args string) (string, bool)
	config     string
	optionsNow func() time.Time
	env        map[string]string
	// forged is the rate.Options.Forged seam: default true, so the existing
	// stubs' reviewThreads answers stay the route under test. Set it false to
	// pin the GraphQL fallback a host with gh but no forged takes.
	forged func() bool
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	root := t.TempDir()
	f := &fixture{
		t:     t,
		paths: bus.Paths{Common: filepath.Join(root, ".git")},
	}
	f.paths.Dir = f.paths.Common + "/crew"
	f.paths.Log = f.paths.Dir + "/events.jsonl"
	f.store = filepath.Join(root, "data", "crew", "ratings.jsonl")
	if err := os.MkdirAll(f.paths.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	f.gh = func(args string) (string, bool) {
		if strings.Contains(args, "reviewThreads") {
			return `{"reviewThreads":[]}`, true
		}
		return "{}", true
	}
	f.forged = func() bool { return true }
	// The checkout has a github origin, which is what gates the reconcile, and
	// a toplevel for the repo-name fallback.
	f.git = func(args string) (string, bool) {
		switch {
		case strings.HasPrefix(args, "config"):
			return "https://github.com/acme/widgets.git", true
		case strings.HasPrefix(args, "rev-parse"):
			return "/repo", true
		}
		return "", true
	}
	return f
}

// event appends one bus line.
func (f *fixture) event(obj string) {
	f.t.Helper()
	fl, err := os.OpenFile(f.paths.Log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() { _ = fl.Close() }()
	if _, err := fl.WriteString(obj + "\n"); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) dispatch(branch string, ts int64, model, effort string) {
	f.event(fmt.Sprintf(`{"ts":%d,"crew_id":"c1","kind":"dispatch","branch":%q,"engine":"claude","model":%q,"tier":"standard","effort":%q,"title":"t"}`,
		ts, branch, model, effort))
}

func (f *fixture) status(from string, ts int64, state string, prURL ...string) {
	f.t.Helper()
	url := ""
	if len(prURL) > 0 {
		url = prURL[0]
	}
	pr := ""
	if url != "" {
		pr = fmt.Sprintf(`,"pr_url":%q`, url)
	}
	f.event(fmt.Sprintf(`{"ts":%d,"crew_id":"c1","from":%q,"to":"dispatcher:c1","kind":"status","body":{"state":%q%s}}`,
		ts, from, state, pr))
}

func (f *fixture) seedPRRow() {
	f.dispatch("feat/x", 1000, "sonnet", "medium")
	f.status("worker:feat/x#s1", 1500, "pr_open", "https://github.com/acme/widgets/pull/1")
	f.status("worker:feat/x#s1", 1600, "done")
}

// runQuiet is the sweep with its stdout captured (it must stay empty) and its
// stderr returned.
func (f *fixture) runQuiet() (string, int) {
	f.t.Helper()
	var out, errb bytes.Buffer
	code := Run(Request{}, f.paths, "/repo", &out, &errb, f.options())
	if out.Len() != 0 {
		f.t.Errorf("stdout = %q, want clean", out.String())
	}
	return errb.String(), code
}

func (f *fixture) options() Options {
	return Options{
		StorePath: f.store,
		Getenv: func(key string) string {
			if key == "DISPATCH_CONFIG_BIN" {
				return "dispatch-config"
			}
			return f.env[key]
		},
		Clock: clock.Clock{Now: func() time.Time {
			if f.optionsNow != nil {
				return f.optionsNow()
			}
			return time.Unix(1800000000, 0)
		}},
		Git: &gittest.Fake{Func: func(_ string, args []string) (string, error) {
			f.calls = append(f.calls, "git "+strings.Join(args, " "))
			out, ok := f.git(strings.Join(args[2:], " "))
			if !ok {
				return out, &git.ExitError{Code: 1}
			}
			return out, nil
		}},
		Gh: &ghtest.Fake{Func: func(args []string) (string, error) {
			f.calls = append(f.calls, "gh "+strings.Join(args, " "))
			out, ok := f.gh(strings.Join(args, " "))
			if !ok {
				return out, fmt.Errorf("gh exited 1")
			}
			return out, nil
		}},
		Forged: f.forged,
		Run: func(args ...string) (string, error) {
			joined := strings.Join(args, " ")
			f.calls = append(f.calls, joined)
			switch args[0] {
			case "dispatch-config":
				if f.config == "" {
					return "", fmt.Errorf("dispatch-config: not found")
				}
				return f.config, nil
			}
			return "", fmt.Errorf("unexpected command %q", joined)
		},
	}
}

// defaultSettings is a two-rule burn table small enough to read.
const defaultSettings = `{"burnClasses":[{"match":"*sonnet*","class":"standard","weight":2}]}`

func (f *fixture) seedSettings() { f.config = defaultSettings }

// rows reads the store back as folded rows.
func (f *fixture) rows() []map[string]any {
	f.t.Helper()
	data, err := os.ReadFile(f.store)
	if err != nil {
		return nil
	}
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimRight(string(data), "\n"), "\n") {
		if line == "" {
			continue
		}
		var row map[string]any
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			f.t.Fatalf("store line %q: %v", line, err)
		}
		out = append(out, row)
	}
	return out
}

func (f *fixture) callLog() string {
	return strings.Join(f.calls, "\n")
}

func (f *fixture) seedStore(line string) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(f.store), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(f.store, []byte(line+"\n"), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func TestSweepNoBusExitsClean(t *testing.T) {
	f := newFixture(t)
	f.seedSettings()
	if _, code := f.runQuiet(); code != 0 {
		t.Fatalf("exit %d, want 0 with no bus", code)
	}
	if _, err := os.Stat(f.store); !os.IsNotExist(err) {
		t.Error("a sweep with no bus created a store")
	}
}

func TestSweepWritesOneRowPerRun(t *testing.T) {
	f := newFixture(t)
	f.seedSettings()
	f.seedPRRow()
	f.gh = func(args string) (string, bool) {
		switch {
		case strings.Contains(args, "reviewThreads"):
			return `{"reviewThreads":[{"isResolved":false}]}`, true
		case strings.HasPrefix(args, "pr view"):
			return `{"state":"OPEN","closedAt":null,"mergedAt":null,"mergeCommit":null,"commits":[],"reviews":[]}`, true
		default:
			return `{"workflow_runs":[]}`, true
		}
	}
	_, code := f.runQuiet()
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	rows := f.rows()
	if len(rows) != 1 {
		t.Fatalf("store has %d rows: %v", len(rows), rows)
	}
	row := rows[0]
	if row["run_id"] != "acme/widgets:feat/x:1000" {
		t.Errorf("run_id = %v", row["run_id"])
	}
	if row["outcome"] != "pr_open" || row["owns_pr"] != true || row["pr_state"] != "OPEN" {
		t.Errorf("row = %v", row)
	}
	if row["cost_class"] != "standard" || row["cost_proxy"] != float64(2*600) {
		t.Errorf("cost = %v/%v, want standard/1200 (weight 2 x the 600 ms wall clock)", row["cost_class"], row["cost_proxy"])
	}
	if row["unresolved_notes"] != float64(1) {
		t.Errorf("unresolved_notes = %v, want 1", row["unresolved_notes"])
	}
	// The pr view call always carries the explicit URL: a bare `gh pr view`
	// would resolve the sweeping checkout's own branch into every row.
	if !strings.Contains(f.callLog(), "gh pr view https://github.com/acme/widgets/pull/1 --json state,closedAt,mergedAt,mergeCommit,commits,reviews") {
		t.Errorf("pr view argv:\n%s", f.callLog())
	}
	if !strings.Contains(f.callLog(), "gh api --method GET repos/acme/widgets/actions/runs -f branch=feat/x -F per_page=100") {
		t.Errorf("actions argv:\n%s", f.callLog())
	}
	if !strings.Contains(f.callLog(), "gh pr view https://github.com/acme/widgets/pull/1 --json reviewThreads") {
		t.Errorf("reviewThreads argv:\n%s", f.callLog())
	}
}

// TestSweepGraphQLFallbackWithoutForged pins the route a host with gh but no
// forged takes: the review-thread read is the GraphQL query, not a
// `pr view --json reviewThreads` that plain gh rejects as an unknown field.
func TestSweepGraphQLFallbackWithoutForged(t *testing.T) {
	f := newFixture(t)
	f.seedSettings()
	f.seedPRRow()
	f.forged = func() bool { return false }
	f.gh = func(args string) (string, bool) {
		switch {
		case strings.Contains(args, "graphql"):
			return `{"data":{"repository":{"pullRequest":{"reviewThreads":{"nodes":[{"isResolved":false}]}}}}}`, true
		case strings.HasPrefix(args, "pr view"):
			return `{"state":"OPEN","closedAt":null,"mergedAt":null,"mergeCommit":null,"commits":[],"reviews":[]}`, true
		default:
			return `{"workflow_runs":[]}`, true
		}
	}
	if _, code := f.runQuiet(); code != 0 {
		t.Fatalf("exit %d", code)
	}
	rows := f.rows()
	if len(rows) != 1 || rows[0]["unresolved_notes"] != float64(1) {
		t.Fatalf("rows = %v, want unresolved_notes 1", rows)
	}
	if !strings.Contains(f.callLog(), "gh api graphql -f query="+threadsQuery+" -F owner=acme -F name=widgets -F number=1") {
		t.Errorf("graphql argv:\n%s", f.callLog())
	}
	if strings.Contains(f.callLog(), "--json reviewThreads") {
		t.Errorf("the GraphQL route still made a reviewThreads read:\n%s", f.callLog())
	}
}

// TestSweepForgedNonArrayThreadsIsAFoldError pins that a forged response whose
// reviewThreads is not an array is a failed call, never a measured zero: the
// stored unresolved_notes survives and last_query_ok flips false.
func TestSweepForgedNonArrayThreadsIsAFoldError(t *testing.T) {
	f := newFixture(t)
	f.seedSettings()
	f.seedPRRow()
	f.seedStore(`{"run_id":"acme/widgets:feat/x:1000","repo":"acme/widgets","pr_state":"OPEN","merged_at_ms":null,"merge_commit":null,"unresolved_notes":3,"first_ci_green":null,"swept_at":1}`)
	f.gh = func(args string) (string, bool) {
		switch {
		case strings.Contains(args, "reviewThreads"):
			return `{"reviewThreads":"nope"}`, true
		case strings.HasPrefix(args, "pr view"):
			return `{"state":"OPEN","closedAt":null,"mergedAt":null,"mergeCommit":null,"commits":[],"reviews":[]}`, true
		default:
			return `{"workflow_runs":[]}`, true
		}
	}
	stderr, code := f.runQuiet()
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(stderr, "1 gh call(s) failed") {
		t.Errorf("stderr = %q, want the non-array response counted as a failed call", stderr)
	}
	rows := f.rows()
	last := rows[len(rows)-1]
	if last["unresolved_notes"] != float64(3) {
		t.Errorf("unresolved_notes = %v, want the stored 3 preserved", last["unresolved_notes"])
	}
	if last["last_query_ok"] != false {
		t.Errorf("last_query_ok = %v, want false", last["last_query_ok"])
	}
}

// TestSweepOffRepoGate is the zero-call guarantee: a pr_url that is not a PR of
// this repo may not spend this repo's credentials, and may not be queried even
// to find that out.
func TestSweepOffRepoGate(t *testing.T) {
	for _, url := range []string{
		"https://github.com/other/widgets/pull/1",
		"https://gitlab.com/acme/widgets/-/merge_requests/1",
		"https://github.com/acme/widgets/pull/1/",
		"not a url",
	} {
		t.Run(url, func(t *testing.T) {
			f := newFixture(t)
			f.seedSettings()
			f.dispatch("feat/x", 1000, "sonnet", "medium")
			f.status("worker:feat/x#s1", 1500, "pr_open", url)
			f.status("worker:feat/x#s1", 1600, "done")
			if _, code := f.runQuiet(); code != 0 {
				t.Fatalf("exit %d", code)
			}
			for _, call := range f.calls {
				if strings.HasPrefix(call, "gh ") {
					t.Errorf("a gh call ran for %s: %s", url, call)
				}
			}
			rows := f.rows()
			if len(rows) != 1 || rows[0]["outcome"] != "pr_open" {
				t.Errorf("rows = %v", rows)
			}
		})
	}
}

// TestSweepMergedSkipsView pins per-call finality: a MERGED row skips `pr view`
// but keeps querying Actions while its CI result is still unknown.
func TestSweepMergedSkipsView(t *testing.T) {
	f := newFixture(t)
	f.seedSettings()
	f.seedPRRow()
	f.seedStore(`{"run_id":"acme/widgets:feat/x:1000","repo":"acme/widgets","pr_state":"MERGED","merged_at_ms":1799913600000,"merge_commit":"abc","unresolved_notes":0,"first_ci_green":null,"swept_at":1}`)
	f.gh = func(args string) (string, bool) {
		if strings.Contains(args, "actions/runs") {
			return `{"workflow_runs":[{"head_sha":"s","created_at":"2026-01-01T00:00:00Z","status":"completed","conclusion":"success"}]}`, true
		}
		return `{}`, true
	}
	if _, code := f.runQuiet(); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if strings.Contains(f.callLog(), "pr view") {
		t.Errorf("a merged row re-queried pr view:\n%s", f.callLog())
	}
	if !strings.Contains(f.callLog(), "actions/runs") {
		t.Errorf("a merged row with unknown CI skipped Actions:\n%s", f.callLog())
	}
	if strings.Contains(f.callLog(), "reviewThreads") {
		t.Errorf("a merged row with known notes re-queried threads:\n%s", f.callLog())
	}
	rows := f.rows()
	if len(rows) != 2 {
		t.Fatalf("merge-forward appended %d rows, want the one changed row", len(rows))
	}
	last := rows[len(rows)-1]
	if last["pr_state"] != "MERGED" || last["first_ci_green"] != true {
		t.Errorf("merged row = %v", last)
	}
	// The merge commit carried forward from the store is what the revert probe
	// runs against, even though pr view never re-ran.
	if !strings.Contains(f.callLog(), "cat-file -e abc^{commit}") {
		t.Errorf("revert probe did not use the stored merge commit:\n%s", f.callLog())
	}
}

// mergedUnknownCI seeds a MERGED row whose Actions result is still null, merged
// mergedAgoMs before the fixture clock (1.8e12 ms); a negative value leaves the
// merge time null.
func mergedUnknownCI(f *fixture, mergedAgoMs int64, lastQueryOK string) {
	merged := "null"
	if mergedAgoMs >= 0 {
		merged = strconv.FormatInt(1800000000000-mergedAgoMs, 10)
	}
	f.seedStore(fmt.Sprintf(`{"run_id":"acme/widgets:feat/x:1000","repo":"acme/widgets","pr_state":"MERGED","merged_at_ms":%s,"merge_commit":"abc","unresolved_notes":0,"first_ci_green":null,"last_query_ok":%s,"swept_at":1}`,
		merged, lastQueryOK))
}

const day = int64(86400000)

// TestSweepMergedPastGraceStopsQueryingActions pins the end of the Actions
// retry: a MERGED row a week past its merge with no CI result and no failed
// call is final, so a sweep makes no call for it. The one sweep that settles
// it flips last_query_ok from true to null (nothing was tried) and appends
// once; every later sweep is byte-identical.
func TestSweepMergedPastGraceStopsQueryingActions(t *testing.T) {
	f := newFixture(t)
	f.seedSettings()
	f.seedPRRow()
	mergedUnknownCI(f, 8*day, "true")
	f.gh = func(string) (string, bool) { return `{"workflow_runs":[]}`, true }

	settle := func(label string) []byte {
		t.Helper()
		f.calls = nil
		if _, code := f.runQuiet(); code != 0 {
			t.Fatalf("%s sweep exit %d", label, code)
		}
		for _, banned := range []string{"actions/runs", "reviewThreads", "pr view"} {
			if strings.Contains(f.callLog(), banned) {
				t.Errorf("%s sweep queried %s for a settled row:\n%s", label, banned, f.callLog())
			}
		}
		data, err := os.ReadFile(f.store)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}

	settle("settling")
	rows := f.rows()
	if len(rows) != 2 {
		t.Fatalf("settling sweep left %d rows, want the seed plus one", len(rows))
	}
	if last := rows[1]; last["last_query_ok"] != nil || last["first_ci_green"] != nil {
		t.Errorf("settled row = %v, want last_query_ok and first_ci_green null", last)
	}
	second := settle("second")
	third := settle("third")
	if !bytes.Equal(second, third) {
		t.Errorf("a sweep after the settling one appended:\n%s\n--\n%s", second, third)
	}
	if n := len(f.rows()); n != 2 {
		t.Errorf("store has %d rows, want 2", n)
	}
}

// TestSweepMergedActionsGrace pins what keeps a MERGED row with unknown CI
// queried: a failed last call, a merge inside the 7 d grace, an unknown merge
// time.
func TestSweepMergedActionsGrace(t *testing.T) {
	cases := []struct {
		name        string
		mergedAgo   int64
		lastQueryOK string
	}{
		{"last call failed", 8 * day, "false"},
		{"merged 6 days ago", 6 * day, "true"},
		{"merged 1 ms inside the grace", 7*day - 1, "true"},
		{"merged 6 days ago, no query flag", 6 * day, "null"},
		{"merge time unknown", -1, "true"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			f.seedSettings()
			f.seedPRRow()
			mergedUnknownCI(f, c.mergedAgo, c.lastQueryOK)
			f.gh = func(string) (string, bool) { return `{"workflow_runs":[]}`, true }
			if _, code := f.runQuiet(); code != 0 {
				t.Fatalf("exit %d", code)
			}
			if !strings.Contains(f.callLog(), "actions/runs") {
				t.Errorf("Actions was not queried:\n%s", f.callLog())
			}
		})
	}
}

// TestSweepMergedGraceEndsInclusive pins the boundary: a merge exactly 7 d ago
// is already past the grace.
func TestSweepMergedGraceEndsInclusive(t *testing.T) {
	f := newFixture(t)
	f.seedSettings()
	f.seedPRRow()
	mergedUnknownCI(f, 7*day, "true")
	f.gh = func(string) (string, bool) { return `{"workflow_runs":[]}`, true }
	if _, code := f.runQuiet(); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if strings.Contains(f.callLog(), "actions/runs") {
		t.Errorf("Actions was queried for a row exactly 7 d past its merge:\n%s", f.callLog())
	}
}

// TestSweepMergedPastGraceFoldErrorStaysQueried pins that a response gh
// returned but the fold cannot read counts as a failed call: the row keeps
// last_query_ok false, so a past-grace row is not settled with its CI never
// read.
func TestSweepMergedPastGraceFoldErrorStaysQueried(t *testing.T) {
	f := newFixture(t)
	f.seedSettings()
	f.seedPRRow()
	mergedUnknownCI(f, 8*day, "false")
	f.gh = func(string) (string, bool) {
		return `{"workflow_runs":[{"head_sha":"s","created_at":"not-a-date","status":"completed","conclusion":"success"}]}`, true
	}
	for _, label := range []string{"first", "second"} {
		f.calls = nil
		stderr, code := f.runQuiet()
		if code != 0 {
			t.Fatalf("%s sweep exit %d", label, code)
		}
		if !strings.Contains(stderr, "1 gh call(s) failed") {
			t.Errorf("%s sweep stderr = %q, want the fold error counted as a failed call", label, stderr)
		}
		if !strings.Contains(f.callLog(), "actions/runs") {
			t.Errorf("%s sweep did not query Actions:\n%s", label, f.callLog())
		}
		rows := f.rows()
		if last := rows[len(rows)-1]; last["last_query_ok"] != false {
			t.Errorf("%s sweep stored last_query_ok = %v, want false", label, last["last_query_ok"])
		}
	}
}

// TestSweepFoldErrorKeepsPartialPatch pins that a fold error fails only its own
// call: the patch an earlier or later call contributed is stored, the failed
// fold's result is not applied, and the calls after it still run.
func TestSweepFoldErrorKeepsPartialPatch(t *testing.T) {
	const goodRun = `{"workflow_runs":[{"head_sha":"s","created_at":"2026-01-01T00:00:00Z","status":"completed","conclusion":"success"}]}`
	const badRun = `{"workflow_runs":[{"head_sha":"s","created_at":"not-a-date","status":"completed","conclusion":"success"}]}`
	const goodView = `{"state":"MERGED","mergedAt":"2026-01-01T00:00:00Z","mergeCommit":{"oid":"def"}}`
	const badView = `{"state":"MERGED","mergedAt":"not-a-date","mergeCommit":{"oid":"def"}}`

	cases := []struct {
		name        string
		view, run   string
		wantState   string
		wantCommit  any
		wantCIGreen any
	}{
		{"view fold fails, actions applies", badView, goodRun, "OPEN", nil, true},
		{"actions fold fails, view applies", goodView, badRun, "MERGED", "def", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			f.seedSettings()
			f.seedPRRow()
			f.seedStore(`{"run_id":"acme/widgets:feat/x:1000","repo":"acme/widgets","pr_state":"OPEN","merged_at_ms":null,"merge_commit":null,"unresolved_notes":0,"first_ci_green":null,"swept_at":1}`)
			f.gh = func(args string) (string, bool) {
				switch {
				case strings.Contains(args, "reviewThreads"):
					return `{"reviewThreads":[]}`, true
				case strings.Contains(args, "pr view"):
					return c.view, true
				case strings.Contains(args, "actions/runs"):
					return c.run, true
				}
				return `{}`, true
			}
			stderr, code := f.runQuiet()
			if code != 0 {
				t.Fatalf("exit %d", code)
			}
			if !strings.Contains(stderr, "1 gh call(s) failed") {
				t.Errorf("stderr = %q, want one failed call", stderr)
			}
			for _, call := range []string{"pr view", "actions/runs"} {
				if !strings.Contains(f.callLog(), call) {
					t.Errorf("%s did not run:\n%s", call, f.callLog())
				}
			}
			rows := f.rows()
			last := rows[len(rows)-1]
			if last["pr_state"] != c.wantState || last["merge_commit"] != c.wantCommit || last["first_ci_green"] != c.wantCIGreen {
				t.Errorf("row = %v, want pr_state %v merge_commit %v first_ci_green %v",
					last, c.wantState, c.wantCommit, c.wantCIGreen)
			}
			if last["last_query_ok"] != false {
				t.Errorf("last_query_ok = %v, want false", last["last_query_ok"])
			}
		})
	}
}

func TestSweepSecondSweepAppendsNothing(t *testing.T) {
	f := newFixture(t)
	f.seedSettings()
	f.seedPRRow()
	f.gh = func(args string) (string, bool) {
		switch {
		case strings.HasPrefix(args, "pr view"):
			return `{"state":"MERGED","closedAt":"2027-01-14T00:00:00Z","mergedAt":"2027-01-14T00:00:00Z","mergeCommit":null,"commits":[],"reviews":[]}`, true
		default:
			return `{"workflow_runs":[]}`, true
		}
	}
	if _, code := f.runQuiet(); code != 0 {
		t.Fatalf("first sweep exit %d", code)
	}
	first := len(f.rows())
	before, err := os.ReadFile(f.store)
	if err != nil {
		t.Fatal(err)
	}
	f.calls = nil
	if _, code := f.runQuiet(); code != 0 {
		t.Fatalf("second sweep exit %d", code)
	}
	after, err := os.ReadFile(f.store)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Errorf("an unchanged sweep appended: %d rows -> %d rows", first, len(f.rows()))
	}
}

func TestSweepBusyLock(t *testing.T) {
	f := newFixture(t)
	f.seedSettings()
	f.seedPRRow()
	lockd := filepath.Join(filepath.Dir(f.store), "ratings.lock.d")
	if err := os.MkdirAll(lockd, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lockd, "pid"), []byte(livePID(t)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stderr, code := f.runQuiet()
	if code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if strings.Count(stderr, "\n") != 1 || !strings.Contains(stderr, busy) {
		t.Errorf("stderr = %q", stderr)
	}
	if _, err := os.Stat(f.store); !os.IsNotExist(err) {
		t.Error("a refused lock still wrote the store")
	}
}

// livePID starts a child that stays alive for the test and returns its pid.
func livePID(t *testing.T) string {
	t.Helper()
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot spawn a live child: %v", err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return strconv.Itoa(cmd.Process.Pid)
}

func TestSweepGHFailureKeepsStoredRows(t *testing.T) {
	f := newFixture(t)
	f.seedSettings()
	f.seedPRRow()
	f.seedStore(`{"run_id":"acme/widgets:feat/x:1000","repo":"acme/widgets","pr_state":"OPEN","first_ci_green":true,"unresolved_notes":3,"swept_at":1}`)
	f.gh = func(string) (string, bool) { return "", false }
	stderr, code := f.runQuiet()
	if code != 0 {
		t.Fatalf("exit %d, want 0 with gh down", code)
	}
	// pr view and the threads call are both still open (Actions already
	// answered), so two failures are counted.
	if !strings.Contains(stderr, "crew: rate: 2 gh call(s) failed; those rows kept their stored t2") {
		t.Errorf("stderr = %q", stderr)
	}
	rows := f.rows()
	last := rows[len(rows)-1]
	if last["unresolved_notes"] != float64(3) || last["first_ci_green"] != true ||
		last["pr_state"] != "OPEN" || last["last_query_ok"] != false {
		t.Errorf("stored t2 was not merged forward: %v", last)
	}
}

func TestSweepBurnWarning(t *testing.T) {
	f := newFixture(t)
	f.config = "" // dispatch-config unavailable
	f.seedPRRow()
	stderr, code := f.runQuiet()
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(stderr, "crew rate: could not resolve settings (dispatch-config unavailable)") {
		t.Errorf("stderr = %q", stderr)
	}
	if strings.Count(stderr, "\n") != 1 {
		t.Errorf("the burn warning must print once, got %q", stderr)
	}
	rows := f.rows()
	if len(rows) != 1 || rows[0]["cost_class"] != nil {
		t.Errorf("cost_class = %v, want null", rows)
	}
}

// TestSweepStoreIsADirectory is the append-open failure `reap`'s autosweep hook
// absorbs: the sweep must fail, not silently report success.
func TestSweepStoreIsADirectory(t *testing.T) {
	f := newFixture(t)
	f.seedSettings()
	f.seedPRRow()
	if err := os.MkdirAll(f.store, 0o755); err != nil {
		t.Fatal(err)
	}
	f.gh = func(string) (string, bool) { return `{}`, true }
	if _, code := f.runQuiet(); code == 0 {
		t.Fatal("a store that cannot be opened for append must fail the sweep")
	}
	if info, err := os.Stat(f.store); err != nil || !info.IsDir() {
		t.Error("the failed append replaced the store path")
	}
	if !strings.Contains(f.callLog(), "gh ") {
		t.Error("the sweep did not reach the reconcile before the append killed it")
	}
}

// TestSweepRegistryUnwritable is the arm's `set -e` redirect: a registry that
// cannot be opened aborts the sweep before any store write, because a repo that
// never enters the registry is invisible to every later --sweep-all.
func TestSweepRegistryUnwritable(t *testing.T) {
	t.Setenv("CREW_REGISTRY_ALLOW_TMP", "1")
	f := newFixture(t)
	f.seedSettings()
	f.seedPRRow()
	if err := os.MkdirAll(filepath.Join(filepath.Dir(f.store), "repos"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, code := f.runQuiet(); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if _, err := os.Stat(f.store); !os.IsNotExist(err) {
		t.Error("the failed registry append still wrote the store")
	}
}

// TestSweepWriteOnlyRegistry is the arm's `grep -qxF … 2>/dev/null ||`: a
// registry that cannot be read still gets the line appended, and the sweep
// completes. Only the append failing is the sweep's failure.
func TestSweepWriteOnlyRegistry(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores the write-only mode")
	}
	t.Setenv("CREW_REGISTRY_ALLOW_TMP", "1")
	f := newFixture(t)
	f.seedSettings()
	f.seedPRRow()
	registry := filepath.Join(filepath.Dir(f.store), "repos")
	if err := os.MkdirAll(filepath.Dir(f.store), 0o755); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(registry, os.O_CREATE|os.O_WRONLY, 0o200)
	if err != nil {
		t.Fatal(err)
	}
	_ = file.Close()
	if _, code := f.runQuiet(); code != 0 {
		t.Fatalf("exit %d, want 0 with a write-only registry", code)
	}
	if rows := f.rows(); len(rows) == 0 {
		t.Error("the sweep stopped before the store write")
	}
}

// TestSweepSweptAtIsMergeTimeClock pins the per-fold clock: the arm re-read
// `now` in every jq process, so the merged row is dated when the merge fold
// ran — after the network — not when the sweep started. Readers fold the store
// last-wins by max_by(.swept_at), so a start-time stamp would let an
// overlapping sweep's fresher t2 be discarded as stale.
func TestSweepSweptAtIsMergeTimeClock(t *testing.T) {
	f := newFixture(t)
	f.seedSettings()
	f.seedPRRow()
	f.gh = func(string) (string, bool) { return `{"workflow_runs":[]}`, true }
	var reads []time.Time
	base := time.Unix(1800000000, 0)
	f.optionsNow = func() time.Time {
		t := base.Add(time.Duration(len(reads)) * time.Second)
		reads = append(reads, t)
		return t
	}
	if _, code := f.runQuiet(); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if len(reads) < 2 {
		t.Fatalf("the folds read the clock %d times, want one read per fold", len(reads))
	}
	rows := f.rows()
	want := float64(reads[len(reads)-1].UnixMicro()) / 1e6 * 1000
	if got := rows[len(rows)-1]["swept_at"]; got != want {
		t.Errorf("swept_at = %v, want the merge fold's clock %v (the first read is %v)", got, want,
			float64(reads[0].UnixMicro())/1e6*1000)
	}
}

func TestSweepRegistry(t *testing.T) {
	t.Setenv("CREW_REGISTRY_ALLOW_TMP", "1")
	f := newFixture(t)
	f.seedSettings()
	f.seedPRRow()
	f.gh = func(string) (string, bool) { return `{}`, true }
	if _, code := f.runQuiet(); code != 0 {
		t.Fatalf("exit %d", code)
	}
	registry := filepath.Join(filepath.Dir(f.store), "repos")
	data, err := os.ReadFile(registry)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != f.paths.Common+"\n" {
		t.Errorf("registry = %q, want %q", data, f.paths.Common+"\n")
	}
	if _, code := f.runQuiet(); code != 0 {
		t.Fatalf("second sweep exit %d", code)
	}
	again, _ := os.ReadFile(registry)
	if string(again) != f.paths.Common+"\n" {
		t.Errorf("registry after a second sweep = %q", again)
	}
}

func TestSweepTempRepoIsSweptButNotRegistered(t *testing.T) {
	t.Setenv("CREW_REGISTRY_ALLOW_TMP", "")
	f := newFixture(t)
	f.seedSettings()
	f.seedPRRow()
	f.gh = func(string) (string, bool) { return `{}`, true }
	if _, code := f.runQuiet(); code != 0 {
		t.Fatalf("exit %d, want 0", code)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(f.store), "repos")); !os.IsNotExist(err) {
		t.Errorf("a temp-dir repo was registered (stat err %v)", err)
	}
	if len(f.rows()) == 0 {
		t.Error("the sweep did not write the store")
	}
}

// TestSweepRevertProbe covers the three states of `reverted`: a merge commit
// absent from this checkout is unknown, one present with no revert is false,
// and one a revert commit names is true.
func TestSweepRevertProbe(t *testing.T) {
	for _, tc := range []struct {
		name    string
		present bool
		revert  string
		want    any
	}{
		{"absent", false, "", nil},
		{"present, no revert", true, "", false},
		{"reverted", true, "abc123\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.seedSettings()
			f.seedPRRow()
			f.gh = func(args string) (string, bool) {
				if strings.HasPrefix(args, "pr view") {
					return `{"state":"MERGED","closedAt":"2026-01-02T00:00:00Z","mergedAt":"2026-01-02T00:00:00Z","mergeCommit":{"oid":"abc123"},"commits":[],"reviews":[]}`, true
				}
				return `{"workflow_runs":[]}`, true
			}
			base := f.git
			f.git = func(args string) (string, bool) {
				switch {
				case strings.HasPrefix(args, "cat-file"):
					return "", tc.present
				case strings.HasPrefix(args, "log"):
					return tc.revert, true
				}
				return base(args)
			}
			if _, code := f.runQuiet(); code != 0 {
				t.Fatalf("exit %d", code)
			}
			rows := f.rows()
			got := rows[len(rows)-1]["reverted"]
			if got != tc.want {
				t.Errorf("reverted = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestSweepNothingOnStdout is the contract the autosweep hook depends on: the
// sweep's only output is stderr warnings.
func TestSweepNothingOnStdout(t *testing.T) {
	f := newFixture(t)
	f.seedSettings()
	f.seedPRRow()
	_, code := f.runQuiet()
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
}

// TestFoldStoreTornFileIsEmpty pins the reader-side wart every crew reader
// shares: one torn line costs the whole store rather than the row.
func TestFoldStoreTornFileIsEmpty(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ratings.jsonl")
	if err := os.WriteFile(path, []byte(`{"run_id":"a","swept_at":1}`+"\n"+`{"run_id":"b","swept`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rows := len(foldStore(path)); rows != 0 {
		t.Errorf("a torn store folded to %d rows, want []", rows)
	}
	if err := os.WriteFile(path, []byte(`{"run_id":"a","swept_at":1}`+"\n"+`{"run_id":"a","swept_at":2}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rows := foldStore(path); len(rows) != 1 {
		t.Errorf("last-wins fold kept %d rows, want the newest one", len(rows))
	}
}

func TestSweepLayout2CrewRowsLandInTheStore(t *testing.T) {
	f := newFixture(t)
	f.seedSettings()
	state := filepath.Join(t.TempDir(), "crew")
	f.paths = f.paths.WithState(state)
	tag, err := bus.RepoTag(f.paths.Common)
	if err != nil {
		t.Fatal(err)
	}
	if err := bus.CreateMeta(state, bus.Meta{ID: "c1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := bus.IndexAdd(state, tag, "", "c1", time.UnixMilli(1)); err != nil {
		t.Fatal(err)
	}
	rows := []string{
		fmt.Sprintf(`{"ts":1000,"crew_id":"c1","kind":"dispatch","branch":"feat/x","repo":%q,"engine":"claude","model":"sonnet","tier":"standard","effort":"medium","title":"t"}`, tag),
		`{"ts":1500,"crew_id":"c1","from":"worker:feat/x#s1","to":"dispatcher:c1","kind":"status","body":{"state":"pr_open","pr_url":"https://github.com/acme/widgets/pull/1"}}`,
		`{"ts":1600,"crew_id":"c1","from":"worker:feat/x#s1","to":"dispatcher:c1","kind":"status","body":{"state":"done"}}`,
	}
	if err := os.WriteFile(bus.StoreDir(state, "c1")+"/events.jsonl", []byte(strings.Join(rows, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.gh = func(args string) (string, bool) {
		if strings.HasPrefix(args, "pr view") {
			return `{"state":"OPEN","closedAt":null,"mergedAt":null,"mergeCommit":null,"commits":[],"reviews":[]}`, true
		}
		return `{"workflow_runs":[]}`, true
	}
	if stderr, code := f.runQuiet(); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	got := f.rows()
	if len(got) != 1 || got[0]["run_id"] != "acme/widgets:feat/x:1000" {
		t.Fatalf("store rows = %v", got)
	}
}

// A torn layout-2 crew log fails the sweep the way a torn repo log does.
func TestSweepTornCrewLogFailsLikeTornRepoLog(t *testing.T) {
	f := newFixture(t)
	f.seedSettings()
	if err := os.WriteFile(f.paths.Log, []byte("torn{\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	repoLog := f.paths.Log
	repoStderr, want := f.runQuiet()
	if want == 0 {
		t.Fatal("torn repo log exited 0")
	}
	if !strings.Contains(repoStderr, repoLog) {
		t.Fatalf("stderr %q does not name the repo log %q", repoStderr, repoLog)
	}
	if err := os.Remove(f.paths.Log); err != nil {
		t.Fatal(err)
	}

	state := filepath.Join(t.TempDir(), "crew")
	f.paths = f.paths.WithState(state)
	tag, err := bus.RepoTag(f.paths.Common)
	if err != nil {
		t.Fatal(err)
	}
	if err := bus.CreateMeta(state, bus.Meta{ID: "c1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := bus.IndexAdd(state, tag, "", "c1", time.UnixMilli(1)); err != nil {
		t.Fatal(err)
	}
	row := fmt.Sprintf(`{"ts":1000,"crew_id":"c1","kind":"dispatch","branch":"feat/x","repo":%q}`, tag)
	if err := os.WriteFile(bus.StoreDir(state, "c1")+"/events.jsonl", []byte(row+"\ntorn{\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stderr, code := f.runQuiet()
	if code != want {
		t.Fatalf("exit %d (%s), want %d", code, stderr, want)
	}
	if crewLog := bus.StoreDir(state, "c1") + "/events.jsonl"; !strings.Contains(stderr, crewLog) || strings.Contains(stderr, f.paths.Log) {
		t.Fatalf("stderr %q does not name the crew log %q alone", stderr, crewLog)
	}
	if got := f.rows(); len(got) != 0 {
		t.Fatalf("store rows = %v", got)
	}
}
