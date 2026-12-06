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

const prFields = "state,mergeable,headRefOid,statusCheckRollup,reviews,reviewDecision"

type monitor struct {
	o       Options
	sub     Subscriber
	st      State
	dirty   bool
	idx     Index
	targets map[ID]Target // non-terminal
	open    map[ID]bool   // the last read showed OPEN
	pending map[ID]bool   // hinted, not yet re-read
}

// Run watches the crew's worker PRs until ctx is done, posting a pr_event row
// per event. It returns after the subscriber is closed.
func Run(ctx context.Context, o Options) {
	if o.Origin == nil {
		o.Origin = func(common string) string {
			out, _ := git.Origin(ctx, git.Exec{}, common)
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

	m := &monitor{o: o, targets: map[ID]Target{}, open: map[ID]bool{}, pending: map[ID]bool{}}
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
			m.open[id] = rec.LastState == "OPEN"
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
		case id := <-m.sub.Hints():
			m.pending[id] = true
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
	rows, cur, err := readRows(m.o.Log, start)
	if err != nil {
		m.report("scan", err)
		return
	}
	var add []map[string]any
	for _, r := range rows {
		if !backlog && r.end <= from && str(r.row, "kind") != "dispatch" {
			continue
		}
		add = append(add, r.row)
	}
	m.idx.Add(add, m.o.Crew)
	if (cur.Gen != "" || cur.Off > from) && cur != m.st.Cursor {
		m.st.Cursor = cur
		m.dirty = true
	}

	found, _ := m.idx.Targets(m.o.Origin, m.o.FallbackCommon)
	var fresh []Target
	for _, t := range sortedTargets(found) {
		if _, ok := m.st.PRs[t.ID]; ok {
			continue
		}
		m.st.PRs[t.ID] = &Record{Worker: t.Worker, Common: t.Common}
		m.targets[t.ID] = t
		m.dirty = true
		fresh = append(fresh, t)
	}
	m.flush()
	if first {
		fresh = sortedTargets(m.targets)
	}
	for _, t := range fresh {
		if _, ok := m.targets[t.ID]; ok {
			m.readAndDrain(ctx, t, backlog)
		}
	}
	if first || len(fresh) > 0 {
		m.update()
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

func (m *monitor) collectHints() {
	for {
		select {
		case id := <-m.sub.Hints():
			m.pending[id] = true
		default:
			return
		}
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
		m.readFailed(ctx, err)
		return
	}
	next, evs := Decide(rec, r, merged)
	if cached && len(evs) > 0 {
		if r, merged, err = m.fetch(ctx, t); err != nil {
			m.readFailed(ctx, err)
			return
		}
		next, evs = Decide(rec, r, merged)
	}
	for _, e := range evs {
		if err := m.o.Post(m.row(t, e)); err != nil {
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

func (m *monitor) readFailed(ctx context.Context, err error) {
	if ctx.Err() != nil {
		return
	}
	var re *gh.RunError
	if errors.As(err, &re) && strings.TrimSpace(re.Stderr) != "" {
		m.o.Report("read", "pr monitor: "+firstLine(strings.TrimSpace(re.Stderr)))
		return
	}
	m.report("read", err)
}

type prView struct {
	State             string        `json:"state"`
	Mergeable         string        `json:"mergeable"`
	HeadRefOid        string        `json:"headRefOid"`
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

func (m *monitor) row(t Target, e Event) string {
	ts := m.o.Now()
	return bus.FitLine(func(detail string) string {
		return encode(eventRow{
			TS: ts, CrewID: m.o.Crew, From: "pr-monitor:" + string(t.ID), To: "dispatcher:" + m.o.Crew,
			Kind: bus.KindPREvent,
			Body: eventBody{Event: e.Kind, PR: t.Number, Repo: t.Repo, URL: t.URL, Head: e.Head, Worker: t.Worker, Detail: detail},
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

type logRow struct {
	row map[string]any
	end int64 // offset just past the row's newline
}

// readRows decodes the complete lines of the log from offset from, skipping
// lines that are not JSON objects. The cursor ends at the last complete line,
// so a torn tail is read again next time. A missing log has no rows and keeps
// from.
func readRows(path string, from int64) ([]logRow, bus.OffsetCursor, error) {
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
	var rows []logRow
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
			rows = append(rows, logRow{row: row, end: off})
		}
	}
	return rows, bus.OffsetCursor{Gen: gen, Off: off}, nil
}
