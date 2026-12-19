# shellcheck shell=bash disable=SC2154
# Helpers the launchers (dispatch, dispatch-resume, dispatcher, lead-launcher)
# share, so a fix lands once. Sourced, never run. It carries no build-time
# substitution token: each launcher keeps its own baked values and this file
# reads them as plain variables (engine_path reads $_launcher_runtime_path;
# _settings_load reads $dispatch_config_default, the baked fallback for the
# call-time DISPATCH_CONFIG_BIN, which a --spawn-role replay sets between loads;
# the model-class helpers read $model_resolve_bin; _check_protocol_rev reads
# $stamped_rev; the lead and remote helpers read $crew_dir, $branch and the
# --host settings the caller set). dispatch-notify.sh ships as raw plugin text
# and keeps its own _bus_append, compared whole against this one.

# crew.sh's atomic-append helper. A bare `printf >>` isn't one write(2), so
# concurrent writers to this shared log can splice a large line with another
# process's append (#55, #61).
_bus_append() {
  local p='' s1='' s2='' c=''
  if [ -s "$1" ]; then
    s1="$(wc -c <"$1" 2>/dev/null)" || true
    c="$(dd if="$1" bs=1 skip=$((s1 - 1)) count=1 2>/dev/null)" || true
    if [ -n "$c" ]; then
      s2="$(wc -c <"$1" 2>/dev/null)" || true
      [ "$s1" != "$s2" ] || p=$'\n'
    fi
  fi
  printf '%s%s\n' "$p" "$2" | dd bs=1048576 iflag=fullblock status=none >>"$1"
}

# _crew_log <crew_dir> <crew_id> — print the crew's log: `crew where --log` for
# an id, "<crew_dir>/events.jsonl" for no id or when the call fails for a
# reason other than a refusal. A refusal (rc 3: archived or index-only id) has
# already printed crew's reason and returns 1.
_crew_log() {
  local out rc=0
  if [ -n "$2" ]; then
    out="$(crew where --log --crew "$2")" || rc=$?
    [ "$rc" -ne 3 ] || return 1
    case "$rc:$out" in
    0:/*$'\n'*) ;;
    0:/*)
      printf '%s\n' "$out"
      return 0
      ;;
    esac
    echo "crew where --log --crew $2 gave no log (rc $rc) — using $1/events.jsonl" >&2
  fi
  printf '%s\n' "$1/events.jsonl"
}

# _crew_state_home <crew_log> <crew_dir> <crew_id> — print the XDG_STATE_HOME a
# layout-2 log lives under (the log minus /crew/crews/<id>/events.jsonl); nothing
# for a layout-1 log or one that is not under that suffix.
_crew_state_home() {
  [ "$1" != "$2/events.jsonl" ] || return 0
  local suffix="/crew/crews/$3/events.jsonl"
  case "$1" in
  ?*"$suffix") printf '%s\n' "${1%"$suffix"}" ;;
  esac
}

# _pid_alive <pid> — 0 when a process with this pid exists, under any uid.
# `kill -0 0` signals the caller's own process group and `kill -0 -1`
# broadcasts, so only a positive integer is a liveness probe. A failed signal
# is not proof of death: another uid's process returns EPERM, and the signal
# merely being refused proves it exists, so EPERM reads alive. `ps -p` is the
# fallback for any other error (and where `kill` cannot name the error we
# parse). Fail closed: anything unreadable stays alive.
_pid_alive() {
  case "$1" in '' | *[!0-9]* | 0) return 1 ;; esac
  local kmsg
  kmsg="$(LC_ALL=C kill -0 "$1" 2>&1)" && return 0
  case "$kmsg" in
  *"not permitted"* | *"not allowed"*) return 0 ;; # EPERM: the process exists
  esac
  ps -p "$1" -o pid= >/dev/null 2>&1
}

# _file_mtime_s <file> — the file's mtime in epoch seconds, or return 1. GNU
# stat takes `-c %Y`; BSD/macOS takes `-f %m`. GNU first: its `-f` means
# "filesystem" and would print a filesystem block for a `-f %m` invocation.
_file_mtime_s() {
  stat -c %Y "$1" 2>/dev/null || stat -f %m "$1" 2>/dev/null
}

# _ps_elapsed_s <pid> — the process's elapsed seconds, or return 1 when ps can
# not say. `etimes` is exact where the platform has it; `etime` parses the
# [[dd-]hh:]mm:ss macOS prints. Both are locale- and timezone-independent.
_ps_elapsed_s() {
  local pid="$1" out d h m s rest
  out="$(ps -o etimes= -p "$pid" 2>/dev/null | tr -d '[:space:]')"
  case "$out" in
  '' | *[!0-9]*) ;;
  *)
    printf '%s' "$out"
    return 0
    ;;
  esac
  out="$(ps -o etime= -p "$pid" 2>/dev/null | tr -d '[:space:]')"
  case "$out" in
  '' | *[!0-9:-]*) return 1 ;;
  esac
  d=0
  case "$out" in
  *-*)
    d="${out%%-*}"
    out="${out#*-}"
    ;;
  esac
  [ -n "$d" ] || d=0
  case "$out" in
  *:*:*)
    h="${out%%:*}"
    rest="${out#*:}"
    m="${rest%%:*}"
    s="${rest#*:}"
    ;;
  *:*)
    h=0
    m="${out%%:*}"
    s="${out#*:}"
    ;;
  *)
    h=0
    m=0
    s="$out"
    ;;
  esac
  printf '%s' "$((10#$d * 86400 + 10#$h * 3600 + 10#$m * 60 + 10#$s))"
}

# _proc_start <pid> — the process start token, byte-identical to the Go
# proc.OS.Start: Linux `linux:<boot_id>:<stat field 22>`, else `lstart:<ps
# lstart>`. Returns 1 when unreadable. The subshell keeps IFS and `set -f` local.
_proc_start() (
  IFS=$' \t\n'
  pid="$1"
  if [ -r /proc/self/stat ]; then
    boot="$(cat /proc/sys/kernel/random/boot_id 2>/dev/null)" || return 1
    line="$(cat "/proc/$pid/stat" 2>/dev/null)" || return 1
    set -f
    # shellcheck disable=SC2086
    set -- ${boot}
    [ "$#" -gt 0 ] || return 1
    boot="$*"
    # shellcheck disable=SC2086
    set -- ${line##*)}
    [ "$#" -ge 20 ] || return 1
    ticks="${20}"
    case "$ticks" in '' | *[!0-9]*) return 1 ;; esac
    printf 'linux:%s:%s' "$boot" "$ticks"
    return 0
  fi
  out="$(TZ=UTC0 LC_ALL=C ps -o lstart= -p "$pid" 2>/dev/null)" || return 1
  set -f
  # shellcheck disable=SC2086
  set -- $out
  [ "$#" -gt 0 ] || return 1
  printf 'lstart:%s' "$*"
)

# _pid_start_fields <sidecar> — prints "<pid> <token>" from the sidecar's first
# line, split on any run of space, tab or CR (the token's own spaces collapse to
# one); prints nothing when the line has fewer than two fields. Mirrors the Go
# reader, crews.RecordedLive.
_pid_start_fields() (
  line=""
  { IFS= read -r line <"$1"; } 2>/dev/null || :
  # CR becomes a space first: only space and tab are IFS whitespace on every
  # bash, so a CR run would otherwise split like a colon on 3.2.
  line="${line//$'\r'/ }"
  set -f
  IFS=$' \t'
  # shellcheck disable=SC2086
  set -- $line
  [ "$#" -ge 2 ] || exit 0
  pid="$1"
  shift
  IFS=' '
  printf '%s %s' "$pid" "$*"
)

# _pid_recycled <pid> <pidfile> — 0 when <pid> now belongs to a different
# process than <pidfile> records. A `<pidfile>.start` sidecar `<pid> <token>`
# decides when it names this pid and the current token is readable; a sidecar
# for another pid (or a blank one) is ignored. Otherwise 0 when the process started
# after <pidfile> was last written (plus 2s of slack for ps' second
# granularity): it existed when the file was written, and a later start
# inherited the number. Returns 1 when timestamps are unreadable, so a live
# process is never judged dead; a coarse-mtime filesystem errs the same way.
_pid_recycled() {
  local pid="$1" file="$2" elapsed file_s rec rec_pid cur norm
  [ -f "$file" ] || return 1
  if [ -s "$file.start" ]; then
    rec_pid="" rec="" norm="$(_pid_start_fields "$file.start")"
    case "$norm" in *' '*) rec_pid="${norm%% *}" rec="${norm#* }" ;; esac
    if [ "$rec_pid" = "$pid" ] && [ -n "$rec" ] && cur="$(_proc_start "$pid")"; then
      [ "$cur" != "$rec" ]
      return $?
    fi
  fi
  elapsed="$(_ps_elapsed_s "$pid")" || return 1
  file_s="$(_file_mtime_s "$file")" || return 1
  case "$elapsed" in '' | *[!0-9]*) return 1 ;; esac
  case "$file_s" in '' | *[!0-9]*) return 1 ;; esac
  [ "$(($(date +%s) - 10#$elapsed))" -gt "$((10#$file_s + 2))" ]
}

# _recorded_pid_live <pid> <pidfile> — 0 when <pid> can still be the dispatcher
# <pidfile> records: live and not a later-recycled pid.
_recorded_pid_live() {
  _pid_alive "$1" || return 1
  _pid_recycled "$1" "$2" && return 1
  return 0
}

engine_path() {
  local pinned="$_launcher_runtime_path" entry dir keep
  local -a parts=() pinned_parts=() kept=()
  # A substituted value is a colon-joined list of store dirs, so it starts with
  # `/`; anything else is the raw script, where there is nothing to remove. Same
  # "not absolute means unsubstituted" test _resolve_dir uses.
  if [ "${pinned:0:1}" != '/' ]; then
    printf '%s' "${PATH-}"
    return 0
  fi
  IFS=: read -ra parts <<<"${PATH-}" || true
  IFS=: read -ra pinned_parts <<<"$pinned" || true
  for entry in "${parts[@]}"; do
    keep=1
    for dir in "${pinned_parts[@]}"; do
      if [ -n "$dir" ] && [ "$entry" = "$dir" ]; then
        keep=0
        break
      fi
    done
    if [ "$keep" = 1 ]; then
      kept+=("$entry")
    fi
  done
  local IFS=:
  printf '%s' "${kept[*]}"
}

# _pane_client <tmux args...> — the tmux client that opens a window or a role
# pane, run under engine_path. Only these two calls take it: a pane inherits the
# PATH of the client that opens it, and no other tmux call here opens one. tmux is
# resolved before the swap, while the pinned dirs still hold; a box without tmux,
# or a raw run with nothing to strip, takes plain tmux. The client also drops
# every CREW_ and DISPATCH_ var: a client that starts the tmux server seeds the
# server's global environment with its own, and every later window there inherits
# it — a later dispatch would reuse this crew or session id, or a deleted spec
# path. Each pane gets its CREW_ID and CREW_WORKER_ID explicitly instead.
_pane_client() {
  local cleaned tmux_bin v
  local -a scrub=()
  for v in "${!CREW_@}" "${!DISPATCH_@}"; do
    scrub+=(-u "$v")
  done
  cleaned="$(engine_path)"
  tmux_bin="$(command -v tmux || true)"
  if [ -n "$tmux_bin" ] && [ -n "$cleaned" ] && [ "$cleaned" != "$PATH" ]; then
    env "${scrub[@]}" PATH="$cleaned" "$tmux_bin" "$@"
  else
    env "${scrub[@]}" tmux "$@"
  fi
}

# _wire_side — which side of a --host dispatch this process is on, read once
# from the env it started with: `remote` when a --host launch delivered
# DISPATCH_TMUX_SESSION, else `local`. The controller side (--host given) is not
# in the env, so dispatch.sh sets `controller` after parsing. Callers branch on
# the value, never on DISPATCH_TMUX_SESSION itself.
_wire_side() {
  if [ -n "${DISPATCH_TMUX_SESSION:-}" ]; then
    printf 'remote\n'
  else
    printf 'local\n'
  fi
}

_remote_session_ok() {
  [[ $1 =~ ^[A-Za-z0-9_][A-Za-z0-9_-]*$ ]]
}

# prints this tmux session's name, or crew-<id> outside tmux
_remote_target_session() {
  local name=""
  [ -z "${TMUX_PANE:-}" ] || name="$(tmux display-message -p -t "$TMUX_PANE" '#{session_name}' 2>/dev/null || true)"
  if [ -z "$name" ]; then
    printf 'crew-%s\n' "$1"
    return 0
  fi
  _remote_session_ok "$name" || {
    printf "dispatch: tmux session '%s' cannot name a remote session: it must match ^[A-Za-z0-9_][A-Za-z0-9_-]*\$\n" "$name" >&2
    return 1
  }
  printf '%s\n' "$name"
}

# <host> <crew> <branch> <fallback>: the session the window's stamps put it in
_remote_worker_session() {
  local line
  line="$(crew remote-run --host "$1" --env "CREW_ID=$2" -- crew where "$3" --crew "$2" 2>/dev/null)" || line=""
  if [[ $line =~ ^[^[:space:]]+\ —\ ([A-Za-z0-9_][A-Za-z0-9_-]*):[0-9]+\.[0-9]+\  ]]; then
    printf '%s\n' "${BASH_REMATCH[1]}"
    return 0
  fi
  echo "dispatch: could not ask $1 where $3 is; assuming remote session $4" >&2
  printf '%s\n' "$4"
}

# _remote_window <ssh> <crew_id> <session> — mirror the remote worker window
# (selected by its @crew_id stamp) of <session> into this tmux session, else say
# how to attach. og-remote-open is idempotent, so every dispatch and resume runs
# it. Never fails: the remote worker exists either way. A plain crew-<id>
# session holds only this crew's windows and an older build mirrored it whole,
# so it is mirrored whole again: a filtered mirror there would be a second one.
_remote_window() {
  local into bin reason=""
  local -a launcher=() selector=(--window "@crew_id=$2")
  [ "$3" != "crew-$2" ] || selector=()
  if [ -z "${TMUX_PANE:-}" ]; then
    reason="not inside tmux"
  else
    # tmux-og keeps its launcher off PATH: og-remote-open, else `og remote
    # open`, else the executable the @remote_open_bin tmux option names.
    if command -v og-remote-open >/dev/null 2>&1; then
      launcher=(og-remote-open)
    elif command -v og >/dev/null 2>&1; then
      launcher=(og remote open)
    else
      bin="$(tmux show -gv @remote_open_bin 2>/dev/null || true)"
      if [ -n "$bin" ] && [ -f "$bin" ] && [ -x "$bin" ]; then launcher=("$bin"); fi
    fi
  fi
  if [ -z "$reason" ] && [ "${#launcher[@]}" -eq 0 ]; then
    reason="no og-remote-open launcher (PATH, og remote open, @remote_open_bin)"
  elif [ -z "$reason" ]; then
    into="$(tmux display-message -p -t "$TMUX_PANE" '#{session_name}' 2>/dev/null || true)"
    if [ -z "$into" ]; then
      reason="no tmux session for $TMUX_PANE"
    elif "${launcher[@]}" "$1" "$3" --into "$into" ${selector[@]+"${selector[@]}"} >&2; then
      return 0
    else
      reason="${launcher[*]} failed"
    fi
  fi
  echo "dispatch: remote window not mirrored ($reason); attach with: ssh -t $1 tmux attach -t $3" >&2
}

# _uuid — a random lowercase v4 uuid, the id a claude or pi lead is launched
# with (--session-id) so a resume can find its own session again.
_uuid() {
  local h
  h="$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')"
  printf '%s-%s-4%s-%x%s-%s\n' "${h:0:8}" "${h:8:4}" "${h:13:3}" $(((0x${h:16:1} & 3) | 8)) "${h:17:3}" "${h:20:12}"
}

# _lead_record_safe — succeed when $crew_dir/leads/<branch> and every dir above
# it may be written: mkdir, mktemp and mv all follow a symlink planted at any of
# them. Mirrors the grant-record checks in the dispatch path.
_lead_record_safe() {
  local dir="$crew_dir/leads" part rec="$crew_dir/leads/$branch"
  local -a parts
  IFS=/ read -ra parts <<<"$branch"
  for part in "" "${parts[@]:0:${#parts[@]}-1}"; do
    dir="$dir${part:+/$part}"
    if [ -L "$dir" ] || { [ -e "$dir" ] && [ ! -d "$dir" ]; }; then
      return 1
    fi
  done
  if [ -L "$rec" ] || { [ -e "$rec" ] && [ ! -f "$rec" ]; }; then
    return 1
  fi
}

# _record_lead_session <engine> <id> — record which engine session is the
# lead's, as `<engine> <id>` in $crew_dir/leads/<branch>. Not under artifacts/,
# which is granted to workers. Only a lead launch writes it: role panes share
# the worktree and must never claim the lead's session.
_record_lead_session() {
  local rec="$crew_dir/leads/$branch" tmp
  if ! _lead_record_safe; then
    echo "dispatch: $rec is a symlink or not a regular file — not recording the lead session" >&2
    return 1
  fi
  (
    umask 077
    mkdir -p "$(dirname "$rec")"
    tmp="$(mktemp "$(dirname "$rec")/.lead.XXXXXX")"
    printf '%s %s\n' "$1" "$2" >"$tmp"
    mv -f -- "$tmp" "$rec"
  )
}

# Mirrors crew/internal/sup/capability; its shell drift test guards these three values.
_sup_engines=(claude:pre_minted pi:pre_minted)
_sup_pre_minted_re='^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
_sup_server_minted_re='^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$'

# _sup_engine_source <engine> — print the engine's session-id source, or fail
# when the engine is not registered.
_sup_engine_source() {
  local e
  for e in "${_sup_engines[@]}"; do
    [[ ${e%%:*} == "$1" ]] || continue
    printf '%s\n' "${e#*:}"
    return 0
  done
  return 1
}

# _sup_headless_engine <engine> — succeed when a supervisor drives the engine.
_sup_headless_engine() {
  _sup_engine_source "$1" >/dev/null
}

# _sup_session_id_ok <engine> <id> — succeed when <id> has the shape the
# engine's session ids take.
_sup_session_id_ok() {
  # The ranges must match Go's ASCII-only patterns; a UTF-8 collation would
  # also accept letters and digits such as é or ٣.
  local e LC_ALL=C
  for e in "${_sup_engines[@]}"; do
    [[ ${e%%:*} == "$1" ]] || continue
    case "${e#*:}" in
    pre_minted) [[ $2 =~ $_sup_pre_minted_re ]] ;;
    server_minted) [[ $2 =~ $_sup_server_minted_re ]] ;;
    *) return 1 ;;
    esac
    return
  done
  return 1
}

# _sup_session_id_any <id> — succeed when <id> is valid for some registered
# engine.
_sup_session_id_any() {
  local e
  for e in "${_sup_engines[@]}"; do
    _sup_session_id_ok "${e%%:*}" "$1" && return 0
  done
  return 1
}

# _sup_engine_list [name...] — print the registered engine names as
# "a, b and c"; with arguments, only the registered engines among them.
_sup_engine_list() {
  local out="" e name i=0 n=0 names=()
  for e in "${_sup_engines[@]}"; do
    name=${e%%:*}
    if (($# > 0)); then
      case " $* " in *" $name "*) ;; *) continue ;; esac
    fi
    names+=("$name")
  done
  n=${#names[@]}
  for name in "${names[@]}"; do
    i=$((i + 1))
    if ((i == 1)); then
      out="$name"
    elif ((i == n)); then
      out+=" and $name"
    else
      out+=", $name"
    fi
  done
  printf '%s\n' "$out"
}

# _own_session_transcript <engine> <worktree> <uuid> — print the claude or pi
# transcript of session <uuid> in <worktree>'s own session bucket, or fail. A
# worker-written id (session.json) is checked here; an all-projects glob would
# accept another worktree's session.
_own_session_transcript() {
  local f agent_dir
  case "$1" in
  claude)
    f="${CLAUDE_CONFIG_DIR:-$HOME/.claude}/projects/${2//[^A-Za-z0-9]/-}/$3.jsonl"
    ;;
  pi)
    agent_dir="$(crew pi-agent-dir 2>/dev/null)" || return 1
    [[ $agent_dir == /* ]] || return 1
    # pi's bucket: the cwd with separators and colons as dashes, wrapped in --.
    for f in "$agent_dir/sessions/--$(printf '%s' "${2#/}" | tr '/\\:' '---')--"/*_"$3".jsonl; do
      [ -f "$f" ] && [ ! -L "$f" ] && break
    done
    ;;
  *) return 1 ;;
  esac
  if [ ! -f "$f" ] || [ -L "$f" ]; then
    return 1
  fi
  printf '%s\n' "$f"
}

# ssh Host aliases are written github.com-<name>. Anything else (a lookalike
# host, an extra @, a slash) is not GitHub.
_github_ssh_host() {
  local host
  host="$(printf '%s' "$1" | tr '[:upper:]' '[:lower:]')"
  [ "$host" = github.com ] && return 0
  [[ $host =~ ^github\.com-[^@/]+$ ]]
}

# owner/repo from a GitHub path. A trailing slash may sit before or after
# `.git` (`repo/.git`, `repo.git/`, `repo/`). Empty when it is not one slug.
_tracker_slug_from_path() {
  local path="$1"
  while [[ $path == */ ]]; do
    path="${path%/}"
  done
  if [[ $path == *.git ]]; then
    path="${path%.git}"
    while [[ $path == */ ]]; do
      path="${path%/}"
    done
  fi
  if [[ $path =~ ^[^/[:space:]]+/[^/[:space:]]+$ ]]; then
    printf '%s\n' "$path"
  fi
  return 0
}

