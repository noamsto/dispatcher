package sup

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/bus"
	"github.com/noamsto/dispatcher/crew/internal/sup/capability"
	"github.com/noamsto/dispatcher/crew/internal/supctl"
)

// defaultCrewBin prefers the `crew` wrapper on PATH, which sets up the PATH
// crew-go needs; the bare crew-go binary is the fallback.
func defaultCrewBin() (string, error) {
	if p, err := exec.LookPath("crew"); err == nil {
		if abs, err := filepath.Abs(p); err == nil {
			return abs, nil
		}
	}
	return os.Executable()
}

// TakeoverRequest is `crew sup takeover`.
type TakeoverRequest struct {
	Crew, Worker string
	NoWait       bool
}

// TakeoverOptions are the seams of RunTakeover; zero values select the real ones.
type TakeoverOptions struct {
	Getwd    func() (string, error)
	Tmux     []string // argv prefix, default {"tmux"}
	Dispatch []string // argv prefix, default {"dispatch", "resume"}
	Crew     string   // crew binary the wrapper hands back with, default the `crew` on PATH, else os.Executable()
	Flock    string   // default "flock"
	Env      func(string) string
}

var (
	takeoverToken = regexp.MustCompile(`^[0-9a-f]{16}$`)
	takeoverPane  = regexp.MustCompile(`^%[0-9]+$`)
)

