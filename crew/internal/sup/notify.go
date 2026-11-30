package sup

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/noamsto/dispatcher/crew/internal/proc"
	"github.com/noamsto/dispatcher/crew/internal/sup/event"
	"github.com/noamsto/dispatcher/crew/internal/sup/transcript"
)

// DefaultRestamp is how often a lead's blocked row is re-posted while a
// request is open: the 300 s cycle of a held `crew await`.
const DefaultRestamp = 300 * time.Second

const (
	// supSource marks the status rows the supervisor writes as the worker.
	supSource = "sup"
	// detailMax bounds a row's detail in runes, suffixes included.
	detailMax     = 160
	restampCycles = int(DefaultBudget / DefaultRestamp)
)

// notifier posts a lead supervisor's own status rows: the start row, a
// blocked row naming the oldest open escalation, and working once the last
// one closes. Escalation rows are posted by one loop off the event pump.
type notifier struct {
	poster Poster
	table  *escalations
	scrub  *transcript.Scrubber
	every  time.Duration
	row    func(kind string, fields map[string]any)
	now    func() time.Time
	ticker func(time.Duration) (<-chan time.Time, func())

	kick chan struct{}

	mu     sync.Mutex // serialises posts so rows land in order
	last   string     // the last escalation row posted, cycle excluded
	failed bool       // the last post failed
}

// newNotifier is the notifier for worker, nil unless it is a lead with a poster.
func newNotifier(worker string, p Poster, t *escalations, scrub *transcript.Scrubber, every time.Duration,
	row func(string, map[string]any)) *notifier {
	if p == nil || !strings.HasPrefix(worker, "worker:") {
		return nil
	}
	if every <= 0 {
		every = DefaultRestamp
	}
	return &notifier{
		poster: p, table: t, scrub: scrub, every: every, row: row, now: time.Now,
		ticker: func(d time.Duration) (<-chan time.Time, func()) {
			tk := time.NewTicker(d)
			return tk.C, tk.Stop
		},
		kick: make(chan struct{}, 1),
	}
}

// changed tells the loop the open escalations changed; it never blocks.
func (n *notifier) changed() {
	if n == nil {
		return
	}
	select {
	case n.kick <- struct{}{}:
	default:
	}
}

// run posts escalation rows until ctx ends, re-stamping on a ticker that runs
// only while a request is open or the last post failed.
func (n *notifier) run(ctx context.Context) {
	if n == nil {
		return
	}
	var tick <-chan time.Time
	stop := func() {}
	defer func() { stop() }()
	for {
		var need bool
		select {
		case <-ctx.Done():
			return
		case <-n.kick:
			need = n.update(ctx)
		case <-tick:
			// With nothing open the tick retries the failed post through update.
			if need = n.restamp(ctx); !need {
				need = n.update(ctx)
			}
		}
		switch {
		case need && tick == nil:
			tick, stop = n.ticker(n.every)
		case !need && tick != nil:
			stop()
			tick, stop = nil, func() {}
		}
	}
}

// start posts `sup: start …`; prev is prevSupervisor's suffix.
func (n *notifier) start(ctx context.Context, engine, sid string, pid int, host, prev string) {
	if n == nil {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.post(ctx, "working", fmt.Sprintf("sup: start %s %s pid %d@%s%s", engine, sid, pid, host, prev), false)
}

// update posts the blocked row for the open escalations, or working once none
// is open and the worker's newest status row is still our blocked: a blocked
// the worker posted itself is never overwritten. It reports whether the loop
// needs its ticker: a request is open or the working post failed.
func (n *notifier) update(ctx context.Context) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	open := n.table.open()
	if len(open) == 0 {
		n.last = ""
		n.failed = false
		if state, source := n.poster.NewestOwn(ctx); state == "blocked" && source == supSource {
			n.post(ctx, "working", "", false)
		}
		return n.failed
	}
	if d := n.detail(open, 0); d != n.last {
		n.last = d
		n.post(ctx, "blocked", d, false)
	}
	return true
}

// restamp re-posts the blocked row with the oldest request's cycle. It
// reports whether any request is open.
func (n *notifier) restamp(ctx context.Context) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	open := n.table.open()
	if len(open) == 0 {
		return false
	}
	cycle := int(n.now().Sub(open[0].Issued) / n.every)
	n.post(ctx, "blocked", n.detail(open, min(max(cycle, 1), restampCycles)), true)
	return true
}

