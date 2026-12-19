#!/usr/bin/env bash
# The localModels lane's helpers: entry lookup, the live-slot holder scan, the
# endpoint probe, and the pi models.json renderer. One definition sourced by
# crew, dispatch, dispatch-resume and refresh-budget, so they cannot drift.
#
# Baked into those as @localModelsLib@ by flake.nix; raw-source runs (bats)
# point $LOCAL_MODELS_LIB at this file — the override is for raw-source test
# runs only, set from the dispatcher's own env, never the worker's. Sourced,
# never executed — the shebang keeps the CI shellcheck glob happy.

# _local_entry <settings-json> <id> — print the localModels entry for the pi
# dispatch id, compacted, with maxConcurrent/tiers defaults filled; nothing
# when the id has no entry.
_local_entry() {
  jq -c --arg id "$2" \
    '.localModels[$id] // empty | {maxConcurrent: 1, tiers: ["trivial", "standard"]} + . | .maxConcurrent |= floor' <<<"$1"
}

# The engine-signature table dispatch.sh sources this lib for. dispatch-notify.sh
# is a standalone build and carries the other copy; tests/adapters.bats pins the
# pair.
_is_engine_cmd() {
  local c="${1#.}"
  c="${c%-wrapped}"
  case "$c" in
  agy | claude | codex | cursor-agent | node | pi) return 0 ;;
  esac
  return 1
}

# _pane_runs_engine <cmd> <pane_pid> <@crew_sup> — the pane runs an engine, or
# crew running the live headless supervisor its stamp names. A pane with no
# stamp never calls crew.
_pane_runs_engine() {
  _is_engine_cmd "$1" && return 0
  [ -n "${3:-}" ] || return 1
  crew engine-cmd "$1" "$2" "$3" >/dev/null 2>&1
}

