# shellcheck shell=bash
# dispatch-resume — relaunch the worker whose worktree you are standing in,
# continuing its own engine session. Reached as `dispatch resume`, which execs
# this binary (dispatch.sh intercepts the subcommand).
#
# Its own file rather than a mode inside dispatch.sh: resume skips the
# issue claim, branch creation, task-document rewrite and new-window paths
# entirely, and re-runs only the gates it names. The shebang and
# `set -euo pipefail` are prepended by writeShellApplication.

# Its own binary on PATH, so dispatch.sh's guard never sees a direct call.
if [ -n "${CREW_OVERSEER:-}" ]; then
  echo "dispatch resume: the overseer never dispatches; ask that repo's dispatcher with crew overseer msg" >&2
  exit 1
fi

usage() {
  echo "usage: dispatch resume [<target>] [flags] [extra prompt...] — see: dispatch resume --help" >&2
}

# `dispatch resume --help`, in the shape `dispatch --help` shares (#817). One
# line per flag: tests/dispatch-resume.bats derives the flag list from the
# `^  --[a-z-]+\)` arms of the parse loop below and requires each to own a line.
_resume_help() {
  cat <<'HELP'
usage: dispatch resume [<target>] [--agent E] [--model M] [--effort E]
                     [--protocol light|full] [--mcp P] [--chrome] [--fresh] [--pane]
                     [--print] [--rearm-roles] [--exec] [--ignore-budget] [--ignore-map]
                     [extra prompt...]
       dispatch resume --takeover-line <branch> --session-id <uuid> [--crew ID]

Relaunch the worker whose worktree you are standing in, continuing its own
engine session, and re-run only the gates this command names.

  <target>            Where the work is: the current directory (the default),
                      '#N' or N, a Linear id, a branch, a codename, or
                      worker:<branch>#<session>
  --agent E           Engine to relaunch on: claude | codex | grok | pi | agy
  --model M           Model for that engine (default: the task doc's); @cheap, @standard
                      or @premium resolves to that class's default, as in dispatch
  --effort E          low | medium | high | xhigh | max | ultra (default: the task doc's)
  --protocol <light|full>  Worker protocol mode (default: recorded from bus or task record)
  --mcp LIST          MCP for the lead: analytics (claude) or mcpServers names,
                      comma-separated (default: the task doc's mcp: line)
  --chrome            Relaunch the claude lead with Claude in Chrome (dispatcher-only;
                      never carried from an earlier run)
  --fresh             Start a new engine session instead of continuing the old one
  --pane              Resume a headless worker on the pane lane: drain its supervisor,
                      then launch the TUI under the session lock (claude or pi; a
                      worker dispatched on the pane lane needs no flag)
  --print             Print the launch command instead of running it
  --rearm-roles       Re-arm the role panes of this worker's restored window and
                      launch nothing (no launch flag or extra prompt;
                      --ignore-budget still applies)
  --exec              Relaunch in this pane: exec the launch instead of typing it
                      (the tmux-remux restore command)
  --ignore-budget     Spend past the quota stop (a human's spend decision)
  --ignore-map        Skip the tier-map model refusals (a human's model call)
  --takeover-line B   Write the launch script for a human-driven TUI on worker branch B and
                      print its path; launches nothing and touches no window or bus
                      (claude or pi only; needs --session-id; model and effort come from the bus;
                      refuses --exec, --print, --fresh, --chrome, --rearm-roles,
                      --ignore-budget, --agent, --model, --effort, --protocol)
  --session-id UUID   The engine session --takeover-line continues
  --crew ID           Look the target up in this crew's log (default: $CREW_ID, else the repo's crews)
  [extra prompt...]   Words appended to the carried task body for this run

  cd .dispatch-wt/feat-42-fix-the-roster-column && dispatch resume
  dispatch resume '#42' --agent pi --model lemonade/Qwen3.8-Flash --effort high
HELP
}

# Only a LEADING --help is the help screen, the #349 first-argument rule that
# keeps `resume` in a title from selecting the subcommand. It sits above every
# read of a worktree, a task doc or the bus, so help works from anywhere.
case "${1:-}" in
--help | -h)
  _resume_help
  exit 0
  ;;
esac

# Unconditional, unlike the advisory hint lib: without it resume must abort,
# never fall back to discovery in the worker's worktree (#539).
wt_git_lib="${WORKTREE_GIT_LIB:-@worktreeGitLib@}"
# shellcheck source=/dev/null
. "$wt_git_lib"

# The --add-dir grant validator, shared with dispatch and permission-check.
grant_check_lib="${GRANT_CHECK_LIB:-@grantCheckLib@}"
# shellcheck source=/dev/null
. "$grant_check_lib"

# Helpers every launcher shares (launcher-common.sh). A run from a checkout, or a
# copy of this script, finds it through LAUNCHER_COMMON_LIB or beside the script.
launcher_common_lib="${LAUNCHER_COMMON_LIB:-@launcherCommonLib@}"
# replaceStrings rewrites the token on both sides of an equality check, so a
# string compare against the placeholder always matches after bake.
if [ ! -f "$launcher_common_lib" ]; then
  launcher_common_lib="$(dirname -- "${BASH_SOURCE[0]}")/launcher-common.sh"
fi
# shellcheck source=/dev/null
. "$launcher_common_lib"

# The localModels lane helpers (_pi_subagent_lane_env on the pi relaunch).
# shellcheck source=/dev/null
. "${LOCAL_MODELS_LIB:-@localModelsLib@}"

# Which side of a --host dispatch this process is on (a --host launch delivered
# DISPATCH_TMUX_SESSION), derived once through the shared library as dispatch.sh does.
wire_side="$(_wire_side)"

# Baked values the shared helpers read, kept in this file because
# launcher-common.sh carries no build-time token: the settings and model
# resolvers (each env-overridable at call time) and the protocol revision this build
# stamped.
# shellcheck disable=SC2034
dispatch_config_default="@dispatchConfig@"
# shellcheck disable=SC2034
model_resolve_bin="${MODEL_RESOLVE_BIN:-@modelResolve@}"
# shellcheck disable=SC2034
stamped_rev="@protocolRev@"

# Worker-only plugin disablement is shared with dispatch.  It is a separate
# --settings layer; the Nix wrapper merges it into its overlay (Claude itself
# keeps only the last --settings).
claude_worker_settings_lib="${CLAUDE_WORKER_SETTINGS_LIB:-@claudeWorkerSettingsLib@}"
# replaceStrings rewrites the token on both sides of an equality check, so a
# string compare against the placeholder always matches after bake.
if [ ! -f "$claude_worker_settings_lib" ]; then
  claude_worker_settings_lib="$(dirname -- "${BASH_SOURCE[0]}")/claude-worker-settings.sh"
fi
# shellcheck source=/dev/null
. "$claude_worker_settings_lib"

# The agent-browser config every worker launch pins, so a worker never reads one
# from the repo under work or the owner's home.
agent_browser_worker_config="${AGENT_BROWSER_WORKER_CONFIG:-@agentBrowserWorkerConfig@}"
# replaceStrings rewrites the token on both sides of an equality check, so a
# string compare against the placeholder always matches after bake.
if [ ! -f "$agent_browser_worker_config" ]; then
  agent_browser_worker_config="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)/agent-browser-worker.json"
fi

# #936: @launcherRuntimePath@, substituted by flake.nix's launcherPath, is this
# script's own pinned tool PATH — the store dirs its preamble prepends.
# engine_path (launcher-common.sh) reads it and prints the caller's PATH with exactly those dirs
# dropped, every other entry in order; the window creation below runs the tmux
# client under it, because tmux builds a new window's PATH from the client that
# opens it. A raw run from a checkout leaves the placeholder literal and leaves
# PATH untouched.
_launcher_runtime_path='@launcherRuntimePath@'
# _resume_remote <branch> <host> <crew> — a remote:true row's worker lives on
# <host>: its own dispatch resume runs there, against its own bus and tmux,
# with every resume argument but the target. The host name keys settings,
# which alone give the ssh target.
_resume_remote() {
  local rc=0 ssh session
  local -a rest=("${resume_args[@]:0:target_at}" "${resume_args[@]:target_at+1}")
  [ -z "$chrome" ] || {
    echo "dispatch resume: --chrome is not carried to a remote resume — $1 runs on $2; re-dispatch it with dispatch --host $2 --chrome" >&2
    exit 1
  }
  session="$(_remote_target_session "$3")" || exit 1
  crew remote-run --host "$2" --env "CREW_ID=$3" --env "DISPATCH_TMUX_SESSION=$session" -- \
    dispatch resume "$1" ${rest[@]+"${rest[@]}"} || rc=$?
  [ "$rc" -eq 0 ] || exit "$rc"
  ssh="$("${DISPATCH_CONFIG_BIN:-$dispatch_config_default}" | jq -r --arg h "$2" '.hosts[$h].ssh // empty')"
  _remote_window "$ssh" "$3" "$(_remote_worker_session "$2" "$3" "$1" "$session")"
  exit 0
}

# _resolve_target_worktree <target> — resolve a target to its worktree
# and cd there, so the cwd-bound path below runs unchanged (its record-mismatch
# refusals included). The branch comes from the dispatcher's own bus rows
# (`crew resolve-target`) and the worktree from the dispatcher-written record
# whose crew dir and branch both match — never from git state in a worktree or
# the worker's env.
_resolve_target_worktree() {
  local target="$1" row err rc=0 t_branch t_crew host here common cdir rec rec_wt where_out alive stamped p_path p_cmd p_role p_branch
  local -a hits=()
  git rev-parse --git-common-dir >/dev/null 2>&1 || {
    echo "dispatch resume: '$target' needs the repo's crew bus — run from inside the repository (any worktree)" >&2
    exit 1
  }
  # #633: a worker's own .git must not pick the row, and so the host.
  _wt_trusted_cwd "$(git rev-parse --path-format=absolute --git-common-dir)" || exit 1
  err="$(mktemp)"
  row="$(crew resolve-target "$target" ${_lookup_crew:+--crew "$_lookup_crew"} 2>"$err")" || rc=$?
  # $CREW_ID alone must not hide another crew's worker: retry unscoped.
  if [ "$rc" -eq 1 ] && [ -z "$crew_flag" ] && [ -n "$_lookup_crew" ]; then
    rc=0
    row="$(crew resolve-target "$target" 2>"$err")" || rc=$?
  fi
  if [ "$rc" -ne 0 ]; then
    row="$(cat "$err")"
    rm -f "$err"
    echo "dispatch resume: ${row#crew: resolve-target: }" >&2
    exit 1
  fi
  rm -f "$err"
  # cut, not read: tab is IFS whitespace, so an empty host or codename would
  # collapse and shift the fields.
  t_branch="$(cut -f1 <<<"$row")"
  host="$(cut -f3 <<<"$row")"
  t_crew="$(cut -f4 <<<"$row")"
  if [ "$(cut -f5 <<<"$row")" = 1 ]; then
    [ -z "$takeover_line" ] || {
      echo "dispatch resume: --takeover-line runs on the worker's own host; $t_branch is a remote worker" >&2
      exit 1
    }
    _resume_remote "$t_branch" "$host" "$t_crew"
  fi
  here="${HOSTNAME:-$(uname -n)}"
  if [ -n "$host" ] && [ "$host" != "$here" ]; then
    echo "dispatch resume: $t_branch was dispatched on host '$host' (this is '$here') — its worktree and session transcript live there; run dispatch resume on $host" >&2
    exit 1
  fi
  alive=""
  if where_out="$(crew where "$t_branch" ${t_crew:+--crew "$t_crew"} 2>/dev/null)"; then
    alive=1
  fi
  common="$(git rev-parse --path-format=absolute --git-common-dir)"
  cdir="$(realpath -m -- "$common/crew")"
  for rec in "${XDG_DATA_HOME:-$HOME/.local/share}"/crew/worktrees/*; do
    [ -f "$rec" ] && [ ! -L "$rec" ] || continue
    mapfile -t _rl <"$rec"
    [ "${_rl[1]:-}" = "$cdir" ] && [ "${_rl[2]:-}" = "$t_branch" ] && [ -d "${_rl[0]:-}" ] || continue
    hits+=("${_rl[0]}")
  done
  if [ "${#hits[@]}" -eq 0 ]; then
    echo "dispatch resume: no dispatcher record of a worktree for $t_branch on this host — re-dispatch the task onto its branch; the worktree carries over" >&2
    exit 1
  fi
  if [ "${#hits[@]}" -gt 1 ]; then
    echo "dispatch resume: $t_branch has several recorded worktrees (${hits[*]}) — cd into the one to resume" >&2
    exit 1
  fi
  rec_wt="${hits[0]}"
  if [ -n "$alive" ] && [ -z "$takeover_line" ]; then
    # tmux-remux restores this worker's own window, which `crew where` still
    # sees. Proceed only when that window vouches for itself: every pane stamped
    # with the branch sits at the recorded worktree, and no lead pane runs an
    # engine. No @crew_dir filter, so the same branch name in another repo's
    # window fails closed. Role panes may run engines: tmux-og relaunches them.
    stamped=""
    while IFS=$'\x1f' read -r _ _ p_path p_cmd _ p_role p_branch p_pid p_sup; do
      [ "$p_branch" = "$t_branch" ] || continue
      stamped=1
      if [ "$p_path" != "$rec_wt" ]; then
        stamped=""
        break
      fi
      if [ -z "$rearm_roles" ] && { [ -z "$p_role" ] || [ "$p_role" = lead ]; } && crew engine-cmd "$p_cmd" "$p_pid" "$p_sup" 2>/dev/null; then
        stamped=""
        break
      fi
    done <<PANES
$(tmux list-panes -a -F '#{window_id}'$'\x1f''#{pane_id}'$'\x1f''#{pane_current_path}'$'\x1f''#{pane_current_command}'$'\x1f''#{@crew_name}'$'\x1f''#{@crew_role}'$'\x1f''#{@crew_branch}'$'\x1f''#{pane_pid}'$'\x1f''#{@crew_sup}' 2>/dev/null || true)
PANES
    if [ -z "$stamped" ]; then
      echo "dispatch resume: $t_branch is still alive — $where_out" >&2
      exit 1
    fi
  fi
  cd -- "$rec_wt" || exit 1
}

# The shape of an engine session id; the lead record is checked against it too.
_uuid_re='^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'

fresh=""
do_print=""
rearm_roles=""
exec_inplace=""
ignore_budget=""
ignore_map=""
agent_flag=""
model_flag=""
effort_flag=""
protocol_flag=""
mcp_flag_val=""
chrome=""
pane_flag=""
takeover_line=""
session_id=""
crew_flag=""
extra=""
target=""
positional=()
# A routed resume forwards these, minus the target at index target_at.
resume_args=("$@")
target_at=""

while [ $# -gt 0 ]; do
  case "$1" in
  --agent)
    agent_flag="${2:-}"
    [ -n "$agent_flag" ] || {
      usage
      exit 1
    }
    shift 2
    ;;
  --model)
    model_flag="${2:-}"
    [ -n "$model_flag" ] || {
      usage
      exit 1
    }
    shift 2
    ;;
  --effort)
    effort_flag="${2:-}"
    [ -n "$effort_flag" ] || {
      usage
      exit 1
    }
    shift 2
    ;;
  --protocol)
    protocol_flag="${2:-}"
    case "$protocol_flag" in
    light | full) ;;
    *)
      echo "dispatch resume: --protocol must be light or full (got '$protocol_flag')" >&2
      exit 1
      ;;
    esac
    shift 2
    ;;
  --mcp)
    mcp_flag_val="${2:-}"
    [ -n "$mcp_flag_val" ] || {
      usage
      exit 1
    }
    shift 2
    ;;
  --chrome)
    chrome=1
    shift
    ;;
  --fresh)
    fresh=1
    shift
    ;;
  --pane)
    pane_flag=1
    shift
    ;;
  --print)
    do_print=1
    shift
    ;;
  --rearm-roles)
    rearm_roles=1
    shift
    ;;
  --exec)
    exec_inplace=1
    shift
    ;;
  --ignore-budget)
    ignore_budget=1
    shift
    ;;
  --ignore-map)
    ignore_map=1
    shift
    ;;
  --takeover-line)
    takeover_line="${2:-}"
    [ -n "$takeover_line" ] || {
      usage
      exit 1
    }
    shift 2
    ;;
  --session-id)
    session_id="${2:-}"
    [ -n "$session_id" ] || {
      usage
      exit 1
    }
    shift 2
    ;;
  --crew)
    crew_flag="${2:-}"
    [ -n "$crew_flag" ] || {
      usage
      exit 1
    }
    shift 2
    ;;
  -*)
    usage
    exit 1
    ;;
  *)
    [ -n "$target_at" ] || target_at=$((${#resume_args[@]} - $#))
    positional+=("$1")
    shift
    ;;
  esac
done

# --takeover-line is the supervisor's one-shot: it names the worker by branch,
# carries the session it hands over, and combines with no other launch mode.
if [ -n "$takeover_line" ]; then
  if [ -n "$exec_inplace$do_print$rearm_roles$fresh$chrome$pane_flag$ignore_budget$agent_flag$model_flag$effort_flag$protocol_flag" ] || [ "${#positional[@]}" -gt 0 ]; then
    echo "dispatch resume: --takeover-line does not combine with --exec, --print, --fresh, --chrome, --pane, --rearm-roles, --ignore-budget, --agent, --model, --effort, --protocol or extra words" >&2
    exit 1
  fi
  _sup_session_id_any "$session_id" || {
    echo "dispatch resume: --takeover-line needs --session-id <session id>" >&2
    exit 1
  }
  target="$takeover_line"
elif [ -n "$session_id" ]; then
  echo "dispatch resume: --session-id is only valid with --takeover-line" >&2
  exit 1
fi

# --exec is the tmux-remux restore command, exec-only from the restore shell, so
# there resume is the pane's root process and the pane dies with it.
# remain-on-exit keeps a refusal's message readable there; the exec turns it
# back off. A human typing --exec in a live shell gets neither: the pane's pid
# is then the shell's, and the option would outlive the refusal.
exec_root=""
if [ -n "$exec_inplace" ]; then
  if [ -n "$do_print$rearm_roles" ]; then
    usage
    exit 1
  fi
  if ! [[ ${TMUX_PANE:-} =~ ^%[0-9]+$ ]]; then
    echo "dispatch resume: --exec relaunches in its own tmux pane, but TMUX_PANE is '${TMUX_PANE:-}', not a pane id" >&2
    exit 1
  fi
  if [ "$(tmux display-message -p -t "$TMUX_PANE" '#{pane_pid}' 2>/dev/null)" = "$$" ]; then
    exec_root=1
    tmux set-option -p -t "$TMUX_PANE" remain-on-exit on 2>/dev/null || true
  fi
fi

# Remote mode: a dispatcher on another host asked for this worker's window in
# the named session, possibly shared with windows that are not this crew's. The
# value becomes a tmux target, so its shape is fixed.
if [ "$wire_side" = remote ] && ! _remote_session_ok "$DISPATCH_TMUX_SESSION"; then
  echo "dispatch resume: DISPATCH_TMUX_SESSION must match ^[A-Za-z0-9_][A-Za-z0-9_-]*\$ (got '$DISPATCH_TMUX_SESSION')" >&2
  exit 1
fi

# An optional leading target — `#N`/N, a Linear id, `worker:<branch>#<session>`,
# a branch or a codename — lets this run from anywhere. A word of those shapes
# is always a target; any other word is one only when the bus knows it (or it
# is ambiguous), so an extra prompt such as "continue" keeps working.
# #993: the bare-word probe and _resolve_target_worktree read the bus under the
# discovered common dir, which a planted commondir redirects.
if [ "${#positional[@]}" -gt 0 ] && _r_common="$(git rev-parse --path-format=absolute --git-common-dir 2>/dev/null)"; then
  _wt_cfg_commondir "$_r_common" || exit 1
fi
# The crew narrows the lookup only: the record and crew-dir checks still decide.
_lookup_crew="${crew_flag:-${CREW_ID:-}}"
if [ "${#positional[@]}" -gt 0 ]; then
  _first="${positional[0]}"
  if [[ $_first =~ ^#?[0-9]+$ || $_first =~ ^[A-Za-z]+-[0-9]+$ || $_first == */* || $_first == worker:* ]]; then
    target="$_first"
  else
    _rc=0
    crew resolve-target "$_first" ${_lookup_crew:+--crew "$_lookup_crew"} >/dev/null 2>&1 || _rc=$?
    if [ "$_rc" -eq 1 ] && [ -z "$crew_flag" ] && [ -n "$_lookup_crew" ]; then
      _rc=0
      crew resolve-target "$_first" >/dev/null 2>&1 || _rc=$?
    fi
    [ "$_rc" -eq 1 ] || target="$_first"
  fi
  if [ -n "$target" ]; then
    positional=("${positional[@]:1}")
  fi
fi
extra="${positional[*]}"

if [ -n "$rearm_roles" ] && [ -n "$fresh$do_print$ignore_map$agent_flag$model_flag$effort_flag$protocol_flag$mcp_flag_val$chrome$pane_flag$extra" ]; then
  usage
  exit 1
fi

if [ -n "$protocol_flag" ]; then
  if [ -n "${CREW_WORKER_ID:-}" ] || [ -n "${CREW_ROLE_ID:-}" ] ||
    { [ -n "${TMUX_PANE:-}" ] && [ -n "$(tmux display-message -p -t "$TMUX_PANE" '#{@crew_branch}' 2>/dev/null)" ]; }; then
    echo "dispatch resume: --protocol is dispatcher-only — a worker or role pane cannot change its own protocol" >&2
    exit 1
  fi
fi

if [ -n "$target" ]; then
  _resolve_target_worktree "$target"
fi

git rev-parse --git-common-dir >/dev/null 2>&1 || {
  echo "dispatch resume: not in a git repository" >&2
  exit 1
}

wt_path="$(git rev-parse --show-toplevel)"
task_doc="$wt_path/WORKER_TASK.md"

# Task document first: the overwhelmingly common mistake is running this from
# the main checkout, which has no WORKER_TASK.md, and "not a worker's worktree"
# says more there than "primary worktree" would.
[ -f "$task_doc" ] || {
  echo "dispatch resume: no WORKER_TASK.md in $wt_path — this is not a dispatched worker's worktree. To start a new worker, use 'dispatch <tier> <model> --effort <e> <title>'." >&2
  exit 1
}

# Then the primary worktree, which catches the remaining case: a stray
# WORKER_TASK.md in the main checkout must not make this look legitimate. A
# worker there would run in the main checkout, which dispatch.sh refuses on its
# own resume path for the same reason.
# awk reads to EOF on purpose — an early exit SIGPIPEs git under pipefail.
primary_wt="$(git worktree list --porcelain | awk '/^worktree /{if (!p) p=$2} END{print p}')"
if [ "$wt_path" = "$primary_wt" ]; then
  echo "dispatch resume: $wt_path is the primary worktree — a worker must not run in the main checkout. cd into the worker's worktree and retry." >&2
  exit 1
fi

branch="$(git branch --show-current)"
[ -n "$branch" ] || {
  echo "dispatch resume: detached HEAD — a worker resumes onto its own branch. Check the branch out and retry." >&2
  exit 1
}

# The task header and the branch name are worker-writable, and the launch script
# they end up in runs as the operator, outside the engine's permission layer
# (#470). Each must be a single plain word before it is spliced in; the launch
# line %q-quotes them again.
_id_re='^[A-Za-z0-9][A-Za-z0-9._-]*$'
_branch_re='^[A-Za-z0-9][A-Za-z0-9._/@+-]*$'
_model_re='^[A-Za-z0-9][][A-Za-z0-9._/@:=,-]*$'
_roles_re='^[A-Za-z0-9][A-Za-z0-9._-]*(,[A-Za-z0-9][A-Za-z0-9._-]*)*$'
_effort_re='^(low|medium|high|xhigh|max|ultra)$'
_require_safe() { # $1=label $2=value $3=regex
  [[ $2 =~ $3 ]] && return 0
  echo "dispatch resume: refusing to launch: $1 ${2@Q} is not a plain word — a worker-writable value must not reach the launch script unchecked. Fix or re-dispatch this branch." >&2
  exit 1
}

_require_safe "branch name" "$branch" "$_branch_re"

# crew_dir is read by the escalation checks and the lead-session lookup below;
# the directory itself is only created once --print has had its exit.
crew_dir="$(git rev-parse --path-format=absolute --git-common-dir)/crew"

# crew_dir and branch above came through the worktree's gitlink and HEAD, both
# worker-writable, so they are trusted only once they match the record dispatch
# wrote for this worktree (#518).
anchor="$(_worktree_anchor_path "$wt_path")"
if [ -L "$anchor" ] || [ ! -f "$anchor" ]; then
  echo "dispatch resume: no dispatcher record for $wt_path (dispatched before resume anchoring, or not by dispatch) — re-dispatch the task onto its branch; the worktree carries over" >&2
  exit 1
fi
mapfile -t _anchor_lines <"$anchor"
_wt_real="$(realpath -e -- "$wt_path")"
_crew_dir_real="$(realpath -m -- "$crew_dir")"
_gitdir_real="$(realpath -e -- "$(git rev-parse --absolute-git-dir)")"
_anchor_mismatch() { # $1=label $2=discovered $3=recorded
  echo "dispatch resume: this worktree's $1 ($2) does not match the dispatcher's record ($3) — refusing to resume" >&2
  exit 1
}
[ "${_anchor_lines[0]:-}" = "$_wt_real" ] || _anchor_mismatch "worktree path" "$_wt_real" "${_anchor_lines[0]:-}"
[ "${_anchor_lines[1]:-}" = "$_crew_dir_real" ] || _anchor_mismatch "crew dir" "$_crew_dir_real" "${_anchor_lines[1]:-}"
[ "${_anchor_lines[2]:-}" = "$branch" ] || _anchor_mismatch "branch" "$branch" "${_anchor_lines[2]:-}"
[ "${_anchor_lines[3]:-}" = "$_gitdir_real" ] || _anchor_mismatch "git dir" "$_gitdir_real" "${_anchor_lines[3]:-}"

# Anchored crew dir is now trusted; refuse a drifted config before it reaches
# the launch script (#557). Both configs come from the dispatcher record
# (common dir + this worktree's admin dir), so a relative `.git/hooks` compares
# canonically against the baseline and no hook-capable git runs from the
# worker's cwd (#638).
_wt_cfg_guard "${_crew_dir_real%/crew}" || exit 1
_wt_cfg_guard "${_crew_dir_real%/crew}" "${_anchor_lines[3]}" || exit 1

# Header reader. `cut -d' ' -f2-` keeps values containing spaces (title), and
# -m1 pins the first occurrence so a value echoed inside the ## Task body
# cannot shadow the header.
_hdr() { grep -m1 "^$1: " "$task_doc" | cut -d' ' -f2- || true; }

agent="${agent_flag:-$(_hdr engine)}"
model="${model_flag:-$(_hdr model)}"
effort="${effort_flag:-$(_hdr effort)}"
mcp_profile="${mcp_flag_val:-$(_hdr mcp)}"
tier="$(_hdr tier)"
crew_id="$(_hdr crew_id)"
# The header crew id picks the log, so it must match the anchor's; anchors
# written before crew ids were recorded have four lines and only ever named a
# layout-1 crew, so they cannot select a layout-2 log.
[ -z "${_anchor_lines[4]:-}" ] || [ "${_anchor_lines[4]}" = "$crew_id" ] || _anchor_mismatch "crew id" "$crew_id" "${_anchor_lines[4]}"
crew_log="$(_crew_log "$crew_dir" "$crew_id")" || exit 1
# The engine is the newest dispatch or resume row's; the header is worker-writable.
if [ -n "$takeover_line" ]; then
  agent="$(jq -nrR --arg b "$branch" '[inputs | fromjson? | objects | select((.kind == "dispatch" or .kind == "resume") and .branch == $b)] | (.[-1].engine // "" | strings)' "$crew_log" 2>/dev/null)" || agent=""
  case "$agent" in
  claude | pi) ;;
  *)
    echo "dispatch resume: --takeover-line: no dispatcher record of the engine for $branch" >&2
    exit 1
    ;;
  esac
