package cleanup

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/filekind"
	"github.com/noamsto/dispatcher/crew/internal/reap"
	"github.com/noamsto/dispatcher/crew/internal/snooze"
	"github.com/noamsto/dispatcher/crew/internal/style"
	"github.com/noamsto/dispatcher/crew/internal/wtgit"
)

// previewLines caps each git listing shown per item.
const previewLines = 8

// Ref is an issue or PR and its GitHub state ("unknown" when gh could not say).
type Ref struct {
	Ref   string `json:"ref"`
	State string `json:"state"`
}

// Item is one worktree a human may want to clean up.
type Item struct {
	Repo     string `json:"repo"`
	Branch   string `json:"branch"`
	Codename string `json:"codename,omitempty"`
	Reason   string `json:"reason"`
	Stale    bool   `json:"stale"`
	Worktree string `json:"worktree"`
	State    string `json:"state,omitempty"`
	// AgeS is the seconds since the last status; 0 when the bus has none.
	AgeS     int64    `json:"age_s,omitempty"`
	Issues   []Ref    `json:"issues,omitempty"`
	PR       *Ref     `json:"pr,omitempty"`
	Status   []string `json:"status,omitempty"`
	Unpushed []string `json:"unpushed,omitempty"`
	Diffstat string   `json:"diffstat,omitempty"`

	// tmux is the codename's tmux colour.
	tmux  string
	paths bus.Paths
	cwd   string
	// inspect and remove are reap's printed commands for a stale keep, for --ask's no-popup fallback.
	inspect, remove string
	tip             string
	// unverifiedClaims counts issue claims gh cannot check.
	unverifiedClaims int
	// callerCwd is where the user ran the command; reap changes the process's.
	callerCwd string
}

// repoName is the checkout's directory name, the archive's repo key.
func (it *Item) repoName() string { return filepath.Base(filepath.Dir(it.paths.Common)) }

// gather resolves every repo's candidates into items.
func (o Options) gather(ctx context.Context, buses []bus.Paths, cwds map[string]string, callerCwd string, stderr io.Writer) ([]*Item, int) {
	var items []*Item
	for _, p := range buses {
		cands, code := reap.Candidates(ctx, p, cwds[p.Common], stderr, o.Reap)
		if code != 0 {
			return nil, code
		}
		for _, c := range cands {
			it := o.item(ctx, p, cwds[p.Common], c)
			if it != nil {
				it.callerCwd = callerCwd
				items = append(items, it)
			}
		}
	}
	return items, 0
}

func (o Options) item(ctx context.Context, p bus.Paths, cwd string, c reap.Candidate) *Item {
	if c.Worktree == "" {
		// A tip-past keep names no worktree; the list is of worktrees.
		wt, ok := o.worktreeOf(ctx, p, c.Branch)
		if !ok {
			return nil
		}
		c.Worktree = wt
	}
	it := &Item{
		tip:  o.branchTip(ctx, p, c.Branch),
		Repo: p.Common, Branch: c.Branch, Codename: c.Codename, Reason: c.StaleReason,
		tmux: c.Tmux, Stale: c.Stale, Worktree: c.Worktree, State: c.State, paths: p, cwd: cwd, unverifiedClaims: c.UnverifiedClaims,
		inspect: c.Inspect, remove: c.Remove,
	}
	if !c.Stale && snooze.Active(p.Dir, c.Branch, it.snoozeKey(), o.now()) {
		return nil
	}
	if it.Reason == "" {
		it.Reason = c.Reason
	}
	if c.StatusTS > 0 {
		it.AgeS = max(0, (o.now().UnixMilli()-c.StatusTS)/1000)
	}
	for _, n := range c.Issues {
		it.Issues = append(it.Issues, Ref{"#" + n, o.ghState(ctx, "issue", n)})
	}
	if c.PR != "" {
		it.PR = &Ref{c.PR, o.ghState(ctx, "pr", c.PR)}
	}
	o.fillGit(ctx, it)
	return it
}

func (it *Item) snoozeKey() snooze.Key { return snooze.Key{Tip: it.tip, Worktree: it.Worktree} }

// branchTip is the branch's commit, "" when unreadable.
func (o Options) branchTip(ctx context.Context, p bus.Paths, branch string) string {
	cmd, err := wtgit.CommonCommand(ctx, p.Common, wtgit.Opts{Stderr: io.Discard}, "rev-parse", "--verify", "refs/heads/"+branch)
	if err != nil {
		return ""
	}
	out, _ := cmd.Output()
	return strings.TrimSpace(string(out))
}

