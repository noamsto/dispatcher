package status

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/acceptance"
	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/git"
	"github.com/noamsto/dispatcher/crew/internal/invisible"
	"github.com/noamsto/dispatcher/crew/internal/jsonval"
	"github.com/noamsto/dispatcher/crew/internal/ledger"
	"github.com/noamsto/dispatcher/crew/internal/marks"
	"github.com/noamsto/dispatcher/crew/internal/rereview"
	"github.com/noamsto/dispatcher/crew/internal/spill"
	"github.com/noamsto/dispatcher/crew/internal/unread"
	"github.com/noamsto/dispatcher/crew/internal/verify"
)

// jq's statuses for a fold that cannot run: 2 unreadable input, 5 a runtime error.
const (
	jqUnreadable = 2
	jqRuntime    = 5
)

// errLogUnreadable is foldSeam's report that the bus log would not read; its
// callers refuse quoting jq's unreadable-input status, not its runtime one.
var errLogUnreadable = errors.New("crew log unreadable")

// planHint is the body of both plan-seam refusals: the pr_open/done gate's and
// `crew msg`'s review-seam refusal. %s is the crew id.
const planHint = `plan: required but no plan seam on the bus for this branch; run the plan critic (spec-plan-critic, or the plan-critic role pane), ingest its first verdict, then crew msg "$CREW_WORKER_ID" "review:%s" '{"seam":"plan","plan_critic_first_pass":"accept"}' (or revise/reject: the critic's first verdict) and retry. A plan phase you skipped or could not run is reported, not papered over: post crew status blocked naming why and await the dispatcher (it can re-dispatch with plan: provided); never post the seam without a critic verdict`

// gate is the arm's pr_open/done gate for a worker session.
type gate struct {
	crew, from, state, detail string
	log                       string
	store                     bus.Crew
	o                         Options
}

// taskDoc is the worker's WORKER_TASK.md as the gate reads it.
type taskDoc struct {
	text               string
	unreadable         bool
	tier, kind, engine string
	plan, resume       string
	protocol           string
	protocolDir        string
}

// check returns the refusal line, or "" when the row may be posted. Seams are
// checked review, deslop, then (`plan: required`) plan. Seams from any earlier
// session on this branch in this crew count (the resume case; the plan seam
// only since the latest dispatch). A worker that cannot review stops on an
// ungated state (blocked/failed), so refusing here never strands one.
func (g gate) check(ctx context.Context) string {
	if g.state != "pr_open" && g.state != "done" || !strings.HasPrefix(g.from, "worker:") {
		return ""
	}
	doc, ok, trusted, err := g.taskDoc(ctx)
	if err != nil {
		return fmt.Sprintf("crew: refusing %s for %s — cannot read the dispatched task record: %v", g.state, g.from, err)
	}
	if !ok {
		return ""
	}
	if doc.kind != "" && doc.kind != "implement" {
		return ""
	}

	log := readLog(g.log)
	if g.state == "pr_open" {
		in := ledger.Input{From: g.from, Crew: g.crew, Detail: g.detail, TaskDoc: doc.text, TaskDocErr: doc.unreadable, Log: log.lines}
		if trusted {
			items := acceptance.Parse(doc.text)
			line, waived := g.verified(ctx, log, items)
			if line != "" {
				return line
			}
			in.Verified, in.Manual = verify.LedgerIDs(items, waived)
		}
		if line := ledger.Check(in); line != "" {
			return line
		}
	}
	if doc.tier != "standard" && doc.tier != "deep" {
		return ""
	}

	trustedText := ""
	if trusted {
		trustedText = doc.text
	}
	proto := Protocol(log.lines, g.crew, g.from, trustedText)

	vars := seamVars(g.crew, g.from, doc)
	type seam struct {
		name, prog, refusal string
	}
	seams := []seam{
		{"review", seamProg, fmt.Sprintf(`crew: refusing %s for %s session %s — no review seam on the bus for this branch; run the code review gate, ingest its verdict, then crew msg "$CREW_WORKER_ID" "review:%s" '{"seam":"review","review_mode":"full"}' (or downgraded) and retry; a review request or a pane that has not returned a verdict is not a review; a review that cannot run goes blocked/failed, never pr_open/done. On pi the reviewer pane's latest verdict decides: accept passes, revise needs your own review:%s seam after you fix it, a reject (or any reply that is not an exact accept/revise) blocks until the reviewer's next verdict, and a re-request (any msg from you to the reviewer except the {"final":true} release) cancels every earlier verdict and your own earlier seam until a new verdict arrives`,
			g.state, doc.tier, g.from, g.crew, g.crew)},
		{"deslop", deslopProg, fmt.Sprintf(`crew: refusing %s for %s session %s — no deslop seam on the bus for this branch; run the harness deslop skill (dispatcher:deslop on claude, $deslop on codex, deslop on cursor and pi) over the diff you are about to push, commit its cleanup, then crew msg "$CREW_WORKER_ID" "review:%s" '{"seam":"deslop"}' and retry. The seam records that the skill ran — never post it just to get past this gate`,
			g.state, doc.tier, g.from, g.crew)},
	}
	if planGated(doc, proto) {
		seams = append(seams, seam{"plan", planProg, fmt.Sprintf("crew: refusing %s for %s session %s — %s",
			g.state, doc.tier, g.from, fmt.Sprintf(planHint, g.crew))})
	}
	unreadable := func(name string, code int) string {
		return fmt.Sprintf("crew: refusing %s for %s — could not read the crew log for the %s seam (jq exit %d)", g.state, g.from, name, code)
	}
	for _, s := range seams {
		posted, err := foldSeam(g.o, s.prog, log, vars)
		switch {
		case errors.Is(err, errLogUnreadable):
			return unreadable(s.name, jqUnreadable)
		case err != nil:
			return unreadable(s.name, jqRuntime)
		case !posted:
			return s.refusal
		}
	}
	if proto != "light" {
		if text := rereview.Check(log.lines, g.crew, g.from); text != "" {
			return fmt.Sprintf("crew: refusing %s for %s session %s — %s", g.state, doc.tier, g.from, text)
		}
	}
	if text := rereview.Cap(log.lines, g.crew, g.from, ""); text != "" {
		return fmt.Sprintf("crew: refusing %s for %s session %s — %s", g.state, doc.tier, g.from, text)
	}
	return ""
}