fi
if [ -n "$protocol_flag" ]; then
  protocol="$protocol_flag"
else
  protocol="$(_trusted_recorded_protocol "$crew_log" "$branch" "$crew_dir/tasks/$branch" "$crew_id")"
fi
lead_proto_file="$(_worker_protocol_file "$agent" "$protocol")"
# A layout-2 crew's panes resolve it through XDG_STATE_HOME, which a pane takes
# from the tmux server's env, not this process's.
state_home="$(_crew_state_home "$crew_log" "$crew_dir" "$crew_id")"
state_pin=()
[ -z "$state_home" ] || state_pin=(-e "XDG_STATE_HOME=$state_home")
[ -n "${_anchor_lines[4]:-}" ] || [ "$crew_log" = "$crew_dir/events.jsonl" ] || _anchor_mismatch "crew id" "$crew_id" "a layout-1 crew"
# Stamped at dispatch only when the owning dispatcher is on another host.
dispatcher_host="$(_hdr dispatcher_host)"
[[ -z $dispatcher_host || $dispatcher_host =~ ^[A-Za-z0-9][A-Za-z0-9_-]*$ ]] || dispatcher_host=""
agent_name="$(_hdr agent_name)"
prev_worker_id="$(_hdr worker_id)"
grid_roles="$(_hdr roles)"