// takeoverWrapper runs inside the new tmux window: it takes session.lock on
// its own fd 9, runs the TUI as its foreground child without that fd, then
// hands back. Its positional argv is
// <sock> <chan> <lockfile> <flock> <crew> <crew-id> <worker> <branch> <token> -- <tui argv...>.
const takeoverWrapper = `sock=$1 chan=$2 lockfile=$3 flock=$4 crew=$5 crewid=$6 worker=$7 branch=$8 token=$9
shift 10
rc=
locked=
unconfirmed=
pidf=
# reap stops the TUI with HUP, then TERM, about 10 s each, then KILL, and
# returns 0 once it is gone. It returns non-zero when it could not see the
# group's members and so never confirmed an exit.
# shellcheck disable=SC2329 # run by the EXIT trap
reap() {
	pid=
	[ -n "$pidf" ] && read -r pid <"$pidf"
	if [ -z "$pid" ]; then
		# The window can close between the helper's fork and its pid write.
		# Stop the group's other members by pid: KILL to the group would take
		# this shell, which must hand back. TERM to the group is safe (this
		# shell ignores it) and backs up the per-pid signals if the scan fails.
		pgid=$(ps -o pgid= -p $$)
		pgid=${pgid// /}
		[ -n "$pgid" ] || pgid=$$
		kill -s HUP -- "-$pgid" 2>/dev/null
		tmp=$(mktemp) || tmp=
		lim=100 n=0 sig=
		while :; do
			[ -n "$pidf" ] && read -r pid <"$pidf"
			[ -n "$pid" ] && break
			alive=
			blind=
			# A failed scan counts the group as alive until the cap, signalled
			# only as a group (TERM), and the exit stays unconfirmed.
			if [ -z "$tmp" ] || ! ps -A -o pid= -o pgid= -o stat= >"$tmp"; then
				blind=1
				[ "$n" -lt $((4 * lim)) ] && alive=1
				[ -z "$sig" ] || kill -s TERM -- "-$pgid" 2>/dev/null
				[ -z "$tmp" ] || : >"$tmp"
			fi
			# A zombie holds no fds, and kill -0 still succeeds on it.
			while read -r p g st; do
				[ "$g" = "$pgid" ] && [ "$p" != $$ ] && [ "${st#Z}" = "$st" ] || continue
				kill -0 "$p" 2>/dev/null || continue
				alive=1
				[ -z "$sig" ] || kill -s "$sig" "$p" 2>/dev/null
			done <"${tmp:-/dev/null}"
			[ -n "$alive" ] || break
			sleep 0.1
			n=$((n + 1))
			[ "$n" -lt "$lim" ] || sig=TERM
			[ "$n" -lt $((2 * lim)) ] || sig=KILL
		done
		rm -f "$tmp"
		[ -n "$pid" ] || { [ -z "$blind" ]; return; }
	fi
	for sig in HUP TERM KILL; do
		kill -s "$sig" "$pid" 2>/dev/null || return 0
		i=0
		while kill -0 "$pid" 2>/dev/null; do
			if [ "$sig" != KILL ] && [ "$i" -ge 100 ]; then continue 2; fi
			sleep 0.1
			i=$((i + 1))
		done
		return 0
	done
}
# shellcheck disable=SC2329 # run by the EXIT trap
handback() {
	# This shell must live to signal the channel. crew (Go) keeps an inherited
	# ignore only for HUP and INT, so a Ctrl-C spares it, while a QUIT or TERM
	# still kills it and the "resume failed" recovery lines below apply.
	trap '' HUP TERM INT QUIT
	if [ -z "$rc" ]; then
		# A signal (the window closing) ended this shell while the TUI may
		# still write the session, so reap it before the lock goes. When reap
		# could not list the group, the lock goes after its cap and the worker
		# stays paused for a human check.
		reap || unconfirmed=1
		rc=129
	fi
	exec 9>&-
	[ -n "$pidf" ] && rm -f "$pidf"
	failed=1
	if [ -z "$locked" ] || [ -n "$unconfirmed" ]; then
		if [ -z "$locked" ]; then
			echo "could not take session.lock; worker stays paused"
		else
			echo "could not confirm the TUI exited (it may outlive this window); worker stays paused — make sure no engine still runs on its session, then crew sup resume $worker"
		fi
		if "$crew" sup pause --crew "$crewid" --after-takeover "$token" ${unconfirmed:+--unconfirmed} "$worker"; then
			[ -n "$unconfirmed" ] || echo "resume it with: crew sup resume $worker"
		else
			echo "pause failed; recover with:"
			echo "  crew sup resume $worker --after-takeover $token   (supervisor alive)"
			echo "  dispatch resume $branch   (supervisor gone)"
		fi
	elif ! "$crew" sup resume --crew "$crewid" --after-takeover "$token" "$worker"; then
		echo "resume failed; recover with:"
		echo "  crew sup resume $worker   (supervisor alive, paused)"
		echo "  dispatch resume $branch   (supervisor gone)"
	else
		failed=0
	fi
	tmux -S "$sock" wait-for -S "$chan"
	if [ "$failed" -eq 1 ] && [ -t 0 ]; then
		printf 'press Enter to close '
		read -r _
	fi
}
trap handback EXIT
unset CLAUDECODE CLAUDE_CODE_CHILD_SESSION CLAUDE_CODE_ENTRYPOINT CLAUDE_CODE_SESSION_ID CLAUDE_CODE_EXECPATH CLAUDE_CODE_SUBAGENT_EFFORT CLAUDE_CODE_SSE_PORT CREW_WORKER_ID CREW_ID CREW_SUP TMUX TMUX_PANE "${!CREW_LEAD_@}"
if ! { exec 9<>"$lockfile" && "$flock" -n -E 75 9; }; then
	rc=75
	exit 75
fi
locked=1
pidf=$(mktemp)
# Only this shell holds the lock: the TUI and its children never get fd 9,
# so no process the hand-back cannot wait for keeps the session locked. The
# TUI stays in the foreground, where it keeps the tty and SIGINT.
# shellcheck disable=SC2016 # expanded by the inner bash
if "$BASH" -c 'printf %s "$$" >"$0"; exec "$@"' "$pidf" "$@" 9>&-; then rc=0; else rc=$?; fi
exit "$rc"
`

