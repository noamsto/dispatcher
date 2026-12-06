bats_require_minimum_version 1.5.0 # `run --separate-stderr`

# nix/super-service.sh: the super agent's tmux session is created only when
# absent and is never killed or typed into. `watch` tells the owner once per
# episode when workers wait with no engine attached (#2075).

SCRIPT="$BATS_TEST_DIRNAME/../nix/super-service.sh"

PS_NO_ENGINE='100 1 bash /nix/store/x-dispatcher/bin/dispatcher --super --agent claude
101 100 sleep 300'
PS_ENGINE="$PS_NO_ENGINE
102 100 node /x/claude-code/cli.js"

setup() {
  unset TMUX
  export XDG_STATE_HOME="$BATS_TEST_TMPDIR/state"
  STUB="$(mktemp -d "$BATS_TEST_TMPDIR/stub.XXXXXX")"
  export STUB_DIR="$STUB"

  cat >"$STUB/tmux" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_DIR/tmux.log"
case $1 in
  has-session) [[ -e $STUB_DIR/session ]] ;;
  new-session) : >"$STUB_DIR/session" ;;
  list-panes) cat "$STUB_DIR/pane_pid" ;;
esac
EOF
  cat >"$STUB/crew" <<'EOF'
#!/usr/bin/env bash
cat "$STUB_DIR/fleet.json"
EOF
  cat >"$STUB/ps" <<'EOF'
#!/usr/bin/env bash
cat "$STUB_DIR/ps.txt"
EOF
  cat >"$STUB/notify" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_DIR/notify.log"
EOF
  chmod +x "$STUB/tmux" "$STUB/crew" "$STUB/ps" "$STUB/notify"

  printf '100\n' >"$STUB/pane_pid"
  printf '[]\n' >"$STUB/fleet.json"
  printf '%s\n' "$PS_NO_ENGINE" >"$STUB/ps.txt"

  ROOT="$BATS_TEST_TMPDIR/root"
  mkdir -p "$ROOT"
  export SUPER_TMUX="$STUB/tmux" SUPER_CREW="$STUB/crew" SUPER_PS="$STUB/ps"
  export SUPER_NOTIFY="$STUB/notify"
  export SUPER_DISPATCHER="$BATS_TEST_TMPDIR/bin/dispatcher"
  SUPER_JQ="$(command -v jq)"
  export SUPER_JQ
}

assert_tmux_log() { # <expected lines...>
  local expected
  expected="$(printf '%s\n' "$@")"
  [ "$(cat "$STUB/tmux.log")" = "$expected" ]
}

assert_no_empty_target() {
  ! grep -Eq -- '-t( [^=]|$)' "$STUB/tmux.log"
  ! grep -Eq -- 'kill-session|send-keys' "$STUB/tmux.log"
}

set_fleet() { # <json array>
  printf '%s\n' "$1" >"$STUB/fleet.json"
}

set_ps() { # <ps lines>
  printf '%s\n' "$1" >"$STUB/ps.txt"
}

notify_count() {
  if [ -e "$STUB/notify.log" ]; then
    wc -l <"$STUB/notify.log"
  else
    echo 0
  fi
}

@test "ensure creates the session when it is absent" {
  run bash "$SCRIPT" ensure --session super --root "$ROOT" --engine claude
  [ "$status" -eq 0 ]
  assert_tmux_log \
    'has-session -t =super' \
    "new-session -d -s super -c $ROOT $SUPER_DISPATCHER --super --agent claude"
}

@test "ensure leaves a present session alone" {
  touch "$STUB/session"
  run bash "$SCRIPT" ensure --session super --root "$ROOT" --engine claude
  [ "$status" -eq 0 ]
  assert_tmux_log 'has-session -t =super'
}

@test "the script never kills or types into a session and never targets empty" {
  bash "$SCRIPT" ensure --session super --root "$ROOT" --engine claude || true
  set_fleet '[{"state":"blocked","stale":false}]'
  bash "$SCRIPT" watch --session super --root "$ROOT" --engine claude || true
  assert_no_empty_target
}