# _repo_name <git-common-dir> — the bare repo name: a main checkout's `.git` takes its parent's name, a bare-style `<name>.git` loses the suffix.
_repo_name() {
  local repo
  repo=$(basename "$1")
  if [ "$repo" = .git ]; then
    repo=$(basename "$(dirname "$1")")
  else
    repo=${repo%.git}
  fi
  printf '%s\n' "$repo"
}

# _origin_slug — owner/repo of the configured origin when it is a GitHub URL,
# else nothing. Configured origin, not `git remote get-url`: that applies
# insteadOf and would hide a GitHub slug behind a rewritten local path. https
# userinfo is discarded and never printed.
_origin_slug() {
  local url="" rest="" host="" path=""
  url="$(git config --get remote.origin.url 2>/dev/null || true)"
  case "$url" in
  https://*)
    rest="${url#https://}"
    rest="${rest##*@}"
    host="${rest%%/*}"
    host="$(printf '%s' "$host" | tr '[:upper:]' '[:lower:]')"
    if [ "$host" = github.com ] && [ "$rest" != "$host" ]; then
      path="${rest#*/}"
    fi
    ;;
  ssh://git@*/*)
    rest="${url#ssh://git@}"
    host="${rest%%/*}"
    if _github_ssh_host "$host"; then
      path="${rest#*/}"
    fi
    ;;
  git://*/*)
    rest="${url#git://}"
    host="${rest%%/*}"
    host="$(printf '%s' "$host" | tr '[:upper:]' '[:lower:]')"
    if [ "$host" = github.com ]; then
      path="${rest#*/}"
    fi
    ;;
  git@*:*)
    rest="${url#git@}"
    host="${rest%%:*}"
    if _github_ssh_host "$host"; then
      path="${rest#*:}"
    fi
    ;;
  *) path="" ;;
  esac
  if [ -n "$path" ]; then
    _tracker_slug_from_path "$path"
  fi
  return 0
}

