package prmon

import (
	"bufio"
	"context"
	"maps"
	"os/exec"
	"slices"
	"strconv"
	"sync"
	"time"
)

// Subscriber keeps a live change subscription for a set of open PRs.
type Subscriber interface {
	Update(targets []Target) // reconcile to exactly these (open) targets
	// Hints signals that TakeHints has IDs; it never carries them, so one PR's
	// burst cannot displace another PR's hint.
	Hints() <-chan struct{}
	TakeHints() []ID // the hinted IDs since the last call, sorted
	Close()
}

const forgedEvents = "mergeable.changed,checks.completed,review.submitted,review_decision.changed,state.changed,head.changed"

// respawnJitter lets a child that died just after a poll tick come back on
// the next tick instead of the one after.
const respawnJitter = 5 * time.Second

type forgedSub struct {
	ctx          context.Context
	respawnEvery time.Duration
	now          func() time.Time
	sig          chan struct{}

	hmu     sync.Mutex
	pending map[ID]bool

	mu       sync.Mutex
	closed   bool
	children map[ID]*forgedChild
}

type forgedChild struct {
	cancel  context.CancelFunc
	done    chan struct{}
	started time.Time
}

func (c *forgedChild) stop() {
	c.cancel()
	<-c.done
}

func (c *forgedChild) ended() bool {
	select {
	case <-c.done:
		return true
	default:
		return false
	}
}

// NewForged returns a Subscriber running one `forged watch` per target. A
// child whose stream ended is restarted by Update at most once per
// respawnEvery, so a down forged costs one spawn per PR per period.
func NewForged(ctx context.Context, respawnEvery time.Duration, now func() time.Time) Subscriber {
	return &forgedSub{
		ctx:          ctx,
		respawnEvery: respawnEvery,
		now:          now,
		sig:          make(chan struct{}, 1),
		pending:      map[ID]bool{},
		children:     map[ID]*forgedChild{},
	}
}

func (s *forgedSub) Hints() <-chan struct{} { return s.sig }

func (s *forgedSub) TakeHints() []ID {
	s.hmu.Lock()
	defer s.hmu.Unlock()
	ids := slices.Sorted(maps.Keys(s.pending))
	clear(s.pending)
	return ids
}

func (s *forgedSub) hint(id ID) {
	s.hmu.Lock()
	s.pending[id] = true
	s.hmu.Unlock()
	select {
	case s.sig <- struct{}{}:
	default:
	}
}

func (s *forgedSub) Update(targets []Target) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	want := make(map[ID]Target, len(targets))
	for _, t := range targets {
		want[t.ID] = t
	}
	for id, c := range s.children {
		if _, ok := want[id]; !ok {
			c.stop()
			delete(s.children, id)
		}
	}
	if _, err := exec.LookPath("forged"); err != nil {
		return
	}
	now := s.now()
	for id, t := range want {
		if c, ok := s.children[id]; ok && (!c.ended() || now.Sub(c.started) < s.respawnEvery-respawnJitter) {
			continue
		}
		s.children[id] = s.start(t, now)
	}
}

func (s *forgedSub) start(t Target, now time.Time) *forgedChild {
	ctx, cancel := context.WithCancel(s.ctx)
	c := &forgedChild{cancel: cancel, done: make(chan struct{}), started: now}
	cmd := exec.CommandContext(ctx, "forged", "watch", "-R", t.Repo, "--pr", strconv.Itoa(t.Number), "--event", forgedEvents)
	cmd.WaitDelay = 2 * time.Second
	pipe, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		cancel()
		close(c.done)
		return c
	}
	go func() {
		defer close(c.done)
		sc := bufio.NewScanner(pipe)
		for sc.Scan() {
			s.hint(t.ID)
		}
		// A broken stream is silent, like an absent forged: the poll carries on.
		// Cancelling first kills a child the scanner gave up on, so Wait returns.
		_ = sc.Err()
		cancel()
		_ = cmd.Wait()
	}()
	return c
}

func (s *forgedSub) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.closed = true
	for _, c := range s.children {
		c.cancel()
	}
	for id, c := range s.children {
		<-c.done
		delete(s.children, id)
	}
}