# Code Mode is carried from the bus, never the worker-writable header: the
# newest dispatch row for this branch says whether the owner opted this lead in.
code_mode=""
code_mode_dropped=""
code_mode_prev=false
if [ -e "$crew_log" ]; then
  code_mode_prev="$(jq -nrR --arg b "$branch" '[inputs | fromjson? | objects | select(.kind == "dispatch" and .branch == $b)] | (.[-1].code_mode // false)' "$crew_log")" || {
    echo "dispatch resume: could not read $crew_log — treating --code-mode as off" >&2
    code_mode_prev=false
  }
fi
if [ "$code_mode_prev" = true ]; then
  if [ "$agent" = claude ]; then
    code_mode=1
  else
    echo "dispatch resume: dropping --code-mode — the lead now runs $agent" >&2
    code_mode_dropped="resumed on $agent"
  fi
fi

# The advisor is carried from the same bus row. Whether it still pairs with the
# lead model is checked once the model is resolved, below.
advisor=""
if [ -e "$crew_log" ]; then
  advisor="$(jq -nrR --arg b "$branch" '[inputs | fromjson? | objects | select(.kind == "dispatch" and .branch == $b)] | (.[-1].advisor // "")' "$crew_log")" || {
    echo "dispatch resume: could not read $crew_log — dropping --advisor" >&2
    advisor=""
  }
fi
if [ -n "$advisor" ] && [ "$agent" != claude ]; then
  echo "dispatch resume: dropping --advisor ${advisor@Q} — the lead now runs $agent" >&2
  advisor=""
fi
[ -z "$advisor" ] || _require_safe advisor "$advisor" "$_model_re"

# The launch tuple is what makes a resume faithful; without it we would be
# guessing at a model and effort the first dispatch already decided.
missing=""
[ -n "$agent" ] || missing="${missing:+$missing }engine"
[ -n "$model" ] || missing="${missing:+$missing }model"
[ -n "$effort" ] || missing="${missing:+$missing }effort"
[ -n "$crew_id" ] || missing="${missing:+$missing }crew_id"
[ -n "$tier" ] || missing="${missing:+$missing }tier"
[ -z "$missing" ] || {
  echo "dispatch resume: $task_doc header is missing: $missing — pass --agent/--model/--effort explicitly, or re-dispatch this branch." >&2
  exit 1
}

case "$agent" in
claude | codex | grok | cursor | pi | agy) ;;
*)
  echo "dispatch resume: unknown engine '$agent' in the task header — pass --agent claude|codex|grok|pi|agy" >&2
  exit 1
  ;;
esac
_canon_parsed_engine agent "dispatch resume"

case "$tier" in
trivial | standard | deep) ;;
*)
  echo "dispatch resume: unknown tier '$tier' in the task header — expected trivial, standard or deep" >&2
  exit 1
  ;;
esac

_require_safe crew_id "$crew_id" "$_id_re"
[ -z "$agent_name" ] || _require_safe agent_name "$agent_name" "$_id_re"
[ -z "$grid_roles" ] || _require_safe roles "$grid_roles" "$_roles_re"
# An explicit --model @class resolves once the settings load, below; the header
# is worker-writable, so a sigil read from it is refused here like any odd value.
[[ -n $model_flag && $model == @* ]] || _require_safe model "$model" "$_model_re"
_require_safe effort "$effort" "$_effort_re"

# Lane and engine come from crew-log rows; the header is worker-writable.
# dispatched_lane is the newest dispatch row's. run_lane and run_engine are the
# newest dispatch or resume row's, the last run's.
lane=pane
run_lane=pane
dispatched_lane=pane
run_engine=""
if [ -z "$takeover_line$rearm_roles" ] && [ -e "$crew_log" ]; then
  lanes="$(jq -nrR --arg b "$branch" 'def lane: if (.[-1].lane // "") == "headless" then "headless" else "pane" end; [inputs | fromjson? | objects | select((.kind == "dispatch" or .kind == "resume") and .branch == $b)] | ([.[] | select(.kind == "dispatch")] | lane), lane, (.[-1].engine // "" | strings)' "$crew_log" 2>/dev/null)" || {
    echo "dispatch resume: could not read $crew_log — cannot tell this worker's lane" >&2
    exit 1
  }
  { IFS= read -r dispatched_lane && IFS= read -r run_lane && IFS= read -r run_engine; } <<<"$lanes" || true
  run_engine="$(canonical_engine "$run_engine")"
  if [ "$dispatched_lane" = headless ] && [ -z "$agent_flag" ] && [ "$agent" != "$run_engine" ]; then
    echo "dispatch resume: WORKER_TASK.md says engine $agent but the dispatcher's record says ${run_engine:-no engine} — refusing; pass --agent to change engines" >&2
    exit 1
  fi
  if [ "$dispatched_lane" = headless ] && [ -z "$pane_flag" ]; then
    if _sup_headless_engine "$agent"; then
      lane=headless
    else
      echo "dispatch resume: $agent has no headless lane — resuming on the pane lane" >&2
    fi
  fi
fi
# dispatch --headless refuses all three; a carried one cannot ride a headless resume.
if [ "$lane" = headless ]; then
  if [ -n "$chrome" ]; then
    echo "dispatch resume: --chrome is not with a headless worker — pass --pane to resume it on the pane lane" >&2
    exit 1
  fi
  if [ -n "$code_mode" ]; then
    echo "dispatch resume: dropping --code-mode — the lead resumes headless" >&2
    code_mode=""
    code_mode_dropped="resumed headless"
  fi
  if [ -n "$advisor" ]; then
    echo "dispatch resume: dropping --advisor ${advisor@Q} — the lead resumes headless" >&2
    advisor=""
  fi
fi

# _sup_read — set sup_state, sup_engine and sup_session_id from crew sup
# session, which reads session.json's shape-checked fields.
sup_state=""
sup_engine=""
sup_session_id=""
_sup_read() {
  local info fields
  if ! info="$(crew sup session --crew "$crew_id" "worker:$branch")" ||
    ! fields="$(jq -er '(.state // ""), (.engine // ""), (.session_id // "")' <<<"$info" 2>/dev/null)"; then
    echo "dispatch resume: crew sup session failed for worker:$branch — refusing to resume it" >&2
    exit 1
  fi
  { IFS= read -r sup_state && IFS= read -r sup_engine && IFS= read -r sup_session_id; } <<<"$fields" || true
  _sup_session_id_ok "$sup_engine" "$sup_session_id" || sup_session_id=""
}

# --pane drops one headless worker back to the pane lane. A take-over TUI holds
# the session and hands it back itself, and a stopping supervisor is already
# leaving, so neither is drained here.
if [ -n "$pane_flag" ]; then
  if [ "$dispatched_lane" != headless ]; then
    echo "dispatch resume: --pane is for a headless worker; $branch was dispatched on the pane lane — run dispatch resume without --pane" >&2
    exit 1
  fi
  _sup_read
  case "$sup_state" in
  takeover)
    echo "dispatch resume --pane: takeover open on worker:$branch — close the take-over window first (it hands back), then retry" >&2
    exit 1
    ;;
  stopping)
    echo "dispatch resume --pane: supervisor stopping — retry once it has exited" >&2
    exit 1
    ;;
  esac
fi

_resolve_dir PROTOCOL_DIR DISPATCHER_PROTOCOL_DIR "@protocolDir@" "dispatch resume"

# Harness skill directory for pi workers; see pi_skill_args (launcher-common.sh) and the
# matching block in dispatch.sh.
_resolve_dir SKILLS_DIR DISPATCHER_SKILLS_DIR "@skillsDir@" "dispatch resume"

# Reviewer and critic markdown directories, handed to the launched session
# explicitly (write_launch_script) so it never reads a stale export left in the
# tmux server's environment.
_resolve_dir REVIEWERS_DIR DISPATCHER_REVIEWERS_DIR "@reviewersDir@" "dispatch resume"
_resolve_dir CRITICS_DIR DISPATCHER_CRITICS_DIR "@criticsDir@" "dispatch resume"
# The pinned `subagent` extension and generated agent roster pi leads load.
_resolve_dir PI_DIR DISPATCHER_PI_DIR "@piDir@" "dispatch resume"

# _settings_load, _glob_match, _exact_match, _model_class, _class_item,
# _class_sigil and _escalation_hop live in launcher-common.sh, which holds their
# contracts: the settings come from dispatch-config, the escalation rules from
# defaults.json, an @class item's class from model-resolve over the catalog and
# class-state caches below (read by those helpers, not here).
# shellcheck disable=SC2034
model_catalog="${XDG_DATA_HOME:-$HOME/.local/share}/crew/model-catalog.json"
# shellcheck disable=SC2034
model_class_state="${XDG_DATA_HOME:-$HOME/.local/share}/crew/model-class-state.json"
mapfile -t required_protocol_files < <({
  printf '%s\n' WORKER_PROTOCOL.md EVIDENCE_REVIEW.md
  if [ "$protocol" = light ]; then
    printf '%s\n' "$lead_proto_file"
    [ -z "$grid_roles" ] || _worker_protocol_files "$agent" | sed -n '/^WORKER_GRID/p'
  else
    _worker_protocol_files "$agent"
  fi
} | awk '!seen[$0]++')
_require_protocol_files "$PROTOCOL_DIR" "dispatch resume" "${required_protocol_files[@]}"
_check_protocol_rev "$PROTOCOL_DIR" "dispatch resume"
_settings_load

