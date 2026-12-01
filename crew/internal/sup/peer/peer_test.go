package peer

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/noamsto/dispatcher/crew/internal/proc/proctest"
)

const (
	tmux     = 100
	self     = 500 // crew sup
	child    = 510 // engine child, own process group
	peerPID  = 4242
	childGrp = 510
)

type fakePin struct{ alive, closed bool }

func (p *fakePin) Alive() bool  { return p.alive }
func (p *fakePin) Close() error { p.closed = true; return nil }

type fakeSource struct {
	pid, uid    int
	pin         Pin
	pinOptional bool // like darwin, which has no pidfd
	credErr     error
	pgid        int
	tty         bool
	ttyErr      error
}

func (s fakeSource) Creds(*net.UnixConn) (int, int, Pin, error) {
	return s.pid, s.uid, s.pin, s.credErr
}
func (s fakeSource) RequiresPin() bool            { return !s.pinOptional }
func (s fakeSource) PGID(int) (int, error)        { return s.pgid, nil }
func (s fakeSource) HasTTY(int) (bool, error)     { return s.tty, s.ttyErr }
func live() (*fakePin, fakeSource)                { p := &fakePin{alive: true}; return p, src(p) }
func src(p Pin) fakeSource                        { return fakeSource{pid: peerPID, uid: os.Getuid(), pin: p, pgid: peerPID} }
func comm(t *proctest.Table, pid int, c string)   { p := t.Procs[pid]; p.Comm = c; t.Procs[pid] = p }
func args(t *proctest.Table, pid int, a string)   { p := t.Procs[pid]; p.Args = a; t.Procs[pid] = p }
func noStart(t *proctest.Table, pid int)          { p := t.Procs[pid]; p.Start = ""; t.Procs[pid] = p }
func wantErr(t *testing.T, p Placement, s string) { t.Helper(); wantErrIn(t, p.Err, s) }

func wantErrIn(t *testing.T, err error, s string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), s) {
		t.Fatalf("Err = %v, want one naming %q", err, s)
	}
}

// table is the supervisor under the tmux server, its child, and the given
// extra parent links; every pid, 1 included, has a start token.
func table(parents map[int]int) *proctest.Table {
	links := map[int]int{tmux: 1, self: tmux, child: self}
	for pid, p := range parents {
		links[pid] = p
	}
	t := proctest.New(map[int]bool{1: true}, links)
	for pid, p := range t.Procs {
		p.Start = "s" + strconv.Itoa(pid)
		t.Procs[pid] = p
	}
	return t
}

func TestPlaceLegitChains(t *testing.T) {
	for name, parents := range map[string]map[int]int{
		"dispatcher pane under tmux server": {peerPID: 600, 600: tmux},
		"stall-watch reparented to init":    {peerPID: 1},
	} {
		t.Run(name, func(t *testing.T) {
			tab := table(parents)
			comm(tab, peerPID, "crew")
			args(tab, peerPID, "crew sup respond")
			pin, s := live()
			s.tty = true
			got := Place(tab, s, nil, self, childGrp, true)
			if got.Err != nil || got.Descendant {
				t.Fatalf("Place = %+v, want placed non-descendant", got)
			}
			if got.PID != peerPID || got.UID != os.Getuid() || got.Start != "s4242" || got.Comm != "crew" ||
				got.Args != "crew sup respond" || !got.TTY {
				t.Fatalf("identity = %+v", got)
			}
			if !pin.closed {
				t.Fatal("pin left open")
			}
		})
	}
}

func TestPlaceOtherUID(t *testing.T) {
	_, s := live()
	s.uid = os.Getuid() + 1
	got := Place(table(map[int]int{peerPID: 1}), s, nil, self, childGrp, false)
	if !errors.Is(got.Err, ErrUID) {
		t.Fatalf("Err = %v, want ErrUID", got.Err)
	}
}

func TestPlaceCredsError(t *testing.T) {
	s := fakeSource{credErr: errors.New("boom")}
	got := Place(table(nil), s, nil, self, childGrp, false)
	wantErr(t, got, "credentials")
	if !errors.Is(got.Err, ErrUID) {
		t.Fatalf("Err = %v, want ErrUID: an unread uid is refused for every verb", got.Err)
	}
}

func TestPlaceDescendantViaChain(t *testing.T) {
	_, s := live()
	got := Place(table(map[int]int{peerPID: 700, 700: child}), s, nil, self, childGrp, true)
	if got.Err != nil || !got.Descendant {
		t.Fatalf("Place = %+v, want descendant", got)
	}
}

func TestPlaceSelfNotDescendant(t *testing.T) {
	for name, tc := range map[string]struct {
		pid  int
		want bool
	}{
		"supervisor itself": {self, false},
		"direct child":      {peerPID, true},
	} {
		t.Run(name, func(t *testing.T) {
			_, s := live()
			s.pid, s.pgid = tc.pid, tc.pid
			got := Place(table(map[int]int{peerPID: self}), s, nil, self, childGrp, true)
			if got.Err != nil || got.Descendant != tc.want {
				t.Fatalf("Place = %+v, want descendant %v", got, tc.want)
			}
		})
	}
}

// A double-forked descendant reparented to init is caught by its process group.
func TestPlaceDescendantViaPGID(t *testing.T) {
	_, s := live()
	s.pgid = childGrp
	got := Place(table(map[int]int{peerPID: 1}), s, nil, self, childGrp, true)
	if got.Err != nil || !got.Descendant {
		t.Fatalf("Place = %+v, want descendant", got)
	}
}