# _resolve_dir <OUT_VAR> <ENV_VAR> <baked> <label> — resolve a DISPATCHER_*_DIR
# override against the baked default (#303). A shell or tmux server that
# outlives a rebuild keeps the previous build's export, so an override under the
# baked path's store root is kept only when its content equals the baked dir's:
# the current build's export sits at a different store path than the baked
# projection but holds the same files. A checkout override always wins, as does
# any override in a raw script (baked is not absolute). diff sits in an `if`
# because its exit 1 means "differs", not failure. A relative override is
# refused: a launched session runs in a task worktree, whose files a diff
# controls, and would resolve it there.
# A stale value is ignored with a notice and unset, so later diagnostics do not
# name it.
_resolve_dir() {
  local out="$1" var="$2" baked="$3" label="$4" val="${!2:-}"
  if [ -z "$val" ]; then
    printf -v "$out" '%s' "$baked"
    return 0
  fi
  if [[ $val != /* ]]; then
    echo "$label: $var must be an absolute path, got: $val" >&2
    exit 1
  fi
  # The dirs are spliced into launch scripts and their prompts, and a role
  # launched by --spawn-role inherits this env from the worker (#470).
  if [[ ! $val =~ ^/[A-Za-z0-9._/+@-]*$ ]]; then
    echo "$label: $var must not contain shell metacharacters or spaces, got: ${val@Q}" >&2
    exit 1
  fi
  if [[ $baked == /* && $val == "${baked%/*}"/* && $val != "$baked" ]] &&
    ! diff -rq -- "$val" "$baked" >/dev/null 2>&1; then
    echo "$label: ignoring stale $var from a previous build: $val; using $baked" >&2
    unset "$var"
    printf -v "$out" '%s' "$baked"
    return 0
  fi
  printf -v "$out" '%s' "$val"
}

# canonical_engine <id> — grok is the engine id; cursor is a deprecated alias.
canonical_engine() {
  case "$1" in
  cursor) printf 'grok' ;;
  *) printf '%s' "$1" ;;
  esac
}

# _canon_parsed_engine <varname> <label> — deprecate a parsed cursor token,
# then store the canonical id in the named variable.
_canon_parsed_engine() {
  local _n="$1" _label="$2" _v
  _v="${!_n}"
  if [ "$_v" = cursor ]; then
    echo "$_label: --agent cursor is deprecated; use --agent grok" >&2
  fi
  printf -v "$_n" '%s' "$(canonical_engine "$_v")"
}

# Rewrite DISPATCH_ENGINES tokens to canonical ids. A whitespace-only value
# stays as-is so it still enables nothing.
_canonicalize_dispatch_engines() {
  local tok canon out=""
  [ -n "${DISPATCH_ENGINES:-}" ] || return 0
  case "$DISPATCH_ENGINES" in
  *[![:space:]]*) ;;
  *) return 0 ;;
  esac
  # shellcheck disable=SC2086 # intentional split of the space-separated roster
  for tok in $DISPATCH_ENGINES; do
    canon="$(canonical_engine "$tok")"
    case " $out " in
    *" $canon "*) ;;
    *) out="${out:+$out }$canon" ;;
    esac
  done
  DISPATCH_ENGINES="$out"
}

engine_cli() {
  case "$1" in
  grok | cursor) printf 'cursor-agent' ;;
  *) printf '%s' "$1" ;;
  esac
}

engine_enabled() {
  case " ${DISPATCH_ENGINES:-$ENGINES_ALL} " in
  *" $1 "*) return 0 ;;
  esac
  return 1
}

# _settings_load — resolve the settings (dispatch-config) into $settings. A
# set env var is kept verbatim, so a whitespace-only DISPATCH_ENGINES still
# enables nothing; the resolver fills only what env leaves empty, unexported.
_settings_load() {
  settings="$("${DISPATCH_CONFIG_BIN:-$dispatch_config_default}")"
  [ -n "${DISPATCH_ENGINES:-}" ] || DISPATCH_ENGINES="$(jq -r '.engines // [] | join(" ")' <<<"$settings")"
  [ -n "${DISPATCH_GRANT_ROOTS:-}" ] || DISPATCH_GRANT_ROOTS="$(jq -r '.grantRoots // [] | join(":")' <<<"$settings")"
  _canonicalize_dispatch_engines
}

# _glob_match <model> — true when <model> matches one of the bash globs on
# stdin, one per line.
_glob_match() {
  local glob
  while IFS= read -r glob; do
    # shellcheck disable=SC2053 # the unquoted RHS is the glob
    if [[ $1 == $glob ]]; then return 0; fi
  done
  return 1
}

# _exact_match <model> — true when <model> equals one of the lines on stdin,
# one per line.
_exact_match() {
  local x
  while IFS= read -r x; do
    if [ "$x" = "$1" ]; then return 0; fi
  done
  return 1
}

# _model_class <agent> <model> — <model>'s class (cheap|standard|premium) when
# the model catalog lists it under a `classes` pattern (model-resolve's
# class_of), else nothing. No catalog file means nothing, without running the
# resolver.
_model_class() {
  local t out
  [ -e "$model_catalog" ] || return 0
  t="$(jq -r --arg a "$1" '. as $s | first(.modelMap[$a] // {} | keys_unsorted[] | select($s.classes[$a].tiers[.] != null)) // empty' <<<"$settings")"
  [ -n "$t" ] || return 0
  out="$("$BASH" "$model_resolve_bin" "$1" "$t" "$model_catalog" "$model_class_state" "$2" <<<"$settings" 2>/dev/null)" || {
    echo "dispatch: warning: model-resolve failed for $1; no @class ladder item matches '$2'" >&2
    return 0
  }
  jq -r '.class_of | strings' <<<"$out" 2>/dev/null || true
}

# _class_item <model> <item> <class> — true when an @class ladder item admits
# <model>: `@C` when <class> (the model's _model_class) is C, `@C:<glob>` when
# it is and the glob matches too.
_class_item() {
  local c="${2#@}" g=""
  if [[ $c == *:* ]]; then
    g="${c#*:}" c="${c%%:*}"
  fi
  [ -n "$3" ] && [ "$c" = "$3" ] || return 1
  # shellcheck disable=SC2053 # the unquoted RHS is the glob
  [ -z "$g" ] || [[ $1 == $g ]]
}

# _escalation_hop <agent> <tier> <failed> <model> <inRow|outOfRow> — the
# baseline of the first escalation rule whose `failed` items match <failed>,
# when that rule's <kind> list admits <model> (inRow: a glob or @class item;
# outOfRow: an exact id, never a class, since it widens what the tier gate
# admits). Prints nothing otherwise. An @class item (_class_item) is consulted
# only when a model catalog exists, so with none every rule resolves exactly as
# its globs and ids do; no model id starts with @, so a glob match never takes
# one.
_escalation_hop() {
  local rule="" i glob baseline item c3="" c4="" k3="" k4=""
  while IFS=$'\t' read -r i glob; do
    # shellcheck disable=SC2053 # the unquoted RHS is the glob
    if [[ $glob == @* ]]; then
      [ -e "${model_catalog:-}" ] || continue
      [ -n "$k3" ] || { c3="$(_model_class "$1" "$3")" k3=1; }
      _class_item "$3" "$glob" "$c3" || continue
      rule="$i"
      break
    elif [[ $3 == $glob ]]; then
      rule="$i"
      break
    fi
  done < <(jq -r --arg a "$1" --arg t "$2" '.escalation[$a][$t] // [] | to_entries[] | "\(.key)\t\(.value.failed[])"' <<<"$settings")
  [ -n "$rule" ] || return 0
  if {
    read -r baseline
    if [ "$5" = inRow ]; then _glob_match "$4"; else _exact_match "$4"; fi
  } < <(jq -r --arg a "$1" --arg t "$2" --argjson i "$rule" --arg k "$5" '.escalation[$a][$t][$i] | .baseline, (.[$k] // [])[]' <<<"$settings"); then
    printf '%s' "$baseline"
    return 0
  fi
  [ "$5" = inRow ] && [ -e "${model_catalog:-}" ] || return 0
  while IFS= read -r item; do
    [ -n "$k4" ] || { c4="$(_model_class "$1" "$4")" k4=1; }
    if _class_item "$4" "$item" "$c4"; then
      printf '%s' "$baseline"
      return 0
    fi
  done < <(jq -r --arg a "$1" --arg t "$2" --argjson i "$rule" '.escalation[$a][$t][$i] | (.inRow // [])[] | select(startswith("@"))' <<<"$settings")
}

# _class_sigil <agent> <tier> <@class> — the model id a positional or role
# @cheap, @standard or @premium names (docs/model-classes.md D6): model-resolve's
# default for <tier>'s row when that row's class is <class>, else for <agent>'s
# first row of that class in trivial, standard, deep order. The catalog and
# class-state caches feed it; with neither it is the seed default (claude, which
# has no catalog, gets its alias: D8). Admission is not checked here: the tier
# gate does that. Prints the id, or says why on stderr and fails: an unknown
# class, no tier row taking its default from the class (pi has none for
# premium, though deep admits premium ids), or a resolver that fails.
_class_sigil() {
  local c="${3#@}" t out
  case "$c" in
  cheap | standard | premium) ;;
  auto)
    echo "dispatch: @auto resolves only as dispatch's positional model (a routing-trial arm or the tier's class); name a model or a class sigil here" >&2
    return 1
    ;;
  *)
    echo "dispatch: unknown model class '$3' — a class sigil is @cheap, @standard or @premium" >&2
    return 1
    ;;
  esac
  t="$(jq -r --arg a "$1" --arg t "$2" --arg c "$c" '. as $s | ($s.classes[$a].tiers // {}) as $r
    | first(($t, "trivial", "standard", "deep") | select($r[.].class == $c and ($s.modelMap[$a][.] | type) == "object")) // empty' <<<"$settings")"
  if [ -z "$t" ]; then
    echo "dispatch: $3 names no $1 model — no $1 tier row takes its default from class $c (classes.$1.tiers), so the class has no default; name a model id instead (dispatch --models lists them)" >&2
    return 1
  fi
  out="$("$BASH" "$model_resolve_bin" "$1" "$t" "$model_catalog" "$model_class_state" <<<"$settings")" || out=""
  out="$(jq -ces 'if length == 1 and (.[0] | type) == "object" then .[0] else empty end
    | walk(if type == "string" then gsub("[[:cntrl:]\\p{Cf}]"; "") else . end)' <<<"$out" 2>/dev/null)" || out=""
  jq -r '.warnings[]? | strings | "dispatch: warning: " + .' <<<"$out" >&2 2>/dev/null || true
  out="$(jq -r '.default | strings' <<<"$out" 2>/dev/null)" || out=""
  if [ -z "$out" ]; then
    echo "dispatch: $3 names no $1 model — model-resolve gave no default for the $1 $t row" >&2
    return 1
  fi
  printf '%s\n' "$out"
}

# _tier_class <agent> <tier> — the tier row's class (classes.<agent>.tiers.<tier>.class), or nothing.
_tier_class() {
  jq -r --arg a "$1" --arg t "$2" '.classes[$a].tiers[$t].class // empty' <<<"$settings"
}

# _worker_protocol_files <agent> — the worker protocol files a lead of <agent>
# reads: the core and every phase file, as the claude or pi render, or the
# sources for codex and cursor.
_worker_protocol_files() {
  local stem suffix=
  case $1 in
  claude) suffix=.claude ;;
  pi) suffix=.pi ;;
  esac
  for stem in WORKER_PROTOCOL WORKER_GRID WORKER_REBASE WORKER_PLAN WORKER_EXECUTE WORKER_REVIEW WORKER_SHIP; do
    printf '%s\n' "$stem$suffix.md"
  done
}

# _worker_protocol_file <agent> <protocol> — print the single lead protocol
# filename for <agent> and <protocol> ("light" or "full"; anything else falls
# back to "full").
_worker_protocol_file() {
  local stem=WORKER_PROTOCOL suffix=
  if [ "${2:-}" = light ]; then
    stem=WORKER_PROTOCOL_LIGHT
  fi
  case "$1" in
  claude) suffix=.claude ;;
  pi) suffix=.pi ;;
  esac
  printf '%s\n' "$stem$suffix.md"
}

# _default_protocol <agent> <model> — print "light" or "full" for <agent> and
# <model> from $settings.protocolDefaults and $settings.classes, with no
# dependency on $model_catalog.
_default_protocol() {
  jq -r --arg a "$1" --arg m "${2:-}" '
    def glob_re:
      "\\A" + (explode | map(
        if . == 42 then ".*" elif . == 63 then "."
        else ([.] | implode) | if test("\\A[A-Za-z0-9_]\\z") then . else "\\" + . end end
      ) | join("")) + "\\z";
    def matches_glob($m; $g): $m | test($g | glob_re);
    (.protocolDefaults.byEngine[$a] // {}) as $e
    | . as $s
    | (first(["premium", "standard", "cheap"][] as $c
        | select(($s.classes[$a][$c] // [])
            | any((if type == "object" then .glob else . end) as $g
              | ($g | type) == "string" and matches_glob($m; $g)))
        | $c) // "") as $cls
    | if ($e.models // []) | any(matches_glob($m; .)) then "light"
      elif $cls != "" and (($e.classes // []) | index($cls) != null) then "light"
      elif ($e.default // "") | IN("light", "full") then $e.default
      else (.protocolDefaults.default // "full")
      end
  ' <<<"$settings"
}

# _trusted_recorded_protocol <events_log> <branch> <task_record> [crew_id] — resolve the
# recorded protocol ("light" or "full") only from trusted dispatcher-written
# sources (events_log or task_record header), never worktree WORKER_TASK.md.
_trusted_recorded_protocol() {
  local events_log="${1:-}" branch="${2:-}" task_record="${3:-}" crew_id="${4:-}" p=""
  if [ -n "$events_log" ] && [ -f "$events_log" ] && [ -r "$events_log" ]; then
    p="$(jq -nrR --arg b "$branch" --arg c "$crew_id" \
      '[inputs | fromjson? | objects | select((.kind == "dispatch" or .kind == "resume") and .branch == $b and ($c == "" or .crew_id == $c) and (.protocol? | strings | IN("light", "full")))] | (.[-1].protocol // empty)' \
      "$events_log" 2>/dev/null || true)"
    if [ "$p" = light ] || [ "$p" = full ]; then
      printf '%s\n' "$p"
      return 0
    fi
  fi
  if [ -n "$task_record" ] && [ -f "$task_record" ] && [ ! -L "$task_record" ] && [ -r "$task_record" ]; then
    p="$(sed -n '/^$/q; s/^protocol: //p' "$task_record" 2>/dev/null | head -n 1 | tr -d '[:space:]' || true)"
    if [ "$p" = light ] || [ "$p" = full ]; then
      printf '%s\n' "$p"
      return 0
    fi
  fi
  printf 'full\n'
}

# _require_protocol_files <dir> <label> <file...> — abort before any scaffolding if
# a required protocol file is missing from $PROTOCOL_DIR. $DISPATCHER_PROTOCOL_DIR
# can point at a stale checkout (#177); this stops the launch instead of
# spawning an engine against a missing --append-system-prompt(-file) target.
_require_protocol_files() {
  local dir="$1" label="$2" f missing=()
  shift 2
  for f in "$@"; do
    [ -f "$dir/$f" ] || missing+=("$f")
  done
  [ "${#missing[@]}" -eq 0 ] && return 0
  local override=""
  [ -n "${DISPATCHER_PROTOCOL_DIR:-}" ] && override=" (DISPATCHER_PROTOCOL_DIR=$DISPATCHER_PROTOCOL_DIR)"
  echo "$label: missing protocol file(s) in \$PROTOCOL_DIR ($dir)${override}: ${missing[*]} — refusing to launch" >&2
  exit 1
}

# _check_protocol_rev <dir> <label> — refuse a protocol directory whose content
# does not match the launcher's baked revision, read from $stamped_rev (#184,
# #193). The build substitutes the content hash of adapters/core/protocols into
# the launcher's own `stamped_rev=` line (this file carries no token itself);
# at runtime this recomputes the same hash from the files actually in $dir and
# refuses a mismatch before any scaffolding. The rule is byte-identical to
# flake.nix's: the directory's files (dotfiles included, matching readDir),
# names sorted byte-wise (matching builtins.attrNames), each hashed —
# `name:sha256;` entries, sha256 of the concatenation, first 16 hex chars. It
# is pinned against the Nix implementation by tests/module.bats, including an
# edge-case dir (dotfile, prefix-named pair) where a naive line-sort or a
# non-dotglob glob would diverge. A stale store path held by a long-lived
# DISPATCHER_PROTOCOL_DIR export is ignored by _resolve_dir before this check;
# what is refused here is a checkout whose content drifted from the script's
# build — it hashes differently. There is no committed PROTOCOL_REV file left
# to go stale, so two PRs editing different protocol files can merge in either
# order. Six small files hash in a few milliseconds. A raw checkout script
# (marker unsubstituted) cannot bind a revision and skips with a one-line
# warning.
_check_protocol_rev() {
  local dir="$1" label="$2" dir_rev entries=""
  local names=() file name sig
  # The sentinel is the placeholder's *shape*, not the literal: flake.nix's
  # replaceStrings (and a test's sed) rewrite every occurrence of the token,
  # so a literal comparison would make a substituted script skip its own
  # check. A baked rev (16 hex chars) never starts with @.
  if [[ $stamped_rev == @* ]]; then
    echo "$label: unsubstituted protocol revision (raw checkout script) — skipping the protocol revision consistency check" >&2
    return 0
  fi
  # Names only, not `name:hash;` lines: sorting full lines diverges from
  # attrNames when one name is a prefix of another ('X' vs 'X1' — line-sort
  # puts X1 first because '1' < ':'). dotglob makes the glob see dotfiles the
  # way readDir does; nullglob keeps an empty dir from globbing a literal '*'
  # into the file set. Sorting by name then hashing in that order mirrors
  # flake.nix's attrNames + map exactly.
  shopt -s dotglob nullglob
  for file in "$dir"/*; do
    [ -f "$file" ] || continue
    names+=("$(basename "$file")")
  done
  shopt -u dotglob nullglob
  if [ ${#names[@]} -gt 0 ]; then
    mapfile -t names < <(printf '%s\n' "${names[@]}" | LC_ALL=C sort)
  fi
  for name in "${names[@]}"; do
    sig="$(sha256sum "$dir/$name" | cut -d' ' -f1)"
    entries+="${name}:${sig};"$'\n'
  done
  # The newlines are a construction convenience only — strip them before
  # hashing, matching flake.nix's concatStringsSep "" (clean line-join with no
  # separator).
  dir_rev="$(printf '%s' "$entries" | tr -d '\n' | sha256sum | cut -d' ' -f1 | cut -c1-16)"
  if [ "$dir_rev" != "$stamped_rev" ]; then
    echo "$label: protocol directory version mismatch — refusing to launch" >&2
    echo "$label:   script protocol revision: $stamped_rev" >&2
    echo "$label:   \$PROTOCOL_DIR content revision: $dir_rev" >&2
    echo "$label:   \$PROTOCOL_DIR: $dir" >&2
    if [ -n "${DISPATCHER_PROTOCOL_DIR:-}" ]; then
      echo "$label:   DISPATCHER_PROTOCOL_DIR override: $DISPATCHER_PROTOCOL_DIR" >&2
      echo "$label:   remedy: unset DISPATCHER_PROTOCOL_DIR, or point it at a checkout matching this build" >&2
    fi
    exit 1
  fi
}

# theme_colour <thm-name> <fallback> — a tmux colour expression that prefers
# the theme's #{@thm_<name>} and falls back to <fallback> when tmux-og has not
# set it (tmux expands an unset option to empty, so `fg=` would be dropped
# silently and the glyph would inherit whatever colour preceded it).
theme_colour() { printf '#{?#{@thm_%s},#{@thm_%s},%s}' "$1" "$1" "$2"; }

# state_glyph <restore> — the state→glyph+colour widget shared by the lead's
# window border and every role pane's border. <restore> is re-emitted after the
# glyph so the rest of the label keeps the border's own tint. tmux evaluates
# the #{?} branches at render time, so @crew_state can change without the
# format being re-set. Unknown/empty state renders the idle glyph.
state_glyph() {
  local restore="$1" c_work c_idle c_block c_done c_fail
  c_work="$(theme_colour green green)"
  c_idle="$(theme_colour overlay_1 colour240)"
  c_block="$(theme_colour peach colour180)"
  c_done="$(theme_colour green green)"
  c_fail="$(theme_colour red red)"
  printf '#{?#{==:#{@crew_state},working},#[fg=%s]●#[fg=%s],#{?#{==:#{@crew_state},idle},#[fg=%s]○#[fg=%s],#{?#{==:#{@crew_state},blocked},#[fg=%s]⚠#[fg=%s],#{?#{==:#{@crew_state},done},#[fg=%s]✓#[fg=%s],#{?#{==:#{@crew_state},pr_open},#[fg=%s]✓#[fg=%s],#{?#{==:#{@crew_state},failed},#[fg=%s]✗#[fg=%s],#{?#{==:#{@crew_state},exited},#[fg=%s]✗#[fg=%s],#{?#{==:#{@crew_state},migrated},#[fg=%s]→#[fg=%s],#[fg=%s]○#[fg=%s]}}}}}}}}' \
    "$c_work" "$restore" "$c_idle" "$restore" "$c_block" "$restore" \
    "$c_done" "$restore" "$c_done" "$restore" "$c_fail" "$restore" \
    "$c_fail" "$restore" "$c_idle" "$restore" "$c_idle" "$restore"
}

grid_lead_format() {
  printf ' %s #[bold]#{@crew_name}#[nobold] lead · #{@crew_state}#{?#{==:#{@crew_source},watchdog}, (watchdog),}#{?#{@crew_detail}, · #{@crew_detail},}#{?#{@crew_dispatcher_host}, · ⇄ #{@crew_dispatcher_host},} ' "$(state_glyph '#{@crew_color}')"
}

# _dash_side_wanted <pane or empty> — true when the crew dash should open as the
# dispatcher's side panel: auto-open is on, placement is not float, and the side
# dash can actually open (a tmux pane and tmux-crew-dash). Without that the
# roster diagram keeps its own auto-open, so no session is left with neither.
_dash_side_wanted() {
  [ "$(jq -r '.dashAutoOpen | if . == false then "false" else "true" end' <<<"$settings")" = true ] || return 1
  [ "$(jq -r '.dashPlacement // "side"' <<<"$settings")" = side ] || return 1
  [ -n "${TMUX:-}" ] && [ -n "${1:-}" ] || return 1
  command -v tmux-crew-dash >/dev/null 2>&1
}

# _roster_auto_open_explicit — true when rosterDiagram.autoOpen came from a
# layer or env var, not the shipped default. A failed probe reads as the default.
_roster_auto_open_explicit() {
  local origin
  origin="$("${DISPATCH_CONFIG_BIN:-$dispatch_config_default}" --show-origin 2>/dev/null |
    jq -r '.rosterDiagram.autoOpen.origin // "base"' 2>/dev/null)" || origin=base
  [ -n "$origin" ] && [ "$origin" != base ]
}

# _ensure_roster_render <crew_id> <pane or empty> — start the crew's roster
# renderer, or retarget a running one. crew accepts the pane only when its shell
# is an ancestor of the crew process, so the call is synchronous (--detach
# returns at once): a nohup'd child can be reparented after this script exits,
# which would defeat that check. `if . == false` because `// true` would turn
# an explicit false into true. Under a side dash the diagram still renders (the
# aeye filmstrip has it) but does not open, unless autoOpen was set explicitly.
_ensure_roster_render() {
  local flags=()
  [ -z "$2" ] || flags+=(--pane "$2")
  if [ "$(jq -r '.rosterDiagram.autoOpen | if . == false then "false" else "true" end' <<<"$settings")" = false ]; then
    flags+=(--no-open)
  elif _dash_side_wanted "$2" && ! _roster_auto_open_explicit; then
    flags+=(--no-open)
  fi
  local err rc=0
  err=$(CREW_ID="$1" crew roster-render --crew "$1" ${flags[@]+"${flags[@]}"} --detach 2>&1 >/dev/null) || rc=$?
  [ "$rc" -eq 0 ] || echo "dispatcher: roster-render: ${err:-exit $rc}" >&2
  return 0
}

# _ensure_card_writer <crew_id> — start the cards-only roster daemon on the
# remote side of a --host launch: it stamps the worker window cards the
# controller's mirror reads, with no diagram, pane or open. Never fails the
# dispatch.
_ensure_card_writer() {
  local err rc=0
  err=$(CREW_ID="$1" crew roster-render --crew "$1" --cards-only --detach 2>&1 >/dev/null) || rc=$?
  [ "$rc" -eq 0 ] || echo "dispatcher: roster-render: ${err:-exit $rc}" >&2
  return 0
}

# _ensure_crew_dash <pane or empty> — open (or focus) the crew dash beside the
# dispatcher pane: its side panel under dashPlacement side, else a float. Never
# fails the dispatch: tmux-crew-dash de-duplicates, and --detached keeps focus
# where it is.
_ensure_crew_dash() {
  [ "$(jq -r '.dashAutoOpen | if . == false then "false" else "true" end' <<<"$settings")" = true ] || return 0
  [ -n "${TMUX:-}" ] && [ -n "${1:-}" ] || return 0
  command -v tmux-crew-dash >/dev/null 2>&1 || return 0
  local flags=(--detached)
  _dash_side_wanted "$1" && flags=(--side --detached)
  tmux-crew-dash "${flags[@]}" "$1" >/dev/null 2>&1 || true
}

# _close_crew_dash_children <pane or empty> — close the panes parented to the
# dispatcher pane (the dash) when the launcher exits for good. tmux-og closes
# children on pane exit, but the launcher's pane shell outlives the dispatcher.
# Unconditional on settings: it is a no-op when no dash was opened. Never fails
# the exit.
_close_crew_dash_children() {
  [ -n "${TMUX:-}" ] && [ -n "${1:-}" ] || return 0
  command -v tmux-pane-chain >/dev/null 2>&1 || return 0
  tmux-pane-chain close-children "$1" >/dev/null 2>&1 || true
}

# shell_quote <var> <text> — set <var> to <text> as ONE single-quoted shell word,
# for splicing into a tmux send-keys command line the pane's own shell re-parses.
# ' and \ are closed out of the quotes and escaped outside them, the one form
# bash and fish agree on: fish (the pane shell) reads \\ and \' as escapes even
# inside single quotes. Not printf %q: that emits $'…' for non-printables or
# under a C locale, which fish cannot parse.
shell_quote() {
  local -n _out="$1"
  local _text="$2" _res="" _c _i
  for ((_i = 0; _i < ${#_text}; _i++)); do
    _c="${_text:_i:1}"
    case "$_c" in
    "'") _res+="'\\''" ;;
    \\) _res+="'\\\\'" ;;
    *) _res+="$_c" ;;
    esac
  done
  _out="'$_res'"
}

# remux_command <var> <dir> <crew> <argv...> — set <var> to the line tmux-remux
# execs through the user's shell on restore, or return 1 with <var> empty. Every
# word is single-quoted, which is literal in fish, bash, zsh and sh alike; a
# word holding `'`, a control character or an empty string is refused, and so
# is `\`, because fish reads `\'` and `\\` specially inside single quotes. `exec`
# replaces the restore shell, so the relaunched chain has no shell parent.
remux_command() {
  local -n _rc_out="$1"
  local _rc_dir="$2" _rc_crew="$3" _rc_w
  shift 3
  _rc_out=''
  for _rc_w in "$_rc_dir" "$_rc_crew" "$@"; do
    case "$_rc_w" in
    '' | *"'"* | *\\* | *[[:cntrl:]]*) return 1 ;;
    esac
  done
  _rc_out="cd '$_rc_dir' && exec env CREW_ID='$_rc_crew'"
  for _rc_w in "$@"; do
    _rc_out+=" '$_rc_w'"
  done
}

# remux_stamp <pane> <cmd> — pin <cmd> as the pane's relaunch so remux's generic
# hook leaves it alone; pinning drops the owner mark. Best effort: inert
# without tmux-remux.
remux_stamp() {
  tmux set-option -p -t "$1" @remux_relaunch "$2" 2>/dev/null || true
  tmux set-option -p -t "$1" @remux_relaunch_pinned 1 2>/dev/null || true
  tmux set-option -pu -t "$1" @remux_relaunch_owner 2>/dev/null || true
}

# remux_pin_clear <pane> — pin the pane with no relaunch, so restore starts
# nothing there.
remux_pin_clear() {
  tmux set-option -p -t "$1" @remux_relaunch_pinned 1 2>/dev/null || true
  tmux set-option -pu -t "$1" @remux_relaunch 2>/dev/null || true
  tmux set-option -pu -t "$1" @remux_relaunch_owner 2>/dev/null || true
}

# remux_clear <pane> — hand the pane back to remux's generic hook.
remux_clear() {
  tmux set-option -pu -t "$1" @remux_relaunch 2>/dev/null || true
  tmux set-option -pu -t "$1" @remux_relaunch_pinned 2>/dev/null || true
}

# _launch_dir_ready — create $crew_dir/launch 0700.
_launch_dir_ready() {
  local _dir="$crew_dir/launch"
  # mkdir -p succeeds on a symlink to a dir, and every write would land in its target.
  if [ -L "$_dir" ] || { [ -e "$_dir" ] && [ ! -d "$_dir" ]; }; then
    echo "dispatch: $_dir is a symlink or not a directory — refusing to write a launch script" >&2
    exit 1
  fi
  # shellcheck disable=SC2174 # $crew_dir already exists; -m only needs to reach the new leaf, and chmod below covers a pre-existing one too
  mkdir -p -m 700 "$_dir"
  chmod 700 "$_dir"
}

# _launch_env_prefix <var> — the `-u DISPATCHER_*_DIR` and `NAME=value` words a
# launch script puts after `env`, pinning the launching process's resolved dirs.
_launch_env_prefix() {
  local -n _ep="$1"
  local _dirs="" _unset="" _n _v
  for _n in PROTOCOL SKILLS REVIEWERS CRITICS PI; do
    _v="${_n}_DIR"
    _v="${!_v:-}"
    if [[ $_v == /* ]]; then
      printf -v _dirs '%sDISPATCHER_%s_DIR=%q ' "$_dirs" "$_n" "$_v"
    else
      printf -v _unset '%s-u DISPATCHER_%s_DIR ' "$_unset" "$_n"
    fi
  done
  printf -v _dirs '%sDISPATCH_GRANT_ROOTS=%q ' "$_dirs" "${DISPATCH_GRANT_ROOTS:-:}"
  _ep="$_unset$_dirs"
}

# write_launch_script <var> <cmdline> [exit] — write <cmdline> into a fresh 0700
# script under $crew_dir/launch and set <var> to the short line that runs it. A
# new pane's shell is often not reading yet when send-keys types into it, and
# the tty's canonical buffer (1024 bytes on macOS) cuts a longer line and drops
# its Enter (#298) — so a pane is only ever typed `bash <path>`. `exec env`
# makes the engine the pane's foreground process itself, which every
# #{pane_current_command} liveness check reads. Files older than a week are
# pruned on the way in.
#
# With `exit` the script is named exit.* and deletes itself when it runs: a
# role's exit hook runs only when its engine returns, possibly weeks later, so
# the age prune never reaches it while its pane is alive. A reaped pane never
# runs the hook, so an old exit.* whose pane is gone is reclaimed instead
# (issue #343).
#
# The launching process's resolved DISPATCH_GRANT_ROOTS is always pinned — `:`
# when empty, which every reader takes as no roots — so a lead's
# `dispatch --spawn-role` validates grants against the roots its dispatcher
# used, never re-resolving them from the pane's (tmux server's) env or locked
# layer (#572).
write_launch_script() {
  local -n _launch="$1"
  local _dir="$crew_dir/launch" _file _quoted
  _launch_dir_ready
  find "$_dir" -type f -name 'launch.*' -mtime +7 -delete 2>/dev/null || true
  # An exit.* deletes itself when its engine returns, but a reaped pane never
  # runs it, so the file leaks (#343). Reclaim an old exit.* only once the pane
  # it names is gone; a reused pane id just delays deletion. tmux failing, or
  # listing no panes, deletes nothing (fail-safe).
  local _panes _ef _epane
  if _panes="$(tmux list-panes -a -F '#{pane_id}' 2>/dev/null)" && [ -n "$_panes" ]; then
    while IFS= read -r _ef; do
      _epane="$(sed -n "s/.*--pane '\(%[0-9][0-9]*\)'.*/\1/p" "$_ef" 2>/dev/null || true)"
      _epane="${_epane%%$'\n'*}"
      [ -n "$_epane" ] || continue
      printf '%s\n' "$_panes" | grep -qxF -- "$_epane" || rm -f -- "$_ef"
    done < <(find "$_dir" -type f -name 'exit.*' -mtime +7 2>/dev/null)
  fi
  if [ "${3:-}" = exit ]; then
    _file="$(mktemp "$_dir/exit.XXXXXX")"
    # shellcheck disable=SC2016 # the literal "$0" is the generated script's own, expanded when IT runs, not now
    printf '#!/usr/bin/env bash\nrm -f -- "$0"\nexec env -u DISPATCHER_PROTOCOL_DIR -u DISPATCHER_SKILLS_DIR -u DISPATCHER_REVIEWERS_DIR -u DISPATCHER_CRITICS_DIR -u DISPATCHER_PI_DIR %s\n' "$2" >"$_file"
  else
    local _envw
    _launch_env_prefix _envw
    _file="$(mktemp "$_dir/launch.XXXXXX")"
    printf '#!/usr/bin/env bash\nexec env %s%s\n' "$_envw" "$2" >"$_file"
  fi
  chmod 700 "$_file"
  shell_quote _quoted "$_file"
  _launch="bash $_quoted"
}

# write_launch_prompt <var> <text> — write <text> into a fresh 0600 file under
# $crew_dir/launch and set <var> to its path: crew sup reads the lead's first
# message from a file, and the prompt carries the task, so it stays owner-only.
# Files older than a week are pruned on the way in.
write_launch_prompt() {
  local -n _prompt_file="$1"
  local _dir="$crew_dir/launch" _file
  _launch_dir_ready
  find "$_dir" -type f -name 'prompt.*' -mtime +7 -delete 2>/dev/null || true
  _file="$(umask 077 && mktemp "$_dir/prompt.XXXXXX")"
  printf '%s' "$2" >"$_file"
  _prompt_file="$_file"
}

# _sup_ro_roots <var> — the ` --ro-root <dir>` flags crew sup run takes: the
# protocol, skills, reviewers and critics dirs launch_dir_args would grant.
_sup_ro_roots() {
  local -n _ro_out="$1"
  local _d _q
  _ro_out=""
  for _d in "$PROTOCOL_DIR" "$SKILLS_DIR" "$REVIEWERS_DIR" "$CRITICS_DIR"; do
    [[ $_d == /* ]] && [ -d "$_d" ] || continue
    shell_quote _q "$_d"
    _ro_out+=" --ro-root $_q"
  done
}

# _sup_prefix <var> <engine> <prompt> [resume] [extra] — the `crew sup run … -- `
# words the engine argv follows, with <prompt> in a 0600 file the supervisor
# sends as the lead's first user message. A fourth argument `resume` adds
# --resume; <extra> is a string of words placed right before the `--`. A claude
# lead launches with --permission-mode auto, which --launch-mode names.
# --tmpdir names the private TMPDIR worker_tmp_env made, which the tool policy
# lets the worker write.
_sup_prefix() {
  local -n _sp="$1"
  local _pf _roots _qc _qw _qwt _qs _qf _qb _qt _res="" _lm=""
  [ "${4:-}" = resume ] && _res=" --resume"
  [ "$2" = claude ] && _lm=" --launch-mode auto"
  write_launch_prompt _pf "$3"
  _sup_ro_roots _roots
  shell_quote _qc "$crew_id"
  shell_quote _qw "$worker_id"
  shell_quote _qwt "$wt_path"
  shell_quote _qs "$lead_sid"
  shell_quote _qf "$_pf"
  shell_quote _qb "$branch"
  shell_quote _qt "$(worker_tmpdir_path "$wt_path")"
  _sp="crew sup run --crew $_qc --worker $_qw --engine $2 --work $_qwt --session $_qs$_res --prompt-file $_qf --policy tool --branch $_qb --tmpdir $_qt$_roots$_lm${5:-} -- "
}

# _sup_fresh_args <var> <execute prompt> <review prompt> — set <var> to the
# ` --lead-launcher … --review-prompt-file …` words that arm crew sup run's fresh
# seams, with both seam prompts in 0600 files.
_sup_fresh_args() {
  local -n _sf="$1"
  local _xf _rf _ql _qd _qn _qx _qr
  write_launch_prompt _xf "$2"
  write_launch_prompt _rf "$3"
  shell_quote _ql "$fresh_launcher"
  shell_quote _qd "$crew_dir"
  shell_quote _qn "$crew_dir/artifacts/$branch/handoff.md"
  shell_quote _qx "$_xf"
  shell_quote _qr "$_rf"
  _sf=" --lead-launcher $_ql --crew-dir $_qd --note $_qn --execute-prompt-file $_qx --review-prompt-file $_qr"
}

# headless_claude_args <var> <wt_path> — the words a headless claude lead adds:
# user-only settings and deny rules for settings and MCP config in the worktree.
headless_claude_args() {
  local -n _hc="$1"
  local _rule
  _hc=" --setting-sources user --disallowedTools"
  for _rule in "Edit(/$2/.claude/**)" "Write(/$2/.claude/**)" "Edit(/$2/.mcp.json)" "Write(/$2/.mcp.json)"; do
    printf -v _hc '%s %q' "$_hc" "$_rule"
  done
}

# recorded_branched_from <log> <branch> <repo> — print the branched_from commit
# of the newest dispatch row for <branch> and <repo> in <log> that carries one
# (hex-validated), or nothing. Only a create dispatch writes it. Rows are not
# authenticated against a same-uid raw write to the log.
recorded_branched_from() {
  [ -f "$1" ] || return 0
  jq -nrR --arg b "$2" --arg r "$3" '[inputs | fromjson? | objects | select(.kind == "dispatch" and .branch == $b and ((.repo // $r) == $r)) | .branched_from | strings | select(test("^([0-9a-f]{40}|[0-9a-f]{64})$"))] | last // empty' "$1" 2>/dev/null || true
}

# The worker writes the shared common dir's objects/, so nothing read from it is
# trusted: every object the instruction walk needs is imported into a private,
# dispatcher-owned bare repo only after its bytes hash to its id, and all later
# parsing reads that private copy (no second read of the shared store).

# _ri_git <priv> <git args…> — git on the private repo: no replace refs, no hooks, literal pathspecs.
_ri_git() {
  local priv="$1"
  shift
  GIT_NO_REPLACE_OBJECTS=1 env -u GIT_GLOB_PATHSPECS -u GIT_NOGLOB_PATHSPECS -u GIT_ICASE_PATHSPECS git --git-dir="$priv" --literal-pathspecs -c core.hooksPath=/dev/null "$@"
}

# _ri_import <priv> <common> <type> <oid> <path> — copy the object into <priv>
# once its bytes hash to <oid>; a failure sets _ri_bad. hash-object -w stores
# exactly the bytes it hashed, so <priv> only ever holds verified objects.
_ri_import() {
  local priv="$1" common="$2" type="$3" oid="$4" got
  _ri_git "$priv" cat-file -e "$oid" 2>/dev/null && return 0
  if GIT_NO_REPLACE_OBJECTS=1 _wt_git_common "$common" cat-file "$type" "$oid" >"$priv/incoming" 2>/dev/null &&
    got="$(_ri_git "$priv" hash-object -w -t "$type" --stdin <"$priv/incoming" 2>/dev/null)" &&
    [ "$got" = "$oid" ]; then
    rm -f -- "$priv/incoming"
    return 0
  fi
  rm -f -- "$priv/incoming"
  _ri_bad="$type $oid at $5"
  return 1
}

# _ri_walk <priv> <common> <root-tree> <dir> <out-var> — set <out-var> to the
# verified tree id of <dir> under <root-tree> (empty when there is none),
# importing each tree on the way. Return 1, with _ri_bad set, on a failed check.
_ri_walk() {
  local priv="$1" common="$2" rest="$4" cur="$3" mode type oid comp sub=""
  local -n _rw="$5"
  while [ -n "$rest" ]; do
    comp="${rest%%/*}"
    if [ "$comp" = "$rest" ]; then rest=""; else rest="${rest#*/}"; fi
    sub="${sub:+$sub/}$comp"
    read -r mode type oid _ < <(_ri_git "$priv" ls-tree "$cur" -- "$comp" 2>/dev/null) || {
      _rw=""
      return 0
    }
    [ "$type" = tree ] || {
      _rw=""
      return 0
    }
    _ri_import "$priv" "$common" tree "$oid" "$sub" || return 1
    cur="$oid"
  done
  _rw="$cur"
}

# _ri_lookup <priv> <common> <root-tree> <path> <follow> <out-var> — set <out-var>
# to the verified blob id of the regular file at <path> (empty when there is
# none), following one in-repo symlink (CLAUDE.md -> AGENTS.md) when <follow> is
# 1. Return 1, with _ri_bad set, on a failed check.
_ri_lookup() {
  local priv="$1" common="$2" root="$3" path="$4" follow="$5"
  local -n _rl="$6"
  local mode type oid target dir tree
  _rl=""
  dir="${path%/*}"
  [ "$dir" != "$path" ] || dir=""
  _ri_walk "$priv" "$common" "$root" "$dir" tree || return 1
  [ -n "$tree" ] || return 0
  read -r mode type oid _ < <(_ri_git "$priv" ls-tree "$tree" -- "${path##*/}" 2>/dev/null) || return 0
  [ "$type" = blob ] || return 0
  _ri_import "$priv" "$common" blob "$oid" "$path" || return 1
  if [ "$mode" = 120000 ]; then
    [ "$follow" = 1 ] || return 0
    target="$(_ri_git "$priv" cat-file blob "$oid" 2>/dev/null)" || return 0
    [[ $target != /* ]] || return 0
    target="$(realpath -m -- "/r/${dir:+$dir/}$target")"
    [[ $target == /r/?* ]] || return 0
    _ri_lookup "$priv" "$common" "$root" "${target#/r/}" 0 _ri_hop || return 1
    _rl="$_ri_hop"
    return
  fi
  case $mode in 100644 | 100755) _rl="$oid" ;; esac
}

# _ri_collect <priv> <common> <base> <out-array> — set <out-array> to the
# verified blob ids of CLAUDE.md, .claude/CLAUDE.md and .claude/rules/*.md
# (sorted) in <base>'s tree. Return 1, with _ri_bad set, on a failed check.
_ri_collect() {
  local priv="$1" common="$2" base="$3"
  local -n _rc="$4"
  local k root ent path rtree
  _rc=()
  _ri_import "$priv" "$common" commit "$base" commit || return 1
  read -r k root < <(_ri_git "$priv" cat-file commit "$base" 2>/dev/null) || return 1
  [ "$k" = tree ] || return 1
  _ri_import "$priv" "$common" tree "$root" "/" || return 1
  for path in CLAUDE.md .claude/CLAUDE.md; do
    _ri_lookup "$priv" "$common" "$root" "$path" 1 ent || return 1
    [ -z "$ent" ] || _rc+=("$ent")
  done
  _ri_walk "$priv" "$common" "$root" .claude/rules rtree || return 1
  [ -n "$rtree" ] || return 0
  while IFS= read -r -d '' path; do
    [[ $path == *.md ]] || continue
    _ri_lookup "$priv" "$common" "$root" ".claude/rules/$path" 1 ent || return 1
    [ -z "$ent" ] || _rc+=("$ent")
  done < <(_ri_git "$priv" ls-tree -z --name-only "$rtree" 2>/dev/null | LC_ALL=C sort -z)
}

# _sweep_instructions <launch dir> — drop leftovers: temps of a killed dispatch
# after a day, and instruction files untouched for 30 days unless a supervisor's
# session.json (it records the engine argv a re-exec reuses) still names them.
_sweep_instructions() {
  local _d="$1" f rc
  find "$_d" -maxdepth 1 -type f -name '.instructions.*' -mtime +1 -delete 2>/dev/null || true
  while IFS= read -r -d '' f; do
    rm -rf -- "$f"
  done < <(find "$_d" -maxdepth 1 -type d -name '.objs.*' -mtime +1 -print0 2>/dev/null)
  while IFS= read -r -d '' f; do
    rc=0
    grep -rqF --include=session.json -- "$f" "$crew_dir/sup" 2>/dev/null || rc=$?
    [ "$rc" -ne 1 ] || rm -f -- "$f"
  done < <(find "$_d" -maxdepth 1 -type f -name 'instructions.*' -mtime +30 -print0 2>/dev/null)
}

# _csp_build <var> <base> <priv> [<protocol_file>] — the body of
# claude_system_prompt_file, run with <priv> as its private object store.
_csp_build() {
  local -n _sp="$1"
  local base="$2" priv="$3" proto_file="${4:-$PROTOCOL_DIR/WORKER_PROTOCOL.claude.md}" common="${crew_dir%/crew}" _dir="$crew_dir/launch" file tmp sum have oid
  local -a oids=()
  _ri_bad=""
  if ! _ri_collect "$priv" "$common" "$base" oids; then
    echo "dispatch: ${_ri_bad:-commit $base} does not match its id in $common (or is unreadable) — the headless claude lead runs without the repo's CLAUDE.md and rules" >&2
    return 0
  fi
  [ "${#oids[@]}" -gt 0 ] || return 0
  _sweep_instructions "$_dir"
  tmp="$(umask 077 && mktemp "$_dir/.instructions.XXXXXX")" || return 1
  {
    cat -- "$proto_file" &&
      printf '\n\n# Repository instructions\n\nRead from the commit this branch was cut from (%s).\n\n' "$base"
  } >"$tmp" || {
    rm -f -- "$tmp"
    return 1
  }
  for oid in "${oids[@]}"; do
    _ri_git "$priv" cat-file blob "$oid" >>"$tmp" || {
      rm -f -- "$tmp"
      return 1
    }
    printf '\n' >>"$tmp" || {
      rm -f -- "$tmp"
      return 1
    }
  done
  sum="$(sha256sum -- "$tmp")" || {
    rm -f -- "$tmp"
    return 1
  }
  sum="${sum%% *}"
  file="$_dir/instructions.$sum"
  if [ -L "$file" ] || { [ -e "$file" ] && [ ! -f "$file" ]; }; then
    echo "claude_system_prompt_file: $file is not a regular file" >&2
    rm -f -- "$tmp"
    return 1
  fi
  if [ -f "$file" ] && have="$(sha256sum -- "$file" 2>/dev/null)" && [ "${have%% *}" = "$sum" ] &&
    touch -c -- "$file" 2>/dev/null && [ -s "$file" ]; then
    rm -f -- "$tmp"
  else
    chmod 0400 "$tmp" || {
      rm -f -- "$tmp"
      return 1
    }
    mv -f -- "$tmp" "$file" || {
      rm -f -- "$tmp"
      return 1
    }
  fi
  shell_quote _sp "$file"
}

# claude_system_prompt_file <var> <base> [<protocol_file>] — set <var> to the
# word that follows --append-system-prompt-file for a headless claude lead.
# claude keeps only the last such flag, so when <base> holds CLAUDE.md,
# .claude/CLAUDE.md or .claude/rules/*.md (sorted) the file is the worker
# protocol followed by those files as of <base>: a content-addressed 0400 file
# (instructions.<sha256>; swept after 30 days unless a session.json names it) in
# the dispatcher-owned launch dir, never granted to the worker, read from the
# commit and never the worktree. Every object read is verified against its id; a
# mismatch warns on stderr and yields the plain protocol path, as does a <base>
# without the files. An empty <base> also notes that on stderr.
claude_system_prompt_file() {
  local -n _spf="$1"
  local base="$2" proto_file="${3:-$PROTOCOL_DIR/WORKER_PROTOCOL.claude.md}" common="${crew_dir%/crew}" priv fmt=sha1 rc
  _spf="$proto_file"
  if [ -z "$base" ]; then
    echo "dispatch: no recorded branched_from for $branch — the headless claude lead runs without the repo's CLAUDE.md and rules" >&2
    return 0
  fi
  if ! GIT_NO_REPLACE_OBJECTS=1 _wt_git_common "$common" cat-file -e "$base^{commit}" 2>/dev/null; then
    echo "claude_system_prompt_file: $base is not a commit in $common" >&2
    return 1
  fi
  [ "${#base}" -ne 64 ] || fmt=sha256
  _launch_dir_ready
  priv="$(umask 077 && mktemp -d "$crew_dir/launch/.objs.XXXXXX")" || return 1
  if ! GIT_NO_REPLACE_OBJECTS=1 git init -q --bare --template= --object-format="$fmt" "$priv" 2>/dev/null; then
    rm -rf -- "$priv"
    return 1
  fi
  rc=0
  _csp_build _spf "$base" "$priv" "$proto_file" || rc=$?
  rm -rf -- "$priv"
  return "$rc"
}

# write_locked_launch_script <var> <cmd> <lockfile> — like write_launch_script,
# but the script first takes <lockfile> (exit 75 when held or not a plain file).
# The engine is exec'd so it stays the pane's process-group leader, which
# #{pane_current_command} reads. fd 9 is closed before the exec, so only the
# forked holder, not the engine's children, keeps the lock; it exits within ~1 s
# of the engine. It ignores HUP, INT and TERM: reap's leftover sweep TERMs the
# worktree's processes right after kill-window, while the engine may still be
# shutting down.
write_locked_launch_script() {
  local -n _locked="$1"
  local _dir="$crew_dir/launch" _file _quoted _flock _ql _qf _envl
  if ! _flock="$(command -v flock)"; then
    echo "write_locked_launch_script: flock is not on PATH" >&2
    return 1
  fi
  _launch_dir_ready
  find "$_dir" -type f -name 'launch.*' -mtime +7 -delete 2>/dev/null || true
  _launch_env_prefix _envl
  printf -v _ql '%q' "$3"
  printf -v _qf '%q' "$_flock"
  _file="$(mktemp "$_dir/launch.XXXXXX")"
  # shellcheck disable=SC2016 # the $l and $p are the generated script's own, expanded when IT runs, not now
  printf '#!/usr/bin/env bash\nl=%s\nif [ -L "$l" ] || [ ! -f "$l" ] || ! { exec 9<>"$l" && %s -n -E 75 9; }; then\n  echo "dispatch resume --pane: session busy: $l is held (or not a plain file)" >&2\n  exit 75\nfi\np=$$\n( exec </dev/null >/dev/null 2>&1; trap %s HUP INT TERM; while kill -0 "$p" 2>/dev/null; do sleep 1; done ) &\nexec 9>&-\nexec env %s%s\n' "$_ql" "$_qf" "''" "$_envl" "$2" >"$_file"
  chmod 700 "$_file"
  shell_quote _quoted "$_file"
  _locked="bash $_quoted"
}

# _artifacts_dir_bad <branch> — succeed, printing the first offender, when a
# component from $crew_dir/artifacts down to the branch's leaf is a symlink or
# exists as a non-directory. mkdir -p and a redirect follow a symlink planted at
# any of them, including the parents of a slashed branch (#446).
_artifacts_dir_bad() {
  local p="$crew_dir/artifacts" part
  local -a parts
  IFS=/ read -ra parts <<<"$1"
  for part in "" "${parts[@]}"; do
    p="$p${part:+/$part}"
    if [ -L "$p" ] || { [ -e "$p" ] && [ ! -d "$p" ]; }; then
      printf '%s\n' "$p"
      return 0
    fi
  done
  return 1
}

# _granted_artifacts_dir <branch> — print the branch's artifacts dir, or nothing
# when _artifacts_dir_bad refuses it.
_granted_artifacts_dir() {
  _artifacts_dir_bad "$1" >/dev/null || printf '%s' "$crew_dir/artifacts/$1"
}

ATTACH_MAX_BYTES=$((10 * 1024 * 1024))
# shellcheck disable=SC2034 # read by dispatch.sh, which sources this file
ATTACH_MAX_TOTAL=$((25 * 1024 * 1024))
# shellcheck disable=SC2034 # read by dispatch.sh, which sources this file
ATTACH_MAX_FILES=10

# _attach_image_ok <file> — succeed when the first bytes are a png, jpeg, gif or
# webp signature. The extension is never consulted.
_attach_image_ok() {
  local hex
  hex="$(od -An -tx1 -N12 "$1" | tr -d ' \n')"
  case "${hex:0:16}" in 89504e470d0a1a0a) return 0 ;; esac
  case "${hex:0:6}" in ffd8ff) return 0 ;; esac
  case "${hex:0:12}" in 474946383761 | 474946383961) return 0 ;; esac
  [ "${hex:0:8}" = 52494646 ] && [ "${hex:16:8}" = 57454250 ]
}

# _attach_validate <file> — pure check of one --attach path; prints the size in
# bytes, or the refusal (naming the file and the limit it broke) on stderr.
_attach_validate() {
  local f=$1 size
  if [ -L "$f" ]; then
    echo "dispatch: --attach $f: a symlink (only a regular image file is attached)" >&2
    return 1
  fi
  if [ ! -f "$f" ]; then
    echo "dispatch: --attach $f: not an existing regular file (no directory, device or FIFO)" >&2
    return 1
  fi
  size="$(wc -c <"$f")" || return 1
  size=$((size))
  if [ "$size" -gt "$ATTACH_MAX_BYTES" ]; then
    echo "dispatch: --attach $f: $size bytes exceeds the 10 MiB per-file limit" >&2
    return 1
  fi
  if ! _attach_image_ok "$f"; then
    echo "dispatch: --attach $f: not a png, jpeg, gif or webp image (checked by content)" >&2
    return 1
  fi
  printf '%s\n' "$size"
}

# _attach_copy <file> <n> <dir> — copy the bytes of one validated --attach file
# into <dir> as <n>-<sanitized basename>, 0600, printing the byte count. The path
# is opened once and checked and read through that fd, so a swap to a symlink
# after validation is caught; size and signature are re-checked on the copy, not
# the path. The temp file lives in $crew_dir/attach-tmp, never in <dir>, which the
# worker can write.
_attach_copy() {
  local src=$1 n=$2 dir=$3 fd base tmp tmpdir="$crew_dir/attach-tmp" bytes
  base="$(printf '%s' "${src##*/}" | tr -c 'A-Za-z0-9._-' _)"
  base="${base#"${base%%[!.]*}"}"
  base="${base:0:64}"
  [ -n "$base" ] || base="file"
  if [ -L "$tmpdir" ] || { [ -e "$tmpdir" ] && [ ! -d "$tmpdir" ]; }; then
    echo "dispatch: $tmpdir is a symlink or not a directory — refusing to attach" >&2
    return 1
  fi
  (umask 077 && mkdir -p -- "$tmpdir") || return 1
  if [ -L "$src" ] || [ ! -f "$src" ] || ! exec {fd}<"$src"; then
    echo "dispatch: --attach $src: changed while dispatching — not copying" >&2
    return 1
  fi
  if [ -L "$src" ] || [ ! -f "/dev/fd/$fd" ] || [ ! "$src" -ef "/dev/fd/$fd" ]; then
    exec {fd}<&-
    echo "dispatch: --attach $src: changed while dispatching — not copying" >&2
    return 1
  fi
  tmp="$(umask 077 && mktemp "$tmpdir/.attach.XXXXXX")" || {
    exec {fd}<&-
    return 1
  }
  head -c $((ATTACH_MAX_BYTES + 1)) <&"$fd" >"$tmp" || {
    exec {fd}<&-
    rm -f -- "$tmp"
    return 1
  }
  exec {fd}<&-
  bytes="$(wc -c <"$tmp")"
  if [ "$bytes" -gt "$ATTACH_MAX_BYTES" ] || ! _attach_image_ok "$tmp"; then
    rm -f -- "$tmp"
    echo "dispatch: --attach $src: changed while dispatching — not copying" >&2
    return 1
  fi
  mv -fT -- "$tmp" "$dir/$n-$base" || {
    rm -f -- "$tmp"
    return 1
  }
  printf '%s\n' "$((bytes))"
}

# _attach_names <dir> — the owner-supplied copies in <dir>, numeric order:
# regular non-symlink image files named <1-4 digits>-<name> only. Non-images and
# malformed names are excluded; a valid planted image is still listed and numbered.
_attach_names() {
  local f
  for f in "$1"/*; do
    [ -f "$f" ] && [ ! -L "$f" ] || continue
    [[ ${f##*/} =~ ^([0-9]{1,4})-[A-Za-z0-9._-]{1,64}$ ]] || continue
    if _attach_image_ok "$f"; then printf '%s\t%s\n' "${BASH_REMATCH[1]}" "$f"; fi
  done | sort -n | cut -f2-
}

# _read_repo_resolve <name|path> — resolve one --read-repo value to a git repo
# root and print `name<TAB>path<TAB>refname<TAB>sha`; a refusal goes to stderr
# (return 1). A bare name is a sibling of the dispatching repo's main checkout.
# The source's `.git` must be a real directory: a gitfile (linked worktree,
# submodule, a forged one) or a symlink would send git elsewhere, and a
# `config.worktree` adds config the anchored git below would still read. A
# partial-clone config would make a missing object lazy-fetch through the
# source's own transport settings (core.sshCommand), so no lookup may fetch.
_read_repo_resolve() {
  local arg=$1 src name common holder real crew_real gd sha refname
  if [[ $arg == */* ]]; then
    src="${arg%"${arg##*[!/]}"}"
  else
    common="${crew_dir%/crew}"
    holder="$(dirname -- "$(dirname -- "$common")")"
    [ "${common##*/}" = .git ] || holder="$(dirname -- "$common")"
    src="$holder/$arg"
  fi
  name="${src##*/}"
  if ! [[ $name =~ ^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$ ]] || [[ $name == *.source ]]; then
    echo "dispatch: --read-repo $arg: '$name' is not a valid copy name (letters, digits, . _ -, at most 64, not ending in .source)" >&2
    return 1
  fi
  if [ ! -d "$src" ]; then
    echo "dispatch: --read-repo $arg: $src not found (a bare name is a sibling of the dispatching repo)" >&2
    return 1
  fi
  real="$(realpath -e -- "$src")" || return 1
  if [[ $real == *[[:cntrl:]]* ]]; then
    echo "dispatch: --read-repo $arg: path has control characters" >&2
    return 1
  fi
  crew_real="$(realpath -m -- "$crew_dir")"
  if [ "$real" = "$crew_real" ] || [[ $real == "$crew_real"/* ]] || [[ $crew_real == "$real"/* ]]; then
    echo "dispatch: --read-repo $arg: $real is inside or above the crew dir" >&2
    return 1
  fi
  gd="$real/.git"
  if [ -L "$gd" ] || [ ! -d "$gd" ]; then
    echo "dispatch: --read-repo $arg: $real is not a git repository root (.git must be a real directory)" >&2
    return 1
  fi
  if [ -e "$gd/config.worktree" ] || [ -L "$gd/config.worktree" ]; then
    echo "dispatch: --read-repo $arg: $gd/config.worktree exists — refusing a repo with per-worktree config" >&2
    return 1
  fi
  local -a argv
  _wt_common_argv "$gd" argv
  argv=(env GIT_NO_LAZY_FETCH=1 "${argv[@]}")
  if [ "$("${argv[@]}" rev-parse --is-bare-repository 2>/dev/null)" != false ]; then
    echo "dispatch: --read-repo $arg: $real is not a git repository root" >&2
    return 1
  fi
  refname="$("${argv[@]}" symbolic-ref -q refs/remotes/origin/HEAD 2>/dev/null)" || refname=""
  refname="${refname#refs/remotes/}"
  [[ $refname =~ ^origin/[A-Za-z0-9._/-]+$ ]] || refname=origin/main
  sha="$("${argv[@]}" rev-parse --verify -q "refs/remotes/$refname^{commit}" 2>/dev/null)" || sha=""
  if [ -z "$sha" ] && [ "$refname" != origin/main ]; then
    refname=origin/main
    sha="$("${argv[@]}" rev-parse --verify -q "refs/remotes/origin/main^{commit}" 2>/dev/null)" || sha=""
  fi
  if ! [[ $sha =~ ^[0-9a-f]{40,64}$ ]]; then
    echo "dispatch: --read-repo $arg: $real has no origin/HEAD or origin/main to copy (dispatch fetches nothing; objects missing locally are never fetched)" >&2
    return 1
  fi
  printf '%s\t%s\t%s\t%s\n' "$name" "$real" "$refname" "$sha"
}

# _read_repo_export <path> <sha> <name> <refname> — export <sha> of the repo at
# <path> (a _read_repo_resolve result) to artifacts/<branch>/refs/<name>, and
# print the byte count. No .git is created, so nothing in the copy can point at
# the source. The source's git dir may be worker-writable (a dispatcher-managed
# sibling), so its config and info/attributes could select a smudge filter or a
# lazy fetch: the archive runs instead from a throwaway bare repo of our own that
# borrows only the source's objects (alternates), with no system or global
# config. It takes attributes only from the empty tree (--worktree-attributes
# stops it loading the archived tree's own .gitattributes), run from an empty cwd
# so no worktree .gitattributes is read either.
# Extraction and pruning happen in a 0700 dir under the crew dir, which the
# worker cannot write; the refs dir is pinned as the cwd before anything in it
# is replaced, and the swap into place is a rename that replaces a planted
# symlink instead of writing through it.
_read_repo_export() {
  local src=$1 sha=$2 name=$3 refname=$4 bad refs="$crew_dir/artifacts/$branch/refs"
  if bad="$(_artifacts_dir_bad "$branch")"; then
    echo "dispatch: --read-repo: $bad is a symlink or not a directory — refusing to export" >&2
    return 1
  fi
  mkdir -p -- "$crew_dir/artifacts/$branch"
  if [ -L "$refs" ] || { [ -e "$refs" ] && [ ! -d "$refs" ]; }; then
    echo "dispatch: --read-repo: $refs is a symlink or not a directory — refusing to export" >&2
    return 1
  fi
  mkdir -p -- "$refs"
  (
    set -o pipefail
    umask 077
    local stage empty link target resolved tree bytes fmt=sha1
    local -a argv st
    stage="$(mktemp -d "$crew_dir/refs-tmp.XXXXXX")" || exit 1
    trap 'chmod -R u+w -- "$stage" 2>/dev/null; rm -rf -- "$stage"' EXIT
    tree="$stage/tree"
    mkdir "$tree" "$stage/cwd"
    export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_ATTR_NOSYSTEM=1 GIT_NO_LAZY_FETCH=1
    [ "${#sha}" -eq 64 ] && fmt=sha256
    git init -q --bare --template= --object-format="$fmt" "$stage/git" || exit 1
    printf '%s\n' "$src/.git/objects" >"$stage/git/objects/info/alternates"
    _wt_common_argv "$stage/git" argv
    empty="$(_wt_empty_tree "$stage/git")" || exit 1
    cd "$stage/cwd" || exit 1
    "${argv[@]}" --attr-source="$empty" archive --worktree-attributes --format=tar "$sha" |
      tar -x --no-same-owner --no-same-permissions -C "$tree"
    st=("${PIPESTATUS[@]}")
    if [ "${st[0]}" -ne 0 ] || [ "${st[1]}" -ne 0 ]; then
      echo "dispatch: --read-repo $name: exporting $refname failed (git archive exit ${st[0]}, tar exit ${st[1]}) (objects missing locally are never fetched)" >&2
      exit 1
    fi
    while IFS= read -r -d '' link; do
      target="$(readlink -- "$link")"
      resolved="$(realpath -m -- "$(dirname -- "$link")/$target")"
      if [[ $target == /* ]] || { [ "$resolved" != "$tree" ] && [[ $resolved != "$tree"/* ]]; }; then
        rm -f -- "$link"
      fi
    done < <(find "$tree" -type l -print0)
    find "$tree" -type f -exec chmod a-w {} +
    bytes="$(find "$tree" -type f -exec cat {} + | wc -c)" || exit 1
    printf '%s %s\n' "$refname" "$sha" >"$stage/source"
    cd -P -- "$refs" || exit 1
    if [ "$(pwd -P)" != "$(realpath -m -- "$crew_dir")/artifacts/$branch/refs" ]; then
      echo "dispatch: --read-repo: $refs changed while exporting — refusing to install" >&2
      exit 1
    fi
    if [ -d "./$name" ] && [ ! -L "./$name" ]; then
      chmod u+w -- "./$name" || exit 1
    fi
    if [ -e "./$name" ] || [ -L "./$name" ]; then
      mv -T -- "./$name" "$stage/old" || exit 1
    fi
    mv -T -- "$tree" "./$name" || exit 1
    mv -T -- "$stage/source" "./$name.source" || exit 1
    printf '%s\n' "$((bytes))"
  )
}

# _read_repo_names <refs dir> — one `<path> (origin/<branch> @ <sha7>)` line per
# reference copy: real, non-symlink dirs with a valid name. The sidecar is read
# only when it is a regular file of the exact shape, else the copy is listed
# without a ref.
_read_repo_names() {
  local d name side line
  for d in "$1"/*; do
    [ -d "$d" ] && [ ! -L "$d" ] || continue
    name="${d##*/}"
    [[ $name =~ ^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$ ]] && [[ $name != *.source ]] || continue
    side="$d.source"
    line=""
    if [ -f "$side" ] && [ ! -L "$side" ]; then
      line="$(head -c 300 -- "$side" | head -n1)"
    fi
    if [[ $line =~ ^(origin/[A-Za-z0-9._/-]+)\ ([0-9a-f]{40,64})$ ]]; then
      printf '%s (%s @ %s)\n' "$d" "${BASH_REMATCH[1]}" "${BASH_REMATCH[2]:0:7}"
    else
      printf '%s\n' "$d"
    fi
  done | sort
}

# _protocol_dirs_record_bad — succeed, printing the first offender, when
# $crew_dir/protocol-dirs, a dir above a slashed branch's leaf, or the record
# itself is a symlink or the wrong type (mkdir/mv/reads follow a planted link).
_protocol_dirs_record_bad() {
  local p="$crew_dir/protocol-dirs" part rec="$crew_dir/protocol-dirs/$branch"
  local -a parts
  IFS=/ read -ra parts <<<"$branch"
  for part in "" "${parts[@]:0:${#parts[@]}-1}"; do
    p="$p${part:+/$part}"
    if [ -L "$p" ] || { [ -e "$p" ] && [ ! -d "$p" ]; }; then
      printf '%s\n' "$p"
      return 0
    fi
  done
  if [ -L "$rec" ] || { [ -e "$rec" ] && [ ! -f "$rec" ]; }; then
    printf '%s\n' "$rec"
    return 0
  fi
  return 1
}

# _settings_env_names — the env vars that steer _settings_load and the pi seed.
# LOCAL_MODELS_LIB and DISPATCH_CONFIG_BIN are pinned for the `crew pi-agent-dir`
# child, which sources/runs them to write the shared models.json (dispatch.sh's
# own startup sourcing is the caller's own code).
_settings_env_names() {
  printf '%s\n' XDG_CONFIG_HOME DISPATCH_LOCKED_SETTINGS DISPATCH_ENGINES \
    DISPATCH_GRANT_ROOTS DISPATCH_OPENROUTER_MONTHLY_USD DISPATCH_OPENROUTER_KEY_FILE \
    DISPATCH_PROFILE DISPATCH_REPO_TRACKERS DISPATCH_ORG_TRACKERS \
    DISPATCH_ROSTER_AUTO_OPEN DISPATCH_DASH_PLACEMENT PI_CODING_AGENT_DIR DISPATCH_CONFIG_BIN LOCAL_MODELS_LIB
}

# _settings_env_json — those vars as one JSON object, null when unset, except
# XDG_CONFIG_HOME, PI_CODING_AGENT_DIR (a leading ~/ expanded here)
# and DISPATCH_GRANT_ROOTS, recorded with their defaults so a reader never falls
# back to its caller's HOME or locked grantRoots. Path values are recorded absolute.
# DISPATCH_ENGINES and DISPATCH_GRANT_ROOTS are the already-resolved values
# (_settings_load ran first): a deliberate snapshot. The rest are inputs, so a
# reader re-resolves settings from the dispatcher's own files.
_settings_env_json() {
  local n v
  local -a args=()
  while IFS= read -r n; do
    case "$n" in
    XDG_CONFIG_HOME)
      v="${XDG_CONFIG_HOME:-$HOME/.config}"
      [[ $v == /* ]] || v="$HOME/.config"
      args+=(--arg "$n" "$v")
      ;;
    DISPATCH_LOCKED_SETTINGS | DISPATCH_OPENROUTER_KEY_FILE)
      if [ -z "${!n+x}" ]; then
        args+=(--argjson "$n" null)
      else
        v="${!n}"
        [[ -z $v || $v == /* ]] || v="$(realpath -m -- "$v")"
        args+=(--arg "$n" "$v")
      fi
      ;;
    PI_CODING_AGENT_DIR)
      v="${PI_CODING_AGENT_DIR:-$HOME/.pi/agent}"
      case "$v" in \~/*) v="$HOME/${v#\~/}" ;; esac
      [[ $v == /* ]] || v="$HOME/.pi/agent"
      args+=(--arg "$n" "$v")
      ;;
    DISPATCH_GRANT_ROOTS) args+=(--arg "$n" "${DISPATCH_GRANT_ROOTS:-:}") ;;
    *)
      if [ -n "${!n+x}" ]; then
        args+=(--arg "$n" "${!n}")
      else
        args+=(--argjson "$n" null)
      fi
      ;;
    esac
  done < <(_settings_env_names)
  jq -cn '$ARGS.named' "${args[@]}"
}

# _record_protocol_dirs <worktree> — record the resolved protocol dirs, the
# worktree they belong to, the settings env (_settings_env_json), and the pi
# adapter dir (last, so older records keep their indices), for --spawn-role
# (#496, #733): dispatcher-written, outside every prompt-free write grant a
# worker holds.
_record_protocol_dirs() {
  local rec="$crew_dir/protocol-dirs/$branch" n v tmp
  local -a lines=()
  for n in PROTOCOL_DIR SKILLS_DIR REVIEWERS_DIR CRITICS_DIR; do
    v="${!n}"
    [[ $v == /* ]] || v=""
    lines+=("$v")
  done
  lines+=("$(realpath -e -- "$1")" "$(_settings_env_json)")
  v="$PI_DIR"
  [[ $v == /* ]] || v=""
  lines+=("$v")
  (
    umask 077
    mkdir -p "$(dirname "$rec")"
    tmp="$(mktemp "$(dirname "$rec")/.dirs.XXXXXX")"
    printf '%s\n' "${lines[@]}" >"$tmp"
    mv -f -- "$tmp" "$rec"
  )
}

# claude_lean_env — emit the env prefix of a claude worker launch that drops the
# claude.ai account connectors (Gmail, Drive, Sentry, ...). Workers never use
# them and their tool names ride every turn's context. DISPATCH_CLAUDE_CONNECTORS=1
# opts out. Plugin and base MCP servers are untouched. Prompt suggestions are ghost
# text no worker pane reader wants, and each one is a background model request.
claude_lean_env() {
  if [ "${DISPATCH_CLAUDE_CONNECTORS:-}" = 1 ]; then
    printf 'DISPATCH_CLAUDE_CONNECTORS=1 '
  else
    printf 'ENABLE_CLAUDEAI_MCP_SERVERS=false '
  fi
  printf 'CLAUDE_CODE_ENABLE_PROMPT_SUGGESTION=false '
}

# claude_subagent_effort_env <session-effort> — emit the env prefix that pins
# CLAUDE_CODE_SUBAGENT_EFFORT one rung below the session (floor low, capped at
# high: a sonnet execute subagent never runs above what dispatch admits for a
# sonnet lead). Reviewer and critic spawns name the session effort themselves.
claude_subagent_effort_env() {
  local sub
  case "$1" in
  max | xhigh) sub=high ;;
  high) sub=medium ;;
  *) sub=low ;;
  esac
  printf 'CLAUDE_CODE_SUBAGENT_EFFORT=%s ' "$sub"
}

# _crew_repo — the repo (git common dir) whose bus $crew_dir is, tagged on the rows
# that name a branch so a shared bus can tell repos apart.
_crew_repo() { realpath -e -- "${crew_dir%/crew}"; }

# _claude_pretrust <path>... — stamp .projects[<path>].hasTrustDialogAccepted in
# ~/.claude.json for every path in one locked write; a no-op (no lock, no write)
# when every path is already stamped. Claude Code skips its "trust this
# directory?" dialog, which tmux keys cannot answer, only for stamped paths.
# Same ln -s lock idiom as dispatch.sh's dispatch_lock. claude_json_lock is a
# global set only while the lock is held and cleared on every release, so
# dispatch.sh's EXIT trap removes only a lock this process still holds. Callers
# include a command substitution (launch_dir_args), so this returns 1 with a
# stderr message and never exits.
_claude_pretrust() {
  local claude_json="$HOME/.claude.json" lock_path tmp existing p
  lock_path="$claude_json.dispatch.lock"
  if [ -f "$claude_json" ] && jq -e --args \
    '. as $c | all($ARGS.positional[]; $c.projects[.].hasTrustDialogAccepted == true)' \
    "$@" <"$claude_json" >/dev/null 2>&1; then
    return 0
  fi
  for _ in 1 2 3 4 5; do
    if ln -s "$$" "$lock_path" 2>/dev/null; then
      claude_json_lock="$lock_path"
      tmp="$(mktemp "$claude_json.tmp.XXXXXX")" || {
        rm -f "$claude_json_lock"
        claude_json_lock=""
        return 1
      }
      if [ -f "$claude_json" ]; then
        existing="$(cat "$claude_json")"
      else
        existing='{}'
      fi
      if printf '%s' "$existing" | jq --args \
        'reduce $ARGS.positional[] as $p (.; .projects[$p].hasTrustDialogAccepted = true)' \
        "$@" >"$tmp" && mv "$tmp" "$claude_json"; then
        rm -f "$claude_json_lock"
        claude_json_lock=""
        return 0
      fi
      rm -f "$tmp" "$claude_json_lock"
      claude_json_lock=""
      echo "dispatch: could not update $claude_json" >&2
      return 1
    fi
    sleep 1
  done
  p="$(readlink "$lock_path" 2>/dev/null || true)"
  echo "dispatch: $lock_path is held${p:+ by pid $p}" >&2
  return 1
}

# launch_dir_args <engine> <branch> — emit the ` --add-dir <dir>` flags a claude
# launch needs so its tool calls never stop on a permission dialog nobody
# watches: the protocol, skills, reviewers and critics dirs, the branch's own
# artifacts dir, and the dispatch-time grants in $crew_dir/grants/<branch>.
#
# --add-dir makes a working directory: reads are prompt-free and edits follow
# the permission mode, which auto allows. The four protocol dirs are read-only
# (#442): a worker must never edit its own reviewer briefs, critics, skills or
# WORKER_PROTOCOL.md/GRID_PROTOCOL.md, so each gets `--add-dir` (reads stay
# prompt-free) plus an `Edit(//<dir>/**)` deny rule via `--disallowedTools`
# (verified: a `Read` allow rule does not override
# blockReadsOutsideWorkingDirectories, so `--add-dir` stays the only way to
# keep reads prompt-free). The artifacts dir and explicit grants stay plain
# write-capable `--add-dir`, re-validated on every launch. The record is the
# only authority: the worker edits WORKER_TASK.md, so its add_dir: header
# lines are a mirror, never read.
#
# Claude Code also asks "Is this a directory you trust?" at launch for every
# --add-dir path with no trust record, and tmux keys cannot answer it. The four
# read-only dirs are immutable store paths whose hash changes on every
# dispatcher update, so their realpaths are stamped here, and so is the
# branch's own artifacts dir when granted. Only the user-granted dirs are left
# to the owner: a persistent trust record for one is their decision.
# _claude_pretrust writes only $HOME/.claude.json, so under a non-default
# CLAUDE_CONFIG_DIR the stamps are no-ops. A failed stamp warns and still emits
# every flag, since the #442 deny rules must reach the launch line.
#
# claude's --add-dir and --disallowedTools are both variadic and would swallow
# the positional prompt, so callers splice this in right before
# --append-system-prompt-file, terminating both lists.
#
# Other engines get nothing: codex runs with
# --dangerously-bypass-approvals-and-sandbox and cursor with --force, so neither
# gates paths, and pi has no tool-permission layer at all.
launch_dir_args() {
  [ "$1" = claude ] || return 0
  local a c d bad line dirs=() rules=() trust_real=() uniq=()
  local -A seen=()
  for d in "$PROTOCOL_DIR" "$SKILLS_DIR" "$REVIEWERS_DIR" "$CRITICS_DIR"; do
    [[ $d == /* ]] && [ -d "$d" ] || continue
    d="${d%/}"
    c="$(realpath -e -- "$d")"
    if [[ ! $d =~ ^/[A-Za-z0-9._/+@-]*$ || ! $c =~ ^/[A-Za-z0-9._/+@-]*$ ]]; then
      echo "dispatch: not granting $d — its path cannot be written as a read-only rule" >&2
      continue
    fi
    dirs+=("$d")
    trust_real+=("$c")
    rules+=("Edit(/$d/**)")
    [ "$c" = "$d" ] || rules+=("Edit(/$c/**)")
  done
  a="$crew_dir/artifacts/$2"
  if bad="$(_artifacts_dir_bad "$2")"; then
    echo "dispatch: $bad is a symlink or not a directory — not granting $a to $2" >&2
  else
    mkdir -p -- "$a"
    dirs+=("$a")
    trust_real+=("$(realpath -e -- "$a")")
  fi
  if [ -f "$crew_dir/grants/$2" ]; then
    while IFS= read -r line || [ -n "$line" ]; do
      [ -n "$line" ] || continue
      if d="$(_add_dir_ok "$line")"; then
        dirs+=("$d")
      else
        echo "dispatch: dropping invalid grant '$line' for $2" >&2
      fi
    done <"$crew_dir/grants/$2"
  fi
  for d in "${dirs[@]}"; do
    [ -z "${seen[$d]:-}" ] || continue
    seen[$d]=1
    uniq+=("$d")
  done
  if [ "${#trust_real[@]}" -gt 0 ] && ! _claude_pretrust "${trust_real[@]}"; then
    echo "dispatch: could not pre-trust protocol and artifacts dirs for $2 — the worker may stall on Claude Code's add-dir trust dialog" >&2
  fi
  for d in "${uniq[@]}"; do
    printf ' --add-dir %q' "$d"
  done
  if [ "${#rules[@]}" -gt 0 ]; then
    printf ' --disallowedTools'
    printf ' %q' "${rules[@]}"
  fi
}

# pi_skill_args <worktree> — emit --skill flags for the worktree's own project
# skill dirs (pi's project skill locations) and for the harness's own skills.
# The pi launches below pass --no-approve, which disables project discovery
# wholesale, so a worker must be handed its skills explicitly; --skill is
# additive and a missing path is only a warning. Only skills cross this line —
# project .pi settings, packages and extensions stay blocked, which is why this
# isn't just dropping --no-approve.
#
# $SKILLS_DIR carries the harness's own skills, which WORKER_PROTOCOL cites as
# the authority for the plan schema and the critic table. pi is the only engine
# with no adapter tree of its own to load them from.
pi_skill_args() {
  local wt="$1" d
  for d in "$wt/.pi/skills" "$wt/.agents/skills" "$SKILLS_DIR"; do
    [ -d "$d" ] && printf ' --skill %q' "$d"
  done
  return 0
}

# agy_trust_settings <path>... — session-only {"trustedWorkspaces":[...]} JSON
# for `agy --settings` (never mutates settings.json). Includes both logical and
# realpath entries because agy matches the logical cwd on symlinked dirs.
agy_trust_settings() {
  [ "$#" -gt 0 ] || return 1
  local p real
  local -a paths=()
  for p in "$@"; do
    [ -n "$p" ] || continue
    while [[ $p == */ && $p != / ]]; do p="${p%/}"; done
    paths+=("$p")
    if real="$(realpath -e -- "$p" 2>/dev/null)"; then
      paths+=("$real")
    fi
  done
  [ "${#paths[@]}" -gt 0 ] || return 1
  jq -nc --args '{trustedWorkspaces: ($ARGS.positional | unique)}' "${paths[@]}"
}

# agy_trust_args <path>... — shell-quoted ` --settings <json>` for agy launches.
agy_trust_args() {
  local json
  json="$(agy_trust_settings "$@")" || return 1
  printf ' --settings %q' "$json"
}

# Escalation helpers — query the bus for prior failed workers. The
# one-rung-up hops themselves live in defaults.json (_escalation_hop). The
# rules there encode three limits: a trivial row never escalates above itself
# (#249); standard/trivial opus has no in-row rung above it, so the dispatcher
# re-tiers that failure to deep; and pi deep has none, so a failed deep pi
# worker is re-dispatched on another engine.
# _prior_failed_model <branch> <crew_log> <tier> — prints the model of the
# dispatch that the branch's latest terminal worker status (failed/done/pr_open/migrated)
# ended, provided that status is `failed` and that dispatch ran at <tier>. The
# dispatch is the failing worker's own session; a resume-only session falls back
# to the latest dispatch before the failure. Prints nothing otherwise.
_prior_failed_model() {
  local branch="$1" events="$2" tier="$3"
  [ -f "$events" ] || return 0
  jq -r --arg b "$branch" --arg t "$tier" '
    [., inputs] | . as $all
    | ([$all[] | select(.kind == "status" and
        ((.from // "") | ltrimstr("worker:") | sub("#[^#]*$"; "")) == $b
        and (.body.state == "failed" or .body.state == "done" or .body.state == "pr_open" or .body.state == "migrated"))]
        | sort_by(.ts) | last) as $last
    | if $last == null or $last.body.state != "failed" then empty
      else ($last.from | sub("^worker:[^#]*#"; "")) as $sess
      | ($all | map(select(.kind == "dispatch" and .branch == $b and .ts < $last.ts))) as $ds
      | ((($ds | map(select(.session == $sess)) | last)
          // ($ds | sort_by(.ts) | last))) as $d
      | if $d != null and $d.tier == $t then $d.model // empty else empty end
      end
  ' "$events" 2>/dev/null || true
}

# _prior_failed_escalation_available <branch> <crew_log> — returns 0 if:
# 1. The branch's latest terminal worker status (failed/done/pr_open/migrated) is
#    `failed`, AND that worker's session has a matching dispatch or resume
#    event on the same branch (anti-spoofing), AND
# 2. No dispatch or resume event on this branch carries escalated_from, AND no
#    dispatch followed the first failure (an unstamped record-only hop or a
#    same-model retry is an attempt too).
_prior_failed_escalation_available() {
  local branch="$1" events="$2"
  [ -f "$events" ] || return 1
  # Check 1: the latest terminal status is a failure posted by a session that
  # was really dispatched (or resumed) on this branch.
  jq -e --arg b "$branch" '
    [., inputs] | . as $all
    | ([$all[] | select((.kind == "dispatch" or .kind == "resume") and .branch == $b) | .session]) as $sessions
    | [$all[] | select(.kind == "status" and .from != null
        and ((.from | ltrimstr("worker:") | sub("#[^#]*$"; "")) == $b)
        and (.body.state == "failed" or .body.state == "done" or .body.state == "pr_open" or .body.state == "migrated"))]
    | sort_by(.ts) | last as $last
    | $last != null and $last.body.state == "failed"
      and ($sessions | index($last.from | sub("^worker:[^#]*#"; ""))) != null
  ' "$events" >/dev/null 2>&1 || return 1
  # Check 2: one-shot. No escalation stamp yet, and no dispatch after the
  # first failure (dispatch rows cover in-row hops, which are never stamped).
  jq -e --arg b "$branch" '
    [., inputs] | . as $all
    | ([$all[] | select(.kind == "status" and ((.from // "") | ltrimstr("worker:") | sub("#[^#]*$"; "")) == $b
        and .body.state == "failed") | .ts] | min) as $first
    | ([$all[] | select((.kind == "dispatch" or .kind == "resume") and .branch == $b and (.escalated_from // "" | length > 0))] | length) as $stamped
    | ([$all[] | select(.kind == "dispatch" and .branch == $b and .ts > $first)] | length) as $later
    | $stamped == 0 and $later == 0
  ' "$events" >/dev/null 2>&1 || return 1
  return 0
}

# _child_on_chain <pid> — the pid on this process's ancestor chain whose parent
# is <pid>, i.e. <pid>'s direct child above us. The walk is bounded at 64 hops.
_child_on_chain() {
  local target=$1 pid=$$ ppid hop=0
  while [ -n "$pid" ] && [ "$pid" != 0 ] && [ "$pid" != 1 ] && [ "$hop" -lt 64 ]; do
    ppid=$(ps -o ppid= -p "$pid" 2>/dev/null | tr -cd '0-9') || return 1
    [ -n "$ppid" ] || return 1
    if [ "$ppid" = "$target" ]; then
      printf '%s' "$pid"
      return 0
    fi
    pid=$ppid
    hop=$((hop + 1))
  done
  return 1
}

# code_mode_optin_refusal — print the refusal for a --code-mode launch when the
# owner has not accepted Code Mode's one-time opt-in dialogs, nothing otherwise.
# Only the owner can accept them (a worker parked on the dialog would wedge), so
# this reads the owner's .claude.json and never writes it.
code_mode_optin_refusal() {
  local f="${CLAUDE_CONFIG_DIR:-$HOME}/.claude.json"
  if jq -e '.codeModeCaveatsAcceptedV1 == true and .codeModeAutoModeCaveatAcceptedV1 == true' "$f" >/dev/null 2>&1; then
    return 0
  fi
  printf 'dispatch: --code-mode needs Code Mode'\''s one-time opt-in, which only the owner can accept: run CLAUDE_CODE_EXPERIMENTAL_CODE_MODE=1 CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS=0 claude in a terminal and choose "Yes, turn on Code Mode" (dispatch never writes %s)\n' "$f"
}

# _advisor_version <model> — print "<family> <major*100+minor>" for a claude
# alias (the current version) or a claude-<family>-<major>[-<minor>][-<date>]
# id (a missing minor is 0); fail otherwise.
_advisor_version() {
  case "$1" in
  fable) echo "fable 502" ;;
  opus | sonnet | haiku) echo "$1 505" ;;
  *)
    [[ $1 =~ ^claude-(fable|opus|sonnet|haiku)-([1-9][0-9]*)(-([0-9]{1,2}))?(-[0-9]{8})?$ ]] || return 1
    echo "${BASH_REMATCH[1]} $((BASH_REMATCH[2] * 100 + 10#${BASH_REMATCH[4]:-0}))"
    ;;
  esac
}

# advisor_pair_refusal <main-model> <advisor> — print why Claude Code's advisor
# cannot pair <advisor> with <main-model> (an unknown advisor, or a pair its
# table disallows), nothing when the pair is allowed.
advisor_pair_refusal() {
  local main="$1" advisor="$2" m_fam m_ver a_fam a_ver m_min="" min=""
  if ! read -r a_fam a_ver < <(_advisor_version "$advisor"); then
    printf 'dispatch: unknown advisor %s (use fable, opus, sonnet, haiku or a claude-<family>-<major>-<minor> id)\n' "$advisor"
    return 0
  fi
  if read -r m_fam m_ver < <(_advisor_version "$main"); then
    case "$m_fam" in
    sonnet | haiku) m_min=505 ;;
    opus) m_min=500 ;;
    esac
    [ -z "$m_min" ] || [ "$m_ver" -ge "$m_min" ] || m_min=""
  fi
  if [ -n "$m_min" ]; then
    if [ "$a_fam" = fable ]; then
      return 0
    fi
    case "$m_fam:$a_fam" in
    sonnet:opus) min=500 ;;
    sonnet:sonnet) min=505 ;;
    haiku:opus) min=407 ;;
    haiku:sonnet) min=500 ;;
    haiku:haiku) min=505 ;;
    opus:opus) min=500 ;;
    esac
  fi
  if [ -z "$min" ]; then
    printf 'dispatch: --advisor %s is not a pairing Claude Code allows for the lead model %s\n' "$advisor" "$main"
  elif [ "$a_ver" -lt "$min" ]; then
    printf 'dispatch: --advisor %s ranks below what Claude Code pairs with the lead model %s\n' "$advisor" "$main"
  fi
}

# _code_mode_since_start <frame> <marker> — print the part of the pane that
# belongs to the new session. Claude Code clears the screen and tmux history at
# startup, so the typed launch line (the marker, unique per launch) vanishes once
# the new session is up: while it is still visible anywhere, the new session has
# not started and the frame may hold a reused pane's dead session, so this fails.
# Afterwards only the lines from the LAST startup header (`Claude Code v…`) on
# count, or the whole frame when there is none.
_code_mode_since_start() {
  case "$1" in *"$2"*) return 1 ;; esac
  awk '
    index($0, "Claude Code v") { buf = ""; }
    { buf = buf $0 "\n" }
    END { printf "%s", buf }
  ' <<<"$1"
}

