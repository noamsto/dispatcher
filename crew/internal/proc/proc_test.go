package proc

import (
	"context"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// walkTable scripts the two reads an ancestor walk makes.
type walkTable struct {
	Table
	parent func(int) (int, bool)
	comm   func(int) (string, bool)
}

func (w walkTable) Parent(pid int) (int, bool)  { return w.parent(pid) }
func (w walkTable) Comm(pid int) (string, bool) { return w.comm(pid) }

// OwnerPID is `_owner_pid`: the caller's parent is the shell crew.sh ran under,
// so the walk climbs past the shells to the first ancestor that is not one, and
// falls back to the direct parent when the walk cannot continue.
func TestOwnerPID(t *testing.T) {
	const ppid = 4241
	cases := []struct {
		name   string
		parent map[int]int
		comm   map[int]string
		want   int
	}{
		{
			name:   "the parent is already the owner",
			parent: map[int]int{},
			comm:   map[int]string{ppid: "claude"},
			want:   ppid,
		},
		{
			name:   "shells are climbed past",
			parent: map[int]int{ppid: 4240, 4240: 4239},
			comm:   map[int]string{ppid: "bash", 4240: "zsh", 4239: "claude"},
			want:   4239,
		},
		{
			name:   "ps' path and login-shell dash are stripped",
			parent: map[int]int{ppid: 4240, 4240: 4239},
			comm:   map[int]string{ppid: "/usr/local/bin/dash", 4240: "-ksh", 4239: "claude"},
			want:   4239,
		},
		{
			// The arm's `[ -n "$c" ] || break`: a pid ps cannot name ends the walk.
			name:   "an unanswerable ps falls back",
			parent: map[int]int{ppid: 4240},
			comm:   map[int]string{ppid: "sh"},
			want:   ppid,
		},
		{
			name:   "init ends the walk",
			parent: map[int]int{ppid: 1},
			comm:   map[int]string{ppid: "fish"},
			want:   ppid,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := walkTable{parent: func(pid int) (int, bool) { n, ok := tc.parent[pid]; return n, ok },
				comm: func(pid int) (string, bool) { c, ok := tc.comm[pid]; return c, ok }}
			if got := OwnerPID(p, ppid); got != tc.want {
				t.Errorf("OwnerPID(%d) = %d, want %d", ppid, got, tc.want)
			}
		})
	}
}

// The arm bounds the walk (`while [ "$depth" -lt 32 ]`), so a parent chain that
// never resolves — a ps that keeps answering with the same pid — cannot spin it.
// The bound is reported from inside the probe: a lost bound has to fail at once,
// not after the walk spins to the test binary's timeout.
func TestOwnerPIDWalkIsBounded(t *testing.T) {
	calls := 0
	probe := func() {
		calls++
		if calls > 64 {
			t.Fatalf("the walk made %d probes, want at most 64", calls)
		}
	}
	p := walkTable{
		comm:   func(int) (string, bool) { probe(); return "bash", true },
		parent: func(pid int) (int, bool) { probe(); return pid, true },
	}
	if got := OwnerPID(p, 4241); got != 4241 {
		t.Errorf("OwnerPID = %d, want the fallback parent", got)
	}
}

func TestFirstNonShell(t *testing.T) {
	const start = 4241
	cases := []struct {
		name     string
		parent   map[int]int
		comm     map[int]string
		wantPID  int
		wantName string
		wantOK   bool
	}{
		{
			name:     "shells are climbed past to the owner",
			parent:   map[int]int{start: 4240, 4240: 4239},
			comm:     map[int]string{start: "bash", 4240: "fish", 4239: "claude"},
			wantPID:  4239,
			wantName: "claude",
			wantOK:   true,
		},
		{
			name:     "path-qualified comms are normalised",
			parent:   map[int]int{start: 4240},
			comm:     map[int]string{start: "-/bin/bash", 4240: "/nix/store/x/bin/.claude-wrapped"},
			wantPID:  4240,
			wantName: ".claude-wrapped",
			wantOK:   true,
		},
		{
			name:   "only shells up to init finds no owner",
			parent: map[int]int{start: 4240, 4240: 1},
			comm:   map[int]string{start: "bash", 4240: "fish"},
		},
		{
			name:   "an unknown comm finds no owner",
			parent: map[int]int{},
			comm:   map[int]string{},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := walkTable{parent: func(pid int) (int, bool) { n, ok := tc.parent[pid]; return n, ok },
				comm: func(pid int) (string, bool) { c, ok := tc.comm[pid]; return c, ok }}
			pid, name, ok := FirstNonShell(p, start)
			if pid != tc.wantPID || name != tc.wantName || ok != tc.wantOK {
				t.Errorf("FirstNonShell(%d) = (%d, %q, %v), want (%d, %q, %v)", start, pid, name, ok, tc.wantPID, tc.wantName, tc.wantOK)
			}
		})
	}
}

