package sup

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/supctl"
	"github.com/noamsto/dispatcher/crew/internal/unread"
)

const (
	// DefaultDeliverEvery is how often a lead's delivery loop scans: every
	// fourth tick of stall-watch's 15 s interval, as its D6 does.
	DefaultDeliverEvery = 60 * time.Second
	// DefaultUnread is how long a msg waits undelivered before the loop sends
	// the inbox line: stall-watch's --unread default.
	DefaultUnread = 600 * time.Second
)

// deliverLoop sends a lead the inbox line when a dispatcher or role msg has
// waited past Unread, once per newest such msg, until ctx ends.
func (s *server) deliverLoop(ctx context.Context) {
	branch := workerBranch(s.cfg.Worker)
	req := unread.Request{
		Dir: s.cfg.Crew.State, Log: s.cfg.Crew.Log, Crew: s.cfg.Crew.ID, Branch: branch,
		Me: "worker:" + branch, FromID: s.cfg.Worker, T0: s.cfg.deliverClock().UnixMilli(),
	}
	// The scan answers nothing when FromID is Me.
	if req.FromID == req.Me {
		s.row("error", map[string]any{"text": "deliver: worker id has no session; delivery off"})
		return
	}
	tick, stop := s.cfg.deliverTicker(s.cfg.DeliverEvery)
	defer stop()
	var sent int64
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick:
			sent = s.deliver(req, sent)
		}
	}
}

// deliver is one tick: it returns the newest msg ts the inbox line has been
// sent for. A worker inside `crew await` reads the msg itself.
func (s *server) deliver(req unread.Request, sent int64) int64 {
	s.mu.Lock()
	run, ready := s.run, s.state == stateRunning && !s.stopping
	s.mu.Unlock()
	if !ready || run == nil || run.AwaitOpen() {
		return sent
	}
	f := strings.Fields(s.cfg.scanUnread(req))
	if len(f) != 3 {
		return sent
	}
	oldest, err1 := strconv.ParseInt(f[0], 10, 64)
	newest, err2 := strconv.ParseInt(f[1], 10, 64)
	age := s.cfg.deliverClock().UnixMilli() - oldest
	if err1 != nil || err2 != nil || age < s.cfg.Unread.Milliseconds() || newest <= sent {
		return sent
	}
	// A quota or auth hold keeps this cursor. sendAs answering OK would mark
	// the line delivered; a refusal would journal an error row.
	if s.fault != nil && s.fault.quotaAuthHeld() {
		return sent
	}
	if rep := s.sendAs("bus", supctl.InboxLine, false, false); !rep.OK {
		s.row("error", map[string]any{"text": "deliver: " + rep.Error})
		return sent
	}
	s.row("deliver", map[string]any{"msg_ts": newest, "src": f[2], "age_s": age / 1000})
	return newest
}
