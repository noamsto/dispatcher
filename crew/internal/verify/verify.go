package verify

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/noamsto/dispatcher/crew/internal/acceptance"
	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/clock"
	"github.com/noamsto/dispatcher/crew/internal/git"
	"github.com/noamsto/dispatcher/crew/internal/jsonval"
)

const (
	exitFailure = 1
	// cmdMax caps a row's cmd so a long command cannot push the row past
	// bus.LineMax; FitLine shrinks only the tail.
	cmdMax = 512
	// tailKeep is how much of an item's combined output is held in memory.
	tailKeep = 64 << 10
	// tailLines is how much of a failing item's output is printed and recorded.
	tailLines = 40
)

// Request is `crew verify [--timeout <duration>]`; Timeout bounds each item.
type Request struct {
	Timeout time.Duration
}

// Options is everything Run reads beyond the request. Nil fields take the
// production default.
type Options struct {
	Git    git.Client          // nil: the git on PATH
	Dir    string              // the directory the toplevel is read from (-C); "" is "."
	Getenv func(string) string // CREW_WORKER_ID; nil: os.Getenv
	CrewID func() string       // nil: bus.CrewID of the cwd
	Paths  bus.Paths
	Clock  clock.Clock // RealMS stamps rows and the run; Now times items
}

func (o Options) withDefaults() Options {
	if o.Git == nil {
		o.Git = git.Exec{Env: itemEnv(os.Environ())}
	}
	if o.Dir == "" {
		o.Dir = "."
	}
	if o.Getenv == nil {
		o.Getenv = os.Getenv
	}
	if o.CrewID == nil {
		o.CrewID = func() string { return bus.CrewID(context.Background(), ".") }
	}
	if o.Clock.Now == nil {
		o.Clock.Now = time.Now
	}
	return o
}

func say(w io.Writer, format string, args ...any) { _, _ = fmt.Fprintf(w, format, args...) }

