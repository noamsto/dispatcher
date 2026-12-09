// Package proc is the one seam to the process table.
package proc

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/ascii"
)

// Table is the process table. A read ps cannot answer is (zero, false).
type Table interface {
	Alive(pid int) bool             // a process with this pid exists, under any uid
	Elapsed(pid int) (int64, bool)  // the process's age in seconds
	Start(pid int) (string, bool)   // the process's start token, comparable across reads
	Parent(pid int) (int, bool)     // the pid's parent
	Comm(pid int) (string, bool)    // the pid's command name
	Args(pid int) string            // the pid's command line, "" when unknown
	Cwds(ctx context.Context) []Cwd // every enumerable process with its working directory
	Kill(pid int)                   // SIGTERM, error ignored; a non-positive pid is never signalled
}

// Cwd is one process and the directory it runs in.
type Cwd struct {
	PID int
	Dir string
}

// OS is the real process table.
type OS struct{}

// Ancestors is this process's parent chain, excluding itself.
func Ancestors(t Table) map[int]bool { return AncestorsOf(t, os.Getpid()) }

// AncestorsOf is pid's parent chain, excluding pid. The walk is bounded
// (`while [ "$depth" -lt 32 ]`) so a chain that cycles cannot spin it.
func AncestorsOf(t Table, pid int) map[int]bool {
	set := map[int]bool{}
	for cur, depth := pid, 0; depth < 32; depth++ {
		parent, ok := t.Parent(cur)
		if !ok {
			break
		}
		set[parent] = true
		cur = parent
	}
	return set
}

// IsAncestor is _is_ancestor_pid: is <pid> one of this process's ancestors?
func IsAncestor(t Table, pid int) bool { return Ancestors(t)[pid] }

// Alive is _pid_alive under any uid: a failed signal is not proof of
// death — another uid's process answers EPERM, and the signal merely being
// refused proves it exists. `ps -p` is the fallback for any other error,
// exit status only, as the bash arm discards its output. On Linux kill(2)
// also succeeds for a non-leader thread id, which is no process: /proc names
// its thread group, and a Tgid other than pid reads dead. A status file that
// cannot be read leaves the signal's answer standing.
func (OS) Alive(pid int) bool {
	if tgid, ok := threadGroup(pid); ok && tgid != pid {
		return false
	}
	err := syscall.Kill(pid, 0)
	if err == nil || errors.Is(err, syscall.EPERM) {
		return true
	}
	return exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "pid=").Run() == nil
}

// threadGroup is the Tgid line of /proc/<pid>/status.
func threadGroup(pid int) (int, bool) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
	if err != nil {
		return 0, false
	}
	return parseTgid(string(b))
}

func parseTgid(status string) (int, bool) {
	for line := range strings.SplitSeq(status, "\n") {
		if v, ok := strings.CutPrefix(line, "Tgid:"); ok {
			n, err := strconv.Atoi(strings.TrimSpace(v))
			return n, err == nil
		}
	}
	return 0, false
}

// Elapsed is _ps_elapsed_s: `etimes` is exact where the platform has it;
// `etime` parses the [[dd-]hh:]mm:ss macOS prints. Whitespace is stripped
// whole, like the arm's `tr -d '[:space:]'`.
func (OS) Elapsed(pid int) (int64, bool) {
	s := psField("-o", "etimes=", "-p", strconv.Itoa(pid))
	if ascii.IsDigits(s) {
		n, err := strconv.ParseInt(s, 10, 64)
		return n, err == nil
	}
	return parseEtime(psField("-o", "etime=", "-p", strconv.Itoa(pid)))
}

// Start is the token a pid's identity is judged by: on Linux the boot id and
// the boot-relative start tick (immune to wall-clock changes, and readable for
// a thread id, whose tick differs from any process's); elsewhere ps' lstart,
// pinned to UTC so a zone change cannot turn a live process into a mismatch.
func (OS) Start(pid int) (string, bool) {
	if _, err := os.Stat("/proc/self/stat"); err == nil {
		boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
		line, err2 := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		ticks, ok := parseStatStart(string(line))
		boot = []byte(strings.TrimSpace(string(boot)))
		if err != nil || err2 != nil || !ok || len(boot) == 0 {
			return "", false
		}
		return "linux:" + string(boot) + ":" + ticks, true
	}
	cmd := exec.Command("ps", "-o", "lstart=", "-p", strconv.Itoa(pid))
	cmd.Env = append(os.Environ(), "TZ=UTC0", "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		return "", false
	}
	s := strings.Join(strings.Fields(string(out)), " ")
	return "lstart:" + s, s != ""
}

