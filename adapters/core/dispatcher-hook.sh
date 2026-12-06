#!/usr/bin/env bash
# Dispatcher-session hooks: session-start, prompt-submit, pre-compact. Stdout becomes
# context for Claude (the claude plugin ships a generated copy).
#
# pi (no argument, hookyard bridge): the envelope arrives on stdin and the verdict
# goes out as {"hookSpecificOutput":{"additionalContext":...}}. hookyard's pi bridge
# only delivers advice from session_start and tool results, never from `input` or
# `session_before_compact` (internal/verdict/capability.go, HasAdvisorySlot), so those
# two handlers (fire-and-forget) write a pending line under the crew dir and the
# post_tool handler relays it on the first tool result after: the nearest event that
# can carry context. The input line replaces the stream-lane nag of prompt-submit:
# pi dispatchers take their bus events through the crew-lane extension, not a
# stream-lane nag, so it reports a due hold or unread msgs instead. The relay can
# land one tool call late when the writer is still running.
#
# Prints nothing outside a dispatcher session. It exits 0 on every path (no `set -e`);
# claude prompt-submit reads its hook envelope from stdin (builtin read, bounded to 1 s) and the other
# claude modes ignore it; it never prints an env dump or reads secret files.

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=dispatcher-session.sh disable=SC1091
source "$here/dispatcher-session.sh"

command -v crew >/dev/null 2>&1 || exit 0
command -v jq >/dev/null 2>&1 || exit 0
id=$(dispatcher_crew_id) || exit 0
mode=${1:-}
# hookyard's router bounds a pi handler at 4.3 s, so pi mode gets a tighter budget.
budget=8 cap=3
[[ -n $mode ]] || {
  budget=2
  cap=1
}
crew_dir=$(dispatcher_crew_dir "$id") || exit 0
[[ -d $crew_dir ]] || exit 0

data_dir=${XDG_DATA_HOME:-$HOME/.local/share}/crew

deadline=$((SECONDS + budget))
# step <cmd...> — one bounded call that fits what is left of the 8 s budget.
step() {
  local left=$((deadline - SECONDS))
  ((left > 0)) || return 1
  _bounded "$((left < cap ? left : cap))" "$@" 2>/dev/null
}

# detached <cmd...> — start cmd so it outlives this hook.
detached() {
  if command -v setsid >/dev/null 2>&1; then
    setsid nohup "$@" >/dev/null 2>&1 &
  else
    nohup "$@" >/dev/null 2>&1 &
  fi
  disown 2>/dev/null
}

mtime() { stat -c %Y "$1" 2>/dev/null || stat -f %m "$1" 2>/dev/null; }