# --model @class (D6) resolves as dispatch's positional sigil does, once. The
# launch, the resume row, the escalation check and the precheck all see that
# resolved id; the precheck gets the sigil only through DISPATCH_CLASS_SIGIL,
# for dispatch's class admission and refusal text, so a class-state write
# between the two can never make the checked id differ from the launched one.
model_sigil=""
if [[ -n $model_flag && $model == @* ]]; then
  model_sigil="$model"
  model="$(_class_sigil "$agent" "$tier" "$model_sigil")" || exit 1
  _require_safe model "$model" "$_model_re"
fi

if [ -n "$advisor" ]; then
  advisor_refusal="$(advisor_pair_refusal "$model" "$advisor")"
  if [ -n "$advisor_refusal" ]; then
    echo "dispatch resume: dropping --advisor ${advisor@Q} — ${advisor_refusal#dispatch: }" >&2
    advisor=""
  fi
fi

# mcp is the one gate the precheck below cannot make: passing --mcp there would
# have dispatch resolve and validate the config files too, which this script
# must do anyway to build the launch flags.
if [ -n "$mcp_profile" ]; then
  # shellcheck disable=SC2154 # set by _settings_load (launcher-common.sh)
  mcp_profile="$(mcp_worker_optins "dispatch resume" "$settings" "$agent" "$mcp_profile")" || exit 1
fi

profile="$(jq -r '.profile // "personal"' <<<"$settings")"

mcp_arg=""
if [[ ,$mcp_profile, == *,analytics,* ]]; then
  mcp_file="$HOME/.config/claude-code/mcp-posthog.json"
  [ -f "$mcp_file" ] || {
    echo "dispatch resume: mcp analytics config not found at $mcp_file" >&2
    exit 1
  }
  mcp_arg="--mcp-config $mcp_file"
fi
mcp_args="$(mcp_worker_launch_args "dispatch resume" "$settings" "$agent" "$mcp_profile")" || exit 1

xreview_mcp=""
if [ "$profile" = work ] && [ "$agent" = claude ] && [ "$tier" = deep ]; then
  xreview_mcp="--mcp-config $HOME/.config/claude-code/mcp-codex.json"
fi