@test "empty session or root fails closed before any tmux call" {
  run bash "$SCRIPT" ensure --session "" --root "$ROOT" --engine claude
  [ "$status" -ne 0 ]
  [ ! -e "$STUB/tmux.log" ]

  run bash "$SCRIPT" watch --session super --root "" --engine claude
  [ "$status" -ne 0 ]
  [ ! -e "$STUB/tmux.log" ]
}

@test "unset SUPER_TMUX fails closed before any tmux call" {
  unset SUPER_TMUX
  run bash "$SCRIPT" ensure --session super --root "$ROOT" --engine claude
  [ "$status" -ne 0 ]
  [ ! -e "$STUB/tmux.log" ]
}

@test "a blocked worker with no engine notifies once" {
  touch "$STUB/session"
  set_fleet '[{"state":"blocked","stale":false}]'
  run bash "$SCRIPT" watch --session super --root "$ROOT" --engine claude
  [ "$status" -eq 0 ]
  [ "$(notify_count)" -eq 1 ]
}

@test "an engine process under the pane suppresses the notice" {
  touch "$STUB/session"
  set_fleet '[{"state":"blocked","stale":false}]'
  set_ps "$PS_ENGINE"
  run bash "$SCRIPT" watch --session super --root "$ROOT" --engine claude
  [ "$status" -eq 0 ]
  [ "$(notify_count)" -eq 0 ]
}

@test "no live workers means no notice" {
  touch "$STUB/session"
  run bash "$SCRIPT" watch --session super --root "$ROOT" --engine claude
  [ "$status" -eq 0 ]
  [ "$(notify_count)" -eq 0 ]
}

@test "a stale working row does not count as a live worker" {
  touch "$STUB/session"
  set_fleet '[{"state":"working","stale":true}]'
  run bash "$SCRIPT" watch --session super --root "$ROOT" --engine claude
  [ "$status" -eq 0 ]
  [ "$(notify_count)" -eq 0 ]
}

@test "two stuck watch runs notify once" {
  touch "$STUB/session"
  set_fleet '[{"state":"blocked","stale":false}]'
  run bash "$SCRIPT" watch --session super --root "$ROOT" --engine claude
  run bash "$SCRIPT" watch --session super --root "$ROOT" --engine claude
  [ "$status" -eq 0 ]
  [ "$(notify_count)" -eq 1 ]
  [ -e "$XDG_STATE_HOME/dispatcher-super/notified" ]
}

@test "a returning engine clears the episode so the next stall notifies again" {
  touch "$STUB/session"
  set_fleet '[{"state":"blocked","stale":false}]'
  bash "$SCRIPT" watch --session super --root "$ROOT" --engine claude
  set_ps "$PS_ENGINE"
  bash "$SCRIPT" watch --session super --root "$ROOT" --engine claude
  [ ! -e "$XDG_STATE_HOME/dispatcher-super/notified" ]
  set_ps "$PS_NO_ENGINE"
  bash "$SCRIPT" watch --session super --root "$ROOT" --engine claude
  [ "$(notify_count)" -eq 2 ]
}

@test "without SUPER_NOTIFY the notice is a stderr log line only" {
  touch "$STUB/session"
  set_fleet '[{"state":"blocked","stale":false}]'
  unset SUPER_NOTIFY
  run --separate-stderr bash "$SCRIPT" watch --session super --root "$ROOT" --engine claude
  [ "$status" -eq 0 ]
  [ -z "$output" ]
  [ -n "$stderr" ]
  [ ! -e "$STUB/notify.log" ]
}

@test "a claude engine child of the pane suppresses the notice even with dispatcher in its args" {
  touch "$STUB/session"
  set_fleet '[{"state":"blocked","stale":false}]'
  set_ps "$PS_NO_ENGINE
103 100 claude --name x --mcp-config=/h/.cache/dispatcher/mcp/x.json"
  run bash "$SCRIPT" watch --session super --root "$ROOT" --engine claude
  [ "$status" -eq 0 ]
  [ "$(notify_count)" -eq 0 ]
}