// loadTaskDoc prefers the dispatch-written task record (trusted) over the
// worktree doc, which the worker can edit or delete. For a worker sender the
// record's repo comes from c.WorkerRepoDir, never from the caller's checkout; a
// worker whose repo does not resolve is an error rather than a fall back to the
// worktree doc, and so is an unreadable record.
func loadTaskDoc(ctx context.Context, c bus.Crew, from string, o Options) (doc taskDoc, ok, trusted bool, err error) {
	if strings.HasPrefix(from, "worker:") {
		branch, valid := verify.BranchOf(from)
		if !valid {
			return taskDoc{}, false, false, fmt.Errorf("sender %s names no valid branch", from)
		}
		repoDir, err := c.WorkerRepoDir(branch)
		if err != nil {
			return taskDoc{}, false, false, err
		}
		if repoDir == "" {
			return taskDoc{}, false, false, fmt.Errorf("no dispatch or resume row of crew %s names the repo of branch %s, and the worktree WORKER_TASK.md is the worker's to edit", c.ID, branch)
		}
		text, found, err := verify.ReadTask(repoDir, branch)
		if err != nil {
			return taskDoc{}, false, false, err
		}
		if found {
			return parseTaskDoc(text), true, true, nil
		}
	}
	doc, ok = o.taskDoc(ctx)
	return doc, ok, false, nil
}

// taskDoc is loadTaskDoc for the gate's crew and sender.
func (g gate) taskDoc(ctx context.Context) (doc taskDoc, ok, trusted bool, err error) {
	return loadTaskDoc(ctx, g.store, g.from, g.o)
}

// verified refuses a pr_open whose trusted doc has a runnable item unless the
// branch's latest crew verify run passed them all on the worktree's HEAD, or
// the dispatcher waived the ones that failed; it returns those waived ids.
func (g gate) verified(ctx context.Context, log logFile, items []acceptance.Item) (string, []string) {
	if len(acceptance.Runnable(items)) == 0 {
		return "", nil
	}
	if log.err != nil {
		return fmt.Sprintf("crew: refusing pr_open for %s — could not read the crew log for the verify check: %v", g.from, log.err), nil
	}
	head := git.Output(ctx, g.o.Git, "", "-C", g.o.Dir, "rev-parse", "HEAD")
	refusal, waived := verify.Gate(verify.GateInput{Lines: log.lines, Crew: g.crew, From: g.from, Head: head, Items: items})
	if refusal != "" {
		return fmt.Sprintf("crew: refusing pr_open for %s — %s", g.from, refusal), nil
	}
	return "", waived
}

// foldSeam runs one seam fold over the bus log: true when the log holds the
// seam. A log that will not read reports errLogUnreadable, and no log file at
// all holds no seam; both fail closed.
func foldSeam(o Options, prog string, log logFile, vars map[string]any) (bool, error) {
	if log.err != nil {
		return false, errLogUnreadable
	}
	if log.lines == nil {
		return false, nil
	}
	v, err := o.Fold(prog, log.lines, vars)
	if err != nil {
		return false, err
	}
	// RunAny hands an integer output back as json.Number.
	return v == json.Number("1"), nil
}

// planGated reports whether a session reading this task doc under protocol is
// gated on a plan seam: a non-light standard or deep implement session whose
// doc says `plan: required` and that is not a resume of the branch.
func planGated(doc taskDoc, protocol string) bool {
	return protocol != "light" && reviewGated(doc) && doc.plan == "required" && doc.resume != "true"
}

// reviewGated reports whether a session reading this task doc runs the code
// review gate: a standard or deep implement session.
func reviewGated(doc taskDoc) bool {
	return (doc.kind == "" || doc.kind == "implement") && (doc.tier == "standard" || doc.tier == "deep")
}