func TestPlaceNoChildGroupSkipsPGID(t *testing.T) {
	_, s := live()
	s.pgid = 0
	got := Place(table(map[int]int{peerPID: 1}), s, nil, self, 0, true)
	if got.Err != nil || got.Descendant {
		t.Fatalf("Place = %+v, want placed non-descendant", got)
	}
}

func TestPlaceWalkFailure(t *testing.T) {
	for name, mut := range map[string]func(*proctest.Table){
		"parent start unreadable": func(tab *proctest.Table) { noStart(tab, 600) },
		"parent gone":             func(tab *proctest.Table) { delete(tab.Procs, 600) },
	} {
		t.Run(name, func(t *testing.T) {
			tab := table(map[int]int{peerPID: 600, 600: tmux})
			mut(tab)
			_, s := live()
			for _, decision := range []bool{true, false} {
				wantErr(t, Place(tab, s, nil, self, childGrp, decision), "proc chain")
			}
		})
	}
}

func TestPlacePeerStartUnreadable(t *testing.T) {
	tab := table(map[int]int{peerPID: 1})
	noStart(tab, peerPID)
	_, s := live()
	wantErr(t, Place(tab, s, nil, self, childGrp, false), "start unreadable")
}

// recycled answers the peer's start token differently after the first read,
// as a pid reused during the walk would.
type recycled struct {
	*proctest.Table
	reads int
}

func (r *recycled) Start(pid int) (string, bool) {
	if pid != peerPID {
		return r.Table.Start(pid)
	}
	r.reads++
	if r.reads == 1 {
		return "before", true
	}
	return "after", true
}

func TestPlaceStartChanged(t *testing.T) {
	tab := &recycled{Table: table(map[int]int{peerPID: 1})}
	_, s := live()
	got := Place(tab, s, nil, self, childGrp, false)
	wantErr(t, got, "start changed")
	if got.Start != "before" {
		t.Fatalf("Start = %q, want the token read before the walk", got.Start)
	}
}

func TestPlacePin(t *testing.T) {
	tab := table(map[int]int{peerPID: 1})
	dead := &fakePin{}
	wantErr(t, Place(tab, src(dead), nil, self, childGrp, true), "peer exited")
	if !dead.closed {
		t.Fatal("pin left open")
	}
	wantErr(t, Place(tab, src(nil), nil, self, childGrp, true), "no pidfd")
	for name, p := range map[string]Pin{"dead": &fakePin{}, "nil": nil} {
		if got := Place(tab, src(p), nil, self, childGrp, false); got.Err != nil {
			t.Fatalf("%s pin on a non-decision verb: Err = %v, want nil", name, got.Err)
		}
	}
}

func TestPlaceNoPinWhereNoneRequired(t *testing.T) {
	s := src(nil)
	s.pinOptional = true
	if got := Place(table(map[int]int{peerPID: 1}), s, nil, self, childGrp, true); got.Err != nil {
		t.Fatalf("decision verb without a pin on a source that has none: Err = %v, want placed", got.Err)
	}
	s.pin = &fakePin{}
	wantErr(t, Place(table(map[int]int{peerPID: 1}), s, nil, self, childGrp, true), "peer exited")
}

func TestPlaceTTYErrorReadsNone(t *testing.T) {
	_, s := live()
	s.tty, s.ttyErr = true, errors.New("no stat")
	got := Place(table(map[int]int{peerPID: 1}), s, nil, self, childGrp, true)
	if got.Err != nil || got.TTY {
		t.Fatalf("Place = %+v, want placed with TTY false", got)
	}
}

func TestTTYNr(t *testing.T) {
	for name, tc := range map[string]struct {
		stat string
		want int
	}{
		"plain":           {"1234 (bash) S 1 1234 1234 34817 1234 4194560 ...\n", 34817},
		"none":            {"1234 (sleep) S 1 1234 1234 0 -1 4194560\n", 0},
		"comm with ) and": {"77 (a) b (c d) R 1 77 77 1025 77 0\n", 1025},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := ttyNr([]byte(tc.stat))
			if err != nil || got != tc.want {
				t.Fatalf("ttyNr = %d, %v, want %d", got, err, tc.want)
			}
		})
	}
	for name, stat := range map[string]string{
		"no paren":   "1234 bash S 1 2 3 4",
		"short":      "1234 (bash) S 1 2 3",
		"not number": "1234 (bash) S 1 2 3 x",
	} {
		if _, err := ttyNr([]byte(stat)); err == nil {
			t.Errorf("%s: ttyNr accepted %q", name, stat)
		}
	}
}

// TestOSCredsSelf reads this process's own credentials over a real socket.
func TestOSCredsSelf(t *testing.T) {
	// sun_path is capped at 100 bytes; t.TempDir under a long test name or sandbox TMPDIR overflows it.
	dir, err := os.MkdirTemp("/tmp", "peer")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "s")
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	dial, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dial.Close() }()
	c, err := l.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()

	pid, uid, pin, err := OS{}.Creds(c)
	if err != nil {
		t.Fatalf("Creds: %v", err)
	}
	if pin != nil {
		defer func() { _ = pin.Close() }()
	}
	if pid != os.Getpid() || uid != os.Getuid() {
		t.Fatalf("Creds = pid %d uid %d, want %d %d", pid, uid, os.Getpid(), os.Getuid())
	}
	if runtime.GOOS == "linux" && (pin == nil || !pin.Alive()) {
		t.Fatalf("pin = %v, want a live pidfd", pin)
	}
	if _, err := (OS{}).HasTTY(pid); err != nil {
		t.Fatalf("HasTTY: %v", err)
	}
}