# _chrome_released <events.jsonl> — the branches whose last row among worker
# status rows, dispatch rows and resume rows (file order) is a worker status of
# done, failed or migrated, one per line. A supervisor or watchdog row (body
# source `sup` or `watchdog`) after a terminal status does not reopen it: a
# headless sup that outlives its worker keeps posting working rows, and those
# are not the lead resuming. A re-dispatch writes its dispatch row before the
# new lead posts any status. Unreadable file: no output.
_chrome_released() {
  [ -r "$1" ] || return 0
  jq -nrR 'reduce (inputs | fromjson? | objects) as $r ({};
      if $r.kind == "status" and (($r.from // "") | startswith("worker:")) then
        ($r.from | ltrimstr("worker:") | sub("#[^#]*$"; "")) as $b
        | (($r.body? // {}) | (.state? // "")) as $st
        | (($r.body? // {}) | (.source? // "")) as $src
        | if $st | IN("done", "failed", "migrated") then .[$b] = true
          elif ($src | IN("sup", "watchdog")) and .[$b] then .
          else .[$b] = false end
      elif ($r.kind == "dispatch" or $r.kind == "resume") and ($r.branch? | type) == "string" then
        .[$r.branch] = false
      else . end)
    | to_entries[] | select(.value) | .key' "$1" 2>/dev/null || true
}

# _local_group_ids <settings-json> <id> — the ids sharing <id>'s physical slot,
# one per line, sorted: every localModels id with the same slotGroup. An id with
# no slotGroup, or none in settings, is its own group.
_local_group_ids() {
  jq -r --arg id "$2" '(.localModels // {}) as $m
    | ($m[$id].slotGroup // null) as $g
    | if $g == null then $id else [$m | to_entries[] | select(.value.slotGroup == $g) | .key] | sort[] end' <<<"$1"
}

# _local_group_max <settings-json> <id> — the group's cap: the smallest
# maxConcurrent among its members (the default 1 where unset, floored), so one
# stricter member cannot be outvoted.
_local_group_max() {
  local ids=()
  mapfile -t ids < <(_local_group_ids "$1" "$2")
  jq -r --argjson ids "$(printf '%s\n' "${ids[@]}" | jq -R . | jq -sc .)" \
    '[$ids[] as $i | (.localModels[$i].maxConcurrent // 1) | floor] | min // 1' <<<"$1"
}

# _local_holders <id>... — one `<name> (<branch> <role>)` line per live tmux pane
# holding one of the ids' slot: @crew_model equals an id and the pane still runs
# an engine (_pane_runs_engine). With several ids each line ends ` on <id>`. A
# pane whose branch's done, failed or migrated worker status
# in its crew bus (@crew_dir) is newer than the branch's latest dispatch or
# resume row is skipped (_chrome_released): the worker said it finished, so the
# slot is free even while the window lingers. No crew dir or an unreadable bus
# still counts. No tmux server yields no lines, status 0. Fields are
# \x1f-separated, not tab: tab is IFS whitespace, so `read` would collapse an
# empty @crew_role.
_local_holders() {
  local model cmd name branch role pid sup cdir finished on=""
  local -A finished_by_dir=() want=()
  for model; do want[$model]=1; done
  [ "$#" -le 1 ] || on=1
  { tmux list-panes -a -F '#{@crew_model}'$'\x1f''#{pane_current_command}'$'\x1f''#{@crew_name}'$'\x1f''#{@crew_branch}'$'\x1f''#{@crew_role}'$'\x1f''#{pane_pid}'$'\x1f''#{@crew_sup}'$'\x1f''#{@crew_dir}' 2>/dev/null || true; } |
    while IFS=$'\x1f' read -r model cmd name branch role pid sup cdir; do
      [ -n "$model" ] && [ -n "${want[$model]+x}" ] || continue
      _pane_runs_engine "$cmd" "$pid" "$sup" || continue
      if [ -n "$cdir" ] && [ -n "$branch" ]; then
        if [ -z "${finished_by_dir[$cdir]+x}" ]; then
          finished_by_dir[$cdir]="$(_chrome_released "$cdir/events.jsonl")"
        fi
        finished="${finished_by_dir[$cdir]}"
        case $'\n'"$finished"$'\n' in *$'\n'"$branch"$'\n'*) continue ;; esac
      fi
      printf '%s (%s %s)%s\n' "${name:-?}" "${branch:-?}" "${role:-lead}" "${on:+ on $model}"
    done
  return 0
}

# _local_probe <baseUrl> <model> — return 0 iff the endpoint's /models lists
# the model id exactly; otherwise print a one-phrase reason ("unreachable",
# "returned an HTTP error" or "did not list '<model>'") and return 1.
_local_probe() {
  local body rc=0
  body=$(curl -fsS --proto '=http,https' --max-time 5 "$1/models" 2>/dev/null) || rc=$?
  if [ "$rc" -eq 22 ]; then
    printf 'returned an HTTP error'
    return 1
  fi
  if [ "$rc" -ne 0 ]; then
    printf 'unreachable'
    return 1
  fi
  if ! jq -e --arg m "$2" '[.data[]?.id?] | index($m) != null' <<<"$body" >/dev/null 2>&1; then
    printf "did not list '%s'" "$2"
    return 1
  fi
}

# _local_thinking <settings-json> <id> <effort> — print the pi --thinking level
# for a launch of <id> at dispatch <effort>: the entry's effortThinking[<effort>]
# when set, else <effort> unchanged (also for ids with no entry).
_local_thinking() {
  jq -r --arg id "$2" --arg e "$3" '.localModels[$id].effortThinking[$e] // $e' <<<"$1"
}

# _pi_subagent_lane_env <lead-model> — the env prefix that moves a pi lead's
# native subagents onto the lead's billing lane (the roster pins an OpenRouter
# model; the extension swaps it for DISPATCHER_PI_SUBAGENT_MODEL and runs it at
# the lead's thinking level, not the pinned one). Empty for an OpenRouter lead,
# whose roster pins already bill the lane the OpenRouter stops gate. Every other
# lead's subagents run on its own model, so they never depend on an OpenRouter
# key or limit. dispatch and dispatch-resume both launch a pi lead with the
# extension and both call this.
_pi_subagent_lane_env() {
  case "$1" in openrouter/*) return 0 ;; esac
  printf 'DISPATCHER_PI_SUBAGENT_MODEL=%q ' "$1"
}

# _local_review_env <settings-json> <lead-model> — the env prefix that sends a
# local pi lead's reviewer and critic subagents to the entry's reviewModel (a
# pi model id, thinking suffix included) instead of the local model. Empty when
# the entry sets none.
_local_review_env() {
  local m
  m="$(jq -r --arg id "$2" '.localModels[$id].reviewModel // empty' <<<"$1")"
  [ -z "$m" ] || printf 'DISPATCHER_PI_REVIEW_MODEL=%q ' "$m"
}

# _local_pi_models_json <settings-json> — print pi's models.json document for
# every localModels entry, grouped by provider (key text before the first `/`;
# the rest is the model id), plus the always-present built-in openrouter preset
# models. The apiKey is a dummy pi requires; local endpoints ignore it.
# `{"providers":{}}` when localModels is absent or empty (the openrouter block
# is still present). The optional reasoning, input, maxTokens, thinkingFormat
# (as compat.thinkingFormat), thinkingLevelMap and sampling fields are emitted
# only when the entry sets them.
#
# The openrouter block carries catalog metadata only — no baseUrl/api/apiKey —
# so pi inherits those and its stored credential from the built-in provider.
# clash.jq iterates .localModels only, so this block neither trips the
# credential-clash refusal nor sends the stored credential to a local endpoint.
_local_pi_models_json() {
  jq '{providers: (((.localModels // {}) | to_entries
    | map({provider: (.key | split("/")[0]), id: (.key | sub("^[^/]*/"; "")), value})
    | group_by(.provider)
    | map({key: .[0].provider, value: {
        baseUrl: .[0].value.baseUrl,
        api: "openai-completions",
        apiKey: .[0].provider,
        models: (map({id, contextWindow: .value.contextWindow}
          + (.value | {reasoning, input, maxTokens, thinkingLevelMap, samplingParams, samplingParamsByThinkingLevel}
            + (if .thinkingFormat then {compat: {thinkingFormat}} else {} end)
            | with_entries(select(.value != null))))
          | sort_by(.id))}})
    | from_entries)
  + {openrouter: {models: [
      {id: "@preset/ds-flash", name: "DeepSeek V4.1 Flash (preset)", reasoning: true,
       input: ["text", "image"], cost: {input: 0.051, output: 0.48, cacheRead: 0.018, cacheWrite: 0},
       contextWindow: 1048576, maxTokens: 943718},
      {id: "@preset/ds-flash-1017", name: "DeepSeek V4.1 Flash 1017 (preset)", reasoning: true,
       input: ["text", "image"], cost: {input: 0.02, output: 0.2, cacheRead: 0.001, cacheWrite: 0},
       contextWindow: 1048576, maxTokens: 384000}]}})}' <<<"$1"
}