// worktreeOf is the branch's worktree from `git worktree list`.
func (o Options) worktreeOf(ctx context.Context, p bus.Paths, branch string) (string, bool) {
	cmd, err := wtgit.CommonCommand(ctx, p.Common, wtgit.Opts{Stderr: io.Discard}, "worktree", "list", "--porcelain")
	if err != nil {
		return "", false
	}
	out, err := cmd.Output()
	if err != nil {
		return "", false
	}
	var dir string
	for line := range strings.SplitSeq(string(out), "\n") {
		switch {
		case strings.HasPrefix(line, "worktree "):
			dir = strings.TrimPrefix(line, "worktree ")
		case line == "branch refs/heads/"+branch && filekind.IsDir(dir):
			return dir, true
		}
	}
	return "", false
}

// ghState is `gh <kind> view <ref> --json state`, "unknown" when unreadable.
func (o Options) ghState(ctx context.Context, kind, ref string) string {
	state, err := o.Reap.Probes.Gh.Run(ctx, kind, "view", ref, "--json", "state", "--jq", ".state")
	if err != nil || state == "" {
		return "unknown"
	}
	return state
}

// fillGit adds the worktree's status, unpushed commits and diffstat. A read
// that fails leaves its field empty: the item is for deciding, not proving.
func (o Options) fillGit(ctx context.Context, it *Item) {
	admin, err := wtgit.AdminDir(it.paths.Common, it.Worktree)
	if err != nil {
		return
	}
	if st, err := wtgit.Status(ctx, admin, it.Worktree, wtgit.Opts{Stderr: io.Discard}, "--untracked-files=all"); err == nil && st != "" {
		it.Status = strings.Split(st, "\n")
	}
	if cmd, err := wtgit.CommonCommand(ctx, it.paths.Common, wtgit.Opts{Stderr: io.Discard},
		"log", "--oneline", "refs/heads/"+it.Branch, "--not", "--remotes"); err == nil {
		if out, err := cmd.Output(); err == nil && len(out) > 0 {
			it.Unpushed = strings.Split(strings.TrimRight(string(out), "\n"), "\n")
		}
	}
	if cmd, err := wtgit.Command(ctx, admin, it.Worktree, wtgit.Opts{Stderr: io.Discard}, "diff", "--stat", "HEAD", "--"); err == nil {
		if out, err := cmd.Output(); err == nil {
			it.Diffstat = strings.TrimRight(string(out), "\n")
		}
	}
}

// plain replaces control characters, so worker-written text (commit subjects,
// file names, bus values) cannot drive the reviewer's terminal.
func plain(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return '?'
		}
		return r
	}, s)
}

// render is the block a human reads before deciding. prefix leads the header
// line ("[1/3] " in review).
func (it *Item) render(w io.Writer, st style.Style, prefix string) {
	rawDiffstat := it.Diffstat
	it = it.sanitized()
	name := it.Branch
	if it.Codename != "" {
		name += " (" + it.Codename + ")"
	}
	if st.On {
		it.renderStyled(w, st, prefix, rawDiffstat)
		return
	}
	p := func(format string, a ...any) { _, _ = fmt.Fprintf(w, format, a...) }
	p("%s%s: %s\n", prefix, filepath.Base(filepath.Dir(it.Repo)), name)
	p("  reason:   %s\n", it.Reason)
	p("  last:     %s\n", it.lastLine())
	p("  issue/PR: %s\n", it.links())
	p("  worktree: %s\n", it.Worktree)
	listing(w, "uncommitted", it.Status)
	listing(w, "unpushed", it.Unpushed)
	if it.Diffstat != "" {
		p("  diffstat:\n")
		lines := strings.Split(it.Diffstat, "\n")
		for _, l := range lines[:min(len(lines), previewLines)] {
			p("    %s\n", l)
		}
		if len(lines) > previewLines {
			p("    … %d more\n", len(lines)-previewLines)
		}
	}
}

func (it *Item) lastLine() string {
	last := "no status on the bus"
	if it.State != "" {
		last = it.State
		if it.AgeS > 0 {
			last += ", " + age(it.AgeS) + " ago"
		}
	}
	return last
}

// valueCol is the width of the indent plus the longest label ("uncommitted:")
// plus its gap.
const valueCol = 2 + len("uncommitted:") + 1

