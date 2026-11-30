package supctl_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/proc"
	"github.com/noamsto/dispatcher/crew/internal/proc/proctest"
	"github.com/noamsto/dispatcher/crew/internal/supctl"
	"github.com/noamsto/dispatcher/crew/internal/supctl/supctltest"
)

func readStamp(t *testing.T, stamp string) supctl.SupJSON {
	t.Helper()
	sj, err := supctl.ReadSupJSON(filepath.Dir(stamp), os.Getuid())
	if err != nil {
		t.Fatal(err)
	}
	return sj
}

func TestLiveStamp(t *testing.T) {
	cases := []struct {
		name string
		// arrange returns the stamp and pane pid to check.
		arrange func(t *testing.T, stamp string, pane int, kill func()) (string, int)
		want    bool
	}{
		{"live", func(_ *testing.T, stamp string, pane int, _ func()) (string, int) { return stamp, pane }, true},
		{"copied stamp", func(_ *testing.T, stamp string, _ int, _ func()) (string, int) {
			return stamp, os.Getppid()
		}, false},
		{"stale", func(_ *testing.T, stamp string, pane int, kill func()) (string, int) {
			kill()
			return stamp, pane
		}, false},
		{"start token altered", func(t *testing.T, stamp string, pane int, _ func()) (string, int) {
			sj := readStamp(t, stamp)
			sj.Start += "x"
			supctltest.WriteSupJSON(t, stamp, sj)
			return stamp, pane
		}, false},
		{"relative stamp", func(t *testing.T, stamp string, pane int, _ func()) (string, int) {
			cwd, err := os.Getwd()
			if err != nil {
				t.Fatal(err)
			}
			rel, err := filepath.Rel(cwd, stamp)
			if err != nil {
				t.Fatal(err)
			}
			return rel, pane
		}, false},
		{"basename not sup.json", func(t *testing.T, stamp string, pane int, _ func()) (string, int) {
			other := filepath.Join(filepath.Dir(stamp), "other.json")
			supctltest.WriteSupJSON(t, other, readStamp(t, stamp))
			return other, pane
		}, false},
		{"mode 0644", func(t *testing.T, stamp string, pane int, _ func()) (string, int) {
			if err := os.Chmod(stamp, 0o644); err != nil {
				t.Fatal(err)
			}
			return stamp, pane
		}, false},
		{"symlink to a valid sup.json", func(t *testing.T, stamp string, pane int, _ func()) (string, int) {
			dir := filepath.Join(t.TempDir(), "link")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(dir, supctl.SupFile)
			if err := os.Symlink(stamp, link); err != nil {
				t.Fatal(err)
			}
			return link, pane
		}, false},
		{"pane pid 1", func(_ *testing.T, stamp string, _ int, _ func()) (string, int) { return stamp, 1 }, false},
		{"pane pid 0", func(_ *testing.T, stamp string, _ int, _ func()) (string, int) { return stamp, 0 }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stamp, pane, kill := supctltest.Fixture(t)
			stamp, pane = tc.arrange(t, stamp, pane, kill)
			sj, ok := supctl.LiveStamp(stamp, pane, proc.OS{})
			if ok != tc.want {
				t.Fatalf("LiveStamp(%q, %d) = %v, want %v", stamp, pane, ok, tc.want)
			}
			if ok && sj.PID <= 1 {
				t.Fatalf("live stamp returned pid %d", sj.PID)
			}
		})
	}
}

func TestLiveStampNeedsAStartToken(t *testing.T) {
	stamp, pane, _ := supctltest.Fixture(t)
	sj := readStamp(t, stamp)
	sj.Start = ""
	supctltest.WriteSupJSON(t, stamp, sj)
	table := &proctest.Table{Procs: map[int]proctest.Proc{sj.PID: {Parent: pane}}}
	if _, ok := supctl.LiveStamp(stamp, pane, table); ok {
		t.Fatal("an empty start token on both sides read live")
	}
	table.Procs[sj.PID] = proctest.Proc{Parent: pane, Start: "tok"}
	sj.Start = "tok"
	supctltest.WriteSupJSON(t, stamp, sj)
	if _, ok := supctl.LiveStamp(stamp, pane, table); !ok {
		t.Fatal("matching start token and parent read dead")
	}
}

