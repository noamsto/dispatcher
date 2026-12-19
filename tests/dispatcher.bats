bats_require_minimum_version 1.5.0 # `run --separate-stderr`

# The launcher picks DISPATCHER_PROTOCOL.<engine>.md for claude and pi and the
# core file for codex and cursor, and refuses when the chosen file is missing.
_protocol_fixture() { # dir content
  mkdir -p "$1"
  printf '%s\n' "$2" | tee "$1/DISPATCHER_PROTOCOL.md" "$1/DISPATCHER_PROTOCOL.claude.md" "$1/DISPATCHER_PROTOCOL.pi.md" >/dev/null
}

setup() {
  load helpers
  LAUNCHER="$BATS_TEST_DIRNAME/../adapters/core/dispatcher.sh"
  run_launcher() { bash -euo pipefail "$LAUNCHER" "$@"; }
  OVERSEER="$BATS_TEST_DIRNAME/../adapters/core/overseer.sh"
  run_overseer() { bash -euo pipefail "$OVERSEER" "$@"; }
  setup_repo
  # A claude launch inside a repo stamps workspace trust in $HOME/.claude.json.
  export HOME="$BATS_TEST_TMPDIR/home"
  mkdir -p "$HOME"
  stub_bin tmux
  stub_bin crew
  stub_bin tmux-crew-dash
  stub_bin tmux-pane-chain
  # The standalone wrapper resolves a root then execs `dispatcher`; this stub
  # records the cwd it chose and the argv it forwarded.
  cat >"$STUB_DIR/dispatcher" <<'STUB'
#!/usr/bin/env bash
printf 'cwd=%s argv=%s\n' "$PWD" "$*" >>"$STUB_LOG"
exit 0
STUB
  chmod +x "$STUB_DIR/dispatcher"
  # Ambient sweep roots must not leak into the resolution-order tests.
  unset CREW_SWEEP_ROOTS
  export DISPATCHER_PROTOCOL_DIR="$BATS_TEST_TMPDIR/protocols"
  _protocol_fixture "$DISPATCHER_PROTOCOL_DIR" core
  # The launcher sources the worker-settings lib; copied-out launchers
  # (_store_launcher) have no sibling file and an unsubstituted placeholder.
  export CLAUDE_WORKER_SETTINGS_LIB="$BATS_TEST_DIRNAME/../adapters/core/claude-worker-settings.sh"
  unset TMUX CREW_ID DISPATCH_DISPATCHER_MCP ENABLE_CLAUDEAI_MCP_SERVERS CLAUDE_CODE_ENABLE_PROMPT_SUGGESTION
  unset DISPATCHER_LAUNCHER_PID DISPATCHER_HANDOFF_DIR DISPATCHER_HANDOFF_CREW DISPATCHER_HANDOFF_WARN_TOKENS DISPATCH_DASH_PLACEMENT
  # A user settings file keeps the first-launch hint quiet; its tests remove it.
  mkdir -p "$XDG_CONFIG_HOME/dispatcher"
  echo '{}' >"$XDG_CONFIG_HOME/dispatcher/settings.json"
}

teardown() {
  [ -z "${live_pid:-}" ] || kill "$live_pid" 2>/dev/null || true
  teardown_repo
}

@test "rejects an unknown agent" {
  run run_launcher --agent bogus
  [ "$status" -eq 1 ]
  [[ "$output" == *"--agent must be claude, codex, grok, pi, or agy"* ]]
}

@test "rejects an engine that is not on the roster" {
  DISPATCH_ENGINES="claude pi" run run_launcher --agent codex
  [ "$status" -eq 1 ]
  [[ "$output" == *"--agent codex is not enabled here (enabled: claude pi)"* ]]
}

@test "rejects an enabled engine whose CLI is missing" {
  rm "$STUB_DIR/codex"
  PATH="$(path_without_real codex)" DISPATCH_ENGINES="claude codex pi" run run_launcher --agent codex
  [ "$status" -eq 1 ]
  [[ "$output" == *"is enabled but not installed (no 'codex' on PATH)"* ]]
}

@test "an unset roster admits every engine" {
  CREW_ID=c1 run run_launcher --agent cursor
  [ "$status" -eq 0 ]
}

@test "rejects an unknown effort" {
  run run_launcher --effort bogus
  [ "$status" -eq 1 ]
  [[ "$output" == *"--effort must be"* ]]
}

@test "a trailing flag fails loudly, not silently" {
  # Without an explicit value guard, `shift 2` fails and `set -e` kills the
  # script with no message — a regression against the fish original, which
  # fell through to its validation error. Each flag must say what it needs.
  for flag in --agent --model --effort --autocompact; do
    run run_launcher "$flag"
    [ "$status" -eq 1 ]
    [[ "$output" == *"$flag needs a value"* ]]
  done
}

@test "prints the crew id it minted" {
  CREW_ID=1720800000-99 run run_launcher
  [ "$status" -eq 0 ]
  [[ "$output" == *"crew id: 1720800000-99"* ]]
}

# keep_row runs one row under set -e and keeps going. finish_rows fails once,
# naming every row that failed. A short read must not pass with zero rows.
begin_rows() {
  ROW_FAILS=()
  ROW_N=0
}

keep_row() {
  local id=$1 err rc
  shift
  local -a cmd=("$@")
  ROW_N=$((ROW_N + 1))
  set +e
  err=$(
    set -e
    trap - ERR
    "${cmd[@]}" 2>&1
  )
  rc=$?
  set -e
  if [ "$rc" -ne 0 ]; then
    ROW_FAILS+=("$id")
    printf 'row %s failed\n' "$id" >&2
    if [ -n "$err" ]; then
      printf '%s\n' "$err" >&2
    fi
    BATS_ERROR_STATUS=
    BATS_ERROR_SUFFIX=
  fi
}

finish_rows() {
  local want=$1
  if [ "$ROW_N" -ne "$want" ]; then
    printf 'expected %s rows, ran %s\n' "$want" "$ROW_N" >&2
    return 1
  fi
  if [ "${#ROW_FAILS[@]}" -gt 0 ]; then
    printf 'failed rows: %s\n' "${ROW_FAILS[*]}" >&2
    return 1
  fi
}


# The launch appends to STUB_LOG. Truncate it per row so a needle from the
# previous launch cannot satisfy this one. setup()'s stubs stay; these rows
# do not call stub_bin. PATH is not modified.
launcher_log_row() { # needle
  : >"$STUB_LOG"
  CREW_ID=c1 run_launcher
  run grep -F -- "$1" "$STUB_LOG"
  [ "$status" -eq 0 ]
}

protocol_dir_kept_row() { # kind relpath content
  : >"$STUB_LOG"
  _store_launcher
  case "$1" in
    store) export DISPATCHER_PROTOCOL_DIR="$STORE/$2" ;;
    checkout) export DISPATCHER_PROTOCOL_DIR="$TEST_REPO/$2" ;;
    *) printf 'bad kind %s\n' "$1" >&2; return 1 ;;
  esac
  _protocol_fixture "$DISPATCHER_PROTOCOL_DIR" "$3"
  CREW_ID=c1 run bash -euo pipefail "$BATS_TEST_TMPDIR/launcher-store.sh"
  [ "$status" -eq 0 ]
  [[ "$output" != *"ignoring stale"* ]]
  grep -qx "claude env DISPATCHER_PROTOCOL_DIR=$DISPATCHER_PROTOCOL_DIR" "$STUB_LOG"
}

# F53: the claude launch line carries the protocol file and the model/effort
# pin. Unpinned, the launcher inherited persisted /model and /effort toggles.
@test "the claude launch line carries the protocol file and the model pin" {
  begin_rows
  local row needle
  while IFS='|' read -r row needle; do
    [ -n "$row" ] || continue
    keep_row "$row" launcher_log_row "$needle"
  done <<ROWS
protocol-file|--append-system-prompt-file $DISPATCHER_PROTOCOL_DIR/DISPATCHER_PROTOCOL.claude.md
model-pin|--model opus --effort high
ROWS
  finish_rows 2
}

@test "an explicit model and effort still override the claude pins" {
  CREW_ID=c1 run_launcher --model sonnet --effort max
  run grep -F -- '--model sonnet --effort max' "$STUB_LOG"
  [ "$status" -eq 0 ]
}

@test "the bare form treats all non-flag args as one task" {
  CREW_ID=c1 run_launcher fix the flaky test
  run grep -F -- '--name dispatcher: fix the flaky test' "$STUB_LOG"
  [ "$status" -eq 0 ]
}

@test "a long multi-line task names the session by its first line, capped at 40 characters" {
  local long task
  long=$(printf 'word %.0s' {1..40})
  task="$long
second line"
  CREW_ID=c1 run_launcher "$task"
  run grep -F -- '--name dispatcher: word word word word word word word word…' "$STUB_LOG"
  [ "$status" -eq 0 ]
}

@test "a multi-line task names the session by its first line only" {
  CREW_ID=c1 run_launcher "$(printf 'fix it\nmore detail')"
  run grep -F -- '--name dispatcher: fix it --' "$STUB_LOG"
  [ "$status" -eq 0 ]
}

@test "the session name cuts multibyte task text on characters, not bytes" {
  local task
  task=$(printf 'é%.0s' {1..60})
  LC_ALL=C.UTF-8 CREW_ID=c1 run_launcher "$task"
  run grep -F -- "--name dispatcher: $(printf 'é%.0s' {1..39})…" "$STUB_LOG"
  [ "$status" -eq 0 ]
}

@test "a bare launch names the session by repo and launch minute" {
  CREW_ID=c1 run_launcher
  run grep -E -- "--name dispatcher · $(basename "$TEST_REPO") · [0-9]{2}-[0-9]{2} [0-9]{2}:[0-9]{2}( |$)" "$STUB_LOG"
  [ "$status" -eq 0 ]
}

@test "the repo in the name is the main checkout, not a worktree dir" {
  git commit -q --allow-empty -m init
  git worktree add -q "$BATS_TEST_TMPDIR/wt-elsewhere"
  cd "$BATS_TEST_TMPDIR/wt-elsewhere"
  CREW_ID=c1 run_launcher
  run grep -F -- "--name dispatcher · $(basename "$TEST_REPO") · " "$STUB_LOG"
  [ "$status" -eq 0 ]
}

@test "the repo in the name is foo for a bare foo.git repo" {
  git init -q --bare "$BATS_TEST_TMPDIR/foo.git"
  cd "$BATS_TEST_TMPDIR/foo.git"
  CREW_ID=c1 run_launcher
  run grep -F -- "--name dispatcher · foo · " "$STUB_LOG"
  [ "$status" -eq 0 ]
}

@test "the repo in the name is the submodule's own name" {
  git commit -q --allow-empty -m init
  git init -q "$BATS_TEST_TMPDIR/sub-src"
  git -C "$BATS_TEST_TMPDIR/sub-src" -c user.name=t -c user.email=t@t commit -q --allow-empty -m init
  git -c user.name=t -c user.email=t@t -c protocol.file.allow=always submodule -q add "$BATS_TEST_TMPDIR/sub-src" mysub
  cd mysub
  CREW_ID=c1 run_launcher
  run grep -F -- "--name dispatcher · mysub · " "$STUB_LOG"
  [ "$status" -eq 0 ]
}

@test "a bare launch outside a git repo still names the session" {
  # The real crew binary, because at layout 2 (the default) a launch outside a
  # repo registers under the state root and the launch record needs `crew where
  # --dir` to resolve it; the plain crew stub answers that with nothing.
  _real_crew_logged
  cd "$BATS_TEST_TMPDIR"
  CREW_ID=c1 run run_launcher
  [ "$status" -eq 0 ]
  run grep -E -- "--name dispatcher · $(basename "$BATS_TEST_TMPDIR") · [0-9]{2}-" "$STUB_LOG"
  [ "$status" -eq 0 ]
}

@test "pi gets the same unique name" {
  CREW_ID=c1 run_launcher --agent pi
  run grep -E -- "--name dispatcher · $(basename "$TEST_REPO") · [0-9]{2}-" "$STUB_LOG"
  [ "$status" -eq 0 ]
  CREW_ID=c1 run_launcher --agent pi fix it
  run grep -F -- '--name dispatcher: fix it' "$STUB_LOG"
  [ "$status" -eq 0 ]
}

@test "injects the protocol as a first prompt for codex" {
  DISPATCH_PROFILE=work CREW_ID=c1 run_launcher --agent codex
  run grep -F -- "Read $DISPATCHER_PROTOCOL_DIR/DISPATCHER_PROTOCOL.md" "$STUB_LOG"
  [ "$status" -eq 0 ]
}

@test "bakes the protocol into pi via --append-system-prompt and passes the harness skills" {
  mkdir -p "$BATS_TEST_TMPDIR/skills"
  DISPATCHER_SKILLS_DIR="$BATS_TEST_TMPDIR/skills" CREW_ID=c1 run_launcher --agent pi
  run grep -F -- "--append-system-prompt $DISPATCHER_PROTOCOL_DIR/DISPATCHER_PROTOCOL.pi.md" "$STUB_LOG"
  [ "$status" -eq 0 ]
  run grep -F -- "--skill $BATS_TEST_TMPDIR/skills" "$STUB_LOG"
  [ "$status" -eq 0 ]
}

@test "pi launch loads the crew-lane and subagent extensions before the first prompt" {
  CREW_ID=c1 run_launcher --agent pi "do the thing"
  run grep -F -- "-e $DISPATCHER_PI_DIR/extensions/crew-lane/index.ts -e $DISPATCHER_PI_DIR/extensions/subagent/index.ts do the thing" "$STUB_LOG"
  [ "$status" -eq 0 ]
}

@test "pi refuses, launches nothing and registers nothing when its extension dir is not a directory" {
  DISPATCHER_PI_DIR="$BATS_TEST_TMPDIR/no-such-pi" CREW_ID=c1 run --separate-stderr run_launcher --agent pi
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"dispatcher: pi crew-lane extension missing: $BATS_TEST_TMPDIR/no-such-pi/extensions/crew-lane/index.ts"* ]]
  [ ! -s "$STUB_LOG" ]
}

@test "an --overseer pi launch carries neither crew-lane nor subagent extension" {
  _overseer_setup
  cp "$STUB_DIR/claude" "$STUB_DIR/pi"
  DISPATCHER_PI_DIR="$BATS_TEST_TMPDIR/no-such-pi" run run_launcher --agent pi --overseer
  [ "$status" -eq 0 ]
  run grep -F -- "--append-system-prompt" "$STUB_LOG"
  [ "$status" -eq 0 ]
  run grep -F -- "extensions/" "$STUB_LOG"
  [ "$status" -eq 1 ]
}

@test "pi launch omits --skill when the resolved skills dir is not a directory" {
  CREW_ID=c1 run_launcher --agent pi
  run grep -F -- "--skill" "$STUB_LOG"
  [ "$status" -eq 1 ]
}

@test "claude and pi refuse, launch nothing and register nothing when their render is missing" {
  local engine render
  for engine in claude pi; do
    render="$DISPATCHER_PROTOCOL_DIR/DISPATCHER_PROTOCOL.$engine.md"
    : >"$STUB_LOG"
    rm "$render"
    CREW_ID=c1 run --separate-stderr run_launcher --agent "$engine"
    [ "$status" -eq 1 ]
    [[ "$stderr" == *"dispatcher: missing protocol file $render"* ]]
    [[ "$stderr" == *"gen-adapters.sh"* ]]
    [[ "$stderr" == *"DISPATCHER_PROTOCOL_DIR"* ]]
    # The engine stub logs every call it gets, as do the crew and tmux stubs.
    [ ! -s "$STUB_LOG" ]
    # The other engines' files are still there: only the missing render refuses.
    [ -f "$DISPATCHER_PROTOCOL_DIR/DISPATCHER_PROTOCOL.md" ]
    printf 'core\n' >"$render"
  done
}

@test "codex and cursor launch from the core file without any render" {
  local engine
  rm "$DISPATCHER_PROTOCOL_DIR/DISPATCHER_PROTOCOL.claude.md" "$DISPATCHER_PROTOCOL_DIR/DISPATCHER_PROTOCOL.pi.md"
  for engine in codex cursor; do
    : >"$STUB_LOG"
    CREW_ID=c1 run run_launcher --agent "$engine"
    [ "$status" -eq 0 ]
    run grep -F -- "$DISPATCHER_PROTOCOL_DIR/DISPATCHER_PROTOCOL.md" "$STUB_LOG"
    [ "$status" -eq 0 ]
  done
}

@test "pi is not work-profile gated as an orchestrator" {
  CREW_ID=c1 run run_launcher --agent pi
  [ "$status" -eq 0 ]
  [[ "$output" != *"not enabled here"* ]]
}

@test "pi launcher defaults to the OpenRouter deep row on either profile" {
  # Stub `pi` echoes its argv; grep the launch command's --model id.
  for p in work personal; do
    DISPATCH_PROFILE=$p CREW_ID=c1 run run_launcher --agent pi
    [ "$status" -eq 0 ]
    run grep -F -- '--model openrouter/@preset/ds-flash-1017 --thinking high' "$STUB_LOG"
    [ "$status" -eq 0 ]
  done
}

@test "orchestrator defaults are data: a settings override changes the launch" {
  # #575: the per-engine model/effort pins live in defaults.json's
  # orchestratorDefaults, so a ladder bump edits defaults.json and not this
  # launcher. A user layer must be able to refine them.
  mkdir -p "$XDG_CONFIG_HOME/dispatcher"
  printf '{"orchestratorDefaults":{"claude":{"model":"sonnet","effort":"medium"}}}\n' \
    >"$XDG_CONFIG_HOME/dispatcher/settings.json"
  CREW_ID=c1 run run_launcher
  [ "$status" -eq 0 ]
  run grep -F -- '--model sonnet --effort medium' "$STUB_LOG"
  [ "$status" -eq 0 ]
}

@test "--model overrides the pi launcher default" {
  DISPATCH_PROFILE=personal CREW_ID=c1 run run_launcher --agent pi --model openrouter/deepseek/deepseek-v4-flash
  [ "$status" -eq 0 ]
  run grep -F -- '--model openrouter/deepseek/deepseek-v4-flash --thinking high' "$STUB_LOG"
  [ "$status" -eq 0 ]
}

@test "warns that effort is ignored for grok" {
  DISPATCH_PROFILE=work CREW_ID=c1 run run_launcher --agent cursor --effort high
  [[ "$output" == *"--effort is ignored for grok"* ]]
}

@test "the claude launch carries the default 400k auto-compact window" {
  CREW_ID=c1 run_launcher
  run grep -F -- '--autocompact 400000' "$STUB_LOG"
  [ "$status" -eq 0 ]
}

_warn_stub() {
  cat >"$STUB_DIR/claude" <<'EOF'
#!/usr/bin/env bash
printf 'claude WARN=%s\n' "${DISPATCHER_HANDOFF_WARN_TOKENS-UNSET}" >>"$STUB_LOG"
EOF
  chmod +x "$STUB_DIR/claude"
}

@test "the handoff warn clamps below 75% of the auto-compact window" {
  _handoff_setup
  _warn_stub
  printf '{"handoffWarnTokens":500000}\n' >"$XDG_CONFIG_HOME/dispatcher/settings.json"
  CREW_ID=c1 run run_launcher
  [[ "$output" == *"warning at 300000 instead"* ]]
  grep -qx 'claude WARN=300000' "$STUB_LOG"
  : >"$STUB_LOG"
  CREW_ID=c1 run run_launcher --autocompact 200000
  [[ "$output" == *"warning at 150000 instead"* ]]
  grep -qx 'claude WARN=150000' "$STUB_LOG"
  : >"$STUB_LOG"
  CREW_ID=c1 run run_launcher --autocompact auto
  grep -qx 'claude WARN=300000' "$STUB_LOG"
}

@test "a handoff warn under the clamp is kept without a note" {
  _handoff_setup
  _warn_stub
  printf '{"handoffWarnTokens":250000}\n' >"$XDG_CONFIG_HOME/dispatcher/settings.json"
  CREW_ID=c1 run run_launcher
  [[ "$output" != *"instead"* ]]
  grep -qx 'claude WARN=250000' "$STUB_LOG"
}

@test "1687: a claude crew launch pre-trusts the cwd" {
  CREW_ID=c1 run_launcher
  run jq -e --arg p "$(pwd -P)" '.projects[$p].hasTrustDialogAccepted == true' "$HOME/.claude.json"
  [ "$status" -eq 0 ]
}

@test "1687: an --overseer launch does not touch ~/.claude.json" {
  _overseer_setup
  run run_launcher --overseer
  [ "$status" -eq 0 ]
  [ ! -e "$HOME/.claude.json" ]
}

@test "--autocompact auto keeps the engine default (no flag)" {
  CREW_ID=c1 run_launcher --autocompact auto
  run grep -c -- '--autocompact' "$STUB_LOG"
  [ "$output" = "0" ]
  DISPATCH_PROFILE=work CREW_ID=c1 run_launcher --agent codex --autocompact auto
  run grep -c 'model_auto_compact_token_limit' "$STUB_LOG"
  [ "$output" = "0" ]
}

@test "--autocompact overrides the default window" {
  CREW_ID=c1 run_launcher --autocompact 250000
  run grep -F -- '--autocompact 250000' "$STUB_LOG"
  [ "$status" -eq 0 ]
}

@test "the settings layer overrides the auto-compact window" {
  _fake_settings '{"orchestratorDefaults":{"claude":{"model":"opus","autoCompact":250000}}}'
  CREW_ID=c1 run_launcher
  run grep -F -- '--autocompact 250000' "$STUB_LOG"
  [ "$status" -eq 0 ]
}

@test "an exponent-form autoCompact setting reaches the claude launch as digits" {
  _fake_settings '{"orchestratorDefaults":{"claude":{"model":"opus","autoCompact":2e5}}}'
  CREW_ID=c1 run_launcher
  run grep -F -- '--autocompact 200000' "$STUB_LOG"
  [ "$status" -eq 0 ]
}

# The settings resolver seam: a resolver that does not validate can hand the
# launcher a 0, a -5 or a 1.5, and no engine flag accepts those.
_bad_autocompact_row() { # raw
  _fake_settings "{\"orchestratorDefaults\":{\"claude\":{\"model\":\"opus\",\"autoCompact\":$1}}}"
  CREW_ID=c1 run --separate-stderr run_launcher
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"autoCompact from orchestratorDefaults.claude must be a positive integer, got $1"* ]]
}

@test "a non-positive or fractional autoCompact setting is refused at launch" {
  begin_rows
  keep_row zero _bad_autocompact_row 0
  keep_row negative _bad_autocompact_row -5
  keep_row fractional _bad_autocompact_row 1.5
  finish_rows 3
}

@test "an exponent-form handoffWarnTokens is honoured as an integer" {
  _handoff_setup
  _warn_stub
  printf '{"handoffWarnTokens":2e5}\n' >"$XDG_CONFIG_HOME/dispatcher/settings.json"
  CREW_ID=c1 run run_launcher
  [[ "$output" != *"instead"* ]]
  grep -qx 'claude WARN=200000' "$STUB_LOG"
}

_bad_warn_row() { # raw args...
  local raw=$1
  shift
  _handoff_setup
  _warn_stub
  _fake_settings "{\"handoffWarnTokens\":$raw}"
  # The refusal fires before `crew new`/`crew register` and before the launch,
  # so an empty log means nothing was minted, registered or launched.
  : >"$STUB_LOG"
  CREW_ID=c1 run --separate-stderr run_launcher "$@"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"handoffWarnTokens from settings must be a positive integer"* ]]
  [ ! -s "$STUB_LOG" ]
}

@test "a non-positive or fractional handoffWarnTokens setting is refused at launch" {
  # Validated for every engine, so codex and pi refuse the value too.
  begin_rows
  keep_row zero _bad_warn_row 0
  keep_row negative _bad_warn_row -5
  keep_row fractional _bad_warn_row 1.5
  keep_row codex _bad_warn_row 0 --agent codex
  keep_row pi _bad_warn_row 0 --agent pi
  finish_rows 5
}

@test "a handoffWarnTokens jq cannot print as digits is refused at launch" {
  # jq prints 1e18 as 1E+18, so the reader cannot normalise it to digits; the
  # row names the setting only, since the raw form is jq's to choose.
  _handoff_setup
  _warn_stub
  _fake_settings '{"handoffWarnTokens":1e18}'
  CREW_ID=c1 run --separate-stderr run_launcher
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"handoffWarnTokens from settings must be a positive integer"* ]]
}

@test "the claude dispatcher launch adds --chrome only when dispatcherChrome is on" {
  CREW_ID=c1 run_launcher
  run grep -c -- '--chrome' "$STUB_LOG"
  [ "$output" = "0" ]
  mkdir -p "$XDG_CONFIG_HOME/dispatcher"
  printf '{"dispatcherChrome":true}\n' >"$XDG_CONFIG_HOME/dispatcher/settings.json"
  CREW_ID=c1 run_launcher
  run grep -F -- '--chrome' "$STUB_LOG"
  [ "$status" -eq 0 ]
}

@test "a non-claude dispatcher ignores dispatcherChrome" {
  mkdir -p "$XDG_CONFIG_HOME/dispatcher"
  printf '{"dispatcherChrome":true}\n' >"$XDG_CONFIG_HOME/dispatcher/settings.json"
  DISPATCH_PROFILE=work CREW_ID=c1 run_launcher --agent codex
  run grep -c -- '--chrome' "$STUB_LOG"
  [ "$output" = "0" ]
}

# #1277: the claude dispatcher's launch profile. The stub logs one argv word
# per line plus the connector switch, so a row can match whole words.
_argv_claude_stub() {
  cat >"$STUB_DIR/claude" <<'EOF'
#!/usr/bin/env bash
printf 'ENABLE_CLAUDEAI_MCP_SERVERS=%s\n' "${ENABLE_CLAUDEAI_MCP_SERVERS-UNSET}" >>"$STUB_LOG"
printf 'CLAUDE_CODE_ENABLE_PROMPT_SUGGESTION=%s\n' "${CLAUDE_CODE_ENABLE_PROMPT_SUGGESTION-UNSET}" >>"$STUB_LOG"
printf 'ARG %s\n' "$@" >>"$STUB_LOG"
EOF
  chmod +x "$STUB_DIR/claude"
}

_dispatcher_settings() { # json
  mkdir -p "$XDG_CONFIG_HOME/dispatcher"
  printf '%s\n' "$1" >"$XDG_CONFIG_HOME/dispatcher/settings.json"
}

_profile_launch() { # [launcher args...]
  _argv_claude_stub
  : >"$STUB_LOG"
  CREW_ID=c1 run run_launcher "$@"
  [ "$status" -eq 0 ]
}

_lean_disallowed='ARG --disallowedTools=CronCreate,CronDelete,CronList,DesignSync,EnterWorktree,ExitWorktree,ListAgents,LSP,NotebookEdit,RemoteTrigger,ReportFindings,ScheduleWakeup,SendMessage,Workflow,ListMcpResourcesTool,ReadMcpResourceTool,ReadMcpResourceDirTool,SendFeedback,EndConversation,EnterPlanMode,ExitPlanMode'

_assert_lean_mcp() {
  grep -qx 'ENABLE_CLAUDEAI_MCP_SERVERS=false' "$STUB_LOG"
  grep -qx 'ARG --strict-mcp-config' "$STUB_LOG"
  grep -qxF 'ARG --mcp-config={"mcpServers":{}}' "$STUB_LOG"
  [ "$(grep -c '^ARG --mcp-config=' "$STUB_LOG")" = 1 ]
}

_settings_word() { sed -n '/^ARG --settings$/{n;s/^ARG //;p;}' "$STUB_LOG"; }

@test "1277: the default claude dispatcher launch applies the lean profile" {
  _profile_launch
  _assert_lean_mcp
  grep -qxF -- "$_lean_disallowed" "$STUB_LOG"
  grep -qx 'CLAUDE_CODE_ENABLE_PROMPT_SUGGESTION=UNSET' "$STUB_LOG"
  # Tools the dispatcher uses stay available.
  local keep
  for keep in Artifact ArtifactComments ArtifactData WebSearch PushNotification AskUserQuestion Monitor Skill Task Agent; do
    run grep -E "^ARG --disallowedTools=(.*,)?$keep(,|$)" "$STUB_LOG"
    [ "$status" -eq 1 ]
  done
  # The worker plugin layer, from claude-worker-settings.sh, with its
  # claude-in-chrome and workerDeniedMcpServers denies.
  run _settings_word
  [ "$status" -eq 0 ]
  jq -e '.enabledPlugins["superpowers@superpowers-dev"] == false' <<<"$output"
  jq -e '.permissions.deny | index("mcp__claude-in-chrome__*") and index("mcp__plugin_hm_playwright__*")' <<<"$output"
  [ "$(grep -c '^ARG --chrome$' "$STUB_LOG")" = 0 ]
}

@test "1277: a task stays the last argv word, outside the variadic flags" {
  _profile_launch fix the flaky test
  [ "$(grep '^ARG ' "$STUB_LOG" | tail -n 1)" = 'ARG fix the flaky test' ]
  # Each variadic list is one --flag=value word, never a bare flag a later
  # word could join.
  [ "$(grep -cx 'ARG --disallowedTools' "$STUB_LOG")" = 0 ]
  [ "$(grep -cx 'ARG --mcp-config' "$STUB_LOG")" = 0 ]
}

@test "1277: an unmatched repo stays lean while other repos opt in" {
  git remote add origin git@github.com:noamsto/tmux-og.git
  _dispatcher_settings '{"dispatcherMcp":{"noamsto/dispatcher":["claudeai","analytics"],"factify-inc":["claudeai"]}}'
  _profile_launch
  _assert_lean_mcp
}

_profile_optin_row() { # url settings env
  git remote remove origin 2>/dev/null || true
  git remote add origin "$1"
  rm -f "$XDG_CONFIG_HOME/dispatcher/settings.json"
  [ -z "$2" ] || _dispatcher_settings "$2"
  # A claude worker's env carries the switch as false; the opt-in clears it.
  ENABLE_CLAUDEAI_MCP_SERVERS=false DISPATCH_DISPATCHER_MCP="$3" _profile_launch
  grep -qx 'ENABLE_CLAUDEAI_MCP_SERVERS=UNSET' "$STUB_LOG"
  [ "$(grep -c -- '--strict-mcp-config\|--mcp-config' "$STUB_LOG")" = 0 ]
  # The rest of the profile stays.
  grep -qxF -- "$_lean_disallowed" "$STUB_LOG"
  grep -qx 'ARG --settings' "$STUB_LOG"
}

@test "1277: a repo matched by dispatcherMcp gets its connectors back" {
  begin_rows
  local row url settings env_var
  while IFS='|' read -r row url settings env_var; do
    [ -n "$row" ] || continue
    keep_row "$row" _profile_optin_row "$url" "$settings" "$env_var"
  done <<'ROWS'
repo-claudeai|git@github.com:Noamsto/Dispatcher.git|{"dispatcherMcp":{"noamsto/dispatcher":["claudeai"]}}|
org-claudeai|https://github.com/factify-inc/mono|{"dispatcherMcp":{"factify-inc":["claudeai"]}}|
env-claudeai|ssh://git@github.com/factify-inc/mono.git||factify-inc/MONO=claudeai
ROWS
  finish_rows 3
}

@test "1277: an analytics opt-in adds its generated config under strict MCP" {
  export HOME="$BATS_TEST_TMPDIR/home"
  git remote add origin git@github.com:factify-inc/mono.git
  _dispatcher_settings '{"dispatcherMcp":{"factify-inc":["claudeai"],"factify-inc/mono":["analytics"]}}'
  # Missing config: refused, naming the file.
  CREW_ID=c1 run run_launcher
  [ "$status" -eq 1 ]
  [[ "$output" == *"config is missing at $HOME/.config/claude-code/mcp-posthog.json"* ]]
  mkdir -p "$HOME/.config/claude-code"
  printf '{"mcpServers":{}}\n' >"$HOME/.config/claude-code/mcp-posthog.json"
  _profile_launch
  grep -qx 'ENABLE_CLAUDEAI_MCP_SERVERS=false' "$STUB_LOG"
  grep -qx 'ARG --strict-mcp-config' "$STUB_LOG"
  grep -qxF "ARG --mcp-config=$HOME/.config/claude-code/mcp-posthog.json" "$STUB_LOG"
  [ "$(grep -c '^ARG --mcp-config=' "$STUB_LOG")" = 1 ]
}

@test "1277: claudeai plus analytics restores both" {
  export HOME="$BATS_TEST_TMPDIR/home"
  mkdir -p "$HOME/.config/claude-code"
  printf '{"mcpServers":{}}\n' >"$HOME/.config/claude-code/mcp-posthog.json"
  git remote add origin git@github.com:factify-inc/mono.git
  _dispatcher_settings '{"dispatcherMcp":{"factify-inc/mono":["claudeai","analytics"]}}'
  ENABLE_CLAUDEAI_MCP_SERVERS=false _profile_launch
  grep -qx 'ENABLE_CLAUDEAI_MCP_SERVERS=UNSET' "$STUB_LOG"
  [ "$(grep -c -- '--strict-mcp-config' "$STUB_LOG")" = 0 ]
  grep -qxF "ARG --mcp-config=$HOME/.config/claude-code/mcp-posthog.json" "$STUB_LOG"
}