// renderStyled is render with colour, one label column and wrapped values. It
// is already sanitized except Diffstat, which keeps its newlines.
func (it *Item) renderStyled(w io.Writer, st style.Style, prefix, rawDiffstat string) {
	p := func(s string) { _, _ = io.WriteString(w, s+"\n") }
	head := prefix + filepath.Base(filepath.Dir(it.Repo)) + ": " + it.Branch
	if it.Codename != "" {
		p(st.Bold(head+" (") + st.Codename(it.tmux, it.Codename) + st.Bold(")"))
	} else {
		p(st.Bold(head))
	}
	field := func(label, value string, colour func(string) string) {
		pad := strings.Repeat(" ", valueCol-2-len(label))
		lines := []string{value}
		if st.Width > 0 {
			lines = style.Wrap(value, max(st.Width-valueCol, 1), true)
		}
		for i, l := range lines {
			if colour != nil {
				l = colour(l)
			}
			if i == 0 {
				p("  " + st.Dim(label) + pad + l)
				continue
			}
			p(strings.Repeat(" ", valueCol) + l)
		}
	}
	states := func(l string) string { return colourStates(st, l) }
	field("reason:", it.Reason, nil)
	field("last:", it.lastLine(), states)
	field("issue/PR:", it.links(), states)
	field("worktree:", it.Worktree, nil)
	block := func(label string, lines []string, colour func(string) string) {
		field(label, strconv.Itoa(len(lines)), nil)
		for _, l := range lines[:min(len(lines), previewLines)] {
			p(strings.Repeat(" ", valueCol) + colour(l))
		}
		if len(lines) > previewLines {
			p(strings.Repeat(" ", valueCol) + st.Dim("… "+strconv.Itoa(len(lines)-previewLines)+" more"))
		}
	}
	if len(it.Status) > 0 {
		block("uncommitted:", it.Status, st.StatusLetters)
	}
	if len(it.Unpushed) > 0 {
		block("unpushed:", it.Unpushed, func(l string) string { return l })
	}
	if rawDiffstat == "" {
		return
	}
	var files []string
	summary := ""
	for _, l := range strings.Split(rawDiffstat, "\n") {
		l = plain(l)
		if strings.Contains(l, " changed") && !strings.Contains(l, "|") {
			summary = l
			continue
		}
		files = append(files, l)
	}
	field("diffstat:", "", nil)
	for _, l := range files[:min(len(files), previewLines)] {
		p(strings.Repeat(" ", valueCol) + st.Diffstat(l))
	}
	if len(files) > previewLines {
		p(strings.Repeat(" ", valueCol) + st.Dim("… "+strconv.Itoa(len(files)-previewLines)+" more"))
	}
	if summary != "" {
		p(strings.Repeat(" ", valueCol) + st.Diffstat(summary))
	}
}

// colourStates paints the state words of a last/links line.
func colourStates(st style.Style, line string) string {
	words := strings.Split(line, " ")
	for i, w := range words {
		bare := strings.TrimSuffix(w, ",")
		words[i] = st.StateWord(bare) + w[len(bare):]
	}
	return strings.Join(words, " ")
}

// sanitized is a copy whose text fields are safe to print.
func (it *Item) sanitized() *Item {
	c := *it
	c.State = plain(it.State)
	c.Branch, c.Codename, c.Reason, c.Worktree, c.Diffstat = plain(it.Branch), plain(it.Codename), plain(it.Reason), plain(it.Worktree), plain(it.Diffstat)
	c.Status, c.Unpushed = mapLines(it.Status), mapLines(it.Unpushed)
	return &c
}

func mapLines(in []string) []string {
	out := make([]string, len(in))
	for i, l := range in {
		out[i] = plain(l)
	}
	return out
}

func (it *Item) links() string {
	var parts []string
	for _, i := range it.Issues {
		parts = append(parts, "issue "+i.Ref+" "+i.State)
	}
	if it.PR != nil {
		parts = append(parts, "PR "+it.PR.Ref+" "+it.PR.State)
	} else {
		parts = append(parts, "no PR")
	}
	return strings.Join(parts, ", ")
}

func listing(w io.Writer, what string, lines []string) {
	if len(lines) == 0 {
		return
	}
	_, _ = fmt.Fprintf(w, "  %s: %d\n", what, len(lines))
	for _, l := range lines[:min(len(lines), previewLines)] {
		_, _ = fmt.Fprintf(w, "    %s\n", l)
	}
	if len(lines) > previewLines {
		_, _ = fmt.Fprintf(w, "    … %d more\n", len(lines)-previewLines)
	}
}

// age is a duration in the largest whole unit.
func age(secs int64) string {
	d := time.Duration(secs) * time.Second
	switch {
	case d >= 24*time.Hour:
		return strconv.FormatInt(int64(d/(24*time.Hour)), 10) + "d"
	case d >= time.Hour:
		return strconv.FormatInt(int64(d/time.Hour), 10) + "h"
	default:
		return strconv.FormatInt(int64(d/time.Minute), 10) + "m"
	}
}