// Run runs the trusted task doc's runnable items in list order and appends a
// row per finished item, then the closing RunID row. 0 when every item passed
// on a tree that stayed clean; 1 otherwise, on a refusal, or when ctx ends.
func Run(ctx context.Context, req Request, o Options, stdout, stderr io.Writer) int {
	o = o.withDefaults()
	o.Git = hardened{o.Git}
	refuse := func(format string, args ...any) int {
		say(stderr, "crew: verify: "+format+"\n", args...)
		return exitFailure
	}

	from := o.Getenv("CREW_WORKER_ID")
	if !strings.HasPrefix(from, "worker:") {
		return refuse("CREW_WORKER_ID must name a worker session (got '%s')", from)
	}
	branch, ok := BranchOf(from)
	if !ok {
		return refuse("no branch in session '%s'", from)
	}
	id := o.CrewID()
	if id == "" {
		return refuse("CREW_ID unset and no WORKER_TASK.md crew_id")
	}
	c, err := o.Paths.Crew(id)
	if err != nil {
		return refuse("%v", err)
	}
	crew := c.ID

	top := git.Output(ctx, o.Git, "", "-C", o.Dir, "rev-parse", "--show-toplevel")
	if top == "" {
		return refuse("not inside a git worktree")
	}
	if cur := git.Output(ctx, o.Git, "", "-C", top, "rev-parse", "--abbrev-ref", "HEAD"); cur != branch {
		return refuse("this worktree is on '%s', but %s is branch '%s'", cur, from, branch)
	}

	doc, ok, err := ReadTask(o.Paths.Dir, branch)
	if err != nil {
		return refuse("%v", err)
	}
	if !ok {
		return refuse("no dispatched task record at %s", TaskPath(o.Paths.Dir, branch))
	}
	items := acceptance.Parse(doc)
	runnable := acceptance.Runnable(items)
	if len(runnable) == 0 {
		say(stdout, "crew verify: no runnable acceptance item in %s; nothing to run\n", TaskPath(o.Paths.Dir, branch))
		return 0
	}

	if n := failingRuns(readLines(c.Log), crew, branch); n >= Cap {
		return refuse("%d failing runs on %s since the dispatcher last wrote to it; not running again. Post crew status \"$CREW_WORKER_ID\" blocked \"verify: <item> keeps failing — <why>\" and await the dispatcher", n, branch)
	}

	dirty, err := porcelain(ctx, o.Git, top, true)
	if err != nil {
		return refuse("git status: %v", err)
	}
	if dirty != "" {
		hint := ""
		if strings.Contains(dirty, "!! ") {
			hint = "\nignored files count too, except those the origin default branch's committed .gitignore files ignore; preview removal with git clean -ndX"
			if baseCommit(ctx, o.Git, top) == "" {
				hint += "\nno origin/HEAD or origin/main to read base .gitignore rules from (git remote set-head origin -a)"
			}
		}
		return refuse("the tree differs from HEAD; commit or remove these first:\n%s%s", dirty, hint)
	}
	head := git.Output(ctx, o.Git, "", "-C", top, "rev-parse", "HEAD")
	if head == "" {
		return refuse("cannot read HEAD")
	}
	if err := os.MkdirAll(filepath.Dir(c.Log), 0o755); err != nil {
		return refuse("%v", err)
	}

	sha := acceptance.ItemsHash(items)
	runTS := o.Clock.RealMS()
	start := o.Clock.Now()
	post := func(b Body) error {
		ts := o.Clock.RealMS()
		build := func(tail string) string {
			b.Tail = tail
			return encodeLine(row{TS: ts, CrewID: crew, From: from, To: "dispatcher:" + crew, Kind: bus.KindVerify, Body: b})
		}
		return bus.Append(c.Log, bus.FitLine(build, b.Tail))
	}

	allPass := true
	for _, it := range runnable {
		res := runItem(ctx, top, it.Cmd, req.Timeout, o.Clock)
		if ctx.Err() != nil {
			say(stdout, "%s interrupted\n", it.ID)
			return refuse("interrupted; the run is incomplete")
		}
		b := Body{Run: runTS, Head: head, TaskSHA: sha, ID: it.ID, Cmd: cutBytes(it.Cmd, cmdMax), Expect: it.Expect.String(), MS: res.elapsed.Milliseconds()}
		switch {
		case res.timedOut:
			b.Result = "timeout"
		case passes(it.Expect, res):
			b.Result = "pass"
		default:
			b.Result = "fail"
		}
		if !res.timedOut {
			code := res.exit
			b.Exit = &code
		}
		if b.Result == "pass" {
			say(stdout, "%s pass %s\n", it.ID, secs(res.elapsed))
		} else {
			allPass = false
			b.Tail = lastLines(res.out.Bytes(), tailLines)
			got := "timeout"
			if !res.timedOut {
				got = fmt.Sprintf("exit %d", res.exit)
			}
			say(stdout, "%s FAIL %s (want %s) %s\n  $ %s\n", it.ID, got, it.Expect, secs(res.elapsed), it.Cmd)
			if b.Tail != "" {
				say(stdout, "%s\n", indent(b.Tail))
			}
		}
		if err := post(b); err != nil {
			return refuse("%v", err)
		}
	}

	closing := Body{Run: runTS, Head: head, TaskSHA: sha, ID: RunID, Result: "pass"}
	dirty, err = porcelain(ctx, o.Git, top, false)
	switch {
	case err != nil:
		closing.Result, closing.Tail = "fail", "git status: "+err.Error()
	case dirty != "":
		closing.Result, closing.Tail = "dirty", dirty
		say(stdout, "the run left the tree differing from HEAD:\n%s\n", dirty)
	case !allPass:
		closing.Result = "fail"
	}
	closing.MS = o.Clock.Now().Sub(start).Milliseconds()
	if err := post(closing); err != nil {
		return refuse("%v", err)
	}
	if closing.Result != "pass" {
		say(stdout, "crew verify: %s\n", closing.Result)
		return exitFailure
	}
	say(stdout, "crew verify: pass\n")
	return 0
}

