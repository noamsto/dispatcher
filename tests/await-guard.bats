bats_require_minimum_version 1.5.0 # `run -0`

# The agy turn_end await guard: a lead whose latest own status is blocked must not
# end its turn idle without a running `crew await`. Every gate abstains (empty
# stdout, exit 0); only the positive case prints a deny.

setup() {
  GUARD="$BATS_TEST_DIRNAME/../adapters/core/await-guard.sh"
  ME='worker:feat/x#s1-1'
  unset CREW_ROLE_ID CREW_SUBAGENT CREW_SUP CREW_ID
  export CREW_WORKER_ID="$ME"
  export XDG_STATE_HOME="$BATS_TEST_TMPDIR/state"
  WORK="$BATS_TEST_TMPDIR/work"
  mkdir -p "$WORK" "$XDG_STATE_HOME/crew/crews/c1"
  git -C "$WORK" init -q
  printf 'crew_id: c1\nworker: x\n\nbody\n' >"$WORK/WORKER_TASK.md"
  echo '{}' >"$XDG_STATE_HOME/crew/crews/c1/meta.json"
  LOG="$XDG_STATE_HOME/crew/crews/c1/events.jsonl"
  : >"$LOG"
  PSOUT="$BATS_TEST_TMPDIR/ps.out"
  : >"$PSOUT"
  printf '#!/bin/sh\ncat "%s"\n' "$PSOUT" >"$BATS_TEST_TMPDIR/ps-stub"
  chmod +x "$BATS_TEST_TMPDIR/ps-stub"
  export CREW_AWAIT_GUARD_PS_CMD="$BATS_TEST_TMPDIR/ps-stub"
}

# row <log> <from> <state> [source]
row() {
  jq -nc --arg f "$2" --arg s "$3" --arg src "${4:-}" \
    '{ts:1,crew_id:"c1",from:$f,to:"dispatcher:c1",kind:"status",
      body:({state:$s,detail:"q"} + (if $src == "" then {} else {source:$src} end))}' >>"$1"
}

# envelope [jq-expr] — an agy Stop envelope, optionally edited by a jq filter.
envelope() {
  jq -nc --arg c "$WORK" '{engine:"agy",canonical_event:"turn_end",native_event:"Stop",
    session_id:"s",cwd:$c,protocol:"1",
    native:{continuationActive:false,conversationId:"0b14",rootConversationId:"0b14",
      cwd:$c,error:"",fullyIdle:true,hookEventName:"Stop",terminationReason:"NO_TOOL_CALL",
      workspacePaths:[$c]}} | '"${1:-.}"
}

run_guard() {
  envelope "${1:-.}" | bash "$GUARD"
}

# abstains [jq-expr] — the guard exits 0 with nothing on stdout.
abstains() {
  run -0 run_guard "${1:-.}"
  [ -z "$output" ]
}

@test "denies a blocked lead idle without crew await" {
  row "$LOG" "$ME" blocked
  run -0 run_guard
  [ "$(printf '%s\n' "$output" | wc -l)" -eq 1 ]
  jq -e '.hookSpecificOutput.permissionDecision == "deny"' <<<"$output"
  jq -e '.hookSpecificOutput.permissionDecisionReason | contains("crew await \"$CREW_WORKER_ID\" --timeout 300")' <<<"$output"
}

@test "abstains without CREW_WORKER_ID" {
  row "$LOG" "$ME" blocked
  unset CREW_WORKER_ID
  abstains
}

@test "abstains in a role pane" {
  row "$LOG" "$ME" blocked
  CREW_ROLE_ID=reviewer abstains
}

@test "abstains in a subagent" {
  row "$LOG" "$ME" blocked
  CREW_SUBAGENT=1 abstains
}

@test "abstains under a supervisor" {
  row "$LOG" "$ME" blocked
  CREW_SUP=1 abstains
}

@test "abstains when the conversation is not the root" {
  row "$LOG" "$ME" blocked
  abstains '.native.conversationId = "other"'
}

@test "abstains when rootConversationId is missing" {
  row "$LOG" "$ME" blocked
  abstains 'del(.native.rootConversationId)'
}

@test "abstains when the lead is not fully idle" {
  row "$LOG" "$ME" blocked
  abstains '.native.fullyIdle = false'
}

@test "abstains when fullyIdle is missing" {
  row "$LOG" "$ME" blocked
  abstains 'del(.native.fullyIdle)'
}

@test "abstains when the turn ended in an error" {
  row "$LOG" "$ME" blocked
  abstains '.native.error = "boom"'
}

@test "abstains without WORKER_TASK.md" {
  row "$LOG" "$ME" blocked
  rm "$WORK/WORKER_TASK.md"
  abstains
}

@test "abstains when the latest own status is working" {
  row "$LOG" "$ME" blocked
  row "$LOG" "$ME" working
  abstains
}

@test "a watchdog blocked row does not count" {
  row "$LOG" "$ME" working
  row "$LOG" "$ME" blocked watchdog
  abstains
}

@test "abstains when only another worker is blocked" {
  row "$LOG" 'worker:feat/z#s9-9' blocked
  abstains
}

@test "abstains for an archived crew" {
  mkdir -p "$XDG_STATE_HOME/crew/archive/c1"
  echo '{}' >"$XDG_STATE_HOME/crew/archive/c1/meta.json"
  mv "$XDG_STATE_HOME/crew/crews/c1" "$BATS_TEST_TMPDIR/moved"
  row "$BATS_TEST_TMPDIR/moved/events.jsonl" "$ME" blocked
  abstains
}

@test "abstains when this worker's crew await is already running" {
  row "$LOG" "$ME" blocked
  printf '%s\n' "/nix/store/x-crew/bin/crew await $ME --timeout 300" >"$PSOUT"
  abstains
}

@test "abstains when the process listing fails" {
  row "$LOG" "$ME" blocked
  CREW_AWAIT_GUARD_PS_CMD=false abstains
}

@test "another worker's crew await does not suppress the deny" {
  row "$LOG" "$ME" blocked
  printf '%s\n' 'crew await worker:feat/y#s2-2 --timeout 300' >"$PSOUT"
  run -0 run_guard
  jq -e '.hookSpecificOutput.permissionDecision == "deny"' <<<"$output"
}

@test "abstains on malformed stdin" {
  row "$LOG" "$ME" blocked
  run -0 bash -c "printf 'not json' | bash '$GUARD'"
  [ -z "$output" ]
}

@test "a legacy repo log is read when no crew state exists" {
  rm -rf "$XDG_STATE_HOME/crew"
  common=$(git -C "$WORK" rev-parse --path-format=absolute --git-common-dir)
  mkdir -p "$common/crew"
  row "$common/crew/events.jsonl" "$ME" blocked
  run -0 run_guard
  jq -e '.hookSpecificOutput.permissionDecision == "deny"' <<<"$output"
}

@test "a blocked row beyond the last 2000 rows reads as absent" {
  row "$LOG" "$ME" blocked
  for _ in $(seq 2000); do row "$LOG" 'worker:feat/z#s9-9' working; done
  abstains
}
