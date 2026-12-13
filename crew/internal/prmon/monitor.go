package prmon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/ciwait"
	"github.com/noamsto/dispatcher/crew/internal/gh"
	"github.com/noamsto/dispatcher/crew/internal/git"
	"github.com/noamsto/dispatcher/crew/internal/invisible"
	"github.com/noamsto/dispatcher/crew/internal/lock"
)

// Options configures Run.
type Options struct {
	Crew, Log, StateFile, StateRoot, FallbackCommon string

	GH        gh.Client
	Origin    func(common string) string           // nil: git.Origin
	Subscribe func(ctx context.Context) Subscriber // nil: NewForged(ctx, PollEvery, time.Now)
	ScanTick  <-chan time.Time                     // nil: a ticker at ScanEvery
	PollTick  <-chan time.Time                     // nil: a ticker at PollEvery
	Now       func() int64                         // real ms clock for row ts
	Post      func(line string) error              // nil: bus.Append(Log, line)
	Report    func(cause, detail string)           // one error line per failure
}

const (
	ScanEvery = 30 * time.Second
	PollEvery = ciwait.DefaultInterval
)

const prFields = "state,mergeable,headRefOid,headRefName,baseRefName,statusCheckRollup,reviews,reviewDecision"

type monitor struct {
	o       Options
	sub     Subscriber
	st      State
	dirty   bool
	idx     Index
	targets map[ID]Target   // non-terminal
	open    map[ID]bool     // the last read showed OPEN
	pending map[ID]bool     // hinted, not yet re-read
	skipped map[string]bool // target skips already reported
}

// Run watches the crew's worker PRs until ctx is done, posting a pr_event row
// per event. It returns after the subscriber is closed.
func Run(ctx context.Context, o Options) {
	if o.Origin == nil {
		unreadable := map[string]bool{}
		o.Origin = func(common string) string {
			out, err := git.Origin(ctx, git.Exec{}, common)
			if err != nil && !unreadable[common] {
				unreadable[common] = true
				o.Report("target", "pr monitor: origin of "+common+" unreadable: "+firstLine(err.Error()))
			}
			return strings.TrimSpace(out)
		}
	}
	if o.Subscribe == nil {
		o.Subscribe = func(ctx context.Context) Subscriber { return NewForged(ctx, PollEvery, time.Now) }
	}
	if o.Post == nil {
		o.Post = func(line string) error { return bus.Append(o.Log, line) }
	}
	scanTick, pollTick := o.ScanTick, o.PollTick
	if scanTick == nil {
		tk := time.NewTicker(ScanEvery)
		defer tk.Stop()
		scanTick = tk.C
	}
	if pollTick == nil {
		tk := time.NewTicker(PollEvery)
		defer tk.Stop()
		pollTick = tk.C
	}

	m := &monitor{o: o, targets: map[ID]Target{}, open: map[ID]bool{}, pending: map[ID]bool{}, skipped: map[string]bool{}}
	st, err := Load(o.StateFile)
	if err != nil {
		m.report("state", err)
	}
	m.st = st
	for id, rec := range st.PRs {
		if rec == nil || rec.Terminal {
			continue
		}
		if t, ok := storedTarget(id, rec); ok {
			m.targets[id] = t
			m.open[id] = rec.LastState == "OPEN" || rec.LastState == ""
		}
	}

	m.sub = o.Subscribe(ctx)
	defer m.sub.Close()
	m.scan(ctx, true)
	for {
		select {
		case <-ctx.Done():
			return
		case <-scanTick:
			m.scan(ctx, false)
		case <-pollTick:
			m.poll(ctx)
		case <-m.sub.Hints():
			m.drain(ctx)
		}
	}
}

// storedTarget rebuilds a persisted target from its ID.
func storedTarget(id ID, rec *Record) (Target, bool) {
	repo, num, ok := strings.Cut(string(id), "#")
	n, err := strconv.Atoi(num)
	if !ok || err != nil || n <= 0 || strings.Count(repo, "/") != 1 {
		return Target{}, false
	}
	return Target{
		ID: id, Repo: repo, Number: n,
		URL:    fmt.Sprintf("https://github.com/%s/pull/%d", repo, n),
		Worker: rec.Worker, Common: rec.Common,
	}, true
}