// parseStatStart is field 22 (starttime) of a /proc/<pid>/stat line. The comm
// field may hold spaces and parens, so fields count from after the last ')'.
func parseStatStart(line string) (string, bool) {
	i := strings.LastIndex(line, ")")
	if i < 0 {
		return "", false
	}
	f := strings.Fields(line[i+1:])
	if len(f) < 20 || !ascii.IsDigits(f[19]) {
		return "", false
	}
	return f[19], true
}

// parseEtime reads the [[dd-]hh:]mm:ss of ps' etime.
func parseEtime(s string) (int64, bool) {
	if s == "" || strings.ContainsFunc(s, func(c rune) bool {
		return c != '-' && c != ':' && (c < '0' || c > '9')
	}) {
		return 0, false
	}
	days, clock, found := strings.Cut(s, "-")
	if !found {
		days, clock = "0", s
	}
	parts := strings.Split(clock, ":")
	if len(parts) > 3 {
		return 0, false
	}
	var secs int64
	for _, part := range parts {
		n, err := strconv.ParseInt(part, 10, 64)
		if err != nil {
			return 0, false
		}
		secs = secs*60 + n
	}
	d := int64(0)
	if days != "" {
		var err error
		if d, err = strconv.ParseInt(days, 10, 64); err != nil {
			return 0, false
		}
	}
	return d*86400 + secs, true
}

// psField runs ps and returns the whitespace-stripped stdout, "" on failure.
func psField(args ...string) string {
	out, err := exec.Command("ps", args...).Output()
	if err != nil {
		return ""
	}
	return strings.Map(func(r rune) rune {
		if r == ' ' || (r >= '\t' && r <= '\r') {
			return -1
		}
		return r
	}, string(out))
}

// Parent is `ps -o ppid= -p <pid>`, the one parent-of spelling identical on
// BSD and GNU; any failure or guard value reads as "no parent".
func (OS) Parent(pid int) (int, bool) {
	n, err := strconv.Atoi(psField("-o", "ppid=", "-p", strconv.Itoa(pid)))
	return n, err == nil && n > 0
}

// procRoot and lsofCwds are seams for tests.
var (
	procRoot = "/proc"
	lsofCwds = runLsofCwds
)

// Cwds is `_reap_procs`: CREW_REAP_PROC_CMD under `bash -c` with stderr
// dropped, else the /proc/[0-9]*/cwd readlinks, else (macOS has no /proc)
// lsof. A cwd holding a tab or newline is skipped: a worker can create one to
// forge a pid for reap to SIGTERM.
func (OS) Cwds(ctx context.Context) []Cwd {
	if c := os.Getenv("CREW_REAP_PROC_CMD"); c != "" {
		out, _ := exec.CommandContext(ctx, "bash", "-c", c).Output()
		return parseCwds(string(out))
	}
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		out, err := lsofCwds(ctx)
		if err != nil {
			return nil
		}
		return parseLsofCwds(out)
	}
	var cwds []Cwd
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		dir, err := os.Readlink(procRoot + "/" + e.Name() + "/cwd")
		if err != nil || !representable(dir) {
			continue
		}
		cwds = append(cwds, Cwd{pid, dir})
	}
	return cwds
}