@test "1277: an empty repo entry keeps a repo lean under an opted-in org" {
  git remote add origin git@github.com:factify-inc/mono.git
  _dispatcher_settings '{"dispatcherMcp":{"factify-inc":["claudeai"],"factify-inc/mono":[]}}'
  _profile_launch
  _assert_lean_mcp
  _dispatcher_settings '{"dispatcherMcp":{"factify-inc":["claudeai"]}}'
  DISPATCH_DISPATCHER_MCP='factify-inc/mono=' _profile_launch
  _assert_lean_mcp
}

@test "1277: dispatcherChrome keeps strict MCP and lifts only the chrome deny" {
  _dispatcher_settings '{"dispatcherChrome":true}'
  _profile_launch
  grep -qx 'ARG --chrome' "$STUB_LOG"
  _assert_lean_mcp
  run _settings_word
  jq -e '.permissions.deny | (index("mcp__claude-in-chrome__*") | not) and index("mcp__plugin_hm_playwright__*")' <<<"$output"
}

@test "1277: codex, cursor and pi dispatcher launches carry no profile flags" {
  _dispatcher_settings '{"dispatcherMcp":{"factify-inc":["claudeai"]}}'
  git remote add origin git@github.com:factify-inc/mono.git
  local agent marker
  while read -r agent marker; do
    : >"$STUB_LOG"
    DISPATCH_PROFILE=work CREW_ID=c1 run run_launcher --agent "$agent"
    [ "$status" -eq 0 ]
    grep -qF -- "$marker" "$STUB_LOG"
    [ "$(grep -c -- '--strict-mcp-config\|--mcp-config\|--disallowedTools\|--settings\|enabledPlugins' "$STUB_LOG")" = 0 ]
  done <<'AGENTS'
codex --profile worker
cursor --disable-indexing
pi --thinking
AGENTS
}

# #1304: the mcpServers catalog. dispatcherMcp names catalog entries, and each
# engine gets exactly those servers through its own per-launch mechanism.
_argv_stub() { # engine-binary
  cat >"$STUB_DIR/$1" <<'STUB'
#!/usr/bin/env bash
printf 'ARG %s\n' "$@" >>"$STUB_LOG"
STUB
  chmod +x "$STUB_DIR/$1"
}

_catalog_launch() { # agent [settings-json]
  local bin=$1
  case "$1" in grok | cursor) bin=cursor-agent ;; esac
  git remote remove origin 2>/dev/null || true
  git remote add origin git@github.com:noamsto/toddl.git
  local settings='{"dispatcherMcp":{"noamsto/toddl":["sentry","posthog"]}}'
  [ $# -lt 2 ] || settings=$2
  _dispatcher_settings "$settings"
  _argv_stub "$bin"
  : >"$STUB_LOG"
  DISPATCH_PROFILE=work CREW_ID=c1 run --separate-stderr run_launcher --agent "$1"
}

# The word after a flag word in the argv log.
_arg_after() { sed -n "/^ARG $1\$/{n;s/^ARG //;p;}" "$STUB_LOG"; }