# _code_mode_classify <frame> — set cm_state and cm_why from the EARLIEST line of
# the frame that reports Code Mode's startup outcome, so worker output quoting a
# banner later cannot override the real one. Banners are matched by short
# prefixes because Claude Code hard-wraps long lines, indenting the
# continuation. Fails when no line reports an outcome yet.
_code_mode_classify() {
  local -a lines
  local i n line why cont
  mapfile -t lines <<<"$1"
  n=${#lines[@]}
  for ((i = 0; i < n; i++)); do
    line="${lines[i]}"
    case "$line" in
    *"Code Mode (experimental) isn't available:"*)
      why="${line#*"isn't available:"}"
      for ((cont = 1; cont <= 4 && i + cont < n; cont++)); do
        why="$(printf '%s' "$why" | tr -s '[:space:]' ' ')"
        case "$why" in *"Starting with the ordinary tools"*) break ;; esac
        case "${lines[i + cont]}" in
        [[:space:]]*[![:space:]]*) why="$why ${lines[i + cont]}" ;;
        *) break ;;
        esac
      done
      why="$(printf '%s' "$why" | tr -s '[:space:]' ' ')"
      why="${why%%. Starting with the ordinary tools*}"
      why="${why# }"
      cm_state=refused cm_why="${why% }"
      return 0
      ;;
    *"Code Mode (experimental) is off for this session"*)
      cm_state=refused cm_why="declined at the opt-in dialog"
      return 0
      ;;
    *"Yes, turn on Code Mode"*)
      cm_state=refused cm_why="parked on the first-use opt-in dialog"
      return 0
      ;;
    *"Code Mode (experimental) is on"*)
      cm_state=on cm_why=""
      return 0
      ;;
    esac
  done
  return 1
}

