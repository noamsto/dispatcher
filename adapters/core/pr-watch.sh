# shellcheck shell=bash
# pr-watch — block until a GitHub PR changes, print one JSON event, exit 0.
#
# Babysitting a posted review is otherwise manual: a human tells an agent "watch
# it and approve when you're happy", every single time, and an agent that polls
# `gh pr view` in a loop burns a whole session idling and dies on compaction. The
# wake belongs in a primitive, not in a parked session.
#
# Standalone by construction: no crew, no dispatcher, no $CREW_ID, no bus — a
# plain agent session (background the call, handle the event on completion) or a
# human at a shell gets identical behaviour. `crew pr-watch` is a thin bus bridge
# layered on top; bus integration is opt-in, never the substrate.
#
# With `forged` on PATH, its change stream wakes the loop early; --interval is
# then only the backstop period, and the sole mechanism when forged is missing or
# its stream fails. An event is a hint to re-poll, never a change by itself.
#
# With forged present, PR state and review threads come from one `forged pr view`
# (shared cache; a poll after a forged event bypasses it, a plain interval poll
# may use it). Any forged failure or truncated thread list falls back to
# `gh pr view` + `gh api .../comments`. Upgrade nuance: forged thread comments
# carry no updatedAt, so thread_at is the newest createdAt rather than
# updated_at // created_at; a cursor fires once at most, and only if a thread
# comment was edited after creation.
#
# The shebang + `set -euo pipefail` are prepended by writeShellApplication, so
# this file is only the body.

usage() {
  echo "usage: pr-watch <N> [--repo owner/name] [--timeout S] [--interval S]" >&2
}

pr="${1:-}"
shift || true
case "$pr" in '' | *[!0-9]*)
  usage
  exit 1
  ;;
esac

repo=""
timeout=1800
interval=60
while [ $# -gt 0 ]; do
  case "$1" in
  --repo)
    repo="${2:-}"
    [ -n "$repo" ] || {
      echo "pr-watch: --repo needs owner/name" >&2
      exit 1
    }
    shift 2
    ;;
  --timeout)
    timeout="${2:-}"
    shift 2
    ;;
  --interval)
    interval="${2:-}"
    shift 2
    ;;
  *)
    echo "pr-watch: unknown arg '$1'" >&2
    exit 1
    ;;
  esac
done
case "$timeout" in '' | *[!0-9]*)
  echo "pr-watch: --timeout must be a positive integer number of seconds" >&2
  exit 1
  ;;
esac
case "$interval" in '' | *[!0-9]*)
  echo "pr-watch: --interval must be a positive integer number of seconds" >&2
  exit 1
  ;;
esac
# An unbounded park is rejected for the same reason `crew watch` rejects one: a
# reaped indefinite park is undetectable, so the caller can never tell "still
# waiting" from "died".
[ "$timeout" -gt 0 ] || {
  echo "pr-watch: --timeout must be > 0 (an indefinite park would be undetectable if reaped)" >&2
  exit 1
}
[ "$interval" -gt 0 ] || {
  echo "pr-watch: --interval must be > 0" >&2
  exit 1
}

if [ -z "$repo" ]; then
  repo=$(git config --get remote.origin.url 2>/dev/null |
    sed -E 's#(git@|https://)([^/:]+)[/:]##; s#\.git$##' || true)
