//go:build linux

package sup

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// TestReaperReapsAdoptedOrphans runs the reaper in a re-exec of the test
// binary, since becoming a subreaper would change this test process.
func TestReaperReapsAdoptedOrphans(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperReaper$", "-test.count=1")
	cmd.Env = append(os.Environ(), "CREW_SUP_REAPER_HELPER=1")
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "reaper helper ok") {
		t.Fatalf("helper: %v\n%s", err, out)
	}
}

func TestHelperReaper(t *testing.T) {
	if os.Getenv("CREW_SUP_REAPER_HELPER") != "1" {
		t.Skip("re-exec helper for TestReaperReapsAdoptedOrphans")
	}
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	kept := exec.Command("sleep", "0.3")
	if err := kept.Start(); err != nil {
		t.Fatal(err)
	}
	// sh exits at once, orphaning its background sleep onto this process.
	if err := exec.Command("sh", "-c", "sleep 0.5 & exit 0").Run(); err != nil {
		t.Fatal(err)
	}
	if n := len(childPids()); n != 2 {
		t.Fatalf("children after orphaning = %d, want the kept child and the adopted orphan", n)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	startReaper(ctx, func(pid int) bool { return pid == kept.Process.Pid })

	if err := kept.Wait(); err != nil {
		t.Fatalf("skipped child's status was stolen: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		pids := childPids()
		if len(pids) == 0 {
			break
		}
		if time.Now().After(deadline) {
			for _, pid := range pids {
				t.Logf("child %d state %q", pid, procState(pid))
			}
			t.Fatal("adopted orphan not reaped")
		}
		time.Sleep(10 * time.Millisecond)
	}
	fmt.Println("reaper helper ok")
}

// procState is the state letter in /proc/<pid>/stat, "Z" for a zombie.
func procState(pid int) string {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "gone"
	}
	_, rest, _ := strings.Cut(string(b[strings.LastIndexByte(string(b), ')')+1:]), " ")
	state, _, _ := strings.Cut(rest, " ")
	return state
}