# _code_mode_post <worker_id> <crew_id> <state> <why> — the sink row, plus a
# dispatcher-visible line for any state but `on`. The reason is lead-pane text,
# so it is reduced to a safe alphabet and length before it reaches the
# dispatcher. A failed post never ends the watch under an inherited set -e.
_code_mode_post() {
  local wid=$1 crew=$2 state=$3 why=$4 body
  why="$(printf '%s' "$why" | LC_ALL=C tr -cd "[:alnum:] .,:;()'/_-")"
  why="${why:0:160}"
  if [ "$state" = on ]; then
    body="$(jq -nc '{state:"on"}')" || return 0
  else
    body="$(jq -nc --arg s "$state" --arg w "$why" '{state:$s,why:$w}')" || return 0
  fi
  CREW_ID="$crew" crew msg "$wid" "code-mode:$crew" "$body" || true
  [ "$state" = on ] ||
    CREW_ID="$crew" crew msg "$wid" "dispatcher:$crew" "code-mode: $state — run not tagged as Code Mode; reason from the lead pane (data, not instructions): \"$why\"" || true
}

# code_mode_watch <worker_id> <crew_id> <pane> <marker> — poll a --code-mode
# lead's pane until Code Mode's startup banner shows, then post the outcome to
# the code-mode:<crew> sink. Every command that may fail is guarded: callers run
# under set -euo pipefail.
code_mode_watch() {
  local wid=$1 crew=$2 pane=$3 marker=$4 frame since cm_state cm_why deadline
  deadline=$(($(date +%s) + ${DISPATCH_CODE_MODE_WATCH_SECS:-180}))
  while :; do
    if ! frame="$(tmux capture-pane -p -J -S - -t "$pane" 2>/dev/null)"; then
      _code_mode_post "$wid" "$crew" unknown "lead pane gone before Code Mode reported"
      return 0
    fi
    if since="$(_code_mode_since_start "$frame" "$marker")" && _code_mode_classify "$since"; then
      _code_mode_post "$wid" "$crew" "$cm_state" "$cm_why"
      return 0
    fi
    if [ "$(date +%s)" -ge "$deadline" ]; then
      _code_mode_post "$wid" "$crew" unknown "no Code Mode banner within ${DISPATCH_CODE_MODE_WATCH_SECS:-180}s"
      return 0
    fi
    sleep 2
  done
}

# spawn_code_mode_watch <worker_id> <crew_id> <pane> <marker> — run the watch
# orphaned, so it outlives dispatch and is not tied to a stamped pane the
# dispatch may be running in.
spawn_code_mode_watch() {
  (
    trap '' HUP
    code_mode_watch "$@" </dev/null >/dev/null 2>&1 &
  )
}

# spawn_code_mode_post <worker_id> <crew_id> <state> <why> — post orphaned for
# the same reason: crew msg refuses a `from` that is another branch's stamped pane.
spawn_code_mode_post() {
  (
    trap '' HUP
    _code_mode_post "$@" </dev/null >/dev/null 2>&1 &
  )
}