fi
case "$repo" in
*/*) ;;
*)
  echo "pr-watch: pass --repo owner/name (no origin remote here to derive it from)" >&2
  exit 1
  ;;
esac

# Per-PR cursor, so a restart cannot re-deliver an event the caller already
# handled — and, symmetrically, so a change that lands while nothing is watching
# fires on the next start instead of being lost. Repo-keyed path, never a
# git dir: `pr-watch` must work with no repo checked out at all.
state_dir="${XDG_DATA_HOME:-$HOME/.local/share}/crew/pr-watch/$repo"
state_file="$state_dir/$pr.json"
mkdir -p "$state_dir"

# One fingerprint of every watched signal. Firing on "the fingerprint moved"
# rather than five bespoke comparisons is what keeps the signals from drifting
# apart, and it makes the cursor a single durable value.
#
# `checks` collapses the rollup to one aggregate conclusion on purpose: a
# babysitter cares that CI flipped, not that one of nine checks moved from
# queued to running while the rest are still pending.
_pr_fields=headRefOid,state,reviewDecision,latestReviews,statusCheckRollup,comments,baseRefName,baseRefOid,mergeable
_poll() { # [max-age] -> fingerprint JSON, non-zero when the PR could not be read
  local view threads age=()
  [ -z "${1:-}" ] || age=(--max-age "$1")
  if command -v forged >/dev/null 2>&1 &&
    view=$(forged pr view "$pr" -R "$repo" --json "$_pr_fields,reviewThreads" ${age[@]+"${age[@]}"} 2>/dev/null) &&
    jq -e 'any(.reviewThreads[]?; .commentsTruncated == true) | not' <<<"$view" >/dev/null; then
    threads=$(jq -r '.reviewThreads[]?.comments[]?.createdAt' <<<"$view")
  else
    view=$(gh pr view "$pr" --repo "$repo" --json "$_pr_fields") || return 1
    # Review-thread replies are the whole point of the watch and live on their
    # own endpoint — no `gh pr view` field carries them. --paginate: the newest
    # reply on a long thread is on the last page.
    threads=$(gh api "repos/$repo/pulls/$pr/comments" --paginate \
      -q '.[] | (.updated_at // .created_at)') || return 1
  fi
  printf '%s' "$view" | jq -c \
    --arg thread_at "$(printf '%s\n' "$threads" | sort | tail -1)" \
    --argjson thread_n "$(printf '%s' "$threads" | grep -c . || true)" '
      ([.statusCheckRollup[]? | (.conclusion // .state // .status // "")]) as $c
      | {
          head_sha: (.headRefOid // ""),
          state: (.state // ""),
          review_decision: (.reviewDecision // ""),
          review_at: ([.latestReviews[]?.submittedAt | select(. != null)] | sort | last // ""),
          checks: (
            if ($c | length) == 0 then "NONE"
            elif ($c | any(IN("FAILURE","TIMED_OUT","CANCELLED","ACTION_REQUIRED","STARTUP_FAILURE","STALE","ERROR"))) then "FAILURE"
            elif ($c | any(IN("","PENDING","IN_PROGRESS","QUEUED","WAITING","REQUESTED","EXPECTED"))) then "PENDING"
            else "SUCCESS" end
          ),
          thread_at: ([$thread_at, (.comments[]?.createdAt)] | map(select(. != null and . != "")) | sort | last // ""),
          thread_n: ((.comments | length) + $thread_n),
          base_sha: (.baseRefOid // ""),
          mergeable: (.mergeable // "UNKNOWN")
        }'
}

_save() { # atomic: a half-written cursor would re-fire forever
  local tmp
  tmp=$(mktemp "$state_dir/.$pr.XXXXXX")
  printf '%s\n' "$1" >"$tmp"
  mv -f "$tmp" "$state_file"
}

_settle() { # GitHub computes mergeable lazily, so unknown keeps the last known value.
  local p
  p="${prev:-null}"
  cur=$(jq -nc --argjson cur "$cur" --argjson prev "$p" '
    def known: . != null and . != "" and . != "UNKNOWN";
    $cur | .mergeable = (
      if (.mergeable | known) then .mergeable
      elif ($prev | type == "object") and ($prev.mergeable | known) then $prev.mergeable
      else "UNKNOWN" end
    )')
}

# The first poll must succeed: it is the baseline, and a bad PR number or a
# missing gh auth is a caller error, not something to spin on until timeout.
# Later failures are transient by assumption and keep the park alive.
cur=$(_poll 0) || {
  echo "pr-watch: could not read PR $pr in $repo" >&2
  exit 1
}

prev=$(cat "$state_file" 2>/dev/null || true)
printf '%s' "$prev" | jq -e type >/dev/null 2>&1 || prev=""
_settle
if [ -n "$prev" ]; then
  prev=$(jq -c --argjson cur "$cur" '$cur + .' <<<"$prev")
fi
[ -n "$prev" ] || {
  _save "$cur"
  prev="$cur"
}
# A cursor from before base_sha/mergeable existed matches once those keys are
# filled, so the park stays quiet — but the file still has to grow them.
if [ "$prev" = "$cur" ] && [ "$(jq -c . <"$state_file")" != "$cur" ]; then
  _save "$cur"
fi

# PR_WATCH_CLOCK=<file> is a test-only virtual clock, same pattern as
# crew.sh's CREW_CLOCK: _pw_now_ms reads epoch milliseconds from it and
# _pw_sleep advances it instead of waiting. It starts at the real time and
# only moves forward. The emitted event's ts stays real — it is the
# caller-facing record of when the change was observed, not loop bookkeeping.
_pw_now_ms() {
  [ -n "${PR_WATCH_CLOCK:-}" ] || {
    jq -nc 'now*1000|floor'
    return
  }
  [ -s "$PR_WATCH_CLOCK" ] || jq -nc 'now*1000|floor' >"$PR_WATCH_CLOCK"
  cat "$PR_WATCH_CLOCK"
}
_pw_sleep() {
  [ -n "${PR_WATCH_CLOCK:-}" ] || {
    sleep "$1"
    return
  }
  local s="${1%%.*}"
  [ "$s" = "$1" ] || s=$((${s:-0} + 1))
  printf '%s\n' "$(($(_pw_now_ms) + s * 1000))" >"$PR_WATCH_CLOCK"
}

# Wait up to $1 seconds, returning early on the first forged event. A stream
# that dies for any reason but its own timeout is replaced by a plain sleep for
# the remainder, so a broken forged never becomes a busy loop.
_pw_fdir=""
_pw_fpid=""
_pw_woke=0 # 1 when the last wait ended on a forged event (or a dead stream): re-poll fresh
_pw_reap() {
  [ -z "$_pw_fpid" ] || kill "$_pw_fpid" 2>/dev/null || true
  [ -z "$_pw_fdir" ] || rm -rf -- "$_pw_fdir"
}
trap _pw_reap EXIT
_pw_wait() {
  _pw_woke=0
  if [ -n "${PR_WATCH_CLOCK:-}" ] || ! command -v forged >/dev/null 2>&1; then
    _pw_sleep "$1"
    return
  fi
  local began=$SECONDS got=0 rc=0 rest left
  left=$(((deadline - $(_pw_now_ms) + 999) / 1000))
  [ "$left" -ge 1 ] || return 0
  [ "$left" -ge "$1" ] || set -- "$left"
  _pw_fdir=$(mktemp -d)
  mkfifo "$_pw_fdir/ev"
  timeout "$1" forged watch -R "$repo" --pr "$pr" >"$_pw_fdir/ev" 2>/dev/null &
  _pw_fpid=$!
  local rrc=0
  read -r -t "$1" _ <"$_pw_fdir/ev" || rrc=$?
  [ "$rrc" -ne 0 ] || got=1
  kill "$_pw_fpid" 2>/dev/null || true
  wait "$_pw_fpid" || rc=$?
  _pw_fpid=""
  rm -rf -- "$_pw_fdir"
  _pw_fdir=""
  if [ "$got" -eq 1 ] || { [ "$rrc" -le 128 ] && [ "$rc" -ne 124 ]; }; then
    _pw_woke=1
  fi
  [ "$got" -eq 0 ] || return 0
  [ "$rrc" -le 128 ] || return 0
  [ "$rc" -ne 124 ] || return 0
  rest=$(($1 - (SECONDS - began)))
  [ "$rest" -le 0 ] || _pw_sleep "$rest"
}

start=$(_pw_now_ms)
deadline=$((start + timeout * 1000))
while :; do
  changed=$(jq -nc --argjson a "$prev" --argjson b "$cur" '
    def known: . != null and . != "" and . != "UNKNOWN";
    [$b | to_entries[]
      | select(.value != ($a[.key] // null))
      | select(.key != "mergeable" or ((.value | known) and (($a.mergeable // null) | known)))
      | .key]')
  [ "$changed" != "[]" ] && {
    jq -nc --arg repo "$repo" --argjson pr "$pr" --argjson changed "$changed" \
      --argjson state "$cur" --argjson was "$prev" \
      '{ts:(now*1000|floor), repo:$repo, pr:$pr,
          url:("https://github.com/"+$repo+"/pull/"+($pr|tostring)),
          changed:$changed, state:$state,
          was:($changed | map({key:., value:($was[.] // null)}) | from_entries)}'
    _save "$cur"
    exit 0
  }
  [ "$cur" != "$prev" ] && {
    _save "$cur"
    prev="$cur"
  }
  [ "$(_pw_now_ms)" -ge "$deadline" ] && {
    echo "pr-watch: park ended after ${timeout}s — PR $pr unchanged" >&2
    exit 0
  }
  _pw_wait "$interval"
  fresh=""
  [ "$_pw_woke" -eq 0 ] || fresh=0
  if next=$(_poll "$fresh"); then
    cur="$next"
    _settle
  fi
done