// runLsofCwds lists every process's cwd. lsof exits 1 when it skips other-uid
// processes yet still prints the rest, so the exit status is ignored. The
// deadline keeps a stuck lsof from holding the reap lock; its partial output
// is cut at an arbitrary byte, so a cancelled run returns no listing. -b
// keeps lsof from blocking in kernel calls on a dead mount.
func runLsofCwds(ctx context.Context) ([]byte, error) {
	bin, err := exec.LookPath("lsof")
	if err != nil {
		bin = "/usr/sbin/lsof"
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, _ := exec.CommandContext(ctx, bin, "-b", "-nP", "-d", "cwd", "-F0pn").Output()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// parseLsofCwds reads `lsof -F0pn` output: NUL-terminated fields, each
// preceded by the NL that ends the previous line. A name is the bytes between
// NULs, so a newline inside it cannot start a forged `p` field. Every real
// field ends in a NUL, so bytes after the last one are truncated output.
func parseLsofCwds(out []byte) []Cwd {
	end := bytes.LastIndexByte(out, 0)
	if end < 0 {
		return nil
	}
	var cwds []Cwd
	pid := 0
	for f := range strings.SplitSeq(string(out[:end]), "\x00") {
		f = strings.TrimPrefix(f, "\n")
		if f == "" {
			continue
		}
		switch f[0] {
		case 'p':
			n, err := strconv.Atoi(f[1:])
			if err != nil {
				n = 0
			}
			pid = n
		case 'n':
			if pid > 0 && representable(f[1:]) {
				cwds = append(cwds, Cwd{pid, f[1:]})
			}
			pid = 0
		}
	}
	return cwds
}

// representable is whether a cwd survives a "pid\tcwd\n" row: not empty, and
// without a tab or newline.
func representable(dir string) bool {
	return dir != "" && !strings.ContainsAny(dir, "\t\n")
}

// parseCwds reads "pid\tcwd" rows, skipping blank ones and those with a
// non-numeric pid.
func parseCwds(out string) []Cwd {
	var cwds []Cwd
	for line := range strings.SplitSeq(out, "\n") {
		spid, dir, _ := strings.Cut(strings.Trim(line, "\t"), "\t")
		pid, err := strconv.Atoi(spid)
		if err != nil {
			continue
		}
		cwds = append(cwds, Cwd{pid, strings.Trim(dir, "\t")})
	}
	return cwds
}

func (OS) Args(pid int) string {
	out, _ := exec.Command("ps", "-o", "args=", "-p", strconv.Itoa(pid)).Output()
	return strings.TrimRight(string(out), "\n")
}

func (OS) Kill(pid int) {
	if pid > 0 {
		_ = syscall.Kill(pid, syscall.SIGTERM)
	}
}

// Comm is `ps -o comm= -p <pid>`, the command name the owner walk matches
// against the shell list. Whitespace goes whole, and nothing left over means ps
// named no process: the walk breaks there and records $PPID.
func (OS) Comm(pid int) (string, bool) {
	name := psField("-o", "comm=", "-p", strconv.Itoa(pid))
	return name, name != ""
}

// shells are the command names _owner_pid climbs past. `dispatch` execs `crew
// new` through a shell, and a shell is a step on the way to the owner rather
// than the owner itself.
var shells = map[string]bool{"bash": true, "sh": true, "zsh": true, "fish": true, "dash": true, "ksh": true}

// OwnerPID is _owner_pid: the pid to record when the caller does not name one.
// The caller's parent is that shell, so the walk climbs past the shells to the
// first ancestor that is not one — the process that actually wants to own the
// crew. A pid ps cannot name, a parent of 0 or 1, or 32 steps ends the walk,
// and the direct parent is the answer it falls back to.
func OwnerPID(t Table, ppid int) int {
	if p, _, ok := FirstNonShell(t, ppid); ok {
		return p
	}
	return ppid
}

// FirstNonShell is the owner walk without its fallback: callers that must know
// it found a real owner, not $PPID, get ok=false instead. The name is shellName's
// form because darwin's `ps -o comm=` prints a full path.
func FirstNonShell(t Table, pid int) (int, string, bool) {
	for depth := 0; depth < 32 && pid > 1; depth++ {
		comm, ok := t.Comm(pid)
		if !ok {
			break
		}
		if name := shellName(comm); !shells[name] {
			return pid, name, true
		}
		next, ok := t.Parent(pid)
		if !ok {
			break
		}
		pid = next
	}
	return 0, "", false
}

// IsShell reports whether comm names a shell, ignoring a leading path or login '-'.
func IsShell(comm string) bool { return shells[shellName(comm)] }

// shellName is the arm's `${c##*/}` and `${c#-}`: ps prints the leading path for
// a process exec'd by absolute path, and a login shell prefixes itself with '-'.
// A name with a space in it, or one that starts with '-', is beyond `ps -o comm=`.
func shellName(comm string) string {
	n := comm
	if i := strings.LastIndex(n, "/"); i >= 0 {
		n = n[i+1:]
	}
	return strings.TrimPrefix(n, "-")
}
