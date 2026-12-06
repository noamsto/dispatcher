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

ensure_session() {
  if "$SUPER_TMUX" has-session -t "=$session" 2>/dev/null; then
    return 0
  fi
  "$SUPER_TMUX" new-session -d -s "$session" -c "$root" \
    "$SUPER_DISPATCHER --super --agent $engine"
}

# The pane root and anything naming dispatcher are never engines; a node-hosted
# CLI is matched by its script name (argv1) or its install path.
is_engine() { # <ps args>
  [[ $1 == *dispatcher* ]] && return 1
  [[ $1 == */claude-code/* ]] && return 0
  local argv0 argv1 rest
  read -r argv0 argv1 rest <<<"$1"
  case ${argv0##*/} in claude | pi) return 0 ;; esac
  case ${argv1##*/} in claude | pi) return 0 ;; esac
  return 1
}

engine_attached() {
  local pane pid ppid args child
  local -A kids=() argv=()
  pane=$("$SUPER_TMUX" list-panes -s -t "=$session" -F '#{pane_pid}' | sed -n '1p')
  while read -r pid ppid args; do
    kids[$ppid]+=" $pid"
    argv[$pid]=$args
  done < <("$SUPER_PS" -A -o pid=,ppid=,args=)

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

live_workers() {
  local count
  count=$("$SUPER_CREW" fleet --json |
    "$SUPER_JQ" '[.[] | select((.state == "working" or .state == "blocked") and .stale != true)] | length')
  [[ $count -gt 0 ]]
}

notify() { # <message>
  if [[ -n ${SUPER_NOTIFY:-} && -x $SUPER_NOTIFY ]]; then
    "$SUPER_NOTIFY" "dispatcher super agent" "$1"
  else
    echo "super-service: $1" >&2
  fi
}

notice_if_stalled() {
  local marker="${XDG_STATE_HOME:-$HOME/.local/state}/dispatcher-super/notified"
  if engine_attached || ! live_workers; then
    rm -f -- "$marker"
    return 0
  fi
  [[ -e $marker ]] && return 0
  mkdir -p -- "$(dirname -- "$marker")"
  : >"$marker"
  notify "workers are waiting in dispatcher with no engine in session $session"
}

ensure_session
if [[ $cmd == watch ]]; then
  notice_if_stalled
fi