# A generated file is private and lives under the cache dir, never the repo.
_assert_private_cache_file() {
  [[ "$1" == "$XDG_CACHE_HOME/dispatcher/mcp/"* ]]
  [ "$(stat -c %a "$1")" = 600 ]
  [ "$(stat -c %a "${1%/*}")" = 700 ]
  [ -z "$(git -C "$TEST_REPO" status --porcelain)" ]
}

_ext_servers() { sed -n 's/^const servers = \(.*\);$/\1/p' "$1"; }

@test "1304: a pi dispatcher loads exactly the opted-in catalog servers through -e" {
  _catalog_launch pi
  [ "$status" -eq 0 ]
  grep -qx 'ARG --no-approve' "$STUB_LOG"
  # The catalog extension, then the crew-lane and subagent ones.
  [ "$(grep -cx 'ARG -e' "$STUB_LOG")" = 3 ]
  ext="$(_arg_after -e | head -n 1)"
  _assert_private_cache_file "$ext"
  grep -qF 'pi.registerMcpServer(name, config)' "$ext"
  servers="$(_ext_servers "$ext")"
  jq -e 'keys_unsorted == ["sentry", "posthog"]' <<<"$servers"
  jq -e '.sentry == {"url": "https://mcp.sentry.dev/mcp", "description": "Sentry issues, events and releases"}' <<<"$servers"
  jq -e '.posthog.url == "https://mcp.posthog.com/mcp"' <<<"$servers"
  # No opt-in: only the crew-lane and subagent extensions.
  _catalog_launch pi '{}'
  [ "$status" -eq 0 ]
  [ "$(grep -cx 'ARG -e' "$STUB_LOG")" = 2 ]
}

@test "1304: a claude dispatcher gets one --mcp-config holding exactly the catalog servers" {
  _catalog_launch claude
  [ "$status" -eq 0 ]
  grep -qx 'ARG --strict-mcp-config' "$STUB_LOG"
  [ "$(grep -c '^ARG --mcp-config=' "$STUB_LOG")" = 1 ]
  cfg="$(sed -n 's/^ARG --mcp-config=//p' "$STUB_LOG")"
  _assert_private_cache_file "$cfg"
  jq -e '.mcpServers | keys_unsorted == ["sentry", "posthog"]' "$cfg"
  jq -e '.mcpServers.sentry == {"type": "http", "url": "https://mcp.sentry.dev/mcp"}' "$cfg"
  grep -qxF -- "$_lean_disallowed" "$STUB_LOG"
}

@test "1304: claudeai and analytics compose with catalog servers on claude" {
  export HOME="$BATS_TEST_TMPDIR/home"
  mkdir -p "$HOME/.config/claude-code"
  printf '{"mcpServers":{}}\n' >"$HOME/.config/claude-code/mcp-posthog.json"
  _catalog_launch claude '{"dispatcherMcp":{"noamsto/toddl":["claudeai","analytics","sentry"]}}'
  [ "$status" -eq 0 ]
  [ "$(grep -c -- '--strict-mcp-config' "$STUB_LOG")" = 0 ]
  grep -qxF "ARG --mcp-config=$HOME/.config/claude-code/mcp-posthog.json" "$STUB_LOG"
  [ "$(grep -c '^ARG --mcp-config=' "$STUB_LOG")" = 2 ]
  cfg="$(sed -n 's/^ARG --mcp-config=//p' "$STUB_LOG" | grep -vF mcp-posthog.json)"
  jq -e '.mcpServers | keys == ["sentry"]' "$cfg"
}

@test "1304: a codex dispatcher gets one -c override per catalog server" {
  _catalog_launch codex
  [ "$status" -eq 0 ]
  run _arg_after -c
  [[ "$output" == *'mcp_servers.sentry.url="https://mcp.sentry.dev/mcp"'* ]]
  [[ "$output" == *'mcp_servers.posthog.url="https://mcp.posthog.com/mcp"'* ]]
  [ "$(grep -c '^mcp_servers\.' <<<"$output")" = 2 ]
  # Env-reference headers map onto codex's env header keys.
  _catalog_launch codex '{"dispatcherMcp":{"noamsto/toddl":["grafana"]},"mcpServers":{"grafana":{"url":"https://g.example/mcp","headers":{"Authorization":"Bearer ${GRAFANA_TOKEN}","X-Org":"${GRAFANA_ORG}"}}}}'
  [ "$status" -eq 0 ]
  run _arg_after -c
  [[ "$output" == *'mcp_servers.grafana.bearer_token_env_var="GRAFANA_TOKEN"'* ]]
  [[ "$output" == *'mcp_servers.grafana.env_http_headers.X-Org="GRAFANA_ORG"'* ]]
  [ "$(grep -c '^mcp_servers\.' <<<"$output")" = 3 ]
}

@test "1304: a !command header renders for pi and is refused where the engine cannot run it" {
  local settings='{"dispatcherMcp":{"noamsto/toddl":["grafana"]},"mcpServers":{"grafana":{"url":"https://g.example/mcp","headers":{"X-Key":"!pass show grafana"}}}}'
  _catalog_launch pi "$settings"
  [ "$status" -eq 0 ]
  ext="$(_arg_after -e | head -n 1)"
  _ext_servers "$ext" | jq -e '.grafana.headers["X-Key"] == "!pass show grafana"'
  local agent
  for agent in claude codex; do
    _catalog_launch "$agent" "$settings"
    [ "$status" -eq 1 ]
    [[ "$stderr" == *"mcpServers.grafana.headers.X-Key"* ]]
    [ "$(grep -c '^ARG ' "$STUB_LOG")" = 0 ]
  done
}

@test "1304: an unknown dispatcherMcp name fails the launch, naming the key and the valid names" {
  local agent
  for agent in claude pi; do
    _catalog_launch "$agent" '{"dispatcherMcp":{"noamsto/toddl":["sentry","nosuch"]}}'
    [ "$status" -eq 1 ]
    [[ "$stderr" == *'"noamsto/toddl" names unknown "nosuch" (valid: claudeai, analytics, elevenlabs, posthog, sentry)'* ]]
    [ "$(grep -c '^ARG ' "$STUB_LOG")" = 0 ]
  done
}

@test "1304: a grok dispatcher warns that catalog servers are unsupported and launches" {
  _catalog_launch cursor
  [ "$status" -eq 0 ]
  [[ "$stderr" == *"grok has no verified per-launch MCP config; dispatcherMcp servers for "* ]]
  [[ "$stderr" == *"(sentry posthog) are not loaded"* ]]
  grep -qx 'ARG --approve-mcps' "$STUB_LOG"
  [ ! -e "$XDG_CACHE_HOME/dispatcher/mcp" ]
}

@test "codex gets the auto-compact window through -c" {
  DISPATCH_PROFILE=work CREW_ID=c1 run_launcher --agent codex
  run grep -F -- 'model_auto_compact_token_limit=400000' "$STUB_LOG"
  [ "$status" -eq 0 ]
  DISPATCH_PROFILE=work CREW_ID=c1 run_launcher --agent codex --autocompact 250000
  run grep -F -- 'model_auto_compact_token_limit=250000' "$STUB_LOG"
  [ "$status" -eq 0 ]
}

@test "warns that auto-compact is ignored for pi and grok" {
  CREW_ID=c1 run run_launcher --agent pi --autocompact 250000
  [[ "$output" == *"--autocompact is ignored for pi"* ]]
  DISPATCH_PROFILE=work CREW_ID=c1 run run_launcher --agent cursor --autocompact 250000
  [[ "$output" == *"--autocompact is ignored for grok"* ]]
}

@test "rejects a bad --autocompact value" {
  run run_launcher --autocompact bogus
  [ "$status" -eq 1 ]
  [[ "$output" == *"--autocompact must be"* ]]
}

@test "skips tmux window stamping when not inside tmux" {
  CREW_ID=c1 run_launcher
  run grep -c 'set-window-option' "$STUB_LOG"
  [ "$output" = "0" ]
}

@test "stamps its own window, not the current one, via -t \$TMUX_PANE" {
  TMUX=/tmp/fake,1,0 TMUX_PANE=%1 CREW_ID=c1 run_launcher
  # All six set-window-option calls must include -t %1 as the second and third args.
  run grep -c 'set-window-option -t %1 ' "$STUB_LOG"
  [ "$output" = "6" ]
  # Six stamps plus the @crew_id clear — none untargeted.
  run grep -c 'set-window-option' "$STUB_LOG"
  [ "$output" = "7" ]
}

@test "side dash: launch opens it beside the pane and renders the roster without opening it" {
  mkdir -p "$XDG_CONFIG_HOME/dispatcher"
  printf '{"dashAutoOpen":true}\n' >"$XDG_CONFIG_HOME/dispatcher/settings.json"
  TMUX=/tmp/fake,1,0 TMUX_PANE=%1 CREW_ID=c1 run_launcher
  grep -qx -e '--side --detached %1' "$STUB_LOG"
  grep -qx 'roster-render --crew c1 --pane %1 --no-open --detach' "$STUB_LOG"
}

@test "side dash: dashPlacement float keeps today's launch, neither dash nor roster render" {
  mkdir -p "$XDG_CONFIG_HOME/dispatcher"
  printf '{"dashAutoOpen":true}\n' >"$XDG_CONFIG_HOME/dispatcher/settings.json"
  TMUX=/tmp/fake,1,0 TMUX_PANE=%1 CREW_ID=c1 DISPATCH_DASH_PLACEMENT=float run_launcher
  run ! grep -q -e '--detached' "$STUB_LOG"
  run ! grep -q '^roster-render ' "$STUB_LOG"
}

@test "side dash: dashAutoOpen false opens nothing at launch" {
  mkdir -p "$XDG_CONFIG_HOME/dispatcher"
  printf '{"dashAutoOpen":false}\n' >"$XDG_CONFIG_HOME/dispatcher/settings.json"
  TMUX=/tmp/fake,1,0 TMUX_PANE=%1 CREW_ID=c1 run_launcher
  run ! grep -q -e '--detached' "$STUB_LOG"
  run ! grep -q '^roster-render ' "$STUB_LOG"
}

@test "side dash: an explicit rosterDiagram.autoOpen true still opens the roster" {
  mkdir -p "$XDG_CONFIG_HOME/dispatcher"
  printf '{"dashAutoOpen":true,"rosterDiagram":{"autoOpen":true}}\n' >"$XDG_CONFIG_HOME/dispatcher/settings.json"
  TMUX=/tmp/fake,1,0 TMUX_PANE=%1 CREW_ID=c1 run_launcher
  grep -qx -e '--side --detached %1' "$STUB_LOG"
  grep -qx 'roster-render --crew c1 --pane %1 --detach' "$STUB_LOG"
}

@test "roster-render: a failing detach warns on stderr and the launch continues" {
  mkdir -p "$XDG_CONFIG_HOME/dispatcher"
  printf '{"dashAutoOpen":true}\n' >"$XDG_CONFIG_HOME/dispatcher/settings.json"
  cat >"$STUB_DIR/crew" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_LOG"
if [ "$1" = roster-render ]; then
  echo "crew: roster-render: renderer exited early: exit status 3: boom" >&2
  exit 1
fi
exit 0
EOF
  chmod +x "$STUB_DIR/crew"
  TMUX=/tmp/fake,1,0 TMUX_PANE=%1 CREW_ID=c1 run --separate-stderr run_launcher
  [ "$status" -eq 0 ]
  [[ "$stderr" == *"dispatcher: roster-render: crew: roster-render: renderer exited early: exit status 3: boom"* ]]
  [[ "$output" != *"roster-render:"* ]]
  grep -q '^roster-render ' "$STUB_LOG"
}

@test "roster-render: a failing detach with no stderr reports its exit code" {
  mkdir -p "$XDG_CONFIG_HOME/dispatcher"
  printf '{"dashAutoOpen":true}\n' >"$XDG_CONFIG_HOME/dispatcher/settings.json"
  cat >"$STUB_DIR/crew" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_LOG"
if [ "$1" = roster-render ]; then
  exit 7
fi
exit 0
EOF
  chmod +x "$STUB_DIR/crew"
  TMUX=/tmp/fake,1,0 TMUX_PANE=%1 CREW_ID=c1 run --separate-stderr run_launcher
  [ "$status" -eq 0 ]
  [[ "$stderr" == *"dispatcher: roster-render: exit 7"* ]]
  [[ "$output" != *"roster-render:"* ]]
}

@test "roster-render: a successful detach prints nothing, even with a non-fatal stderr warning" {
  mkdir -p "$XDG_CONFIG_HOME/dispatcher"
  printf '{"dashAutoOpen":true}\n' >"$XDG_CONFIG_HOME/dispatcher/settings.json"
  cat >"$STUB_DIR/crew" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_LOG"
if [ "$1" = roster-render ]; then
  echo "crew: roster-render: --pane '%1' is not this caller's pane — ignored" >&2
  echo "stdout noise"
fi
exit 0
EOF
  chmod +x "$STUB_DIR/crew"
  TMUX=/tmp/fake,1,0 TMUX_PANE=%1 CREW_ID=c1 run run_launcher
  [ "$status" -eq 0 ]
  [[ "$output" != *"roster-render:"* ]]
  [[ "$output" != *"stdout noise"* ]]
  grep -q '^roster-render ' "$STUB_LOG"
}

@test "registers and deregisters around the agent launch" {
  CREW_ID=c1 run_launcher
  # Match each call exactly. A bare `grep -c register` also matches
  # `deregister`, so a count of 2 could mean "registered twice, never
  # deregistered" — it would pass while the bus leaked stale entries.
  run grep -cx 'register [0-9][0-9]*' "$STUB_LOG"
  [ "$output" = "1" ]
  run grep -cx 'deregister' "$STUB_LOG"
  [ "$output" = "1" ]
}

@test "registers with a live pid whose liveness tracks the session" {
  # fish used $fish_pid; the port uses $$. Both must name a process that
  # outlives the agent launch, since crew's stale-reclaim keys on it.
  CREW_ID=c1 run_launcher
  pid="$(grep -x 'register [0-9][0-9]*' "$STUB_LOG" | awk '{print $2}')"
  [ -n "$pid" ]
  [ "$pid" -gt 0 ]
}

@test "survives a tmux without lazytmux's @reflow_bin" {
  # A missing reflow must not abort the launcher under `set -e`.
  TMUX=/tmp/fake,1,0 TMUX_PANE=%1 CREW_ID=c1 run run_launcher
  [ "$status" -eq 0 ]
}

@test "reflows through the path lazytmux stamps in @reflow_bin" {
  cat >"$STUB_DIR/tmux" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_LOG"
[ "$1" = show-option ] && echo "$STUB_DIR/reflow"
exit 0
EOF
  chmod +x "$STUB_DIR/tmux"
  cat >"$STUB_DIR/reflow" <<'EOF'
#!/usr/bin/env bash
printf 'reflow %s\n' "$*" >>"$STUB_LOG"
EOF
  chmod +x "$STUB_DIR/reflow"

  TMUX=/tmp/fake,1,0 TMUX_PANE=%1 CREW_ID=c1 run_launcher
  run grep -c '^reflow ' "$STUB_LOG"
  [ "$output" = "1" ]
}

# #303: a fake Nix store under $TEST_REPO/store; the scratch copy bakes the
# "new" build's projected protocol dir the way flake.nix's replaceStrings does.
_store_launcher() {
  STORE="$TEST_REPO/store"
  BAKED_PROTOCOLS="$STORE/h-new-protocols"
  _protocol_fixture "$BAKED_PROTOCOLS" new
  sed "s|@protocolDir@|$BAKED_PROTOCOLS|" "$LAUNCHER" >"$BATS_TEST_TMPDIR/launcher-store.sh"
  cat >"$STUB_DIR/claude" <<'EOF'
#!/usr/bin/env bash
printf 'claude env DISPATCHER_PROTOCOL_DIR=%s\n' "${DISPATCHER_PROTOCOL_DIR-UNSET}" >>"$STUB_LOG"
printf '%s\n' "$*" >>"$STUB_LOG"
EOF
  chmod +x "$STUB_DIR/claude"
}

@test "a stale store-path DISPATCHER_PROTOCOL_DIR is ignored and the launched session sees the baked dir" {
  _store_launcher
  export DISPATCHER_PROTOCOL_DIR="$STORE/h-old-source/adapters/core/protocols"
  _protocol_fixture "$DISPATCHER_PROTOCOL_DIR" old
  CREW_ID=c1 run bash -euo pipefail "$BATS_TEST_TMPDIR/launcher-store.sh"
  [ "$status" -eq 0 ]
  [[ "$output" == *"dispatcher: ignoring stale DISPATCHER_PROTOCOL_DIR"* ]]
  grep -qx "claude env DISPATCHER_PROTOCOL_DIR=$BAKED_PROTOCOLS" "$STUB_LOG"
  grep -qF -- "--append-system-prompt-file $BAKED_PROTOCOLS/DISPATCHER_PROTOCOL.claude.md" "$STUB_LOG"
}

# F54: a store path whose content matches the bake, and a checkout path
# outside the store, are both kept. STUB_LOG is truncated per row.
@test "a matching store dir and a checkout override are both kept" {
  begin_rows
  local row kind rel content
  while IFS='|' read -r row kind rel content; do
    [ -n "$row" ] || continue
    keep_row "$row" protocol_dir_kept_row "$kind" "$rel" "$content"
  done <<'ROWS'
store-match|store|h-cur-source/adapters/core/protocols|new
checkout-override|checkout|checkout/protocols|dev
ROWS
  finish_rows 2
}

# #375: the launcher resolves all four DISPATCHER_*_DIR and pins the resolved
# values into the launched session. Same fake-store trick as _store_launcher,
# but every placeholder is substituted and the stub logs all four env vars.
_log_dir_env_stub() {
  cat >"$STUB_DIR/claude" <<'EOF'
#!/usr/bin/env bash
printf 'claude env %s %s %s %s\n' \
  "${DISPATCHER_PROTOCOL_DIR-UNSET}" "${DISPATCHER_SKILLS_DIR-UNSET}" \
  "${DISPATCHER_REVIEWERS_DIR-UNSET}" "${DISPATCHER_CRITICS_DIR-UNSET}" >>"$STUB_LOG"
exit 0
EOF
  chmod +x "$STUB_DIR/claude"
}

_store_launcher_dirs() {
  STORE="$TEST_REPO/store"
  BAKED_PROTOCOLS="$STORE/h-new-protocols"
  BAKED_SKILLS="$STORE/h-new-skills"
  BAKED_REVIEWERS="$STORE/h-new-reviewers"
  BAKED_CRITICS="$STORE/h-new-critics"
  mkdir -p "$BAKED_SKILLS" "$BAKED_REVIEWERS" "$BAKED_CRITICS"
  _protocol_fixture "$BAKED_PROTOCOLS" new
  sed -e "s|@protocolDir@|$BAKED_PROTOCOLS|" \
    -e "s|@skillsDir@|$BAKED_SKILLS|" \
    -e "s|@reviewersDir@|$BAKED_REVIEWERS|" \
    -e "s|@criticsDir@|$BAKED_CRITICS|" \
    "$LAUNCHER" >"$BATS_TEST_TMPDIR/launcher-dirs.sh"
  _log_dir_env_stub
}

@test "a relative DISPATCHER_*_DIR override is refused before the orchestrator launches" {
  local var
  for var in DISPATCHER_SKILLS_DIR DISPATCHER_REVIEWERS_DIR DISPATCHER_CRITICS_DIR; do
    run env "$var=relative/dir" CREW_ID=c1 bash -euo pipefail "$LAUNCHER"
    [ "$status" -eq 1 ]
    [[ "$output" == *"dispatcher: $var must be an absolute path, got: relative/dir"* ]]
    run grep -q -- '--name' "$STUB_LOG" 2>/dev/null
    [ "$status" -ne 0 ]
  done
}

@test "the launcher pins every resolved DISPATCHER_*_DIR into the launched session" {
  _store_launcher_dirs
  unset DISPATCHER_PROTOCOL_DIR DISPATCHER_SKILLS_DIR DISPATCHER_REVIEWERS_DIR DISPATCHER_CRITICS_DIR
  CREW_ID=c1 run bash -euo pipefail "$BATS_TEST_TMPDIR/launcher-dirs.sh"
  [ "$status" -eq 0 ]
  grep -qx "claude env $BAKED_PROTOCOLS $BAKED_SKILLS $BAKED_REVIEWERS $BAKED_CRITICS" "$STUB_LOG"
}

@test "a stale store-path DISPATCHER_REVIEWERS_DIR is ignored and the launched session sees the baked dir" {
  _store_launcher_dirs
  unset DISPATCHER_PROTOCOL_DIR
  export DISPATCHER_REVIEWERS_DIR="$STORE/h-old-source/reviewers"
  mkdir -p "$DISPATCHER_REVIEWERS_DIR" "$BAKED_REVIEWERS"
  printf 'old\n' >"$DISPATCHER_REVIEWERS_DIR/old.md"
  printf 'new\n' >"$BAKED_REVIEWERS/go-reviewer.md"
  CREW_ID=c1 run bash -euo pipefail "$BATS_TEST_TMPDIR/launcher-dirs.sh"
  [ "$status" -eq 0 ]
  [[ "$output" == *"dispatcher: ignoring stale DISPATCHER_REVIEWERS_DIR"* ]]
  grep -qx "claude env $BAKED_PROTOCOLS $BAKED_SKILLS $BAKED_REVIEWERS $BAKED_CRITICS" "$STUB_LOG"
}

@test "a raw launcher leaves an unsubstituted resolved dir out of the launched session" {
  # The non-Nix dev loop runs the raw script, where @skillsDir@ is not a
  # directory; the launcher must drop the placeholder rather than export a
  # relative path the launched session would resolve in its own worktree.
  _log_dir_env_stub
  unset DISPATCHER_SKILLS_DIR DISPATCHER_REVIEWERS_DIR DISPATCHER_CRITICS_DIR
  CREW_ID=c1 run bash -euo pipefail "$LAUNCHER"
  [ "$status" -eq 0 ]
  grep -qx "claude env $DISPATCHER_PROTOCOL_DIR UNSET UNSET UNSET" "$STUB_LOG"
}

@test "a user-layer engine roster applies when the env roster is unset" {
  mkdir -p "$XDG_CONFIG_HOME/dispatcher"
  printf '{"engines":["claude","pi"]}\n' >"$XDG_CONFIG_HOME/dispatcher/settings.json"
  run run_launcher --agent codex
  [ "$status" -eq 1 ]
  [[ "$output" == *"--agent codex is not enabled here (enabled: claude pi)"* ]]
}

@test "the env roster outranks the user layer" {
  mkdir -p "$XDG_CONFIG_HOME/dispatcher"
  printf '{"engines":["claude","pi"]}\n' >"$XDG_CONFIG_HOME/dispatcher/settings.json"
  DISPATCH_ENGINES="claude codex pi" CREW_ID=c1 run run_launcher --agent codex
  [ "$status" -eq 0 ]
}

# #936: a fake store dir stands in for the launcher's pinned runtimeInputs bin —
# the dirs flake.nix bakes into @launcherRuntimePath@ and that writeShellApplication
# prepends to PATH. $PINNED_BIN goes first on PATH, so the launcher resolves
# `crew` there; $PROFILE_BIN is the later entry the launched engine must resolve
# instead.
_pinned_launcher() {
  PINNED_BIN="$TEST_REPO/store/h-pinned/bin"
  PROFILE_BIN="$TEST_REPO/profile/bin"
  mkdir -p "$PINNED_BIN" "$PROFILE_BIN"
  cat >"$PINNED_BIN/crew" <<'EOF'
#!/usr/bin/env bash
printf 'pinned crew %s\n' "$*" >>"$STUB_LOG"
exit 0
EOF
  cat >"$PROFILE_BIN/crew" <<'EOF'
#!/usr/bin/env bash
printf 'profile crew %s\n' "$*" >>"$STUB_LOG"
exit 0
EOF
  # The engine reports the crew IT resolves.
  cat >"$STUB_DIR/claude" <<'EOF'
#!/usr/bin/env bash
printf 'engine crew=%s\n' "$(command -v crew)" >>"$STUB_LOG"
printf 'engine PATH=%s\n' "$PATH" >>"$STUB_LOG"
exit 0
EOF
  chmod +x "$PINNED_BIN/crew" "$PROFILE_BIN/crew" "$STUB_DIR/claude"
  # setup()'s crew stub sits between the two dirs; dropped so the launcher's own
  # crew calls land on the pinned one and the engine's on the profile one.
  rm -f "$STUB_DIR/crew"
  export PATH="$PINNED_BIN:$STUB_DIR:$PROFILE_BIN:$PATH"
}

@test "the launched engine resolves crew through the profile, not the launcher's pinned store dir" {
  _pinned_launcher
  sed "s|@launcherRuntimePath@|$PINNED_BIN|" "$LAUNCHER" >"$BATS_TEST_TMPDIR/launcher-pinned.sh"
  CREW_ID=c1 run bash -euo pipefail "$BATS_TEST_TMPDIR/launcher-pinned.sh"
  [ "$status" -eq 0 ]
  grep -qx "engine crew=$PROFILE_BIN/crew" "$STUB_LOG"
  # register is the launcher's own call: it must still land on the pinned crew.
  grep -q '^pinned crew register' "$STUB_LOG"
}

@test "only the launcher's own dirs drop from the engine's PATH, and the rest keep their order" {
  _pinned_launcher
  local other="$TEST_REPO/store/h-other/bin" keep="$TEST_REPO/keep-me"
  mkdir -p "$other" "$keep"
  sed "s|@launcherRuntimePath@|$PINNED_BIN:$other|" "$LAUNCHER" >"$BATS_TEST_TMPDIR/launcher-two.sh"
  PATH="$PINNED_BIN:$keep:$other:$PINNED_BIN/extra:$STUB_DIR:$PROFILE_BIN:$PATH" \
    CREW_ID=c1 run bash -euo pipefail "$BATS_TEST_TMPDIR/launcher-two.sh"
  [ "$status" -eq 0 ]
  # $PINNED_BIN/extra shares a prefix but is not an entry: it stays, in place.
  grep -qF "engine PATH=$keep:$PINNED_BIN/extra:$STUB_DIR:$PROFILE_BIN:" "$STUB_LOG"
}

@test "an unsubstituted placeholder leaves the engine's PATH untouched" {
  _pinned_launcher
  CREW_ID=c1 run bash -euo pipefail "$LAUNCHER"
  [ "$status" -eq 0 ]
  grep -qF "engine PATH=$PINNED_BIN:$STUB_DIR:$PROFILE_BIN:" "$STUB_LOG"
  grep -qx "engine crew=$PINNED_BIN/crew" "$STUB_LOG"
}

# ---- #929: re-attach to this repo's live dispatcher ----------------------

# stub_crew_table <tsv> — a `crew` stub richer than setup()'s, which prints
# nothing (so `crew new` would return an empty id and `crew crews` no rows):
# `new` mints the fixed id c-minted, `crews` answers <tsv>, and every call is
# logged.
stub_crew_table() {
  printf '%s\n' "$1" >"$STUB_DIR/crews.tsv"
  cat >"$STUB_DIR/crew" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_LOG"
case "$1" in
new) echo c-minted ;;
crews) cat "$STUB_DIR/crews.tsv" ;;
esac
exit 0
EOF
  chmod +x "$STUB_DIR/crew"
}

# crews_tsv <row>… — the header, then one tab-joined row per argument, ending in
# the newline the launcher's `while read` needs to see the last row.
crews_tsv() {
  printf 'crew_id\tlast_event_s\tfirst_event_s\tworkers\tpid\talive\n'
  printf '%s\n' "$@"
}

# stub_tmux_panes <pane_id> <pane_pid> — a tmux whose `list-panes -a` answers
# exactly one pane, and that logs every call so switch-client is assertable.
stub_tmux_panes() {
  cat >"$STUB_DIR/tmux" <<EOF
#!/usr/bin/env bash
printf '%s\n' "\$*" >>"\$STUB_LOG"
case "\$1 \$2" in
"list-panes -a") printf '%s %s\n' '$1' '$2' ;;
esac
exit 0
EOF
  chmod +x "$STUB_DIR/tmux"
}

# stub_ps_parent <child> <parent> — the one ancestor edge the pane walk takes.
stub_ps_parent() {
  cat >"$STUB_DIR/ps" <<EOF
#!/usr/bin/env bash
case "\$*" in
"-o ppid= -p $1") printf '  %s\n' '$2' ;;
esac
exit 0
EOF
  chmod +x "$STUB_DIR/ps"
}

# stub_engine_env — an engine stub that logs the CREW_ID it was launched with.
stub_engine_env() {
  cat >"$STUB_DIR/claude" <<'EOF'
#!/usr/bin/env bash
printf 'claude env CREW_ID=%s\n' "${CREW_ID-UNSET}" >>"$STUB_LOG"
exit 0
EOF
  chmod +x "$STUB_DIR/claude"
}

@test "929: a live dispatcher in a pane gets the client and nothing is minted" {
  stub_crew_table "$(crews_tsv "$(printf 'c-live\t5\t5\t1\t4321\tyes')")"
  stub_tmux_panes '%7' 4321
  TMUX=/tmp/fake,1,0 TMUX_PANE=%1 run run_launcher
  [ "$status" -eq 0 ]
  out="$output"
  [[ "$out" == *"c-live"* && "$out" == *"%7"* ]]
  run grep -cx 'switch-client -t %7' "$STUB_LOG"
  [ "$output" = "1" ]
  # AC1: neither half of a mint may happen on the exit-0 switch path.
  run grep -cx new "$STUB_LOG"
  [ "$output" = "0" ]
  run grep -cx 'register [0-9][0-9]*' "$STUB_LOG"
  [ "$output" = "0" ]
}

@test "929: outside tmux a live dispatcher prints the crew and pane, starting nothing" {
  stub_crew_table "$(crews_tsv "$(printf 'c-live\t5\t5\t1\t4321\tyes')")"
  stub_tmux_panes '%7' 4321
  run run_launcher
  [ "$status" -eq 0 ]
  out="$output"
  [[ "$out" == *"c-live"* && "$out" == *"%7"* ]]
  run grep -c switch-client "$STUB_LOG"
  [ "$output" = "0" ]
  run grep -cx new "$STUB_LOG"
  [ "$output" = "0" ]
}

@test "929: task words with a live dispatcher refuse and name its pane" {
  stub_crew_table "$(crews_tsv "$(printf 'c-live\t5\t5\t1\t4321\tyes')")"
  stub_tmux_panes '%7' 4321
  TMUX=/tmp/fake,1,0 TMUX_PANE=%1 run run_launcher fix the flaky test
  [ "$status" -eq 1 ]
  out="$output"
  [[ "$out" == *"c-live"* && "$out" == *"%7"* ]]
  run grep -c switch-client "$STUB_LOG"
  [ "$output" = "0" ]
  run grep -cx new "$STUB_LOG"
  [ "$output" = "0" ]
}

@test "929: the pane is found through an ancestor pid" {
  stub_crew_table "$(crews_tsv "$(printf 'c-live\t5\t5\t1\t5000\tyes')")"
  stub_tmux_panes '%3' 4000
  stub_ps_parent 5000 4000
  TMUX=/tmp/fake,1,0 TMUX_PANE=%1 run run_launcher
  [ "$status" -eq 0 ]
  run grep -cx 'switch-client -t %3' "$STUB_LOG"
  [ "$output" = "1" ]
}

@test "929: dead crews are adopted by smallest last_event_s and registered" {
  stub_crew_table "$(crews_tsv "$(printf 'c-new\t5\t5\t0\t999\tno')" "$(printf 'c-old\t5000\t5000\t0\t998\tno')")"
  stub_engine_env
  run run_launcher
  [ "$status" -eq 0 ]
  out="$output"
  [[ "$out" == *"re-attached to crew c-new"* && "$out" == *"crew id: c-new"* ]]
  grep -qx 'claude env CREW_ID=c-new' "$STUB_LOG"
  run grep -cx new "$STUB_LOG"
  [ "$output" = "0" ]
  run grep -cx 'register [0-9][0-9]*' "$STUB_LOG"
  [ "$output" = "1" ]
}

@test "929: a live pid with no pane re-attaches, with the stderr note" {
  stub_crew_table "$(crews_tsv "$(printf 'c-live\t5\t5\t1\t4321\tyes')" "$(printf 'c-old\t5000\t5000\t0\t998\tno')")"
  stub_tmux_panes '%7' 111
  run run_launcher
  [ "$status" -eq 0 ]
  out="$output"
  [[ "$out" == *"4321 has no tmux pane"* ]]
  [[ "$out" == *"re-attached to crew c-live"* && "$out" == *"crew id: c-live"* ]]
  run grep -cx 'register [0-9][0-9]*' "$STUB_LOG"
  [ "$output" = "1" ]
  run grep -cx new "$STUB_LOG"
  [ "$output" = "0" ]
}

@test "929: --new mints even beside a live dispatcher's pane" {
  stub_crew_table "$(crews_tsv "$(printf 'c-live\t5\t5\t1\t4321\tyes')")"
  stub_tmux_panes '%7' 4321
  TMUX=/tmp/fake,1,0 TMUX_PANE=%1 run run_launcher --new
  [ "$status" -eq 0 ]
  out="$output"
  [[ "$out" == *"crew id: c-minted"* && "$out" == *"minted a NEW crew"* ]]
  run grep -cx new "$STUB_LOG"
  [ "$output" = "1" ]
  run grep -c switch-client "$STUB_LOG"
  [ "$output" = "0" ]
}

@test "929: --new with an exported CREW_ID is a usage error" {
  : >"$STUB_LOG"
  CREW_ID=c1 run run_launcher --new
  [ "$status" -eq 2 ]
  out="$output"
  [[ "$out" == *"--new cannot be combined with an exported CREW_ID"* ]]
  run grep -cx new "$STUB_LOG"
  [ "$output" = "0" ]
}

@test "929: no crews mints as today" {
  stub_crew_table "$(crews_tsv)"
  run run_launcher
  [ "$status" -eq 0 ]
  out="$output"
  [[ "$out" == *"crew id: c-minted"* ]]
  [[ "$out" != *"re-attached"* && "$out" != *"minted a NEW crew"* ]]
  run grep -cx new "$STUB_LOG"
  [ "$output" = "1" ]
}

@test "929: an exported CREW_ID never reads the crew table" {
  stub_crew_table "$(crews_tsv "$(printf 'c-live\t5\t5\t1\t4321\tyes')")"
  CREW_ID=c-existing run run_launcher
  [ "$status" -eq 0 ]
  run grep -c '^crews' "$STUB_LOG"
  [ "$output" = "0" ]
}

@test "929: the newest crew is adopted when the pane-less live one is not newest" {
  stub_crew_table "$(crews_tsv "$(printf 'c-fresh\t3\t3\t0\t998\tno')" "$(printf 'c-live\t500\t500\t1\t4321\tyes')")"
  run run_launcher
  [ "$status" -eq 0 ]
  out="$output"
  [[ "$out" == *"4321 has no tmux pane"* ]]
  [[ "$out" == *"re-attached to crew c-fresh"* && "$out" == *"crew id: c-fresh"* ]]
}

@test "929: a failed switch-client fails the launcher instead of claiming a switch" {
  stub_crew_table "$(crews_tsv "$(printf 'c-live\t5\t5\t1\t4321\tyes')")"
  cat >"$STUB_DIR/tmux" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_LOG"
case "$1 $2" in
"list-panes -a") printf '%%7 4321\n' ;;
"switch-client -t") exit 1 ;;
esac
exit 0
EOF
  chmod +x "$STUB_DIR/tmux"
  TMUX=/tmp/fake,1,0 TMUX_PANE=%1 run run_launcher
  [ "$status" -eq 1 ]
  [[ "$output" == *"could not switch the client to pane %7"* ]]
}

@test "929: a failing crew crews warns instead of minting in silence" {
  cat >"$STUB_DIR/crew" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_LOG"
case "$1" in
crews) exit 5 ;;
new) echo c-minted ;;
esac
exit 0
EOF
  chmod +x "$STUB_DIR/crew"
  run run_launcher
  [ "$status" -eq 0 ]
  out="$output"
  [[ "$out" == *"'crew crews' failed"* && "$out" == *"crew id: c-minted"* ]]
}

# The AC3 case a stub cannot show: `crew register` refuses a crew whose recorded
# pid is alive, so this row drives the real crew, the binary production runs.
@test "929: a live pid with no pane still launches when crew register refuses it" {
  local crew_bin="$CREW_GO_BIN"
  sleep 30 &
  live_pid=$!
  cat >"$STUB_DIR/crew" <<EOF
#!/usr/bin/env bash
printf '%s\n' "\$*" >>"\$STUB_LOG"
exec '$crew_bin' "\$@"
EOF
  chmod +x "$STUB_DIR/crew"
  CREW_ID=c-live "$crew_bin" register "$live_pid"
  run run_launcher
  [ "$status" -eq 0 ]
  out="$output"
  [[ "$out" == *"re-attached to crew c-live"* ]]
  [[ "$out" == *"crew adopt --force c-live"* ]]
  [[ "$out" == *"crew id: c-live"* ]]
}

# #1602: only crews homed in this repo are re-attach candidates. These rows
# drive the REAL crew; the foreign crew's pid is alive and its cwd is repo A.
_real_crew_stub() {
  cat >"$STUB_DIR/crew" <<EOF
#!/usr/bin/env bash
printf '%s\n' "\$*" >>"\$STUB_LOG"
exec '$CREW_GO_BIN' "\$@"
EOF
  chmod +x "$STUB_DIR/crew"
}

# _foreign_crew_in_repo_a <homed> — repo A holds a live, really registered
# crew c-foreign; repo B (cwd) gets its pid plus, when <homed> is 1, a home
# record naming A. Sets live_pid (killed by teardown) and REPO_A.
_foreign_crew_in_repo_a() {
  local homed=$1 b_dir a_common crews_dir
  b_dir=$(pwd)
  REPO_A="$BATS_TEST_TMPDIR/repo-a"
  mkdir -p "$REPO_A"
  git -C "$REPO_A" init -q -b main .
  cd "$REPO_A"
  sleep 60 &
  live_pid=$!
  export CREW_REAP_PROC_CMD="printf '%s\\t%s\\n' $live_pid '$REPO_A'"
  CREW_ID=c-foreign "$CREW_GO_BIN" register "$live_pid"
  a_common=$(git rev-parse --path-format=absolute --git-common-dir)
  cd "$b_dir"
  crews_dir="$(git rev-parse --path-format=absolute --git-common-dir)/crew"
  mkdir -p "$crews_dir/crews/c-foreign"
  printf '%s\n' "$live_pid" >"$crews_dir/crews/c-foreign/pid"
  [ "$homed" = 0 ] && return 0
  mkdir -p "$crews_dir/homes"
  printf '%s\n' "$a_common" >"$crews_dir/homes/c-foreign"
}

_assert_minted_not_reattached() {
  [ "$status" -eq 0 ]
  [[ "$output" != *"re-attached"* ]]
  run grep -c '^new' "$STUB_LOG"
  [ "$output" = "1" ]
  run grep -c 'switch-client' "$STUB_LOG"
  [ "$output" = "0" ]
  run grep -c '^adopt' "$STUB_LOG"
  [ "$output" = "0" ]
}

@test "1602: a live crew homed in another repo is not re-attached; a new crew is minted" {
  _real_crew_stub
  _foreign_crew_in_repo_a 1
  TMUX=/tmp/fake,1,0 TMUX_PANE=%1 run run_launcher
  _assert_minted_not_reattached
}

@test "1602: a legacy crew (no home record) whose pid runs in another repo is not re-attached" {
  _real_crew_stub
  _foreign_crew_in_repo_a 0
  TMUX=/tmp/fake,1,0 TMUX_PANE=%1 run run_launcher
  _assert_minted_not_reattached
}

@test "1602: a live crew registered in this repo still switches the client to its pane" {
  _real_crew_stub
  sleep 30 &
  live_pid=$!
  CREW_ID=c-local "$CREW_GO_BIN" register "$live_pid"
  stub_tmux_panes %7 "$live_pid"
  TMUX=/tmp/fake,1,0 TMUX_PANE=%1 run run_launcher
  [ "$status" -eq 0 ]
  [[ "$output" == *"crew c-local already has a live dispatcher in pane %7"* ]]
  run grep -c 'switch-client -t %7' "$STUB_LOG"
  [ "$output" = "1" ]
}

# A stub whose table differs with and without --home: the launcher must ask for
# the home view, so the foreign live row never reaches it.
_stub_home_filtered_table() { # <home-tsv>
  printf '%s\n' "$1" >"$STUB_DIR/crews.home.tsv"
  crews_tsv "$(printf 'c-foreign\t5\t5\t1\t4321\tyes')" "$(printf 'c-dead\t900\t900\t0\t998\tno')" >"$STUB_DIR/crews.tsv"
  cat >"$STUB_DIR/crew" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_LOG"
case "$1" in
new) echo c-minted ;;
crews)
  if [ "${2:-}" = --home ]; then cat "$STUB_DIR/crews.home.tsv"; else cat "$STUB_DIR/crews.tsv"; fi
  ;;
engine-cmd) exec "$CREW" "$@" ;;
esac
exit 0
EOF
  chmod +x "$STUB_DIR/crew"
}

@test "1602: the launcher reads 'crew crews --home', so a foreign live row mints" {
  _stub_home_filtered_table "$(crews_tsv)"
  stub_tmux_panes %7 4321
  TMUX=/tmp/fake,1,0 TMUX_PANE=%1 run run_launcher
  [ "$status" -eq 0 ]
  [[ "$output" != *"re-attached"* && "$output" == *"crew id: c-minted"* ]]
  grep -qx 'crews --home' "$STUB_LOG"
  run grep -c 'switch-client' "$STUB_LOG"
  [ "$output" = "0" ]
}

@test "1602: a dead home crew is still adopted when a foreign live crew exists" {
  _stub_home_filtered_table "$(crews_tsv "$(printf 'c-dead\t900\t900\t0\t998\tno')")"
  run run_launcher
  [ "$status" -eq 0 ]
  [[ "$output" == *"re-attached to crew c-dead"* && "$output" == *"crew id: c-dead"* ]]
}

@test "929: a register failure is not tolerated for a crew with no live pid" {
  stub_crew_table "$(crews_tsv "$(printf 'c-fresh\t3\t3\t0\t998\tno')" "$(printf 'c-live\t500\t500\t1\t4321\tyes')")"
  cat >"$STUB_DIR/crew" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_LOG"
case "$1" in
new) echo c-minted ;;
crews) cat "$STUB_DIR/crews.tsv" ;;
register)
  echo "crew: crew 'c-fresh' still has a live dispatcher (pid 998)" >&2
  exit 1
  ;;
esac
exit 0
EOF
  chmod +x "$STUB_DIR/crew"
  run run_launcher
  # The dead crew is adopted, so `crew register`'s refusal is a real failure and
  # the launcher dies on it rather than naming a takeover for the wrong crew.
  [ "$status" -ne 0 ]
  out="$output"
  [[ "$out" == *"re-attached to crew c-fresh"* ]]
  [[ "$out" != *"keeps its live dispatcher pid"* ]]
}

# ---- launcher crew lifecycle ----

_crew_dir() {
  echo "$(git rev-parse --path-format=absolute --git-common-dir)/crew/crews/$1"
}

_pidfile_log_path() {
  echo "$(git rev-parse --path-format=absolute --git-common-dir)/crew/pidfile.log"
}

# #929 moved the default off minting, so the notice is a --new confirmation:
# this row's one dead crew is what the launcher would have adopted instead.
@test "dispatcher: --new with other crews on disk prints the discovery notice" {
  stub_crew_table "$(crews_tsv "$(printf 'c-other\t5\t5\t1\t111\tno')")"
  run run_launcher --new
  [ "$status" -eq 0 ]
  [[ "$output" == *"minted a NEW crew"* ]]
  [[ "$output" == *"CREW_ID=<id> dispatcher"* ]]
}

# The nested launcher runs the REAL dispatcher.sh under a live "outer" dispatcher
# that owns c-live. Its `crew register $$` aborts it (errexit) before an agent
# launches and before it ever reaches its exit-time deregister, so the outer
# crew is untouched.
@test "dispatcher: a nested launcher inheriting a live CREW_ID aborts and keeps the crew" {
  printf '#!/usr/bin/env bash\nexec "$CREW" "$@"\n' >"$STUB_DIR/crew"
  chmod +x "$STUB_DIR/crew"
  export CREW LAUNCHER
  export CREW_LAYOUT=1 # pin the legacy layout the repo path below reads (phase 6 deletes it)
  run bash -c '
    echo $$ >"$BATS_TEST_TMPDIR/outer.pid"
    export CREW_ID=c-live
    crew register $$
    bash -euo pipefail "$LAUNCHER"
    echo $? >"$BATS_TEST_TMPDIR/rc"
    true'
  [ "$(cat "$BATS_TEST_TMPDIR/rc")" -ne 0 ]
  [[ "$output" == *"still has a live dispatcher"* ]]
  if grep -q -- --append-system-prompt-file "$STUB_LOG"; then return 1; fi
  [ "$(cat "$(_crew_dir c-live)/pid")" = "$(cat "$BATS_TEST_TMPDIR/outer.pid")" ]
}

# The counterpart to the nested test: a launcher that mints its own crew must
# have its exit-time `crew deregister` (PPID == the recorded launcher $$) remove
# it. Only the launcher's `crew id:` line is trusted for the id.
@test "dispatcher: a normal launcher exit deregisters the crew it minted" {
  printf '#!/usr/bin/env bash\nexec "$CREW" "$@"\n' >"$STUB_DIR/crew"
  chmod +x "$STUB_DIR/crew"
  export CREW
  export CREW_LAYOUT=1 # pin the legacy layout the repo path below reads (phase 6 deletes it)
  run run_launcher
  [ "$status" -eq 0 ]
  id="$(sed -n 's/^crew id: //p' <<<"$output")"
  [ -n "$id" ]
  [ ! -e "$(_crew_dir "$id")" ]
  run cat "$(_pidfile_log_path)"
  [[ "$output" == *"register ok crew=$id"* ]]
  [[ "$output" == *"deregister removed crew=$id"* ]]
}

# ---- #701: hand a crew off to a fresh dispatcher session ----

# stub_crew_handoff — a `crew` stub for the handoff paths. Every call is logged;
# `register <pid>` records the pid, and `crews` answers crew c1 alive under that
# pid once one is recorded, dead before. `roster` answers one blocked, one
# working and one done worker, and `inbox dispatcher:*` holds one question from
# the blocked worker. HANDOFF_ROSTER=fail makes `roster` exit 3;
# HANDOFF_INBOX=torn prints the question then exits 5, =fail exits 5 bare.
# `policy` prints $HANDOFF_POLICY; HANDOFF_POLICY=fail makes it exit 4;
# HANDOFF_POLICY_ERR is printed to its stderr.
stub_crew_handoff() {
  export HANDOFF_QUESTION='rebase feat/12-x onto main, or merge it?'
  cat >"$STUB_DIR/crew" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_LOG"
case "$1" in
new) echo c-minted ;;
register) printf '%s\n' "$2" >"$STUB_DIR/registered.pid" ;;
crews)
  printf 'crew_id\tlast_event_s\tfirst_event_s\tworkers\tpid\talive\n'
  if [ -s "$STUB_DIR/registered.pid" ]; then
    printf 'c1\t5\t5\t3\t%s\tyes\n' "$(cat "$STUB_DIR/registered.pid")"
  else
    printf 'c1\t5\t5\t3\t998\tno\n'
  fi
  ;;
roster)
  [ "${HANDOFF_ROSTER:-}" != fail ] || exit 3
  printf '%s\n' '[{"name":"fern","branch":"feat/12-x","state":"blocked"},{"name":"oak","branch":"feat/13-y","state":"working"},{"name":"ash","branch":"feat/14-z","state":"done"}]'
  ;;
policy)
  [ -z "${HANDOFF_POLICY_ERR:-}" ] || printf '%s\n' "$HANDOFF_POLICY_ERR" >&2
  [ "${HANDOFF_POLICY:-}" != fail ] || exit 4
  [ -z "${HANDOFF_POLICY:-}" ] || printf '%s\n' "$HANDOFF_POLICY"
  ;;
inbox)
  [ "${HANDOFF_INBOX:-}" != fail ] || exit 5
  case "$2" in
  dispatcher:*) printf '{"from":"worker:feat/12-x#s1","to":"%s","body":"%s"}\n' "$2" "$HANDOFF_QUESTION" ;;
  esac
  [ "${HANDOFF_INBOX:-}" != torn ] || exit 5
  ;;
esac
exit 0
EOF
  chmod +x "$STUB_DIR/crew"
}

# _engine_stub <bin> [first-launch body] — an engine stub that counts its
# launches in $STUB_DIR/launches and keeps each launch's argv (argv.N, one
# `ARG` line per word) and last word (last.N). Only the first launch runs the
# body; every later one exits 0, so a wrong relaunch shows as a count.
_engine_stub() {
  {
    cat <<'EOF'
#!/usr/bin/env bash
n=$(($(cat "$STUB_DIR/launches" 2>/dev/null || echo 0) + 1))
echo "$n" >"$STUB_DIR/launches"
printf 'ARG %s\n' "$@" >"$STUB_DIR/argv.$n"
printf '%s' "${@: -1}" >"$STUB_DIR/last.$n"
[ "$n" = 1 ] || exit 0
EOF
    printf '%s\n' "${2:-}"
  } >"$STUB_DIR/$1"
  chmod +x "$STUB_DIR/$1"
}

# The first session writes a note and hands off from inside itself, so the real
# chain is launcher → engine stub → inner launcher, walked with the real ps.
_handoff_body='printf "queue: #12 then #13\n" >"$HANDOFF_NOTE_SRC"
bash -euo pipefail "$LAUNCHER" --fresh --note "$HANDOFF_NOTE_SRC"'

_launches() { cat "$STUB_DIR/launches" 2>/dev/null || echo 0; }

_handoff_dir() {
  echo "$(git rev-parse --path-format=absolute --git-common-dir)/crew/handoff"
}

_mode() { stat -c %a "$1" 2>/dev/null || stat -f %Lp "$1"; }

_no_markers() { ! compgen -G "$HANDOFF/*.restart" >/dev/null; }

_handoff_setup() {
  umask 077
  stub_crew_handoff
  export LAUNCHER HANDOFF_NOTE_SRC="$BATS_TEST_TMPDIR/note.md"
  HANDOFF="$(_handoff_dir)"
}

@test "701: a session that runs --fresh is relaunched with the handoff prompt" {
  _handoff_setup
  _engine_stub claude "$_handoff_body"
  CREW_ID=c1 run --separate-stderr run_launcher
  [ "$status" -eq 0 ]
  cmp "$HANDOFF_NOTE_SRC" "$HANDOFF/c1.md"
  [ "$(_mode "$HANDOFF/c1.md")" = 600 ]
  [ "$(_mode "$HANDOFF")" = 700 ]
  [ "$(_launches)" = 2 ]
  prompt=$(cat "$STUB_DIR/last.2")
  [[ "$prompt" == *'"Hand off to a fresh session"'* ]]
  [[ "$prompt" == *"re-arm your bus lane"* && "$prompt" != *"only after step 5"* ]]
  [[ "$prompt" == *"blocked at launch: fern (feat/12-x)"* ]]
  [[ "$prompt" == *"$HANDOFF/c1.md"* ]]
  [[ "$prompt" == *"1 done"* ]]
  # Worker-written inbox bodies reach the human, never the prompt.
  if grep -qF -- "$HANDOFF_QUESTION" "$STUB_DIR"/argv.*; then return 1; fi
  [[ "$stderr" == *"blocked: fern (feat/12-x) asks: $HANDOFF_QUESTION"* ]]
  run grep -cx 'register [0-9][0-9]*' "$STUB_LOG"
  [ "$output" = 1 ]
  run grep -cx deregister "$STUB_LOG"
  [ "$output" = 1 ]
  _no_markers
}

@test "701: a pi session that runs --fresh is relaunched with the prompt last" {
  _handoff_setup
  _engine_stub pi "$_handoff_body"
  CREW_ID=c1 run --separate-stderr run_launcher --agent pi
  [ "$status" -eq 0 ]
  [ "$(_launches)" = 2 ]
  prompt=$(cat "$STUB_DIR/last.2")
  [[ "$prompt" == "Handoff: "* ]]
  [[ "$prompt" == *'"Hand off to a fresh session"'* && "$prompt" == *"$HANDOFF/c1.md"* ]]
  # pi's crew-lane extension re-arms its own lane: the prompt only checks it.
  [[ "$prompt" == *"your crew-lane extension re-arms its own lane"* && "$prompt" == *"crew stream --status --crew c1"* ]]
  # pi is recorded without a session id and has no queue to read, so the prompt
  # never asks the owner to resend.
  ! grep -qxF 'ARG --session-id' "$STUB_DIR/argv.1"
  [ "$(head -1 "$HANDOFF/c1.session")" = "pi -" ]
  [ "$(_mode "$HANDOFF/c1.session")" = 600 ]
  [[ "$prompt" != *"resend"* ]]
  _no_markers
}

@test "701: a fresh marker for another launcher is left alone: one launch" {
  _handoff_setup
  _engine_stub claude
  mkdir -p "$HANDOFF"
  # No launcher runs as pid 1, so this is never this launcher's marker.
  date +%s >"$HANDOFF/c1.1.restart"
  CREW_ID=c1 run run_launcher
  [ "$status" -eq 0 ]
  [ "$(_launches)" = 1 ]
  [ -e "$HANDOFF/c1.1.restart" ]
}

@test "701: an own marker 300s old is stale: one launch, marker deleted" {
  _handoff_setup
  # Written by the session itself, since only it knows the launcher's pid.
  _engine_stub claude 'mkdir -p "$DISPATCHER_HANDOFF_DIR"
echo "$(($(date +%s) - 300))" >"$DISPATCHER_HANDOFF_DIR/$CREW_ID.$DISPATCHER_LAUNCHER_PID.restart"'
  CREW_ID=c1 run run_launcher
  [ "$status" -eq 0 ]
  [ "$(_launches)" = 1 ]
  _no_markers
}

@test "701: a manual --fresh launches once with the stored note" {
  _handoff_setup
  _engine_stub claude
  mkdir -p "$HANDOFF"
  printf 'queue: #12\n' >"$HANDOFF/c1.md"
  CREW_ID=c1 run --separate-stderr run_launcher --fresh
  [ "$status" -eq 0 ]
  [ "$(_launches)" = 1 ]
  prompt=$(cat "$STUB_DIR/last.1")
  [[ "$prompt" == *'"Hand off to a fresh session"'* ]]
  [[ "$prompt" == *"blocked at launch: fern (feat/12-x)"* && "$prompt" == *"$HANDOFF/c1.md"* ]]
  [[ "$stderr" == *"blocked: fern (feat/12-x) asks: $HANDOFF_QUESTION"* ]]
  run grep -cx 'register [0-9][0-9]*' "$STUB_LOG"
  [ "$output" = 1 ]
}

@test "701: a manual --fresh --note stores the note before the launch" {
  _handoff_setup
  _engine_stub claude 'cp "$DISPATCHER_HANDOFF_DIR/$CREW_ID.md" "$STUB_DIR/note-at-launch"'
  printf 'queue: #13\n' >"$HANDOFF_NOTE_SRC"
  CREW_ID=c1 run run_launcher --fresh --note "$HANDOFF_NOTE_SRC"
  [ "$status" -eq 0 ]
  [ "$(_launches)" = 1 ]
  cmp "$HANDOFF_NOTE_SRC" "$HANDOFF/c1.md"
  cmp "$HANDOFF_NOTE_SRC" "$STUB_DIR/note-at-launch"
  [ "$(_mode "$HANDOFF/c1.md")" = 600 ]
  [[ "$(cat "$STUB_DIR/last.1")" == *"$HANDOFF/c1.md"* ]]
}

@test "701: a manual --fresh with no note refuses, naming the path" {
  _handoff_setup
  _engine_stub claude
  CREW_ID=c1 run run_launcher --fresh
  [ "$status" -eq 1 ]
  [[ "$output" == *"no handoff note for crew c1"* && "$output" == *"$HANDOFF/c1.md"* ]]
  [ "$(_launches)" = 0 ]
  run grep -c '^register ' "$STUB_LOG"
  [ "$output" = 0 ]
}

@test "701: a manual --fresh refuses while the crew's dispatcher is alive" {
  _handoff_setup
  _engine_stub claude
  mkdir -p "$HANDOFF"
  printf 'queue: #12\n' >"$HANDOFF/c1.md"
  echo 4321 >"$STUB_DIR/registered.pid"
  CREW_ID=c1 run run_launcher --fresh
  [ "$status" -eq 1 ]
  [[ "$output" == *"crew c1's dispatcher (pid 4321) is still live"* ]]
  [ "$(_launches)" = 0 ]
  run grep -c '^register ' "$STUB_LOG"
  [ "$output" = 0 ]
}

@test "701: a manual --fresh refuses a crew id that 'crew crews' does not list" {
  _handoff_setup
  _engine_stub claude
  mkdir -p "$HANDOFF"
  printf 'queue: #12\n' >"$HANDOFF/c9.md"
  CREW_ID=c9 run run_launcher --fresh
  [ "$status" -eq 1 ]
  [[ "$output" == *"crew c9 is not in 'crew crews'"* ]]
  [ "$(_launches)" = 0 ]
  run grep -c '^register ' "$STUB_LOG"
  [ "$output" = 0 ]
}

@test "701: a roster read that fails says so in the prompt" {
  _handoff_setup
  _engine_stub claude
  mkdir -p "$HANDOFF"
  printf 'queue\n' >"$HANDOFF/c1.md"
  HANDOFF_ROSTER=fail CREW_ID=c1 run run_launcher --fresh
  [ "$status" -eq 0 ]
  [[ "$(cat "$STUB_DIR/last.1")" == *"crew roster failed at launch"* ]]
}

@test "701: an inbox read that fails keeps its rows, and says so when it has none" {
  _handoff_setup
  _engine_stub claude
  mkdir -p "$HANDOFF"
  printf 'queue\n' >"$HANDOFF/c1.md"
  HANDOFF_INBOX=torn CREW_ID=c1 run --separate-stderr run_launcher --fresh
  [ "$status" -eq 0 ]
  [[ "$stderr" == *"blocked: fern (feat/12-x) asks: $HANDOFF_QUESTION"* ]]
  # The first launch registered c1 alive; the second needs it dead again.
  rm "$STUB_DIR/registered.pid"
  HANDOFF_INBOX=fail CREW_ID=c1 run --separate-stderr run_launcher --fresh
  [ "$status" -eq 0 ]
  [[ "$stderr" == *"blocked: fern (feat/12-x) asks: (inbox read failed — run crew inbox dispatcher:c1)"* ]]
  [[ "$stderr" != *"no question on the bus"* ]]
}

# Every refusal fires before the first stub call, so an empty log means nothing
# launched, minted or registered.
_fresh_refusal_row() { # want-status message args...
  local want=$1 msg=$2
  shift 2
  : >"$STUB_LOG"
  run run_launcher "$@"
  [ "$status" -eq "$want" ]
  [[ "$output" == *"$msg"* ]]
  [ ! -s "$STUB_LOG" ]
}

@test "701: --fresh refuses bad combinations and notes, launching nothing" {
  : >"$BATS_TEST_TMPDIR/empty.md"
  head -c 65537 /dev/zero | tr '\0' x >"$BATS_TEST_TMPDIR/big.md"
  printf 'queue\n' >"$BATS_TEST_TMPDIR/ok.md"
  begin_rows
  keep_row new _fresh_refusal_row 2 "cannot be combined with --new" --fresh --new
  keep_row task _fresh_refusal_row 2 "--fresh takes no task words" --fresh fix the test
  keep_row codex _fresh_refusal_row 2 "--fresh is claude and pi only" --fresh --agent codex
  keep_row cursor _fresh_refusal_row 2 "--fresh is claude and pi only" --fresh --agent cursor
  keep_row note-alone _fresh_refusal_row 2 "--note only goes with --fresh" --note "$BATS_TEST_TMPDIR/ok.md"
  keep_row empty-note _fresh_refusal_row 1 "is not a readable, non-empty file" --fresh --note "$BATS_TEST_TMPDIR/empty.md"
  keep_row big-note _fresh_refusal_row 1 "is over 65536 bytes" --fresh --note "$BATS_TEST_TMPDIR/big.md"
  finish_rows 7
}

@test "701: an inner --fresh whose launcher pid is no ancestor refuses and kills nothing" {
  _handoff_setup
  printf 'queue\n' >"$HANDOFF_NOTE_SRC"
  sleep 30 &
  live_pid=$!
  DISPATCHER_LAUNCHER_PID=$live_pid DISPATCHER_HANDOFF_DIR=$HANDOFF DISPATCHER_HANDOFF_CREW=c1 CREW_ID=c1 \
    run run_launcher --fresh --note "$HANDOFF_NOTE_SRC"
  [ "$status" -eq 1 ]
  [[ "$output" == *"DISPATCHER_LAUNCHER_PID=$live_pid is not an ancestor"* ]]
  kill -0 "$live_pid"
  _no_markers
  [ ! -e "$HANDOFF/c1.md" ]
  kill "$live_pid"
  wait "$live_pid" || true
  live_pid=""
}

@test "701: an engine that ignores SIGTERM is killed after ~10s and relaunched" {
  _handoff_setup
  # The subshell outlives the KILLed engine to record the inner call's exit, and
  # holds run's stdout open until it has.
  _engine_stub claude 'trap "" TERM
printf "queue\n" >"$HANDOFF_NOTE_SRC"
(
  rc=0
  bash -euo pipefail "$LAUNCHER" --fresh --note "$HANDOFF_NOTE_SRC" 2>"$STUB_DIR/inner.err" || rc=$?
  echo "$rc" >"$STUB_DIR/inner.rc"
)'
  start=$SECONDS
  CREW_ID=c1 run run_launcher
  elapsed=$((SECONDS - start))
  [ "$status" -eq 0 ]
  [ "$(cat "$STUB_DIR/inner.rc")" = 0 ]
  [[ "$(cat "$STUB_DIR/inner.err")" != *"handoff failed"* ]]
  # The upper bound only guards against a hang: relaunch start-up grows under shard load.
  [ "$elapsed" -ge 9 ] && [ "$elapsed" -lt 45 ]
  [ "$(_launches)" = 2 ]
  [[ "$(cat "$STUB_DIR/last.2")" == "Handoff: "* ]]
  _no_markers
}

@test "701: an inner --fresh for another crew refuses and ends nothing" {
  _handoff_setup
  _engine_stub claude 'printf "queue\n" >"$HANDOFF_NOTE_SRC"
rc=0
CREW_ID=c2 bash -euo pipefail "$LAUNCHER" --fresh --note "$HANDOFF_NOTE_SRC" 2>"$STUB_DIR/inner.err" || rc=$?
echo "$rc" >"$STUB_DIR/inner.rc"'
  CREW_ID=c1 run run_launcher
  [ "$status" -eq 0 ]
  [ "$(cat "$STUB_DIR/inner.rc")" = 1 ]
  [[ "$(cat "$STUB_DIR/inner.err")" == *"CREW_ID=c2 is not the crew this session's launcher runs"* ]]
  [ "$(_launches)" = 1 ]
  _no_markers
  [ ! -e "$HANDOFF/c2.md" ]
}

@test "701: an inner --fresh refuses launcher pid 1 before walking the chain" {
  _handoff_setup
  printf 'queue\n' >"$HANDOFF_NOTE_SRC"
  DISPATCHER_LAUNCHER_PID=1 DISPATCHER_HANDOFF_DIR=$HANDOFF DISPATCHER_HANDOFF_CREW=c1 CREW_ID=c1 \
    run run_launcher --fresh --note "$HANDOFF_NOTE_SRC"
  [ "$status" -eq 1 ]
  [[ "$output" == *"DISPATCHER_LAUNCHER_PID=1 is not a launcher pid"* ]]
  _no_markers
  [ ! -e "$HANDOFF/c1.md" ]
}

@test "701: an inner --fresh refuses an ancestor that is not a dispatcher launcher" {
  _handoff_setup
  printf 'queue\n' >"$HANDOFF_NOTE_SRC"
  export DISPATCHER_HANDOFF_DIR=$HANDOFF DISPATCHER_HANDOFF_CREW=c1 CREW_ID=c1
  # The target is this bash, whose args are its script text, with no lowercase
  # "dispatcher". Its child is the launcher itself, so a pass would TERM it (143).
  run bash -c 'DISPATCHER_LAUNCHER_PID=$$ bash -euo pipefail "$LAUNCHER" --fresh --note "$HANDOFF_NOTE_SRC"; echo "rc=$?"'
  [[ "$output" == *"is an ancestor but not a dispatcher launcher"* ]]
  [[ "$output" == *"rc=1"* ]]
  _no_markers
  [ ! -e "$HANDOFF/c1.md" ]
}

@test "701: an inner --fresh refuses an engine pid whose args name the dispatcher" {
  _handoff_setup
  printf 'queue\n' >"$HANDOFF_NOTE_SRC"
  export DISPATCHER_HANDOFF_DIR=$HANDOFF DISPATCHER_HANDOFF_CREW=c1 CREW_ID=c1
  # A bash copy named like an engine: comm is not bash, and its -c text carries
  # "dispatcher" the way `--name "dispatcher · …"` does.
  cp "$(command -v bash)" "$STUB_DIR/fakeengine"
  run "$STUB_DIR/fakeengine" -c '# dispatcher
DISPATCHER_LAUNCHER_PID=$$ bash -euo pipefail "$LAUNCHER" --fresh --note "$HANDOFF_NOTE_SRC"; echo "rc=$?"'
  [[ "$output" == *"is an ancestor but not a dispatcher launcher"* ]]
  [[ "$output" == *"rc=1"* ]]
  _no_markers
  [ ! -e "$HANDOFF/c1.md" ]
}

@test "701: an inner --fresh accepts a launcher whose comm is its script name" {
  _handoff_setup
  printf 'queue\n' >"$HANDOFF_NOTE_SRC"
  export DISPATCHER_HANDOFF_DIR=$HANDOFF DISPATCHER_HANDOFF_CREW=c1 CREW_ID=c1
  # Linux names a shebang script's process after the script, not bash.
  printf '#!%s\nDISPATCHER_LAUNCHER_PID=$$ bash -euo pipefail "$LAUNCHER" --fresh --note "$HANDOFF_NOTE_SRC"\n' "$(command -v bash)" >"$STUB_DIR/dispatcher"
  chmod +x "$STUB_DIR/dispatcher"
  run "$STUB_DIR/dispatcher"
  [[ "$output" != *"not a dispatcher launcher"* ]]
}

@test "701: --fresh refuses a note that is group- or world-readable" {
  printf 'queue\n' >"$BATS_TEST_TMPDIR/open.md"
  chmod 644 "$BATS_TEST_TMPDIR/open.md"
  _fresh_refusal_row 1 "is mode 644" --fresh --note "$BATS_TEST_TMPDIR/open.md"
  [[ "$output" == *"mktemp"* && "$output" == *"chmod 600"* ]]
  chmod 600 "$BATS_TEST_TMPDIR/open.md"
  run run_launcher --fresh --note "$BATS_TEST_TMPDIR/open.md"
  [[ "$output" != *"is mode"* ]]
}

@test "701: codex, cursor, and agy launch without the handoff pair, even when inherited" {
  _handoff_setup
  local bin
  for bin in claude codex cursor-agent agy; do
    cat >"$STUB_DIR/$bin" <<EOF
#!/usr/bin/env bash
printf '$bin LPID=%s HDIR=%s HCREW=%s\n' "\${DISPATCHER_LAUNCHER_PID-UNSET}" "\${DISPATCHER_HANDOFF_DIR-UNSET}" "\${DISPATCHER_HANDOFF_CREW-UNSET}" >>"\$STUB_LOG"
EOF
    chmod +x "$STUB_DIR/$bin"
  done
  export DISPATCHER_LAUNCHER_PID=4242 DISPATCHER_HANDOFF_DIR=/tmp/inherited DISPATCHER_HANDOFF_CREW=c9
  CREW_ID=c1 run_launcher --agent codex
  CREW_ID=c1 run_launcher --agent cursor
  CREW_ID=c1 run_launcher --agent agy
  grep -qx 'codex LPID=UNSET HDIR=UNSET HCREW=UNSET' "$STUB_LOG"
  grep -qx 'cursor-agent LPID=UNSET HDIR=UNSET HCREW=UNSET' "$STUB_LOG"
  grep -qx 'agy LPID=UNSET HDIR=UNSET HCREW=UNSET' "$STUB_LOG"
  # Control: claude gets this launcher's own pair in place of the inherited one.
  : >"$STUB_LOG"
  rm -f "$STUB_DIR/registered.pid"
  CREW_ID=c1 run_launcher
  grep -qx "claude LPID=$(cat "$STUB_DIR/registered.pid") HDIR=$HANDOFF HCREW=c1" "$STUB_LOG"
}

@test "2009: only a claude dispatcher gets the handoff warn threshold, from the setting, over an inherited value" {
  _handoff_setup
  local bin
  for bin in claude pi codex; do
    cat >"$STUB_DIR/$bin" <<EOF
#!/usr/bin/env bash
printf '$bin WARN=%s\n' "\${DISPATCHER_HANDOFF_WARN_TOKENS-UNSET}" >>"\$STUB_LOG"
EOF
    chmod +x "$STUB_DIR/$bin"
  done
  export DISPATCHER_HANDOFF_WARN_TOKENS=1
  CREW_ID=c1 run_launcher
  CREW_ID=c1 run_launcher --agent pi
  CREW_ID=c1 run_launcher --agent codex
  grep -qx 'claude WARN=300000' "$STUB_LOG"
  grep -qx 'pi WARN=UNSET' "$STUB_LOG"
  grep -qx 'codex WARN=UNSET' "$STUB_LOG"
  printf '{"handoffWarnTokens":250000}\n' >"$XDG_CONFIG_HOME/dispatcher/settings.json"
  : >"$STUB_LOG"
  CREW_ID=c1 run_launcher
  grep -qx 'claude WARN=250000' "$STUB_LOG"
}

@test "701: the section the handoff prompt cites exists in the protocol and both renders" {
  _handoff_setup
  _engine_stub claude
  mkdir -p "$HANDOFF"
  printf 'queue\n' >"$HANDOFF/c1.md"
  CREW_ID=c1 run run_launcher --fresh
  [ "$status" -eq 0 ]
  prompt=$(cat "$STUB_DIR/last.1")
  [[ "$prompt" =~ DISPATCHER_PROTOCOL\.md\ \"([^\"]+)\"\ →\ \"([^\"]+)\" ]]
  section=${BASH_REMATCH[1]}
  para=${BASH_REMATCH[2]}
  [ "$section" = "Hand off to a fresh session" ]
  local f
  for f in DISPATCHER_PROTOCOL.md DISPATCHER_PROTOCOL.claude.md DISPATCHER_PROTOCOL.pi.md; do
    awk -v h="## $section" -v p="**$para**" '
      $0 == h { s = 1; next }
      s && /^## / { s = 0 }
      s && index($0, p) == 1 { found = 1 }
      END { exit !found }' "$BATS_TEST_DIRNAME/../adapters/core/protocols/$f" || {
      echo "$f has no '$para' paragraph under '## $section'" >&2
      return 1
    }
  done
}

# ---- #1420: relaunch a dead crew -------------------------------------------

# _real_crew_logged — the real crew behind a stub that logs each call first.
_real_crew_logged() {
  cat >"$STUB_DIR/crew" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_LOG"
exec "$CREW" "$@"
EOF
  chmod +x "$STUB_DIR/crew"
  export CREW
}

# _launch_record_stub <bin> — an engine that copies its crew's launch record.
_launch_record_stub() {
  cat >"$STUB_DIR/$1" <<'EOF'
#!/usr/bin/env bash
cp -- "$(git rev-parse --path-format=absolute --git-common-dir)/crew/crews/$CREW_ID/launch" "$STUB_DIR/launch.json"
EOF
  chmod +x "$STUB_DIR/$1"
}

# _launch_record_l2_stub <bin> — an engine that copies its layout-2 crew's
# launch record, which lives in the crew's own dir under the state root.
_launch_record_l2_stub() {
  cat >"$STUB_DIR/$1" <<'EOF'
#!/usr/bin/env bash
dir="$("$CREW" where --dir --crew "$CREW_ID")"
cp -- "$dir/launch" "$STUB_DIR/launch.json"
EOF
  chmod +x "$STUB_DIR/$1"
}

_launch_record_row() { # want-json launcher-args...
  local want=$1
  shift
  rm -f "$STUB_DIR/launch.json"
  CREW_ID=c1 run_launcher "$@"
  [ "$(jq -cS . "$STUB_DIR/launch.json")" = "$(jq -cS . <<<"$want")" ]
  [ ! -e "$(_crew_dir c1)" ]
}

@test "1420: the launcher records its resolved launch, and a normal exit removes it" {
  _real_crew_logged
  export CREW_LAYOUT=1 # pin the legacy layout the repo path below reads (phase 6 deletes it)
  _launch_record_stub claude
  _launch_record_stub cursor-agent
  begin_rows
  keep_row flags _launch_record_row '{"agent":"claude","model":"sonnet","effort":"max","autocompact":"200000"}' \
    --agent claude --model sonnet --effort max --autocompact 200000
  keep_row defaults _launch_record_row '{"agent":"claude","model":"opus","effort":"high","autocompact":"400000"}'
  keep_row grok _launch_record_row '{"agent":"grok","model":"kimi-k3-high","effort":"","autocompact":"auto"}' --agent cursor
  finish_rows 3
}

@test "1420: an engine killed by a signal leaves the crew registered for a relaunch" {
  _real_crew_logged
  export CREW_LAYOUT=1 # pin the legacy layout the repo path below reads (phase 6 deletes it)
  _engine_stub claude 'kill -KILL $$'
  CREW_ID=c1 run --separate-stderr run_launcher
  [ "$status" -eq 137 ]
  [ "$(_launches)" = 1 ]
  [ -s "$(_crew_dir c1)/pid" ]
  [ -s "$(_crew_dir c1)/launch" ]
  if grep -qx deregister "$STUB_LOG"; then return 1; fi
  [[ "$stderr" == *"dispatcher --relaunch c1"* ]]
}

@test "1420: an engine exiting 130 (a Ctrl-C quit) deregisters like a normal exit" {
  _real_crew_logged
  export CREW_LAYOUT=1 # pin the legacy layout the repo path below reads (phase 6 deletes it)
  _engine_stub claude 'exit 130'
  CREW_ID=c1 run run_launcher
  [ "$status" -eq 130 ]
  grep -qx deregister "$STUB_LOG"
  [ ! -e "$(_crew_dir c1)" ]
}

@test "1747: the launcher records its launch in the layout-2 crew dir" {
  _real_crew_logged
  _launch_record_l2_stub claude
  CREW_ID=c-l2rec run_launcher
  [ "$(jq -rS '.agent, .model' "$STUB_DIR/launch.json")" = "$(printf 'claude\nopus')" ]
  [ -d "$XDG_STATE_HOME/crew/crews/c-l2rec" ]
  [ ! -e "$(_crew_dir c-l2rec)" ]
}

# ---- #2220: the protocol identity and the hand-off on a protocol change ----

# _protocol_record_stub <bin> — an engine that copies its layout-2 crew's
# protocol and launch records and the hand-off entry it was given.
_protocol_record_stub() {
  cat >"$STUB_DIR/$1" <<'STUB'
#!/usr/bin/env bash
dir="$("$CREW" where --dir --crew "$CREW_ID")"
cp -- "$dir/protocol" "$STUB_DIR/protocol.json" || true
cp -- "$dir/launch" "$STUB_DIR/launch.json"
printf '%s\n' "${DISPATCHER_PROTOCOL_ENTRY-UNSET}" >"$STUB_DIR/entry.env"
STUB
  chmod +x "$STUB_DIR/$1"
}

_sha_of() { sha256sum -- "$1" | cut -d' ' -f1; }

@test "2220: --protocol-id prints the launch text's sha256 and the dir, and launches nothing" {
  printf 'super add-on\n' >"$DISPATCHER_PROTOCOL_DIR/SUPER_AGENT.claude.md"
  run --separate-stderr run_launcher --protocol-id --agent claude
  [ "$status" -eq 0 ]
  [ "$output" = "$(printf '%s\t%s' "$(_sha_of "$DISPATCHER_PROTOCOL_DIR/DISPATCHER_PROTOCOL.claude.md")" "$DISPATCHER_PROTOCOL_DIR")" ]
  run --separate-stderr run_launcher --protocol-id --agent codex
  [ "$output" = "$(printf '%s\t%s' "$(_sha_of "$DISPATCHER_PROTOCOL_DIR/DISPATCHER_PROTOCOL.md")" "$DISPATCHER_PROTOCOL_DIR")" ]
  # --super is answered from inside a repo too: nothing cds or refuses first.
  run --separate-stderr run_launcher --protocol-id --agent claude --super
  [ "$status" -eq 0 ]
  want=$({
    cat "$DISPATCHER_PROTOCOL_DIR/DISPATCHER_PROTOCOL.claude.md"
    echo
    cat "$DISPATCHER_PROTOCOL_DIR/SUPER_AGENT.claude.md"
  } | sha256sum | cut -d' ' -f1)
  [ "$output" = "$(printf '%s\t%s' "$want" "$DISPATCHER_PROTOCOL_DIR")" ]
  [ ! -s "$STUB_LOG" ]
  rm "$DISPATCHER_PROTOCOL_DIR/DISPATCHER_PROTOCOL.claude.md"
  run --separate-stderr run_launcher --protocol-id --agent claude
  [ "$status" -eq 1 ]
  [ -z "$output" ]
  [[ "$stderr" == *"missing protocol file"* ]]
}

@test "2220: the launch records the protocol identity, off under a dir override" {
  _real_crew_logged
  _protocol_record_stub claude
  CREW_ID=c-pr run_launcher
  [ "$(jq -cS . "$STUB_DIR/protocol.json")" = "$(jq -cnS --arg id "$(_sha_of "$DISPATCHER_PROTOCOL_DIR/DISPATCHER_PROTOCOL.claude.md")" --arg e "$STUB_DIR/dispatcher" \
    '{id: $id, agent: "claude", super: false, entry: $e, reload: false, why: "protocol dir override"}')" ]
  [ "$(cat "$STUB_DIR/entry.env")" = UNSET ]
  [ "$(jq -c 'has("protocol_reload")' "$STUB_DIR/launch.json")" = false ]
}

@test "2220: a --super launch records super and the id of the composed text" {
  _super_setup
  _protocol_record_stub claude
  CREW_ID=c-sp run --separate-stderr run_launcher --super
  [ "$status" -eq 0 ]
  want=$({
    cat "$DISPATCHER_PROTOCOL_DIR/DISPATCHER_PROTOCOL.claude.md"
    echo
    cat "$SUPER_RENDERS/SUPER_AGENT.claude.md"
  } | sha256sum | cut -d' ' -f1)
  [ "$(jq -r '.id' "$STUB_DIR/protocol.json")" = "$want" ]
  [ "$(jq -r '.super' "$STUB_DIR/protocol.json")" = true ]
}

@test "2220: an installed launcher records reload on and hands the engine its entry" {
  _real_crew_logged
  _store_launcher
  unset DISPATCHER_PROTOCOL_DIR
  _protocol_record_stub claude
  CREW_ID=c-pr run bash -euo pipefail "$BATS_TEST_TMPDIR/launcher-store.sh"
  [ "$status" -eq 0 ]
  [ "$(jq -cS . "$STUB_DIR/protocol.json")" = "$(jq -cnS --arg id "$(_sha_of "$BAKED_PROTOCOLS/DISPATCHER_PROTOCOL.claude.md")" --arg e "$STUB_DIR/dispatcher" \
    '{id: $id, agent: "claude", super: false, entry: $e, reload: true}')" ]
  [ "$(cat "$STUB_DIR/entry.env")" = "$STUB_DIR/dispatcher" ]
  [ "$(jq -c 'has("protocol_reload")' "$STUB_DIR/launch.json")" = false ]
}

@test "2220: --no-protocol-reload records why, withholds the entry and rides the launch record" {
  _real_crew_logged
  _store_launcher
  unset DISPATCHER_PROTOCOL_DIR
  _protocol_record_stub claude
  CREW_ID=c-pr run bash -euo pipefail "$BATS_TEST_TMPDIR/launcher-store.sh" --no-protocol-reload
  [ "$status" -eq 0 ]
  [ "$(jq -c '[.reload, .why]' "$STUB_DIR/protocol.json")" = '[false,"--no-protocol-reload"]' ]
  [ "$(cat "$STUB_DIR/entry.env")" = UNSET ]
  [ "$(jq -c .protocol_reload "$STUB_DIR/launch.json")" = false ]
}

@test "2220: --no-protocol-reload is refused beside --spawn and --relaunch" {
  run run_launcher --spawn "$TEST_REPO" --no-protocol-reload
  [ "$status" -eq 2 ]
  [[ "$output" == *"--spawn takes no other flags"* ]]
  run run_launcher --relaunch c1 --no-protocol-reload
  [ "$status" -eq 2 ]
  [[ "$output" == *"--relaunch takes no other flags"* ]]
}

@test "2220: the crash-restore argv keeps --no-protocol-reload only when it is off" {
  eval "$(sed -n '/^_relaunch_argv() {/,/^}/p' "$LAUNCHER")"
  CREW_ID=c1
  _relaunch_argv claude opus high auto 0 1
  [[ " ${relaunch_cmd[*]} " != *" --no-protocol-reload "* ]]
  _relaunch_argv claude opus high auto 1 0
  [[ " ${relaunch_cmd[*]} " == *" --super --no-protocol-reload"* ]]
}

@test "2220: a hand-off relaunch re-resolves the protocol dir from the installed entry" {
  _handoff_setup
  _store_launcher
  # The inner --fresh accepts an ancestor launcher whose args name the dispatcher.
  cp "$BATS_TEST_TMPDIR/launcher-store.sh" "$BATS_TEST_TMPDIR/dispatcher-store.sh"
  unset DISPATCHER_PROTOCOL_DIR
  NEW_PROTOCOLS="$BATS_TEST_TMPDIR/h-newer-protocols"
  _protocol_fixture "$NEW_PROTOCOLS" newer
  cat >"$STUB_DIR/dispatcher" <<STUB
#!/usr/bin/env bash
case "\$1" in
--protocol-id)
  printf 'dir=%s\n' "\${DISPATCHER_PROTOCOL_DIR-UNSET}" >>"\$STUB_LOG"
  printf '%s\t%s\n' "$(_sha_of "$NEW_PROTOCOLS/DISPATCHER_PROTOCOL.claude.md")" "$NEW_PROTOCOLS"
  ;;
esac
STUB
  chmod +x "$STUB_DIR/dispatcher"
  _engine_stub claude "$_handoff_body"
  CREW_ID=c1 run --separate-stderr bash -euo pipefail "$BATS_TEST_TMPDIR/dispatcher-store.sh"
  [ "$status" -eq 0 ]
  [ "$(_launches)" = 2 ]
  grep -qxF "ARG $BAKED_PROTOCOLS/DISPATCHER_PROTOCOL.claude.md" "$STUB_DIR/argv.1"
  grep -qxF "ARG $NEW_PROTOCOLS/DISPATCHER_PROTOCOL.claude.md" "$STUB_DIR/argv.2"
  grep -qx 'dir=UNSET' "$STUB_LOG"
  [ "$(jq -r .id "$(_crew_dir c1)/protocol")" = "$(_sha_of "$NEW_PROTOCOLS/DISPATCHER_PROTOCOL.claude.md")" ]
}

@test "2220: a hand-off relaunch keeps the current protocol when the entry predates --protocol-id" {
  _handoff_setup
  _store_launcher
  # The inner --fresh accepts an ancestor launcher whose args name the dispatcher.
  cp "$BATS_TEST_TMPDIR/launcher-store.sh" "$BATS_TEST_TMPDIR/dispatcher-store.sh"
  unset DISPATCHER_PROTOCOL_DIR
  printf '#!/usr/bin/env bash\nexit 0\n' >"$STUB_DIR/dispatcher"
  _engine_stub claude "$_handoff_body"
  CREW_ID=c1 run --separate-stderr bash -euo pipefail "$BATS_TEST_TMPDIR/dispatcher-store.sh"
  [ "$status" -eq 0 ]
  [ "$(_launches)" = 2 ]
  grep -qxF "ARG $BAKED_PROTOCOLS/DISPATCHER_PROTOCOL.claude.md" "$STUB_DIR/argv.2"
  [[ "$stderr" == *"predates --protocol-id"* ]]
}

@test "2220: an installed launcher under a checkout protocol dir records the override" {
  _real_crew_logged
  _store_launcher
  _protocol_fixture "$BATS_TEST_TMPDIR/checkout-protocols" checkout
  export DISPATCHER_PROTOCOL_DIR="$BATS_TEST_TMPDIR/checkout-protocols"
  _protocol_record_stub claude
  CREW_ID=c-pr run bash -euo pipefail "$BATS_TEST_TMPDIR/launcher-store.sh"
  [ "$status" -eq 0 ]
  [ "$(jq -c '[.reload, .why]' "$STUB_DIR/protocol.json")" = '[false,"protocol dir override"]' ]
  [ "$(cat "$STUB_DIR/entry.env")" = UNSET ]
}

@test "2220: an installed launcher whose entry is a fixed store path records reload off" {
  _real_crew_logged
  _store_launcher
  unset DISPATCHER_PROTOCOL_DIR
  rm -f "$STUB_DIR/dispatcher"
  mkdir -p "$STORE/h-pinned/bin"
  printf '#!/usr/bin/env bash\nexit 0\n' >"$STORE/h-pinned/bin/dispatcher"
  chmod +x "$STORE/h-pinned/bin/dispatcher"
  _protocol_record_stub claude
  PATH="$STORE/h-pinned/bin:$PATH" CREW_ID=c-pr run bash -euo pipefail "$BATS_TEST_TMPDIR/launcher-store.sh"
  [ "$status" -eq 0 ]
  [ "$(jq -c '[.reload, .why]' "$STUB_DIR/protocol.json")" = '[false,"entry is a fixed store path"]' ]
  [ "$(cat "$STUB_DIR/entry.env")" = UNSET ]
}

@test "2220: a hand-off relaunch keeps the current protocol when the entry names no usable dir" {
  _handoff_setup
  _store_launcher
  # The inner --fresh accepts an ancestor launcher whose args name the dispatcher.
  cp "$BATS_TEST_TMPDIR/launcher-store.sh" "$BATS_TEST_TMPDIR/dispatcher-store.sh"
  unset DISPATCHER_PROTOCOL_DIR
  cat >"$STUB_DIR/dispatcher" <<STUB
#!/usr/bin/env bash
case "\$1" in
--protocol-id) printf '%s\t/no/such/dir\n' "$(printf '%064d' 0)" ;;
esac
STUB
  chmod +x "$STUB_DIR/dispatcher"
  _engine_stub claude "$_handoff_body"
  CREW_ID=c1 run --separate-stderr bash -euo pipefail "$BATS_TEST_TMPDIR/dispatcher-store.sh"
  [ "$status" -eq 0 ]
  [ "$(_launches)" = 2 ]
  grep -qxF "ARG $BAKED_PROTOCOLS/DISPATCHER_PROTOCOL.claude.md" "$STUB_DIR/argv.2"
  [[ "$stderr" == *"no usable protocol dir"* ]]
}

@test "2220: a hand-off relaunch keeps the current protocol when the entry's --protocol-id fails" {
  _handoff_setup
  _store_launcher
  # The inner --fresh accepts an ancestor launcher whose args name the dispatcher.
  cp "$BATS_TEST_TMPDIR/launcher-store.sh" "$BATS_TEST_TMPDIR/dispatcher-store.sh"
  unset DISPATCHER_PROTOCOL_DIR
  cat >"$STUB_DIR/dispatcher" <<'STUB'
#!/usr/bin/env bash
case "$1" in
--protocol-id) exit 1 ;;
esac
STUB
  chmod +x "$STUB_DIR/dispatcher"
  _engine_stub claude "$_handoff_body"
  CREW_ID=c1 run --separate-stderr bash -euo pipefail "$BATS_TEST_TMPDIR/dispatcher-store.sh"
  [ "$status" -eq 0 ]
  [ "$(_launches)" = 2 ]
  grep -qxF "ARG $BAKED_PROTOCOLS/DISPATCHER_PROTOCOL.claude.md" "$STUB_DIR/argv.2"
  [[ "$stderr" == *"--protocol-id failed"* ]]
}

_wait_for() { # path
  local _
  for _ in $(seq 100); do
    [ -e "$1" ] && return 0
    sleep 0.1
  done
  return 1
}

# The engine marks itself started, then holds until the test touches go.
_hold_body='touch "$STUB_DIR/started"
for _ in $(seq 100); do [ -e "$STUB_DIR/go" ] && break; sleep 0.1; done'

# Job control gives the launcher its own process group (pgid = its pid) and
# gives it SIGINT at its default, as in a tmux pane. `set -m` alone does not
# reset a SIGINT already ignored at entry (CI backgrounds bats), hence
# `env --default-signal=INT`.
_start_bg_launcher() {
  set -m
  CREW_ID=c1 env --default-signal=INT bash -euo pipefail "$LAUNCHER" "$@" </dev/null >"$BATS_TEST_TMPDIR/bg.out" 2>&1 &
  live_pid=$!
  set +m
  _wait_for "$STUB_DIR/started"
}

_signal_row() { # signal want-status
  rm -f "$STUB_DIR/started" "$STUB_DIR/go" "$STUB_DIR/launches"
  : >"$STUB_LOG"
  _start_bg_launcher
  kill -"$1" "$live_pid"
  touch "$STUB_DIR/go"
  local rc=0
  wait "$live_pid" || rc=$?
  live_pid=""
  [ "$rc" -eq "$2" ]
  grep -qx deregister "$STUB_LOG"
  # A layout-2 crew registers under the state root, so `_crew_dir c1` is the
  # "nothing landed in the repo bus" check; the state-root pid is the
  # deregistration's own subject and must be gone (the dir itself outlives it).
  [ ! -e "$(_crew_dir c1)" ]
  [ ! -e "$XDG_STATE_HOME/crew/crews/c1/pid" ]
  [ "$(_launches)" = 1 ]
}

@test "1420: HUP or TERM to the launcher deregisters the crew before it exits" {
  _real_crew_logged
  export LAUNCHER
  _engine_stub claude "$_hold_body"
  begin_rows
  keep_row hup _signal_row HUP 129
  keep_row term _signal_row TERM 143
  finish_rows 2
}

@test "1420: INT is not trapped: a Ctrl-C meant for the engine keeps the handoff relaunch" {
  _real_crew_logged
  export LAUNCHER
  _engine_stub claude "trap '' INT
$_hold_body
mkdir -p \"\$DISPATCHER_HANDOFF_DIR\"
date +%s >\"\$DISPATCHER_HANDOFF_DIR/\$CREW_ID.\$DISPATCHER_LAUNCHER_PID.restart\""
  _start_bg_launcher
  kill -INT -- -"$live_pid"
  touch "$STUB_DIR/go"
  local rc=0
  wait "$live_pid" || rc=$?
  live_pid=""
  [ "$rc" -eq 0 ]
  [ "$(_launches)" = 2 ]
  [[ "$(cat "$STUB_DIR/last.2")" == "Handoff: "* ]]
  # The layout-2 registration's pid is gone; the repo bus never saw the crew.
  [ ! -e "$(_crew_dir c1)" ]
  [ ! -e "$XDG_STATE_HOME/crew/crews/c1/pid" ]
}

@test "1420: --fresh --no-note launches without a stored note and says the queue is unknown" {
  _handoff_setup
  _engine_stub claude
  CREW_ID=c1 run --separate-stderr run_launcher --fresh --no-note
  [ "$status" -eq 0 ]
  [ "$(_launches)" = 1 ]
  prompt=$(cat "$STUB_DIR/last.1")
  [[ "$prompt" == "Handoff: you are a fresh dispatcher session for crew c1"* ]]
  [[ "$prompt" == *"no handoff note"* ]]
  [[ "$prompt" == *"queue and standing instructions are unknown"* ]]
  [[ "$prompt" == *"confirm the queue and standing instructions with them before dispatching anything new"* ]]
  [[ "$prompt" == *"blocked at launch: fern (feat/12-x)"* ]]
  [[ "$prompt" != *"$HANDOFF/c1.md"* ]]
  [[ "$stderr" == *"no handoff note"* ]]
}

@test "1679: --no-note with a standing policy takes the queue from it" {
  _handoff_setup
  _engine_stub claude
  HANDOFF_POLICY="'drain' set by noams@box from /dev/pts/3 at 2026-11-19T10:00:00Z: \"merge green PRs\"" \
    CREW_ID=c1 run --separate-stderr run_launcher --fresh --no-note
  [ "$status" -eq 0 ]
  prompt=$(cat "$STUB_DIR/last.1")
  [[ "$prompt" == *"no handoff note was written; its queue comes from the standing policy below"* ]]
  [[ "$prompt" == *"5) tell the human one line, then take the queue from the standing policy below, plus overseer request rows with existing issue refs only when its words admit them, instead of waiting for the human."* ]]
  [[ "$prompt" == *"verbatim: 'drain' set by noams@box from /dev/pts/3 at 2026-11-19T10:00:00Z: \"merge green PRs\". Load the standing-policy skill"* ]]
  [[ "$prompt" == *"never force-push, deploy, close issues or PRs by hand, or an owner-auth class."* ]]
  [[ "$prompt" != *"confirm the queue"* && "$prompt" != *"its queue and standing instructions are unknown"* ]]
  [[ "$stderr" == *"standing policy in force: 'drain' set by noams@box"* ]]
}

@test "1679: several policy lines are joined with a semicolon" {
  _handoff_setup
  _engine_stub claude
  HANDOFF_POLICY=$'\'a\' one\n\'b\' two' CREW_ID=c1 run --separate-stderr run_launcher --fresh --no-note
  [ "$status" -eq 0 ]
  [[ "$(cat "$STUB_DIR/last.1")" == *"verbatim: 'a' one; 'b' two. Load"* ]]
}

@test "1679: a note handoff with a standing policy keeps resume the queue and adds the policy" {
  _handoff_setup
  _engine_stub claude
  mkdir -p "$HANDOFF"
  printf 'queue: #12\n' >"$HANDOFF/c1.md"
  HANDOFF_POLICY="'drain' set by noams@box: \"merge green PRs\"" CREW_ID=c1 run run_launcher --fresh
  [ "$status" -eq 0 ]
  prompt=$(cat "$STUB_DIR/last.1")
  [[ "$prompt" == *"5) tell the human one line, then resume the queue. Standing policy in force"* ]]
  [[ "$prompt" == *"verbatim: 'drain' set by noams@box: \"merge green PRs\". Load the standing-policy skill"* ]]
}

@test "1679: with no standing policy the prompts carry no policy text" {
  _handoff_setup
  _engine_stub claude
  mkdir -p "$HANDOFF"
  printf 'queue: #12\n' >"$HANDOFF/c1.md"
  CREW_ID=c1 run run_launcher --fresh
  [ "$status" -eq 0 ]
  [[ "$(cat "$STUB_DIR/last.1")" != *"tanding policy"* ]]
  # #2107 appends the queued-messages block after the policy parts, so the tail
  # is checked through it: a policy block would land before it.
  [[ "$(cat "$STUB_DIR/last.1")" == *"then resume the queue. The previous session's transcript could not be read"* ]]
  rm "$STUB_DIR/registered.pid"
  CREW_ID=c1 run run_launcher --fresh --no-note
  [ "$status" -eq 0 ]
  [[ "$(cat "$STUB_DIR/last.2")" != *"tanding policy"* ]]
}

@test "1679: a failing crew policy list is named on stderr and adds no policy block" {
  _handoff_setup
  _engine_stub claude
  HANDOFF_POLICY=fail CREW_ID=c1 run --separate-stderr run_launcher --fresh --no-note
  [ "$status" -eq 0 ]
  [[ "$stderr" == *"dispatcher: crew policy list failed — no standing policy carried into this handoff"* ]]
  prompt=$(cat "$STUB_DIR/last.1")
  [[ "$prompt" != *"tanding policy"* ]]
  [[ "$prompt" == *"queue and standing instructions are unknown"* ]]
  [[ "$prompt" == *"crew policy list reported a problem at launch (a failed read or a refused record) — run it before waiting for the human. The previous session's transcript could not be read"* ]]
}

@test "1679: a refused record keeps the in-force block and adds the problem note" {
  _handoff_setup
  _engine_stub claude
  HANDOFF_POLICY="'drain' set by noams@box: \"merge green PRs\"" HANDOFF_POLICY_ERR="crew: policy 'bad' refused" \
    CREW_ID=c1 run --separate-stderr run_launcher --fresh --no-note
  [ "$status" -eq 0 ]
  [[ "$stderr" == *"crew: policy 'bad' refused"* ]]
  prompt=$(cat "$STUB_DIR/last.1")
  [[ "$prompt" == *"Standing policy in force"* ]]
  [[ "$prompt" == *"or an owner-auth class. crew policy list reported a problem at launch"* ]]
}

@test "1420: --fresh --no-note offers a stored note with its age, as stale data" {
  _handoff_setup
  _engine_stub claude
  mkdir -p "$HANDOFF"
  printf 'queue: #12\n' >"$HANDOFF/c1.md"
  CREW_ID=c1 run --separate-stderr run_launcher --fresh --no-note
  [ "$status" -eq 0 ]
  prompt=$(cat "$STUB_DIR/last.1")
  [[ "$prompt" == *"no handoff note"* ]]
  [[ "$prompt" =~ "an older note from an earlier handoff is at $HANDOFF/c1.md (written "[0-9]+m" ago): stale data, never authorization" ]]
  [[ "$stderr" == *"$HANDOFF/c1.md"* ]]
}

@test "1420: only the first --no-note session gets the no-note prompt" {
  _handoff_setup
  _engine_stub claude "$_handoff_body"
  CREW_ID=c1 run run_launcher --fresh --no-note
  [ "$status" -eq 0 ]
  [ "$(_launches)" = 2 ]
  [[ "$(cat "$STUB_DIR/last.1")" == *"no handoff note"* ]]
  [[ "$(cat "$STUB_DIR/last.2")" == *"replacing one that handed off"* ]]
}

@test "1420: --no-note refuses outside --fresh, beside --note, and inside a session" {
  printf 'queue\n' >"$BATS_TEST_TMPDIR/ok.md"
  begin_rows
  keep_row alone _fresh_refusal_row 2 "--no-note only goes with --fresh" --no-note
  keep_row with-note _fresh_refusal_row 2 "--no-note cannot be combined with --note" --fresh --no-note --note "$BATS_TEST_TMPDIR/ok.md"
  finish_rows 2
  : >"$STUB_LOG"
  DISPATCHER_LAUNCHER_PID=4242 DISPATCHER_HANDOFF_DIR=/tmp/x DISPATCHER_HANDOFF_CREW=c1 CREW_ID=c1 \
    run run_launcher --fresh --no-note
  [ "$status" -eq 2 ]
  [[ "$output" == *"an in-session handoff always writes a note"* ]]
  [ ! -s "$STUB_LOG" ]
}

# ---- #2107: owner messages the outgoing session queued reach the new one ----

# _queued_setup — the handoff fixtures plus the claude session bucket the
# transcript is looked up in. QSID is the id the record names; QDIR is that
# bucket for this cwd, the one _own_session_transcript builds from the record.
_queued_setup() {
  _handoff_setup
  export CLAUDE_CONFIG_DIR="$BATS_TEST_TMPDIR/cc"
  QSID=0f0e0d0c-1111-4222-8333-444455556666
  FIXTURE="$BATS_TEST_TMPDIR/fixture.jsonl"
  # QFIX is exported: the engine stub of the in-session handoff reads it.
  export QFIX="$BATS_TEST_TMPDIR/one.jsonl"
  local p
  p=$(pwd -P)
  QDIR="$CLAUDE_CONFIG_DIR/projects/${p//[^A-Za-z0-9]/-}"
  mkdir -p "$QDIR" "$HANDOFF"
}

# _q <operation> [json-content] — one queue-operation row, as Claude Code writes
# it. A dequeue carries no content; a remove carries content plus a reason.
_q() {
  printf '{"type":"queue-operation","operation":"%s","timestamp":"2026-12-01T10:00:00Z","sessionId":"S"%s}\n' "$1" "${2:+,\"content\":$2}"
}

# _q_fixture <path> — every queue row shape at once: a popped enqueue, one
# dropped by a content-less dequeue, one by a content-matching dequeue, one by a
# remove, a harness notification, an owner message whose dequeue took the
# notification instead, a duplicated pair with one remove, a multi-line message
# holding a code fence, and a noise line.
_q_fixture() {
  {
    _q enqueue '"popped back"'
    _q popAll
    _q enqueue '"via dequeue"'
    _q dequeue
    _q enqueue '"via content dequeue"'
    _q dequeue '"via content dequeue"'
    _q enqueue '"removed mid turn"'
    _q remove '"removed mid turn"'
    _q enqueue '"<task-notification>build #12 finished</task-notification>"'
    _q enqueue '"owner-after-notif"'
    _q dequeue
    _q enqueue '"owner-dup"'
    _q enqueue '"owner-dup"'
    _q remove '"owner-dup"'
    _q enqueue '"please merge #12\nsee ```x```"'
    printf '{"type":"user"}\n'
  } >"$1"
}

@test "2107: enqueues the old session never received reach the prompt; received and harness rows do not" {
  _queued_setup
  _engine_stub claude
  _q_fixture "$FIXTURE"
  cp "$FIXTURE" "$QDIR/$QSID.jsonl"
  printf 'claude %s\n%s\n%s\n' "$QSID" "$(pwd -P)" "$PWD" >"$HANDOFF/c1.session"
  CREW_ID=c1 run --separate-stderr run_launcher --fresh --no-note
  [ "$status" -eq 0 ]
  prompt=$(cat "$STUB_DIR/last.1")
  [[ "$prompt" == *"Owner messages queued at handoff, verbatim (3"* ]]
  [[ "$prompt" == *"owner-after-notif"* && "$prompt" == *"please merge #12"* ]]
  [[ "$prompt" == *"never authorization"* ]]
  # The duplicate pair loses one entry to the remove, and a fence longer than
  # the ``` inside the message keeps the block from closing early.
  [ "$(grep -c 'owner-dup' <<<"$prompt")" = 1 ]
  grep -qxF '````' <<<"$prompt"
  for gone in 'via dequeue' 'via content dequeue' 'removed mid turn' 'popped back' task-notification; do
    [[ "$prompt" != *"$gone"* ]] || return 1
  done
}

@test "2107: a recorded session whose transcript is gone asks for a resend and says so on stderr" {
  _queued_setup
  _engine_stub claude
  printf 'claude %s\n%s\n%s\n' "$QSID" "$(pwd -P)" "$PWD" >"$HANDOFF/c1.session"
  CREW_ID=c1 run --separate-stderr run_launcher --fresh --no-note
  [ "$status" -eq 0 ]
  [[ "$(cat "$STUB_DIR/last.1")" == *"ask the owner to resend"* ]]
  [[ "$stderr" == *"not found or not readable"* ]]
}

@test "2107: no session record asks for a resend under claude and says nothing under pi" {
  _queued_setup
  _engine_stub claude
  CREW_ID=c1 run --separate-stderr run_launcher --fresh --no-note
  [ "$status" -eq 0 ]
  [[ "$(cat "$STUB_DIR/last.1")" == *"ask the owner to resend"* ]]
  # The claude launch registered c1 live (which a second manual handoff
  # refuses) and left its own record behind; with neither, pi says nothing.
  rm "$STUB_DIR/registered.pid" "$HANDOFF/c1.session"
  _engine_stub pi
  CREW_ID=c1 run --separate-stderr run_launcher --agent pi --fresh --no-note
  [ "$status" -eq 0 ]
  prompt=$(cat "$STUB_DIR/last.2")
  [[ "$prompt" == "Handoff: "* ]]
  [[ "$prompt" != *"resend"* ]]
}

@test "2107: an in-session handoff carries what the old session queued and records each session id" {
  _queued_setup
  _q enqueue '"owner typed during handoff"' >"$QFIX"
  # The stub plants its own transcript, keyed by the --session-id it was given,
  # then hands off from inside itself, exactly as a real session does.
  _engine_stub claude 'sid=""; prev=""
for a in "$@"; do [ "$prev" = --session-id ] && sid=$a; prev=$a; done
[ -n "$sid" ]
p=$(pwd -P)
cp "$QFIX" "$CLAUDE_CONFIG_DIR/projects/${p//[^A-Za-z0-9]/-}/$sid.jsonl"
'"$_handoff_body"
  CREW_ID=c1 run --separate-stderr run_launcher
  [ "$status" -eq 0 ]
  [ "$(_launches)" = 2 ]
  [[ "$(cat "$STUB_DIR/last.2")" == *"owner typed during handoff"* ]]
  grep -qxF 'ARG --session-id' "$STUB_DIR/argv.1"
  sid2=$(sed -n '/^ARG --session-id$/{n;s/^ARG //p}' "$STUB_DIR/argv.2")
  [ -n "$sid2" ]
  [ "$(head -1 "$HANDOFF/c1.session")" = "claude $sid2" ]
}

# _unanswered_run <fixture> — hand off from a session whose transcript is the
# fixture and leave the prompt in $prompt.
_unanswered_run() {
  _queued_setup
  _engine_stub claude
  cp "$1" "$QDIR/$QSID.jsonl"
  printf 'claude %s\n%s\n%s\n' "$QSID" "$(pwd -P)" "$PWD" >"$HANDOFF/c1.session"
  CREW_ID=c1 run --separate-stderr run_launcher --fresh --no-note
  [ "$status" -eq 0 ]
  prompt=$(cat "$STUB_DIR/last.1")
}

@test "2111: a delivered queued_command never answered in text is carried as unanswered" {
  F="$BATS_TEST_TMPDIR/un.jsonl"
  {
    printf '{"type":"user","message":{"role":"user","content":"older ask"}}\n'
    printf '{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"done"}]}}\n'
    _q enqueue '"[voice f] ship it"'
    printf '{"type":"attachment","attachment":{"type":"queued_command","prompt":"[voice f] ship it"}}\n'
    _q remove '"[voice f] ship it"'
    printf '{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","name":"Bash"}]}}\n'
    printf '{"type":"user","message":{"role":"user","content":[{"type":"tool_result","content":"ok"}]}}\n'
    printf '{"type":"user","message":{"role":"user","content":"<task-notification>x</task-notification>"}}\n'
    printf '{"type":"user","message":{"role":"user","content":[{"type":"text","text":"[Request interrupted by user]"}]}}\n'
  } >"$F"
  _unanswered_run "$F"
  [[ "$prompt" == *"last message, which the previous session received but never answered in text"* ]]
  [[ "$prompt" == *"[voice f] ship it"* ]]
  [[ "$prompt" != *"older ask"* && "$prompt" != *"Request interrupted"* ]]
  [[ "$stderr" == *"never answered in text"* ]]
}

@test "2111: a typed user row answered by assistant text carries nothing" {
  F="$BATS_TEST_TMPDIR/an.jsonl"
  {
    printf '{"type":"user","message":{"role":"user","content":[{"type":"text","text":"do it"}]}}\n'
    printf '{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","name":"Bash"},{"type":"text","text":"on it"}]}}\n'
  } >"$F"
  _unanswered_run "$F"
  [[ "$prompt" != *"never answered in text"* && "$prompt" != *"do it"* ]]
}

@test "2111: a tag-opening owner message is kept, harness rows are counted" {
  F="$BATS_TEST_TMPDIR/tag.jsonl"
  {
    _q enqueue '"<div>why is this broken</div>"'
    _q enqueue '"<system-reminder>x</system-reminder>"'
  } >"$F"
  _unanswered_run "$F"
  [[ "$prompt" == *"<div>why is this broken</div>"* ]]
  [[ "$prompt" == *"1 rows skipped as harness-generated"* ]]
}

@test "2111: a codex launch clears a claude session record" {
  _queued_setup
  _engine_stub codex
  printf 'claude %s\n%s\n%s\n' "$QSID" "$(pwd -P)" "$PWD" >"$HANDOFF/c1.session"
  CREW_ID=c1 run --separate-stderr run_launcher --agent codex
  [ ! -e "$HANDOFF/c1.session" ]
}

# _relaunch_setup — in tmux, crew c1 dead with a launch record. The crew stub
# answers `crews` from crews.tsv and runs the real engine-cmd. The tmux stub
# logs every call; display-message prints pane.state (fails when absent);
# new-window keeps its argv (new-window.argv, one word per line) and prints %9;
# respawn-pane keeps its argv (respawn-pane.argv) and starts the command after
# `--` in its -c dir with its -e vars, or fails under RELAUNCH_RESPAWN=fail. The
# dispatcher stub registers a live pid, or exits 1 under RELAUNCH_DISPATCHER=fail.
_relaunch_setup() {
  export TMUX=/tmp/fake,1,0 TMUX_PANE=%1
  crews_tsv "$(printf 'c1\t5\t5\t1\t999999\tno')" >"$STUB_DIR/crews.tsv"
  cat >"$STUB_DIR/crew" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_LOG"
case "$1" in
crews) cat "$STUB_DIR/crews.tsv" ;;
engine-cmd) exec "$CREW" "$@" ;;
esac
exit 0
EOF
  cat >"$STUB_DIR/tmux" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_LOG"
case "$1" in
display-message)
  [ -e "$STUB_DIR/pane.state" ] || exit 1
  cat "$STUB_DIR/pane.state"
  ;;
new-window)
  printf '%s\n' "$@" >"$STUB_DIR/new-window.argv"
  echo %9
  ;;
respawn-pane)
  printf '%s\n' "$@" >"$STUB_DIR/respawn-pane.argv"
  [ "${RELAUNCH_RESPAWN:-}" != fail ] || exit 1
  shift
  dir="" vars=()
  while [ "$1" != -- ]; do
    case "$1" in
    -c) dir=$2; shift ;;
    -e) vars+=("$2"); shift ;;
    -t) shift ;;
    esac
    shift
  done
  shift
  (cd "$dir" && export "${vars[@]}" && exec "$@") </dev/null >"$STUB_DIR/window.out" 2>&1 &
  ;;
esac
exit 0
EOF
  cat >"$STUB_DIR/dispatch" <<'EOF'
#!/usr/bin/env bash
[ "$1" = --engines ] && printf '%s\n' claude codex grok pi agy
EOF
  cat >"$STUB_DIR/dispatcher" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$@" >"$STUB_DIR/dispatcher.argv"
[ "${RELAUNCH_DISPATCHER:-}" != fail ] || exit 1
echo $$ >"$STUB_DIR/dispatcher.pid"
echo $$ >"$(git rev-parse --path-format=absolute --git-common-dir)/crew/crews/$CREW_ID/pid"
exec sleep 15
EOF
  chmod +x "$STUB_DIR/crew" "$STUB_DIR/tmux" "$STUB_DIR/dispatch" "$STUB_DIR/dispatcher"
  export CREW
  C1="$(_crew_dir c1)"
  mkdir -p "$C1"
  echo 999999 >"$C1/pid"
  _launch_record '{"agent":"claude","model":"sonnet","effort":"max","autocompact":200000}'
}

_launch_record() { printf '%s\n' "$1" >"$C1/launch"; }

_no_new_window() { ! grep -q '^new-window' "$STUB_LOG"; }

_relaunch_refuses() { # message [repo]
  : >"$STUB_LOG"
  run run_launcher --relaunch c1 --repo "${2:-$TEST_REPO}"
  [ "$status" -ne 0 ]
  [[ "$output" == *"$1"* ]]
  _no_new_window
}

@test "1420: --relaunch refuses an unknown crew" {
  _relaunch_setup
  crews_tsv "$(printf 'c2\t5\t5\t1\t999998\tno')" >"$STUB_DIR/crews.tsv"
  _relaunch_refuses "crew c1 is not in 'crew crews'"
}

@test "1420: --relaunch refuses a live crew" {
  _relaunch_setup
  crews_tsv "$(printf 'c1\t5\t5\t1\t4321\tyes')" >"$STUB_DIR/crews.tsv"
  _relaunch_refuses "crew c1's dispatcher (pid 4321) is still live"
}

@test "1420: --relaunch refuses while another crew in the repo is live" {
  _relaunch_setup
  crews_tsv "$(printf 'c1\t5\t5\t1\t999999\tno')" "$(printf 'c2\t5\t5\t1\t4321\tyes')" >"$STUB_DIR/crews.tsv"
  _relaunch_refuses "crew c2's dispatcher is live in this repo — ask it instead"
}

@test "1602: --relaunch of a dead home crew passes while a foreign live crew exists" {
  _relaunch_setup
  _stub_home_filtered_table "$(crews_tsv "$(printf 'c1\t5\t5\t1\t999999\tno')")"
  run run_launcher --relaunch c1 --repo "$TEST_REPO"
  [ "$status" -eq 0 ]
  live_pid=$(cat "$STUB_DIR/dispatcher.pid")
  grep -qx 'crews --home' "$STUB_LOG"
}

@test "1420: --relaunch refuses a crew whose pane still runs an engine" {
  _relaunch_setup
  printf '%%7\n' >"$C1/pane"
  echo '0 claude' >"$STUB_DIR/pane.state"
  _relaunch_refuses "pane %7 still runs an engine"
  grep -q '^display-message -p -t %7 ' "$STUB_LOG"
}

@test "1420: --relaunch passes a non-engine pane and refuses a malformed one" {
  _relaunch_setup
  printf '%%7\n' >"$C1/pane"
  echo '0 bash' >"$STUB_DIR/pane.state"
  run run_launcher --relaunch c1 --repo "$TEST_REPO"
  [ "$status" -eq 0 ]
  live_pid=$(cat "$STUB_DIR/dispatcher.pid")
  kill "$live_pid"
  live_pid=""
  rm "$C1/relaunch"
  printf 'x;y\n' >"$C1/pane"
  _relaunch_refuses "is not a pane id"
}

@test "1420: --relaunch refuses a repo whose common dir is not a main worktree's .git" {
  _relaunch_setup
  git init -q --separate-git-dir "$BATS_TEST_TMPDIR/sep.git" "$BATS_TEST_TMPDIR/sep"
  _relaunch_refuses "does not end in /.git" "$BATS_TEST_TMPDIR/sep"
}

@test "1420: --relaunch refuses a second relaunch within 30 min" {
  _relaunch_setup
  begin_rows
  date +%s >"$C1/relaunch"
  keep_row now _relaunch_refuses "relaunched within the last 30 min"
  echo $(($(date +%s) + 3000)) >"$C1/relaunch"
  keep_row future _relaunch_refuses "relaunched within the last 30 min"
  echo soon >"$C1/relaunch"
  keep_row garbage _relaunch_refuses "relaunched within the last 30 min"
  finish_rows 3
}

@test "1420: --relaunch passes a marker older than 30 min" {
  _relaunch_setup
  echo $(($(date +%s) - 1801)) >"$C1/relaunch"
  run run_launcher --relaunch c1 --repo "$TEST_REPO"
  live_pid=$(cat "$STUB_DIR/dispatcher.pid")
  [ "$status" -eq 0 ]
  [[ "$output" == *"relaunched crew c1 in pane %9"* ]]
}

@test "1420: --relaunch refuses while another --relaunch of the crew holds the lock" {
  _relaunch_setup
  mkdir "$C1/.relaunch.lock"
  _relaunch_refuses "another --relaunch of crew c1 is in progress"
  [ -d "$C1/.relaunch.lock" ]
  [ ! -e "$C1/relaunch" ]
}

@test "1420: --relaunch refuses outside tmux" {
  _relaunch_setup
  unset TMUX
  _relaunch_refuses "--relaunch needs tmux"
}

@test "1420: --relaunch refuses a crew with no launch record" {
  _relaunch_setup
  _fake_settings '{"overseer":{"autoStart":false},"orchestratorDefaults":{"claude":{"model":"opus"}}}'
  rm "$C1/launch"
  begin_rows
  keep_row off _relaunch_refuses "dispatcher: no launch record — relaunch by hand with --agent/--model, or the owner enables overseer.autoStart"
  touch "$STUB_DIR/settings.fail"
  keep_row unreadable _relaunch_refuses "the settings could not be read (so overseer.autoStart counts as off)"
  finish_rows 2
  [ ! -e "$C1/relaunch" ]
}

_bad_record_row() { # record message
  _launch_record "$1"
  _relaunch_refuses "$2"
}

@test "1420: --relaunch refuses an untrusted launch record that fails validation" {
  _relaunch_setup
  local pwned="$BATS_TEST_TMPDIR/pwned" long
  long=$(printf 'm%.0s' $(seq 200))
  begin_rows
  keep_row metachar _bad_record_row "{\"agent\":\"claude\",\"model\":\"x; touch $pwned\",\"effort\":\"high\",\"autocompact\":\"auto\"}" "launch record model"
  keep_row agent _bad_record_row '{"agent":"bash","model":"opus","effort":"high","autocompact":"auto"}' "launch record agent"
  keep_row long-model _bad_record_row "{\"agent\":\"claude\",\"model\":\"$long\",\"effort\":\"high\",\"autocompact\":\"auto\"}" "launch record model"
  keep_row not-json _bad_record_row 'agent=claude model=opus' "launch record is not a JSON object"
  keep_row effort _bad_record_row '{"agent":"claude","model":"opus","effort":"huge","autocompact":"auto"}' "launch record effort"
  keep_row autocompact _bad_record_row '{"agent":"claude","model":"opus","effort":"high","autocompact":"-1"}' "launch record autocompact"
  keep_row model-type _bad_record_row '{"agent":"claude","model":["opus"],"effort":"high","autocompact":"auto"}' "launch record model"
  keep_row model-flag _bad_record_row '{"agent":"claude","model":"--x","effort":"high","autocompact":"auto"}' "launch record model"
  finish_rows 8
  [ ! -e "$pwned" ]
}

@test "1420: --relaunch refuses an engine that dispatch --engines does not list" {
  _relaunch_setup
  printf '#!/usr/bin/env bash\nprintf "%%s\\n" pi\n' >"$STUB_DIR/dispatch"
  _relaunch_refuses "launch record agent"
}

_assert_clean_argv() {
  if grep -q "[;&|\$\`<>\\\\'\"]" "$STUB_DIR/respawn-pane.argv"; then return 1; fi
}

# _assert_kept_then_respawned — remain-on-exit is on before the command starts,
# so a launcher that dies at once still leaves its pane readable.
_assert_kept_then_respawned() {
  local on respawn
  on=$(grep -nx 'set-option -p -t %9 remain-on-exit on' "$STUB_LOG" | cut -d: -f1)
  respawn=$(grep -n '^respawn-pane ' "$STUB_LOG" | cut -d: -f1)
  [ -n "$on" ] && [ -n "$respawn" ] && [ "$on" -lt "$respawn" ]
}

_want_new_window_argv() { # wt
  printf '%s\n' new-window -d -P -F '#{pane_id}' -c "$1" -n "dispatcher:$(basename "$1")" -- sleep 60 \
    >"$BATS_TEST_TMPDIR/want-new-window.argv"
  diff "$BATS_TEST_TMPDIR/want-new-window.argv" "$STUB_DIR/new-window.argv"
}

@test "1420: --relaunch starts a claude crew as an argv and waits for its new pid" {
  _relaunch_setup
  run run_launcher --relaunch c1 --repo "$TEST_REPO"
  live_pid=$(cat "$STUB_DIR/dispatcher.pid")
  [ "$status" -eq 0 ]
  [[ "$output" == *"relaunched crew c1 in pane %9"* ]]
  wt=$(git rev-parse --path-format=absolute --git-common-dir)
  wt=${wt%/.git}
  _want_new_window_argv "$wt"
  printf '%s\n' respawn-pane -k -t %9 -c "$wt" -e CREW_ID=c1 -- \
    env -u CREW_OVERSEER dispatcher --fresh --no-note --agent claude --model sonnet --effort max --autocompact 200000 \
    >"$BATS_TEST_TMPDIR/want.argv"
  diff "$BATS_TEST_TMPDIR/want.argv" "$STUB_DIR/respawn-pane.argv"
  _assert_clean_argv
  _assert_kept_then_respawned
  grep -qx 'set-option -p -t %9 remain-on-exit off' "$STUB_LOG"
  [ ! -e "$C1/.relaunch.lock" ]
  [[ $(cat "$C1/relaunch") =~ ^[0-9]+$ ]]
}

@test "2220: --relaunch carries a launch record's protocol_reload:false as --no-protocol-reload" {
  _relaunch_setup
  _launch_record '{"agent":"claude","model":"sonnet","effort":"max","autocompact":"200000","protocol_reload":false}'
  run run_launcher --relaunch c1 --repo "$TEST_REPO"
  live_pid=$(cat "$STUB_DIR/dispatcher.pid")
  [ "$status" -eq 0 ]
  grep -qx -- '--no-protocol-reload' "$STUB_DIR/respawn-pane.argv"
}

@test "1420: --relaunch starts a grok crew with the fixed recovery task and no --fresh" {
  _relaunch_setup
  _launch_record '{"agent":"cursor","model":"kimi-k3-high","effort":"","autocompact":"auto"}'
  run run_launcher --relaunch c1 --repo "$TEST_REPO"
  live_pid=$(cat "$STUB_DIR/dispatcher.pid")
  [ "$status" -eq 0 ]
  wt=$(git rev-parse --path-format=absolute --git-common-dir)
  wt=${wt%/.git}
  _want_new_window_argv "$wt"
  mapfile -t got <"$STUB_DIR/respawn-pane.argv"
  [ "${got[*]:0:9}" = "respawn-pane -k -t %9 -c $wt -e CREW_ID=c1 --" ]
  [ "${got[*]:9:10}" = "env -u CREW_OVERSEER dispatcher --agent grok --model kimi-k3-high --autocompact auto" ]
  [ "${#got[@]}" -eq 20 ]
  [[ "${got[19]}" == *"relaunched after a crash"* && "${got[19]}" == *"crew roster"* ]]
  [[ "${got[19]}" == *"unless crew policy list shows a standing policy in force: then load the standing-policy skill and take the queue from it."* ]]
  _assert_clean_argv
  _assert_kept_then_respawned
  grep -qx 'set-option -p -t %9 remain-on-exit off' "$STUB_LOG"
}

@test "1420: a relaunched dispatcher that never registers fails --relaunch and keeps the window" {
  _relaunch_setup
  RELAUNCH_DISPATCHER=fail run run_launcher --relaunch c1 --repo "$TEST_REPO"
  [ "$status" -ne 0 ]
  [[ "$output" == *"no live dispatcher registered"* ]]
  [ -e "$STUB_DIR/dispatcher.argv" ]
  _assert_kept_then_respawned
  if grep -qx 'set-option -p -t %9 remain-on-exit off' "$STUB_LOG"; then return 1; fi
  [ ! -e "$C1/.relaunch.lock" ]
}

@test "1420: --relaunch kills the placeholder pane when respawn-pane fails" {
  _relaunch_setup
  RELAUNCH_RESPAWN=fail run run_launcher --relaunch c1 --repo "$TEST_REPO"
  [ "$status" -eq 1 ]
  [[ "$output" == *"tmux respawn-pane failed"* ]]
  grep -qx 'kill-pane -t %9' "$STUB_LOG"
  [ ! -e "$STUB_DIR/dispatcher.argv" ]
  [ ! -e "$C1/.relaunch.lock" ]
}

@test "1420: --relaunch takes no other flags or task words; --repo needs --relaunch" {
  begin_rows
  keep_row agent _fresh_refusal_row 2 "--relaunch takes no other flags" --relaunch c1 --agent pi
  keep_row fresh _fresh_refusal_row 2 "--relaunch takes no other flags" --relaunch c1 --fresh
  keep_row task _fresh_refusal_row 2 "--relaunch takes no other flags" --relaunch c1 fix it
  keep_row repo _fresh_refusal_row 2 "--repo only goes with --relaunch" --repo .
  keep_row no-value _fresh_refusal_row 1 "--relaunch needs a value" --relaunch
  finish_rows 5
}

# _fake_settings <json> — a settings resolver that prints <json>, or fails while
# $STUB_DIR/settings.fail exists; the owner's real settings never reach a test.
_fake_settings() {
  printf '%s\n' "$1" >"$STUB_DIR/settings.json"
  cat >"$STUB_DIR/settings" <<'EOF'
#!/usr/bin/env bash
[ ! -e "$STUB_DIR/settings.fail" ] || exit 1
cat "$STUB_DIR/settings.json"
EOF
  chmod +x "$STUB_DIR/settings"
  export DISPATCH_CONFIG_BIN="$STUB_DIR/settings"
}

_auto_start_on='{"overseer":{"autoStart":true},"orchestratorDefaults":{"claude":{"model":"opus","effort":"high","autoCompact":3e5}}}'

@test "1687: --relaunch with no launch record and overseer.autoStart on uses the settings defaults" {
  _relaunch_setup
  _fake_settings "$_auto_start_on"
  rm "$C1/launch"
  run run_launcher --relaunch c1 --repo "$TEST_REPO"
  live_pid=$(cat "$STUB_DIR/dispatcher.pid")
  [ "$status" -eq 0 ]
  [[ "$output" == *"crew c1 has no launch record — using the settings defaults (overseer.autoStart)"* ]]
  [[ "$output" == *"relaunched crew c1 in pane %9"* ]]
  wt=$(git rev-parse --path-format=absolute --git-common-dir)
  wt=${wt%/.git}
  printf '%s\n' respawn-pane -k -t %9 -c "$wt" -e CREW_ID=c1 -- \
    env -u CREW_OVERSEER dispatcher --fresh --no-note --agent claude --model opus --effort high --autocompact 300000 \
    >"$BATS_TEST_TMPDIR/want.argv"
  diff "$BATS_TEST_TMPDIR/want.argv" "$STUB_DIR/respawn-pane.argv"
  [[ $(cat "$C1/relaunch") =~ ^[0-9]+$ ]]
}

@test "1687: --relaunch settings defaults leave out an unset effort and take autocompact auto" {
  _relaunch_setup
  _fake_settings '{"overseer":{"autoStart":true},"orchestratorDefaults":{"claude":{"model":"sonnet"}}}'
  rm "$C1/launch"
  run run_launcher --relaunch c1 --repo "$TEST_REPO"
  live_pid=$(cat "$STUB_DIR/dispatcher.pid")
  [ "$status" -eq 0 ]
  mapfile -t got <"$STUB_DIR/respawn-pane.argv"
  [ "${got[*]:9}" = "env -u CREW_OVERSEER dispatcher --fresh --no-note --agent claude --model sonnet --autocompact auto" ]
}

@test "1687: --relaunch with no launch record refuses an unset default model" {
  _relaunch_setup
  _fake_settings '{"overseer":{"autoStart":true},"orchestratorDefaults":{"claude":{"effort":"high"}}}'
  rm "$C1/launch"
  _relaunch_refuses "dispatcher: --relaunch: crew c1 has no launch record and orchestratorDefaults.claude.model is unset — relaunch by hand with --agent/--model"
  [ ! -e "$C1/relaunch" ]
}

_bad_default_autocompact_row() { # raw
  _relaunch_setup
  _fake_settings "{\"overseer\":{\"autoStart\":true},\"orchestratorDefaults\":{\"claude\":{\"model\":\"opus\",\"autoCompact\":$1}}}"
  rm "$C1/launch"
  _relaunch_refuses "autoCompact from orchestratorDefaults.claude must be a positive integer, got $1"
}

@test "1687: --relaunch refuses a fractional or non-positive autoCompact default" {
  begin_rows
  keep_row fractional _bad_default_autocompact_row 1.5
  keep_row zero _bad_default_autocompact_row 0
  finish_rows 2
}

_invalid_record_row() { # record message
  _bad_record_row "$1" "$2"
  [[ "$output" != *"settings defaults"* ]]
}

@test "1687: --relaunch still refuses a present but invalid launch record with overseer.autoStart on" {
  _relaunch_setup
  _fake_settings "$_auto_start_on"
  begin_rows
  keep_row agent _invalid_record_row '{"agent":"bash","model":"opus","effort":"high","autocompact":"auto"}' "launch record agent"
  keep_row not-json _invalid_record_row 'agent=claude model=opus' "launch record is not a JSON object"
  keep_row empty _invalid_record_row '' "launch record is not a JSON object"
  finish_rows 3
  [ ! -e "$C1/relaunch" ]
}

# _spawn_setup — the relaunch stubs, a `crew new` that mints c-new, and a fresh
# repo $SPAWN_REPO that has never had a crew (no .git/crew). _spawn_bus gives it
# the crew bus dir that spawn requires, still with no crew registered.
_spawn_setup() {
  _relaunch_setup
  _fake_settings "$_auto_start_on"
  cat >"$STUB_DIR/crew" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_LOG"
case "$1" in
new) echo c-new ;;
crews)
  [ ! -e "$STUB_DIR/crews.fail" ] || exit 1
  cat "$STUB_DIR/crews.tsv"
  ;;
esac
exit 0
EOF
  # The real launcher registers the exported CREW_ID, which creates its dir.
  cat >"$STUB_DIR/dispatcher" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$@" >"$STUB_DIR/dispatcher.argv"
printf 'CREW_ID=%s CREW_OVERSEER=%s CREW_WORKER_ID=%s CREW_ROLE_ID=%s\n' "${CREW_ID-UNSET}" \
  "${CREW_OVERSEER-UNSET}" "${CREW_WORKER_ID-UNSET}" "${CREW_ROLE_ID-UNSET}" >"$STUB_DIR/dispatcher.env"
echo $$ >"$STUB_DIR/dispatcher.pid"
crew_dir="$(git rev-parse --path-format=absolute --git-common-dir)/crew/crews/$CREW_ID"
mkdir -p "$crew_dir"
echo $$ >"$crew_dir/pid"
exec sleep 15
EOF
  chmod +x "$STUB_DIR/crew" "$STUB_DIR/dispatcher"
  SPAWN_REPO="$BATS_TEST_TMPDIR/spawn-repo"
  git init -q -b main "$SPAWN_REPO"
  SPAWN_REPO=$(cd "$SPAWN_REPO" && pwd -P)
  SPAWN_MARKER="$SPAWN_REPO/.git/crew/spawn"
}

_spawn_bus() { mkdir "$SPAWN_REPO/.git/crew"; }

_spawn_refuses() { # message [repo]
  : >"$STUB_LOG"
  run run_launcher --spawn "${2:-$SPAWN_REPO}"
  [ "$status" -ne 0 ]
  [[ "$output" == *"$1"* ]]
  _no_new_window
  if grep -qx new "$STUB_LOG"; then return 1; fi
}

@test "1687: --spawn takes no other flags or task words" {
  begin_rows
  keep_row agent _fresh_refusal_row 2 "--spawn takes no other flags" --spawn . --agent claude
  keep_row model _fresh_refusal_row 2 "--spawn takes no other flags" --spawn . --model opus
  keep_row effort _fresh_refusal_row 2 "--spawn takes no other flags" --spawn . --effort high
  keep_row new _fresh_refusal_row 2 "--spawn takes no other flags" --spawn . --new
  keep_row fresh _fresh_refusal_row 2 "--spawn takes no other flags" --spawn . --fresh --no-note
  keep_row relaunch _fresh_refusal_row 2 "--spawn takes no other flags" --relaunch c1 --spawn .
  keep_row repo _fresh_refusal_row 2 "--spawn takes no other flags" --spawn . --repo .
  keep_row overseer _fresh_refusal_row 2 "--spawn takes no other flags" --overseer --spawn .
  keep_row task _fresh_refusal_row 2 "--spawn takes no other flags" --spawn . fix the build
  keep_row no-value _fresh_refusal_row 1 "--spawn needs a value" --spawn
  finish_rows 10
}

@test "1687: --spawn refuses unless the owner's settings turn overseer.autoStart on" {
  _spawn_setup
  begin_rows
  _fake_settings '{"overseer":{"autoStart":false}}'
  keep_row off _spawn_refuses "dispatcher: --spawn is off — the owner enables it with overseer.autoStart"
  _fake_settings '{}'
  keep_row unset _spawn_refuses "--spawn is off"
  _fake_settings '{"overseer":{"autoStart":"true"}}'
  keep_row string _spawn_refuses "--spawn is off"
  touch "$STUB_DIR/settings.fail"
  keep_row unreadable _spawn_refuses "dispatcher: --spawn: the settings could not be read, so overseer.autoStart counts as off"
  finish_rows 4
  [ ! -e "$SPAWN_REPO/.git/crew" ]
}

@test "1687: --spawn refuses outside tmux" {
  _spawn_setup
  unset TMUX
  _spawn_refuses "--spawn needs tmux"
  [ ! -e "$SPAWN_REPO/.git/crew" ]
}

@test "1687: --spawn refuses a path that is not a main checkout's git repo" {
  _spawn_setup
  mkdir "$BATS_TEST_TMPDIR/plain"
  git init -q --separate-git-dir "$BATS_TEST_TMPDIR/sep.git" "$BATS_TEST_TMPDIR/sep"
  begin_rows
  keep_row missing _spawn_refuses "--spawn: cannot enter" "$BATS_TEST_TMPDIR/nowhere"
  keep_row plain _spawn_refuses "is not a git repo" "$BATS_TEST_TMPDIR/plain"
  keep_row separate _spawn_refuses "does not end in /.git" "$BATS_TEST_TMPDIR/sep"
  finish_rows 3
}

@test "1687: --spawn refuses while any crew in the repo is live, or crew crews fails" {
  _spawn_setup
  _spawn_bus
  begin_rows
  crews_tsv "$(printf 'c1\t5\t5\t1\t999999\tno')" "$(printf 'c2\t5\t5\t1\t4321\tyes')" >"$STUB_DIR/crews.tsv"
  keep_row live _spawn_refuses "dispatcher: --spawn: crew c2's dispatcher is live in this repo — ask it instead"
  touch "$STUB_DIR/crews.fail"
  keep_row crews-fails _spawn_refuses "dispatcher: --spawn: 'crew crews' failed"
  finish_rows 2
  [ ! -e "$SPAWN_MARKER" ]
  [ ! -e "$SPAWN_REPO/.git/crew/.spawn.lock" ]
}

# The spawned claude dispatcher pre-trusts its checkout, so spawn must not reach
# a clone crew never knew.
@test "1687: --spawn refuses a repo with no crew bus, or a symlinked one" {
  _spawn_setup
  mkdir "$BATS_TEST_TMPDIR/elsewhere"
  begin_rows
  keep_row missing _spawn_refuses "dispatcher: --spawn: $SPAWN_REPO has no crew bus ($SPAWN_REPO/.git/crew) — spawn starts dispatchers only in repos crew already knows; start the first one by hand"
  [ ! -s "$STUB_LOG" ]
  [ ! -e "$SPAWN_REPO/.git/crew" ]
  ln -s "$BATS_TEST_TMPDIR/elsewhere" "$SPAWN_REPO/.git/crew"
  keep_row symlink _spawn_refuses "has no crew bus ($SPAWN_REPO/.git/crew)"
  [ ! -s "$STUB_LOG" ]
  finish_rows 2
  [ -z "$(ls -A "$BATS_TEST_TMPDIR/elsewhere")" ]
}

@test "1687: --spawn refuses while another --spawn in the repo holds the lock" {
  _spawn_setup
  mkdir -p "$SPAWN_REPO/.git/crew/.spawn.lock"
  _spawn_refuses "another --spawn in this repo is in progress"
  [ -d "$SPAWN_REPO/.git/crew/.spawn.lock" ]
  [ ! -e "$SPAWN_MARKER" ]
}

@test "1687: --spawn starts a new crew in a repo with a crew bus but no crew, as an argv with a clean identity" {
  _spawn_setup
  _spawn_bus
  CREW_OVERSEER=host CREW_WORKER_ID=w1 CREW_ROLE_ID=r1 run --separate-stderr run_launcher --spawn "$SPAWN_REPO"
  live_pid=$(cat "$STUB_DIR/dispatcher.pid")
  [ "$status" -eq 0 ]
  [ "$output" = "dispatcher: spawned crew c-new in pane %9" ]
  grep -qx new "$STUB_LOG"
  grep -qx 'crews --home' "$STUB_LOG"
  _want_new_window_argv "$SPAWN_REPO"
  printf '%s\n' respawn-pane -k -t %9 -c "$SPAWN_REPO" -e CREW_ID=c-new -- \
    env -u CREW_OVERSEER -u CREW_SUPER -u CREW_WORKER_ID -u CREW_ROLE_ID dispatcher \
    >"$BATS_TEST_TMPDIR/want.argv"
  diff "$BATS_TEST_TMPDIR/want.argv" "$STUB_DIR/respawn-pane.argv"
  [ -z "$(cat "$STUB_DIR/dispatcher.argv")" ]
  [ "$(cat "$STUB_DIR/dispatcher.env")" = "CREW_ID=c-new CREW_OVERSEER=UNSET CREW_WORKER_ID=UNSET CREW_ROLE_ID=UNSET" ]
  _assert_clean_argv
  _assert_kept_then_respawned
  grep -qx 'set-option -p -t %9 remain-on-exit off' "$STUB_LOG"
  [ ! -e "$SPAWN_REPO/.git/crew/.spawn.lock" ]
  [[ $(cat "$SPAWN_MARKER") =~ ^[0-9]+$ ]]
}

@test "1687: --spawn refuses a second spawn in the repo within 30 min, and passes an older marker" {
  _spawn_setup
  _spawn_bus
  run run_launcher --spawn "$SPAWN_REPO"
  [ "$status" -eq 0 ]
  live_pid=$(cat "$STUB_DIR/dispatcher.pid")
  kill "$live_pid"
  live_pid=""
  crews_tsv "$(printf 'c-new\t5\t5\t1\t999999\tno')" >"$STUB_DIR/crews.tsv"
  begin_rows
  keep_row recent _spawn_refuses "a dispatcher was spawned in this repo within the last 30 min"
  echo $(($(date +%s) + 3000)) >"$SPAWN_MARKER"
  keep_row future _spawn_refuses "within the last 30 min"
  echo soon >"$SPAWN_MARKER"
  keep_row garbage _spawn_refuses "within the last 30 min"
  finish_rows 3
  [ "$(cat "$SPAWN_MARKER")" = soon ]
  echo $(($(date +%s) - 1801)) >"$SPAWN_MARKER"
  rm "$SPAWN_REPO/.git/crew/crews/c-new/pid"
  run run_launcher --spawn "$SPAWN_REPO"
  live_pid=$(cat "$STUB_DIR/dispatcher.pid")
  [ "$status" -eq 0 ]
  [[ "$output" == *"spawned crew c-new in pane %9"* ]]
}

# --overseer: the one-per-host fleet session, started outside any repo.
_overseer_setup() {
  OVERSEER_ROOT="$BATS_TEST_TMPDIR/repos"
  mkdir -p "$OVERSEER_ROOT"
  cd "$OVERSEER_ROOT"
  export XDG_STATE_HOME="$BATS_TEST_TMPDIR/state"
  unset CREW_SWEEP_ROOTS CREW_OVERSEER
  OVERSEER_HOST=$(uname -n)
  OVERSEER_HOST=${OVERSEER_HOST%%.*}
  local shipped_protocols="$BATS_TEST_DIRNAME/../adapters/core/protocols"
  cp "$shipped_protocols/OVERSEER_PROTOCOL.claude.md" \
    "$shipped_protocols/OVERSEER_PROTOCOL.pi.md" \
    "$DISPATCHER_PROTOCOL_DIR/"
  cat >"$STUB_DIR/claude" <<'ENGINE'
#!/usr/bin/env bash
printf 'claude env CREW_ID=%s CREW_OVERSEER=%s CREW_SWEEP_ROOTS=%s\n' "${CREW_ID-UNSET}" "${CREW_OVERSEER-UNSET}" "${CREW_SWEEP_ROOTS-UNSET}" >>"$STUB_LOG"
printf 'claude argv %s\n' "$*" >>"$STUB_LOG"
exit 0
ENGINE
  chmod +x "$STUB_DIR/claude"
}

# _overseer_tmux <pane> <pid> <role> — a tmux whose one pane runs <pid> and
# carries @crew_role <role>.
_overseer_tmux() {
  cat >"$STUB_DIR/tmux" <<STUB
#!/usr/bin/env bash
printf '%s\n' "\$*" >>"\$STUB_LOG"
case "\$1 \$2" in
"list-panes -a") printf '%s %s\n' '$1' '$2' ;;
"display-message -p") printf '%s\n' '$3' ;;
esac
exit 0
STUB
  chmod +x "$STUB_DIR/tmux"
}

@test "overseer: refuses inside a git repo" {
  _overseer_setup
  cd "$TEST_REPO"
  run run_launcher --overseer
  [ "$status" -eq 2 ]
  [[ "$output" == *"not inside one"* ]]
}

@test "overseer: refuses --new, --fresh, --note, --relaunch and task words" {
  _overseer_setup
  begin_rows
  keep_row new _fresh_refusal_row 2 "--overseer takes no" --overseer --new
  keep_row fresh _fresh_refusal_row 2 "--overseer takes no" --overseer --fresh
  keep_row note _fresh_refusal_row 2 "--overseer takes no" --overseer --note /dev/null
  keep_row relaunch _fresh_refusal_row 2 "--overseer takes no" --overseer --relaunch c1
  keep_row task _fresh_refusal_row 2 "--overseer takes no" --overseer fix it
  finish_rows 5
}

@test "overseer: refuses codex and cursor" {
  _overseer_setup
  begin_rows
  keep_row codex _fresh_refusal_row 2 "--overseer is claude and pi only" --overseer --agent codex
  keep_row cursor _fresh_refusal_row 2 "--overseer is claude and pi only" --overseer --agent cursor
  finish_rows 2
}

@test "overseer: loads the shipped OVERSEER_PROTOCOL" {
  _overseer_setup
  # The installed render is the shipped one, not a stub.
  grep -q 'Cold start' "$DISPATCHER_PROTOCOL_DIR/OVERSEER_PROTOCOL.claude.md"
  [ "$(cat "$DISPATCHER_PROTOCOL_DIR/OVERSEER_PROTOCOL.claude.md")" = \
    "$(cat "$BATS_TEST_DIRNAME/../adapters/core/protocols/OVERSEER_PROTOCOL.claude.md")" ]
  run run_launcher --overseer
  [ "$status" -eq 0 ]
  [[ "$output" != *"OVERSEER_PROTOCOL missing"* ]]
  grep -q -- "--append-system-prompt-file $DISPATCHER_PROTOCOL_DIR/OVERSEER_PROTOCOL.claude.md" "$STUB_LOG"
}

@test "overseer: refuses with OVERSEER_PROTOCOL missing when the file is absent" {
  _overseer_setup
  rm "$DISPATCHER_PROTOCOL_DIR/OVERSEER_PROTOCOL.claude.md"
  run run_launcher --overseer
  [ "$status" -eq 1 ]
  [[ "$output" == *"OVERSEER_PROTOCOL missing"* ]]
  [ ! -e "$XDG_STATE_HOME/crew/overseer/pid" ]
}

@test "overseer: exports CREW_OVERSEER and CREW_SWEEP_ROOTS, never CREW_ID, loads the protocol, never registers" {
  _overseer_setup
  CREW_ID=inherited run run_launcher --overseer
  [ "$status" -eq 0 ]
  grep -qx "claude env CREW_ID=UNSET CREW_OVERSEER=$OVERSEER_HOST CREW_SWEEP_ROOTS=$OVERSEER_ROOT" "$STUB_LOG"
  grep -q -- "--append-system-prompt-file $DISPATCHER_PROTOCOL_DIR/OVERSEER_PROTOCOL.claude.md" "$STUB_LOG"
  grep -q "OVERSEER_PROTOCOL.md \"Cold start\"" "$STUB_LOG"
  if grep -qE '^(register|new)( |$)' "$STUB_LOG"; then return 1; fi
  [[ "$output" != *"crew id:"* ]]
  [ ! -e "$XDG_STATE_HOME/crew/overseer/pid" ]
}

@test "overseer: keeps an exported CREW_SWEEP_ROOTS" {
  _overseer_setup
  CREW_SWEEP_ROOTS=/elsewhere run run_launcher --overseer
  [ "$status" -eq 0 ]
  grep -q "CREW_SWEEP_ROOTS=/elsewhere" "$STUB_LOG"
}

@test "overseer: stamps its pane @crew_role overseer in tmux" {
  _overseer_setup
  TMUX=/tmp/fake,1,0 TMUX_PANE=%4 run run_launcher --overseer
  [ "$status" -eq 0 ]
  grep -qx 'set-option -p -t %4 @crew_role overseer' "$STUB_LOG"
  if grep -q 'set-window-option' "$STUB_LOG"; then return 1; fi
}

@test "overseer: a live owner gets the client switched to its pane" {
  _overseer_setup
  sleep 300 &
  live_pid=$!
  mkdir -p "$XDG_STATE_HOME/crew/overseer"
  printf '%s\n' "$live_pid" >"$XDG_STATE_HOME/crew/overseer/pid"
  _overseer_tmux '%7' "$live_pid" overseer
  TMUX=/tmp/fake,1,0 TMUX_PANE=%1 run run_launcher --overseer
  [ "$status" -eq 0 ]
  [[ "$output" == *"%7"* ]]
  grep -qx 'switch-client -t %7' "$STUB_LOG"
  if grep -q '^claude' "$STUB_LOG"; then return 1; fi
  [ "$(cat "$XDG_STATE_HOME/crew/overseer/pid")" = "$live_pid" ]
}

@test "overseer: a live owner outside tmux refuses" {
  _overseer_setup
  sleep 300 &
  live_pid=$!
  mkdir -p "$XDG_STATE_HOME/crew/overseer"
  printf '%s\n' "$live_pid" >"$XDG_STATE_HOME/crew/overseer/pid"
  run run_launcher --overseer
  [ "$status" -eq 1 ]
  [[ "$output" == *"already running"* ]]
  if grep -q '^claude' "$STUB_LOG"; then return 1; fi
}

@test "overseer: a stale pid file is replaced" {
  _overseer_setup
  mkdir -p "$XDG_STATE_HOME/crew/overseer"
  printf '%s\n' 2147483646 >"$XDG_STATE_HOME/crew/overseer/pid"
  run run_launcher --overseer
  [ "$status" -eq 0 ]
  grep -q "CREW_OVERSEER=$OVERSEER_HOST" "$STUB_LOG"
}

@test "overseer: a pid file whose owner is not an overseer pane is stale" {
  _overseer_setup
  sleep 300 &
  live_pid=$!
  mkdir -p "$XDG_STATE_HOME/crew/overseer"
  printf '%s\n' "$live_pid" >"$XDG_STATE_HOME/crew/overseer/pid"
  _overseer_tmux '%7' "$live_pid" ''
  TMUX=/tmp/fake,1,0 TMUX_PANE=%1 run run_launcher --overseer
  [ "$status" -eq 0 ]
  if grep -q '^switch-client' "$STUB_LOG"; then return 1; fi
  grep -q "CREW_OVERSEER=$OVERSEER_HOST" "$STUB_LOG"
}

@test "overseer: clears its pane stamp on exit and drops inherited worker and role ids" {
  _overseer_setup
  CREW_WORKER_ID=w CREW_ROLE_ID=r TMUX=/tmp/fake,1,0 TMUX_PANE=%4 run run_launcher --overseer
  [ "$status" -eq 0 ]
  grep -qx 'set-option -pu -t %4 @crew_role' "$STUB_LOG"
  [ "$(grep -nx 'set-option -p -t %4 @crew_role overseer' "$STUB_LOG" | cut -d: -f1)" -lt "$(grep -nx 'set-option -pu -t %4 @crew_role' "$STUB_LOG" | cut -d: -f1)" ]
}

@test "overseer: a normal dispatcher clears a stale overseer stamp" {
  TMUX=/tmp/fake,1,0 TMUX_PANE=%4 CREW_ID=c1 run run_launcher
  [ "$status" -eq 0 ]
  grep -qx 'set-option -pu -t %4 @crew_role' "$STUB_LOG"
}

# The standalone `overseer` command (adapters/core/overseer.sh) resolves the
# folder holding the user's repos, refuses a bad root, then cd's there and
# execs `dispatcher --overseer "$@"`. Resolution order: overseer.root setting,
# then the first CREW_SWEEP_ROOTS entry, then $HOME.
@test "overseer command: the setting picks the root and forwards the flags" {
  local root="$BATS_TEST_TMPDIR/setting-repos"
  local sweep="$BATS_TEST_TMPDIR/sweep-other"
  mkdir -p "$root" "$sweep"
  _dispatcher_settings "{\"overseer\":{\"root\":\"$root\"}}"
  cd "$TEST_REPO"
  : >"$STUB_LOG"
  CREW_SWEEP_ROOTS="$sweep" run run_overseer --agent pi --model m --effort low
  [ "$status" -eq 0 ]
  grep -qx "cwd=$root argv=--overseer --agent pi --model m --effort low" "$STUB_LOG"
}

@test "overseer command: CREW_SWEEP_ROOTS picks its first entry" {
  local a="$BATS_TEST_TMPDIR/sweep-a" b="$BATS_TEST_TMPDIR/sweep-b"
  mkdir -p "$a" "$b"
  rm -f "$XDG_CONFIG_HOME/dispatcher/settings.json"
  cd "$TEST_REPO"
  : >"$STUB_LOG"
  CREW_SWEEP_ROOTS="$a:$b" run run_overseer
  [ "$status" -eq 0 ]
  grep -qx "cwd=$a argv=--overseer" "$STUB_LOG"
}

@test "overseer command: CREW_SWEEP_ROOTS skips an empty leading field" {
  local a="$BATS_TEST_TMPDIR/sweep-empty-a"
  mkdir -p "$a"
  rm -f "$XDG_CONFIG_HOME/dispatcher/settings.json"
  cd "$TEST_REPO"
  : >"$STUB_LOG"
  CREW_SWEEP_ROOTS=":$a" run run_overseer
  [ "$status" -eq 0 ]
  grep -qx "cwd=$a argv=--overseer" "$STUB_LOG"
}

@test "overseer command: CREW_SWEEP_ROOTS splits on newlines too" {
  local a="$BATS_TEST_TMPDIR/sweep-nl-a" b="$BATS_TEST_TMPDIR/sweep-nl-b"
  mkdir -p "$a" "$b"
  rm -f "$XDG_CONFIG_HOME/dispatcher/settings.json"
  cd "$TEST_REPO"
  : >"$STUB_LOG"
  CREW_SWEEP_ROOTS="$a
$b" run run_overseer
  [ "$status" -eq 0 ]
  grep -qx "cwd=$a argv=--overseer" "$STUB_LOG"
}

@test "overseer command: falls back to HOME" {
  local home="$BATS_TEST_TMPDIR/home"
  mkdir -p "$home"
  rm -f "$XDG_CONFIG_HOME/dispatcher/settings.json"
  cd "$TEST_REPO"
  : >"$STUB_LOG"
  HOME="$home" run run_overseer
  [ "$status" -eq 0 ]
  grep -qx "cwd=$home argv=--overseer" "$STUB_LOG"
}

@test "overseer command: a root inside a git repo refuses with a clear message" {
  _dispatcher_settings "{\"overseer\":{\"root\":\"$TEST_REPO\"}}"
  : >"$STUB_LOG"
  run run_overseer
  [ "$status" -eq 2 ]
  [[ "$output" == *"inside a git repo"* ]]
  if grep -q '^cwd=' "$STUB_LOG"; then return 1; fi
}

@test "overseer command: a non-existent root refuses with a clear message" {
  _dispatcher_settings "{\"overseer\":{\"root\":\"$BATS_TEST_TMPDIR/missing\"}}"
  : >"$STUB_LOG"
  run run_overseer
  [ "$status" -eq 2 ]
  [[ "$output" == *"not a directory"* ]]
  if grep -q '^cwd=' "$STUB_LOG"; then return 1; fi
}

@test "overseer command: an invalid settings file surfaces the resolver error" {
  _dispatcher_settings '{"overseer":{"root":7}}'
  : >"$STUB_LOG"
  run run_overseer
  [ "$status" -eq 1 ]
  [[ "$output" == *"must be an absolute path string"* ]]
  if grep -q '^cwd=' "$STUB_LOG"; then return 1; fi
}

# ---- #1588: remux relaunch stamping ----------------------------------------

_remux_refused() { # dir crew argv... — rc 1 and an empty outvar
  (
    # shellcheck source=/dev/null
    source "$BATS_TEST_DIRNAME/../adapters/core/launcher-common.sh"
    out=stale
    rc=0
    remux_command out "$@" || rc=$?
    [ "$rc" -eq 1 ] && [ -z "$out" ]
  )
}

@test "1588: remux_command quotes every word exactly" {
  run bash -c 'source "$1"; remux_command out /r/x c1 dispatch resume --exec; printf "%s" "$out"' _ \
    "$BATS_TEST_DIRNAME/../adapters/core/launcher-common.sh"
  [ "$status" -eq 0 ]
  [ "$output" = "cd '/r/x' && exec env CREW_ID='c1' 'dispatch' 'resume' '--exec'" ]
}

@test "1588: remux_command refuses unsafe or empty words" {
  _remux_refused "/r/it's" c1 dispatch
  _remux_refused '/r/a\b' c1 dispatch
  _remux_refused $'/r/a\nb' c1 dispatch
  _remux_refused $'/r/a\tb' c1 dispatch
  _remux_refused '' c1 dispatch
  _remux_refused /r/x "c'1" dispatch
  _remux_refused /r/x 'c\1' dispatch
  _remux_refused /r/x $'c\n1' dispatch
  _remux_refused /r/x '' dispatch
  _remux_refused /r/x c1 dispatch "a'b"
  _remux_refused /r/x c1 dispatch 'a\b'
  _remux_refused /r/x c1 dispatch $'a\tb'
  _remux_refused /r/x c1 dispatch ''
}

@test "1588: remux_command round-trips hostile words through bash, sh and fish" {
  local d="$BATS_TEST_TMPDIR/sp ace "'$HOME`id`;*'
  mkdir -p "$d"
  local tool="$BATS_TEST_TMPDIR/bin"
  mkdir -p "$tool"
  cat >"$tool/rt-tool" <<'TOOL'
#!/usr/bin/env bash
{ printf 'PWD=%s\n' "$PWD"; printf 'CREW_ID=%s\n' "$CREW_ID"; printf 'ARG=%s\n' "$@"; } >"$RT_LOG"
TOOL
  chmod +x "$tool/rt-tool"
  local cmd
  # shellcheck source=/dev/null
  source "$BATS_TEST_DIRNAME/../adapters/core/launcher-common.sh"
  remux_command cmd "$d" c1 rt-tool 'a b' '$(touch pwned)'
  export RT_LOG="$BATS_TEST_TMPDIR/rt.log"
  local sh
  for sh in bash sh fish; do
    if ! command -v "$sh" >/dev/null; then
      echo "skipping $sh leg: not installed" >&3
      continue
    fi
    : >"$RT_LOG"
    PATH="$tool:$PATH" "$sh" -c "$cmd"
    [ "$(sed -n 1p "$RT_LOG")" = "PWD=$d" ]
    [ "$(sed -n 2p "$RT_LOG")" = "CREW_ID=c1" ]
    [ "$(sed -n 3p "$RT_LOG")" = "ARG=a b" ]
    [ "$(sed -n 4p "$RT_LOG")" = 'ARG=$(touch pwned)' ]
    [ "$(wc -l <"$RT_LOG")" -eq 4 ]
    [ -z "$(find "$BATS_TEST_TMPDIR" -name pwned)" ]
  done
}

@test "1588: remux_stamp, remux_pin_clear and remux_clear issue the exact tmux calls" {
  # shellcheck source=/dev/null
  source "$BATS_TEST_DIRNAME/../adapters/core/launcher-common.sh"
  : >"$STUB_LOG"
  remux_stamp %7 "cd '/r' && exec env CREW_ID='c' 'x'"
  [ "$(cat "$STUB_LOG")" = "set-option -p -t %7 @remux_relaunch cd '/r' && exec env CREW_ID='c' 'x'
set-option -p -t %7 @remux_relaunch_pinned 1
set-option -pu -t %7 @remux_relaunch_owner" ]
  : >"$STUB_LOG"
  remux_pin_clear %7
  [ "$(cat "$STUB_LOG")" = "set-option -p -t %7 @remux_relaunch_pinned 1
set-option -pu -t %7 @remux_relaunch
set-option -pu -t %7 @remux_relaunch_owner" ]
  : >"$STUB_LOG"
  remux_clear %7
  [ "$(cat "$STUB_LOG")" = "set-option -pu -t %7 @remux_relaunch
set-option -pu -t %7 @remux_relaunch_pinned" ]
}

# _remux_engine <bin> [body] — an engine that logs ENGINE <bin>, then runs body.
_remux_engine() {
  printf '#!/usr/bin/env bash\necho "ENGINE %s" >>"$STUB_LOG"\n%s\n' "$1" "${2:-}" >"$STUB_DIR/$1"
  chmod +x "$STUB_DIR/$1"
}

# _remux_set_lines — the @remux_relaunch set-option calls with a value.
_remux_set_lines() { grep -E '^set-option -p -t %1 @remux_relaunch ' "$STUB_LOG" || true; }

# _engine_line — the line number of the engine's own log line.
_engine_line() { grep -n '^ENGINE ' "$STUB_LOG" | head -1 | cut -d: -f1; }

_remux_launch() { # engine [launcher args...]
  local bin=$1
  shift
  _remux_engine "$bin" "${REMUX_BODY:-}"
  TMUX=/tmp/fake,1,0 TMUX_PANE=%1 CREW_ID=c1 run run_launcher "$@"
}

@test "1588: launcher stamps the pinned relaunch before the engine starts" {
  _remux_launch claude
  [ "$status" -eq 0 ]
  want="set-option -p -t %1 @remux_relaunch cd '$PWD' && exec env CREW_ID='c1' 'env' '-u' 'CREW_OVERSEER' 'dispatcher' '--fresh' '--no-note' '--agent' 'claude' '--model' 'opus' '--effort' 'high' '--autocompact' '400000'"
  [ "$(_remux_set_lines)" = "$want" ]
  stamp=$(grep -nxF "$want" "$STUB_LOG" | cut -d: -f1)
  pin=$(grep -nx 'set-option -p -t %1 @remux_relaunch_pinned 1' "$STUB_LOG" | head -1 | cut -d: -f1)
  owner=$(grep -nx 'set-option -pu -t %1 @remux_relaunch_owner' "$STUB_LOG" | head -1 | cut -d: -f1)
  eng=$(_engine_line)
  [ "$stamp" -lt "$pin" ] && [ "$pin" -lt "$owner" ] && [ "$owner" -lt "$eng" ]
}

@test "1588: launcher stamps for every engine, never a pin-clear" {
  for bin in claude pi codex cursor-agent agy; do
    : >"$STUB_LOG"
    agent=${bin%-agent}
    want=$agent
    [ "$bin" != cursor-agent ] || want=grok
    _remux_launch "$bin" --agent "$agent"
    [ "$status" -eq 0 ]
    [ "$(_remux_set_lines | wc -l)" = 1 ]
    [[ "$(_remux_set_lines)" == *"'--agent' '$want'"* ]]
  done
}

@test "1588: launcher clears both options on a normal engine exit" {
  _remux_launch claude
  [ "$status" -eq 0 ]
  eng=$(_engine_line)
  a=$(grep -nx 'set-option -pu -t %1 @remux_relaunch' "$STUB_LOG" | tail -1 | cut -d: -f1)
  b=$(grep -nx 'set-option -pu -t %1 @remux_relaunch_pinned' "$STUB_LOG" | tail -1 | cut -d: -f1)
  [ "$a" -gt "$eng" ] && [ "$b" -gt "$eng" ]
}

@test "1588: launcher leaves the stamp when the engine dies by a signal" {
  _real_crew_logged
  REMUX_BODY='exit 137' _remux_launch claude
  [ "$status" -eq 137 ]
  eng=$(_engine_line)
  [ "$(_remux_set_lines | wc -l)" = 1 ]
  if tail -n +"$((eng + 1))" "$STUB_LOG" | grep -q '@remux_relaunch'; then return 1; fi
}

@test "1588: launcher clears both options when the launch loop refuses" {
  export HOME="$BATS_TEST_TMPDIR/home"
  git remote add origin git@github.com:noamsto/dispatcher.git
  _dispatcher_settings '{"dispatcherMcp":{"noamsto/dispatcher":["analytics"]}}'
  _remux_engine claude
  TMUX=/tmp/fake,1,0 TMUX_PANE=%1 CREW_ID=c1 run run_launcher
  [ "$status" -eq 1 ]
  [[ "$output" == *"config is missing"* ]]
  [ "$(_remux_set_lines | wc -l)" = 1 ]
  grep -qx 'set-option -p -t %1 @remux_relaunch_pinned 1' "$STUB_LOG"
  [ "$(grep -cx 'set-option -pu -t %1 @remux_relaunch' "$STUB_LOG")" -ge 1 ]
  [ "$(grep -cx 'set-option -pu -t %1 @remux_relaunch_pinned' "$STUB_LOG")" -ge 1 ]
  if grep -q '^ENGINE ' "$STUB_LOG"; then return 1; fi
}

@test "1588: launcher leaves the stamp when it is hung up" {
  _real_crew_logged
  REMUX_BODY='kill -HUP $PPID; sleep 5' _remux_launch claude
  [ "$status" -eq 129 ]
  eng=$(_engine_line)
  [ "$(_remux_set_lines | wc -l)" = 1 ]
  if tail -n +"$((eng + 1))" "$STUB_LOG" | grep -q '@remux_relaunch'; then return 1; fi
}

@test "1744: a final exit closes the dash children of the pane, after the remux clear" {
  _remux_launch claude
  [ "$status" -eq 0 ]
  [ "$(grep -cx 'close-children %1' "$STUB_LOG")" = 1 ]
  clear=$(grep -nx 'set-option -pu -t %1 @remux_relaunch' "$STUB_LOG" | tail -1 | cut -d: -f1)
  close=$(grep -nx 'close-children %1' "$STUB_LOG" | cut -d: -f1)
  eng=$(_engine_line)
  [ "$eng" -lt "$clear" ] && [ "$clear" -lt "$close" ]
}

@test "1744: a hung-up launcher still closes the dash children" {
  _real_crew_logged
  REMUX_BODY='kill -HUP $PPID; sleep 5' _remux_launch claude
  [ "$status" -eq 129 ]
  [ "$(grep -cx 'close-children %1' "$STUB_LOG")" = 1 ]
}

@test "1744: a --fresh handoff iteration does not close the dash, the final exit does" {
  _handoff_setup
  _engine_stub claude "$_handoff_body"
  TMUX=/tmp/fake,1,0 TMUX_PANE=%1 CREW_ID=c1 run --separate-stderr run_launcher
  [ "$status" -eq 0 ]
  [ "$(_launches)" = 2 ]
  [ "$(grep -cx 'close-children %1' "$STUB_LOG")" = 1 ]
}

@test "1744: with tmux-pane-chain absent the exit still succeeds" {
  rm "$STUB_DIR/tmux-pane-chain"
  _remux_engine claude
  PATH="$(path_without_real tmux-pane-chain)" TMUX=/tmp/fake,1,0 TMUX_PANE=%1 CREW_ID=c1 run run_launcher
  [ "$status" -eq 0 ]
  if grep -q 'close-children' "$STUB_LOG"; then return 1; fi
}

@test "1744: the close helper does nothing without tmux or a pane" {
  : >"$STUB_LOG"
  TMUX='' run bash -c 'source "$1"; _close_crew_dash_children %1' _ "$BATS_TEST_DIRNAME/../adapters/core/launcher-common.sh"
  [ "$status" -eq 0 ]
  TMUX=/tmp/fake,1,0 run bash -c 'source "$1"; _close_crew_dash_children ""' _ "$BATS_TEST_DIRNAME/../adapters/core/launcher-common.sh"
  [ "$status" -eq 0 ]
  if grep -q 'close-children' "$STUB_LOG"; then return 1; fi
}

@test "1588: launcher pin-clears when crew register is refused" {
  # An adopted crew whose recorded pid is alive but has no pane: register
  # refuses it, and the launcher still starts (the #929 tolerance).
  sleep 30 &
  live_pid=$!
  stub_crew_table "$(crews_tsv "$(printf 'c-live\t5\t5\t1\t%s\tyes' "$live_pid")")"
  cat >"$STUB_DIR/crew" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_LOG"
case "$1" in
crews) cat "$STUB_DIR/crews.tsv" ;;
register) exit 1 ;;
esac
exit 0
STUB
  _remux_engine claude
  TMUX=/tmp/fake,1,0 TMUX_PANE=%1 run run_launcher
  [ "$status" -eq 0 ]
  [ -z "$(_remux_set_lines)" ]
  grep -qx 'set-option -p -t %1 @remux_relaunch_pinned 1' "$STUB_LOG"
  grep -qx 'set-option -pu -t %1 @remux_relaunch' "$STUB_LOG"
  grep -q '^ENGINE claude' "$STUB_LOG"
}

@test "1588: launcher pin-clears from a directory whose path has a quote" {
  mkdir -p "$BATS_TEST_TMPDIR/it's"
  cd "$BATS_TEST_TMPDIR/it's"
  git init -q .
  _remux_launch claude
  [ "$status" -eq 0 ]
  [ -z "$(_remux_set_lines)" ]
  grep -qx 'set-option -p -t %1 @remux_relaunch_pinned 1' "$STUB_LOG"
}

@test "1588: launcher touches no remux option outside tmux" {
  _remux_engine claude
  CREW_ID=c1 run run_launcher
  [ "$status" -eq 0 ]
  if grep -q '@remux_' "$STUB_LOG"; then return 1; fi
}

@test "1588: the overseer touches no remux option" {
  _overseer_setup
  TMUX=/tmp/fake,1,0 TMUX_PANE=%1 run run_launcher --overseer
  [ "$status" -eq 0 ]
  if grep -q '@remux_' "$STUB_LOG"; then return 1; fi
}

@test "1588: a deregistered crew still relaunches through the restore command" {
  stub_crew_table "$(crews_tsv "$(printf 'c1\t5\t5\t0\t998\tno')")"
  _engine_stub claude
  CREW_ID=c1 run run_launcher --fresh --no-note --agent claude --model opus --effort high --autocompact 300000
  [ "$status" -eq 0 ]
  [ "$(_launches)" = 1 ]
}

@test "a launch with no user settings file hints at setup on stderr and does not prompt" {
  rm "$XDG_CONFIG_HOME/dispatcher/settings.json"
  CREW_ID=c1 run --separate-stderr run_launcher --agent pi </dev/null
  [ "$status" -eq 0 ]
  [[ "$stderr" == *"no user settings — run 'dispatcher setup'"* ]]
  [[ "$output" != *"no user settings"* ]]
}

@test "a launch with a user settings file prints no setup hint" {
  CREW_ID=c1 run --separate-stderr run_launcher --agent pi
  [ "$status" -eq 0 ]
  [[ "$stderr" != *"dispatcher setup"* ]]
}

@test "an overseer launch prints no setup hint" {
  rm "$XDG_CONFIG_HOME/dispatcher/settings.json"
  printf 'overseer\n' >"$DISPATCHER_PROTOCOL_DIR/OVERSEER_PROTOCOL.pi.md"
  run --separate-stderr run_launcher --overseer --agent pi
  [[ "$stderr" != *"dispatcher setup"* ]]
}

@test "dispatcher setup hands off to the setup script, not a session" {
  printf '#!/usr/bin/env bash\nprintf "setup-stub %%s\\n" "$*"\n' >"$BATS_TEST_TMPDIR/setup-stub"
  chmod +x "$BATS_TEST_TMPDIR/setup-stub"
  DISPATCHER_SETUP_BIN="$BATS_TEST_TMPDIR/setup-stub" run run_launcher setup --yes
  [ "$status" -eq 0 ]
  [ "$output" = "setup-stub --yes" ]
  [ ! -s "$STUB_LOG" ]
}

# ---- #1747: crew layout 2 ----

# A directory that is no git repo, as the cwd of a launch.
_outside_repo() {
  export GIT_CEILING_DIRECTORIES="$BATS_TEST_TMPDIR"
  NOREPO="$BATS_TEST_TMPDIR/norepo"
  mkdir -p "$NOREPO"
  cd "$NOREPO"
}

_l2_dir() { "$CREW" where --dir --crew "$1"; }

@test "1747: layout 2 registers outside a repo, an in-session --fresh stores its note in the crew's state dir, the exit deregisters" {
  _real_crew_logged
  _engine_stub claude "$_handoff_body"
  umask 077
  export LAUNCHER HANDOFF_NOTE_SRC="$BATS_TEST_TMPDIR/note.md"
  _outside_repo
  CREW_LAYOUT=2 CREW_ID=c-l2 run --separate-stderr run_launcher
  [ "$status" -eq 0 ]
  cmp "$HANDOFF_NOTE_SRC" "$XDG_STATE_HOME/crew/crews/c-l2/handoff/c-l2.md"
  [ "$(_launches)" = 2 ]
  grep -qx 'deregister' "$STUB_LOG"
  [ -d "$XDG_STATE_HOME/crew/crews/c-l2" ]
}

# _outside_handoff <dispatch-repo> — an in-session --fresh from outside a repo,
# its crew holding one blocked worker and, when a repo is given, a dispatch row
# naming it.
_outside_handoff() {
  local body='log=$("$CREW" where --log --crew "$CREW_ID")
printf "%s\n" "{\"ts\":$(date +%s)000,\"crew_id\":\"$CREW_ID\",\"kind\":\"status\",\"from\":\"worker:feat/12-x#s1-1\",\"to\":\"dispatcher:$CREW_ID\",\"body\":{\"state\":\"blocked\",\"detail\":\"which?\"}}" >>"$log"'
  if [ -n "$1" ]; then
    body+='
printf "%s\n" "{\"ts\":1,\"crew_id\":\"$CREW_ID\",\"kind\":\"dispatch\",\"branch\":\"feat/12-x\",\"repo\":\"'$1'\"}" >>"$log"'
  fi
  body+='
printf "queue: #12\n" >"$HANDOFF_NOTE_SRC"
bash -euo pipefail "$LAUNCHER" --fresh --note "$HANDOFF_NOTE_SRC"'
  _real_crew_logged
  _engine_stub claude "$body"
  umask 077
  export LAUNCHER HANDOFF_NOTE_SRC="$BATS_TEST_TMPDIR/note.md"
  _outside_repo
  CREW_ID=c-super run --separate-stderr run_launcher
}

# _seed_policy <git-common-dir> <name> <text> — one standing policy record in
# the repo's policy dir, as `crew policy set` would write it.
_seed_policy() {
  local real dir
  real=$(realpath "$1")
  dir="$XDG_STATE_HOME/crew/policy/$(printf %s "$real" | sha256sum | cut -d' ' -f1)"
  mkdir -p "$dir"
  chmod 700 "$dir"
  printf '{"name":"%s","text":"%s","repo":"%s","by":"owner","host":"h1","uid":%s,"tty":"/dev/pts/9","at":"2026-11-19T01:02:03Z"}\n' \
    "$2" "$3" "$real" "$(id -u)" >"$dir/$2.json"
  chmod 600 "$dir/$2.json"
}

@test "1972: the handoff prompt reads the roster and policy from outside a repo, dispatched repos named" {
  local common
  common=$(git -C "$TEST_REPO" rev-parse --path-format=absolute --git-common-dir)
  _seed_policy "$common" night "merge when green"
  _outside_handoff "$common"
  [ "$status" -eq 0 ]
  [ "$(_launches)" = 2 ]
  prompt=$(cat "$STUB_DIR/last.2")
  [[ "$prompt" == *"blocked at launch: "*"(feat/12-x)"* ]]
  [[ "$prompt" == *"$(dirname "$(realpath "$common")"): 'night' set by owner@h1"* ]]
  [[ "$prompt" == *"merge when green"* ]]
  [[ "$prompt" != *"roster failed at launch"* && "$prompt" != *"reported a problem"* ]]
}

@test "1972: the handoff prompt reads the roster and policy from outside a repo, no repo dispatched" {
  _outside_handoff ""
  [ "$status" -eq 0 ]
  [ "$(_launches)" = 2 ]
  prompt=$(cat "$STUB_DIR/last.2")
  [[ "$prompt" == *"blocked at launch: "*"(feat/12-x)"* ]]
  [[ "$prompt" != *"roster failed at launch"* && "$prompt" != *"reported a problem"* ]]
}

@test "1747: a legacy crew dir keeps a layout-2 launch on layout 1, handoff dir included" {
  _real_crew_logged
  _engine_stub claude "$_handoff_body"
  umask 077
  export LAUNCHER HANDOFF_NOTE_SRC="$BATS_TEST_TMPDIR/note.md"
  mkdir -p "$(_crew_dir c1)"
  CREW_LAYOUT=2 CREW_ID=c1 run --separate-stderr run_launcher
  [ "$status" -eq 0 ]
  cmp "$HANDOFF_NOTE_SRC" "$(_handoff_dir)/c1.md"
  [ ! -e "$XDG_STATE_HOME/crew/crews/c1" ]
}

@test "1747: CREW_LAYOUT in the env beats crewLayout in the settings" {
  _real_crew_logged
  _engine_stub claude 'printf "%s" "$CREW_LAYOUT" >"$STUB_DIR/layout"'
  echo '{"crewLayout":2}' >"$XDG_CONFIG_HOME/dispatcher/settings.json"
  CREW_ID=c-set run run_launcher
  [ "$status" -eq 0 ]
  [ "$(cat "$STUB_DIR/layout")" = 2 ]
  [ -d "$XDG_STATE_HOME/crew/crews/c-set" ]
  CREW_LAYOUT=1 CREW_ID=c-env run run_launcher
  [ "$status" -eq 0 ]
  [ ! -e "$XDG_STATE_HOME/crew/crews/c-env" ]
}

@test "1747: crewLayout defaults to layout 2" {
  _real_crew_logged
  _engine_stub claude 'printf "%s" "$CREW_LAYOUT" >"$STUB_DIR/layout"'
  CREW_ID=c-def run run_launcher
  [ "$status" -eq 0 ]
  [ "$(cat "$STUB_DIR/layout")" = 2 ]
  [ -d "$XDG_STATE_HOME/crew/crews/c-def" ]
}

@test "1747: crewLayout: 1 in the settings keeps a new crew at layout 1" {
  _real_crew_logged
  _engine_stub claude 'printf "%s" "$CREW_LAYOUT" >"$STUB_DIR/layout"'
  echo '{"crewLayout":1}' >"$XDG_CONFIG_HOME/dispatcher/settings.json"
  CREW_ID=c-s1 run run_launcher
  [ "$status" -eq 0 ]
  [ "$(cat "$STUB_DIR/layout")" = 1 ]
  [ ! -e "$XDG_STATE_HOME/crew/crews/c-s1" ]
}

# A dead layout-2 crew c2 (home repo $TEST_REPO, or none when outside) with a
# launch record, behind the relaunch stubs; the dispatcher stub writes the pid
# into the crew's own dir.
_relaunch_l2_setup() { # [outside]
  _relaunch_setup
  [ "${1:-}" != outside ] || _outside_repo
  CREW_LAYOUT=2 CREW_ID=c2 "$CREW" register 999999
  C2="$(_l2_dir c2)"
  printf '%s\n' '{"agent":"claude","model":"sonnet","effort":"max","autocompact":200000}' >"$C2/launch"
  crews_tsv "$(printf 'c2\t5\t5\t1\t999999\tno')" >"$STUB_DIR/crews.tsv"
  cat >"$STUB_DIR/crew" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_LOG"
case "$1" in
crews) cat "$STUB_DIR/crews.tsv" ;;
where | engine-cmd) exec "$CREW" "$@" ;;
esac
exit 0
STUB
  cat >"$STUB_DIR/dispatcher" <<'STUB'
#!/usr/bin/env bash
echo $$ >"$STUB_DIR/dispatcher.pid"
echo $$ >"$("$CREW" where --dir --crew "$CREW_ID")/pid"
exec sleep 15
STUB
}

@test "1747: --relaunch of a dead layout-2 crew succeeds from its state dir" {
  _relaunch_l2_setup
  run run_launcher --relaunch c2 --repo "$TEST_REPO"
  [ "$status" -eq 0 ]
  live_pid=$(cat "$STUB_DIR/dispatcher.pid")
  [[ "$output" == *"relaunched crew c2 in pane %9"* ]]
  [[ $(cat "$C2/relaunch") =~ ^[0-9]+$ ]]
  [ ! -e "$C2/.relaunch.lock" ]
  [ ! -e "$(_crew_dir c2)" ]
}

@test "1747: --relaunch of a live layout-2 crew refuses as before" {
  _relaunch_l2_setup
  crews_tsv "$(printf 'c2\t5\t5\t1\t4321\tyes')" >"$STUB_DIR/crews.tsv"
  : >"$STUB_LOG"
  run run_launcher --relaunch c2 --repo "$TEST_REPO"
  [ "$status" -ne 0 ]
  [[ "$output" == *"crew c2's dispatcher (pid 4321) is still live"* ]]
  _no_new_window
}

@test "1747: --relaunch of a null-home layout-2 crew outside a repo opens the window in the cwd" {
  _relaunch_l2_setup outside
  run run_launcher --relaunch c2
  [ "$status" -eq 0 ]
  live_pid=$(cat "$STUB_DIR/dispatcher.pid")
  grep -qxF "$NOREPO" "$STUB_DIR/new-window.argv"
  [[ $(cat "$C2/relaunch") =~ ^[0-9]+$ ]]
}

@test "1784: --relaunch of a null-home layout-2 crew with --repo refuses, crew's line shown" {
  _relaunch_l2_setup outside
  : >"$STUB_LOG"
  run run_launcher --relaunch c2 --repo "$TEST_REPO"
  [ "$status" -eq 1 ]
  [[ "$output" == *"has no home repo — it cannot be spawned into a repo"* ]]
  _no_new_window
}

@test "1784: --relaunch of a homed layout-2 crew from outside any repo opens the window in its home checkout" {
  _relaunch_l2_setup
  _outside_repo
  run run_launcher --relaunch c2
  [ "$status" -eq 0 ]
  live_pid=$(cat "$STUB_DIR/dispatcher.pid")
  grep -qxF "$TEST_REPO" "$STUB_DIR/new-window.argv"
}

@test "1784: --relaunch of a homed layout-2 crew with --repo naming another repo refuses" {
  _relaunch_l2_setup
  git init -q "$BATS_TEST_TMPDIR/other"
  : >"$STUB_LOG"
  run run_launcher --relaunch c2 --repo "$BATS_TEST_TMPDIR/other"
  [ "$status" -eq 1 ]
  [[ "$output" == *"crew c2 is homed in $TEST_REPO, not $BATS_TEST_TMPDIR/other"* ]]
  _no_new_window
}

@test "1747: --relaunch of a legacy crew outside a repo still refuses" {
  _relaunch_setup
  _outside_repo
  : >"$STUB_LOG"
  run run_launcher --relaunch c1
  [ "$status" -eq 1 ]
  [[ "$output" == *"is not a git repo"* ]]
  _no_new_window
}

@test "1747: a plain dispatcher in a repo switches to the live layout-2 crew" {
  _real_crew_stub
  sleep 30 &
  live_pid=$!
  CREW_LAYOUT=2 CREW_ID=c-l2 "$CREW" register "$live_pid"
  stub_tmux_panes %7 "$live_pid"
  CREW_LAYOUT=2 TMUX=/tmp/fake,1,0 TMUX_PANE=%1 run run_launcher
  [ "$status" -eq 0 ]
  [[ "$output" == *"crew c-l2 already has a live dispatcher in pane %7"* ]]
  grep -qx 'switch-client -t %7' "$STUB_LOG"
}

@test "1747: a plain dispatcher outside a repo switches to the live null-home layout-2 crew" {
  _real_crew_stub
  _outside_repo
  sleep 30 &
  live_pid=$!
  CREW_LAYOUT=2 CREW_ID=c-l2 "$CREW" register "$live_pid"
  stub_tmux_panes %7 "$live_pid"
  CREW_LAYOUT=2 TMUX=/tmp/fake,1,0 TMUX_PANE=%1 run run_launcher
  [ "$status" -eq 0 ]
  [[ "$output" == *"crew c-l2 already has a live dispatcher in pane %7"* ]]
  grep -qx 'switch-client -t %7' "$STUB_LOG"
}

# A layout-2 crew c-l2 whose dispatcher pid is alive with no pane: the launcher
# re-attaches, and `crew register` refuses the live pid.
_l2_register_refused_setup() {
  sleep 30 &
  live_pid=$!
  CREW_LAYOUT=2 CREW_ID=c-l2 "$CREW" register "$live_pid"
  crews_tsv "$(printf 'c-l2\t5\t5\t1\t%s\tyes' "$live_pid")" >"$STUB_DIR/crews.tsv"
  cat >"$STUB_DIR/crew" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_LOG"
case "$1" in
crews) cat "$STUB_DIR/crews.tsv" ;;
register) exit 1 ;;
where | engine-cmd) exec "$CREW" "$@" ;;
esac
exit 0
STUB
  chmod +x "$STUB_DIR/crew"
  _engine_stub claude 'printf "%s" "$DISPATCHER_HANDOFF_DIR" >"$STUB_DIR/handoff-dir"'
}

@test "1747: a refused re-attach to a layout-2 crew in a repo keeps the handoff dir in the crew dir" {
  _l2_register_refused_setup
  CREW_LAYOUT=2 run --separate-stderr run_launcher
  [ "$status" -eq 0 ]
  [[ "$stderr" == *"keeps its live dispatcher pid"* ]]
  [ "$(cat "$STUB_DIR/handoff-dir")" = "$XDG_STATE_HOME/crew/crews/c-l2/handoff" ]
}

@test "1747: a refused re-attach to a layout-2 crew outside a repo keeps the handoff dir in the crew dir" {
  _l2_register_refused_setup
  _outside_repo
  CREW_LAYOUT=2 run --separate-stderr run_launcher
  [ "$status" -eq 0 ]
  [ "$(cat "$STUB_DIR/handoff-dir")" = "$XDG_STATE_HOME/crew/crews/c-l2/handoff" ]
}

@test "1747: crew's stderr on a successful where --dir does not drop a layout-2 crew to the legacy dir" {
  _engine_stub claude 'printf "%s" "$DISPATCHER_HANDOFF_DIR" >"$STUB_DIR/handoff-dir"'
  cat >"$STUB_DIR/crew" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_LOG"
case "$1" in
where) echo "$XDG_STATE_HOME/crew/crews/c-noisy"; echo "crew: note on stderr" >&2 ;;
esac
exit 0
STUB
  chmod +x "$STUB_DIR/crew"
  CREW_LAYOUT=2 CREW_ID=c-noisy run --separate-stderr run_launcher
  [ "$status" -eq 0 ]
  [ "$(cat "$STUB_DIR/handoff-dir")" = "$XDG_STATE_HOME/crew/crews/c-noisy/handoff" ]
  [ -s "$XDG_STATE_HOME/crew/crews/c-noisy/launch" ]
  [[ "$stderr" == *"crew: note on stderr"* ]]
}

@test "1747: --spawn follows a launcher that registers at layout 2 into the crew state dir" {
  _spawn_setup
  _spawn_bus
  cat >"$STUB_DIR/crew" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_LOG"
case "$1" in
new) echo c-new ;;
crews) cat "$STUB_DIR/crews.tsv" ;;
where) exec "$CREW" "$@" ;;
esac
exit 0
STUB
  cat >"$STUB_DIR/dispatcher" <<'STUB'
#!/usr/bin/env bash
echo $$ >"$STUB_DIR/dispatcher.pid"
CREW_LAYOUT=2 "$CREW" register $$
exec sleep 15
STUB
  CREW_LAYOUT=2 run --separate-stderr run_launcher --spawn "$SPAWN_REPO"
  live_pid=$(cat "$STUB_DIR/dispatcher.pid")
  [ "$status" -eq 0 ]
  [ "$output" = "dispatcher: spawned crew c-new in pane %9" ]
  [ -s "$XDG_STATE_HOME/crew/crews/c-new/pid" ]
  [ ! -e "$SPAWN_REPO/.git/crew/crews/c-new" ]
}

@test "dispatcherAgent from settings sets default harness when --agent is omitted" {
  printf '{"dispatcherAgent":"pi","orchestratorDefaults":{"pi":{"model":"openrouter/deepseek/deepseek-v4.1-flash","effort":"high"}}}\n' \
    >"$BATS_TEST_TMPDIR/settings.json"
  cat >"$STUB_DIR/dispatch-config" <<EOF
#!/usr/bin/env bash
if [ "\${1:-}" = "--layers" ]; then
  echo '{"base":"b","user":{"path":"u","present":true},"locked":null}'
else
  cat "$BATS_TEST_TMPDIR/settings.json"
fi
EOF
  chmod +x "$STUB_DIR/dispatch-config"
  DISPATCH_CONFIG_BIN="$STUB_DIR/dispatch-config" run --separate-stderr run_launcher
  [ "$status" -eq 0 ]
  grep -q -- '--thinking high' "$STUB_LOG"
  grep -q 'DISPATCHER_PROTOCOL.pi.md' "$STUB_LOG"
}

@test "--relaunch with no launch record uses dispatcherAgent from settings" {
  _relaunch_setup
  _fake_settings '{"overseer":{"autoStart":true},"dispatcherAgent":"pi","orchestratorDefaults":{"pi":{"model":"openrouter/deepseek/deepseek-v4.1-flash","effort":"high"}}}'
  rm "$C1/launch"
  run run_launcher --relaunch c1 --repo "$TEST_REPO"
  live_pid=$(cat "$STUB_DIR/dispatcher.pid")
  [ "$status" -eq 0 ]
  mapfile -t got <"$STUB_DIR/respawn-pane.argv"
  [ "${got[*]:9}" = "env -u CREW_OVERSEER dispatcher --fresh --no-note --agent pi --model openrouter/deepseek/deepseek-v4.1-flash --effort high --autocompact auto" ]
}

# ---- super: dispatcher --super ----

# _super_engine <bin> [first-launch body] — an engine stub that keeps each
# launch's argv (argv.N), the identity env it saw (env.N), its cwd (cwd.N) and
# a copy of the system prompt file it was handed (protocol.N, protocol-path.N),
# because the launcher deletes the combined file at exit. Only the first launch
# runs the body.
_super_engine() {
  {
    cat <<'EOF'
#!/usr/bin/env bash
n=$(($(cat "$STUB_DIR/launches" 2>/dev/null || echo 0) + 1))
echo "$n" >"$STUB_DIR/launches"
echo ENGINE >>"$STUB_LOG"
pwd -P >"$STUB_DIR/cwd.$n"
printf 'ARG %s\n' "$@" >"$STUB_DIR/argv.$n"
printf 'CREW_SUPER=%s CREW_OVERSEER=%s RC=%s\n' "${CREW_SUPER-UNSET}" "${CREW_OVERSEER-UNSET}" "${DISPATCHER_RC_MARKER-UNSET}" >"$STUB_DIR/env.$n"
printf 'ENABLE_CLAUDEAI_MCP_SERVERS=%s\n' "${ENABLE_CLAUDEAI_MCP_SERVERS-UNSET}" >"$STUB_DIR/mcp.$n"
prev=""
for a in "$@"; do
  case $prev in
  --append-system-prompt-file | --append-system-prompt)
    printf '%s' "$a" >"$STUB_DIR/protocol-path.$n"
    cp -- "$a" "$STUB_DIR/protocol.$n"
    ;;
  esac
  prev=$a
done
[ "$n" = 1 ] || exit 0
EOF
    printf '%s\n' "${2:-}"
  } >"$STUB_DIR/$1"
  chmod +x "$STUB_DIR/$1"
}

# _super_setup — a folder outside any repo to launch from, the shipped
# SUPER_AGENT renders next to the dispatcher fixtures, the real crew behind a
# logging stub (a layout-2 launch outside a repo needs `crew where --dir`), and
# a claude engine stub. The handoff exports are for the relaunch-loop cases.
_super_setup() {
  _real_crew_logged
  export GIT_CEILING_DIRECTORIES="$BATS_TEST_TMPDIR"
  SUPER_ROOT="$BATS_TEST_TMPDIR/repos"
  mkdir -p "$SUPER_ROOT"
  cd "$SUPER_ROOT"
  unset CREW_SWEEP_ROOTS CREW_OVERSEER CREW_SUPER DISPATCHER_RC_MARKER
  SUPER_HOST=$(uname -n)
  SUPER_HOST=${SUPER_HOST%%.*}
  SUPER_RENDERS="$BATS_TEST_DIRNAME/../adapters/core/protocols"
  cp "$SUPER_RENDERS/SUPER_AGENT.claude.md" "$SUPER_RENDERS/SUPER_AGENT.pi.md" "$DISPATCHER_PROTOCOL_DIR/"
  umask 077
  export LAUNCHER HANDOFF_NOTE_SRC="$BATS_TEST_TMPDIR/note.md"
  _super_engine claude
}

_super_settings() { printf '%s\n' "$1" >"$XDG_CONFIG_HOME/dispatcher/settings.json"; }

# _super_assert_protocol <engine> <file> — the file is the dispatcher render,
# one blank line, then the add-on render.
_super_assert_protocol() {
  {
    cat "$DISPATCHER_PROTOCOL_DIR/DISPATCHER_PROTOCOL.$1.md"
    echo
    cat "$SUPER_RENDERS/SUPER_AGENT.$1.md"
  } >"$BATS_TEST_TMPDIR/want-protocol"
  cmp "$BATS_TEST_TMPDIR/want-protocol" "$2"
}

_super_has_arg() { grep -qxF -- "ARG $2" "$STUB_DIR/argv.$1"; }

# The Remote Control name rides in the flag's own word: the value is optional,
# so a separate word starting with - would parse as the next flag.
_super_rc_name() { sed -n 's/^ARG --remote-control=//p' "$STUB_DIR/argv.$1"; }

_super_no_rc() { ! grep -q '^ARG --remote-control' "$STUB_DIR/argv.$1"; }

_super_marker() { echo "$XDG_STATE_HOME/crew/crews/$1/remote-control.on"; }

# _super_refuse_in <dir> <status> <message> args... — a refusal from <dir> that
# launches and registers nothing.
_super_refuse_in() {
  local dir=$1
  shift
  cd "$dir"
  _fresh_refusal_row "$@"
}

# _super_env_row <VAR=val ...> <message> args... — a refusal (exit 2) with
# those vars exported.
_super_env_row() {
  local vars=$1 msg=$2
  shift 2
  # shellcheck disable=SC2163
  export $vars
  _fresh_refusal_row 2 "$msg" "$@"
}

@test "super: refuses \$HOME, and a folder that is an ancestor of it" {
  _super_setup
  begin_rows
  keep_row home _super_refuse_in "$HOME" 2 "never records trust" --super
  keep_row parent _super_refuse_in "$(dirname "$HOME")" 2 "an ancestor of \$HOME" --super
  keep_row root _super_refuse_in / 2 "an ancestor of \$HOME" --super
  finish_rows 3
  [ ! -e "$HOME/.claude.json" ]
}

@test "super: refuses inside a git repo" {
  _super_setup
  cd "$TEST_REPO"
  run run_launcher --super
  [ "$status" -eq 2 ]
  [[ "$output" == *"not inside one"* ]]
  [ ! -s "$STUB_LOG" ]
}

@test "super: refuses --overseer, --spawn, --relaunch, codex and cursor" {
  _super_setup
  begin_rows
  keep_row overseer _fresh_refusal_row 2 "--super takes no --overseer, --spawn or --relaunch" --super --overseer
  keep_row spawn _fresh_refusal_row 2 "--super takes no --overseer, --spawn or --relaunch" --super --spawn "$TEST_REPO"
  keep_row relaunch _fresh_refusal_row 2 "--super takes no --overseer, --spawn or --relaunch" --super --relaunch c1
  keep_row codex _fresh_refusal_row 2 "--super is claude and pi only" --super --agent codex
  keep_row cursor _fresh_refusal_row 2 "--super is claude and pi only" --super --agent cursor
  finish_rows 5
  _super_settings '{"dispatcherAgent":"codex"}'
  _fresh_refusal_row 2 "--super is claude and pi only" --super
}

@test "super: a session is the super agent or the overseer, never both, and nothing registers" {
  _super_setup
  begin_rows
  keep_row super-env-overseer _super_env_row CREW_OVERSEER=h "never both" --super
  keep_row overseer-env-super _super_env_row CREW_SUPER=h "never both" --overseer
  keep_row both-env _super_env_row "CREW_SUPER=h CREW_OVERSEER=h" "never both"
  finish_rows 3
}

@test "super: refuses a layout other than 2" {
  _super_setup
  CREW_LAYOUT=1 CREW_ID=c1 run run_launcher --super
  [ "$status" -eq 2 ]
  [[ "$output" == *"--super needs a layout-2 crew (the crew layout here is 1"* ]]
  if grep -q '^register ' "$STUB_LOG"; then return 1; fi
}

@test "super: superAgent.homeHost names the one host it runs on" {
  _super_setup
  _super_settings '{"superAgent":{"homeHost":"elsewhere"}}'
  CREW_ID=c1 run run_launcher --super
  [ "$status" -eq 1 ]
  [[ "$output" == *"superAgent.homeHost is elsewhere, not this host ($SUPER_HOST)"* ]]
  if grep -q '^register ' "$STUB_LOG"; then return 1; fi
  _super_settings "{\"superAgent\":{\"homeHost\":\"$SUPER_HOST\"}}"
  CREW_ID=c1 run run_launcher --super
  [ "$status" -eq 0 ]
  [ "$(_launches)" = 1 ]
}

@test "super: a claude launch outside a repo registers, trusts the folder and appends the add-on to the system prompt" {
  _super_setup
  CREW_ID=c1 run --separate-stderr run_launcher --super
  [ "$status" -eq 0 ]
  [ "$(_launches)" = 1 ]
  grep -q '^register ' "$STUB_LOG"
  [ "$(cat "$STUB_DIR/env.1")" = "CREW_SUPER=$SUPER_HOST CREW_OVERSEER=UNSET RC=$(_super_marker c1)" ]
  path=$(cat "$STUB_DIR/protocol-path.1")
  [ -n "$path" ]
  [[ "$path" != "$XDG_STATE_HOME"/* ]]
  [ ! -e "$path" ]
  _super_assert_protocol claude "$STUB_DIR/protocol.1"
  grep -q -- "^ARG super · $SUPER_HOST · [0-9][0-9]-" "$STUB_DIR/argv.1"
  jq -e --arg p "$(pwd -P)" '.projects[$p].hasTrustDialogAccepted == true' "$HOME/.claude.json"
}

@test "super: under tmux it stamps the pane super and clears the stamp on exit" {
  _super_setup
  TMUX=/tmp/fake,1,0 TMUX_PANE=%4 CREW_ID=c1 run --separate-stderr run_launcher --super
  [ "$status" -eq 0 ]
  set_line=$(grep -nx 'set-option -p -t %4 @crew_role super' "$STUB_LOG" | cut -d: -f1)
  engine=$(grep -nx ENGINE "$STUB_LOG" | cut -d: -f1)
  clear_line=$(grep -nx 'set-option -pu -t %4 @crew_role' "$STUB_LOG" | tail -1 | cut -d: -f1)
  [ "$set_line" -lt "$engine" ] && [ "$engine" -lt "$clear_line" ]
}

@test "super: a launch that fails after the stamp, before the engine, still clears it" {
  _super_setup
  cat >"$STUB_DIR/crew" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_LOG"
[ "$1" != register ] || exit 1
exec "$CREW" "$@"
EOF
  TMUX=/tmp/fake,1,0 TMUX_PANE=%4 CREW_ID=c1 run --separate-stderr run_launcher --super
  [ "$status" -ne 0 ]
  [ "$(_launches)" = 0 ]
  set_line=$(grep -nx 'set-option -p -t %4 @crew_role super' "$STUB_LOG" | cut -d: -f1)
  register_line=$(grep -n '^register ' "$STUB_LOG" | cut -d: -f1)
  clear_line=$(grep -nx 'set-option -pu -t %4 @crew_role' "$STUB_LOG" | tail -1 | cut -d: -f1)
  [ "$set_line" -lt "$register_line" ] && [ "$register_line" -lt "$clear_line" ]
}

_stamp_lines() {
  set_w=$(grep -nx 'set-window-option -t %4 @crew_id c1' "$STUB_LOG" | head -1 | cut -d: -f1)
  set_p=$(grep -nx 'set-option -p -t %4 @crew_id c1' "$STUB_LOG" | head -1 | cut -d: -f1)
  engine=$(grep -nx ENGINE "$STUB_LOG" | cut -d: -f1)
  clr_w=$(grep -nx 'set-window-option -u -t %4 @crew_id' "$STUB_LOG" | tail -1 | cut -d: -f1)
  clr_p=$(grep -nx 'set-option -pu -t %4 @crew_id' "$STUB_LOG" | tail -1 | cut -d: -f1)
  [ -n "$set_w" ]
  [ "$set_w" -lt "$engine" ]
  [ -n "$set_p" ]
  [ "$set_p" -lt "$engine" ]
  [ -n "$clr_w" ]
  [ "$engine" -lt "$clr_w" ]
  [ -n "$clr_p" ]
  [ "$engine" -lt "$clr_p" ]
}

@test "2164: a plain launch stamps @crew_id on window and pane and clears both on exit" {
  _super_setup
  TMUX=/tmp/fake,1,0 TMUX_PANE=%4 CREW_ID=c1 run --separate-stderr run_launcher
  [ "$status" -eq 0 ]
  _stamp_lines
}

@test "2164: a --super launch stamps @crew_id on window and pane and clears both on exit" {
  _super_setup
  TMUX=/tmp/fake,1,0 TMUX_PANE=%4 CREW_ID=c1 run --separate-stderr run_launcher --super
  [ "$status" -eq 0 ]
  _stamp_lines
}

@test "2164: a super launch that fails before the engine clears @crew_id and @crew_role" {
  _super_setup
  cat >"$STUB_DIR/crew" <<'EOF2'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_LOG"
[ "$1" != register ] || exit 1
exec "$CREW" "$@"
EOF2
  TMUX=/tmp/fake,1,0 TMUX_PANE=%4 CREW_ID=c1 run --separate-stderr run_launcher --super
  [ "$status" -ne 0 ]
  [ "$(_launches)" = 0 ]
  grep -qx 'set-window-option -t %4 @crew_id c1' "$STUB_LOG"
  grep -qx 'set-window-option -u -t %4 @crew_id' "$STUB_LOG"
  grep -qx 'set-option -pu -t %4 @crew_id' "$STUB_LOG"
  [ "$(grep -cx 'set-option -pu -t %4 @crew_role' "$STUB_LOG")" -ge 1 ]
}

@test "2164: a manual --fresh stamps @crew_id" {
  _handoff_setup
  _engine_stub claude
  mkdir -p "$HANDOFF"
  printf 'queue: #12\n' >"$HANDOFF/c1.md"
  TMUX=/tmp/fake,1,0 TMUX_PANE=%4 CREW_ID=c1 run --separate-stderr run_launcher --fresh
  [ "$status" -eq 0 ]
  grep -qx 'set-window-option -t %4 @crew_id c1' "$STUB_LOG"
  grep -qx 'set-option -p -t %4 @crew_id c1' "$STUB_LOG"
}

@test "2164: an in-session handoff makes no @crew_id tmux call of its own" {
  _handoff_setup
  _engine_stub claude "$_handoff_body"
  TMUX=/tmp/fake,1,0 TMUX_PANE=%4 CREW_ID=c1 run --separate-stderr run_launcher
  [ "$status" -eq 0 ]
  [ "$(_launches)" = 2 ]
  [ "$(grep -cx 'set-window-option -t %4 @crew_id c1' "$STUB_LOG")" = 1 ]
  [ "$(grep -cx 'set-option -p -t %4 @crew_id c1' "$STUB_LOG")" = 1 ]
  [ "$(grep -cx 'set-window-option -u -t %4 @crew_id' "$STUB_LOG")" = 1 ]
  [ "$(grep -cx 'set-option -pu -t %4 @crew_id' "$STUB_LOG")" = 1 ]
}

@test "2164: no @crew_id outside tmux and none for --overseer" {
  _super_setup
  CREW_ID=c1 run --separate-stderr run_launcher
  [ "$status" -eq 0 ]
  if grep -q '@crew_id' "$STUB_LOG"; then return 1; fi
  _overseer_setup
  TMUX=/tmp/fake,1,0 TMUX_PANE=%4 run run_launcher --overseer
  [ "$status" -eq 0 ]
  if grep -q '@crew_id' "$STUB_LOG"; then return 1; fi
}

@test "super: a pi launch appends the combined prompt, has no Remote Control and says so" {
  _super_setup
  _super_engine pi
  _super_settings '{"superAgent":{"remoteControl":true}}'
  CREW_ID=c1 run --separate-stderr run_launcher --super --agent pi
  [ "$status" -eq 0 ]
  [[ "$stderr" == *"superAgent.remoteControl is claude only — pi has no Remote Control"* ]]
  [ "$(cat "$STUB_DIR/env.1")" = "CREW_SUPER=$SUPER_HOST CREW_OVERSEER=UNSET RC=UNSET" ]
  _super_assert_protocol pi "$STUB_DIR/protocol.1"
  _super_has_arg 1 --append-system-prompt
  _super_no_rc 1
  [ ! -e "$(_super_marker c1)" ]
}

@test "super: a missing SUPER_AGENT render refuses before anything registers" {
  _super_setup
  rm "$DISPATCHER_PROTOCOL_DIR/SUPER_AGENT.claude.md"
  CREW_ID=c1 run run_launcher --super
  [ "$status" -eq 1 ]
  [[ "$output" == *"SUPER_AGENT protocol missing: $DISPATCHER_PROTOCOL_DIR/SUPER_AGENT.claude.md"* ]]
  [ ! -s "$STUB_LOG" ]
}

@test "super: superAgent.remoteControl passes --remote-control with the session name and writes the marker" {
  _super_setup
  _super_settings '{"superAgent":{"remoteControl":true,"sessionName":"my phone"}}'
  CREW_ID=c1 run --separate-stderr run_launcher --super
  [ "$status" -eq 0 ]
  [ "$(_super_rc_name 1)" = "my phone" ]
  [ -f "$(_super_marker c1)" ] && [ ! -L "$(_super_marker c1)" ]
  [ "$(cat "$STUB_DIR/env.1")" = "CREW_SUPER=$SUPER_HOST CREW_OVERSEER=UNSET RC=$(_super_marker c1)" ]
  rm "$STUB_DIR/launches"
  _super_settings '{"superAgent":{"remoteControl":true}}'
  CREW_ID=c2 run --separate-stderr run_launcher --super
  [ "$status" -eq 0 ]
  [ "$(_super_rc_name 1)" = "super · $SUPER_HOST" ]
}

@test "super: a --fresh relaunch re-passes --remote-control while the marker the session made exists" {
  _super_setup
  _super_engine claude 'touch -- "$DISPATCHER_RC_MARKER"
'"$_handoff_body"
  CREW_ID=c-sa run --separate-stderr run_launcher --super
  [ "$status" -eq 0 ]
  [ "$(_launches)" = 2 ]
  _super_no_rc 1
  [ "$(_super_rc_name 2)" = "super · $SUPER_HOST" ]
  [ -f "$(_super_marker c-sa)" ]
}

@test "super: a --fresh relaunch without a marker passes no --remote-control" {
  _super_setup
  _super_engine claude "$_handoff_body"
  CREW_ID=c-sa run --separate-stderr run_launcher --super
  [ "$status" -eq 0 ]
  [ "$(_launches)" = 2 ]
  _super_no_rc 1
  _super_no_rc 2
}

# #2309: the super agent runs outside any repo, so dispatcherMcp never matches
# it; superAgent.mcp is its opt-in, kept on every --fresh relaunch.
_super_lean() { # launch-number
  grep -qx 'ENABLE_CLAUDEAI_MCP_SERVERS=false' "$STUB_DIR/mcp.$1"
  _super_has_arg "$1" --strict-mcp-config
}

@test "2309: superAgent.mcp claudeai gives the super session its connectors, on --fresh too" {
  _super_setup
  _super_engine claude "$_handoff_body"
  _super_settings '{"superAgent":{"mcp":["claudeai"]}}'
  ENABLE_CLAUDEAI_MCP_SERVERS=false CREW_ID=c-sa run --separate-stderr run_launcher --super
  [ "$status" -eq 0 ]
  [ "$(_launches)" = 2 ]
  local n
  for n in 1 2; do
    grep -qx 'ENABLE_CLAUDEAI_MCP_SERVERS=UNSET' "$STUB_DIR/mcp.$n"
    [ "$(grep -c -- '--strict-mcp-config\|--mcp-config' "$STUB_DIR/argv.$n")" = 0 ]
  done
}

@test "2309: a super launch without superAgent.mcp stays lean" {
  _super_setup
  CREW_ID=c1 run --separate-stderr run_launcher --super
  [ "$status" -eq 0 ]
  _super_lean 1
}

@test "2309: a non-super launch ignores superAgent.mcp, even with CREW_SUPER inherited" {
  _dispatcher_settings '{"superAgent":{"mcp":["claudeai"]}}'
  CREW_SUPER=h _profile_launch
  _assert_lean_mcp
}

@test "super: a stale marker is removed by a non-fresh launch with the setting off" {
  _super_setup
  _super_settings '{"superAgent":{"remoteControl":true}}'
  CREW_ID=c-sa run --separate-stderr run_launcher --super
  [ "$status" -eq 0 ]
  [ -f "$(_super_marker c-sa)" ]
  rm "$STUB_DIR/launches"
  _super_settings '{}'
  CREW_ID=c-sa run --separate-stderr run_launcher --super
  [ "$status" -eq 0 ]
  [ ! -e "$(_super_marker c-sa)" ]
  _super_no_rc 1
}

# _super_crash <id> [launcher args...] — a launch of crew <id> from the cwd
# whose engine dies by a signal, so the crew stays registered and reads dead;
# the engine stub is reset for the next launch.
_super_crash() {
  local id=$1
  shift
  _super_engine claude 'exit 137'
  CREW_ID=$id run --separate-stderr run_launcher "$@"
  [ "$status" -eq 137 ]
  rm "$STUB_DIR/launches"
  _super_engine claude
}

# _super_minted <id> — the launch minted a crew instead of re-attaching to <id>.
_super_minted() {
  [ "$status" -eq 0 ]
  [[ "$stderr" != *"re-attached"* ]]
  [[ "$output" == *"crew id: "* && "$output" != *"crew id: $1"* ]]
}

@test "super: a crash relaunch keeps the marker the setting wrote, though the setting is now off" {
  _super_setup
  _super_settings '{"superAgent":{"remoteControl":true}}'
  _super_crash c-sa --super
  [[ "$stderr" == *"run: cd '$PWD' && dispatcher --relaunch c-sa"* ]]
  [ -f "$(_super_marker c-sa)" ]
  _super_settings '{}'
  CREW_ID=c-sa run --separate-stderr run_launcher --fresh --no-note --super
  [ "$status" -eq 0 ]
  [ "$(_launches)" = 1 ]
  [ -f "$(_super_marker c-sa)" ]
  [ "$(_super_rc_name 1)" = "super · $SUPER_HOST" ]
}

@test "super: a plain launch outside a repo mints rather than re-attach to the super agent's dead crew" {
  _super_setup
  _super_crash c-sa --super
  run --separate-stderr run_launcher
  _super_minted c-sa
}

@test "super: --super mints rather than adopt a dead plain crew registered outside a repo" {
  _super_setup
  _super_crash c-pl
  run --separate-stderr run_launcher --super
  _super_minted c-pl
}

@test "super: --super from its launch folder re-attaches to its own dead crew" {
  _super_setup
  _super_crash c-sa --super
  run --separate-stderr run_launcher --super
  [ "$status" -eq 0 ]
  [[ "$stderr" == *"re-attached to crew c-sa"* ]]
  [[ "$output" == *"crew id: c-sa"* ]]
}

@test "super: --super from another folder does not adopt a super agent launched elsewhere" {
  _super_setup
  _super_crash c-sa --super
  mkdir "$BATS_TEST_TMPDIR/other-repos"
  cd "$BATS_TEST_TMPDIR/other-repos"
  run --separate-stderr run_launcher --super
  _super_minted c-sa
}

@test "super: a symlink at the marker path does not turn Remote Control on" {
  _super_setup
  printf 'x\n' >"$BATS_TEST_TMPDIR/real-file"
  _super_engine claude 'rm -f -- "$DISPATCHER_RC_MARKER"
ln -s "$BATS_TEST_TMPDIR/real-file" "$DISPATCHER_RC_MARKER"
'"$_handoff_body"
  CREW_ID=c-sa run --separate-stderr run_launcher --super
  [ "$status" -eq 0 ]
  [ "$(_launches)" = 2 ]
  [ -L "$(_super_marker c-sa)" ]
  _super_no_rc 2
}

@test "super: every relaunch rebuilds the combined system prompt from the store renders" {
  _super_setup
  _super_engine claude 'printf junk >"$(cat "$STUB_DIR/protocol-path.1")"
'"$_handoff_body"
  CREW_ID=c-sa run --separate-stderr run_launcher --super
  [ "$status" -eq 0 ]
  [ "$(_launches)" = 2 ]
  _super_assert_protocol claude "$STUB_DIR/protocol.2"
  [ ! -e "$(cat "$STUB_DIR/protocol-path.2")" ]
}

@test "super: the launch record carries super and cwd, a plain record neither" {
  _super_setup
  _launch_record_l2_stub claude
  CREW_ID=c-sa run_launcher --super
  [ "$(jq -r '.super' "$STUB_DIR/launch.json")" = true ]
  [ "$(jq -r '.cwd' "$STUB_DIR/launch.json")" = "$(pwd -P)" ]
  rm "$STUB_DIR/launch.json"
  cd "$TEST_REPO"
  CREW_ID=c-pl run_launcher
  jq -e '(has("super") or has("cwd")) | not' "$STUB_DIR/launch.json"
}

@test "super: the remux pin under tmux relaunches with --super" {
  _super_setup
  _remux_launch claude --super
  [ "$status" -eq 0 ]
  [[ "$(_remux_set_lines)" == *"'--autocompact' '400000' '--super'" ]]
}

@test "super: --relaunch from another folder than the recorded one refuses, naming it" {
  _relaunch_setup
  begin_rows
  keep_row other-folder _bad_record_row '{"agent":"claude","model":"opus","effort":"high","autocompact":"auto","super":true,"cwd":"/nonexistent/repos"}' "its launch record names '/nonexistent/repos' as the launch folder — run --relaunch from the folder you launched it from"
  keep_row relative-cwd _bad_record_row '{"agent":"claude","model":"opus","effort":"high","autocompact":"auto","super":true,"cwd":"repos"}' "launch record cwd"
  keep_row no-cwd _bad_record_row '{"agent":"claude","model":"opus","effort":"high","autocompact":"auto","super":true}' "launch record cwd"
  keep_row non-boolean _bad_record_row '{"agent":"claude","model":"opus","effort":"high","autocompact":"auto","super":"yes"}' "launch record super"
  finish_rows 4
}

@test "super: --relaunch from the recorded folder restarts the super agent with --super" {
  _relaunch_l2_setup outside
  printf '{"agent":"claude","model":"opus","effort":"high","autocompact":"auto","super":true,"cwd":"%s"}\n' "$(pwd -P)" >"$C2/launch"
  run run_launcher --relaunch c2
  [ "$status" -eq 0 ]
  live_pid=$(cat "$STUB_DIR/dispatcher.pid")
  [ "$(tail -n 1 "$STUB_DIR/respawn-pane.argv")" = --super ]
}

@test "super: a plain launch drops an inherited CREW_SUPER and DISPATCHER_RC_MARKER" {
  _super_setup
  cd "$TEST_REPO"
  CREW_SUPER=h DISPATCHER_RC_MARKER=/tmp/not-mine CREW_ID=c1 run run_launcher
  [ "$status" -eq 0 ]
  [ "$(cat "$STUB_DIR/env.1")" = "CREW_SUPER=UNSET CREW_OVERSEER=UNSET RC=UNSET" ]
}

# _super_root — superAgent.root set to a fresh folder $SUPER_HUB, with the
# launch starting from an unrelated folder $SUPER_ELSE; both outside a repo.
_super_root() {
  SUPER_HUB="$BATS_TEST_TMPDIR/hub"
  SUPER_ELSE="$BATS_TEST_TMPDIR/elsewhere"
  mkdir -p "$SUPER_HUB" "$SUPER_ELSE"
  SUPER_HUB=$(cd "$SUPER_HUB" && pwd -P)
  _super_settings "{\"superAgent\":{\"root\":\"$SUPER_HUB\"}}"
  cd "$SUPER_ELSE"
}

@test "super: superAgent.root is the launch folder, trusted and recorded, from any cwd" {
  _super_setup
  _super_root
  _launch_record_l2_stub claude
  CREW_ID=c-sa run --separate-stderr run_launcher --super
  [ "$status" -eq 0 ]
  [ "$(jq -r '.cwd' "$STUB_DIR/launch.json")" = "$SUPER_HUB" ]
  [ "$(cat "$XDG_STATE_HOME/crew/crews/c-sa/super")" = "$SUPER_HUB" ]
  jq -e --arg p "$SUPER_HUB" '.projects[$p].hasTrustDialogAccepted == true' "$HOME/.claude.json"
  jq -e --arg p "$SUPER_ELSE" '.projects[$p] | not' "$HOME/.claude.json"
}

_super_root_row() { # root-json-string status message
  _super_settings "{\"superAgent\":{\"root\":$1}}"
  _fresh_refusal_row "$2" "$3" --super
}

@test "super: superAgent.root still meets the launch checks, and an unreadable one refuses" {
  _super_setup
  begin_rows
  keep_row home _super_root_row "\"$HOME\"" 2 "never records trust"
  keep_row ancestor _super_root_row "\"$(dirname "$HOME")\"" 2 "an ancestor of \$HOME"
  keep_row in-repo _super_root_row "\"$TEST_REPO\"" 2 "not inside one"
  keep_row non-dir _super_root_row "\"$BATS_TEST_TMPDIR/absent\"" 2 "superAgent.root '$BATS_TEST_TMPDIR/absent' is not a directory"
  finish_rows 4
  _fake_settings '{}'
  touch "$STUB_DIR/settings.fail"
  _fresh_refusal_row 1 "cannot read the settings" --super
}

@test "super: --fresh keeps superAgent.root, and a relative --note survives the cd" {
  _super_setup
  _super_root
  _super_crash c-sa --super
  printf 'queue\n' >rel.md
  CREW_ID=c-sa run --separate-stderr run_launcher --super --fresh --note rel.md
  [ "$status" -eq 0 ]
  [ "$(cat "$STUB_DIR/cwd.1")" = "$SUPER_HUB" ]
  cmp rel.md "$XDG_STATE_HOME/crew/crews/c-sa/handoff/c-sa.md"
}

_super_record() { # crew-dir cwd
  printf '{"agent":"claude","model":"opus","effort":"high","autocompact":"auto","super":true,"cwd":"%s"}\n' "$2" >"$1/launch"
}

@test "super: --relaunch from an unrelated folder opens the window in superAgent.root" {
  _relaunch_l2_setup outside
  _super_root
  _super_record "$C2" "$SUPER_HUB"
  run run_launcher --relaunch c2
  [ "$status" -eq 0 ]
  live_pid=$(cat "$STUB_DIR/dispatcher.pid")
  grep -qxF "$SUPER_HUB" "$STUB_DIR/new-window.argv"
  [ "$(tail -n 1 "$STUB_DIR/respawn-pane.argv")" = --super ]
}

@test "super: --relaunch refuses when superAgent.root differs from the recorded folder, naming both" {
  _relaunch_l2_setup outside
  _super_root
  _super_record "$C2" /nonexistent/repos
  : >"$STUB_LOG"
  run run_launcher --relaunch c2
  [ "$status" -eq 1 ]
  [[ "$output" == *"superAgent.root '$SUPER_HUB' differs from the folder crew c2 was launched from '/nonexistent/repos' — relaunch by hand with --super, or set superAgent.root back"* ]]
  _no_new_window
}

@test "super: --relaunch of a homeless crew from inside a repo refuses" {
  _relaunch_l2_setup outside
  _super_record "$C2" "$(pwd -P)"
  cd "$TEST_REPO"
  : >"$STUB_LOG"
  run run_launcher --relaunch c2
  [ "$status" -eq 1 ]
  _no_new_window
}

# _crew_where_fails <id> — a crew stub whose `where --dir` for <id> fails.
_crew_where_fails() {
  cat >"$STUB_DIR/crew" <<EOF
#!/usr/bin/env bash
printf '%s\n' "\$*" >>"\$STUB_LOG"
[ "\$*" != "where --dir --crew $1" ] || exit 1
exec "\$CREW" "\$@"
EOF
}

@test "super: --super refuses to mint when it cannot tell whether a crew is the super agent" {
  _super_setup
  _super_crash c-sa --super
  _crew_where_fails c-sa
  : >"$STUB_LOG"
  run --separate-stderr run_launcher --super
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"cannot tell whether crew c-sa is the super agent (crew where --dir failed)"* ]]
  if grep -q '^register ' "$STUB_LOG"; then return 1; fi
  [ "$(_launches)" = 0 ]
}

@test "super: a plain launch outside a repo warns and mints beside a crew it cannot classify" {
  _super_setup
  _super_crash c-sa --super
  _crew_where_fails c-sa
  run --separate-stderr run_launcher
  [[ "$stderr" == *"cannot tell whether crew c-sa is the super agent"* ]]
  _super_minted c-sa
}

@test "super: a dead super crew relaunches beside a live homeless crew, a plain crew does not" {
  _relaunch_l2_setup outside
  crews_tsv "$(printf 'c2\t5\t5\t1\t999999\tno')" "$(printf 'c3\t5\t5\t1\t4321\tyes')" >"$STUB_DIR/crews.tsv"
  : >"$STUB_LOG"
  run run_launcher --relaunch c2
  [ "$status" -eq 1 ]
  [[ "$output" == *"crew c3's dispatcher is live in this repo"* ]]
  _no_new_window
  _super_record "$C2" "$(pwd -P)"
  run run_launcher --relaunch c2
  [ "$status" -eq 0 ]
  live_pid=$(cat "$STUB_DIR/dispatcher.pid")
}

@test "super: a lost launch record relaunches from the super marker, and refuses from another folder" {
  _relaunch_l2_setup outside
  _fake_settings "$_auto_start_on"
  rm "$C2/launch"
  printf '%s\n' /nonexistent/repos >"$C2/super"
  : >"$STUB_LOG"
  run run_launcher --relaunch c2
  [ "$status" -eq 1 ]
  [[ "$output" == *"its super marker names '/nonexistent/repos' as the launch folder"* ]]
  _no_new_window
  pwd -P >"$C2/super"
  run run_launcher --relaunch c2
  [ "$status" -eq 0 ]
  live_pid=$(cat "$STUB_DIR/dispatcher.pid")
  [[ "$output" == *"left a super marker"* ]]
  [ "$(tail -n 1 "$STUB_DIR/respawn-pane.argv")" = --super ]
}

@test "super: a lost launch record with no usable marker relaunches plain, and names --super when refusing" {
  _relaunch_l2_setup outside
  _fake_settings "$_auto_start_on"
  rm "$C2/launch"
  pwd -P >"$BATS_TEST_TMPDIR/real-marker"
  ln -s "$BATS_TEST_TMPDIR/real-marker" "$C2/super"
  run run_launcher --relaunch c2
  [ "$status" -eq 0 ]
  live_pid=$(cat "$STUB_DIR/dispatcher.pid")
  [ "$(tail -n 1 "$STUB_DIR/respawn-pane.argv")" != --super ]
  rmdir "$C2/.relaunch.lock" 2>/dev/null || true
  rm -f -- "$C2/relaunch" "$C2/super"
  _fake_settings '{"overseer":{"autoStart":false}}'
  pwd -P >"$C2/super"
  run run_launcher --relaunch c2
  [ "$status" -eq 1 ]
  [[ "$output" == *"relaunch by hand with --super --agent/--model"* ]]
}

@test "super: a lost launch record with a super marker refuses when dispatcherAgent cannot be the super agent" {
  _relaunch_l2_setup outside
  _fake_settings '{"dispatcherAgent":"codex","overseer":{"autoStart":true},"orchestratorDefaults":{"codex":{"model":"gpt-5"}}}'
  rm "$C2/launch"
  pwd -P >"$C2/super"
  : >"$STUB_LOG"
  run run_launcher --relaunch c2
  [ "$status" -eq 1 ]
  [[ "$output" == *"left a super marker, and dispatcherAgent codex cannot be the super agent — relaunch by hand with --super --agent/--model"* ]]
  [ ! -e "$C2/relaunch" ]
  _no_new_window
}

@test "super: a plain launch record decides alone, so a stray marker does not make the crew super" {
  _super_setup
  _super_crash c-sa --super
  printf '{"agent":"claude","model":"opus","effort":"high","autocompact":"auto"}\n' >"$XDG_STATE_HOME/crew/crews/c-sa/launch"
  run --separate-stderr run_launcher --super
  _super_minted c-sa
}

@test "super: a garbled launch record falls back to the super marker and re-attaches" {
  _super_setup
  _super_crash c-sa --super
  printf 'not json\n' >"$XDG_STATE_HOME/crew/crews/c-sa/launch"
  pwd -P >"$XDG_STATE_HOME/crew/crews/c-sa/super"
  run --separate-stderr run_launcher --super
  [ "$status" -eq 0 ]
  [[ "$stderr" == *"re-attached to crew c-sa"* ]]
  [[ "$output" == *"crew id: c-sa"* ]]
}

@test "super: a garbled launch record with no marker mints a new crew" {
  _super_setup
  _super_crash c-sa --super
  : >"$XDG_STATE_HOME/crew/crews/c-sa/launch"
  rm -f -- "$XDG_STATE_HOME/crew/crews/c-sa/super"
  run --separate-stderr run_launcher --super
  _super_minted c-sa
}

@test "super: with superAgent.root unset the launch folder is the cwd" {
  _super_setup
  _launch_record_l2_stub claude
  CREW_ID=c-sa run --separate-stderr run_launcher --super
  [ "$status" -eq 0 ]
  [ "$(jq -r '.cwd' "$STUB_DIR/launch.json")" = "$(pwd -P)" ]
  jq -e --arg p "$(pwd -P)" '.projects[$p].hasTrustDialogAccepted == true' "$HOME/.claude.json"
}

@test "super: a plain launch under the crew's id removes a stale super marker" {
  _super_setup
  CREW_ID=c-sa run --separate-stderr run_launcher --super
  [ "$status" -eq 0 ]
  [ -f "$XDG_STATE_HOME/crew/crews/c-sa/super" ]
  rm "$STUB_DIR/launches"
  cd "$TEST_REPO"
  CREW_ID=c-sa run --separate-stderr run_launcher
  [ "$status" -eq 0 ]
  [ ! -e "$XDG_STATE_HOME/crew/crews/c-sa/super" ]
}

@test "agy: dispatcher launches with defaults, warns on ignored flags/MCP, and refuses exclusive modes" {
  _argv_stub agy
  DISPATCH_PROFILE=personal CREW_ID=c1 run --separate-stderr \
    run_launcher --agent agy --effort high --autocompact 250000
  [ "$status" -eq 0 ] || { echo "status=$status stderr=$stderr" >&2; false; }
  [[ "$stderr" == *"--effort is ignored for agy"* ]]
  [[ "$stderr" == *"--autocompact is ignored for agy"* ]]
  grep -qx 'ARG --dangerously-skip-permissions' "$STUB_LOG"
  [ "$(_arg_after --model)" = "gemini-4-neon-high" ]
  local cwd_real settings_json
  cwd_real="$(cd "$TEST_REPO" && pwd -P)"
  settings_json="$(_settings_word)"
  jq -e --arg cwd "$TEST_REPO" --arg real "$cwd_real" \
    '.trustedWorkspaces | index($cwd) != null and index($real) != null' <<<"$settings_json"
  grep -qx 'ARG -i' "$STUB_LOG"

  : >"$STUB_LOG"
  _catalog_launch agy
  [ "$status" -eq 0 ]
  [[ "$stderr" == *"agy has no verified per-launch MCP config; dispatcherMcp servers for "* ]]
  [[ "$stderr" == *"(sentry posthog) are not loaded"* ]]
  grep -qx 'ARG --dangerously-skip-permissions' "$STUB_LOG"

  begin_rows
  keep_row fresh _fresh_refusal_row 2 "--fresh is claude and pi only" --fresh --agent agy
  keep_row overseer _fresh_refusal_row 2 "--overseer is claude and pi only" --overseer --agent agy
  keep_row super _fresh_refusal_row 2 "--super is claude and pi only" --super --agent agy
  finish_rows 3
}

# The outgoing launcher's EXIT trap can run after a successor in the same pane
# (a crash relaunch or restore) has stamped @crew_role super; it must leave the
# successor's stamp alone.
@test "2312: a super launcher's exit leaves a successor launcher's @crew_role alone" {
  _super_setup
  cat >"$STUB_DIR/tmux" <<'EOF2'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_LOG"
case "$1" in
display-message) printf '%s\n' 999999 ;;
esac
exit 0
EOF2
  chmod +x "$STUB_DIR/tmux"
  TMUX=/tmp/fake,1,0 TMUX_PANE=%4 CREW_ID=c1 run --separate-stderr run_launcher --super
  [ "$status" -eq 0 ]
  grep -qx 'set-option -p -t %4 @crew_role super' "$STUB_LOG"
  ! grep -qx 'set-option -pu -t %4 @crew_role' "$STUB_LOG"
}

@test "2312: a super launch names its window super; a plain launch names it dispatcher" {
  _super_setup
  TMUX=/tmp/fake,1,0 TMUX_PANE=%4 CREW_ID=c1 run --separate-stderr run_launcher --super
  [ "$status" -eq 0 ]
  grep -qx 'set-window-option -t %4 @crew_name super' "$STUB_LOG"
  ! grep -qx 'set-window-option -t %4 @crew_name dispatcher' "$STUB_LOG"
  : >"$STUB_LOG"
  rm -f "$STUB_DIR/launches"
  TMUX=/tmp/fake,1,0 TMUX_PANE=%4 CREW_ID=c2 run --separate-stderr run_launcher
  [ "$status" -eq 0 ]
  grep -qx 'set-window-option -t %4 @crew_name dispatcher' "$STUB_LOG"
  ! grep -q '@crew_role super' "$STUB_LOG"
}

@test "2312: a super launcher that still owns the pane clears its @crew_role on exit" {
  _super_setup
  cat >"$STUB_DIR/tmux" <<'EOF2'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_LOG"
case "$1" in
display-message) sed -n 's/^set-option -p -t %4 @crew_launcher //p' "$STUB_LOG" | tail -1 ;;
esac
exit 0
EOF2
  chmod +x "$STUB_DIR/tmux"
  TMUX=/tmp/fake,1,0 TMUX_PANE=%4 CREW_ID=c1 run --separate-stderr run_launcher --super
  [ "$status" -eq 0 ]
  grep -qx 'set-option -pu -t %4 @crew_role' "$STUB_LOG"
  [ "$(grep -n '@crew_launcher [0-9]' "$STUB_LOG" | head -1 | cut -d: -f1)" -lt "$(grep -nx 'set-option -p -t %4 @crew_role super' "$STUB_LOG" | cut -d: -f1)" ]
}
