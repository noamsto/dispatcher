package prmon_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/gh/ghtest"
	"github.com/noamsto/dispatcher/crew/internal/prmon"
)

const subEvents = "mergeable.changed,checks.completed,review.submitted,review_decision.changed,state.changed,head.changed"

var (
	subA = prmon.Target{ID: "o/r#1", Repo: "o/r", Number: 1}
	subB = prmon.Target{ID: "o/s#2", Repo: "o/s", Number: 2}
)

// fakeForged installs a forged that appends its argv to dir/argv, records its
// pid in dir/pid.<N>, prints body's output, then runs tail (exec'd sleep keeps
// the pid, so cancelling kills the whole child).
func fakeForged(t *testing.T, body, tail string) string {
	t.Helper()
	dir := t.TempDir()
	ghtest.Bins(t, map[string]string{"forged": `printf '%s\n' "$*" >> '` + dir + `/argv'
echo $$ > '` + dir + `/pid.'"$5"
` + body + "\n" + tail + "\n"})
	return dir
}

func sleepPath(t *testing.T) string {
	t.Helper()
	p, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep on PATH")
	}
	return p
}

func argvLines(t *testing.T, dir string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "argv"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimRight(string(b), "\n"), "\n")
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func childPid(t *testing.T, dir string, n int) int {
	t.Helper()
	path := filepath.Join(dir, "pid."+strconv.Itoa(n))
	var pid int
	waitFor(t, path, func() bool {
		b, err := os.ReadFile(path)
		if err != nil {
			return false
		}
		pid, err = strconv.Atoi(strings.TrimSpace(string(b)))
		return err == nil
	})
	return pid
}

func alive(pid int) bool {
	return syscall.Kill(pid, 0) == nil
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func TestSubscriberStartsAndStops(t *testing.T) {
	sleep := sleepPath(t)
	dir := fakeForged(t, "", "exec "+sleep+" 60")
	s := prmon.NewForged(context.Background(), time.Minute, time.Now)
	defer s.Close()

	s.Update([]prmon.Target{subA, subB})
	pa, pb := childPid(t, dir, 1), childPid(t, dir, 2)
	got := argvLines(t, dir)
	want := map[string]bool{
		"watch -R o/r --pr 1 --event " + subEvents: true,
		"watch -R o/s --pr 2 --event " + subEvents: true,
	}
	if len(got) != 2 || !want[got[0]] || !want[got[1]] || got[0] == got[1] {
		t.Fatalf("argv = %q", got)
	}

	s.Update([]prmon.Target{subA})
	if alive(pb) {
		t.Error("removed child still running after Update returned")
	}
	if !alive(pa) {
		t.Error("kept child stopped")
	}
	if n := len(argvLines(t, dir)); n != 2 {
		t.Errorf("kept child restarted: %d starts", n)
	}

	s.Close()
	if alive(pa) {
		t.Error("child still running after Close returned")
	}
	s.Close()
	s.Update([]prmon.Target{subA, subB})
	if n := len(argvLines(t, dir)); n != 2 {
		t.Errorf("Update after Close started children: %d starts", n)
	}
}

func TestSubscriberHint(t *testing.T) {
	sleep := sleepPath(t)
	fakeForged(t, `echo '{"type":"checks.completed"}'`, "exec "+sleep+" 60")
	s := prmon.NewForged(context.Background(), time.Minute, time.Now)
	defer s.Close()

	s.Update([]prmon.Target{subA})
	select {
	case <-s.Hints():
		if ids := s.TakeHints(); len(ids) != 1 || ids[0] != subA.ID {
			t.Errorf("hints = %q, want [%q]", ids, subA.ID)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no hint")
	}
}

func TestSubscriberRespawnThrottled(t *testing.T) {
	dir := fakeForged(t, "", "exit 0")
	c := &clock{t: time.Unix(1_000_000, 0)}
	s := prmon.NewForged(context.Background(), time.Minute, c.now)
	defer s.Close()

	s.Update([]prmon.Target{subA})
	waitFor(t, "first start", func() bool { return len(argvLines(t, dir)) == 1 })
	time.Sleep(100 * time.Millisecond)

	c.add(30 * time.Second)
	s.Update([]prmon.Target{subA})
	time.Sleep(100 * time.Millisecond)
	if n := len(argvLines(t, dir)); n != 1 {
		t.Fatalf("respawned before respawnEvery: %d starts", n)
	}

	// Within the 5s tick-jitter allowance of respawnEvery.
	c.add(26 * time.Second)
	waitFor(t, "respawn", func() bool {
		s.Update([]prmon.Target{subA})
		return len(argvLines(t, dir)) == 2
	})
	s.Update([]prmon.Target{subA})
	time.Sleep(100 * time.Millisecond)
	if n := len(argvLines(t, dir)); n != 2 {
		t.Errorf("respawned twice in one period: %d starts", n)
	}
}

func TestSubscriberNoForged(t *testing.T) {
	ghtest.Bins(t, map[string]string{})
	s := prmon.NewForged(context.Background(), time.Minute, time.Now)
	s.Update([]prmon.Target{subA, subB})
	select {
	case <-s.Hints():
		t.Errorf("hints %q without forged", s.TakeHints())
	case <-time.After(50 * time.Millisecond):
	}
	s.Update(nil)
	s.Close()
}

func TestSubscriberBurstDoesNotDropOtherPR(t *testing.T) {
	sleep := sleepPath(t)
	fakeForged(t, `if [ "$5" = 1 ]; then
i=0
while [ $i -lt 500 ]; do echo x; i=$((i+1)); done
else
echo x
fi`, "exec "+sleep+" 60")
	s := prmon.NewForged(context.Background(), time.Minute, time.Now)
	defer s.Close()

	s.Update([]prmon.Target{subA, subB})
	got := map[prmon.ID]bool{}
	deadline := time.After(5 * time.Second)
	for !got[subA.ID] || !got[subB.ID] {
		select {
		case <-s.Hints():
			for _, id := range s.TakeHints() {
				got[id] = true
			}
		case <-deadline:
			t.Fatalf("hints seen = %v, want both PRs", got)
		}
	}
}

func TestSubscriberKillsChildWhenScannerGivesUp(t *testing.T) {
	sleep := sleepPath(t)
	dir := fakeForged(t, `printf '%070000d\n' 0`, "exec "+sleep+" 60")
	c := &clock{t: time.Unix(1_000_000, 0)}
	s := prmon.NewForged(context.Background(), time.Minute, c.now)
	defer s.Close()

	s.Update([]prmon.Target{subA})
	pid := childPid(t, dir, 1)
	c.add(2 * time.Minute)
	waitFor(t, "respawn of the child that overran the scanner", func() bool {
		s.Update([]prmon.Target{subA})
		return len(argvLines(t, dir)) == 2
	})
	waitFor(t, "first child to die", func() bool { return !alive(pid) })
}