// scan reads the log past the cursor and reads every target it finds. The
// first scan and a scan of a replaced log read the whole log and are a
// backlog: their reads are cached, and the first scan also reads every target
// carried over from the state file.
func (m *monitor) scan(ctx context.Context, first bool) {
	from, reset, err := bus.Resume(m.o.Log, m.st.Cursor)
	if err != nil {
		m.report("scan", err)
		return
	}
	if reset {
		m.idx.Reset()
		from = 0
		m.st.Cursor = bus.OffsetCursor{}
		m.dirty = true
	}
	backlog := first || reset
	start := from
	if backlog {
		start = 0
	}
	rows, cur, err := readLog(m.o.Log, start)
	if err != nil {
		m.report("scan", err)
		return
	}
	// The log was replaced between Resume and the read: rows were read from
	// the old log's offset, so start over and let Resume see the new epoch.
	if !backlog && cur.Gen != "" && m.st.Cursor.Gen != "" && cur.Gen != m.st.Cursor.Gen {
		m.scan(ctx, first)
		return
	}
	m.idx.Add(rows, m.o.Crew)
	if (cur.Gen != "" || cur.Off > from) && cur != m.st.Cursor {
		m.st.Cursor = cur
		m.dirty = true
	}

	found, skips := m.idx.Targets(m.o.Origin, m.o.FallbackCommon)
	for _, skip := range skips {
		if !m.skipped[skip] {
			m.skipped[skip] = true
			m.o.Report("target", "pr monitor: skipped "+skip)
		}
	}
	var fresh []Target
	for _, t := range sortedTargets(found) {
		// A number retired as not found may later belong to another worker's PR.
		if rec, ok := m.st.PRs[t.ID]; ok && rec != nil && (!rec.Terminal || rec.Seen || rec.NotFound < notFoundReads || rec.Worker == t.Worker) {
			continue
		}
		m.st.PRs[t.ID] = &Record{Worker: t.Worker, Common: t.Common}
		m.targets[t.ID] = t
		m.open[t.ID] = true
		m.dirty = true
		fresh = append(fresh, t)
	}
	m.flush()
	if first {
		fresh = sortedTargets(m.targets)
	}
	if first || len(fresh) > 0 {
		m.update()
	}
	for _, t := range fresh {
		if _, ok := m.targets[t.ID]; ok {
			m.readAndDrain(ctx, t, backlog)
		}
	}
}

// poll reads every target, cached, then lets the subscriber respawn ended
// children.
func (m *monitor) poll(ctx context.Context) {
	for _, t := range sortedTargets(m.targets) {
		if _, ok := m.targets[t.ID]; ok {
			m.readAndDrain(ctx, t, true)
		}
	}
	m.update()
}

func (m *monitor) readAndDrain(ctx context.Context, t Target, cached bool) {
	m.read(ctx, t, cached)
	m.drain(ctx)
}

// drain re-reads every hinted target, fresh. Hints that arrive meanwhile
// coalesce into the pending set, so a burst costs one or two reads per PR.
func (m *monitor) drain(ctx context.Context) {
	for {
		m.collectHints()
		if len(m.pending) == 0 {
			return
		}
		ids := make([]ID, 0, len(m.pending))
		for id := range m.pending {
			ids = append(ids, id)
		}
		id := slices.Min(ids)
		delete(m.pending, id)
		if t, ok := m.targets[id]; ok {
			m.read(ctx, t, false)
		}
	}
}

// collectHints clears the signal before taking the set, so a hint landing in
// between leaves a signal behind.
func (m *monitor) collectHints() {
	select {
	case <-m.sub.Hints():
	default:
	}
	for _, id := range m.sub.TakeHints() {
		m.pending[id] = true
	}
}