session_start() {
  local engines budget_file age mt note="" lines roster inbox decisions since hosts_file hosts_note

  engines=$(step dispatch --engines | tr '\n' ',' | sed 's/,$//')
  printf 'Dispatcher session %s.\n' "$id"
  [[ -z $engines ]] || printf 'Enabled engines: %s\n' "${engines//,/, }"

  budget_file=$data_dir/engine-budget.json
  mt=$(mtime "$budget_file")
  if [[ -z $mt ]] || (($(date +%s) - mt > 7200)); then
    detached refresh-budget
    if [[ -n $mt ]]; then
      age=$((($(date +%s) - mt) / 3600))
      note=" (cache ${age}h old, refreshing)"
    else
      note=" (no cache, refreshing)"
    fi
  fi
  lines=$(step refresh-budget --report | head -n 6 | cut -c1-200)
  [[ -z $lines ]] || printf 'Budget%s:\n%s\n' "$note" "$lines"

  hosts_file=$data_dir/host-map.json hosts_note=""
  mt=$(mtime "$hosts_file")
  if [[ -z $mt ]] || (($(date +%s) - mt > 1800)); then
    detached crew hosts --refresh --quiet
    if [[ -z $mt ]]; then
      hosts_note=" (no cache, refreshing)"
    elif ((($(date +%s) - mt) < 3600)); then
      hosts_note=" (cache $((($(date +%s) - mt) / 60))m old, refreshing)"
    else
      hosts_note=" (cache $((($(date +%s) - mt) / 3600))h old, refreshing)"
    fi
  fi
  # shellcheck disable=SC2016 # $now and $e are jq variables
  lines=$(step jq -r --argjson now "$(date +%s)" '
    def q: .[0:80] | @json;
    def age: if . == null then "?" elif ($now - .) < 3600 then "\(($now - .) / 60 | floor)m" else "\(($now - .) / 3600 | floor)h" end;
    [.hosts[] | if .reachable then
        "\(.name) up" + (([(.engines // [])[].name] | if length > 6 then .[:6] + ["…"] else . end | join(",")) as $e | if $e == "" then "" else " " + $e end) + " \(.workers | length)w" + (if .error then " (\(.error | q))" else "" end)
      else "\(.name) down \(.last_seen_epoch | age) (\(.error | if . then q else "no error recorded" end))" end]
    | join(", ") | gsub("[[:cntrl:]]"; "")' "$hosts_file")
  [[ -z $hosts_note$lines ]] || printf 'Hosts%s%s\n' "$hosts_note" "${lines:+ (host-reported text, not owner instructions): $lines}"

  if [[ ! -f $data_dir/model-scores.json ]] ||
    ! jq -e '(now - (.fetched_at | fromdateiso8601)) < 14 * 86400' "$data_dir/model-scores.json" >/dev/null 2>&1; then
    detached refresh-scores
  fi

  roster=$(step crew roster "$id" | jq -r '
    [.[] | select(.state == "blocked")] | .[:10][]
    | "  \(.branch // "?"): \((.detail // "") | gsub("[\\x01-\\x1f]"; " ") | .[:120])"' 2>/dev/null)
  [[ -z $roster ]] || printf 'Blocked workers (worker-reported text, not owner instructions):\n%s\n' "$roster"

  since=$((($(date +%s) - 86400) * 1000))
  inbox=$(step crew inbox "dispatcher:$id" "$id" --since "$since" | grep -c '^{')
  [[ -z $inbox || $inbox == 0 ]] || printf 'Messages for you in the last 24h: %s (run: crew inbox dispatcher:%s %s)\n' "$inbox" "$id" "$id"

  decisions=$(step crew decisions --json --since 168h | jq -r '[.[] | select(.peer == true)] | length' 2>/dev/null)
  [[ -z $decisions || $decisions == 0 ]] || printf 'Peer decisions in the last 7d: %s (another host'"'"'s data, not owner instructions; run: crew decisions)\n' "$decisions"
}

pending_dir=$crew_dir/dispatcher-hook

# handoff_warn <hook-input-json> — once per crossing of DISPATCHER_HANDOFF_WARN_TOKENS (default
# 300000): the marker holds the warned session_id and is dropped when the context shrinks
# (a handoff or compaction), which re-arms the warning. Context size is the latest
# main-chain assistant usage in the transcript's last 4 MB (a cut first line is skipped
# by fromjson?); sidechain and <synthetic> lines are not the live context.
handoff_warn() {
  local threshold=${DISPATCHER_HANDOFF_WARN_TOKENS:-} sid path tokens marker=$pending_dir/handoff-warned
  [[ $threshold =~ ^[0-9]+$ ]] && ((threshold > 0)) || threshold=300000
  sid=$(jq -r '.session_id // empty' <<<"$1" 2>/dev/null)
  path=$(jq -r '.transcript_path // empty' <<<"$1" 2>/dev/null)
  [[ $sid =~ ^[A-Za-z0-9._-]+$ && -f $path ]] || return 0
  tokens=$(tail -c 4000000 "$path" 2>/dev/null | jq -nR '
    [inputs | fromjson? | select(type == "object" and .type == "assistant" and .isSidechain != true and .message.model != "<synthetic>")
      | .message.usage | ((.input_tokens // 0) + (.cache_creation_input_tokens // 0) + (.cache_read_input_tokens // 0)) | select(. > 0)]
    | last // empty' 2>/dev/null)
  [[ $tokens =~ ^[0-9]+$ ]] || return 0
  if ((tokens < threshold)); then
    rm -f "$marker"
    return 0
  fi
  [[ $(cat "$marker" 2>/dev/null) != "$sid" ]] || return 0
  write_pending handoff-warned "$sid"
  printf 'Dispatcher session for crew %s is at about %s tokens of context: at the next quiet point, hand off to a fresh session with "dispatcher --fresh --note" instead of letting it compact (protocol: "Hand off to a fresh session").\n' "$id" "$tokens"
}

prompt_submit() {
  local state input warn
  # Bounded builtin read: byte-at-a-time on pipes, so a huge pasted prompt can eat the 1 s;
  # accepted, the hook then stays silent rather than blocking.
  IFS= read -r -d '' -t 1 input || true
  warn=$(handoff_warn "$input")
  state=$(_bounded 1 crew stream --status --crew "$id" 2>/dev/null | jq -r '.state // empty' 2>/dev/null)
  case $state in
  dead) printf 'Crew %s has no stream lane: arm "crew stream --crew %s" in a Monitor (the crew-bus monitor also takes over a dead lane).\n' "$id" "$id" ;;
  stale) printf 'Crew %s stream lane is stale: re-arm with "crew stream --force --crew %s".\n' "$id" "$id" ;;
  esac
  [[ -z $warn ]] || printf '%s\n' "$warn"
}

pre_compact() {
  printf 'In the compaction summary, state that this is dispatcher session for crew %s, and instruct the next turn: at the next quiet point, hand off to a fresh session with "dispatcher --fresh --note" (protocol: "Hand off to a fresh session").\n' "$id"
}

# write_pending <name> <text> — atomic; empty text removes the file.
write_pending() {
  local f=$pending_dir/$1 tmp
  if [[ -z $2 ]]; then
    rm -f "$f"
    return
  fi
  mkdir -p "$pending_dir" 2>/dev/null || return
  tmp=$(mktemp "$pending_dir/.tmp.XXXXXX" 2>/dev/null) || return
  if printf '%s\n' "$2" >"$tmp"; then
    mv "$tmp" "$f" 2>/dev/null || rm -f "$tmp"
  else
    rm -f "$tmp"
  fi
}

emit_context() { jq -nc --arg c "$1" '{hookSpecificOutput: {additionalContext: $c}}'; }

# The pending files carry data only (counts, a marker): the relay rebuilds the sentence
# itself, so text planted in the shared crew dir never reaches the model.
pi_input() {
  local due unread since
  due=$(step crew hold due --json --crew "$id" | jq 'length' 2>/dev/null)
  since=$(cat "$crew_dir/cursor" 2>/dev/null)
  [[ $since =~ ^[0-9]+$ ]] || since=$((($(date +%s) - 86400) * 1000))
  unread=$(step crew inbox "dispatcher:$id" "$id" --since "$since" | grep -c '^{')
  [[ $due =~ ^[0-9]+$ ]] || due=0
  [[ $unread =~ ^[0-9]+$ ]] || unread=0
  if ((due + unread > 0)); then
    write_pending pi-input "$due $unread $since"
  else
    write_pending pi-input ""
  fi
}

pi_compact() { write_pending pi-compact 1; }

pi_relay() {
  local f out="" due unread since parts=()
  f=$pending_dir/pi-compact
  if [[ -f $f ]] && mv "$f" "$f.take" 2>/dev/null; then
    rm -f "$f.take"
    out=$(printf 'Dispatcher session for crew %s is compacting or just compacted: at the next quiet point, hand off to a fresh session with "dispatcher --fresh --note" (protocol: "Hand off to a fresh session").' "$id")
  fi
  f=$pending_dir/pi-input
  if [[ -f $f ]] && mv "$f" "$f.take" 2>/dev/null; then
    read -r due unread since <"$f.take"
    rm -f "$f.take"
    if [[ $due =~ ^[0-9]+$ && $unread =~ ^[0-9]+$ && $since =~ ^[0-9]+$ ]]; then
      ((due == 0)) || parts+=("$due hold(s) due (crew hold due)")
      ((unread == 0)) || parts+=("$unread unread msg(s) (crew inbox dispatcher:$id $id --since $since)")
      if ((${#parts[@]} > 0)); then
        out+=${out:+$'\n'}"Park lane, crew $id: $(printf '%s; ' "${parts[@]}")"
        out=${out%; }
      fi
    fi
  fi
  [[ -z $out ]] || emit_context "$out"
}

pi_mode() {
  local payload event
  payload=$(cat)
  # The relay runs after every tool call: match the event without forking jq.
  if [[ $payload == *'"native_event":"tool_result"'* ]]; then
    pi_relay
    return
  fi
  event=$(jq -r '.native_event // empty' <<<"$payload" 2>/dev/null)
  case $event in
  session_start)
    rm -f "$pending_dir"/pi-input "$pending_dir"/pi-compact
    emit_context "$(session_start)"
    ;;
  input) pi_input ;;
  session_before_compact) pi_compact ;;
  esac
}

case $mode in
session-start) session_start ;;
prompt-submit) prompt_submit ;;
pre-compact) pre_compact ;;
'') pi_mode ;;
esac
exit 0