// post writes one row; callers hold n.mu. A failed post is journaled and
// marked, not retried here: the next change or tick posts the current state.
func (n *notifier) post(ctx context.Context, state, detail string, restamp bool) {
	pctx, cancel := context.WithTimeout(ctx, postTimeout)
	defer cancel()
	err := n.poster.Status(pctx, state, detail, restamp)
	n.failed = err != nil
	if err != nil {
		n.row("error", map[string]any{"text": "status post: " + err.Error()})
	}
}

// detail names the oldest open request, clipped so the whole line, suffixes
// included, stays within detailMax runes.
func (n *notifier) detail(open []Escalation, cycle int) string {
	oldest := open[0]
	suffix := " [req " + oldest.ID + "]"
	if len(open) > 1 {
		suffix += fmt.Sprintf(" (+%d pending)", len(open)-1)
	}
	if cycle > 0 {
		suffix += fmt.Sprintf(" (cycle %d of %d)", cycle, restampCycles)
	}
	return clipRunes(n.headline(oldest), detailMax-utf8.RuneCountInString(suffix)) + suffix
}

// headline is the row's request line. It carries only fields that cannot hold
// a secret: the tool name, plus a command's program word, a file tool's
// scrubbed path or a fetch's host. Question and plan text is model-written
// prose no scrub can clean, so those rows name only the tool. The row is a
// wake-up signal; every decision reads the full request through
// `crew sup show`.
func (n *notifier) headline(e Escalation) string {
	if e.Class == event.ClassQuestion || e.Class == event.ClassPlan {
		return "question: " + oneLine(scrubText(n.scrub, e.Req.Tool))
	}
	s := e.Req.Tool
	if sum := n.rowSummary(e.Req); sum != "" {
		s += " " + sum
	}
	return "permission: " + oneLine(scrubText(n.scrub, s))
}

// rowSummary is a command's first word, a file tool's path, a fetch's host,
// and nothing for any other tool.
func (n *notifier) rowSummary(r *event.Request) string {
	switch r.Detail.Kind {
	case "bash":
		return firstWord(r.Detail.Command)
	case "read", "write":
		p := scrubText(n.scrub, r.Detail.Path)
		if strings.Contains(p, "[redacted]") || strings.Contains(p, "[email]") {
			return ""
		}
		return p
	case "web":
		if u, err := url.Parse(r.Detail.URL); err == nil && plainHost.MatchString(u.Hostname()) {
			return u.Hostname()
		}
	}
	return ""
}

var (
	plainWord = regexp.MustCompile(`^[A-Za-z0-9._/+][A-Za-z0-9._/+-]*$`)
	plainHost = regexp.MustCompile(`^[A-Za-z0-9.-]+$`)
)

// firstWord is cmd's first word when it is plain (not an assignment, a quote
// or a URL), with " …" when more words follow; "…" when it is not plain, and
// empty for an empty cmd. Any later word may be an argument holding a secret.
func firstWord(cmd string) string {
	words := strings.Fields(cmd)
	switch {
	case len(words) == 0:
		return ""
	case !plainWord.MatchString(words[0]):
		return "…"
	case len(words) == 1:
		return words[0]
	}
	return words[0] + " …"
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func clipRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

// prevSupervisor is the start row's ` prev <pid>@<host> <ended|gone>` for the
// supervisor record the last run left in session.json: ended when it was
// marked clean, gone when its pid is not alive with its start token. It is
// empty with no record, or one whose process still runs.
func prevSupervisor(dir string, t proc.Table) string {
	b, err := os.ReadFile(filepath.Join(dir, SessionFile))
	if err != nil {
		return ""
	}
	var s Session
	if json.Unmarshal(b, &s) != nil || s.Sup.PID <= 0 {
		return ""
	}
	how := "gone"
	if s.Sup.Ended {
		how = "ended"
	} else if start, ok := t.Start(s.Sup.PID); ok && start == s.Sup.Start && t.Alive(s.Sup.PID) {
		return ""
	}
	host := s.Sup.Host
	if len(host) > 253 || !plainHost.MatchString(host) { // 253: the longest DNS name
		host = "?" // session.json is child-writable: no planted text on the bus
	}
	return fmt.Sprintf(" prev %d@%s %s", s.Sup.PID, host, how)
}