# Fail closed: an empty PI_CODING_AGENT_DIR falls back to ~/.pi/agent,
# so a broken seeder must abort before the worker ever launches against it.
# Sets quoted_pi_dir and q_pi_ext for the pi launch line.
_pi_agent_setup() {
  local pi_agent_dir pi_subagent_ext
  pi_agent_dir="$(crew pi-agent-dir)" || pi_agent_dir=""
  case "$pi_agent_dir" in
  /*) [ -d "$pi_agent_dir" ] || pi_agent_dir="" ;;
  *) pi_agent_dir="" ;;
  esac
  [ -n "$pi_agent_dir" ] || {
    echo "dispatch resume: could not seed the pi worker agent dir (crew pi-agent-dir) — refusing to launch pi against ~/.pi/agent" >&2
    exit 1
  }
  printf -v quoted_pi_dir '%q' "$pi_agent_dir"
  pi_subagent_ext="$PI_DIR/extensions/subagent/index.ts"
  if [ ! -f "$pi_subagent_ext" ]; then
    echo "dispatch resume: pi subagent extension missing: $pi_subagent_ext — set DISPATCHER_PI_DIR to an adapters/pi checkout or rebuild" >&2
    exit 1
  fi
  printf -v q_pi_ext '%q' "$pi_subagent_ext"
}

# _takeover_pi_bin — print the stock pi binary. The PATH `pi` is a wrapper that
# injects the worker flags and execs Pi-Bolt (its `bin=` line names pi-bolt and
# is skipped here; today only outside CREW_WORKER_ID, so a human's own launch);
# a human's TUI needs neither, so this returns the stock binary the wrapper
# names, either on a `bin=/…/bin/pi` line or in an `exec -a pi /…/bin/pi "$@"`
# passthrough. A wrapper naming no stock binary, or two different ones, is
# refused, not taken over.
_takeover_pi_bin() {
  local pi_path line found="" cand
  pi_path="$(command -v pi)" || {
    echo "dispatch resume: --takeover-line: pi is not on PATH" >&2
    return 1
  }
  if [ "$(head -c2 -- "$pi_path")" != '#!' ]; then
    printf '%s\n' "$pi_path"
    return 0
  fi
  while IFS= read -r line || [ -n "$line" ]; do
    [[ $line == *pi-bolt* ]] && continue
    if [[ $line =~ ^[[:space:]]*bin=(/[^[:space:]]+/bin/pi)[[:space:]]*$ ]] ||
      [[ $line =~ ^[[:space:]]*exec[[:space:]]+-a[[:space:]]+pi[[:space:]]+(/[^[:space:]]+/bin/pi)[[:space:]] ]]; then
      cand="${BASH_REMATCH[1]}"
      if [ -n "$found" ] && [ "$found" != "$cand" ]; then
        found=""
        break
      fi
      found="$cand"
    fi
  done <"$pi_path"
  if [ -z "$found" ] || [ ! -x "$found" ]; then
    echo "dispatch resume: --takeover-line: cannot find the real pi binary behind $pi_path" >&2
    return 1
  fi
  printf '%s\n' "$found"
}

# _l9_engine_line <with_ids 0|1> <cont> <sid_flag> <prompt> [<pi_bin>] [<sup>] — set
# launch_cmd for the claude or pi lead. with_ids=0 is a launch that carries no
# worker or crew id and no advisor.
# <sid_flag> is a ready ` --session-id <id>` or empty; an empty <prompt> adds no
# positional. A <sup> prefix (`crew sup run … -- `) goes right before the engine
# binary, and a claude lead under it gets the headless args (deny rules and the
# repo instructions from the recorded branched_from commit, appended to the protocol file).
_l9_engine_line() {
  local with_ids="$1" cont="$2" sid_flag="$3" prompt="$4" pi_bin="${5:-pi}" sup="${6:-}" ids="" prompt_arg="" advisor_arg="" headless_args="" system_prompt_file
  system_prompt_file="$PROTOCOL_DIR/$(_worker_protocol_file claude "$protocol")"
  if [ "$with_ids" = 1 ]; then
    ids="CREW_WORKER_ID=$q_worker_id CREW_ID=$q_crew_id "
  fi
  if [ -n "$prompt" ]; then
    prompt_arg=" '$prompt'"
  fi
  if [ "$agent" = pi ]; then
    launch_cmd="GIT_EDITOR=true GIT_SEQUENCE_EDITOR=: $(worker_browser_env "$branch" "$wt_path" "$agent_browser_worker_config")${tmux_env}${ids}PI_CODING_AGENT_DIR=$quoted_pi_dir $(_pi_subagent_lane_env "$model")$(_local_review_env "$settings" "$model")$sup$pi_bin $cont --name $q_agent_name --model $q_model --thinking $(_local_thinking "$settings" "$model" "$effort")$sid_flag --append-system-prompt $PROTOCOL_DIR/$(_worker_protocol_file pi "$protocol") --no-approve -e $q_pi_ext$(pi_skill_args "$wt_path")$mcp_args$prompt_arg"
    return 0
  fi
  if [ "$with_ids" = 1 ] && [ -n "$advisor" ]; then
    printf -v advisor_arg ' --advisor %q' "$advisor"
  fi
  if [ -n "$sup" ]; then
    headless_claude_args headless_args "$wt_path"
    claude_system_prompt_file system_prompt_file "$(recorded_branched_from "$crew_log" "$branch" "$(_crew_repo)")" "$system_prompt_file" || return 1
  fi
  # Re-passing --append-system-prompt-file matters on a continue: it forces
  # --system-prompt-snapshot off, so the worker protocol is applied fresh rather
  # than replayed from the conversation's recorded prompt.
  launch_cmd="GIT_EDITOR=true GIT_SEQUENCE_EDITOR=: $(worker_browser_env "$branch" "$wt_path" "$agent_browser_worker_config")${tmux_env}${ids}$(claude_lean_env)$(claude_subagent_effort_env "$effort")${sup}claude $cont --name $q_agent_name --model $q_model --effort $q_effort$advisor_arg$sid_flag $mcp_arg$mcp_args $xreview_mcp --settings $(claude_worker_plugin_settings "$settings" "$chrome" "$code_mode" "$(_granted_artifacts_dir "$branch")" "$(worker_tmpdir_path "$wt_path")")$(launch_dir_args claude "$branch")$headless_args --append-system-prompt-file $system_prompt_file --permission-mode auto$(claude_chrome_flag "$chrome")$prompt_arg"
}

# --takeover-line: the supervisor hands a headless lead's session to a human's
# TUI. Nothing below the MCP block runs: no precheck, window, stamp, bus row,
# task-doc rewrite, lead record or protocol-dirs record. Only the launch script
# is written, and its path printed.
if [ -n "$takeover_line" ]; then
  # Headless refuses all three at dispatch, so none can be carried here.
  code_mode=""
  advisor=""
  chrome=""
  # A resume row copies the worker-writable header unless a flag set the value,
  # so only dispatch rows and flag-sourced resume rows of this engine count.
  model="" effort=""
  { IFS= read -r model && IFS= read -r effort; } < <(jq -nrR --arg b "$branch" --arg e "$agent" '[inputs | fromjson? | objects | select((.kind == "dispatch" or .kind == "resume") and .branch == $b and .engine == $e)] | (([.[] | select(.kind == "dispatch" or .model_source == "flag")] | (.[-1].model // "")), ([.[] | select((.effort // "") != "" and (.kind == "dispatch" or .effort_source == "flag"))] | (.[-1].effort // "")))' "$crew_log" 2>/dev/null) || true
  if [ -z "$model" ] || [ -z "$effort" ]; then
    echo "dispatch resume: --takeover-line: no dispatcher record of the model and effort for $branch" >&2
    exit 1
  fi
  _sup_session_id_ok "$agent" "$session_id" || {
    echo "dispatch resume: --takeover-line: session $session_id is not a $agent session id" >&2
    exit 1
  }
  _own_session_transcript "$agent" "$wt_path" "$session_id" >/dev/null || {
    echo "dispatch resume: --takeover-line: session $session_id has no transcript in this worktree's $agent sessions" >&2
    exit 1
  }
  _require_safe model "$model" "$_model_re"
  _require_safe effort "$effort" "$_effort_re"
  # The take-over session is the same worker: it posts as the newest bus row's
  # worker id, so its statuses attach to that session. Read from the bus, never
  # the worker-writable header.
  takeover_worker_id="$(jq -nrR --arg b "$branch" '[inputs | fromjson? | objects | select((.kind == "dispatch" or .kind == "resume") and .branch == $b and (.worker_id // "") != "")] | (.[-1].worker_id // "")' "$crew_log" 2>/dev/null)" || takeover_worker_id=""
  if [[ $takeover_worker_id != "worker:$branch#"* ]]; then
    echo "dispatch resume: --takeover-line: no dispatcher record of the worker id for $branch" >&2
    exit 1
  fi
  _require_safe session "${takeover_worker_id#"worker:$branch#"}" "$_id_re"
  printf -v q_worker_id '%q' "$takeover_worker_id"
  printf -v q_crew_id '%q' "$crew_id"
  printf -v q_agent_name '%q' "$agent_name"
  printf -v q_model '%q' "$model"
  printf -v q_effort '%q' "$effort"
  tmux_env="$(worker_tmux_env "$wt_path")" || exit 1
  tmp_env="$(worker_tmp_env "$wt_path")" || exit 1
  tmux_env+="$tmp_env"
  if [ "$agent" = pi ]; then
    _pi_agent_setup
    pi_bin="$(_takeover_pi_bin)" || exit 1
    _l9_engine_line 1 "" " --session-id $session_id" "" "$pi_bin"
  else
    _l9_engine_line 1 "--resume $session_id" "" ""
  fi
  launch_path=""
  write_launch_script launch_line "$launch_cmd"
  # shellcheck disable=SC2154 # launch_line is set by write_launch_script's nameref
  eval "launch_path=${launch_line#bash }"
  printf '%s\n' "$launch_path"
  exit 0
fi

# Every other pre-scaffold gate is dispatch's, run through its precheck exit
# so there is exactly one copy of the profile, model-shape, effort-ceiling,
# budget and rung rules. `dispatch` resolves from the ambient PATH: it lists
# dispatch-resume in runtimeInputs for the `resume` exec, so naming it in ours
# would be an eval-time cycle.
command -v dispatch >/dev/null 2>&1 || {
  echo "dispatch resume: dispatch is not on PATH — both are installed together by the home-manager module" >&2
  exit 1
}

precheck=(--effort "$effort" --agent "$agent" --crew-id "$crew_id" --protocol "$protocol")
[ -n "$ignore_budget" ] && precheck+=(--ignore-budget)
# dispatch's precheck owns the --chrome refusals and the holder gate.
[ -z "$chrome" ] || precheck+=(--chrome)
if [ -n "$code_mode" ]; then
  if [ -n "$chrome" ]; then
    echo "dispatch resume: --code-mode cannot be combined with --chrome" >&2
    exit 1
  fi
  code_mode_refusal="$(code_mode_optin_refusal)"
  if [ -n "$code_mode_refusal" ]; then
    echo "$code_mode_refusal" >&2
    exit 1
  fi
fi
# The tier↔model pair was adjudicated when this worker was first dispatched;
# only an explicit --model is a fresh choice that deserves re-gating.
# Escalation: if a prior session failed and --model is one rung up, allow it.
if [ -z "$model_flag" ] || [ -n "$ignore_map" ]; then
  precheck+=(--ignore-map)
else
  orig_model="$(sed -n 's/^model: //p' "$wt_path/WORKER_TASK.md" | head -1)"
  if [ -n "$orig_model" ] && [ "$orig_model" != "$model" ]; then
    # The header is worker-writable, so the bus must agree it is what failed.
    bus_failed_model="$(_prior_failed_model "$branch" "$crew_log" "$tier")"
    escalation_baseline=""
    [ "$bus_failed_model" = "$orig_model" ] && escalation_baseline="$(_escalation_hop "$agent" "$tier" "$orig_model" "$model" outOfRow)"
    if [ -n "$escalation_baseline" ] && _prior_failed_escalation_available "$branch" "$crew_log"; then
      precheck+=(--ignore-map)
      escalated_from="$escalation_baseline"
    fi
  fi
fi
if [ -z "$rearm_roles" ]; then
  trial_hdr="$(sed -n '/^$/q; s/^trial: //p' "$task_doc" | head -1)"
  trial_env=""
  if [ -n "$trial_hdr" ]; then
    trial_env="$(jq -ec --arg b "$branch" '. + {branch: $b}' <<<"$trial_hdr")" || {
      echo "dispatch resume: the trial: header in WORKER_TASK.md is not JSON — fix or remove it" >&2
      exit 1
    }
  fi
  env ${trial_env:+DISPATCH_TRIAL="$trial_env"} DISPATCH_CHROME_SELF="$_crew_dir_real"$'\x1f'"$branch" DISPATCH_CLASS_SIGIL="$model_sigil" DISPATCH_PRECHECK=1 dispatch "$tier" "$model" "${precheck[@]}" "resume precheck" || exit 1
fi

# _args_have <argv line> <token>... — true when every token appears in the line
# as whole space-separated words, in the given order.
_args_have() {
  local line=" $1 " tok
  shift
  for tok in "$@"; do
    [[ $line == *" $tok "* ]] || return 1
    line=" ${line#*" $tok "}"
  done
}

# Re-arm the role panes of a restored grid window. tmux-remux brings the panes
# back with @crew_role stamped but no role-watch and no role stall-watch.
# Identity needs no pane env:
# the sender anchors on the pane's @crew_role and the window's stamps. The
# watchers find the bus through git, so they rely on resume's cwd being the
# worktree.
# _stamp_dispatcher_host <window> — @crew_dispatcher_host from the task header.
_stamp_dispatcher_host() {
  if [ -n "$dispatcher_host" ]; then
    tmux set-window-option -t "$1" @crew_dispatcher_host "$dispatcher_host"
  else
    tmux set-window-option -u -t "$1" @crew_dispatcher_host 2>/dev/null || true
  fi
}

_rearm_role_panes() {
  local role_re='^[A-Za-z0-9][A-Za-z0-9._-]*$'
  local bad p role exited cmd path pid sup r_agent delivery line snapshot="" have_ps="" watched stalled
  local -a flags
  [ -f "$rj" ] && [ ! -L "$rj" ] || return 0
  if bad="$(_artifacts_dir_bad "$branch")"; then
    echo "dispatch resume: not re-arming role panes — $bad is a symlink or not a directory" >&2
    return 0
  fi
  while IFS=$'\x1f' read -r p role exited cmd path pid sup; do
    [ -n "$p" ] || continue
    { [ -z "$role" ] || [ "$role" = lead ] || [ "$exited" = 1 ]; } && continue
    # A genuine grid's role panes sit in this worktree. Window ownership rests
    # partly on the worker-writable agent_name header; the pane's own path does not.
    [ "$path" = "$wt_path" ] || continue
    r_agent=""
    [[ $role =~ $role_re ]] && r_agent="$(jq -r --arg r "$role" '.[$r].agent // empty' "$rj" 2>/dev/null || true)"
    case "$r_agent" in
    claude | codex | grok | cursor | pi | agy) ;;
    *)
      echo "dispatch resume: role pane $p ($role) has no usable engine in roles.json — not re-armed" >&2
      continue
      ;;
    esac
    r_agent="$(canonical_engine "$r_agent")"
    if ! crew engine-cmd "$cmd" "$pid" "$sup" 2>/dev/null; then
      # A bare shell: let the lead's died-role path respawn it through --spawn-role.
      tmux set-option -p -t "$p" @crew_exited 1 2>/dev/null || true
      tmux set-option -p -t "$p" @crew_state exited 2>/dev/null || true
      echo "dispatch resume: role pane $p ($role) runs no engine — marked exited for the lead to respawn" >&2
      continue
    fi
    delivery=typed
    [ "$r_agent" != grok ] && [ "$r_agent" != agy ] || delivery=pull
    tmux set-option -p -t "$p" @crew_delivery "$delivery" 2>/dev/null || true
    if [ -z "$have_ps" ]; then
      # -ww: procps truncates args to $COLUMNS otherwise
      if ! snapshot="$(ps -ww -A -o args= 2>/dev/null)"; then
        echo "dispatch resume: ps failed — not re-arming role panes" >&2
        return 0
      fi
      have_ps=1
    fi
    rearmed=$((rearmed + 1))
    watched="" stalled=""
    while IFS= read -r line; do
      _args_have "$line" "role-watch $role" "--pane $p" "--branch $branch" && watched=1
      _args_have "$line" "stall-watch role:$branch:$role" "--pane $p" && stalled=1
    done <<<"$snapshot"
    # Mirrors the launch rule of adapters/core/dispatch.sh watch_role / watch_role_prompts.
    [ -n "$watched" ] || (CREW_ID="$crew_id" nohup crew role-watch "$role" --pane "$p" --engine "$r_agent" --branch "$branch" >/dev/null 2>&1 &)
    [ -z "$stalled" ] || continue
    [ "$r_agent" = claude ] || [ -z "$ignore_budget" ] || continue
    flags=()
    [ -z "$ignore_budget" ] || flags+=(--no-budget)
    (CREW_ID="$crew_id" nohup crew stall-watch "role:$branch:$role" --pane "$p" --engine "$r_agent" "${flags[@]}" >/dev/null 2>&1 &)
  done <<PANES
$(tmux list-panes -t "$win" -F '#{pane_id}'$'\x1f''#{@crew_role}'$'\x1f''#{@crew_exited}'$'\x1f''#{pane_current_command}'$'\x1f''#{pane_current_path}'$'\x1f''#{pane_pid}'$'\x1f''#{@crew_sup}' 2>/dev/null || true)
PANES
}

# Placement. dispatch always opens a fresh window and refuses when anything
# already sits at the worktree — including a pane with an empty @crew_name,
# i.e. a human in a plain shell, which is exactly whoever runs this command.
# Inheriting that would refuse the primary use case, so resume reuses the pane
# that is already there and gives up the anti-stacking refusal in trade.
#
# Keyed on pane_current_path, not the window name: lazytmux renames worker
# windows, so the name dispatch assigned is long gone by now.
rj="$crew_dir/artifacts/$branch/roles.json"
# Role panes _rearm_role_panes handled (watched or already watched).
rearmed=0

# _place_lead [read_sup] — set the pane to launch into (win, pane, pane_cmd,
# pane_pid, pane_sup, win_own, reused) and, for --exec, the caller's own pane
# (exec_*) and another pane running an engine (exec_rival). read_sup=0 ignores
# @crew_sup stamps, so a live supervisor --pane is about to drain is no rival.
_place_lead() {
  local read_sup="${1:-1}" cand_win cand_pane cand_path cand_cmd cand_name cand_role cand_branch cand_pid cand_sup cand_own rival_sup
  win="" pane="" pane_cmd="" pane_pid="" pane_sup="" win_own="" reused=""
  exec_win="" exec_cmd="" exec_pid="" exec_sup="" exec_own="" exec_rival=""
  # A restored grid window also has role panes at the worktree: never launch the
  # lead into one, and prefer this worker's own window (stamped for the branch,
  # or restored with its codename) over a human shell at the same path elsewhere.
  # \x1f, not tab: tab is IFS whitespace, so an empty field would collapse and
  # shift the rest.
  while IFS=$'\x1f' read -r cand_win cand_pane cand_path cand_cmd cand_name cand_role cand_branch cand_pid cand_sup; do
    [ -n "$cand_win" ] || continue
    [ "$cand_path" = "$wt_path" ] || continue
    [ -z "$cand_role" ] || [ "$cand_role" = lead ] || continue
    cand_own=""
    if [ "$cand_branch" = "$branch" ] || { [ -z "$cand_branch" ] && [ "$cand_name" = "$agent_name" ]; }; then
      cand_own=1
    fi
    if [ -n "$exec_inplace" ]; then
      rival_sup="$cand_sup"
      [ "$read_sup" = 1 ] || rival_sup=""
      if [ "$cand_pane" = "$TMUX_PANE" ]; then
        exec_win="$cand_win"
        exec_cmd="$cand_cmd"
        exec_pid="$cand_pid"
        exec_sup="$cand_sup"
        exec_own="$cand_own"
      elif crew engine-cmd "$cand_cmd" "$cand_pid" "$rival_sup" 2>/dev/null; then
        exec_rival="$cand_pane"
      fi
    fi
    if [ -z "$reused" ] || { [ -n "$cand_own" ] && [ -z "$win_own" ]; }; then
      win="$cand_win"
      pane="$cand_pane"
      pane_cmd="$cand_cmd"
      pane_pid="$cand_pid"
      pane_sup="$cand_sup"
      win_own="$cand_own"
      reused=1
    fi
  done <<PANES
$(tmux list-panes -a -F '#{window_id}'$'\x1f''#{pane_id}'$'\x1f''#{pane_current_path}'$'\x1f''#{pane_current_command}'$'\x1f''#{@crew_name}'$'\x1f''#{@crew_role}'$'\x1f''#{@crew_branch}'$'\x1f''#{pane_pid}'$'\x1f''#{@crew_sup}' 2>/dev/null || true)
PANES
}

# _exec_refusals — --exec runs only in the worker's own lead pane, and never
# beside another pane already running an engine.
_exec_refusals() {
  if [ -z "$exec_win" ]; then
    # Not resume's pane to keep open.
    [ -z "$exec_root" ] || tmux set-option -p -t "$TMUX_PANE" remain-on-exit off 2>/dev/null || true
    echo "dispatch resume: --exec runs in the worker's own lead pane at $wt_path" >&2
    exit 1
  fi
  if [ -n "$exec_rival" ]; then
    echo "dispatch resume: $wt_path's pane ($exec_rival) is already running an engine — a worker session is alive there; --exec starts no second lead" >&2
    exit 1
  fi
}

_refuse_bad_protocol_dirs() {
  local bad
  if bad="$(_protocol_dirs_record_bad)"; then
    echo "dispatch resume: $bad is a symlink or the wrong type — refusing to write the protocol-dirs record" >&2
    exit 1
  fi
}

# The EXIT trap once --pane has drained a supervisor, cleared at the launch.
_drained_unlaunched() {
  [ "$1" -eq 0 ] || echo "dispatch resume --pane: the supervisor was drained but nothing was relaunched — rerun: dispatch resume $branch --pane" >&2
}

# --pane, once the gates pass: drain a live supervisor and create the sup dir
# and session.lock a dead supervisor never made (the launch wrapper locks it).
# Runs before placement, which must see the drained supervisor's pane as free;
# the refusals that need no drain run first.
sup_dir=""
if [ -n "$pane_flag" ] && [ -z "$do_print" ]; then
  command -v flock >/dev/null 2>&1 || {
    echo "dispatch resume --pane: flock is not on PATH — the pane launch takes the session lock with it" >&2
    exit 1
  }
  _refuse_bad_protocol_dirs
  if [ -n "$exec_inplace" ]; then
    _place_lead 0
    _exec_refusals
  fi
  case "$sup_state" in
  running | paused)
    crew sup stop --crew "$crew_id" --drain "worker:$branch" || {
      echo "dispatch resume --pane: crew sup stop --drain failed for worker:$branch — launching nothing" >&2
      exit 1
    }
    trap '_drained_unlaunched $?' EXIT
    ;;
  esac
  sup_probe="$(crew sup session --crew "$crew_id" --probe --ensure "worker:$branch")" || exit 1
  sup_dir="$(jq -r '.dir // ""' <<<"$sup_probe" 2>/dev/null)" || sup_dir=""
  [[ $sup_dir == /* ]] || {
    echo "dispatch resume --pane: crew sup session named no sup dir for worker:$branch" >&2
    exit 1
  }
fi

_place_lead
if [ -n "$exec_inplace" ]; then
  _exec_refusals
  win="$exec_win"
  pane="$TMUX_PANE"
  pane_cmd="$exec_cmd"
  pane_pid="$exec_pid"
  pane_sup="$exec_sup"
  win_own="$exec_own"
  reused=1
fi

if [ -n "$rearm_roles" ]; then
  if [ -z "$reused" ] || [ -z "$win_own" ]; then
    echo "dispatch resume: no window of this worker to re-arm at $wt_path — nothing to do" >&2
    exit 1
  fi
  # Same stamps as the full path: tmux-remux does not restore @crew_branch, and
  # crew role-watch refuses a window whose stamp mismatches.
  tmux set-window-option -t "$win" @crew_dir "$crew_dir"
  [ -z "$state_home" ] || tmux set-window-option -t "$win" @crew_state_home "$state_home"
  tmux set-window-option -t "$win" @crew_branch "$branch"
  tmux set-window-option -t "$win" @crew_id "$crew_id"
  tmux set-window-option -t "$win" @crew_repo "$(_repo_name "${crew_dir%/crew}")"
  _stamp_dispatcher_host "$win"
  _rearm_role_panes
  if [ "$rearmed" -gt 0 ]; then
    echo "dispatch resume: re-armed $rearmed role pane(s) in window $win; lead not relaunched"
  else
    echo "dispatch resume: no role panes to re-arm in window $win"
  fi
  exit 0
fi

# Cheap partial guard (#111): refuse a pane that is still running an engine.
# `crew engine-cmd` shares the nix-wrapper-aware matcher local-models.sh's
# _is_engine_cmd carries rather than duplicating it here, and also recognises a
# pane's live headless supervisor by its @crew_sup stamp. Deliberately a pane
# sniff, not the stronger bus-state gate dispatch.sh uses for its own placement
# refusal (dispatch.sh:699-711) — see that gate's own comment for why its
# engine count is only advisory.
if [ -n "$reused" ] && crew engine-cmd "$pane_cmd" "$pane_pid" "$pane_sup" 2>/dev/null; then
  echo "dispatch resume: $wt_path's pane ($pane) is running $pane_cmd — a worker session is already alive there. Attach to it instead of resuming (tmux select-window -t $win), or wait for it to exit/finish first." >&2
  [ -z "$win_own" ] || echo "dispatch resume: if only the role panes of this restored window need their watchers, run: dispatch resume --rearm-roles" >&2
  exit 1
fi

# The probe refuses while a supervisor or take-over TUI holds the session; it
# runs before --print and before anything below writes.
if [ "$lane" = headless ]; then
  _sup_read
  crew sup session --crew "$crew_id" --probe "worker:$branch" >/dev/null || exit 1
fi

# Which engine session is the lead's own. Role panes share this worktree, so
# the engine's "latest session here" (--continue) may be a role's transcript.
# dispatch records the lead in $crew_dir/leads/<branch> as `<engine> <id>`
# (`-` for codex/cursor, whose id cannot be pre-assigned). A dispatch that
# reaches its lead launch always leaves a record, so an absent record means a
# worker dispatched before records existed. Resume never resumes a session it
# cannot attribute to the lead: it relaunches fresh with the reorient note.
# claude and pi read the id from the record. codex continues only by an id in
# the record: `codex resume --last` is the latest session globally, so resuming
# two codex leads back to back hands the second one the first's conversation,
# in the wrong worktree (#940). cursor's --continue stays: it resolves inside
# the cwd's own session bucket, so it cannot leave the worktree.
#   lead_cont   flag(s) after the engine binary that select the session
#   lead_sid    id for --session-id (claude/pi fresh launch; pi resume by id)
#   lead_record id to write to the record once the launch is committed to
lead_rec="$crew_dir/leads/$branch"
lead_cont=""
lead_sid=""
lead_record=""
lead_session="-"
fresh_why=""
claude_projects="${CLAUDE_CONFIG_DIR:-$HOME/.claude}/projects"
legacy_cont="--continue"

# Existence only here: roles.json is worker-writable. _rearm_role_panes reads
# it after the artifacts-dir check, for the role's engine only.
has_roles=""
[ -z "$grid_roles" ] || has_roles=1
{ [ -e "$rj" ] || [ -L "$rj" ]; } && has_roles=1

rec_state=none
rec_engine=""
rec_id=""
rec_extra=""
if ! _lead_record_safe; then
  rec_state=bad
elif [ -f "$lead_rec" ]; then
  rec_state=bad
  read -r rec_engine rec_id rec_extra <<<"$(head -n1 "$lead_rec" 2>/dev/null || true)" || true
  rec_engine="$(canonical_engine "$rec_engine")"
  if [ -z "$rec_extra" ]; then
    if _sup_session_id_ok "$rec_engine" "$rec_id"; then
      rec_state=ok
    else
      case "$rec_engine" in
      codex)
        # `-` is "launched, id never learned": a valid record, nothing attributable.
        [[ $rec_id =~ $_uuid_re || $rec_id == - ]] && rec_state=ok
        ;;
      grok | cursor | agy) [ "$rec_id" = - ] && rec_state=ok ;;
      esac
    fi
  fi
fi
# session.json is worker-written: its id wins only on the lead record's engine,
# with no pane-lane run after the supervisor's, and with a transcript in this
# worktree's own bucket.
rec_id_recorded="$rec_id"
if [ "$rec_state" = ok ] && [ "$rec_engine" = "$agent" ] &&
  [ "$sup_engine" = "$agent" ] && [ -n "$sup_session_id" ] && [ "$run_lane" = headless ] &&
  _own_session_transcript "$agent" "$wt_path" "$sup_session_id" >/dev/null; then
  rec_id="$sup_session_id"
fi

if [ -n "$fresh" ]; then
  :
elif [ "$rec_state" = bad ] && [ "$rec_engine $rec_id" = "pending -" ]; then
  fresh_why="this branch's last dispatch never launched its lead"
elif [ "$rec_state" = bad ]; then
  fresh_why="the lead's session record is malformed or unsafe"
elif [ "$rec_state" = ok ] && [ "$rec_engine" != "$agent" ]; then
  fresh_why="the lead ran $rec_engine, not $agent — its session cannot be resumed on $agent"
elif [ "$rec_state" = ok ] && [ "$rec_id" != - ]; then
  if [ "$agent" = claude ]; then
    rec_found=""
    for f in "$claude_projects"/*/"$rec_id".jsonl; do
      [ -f "$f" ] && rec_found=1
    done
    if [ -n "$rec_found" ]; then
      lead_cont="--resume $rec_id"
      lead_session="$rec_id"
    else
      fresh_why="the lead's recorded claude session has no transcript"
    fi
  elif [ "$agent" = codex ]; then
    # The record's id was written for this lead, so codex resumes exactly it.
    # No rollout probe: codex names a session id it cannot find and exits.
    lead_cont="resume $rec_id"
    lead_session="$rec_id"
  else
    # --session-id silently starts a blank session under that id when the
    # transcript is gone (a migrate that carried none, a pruned agent dir), so
    # probe pi's session store for it. An agent dir that does not resolve here
    # is left to the fail-closed check below.
    pi_probe_dir="$(crew pi-agent-dir 2>/dev/null)" || pi_probe_dir=""
    rec_found=""
    case "$pi_probe_dir" in
    /*)
      for f in "$pi_probe_dir"/sessions/*/*_"$rec_id".jsonl; do
        [ -f "$f" ] && [ ! -L "$f" ] && rec_found=1
      done
      ;;
    *) rec_found=1 ;;
    esac
    if [ -n "$rec_found" ]; then
      lead_sid="$rec_id"
      lead_session="$rec_id"
    else
      fresh_why="the lead's recorded pi session has no transcript"
    fi
  fi
