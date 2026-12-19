#!/usr/bin/env bash
# The quota predicates over refresh-budget's engine-budget.json: a window at
# >=95% that has not reset, and an engine's authoritative limit_reached. One
# definition sourced by dispatch's launch gates and crew's stall-watch, so the
# gate that refuses a launch and the watcher that flags a running worker cannot
# drift. Tri-state, because the cache is advisory: callers must be able to tell
# "clear" from "can't tell" (a stale or blind cache never reads as clear).
#
# Baked into those as @budgetGateLib@ by flake.nix; raw-source runs (bats)
# point $BUDGET_GATE_LIB at this file — the override is for raw-source test
# runs only, set from the dispatcher's own env, never the worker's. Sourced,
# never executed — the shebang keeps the CI shellcheck glob happy.

# _budget_query <cache> <engine> <now> <jq-filter> [<model>] — print the lines
# <jq-filter> yields over the engine's cache entry (bound as $en, beside $e,
# $now, and $model). Returns 0 when it printed any, 1 when none, 2 when the cache can't
# tell: missing or unparsable, fetched_epoch not a number, over 2h old or more than 300 s in the future, or
# the engine's entry null (its probe failed or never ran). An entry holding only
# pi's `anthropic`/`gemini` estimates count as null too: neither is an
# OpenRouter quota window, so they must not turn an unknown OpenRouter reading
# into a clear one. A jq error in the filter is unknown too (agy uses that when
# the selected pool is absent).
_budget_query() {
  local out e="$2"
  [[ $e != cursor ]] || e=grok
  out=$(jq -r --arg e "$e" --argjson now "$3" --arg model "${5:-}" '
    def engine_entry:
      if $e == "grok" then (.engines.grok // .engines.cursor)
      else .engines[$e] end;
    if (.fetched_epoch | type) != "number" or .fetched_epoch < $now - 7200 or .fetched_epoch > $now + 300
       or engine_entry == null
       or (engine_entry | type == "object" and (has("anthropic") or has("gemini")) and del(.anthropic, .gemini) == {}) then "unknown"
    else "known", (engine_entry as $en | '"$4"')
    end' "$1" 2>/dev/null) || return 2
  case "$out" in
  unknown) return 2 ;;
  known) return 1 ;;
  esac
  printf '%s\n' "${out#known$'\n'}"
}