// RunTakeover pauses the worker's supervisor, opens the engine's own TUI on
// its session in a new tmux window and, when that exits, hands the session
// back. It returns the process exit code.
func RunTakeover(ctx context.Context, req TakeoverRequest, stdout, stderr io.Writer, o TakeoverOptions) int {
	if o.Getwd == nil {
		o.Getwd = os.Getwd
	}
	if o.Env == nil {
		o.Env = os.Getenv
	}
	if len(o.Tmux) == 0 {
		o.Tmux = []string{"tmux"}
	}
	if len(o.Dispatch) == 0 {
		o.Dispatch = []string{"dispatch", "resume"}
	}
	if o.Flock == "" {
		o.Flock = "flock"
	}
	fail := func(format string, a ...any) int {
		say(stderr, "crew: sup takeover: "+format+"\n", a...)
		return exitRefused
	}

	if !workerID.MatchString(req.Worker) {
		return fail("worker id %q: want worker:<branch>[#s<n>]", req.Worker)
	}
	branch := workerBranch(req.Worker)
	cwd, err := o.Getwd()
	if err != nil {
		return fail("%v", err)
	}
	dir, err := Locate(ctx, cwd, req.Crew, req.Worker)
	if err != nil {
		return fail("%v", err)
	}
	sock, err := socketOf(dir)
	if err != nil {
		return fail("%v", err)
	}
	crewID, err := bus.ResolveCrewID(ctx, cwd, bus.Lookup{Flag: req.Crew, EnvFirst: true})
	if err != nil {
		return fail("%v", err)
	}
	st, err := Call(ctx, sock, Request{Verb: "status"})
	if err != nil {
		return fail("%v", err)
	}
	if !st.OK {
		return fail("%s", st.Error)
	}
	caps, _ := capability.Lookup(st.Engine)
	if !caps.Takeover {
		return fail("engine %q has no take-over", st.Engine)
	}
	work, err := takeoverWork(st.Work, o.Env("HOME"))
	if err != nil {
		return fail("%v", err)
	}

	var tmuxSock, session string
	if o.Env("TMUX") != "" {
		if tmuxSock, err = tmuxOut(ctx, o.Tmux, "display-message", "-p", "#{socket_path}"); err != nil {
			return fail("tmux socket: %v", err)
		}
		if session, err = tmuxOut(ctx, o.Tmux, "display-message", "-p", "#{session_name}"); err != nil {
			return fail("tmux session: %v", err)
		}
	} else {
		if !usableTmuxSocket(st.Tmux) || !takeoverPane.MatchString(st.Pane) {
			return fail("no tmux reachable ($TMUX is unset and the supervisor has no usable tmux); run it from a tmux pane")
		}
		tmuxSock = st.Tmux
		if session, err = tmuxOut(ctx, o.Tmux, "-S", tmuxSock, "display-message", "-p", "-t", st.Pane, "#{session_name}"); err != nil {
			return fail("tmux session: %v", err)
		}
	}
	winName := "takeover-" + takeoverSlug(branch)
	label := windowLabel(session + ":" + winName)

	// Everything that can fail without touching the worker runs before the
	// pause: a pause interrupts the running turn and nothing restarts it.
	sid, err := readTakeoverSessionID(dir, caps)
	if err != nil {
		return fail("refused, the worker keeps running: %v", err)
	}
	script, err := takeoverLine(ctx, o.Dispatch, work, branch, sid, crewID)
	if err != nil {
		return fail("refused, the worker keeps running: %v", err)
	}
	chanName, err := takeoverChan()
	if err != nil {
		return fail("refused, the worker keeps running: %v", err)
	}
	crewBin := o.Crew
	if crewBin == "" {
		if crewBin, err = defaultCrewBin(); err != nil {
			return fail("refused, the worker keeps running: %v", err)
		}
	}

	rep, err := Call(ctx, sock, Request{Verb: "pause", Takeover: true, Window: label})
	if err != nil {
		return fail("%v", err)
	}
	if !rep.OK {
		say(stderr, "crew: sup takeover: %s\n", rep.Error)
		if after, err := Call(ctx, sock, Request{Verb: "status"}); err == nil && after.OK && after.State == statePaused {
			if after.Unconfirmed {
				say(stderr, "crew: sup takeover: %s\n", unconfirmedCaveat("", after.SessionID, req.Worker))
			} else {
				say(stderr, "crew: sup takeover: run `crew sup resume %s`\n", req.Worker)
			}
		}
		return exitRefused
	}
	token := rep.Token
	if !takeoverToken.MatchString(token) {
		return fail("supervisor sent no usable take-over token")
	}

	var pane string
	openErr := func() error {
		// The pause persists the engine's final session id, which can differ
		// from the one the line was built with.
		cur, err := readTakeoverSessionID(dir, caps)
		if err != nil {
			return err
		}
		if cur != sid {
			sid = cur
			if script, err = takeoverLine(ctx, o.Dispatch, work, branch, sid, crewID); err != nil {
				return err
			}
		}
		args := []string{"-S", tmuxSock, "new-window"}
		if req.NoWait {
			args = append(args, "-d")
		}
		args = append(args, "-P", "-F", "#{pane_id}", "-n", winName, "-c", work, "-t", session+":", "--",
			"bash", "-c", takeoverWrapper, "sup-takeover",
			tmuxSock, chanName, filepath.Join(dir, SessionLockFile), o.Flock, crewBin, crewID, req.Worker, branch, token,
			"--", "bash", script)
		out, err := tmuxOut(ctx, o.Tmux, args...)
		if err != nil {
			return fmt.Errorf("tmux new-window: %w", err)
		}
		if !takeoverPane.MatchString(out) {
			return fmt.Errorf("tmux new-window printed %q, want a pane id", out)
		}
		pane = out
		if _, err := tmuxOut(ctx, o.Tmux, "-S", tmuxSock, "set-option", "-w", "-t", pane, "@crew_id", crewID); err != nil {
			say(stderr, "crew: sup takeover: @crew_id stamp: %v\n", err)
		}
		say(stdout, "takeover: %s pane %s engine %s session %s\npane: %s\n", label, pane, st.Engine, sid, pane)
		if req.NoWait {
			return nil
		}
		if out, err := exec.CommandContext(ctx, o.Tmux[0], append(append([]string{}, o.Tmux[1:]...), "-S", tmuxSock, "wait-for", chanName)...).CombinedOutput(); err != nil {
			return fmt.Errorf("tmux wait-for: %v: %s", err, bytes.TrimSpace(out))
		}
		return nil
	}()
	if openErr != nil && pane != "" {
		// The wrapper is running and hands back itself when the TUI exits.
		say(stderr, "crew: sup takeover: %v\ntakeover: window %s open; hand-back runs when the TUI exits\n", openErr, pane)
		return exitRefused
	}
	if openErr != nil {
		handBack(ctx, sock, req.Worker, token, stderr)
		return fail("%v", openErr)
	}
	if req.NoWait {
		return exitOK
	}
	after, err := Call(ctx, sock, Request{Verb: "status"})
	switch {
	case err != nil:
		return fail("after take-over: %v", err)
	case !after.OK:
		return fail("after take-over: %s", after.Error)
	}
	say(stdout, "state: %s\n", after.State)
	switch after.State {
	case stateRunning:
		return exitOK
	case statePaused:
		if after.Unconfirmed {
			return fail("%s", unconfirmedCaveat(label, after.SessionID, req.Worker))
		}
		return fail("worker left paused; run `crew sup resume %s`", req.Worker)
	case stateTakeover:
		return fail("take-over still open; run `crew sup resume %s --after-takeover %s`", req.Worker, token)
	}
	return fail("worker left %s", after.State)
}