// porcelain is `git status --porcelain` minus scaffold files. The flags override
// git config (status.showUntrackedFiles, diff.ignoreSubmodules, core.fsmonitor,
// core.ignoreStat, core.checkStat, core.trustctime) that could hide dirt;
// assume-unchanged and skip-worktree index entries are added since status
// skips them. Skip-worktree is refused even in a sparse checkout:
// core.sparseCheckout is session-settable config (GIT_CONFIG_*), so it cannot
// vouch for hidden entries.
//
// ignored also lists ignored files, since a .gitignore, .git/info/exclude or
// core.excludesFile can hide a planted file; only those the origin default
// branch's committed .gitignore files ignore (baseIgnored) are let through, so
// dependency dirs like node_modules/ do not block a run. Only the pre-run check
// sets it: a run's own build artifacts (__pycache__/) must not fail the closing
// check.
// The check-run-check design sees only what is present at each check; a process
// the session runs concurrently can plant and remove files between them, a
// known limit like PATH.
func porcelain(ctx context.Context, c git.Client, top string, ignored bool) (string, error) {
	args := []string{"-c", "core.fsmonitor=false", "-c", "core.ignoreStat=false", "-c", "core.checkStat=default", "-c", "core.trustctime=true", "-c", "core.ignoreCase=false", "-C", top, "status", "--porcelain", "--untracked-files=all", "--ignore-submodules=none"}
	if ignored {
		args = append(args, "--ignored=matching")
	}
	out, err := c.Run(ctx, "", args...)
	if err != nil {
		return "", err
	}
	var kept, cands []string
	for line := range strings.SplitSeq(out, "\n") {
		if git.ScaffoldRe.MatchString(line) || ignoredOK(top, line) {
			continue
		}
		kept = append(kept, line)
		if path, ok := strings.CutPrefix(line, "!! "); ok {
			cands = append(cands, path)
		}
	}
	if len(cands) > 0 {
		pass, err := baseIgnored(ctx, c, top, cands)
		if err != nil {
			return "", fmt.Errorf("base ignore rules: %w", err)
		}
		kept = slices.DeleteFunc(kept, func(line string) bool {
			path, ok := strings.CutPrefix(line, "!! ")
			return ok && pass[path]
		})
	}
	tags, err := c.Run(ctx, "", "-C", top, "ls-files", "-v")
	if err != nil {
		return "", err
	}
	for line := range strings.SplitSeq(tags, "\n") {
		switch {
		case line == "":
		case 'a' <= line[0] && line[0] <= 'z':
			kept = append(kept, line+" (assume-unchanged)")
		case line[0] == 'S':
			kept = append(kept, line+" (skip-worktree)")
		}
	}
	return strings.Trim(strings.Join(kept, "\n"), "\n"), nil
}

// ignoredOK is an `!! <path>` status line that is expected dirt-free: a
// scaffold file (git.ScaffoldRe matches `?? <path>`, so the line is retried
// under that prefix; WORKER_TASK.md is gitignored here), the devshell's
// top-level .direnv/, and its .pre-commit-config.yaml and nix out-links, which
// count only as symlinks into /nix/store so a planted regular file cannot hide
// there. The check proves the link points into the store, not that the devshell
// made it: content the session adds to the store itself (`nix store add-file`,
// `builtins.toFile`) is a known limit. .direnv/ is allowed by name because
// direnv recreates it constantly; an item running `direnv exec` can be
// influenced through it, a known limit.
func ignoredOK(top, line string) bool {
	path, ok := strings.CutPrefix(line, "!! ")
	if !ok {
		return false
	}
	if git.ScaffoldRe.MatchString("?? "+path) || path == ".direnv/" {
		return true
	}
	if !nixLink.MatchString(path) {
		return false
	}
	target, err := os.Readlink(filepath.Join(top, path))
	return err == nil && strings.HasPrefix(filepath.Clean(target), "/nix/store/")
}

var nixLink = regexp.MustCompile(`^(\.pre-commit-config\.yaml|result(-[^/]*)?)$`)

