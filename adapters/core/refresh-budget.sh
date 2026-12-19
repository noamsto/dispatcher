#!/usr/bin/env bash
# refresh-budget — probe per-engine subscription quota for budget-aware
# dispatching.
#
# Writes ${XDG_DATA_HOME:-~/.local/share}/crew/engine-budget.json. The
# dispatcher reads it when judging engine/rung, and dispatch.sh enforces the
# >=95% gate (see DISPATCHER_PROTOCOL.md). Refresh by hand or at dispatcher
# session start — no daemon. Every probe degrades to null on failure: a
# missing engine entry is "unknown", never "exhausted".
#
# --report renders the cached file's lever/summary output with no probing at
# all — no curl/codex/tmux/dispatch-config call. --report --json emits the
# same per-window figures (plus pi's openrouter fields) as one JSON document
# instead. Both exit 1 when no cache exists yet.
#
# The probing run also prints live slot use per localModels entry, counted
# from the tmux pane stamps; --report does not (no tmux/dispatch-config call).
#
#   claude — GET /api/oauth/usage with the access token from
#     ~/.claude/.credentials.json (stays local, never printed). Fallback 1: a
#     statusline-dumped rate_limits payload at $XDG_DATA_HOME/crew/claude-
#     statusline.json, used only when its mtime is <2h old. Fallback 2: scrape
#     the ⚡ NN% / 7d NN% the statusline already renders out of live worker
#     tmux panes (neither of the above exists on a macOS host — Keychain
#     holds the OAuth token instead of the credentials file, and nothing
#     persists the statusline's ephemeral rate_limits payload — see
#     probe_claude_pane_scrape below for why this is scoped and anchored the
#     way it is).
#   codex  — `codex app-server --stdio` JSON-RPC account/rateLimits/read
#     (experimental API; any failure -> null).
#   grok   — cursor.com/api/usage-summary (cursor_usage below). Token: macOS
#     keychain item cursor-access-token, else on Linux the accessToken in
#     ${XDG_CONFIG_HOME:-~/.config}/cursor/auth.json. Account: cli-config.json
#     authInfo, else the token's JWT `sub`. The token reaches curl only through
#     a config on stdin and jq only on stdin. Exit codes 2/3/4/5 (no token / no
#     account / fetch failed / unrecognised) map to the warnings in main. The
#     entry carries spend {used_usd, limit_usd} when the plan reports dollars;
#     credits_cover and limit_reached derive from the on-demand pools. Grok
#     Build (cursor-agent --version's first line starts with grok, or `grok`
#     is on PATH) reads `grok usage --json` into source grok_usage and does
#     not call cursor_usage; failure is exit 6.
#   agy    — `agy usage --json` (timeout 15). engines.agy is null, or
#     {source: agy_usage, plan_type: null, pools} with no top-level windows
#     and no top-level limit_reached. Group names (case-insensitive) starting
#     gemini, claude or gpt become pools gemini and claude_gpt; any other
#     name, two groups for one pool, two buckets for one window, a status
#     other than SUCCESS, missing groups, or a non-object is a null entry.
#     Each pool has windows 5h and/or 7d (weekly maps to 7d). used_pct is ((1 - remaining_fraction) * 1000 | round) / 10.
#     A reset whose parsed epoch is 0, or whose string starts with
#     1970-01-01, is idle: true with resets_at null (0 is not stored).
#     limit_reached is {reason: "<window> remaining 0%", resets_at} when any
#     non-idle bucket has remaining_fraction <= 0, else null. Exit 2 (no agy
#     CLI) and any other failure map to the warnings in main.
#   pi     — GET /api/v1/key on OpenRouter (usage-priced, so there is no
#     quota to probe — only a spend-vs-target check). Key resolution:
#     DISPATCH_OPENROUTER_KEY_FILE's first line, exclusively when set (an
#     unreadable or empty file is unknown, never a fallback), else
#     OPENROUTER_API_KEY, else (last resort) pi's own login:
#     ${PI_CODING_AGENT_DIR:-~/.pi/agent}/auth.json read-only (.openrouter.key
#     when type is "api_key", .openrouter.access when "oauth"), then `pi auth
#     print-api-key --provider openrouter` (pi 0.83+, timeout-bounded); the
#     value must look like an sk-or-v1- key. The key goes to curl through -K -
#     on stdin only, never argv, and is never printed or cached. A key whose
#     credit limit is set and exhausted (limit_remaining <= 0) sets
#     engines.pi.limit_reached, which gates `dispatch --agent pi`. spend_usd is
#     the per-key current-UTC-month figure (data.usage_monthly); the target
#     comes from DISPATCH_OPENROUTER_MONTHLY_USD, else a positive key `limit`
#     whose limit_reset is "monthly" (target_source key_limit). No key -> engines.pi is
#     null (informational, never blocking).
#
#     engines.pi.workers maps a branch to {provider, model, pane_model,
#     response_id, crew, at}: the upstream provider OpenRouter routed a live pi
#     lead to. Leads are tmux panes whose @crew_role is empty or "lead", whose
#     @crew_model starts openrouter/ and which still run an engine (at most 8
#     branches); `crew roster --live` (this host only) gives the lead's
#     engine_session, the newest responseId in its worker session file is
#     looked up at GET /api/v1/generation (one request per new responseId;
#     the key goes through -K - on stdin only, like the key probe). Session
#     ids and response ids are shape-checked before reaching the URL; provider
#     and model are stripped of control bytes and capped. A failed lookup keeps
#     the branch's previous entry; the map keeps the 64 newest by at. A failed
#     key probe makes engines.pi null or OpenRouter-less, and drops the map.
#
# anthropicCredits ({balance_usd, expires, as_of} in the settings) adds
# engines.pi.anthropic = {balance_usd, spent_usd, spend_source, remaining_usd,
# used_pct, starts_at, resets_at, expired}: the prepaid Anthropic credit pi's
# direct anthropic/* models draw on (no API returns the balance). With an Admin
# key file (DISPATCH_ANTHROPIC_ADMIN_KEY_FILE, exclusive when set, else the
# settings' anthropic.adminKeyFile; first line is the key, sent to curl via -K -
# on stdin only, never argv, printed or cached) spent_usd is the organization's
# spend from GET /v1/organizations/cost_report (spend_source "cost_report"),
# which sees every client of the org, not just pi. Buckets are whole UTC days:
# starting_at is as_of floored to its UTC day, so that day's bucket is counted
# in full (a conservative overestimate; set as_of at a day boundary for
# exactness); starts_at stays the exact as_of. amount is cents, summed over
# has_more/next_page (at most 24 pages). No key configured, or an unreadable or
# empty key file, HTTP/transport/timeout failure, partial paging or unparseable
# body (one warning naming the cause) falls back to the estimate from pi's own
# session records (spend_source "sessions"). That estimate sums
# message.usage.cost.total over message lines whose provider is exactly "anthropic" (openrouter lines naming an
# anthropic/ model bill OpenRouter) with a timestamp at or after as_of, in
# <dir>/sessions/*/*.jsonl of the worker agent dir (~/.pi/dispatcher-worker,
# what `crew pi-agent-dir` prints) and the interactive one
# (PI_CODING_AGENT_DIR, else ~/.pi/agent), each scanned once; a file last
# written before as_of is skipped. It sits beside engines.pi.windows, never in
# it, so no quota gate reads it as a window; with no OpenRouter key engines.pi
# holds it alone, which budget-gate.sh still reads as unknown. Spend pi did not
# record is unseen, and so is another host's: the estimate counts only the
# spend this host's pi recorded, so set the grant on one host (a dispatch
# --host launch never admits the credit patterns).
set -euo pipefail

OUT_DIR="${XDG_DATA_HOME:-$HOME/.local/share}/crew"
OUT="$OUT_DIR/engine-budget.json"
STATUSLINE_CACHE="$OUT_DIR/claude-statusline.json"
CREDENTIALS="$HOME/.claude/.credentials.json"
STALE_AFTER_S=7200

warn() { printf 'refresh-budget: %s\n' "$*" >&2; }