// read applies one read of t: it posts the events, records the result, and
// drops t once it is terminal. An event from a cached read is confirmed by a
// fresh read, which alone decides.
func (m *monitor) read(ctx context.Context, t Target, cached bool) {
	if ctx.Err() != nil {
		return
	}
	rctx := ctx
	if cached {
		rctx = gh.Cached(ctx)
	}
	rec := m.st.PRs[t.ID]
	r, merged, err := m.fetch(rctx, t)
	if err != nil {
		m.readFailed(ctx, t, err)
		return
	}
	next, evs := Decide(rec, r, merged)
	if cached && len(evs) > 0 {
		if r, merged, err = m.fetch(ctx, t); err != nil {
			m.readFailed(ctx, t, err)
			return
		}
		next, evs = Decide(rec, r, merged)
	}
	next.NotFound = 0
	for _, e := range evs {
		if err := m.o.Post(m.row(t, r.HeadRefName, e)); err != nil {
			m.report("post", err)
			return
		}
	}
	if rec == nil || !reflect.DeepEqual(*rec, next) {
		m.st.PRs[t.ID] = &next
		m.dirty = true
	}
	m.open[t.ID] = r.State == "OPEN"
	saved := m.flush()
	if !next.Terminal {
		return
	}
	delete(m.targets, t.ID)
	delete(m.open, t.ID)
	// Only once the terminal record is saved: a crash before it repeats the
	// read with the marker still there instead of reporting a crew merge.
	if merged && saved {
		ConsumeCrewMerge(m.o.StateRoot, t.Repo, t.Number)
	}
	m.update()
}

// notFoundReads is how many consecutive reads must find no such PR before the
// target is dropped: a PR that is gone or invisible would be polled forever.
const notFoundReads = 3

func (m *monitor) readFailed(ctx context.Context, t Target, err error) {
	if ctx.Err() != nil {
		return
	}
	text := err.Error()
	var re *gh.RunError
	if errors.As(err, &re) && strings.TrimSpace(re.Stderr) != "" {
		text = strings.TrimSpace(re.Stderr)
		m.o.Report("read", "pr monitor: "+firstLine(text))
	} else {
		m.report("read", err)
	}
	if !notFound(text) {
		return
	}
	rec := m.st.PRs[t.ID]
	if rec == nil {
		return
	}
	rec.NotFound++
	m.dirty = true
	if rec.NotFound >= notFoundReads {
		rec.Terminal = true
	}
	if !m.flush() || !rec.Terminal {
		return
	}
	delete(m.targets, t.ID)
	delete(m.open, t.ID)
	m.o.Report("target", fmt.Sprintf("pr monitor: %s (%s) not found; no longer watched", t.ID, t.Worker))
	m.update()
}

func notFound(text string) bool {
	text = strings.ToLower(text)
	return strings.Contains(text, "could not resolve to a pullrequest") || strings.Contains(text, "no pull requests found")
}

type prView struct {
	State             string        `json:"state"`
	Mergeable         string        `json:"mergeable"`
	HeadRefOid        string        `json:"headRefOid"`
	HeadRefName       string        `json:"headRefName"`
	BaseRefName       string        `json:"baseRefName"`
	StatusCheckRollup ciwait.Rollup `json:"statusCheckRollup"`
	ReviewDecision    string        `json:"reviewDecision"`
	Reviews           []struct {
		ID     string `json:"id"`
		Author struct {
			Login string `json:"login"`
		} `json:"author"`
		State       string `json:"state"`
		SubmittedAt string `json:"submittedAt"`
	} `json:"reviews"`
}

// fetch reads t; merged reports a crew-merge marker for a MERGED read. A read
// without a known state is an error, so a bad read never makes a PR terminal.
func (m *monitor) fetch(ctx context.Context, t Target) (PRRead, bool, error) {
	out, err := m.o.GH.Run(ctx, "pr", "view", strconv.Itoa(t.Number), "--repo", t.Repo, "--json", prFields)
	if err != nil {
		return PRRead{}, false, err
	}
	var v prView
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		return PRRead{}, false, fmt.Errorf("pr view: %w", err)
	}
	switch v.State {
	case "OPEN", "MERGED", "CLOSED":
	default:
		return PRRead{}, false, fmt.Errorf("pr view: unexpected state %q", v.State)
	}
	r := PRRead{
		State: v.State, Mergeable: v.Mergeable, HeadRefOid: v.HeadRefOid,
		HeadRefName: v.HeadRefName, BaseRefName: v.BaseRefName,
		Rollup: v.StatusCheckRollup, ReviewDecision: v.ReviewDecision,
	}
	for _, rv := range v.Reviews {
		r.Reviews = append(r.Reviews, Review{ID: rv.ID, Author: rv.Author.Login, State: rv.State, SubmittedAt: rv.SubmittedAt})
	}
	merged := r.State == "MERGED" && CrewMerged(m.o.StateRoot, t.Repo, t.Number)
	return r, merged, nil
}