# _budget_windows <cache> <engine> <now> [<model>] — one `key<TAB>used_pct<TAB>
# resets_epoch<TAB>resets_iso` line per window at >=95% whose resets_at is null
# or still ahead (the cache can predate a reset); both reset fields are empty
# for a null resets_at. agy has no top-level windows: <model> selects a pool
# (`^gemini-` → gemini, `^(claude-|gpt-)` → claude_gpt) and a missing pool key
# is unknown. Any other model, including none, streams every present pool's
# windows (both pools use the key 7d, so they are not merged). No pools at all
# is unknown. Other engines ignore <model>. Returns per _budget_query.
# shellcheck disable=SC2016 # jq program text, not shell
_budget_windows() {
  _budget_query "$1" "$2" "$3" '
    if $e == "agy" then
      ($en.pools // {}) as $pools
      | (if ($model | test("^gemini-")) then "gemini"
         elif ($model | test("^(claude-|gpt-)")) then "claude_gpt"
         else "" end) as $pool
      | if $pool != "" then
          if $pools | has($pool) then ($pools[$pool].windows // {})
          else error("missing agy pool") end
        elif ($pools | length) == 0 then error("no agy pools")
        else ($pools | to_entries[] | (.value.windows // {}))
        end
    else ($en.windows // {})
    end
    | to_entries[]
    | select(.value.used_pct >= 95
             and (.value.resets_at == null or .value.resets_at > $now))
    | [.key, .value.used_pct,
       (if .value.resets_at then .value.resets_at else "" end),
       (if .value.resets_at then .value.resets_at | todateiso8601 else "" end)]
    | @tsv' "${4:-}"
}

# _budget_limit <cache> <engine> <now> [<model>] — one `reason<TAB>resets_epoch<TAB>
# resets_iso` line when the engine's limit_reached holds even with every window
# under 95%. Codex: a rate-limit-reached reason, a zeroed individual spend
# limit, spend control reached, or ordinary usage denied. Grok: any limit
# object unless its resets_at has passed (the only limit carrying a reset).
# agy uses that grok rule on the model's pool (`^gemini-` → gemini,
# `^(claude-|gpt-)` → claude_gpt); a missing pool is unknown, and any other
# model emits the first active limit_reached across the pools that exist (no
# pools is unknown). Pi: the OpenRouter key's own credit limit. Other engines
# have no such limit and ignore <model>. Returns per _budget_query.
# shellcheck disable=SC2016 # jq program text, not shell
_budget_limit() {
  _budget_query "$1" "$2" "$3" '
    if $e == "agy" then
      ($en.pools // {}) as $pools
      | (if ($model | test("^gemini-")) then "gemini"
         elif ($model | test("^(claude-|gpt-)")) then "claude_gpt"
         else "" end) as $pool
      | (if $pool != "" then
           if $pools | has($pool) then $pools[$pool].limit_reached
           else error("missing agy pool") end
         elif ($pools | length) == 0 then error("no agy pools")
         else first(
           $pools | to_entries[] | .value.limit_reached
           | select(. != null and (.resets_at == null or .resets_at > $now)))
         end) as $l
      | if $l == null or ($l.resets_at != null and $l.resets_at <= $now) then empty
        else [$l.reason // "limit reached",
              (if $l.resets_at then $l.resets_at else "" end),
              (if $l.resets_at then $l.resets_at | todateiso8601 else "" end)]
        end
    else
      $en.limit_reached as $l
      | if $e == "pi" then ($l.reason // empty) | [., "", ""]
        elif $e == "grok" then
          if $l == null or ($l.resets_at != null and $l.resets_at <= $now) then empty
          else [$l.reason // "limit reached",
                (if $l.resets_at then $l.resets_at else "" end),
                (if $l.resets_at then $l.resets_at | todateiso8601 else "" end)]
          end
        elif $e == "codex" then ($l // {}) as $l
          | if $l.rate_limit_reached_type != null then [$l.rate_limit_reached_type, "", ""]
            elif $l.individual_remaining_percent == 0 then ["spend control: 0% remaining", "", ""]
            elif $l.spend_control_reached == true then ["spend control reached", "", ""]
            elif $l.ordinary_usage_allowed == false then ["ordinary use not allowed", "", ""]
            else empty end
        else empty end
    end
    | @tsv' "${4:-}"
}

# _budget_ceiling <cache> <engine> <now> <model> <caps-file> <static-json> — one
# `window<TAB>used_pct<TAB>ceiling<TAB>pace<TAB>source<TAB>pool` line when the
# owner's dispatch ceiling holds the engine: its gating window (7d, else month;
# agy the model's pool 7d, every capped pool for any other model) is at or
# above the ceiling percent, or, with a pace margin set, more than that many
# points ahead of elapsed. <caps-file> is crew's budget-caps.json (`crew budget
# cap`), read afresh at every call; <static-json> is the settings'
# budgetCeilingPct object, which a stored cap for the same key overrides (a
# stored null is an explicit off). agy keys are `agy:<pool>`, falling back to a
# bare `agy` key. `pace` and `pool` are `-` when unset (a tab read would drop an empty field). Returns per
# _budget_query; an unreadable caps file reads as none (the cache is advisory
# and so is this).
# shellcheck disable=SC2016 # jq program text, not shell
_budget_ceiling() {
  local caps static="${6:-}"
  caps=$(jq -c '.caps | objects // {}' "$5" 2>/dev/null) || caps='{}'
  [ -n "$caps" ] || caps='{}'
  [ -n "$static" ] || static='{}'
  _budget_query "$1" "$2" "$3" '
    def caps: '"$caps"';
    def static: '"$static"';
    def own($k):
      (if $k == "grok" then ((caps | has("grok")) or (caps | has("cursor")))
       else (caps | has($k)) end) as $stored
      | if $stored then
          ((if $k == "grok" then (caps.grok // caps.cursor) else caps[$k] end)
           | select(.pct != null) | {pct, pace, src: "crew budget cap"})
        else
          (((if $k == "grok" then (static.grok // static.cursor) else static[$k] end) | numbers) as $p
           | {pct: $p, pace: null, src: "settings budgetCeilingPct"})
        end;
    def eff($pool): if $pool == "" then own($e)
      elif (caps | has("agy:" + $pool)) or (static | has("agy:" + $pool)) then own("agy:" + $pool)
      else own("agy") end;
    def gate($c; $ws; $pool):
      ($ws["7d"] // $ws.month) as $w | (if $ws["7d"] != null then "7d" else "month" end) as $k
      | select($c != null and $w != null and ($w.resets_at == null or $w.resets_at > $now))
      | (if $w.resets_at == null then null else
           ((if $w.starts_at != null then ($w.resets_at - $w.starts_at) else 604800 end) as $len
            | (100 * ($len - ($w.resets_at - $now)) / $len) | if . < 0 then 0 elif . > 100 then 100 else . end)
         end) as $el
      | select($w.used_pct >= $c.pct
               or ($c.pace != null and $el != null and ($w.used_pct - $el) > $c.pace))
      | [$k, ($w.used_pct | round), $c.pct, ($c.pace // "-"), $c.src, (if $pool == "" then "-" else $pool end)] | @tsv;
    if $e == "agy" then
      ($en.pools // {}) as $pools
      | (if ($model | test("^gemini-")) then "gemini"
         elif ($model | test("^(claude-|gpt-)")) then "claude_gpt"
         else "" end) as $sel
      | if $sel != "" then (if $pools | has($sel) then gate(eff($sel); $pools[$sel].windows // {}; $sel) else empty end)
        else ($pools | to_entries[] | gate(eff(.key); .value.windows // {}; .key)) end
    else gate(eff(""); $en.windows // {}; "")
    end' "$4"
}