@test "a fresh handoff engine line suppresses the notice" {
  touch "$STUB/session"
  set_fleet '[{"state":"blocked","stale":false}]'
  set_ps "$PS_NO_ENGINE
104 100 claude --name x Handoff: you are a fresh dispatcher session"
  run bash "$SCRIPT" watch --session super --root "$ROOT" --engine claude
  [ "$status" -eq 0 ]
  [ "$(notify_count)" -eq 0 ]
}

@test "a failing crew fleet fails watch without a notice or marker" {
  touch "$STUB/session"
  printf '#!/usr/bin/env bash\nexit 1\n' >"$STUB/crew"
  run bash "$SCRIPT" watch --session super --root "$ROOT" --engine claude
  [ "$status" -ne 0 ]
  [[ $output == *"crew fleet --json failed"* ]]
  [ "$(notify_count)" -eq 0 ]
  [ ! -e "$XDG_STATE_HOME/dispatcher-super/notified" ]
}

@test "a failing notifier logs to stderr, exits 0, and writes no marker" {
  touch "$STUB/session"
  set_fleet '[{"state":"blocked","stale":false}]'
  printf '#!/usr/bin/env bash\nprintf "%%s\\n" "$*" >>"$STUB_DIR/notify.log"\nexit 1\n' >"$STUB/notify"
  run --separate-stderr bash "$SCRIPT" watch --session super --root "$ROOT" --engine claude
  [ "$status" -eq 0 ]
  [[ $stderr == *"workers are waiting in dispatcher"* ]]
  [ ! -e "$XDG_STATE_HOME/dispatcher-super/notified" ]
  run bash "$SCRIPT" watch --session super --root "$ROOT" --engine claude
  [ "$status" -eq 0 ]
  [ "$(notify_count)" -eq 2 ]
}

@test "watch that re-creates an absent session does not notify until a later run" {
  set_fleet '[{"state":"blocked","stale":false}]'
  run bash "$SCRIPT" watch --session super --root "$ROOT" --engine claude
  [ "$status" -eq 0 ]
  [ -e "$STUB/session" ]
  grep -q '^new-session ' "$STUB/tmux.log"
  [ "$(notify_count)" -eq 0 ]
  run bash "$SCRIPT" watch --session super --root "$ROOT" --engine claude
  [ "$status" -eq 0 ]
  [ "$(notify_count)" -eq 1 ]
}

@test "a ps failure fails watch without a notice" {
  touch "$STUB/session"
  set_fleet '[{"state":"blocked","stale":false}]'
  printf '#!/usr/bin/env bash\nexit 1\n' >"$STUB/ps"
  run bash "$SCRIPT" watch --session super --root "$ROOT" --engine claude
  [ "$status" -ne 0 ]
  [[ $output == *"ps failed"* ]]
  [ "$(notify_count)" -eq 0 ]
}

@test "a failing jq fails watch without a notice" {
  touch "$STUB/session"
  set_fleet '[{"state":"blocked","stale":false}]'
  printf '#!/usr/bin/env bash\nexit 5\n' >"$STUB/jq"
  chmod +x "$STUB/jq"
  SUPER_JQ="$STUB/jq"
  export SUPER_JQ
  run bash "$SCRIPT" watch --session super --root "$ROOT" --engine claude
  [ "$status" -ne 0 ]
  [[ $output == *"crew fleet --json failed"* ]]
  [ "$(notify_count)" -eq 0 ]
}

@test "a pi engine child of the pane suppresses the notice" {
  touch "$STUB/session"
  set_fleet '[{"state":"blocked","stale":false}]'
  set_ps "$PS_NO_ENGINE
102 100 pi --some-arg"
  run bash "$SCRIPT" watch --session super --root "$ROOT" --engine claude
  [ "$status" -eq 0 ]
  [ "$(notify_count)" -eq 0 ]
}

@test "a session with no pane fails watch" {
  touch "$STUB/session"
  set_fleet '[{"state":"blocked","stale":false}]'
  : >"$STUB/pane_pid"
  run bash "$SCRIPT" watch --session super --root "$ROOT" --engine claude
  [ "$status" -ne 0 ]
  [[ $output == *"has no pane"* ]]
  [ "$(notify_count)" -eq 0 ]
}