// unconfirmedCaveat is why a worker stays paused after a take-over whose TUI
// exit was not confirmed. The TUI holds no lock and can outlive its window,
// so the check is for an engine on the session, not for the window. An empty
// label means the window is unknown (e.g. the take-over was refused).
func unconfirmedCaveat(label, sid, worker string) string {
	if label == "" {
		return fmt.Sprintf("worker left paused: the TUI's exit was not confirmed and it may have outlived its take-over window; make sure no engine process still runs on session %s, then run `crew sup resume %s`", sid, worker)
	}
	return fmt.Sprintf("worker left paused: the TUI's exit was not confirmed and it may have outlived window %s; make sure no engine process still runs on session %s, then run `crew sup resume %s`", label, sid, worker)
}

// handBack resumes the paused worker after a failed open and, when that fails
// too, names the command that works in the state the supervisor is in.
func handBack(ctx context.Context, sock, worker, token string, stderr io.Writer) {
	rep, err := Call(ctx, sock, Request{Verb: "resume", AfterTakeover: token})
	if err == nil && rep.OK {
		return
	}
	switch {
	case err != nil:
		say(stderr, "crew: sup takeover: hand-back: %v\n", err)
	default:
		say(stderr, "crew: sup takeover: hand-back: %s\n", rep.Error)
	}
	st, err := Call(ctx, sock, Request{Verb: "status"})
	switch {
	case err != nil || !st.OK:
		say(stderr, "crew: sup takeover: supervisor unreachable; run `dispatch resume <branch>`\n")
	case st.State == "takeover":
		say(stderr, "crew: sup takeover: run `crew sup resume %s --after-takeover %s`\n", worker, token)
	default:
		say(stderr, "crew: sup takeover: run `crew sup resume %s`\n", worker)
	}
}

