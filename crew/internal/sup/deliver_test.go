package sup

import (
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/supctl"
	"github.com/noamsto/dispatcher/crew/internal/unread"
)

const deliverT0 = 1_700_000_000_000 // ms

// deliverFx is a supervisor whose delivery loop runs on a test ticker, clock
// and unread scan.
type deliverFx struct {
	h    *supHarness
	tick chan time.Time

	mu      sync.Mutex
	scan    string
	scans   []unread.Request
	now     time.Time
	every   time.Duration
	tickers int
}

func newDeliverFx(t *testing.T, mod func(*Config)) *deliverFx {
	t.Helper()
	x := &deliverFx{tick: make(chan time.Time), now: time.UnixMilli(deliverT0)}
	x.h = newHarness(t, func(c *Config) {
		c.Engine = "claude"
		c.Crew.Log, c.Crew.State = "/nonexistent/events.jsonl", "/nonexistent/state"
		c.scanUnread = func(r unread.Request) string {
			x.mu.Lock()
			defer x.mu.Unlock()
			x.scans = append(x.scans, r)
			return x.scan
		}
		c.deliverClock = func() time.Time {
			x.mu.Lock()
			defer x.mu.Unlock()
			return x.now
		}
		c.deliverTicker = func(d time.Duration) (<-chan time.Time, func()) {
			x.mu.Lock()
			defer x.mu.Unlock()
			x.every, x.tickers = d, x.tickers+1
			return x.tick, func() {}
		}
		if mod != nil {
			mod(c)
		}
	})
	return x
}

func startDeliver(t *testing.T, mod func(*Config)) *deliverFx {
	t.Helper()
	x := newDeliverFx(t, mod)
	x.h.start(t)
	return x
}

// fire runs a tick; the second send returns only once the first tick is done.
func (x *deliverFx) fire() {
	x.tick <- time.Time{}
	x.tick <- time.Time{}
}

// unread sets the scan to "<oldest> <newest> dispatcher", in ms after T0.
func (x *deliverFx) unread(oldest, newest int64) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.scan = strconv.FormatInt(deliverT0+oldest, 10) + " " + strconv.FormatInt(deliverT0+newest, 10) + " dispatcher"
}

func (x *deliverFx) setScan(s string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.scan = s
}

func (x *deliverFx) at(after time.Duration) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.now = time.UnixMilli(deliverT0).Add(after)
}

func (x *deliverFx) scanned() []unread.Request {
	x.mu.Lock()
	defer x.mu.Unlock()
	return slices.Clone(x.scans)
}

func (f *fakeEngine) sentTexts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.sent)
}

func (x *deliverFx) wantSends(t *testing.T, engine, n int) {
	t.Helper()
	got := x.h.fake(engine).sentTexts()
	if len(got) != n {
		t.Fatalf("engine %d sent %q, want %d inbox lines", engine, got, n)
	}
	for _, s := range got {
		if s != supctl.InboxLine {
			t.Fatalf("sent %q, want only %q", got, supctl.InboxLine)
		}
	}
}

func TestDeliverOverdueOncePerNewest(t *testing.T) {
	x := startDeliver(t, nil)
	x.unread(0, 5_000)
	x.at(DefaultUnread)
	x.fire()
	x.wantSends(t, 0, 1)
	x.fire()
	x.wantSends(t, 0, 1)
	x.unread(0, 9_000)
	x.fire()
	x.wantSends(t, 0, 2)

	rows := x.h.rows(t, "deliver")
	if len(rows) != 2 || rows[0]["msg_ts"] != float64(deliverT0+5_000) || rows[0]["src"] != "dispatcher" ||
		rows[0]["age_s"] != float64(600) || rows[1]["msg_ts"] != float64(deliverT0+9_000) {
		t.Fatalf("deliver rows %v", rows)
	}
	sends := x.h.rows(t, "send")
	if len(sends) != 2 || sends[0]["origin"] != "bus" {
		t.Fatalf("send rows %v", sends)
	}
	want := unread.Request{
		Dir: "/nonexistent/state", Log: "/nonexistent/events.jsonl", Crew: "c1", Branch: "feat/x",
		Me: "worker:feat/x", FromID: "worker:feat/x#s1", T0: deliverT0,
	}
	if got := x.scanned(); len(got) == 0 || got[0] != want {
		t.Fatalf("scan request %+v, want %+v", got, want)
	}
	x.mu.Lock()
	every := x.every
	x.mu.Unlock()
	if every != DefaultDeliverEvery {
		t.Fatalf("ticker every %s", every)
	}
}