# iso_epoch: an ISO-8601 date (YYYY-MM-DD, 00:00 UTC) or datetime
# (YYYY-MM-DDTHH:MM[:SS[.frac]], zone Z or +-HH:MM, none = UTC) to epoch
# seconds, else null. Byte-identical to dispatch-config.sh's copy, which
# validates anthropicCredits, and dispatch.sh's, which checks the estimate
# against the grant (tests/refresh-budget.bats pins the three).
# shellcheck disable=SC2016 # jq program text, not shell
iso_epoch_def='def iso_epoch:
  (if type == "string" then (capture("\\A(?<y>[0-9]{4})-(?<mo>[0-9]{2})-(?<d>[0-9]{2})(T(?<h>[0-9]{2}):(?<mi>[0-9]{2})(:(?<s>[0-9]{2})(\\.[0-9]+)?)?(?<z>Z|[+-][0-9]{2}:[0-9]{2})?)?\\z") // null) else null end) as $c
  | if $c == null then null
    else ([$c.y, $c.mo, $c.d, $c.h // "0", $c.mi // "0", $c.s // "0"] | map(tonumber)) as [$y, $mo, $d, $h, $mi, $s]
      | (if ($c.z // "Z") == "Z" then 0
         else ($c.z[1:3] | tonumber) as $oh | ($c.z[4:6] | tonumber) as $om
           | if $oh > 23 or $om > 59 then null else ($oh * 3600 + $om * 60) * (if $c.z[0:1] == "-" then -1 else 1 end) end
         end) as $off
      | if $mo < 1 or $mo > 12 or $d < 1 or $h > 23 or $mi > 59 or $s > 59 or $off == null then null
        else ([$y, $mo - 1, $d, $h, $mi, $s, 0, 0] | mktime) as $t
          | if ($t | gmtime | .[0:3] | map(floor)) != [$y, $mo - 1, $d] then null else $t - $off end
        end
    end;'

# shellcheck source=/dev/null
. "${OPENROUTER_KEY_LIB:-@openrouterKeyLib@}"

usage() {
  printf 'usage: refresh-budget [--report [--json]]\n' >&2
  exit 2
}

report_mode=false
json_mode=false
while [[ $# -gt 0 ]]; do
  case "$1" in
  --report)
    report_mode=true
    shift
    ;;
  --json)
    json_mode=true
    shift
    ;;
  *) usage ;;
  esac
done
[[ $json_mode == false || $report_mode == true ]] || usage

# Shared by report() (the lever/summary render, on both the fresh-probe path
# and --report) and report_json(). wsecs covers only the windows with a known
# nominal length — codex's 1d/unknown/other buckets have none, so no pace can
# be computed for them. A window carrying starts_at (pi's calendar `month`,
# grok's billing cycle — neither has a fixed length) supplies its own.
# shellcheck disable=SC2016  # jq's own $vars, not bash expansions
JQ_DEFS='
  def reltime: . as $s
    | ($s / 86400 | floor) as $d
    | (($s % 86400) / 3600 | floor) as $h
    | (($s % 3600) / 60 | floor) as $m
    | if $d > 0 then "\($d)d \($h)h"
      elif $h > 0 then "\($h)h \($m)m"
      else "\($m)m" end;
  def wsecs($k; $w): if $w.starts_at != null and $w.resets_at != null then ($w.resets_at - $w.starts_at)
    elif $k == "5h" then 18000
    elif ($k == "7d" or $k == "7d_opus" or $k == "7d_sonnet") then 604800
    else null end;
  def elapsed_pct($resets_at; $L): (100 * ($L - ($resets_at - $now)) / $L) as $x
    | if $x < 0 then 0 elif $x > 100 then 100 else $x end;
  def usd: (. * 100 | round) as $c
    | "\($c / 100 | floor).\(($c % 100) | tostring | if length == 1 then "0" + . else . end)";
  # bare: an engine entry with no reading of its own, null or holding only
  # pi'"'"'s anthropic/gemini estimates; every OpenRouter quota reader treats them as unknown.
  def bare: . == null or (type == "object" and (has("anthropic") or has("gemini")) and del(.anthropic, .gemini) == {});
  # credit_elapsed / credit_line / gemini_line: pi direct-provider summaries.
  def credit_elapsed($a): ((elapsed_pct($a.resets_at; $a.resets_at - $a.starts_at) * 10 | round) / 10);
  def credit_line($a):
    "pi: anthropic credit $\(if $a.remaining_usd > 0 then $a.remaining_usd else 0 end | usd) of $\($a.balance_usd | usd) left (\($a.used_pct)% used, spend from \(if $a.spend_source == "cost_report" then "cost report" else "sessions" end), "
    + (if $a.resets_at > $now
       then "\(credit_elapsed($a))% of grant period elapsed, expires \($a.resets_at | todateiso8601), in \(($a.resets_at - $now) | reltime))"
       else "expired \($a.resets_at | todateiso8601))" end);
  def gemini_line($g):
    "pi: gemini month $\(if $g.remaining_usd > 0 then $g.remaining_usd else 0 end | usd) of $\($g.target_usd | usd) left (\($g.used_pct)% used, "
    + (if $g.resets_at > $now
       then "\(credit_elapsed($g))% of month elapsed, resets \($g.resets_at | todateiso8601), in \(($g.resets_at - $now) | reltime))"
       else "expired \($g.resets_at | todateiso8601))" end);
  # canon_budget — report an old engines.cursor cache as grok. grok wins when
  # both keys exist. The on-disk cache is not rewritten.
  def canon_budget:
    if (.engines | type) != "object" then .
    elif (.engines | has("grok") | not) and (.engines | has("cursor")) then
      .engines.grok = .engines.cursor | del(.engines.cursor)
    elif .engines | has("cursor") then
      del(.engines.cursor)
    else .
    end;
  # >=95% is a hold candidate; each engine gets exactly one gating window
  # (precedence: no usable deadline, then no nominal length, then latest
  # resets_at) and every sibling >=95% window on that engine defers to it.
  # A window whose resets_at has already passed does not gate at all (the
  # cache can predate the reset), matching the dispatch >=95% stop; a
  # null resets_at still gates (rule 1) because no deadline is usable.
  # Ties within a rule break on sorted key for a deterministic pick.
  def gating($windows):
    ($windows | to_entries
      | map(select(.value.used_pct >= 95
                   and (.value.resets_at == null or .value.resets_at > $now)))
      | sort_by(.key)) as $cands |
    if ($cands | length) == 0 then null
    else
      ($cands | map(select(.value.resets_at == null))) as $unreset |
      ($cands | map(select(wsecs(.key; .value) == null))) as $unsized |
      if ($unreset | length) > 0 then {key: $unreset[0].key, rule: 1}
      elif ($unsized | length) > 0 then {key: $unsized[0].key, rule: 2}
      else ($cands | sort_by([-.value.resets_at, .key]))[0] as $g | {key: $g.key, rule: 3}
      end
    end;
  # pool_label — the stored agy pool key as the lever and summary print it.
  def pool_label:
    if . == "claude_gpt" then "claude/gpt" else . end;
  # agy_lines — non-idle pool windows, then idle ones, comma-separated.
  # An idle window (a 1970 reset) is a label only, never a countdown.
  def agy_lines:
    [ to_entries[]
      | .key as $pk
      | (.value.windows // {}) | to_entries[]
      | .key as $k | .value as $w
      | ($pk | pool_label) as $label
      | (if $w.idle == true then {idle: true, text: "\($label) \($k) idle"}
         else {idle: false, text:
           "\($label) \($k) \($w.used_pct)% used"
           + (if $w.resets_at != null then
                " (resets \($w.resets_at | todateiso8601)"
                + (if $w.resets_at > $now then ", in \(($w.resets_at - $now) | reltime)" else "" end)
                + ")"
              else "" end)}
         end)
    ] as $parts
    | ([$parts[] | select(.idle | not) | .text] + [$parts[] | select(.idle) | .text] | join(", "));
  # window_row — fam/L/rem/ahead for one window, plus advice (the lever
  # verdict) only at or above the 85% floor. A lower window still carries
  # ahead (json wants it unconditionally) but never advice. k stays the
  # window key (7d/5h/…) so wsecs and fam stay correct. pool is null when
  # the engine has no pools.
  def window_row($e; $k; $w; $gate; $pool):
    (if $k == "5h" then "5h" elif ($k == "7d" or $k == "7d_opus" or $k == "7d_sonnet") then "7d"
     elif $k == "month" then "month" else "other" end) as $fam |
    (wsecs($k; $w)) as $L |
    (if $w.resets_at != null and $w.resets_at > $now then ($w.resets_at - $now) else null end) as $rem |
    (if ($fam == "7d" or $fam == "month") and $rem != null and $L != null then (($w.used_pct - elapsed_pct($w.resets_at; $L)) | round) else null end) as $ahead |
    (if $w.used_pct < 85 then null
     elif $w.used_pct < 95 then
       (if $fam == "5h" then "short window: prefer waiting past the reset to shedding burn class"
        elif $fam == "7d" then "real budget: prefer a cheaper burn class or rotate engines"
        elif $fam == "month" and $e == "pi" then "monthly spend target: keep standard/trivial work off pi and shed pi fan-out"
        elif $fam == "month" then "monthly plan quota: prefer a cheaper burn class or rotate engines"
        else "approaching quota (>=85%), prefer a cheaper burn class or rotate engines -> skill dispatcher:budget-holds"
        end)
     elif $gate == null then "not binding: window has already reset"
     elif $k != $gate.key then "not binding: \($e) is gated until \($gate.key) resets"
     elif $gate.rule == 1 then "not holdable: no reset time, hand the task back"
     elif $gate.rule == 2 then "not holdable: window has no nominal length, hand the task back"
     elif elapsed_pct($w.resets_at; $L) >= 85 then "binding window; holdable: inside the window'"'"'s last 15%, wait past the reset"
     else "binding window; not holdable: \($rem | reltime) is outside the window'"'"'s last 15%, hand the task back"
     end) as $advice |
    {e: $e, k: $k, pool: $pool, w: $w, fam: $fam, L: $L, rem: $rem, ahead: $ahead, advice: $advice};
  # window_rows — every non-null engine crossed with every one of its
  # windows. An engine with pools (agy) emits one row per non-idle pool
  # window, gated within that pool; idle windows are not rows. That branch
  # is taken before a top-level windows walk: agy has no top-level windows,
  # and to_entries on null would kill report under set -e.
  def window_rows:
    .engines | to_entries[] | select(.value | bare | not) | .key as $e | .value as $v |
    if $v.source == "agy_usage" or ($v.pools | type) == "object" then
      ($v.pools // {}) | to_entries[] | .key as $pk | (.value.windows // {}) as $windows |
      (gating($windows | with_entries(select(.value.idle != true)))) as $gate |
      $windows | to_entries[] | select(.value.idle != true) |
      window_row($e; .key; .value; $gate; ($pk | pool_label))
    else
      $v.windows as $windows |
      (gating($windows)) as $gate |
      $windows | to_entries[] |
      window_row($e; .key; .value; $gate; null)
    end;
  # projection_line — the pi/openrouter over-target lever line, or null; the
  # one string text and json both print, so they cannot disagree.
  def projection_line($e; $v):
    if $v.source == "openrouter_key" and $v.projected_month_end_usd != null and $v.target_usd != null
       and $v.projected_month_end_usd > $v.target_usd then
      "\($e) projected $\($v.projected_month_end_usd | usd) at month end, over the $\($v.target_usd | usd) monthly target — size \($e) fan-out down"
    else null end;
'

# probe_claude — print the claude engine object via the OAuth usage endpoint,
# falling back to a fresh statusline dump; return 1 when neither works.
probe_claude() {
  local resp out
  if [[ -f $CREDENTIALS ]]; then
    local token
    token=$(jq -r '.claudeAiOauth.accessToken // empty' "$CREDENTIALS")
    # The endpoint rate-limits hard (429 or empty 200 after ~1 call/min) —
    # either failure falls through to the statusline cache below.
    # Headers go through -K (stdin) rather than -H "$token" so the bearer
    # token never appears in this process's argv/`ps`.
    if [[ -n $token ]] && resp=$(curl -sf --max-time 15 -K - \
      "https://api.anthropic.com/api/oauth/usage" <<<"header = \"Authorization: Bearer $token\"
header = \"anthropic-beta: oauth-2025-04-20\"") && [[ -n $resp ]]; then
      # resets_at arrives as 2026-08-03T18:59:59.991098+00:00 — fromdateiso8601
      # only accepts Zulu whole seconds, so normalize first; unparseable -> null.
      if ! out=$(jq '
        def toepoch: if . == null then null
          else (try (sub("\\.[0-9]+"; "") | sub("\\+00:00$"; "Z") | fromdateiso8601) catch null) end;
        {
          source: "oauth_usage",
          # The oauth usage payload carries no plan/subscription key (verified
          # live), so the tier is unknowable: null.
          plan_type: null,
          # `//` treats false as empty, so it cannot default a boolean: test
          # presence explicitly. Missing spend_limit_reached -> assume reached
          # (conservative: no credits cover).
          credits_cover: ((.extra_usage // {}) as $e
            | ($e.is_enabled == true)
              and ((if $e | has("spend_limit_reached") then $e.spend_limit_reached else true end) == false)),
          windows: (
            {}
            + (if .five_hour.utilization != null then {"5h": {used_pct: .five_hour.utilization, resets_at: (.five_hour.resets_at | toepoch)}} else {} end)
            + (if .seven_day.utilization != null then {"7d": {used_pct: .seven_day.utilization, resets_at: (.seven_day.resets_at | toepoch)}} else {} end)
            + (if .seven_day_opus.utilization != null then {"7d_opus": {used_pct: .seven_day_opus.utilization, resets_at: (.seven_day_opus.resets_at | toepoch)}} else {} end)
            + (if .seven_day_sonnet.utilization != null then {"7d_sonnet": {used_pct: .seven_day_sonnet.utilization, resets_at: (.seven_day_sonnet.resets_at | toepoch)}} else {} end)
          )
        }' <<<"$resp"); then
        return 1
      fi
      printf '%s\n' "$out"
      return 0
    fi
  fi
  # Fallback: statusline dump, fresh only — an old dump describes a quota that
  # has since drained or reset, which is worse than "unknown".
  if [[ -f $STATUSLINE_CACHE ]] &&
    (($(date +%s) - $(stat -c %Y "$STATUSLINE_CACHE") < STALE_AFTER_S)); then
    jq -e '.rate_limits | {
      source: "statusline_cache",
      plan_type: null,
      credits_cover: null,
      windows: (
        {}
        + (if .five_hour.used_percentage != null then {"5h": {used_pct: .five_hour.used_percentage, resets_at: .five_hour.resets_at}} else {} end)
        + (if .seven_day.used_percentage != null then {"7d": {used_pct: .seven_day.used_percentage, resets_at: .seven_day.resets_at}} else {} end)
      )
    }' "$STATUSLINE_CACHE" 2>/dev/null && return 0
  fi
  probe_claude_pane_scrape
}

# probe_claude_pane_scrape — third fallback: scrape the ⚡ NN% (5h) and 7d
# NN% markers the statusline already renders, from live worker pane
# captures. Scoped to windows `dispatch` tagged with @crew_name (excluding
# the dispatcher's own window, tagged literally "dispatcher" — same idiom
# as `crew occupants` in crew/internal/reap) rather than every tmux pane on
# the server: the dispatcher's own pane is itself a claude session with its
# own statusline, so an unscoped scrape could never degrade to "unknown" on a
# drained roster, and an unanchored one could pick up a stray "⚡ NN%"
# sitting in a worker's visible scrollback (e.g. example statusline text in a
# doc or task file a worker has open).
# Anchored to the bottom block of each capture: the statusline is the line
# directly above the LAST mode/input-box line (see _pane_statusline). Rows
# below the mode line (subagent list, blank lines) don't move the anchor, and
# a statusline-looking line further up the scrollback is never read (verified
# live, 2026-09-24):
#   🤖 Sonnet 5 🧠 med | 📊 120k/1M | ⚡ 13% (2h4m → 23:20) 7d 95% (3d14h)
#   -- INSERT -- ⏵⏵ auto mode on (shift+tab to cycle) · PR #308 · ← for agents
#
#   ● main
#   ◯ shell-reviewer  Review dispatch.sh diff        13s · ↓ 25.3k tokens
# No pane_current_command filter: this host's nix-wrapped claude binary
# reports as `.claude-wrapped`, not `claude`, so a literal-command filter
# would silently scrape nothing here — the regex itself is the filter.
# resets_at is derived from the countdown parenthetical the statusline
# renders next to each percentage, when it parses (see _pane_countdown
# below); credits_cover is unknowable from a screen scrape, so it stays
# null.

# _pane_countdown <match> <nominal_secs> — print "<pct>\t<remaining>" for
# one ⚡/7d match captured by probe_claude_pane_scrape below. <remaining> is
# -1 when the match carries no usable countdown.
#
# The percentage is the LAST digit run of the text before the first '%'.
# Scanning the whole match either way is wrong in both directions: the first
# run picks up the "7d" marker's own digit ("7d 61%" -> "761"), the last run
# picks up the " -> HH:MM" tail ("(10m -> 05:20)" -> "20").
#
# A derived clock is best-effort: capture-pane returns the pane's last
# render, so "now + remaining" inherits however stale that is. It errs
# toward refusing, since an overstated remaining understates elapsed_pct.
# The day-form (NNdNNh, no arrow) countdown is observed live on the 7d
# segment; the 7d segment itself only renders when that window is notable.
_pane_countdown() {
  local m="$1" nominal="$2" pct paren inner re d h mnt remaining=-1
  # Bash treats a leading-zero numeral ("08") as octal, so a captured digit
  # run must be forced to base 10 (10#...) before any arithmetic touches it
  # — otherwise a zero-padded reading is either a fatal "value too great for
  # base" error or a silently wrong value ("010" -> 8, not 10). Bounded to
  # {1,3} digits, second line of defence behind the marker regexes below:
  # a huge run must not silently wrap through 10# into a plausible pct.
  pct=$(printf '%s' "${m%%\%*}" | grep -oE '[0-9]{1,3}' | tail -1)
  pct=$((10#${pct:-0}))
  ((pct > 100)) && pct=100
  paren=$(printf '%s' "$m" | grep -oE '\([^)]*\)$')
  if [[ -n $paren ]]; then
    inner="${paren#(}"
    inner="${inner%)}"
    # Digit runs are bounded per component (not [0-9]+) so an absurd
    # parenthetical (e.g. a 15-digit day count) can't overflow 64-bit
    # arithmetic and wrap into a small positive number that passes the
    # nominal-length guard below — it fails to match instead and stays null.
    re='^([0-9]{1,3}d)?([0-9]{1,3}h)?([0-9]{1,2}m)?( → [0-9]{2}:[0-9]{2})?$'
    if [[ $inner =~ $re ]] && [[ -n ${BASH_REMATCH[1]}${BASH_REMATCH[2]}${BASH_REMATCH[3]} ]]; then
      d="${BASH_REMATCH[1]%d}"
      h="${BASH_REMATCH[2]%h}"
      mnt="${BASH_REMATCH[3]%m}"
      remaining=$((10#${d:-0} * 86400 + 10#${h:-0} * 3600 + 10#${mnt:-0} * 60))
      ((remaining <= nominal)) || remaining=-1
    fi
  fi
  printf '%s\t%s\n' "$pct" "$remaining"
}

# _pane_statusline <capture> — print the statusline of a pane capture: the
# non-empty line directly above the last mode/input-box line, or the last
# non-empty line when no mode line renders. Prints nothing for an empty pane.
_pane_statusline() {
  local -a lines
  local i last=-1 mode='^[[:space:]]*(⏵|⏸|-- [A-Z ]+ --|\? for shortcuts)'
  mapfile -t lines < <(printf '%s\n' "$1" | grep -v '^[[:space:]]*$')
  ((${#lines[@]} > 0)) || return 0
  for i in "${!lines[@]}"; do
    [[ ${lines[i]} =~ $mode ]] && last=$i
  done
  if ((last < 0)); then
    printf '%s\n' "${lines[-1]}"
  elif ((last > 0)); then
    printf '%s\n' "${lines[last - 1]}"
  fi
}

probe_claude_pane_scrape() {
  local wins panes wid nm pw pid text tail m v rem max5=-1 max7=-1 rem5=-1 rem7=-1
  command -v tmux >/dev/null 2>&1 || return 1
  wins=$(tmux list-windows -a -F '#{window_id}	#{@crew_name}' 2>/dev/null) || return 1
  panes=$(tmux list-panes -a -F '#{window_id}	#{pane_id}' 2>/dev/null) || return 1
  [[ -n $wins && -n $panes ]] || return 1
  while IFS=$'\t' read -r wid nm; do
    [[ -n $wid && -n $nm && $nm != dispatcher ]] || continue
    while IFS=$'\t' read -r pw pid; do
      [[ $pw == "$wid" ]] || continue
      text=$(tmux capture-pane -p -t "$pid" 2>/dev/null) || continue
      tail=$(_pane_statusline "$text")
      # {1,3}: a huge digit run must fail the match, not reach 10# — see
      # _pane_countdown.
      m=$(printf '%s\n' "$tail" | grep -oE '⚡[[:space:]]*[0-9]{1,3}%([[:space:]]*\([^)]*\))?' | tail -1)
      if [[ -n $m ]]; then
        IFS=$'\t' read -r v rem <<<"$(_pane_countdown "$m" 18000)"
        # A helper that crashed or produced no output must not be read as a
        # valid 0% — treat the pane as if the marker hadn't matched.
        if [[ $v =~ ^[0-9]+$ ]]; then
          if ((v > max5)) || { ((v == max5)) && ((rem > rem5)); }; then
            max5=$v
            rem5=$rem
          fi
        fi
      fi
      m=$(printf '%s\n' "$tail" | grep -oE '7d[[:space:]]*[0-9]{1,3}%([[:space:]]*\([^)]*\))?' | tail -1)
      if [[ -n $m ]]; then
        IFS=$'\t' read -r v rem <<<"$(_pane_countdown "$m" 604800)"
        if [[ $v =~ ^[0-9]+$ ]]; then
          if ((v > max7)) || { ((v == max7)) && ((rem > rem7)); }; then
            max7=$v
            rem7=$rem
          fi
        fi
      fi
    done <<PANES
$panes
PANES
  done <<WINS
$wins
WINS
  ((max5 >= 0)) || return 1
  local now resets5 resets7
  now=$(date +%s)
  if ((rem5 >= 0)); then resets5=$((now + rem5)); else resets5=null; fi
  if ((rem7 >= 0)); then resets7=$((now + rem7)); else resets7=null; fi
  jq -n --argjson p5 "$max5" --argjson p7 "$max7" --argjson r5 "$resets5" --argjson r7 "$resets7" '
    {
      source: "pane_scrape",
      plan_type: null,
      credits_cover: null,
      windows: (
        {"5h": {used_pct: $p5, resets_at: $r5}}
        + (if $p7 >= 0 then {"7d": {used_pct: $p7, resets_at: $r7}} else {} end)
      )
    }'
}

# probe_codex — print the codex engine object via app-server JSON-RPC; return
# 1 when codex is absent or the experimental call changes shape.
probe_codex() {
  command -v codex >/dev/null 2>&1 || return 1
  local resp
  resp=$({
    printf '%s\n' '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"clientInfo":{"name":"refresh-budget","version":"1"}}}'
    sleep 1
    printf '%s\n' '{"jsonrpc":"2.0","id":2,"method":"account/rateLimits/read","params":{}}'
    sleep 3
  } | timeout 20 codex app-server --stdio 2>/dev/null) || true
  [[ -n $resp ]] || return 1
  # Window names come from the duration, not the primary/secondary label — the
  # backend has shipped 5h and 7d windows in the same slots over time. A
  # missing duration names "unknown" instead of defaulting to 0 (-> "5h"), so
  # it can't silently overwrite a real 5h window below and hide an exhausted
  # one behind it — "unknown" still feeds the exhaustion gate, just under its
  # own key.
  jq -es '
    def wname($s):
      if $s == null then "unknown"
      elif $s <= 18600 then "5h" elif $s <= 90000 then "1d" elif $s <= 691200 then "7d" else "other" end;
    (map(select(.id == 2)) | .[0].result) as $res
    | ($res.rateLimits) as $r
    | {
        source: "app-server",
        credits_cover: ($r.credits.hasCredits // false),
        plan_type: ($r.planType // null),
        windows: (
          {}
          + (if $r.primary.usedPercent != null then {(wname($r.primary.windowDurationMins | if . != null then . * 60 else null end)): {used_pct: $r.primary.usedPercent, resets_at: $r.primary.resetsAt}} else {} end)
          + (if $r.secondary != null and $r.secondary.usedPercent != null then {(wname($r.secondary.windowDurationMins | if . != null then . * 60 else null end)): {used_pct: $r.secondary.usedPercent, resets_at: $r.secondary.resetsAt}} else {} end)
        ),
        # Absolute-limit signals alongside the relative percent windows, so
        # dispatch can gate on exhaustion no percent window expresses.
        # ordinaryUsageAllowed is top-level on the response; the rest sit under
        # rateLimits. jq indexes a missing/null sub-object to null, so each
        # field degrades to null rather than failing the probe. The boolean
        # fields are written WITHOUT `// null`: `//` substitutes on `false`
        # too, which would collapse an explicit `ordinaryUsageAllowed: false`
        # (the exhaustion signal) into null and disarm the gate.
        limit_reached: {
          ordinary_usage_allowed: $res.ordinaryUsageAllowed,
          rate_limit_reached_type: $r.rateLimitReachedType,
          spend_control_reached: $r.spendControlReached,
          credits_unlimited: $r.credits.unlimited,
          credits_balance: $r.credits.balance,
          individual_remaining_percent: $r.individualLimit.remainingPercent,
          individual_resets_at: $r.individualLimit.resetsAt
        }
      }
  ' <<<"$resp" 2>/dev/null
}

# cursor_usage — print the policy-free Cursor usage object (plan %, plan
# dollars, raw pool %s, billing cycle, every on-demand pool); return 2 no
# token, 3 no account, 4 fetch failed, 5 unrecognised response. Amounts from
# usage-summary are cents. The token reaches curl only through a config on
# stdin and jq only on stdin, and every call that sees auth state discards
# stderr (jq errors can echo string values). Bounded by curl --max-time and
# security's timeout, so callers need no outer timeout.
cursor_usage() {
  local conf token account resp
  if [[ $(uname -s) == Darwin ]]; then
    conf="$HOME/.cursor/cli-config.json"
    token=$(timeout 10 security find-generic-password -s cursor-access-token -a cursor-user -w 2>/dev/null) || token=""
  else
    local dir="${XDG_CONFIG_HOME:-$HOME/.config}/cursor"
    conf="$dir/cli-config.json"
    token=$(jq -r '[.accessToken, .access_token, .token | strings | select(. != "")][0] // empty' "$dir/auth.json" 2>/dev/null) || token=""
  fi
  [[ $token =~ ^[A-Za-z0-9._-]+$ ]] || return 2

  account=$(jq -r '[.authInfo.authId, .authInfo.userId | strings | select(. != "")][0] // empty' "$conf" 2>/dev/null) || account=""
  if [[ -z $account ]]; then
    account=$(jq -Rr '
      split(".")[1] // empty
      | gsub("-"; "+") | gsub("_"; "/")
      | . + ("=" * ((4 - length % 4) % 4))
      | @base64d | fromjson | .sub | strings' <<<"$token" 2>/dev/null) || account=""
  fi
  account="${account##*|}"
  [[ $account =~ ^[A-Za-z0-9._-]+$ ]] || return 3

  resp=$(curl -sf --max-time 15 -K - https://cursor.com/api/usage-summary 2>/dev/null <<<"header = \"Accept: application/json\"
header = \"Cookie: WorkosCursorSessionToken=$account::$token\"") || return 4

  # The team shape reports individualUsage.overall used/limit, the individual
  # shape per-pool percentages (max of the two). The billing-cycle bounds are
  # both kept or both dropped. A team plan without an individual limit has
  # dollars but no percentage (used_pct null). A numeric on-demand limit <= 0
  # passes through.
  jq -ce '
    def toepoch:
      if type == "number" then (if . > 1e12 then . / 1000 else . end) | floor
      elif type == "string" then (try (sub("\\.[0-9]+"; "") | sub("\\+00:00$"; "Z") | fromdateiso8601) catch null)
      else null end;
    def bounded: (.limit | type) == "number" and .limit > 0 and (.used | type) == "number";
    def cents: if type == "number" then . / 100 else null end;
    def od($scope): objects | {
      scope: $scope,
      enabled: (.enabled == true),
      used_usd: (.used | cents),
      limit_usd: (.limit | cents)
    };
    if type != "object" then error("not an object") else . end
    | (.isUnlimited == true) as $unlimited
    | ([.individualUsage.overall | objects][0]) as $o
    | ([.individualUsage.overall | objects | select(bounded) | .used / .limit * 100][0]) as $overall
    | ([.individualUsage.plan | objects | .autoPercentUsed | numbers][0]) as $auto
    | ([.individualUsage.plan | objects | .apiPercentUsed | numbers][0]) as $api
    | (if $overall != null then $overall else ([$auto, $api | numbers] | max) end) as $pct
    | if $pct == null and ($unlimited | not) and (($o.used | type) != "number") then error("no usable percentage") else . end
    | (.billingCycleStart | toepoch) as $s
    | (.billingCycleEnd | toepoch) as $e
    | (if $s != null and $e != null and $e > $s then [$s, $e] else [null, null] end) as [$starts, $resets]
    | {
      plan_type: (if (.membershipType | type) == "string" then .membershipType else null end),
      unlimited: $unlimited,
      cycle: {starts_at: $starts, resets_at: $resets},
      plan: {
        used_pct: $pct,
        used_usd: ($o.used | cents),
        limit_usd: (if ($o.limit | type) == "number" and $o.limit > 0 then $o.limit / 100 else null end)
      },
      pools: {auto_pct: $auto, api_pct: $api},
      on_demand: [(.individualUsage.onDemand | od("individual")), (.teamUsage.onDemand | od("team"))]
    }' <<<"$resp" 2>/dev/null || return 5
}

# probe_agy — print the agy engine object from `agy usage --json`; return 2
# when agy is not on PATH, 1 when the command or the envelope parse fails.
# A bad envelope is a null entry (main keeps the initial null), not a partial
# object.
probe_agy() {
  command -v agy >/dev/null 2>&1 || return 2
  local resp
  resp=$(timeout 15 agy usage --json 2>/dev/null) || return 1
  # shellcheck disable=SC2016 # jq program text, not shell
  jq -e '
    def toepoch:
      if type == "number" then (if . > 1e12 then . / 1000 else . end) | floor
      elif type == "string" then (try (sub("\\.[0-9]+"; "") | sub("\\+00:00$"; "Z") | fromdateiso8601) catch null)
      else null end;
    def idle_reset:
      (.reset_time | toepoch) as $ep
      | ($ep == 0) or ((.reset_time | type) == "string" and (.reset_time | startswith("1970-01-01")));
    def winkey:
      (ascii_downcase | gsub("[^a-z0-9]"; "")) as $w
      | if $w == "weekly" or $w == "7d" then "7d"
      elif $w == "5h" or $w == "fivehour" or $w == "5hour" then "5h"
      else error("unknown window") end;
    def poolkey:
      ascii_downcase as $n
      | if ($n | startswith("gemini")) then "gemini"
      elif ($n | test("^(claude|gpt)")) then "claude_gpt"
      else error("unknown group") end;
    if type != "object"
       or .status != "SUCCESS"
       or (.command.data.groups | type) != "array"
    then error("bad envelope") else . end
    | .command.data.groups as $groups
    | (reduce $groups[] as $g ({};
        ($g.name | poolkey) as $pk
        | if ($g.buckets | type) != "array" then error("bad buckets") else . end
        | if has($pk) then error("duplicate pool") else . end
        | .[$pk] = (
            reduce $g.buckets[] as $b ({windows: {}};
              if ($b.remaining_fraction | type) != "number" then error("bad fraction") else . end
              | ($b | idle_reset) as $idle
              | ($b.reset_time | toepoch) as $ep
              | if (.windows | has($b.window | winkey)) then error("duplicate window") else . end
              | .windows[($b.window | winkey)] = {
                  used_pct: (((1 - $b.remaining_fraction) * 1000 | round) / 10),
                  resets_at: (if $idle or $ep == null then null else $ep end),
                  idle: $idle
                }
            )
            | . as $built
            | ([$g.buckets[] | select((idle_reset | not) and (.remaining_fraction <= 0))] | first) as $hit
            | $built
            | .limit_reached = (
                if $hit == null then null
                else {
                  reason: "\($hit.window | winkey) remaining 0%",
                  resets_at: (
                    ($hit.reset_time | toepoch) as $ep
                    | if $ep == null or $ep == 0 then null else $ep end
                  )
                }
                end
              )
            | {windows, limit_reached}
          )
      )) as $pools
    | {source: "agy_usage", plan_type: null, pools: $pools}
  ' <<<"$resp" 2>/dev/null || return 1
}

# probe_cursor — print the cursor engine object. Grok Build (cursor-agent
# --version's first line starts with grok, or `grok` is on PATH) reads
# `grok usage --json` and returns 6 on failure, without calling cursor_usage.
# Otherwise derive the object from cursor_usage: return 2/3/4 as cursor_usage
# does (no token / no account / failed fetch), 5 for its unrecognised-response
# code or any other failure. Its output is re-validated here, so every field
# is type-checked.
probe_cursor() {
  local ver="" resp out rc=0
  if command -v cursor-agent >/dev/null 2>&1; then
    ver=$(timeout 10 cursor-agent --version 2>/dev/null || true)
    ver=${ver%%$'\n'*}
  fi
  if [[ $ver == grok* ]] || command -v grok >/dev/null 2>&1; then
    # Grok Build's cursor-agent is the grok CLI; use it when grok is not on PATH.
    local usage_cmd=grok
    if ! command -v grok >/dev/null 2>&1; then usage_cmd="cursor-agent"; fi
    resp=$(timeout 15 "$usage_cmd" usage --json 2>/dev/null) || return 6
    # shellcheck disable=SC2016 # jq program text, not shell
    jq -e '
      def toepoch:
        if type == "number" then (if . > 1e12 then . / 1000 else . end) | floor
        elif type == "string" then (try (sub("\\.[0-9]+"; "") | sub("\\+00:00$"; "Z") | fromdateiso8601) catch null)
        else null end;
      if type != "object" or .partialFailure != null then error("partial") else . end
      | if .period != "weekly" then error("not weekly") else . end
      | if (.usedPercent | type) != "number" then error("no pct") else . end
      | (.usedPercent) as $pct
      | (.resetsAt | toepoch) as $resets
      | {
          source: "grok_usage",
          plan_type: (if (.plan | type) == "string" then .plan else null end),
          credits_cover: false,
          unlimited: false,
          windows: {"7d": {used_pct: (($pct * 10 | round) / 10), resets_at: $resets}},
          limit_reached: (if $pct >= 100 then {reason: "plan usage at 100%", resets_at: $resets} else null end)
        }
        + (if (.payAsYouGo.mode | type) == "string" and (.payAsYouGo.usedCents | type) == "number"
           then {pay_as_you_go: {mode: .payAsYouGo.mode, used_cents: .payAsYouGo.usedCents}}
           else {} end)
    ' <<<"$resp" 2>/dev/null || return 6
    return 0
  fi

  out=$(cursor_usage </dev/null) || rc=$?
  case $rc in
  0) ;;
  2 | 3 | 4) return "$rc" ;;
  *) return 5 ;;
  esac

  # max(auto, api) errs toward refusing when the plan carries no percentage.
  # The cycle bounds are both kept or both dropped, so no half-sized window is
  # ever written. limit_reached compares the raw percentages (used_pct is
  # rounded for display only). A null on-demand limit is uncapped; a numeric
  # limit <= 0 is off.
  jq -ces '
    def bounded: (.limit_usd | type) == "number" and .limit_usd > 0;
    def spent: (.used_usd | numbers) // 0;
    if length != 1 or (.[0] | type) != "object" then error("not one object") else .[0] end
    | (.unlimited == true) as $unlimited
    | ([.plan | objects | .used_pct | numbers][0]) as $plan_pct
    | [.pools | objects | .auto_pct, .api_pct | numbers] as $pools
    | (if $plan_pct != null then $plan_pct else ($pools | max) end) as $pct
    | if $pct == null and ($unlimited | not) then error("no usable percentage") else . end
    | ([.cycle | objects | [.starts_at, .resets_at]][0] // [null, null]) as [$s, $e]
    | (if ($s | type) == "number" and ($e | type) == "number" and $e > $s then [$s, $e] else [null, null] end) as [$starts, $resets]
    | [.on_demand | arrays | .[] | objects | select(.enabled == true)] as $od
    | ([$plan_pct, $pools[] | numbers] | max) as $raw
    | ([.plan | objects | select((.used_usd | type) == "number" and (.limit_usd | type) == "number") | {used_usd, limit_usd}][0]) as $spend
    | {
        source: "usage_summary",
        plan_type: (if (.plan_type | type) == "string" then .plan_type else null end),
        credits_cover: ($od | any(.limit_usd == null or (bounded and spent < .limit_usd))),
        unlimited: $unlimited,
        windows: (if $unlimited then {} else {month: {used_pct: (($pct * 10 | round) / 10), starts_at: $starts, resets_at: $resets}} end),
        limit_reached: (
          if $unlimited then null
          elif $raw != null and $raw >= 100 then {reason: "plan usage at \($raw | round)%", resets_at: $resets}
          elif ($od | any(bounded and spent >= .limit_usd)) then {reason: "on-demand limit reached", resets_at: $resets}
          else null end)
      } + (if $spend != null then {spend: $spend} else {} end)
  ' <<<"$out" 2>/dev/null || return 5
}

# _or_target — print the validated DISPATCH_OPENROUTER_MONTHLY_USD, or the
# jq literal "null" when unset, empty, or not a positive decimal (warning on
# the latter — a malformed target is treated as no target, never as a block).
_or_target() {
  local raw="${DISPATCH_OPENROUTER_MONTHLY_USD:-}"
  if [[ -z $raw ]]; then
    printf 'null'
  elif [[ $raw =~ ^[0-9]+(\.[0-9]+)?$ ]] && [[ $(jq -n --arg r "$raw" '$r | tonumber > 0') == true ]]; then
    printf '%s' "$raw"
  else
    warn "DISPATCH_OPENROUTER_MONTHLY_USD='$raw' is not a positive number; ignoring the target"
    printf 'null'
  fi
}

# probe_pi — print the pi engine object (OpenRouter per-key month-to-date
# spend vs an optional target); return 2 with no key configured, 3 when
# DISPATCH_OPENROUTER_KEY_FILE is set but unreadable or empty, 1 when the
# call fails or the response has no numeric data.usage_monthly.
probe_pi() {
  local or_key=""
  _or_key
  if [[ -z $or_key ]]; then
    [[ -n ${DISPATCH_OPENROUTER_KEY_FILE:-} ]] && return 3
    return 2
  fi

  local resp
  resp=$(curl -sf --max-time 15 -K - https://openrouter.ai/api/v1/key <<<"header = \"Authorization: Bearer $or_key\"") || return 1

  local target now out
  target=$(_or_target)
  now=$(date +%s)
  # Month bounds come from `now|gmtime` rather than adding a fixed 30d, since
  # months vary in length; December is rolled to next January explicitly
  # rather than relying on mktime's month-overflow normalization.
  out=$(jq -e --argjson now "$now" --argjson target "$target" '
    (.data.limit_reset) as $reset
    | (if $target != null then $target
       elif (.data.limit | type) == "number" and .data.limit > 0 and $reset == "monthly" then .data.limit
       else null end) as $tgt
    | (.data.usage_monthly) as $spend
    | (if ($spend | type) != "number" then error("bad shape: usage_monthly missing or non-numeric") else . end)
    | ($now | gmtime) as $g
    | ($g[0]) as $y | ($g[1]) as $m
    | ([$y, $m, 1, 0, 0, 0, 0, 0] | mktime) as $start
    | ((if $m == 11 then [$y + 1, 0, 1, 0, 0, 0, 0, 0] else [$y, $m + 1, 1, 0, 0, 0, 0, 0] end) | mktime) as $next
    | ($now - $start) as $elapsed_s
    | ($next - $start) as $L
    | (((100 * $elapsed_s / $L) * 10 | round) / 10) as $elapsed_pct
    | (if $elapsed_s < 86400 then null else (($spend / ($elapsed_s / $L) * 100 | round) / 100) end) as $projected
    | (if $tgt != null then ((($spend / $tgt * 100) * 10 | round) / 10) else null end) as $used_pct
    | {
        source: "openrouter_key",
        spend_usd: $spend,
        target_usd: $tgt,
        target_source: (if $target != null then "config" elif $tgt != null then "key_limit" else null end),
        elapsed_pct: $elapsed_pct,
        projected_month_end_usd: $projected,
        key_limit_usd: .data.limit,
        key_limit_remaining_usd: .data.limit_remaining,
        limit_reset: $reset,
        limit_reached: (
          if (.data.limit | type) == "number" and (.data.limit_remaining | type) == "number" and .data.limit_remaining <= 0
          then {reason: "OpenRouter key credit limit reached ($\(.data.limit) limit, $\(.data.limit_remaining) remaining)"}
          else null end),
        starts_at: $start,
        resets_at: $next,
        windows: (if $tgt != null then {month: {used_pct: $used_pct, starts_at: $start, resets_at: $next}} else {} end)
      }
  ' <<<"$resp" 2>/dev/null) || return 1
  printf '%s\n' "$out"
}

# report — render $OUT as budget-lever warnings plus a one-line summary per
# engine. Shared by `main` (right after a fresh probe+write) and `--report`
# (reading a pre-existing cache with no probing at all).
report() {
  local now
  now=$(date +%s)
  jq -r --argjson now "$now" "$JQ_DEFS"'
    canon_budget | (
      (
        window_rows | select(.w.used_pct >= 85) |
        (if .rem == null then ""
         else " (resets in \(.rem | reltime)" + (if .w.reset_source == "month" then ", capped at monthly reset" else "" end) + (if .ahead != null then ", \(.ahead) points ahead of pace" else "" end) + ")"
         end) as $paren |
        "\(.e)\(if .pool == null then "" else " \(.pool)" end) \(.k) at \(.w.used_pct)%\($paren) — \(.advice)"
      ),
      (
        .engines | to_entries[] | select(.value != null and .value.source == "openrouter_key") |
        .key as $e | .value as $v |
        projection_line($e; $v) | select(. != null)
      )
    )
  ' "$OUT" |
    while IFS= read -r line; do
      warn "budget lever: $line"
    done || true

  local caps
  caps=$(jq -c '.caps | objects // {}' "${XDG_DATA_HOME:-$HOME/.local/share}/crew/budget-caps.json" 2>/dev/null) || caps='{}'
  [ -n "$caps" ] || caps='{}'
  jq -r --argjson now "$now" --argjson caps "$caps" "$JQ_DEFS"'
    # Stored caps only: --report calls no dispatch-config, so a settings
    # budgetCeilingPct default shows in `crew budget cap list`, not here.
    # grok also reads a leftover cursor cap; a stored grok cap wins.
    def capnote($e):
      [$caps | to_entries[]
       | select(
           ((.key == $e or (.key | startswith($e + ":")))
            or ($e == "grok" and ($caps | has("grok") | not)
                and (.key == "cursor" or (.key | startswith("cursor:")))))
           and .value.pct != null)
       | " [dispatch cap \((.key | split(":")[1:] | map(. + " ") | add // "")  + "\(.value.pct)%" + (if .value.pace != null then ", pace \(.value.pace) pts" else "" end))]"]
      | add // "";
    canon_budget | (
    (.engines | to_entries[] | .key as $e | (
    if .value | bare then "\($e): unknown"
    elif .value.source == "openrouter_key" then
      .value as $v |
      (if $v.projected_month_end_usd != null then "projected $\($v.projected_month_end_usd | usd) at month end" else "too early to project" end) as $proj |
      (if $v.resets_at != null then
         " (resets \($v.resets_at | todateiso8601)" +
         (if $v.resets_at > $now then ", in \(($v.resets_at - $now) | reltime)" else "" end) +
         ")"
       else "" end) as $reset |
      (if $v.target_usd != null then
         "\($e): openrouter $\($v.spend_usd | usd) of $\($v.target_usd | usd) monthly target\(if $v.target_source == "key_limit" then " (key limit)" else "" end) (\($v.windows.month.used_pct)% used, \($v.elapsed_pct)% of month elapsed, \($proj))"
       else
         "\($e): openrouter $\($v.spend_usd | usd) month-to-date (no monthly target; \($proj))"
       end) + $reset + (if $v.limit_reset != null then " [key limit resets: \($v.limit_reset)]" else "" end) + (if $v.limit_reached != null then " — LIMIT REACHED: \($v.limit_reached.reason)" else "" end)
    elif .value.source == "agy_usage" then
      "\($e): " + ((.value.pools // {}) | agy_lines)
    else (.value.spend // null) as $sp | "\($e): " + (if .value.plan_type then "[\(.value.plan_type)] " else "" end) +
      (if .value.unlimited == true then "unlimited" else ([.value.windows | to_entries[] |
        "\(.key) \(.value.used_pct)% used" +
        (if .key == "month" and $sp != null then " ($\($sp.used_usd | round)/$\($sp.limit_usd | round))" else "" end) +
        (if .value.resets_at then
           " (resets \(.value.resets_at | todateiso8601)" +
           (if .value.resets_at > $now then ", in \((.value.resets_at - $now) | reltime)" else "" end) +
           (if .value.reset_source == "month" then ", capped at monthly reset" else "" end) +
           ")"
         else "" end)
      ] | join(", ")) end) + (if .value.credits_cover then " [credits cover]" else "" end) +
      (if (.value.limit_reached.reason | type) == "string" then " [limit reached: \(.value.limit_reached.reason)]" else "" end)
    end) + capnote($e)),
    (.engines.pi.anthropic | objects | credit_line(.)),
    (.engines.pi.gemini | objects | gemini_line(.))
    )
  ' "$OUT"
}

# report_json — the --report --json rendering: one document over $OUT with
# the same per-window figures (resets_in_s/ahead_pts/verdict) the text lever
# uses, plus pi's openrouter fields and its shared projection string, so text
# and json can never disagree.
report_json() {
  local now
  now=$(date +%s)
  jq --argjson now "$now" "$JQ_DEFS"'
    def limit_reason($v): ($v.limit_reached | objects | .reason | strings) // "";
    def window_state($limited; $used; $ahead):
      if $limited or $used >= 95 then "danger"
      elif $used >= 85 or ($ahead != null and $ahead > 0) then "ahead"
      else "ok" end;
    def window_elapsed($used; $ahead):
      if $ahead == null then null
      else (($used - $ahead) | if . < 0 then 0 elif . > 100 then 100 else . end) end;
    def window_advice($verdict):
      if $verdict == null then null
      else ($verdict
        | gsub("real budget: "; "") | gsub("binding window; "; "")
        | gsub("prefer a cheaper burn class or rotate engines"; "use cheaper models or another engine")
        | gsub("burn class"; "model tier") | gsub("^\\s+|\\s+$"; "")) end;
    canon_budget
    | [ window_rows ] as $rows |
    {
      fetched_epoch,
      engines: (.engines | to_entries | map(
        .key as $e |
        .value = (
          if .value | bare then null
          else
            .value as $v |
            {
              source: $v.source,
              plan_type: $v.plan_type,
              credits_cover: $v.credits_cover,
              unlimited: ($v.unlimited == true),
              spend_usd: ($v.spend_usd // null),
              target_usd: ($v.target_usd // null),
              key_limit_usd: ($v.key_limit_usd // null),
              key_limit_remaining_usd: ($v.key_limit_remaining_usd // null),
              elapsed_pct: ($v.elapsed_pct // null),
              projected_month_end_usd: ($v.projected_month_end_usd // null),
              windows: [$rows[] | select(.e == $e) | (limit_reason($v) != "") as $limited | {
                key: .k, pool: .pool, used_pct: .w.used_pct, resets_at: .w.resets_at,
                resets_in_s: .rem, ahead_pts: .ahead, verdict: .advice,
                reset_source: (.w.reset_source // null),
                state: window_state($limited; .w.used_pct; .ahead),
                elapsed_pct: window_elapsed(.w.used_pct; .ahead),
                advice: window_advice(.advice)
              }],
              over_target: (if $v.target_source == "config" and $v.projected_month_end_usd != null
                            and $v.target_usd != null
                            then $v.projected_month_end_usd > $v.target_usd else null end),
              target_source: ($v.target_source // null),
              limit_reset: ($v.limit_reset // null),
              limit_reached: ($v.limit_reached // null),
              projection: projection_line($e; $v)
            } + (if $e == "pi" and ($v.workers | type) == "object" then {workers: $v.workers} else {} end)
          end
        )
      ) | from_entries)
    }
    + ((.engines.pi.anthropic | objects | {anthropic_credit: {
        balance_usd, spent_usd, remaining_usd, used_pct,
        elapsed_pct: credit_elapsed(.), starts_at, resets_at,
        resets_in_s: (if .resets_at > $now then .resets_at - $now else null end),
        expired: (.resets_at <= $now), summary: credit_line(.)}}) // {})
    + ((.engines.pi.gemini | objects | {gemini_budget: {
        target_usd, spent_usd, remaining_usd, used_pct,
        elapsed_pct: credit_elapsed(.), starts_at, resets_at,
        resets_in_s: (if .resets_at > $now then .resets_at - $now else null end),
        summary: gemini_line(.)}}) // {})
  ' "$OUT"
}

# _pi_agent_dirs — print the worker and ambient pi agent dirs (one per line).
_pi_agent_dirs() {
  local worker="$HOME/.pi/dispatcher-worker" ambient="${PI_CODING_AGENT_DIR:-}"
  # shellcheck disable=SC2088 # a literal ~/ prefix, expanded by hand
  [[ $ambient != "~/"* ]] || ambient="$HOME/${ambient#\~/}"
  ambient="${ambient%/}"
  [[ $ambient == /* && $ambient != "$worker" ]] || ambient="$HOME/.pi/agent"
  printf '%s\n%s\n' "$worker" "$ambient"
}

# pi_upstream_workers <prev-workers-json> — print the merged engines.pi.workers
# map: for each live pi lead pane on an openrouter/ model, the upstream
# provider of its newest OpenRouter generation (see the header).
pi_upstream_workers() {
  local prev="$1" or_key=""
  _or_key
  local -A branches=() rosters=() failed=()
  local -a rows=()
  local id branch role model cmd pid sup path
  while IFS=$'\x1f' read -r id branch role model cmd pid sup path; do
    [[ -n $id && -n $branch ]] || continue
    [[ -z $role || $role == lead ]] || continue
    [[ $model == openrouter/* ]] || continue
    [[ -z ${branches[$branch]+x} ]] || continue
    ((${#rows[@]} < 8)) || break
    _pane_runs_engine "$cmd" "$pid" "$sup" || continue
    branches[$branch]=1
    rows+=("$id"$'\x1f'"$branch"$'\x1f'"$model"$'\x1f'"$path")
  done < <(tmux list-panes -a -F '#{@crew_id}'$'\x1f''#{@crew_branch}'$'\x1f''#{@crew_role}'$'\x1f''#{@crew_model}'$'\x1f''#{pane_current_command}'$'\x1f''#{pane_pid}'$'\x1f''#{@crew_sup}'$'\x1f''#{pane_current_path}' 2>/dev/null || true)

  local new='{}' row sid dir file f rid resp entry now
  ((${#rows[@]})) && command -v crew >/dev/null 2>&1 || rows=()
  dir=$(_pi_agent_dirs | head -n1)
  now=$(date +%s)
  for row in ${rows[@]+"${rows[@]}"}; do
    IFS=$'\x1f' read -r id branch model path <<<"$row"
    [[ -z ${failed[$id]+x} ]] || continue
    if [[ -z ${rosters[$id]+x} ]]; then
      if ! rosters[$id]=$(cd "$path" && crew roster --live "$id" 2>/dev/null); then
        failed[$id]=1
        warn "pi upstream: crew roster $id failed; skipping its workers"
        continue
      fi
    fi
    sid=$(jq -r --arg b "$branch" '[.[]? | objects | select(.branch == $b) | .engine_session | strings][0] // ""' <<<"${rosters[$id]}" 2>/dev/null) || sid=""
    [[ $sid =~ ^[A-Za-z0-9-]{1,64}$ ]] || continue
    file=""
    for f in "$dir"/sessions/*/*_"$sid".jsonl; do
      [[ -f $f ]] || continue
      [[ -n $file && ! $f -nt $file ]] || file=$f
    done
    [[ -n $file ]] || continue
    rid=$(grep -oE '"responseId"[[:space:]]*:[[:space:]]*"[^"]*"' "$file" 2>/dev/null | tail -n1 | sed -E 's/.*:[[:space:]]*"([^"]*)"$/\1/') || rid=""
    [[ -n $rid ]] || continue
    if [[ ! $rid =~ ^gen-[A-Za-z0-9-]{1,80}$ ]]; then
      warn "pi upstream: malformed responseId for $branch; skipping"
      continue
    fi
    [[ $(jq -r --arg b "$branch" '.[$b].response_id // ""' <<<"$prev") != "$rid" ]] || continue
    if ! resp=$(curl -sf --max-time 15 -K - "https://openrouter.ai/api/v1/generation?id=$rid" <<<"header = \"Authorization: Bearer $or_key\"") ||
      ! entry=$(jq -ce --arg pm "$model" --arg rid "$rid" --arg crew "$id" --argjson now "$now" '
        def clean($n): gsub("[[:cntrl:]]"; "") | .[0:$n];
        .data | objects
        | select((.provider_name | type) == "string" and .provider_name != "" and (.model | type) == "string" and .model != "")
        | {provider: (.provider_name | clean(64)), model: (.model | clean(128)), pane_model: $pm, response_id: $rid, crew: $crew, at: $now}
      ' <<<"$resp" 2>/dev/null); then
      warn "pi upstream lookup failed for $branch"
      continue
    fi
    new=$(jq -c --arg b "$branch" --argjson e "$entry" '.[$b] = $e' <<<"$new")
  done
  jq -c --argjson n "$new" '. + $n | to_entries | sort_by(-.value.at) | .[:64] | from_entries' <<<"$prev"
}

# _pi_provider_spend <provider> <since_epoch> — sum pi session cost.total for
# messages whose provider equals <provider> at or after <since_epoch>. Fails
# closed on any find/read error so an undercount never overstates remaining
# budget.
_pi_provider_spend() {
  local provider="$1" since="$2" d real spent
  local -a dirs=()
  while IFS= read -r d; do
    real=$(realpath -e -- "$d/sessions" 2>/dev/null) || continue
    [[ -d $real ]] || continue
    [[ ${#dirs[@]} -eq 0 || ${dirs[0]} != "$real" ]] || continue
    dirs+=("$real")
  done < <(_pi_agent_dirs)
  # shellcheck disable=SC2016 # jq program text, not shell
  if ! spent=$(
    (
      rc=0
      for d in "${dirs[@]}"; do
        find "$d" -type f -name '*.jsonl' -newermt "@$((since - 1))" -print0 || rc=1
      done
      exit "$rc"
    ) | xargs -0 -r "$BASH" -c 'grep -h -E -e "$0" -- "$@"; [ "$?" -le 1 ]' "\"provider\"[[:space:]]*:[[:space:]]*\"$provider\"" |
      jq -nR --arg prov "$provider" --argjson since "$since" "$iso_epoch_def"'
      reduce (inputs | fromjson? | objects
        | select(.type == "message" and (.message | type) == "object" and .message.provider == $prov)
        | select((.timestamp | iso_epoch) as $t | $t != null and $t >= $since)
        | (try .message.usage.cost.total catch null) | numbers) as $c (0; . + $c)'
  ) || [[ ! $spent =~ ^-?[0-9] ]]; then
    return 1
  fi
  printf '%s\n' "$spent"
}

# _has_gemini_key — true when GEMINI_API_KEY is non-empty or pi's auth store
# holds a non-empty google key/access entry. Never prints the key.
_has_gemini_key() {
  [[ -z ${GEMINI_API_KEY:-} ]] || return 0
  local d auth
  while IFS= read -r d; do
    auth="$d/auth.json"
    [[ -r $auth ]] || continue
    if jq -e '
      .google | objects |
      ((.type == "api_key" and (.key | type == "string" and length > 0))
       or (.type == "oauth" and (.access | type == "string" and length > 0)))
    ' "$auth" >/dev/null 2>&1; then
      return 0
    fi
  done < <(_pi_agent_dirs)
  return 1
}

# anthropic_cost_report <as_of_epoch> — print the organization's spend in USD
# since the UTC day containing as_of, from the Admin API cost report (amounts
# are decimal strings in cents). Return 1, with one warning naming the cause
# (never the key), on an unreadable/empty key file, an HTTP/transport/timeout
# failure, or an unparseable body: no partial sums.
anthropic_cost_report() {
  local as_of="$1" key="" start page="" url body rc pages=0 total=0 parsed sum more next
  if [[ -r $DISPATCH_ANTHROPIC_ADMIN_KEY_FILE ]]; then
    IFS= read -r key <"$DISPATCH_ANTHROPIC_ADMIN_KEY_FILE" || true
    key="${key//$'\r'/}"
    key="${key#"${key%%[![:space:]]*}"}"
    key="${key%"${key##*[![:space:]]}"}"
  fi
  if [[ -z $key ]]; then
    warn "anthropic cost report skipped — DISPATCH_ANTHROPIC_ADMIN_KEY_FILE ($DISPATCH_ANTHROPIC_ADMIN_KEY_FILE) is unreadable or empty; using pi session records"
    return 1
  fi
  start=$(date -u -d "@$((as_of - as_of % 86400))" +%Y-%m-%dT%H:%M:%SZ)
  while :; do
    if ((++pages > 24)); then
      warn "anthropic cost report skipped — more than 24 pages; using pi session records"
      return 1
    fi
    url="https://api.anthropic.com/v1/organizations/cost_report?starting_at=$start&bucket_width=1d&limit=31"
    [[ -z $page ]] || url+="&page=$page"
    body=$(curl -sf --max-time 15 -K - "$url" <<<"header = \"x-api-key: $key\"
header = \"anthropic-version: 2023-06-01\"") && rc=0 || rc=$?
    if [[ $rc -ne 0 ]]; then
      case $rc in
      22) rc="HTTP error" ;;
      28) rc="timeout" ;;
      *) rc="transport error" ;;
      esac
      warn "anthropic cost report skipped — API call failed ($rc); using pi session records"
      return 1
    fi
    # shellcheck disable=SC2016 # jq program text, not shell
    if ! parsed=$(jq -er '
      if (.data | type) != "array" then error("data") else . end
      | ([.data[] | (.results | if type == "array" then .[] else error("results") end)
          | if .currency == "USD" and (.amount | type) == "string" then (.amount | tonumber) else error("amount") end] | add // 0) as $s
      | (.has_more // false) as $m
      | if ($m | type) != "boolean" then error("has_more") else . end
      | [$s, $m, (.next_page // "" | if type == "string" then @uri else error("next_page") end)] | @tsv' <<<"$body" 2>/dev/null); then
      warn "anthropic cost report skipped — unparseable response; using pi session records"
      return 1
    fi
    IFS=$'\t' read -r sum more next <<<"$parsed"
    total=$(jq -n --argjson t "$total" --argjson s "$sum" '$t + $s')
    [[ $more == true ]] || break
    if [[ -z $next ]]; then
      warn "anthropic cost report skipped — unparseable response (has_more without next_page); using pi session records"
      return 1
    fi
    page=$next
  done
  jq -n --argjson t "$total" '$t / 100'
}

# anthropic_session_spend <as_of_epoch> — print pi's recorded anthropic spend
# since as_of; return 1, with a warning, when the scan fails.
anthropic_session_spend() {
  local spent
  if ! spent=$(_pi_provider_spend anthropic "$1"); then
    warn "anthropic credit unknown — scanning pi session records failed"
    return 1
  fi
  printf '%s\n' "$spent"
}

# settings' anthropicCredits grant (see the header); return 1, with a warning,
# when its dates do not parse or the session scan fails, so no estimate is
# written and dispatch's admission check refuses (fail closed).
anthropic_credit() {
  local grant="$1" epochs as_of expires spent source=sessions
  # shellcheck disable=SC2016 # jq program text, not shell
  epochs=$(jq -r "$iso_epoch_def"' [(.as_of | iso_epoch), (.expires | iso_epoch)]
    | if all(. != null) and .[0] < .[1] then @tsv else empty end' <<<"$grant" 2>/dev/null) || epochs=""
  if [[ -z $epochs ]]; then
    warn "anthropic credit unknown — anthropicCredits.as_of/expires do not parse"
    return 1
  fi
  IFS=$'\t' read -r as_of expires <<<"$epochs"
  if [[ -n ${DISPATCH_ANTHROPIC_ADMIN_KEY_FILE:-} ]] && spent=$(anthropic_cost_report "$as_of"); then
    source=cost_report
  else
    spent=$(anthropic_session_spend "$as_of") || return 1
  fi
  # shellcheck disable=SC2016 # jq program text, not shell
  jq -n --argjson g "$grant" --argjson spent "$spent" --argjson s "$as_of" --argjson e "$expires" --argjson now "$(date +%s)" --arg src "$source" '
    def r6: (. * 1000000 | round) / 1000000;
    {
      balance_usd: $g.balance_usd,
      spent_usd: ($spent | r6),
      spend_source: $src,
      remaining_usd: ($g.balance_usd - $spent | r6),
      used_pct: ((100 * $spent / $g.balance_usd * 10 | round) / 10),
      starts_at: $s,
      resets_at: $e,
      expired: ($now >= $e)
    }'
}

# gemini_budget <monthly_usd> — print the engines.pi.gemini object for pi's
# direct google/* models, estimated from pi's session logs over the current UTC
# calendar month. Fails closed when the target is non-positive, no Gemini API
# key is present, or the session scan fails.
gemini_budget() {
  local raw="$1" target now bounds start next spent
  target=$(jq -en --arg v "$raw" '$v | tonumber | select(isfinite and . > 0)' 2>/dev/null) || {
    warn "gemini budget unknown — gemini.monthlyUsd ($raw) must be a positive number"
    return 1
  }
  if ! _has_gemini_key; then
    warn "gemini budget skipped — set GEMINI_API_KEY or configure google in pi auth.json"
    return 1
  fi
  now=$(date +%s)
  bounds=$(jq -nr --argjson now "$now" '
    ($now | gmtime) as $g | ($g[0]) as $y | ($g[1]) as $m
    | [([$y, $m, 1, 0, 0, 0, 0, 0] | mktime),
       ((if $m == 11 then [$y + 1, 0, 1, 0, 0, 0, 0, 0] else [$y, $m + 1, 1, 0, 0, 0, 0, 0] end) | mktime)]
    | @tsv')
  IFS=$'\t' read -r start next <<<"$bounds"
  if ! spent=$(_pi_provider_spend google "$start"); then
    warn "gemini budget unknown — scanning pi session records failed"
    return 1
  fi
  # shellcheck disable=SC2016 # jq program text, not shell
  jq -n --argjson tgt "$target" --argjson spent "$spent" --argjson s "$start" --argjson e "$next" '
    def r6: (. * 1000000 | round) / 1000000;
    {
      target_usd: $tgt,
      spent_usd: ($spent | r6),
      remaining_usd: ($tgt - $spent | r6),
      used_pct: ((100 * $spent / $tgt * 10 | round) / 10),
      starts_at: $s,
      resets_at: $e
    }'
}

main() {
  # DISPATCH_OPENROUTER_MONTHLY_USD / DISPATCH_OPENROUTER_KEY_FILE may come
  # from the settings resolver (dispatch-config) when unset in the
  # environment — see dispatch-config.sh for the layer order. Probe-path
  # only: --report never needs a target/key, so it never calls out for one.
  local settings
  settings="$("${DISPATCH_CONFIG_BIN:-@dispatchConfig@}")"
  [[ -n ${DISPATCH_OPENROUTER_MONTHLY_USD:-} ]] || DISPATCH_OPENROUTER_MONTHLY_USD="$(jq -r '.openrouter.monthlyUsd // "" | tostring' <<<"$settings")"
  [[ -n ${DISPATCH_OPENROUTER_KEY_FILE:-} ]] || DISPATCH_OPENROUTER_KEY_FILE="$(jq -r '.openrouter.keyFile // ""' <<<"$settings")"
  [[ -n ${DISPATCH_GEMINI_MONTHLY_USD:-} ]] || DISPATCH_GEMINI_MONTHLY_USD="$(jq -r '.gemini.monthlyUsd // "" | tostring' <<<"$settings")"
  [[ -n ${DISPATCH_ANTHROPIC_ADMIN_KEY_FILE:-} ]] || DISPATCH_ANTHROPIC_ADMIN_KEY_FILE="$(jq -r '.anthropic.adminKeyFile // ""' <<<"$settings")"

  # shellcheck source=/dev/null
  . "${LOCAL_MODELS_LIB:-@localModelsLib@}"

  local claude='null' codex='null' cursor='null' pi='null' agy='null' probe
  if probe=$(probe_claude); then
    claude=$probe
  else
    warn "claude quota unknown (oauth + statusline + pane-scrape all unavailable)"
  fi
  if probe=$(probe_codex); then
    codex=$probe
  else
    warn "codex quota unknown (no codex CLI or app-server call failed)"
  fi
  local cursor_probe rc
  cursor_probe=$(probe_cursor) && rc=0 || rc=$?
  case $rc in
  0) cursor=$cursor_probe ;;
  2) warn "grok quota unknown — no Cursor access token (no Cursor CLI login on this host)" ;;
  3) warn "grok quota unknown — no Cursor account id" ;;
  4) warn "grok quota unknown — usage-summary call failed (HTTP error, expired login, or timeout)" ;;
  6) warn "grok quota unknown — grok usage failed" ;;
  *) warn "grok quota unknown — usage-summary response not recognised" ;;
  esac
  local agy_probe
  agy_probe=$(probe_agy) && rc=0 || rc=$?
  case $rc in
  0) agy=$agy_probe ;;
  2) warn "agy quota unknown — no agy CLI" ;;
  *) warn "agy quota unknown — usage output not recognised" ;;
  esac
  local pi_probe
  pi_probe=$(probe_pi) && rc=0 || rc=$?
  if [[ $rc -eq 0 ]]; then
    pi=$pi_probe
    local prev_workers workers
    prev_workers=$(jq -c '[.engines.pi.workers | objects | to_entries[] | select((.value | type) == "object" and (.value.at | type) == "number")] | from_entries' "$OUT" 2>/dev/null) || prev_workers='{}'
    workers=$(pi_upstream_workers "$prev_workers")
    [[ $workers == '{}' ]] || pi=$(jq -c --argjson w "$workers" '. + {workers: $w}' <<<"$pi")
  elif [[ $rc -eq 2 ]]; then
    warn "pi spend unknown — set OPENROUTER_API_KEY or programs.dispatcher.openrouter.keyFile (DISPATCH_OPENROUTER_KEY_FILE), or log pi in to OpenRouter"
  elif [[ $rc -eq 3 ]]; then
    warn "pi spend unknown — DISPATCH_OPENROUTER_KEY_FILE ($DISPATCH_OPENROUTER_KEY_FILE) is unreadable or empty"
  else
    warn "pi spend unknown — OpenRouter /api/v1/key call failed"
  fi
  local credits credit
  credits=$(jq -c '.anthropicCredits | objects' <<<"$settings")
  if [[ -n $credits ]] && credit=$(anthropic_credit "$credits"); then
    pi=$(jq -c --argjson a "$credit" '(. // {}) + {anthropic: $a}' <<<"$pi")
  fi
  local gem
  if [[ -n ${DISPATCH_GEMINI_MONTHLY_USD:-} ]] && gem=$(gemini_budget "$DISPATCH_GEMINI_MONTHLY_USD"); then
    pi=$(jq -c --argjson g "$gem" '(. // {}) + {gemini: $g}' <<<"$pi")
  fi

  mkdir -p "$OUT_DIR"
  local tmp="$OUT.tmp.$$"
  jq -n \
    --arg fetched_at "$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
    --argjson fetched_epoch "$(date +%s)" \
    --argjson claude "$claude" \
    --argjson codex "$codex" \
    --argjson grok "$cursor" \
    --argjson pi "$pi" \
    --argjson agy "$agy" \
    '# A billing-month rollover also clears the weekly windows, so a weekly
     # resets_at later than the engine'"'"'s own monthly reset is capped at it.
     # starts_at is left alone: the pace length stays 604800.
     def cap_weekly($now):
       (.windows.month.resets_at // (.limit_reached | objects | .individual_resets_at) // null) as $m
       | if ($m | type) != "number" or $m <= $now then .
         else .windows |= with_entries(
           if (.key == "7d" or .key == "7d_opus" or .key == "7d_sonnet")
              and (.value.resets_at | type) == "number" and .value.resets_at > $m
           then .value.resets_at = $m | .value.reset_source = "month" else . end)
         end;
     def capped($now): if . == null or (.windows | type) != "object" then . else cap_weekly($now) end;
     {
       # Bump on a breaking change to this document: docs/engine-budget-schema.md.
       schema_version: 1,
       fetched_at: $fetched_at,
       fetched_epoch: $fetched_epoch,
       engines: ({claude: $claude, codex: $codex, grok: $grok, pi: $pi, agy: $agy} | map_values(capped($fetched_epoch)))
     }' >"$tmp"
  mv "$tmp" "$OUT"

  printf '%s\n' "$OUT"

  report

  local id max joined label
  local -a holders group
  local -A seen=()
  while IFS= read -r id; do
    [[ -z ${seen[$id]+x} ]] || continue
    mapfile -t group < <(_local_group_ids "$settings" "$id")
    for label in "${group[@]}"; do seen[$label]=1; done
    max=$(_local_group_max "$settings" "$id")
    mapfile -t holders < <(_local_holders "${group[@]}")
    label=$(jq -r --arg id "$id" '.localModels[$id].slotGroup // empty' <<<"$settings")
    if [[ -n $label ]]; then
      printf -v joined '%s, ' "${group[@]}"
      label="group $label: ${joined%, }"
    else
      label=$id
    fi
    printf 'local: %s %s/%s in use' "$label" "${#holders[@]}" "$max"
    if ((${#holders[@]})); then
      printf -v joined '%s, ' "${holders[@]}"
      printf ' (%s)' "${joined%, }"
    fi
    printf '\n'
  done < <(jq -r '.localModels // {} | keys[]' <<<"$settings")
}

if [[ $report_mode == true ]]; then
  [[ -f $OUT ]] || {
    warn "no cached budget at $OUT — run refresh-budget"
    exit 1
  }
  if [[ $json_mode == true ]]; then
    report_json
  else
    report
  fi
  exit 0
fi

main "$@"