// seamVars are the seam folds' vars: $c crew, $b the branch session id, $r the
// reviewer role id, $e the task doc's engine.
func seamVars(crew, from string, doc taskDoc) map[string]any {
	// The branch session id: the session suffix `#s…` cut at its last occurrence.
	b := branchSession(from)
	return map[string]any{"c": crew, "b": b, "r": "role:" + strings.TrimPrefix(b, "worker:") + ":reviewer", "e": doc.engine}
}

func branchSession(from string) string {
	if i := strings.LastIndex(from, "#s"); i >= 0 {
		return from[:i]
	}
	return from
}

// taskDoc is the checkout's WORKER_TASK.md as both gate arms read it: through
// the git toplevel, or ok=false when there is no checkout or no regular doc
// there. An unreadable regular file is still read, its fields empty.
func (o Options) taskDoc(ctx context.Context) (taskDoc, bool) {
	top := git.Output(ctx, o.Git, "", "-C", o.Dir, "rev-parse", "--show-toplevel")
	if top == "" {
		return taskDoc{}, false
	}
	path := top + "/WORKER_TASK.md"
	if st, err := os.Stat(path); err != nil || !st.Mode().IsRegular() {
		return taskDoc{}, false
	}
	return readTaskDoc(path), true
}

// logFile is the bus log as `jq -R` reads it: lines, a final unterminated one
// included; nil lines = no log file; err = a regular file that will not read.
type logFile struct {
	lines []string
	err   error
}

func readLog(path string) logFile {
	if st, err := os.Stat(path); err != nil || !st.Mode().IsRegular() {
		return logFile{}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return logFile{lines: []string{}, err: err}
	}
	if len(data) == 0 {
		return logFile{lines: []string{}}
	}
	return logFile{lines: strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")}
}

// readTaskDoc is the doc plus its seven header fields: six (`tier`, `kind`,
// `engine`, `plan`, `resume`, `protocol_dir`) parsed via ledger.HeaderField as
// the first line anywhere that starts `field:` (`sed -n 's/^f:[[:space:]]*//p'
// | head -1 | tr -d '[:space:]'`: sed strips leading glibc spaces, multibyte
// ones included, then tr deletes every ASCII one), and `protocol` restricted
// by headerOnlyField to lines before the first blank line so body prose under
// `## Task` cannot trigger `doc.protocol == "light"`. An unreadable doc leaves
// every field empty.
func readTaskDoc(path string) taskDoc {
	data, err := os.ReadFile(path)
	if err != nil {
		return taskDoc{unreadable: true}
	}
	return parseTaskDoc(string(data))
}

func parseTaskDoc(text string) taskDoc {
	d := taskDoc{text: text}
	field := func(name string) string { return ledger.HeaderField(d.text, name) }
	d.tier, d.kind, d.engine = field("tier"), field("kind"), field("engine")
	d.plan, d.resume = field("plan"), field("resume")
	d.protocol = headerOnlyField(d.text, "protocol")
	d.protocolDir = field("protocol_dir")
	return d
}

// undeliveredGate refuses a worker session's pr_open/done while a dispatcher
// msg to that exact session is past its delivered mark: the worker finished
// without being handed the directive. The refusal prints the msgs and marks
// them delivered, so the retry passes once the worker has acted on them. It
// fails closed on an unreadable log or a lock that cannot be taken. True means
// refused.
func undeliveredGate(paths bus.Paths, crew, from, state string, stderr io.Writer) bool {
	if state != "pr_open" && state != "done" || !strings.HasPrefix(from, "worker:") {
		return false
	}
	c, err := paths.Crew(crew)
	if err != nil {
		say(stderr, "crew: status: invalid crew id %s\n", crew)
		return true
	}
	unlock, err := marks.Lock(c.State, crew, from)
	if err != nil {
		say(stderr, "crew: refusing %s for %s — cannot lock delivered marks: %v\n", state, from, err)
		return true
	}
	defer unlock()

	log := readLog(c.Log)
	switch {
	case log.err != nil:
		say(stderr, "crew: refusing %s for %s — could not read the crew log for the unread check: %v\n", state, from, log.err)
		return true
	case log.lines == nil:
		return false
	}
	events := bus.EventsFromLines(log.lines)
	rows, err := unread.Directives(events, crew, from, marks.Read(c.State, crew, from))
	if err != nil {
		say(stderr, "crew: refusing %s for %s — unread check failed: %v\n", state, from, err)
		return true
	}
	if len(rows) == 0 {
		return false
	}
	say(stderr, "crew: refusing %s for %s — %d dispatcher msg(s) to this session were never handed over; they print below and are now delivered: handle each per receiving-code-review (a work-changing directive re-opens the pipeline; a review worker blocks instead, per REVIEW_TASK P2), advance your seen-cursor over the JSON lines below (not this line), then retry\n", state, from, len(rows))
	recorded := make([]any, len(rows))
	wrote := true
	for i, v := range rows {
		spill.Expand(v, paths, crew)
		if jsonval.Encode(stderr, invisible.Value(v), false) != nil {
			wrote = false
		}
		recorded[i] = v
	}
	// A row that did not reach the wire stays undelivered for the retry.
	if wrote {
		marks.RecordHeld(c.State, crew, from, recorded)
	}
	return true
}