elif [ "$rec_state" = none ] && [ "$(canonical_engine "$(_hdr engine)")" != "$agent" ]; then
  fresh_why="the lead ran $(canonical_engine "$(_hdr engine)"), not $agent, and has no recorded session"
elif [ -n "$has_roles" ]; then
  fresh_why="the lead shares this worktree with role panes and has no recorded session"
elif [ "$agent" = codex ]; then
  fresh_why="codex has no session id recorded for this lead, and its --last is the latest session globally, not this worktree's"
elif [ "$agent" = agy ]; then
  fresh_why="agy has no session id recorded for this lead, and its --continue is the latest session globally, not this worktree's"
elif [ "$lane" = headless ]; then
  fresh_why="a headless lead resumes only a recorded session id, and this lead has none"
else
  # A pre-records solo worker, or a cursor solo lead (`cursor -`): both engines'
  # --continue resolves inside this worktree's own session bucket.
  lead_cont="$legacy_cont"
fi

if [ -n "$fresh_why" ]; then
  fresh=1
  echo "dispatch resume: $fresh_why — relaunching fresh with the reorient note" >&2
fi
if [ -n "$fresh" ]; then
  lead_cont=""
  lead_session="-"
  case "$agent" in
  claude | pi)
    lead_sid="$(_uuid)"
    lead_record="$lead_sid"
    ;;
  *) lead_record=- ;;
  esac
elif [ "$rec_id" != "$rec_id_recorded" ]; then
  lead_record="$rec_id"
fi

# --print is a dry run: report the placement the lookup above already found
# and stop before anything below opens a window or restyles a pane. On the
# create path there is no window or pane id yet, so those report as "-" and
# placement: create carries the meaning.
if [ -n "$do_print" ]; then
  printf 'branch: %s\nworktree: %s\nengine: %s\nmodel: %s\neffort: %s\nmcp: %s\ntier: %s\ncrew_id: %s\nagent_name: %s\nprev_worker_id: %s\ncontinue: %s\nlead_session: %s\nwindow: %s\npane: %s\nplacement: %s\nlane: %s\n' \
    "$branch" "$wt_path" "$agent" "$model" "$effort" "$mcp_profile" \
    "$tier" "$crew_id" "$agent_name" "$prev_worker_id" \
    "$([ -n "$fresh" ] && echo false || echo true)" "$lead_session" \
    "${win:--}" "${pane:--}" "$([ -n "$reused" ] && echo reuse || echo create)" "$lane"
  exit 0
fi

# Rewrite the protocol-dirs record before anything opens a window, so the lead
# and a lazy --spawn-role launch against the same dirs (#496).
_refuse_bad_protocol_dirs
_record_protocol_dirs "$wt_path"

if [ "$agent" = pi ]; then
  _pi_agent_setup
fi

if [ -z "$pane" ]; then
  sanitized="${branch//\//-}"
  client_width=""
  client_height=""
  if [ "$wire_side" = remote ]; then
    # Remote mode, as in dispatch: the named session, created with the
    # window when absent; no client to size from.
    win_args=(-c "$wt_path" -n "$sanitized" ${state_pin[@]+"${state_pin[@]}"} -P -F '#{window_id} #{pane_id}')
    # The `|| true` keeps a failed client reaching the "could not resolve a
    # tmux pane" message below instead of dying under errexit.
    if tmux has-session -t "=$DISPATCH_TMUX_SESSION" 2>/dev/null; then
      win_ids="$(_pane_client new-window -d -t "=$DISPATCH_TMUX_SESSION:" "${win_args[@]}" || true)"
    else
      # A racing dispatch may create the session first.
      if win_ids="$(_pane_client new-session -d -s "$DISPATCH_TMUX_SESSION" "${win_args[@]}" 2>/dev/null)"; then
        # new-session -e sets the session environment, which later windows inherit.
        [ -z "$state_home" ] || tmux set-environment -t "=$DISPATCH_TMUX_SESSION" -u XDG_STATE_HOME
      else
        win_ids="$(_pane_client new-window -d -t "=$DISPATCH_TMUX_SESSION:" "${win_args[@]}" || true)"
      fi
    fi
    read -r win pane <<<"$win_ids"
  else
    # Same client-geometry handling as dispatch: a detached new-window otherwise
    # inherits tmux's fallback size, and codex's startup banner never redraws.
    client_target=()
    [ -n "${TMUX_PANE:-}" ] && client_target=(-t "$TMUX_PANE")
    client_size="$(tmux display-message -p "${client_target[@]}" '#{client_width} #{client_height} #{status}' 2>/dev/null || true)"
    if [[ $client_size =~ ^([1-9][0-9]*)[[:space:]]+([1-9][0-9]*)[[:space:]]+(off|on|[0-9]+)$ ]]; then
      client_width="${BASH_REMATCH[1]}"
      client_height="${BASH_REMATCH[2]}"
      case "${BASH_REMATCH[3]}" in
      off) status_rows=0 ;;
      on) status_rows=1 ;;
      *) status_rows="${BASH_REMATCH[3]}" ;;
      esac
      client_height=$((client_height - status_rows))
      if ((client_height <= 0)); then
        client_width=""
        client_height=""
      fi
    fi
    read -r win pane < <(_pane_client new-window -d -c "$wt_path" -n "$sanitized" ${state_pin[@]+"${state_pin[@]}"} -P -F '#{window_id} #{pane_id}')
  fi
  if [ -n "$client_width" ]; then
    tmux resize-window -t "$win" -x "$client_width" -y "$client_height"
  fi