// baseIgnored is the subset of the `!! <path>` status paths that the origin
// default branch's committed .gitignore files ignore. A throwaway repo holds
// only those base blobs, so .git/info/exclude, core.excludesFile and a
// .gitignore the branch added or changed play no part. With no base commit no
// path passes.
//
// Known limits: refs/remotes/origin is local state the session can rewrite and
// verify does not fetch; a base-ignored directory passes whole, whatever it
// holds; base-ignored file patterns (*.pyc) pass at any depth. Quoted paths and
// root names starting with `:` (check-ignore reads arguments as pathspecs) are
// never queried, so they stay refused.
func baseIgnored(ctx context.Context, c git.Client, top string, paths []string) (map[string]bool, error) {
	pass := map[string]bool{}
	base := baseCommit(ctx, c, top)
	if base == "" {
		return pass, nil
	}
	mirror, err := os.MkdirTemp("", "crew-verify-ignore-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(mirror) }()
	// TMPDIR is session-controlled: an absolute path, `--` and a pinned git dir
	// keep a relative one from reading as an option or finding another repo.
	if mirror, err = filepath.Abs(mirror); err != nil {
		return nil, err
	}
	if _, err := c.Run(ctx, "", "init", "-q", "--template=", "--", mirror); err != nil {
		return nil, err
	}
	tree, err := c.Run(ctx, "", "-C", top, "ls-tree", "-r", "-z", base)
	if err != nil {
		return nil, err
	}
	for ent := range strings.SplitSeq(tree, "\x00") {
		meta, path, ok := strings.Cut(ent, "\t")
		f := strings.Fields(meta)
		if !ok || len(f) != 3 || f[1] != "blob" || (f[0] != "100644" && f[0] != "100755") {
			continue
		}
		if (path != ".gitignore" && !strings.HasSuffix(path, "/.gitignore")) || !filepath.IsLocal(path) {
			continue
		}
		blob, err := c.Run(ctx, "", "-C", top, "cat-file", "blob", f[2])
		if err != nil {
			return nil, err
		}
		dst := filepath.Join(mirror, path)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(dst, []byte(blob+"\n"), 0o644); err != nil {
			return nil, err
		}
	}

	byName := map[string]string{}
	var query []string
	for _, p := range paths {
		name := strings.TrimSuffix(p, "/")
		if strings.HasPrefix(p, `"`) || strings.HasPrefix(p, ":") || !filepath.IsLocal(name) {
			continue
		}
		dst := filepath.Join(mirror, name)
		if name != p {
			if os.MkdirAll(dst, 0o755) != nil {
				continue
			}
		} else if _, err := os.Lstat(dst); !errors.Is(err, os.ErrNotExist) {
			continue
		}
		byName[name] = p
		query = append(query, name)
	}
	for chunk := range slices.Chunk(query, 256) {
		args := append([]string{"--git-dir=" + filepath.Join(mirror, ".git"), "--work-tree=" + mirror, "-C", mirror, "-c", "core.excludesFile=/dev/null", "-c", "core.ignoreCase=false", "-c", "core.quotePath=false", "check-ignore", "--no-index", "--"}, chunk...)
		out, err := c.Run(ctx, "", args...)
		if ee := (*git.ExitError)(nil); errors.As(err, &ee) && ee.Code == 1 {
			continue
		}
		if err != nil {
			return nil, err
		}
		for name := range strings.SplitSeq(out, "\n") {
			if p, ok := byName[name]; ok {
				pass[p] = true
			}
		}
	}
	return pass, nil
}

// baseCommit is the commit of the origin default branch (origin/HEAD, else
// origin/main), "" when neither resolves.
func baseCommit(ctx context.Context, c git.Client, top string) string {
	ref := "refs/remotes/origin/main"
	if sym := git.Output(ctx, c, "", "-C", top, "symbolic-ref", "refs/remotes/origin/HEAD"); strings.HasPrefix(sym, "refs/remotes/origin/") && len(sym) > len("refs/remotes/origin/") {
		ref = sym
	}
	return git.Output(ctx, c, "", "-C", top, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
}

// hardened runs every git call with replace refs ignored (a session-made
// `git replace` would make status compare against other content than HEAD
// names) and the hooks directory off (status can refresh the index and fire
// post-index-change). core.hooksPath= leaves config-defined hooks
// (hook.<name>.command) running, which gives the session no more than a
// concurrent process already has.
type hardened struct{ git.Client }

func (h hardened) Run(ctx context.Context, dir string, args ...string) (string, error) {
	return h.Client.Run(ctx, dir, append([]string{"--no-replace-objects", "-c", "core.hooksPath="}, args...)...)
}

type result struct {
	exit     int
	timedOut bool
	elapsed  time.Duration
	out      *tailBuffer
}

// itemEnv is environ minus a partial denylist of the variables through which
// the session could change what an item or verify's own git runs: shell startup
// (BASH_ENV, ENV, SHELLOPTS, BASHOPTS, PS4, GLOBIGNORE, CDPATH, exported
// BASH_FUNC_ functions), loader injection (LD_PRELOAD, LD_AUDIT) and every GIT_*
// (config, hooks, index and object redirection). PATH and tool knobs (GOFLAGS,
// PYTEST_ADDOPTS, LD_LIBRARY_PATH, NIX_CONFIG) stay inherited, a known limit:
// the session controls them.
func itemEnv(environ []string) []string {
	kept := make([]string, 0, len(environ))
	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		if shellVectors[name] || strings.HasPrefix(name, "GIT_") || strings.HasPrefix(name, "BASH_FUNC_") {
			continue
		}
		kept = append(kept, kv)
	}
	return kept
}

var shellVectors = map[string]bool{
	"BASH_ENV": true, "ENV": true, "SHELLOPTS": true, "BASHOPTS": true, "PS4": true,
	"GLOBIGNORE": true, "CDPATH": true, "LD_PRELOAD": true, "LD_AUDIT": true,
}

// runItem runs cmd as `bash -c` in its own process group from dir, stdin
// /dev/null. A timeout or a cancelled ctx kills the whole group, so a test
// runner's children cannot outlive the item.
func runItem(ctx context.Context, dir, cmdline string, timeout time.Duration, clk clock.Clock) result {
	ictx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out := &tailBuffer{}
	cmd := exec.CommandContext(ictx, "bash", "-c", cmdline)
	cmd.Dir = dir
	cmd.Env = itemEnv(os.Environ())
	cmd.Stdout, cmd.Stderr = out, out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	start := clk.Now()
	err := cmd.Run()
	if cmd.Process != nil {
		// A command's background children must not outlive its item.
		if kerr := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); kerr != nil && !errors.Is(kerr, syscall.ESRCH) {
			_, _ = fmt.Fprintf(out, "crew verify: kill process group: %v\n", kerr)
		}
	}
	r := result{elapsed: clk.Now().Sub(start), out: out, exit: -1}
	if cmd.ProcessState != nil {
		r.exit = cmd.ProcessState.ExitCode()
	} else if err != nil {
		_, _ = fmt.Fprintf(out, "crew verify: %v\n", err)
	}
	r.timedOut = errors.Is(ictx.Err(), context.DeadlineExceeded) && ctx.Err() == nil
	return r
}