type eventBody struct {
	Event  string `json:"event"`
	PR     int    `json:"pr"`
	Repo   string `json:"repo"`
	URL    string `json:"url"`
	Branch string `json:"branch"`
	Head   string `json:"head"`
	Worker string `json:"worker"`
	Detail string `json:"detail"`
}

type eventRow struct {
	TS     int64     `json:"ts"`
	CrewID string    `json:"crew_id"`
	From   string    `json:"from"`
	To     string    `json:"to"`
	Kind   bus.Kind  `json:"kind"`
	Body   eventBody `json:"body"`
}

func (m *monitor) row(t Target, branch string, e Event) string {
	ts := m.o.Now()
	return bus.FitLine(func(detail string) string {
		return encode(eventRow{
			TS: ts, CrewID: m.o.Crew, From: "pr-monitor:" + string(t.ID), To: "dispatcher:" + m.o.Crew,
			Kind: bus.KindPREvent,
			Body: eventBody{Event: e.Kind, PR: t.Number, Repo: t.Repo, URL: t.URL, Branch: invisible.Escape(branch), Head: e.Head, Worker: t.Worker, Detail: detail},
		})
	}, e.Detail)
}

func encode(v any) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return strings.TrimSuffix(b.String(), "\n")
}

// update subscribes exactly the targets whose last read showed OPEN.
func (m *monitor) update() {
	var open []Target
	for _, t := range sortedTargets(m.targets) {
		if m.open[t.ID] {
			open = append(open, t)
		}
	}
	m.sub.Update(open)
}

// flush saves the state if it changed; false when the save failed.
func (m *monitor) flush() bool {
	if !m.dirty {
		return true
	}
	if err := Save(m.o.StateFile, m.st); err != nil {
		m.report("state", err)
		return false
	}
	m.dirty = false
	return true
}

func (m *monitor) report(cause string, err error) {
	m.o.Report(cause, "pr monitor: "+firstLine(err.Error()))
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}

func sortedTargets(ts map[ID]Target) []Target {
	out := make([]Target, 0, len(ts))
	for _, t := range ts {
		out = append(out, t)
	}
	slices.SortFunc(out, func(a, b Target) int { return strings.Compare(string(a.ID), string(b.ID)) })
	return out
}

// readLog is readRows, swappable so a test can act between Resume and the read.
var readLog = readRows

// readRows decodes the complete lines of the log from offset from, skipping
// lines that are not JSON objects. The cursor ends at the last complete line,
// so a torn tail is read again next time. A missing log has no rows and keeps
// from.
func readRows(path string, from int64) ([]map[string]any, bus.OffsetCursor, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, bus.OffsetCursor{Off: from}, nil
	}
	if err != nil {
		return nil, bus.OffsetCursor{}, err
	}
	defer func() { _ = f.Close() }()
	gen, err := bus.Epoch(f)
	if err != nil {
		return nil, bus.OffsetCursor{}, err
	}
	if _, err := f.Seek(from, io.SeekStart); err != nil {
		return nil, bus.OffsetCursor{}, err
	}
	var rows []map[string]any
	off := from
	br := bufio.NewReader(f)
	for {
		line, err := br.ReadBytes('\n')
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, bus.OffsetCursor{}, err
		}
		off += int64(len(line))
		var row map[string]any
		if json.Unmarshal(line, &row) == nil {
			rows = append(rows, row)
		}
	}
	return rows, bus.OffsetCursor{Gen: gen, Off: off}, nil
}

// RunLocked runs Run once it holds lockDir, retrying every retryEvery, so one
// monitor per crew posts. It returns without running when ctx ends first.
// owner is the pid in production, so the exclusion is between processes:
// lock.Acquire lets the same owner re-acquire in-process.
func RunLocked(ctx context.Context, o Options, lockDir, owner string, retryEvery time.Duration) {
	tk := time.NewTicker(retryEvery)
	defer tk.Stop()
	for !lock.Acquire(lockDir, owner) {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
		}
	}
	defer lock.Release(lockDir)
	Run(ctx, o)
}