func TestLiveWorker(t *testing.T) {
	t.Run("live", func(t *testing.T) {
		stamp, _, _ := supctltest.Fixture(t)
		if _, ok := supctl.LiveWorker(filepath.Dir(stamp), proc.OS{}); !ok {
			t.Fatal("live supervisor read dead")
		}
	})
	t.Run("stale", func(t *testing.T) {
		stamp, _, kill := supctltest.Fixture(t)
		kill()
		if _, ok := supctl.LiveWorker(filepath.Dir(stamp), proc.OS{}); ok {
			t.Fatal("reaped supervisor read live")
		}
	})
	t.Run("start token altered", func(t *testing.T) {
		stamp, _, _ := supctltest.Fixture(t)
		sj := readStamp(t, stamp)
		sj.Start += "x"
		supctltest.WriteSupJSON(t, stamp, sj)
		if _, ok := supctl.LiveWorker(filepath.Dir(stamp), proc.OS{}); ok {
			t.Fatal("reused pid read live")
		}
	})
}

func TestReadSupJSONRefusesAnotherUID(t *testing.T) {
	stamp, _, _ := supctltest.Fixture(t)
	if _, err := supctl.ReadSupJSON(filepath.Dir(stamp), os.Getuid()+1); err == nil {
		t.Fatal("sup.json owned by another uid was read")
	}
}

// serve answers on a socket in a fresh 0700 dir under /tmp (sun_path is capped
// at 108 bytes) and returns a sup dir whose sup.json points at it.
func serve(t *testing.T, answer func(c net.Conn, req supctl.Request)) string {
	t.Helper()
	run, err := os.MkdirTemp("/tmp", "supctl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(run) })
	sock := filepath.Join(run, "s")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	if err := os.Chmod(sock, 0o600); err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				line, err := bufio.NewReader(c).ReadBytes('\n')
				if err != nil {
					return
				}
				var req supctl.Request
				if json.Unmarshal(line, &req) != nil {
					return
				}
				answer(c, req)
			}()
		}
	}()
	stamp, _, _ := supctltest.Fixture(t)
	sj := readStamp(t, stamp)
	sj.Socket = sock
	supctltest.WriteSupJSON(t, stamp, sj)
	return filepath.Dir(stamp)
}

func TestStatus(t *testing.T) {
	dir := serve(t, func(c net.Conn, req supctl.Request) {
		rep := supctl.Reply{V: supctl.ProtocolV, OK: req.Verb == "status", State: "running", Turn: "idle"}
		b, _ := json.Marshal(rep)
		_, _ = c.Write(append(b, '\n'))
	})
	rep, err := supctl.Status(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if !supctl.Idle(rep) {
		t.Fatalf("status reply %+v not idle", rep)
	}
}

func TestStatusTimesOut(t *testing.T) {
	old := *supctl.StatusTimeout
	*supctl.StatusTimeout = 50 * time.Millisecond
	t.Cleanup(func() { *supctl.StatusTimeout = old })
	dir := serve(t, func(c net.Conn, _ supctl.Request) {
		_, _ = bufio.NewReader(c).ReadBytes('\n')
	})
	_, err := supctl.Status(context.Background(), dir)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Status against a wedged supervisor = %v, want deadline exceeded", err)
	}
}

func TestStatusNoSupervisor(t *testing.T) {
	if _, err := supctl.Status(context.Background(), t.TempDir()); err == nil {
		t.Fatal("status succeeded with no sup.json")
	}
}

func TestIdle(t *testing.T) {
	idle := supctl.Reply{OK: true, State: "running", Turn: "idle"}
	cases := []struct {
		name string
		edit func(*supctl.Reply)
		want bool
	}{
		{"idle", func(*supctl.Reply) {}, true},
		{"refused", func(r *supctl.Reply) { r.OK = false }, false},
		{"not running", func(r *supctl.Reply) { r.State = "paused" }, false},
		{"turn active", func(r *supctl.Reply) { r.Turn = "active" }, false},
		{"pending", func(r *supctl.Reply) { r.Pending = []supctl.Pending{{Req: "r1"}} }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := idle
			tc.edit(&r)
			if got := supctl.Idle(r); got != tc.want {
				t.Fatalf("Idle(%+v) = %v, want %v", r, got, tc.want)
			}
		})
	}
}