func TestDeliverNotOverdue(t *testing.T) {
	x := startDeliver(t, nil)
	x.unread(0, 5_000)
	x.at(DefaultUnread - time.Millisecond)
	x.fire()
	x.wantSends(t, 0, 0)
	if len(x.scanned()) == 0 {
		t.Fatal("no scan")
	}
}

func TestDeliverUnreadSeam(t *testing.T) {
	x := startDeliver(t, func(c *Config) { c.Unread, c.DeliverEvery = time.Minute, time.Second })
	x.unread(0, 5_000)
	x.at(time.Minute)
	x.fire()
	x.wantSends(t, 0, 1)
	x.mu.Lock()
	every := x.every
	x.mu.Unlock()
	if every != time.Second {
		t.Fatalf("ticker every %s", every)
	}
}

func TestDeliverEmptyOrMalformedScan(t *testing.T) {
	x := startDeliver(t, nil)
	x.at(time.Hour)
	for _, s := range []string{"", "1700000000000 dispatcher", "x 1700000000000 dispatcher", "1700000000000 y role"} {
		x.setScan(s)
		x.fire()
	}
	x.wantSends(t, 0, 0)
	if rows := x.h.rows(t, "deliver"); len(rows) != 0 {
		t.Fatalf("deliver rows %v", rows)
	}
}

func TestDeliverSkipsWhileAwaitOpen(t *testing.T) {
	x := startDeliver(t, nil)
	x.unread(0, 5_000)
	x.at(time.Hour)
	x.h.fake(0).emit(toolStart("Bash", "a", "crew await w --timeout 300"))
	eventually(t, "awaiting", func() bool { return x.h.call(t, Request{Verb: "status"}).Awaiting })
	x.fire()
	x.wantSends(t, 0, 0)
	if n := len(x.scanned()); n != 0 {
		t.Fatalf("scanned %d times while awaiting", n)
	}
	x.h.fake(0).emit(toolResult("a"))
	eventually(t, "not awaiting", func() bool { return !x.h.call(t, Request{Verb: "status"}).Awaiting })
	x.fire()
	x.wantSends(t, 0, 1)
}

func TestDeliverSkipsWhilePaused(t *testing.T) {
	x := startDeliver(t, nil)
	x.unread(0, 5_000)
	x.at(time.Hour)
	x.h.ok(t, Request{Verb: "pause"})
	x.fire()
	x.wantSends(t, 0, 0)
	if rows := x.h.rows(t, "deliver"); len(rows) != 0 {
		t.Fatalf("deliver rows while paused %v", rows)
	}
	x.h.ok(t, Request{Verb: "resume"})
	x.fire()
	x.wantSends(t, 1, 1)
}

func TestDeliverRoleNotStarted(t *testing.T) {
	x := startDeliver(t, func(c *Config) { c.Worker = "role:feat/x:critic" })
	x.unread(0, 5_000)
	x.at(time.Hour)
	select {
	case x.tick <- time.Time{}:
		t.Fatal("a role supervisor runs the delivery loop")
	case <-time.After(50 * time.Millisecond):
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.tickers != 0 || len(x.scans) != 0 {
		t.Fatalf("tickers %d scans %d", x.tickers, len(x.scans))
	}
}

// A lead id with no session is its own scan's Me, which the scan reports
// nothing for, so the loop says so instead of running silently off.
func TestDeliverNoSessionJournalsOff(t *testing.T) {
	x := startDeliver(t, func(c *Config) { c.Worker = "worker:feat/x" })
	x.unread(0, 5_000)
	x.at(time.Hour)
	eventually(t, "error row", func() bool { return len(x.h.rows(t, "error")) == 1 })
	if got := x.h.rows(t, "error")[0]["text"]; got != "deliver: worker id has no session; delivery off" {
		t.Fatalf("error text %q", got)
	}
	select {
	case x.tick <- time.Time{}:
		t.Fatal("the delivery loop still runs")
	case <-time.After(50 * time.Millisecond):
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.tickers != 0 || len(x.scans) != 0 {
		t.Fatalf("tickers %d scans %d", x.tickers, len(x.scans))
	}
}
