#!/usr/bin/env bash
# Keeps the super agent's tmux session running and tells the owner once per
# episode when workers wait with no engine attached.
#
# Usage: super-service.sh ensure|watch --session S --root R --engine E
# Env:   SUPER_TMUX, SUPER_DISPATCHER, SUPER_CREW, SUPER_JQ, SUPER_PS
#        (required); SUPER_NOTIFY (optional notify command).
set -euo pipefail

usage() {
  echo "usage: super-service.sh ensure|watch --session S --root R --engine E" >&2
  exit 2
}

fail() {
  echo "super-service: $*" >&2
  exit 1
}

cmd=${1:-}
[[ $cmd == ensure || $cmd == watch ]] || usage
shift

session='' root='' engine=''
while [[ $# -gt 1 ]]; do
  case $1 in
  --session) session=$2 ;;
  --root) root=$2 ;;
  --engine) engine=$2 ;;
  *) usage ;;
  esac
  shift 2
done
[[ $# -eq 0 ]] || usage

[[ -n ${SUPER_TMUX:-} && -n ${SUPER_DISPATCHER:-} && -n ${SUPER_CREW:-} ]] ||
  fail "SUPER_TMUX, SUPER_DISPATCHER and SUPER_CREW must be set"
[[ -n ${SUPER_JQ:-} && -n ${SUPER_PS:-} ]] ||
  fail "SUPER_JQ and SUPER_PS must be set"
[[ $session =~ ^[A-Za-z0-9_-]+$ ]] || fail "invalid --session '$session'"
[[ -n $root ]] || fail "--root must be set"
[[ $engine =~ ^[A-Za-z0-9_-]+$ ]] || fail "invalid --engine '$engine'"

created=0

ensure_session() {
  if "$SUPER_TMUX" has-session -t "=$session" 2>/dev/null; then
    return 0
  fi
  "$SUPER_TMUX" new-session -d -s "$session" -c "$root" \
    "$SUPER_DISPATCHER --super --agent $engine"
  created=1
}

# Classified by program only: a node- or bun-hosted CLI is recognised by its
# install path or script name (argv1), so a bash dispatcher or sleep never is.
is_engine() { # <ps args>
  local argv0 argv1 rest
  read -r argv0 argv1 rest <<<"$1"
  case ${argv0##*/} in
  claude | pi) return 0 ;;
  node | bun) ;;
  *) return 1 ;;
  esac
  case $argv1 in */claude-code/*) return 0 ;; esac
  case ${argv1##*/} in claude | pi) return 0 ;; esac
  return 1
}

engine_attached() {
  local pane pid ppid args child procs
  local -A kids=() argv=()
  read -r pane < <("$SUPER_TMUX" list-panes -s -t "=$session" -F '#{pane_pid}') || true
  [[ -n $pane ]] || fail "session $session has no pane"
  procs=$("$SUPER_PS" -A -o pid=,ppid=,args=) || fail "ps failed"
  while read -r pid ppid args; do
    kids[$ppid]+=" $pid"
    argv[$pid]=$args
  done <<<"$procs"

  local -a queue=("$pane")
  while [[ ${#queue[@]} -gt 0 ]]; do
    pid=${queue[0]}
    queue=("${queue[@]:1}")
    for child in ${kids[$pid]:-}; do
      is_engine "${argv[$child]}" && return 0
      queue+=("$child")
    done
  done
  return 1
}

live_worker_count() {
  local count
  count=$("$SUPER_CREW" fleet --json |
    "$SUPER_JQ" '[.[] | select((.state == "working" or .state == "blocked") and .stale != true)] | length') ||
    fail "crew fleet --json failed"
  [[ $count =~ ^[0-9]+$ ]] || fail "unexpected fleet count '$count'"
  echo "$count"
}

# A notifier failure is logged and returns nonzero, so the caller can leave the
# marker unwritten and retry on the next watch.
notify() { # <message>
  if [[ -n ${SUPER_NOTIFY:-} && -x $SUPER_NOTIFY ]]; then
    "$SUPER_NOTIFY" "dispatcher super agent" "$1" && return 0
    echo "super-service: notifier failed: $1" >&2
    return 1
  fi
  echo "super-service: $1" >&2
}

notice_if_stalled() {
  local marker="${XDG_STATE_HOME:-$HOME/.local/state}/dispatcher-super/notified"
  local workers
  workers=$(live_worker_count)
  if engine_attached || [[ $workers -eq 0 ]]; then
    rm -f -- "$marker"
    return 0
  fi
  [[ -e $marker ]] && return 0
  notify "workers are waiting in dispatcher with no engine in session $session" ||
    return 0
  mkdir -p -- "${marker%/*}"
  : >"$marker"
}

ensure_session
# A session created on this run is still booting, so its engine is not yet up.
if [[ $cmd == watch && $created -eq 0 ]]; then
  notice_if_stalled
fi