func passes(e acceptance.Expect, r result) bool {
	if e.Exit != nil && r.exit != *e.Exit {
		return false
	}
	return !e.Empty || r.out.total == 0
}

// tailBuffer counts every byte written and keeps the last tailKeep of them.
type tailBuffer struct {
	total int64
	buf   []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.total += int64(len(p))
	t.buf = append(t.buf, p...)
	if over := len(t.buf) - tailKeep; over > 0 {
		t.buf = append(t.buf[:0], t.buf[over:]...)
	}
	return len(p), nil
}

func (t *tailBuffer) Bytes() []byte { return t.buf }

// lastLines is the last n lines of out, as valid UTF-8 without a trailing
// newline.
func lastLines(out []byte, n int) string {
	lines := strings.Split(strings.TrimRight(strings.ToValidUTF8(string(out), "�"), "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

func indent(s string) string { return "    " + strings.ReplaceAll(s, "\n", "\n    ") }

func secs(d time.Duration) string { return fmt.Sprintf("%.1fs", d.Seconds()) }

// cutBytes is s cut to at most n bytes on a rune boundary.
func cutBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// readLines is the log's lines; none when it is missing or unreadable.
func readLines(path string) []string {
	data, err := os.ReadFile(path)
	if err != nil || len(data) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

// encodeLine is v as one compact JSON line; unescaped <>& keep the measured
// length equal to the written one.
func encodeLine(v any) string {
	var b bytes.Buffer
	_ = jsonval.Encode(&b, v, false)
	return strings.TrimSuffix(b.String(), "\n")
}