// readTakeoverSessionID reads only session_id: session.json is child-writable,
// so its model, effort, bin, argv and gate fields never reach the launch line,
// which takes them from the dispatcher's crew-log rows (dispatch resume
// --takeover-line).
func readTakeoverSessionID(dir string, caps capability.Engine) (string, error) {
	var s struct {
		SessionID string `json:"session_id"`
	}
	b, err := os.ReadFile(filepath.Join(dir, SessionFile))
	if err != nil {
		return "", err
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return "", fmt.Errorf("%s: %w", SessionFile, err)
	}
	if !caps.ValidSessionID(s.SessionID) {
		return "", fmt.Errorf("%s: session_id is not %s", SessionFile, caps.SessionIDShape())
	}
	return s.SessionID, nil
}

// takeoverLine asks dispatch for the TUI launch script and returns its path.
func takeoverLine(ctx context.Context, dispatch []string, work, branch, sid, crewID string) (string, error) {
	args := append(append([]string{}, dispatch[1:]...), "--takeover-line", branch, "--session-id", sid, "--crew", crewID)
	var out, errb bytes.Buffer
	cmd := exec.CommandContext(ctx, dispatch[0], args...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = work, &out, &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("dispatch resume --takeover-line: %v: %s", err, strings.TrimSpace(errb.String()))
	}
	script := lastLine(out.String())
	if !filepath.IsAbs(script) {
		return "", fmt.Errorf("dispatch resume --takeover-line printed %q, want an absolute path", script)
	}
	fi, err := os.Lstat(script)
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("launch script %s is not a regular file", script)
	}
	return script, nil
}

// takeoverWork expands the $HOME placeholder the status reply scrubs to.
func takeoverWork(work, home string) (string, error) {
	if work == "$HOME" || strings.HasPrefix(work, "$HOME/") {
		work = home + strings.TrimPrefix(work, "$HOME")
	}
	if !filepath.IsAbs(work) {
		return "", fmt.Errorf("work dir %q is not absolute", work)
	}
	fi, err := os.Stat(work)
	if err != nil {
		return "", err
	}
	if !fi.IsDir() {
		return "", fmt.Errorf("work dir %s is not a directory", work)
	}
	return work, nil
}

func tmuxOut(ctx context.Context, prefix []string, args ...string) (string, error) {
	var out, errb bytes.Buffer
	cmd := exec.CommandContext(ctx, prefix[0], append(append([]string{}, prefix[1:]...), args...)...)
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(errb.String()); msg != "" {
			return "", errors.New(msg)
		}
		return "", err
	}
	return lastLine(out.String()), nil
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\r\n \t"), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// takeoverSlug is the branch's last path component in [A-Za-z0-9._-], cut to 24 bytes.
func takeoverSlug(branch string) string {
	b := []byte(branch[strings.LastIndex(branch, "/")+1:])
	for i, c := range b {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '_', c == '-':
		default:
			b[i] = '_'
		}
	}
	return string(b[:min(len(b), 24)])
}

// windowLabel maps s into the printable ASCII, at most 64 bytes, the
// supervisor accepts.
func windowLabel(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c < 0x20 || c > 0x7e {
			b[i] = '_'
		}
	}
	return string(b[:min(len(b), 64)])
}

func takeoverChan() (string, error) {
	var r [8]byte
	if _, err := rand.Read(r[:]); err != nil {
		return "", err
	}
	return fmt.Sprintf("crew-takeover-%d-%s", os.Getpid(), hex.EncodeToString(r[:])), nil
}

// usableTmuxSocket accepts the supervisor's reported tmux socket only when it
// is an absolute path to a unix socket owned by the caller.
func usableTmuxSocket(path string) bool {
	if !filepath.IsAbs(path) {
		return false
	}
	fi, err := os.Lstat(path)
	return err == nil && fi.Mode().Type() == os.ModeSocket && supctl.OwnedBy(path, fi, currentUID()) == nil
}

// tmuxSocketOf is the socket path in a $TMUX value (<socket>,<pid>,<session>).
func tmuxSocketOf(env string) string {
	sock, _, _ := strings.Cut(env, ",")
	return sock
}
