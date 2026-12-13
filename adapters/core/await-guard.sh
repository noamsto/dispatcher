#!/usr/bin/env bash
# Await guard: an agy lead whose latest own status is `blocked` must not end its
# turn idle without a running `crew await`. The block-then-await protocol has the
# lead post `blocked` and then wait for the dispatcher's reply; an agy turn that
# just ends leaves nobody listening. On such a Stop this handler denies once, and
# hookyard turns the agy turn_end deny into a single forced continuation whose
# reason tells the lead to run the await.
#
# Registered in hookyard.json on turn_end for agy only. Every gate fails closed:
# any doubt abstains (no stdout, exit 0) rather than forcing a continuation.

set -euo pipefail

# Workers only, and leads only: a role pane or a subagent inherits the lead's
# CREW_WORKER_ID, but its turn end is not the lead's.
[[ -n ${CREW_WORKER_ID:-} ]] || exit 0
[[ -z ${CREW_ROLE_ID:-} ]] || exit 0
[[ -z ${CREW_SUBAGENT:-} ]] || exit 0
[[ ${CREW_SUP:-} != 1 ]] || exit 0

command -v jq >/dev/null || exit 0

input=$(cat)
fields=$(printf '%s' "$input" | jq -r '
  [ (.cwd // ""),
    (.native.conversationId // ""),
    (.native.rootConversationId // ""),
    (if .native.fullyIdle == true then "true" else "false" end),
    (.native.error // "") ] | map(tostring | gsub("\n"; " ")) | .[]' 2>/dev/null) || exit 0
{
  IFS= read -r cwd
  IFS= read -r conv
  IFS= read -r root
  IFS= read -r idle
  IFS= read -r err
} <<<"$fields" || true

# An agy subagent's Stop carries its own conversationId, distinct from the root's.
# Forcing it into `crew await` would consume the dispatcher's reply meant for the lead.
[[ -n $conv && $conv == "$root" ]] || exit 0
[[ $idle == true ]] || exit 0
[[ -z $err ]] || exit 0
[[ -n $cwd && -f $cwd/WORKER_TASK.md ]] || exit 0

crew_id=$(sed -nE '/^$/q; s/^crew_id: //p' "$cwd/WORKER_TASK.md" | head -n1)
[[ -n $crew_id ]] || exit 0

common="$(git -C "$cwd" rev-parse --path-format=absolute --git-common-dir 2>/dev/null || true)"
log=""
# A layout-2 crew's log lives under the state root (crew's StateRoot and
# ValidCrewID); an archived crew is left alone. The repo index is never scanned.
S=${XDG_STATE_HOME:-}
[[ $S == /* ]] || {
  S=''
  [[ ${HOME:-} != /* ]] || S=$HOME/.local/state
}
if [[ -n $S && $crew_id =~ ^[A-Za-z0-9._-]+$ && $crew_id != -* && $crew_id != . && $crew_id != .. ]]; then
  if [[ -f $S/crew/crews/$crew_id/meta.json ]]; then
    log="$S/crew/crews/$crew_id/events.jsonl"
  elif [[ -f $S/crew/archive/$crew_id/meta.json ]]; then
    exit 0
  fi
fi
if [[ -z $log && -n $common ]]; then
  log="$common/crew/events.jsonl"
fi
[[ -f $log ]] || exit 0

# The last state this session posted itself, over the last 2000 rows. A watchdog
# `blocked` row is skipped (it means alive), so the last remaining row decides.
state=$(tail -n 2000 "$log" 2>/dev/null |
  jq -Rr --arg c "$crew_id" --arg m "$CREW_WORKER_ID" '
    (fromjson? // empty)
    | select(.crew_id == $c and .kind == "status" and .from == $m)
    | select((.body.state == "blocked" and (.body.source // "") == "watchdog") | not)
    | .body.state' 2>/dev/null | tail -1 || true)
[[ $state == blocked ]] || exit 0

# Already awaiting: a `crew await <this worker id>` process is running.
# CREW_AWAIT_GUARD_PS_CMD overrides the process listing for tests.
ps_out=$(eval "${CREW_AWAIT_GUARD_PS_CMD:-ps -A -ww -o args=}" 2>/dev/null) || exit 0
found=$(printf '%s\n' "$ps_out" |
  awk -v id="$CREW_WORKER_ID" '
    {
      for (i = 1; i < NF; i++) {
        n = split($i, p, "/")
        if (p[n] == "crew" && $(i + 1) == "await") {
          for (j = i + 2; j <= NF; j++) if ($j == id) { print "1"; exit }
        }
      }
    }' || true)
[[ -z $found ]] || exit 0

# shellcheck disable=SC2016
reason='Your latest crew status is blocked and no crew await is running, so do not end your turn idle: run `crew await "$CREW_WORKER_ID" --timeout 300` now (for a `permission:` block, add `--from "dispatcher:<crew_id>"`) with a shell tool timeout above 300s, then handle its result per the worker protocol'"'"'s "Report to the bus" rules.'
jq -nc --arg r "$reason" '{hookSpecificOutput:{permissionDecision:"deny",permissionDecisionReason:$r}}'