// shellName is the arm's `${c##*/}` then `${c#-}`, in that order: the path goes
// first, so a login shell spelled with its path still reads as one.
func TestShellName(t *testing.T) {
	cases := map[string]string{
		"bash":                "bash",
		"/usr/local/bin/dash": "dash",
		"-zsh":                "zsh",
		"-/bin/bash":          "bash",
		"":                    "",
	}
	for in, want := range cases {
		if got := shellName(in); got != want {
			t.Errorf("shellName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestIsShell(t *testing.T) {
	for in, want := range map[string]bool{"fish": true, "-zsh": true, "/bin/bash": true, "claude": false, "": false} {
		if got := IsShell(in); got != want {
			t.Errorf("IsShell(%q) = %v, want %v", in, got, want)
		}
	}
}

// OS.Comm execs `ps`, so this needs a ps binary on PATH: the Nix check phase
// provides one through nativeCheckInputs.
func TestCommNamesOwnProcess(t *testing.T) {
	name, ok := OS{}.Comm(os.Getpid())
	if !ok || name == "" {
		t.Errorf("Comm(own pid) = %q, %v; want a name and true", name, ok)
	}
}

func TestParseCwds(t *testing.T) {
	got := parseCwds("12\t/a/b\n\nx\t/c\n\t34\t/d\t\n")
	want := []Cwd{{12, "/a/b"}, {34, "/d"}}
	if !slices.Equal(got, want) {
		t.Errorf("parseCwds = %v, want %v", got, want)
	}
}

func TestRepresentable(t *testing.T) {
	for dir, want := range map[string]bool{
		"/wt/feat-x":              true,
		"":                        false,
		"/wt/evil\n1\t/wt/feat-x": false,
		"/wt/a\tb":                false,
	} {
		if got := representable(dir); got != want {
			t.Errorf("representable(%q) = %v, want %v", dir, got, want)
		}
	}
}

func TestParseEtime(t *testing.T) {
	for in, want := range map[string]int64{
		"05":         5,
		"01:05":      65,
		"02:01:05":   7265,
		"3-02:01:05": 3*86400 + 7265,
		"-01:05":     65,
		"1-00:00:00": 86400,
	} {
		if got, ok := parseEtime(in); !ok || got != want {
			t.Errorf("parseEtime(%q) = %d, %v; want %d", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "1:2:3:4", "5-", "1-2-3", "ab", "1:", "12:3x"} {
		if got, ok := parseEtime(in); ok {
			t.Errorf("parseEtime(%q) = %d, true; want false", in, got)
		}
	}
}

func TestParseStatStart(t *testing.T) {
	line := "123 (a) b) (c) S 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 987654 23 24"
	if got, ok := parseStatStart(line); !ok || got != "987654" {
		t.Errorf("parseStatStart = %q, %v; want 987654", got, ok)
	}
	for _, bad := range []string{"", "1 (a) S 1 2", "1 (a) S 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 x 23"} {
		if got, ok := parseStatStart(bad); ok {
			t.Errorf("parseStatStart(%q) = %q, want unreadable", bad, got)
		}
	}
}

func TestOSStart(t *testing.T) {
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("no /proc")
	}
	first, ok := OS{}.Start(os.Getpid())
	if !ok || !strings.HasPrefix(first, "linux:") {
		t.Fatalf("Start(self) = %q, %v; want a linux: token", first, ok)
	}
	if again, _ := (OS{}).Start(os.Getpid()); again != first {
		t.Errorf("Start(self) unstable: %q then %q", first, again)
	}
}

func TestOSStartDeadPid(t *testing.T) {
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if tok, ok := (OS{}).Start(cmd.Process.Pid); ok {
		t.Errorf("Start(reaped pid) = %q, want unreadable", tok)
	}
}

func TestParseTgid(t *testing.T) {
	if n, ok := parseTgid("Name:\tx\nTgid:\t42\nPid:\t43\n"); !ok || n != 42 {
		t.Errorf("parseTgid = %d, %v; want 42, true", n, ok)
	}
	for _, s := range []string{"", "Name:\tx\n", "Tgid:\tabc\n"} {
		if _, ok := parseTgid(s); ok {
			t.Errorf("parseTgid(%q) ok; want false", s)
		}
	}
}

// A non-leader thread id answers kill(tid, 0) but is not a process: a recorded
// pid the kernel reused as one must not read live.
func TestOSAliveThreadID(t *testing.T) {
	if _, err := os.Stat("/proc/self/status"); err != nil {
		t.Skip("no procfs")
	}
	tasks, err := os.ReadDir("/proc/self/task")
	if err != nil {
		t.Fatal(err)
	}
	thread := 0
	for _, e := range tasks {
		if n, err := strconv.Atoi(e.Name()); err == nil && n != os.Getpid() {
			thread = n
			break
		}
	}
	if thread == 0 {
		t.Fatal("the Go runtime has only the leader thread")
	}
	if (OS{}).Alive(thread) {
		t.Errorf("Alive(non-leader thread %d) = true; want false", thread)
	}
	if !(OS{}).Alive(os.Getpid()) {
		t.Error("Alive(own pid) = false; want true")
	}
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if (OS{}).Alive(cmd.Process.Pid) {
		t.Error("Alive(reaped pid) = true; want false")
	}
}

const lsofReal = "p105\x00\nfcwd\x00n/\x00\np470\x00\nfcwd\x00n/Users/dev/work/app\x00\n"

func TestCwdsFallsBackToLsof(t *testing.T) {
	t.Setenv("CREW_REAP_PROC_CMD", "")
	oldRoot, oldLsof := procRoot, lsofCwds
	t.Cleanup(func() { procRoot, lsofCwds = oldRoot, oldLsof })
	procRoot = t.TempDir() + "/missing"
	lsofCwds = func(context.Context) ([]byte, error) { return []byte(lsofReal), nil }
	got := OS{}.Cwds(context.Background())
	want := []Cwd{{105, "/"}, {470, "/Users/dev/work/app"}}
	if !slices.Equal(got, want) {
		t.Errorf("Cwds = %v, want %v", got, want)
	}
}

func TestCwdsKeepsTheCompleteRecordsOfATimedOutLsof(t *testing.T) {
	t.Setenv("CREW_REAP_PROC_CMD", "")
	oldRoot, oldLsof := procRoot, lsofCwds
	t.Cleanup(func() { procRoot, lsofCwds = oldRoot, oldLsof })
	procRoot = t.TempDir() + "/missing"
	lsofCwds = func(context.Context) ([]byte, error) {
		return []byte("p5\x00\nfcwd\x00n/work/a\x00\np6\x00\nfcwd\x00n/work/ab/x"), context.DeadlineExceeded
	}
	want := []Cwd{{5, "/work/a"}}
	if got := (OS{}).Cwds(context.Background()); !slices.Equal(got, want) {
		t.Errorf("Cwds = %v, want %v", got, want)
	}
}

func TestParseLsofCwds(t *testing.T) {
	for name, tc := range map[string]struct {
		in   string
		want []Cwd
	}{
		"real": {lsofReal, []Cwd{{105, "/"}, {470, "/Users/dev/work/app"}}},
		"forged pid in dirname": {
			"p7\x00\nfcwd\x00n/tmp/x\np1\x00\n",
			nil,
		},
		"forged pid in dirname, process kept by later field": {
			"p7\x00\nfcwd\x00n/tmp/x\np1\nfcwd\nn/y\x00\n",
			nil,
		},
		"tab dir skipped": {"p5\x00\nfcwd\x00n/a\tb\x00\np6\x00\nfcwd\x00n/ok\x00\n", []Cwd{{6, "/ok"}}},
		"no n field":      {"p5\x00\np6\x00\nfcwd\x00n/ok\x00\n", []Cwd{{6, "/ok"}}},
		"empty":           {"", nil},
		"truncated final n field": {
			"p5\x00\nfcwd\x00n/work/a\x00\np6\x00\nfcwd\x00n/work/ab/x",
			[]Cwd{{5, "/work/a"}},
		},
		"no NUL at all": {"p5", nil},
	} {
		if got := parseLsofCwds([]byte(tc.in)); !slices.Equal(got, tc.want) {
			t.Errorf("%s: parseLsofCwds = %v, want %v", name, got, tc.want)
		}
	}
}