fi

if [ -z "$pane" ]; then
  echo "dispatch resume: could not resolve a tmux pane for $wt_path — is tmux running?" >&2
  exit 1
fi

# Identity surfaces. Re-stamped on both paths: a hand-made window carries none,
# and a reused worker window may have been renamed since.
agent_color="$(crew identity "$branch" | jq -r .tmux)"
tmux set-window-option -t "$win" @crew_name "$agent_name"
# --spawn-role finds its crew dir and branch here, not via git discovery, which
# the worker's env and worktree .git steer (#496); the role watcher anchors its
# dispatcher on @crew_id.
tmux set-window-option -t "$win" @crew_dir "$crew_dir"
[ -z "$state_home" ] || tmux set-window-option -t "$win" @crew_state_home "$state_home"
tmux set-window-option -t "$win" @crew_branch "$branch"
tmux set-window-option -t "$win" @crew_id "$crew_id"
tmux set-window-option -t "$win" @crew_repo "$(_repo_name "${crew_dir%/crew}")"
_stamp_dispatcher_host "$win"
tmux set-window-option -t "$win" @crew_color "$agent_color"
tmux set-window-option -t "$win" pane-border-style "bg=#{@thm_bg},fg=$agent_color"
tmux set-window-option -t "$win" pane-active-border-style "bg=#{@thm_bg},fg=$agent_color,bold"
# A grid lead keeps @crew_role=lead (the key crew.sh's status-publish guard
# checks) and the state-bearing border; a non-grid worker keeps the plain label.
if [ -n "$grid_roles" ] || [ "$(tmux show-option -wqv -t "$win" @crew_grid 2>/dev/null || true)" = 1 ]; then
  tmux set-option -p -t "$pane" @crew_role lead 2>/dev/null || true
  tmux set-window-option -t "$win" pane-border-format "$(grid_lead_format)"
else
  tmux set-window-option -t "$win" pane-border-format " #[bold]#{@crew_name}#[nobold]#{?#{@crew_dispatcher_host}, · ⇄ #{@crew_dispatcher_host},} "
fi

kind="$(_hdr kind)"
plan_val="$(_hdr plan)"

# Session identity. A resume gets a NEW session id and therefore a new
# worker_id: the pane, the watchdog and the bus rows are all new even when the
# conversation is not. dispatch.sh:832 owns the same shape.
session="${DISPATCH_SESSION_ID:-s$(date +%s)-$$}"
_require_safe session "$session" "$_id_re"
worker_id="worker:$branch#$session"

mkdir -p "$crew_dir"

[ -z "$lead_record" ] || _record_lead_session "$agent" "$lead_record" || true

# Dispatcher liveness. `crew register` writes the pid, and `crew deregister`
# removes the whole directory on a clean exit — so absent means gone, a dead
# pid means it crashed, and only a live pid is a dispatcher still watching.
# A resume never mints or adopts a crew: it keeps posting under the crew_id in
# the task document, which is what `crew adopt` is for on the other side.
dispatcher_live=""
dispatcher_pane_new=""
cdir="$crew_dir/crews/$crew_id"
[ "$crew_log" = "$crew_dir/events.jsonl" ] || cdir="${crew_log%/events.jsonl}"
if [ -d "$cdir" ]; then
  epid="$(cat "$cdir/pid" 2>/dev/null || true)"
  case "$epid" in
  '' | *[!0-9]* | 0) ;;
  *)
    if _recorded_pid_live "$epid" "$cdir/pid"; then
      dispatcher_live=1
      dispatcher_pane_new="$(cat "$cdir/pane" 2>/dev/null || true)"
    fi
    ;;
  esac
fi

# A resumed worktree may have lost its trust record; an unstamped path wedges the
# worker on Claude Code's workspace-trust dialog, same as at dispatch.
if [ "$agent" = claude ] && ! _claude_pretrust "$wt_path"; then
  claude_json_lock_path="$HOME/.claude.json.dispatch.lock"
  held=$(readlink "$claude_json_lock_path" 2>/dev/null || true)
  if [ -n "$held" ] && kill -0 "$held" 2>/dev/null; then
    echo "dispatch resume: could not pre-trust worktree $wt_path — $claude_json_lock_path is held by pid $held (a dispatch mid-scaffold) — the worker would wedge on the workspace-trust dialog" >&2
  else
    echo "dispatch resume: could not pre-trust worktree $wt_path — a stale lock from a hard-killed dispatch remains at $claude_json_lock_path; remove it and retry" >&2
  fi
  exit 1
fi

# Rewrite header lines in place, never the whole document: the worker may have
# been handed a spec, and this header is the record we just read. worker_id
# MUST move — it carries the session, so leaving the old one would have the
# worker post under a dead bus identity. `resume:` is not always present
# (dispatch.sh only stamps it on a branch re-dispatch), so it needs an append
# path: absent a matching line, insert one at the end of the header block,
# just before the first blank line that separates it from the task body.
_hdr_set() { # $1=field  $2=value
  awk -v f="$1" -v v="$2" '
    !done && $0 ~ "^" f ": " { print f ": " v; done = 1; next }
    !done && /^$/ { print f ": " v; done = 1 }
    { print }
    END { if (!done) print f ": " v }
  ' "$task_doc" >"$task_doc.tmp" && mv "$task_doc.tmp" "$task_doc"
}
_hdr_set worker_id "$worker_id"
_hdr_set resume true
_hdr_set protocol_dir "$PROTOCOL_DIR"
_hdr_set artifacts_dir "$crew_dir/artifacts/$branch"
_hdr_set tmpdir "$(worker_tmpdir_path "$wt_path")"
_hdr_set protocol "$protocol"
_hdr_set chrome "$([ -n "$chrome" ] && echo true || echo false)"
if [ -n "$code_mode" ]; then
  _hdr_set code_mode true
else
  awk '!past && /^$/ { past = 1 } !(!past && /^code_mode: /) { print }' "$task_doc" >"$task_doc.tmp" && mv "$task_doc.tmp" "$task_doc"
fi
# The seam relaunch loop runs only under dispatch's own launch; a resumed lead
# runs without it, so it must not try the trigger.
[ "$(_hdr fresh_seams)" != true ] || _hdr_set fresh_seams false

# Ensure WORKER_TASK.md is excluded from tracking across every worktree.
exclude_file="${_crew_dir_real%/crew}/info/exclude"
if ! grep -qxF 'WORKER_TASK.md' "$exclude_file" 2>/dev/null; then
  printf '\n%s\n' 'WORKER_TASK.md' >>"$exclude_file"
fi

# Exclude rules do not apply to a file git already tracks, so a WORKER_TASK.md
# committed on this branch escapes the guard above and rides the diff into
# commits (#397). Warn, naming the fix; never touch the index here — removing
# a tracked file is the target repo's job, in its own PR. Plain `ls-files`
# prints the path only if tracked, so a non-zero exit means the index was
# unreadable or _wt_git refused, which must not pass as "untracked" (#539).
tracked="$(_wt_git "${_anchor_lines[3]}" "$wt_path" ls-files -- WORKER_TASK.md)" || {
  echo "dispatch resume: could not read the index at $wt_path" >&2
  exit 1
}
if [ -n "$tracked" ]; then
  echo "dispatch resume: warning: WORKER_TASK.md is tracked on this branch — .git/info/exclude cannot hide a tracked file, so it will ride into this worker's commits. Remove it in its own PR: git rm --cached WORKER_TASK.md" >&2
fi
if [ -n "$dispatcher_live" ] && [ -n "$dispatcher_pane_new" ]; then
  _hdr_set dispatcher_pane "$dispatcher_pane_new"
fi
# An escalation is the worker's new launch tuple: without the model line a later
# plain resume would read the old header and relaunch on the failed rung.
if [ -n "${escalated_from:-}" ]; then
  _hdr_set model "$model"
  _hdr_set escalated_from "$escalated_from"
fi

# A window id is unique only within one tmux server's lifetime: a restart hands
# them out again from @0, so the row names the server the id came from — the
# window it names may have been the previous session's, on a server since gone.
tmux_server="$(tmux display-message -p -t "$win" '#{pid}:#{start_time}' 2>/dev/null || true)"

# The resume row. New kind: without it a worker resumed four times reports as
# one run, and the ratings rollup attributes the whole cost and latency to a
# single session. prev_worker_id is what chains the sessions back together.
escalated_from_event="${escalated_from:-}"
line=$(jq -nc --arg crew "$crew_id" --arg branch "$branch" \
  --arg worker "$worker_id" --arg prev "$prev_worker_id" \
  --arg engine "$agent" --arg model "$model" --arg session "$session" \
  --arg repo "$(_crew_repo)" --arg window_id "$win" \
  --arg tmux_server "$tmux_server" \
  --argjson continued "$([ -n "$fresh" ] && echo false || echo true)" \
  --arg engine_session "${lead_sid:-${lead_session#-}}" \
  --arg escalated_from "$escalated_from_event" \
  --argjson chrome "$([ -n "$chrome" ] && echo true || echo false)" \
  --argjson code_mode "$([ -n "$code_mode" ] && echo true || echo false)" \
  --arg advisor "$advisor" \
  --arg lane "$lane" --arg effort "$effort" --arg protocol "$protocol" \
  --arg model_source "$([ -n "$model_flag$escalated_from_event" ] && echo flag || echo header)" \
  --arg effort_source "$([ -n "$effort_flag" ] && echo flag || echo header)" \
  '{ts:(now*1000|floor), crew_id:$crew, kind:"resume", branch:$branch, repo:$repo,
     worker_id:$worker, prev_worker_id:$prev, engine:$engine, model:$model,
     model_source:$model_source, effort:$effort, effort_source:$effort_source, lane:$lane,
     protocol:$protocol, session:$session, continued:$continued, window_id:$window_id,
     engine_session:(if $engine_session == "" then null else $engine_session end)}
   + if $escalated_from != "" then {escalated_from:$escalated_from} else {} end
   + (if $tmux_server == "" then {} else {tmux_server:$tmux_server} end)
   + if $chrome then {chrome:true} else {} end
   + if $code_mode then {code_mode:true} else {} end
   + if $advisor != "" then {advisor:$advisor} else {} end')
_bus_append "$crew_log" "$line"

# Clears a stale exited/failed/done roster row so the crew reads as live again.
CREW_ID="$crew_id" crew status "$worker_id" working resumed || true

# A live dispatcher is told, deliberately. `crew watch` wakes on a message to
# the dispatcher but its default --states exclude `working`, so a status post
# alone would leave a dispatcher that wrote this worker off as failed still
# believing it dead — and free to re-dispatch the task onto this branch.
if [ -n "$dispatcher_live" ]; then
  CREW_ID="$crew_id" crew msg "$worker_id" "dispatcher:$crew_id" \
    "resumed on $branch (engine $agent, model $model) — this worker is live again, do not re-dispatch it" || true
  echo "dispatcher: reattached to live crew $crew_id"
else
  echo "dispatcher: none live for crew $crew_id — running solo (a later dispatcher can 'crew adopt $crew_id')"
fi

# The reorient prompt. dispatch's own resume_note sends a worker to SPEC.md and
# PLAN.md because it has no transcript to stand on; with the conversation
# restored the risk inverts, and the danger is trusting a stale last plan and
# redoing finished work. --fresh keeps dispatch's wording, since a fresh launch
# is exactly the no-transcript case that note was written for.
# No apostrophes anywhere in these strings.
if [ -n "$fresh" ]; then
  reorient=" You are resuming an interrupted run on this branch, not starting it: do not re-run the spec or plan phases. Read SPEC.md and PLAN.md (repo root or docs/superpowers/) and git status before anything else, then continue from the first unfinished step. Check whether this branch already has an open PR before you push, and push to that PR instead of opening a second one."
else
  reorient=" You were interrupted mid-task and this session has been resumed. Before anything else, establish where you actually got to from git log, git status and any open PR on this branch — do not trust the last plan in your transcript as your current position. Then continue from the first genuinely unfinished step. If this branch already has an open PR, push to it rather than opening a second one."
fi
reorient="${reorient//\'/}"
[ -n "$extra" ] && reorient="$reorient ${extra//\'/}"

plan_note=""
if [ "$plan_val" = provided ]; then
  plan_note=" The task doc is your plan of record — extract the steps and implement; do not re-plan or re-critique the plan."
  if [ "$tier" != trivial ] && [ "$kind" != review ]; then
    plan_note="$plan_note Only planning is skipped: the fast deterministic gate and the code review gate still run before you push."
  fi
fi

push_mandate=" Push when pre-push passes; open a PR."
if [ "$kind" != review ] && [ "$tier" != trivial ]; then
  push_mandate=" Run your code review gate and record its review seam before you push.$push_mandate"
fi
if [ "$kind" = review ]; then
  push_mandate=" Review only — do not edit, commit, push, or open a PR; post one COMMENT review and report to the bus."
fi

grid_note=""
if [ -n "$grid_roles" ] && [ "$kind" = review ]; then
  grid_note=" You lead a review role grid: role panes ($grid_roles) may still be parked in this window. Follow REVIEW_TASK.md Role-grid path and address them through the crew bus."
elif [ -n "$grid_roles" ]; then
  grid_file=$(_worker_protocol_files "$agent" | sed -n '/^WORKER_GRID/p')
  grid_note=" You lead a role grid: role panes ($grid_roles) may still be parked in this window. Follow $PROTOCOL_DIR/$grid_file Grid mode and address them through the crew bus."
fi

# Execute subagents never read WORKER_PROTOCOL.md. Codex/cursor/pi workers must
# stamp process-authority into every execute-subagent prompt so a fresh subagent
# cannot re-derive process via skills. Claude gets the same idea from rule 1 +
# the Agent tool; this clause is only for engines whose spawn prompt is the
# sole carrier.
_proto_label="WORKER_PROTOCOL.md"
[ "$protocol" != light ] || _proto_label="WORKER_PROTOCOL_LIGHT.md"
process_authority=" Process authority: $_proto_label governs this worker session. When spawning execute subagents, grant implementation authority only — tell them not to re-derive worker process via skills, not to open PRs, and not to act as the worker. When spawning review subagents, grant review authority only — tell them not to fix the code, not to commit or push, not to open PRs, and not to act as the worker."
if [ "$agent" = codex ] && [ "$effort" = ultra ]; then
  process_authority="$process_authority Session effort is ultra — Codex automatic delegation is the orchestration layer; do not add a second harness execute-subagent orchestration on top."
fi

# Codex execute-subagent effort: one rung below the session, floor at low,
# never ultra (ultra auto-delegates and must not nest). Model versions live in
# dispatch-orchestration.md — dispatch sets guardrails only.
codex_subagent_effort="$effort"
case "$effort" in
ultra) codex_subagent_effort=max ;;
max) codex_subagent_effort=xhigh ;;
xhigh) codex_subagent_effort=high ;;
high) codex_subagent_effort=medium ;;
medium) codex_subagent_effort=low ;;
low) codex_subagent_effort=low ;;
esac

protocol_note=" Protocol files (EVIDENCE_REVIEW.md, GRID_PROTOCOL.md, ...) live in $PROTOCOL_DIR — also stamped as protocol_dir: in WORKER_TASK.md."

# Printed so the dispatcher can address this session in the gap before the worker
# boots — its startup drain is unbounded, so a scoping note posted now still lands.
echo "worker_id: $worker_id"

# Cross-repo resume (#420, sharing #398's detection): a layout-1 crew's bus is
# per repo, so print the worker-repo lane command when the dispatcher's pane sits
# elsewhere and that bus is not being streamed. The detection is one sourced
# helper whose store path flake.nix bakes, shared with dispatch.sh; a raw run
# without the override skips it rather than aborting under set -e.
hint_lib="${CROSS_REPO_HINT_LIB:-@crossRepoHintLib@}"
if [ -r "$hint_lib" ]; then
  # shellcheck source=/dev/null
  . "$hint_lib"
  cross_repo_hint "${crew_dir%/crew}" "$crew_id"
fi

printf -v q_worker_id '%q' "$worker_id"
printf -v q_crew_id '%q' "$crew_id"
printf -v q_agent_name '%q' "$agent_name"
printf -v q_model '%q' "$model"
printf -v q_effort '%q' "$effort"

tmux_env="$(worker_tmux_env "$wt_path")" || exit 1
tmp_env="$(worker_tmp_env "$wt_path")" || exit 1
tmux_env+="$tmp_env"

lead_prompt="Read WORKER_TASK.md and continue it.${push_mandate}${plan_note}${reorient}${grid_note}${protocol_note}"
[ "$agent" != pi ] || lead_prompt="Read WORKER_TASK.md and continue it.${push_mandate}${plan_note}${reorient}${process_authority}${grid_note}${protocol_note}"

if [ "$agent" = codex ]; then
  cont="$lead_cont"
  launch_cmd="GIT_EDITOR=true GIT_SEQUENCE_EDITOR=: $(worker_browser_env "$branch" "$wt_path" "$agent_browser_worker_config")${tmux_env}CREW_WORKER_ID=$q_worker_id CREW_ID=$q_crew_id codex $cont --profile worker -m $q_model -c model_reasoning_effort=$q_effort -c service_tier=default -c agents.enabled=true -c agents.max_concurrent_threads_per_session=3 -c agents.default_subagent_reasoning_effort=$codex_subagent_effort$mcp_args --dangerously-bypass-approvals-and-sandbox 'Read $PROTOCOL_DIR/$lead_proto_file and WORKER_TASK.md.${push_mandate}${plan_note}${reorient}${process_authority}${grid_note}${protocol_note}'"
elif [ "$agent" = grok ]; then
  cont="$lead_cont"
  launch_cmd="GIT_EDITOR=true GIT_SEQUENCE_EDITOR=: $(worker_browser_env "$branch" "$wt_path" "$agent_browser_worker_config")${tmux_env}CREW_WORKER_ID=$q_worker_id CREW_ID=$q_crew_id CURSOR_CLI_INDEXED_GREP=0 cursor-agent $cont --force --trust --approve-mcps --disable-indexing --disable-codebase-ref --model $q_model 'Read $PROTOCOL_DIR/$lead_proto_file and WORKER_TASK.md.${push_mandate}${plan_note}${reorient}${process_authority}${grid_note}${protocol_note}'"
elif [ "$agent" = agy ]; then
  cont="$lead_cont"
  launch_cmd="GIT_EDITOR=true GIT_SEQUENCE_EDITOR=: $(worker_browser_env "$branch" "$wt_path" "$agent_browser_worker_config")${tmux_env}CREW_WORKER_ID=$q_worker_id CREW_ID=$q_crew_id agy ${cont:+$cont }--dangerously-skip-permissions --model $q_model$(agy_trust_args "$wt_path") -i 'Read $PROTOCOL_DIR/$lead_proto_file and WORKER_TASK.md.${push_mandate}${plan_note}${reorient}${process_authority}${grid_note}${protocol_note}'"
elif [ "$lane" = headless ]; then
  # crew sup run owns the session id and sends the prompt as the first user
  # message, so the engine argv after its `--` carries neither.
  sup_resume=""
  if [ -z "$fresh" ]; then
    lead_sid="$lead_session"
    sup_resume=resume
  fi
  _sup_prefix sup_prefix "$agent" "$lead_prompt" "$sup_resume"
  # shellcheck disable=SC2154 # sup_prefix is set by _sup_prefix's nameref
  _l9_engine_line 1 "" "" "" "" "$sup_prefix" || exit 1
elif [ "$agent" = pi ]; then
  pi_sid=""
  [ -z "$lead_sid" ] || pi_sid=" --session-id $lead_sid"
  _l9_engine_line 1 "$lead_cont" "$pi_sid" "$lead_prompt"
else
  claude_sid=""
  [ -z "$lead_sid" ] || claude_sid=" --session-id $lead_sid"
  _l9_engine_line 1 "$lead_cont" "$claude_sid" "$lead_prompt"
fi
if [ -n "$pane_flag" ]; then
  # The pane-lane engine writes the session a headless supervisor would; the
  # wrapper holds session.lock for the engine's life without passing it on.
  write_locked_launch_script launch_line "$launch_cmd" "$sup_dir/session.lock" || exit 1
else
  write_launch_script launch_line "$launch_cmd"
fi
# dispatch's localModels slot count reads this off the lead pane.
tmux set-option -p -t "$pane" @crew_model "$model" 2>/dev/null || true
# tmux-remux restores the lead by running the pinned `dispatch resume --exec`.
# Not earlier: the create path has no $pane before new-window, and tmux reads an
# empty target as the caller's pane. A remote lead is its controller's to resume.
# The header never records this run's engine, model, effort or mcp overrides
# (an escalation's model aside), so the stamp carries them, resolved; --chrome
# and --ignore-budget are per-run decisions a restore must not replay.
remux_argv=(dispatch resume --exec)
[ -z "$agent_flag" ] || remux_argv+=(--agent "$agent")
if [ -n "$model_flag" ] && [ -z "${escalated_from:-}" ]; then
  remux_argv+=(--model "$model")
  [ -z "$ignore_map" ] || remux_argv+=(--ignore-map)
fi
[ -z "$effort_flag" ] || remux_argv+=(--effort "$effort")
[ -z "$mcp_flag_val" ] || remux_argv+=(--mcp "$mcp_flag_val")
# The restore re-runs this run's lane: a plain stamp re-derives it from the
# dispatch row, so only a --pane run needs its flag here.
[ -z "$pane_flag" ] || remux_argv+=(--pane)
if [ "$wire_side" = remote ]; then
  remux_pin_clear "$pane"
elif remux_command remux_cmd "$wt_path" "$crew_id" "${remux_argv[@]}"; then
  # shellcheck disable=SC2154 # set by remux_command's nameref
  remux_stamp "$pane" "$remux_cmd"
else
  remux_pin_clear "$pane"
fi
# The --chrome holder scan reads this.
if [ -n "$chrome" ]; then
  tmux set-option -p -t "$pane" @crew_chrome 1 2>/dev/null || true
else
  tmux set-option -p -u -t "$pane" @crew_chrome 2>/dev/null || true
fi

# _post_launch — the watchers around a launched lead. --exec runs it before the
# exec, which never returns.
_post_launch() {
  # Re-arm the stall watchdog: the original self-exited when it saw the terminal
  # state, and a resumed worker can wedge exactly the same way. --ignore-budget
  # waives its budget detector. The subshell orphans it: resume may run inside
  # another worker's stamped pane.
  local -a stall_flags=()
  [ -n "$ignore_budget" ] && stall_flags+=(--no-budget)
  [ "$lane" != headless ] || stall_flags+=(--sup)
  (CREW_ID="$crew_id" nohup crew stall-watch "$worker_id" --pane "$pane" --engine "$agent" "${stall_flags[@]}" >/dev/null 2>&1 &)
  # shellcheck disable=SC2154 # set by write_launch_script's nameref (_launch)
  [ -z "$code_mode" ] || spawn_code_mode_watch "$worker_id" "$crew_id" "$pane" "$launch_line"
  [ -z "$code_mode_dropped" ] || spawn_code_mode_post "$worker_id" "$crew_id" off "$code_mode_dropped"
  # A remote-mode worker's roster diagram belongs to its dispatcher's host;
  # only the cards stay local.
  if [ "$wire_side" = remote ]; then
    _ensure_card_writer "$crew_id"
  else
    _ensure_roster_render "$crew_id" "$rr_pane"
  fi
  [ "$wire_side" = remote ] || _ensure_crew_dash "$rr_pane"

  # Resume re-stamps @crew_branch on whatever window it lands in, so only a window
  # that was already this worker's (stamped for the branch, or restored with its
  # codename) may have its role panes armed.
  [ -z "$win_own" ] || _rearm_role_panes
}

# A human resuming from a worker's own pane must not retarget the renderer
# there; only the registered dispatcher's pane may move it. An --exec pane is
# always the worker's own, live dispatcher or not.
rr_pane="${TMUX_PANE:-}"
if [ -n "$exec_inplace" ] || { [ -n "$dispatcher_live" ] && [ "$rr_pane" != "$dispatcher_pane_new" ]; }; then
  rr_pane=""
fi

if [ -n "$exec_inplace" ]; then
  _post_launch
  [ -z "$exec_root" ] || tmux set-option -p -t "$pane" remain-on-exit off 2>/dev/null || true
  # The pane shell's PATH, as a typed launch would run under: exec-only from the
  # restore shell down, so the engine leads the pane and #{pane_current_command}
  # names it for the engine-already-running guards.
  trap - EXIT
  eval "exec env PATH=$(printf %q "$(engine_path)") $launch_line"
fi

trap - EXIT
tmux send-keys -t "$pane" "$launch_line" Enter
_post_launch
