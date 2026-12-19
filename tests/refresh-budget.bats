bats_require_minimum_version 1.5.0 # `run --separate-stderr`

setup() {
  load helpers
  SCRIPT="$BATS_TEST_DIRNAME/../adapters/core/refresh-budget.sh"
  STUB_DIR="$(mktemp -d)"
  STUB_LOG="$STUB_DIR/calls.log"
  FIXTURE_DIR="$(mktemp -d)"
  PI_LOG="$STUB_DIR/pi.log"
  export STUB_DIR STUB_LOG FIXTURE_DIR PI_LOG
  # Resolved before $STUB_DIR is prepended to PATH, so the date shim below
  # can fall through to the genuine binary for every call it doesn't fake.
  REAL_DATE="$(command -v date)"
  export REAL_DATE
  REAL_UNAME="$(command -v uname)"
  export REAL_UNAME
  # The script reads $HOME/.claude/.credentials.json — give it a throwaway HOME.
  export HOME="$(mktemp -d)"
  mkdir -p "$HOME/.claude"
  printf '%s\n' '{"claudeAiOauth":{"accessToken":"test-token"}}' >"$HOME/.claude/.credentials.json"
  unset OPENROUTER_API_KEY DISPATCH_ANTHROPIC_ADMIN_KEY_FILE DISPATCH_OPENROUTER_KEY_FILE DISPATCH_OPENROUTER_MONTHLY_USD PI_CODING_AGENT_DIR
  write_fixtures
  write_curl_shim
  write_codex_shim
  write_tmux_shim
  write_date_shim
  write_cursor_shims
  write_cursor_agent_stub
  write_pi_shim
  export PATH="$STUB_DIR:$PATH"
  # Drop real grok, agy, and cursor-agent. The cursor-agent stub lives in
  # $STUB_DIR, which path_without_real keeps. grok and agy stubs are installed
  # per test; a grok stub here would make command -v grok succeed for every
  # existing cursor case.
  export PATH="$(path_without_real grok)"
  export PATH="$(path_without_real agy)"
  export PATH="$(path_without_real cursor-agent)"
}

# or_key_fixture <usage_monthly> — a stubbed /api/v1/key response shaped like
# OpenRouter's documented GET /api/v1/key.
or_key_fixture() {
  jq -n --argjson u "$1" '{
    data: {
      label: "sk-or-v1-x...", usage: 999, usage_daily: 1, usage_weekly: 2,
      usage_monthly: $u, limit: null, limit_remaining: null, limit_reset: null,
      is_management_key: false, is_provisioning_key: false
    }
  }' >"$FIXTURE_DIR/or_key.json"
}

# write_pi_shim — a fail-closed `pi`: answers `--version` ($SHIM_PI_VERSION,
# default 1.0.2) and `auth print-api-key --provider openrouter` (with
# $SHIM_PI_KEY when set, after sleeping $SHIM_PI_SLEEP seconds when set);
# everything else exits $SHIM_PI_RC (default 1). Logs to $PI_LOG,
# never $STUB_LOG. The real pi must never be reachable from these tests.
write_pi_shim() {
  cat >"$STUB_DIR/pi" <<'EOF'
#!/usr/bin/env bash
printf 'pi %s\n' "$*" >>"$PI_LOG"
[[ "$1" == auth ]] && printf 'pi-cwd %s\n' "$PWD" >>"$PI_LOG"
if [[ "$*" == "--version" ]]; then
  printf '%s\n' "${SHIM_PI_VERSION:-1.0.2}"
  exit 0
fi
if [[ -n "${SHIM_PI_SLEEP:-}" && "$*" == "auth print-api-key --provider openrouter" ]]; then
  exec sleep "$SHIM_PI_SLEEP"
fi
if [[ -n "${SHIM_PI_KEY:-}" && "$*" == "auth print-api-key --provider openrouter" ]]; then
  printf '%s\n' "$SHIM_PI_KEY"
  exit 0
fi
echo "pi stub: unsupported" >&2
exit "${SHIM_PI_RC:-1}"
EOF
  chmod +x "$STUB_DIR/pi"
}

# write_date_shim — a `date` that answers `+%s` from $SHIM_NOW when set, so
# refresh-budget's month math runs against a chosen instant; every other
# invocation (formats, -d, -u, ...) execs the real binary unchanged.
write_date_shim() {
  cat >"$STUB_DIR/date" <<EOF
#!/usr/bin/env bash
if [[ -n "\${SHIM_NOW:-}" && "\$#" -eq 1 && "\$1" == "+%s" ]]; then
  printf '%s\n' "\$SHIM_NOW"
  exit 0
fi
exec "$REAL_DATE" "\$@"
EOF
  chmod +x "$STUB_DIR/date"
}

write_fixtures() {
  cat >"$FIXTURE_DIR/claude_usage.json" <<'EOF'
{
  "five_hour": {"utilization": 12.5, "resets_at": "2026-08-03T22:00:00.296585+00:00"},
  "seven_day": {"utilization": 97.0, "resets_at": "2026-08-09T19:00:00.296585+00:00"},
  "seven_day_opus": null,
  "seven_day_sonnet": null,
  "extra_usage": {"is_enabled": true, "spend_limit_reached": false}
}
EOF
  cat >"$FIXTURE_DIR/statusline.json" <<'EOF'
{"rate_limits": {
  "five_hour": {"used_percentage": 55, "resets_at": 1785800000},
  "seven_day": {"used_percentage": 30, "resets_at": 1786200000}
}}
EOF
}

# The script's last curl argument is always the URL.
write_curl_shim() {
  cat >"$STUB_DIR/curl" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_LOG"
if [[ -n "${SHIM_CLAUDE_429:-}" ]]; then
  exit 22
fi
case "${@: -1}" in
  *api.anthropic.com/api/oauth/usage*) cat "$FIXTURE_DIR/claude_usage.json" ;;
  *openrouter.ai/api/v1/key*)
    # Consumed, never logged: the key arrives on stdin (-K -), and the whole
    # point of this shim is to prove it never lands anywhere else.
    stdin_content="$(cat)"
    if [[ -n "${SHIM_OR_FAIL:-}" ]]; then
      exit 22
    fi
    expect="${SHIM_OR_EXPECT_KEY:-sk-or-v1-SENTINELKEY123}"
    if [[ "$stdin_content" == *"Authorization: Bearer $expect"* ]]; then
      printf 'openrouter_key_on_stdin=yes\n' >>"$STUB_LOG"
    else
      printf 'openrouter_key_on_stdin=no\n' >>"$STUB_LOG"
    fi
    cat "$FIXTURE_DIR/or_key.json"
    ;;
  *openrouter.ai/api/v1/generation*)
    stdin_content="$(cat)"
    if [[ "$stdin_content" == *"Authorization: Bearer ${SHIM_OR_EXPECT_KEY:-sk-or-v1-SENTINELKEY123}"* ]]; then
      printf 'gen_key_on_stdin=yes\n' >>"$STUB_LOG"
    else
      printf 'gen_key_on_stdin=no\n' >>"$STUB_LOG"
    fi
    printf 'gen_url=%s\n' "${@: -1}" >>"$STUB_LOG"
    [[ -z "${SHIM_GEN_FAIL:-}" ]] || exit 22
    id="${@: -1}"
    id="${id##*id=}"
    [[ -f "$FIXTURE_DIR/gen_$id.json" ]] || exit 22
    cat "$FIXTURE_DIR/gen_$id.json"
    ;;
  *organizations/cost_report*)
    # The admin key arrives on stdin (-K -) only; log whether it did, never it.
    stdin_content="$(cat)"
    expect="${SHIM_CR_EXPECT_KEY:-sk-ant-admin01-SENTINELKEY456}"
    if [[ "$stdin_content" == *"x-api-key: $expect"* && "$stdin_content" == *"anthropic-version: 2023-06-01"* ]]; then
      printf 'cr_key_on_stdin=yes\n' >>"$STUB_LOG"
    else
      printf 'cr_key_on_stdin=no\n' >>"$STUB_LOG"
    fi
    [[ -z "${SHIM_CR_FAIL:-}" ]] || exit "$SHIM_CR_FAIL"
    if [[ -n "${SHIM_CR_MALFORMED:-}" ]]; then
      printf '%s\n' 'not json {'
      exit 0
    fi
    if [[ "${@: -1}" == *"page="* ]]; then
      cat "$FIXTURE_DIR/cr_page2.json"
    else
      cat "$FIXTURE_DIR/cr_page1.json"
    fi
    ;;
  *cursor.com/api/usage-summary*)
    # Same contract as the OpenRouter arm: the session cookie arrives on
    # stdin and is never logged.
    stdin_content="$(cat)"
    expect="${SHIM_CURSOR_EXPECT:-user_TESTACCOUNT::SENTINELCURSORTOKEN}"
    if [[ "$stdin_content" == *"Cookie: WorkosCursorSessionToken=$expect\""* ]]; then
      printf 'cursor_cookie_on_stdin=yes\n' >>"$STUB_LOG"
    else
      printf 'cursor_cookie_on_stdin=no\n' >>"$STUB_LOG"
    fi
    [[ -z "${SHIM_CURSOR_FAIL:-}" ]] || exit 22
    [[ -f "$FIXTURE_DIR/cursor_usage.json" ]] || exit 22
    cat "$FIXTURE_DIR/cursor_usage.json"
    ;;
  *) exit 22 ;;
esac
EOF
  chmod +x "$STUB_DIR/curl"
}

# Fake `codex app-server --stdio`: ignores the requests, emits canned frames.
# SHIM_CODEX_GENERIC swaps in a single 1440min (24h) window at 90% used — the
# static default below is pinned at 5h/7d buckets and can never emit a
# 1d/unknown/other key at >=85%, which the generic advisory wording needs.
# SHIM_CODEX_CUSTOM swaps in a caller-controlled window (usedPercent,
# windowDurationMins, and an optional resetsAt) — neither fixed frame can
# reach the >=95% gating verdicts, which need specific percentages and
# reset times chosen per test. resetsAt is computed from $(date +%s) at
# shim invocation time (offset by SHIM_CODEX_RESETS_IN seconds) rather than
# a baked-in epoch, so a test built on it can't age into failure; omitting
# the offset omits resetsAt entirely, for the null-reset case.
# SHIM_CODEX_LEGACY emits the pre-#201 frame (no planType, no top-level
# ordinaryUsageAllowed, no credits.unlimited/balance, no individualLimit,
# no spendControlReached/rateLimitReachedType): what an old codex build or
# an older cached response carries.
write_codex_shim() {
  cat >"$STUB_DIR/codex" <<'EOF'
#!/usr/bin/env bash
if [[ -n "${SHIM_CODEX_FAIL:-}" ]]; then
  exit 1
fi
printf '%s\n' '{"id":1,"result":{}}'
if [[ -n "${SHIM_CODEX_LEGACY:-}" ]]; then
  printf '%s\n' '{"id":2,"result":{"rateLimits":{"primary":{"usedPercent":42,"windowDurationMins":300,"resetsAt":1785800000},"secondary":{"usedPercent":61,"windowDurationMins":10080,"resetsAt":1786200000},"credits":{"hasCredits":true}}}}'
elif [[ -n "${SHIM_CODEX_GENERIC:-}" ]]; then
  printf '%s\n' '{"id":2,"result":{"rateLimits":{"primary":{"usedPercent":90,"windowDurationMins":1440},"credits":{"hasCredits":true},"planType":"team"}}}'
elif [[ -n "${SHIM_CODEX_MONTHLY:-}" ]]; then
  # 7d window resetting in SHIM_CODEX_WEEKLY_RESETS_IN seconds at 90% used;
  # individualLimit.resetsAt (the monthly reset) in SHIM_CODEX_INDIVIDUAL_RESETS_IN
  # seconds, or absent when unset.
  now=$(date +%s)
  limit_field=""
  if [[ -n "${SHIM_CODEX_INDIVIDUAL_RESETS_IN:-}" ]]; then
    limit_field=",\"individualLimit\":{\"remainingPercent\":40,\"resetsAt\":$((now + SHIM_CODEX_INDIVIDUAL_RESETS_IN))}"
  fi
  printf '{"id":2,"result":{"rateLimits":{"primary":{"usedPercent":90,"windowDurationMins":10080,"resetsAt":%s},"credits":{"hasCredits":true},"planType":"team"%s}}}\n' \
    "$((now + SHIM_CODEX_WEEKLY_RESETS_IN))" "$limit_field"
elif [[ -n "${SHIM_CODEX_CUSTOM:-}" ]]; then
  resets_field=""
  if [[ -n "${SHIM_CODEX_RESETS_IN:-}" ]]; then
    resets_field=",\"resetsAt\":$(($(date +%s) + SHIM_CODEX_RESETS_IN))"
  fi
  printf '{"id":2,"result":{"rateLimits":{"primary":{"usedPercent":%s,"windowDurationMins":%s%s},"credits":{"hasCredits":true},"planType":"team"}}}\n' \
    "$SHIM_CODEX_USED_PCT" "$SHIM_CODEX_WINDOW_MINS" "$resets_field"
else
  printf '%s\n' '{"id":2,"result":{"ordinaryUsageAllowed":true,"rateLimits":{"primary":{"usedPercent":42,"windowDurationMins":300,"resetsAt":1785800000},"secondary":{"usedPercent":61,"windowDurationMins":10080,"resetsAt":1786200000},"credits":{"hasCredits":true,"unlimited":false,"balance":"12.34"},"individualLimit":null,"spendControlReached":null,"planType":"team","rateLimitReachedType":null}}}'
fi
EOF
  chmod +x "$STUB_DIR/codex"
}

# Fake tmux: list-windows / list-panes / capture-pane, dispatched on $1.
# Defaults to "no windows" (exit 1) when its controlling env vars are unset —
# load-bearing: every EXISTING test in this file (which sets none of them)
# must see the pane-scrape tier fail exactly like before this shim existed.
write_tmux_shim() {
  cat >"$STUB_DIR/tmux" <<'EOF'
#!/usr/bin/env bash
case "$1" in
list-windows)
  [ -n "${SHIM_TMUX_WINDOWS:-}" ] || exit 1
  printf '%s\n' "$SHIM_TMUX_WINDOWS"
  ;;
list-panes)
  if [[ "$*" == *"@crew_id"* ]]; then
    [ -n "${SHIM_TMUX_CREW_PANES:-}" ] || exit 1
    printf '%s\n' "$SHIM_TMUX_CREW_PANES"
    exit 0
  fi
  [ -n "${SHIM_TMUX_PANES:-}" ] || exit 1
  printf '%s\n' "$SHIM_TMUX_PANES"
  ;;
capture-pane)
  pane="" prev=""
  for a in "$@"; do
    [ "$prev" = "-t" ] && pane="$a"
    prev="$a"
  done
  id="${pane#%}"
  var="SHIM_TMUX_CAPTURE_P${id}"
  val="${!var:-}"
  [ -n "$val" ] || exit 1
  printf '%s\n' "$val"
  ;;
*) exit 1 ;;
esac
EOF
  chmod +x "$STUB_DIR/tmux"
}

# write_cursor_shims — cursor_usage's host edges, pinned so every host takes the
# branch the test chose: a `uname` answering -s with Darwin when SHIM_UNAME_DARWIN
# is set and Linux otherwise (everything else execs the real binary), and a
# `security` that logs its call and fails unless a test opts in with a token,
# so no test ever reaches a real keychain.
write_cursor_shims() {
  cat >"$STUB_DIR/uname" <<EOS
#!/usr/bin/env bash
if [[ "\$#" -eq 1 && "\$1" == "-s" ]]; then
  if [[ -n "\${SHIM_UNAME_DARWIN:-}" ]]; then
    printf 'Darwin\n'
  else
    printf 'Linux\n'
  fi
  exit 0
fi
exec "$REAL_UNAME" "\$@"
EOS
  cat >"$STUB_DIR/security" <<'EOS'
#!/usr/bin/env bash
printf 'security %s\n' "$*" >>"$STUB_LOG"
if [[ -n "${SHIM_SECURITY_TOKEN:-}" ]]; then
  printf '%s\n' "$SHIM_SECURITY_TOKEN"
  exit 0
fi
exit 44
EOS
  chmod +x "$STUB_DIR/uname" "$STUB_DIR/security"
}

# write_cursor_agent_stub — answers --version from $SHIM_CURSOR_AGENT_VERSION
# (default a legacy Cursor build, not Grok). Anything else is logged and
# succeeds. grok and agy are not installed here.
write_cursor_agent_stub() {
  cat >"$STUB_DIR/cursor-agent" <<'EOF'
#!/usr/bin/env bash
if [[ "$1" == "--version" ]]; then
  printf '%s\n' "${SHIM_CURSOR_AGENT_VERSION:-cursor-agent 2026.09.01}"
  exit 0
fi
printf '%s\n' "$*" >>"$STUB_LOG"
if [[ "$*" == "usage --json" && -f "$FIXTURE_DIR/grok_usage.json" ]]; then
  cat "$FIXTURE_DIR/grok_usage.json"
fi
exit 0
EOF
  chmod +x "$STUB_DIR/cursor-agent"
}

# install_grok_stub — a `grok` that logs argv. `usage --json` prints the
# fixture when it exists and $SHIM_GROK_FAIL is empty; every other case exits 1.
install_grok_stub() {
  cat >"$STUB_DIR/grok" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_LOG"
if [[ "$*" == "usage --json" && -z "${SHIM_GROK_FAIL:-}" && -f "$FIXTURE_DIR/grok_usage.json" ]]; then
  cat "$FIXTURE_DIR/grok_usage.json"
  exit 0
fi
exit 1
EOF
  chmod +x "$STUB_DIR/grok"
}

# install_agy_stub — a `agy` that logs argv. `usage --json` prints the
# fixture when it exists and $SHIM_AGY_FAIL is empty; every other case exits 1.
# Call only from tests that write $FIXTURE_DIR/agy_usage.json.
install_agy_stub() {
  cat >"$STUB_DIR/agy" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_LOG"
if [[ "$*" == "usage --json" && -z "${SHIM_AGY_FAIL:-}" && -f "$FIXTURE_DIR/agy_usage.json" ]]; then
  cat "$FIXTURE_DIR/agy_usage.json"
  exit 0
fi
exit 1
EOF
  chmod +x "$STUB_DIR/agy"
}

# agy_usage_json — the normal two-group envelope. Fractions 0.72 / 0.73 /
# 0.50 / 1 map to gemini 7d 28%, gemini 5h 27%, claude_gpt 7d 50%, and an
# idle claude_gpt 5h (1970 reset).
agy_usage_json() {
  cat >"$FIXTURE_DIR/agy_usage.json" <<'EOF'
{
  "status": "SUCCESS",
  "command": {
    "data": {
      "groups": [
        {
          "name": "Gemini Models",
          "buckets": [
            {"id": "gemini-weekly", "window": "weekly", "remaining_fraction": 0.72, "reset_time": "2026-12-09T19:54:38Z"},
            {"id": "gemini-5h", "window": "5h", "remaining_fraction": 0.73, "reset_time": "2026-12-03T22:39:37Z"}
          ]
        },
        {
          "name": "Claude and GPT models",
          "buckets": [
            {"id": "claude-weekly", "window": "weekly", "remaining_fraction": 0.50, "reset_time": "2026-12-09T20:47:14Z"},
            {"id": "claude-5h", "window": "5h", "remaining_fraction": 1, "reset_time": "1970-01-01T00:00:00Z"}
          ]
        }
      ]
    }
  }
}
EOF
}

# grok_usage_json — weekly Premium usage. 13.97 rounds to 14.0. partialFailure
# null so a later probe can trust the document.
grok_usage_json() {
  cat >"$FIXTURE_DIR/grok_usage.json" <<'EOF'
{
  "plan": "Premium",
  "period": "weekly",
  "usedPercent": 13.97,
  "resetsAt": "2026-12-10T08:25:15Z",
  "payAsYouGo": {"mode": "unlimited", "usedCents": 0},
  "partialFailure": null
}
EOF
}

# cursor_auth <field> [token] — a synthetic Linux auth.json holding <token>
# (default the sentinel) under <field>.
cursor_auth() {
  mkdir -p "$XDG_CONFIG_HOME/cursor"
  jq -n --arg f "$1" --arg t "${2:-SENTINELCURSORTOKEN}" '{($f): $t}' >"$XDG_CONFIG_HOME/cursor/auth.json"
}

# cursor_config [dir] — a synthetic cli-config.json whose authInfo.authId
# carries the provider prefix the probe strips.
cursor_config() {
  local dir="${1:-$XDG_CONFIG_HOME/cursor}"
  mkdir -p "$dir"
  printf '%s\n' '{"version":1,"authInfo":{"authId":"auth0|user_TESTACCOUNT"}}' >"$dir/cli-config.json"
}

# cursor_jwt <sub> — a synthetic JWT-shaped token: base64url header and
# payload, unpadded, signature SENTINELSIG. The extra claim makes the payload
# need both padding and the -/_ translation.
cursor_jwt() {
  local header payload
  header=$(printf '%s' '{"alg":"none","typ":"JWT"}' | base64 | tr -d '\n=' | tr '+/' '-_')
  payload=$(jq -cnj --arg s "$1" '{sub: $s, x: "???>>>?"}' | base64 | tr -d '\n=' | tr '+/' '-_')
  printf '%s.%s.SENTINELSIG' "$header" "$payload"
}

# cursor_usage <json> — the stubbed usage-summary response body.
cursor_usage() {
  printf '%s\n' "$1" >"$FIXTURE_DIR/cursor_usage.json"
}

# cursor_individual_usage — an individual-plan response: two plan pools, ISO
# dates with fractional seconds, on-demand off.
cursor_individual_usage() {
  cursor_usage '{
    "billingCycleStart": "2026-09-14T08:12:31.000Z",
    "billingCycleEnd": "2026-10-14T08:12:31.000Z",
    "membershipType": "pro",
    "isUnlimited": false,
    "individualUsage": {
      "plan": {"enabled": true, "used": 1269, "limit": 2000, "remaining": 731,
               "autoPercentUsed": 41.25, "apiPercentUsed": 63.46, "totalPercentUsed": 52.36},
      "onDemand": {"enabled": false, "used": 0, "limit": null, "remaining": null}
    },
    "teamUsage": {}
  }'
}

@test "claude quota comes from the oauth endpoint with normalized windows" {
  run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  # The fixture's 7d window is 97.0% (>=85%) — the budget lever must visibly
  # fire a warning for it, and must NOT fire one for the 12.5% 5h window.
  # Its resets_at (2026-08-09) is already in the past, so the window does not
  # gate — the cache predates the reset (same exemption as dispatch's own
  # >=95% stop) — and the line carries no "(resets in ...)" parenthetical,
  # verified by requiring the "%" to butt directly against the em dash.
  [[ "$output" == *"budget lever: claude 7d at 97.0% — not binding: window has already reset"* ]]
  [[ "$output" != *"budget lever: claude 5h at 12.5"* ]]
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  run jq -r '.engines.claude.source' "$cache"
  [ "$output" = "oauth_usage" ]
  run jq '.engines.claude.windows["5h"].used_pct' "$cache"
  [ "$output" = "12.5" ]
  run jq '.engines.claude.windows["7d"].used_pct' "$cache"
  [ "$output" = "97.0" ]
  # Fractional +00:00 timestamps convert to epoch seconds.
  expected=$(jq -n '"2026-08-09T19:00:00Z" | fromdateiso8601')
  run jq ".engines.claude.windows[\"7d\"].resets_at == $expected" "$cache"
  [ "$output" = "true" ]
  run jq '.engines.claude.credits_cover' "$cache"
  [ "$output" = "true" ]
  # Null upstream windows are omitted.
  run jq '.engines.claude.windows | has("7d_opus")' "$cache"
  [ "$output" = "false" ]
  run jq '.engines.grok' "$cache"
  [ "$output" = "null" ]
}

@test "claude falls back to a fresh statusline cache when the endpoint fails" {
  cp "$FIXTURE_DIR/statusline.json" "$XDG_DATA_HOME/crew/claude-statusline.json" 2>/dev/null || {
    mkdir -p "$XDG_DATA_HOME/crew"
    cp "$FIXTURE_DIR/statusline.json" "$XDG_DATA_HOME/crew/claude-statusline.json"
  }
  SHIM_CLAUDE_429=1 run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  run jq -r '.engines.claude.source' "$cache"
  [ "$output" = "statusline_cache" ]
  run jq '.engines.claude.windows["5h"].used_pct' "$cache"
  [ "$output" = "55" ]
}

@test "a stale statusline cache is worse than unknown" {
  mkdir -p "$XDG_DATA_HOME/crew"
  cp "$FIXTURE_DIR/statusline.json" "$XDG_DATA_HOME/crew/claude-statusline.json"
  touch -d '3 hours ago' "$XDG_DATA_HOME/crew/claude-statusline.json"
  SHIM_CLAUDE_429=1 run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"claude quota unknown"* ]]
  run jq '.engines.claude' "$XDG_DATA_HOME/crew/engine-budget.json"
  [ "$output" = "null" ]
}

@test "codex windows are named by duration, not by primary/secondary slot" {
  run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  run jq -r '.engines.codex.source' "$cache"
  [ "$output" = "app-server" ]
  run jq '.engines.codex.windows["5h"].used_pct' "$cache"
  [ "$output" = "42" ]
  run jq '.engines.codex.windows["7d"].used_pct' "$cache"
  [ "$output" = "61" ]
  run jq '.engines.codex.credits_cover' "$cache"
  [ "$output" = "true" ]
}

@test "codex records plan_type and the absolute-limit signals from the response" {
  run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  run jq -r '.engines.codex.plan_type' "$cache"
  [ "$output" = "team" ]
  run jq '.engines.codex.limit_reached.ordinary_usage_allowed' "$cache"
  [ "$output" = "true" ]
  run jq '.engines.codex.limit_reached.rate_limit_reached_type' "$cache"
  [ "$output" = "null" ]
  run jq '.engines.codex.limit_reached.spend_control_reached' "$cache"
  [ "$output" = "null" ]
  # credits.unlimited is a boolean false, not the `// null` collapse of it.
  run jq '.engines.codex.limit_reached.credits_unlimited' "$cache"
  [ "$output" = "false" ]
  run jq -r '.engines.codex.limit_reached.credits_balance' "$cache"
  [ "$output" = "12.34" ]
  run jq '.engines.codex.limit_reached.individual_remaining_percent' "$cache"
  [ "$output" = "null" ]
  run jq '.engines.codex.limit_reached.individual_resets_at' "$cache"
  [ "$output" = "null" ]
}

@test "claude plan_type stays null: the oauth payload carries no plan key" {
  run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  run jq '.engines.claude.plan_type' "$XDG_DATA_HOME/crew/engine-budget.json"
  [ "$output" = "null" ]
}

@test "the summary line prints the codex plan tier in brackets" {
  run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"codex: [team] 5h 42% used"* ]]
}

@test "a legacy codex response records a null tier and null absolute-limit fields" {
  SHIM_CODEX_LEGACY=1 run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  run jq '.engines.codex.plan_type' "$cache"
  [ "$output" = "null" ]
  run jq '.engines.codex.limit_reached.ordinary_usage_allowed' "$cache"
  [ "$output" = "null" ]
  run jq '.engines.codex.limit_reached.rate_limit_reached_type' "$cache"
  [ "$output" = "null" ]
  run jq '.engines.codex.limit_reached.spend_control_reached' "$cache"
  [ "$output" = "null" ]
  run jq '.engines.codex.limit_reached.credits_unlimited' "$cache"
  [ "$output" = "null" ]
  run jq '.engines.codex.limit_reached.credits_balance' "$cache"
  [ "$output" = "null" ]
  run jq '.engines.codex.limit_reached.individual_remaining_percent' "$cache"
  [ "$output" = "null" ]
  run jq '.engines.codex.limit_reached.individual_resets_at' "$cache"
  [ "$output" = "null" ]
}

@test "a codex failure degrades to null, never to exhausted" {
  SHIM_CODEX_FAIL=1 run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"codex quota unknown"* ]]
  run jq '.engines.codex' "$XDG_DATA_HOME/crew/engine-budget.json"
  [ "$output" = "null" ]
}

@test "pane-scrape derives resets_at from the parsed countdown, for both windows" {
  now=$(date +%s)
  SHIM_TMUX_WINDOWS=$'@1\tnova' \
    SHIM_TMUX_PANES=$'@1\t%10' \
    SHIM_TMUX_CAPTURE_P10=$'  🤖 Sonnet 5 🧠 high | 📊 170k/1M | ⚡ 89% (10m → 05:20) 7d 61% (9h49m)\n  -- INSERT -- ⏵⏵ auto mode on (shift+tab to cycle)' \
    SHIM_CLAUDE_429=1 run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  run jq -r '.engines.claude.source' "$cache"
  [ "$output" = "pane_scrape" ]
  run jq '.engines.claude.windows["5h"].used_pct' "$cache"
  [ "$output" = "89" ]
  run jq '.engines.claude.windows["7d"].used_pct' "$cache"
  [ "$output" = "61" ]
  # "10m -> 05:20" parses to a 600s countdown despite the arrow tail, and
  # "9h49m" (9*3600 + 49*60 = 35340s) parses without one.
  run jq '.engines.claude.windows["5h"].resets_at' "$cache"
  [ "$output" -ge $((now + 540)) ]
  [ "$output" -le $((now + 660)) ]
  run jq '.engines.claude.windows["7d"].resets_at' "$cache"
  [ "$output" -ge $((now + 35240)) ]
  [ "$output" -le $((now + 35440)) ]
  run jq '.engines.claude.credits_cover' "$cache"
  [ "$output" = "null" ]
}

@test "pane-scrape aggregates by max across multiple worker windows" {
  now=$(date +%s)
  SHIM_TMUX_WINDOWS=$'@1\tnova\n@2\tember' \
    SHIM_TMUX_PANES=$'@1\t%10\n@2\t%20' \
    SHIM_TMUX_CAPTURE_P10=$'  ⚡ 42% (10m)' \
    SHIM_TMUX_CAPTURE_P20=$'  ⚡ 89% (5m) 7d 70% (2h)' \
    SHIM_CLAUDE_429=1 run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  run jq '.engines.claude.windows["5h"].used_pct' "$cache"
  [ "$output" = "89" ]
  run jq '.engines.claude.windows["7d"].used_pct' "$cache"
  [ "$output" = "70" ]
  # The winning percentage (89%, from pane %20) carries pane %20's own
  # countdown (5m = 300s), not pane %10's higher 10m — the max comparison
  # picks the pane, not the longest countdown.
  run jq '.engines.claude.windows["5h"].resets_at' "$cache"
  [ "$output" -ge $((now + 240)) ]
  [ "$output" -le $((now + 420)) ]
  run jq '.engines.claude.windows["7d"].resets_at' "$cache"
  [ "$output" -ge $((now + 7140)) ]
  [ "$output" -le $((now + 7320)) ]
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


# Pane-scrape rows share the quota-unknown or used_pct assertions. Each row
# gets its own XDG_DATA_HOME so a previous row's engine-budget.json cannot
# satisfy the next. The tmux/curl shims come from setup(); these rows do not
# call stub_bin, and they do not change PATH (the row body runs in keep_row's
# subshell).
quota_unknown_row() { # windows panes capture id
  local windows panes capture
  windows=$(printf '%b' "$1")
  panes=$(printf '%b' "$2")
  capture=$(printf '%b' "$3")
  export XDG_DATA_HOME="$BATS_TEST_TMPDIR/data-$4"
  mkdir -p "$XDG_DATA_HOME"
  SHIM_TMUX_WINDOWS="$windows" \
    SHIM_TMUX_PANES="$panes" \
    SHIM_TMUX_CAPTURE_P10="$capture" \
    SHIM_CLAUDE_429=1 run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"claude quota unknown"* ]]
  run jq '.engines.claude' "$XDG_DATA_HOME/crew/engine-budget.json"
  [ "$output" = "null" ]
}

used_pct_row() { # pct capture id
  local capture
  capture=$(printf '%b' "$2")
  export XDG_DATA_HOME="$BATS_TEST_TMPDIR/data-$3"
  mkdir -p "$XDG_DATA_HOME"
  SHIM_TMUX_WINDOWS=$'@1\tnova' \
    SHIM_TMUX_PANES=$'@1\t%10' \
    SHIM_TMUX_CAPTURE_P10="$capture" \
    SHIM_CLAUDE_429=1 run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  run jq '.engines.claude.windows["5h"].used_pct' "$XDG_DATA_HOME/crew/engine-budget.json"
  [ "$output" = "$1" ]
}

# 22350s / 2310s sit off the exact minute boundary so probe_codex's own later
# date cannot round the rendered reset down a minute.
codex_hold_row() { # mins resets fragment id
  export XDG_DATA_HOME="$BATS_TEST_TMPDIR/data-$4"
  mkdir -p "$XDG_DATA_HOME"
  SHIM_CLAUDE_429=1 SHIM_CODEX_CUSTOM=1 SHIM_CODEX_USED_PCT=99 \
    SHIM_CODEX_WINDOW_MINS="$1" SHIM_CODEX_RESETS_IN="$2" run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"$3"* ]]
}

# Offsets are seconds from now. 4d3h = 356400s (row day-form, checked on 7d).
# "08m" is 480s (row zero-pad, checked on 5h) — a leading zero must not crash.
countdown_row() { # window pct lo hi capture id
  local window=$1 pct=$2 lo=$3 hi=$4 capture now cache
  capture=$(printf '%b' "$5")
  export XDG_DATA_HOME="$BATS_TEST_TMPDIR/data-$6"
  mkdir -p "$XDG_DATA_HOME"
  now=$(date +%s)
  SHIM_TMUX_WINDOWS=$'@1\tnova' \
    SHIM_TMUX_PANES=$'@1\t%10' \
    SHIM_TMUX_CAPTURE_P10="$capture" \
    SHIM_CLAUDE_429=1 run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  run jq --arg w "$window" '.engines.claude.windows[$w].used_pct' "$cache"
  [ "$output" = "$pct" ]
  run jq --arg w "$window" '.engines.claude.windows[$w].resets_at' "$cache"
  [ "$output" -ge $((now + lo)) ]
  [ "$output" -le $((now + hi)) ]
}

# F69: captures that must not yield a quota. The oversized row is the value
# "10#$p" wraps to 42; a 4-digit run never matches the {1,3} marker. Per-row
# XDG_DATA_HOME (see quota_unknown_row).
@test "pane-scrape reports quota unknown for a non-reading capture" {
  begin_rows
  local row windows panes capture
  while IFS='|' read -r row windows panes capture; do
    [ -n "$row" ] || continue
    keep_row "$row" quota_unknown_row "$windows" "$panes" "$capture" "$row"
  done <<'ROWS'
dispatcher|@1\tdispatcher|@1\t%10|  ⚡ 97% (1m)
stray|@1\tnova|@1\t%10|Reading WORKER_TASK.md — example line: ⚡ 97% (2h53m → 00:20)\n  ⎿  Done (3 tool uses)\n  -- INSERT -- ⏵⏵ auto mode on (shift+tab to cycle)
oversize|@1\tnova|@1\t%10|  ⚡ 55340232221128654890% (10m)
four-digit|@1\tnova|@1\t%10|  ⚡ 1234% (10m)
ROWS
  finish_rows 4
}

# Fixtures below are trimmed from live claude worker panes
# (`tmux capture-pane -p -t <pane>`, 2026-09-24): subagent rows render BELOW
# the statusline and mode line.
@test "pane-scrape finds the statusline above a mode line with subagent rows below" {
  now=$(date +%s)
  SHIM_TMUX_WINDOWS=$'@1\tnova' \
    SHIM_TMUX_PANES=$'@1\t%10' \
    SHIM_TMUX_CAPTURE_P10=$'  ⎿  Done (3 tool uses)\n\n  🤖 Sonnet 5 🧠 med | 📊 120k/1M | ⚡ 2% (4h44m → 13:10)\n  -- INSERT -- ⏵⏵ auto mode on (shift+tab to cycle) · PR #308 · ← for agents\n\n  ● main\n  ◯ shell-reviewer  Review dispatch.sh diff        13s · ↓ 25.3k tokens' \
    SHIM_CLAUDE_429=1 run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  run jq -r '.engines.claude.source' "$cache"
  [ "$output" = "pane_scrape" ]
  run jq '.engines.claude.windows["5h"].used_pct' "$cache"
  [ "$output" = "2" ]
  run jq '.engines.claude.windows["5h"].resets_at' "$cache"
  [ "$output" -ge $((now + 16940)) ]
  [ "$output" -le $((now + 17140)) ]
  run jq '.engines.claude.windows | has("7d")' "$cache"
  [ "$output" = "false" ]
}

@test "pane-scrape parses the 7d day-form countdown with subagent rows below" {
  now=$(date +%s)
  SHIM_TMUX_WINDOWS=$'@1\tnova' \
    SHIM_TMUX_PANES=$'@1\t%10' \
    SHIM_TMUX_CAPTURE_P10=$'  🤖 Sonnet 5 🧠 med | 📊 120k/1M | ⚡ 13% (2h4m → 23:20) 7d 95% (3d14h)\n  -- INSERT -- ⏵⏵ auto mode on (shift+tab to cycle) · ← for agents\n\n  ● main\n  ◯ go-reviewer  Review diff        9s · ↓ 4k tokens' \
    SHIM_CLAUDE_429=1 run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  run jq '.engines.claude.windows["5h"].used_pct' "$cache"
  [ "$output" = "13" ]
  run jq '.engines.claude.windows["7d"].used_pct' "$cache"
  [ "$output" = "95" ]
  # 3d14h = 3*86400 + 14*3600 = 309600s
  run jq '.engines.claude.windows["7d"].resets_at' "$cache"
  [ "$output" -ge $((now + 309500)) ]
  [ "$output" -le $((now + 309700)) ]
}

# F70: one anchored 5h percentage. Per-row XDG_DATA_HOME (see used_pct_row).
@test "pane-scrape reads a single 5h percentage from the anchored statusline" {
  begin_rows
  local row pct capture
  while IFS='|' read -r row pct capture; do
    [ -n "$row" ] || continue
    keep_row "$row" used_pct_row "$pct" "$capture" "$row"
  done <<'ROWS'
no-subagents|31|  🤖 Sonnet 5 🧠 med | 📊 120k/1M | ⚡ 31% (1h0m → 13:10)\n  -- INSERT -- ⏵⏵ auto mode on (shift+tab to cycle)
mode-glyph|44|  🤖 Sonnet 5 | ⚡ 44% (1h0m → 13:10)\n  -- INSERT -- ⏵⏵ auto mode on (shift+tab to cycle)\n\n  ● main\n  ◯ go-reviewer  saw ⏵⏵ in output        9s
ROWS
  finish_rows 2
}

@test "pane-scrape reads the bottom block, not a pasted statusline higher in the scrollback" {
  SHIM_TMUX_WINDOWS=$'@1\tnova' \
    SHIM_TMUX_PANES=$'@1\t%10' \
    SHIM_TMUX_CAPTURE_P10=$'  🤖 Sonnet 5 | ⚡ 97% (2h53m → 00:20) 7d 99% (1d1h)\n  -- INSERT -- ⏵⏵ auto mode on (shift+tab to cycle)\n  ⎿  Done (3 tool uses)\n  🤖 Sonnet 5 | ⚡ 13% (2h4m → 23:20)\n  -- INSERT -- ⏵⏵ auto mode on (shift+tab to cycle)\n\n  ● main\n  ◯ go-reviewer  Review diff        9s' \
    SHIM_CLAUDE_429=1 run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  run jq '.engines.claude.windows["5h"].used_pct' "$cache"
  [ "$output" = "13" ]
  run jq '.engines.claude.windows | has("7d")' "$cache"
  [ "$output" = "false" ]
}

@test "pane-scrape degrades to unknown with no error when no worker windows exist" {
  SHIM_CLAUDE_429=1 run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"claude quota unknown"* ]]
  run jq '.engines.claude' "$XDG_DATA_HOME/crew/engine-budget.json"
  [ "$output" = "null" ]
}

# Neither existing fixture crosses the >=85% advisory filter, so a fresh
# fixture (future epochs, computed at write time — the oauth fixture is
# only a "past reset" case because its hardcoded 2026-08 dates aged into
# one) is the only way to exercise the window-differentiated wording, the
# pace clause, and the "in <reltime>" summary tail together.
@test "budget lever advisory is window-differentiated, with time and pace" {
  mkdir -p "$XDG_DATA_HOME/crew"
  now=$(date +%s)
  # 5h: 91% used, ~35m to reset (2130s, not the exact minute boundary —
  # leaves margin so the script's own later `date +%s` can't round it down
  # to 34m). 7d: 97% used, 338688s (3d 22h) to reset, chosen so elapsed_pct
  # lands on an exact 44.0 and "ahead" rounds to a clean 53.
  cat >"$XDG_DATA_HOME/crew/claude-statusline.json" <<EOF
{"rate_limits": {
  "five_hour": {"used_percentage": 91, "resets_at": $((now + 2130))},
  "seven_day": {"used_percentage": 97, "resets_at": $((now + 338688))}
}}
EOF
  SHIM_CLAUDE_429=1 SHIM_CODEX_GENERIC=1 run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"budget lever: claude 5h at 91% (resets in 35m) — short window: prefer waiting past the reset to shedding burn class"* ]]
  [[ "$output" == *"budget lever: claude 7d at 97% (resets in 3d 22h, 53 points ahead of pace) — binding window; not holdable: 3d 22h is outside the window's last 15%, hand the task back"* ]]
  [[ "$output" == *"budget lever: codex 1d at 90% — approaching quota (>=85%), prefer a cheaper burn class or rotate engines -> skill dispatcher:budget-holds"* ]]
  # The summary line gains the relative remaining only on a future reset —
  # the oauth fixture's past-dated one has no ", in ..." tail by design.
  [[ "$output" == *"claude: "*"(resets "*", in "* ]]
}

@test "the nearer of two >=95% windows on one engine defers, never reads holdable" {
  mkdir -p "$XDG_DATA_HOME/crew"
  now=$(date +%s)
  # Both windows clear the 95% gate; 7d's resets_at is the later one, so
  # rule 3 makes it the sole gating window. The nearer 5h window must defer
  # to it by key, not be judged on its own (much sooner) elapsed time — the
  # wrong-window bug this fold exists to prevent. Pinning the 5h row's full
  # text (not just a loose "not binding" substring) is what rules out
  # "holdable" leaking in from the wrong window. 330s (not the exact 5m
  # boundary) leaves margin so the script's own later `date +%s` can't round
  # it down to 4m.
  cat >"$XDG_DATA_HOME/crew/claude-statusline.json" <<EOF
{"rate_limits": {
  "five_hour": {"used_percentage": 96, "resets_at": $((now + 330))},
  "seven_day": {"used_percentage": 97, "resets_at": $((now + 300000))}
}}
EOF
  SHIM_CLAUDE_429=1 SHIM_CODEX_GENERIC=1 run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"budget lever: claude 5h at 96% (resets in 5m) — not binding: claude is gated until 7d resets"* ]]
}

@test "a sized window at >=95% with a null resets_at is unholdable, with no binding-window prefix" {
  mkdir -p "$XDG_DATA_HOME/crew"
  # 5h has a nominal length (wsecs) but no resets_at at all — rule 1 (no
  # usable deadline) must still catch it even though the window is sized,
  # not just the unsized rule 2 case below.
  cat >"$XDG_DATA_HOME/crew/claude-statusline.json" <<'EOF'
{"rate_limits": {
  "five_hour": {"used_percentage": 96, "resets_at": null}
}}
EOF
  SHIM_CLAUDE_429=1 SHIM_CODEX_GENERIC=1 run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"budget lever: claude 5h at 96% — not holdable: no reset time, hand the task back"* ]]
}

@test "a >=95% window whose reset has passed does not gate, a future sibling does" {
  mkdir -p "$XDG_DATA_HOME/crew"
  now=$(date +%s)
  # The 5h window is exhausted but its reset already passed (#548) — the
  # cache predates the rollover, so it must not gate. The 7d window is real,
  # future, and sized, so it binds and the 5h sibling defers to it.
  cat >"$XDG_DATA_HOME/crew/claude-statusline.json" <<EOF
{"rate_limits": {
  "five_hour": {"used_percentage": 97, "resets_at": $((now - 100))},
  "seven_day": {"used_percentage": 96, "resets_at": $((now + 300000))}
}}
EOF
  SHIM_CLAUDE_429=1 SHIM_CODEX_GENERIC=1 run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"budget lever: claude 5h at 97% — not binding: claude is gated until 7d resets"* ]]
  [[ "$output" == *"budget lever: claude 7d at 96% (resets in 3d 11h"*"binding window; not holdable"* ]]
}

# F73: unsized 1d window is unholdable; a sized 5h window inside its last 15%
# is holdable. Per-row XDG_DATA_HOME (see codex_hold_row).
@test "codex hold wording follows nominal length and the last 15 percent" {
  begin_rows
  local row mins resets fragment
  while IFS='|' read -r row mins resets fragment; do
    [ -n "$row" ] || continue
    keep_row "$row" codex_hold_row "$mins" "$resets" "$fragment" "$row"
  done <<'ROWS'
unsized|1440|22350|budget lever: codex 1d at 99% (resets in 6h 12m) — not holdable: window has no nominal length, hand the task back
holdable|300|2310|budget lever: codex 5h at 99% (resets in 38m) — binding window; holdable: inside the window's last 15%, wait past the reset
ROWS
  finish_rows 2
}

# F74: a day-form countdown and a zero-padded minute countdown. Per-row
# XDG_DATA_HOME (see countdown_row).
@test "pane-scrape parses a countdown into used_pct and resets_at" {
  begin_rows
  local row window pct lo hi capture
  while IFS='|' read -r row window pct lo hi capture; do
    [ -n "$row" ] || continue
    keep_row "$row" countdown_row "$window" "$pct" "$lo" "$hi" "$capture" "$row"
  done <<'ROWS'
day-form|7d|91|356280|356520|  ⚡ 50% (2h) 7d 91% (4d3h)
zero-pad|5h|42|420|540|  ⚡ 42% (08m)
ROWS
  finish_rows 2
}

@test "pane-scrape leaves resets_at null when no countdown parenthetical is present" {
  SHIM_TMUX_WINDOWS=$'@1\tnova' \
    SHIM_TMUX_PANES=$'@1\t%10' \
    SHIM_TMUX_CAPTURE_P10=$'  ⚡ 50% 7d 61%' \
    SHIM_CLAUDE_429=1 run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  run jq '.engines.claude.windows["5h"].resets_at' "$cache"
  [ "$output" = "null" ]
  run jq '.engines.claude.windows["7d"].resets_at' "$cache"
  [ "$output" = "null" ]
}

@test "pane-scrape leaves resets_at null for an unparseable parenthetical" {
  SHIM_TMUX_WINDOWS=$'@1\tnova' \
    SHIM_TMUX_PANES=$'@1\t%10' \
    SHIM_TMUX_CAPTURE_P10=$'  ⚡ 50% (soon) 7d 61% (later today)' \
    SHIM_CLAUDE_429=1 run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  run jq '.engines.claude.windows["5h"].resets_at' "$cache"
  [ "$output" = "null" ]
  run jq '.engines.claude.windows["7d"].resets_at' "$cache"
  [ "$output" = "null" ]
}

@test "pane-scrape rejects a countdown longer than the window's nominal length" {
  SHIM_TMUX_WINDOWS=$'@1\tnova' \
    SHIM_TMUX_PANES=$'@1\t%10' \
    SHIM_TMUX_CAPTURE_P10=$'  ⚡ 50% (6h) 7d 61% (8d)' \
    SHIM_CLAUDE_429=1 run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  run jq '.engines.claude.windows["5h"].resets_at' "$cache"
  [ "$output" = "null" ]
  run jq '.engines.claude.windows["7d"].resets_at' "$cache"
  [ "$output" = "null" ]
}

# F75: padded, clamped, and one-digit 5h percentages. The one-digit row keeps
# the {1,3} marker from dropping the short end of the range. Per-row
# XDG_DATA_HOME (see used_pct_row).
@test "pane-scrape reads a padded clamped or one-digit 5h percentage" {
  begin_rows
  local row pct capture
  while IFS='|' read -r row pct capture; do
    [ -n "$row" ] || continue
    keep_row "$row" used_pct_row "$pct" "$capture" "$row"
  done <<'ROWS'
zero-padded|8|  ⚡ 08% (10m)
clamped|100|  ⚡ 999% (10m)
one-digit|5|  ⚡ 5% (10m)
ROWS
  finish_rows 3
}

@test "pane-scrape treats a leading-zero multi-digit component as base 10" {
  now=$(date +%s)
  SHIM_TMUX_WINDOWS=$'@1\tnova' \
    SHIM_TMUX_PANES=$'@1\t%10' \
    SHIM_TMUX_CAPTURE_P10=$'  ⚡ 50% (10m) 7d 61% (010h)' \
    SHIM_CLAUDE_429=1 run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  # "010h" is read as base-10 10 (36000s), not octal 8 — well inside the 7d
  # window's nominal length, so it survives the guard.
  run jq '.engines.claude.windows["7d"].resets_at' "$cache"
  [ "$output" -ge $((now + 35880)) ]
  [ "$output" -le $((now + 36120)) ]
}

@test "pane-scrape yields a null resets_at for an absurd day count, not a wrong clock" {
  SHIM_TMUX_WINDOWS=$'@1\tnova' \
    SHIM_TMUX_PANES=$'@1\t%10' \
    SHIM_TMUX_CAPTURE_P10=$'  ⚡ 50% (10m) 7d 61% (213503982334602d)' \
    SHIM_CLAUDE_429=1 run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  run jq '.engines.claude.windows["7d"].used_pct' "$cache"
  [ "$output" = "61" ]
  run jq '.engines.claude.windows["7d"].resets_at' "$cache"
  [ "$output" = "null" ]
}

@test "pane-scrape tie-break picks the larger remaining when percentages match" {
  now=$(date +%s)
  SHIM_TMUX_WINDOWS=$'@1\tnova\n@2\tember' \
    SHIM_TMUX_PANES=$'@1\t%10\n@2\t%20' \
    SHIM_TMUX_CAPTURE_P10=$'  ⚡ 70% (5m)' \
    SHIM_TMUX_CAPTURE_P20=$'  ⚡ 70% (20m)' \
    SHIM_CLAUDE_429=1 run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  run jq '.engines.claude.windows["5h"].used_pct' "$cache"
  [ "$output" = "70" ]
  # Both panes report 70% — the tie-break must keep the larger remaining
  # (pane %20's 20m), not whichever pane happened to be scanned first.
  run jq '.engines.claude.windows["5h"].resets_at' "$cache"
  [ "$output" -ge $((now + 1140)) ]
  [ "$output" -le $((now + 1260)) ]
}

@test "no OpenRouter key leaves pi unknown without blocking" {
  run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"pi spend unknown"* ]]
  [[ "$output" == *"OPENROUTER_API_KEY"* ]]
  [[ "$output" == *"keyFile"* ]]
  [[ "$output" == *"pi: unknown"* ]]
  run jq '.engines.pi' "$XDG_DATA_HOME/crew/engine-budget.json"
  [ "$output" = "null" ]
  ! grep -q openrouter "$STUB_LOG"
}

@test "pi spend and target render mid-month with a projection" {
  or_key_fixture 40
  now=$("$REAL_DATE" -u -d '2026-09-10T00:00:00Z' +%s)
  start_epoch=$("$REAL_DATE" -u -d '2026-09-01T00:00:00Z' +%s)
  reset_epoch=$("$REAL_DATE" -u -d '2026-10-01T00:00:00Z' +%s)
  SHIM_NOW="$now" DISPATCH_OPENROUTER_MONTHLY_USD=50 \
    OPENROUTER_API_KEY=sk-or-v1-SENTINELKEY123 run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *'pi: openrouter $40.00 of $50.00 monthly target'* ]]
  [[ "$output" == *'projected $133.33 at month end'* ]]
  [[ "$output" == *'budget lever: pi projected $133.33 at month end, over the $50.00 monthly target'* ]]
  [[ "$output" != *"SENTINELKEY123"* ]]
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  run jq -r '.engines.pi.source' "$cache"
  [ "$output" = "openrouter_key" ]
  run jq '.engines.pi.spend_usd' "$cache"
  [ "$output" = "40" ]
  run jq '.engines.pi.target_usd' "$cache"
  [ "$output" = "50" ]
  run jq '.engines.pi.windows.month.used_pct' "$cache"
  [ "$output" = "80" ]
  run jq '.engines.pi.windows.month.starts_at' "$cache"
  [ "$output" = "$start_epoch" ]
  run jq '.engines.pi.windows.month.resets_at' "$cache"
  [ "$output" = "$reset_epoch" ]
  run jq '.engines.pi.elapsed_pct' "$cache"
  [ "$output" = "30" ]
  run jq '(.engines.pi.projected_month_end_usd * 100 | round)' "$cache"
  [ "$output" = "13333" ]
  run ! grep -q SENTINELKEY123 "$cache"
  run ! grep -q SENTINELKEY123 "$STUB_LOG"
  grep -q "openrouter_key_on_stdin=yes" "$STUB_LOG"
}

@test "the key file wins over OPENROUTER_API_KEY" {
  or_key_fixture 10
  keyfile="$BATS_TEST_TMPDIR/or-key"
  printf 'sk-or-v1-FILEKEY\r\n' >"$keyfile"
  DISPATCH_OPENROUTER_KEY_FILE="$keyfile" OPENROUTER_API_KEY=sk-or-v1-SENTINELKEY123 \
    SHIM_OR_EXPECT_KEY=sk-or-v1-FILEKEY run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" != *"SENTINELKEY123"* ]]
  [[ "$output" != *"FILEKEY"* ]]
  grep -q "openrouter_key_on_stdin=yes" "$STUB_LOG"
}

@test "an unreadable key file with no env leaves pi unknown" {
  keyfile="$BATS_TEST_TMPDIR/or-key-missing"
  DISPATCH_OPENROUTER_KEY_FILE="$keyfile" run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"pi spend unknown"* ]]
  run jq '.engines.pi' "$XDG_DATA_HOME/crew/engine-budget.json"
  [ "$output" = "null" ]
}

@test "an unreadable key file never falls back to OPENROUTER_API_KEY" {
  or_key_fixture 10
  keyfile="$BATS_TEST_TMPDIR/or-key-missing"
  DISPATCH_OPENROUTER_KEY_FILE="$keyfile" OPENROUTER_API_KEY=sk-or-v1-SENTINELKEY123 \
    run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"is unreadable or empty"* ]]
  [[ "$output" != *"SENTINELKEY123"* ]]
  run jq '.engines.pi' "$XDG_DATA_HOME/crew/engine-budget.json"
  [ "$output" = "null" ]
  ! grep -q openrouter "$STUB_LOG"
}

@test "an empty key file never falls back to OPENROUTER_API_KEY" {
  or_key_fixture 10
  keyfile="$BATS_TEST_TMPDIR/or-key-empty"
  : >"$keyfile"
  DISPATCH_OPENROUTER_KEY_FILE="$keyfile" OPENROUTER_API_KEY=sk-or-v1-SENTINELKEY123 \
    run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"is unreadable or empty"* ]]
  [[ "$output" != *"SENTINELKEY123"* ]]
  run jq '.engines.pi' "$XDG_DATA_HOME/crew/engine-budget.json"
  [ "$output" = "null" ]
  ! grep -q openrouter "$STUB_LOG"
}

@test "a malformed key response leaves pi unknown" {
  jq -n '{data: {}}' >"$FIXTURE_DIR/or_key.json"
  OPENROUTER_API_KEY=sk-or-v1-SENTINELKEY123 run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"call failed"* ]]
  run jq '.engines.pi' "$XDG_DATA_HOME/crew/engine-budget.json"
  [ "$output" = "null" ]
}

@test "no target records spend without a gating window" {
  or_key_fixture 40
  now=$("$REAL_DATE" -u -d '2026-09-10T00:00:00Z' +%s)
  reset_epoch=$("$REAL_DATE" -u -d '2026-10-01T00:00:00Z' +%s)
  SHIM_NOW="$now" OPENROUTER_API_KEY=sk-or-v1-SENTINELKEY123 run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"month-to-date (no monthly target"* ]]
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  run jq '.engines.pi.spend_usd' "$cache"
  [ "$output" = "40" ]
  run jq '.engines.pi.target_usd' "$cache"
  [ "$output" = "null" ]
  run jq '.engines.pi.windows' "$cache"
  [ "$output" = "{}" ]
  run jq '.engines.pi.resets_at' "$cache"
  [ "$output" = "$reset_epoch" ]
}

@test "the first 24h of the month suppress the projection" {
  or_key_fixture 5
  now=$("$REAL_DATE" -u -d '2026-09-01T06:00:00Z' +%s)
  SHIM_NOW="$now" DISPATCH_OPENROUTER_MONTHLY_USD=50 \
    OPENROUTER_API_KEY=sk-or-v1-SENTINELKEY123 run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"too early to project"* ]]
  [[ "$output" != *'budget lever: pi projected $'* ]]
  run jq '.engines.pi.projected_month_end_usd' "$XDG_DATA_HOME/crew/engine-budget.json"
  [ "$output" = "null" ]
}

@test "December rolls the reset over to next January" {
  or_key_fixture 1
  now=$("$REAL_DATE" -u -d '2026-12-15T00:00:00Z' +%s)
  reset_epoch=$("$REAL_DATE" -u -d '2027-01-01T00:00:00Z' +%s)
  SHIM_NOW="$now" OPENROUTER_API_KEY=sk-or-v1-SENTINELKEY123 run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  run jq '.engines.pi.resets_at' "$XDG_DATA_HOME/crew/engine-budget.json"
  [ "$output" = "$reset_epoch" ]
}

@test "a failed OpenRouter call leaves pi unknown, not exhausted" {
  SHIM_OR_FAIL=1 OPENROUTER_API_KEY=sk-or-v1-SENTINELKEY123 run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"pi spend unknown"* ]]
  [[ "$output" == *"failed"* ]]
  run jq '.engines.pi' "$XDG_DATA_HOME/crew/engine-budget.json"
  [ "$output" = "null" ]
}

@test "a malformed monthly target is ignored with a warning" {
  or_key_fixture 40
  DISPATCH_OPENROUTER_MONTHLY_USD=abc OPENROUTER_API_KEY=sk-or-v1-SENTINELKEY123 run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"DISPATCH_OPENROUTER_MONTHLY_USD"* ]]
  [[ "$output" == *"not a positive number"* ]]
  run jq '.engines.pi.target_usd' "$XDG_DATA_HOME/crew/engine-budget.json"
  [ "$output" = "null" ]
  run jq '.engines.pi.windows' "$XDG_DATA_HOME/crew/engine-budget.json"
  [ "$output" = "{}" ]
}

@test "a zero monthly target is ignored with a warning" {
  or_key_fixture 40
  DISPATCH_OPENROUTER_MONTHLY_USD=0 OPENROUTER_API_KEY=sk-or-v1-SENTINELKEY123 run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"DISPATCH_OPENROUTER_MONTHLY_USD"* ]]
  run jq '.engines.pi.target_usd' "$XDG_DATA_HOME/crew/engine-budget.json"
  [ "$output" = "null" ]
}

@test "a month window at 96% fires the budget lever" {
  or_key_fixture 48
  DISPATCH_OPENROUTER_MONTHLY_USD=50 OPENROUTER_API_KEY=sk-or-v1-SENTINELKEY123 run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"budget lever: pi month at 96"* ]]
}

@test "a user-layer monthly target is used when the env target is unset" {
  or_key_fixture 40
  now=$("$REAL_DATE" -u -d '2026-09-10T00:00:00Z' +%s)
  start_epoch=$("$REAL_DATE" -u -d '2026-09-01T00:00:00Z' +%s)
  reset_epoch=$("$REAL_DATE" -u -d '2026-10-01T00:00:00Z' +%s)
  mkdir -p "$XDG_CONFIG_HOME/dispatcher"
  printf '{"openrouter":{"monthlyUsd":50}}\n' >"$XDG_CONFIG_HOME/dispatcher/settings.json"
  SHIM_NOW="$now" OPENROUTER_API_KEY=sk-or-v1-SENTINELKEY123 run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *'pi: openrouter $40.00 of $50.00 monthly target'* ]]
  [[ "$output" == *'projected $133.33 at month end'* ]]
  [[ "$output" == *'budget lever: pi projected $133.33 at month end, over the $50.00 monthly target'* ]]
  [[ "$output" != *"SENTINELKEY123"* ]]
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  run jq '.engines.pi.target_usd' "$cache"
  [ "$output" = "50" ]
  run jq '.engines.pi.windows.month.starts_at' "$cache"
  [ "$output" = "$start_epoch" ]
  run jq '.engines.pi.windows.month.resets_at' "$cache"
  [ "$output" = "$reset_epoch" ]
}

@test "a user-layer keyFile is ignored" {
  keyfile="$BATS_TEST_TMPDIR/or-key"
  printf 'sk-or-v1-FILEKEY\n' >"$keyfile"
  mkdir -p "$XDG_CONFIG_HOME/dispatcher"
  printf '{"openrouter":{"keyFile":"%s"}}\n' "$keyfile" >"$XDG_CONFIG_HOME/dispatcher/settings.json"
  run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"pi spend unknown — set OPENROUTER_API_KEY"* ]]
  [[ "$output" == *"ignoring openrouter.keyFile"* ]]
  run jq '.engines.pi' "$XDG_DATA_HOME/crew/engine-budget.json"
  [ "$output" = "null" ]
  ! grep -q openrouter "$STUB_LOG"
}

# ---------------------------------------------------------------------------
# cursor (usage-summary probe, raw responses via the curl stub)
# ---------------------------------------------------------------------------

@test "cursor individual plan: month window from the plan pools, cookie on stdin only" {
  cursor_auth accessToken
  cursor_config
  cursor_individual_usage
  auth_sum=$(sha256sum "$XDG_CONFIG_HOME/cursor/auth.json")
  conf_sum=$(sha256sum "$XDG_CONFIG_HOME/cursor/cli-config.json")
  start_epoch=$(jq -n '"2026-09-14T08:12:31Z" | fromdateiso8601')
  reset_epoch=$(jq -n '"2026-10-14T08:12:31Z" | fromdateiso8601')
  run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"grok: [pro] month 63.5% used (resets "* ]]
  [[ "$output" != *"grok quota unknown"* ]]
  [[ "$output" != *"SENTINELCURSORTOKEN"* ]]
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  # max(auto 41.25, api 63.46), rounded to one decimal.
  run jq -e --argjson s "$start_epoch" --argjson r "$reset_epoch" '.engines.grok == {
    source: "usage_summary", plan_type: "pro", credits_cover: false, unlimited: false,
    windows: {month: {used_pct: 63.5, starts_at: $s, resets_at: $r}}, limit_reached: null}' "$cache"
  [ "$status" -eq 0 ]
  grep -q "cursor_cookie_on_stdin=yes" "$STUB_LOG"
  [ -f "$cache" ]
  run ! grep -q SENTINELCURSORTOKEN "$cache"
  run ! grep -q SENTINELCURSORTOKEN "$STUB_LOG"
  run ! grep -q '^security' "$STUB_LOG"
  [ "$(sha256sum "$XDG_CONFIG_HOME/cursor/auth.json")" = "$auth_sum" ]
  [ "$(sha256sum "$XDG_CONFIG_HOME/cursor/cli-config.json")" = "$conf_sum" ]
}

@test "cursor team plan: dollars on the entry and the summary line, on-demand room covers" {
  cursor_auth accessToken
  cursor_config
  cursor_usage '{
    "billingCycleStart": 1788000000123,
    "billingCycleEnd": 1790592000999,
    "membershipType": "enterprise",
    "isUnlimited": false,
    "individualUsage": {"overall": {"enabled": true, "used": 3000, "limit": 12000, "remaining": 9000}},
    "teamUsage": {"onDemand": {"enabled": true, "used": 500, "limit": 5000, "remaining": 4500}}
  }'
  run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"grok: [enterprise] month 25% used (\$30/\$120) (resets "*") [credits cover]"* ]]
  run jq -e '.engines.grok == {
    source: "usage_summary", plan_type: "enterprise", credits_cover: true, unlimited: false,
    windows: {month: {used_pct: 25, starts_at: 1788000000, resets_at: 1790592000}}, limit_reached: null,
    spend: {used_usd: 30, limit_usd: 120}}' \
    "$XDG_DATA_HOME/crew/engine-budget.json"
  [ "$status" -eq 0 ]
}

@test "cursor enterprise plan: measured dollars round to whole dollars in the summary" {
  cursor_auth accessToken
  cursor_config
  cursor_usage '{
    "billingCycleStart": 1788000000000, "billingCycleEnd": 1790592000000,
    "membershipType": "enterprise", "isUnlimited": false,
    "individualUsage": {"overall": {"used": 40603, "limit": 105000}},
    "teamUsage": {"onDemand": {"enabled": true, "used": 86155, "limit": 600000}}
  }'
  run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"grok: [enterprise] month 38.7% used (\$406/\$1050) (resets "* ]]
  run jq -e '.engines.grok.spend == {used_usd: 406.03, limit_usd: 1050}
    and .engines.grok.windows.month.used_pct == 38.7
    and .engines.grok.credits_cover == true and .engines.grok.limit_reached == null' \
    "$XDG_DATA_HOME/crew/engine-budget.json"
  [ "$status" -eq 0 ]
}

@test "cursor spend is omitted unless both plan dollar figures are numbers" {
  cursor_auth accessToken
  cursor_config
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  # No dollar figures, a used with no limit, a null limit, and a non-numeric used.
  for usage in '"individualUsage": {"plan": {"autoPercentUsed": 40}}' \
    '"individualUsage": {"overall": {"used": 3000}, "plan": {"autoPercentUsed": 40}}' \
    '"individualUsage": {"overall": {"used": 3000, "limit": null}, "plan": {"autoPercentUsed": 40}}' \
    '"individualUsage": {"overall": {"used": "3000", "limit": 12000}, "plan": {"autoPercentUsed": 40}}'; do
    cursor_usage '{
      "billingCycleStart": 1788000000000, "billingCycleEnd": 1790592000000,
      "membershipType": "enterprise", "isUnlimited": false,
      '"$usage"'
    }'
    run bash "$SCRIPT"
    [ "$status" -eq 0 ]
    [[ "$output" == *"grok: [enterprise] month 40% used (resets "* ]]
    run jq -e '.engines.grok | has("spend") | not' "$cache"
    [ "$status" -eq 0 ]
  done
}

@test "cursor plan pool at 100% sets limit_reached, compared on the raw percentages" {
  cursor_auth accessToken
  cursor_config
  reset_epoch=$(jq -n '"2026-10-14T08:12:31Z" | fromdateiso8601')
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  # Whole-second Z and +00:00 both parse.
  cursor_usage '{
    "billingCycleStart": "2026-09-14T08:12:31Z", "billingCycleEnd": "2026-10-14T08:12:31+00:00",
    "membershipType": "pro", "isUnlimited": false,
    "individualUsage": {"plan": {"enabled": true, "autoPercentUsed": 12, "apiPercentUsed": 100},
                        "onDemand": {"enabled": false}}
  }'
  run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"grok: [pro] month 100% used (resets "*") [limit reached: plan usage at 100%]"* ]]
  run jq -e --argjson r "$reset_epoch" '.engines.grok.limit_reached == {reason: "plan usage at 100%", resets_at: $r}
    and .engines.grok.windows.month.resets_at == $r' "$cache"
  [ "$status" -eq 0 ]

  # 99.96 displays as 100 but has not reached the limit.
  cursor_usage '{
    "billingCycleStart": "2026-09-14T08:12:31Z", "billingCycleEnd": "2026-10-14T08:12:31Z",
    "membershipType": "pro", "isUnlimited": false,
    "individualUsage": {"plan": {"enabled": true, "autoPercentUsed": 12, "apiPercentUsed": 99.96}}
  }'
  run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" != *"[limit reached:"* ]]
  run jq -e '.engines.grok.windows.month.used_pct == 100 and .engines.grok.limit_reached == null' "$cache"
  [ "$status" -eq 0 ]

  # Team shape: used_pct is the overall figure, yet an exhausted plan pool
  # still sets the limit.
  cursor_usage '{
    "billingCycleStart": "2026-09-14T08:12:31Z", "billingCycleEnd": "2026-10-14T08:12:31Z",
    "membershipType": "enterprise", "isUnlimited": false,
    "individualUsage": {"overall": {"used": 4800, "limit": 12000}, "plan": {"apiPercentUsed": 100}}
  }'
  run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  run jq -e '.engines.grok.windows.month.used_pct == 40
    and .engines.grok.limit_reached.reason == "plan usage at 100%"' "$cache"
  [ "$status" -eq 0 ]
}

@test "cursor billing dates are both kept or both dropped, even at a 100% plan pool" {
  cursor_auth accessToken
  cursor_config
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  # A missing start, then a +02:00 start the parser doesn't accept: the valid
  # end must not survive alone as a half-sized window or a limit reset.
  for start in '' '"billingCycleStart": "2026-09-14T08:12:31+02:00",'; do
    cursor_usage '{
      '"$start"'
      "billingCycleEnd": "2026-10-14T08:12:31Z",
      "membershipType": "pro", "isUnlimited": false,
      "individualUsage": {"plan": {"enabled": true, "autoPercentUsed": 12, "apiPercentUsed": 100},
                          "onDemand": {"enabled": false}}
    }'
    run bash "$SCRIPT"
    [ "$status" -eq 0 ]
    run jq -e '.engines.grok.windows.month.starts_at == null
      and .engines.grok.windows.month.resets_at == null
      and .engines.grok.limit_reached.resets_at == null
      and .engines.grok.limit_reached.reason == "plan usage at 100%"' "$cache"
    [ "$status" -eq 0 ]
  done
}

@test "cursor exhausted on-demand block sets limit_reached; a 0 or null limit never does" {
  cursor_auth accessToken
  cursor_config
  reset_epoch=$(jq -n '"2026-10-14T08:12:31Z" | fromdateiso8601')
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  cursor_usage '{
    "billingCycleStart": "2026-09-14T08:12:31Z", "billingCycleEnd": "2026-10-14T08:12:31Z",
    "membershipType": "enterprise", "isUnlimited": false,
    "individualUsage": {"overall": {"used": 7200, "limit": 12000},
                        "onDemand": {"enabled": true, "used": 5000, "limit": 5000}},
    "teamUsage": {"onDemand": {"enabled": false, "used": 0, "limit": null}}
  }'
  run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"[limit reached: on-demand limit reached]"* ]]
  run jq -e --argjson r "$reset_epoch" '.engines.grok.windows.month.used_pct == 60
    and .engines.grok.limit_reached == {reason: "on-demand limit reached", resets_at: $r}
    and .engines.grok.credits_cover == false' "$cache"
  [ "$status" -eq 0 ]

  # A 0 limit is "off": neither exhausted nor cover.
  cursor_usage '{
    "billingCycleStart": "2026-09-14T08:12:31Z", "billingCycleEnd": "2026-10-14T08:12:31Z",
    "membershipType": "enterprise", "isUnlimited": false,
    "individualUsage": {"overall": {"used": 7200, "limit": 12000},
                        "onDemand": {"enabled": true, "used": 5000, "limit": 0}}
  }'
  run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  run jq -e '.engines.grok.limit_reached == null and .engines.grok.credits_cover == false' "$cache"
  [ "$status" -eq 0 ]

  # A null limit is uncapped: never exhausted, and it covers.
  cursor_usage '{
    "billingCycleStart": "2026-09-14T08:12:31Z", "billingCycleEnd": "2026-10-14T08:12:31Z",
    "membershipType": "enterprise", "isUnlimited": false,
    "individualUsage": {"overall": {"used": 7200, "limit": 12000},
                        "onDemand": {"enabled": true, "used": 5000, "limit": null}}
  }'
  run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  run jq -e '.engines.grok.limit_reached == null and .engines.grok.credits_cover == true' "$cache"
  [ "$status" -eq 0 ]

  # A capped block with no numeric used amount counts as zero spent: it covers.
  cursor_usage '{
    "billingCycleStart": "2026-09-14T08:12:31Z", "billingCycleEnd": "2026-10-14T08:12:31Z",
    "membershipType": "enterprise", "isUnlimited": false,
    "individualUsage": {"overall": {"used": 7200, "limit": 12000},
                        "onDemand": {"enabled": true, "used": null, "limit": 5000}}
  }'
  run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  run jq -e '.engines.grok.limit_reached == null and .engines.grok.credits_cover == true' "$cache"
  [ "$status" -eq 0 ]

  # A disabled block neither covers nor exhausts, even when full.
  cursor_usage '{
    "billingCycleStart": "2026-09-14T08:12:31Z", "billingCycleEnd": "2026-10-14T08:12:31Z",
    "membershipType": "enterprise", "isUnlimited": false,
    "individualUsage": {"overall": {"used": 7200, "limit": 12000},
                        "onDemand": {"enabled": false, "used": 5000, "limit": 5000}}
  }'
  run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  run jq -e '.engines.grok.limit_reached == null and .engines.grok.credits_cover == false' "$cache"
  [ "$status" -eq 0 ]
}

@test "cursor unlimited plan records no window and no limit, with or without percentages" {
  cursor_auth accessToken
  cursor_config
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  cursor_usage '{
    "billingCycleStart": "2026-09-14T08:12:31Z", "billingCycleEnd": "2026-10-14T08:12:31Z",
    "membershipType": "enterprise", "isUnlimited": true,
    "individualUsage": {"plan": {"autoPercentUsed": 100, "apiPercentUsed": 100}}
  }'
  run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"grok: [enterprise] unlimited"* ]]
  [[ "$output" != *"[limit reached:"* ]]
  run jq -e '.engines.grok.unlimited == true and .engines.grok.windows == {}
    and .engines.grok.limit_reached == null' "$cache"
  [ "$status" -eq 0 ]

  cursor_usage '{"membershipType": "enterprise", "isUnlimited": true}'
  run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"grok: [enterprise] unlimited"* ]]
  run jq -e '.engines.grok.unlimited == true and .engines.grok.windows == {}
    and .engines.grok.limit_reached == null' "$cache"
  [ "$status" -eq 0 ]
}

@test "a null plan_type is carried as null and left out of the summary prefix" {
  cursor_auth accessToken
  cursor_config
  cursor_usage '{
    "billingCycleStart": 1788000000000, "billingCycleEnd": 1790592000000,
    "membershipType": null, "isUnlimited": false,
    "individualUsage": {"plan": {"autoPercentUsed": 10}}
  }'
  run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"grok: month 10% used (resets "* ]]
  run jq -e '.engines.grok.plan_type == null' "$XDG_DATA_HOME/crew/engine-budget.json"
  [ "$status" -eq 0 ]
}

@test "a non-string membershipType never leaks into the cache or output" {
  cursor_auth accessToken
  cursor_config
  cursor_usage '{"membershipType": {"x": "SENTINELCURSORTOKEN"}, "isUnlimited": false,
    "individualUsage": {"plan": {"autoPercentUsed": 10}},
    "billingCycleStart": 1788000000000, "billingCycleEnd": 1790592000000}'
  run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  # A non-string plan_type degrades to null; the object is never spliced in.
  run jq -e '.engines.grok.plan_type == null' "$cache"
  [ "$status" -eq 0 ]
  run ! grep -q SENTINELCURSORTOKEN "$cache"
  [[ "$output" != *"SENTINELCURSORTOKEN"* ]]
}

@test "an unrecognised usage-summary response leaves cursor unknown" {
  cursor_auth accessToken
  cursor_config
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  # Not JSON, an array, a scalar, two documents, then objects with the wrong
  # types or no usable percentage on a limited plan (even with an
  # exhausted-looking on-demand block).
  for body in '<html>sign in</html>' '[]' '"x"' '{}' \
    '{"isUnlimited": true} {"isUnlimited": true}' \
    '{"isUnlimited": false, "individualUsage": {"plan": {"autoPercentUsed": "50"}}}' \
    '{"isUnlimited": false, "individualUsage": {"plan": {"autoPercentUsed": null, "apiPercentUsed": "3"}}}' \
    '{"isUnlimited": false, "individualUsage": {"plan": {"totalPercentUsed": 50}}, "teamUsage": {"onDemand": {"enabled": true, "used": 5000, "limit": 5000}}}'; do
    cursor_usage "$body"
    run bash "$SCRIPT"
    [ "$status" -eq 0 ]
    [[ "$output" == *"grok quota unknown — usage-summary response not recognised"* ]]
    [[ "$output" == *"grok: unknown"* ]]
    run jq '.engines.grok' "$cache"
    [ "$output" = "null" ]
  done
}

@test "a failed usage-summary call leaves cursor unknown" {
  cursor_auth accessToken
  cursor_config
  cursor_individual_usage
  SHIM_CURSOR_FAIL=1 run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"grok quota unknown — usage-summary call failed"* ]]
  [[ "$output" == *"grok: unknown"* ]]
  [[ "$output" != *"SENTINELCURSORTOKEN"* ]]
  run jq '.engines.grok' "$XDG_DATA_HOME/crew/engine-budget.json"
  [ "$output" = "null" ]
}

@test "no cursor auth.json leaves cursor unknown without calling usage-summary" {
  cursor_config
  cursor_individual_usage
  run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"grok quota unknown — no Cursor access token (no Cursor CLI login on this host)"* ]]
  [[ "$output" == *"grok: unknown"* ]]
  run jq '.engines.grok' "$XDG_DATA_HOME/crew/engine-budget.json"
  [ "$output" = "null" ]
  run ! grep -q usage-summary "$STUB_LOG"
}

@test "an auth.json with no candidate token field leaves cursor unknown" {
  cursor_auth refreshToken
  cursor_config
  cursor_individual_usage
  run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"grok quota unknown — no Cursor access token"* ]]
  [[ "$output" != *"SENTINELCURSORTOKEN"* ]]
  run jq '.engines.grok' "$XDG_DATA_HOME/crew/engine-budget.json"
  [ "$output" = "null" ]
  run ! grep -q usage-summary "$STUB_LOG"
}

@test "the access_token field is a token candidate too" {
  cursor_auth access_token
  cursor_config
  cursor_individual_usage
  run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"grok: [pro] month 63.5% used"* ]]
  grep -q "cursor_cookie_on_stdin=yes" "$STUB_LOG"
}

@test "a token outside the JWT charset never reaches the curl config" {
  cursor_config
  cursor_individual_usage
  for bad in 'SENTINEL"CURSORTOKEN' 'SENTINEL CURSORTOKEN'; do
    : >"$STUB_LOG"
    cursor_auth accessToken "$bad"
    run bash "$SCRIPT"
    [ "$status" -eq 0 ]
    [[ "$output" == *"grok quota unknown — no Cursor access token"* ]]
    [[ "$output" != *"CURSORTOKEN"* ]]
    run jq '.engines.grok' "$XDG_DATA_HOME/crew/engine-budget.json"
    [ "$output" = "null" ]
    run ! grep -q usage-summary "$STUB_LOG"
  done
}

@test "with no cli-config.json the account id comes from the JWT sub" {
  jwt=$(cursor_jwt 'auth0|user_TESTACCOUNT')
  cursor_auth accessToken "$jwt"
  cursor_individual_usage
  SHIM_CURSOR_EXPECT="user_TESTACCOUNT::$jwt" run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"grok: [pro] month 63.5% used"* ]]
  [[ "$output" != *"SENTINELSIG"* ]]
  grep -q "cursor_cookie_on_stdin=yes" "$STUB_LOG"
  run ! grep -q SENTINELSIG "$STUB_LOG"
  run ! grep -q SENTINELSIG "$XDG_DATA_HOME/crew/engine-budget.json"
}

@test "no usable cursor account id leaves cursor unknown without calling usage-summary" {
  cursor_individual_usage
  # No cli-config and a token with no JWT payload to decode.
  cursor_auth accessToken
  run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"grok quota unknown — no Cursor account id"* ]]
  run jq '.engines.grok' "$XDG_DATA_HOME/crew/engine-budget.json"
  [ "$output" = "null" ]
  run ! grep -q usage-summary "$STUB_LOG"

  # A JWT payload with no sub claim.
  header=$(printf '%s' '{"alg":"none"}' | base64 | tr -d '\n=' | tr '+/' '-_')
  payload=$(printf '%s' '{"x":1}' | base64 | tr -d '\n=' | tr '+/' '-_')
  cursor_auth accessToken "$header.$payload.SENTINELSIG"
  run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"grok quota unknown — no Cursor account id"* ]]
  run ! grep -q usage-summary "$STUB_LOG"

  # An account id outside the charset after the prefix strip.
  cursor_auth accessToken
  mkdir -p "$XDG_CONFIG_HOME/cursor"
  printf '%s\n' '{"authInfo":{"authId":"auth0|user TESTACCOUNT"}}' >"$XDG_CONFIG_HOME/cursor/cli-config.json"
  run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"grok quota unknown — no Cursor account id"* ]]
  run ! grep -q usage-summary "$STUB_LOG"
}

@test "macOS reads the token from the keychain item and cli-config from ~/.cursor" {
  cursor_config "$HOME/.cursor"
  # A Linux auth.json carrying a different token must not be read.
  cursor_auth accessToken NOTTHEMACTOKEN
  auth_sum=$(sha256sum "$XDG_CONFIG_HOME/cursor/auth.json")
  cursor_individual_usage
  SHIM_UNAME_DARWIN=1 SHIM_SECURITY_TOKEN=SENTINELCURSORTOKEN run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"grok: [pro] month 63.5% used"* ]]
  [[ "$output" != *"SENTINELCURSORTOKEN"* ]]
  grep -q "cursor_cookie_on_stdin=yes" "$STUB_LOG"
  grep -q "^security find-generic-password " "$STUB_LOG"
  run ! grep -q SENTINELCURSORTOKEN "$STUB_LOG"
  run ! grep -q NOTTHEMACTOKEN "$STUB_LOG"
  [ "$(sha256sum "$XDG_CONFIG_HOME/cursor/auth.json")" = "$auth_sum" ]
}

@test "macOS with no keychain item leaves cursor unknown" {
  cursor_config "$HOME/.cursor"
  cursor_auth accessToken
  cursor_individual_usage
  SHIM_UNAME_DARWIN=1 run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"grok quota unknown — no Cursor access token"* ]]
  grep -q "^security " "$STUB_LOG"
  run ! grep -q usage-summary "$STUB_LOG"
}

@test "the cursor token never reaches the cache, output or curl argv, and no config is rewritten" {
  cursor_auth accessToken
  cursor_config
  auth_sum=$(sha256sum "$XDG_CONFIG_HOME/cursor/auth.json")
  conf_sum=$(sha256sum "$XDG_CONFIG_HOME/cursor/cli-config.json")
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  for mode in success fail unrecognised; do
    : >"$STUB_LOG"
    rm -f "$cache"
    cursor_individual_usage
    [ "$mode" != unrecognised ] || cursor_usage '<html>sign in</html>'
    if [ "$mode" = fail ]; then
      SHIM_CURSOR_FAIL=1 run --separate-stderr bash "$SCRIPT"
    else
      run --separate-stderr bash "$SCRIPT"
    fi
    [ "$status" -eq 0 ]
    [[ "$output" != *"SENTINELCURSORTOKEN"* ]]
    [[ "$stderr" != *"SENTINELCURSORTOKEN"* ]]
    run ! grep -q SENTINELCURSORTOKEN "$cache"
    run ! grep -q SENTINELCURSORTOKEN "$STUB_LOG"
    # The cookie still reached curl, on stdin (the stub logs only that fact).
    grep -q "cursor_cookie_on_stdin=yes" "$STUB_LOG"
    grep -q "usage-summary" "$STUB_LOG"
    [ "$(sha256sum "$XDG_CONFIG_HOME/cursor/auth.json")" = "$auth_sum" ]
    [ "$(sha256sum "$XDG_CONFIG_HOME/cursor/cli-config.json")" = "$conf_sum" ]
  done
}


# ---------------------------------------------------------------------------
# --report / --report --json (render-only, no probing)
# ---------------------------------------------------------------------------

@test "--report renders the cached lever with no probing" {
  mkdir -p "$XDG_DATA_HOME/crew"
  SHIM_NOW=1700000000
  export SHIM_NOW
  cat >"$XDG_DATA_HOME/crew/engine-budget.json" <<EOF
{
  "fetched_at": "2026-01-01T00:00:00Z",
  "fetched_epoch": $SHIM_NOW,
  "engines": {
    "claude": {
      "source": "oauth_usage",
      "plan_type": null,
      "credits_cover": true,
      "windows": {
        "7d": {"used_pct": 90, "resets_at": $((SHIM_NOW + 302400))},
        "5h": {"used_pct": 10, "resets_at": $((SHIM_NOW + 5000))}
      }
    },
    "codex": null,
    "cursor": null,
    "pi": null
  }
}
EOF
  run --separate-stderr bash "$SCRIPT" --report
  [ "$status" -eq 0 ]
  [[ "$output" == *"claude: "* ]]
  [ "$stderr" = "refresh-budget: budget lever: claude 7d at 90% (resets in 3d 12h, 40 points ahead of pace) — real budget: prefer a cheaper burn class or rotate engines" ]
  [ ! -s "$STUB_LOG" ]
  [[ "$output" != *"engine-budget.json"* ]]
}

@test "--report tags an engine's summary line with the owner's dispatch cap" {
  mkdir -p "$XDG_DATA_HOME/crew"
  SHIM_NOW=1700000000
  export SHIM_NOW
  cat >"$XDG_DATA_HOME/crew/engine-budget.json" <<EOF
{
  "fetched_epoch": $SHIM_NOW,
  "engines": {
    "claude": {"source": "oauth_usage", "windows": {"7d": {"used_pct": 10, "resets_at": $((SHIM_NOW + 302400))}}},
    "cursor": {"source": "grok_usage", "windows": {"7d": {"used_pct": 10, "resets_at": $((SHIM_NOW + 302400))}}},
    "agy": {"source": "agy_usage", "pools": {"gemini": {"windows": {"7d": {"used_pct": 10, "resets_at": $((SHIM_NOW + 302400))}}}}}
  }
}
EOF
  echo '{"caps": {"cursor": {"pct": 40, "pace": 10}, "agy:gemini": {"pct": 50}, "claude": {"pct": null}}}' >"$XDG_DATA_HOME/crew/budget-caps.json"
  run --separate-stderr bash "$SCRIPT" --report
  [ "$status" -eq 0 ]
  [[ "$output" == *"grok: 7d 10% used"*" [dispatch cap 40%, pace 10 pts]"* ]]
  [[ "$output" == *"[dispatch cap gemini 50%]"* ]]
  run ! grep -E '^claude: .*dispatch cap' <<<"$output"
}

@test "--report --json carries ahead_pts, resets_in_s, and verdict per window" {
  mkdir -p "$XDG_DATA_HOME/crew"
  SHIM_NOW=1700000000
  export SHIM_NOW
  cat >"$XDG_DATA_HOME/crew/engine-budget.json" <<EOF
{
  "fetched_at": "2026-01-01T00:00:00Z",
  "fetched_epoch": $SHIM_NOW,
  "engines": {
    "claude": {
      "source": "oauth_usage",
      "plan_type": null,
      "credits_cover": true,
      "windows": {
        "7d": {"used_pct": 90, "resets_at": $((SHIM_NOW + 302400))},
        "5h": {"used_pct": 10, "resets_at": $((SHIM_NOW + 5000))}
      }
    },
    "codex": null,
    "cursor": null,
    "pi": null
  }
}
EOF
  run bash "$SCRIPT" --report --json
  [ "$status" -eq 0 ]
  json_out="$output"
  run jq -e '.engines.claude.windows[] | select(.key=="7d") | .ahead_pts == 40 and .resets_in_s == 302400 and (.verdict | startswith("real budget"))' <<<"$json_out"
  [ "$status" -eq 0 ]
  run jq -e '.engines.claude.windows[] | select(.key=="5h") | .verdict == null and .ahead_pts == null' <<<"$json_out"
  [ "$status" -eq 0 ]
  run jq -e '.engines.grok == null' <<<"$json_out"
  [ "$status" -eq 0 ]
  run jq -e --argjson fe "$SHIM_NOW" '.fetched_epoch == $fe' <<<"$json_out"
  [ "$status" -eq 0 ]
}

@test "--report --json carries state, elapsed_pct and plain advice per window" {
  mkdir -p "$XDG_DATA_HOME/crew"
  SHIM_NOW=1700000000
  export SHIM_NOW
  start_epoch=$((SHIM_NOW - 1296000))
  reset_epoch=$((SHIM_NOW + 1296000))
  cat >"$XDG_DATA_HOME/crew/engine-budget.json" <<EOF
{
  "fetched_at": "2026-01-01T00:00:00Z",
  "fetched_epoch": $SHIM_NOW,
  "engines": {
    "claude": {
      "source": "oauth_usage",
      "plan_type": null,
      "credits_cover": true,
      "windows": {
        "7d": {"used_pct": 60, "resets_at": $((SHIM_NOW + 302400))},
        "5h": {"used_pct": 10, "resets_at": $((SHIM_NOW + 5000))}
      }
    },
    "codex": {
      "source": "app-server",
      "credits_cover": false,
      "plan_type": "pro",
      "windows": {"5h": {"used_pct": 100, "resets_at": $reset_epoch}}
    },
    "cursor": {
      "source": "usage_summary",
      "plan_type": "pro",
      "credits_cover": false,
      "unlimited": false,
      "windows": {"month": {"used_pct": 60, "starts_at": $start_epoch, "resets_at": $reset_epoch}},
      "limit_reached": {"reason": "plan usage at 100%", "resets_at": $reset_epoch}
    },
    "pi": null
  }
}
EOF
  run bash "$SCRIPT" --report --json
  [ "$status" -eq 0 ]
  json_out="$output"
  # Under 85% used, so only the ahead-of-pace branch can make it "ahead".
  run jq -e '.engines.claude.windows[] | select(.key=="7d") |
    .state == "ahead" and .ahead_pts > 0 and .advice == null and
    .elapsed_pct == (.used_pct - .ahead_pts)' <<<"$json_out"
  [ "$status" -eq 0 ]
  run jq -e '.engines.claude.windows[] | select(.key=="5h") |
    .state == "ok" and .elapsed_pct == null and .advice == null' <<<"$json_out"
  [ "$status" -eq 0 ]
  run jq -e '.engines.codex.windows[] | select(.key=="5h") |
    .state == "danger" and .elapsed_pct == null and
    (.advice | startswith("not holdable: "))' <<<"$json_out"
  [ "$status" -eq 0 ]
  # Under 95% used, so only the limit_reached branch can make it "danger".
  run jq -e '.engines.grok.windows[] | select(.key=="month") |
    .state == "danger" and .used_pct == 60' <<<"$json_out"
  [ "$status" -eq 0 ]
}

@test "--report --json carries over_target for pi: true over the config target, false under, null off it" {
  mkdir -p "$XDG_DATA_HOME/crew"
  SHIM_NOW=1700000000
  export SHIM_NOW
  start_epoch=$((SHIM_NOW - 900000))
  reset_epoch=$((SHIM_NOW + 1800000))
  pi_budget() {
    cat >"$XDG_DATA_HOME/crew/engine-budget.json" <<EOF
{
  "fetched_at": "2026-01-01T00:00:00Z",
  "fetched_epoch": $SHIM_NOW,
  "engines": {
    "claude": null,
    "codex": null,
    "cursor": null,
    "pi": {
      "source": "openrouter_key",
      "plan_type": null,
      "credits_cover": null,
      "spend_usd": 10,
      "target_usd": 50,
      "target_source": "$1",
      "elapsed_pct": 5,
      "projected_month_end_usd": $2,
      "starts_at": $start_epoch,
      "resets_at": $reset_epoch,
      "windows": {
        "month": {"used_pct": 20, "starts_at": $start_epoch, "resets_at": $reset_epoch}
      }
    }
  }
}
EOF
  }
  pi_budget config 200
  run bash "$SCRIPT" --report --json
  [ "$status" -eq 0 ]
  run jq -e '.engines.pi.over_target == true' <<<"$output"
  [ "$status" -eq 0 ]

  pi_budget config 40
  run bash "$SCRIPT" --report --json
  [ "$status" -eq 0 ]
  run jq -e '.engines.pi.over_target == false' <<<"$output"
  [ "$status" -eq 0 ]

  pi_budget key_limit 200
  run bash "$SCRIPT" --report --json
  [ "$status" -eq 0 ]
  run jq -e '.engines.pi.over_target == null' <<<"$output"
  [ "$status" -eq 0 ]
}

@test "--report --json carries pi key_limit_usd and key_limit_remaining_usd, null when absent" {
  mkdir -p "$XDG_DATA_HOME/crew"
  SHIM_NOW=1700000000
  export SHIM_NOW
  start_epoch=$((SHIM_NOW - 900000))
  reset_epoch=$((SHIM_NOW + 1800000))
  for variant in "100 37.5" "null null"; do
    read -r lim rem <<<"$variant"
    cat >"$XDG_DATA_HOME/crew/engine-budget.json" <<EOF
{
  "fetched_at": "2026-01-01T00:00:00Z",
  "fetched_epoch": $SHIM_NOW,
  "engines": {
    "claude": null,
    "codex": null,
    "cursor": null,
    "pi": {
      "source": "openrouter_key",
      "plan_type": null,
      "credits_cover": null,
      "spend_usd": 10,
      "target_usd": 50,
      "elapsed_pct": 5,
      "projected_month_end_usd": 20,
      "key_limit_usd": $lim,
      "key_limit_remaining_usd": $rem,
      "starts_at": $start_epoch,
      "resets_at": $reset_epoch,
      "windows": {
        "month": {"used_pct": 20, "starts_at": $start_epoch, "resets_at": $reset_epoch}
      }
    }
  }
}
EOF
    run bash "$SCRIPT" --report --json
    [ "$status" -eq 0 ]
    if [ "$lim" = null ]; then
      run jq -e '.engines.pi | has("key_limit_usd") and .key_limit_usd == null and has("key_limit_remaining_usd") and .key_limit_remaining_usd == null' <<<"$output"
    else
      run jq -e '.engines.pi.key_limit_usd == 100 and .engines.pi.key_limit_remaining_usd == 37.5' <<<"$output"
    fi
    [ "$status" -eq 0 ]
  done
}

@test "--report --json matches the text lever's pi projection line, and is null under target" {
  mkdir -p "$XDG_DATA_HOME/crew"
  SHIM_NOW=1700000000
  export SHIM_NOW
  start_epoch=$((SHIM_NOW - 900000))
  reset_epoch=$((SHIM_NOW + 1800000))
  cat >"$XDG_DATA_HOME/crew/engine-budget.json" <<EOF
{
  "fetched_at": "2026-01-01T00:00:00Z",
  "fetched_epoch": $SHIM_NOW,
  "engines": {
    "claude": null,
    "codex": null,
    "cursor": null,
    "pi": {
      "source": "openrouter_key",
      "plan_type": null,
      "credits_cover": null,
      "spend_usd": 10,
      "target_usd": 50,
      "elapsed_pct": 5,
      "projected_month_end_usd": 200,
      "key_limit_usd": null,
      "key_limit_remaining_usd": null,
      "starts_at": $start_epoch,
      "resets_at": $reset_epoch,
      "windows": {
        "month": {"used_pct": 20, "starts_at": $start_epoch, "resets_at": $reset_epoch}
      }
    }
  }
}
EOF
  run --separate-stderr bash "$SCRIPT" --report
  [ "$status" -eq 0 ]
  [ "$stderr" = "refresh-budget: budget lever: pi projected \$200.00 at month end, over the \$50.00 monthly target — size pi fan-out down" ]
  lever_line="${stderr#refresh-budget: budget lever: }"

  run bash "$SCRIPT" --report --json
  [ "$status" -eq 0 ]
  run jq -e --arg p "$lever_line" '
    .engines.pi.spend_usd == 10 and .engines.pi.target_usd == 50 and
    .engines.pi.elapsed_pct == 5 and .engines.pi.projected_month_end_usd == 200 and
    .engines.pi.projection == $p
  ' <<<"$output"
  [ "$status" -eq 0 ]

  # Under target: no projection line, and the json field is null.
  cat >"$XDG_DATA_HOME/crew/engine-budget.json" <<EOF
{
  "fetched_at": "2026-01-01T00:00:00Z",
  "fetched_epoch": $SHIM_NOW,
  "engines": {
    "claude": null,
    "codex": null,
    "cursor": null,
    "pi": {
      "source": "openrouter_key",
      "plan_type": null,
      "credits_cover": null,
      "spend_usd": 10,
      "target_usd": 50,
      "elapsed_pct": 30,
      "projected_month_end_usd": 30,
      "key_limit_usd": null,
      "key_limit_remaining_usd": null,
      "starts_at": $start_epoch,
      "resets_at": $reset_epoch,
      "windows": {
        "month": {"used_pct": 20, "starts_at": $start_epoch, "resets_at": $reset_epoch}
      }
    }
  }
}
EOF
  run --separate-stderr bash "$SCRIPT" --report
  [ "$status" -eq 0 ]
  ! grep -q 'cost report' <<<"$stderr"
  run bash "$SCRIPT" --report --json
  [ "$status" -eq 0 ]
  run jq -e '.engines.pi.projection == null' <<<"$output"
  [ "$status" -eq 0 ]
}

@test "--report gives a cursor month at 85-95% the plan-quota advice, and pi keeps its own" {
  mkdir -p "$XDG_DATA_HOME/crew"
  SHIM_NOW=1700000000
  export SHIM_NOW
  # A 30-day billing cycle, half elapsed: 90% used is 40 points ahead.
  start_epoch=$((SHIM_NOW - 1296000))
  reset_epoch=$((SHIM_NOW + 1296000))
  cat >"$XDG_DATA_HOME/crew/engine-budget.json" <<EOF
{
  "fetched_at": "2026-01-01T00:00:00Z",
  "fetched_epoch": $SHIM_NOW,
  "engines": {
    "claude": null,
    "codex": null,
    "cursor": {
      "source": "usage_summary",
      "plan_type": "pro",
      "credits_cover": false,
      "unlimited": false,
      "windows": {
        "month": {"used_pct": 90, "starts_at": $start_epoch, "resets_at": $reset_epoch}
      },
      "limit_reached": null
    },
    "pi": {
      "source": "openrouter_key",
      "plan_type": null,
      "credits_cover": null,
      "spend_usd": 45,
      "target_usd": 50,
      "elapsed_pct": 50,
      "projected_month_end_usd": null,
      "key_limit_usd": null,
      "key_limit_remaining_usd": null,
      "starts_at": $start_epoch,
      "resets_at": $reset_epoch,
      "windows": {
        "month": {"used_pct": 90, "starts_at": $start_epoch, "resets_at": $reset_epoch}
      }
    }
  }
}
EOF
  run --separate-stderr bash "$SCRIPT" --report
  [ "$status" -eq 0 ]
  [[ "$stderr" == *"budget lever: grok month at 90% (resets in 15d 0h, 40 points ahead of pace) — monthly plan quota: prefer a cheaper burn class or rotate engines"* ]]
  [[ "$stderr" == *"budget lever: pi month at 90% (resets in 15d 0h, 40 points ahead of pace) — monthly spend target: keep standard/trivial work off pi and shed pi fan-out"* ]]
  [[ "$output" == *"grok: [pro] month 90% used (resets "* ]]

  run --separate-stderr bash "$SCRIPT" --report --json
  [ "$status" -eq 0 ]
  ! grep -q 'cost report' <<<"$stderr"
  json_out="$output"
  run jq -e '.engines.grok.windows[] | select(.key == "month")
    | .ahead_pts == 40 and .resets_in_s == 1296000
      and .verdict == "monthly plan quota: prefer a cheaper burn class or rotate engines"' <<<"$json_out"
  [ "$status" -eq 0 ]
  run jq -e '.engines.pi.windows[] | select(.key == "month") | .verdict | startswith("monthly spend target")' <<<"$json_out"
  [ "$status" -eq 0 ]
}

@test "--report --json carries limit_reached for codex/cursor and unlimited for an unlimited plan" {
  mkdir -p "$XDG_DATA_HOME/crew"
  SHIM_NOW=1700000000
  export SHIM_NOW
  start_epoch=$((SHIM_NOW - 1296000))
  reset_epoch=$((SHIM_NOW + 1296000))
  cat >"$XDG_DATA_HOME/crew/engine-budget.json" <<EOF
{
  "fetched_at": "2026-01-01T00:00:00Z",
  "fetched_epoch": $SHIM_NOW,
  "engines": {
    "claude": null,
    "codex": {
      "source": "app-server",
      "credits_cover": true,
      "plan_type": "team",
      "windows": {"5h": {"used_pct": 100, "resets_at": $reset_epoch}},
      "limit_reached": {
        "ordinary_usage_allowed": false,
        "rate_limit_reached_type": "primary",
        "spend_control_reached": null,
        "credits_unlimited": false,
        "credits_balance": "0",
        "individual_remaining_percent": null,
        "individual_resets_at": null
      }
    },
    "cursor": {
      "source": "usage_summary",
      "plan_type": "pro",
      "credits_cover": false,
      "unlimited": false,
      "windows": {"month": {"used_pct": 100, "starts_at": $start_epoch, "resets_at": $reset_epoch}},
      "limit_reached": {"reason": "plan usage at 100%", "resets_at": $reset_epoch}
    },
    "pi": null
  }
}
EOF
  run bash "$SCRIPT" --report --json
  [ "$status" -eq 0 ]
  run jq -e --argjson r "$reset_epoch" '
    .engines.codex.limit_reached.ordinary_usage_allowed == false and
    .engines.codex.limit_reached.rate_limit_reached_type == "primary" and
    .engines.codex.limit_reached.credits_balance == "0" and
    .engines.codex.unlimited == false and
    .engines.grok.limit_reached == {reason: "plan usage at 100%", resets_at: $r} and
    .engines.grok.unlimited == false
  ' <<<"$output"
  [ "$status" -eq 0 ]

  # An engine with no unlimited field reads as false; a null limit_reached
  # stays null; an unlimited plan flips unlimited true and drops its window.
  cat >"$XDG_DATA_HOME/crew/engine-budget.json" <<EOF
{
  "fetched_at": "2026-01-01T00:00:00Z",
  "fetched_epoch": $SHIM_NOW,
  "engines": {
    "claude": null,
    "codex": {
      "source": "app-server",
      "credits_cover": false,
      "plan_type": null,
      "windows": {},
      "limit_reached": null
    },
    "cursor": {
      "source": "usage_summary",
      "plan_type": "enterprise",
      "credits_cover": true,
      "unlimited": true,
      "windows": {},
      "limit_reached": null
    },
    "pi": null
  }
}
EOF
  run bash "$SCRIPT" --report --json
  [ "$status" -eq 0 ]
  run jq -e '.engines.codex.unlimited == false and .engines.codex.limit_reached == null
    and .engines.grok.unlimited == true and .engines.grok.windows == []
    and .engines.grok.limit_reached == null' <<<"$output"
  [ "$status" -eq 0 ]
}

@test "--report with no cached budget exits 1" {
  run --separate-stderr bash "$SCRIPT" --report
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"no cached budget at"* ]]
}

@test "--report skips the settings call, even when dispatch-config is broken" {
  mkdir -p "$XDG_DATA_HOME/crew"
  cat >"$XDG_DATA_HOME/crew/engine-budget.json" <<'EOF'
{"fetched_at":"2026-01-01T00:00:00Z","fetched_epoch":1700000000,"engines":{"claude":null,"codex":null,"cursor":null,"pi":null}}
EOF
  DISPATCH_CONFIG_BIN=false run bash "$SCRIPT" --report
  [ "$status" -eq 0 ]
}

write_local_models_settings() {
  mkdir -p "$XDG_CONFIG_HOME/dispatcher"
  cat >"$XDG_CONFIG_HOME/dispatcher/settings.json" <<'EOF'
{"localModels":{
  "lemonade/Qwen3.8-Flash-Next-MTP":{"baseUrl":"http://halo.test:13305/v1","contextWindow":131072,"maxConcurrent":2},
  "lemonade/Idle":{"baseUrl":"http://halo.test:13305/v1","contextWindow":4096}
}}
EOF
}

@test "local slots: the probing run prints each localModels entry's slot use" {
  write_local_models_settings
  SHIM_TMUX_PANES=$'lemonade/Qwen3.8-Flash-Next-MTP\x1fpi\x1fslate\x1ffeat/1-x\x1f' run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"local: lemonade/Qwen3.8-Flash-Next-MTP 1/2 in use (slate (feat/1-x lead))"* ]]
  [[ "$output" == *"local: lemonade/Idle 0/1 in use"* ]]
  [[ "$output" != *"local: lemonade/Idle 0/1 in use ("* ]]
}

@test "local slots: a pane whose worker posted done is not counted" {
  write_local_models_settings
  local dir="$BATS_TEST_TMPDIR/crew"
  mkdir -p "$dir"
  printf '{"kind":"status","from":"worker:feat/1-x#s1-1","ts":1,"body":{"state":"done"}}\n' >"$dir/events.jsonl"
  SHIM_TMUX_PANES=$'lemonade/Qwen3.8-Flash-Next-MTP\x1fpi\x1fslate\x1ffeat/1-x\x1f\x1f4242\x1f\x1f'"$dir" run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"local: lemonade/Qwen3.8-Flash-Next-MTP 0/2 in use"* ]]
}

@test "local slots: one line per slotGroup, holders on either id counted" {
  mkdir -p "$XDG_CONFIG_HOME/dispatcher"
  cat >"$XDG_CONFIG_HOME/dispatcher/settings.json" <<'EOF2'
{"localModels":{
  "lemonade/A":{"baseUrl":"http://halo.test:13305/v1","contextWindow":4096,"slotGroup":"halo"},
  "lemonade/B":{"baseUrl":"http://halo.test:13305/v1","contextWindow":4096,"slotGroup":"halo"},
  "lemonade/Solo":{"baseUrl":"http://halo.test:13305/v1","contextWindow":4096}
}}
EOF2
  SHIM_TMUX_PANES=$'lemonade/B\x1fpi\x1fslate\x1ffeat/1-x\x1f\n\x1ffish\x1f\x1f\x1f' run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" != *"bad array subscript"* ]]
  [[ "$output" == *"local: group halo: lemonade/A, lemonade/B 1/1 in use (slate (feat/1-x lead) on lemonade/B)"* ]]
  [[ "$output" == *"local: lemonade/Solo 0/1 in use"* ]]
  [[ "$output" != *"local: lemonade/A "* && "$output" != *"local: lemonade/B "* ]]
}

@test "local slots: no localModels prints no local line" {
  run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" != *"local:"* ]]
}

@test "local slots: --report never prints a local line" {
  write_local_models_settings
  mkdir -p "$XDG_DATA_HOME/crew"
  cat >"$XDG_DATA_HOME/crew/engine-budget.json" <<'EOF'
{"fetched_at":"2026-01-01T00:00:00Z","fetched_epoch":1700000000,"engines":{"claude":null,"codex":null,"cursor":null,"pi":null}}
EOF
  run bash "$SCRIPT" --report
  [ "$status" -eq 0 ]
  [[ "$output" != *"local:"* ]]
}

@test "--report usage: --json alone or an unknown flag exits 2" {
  run --separate-stderr bash "$SCRIPT" --json
  [ "$status" -eq 2 ]
  [[ "$stderr" == usage:* ]]

  run --separate-stderr bash "$SCRIPT" --bogus
  [ "$status" -eq 2 ]
  [[ "$stderr" == usage:* ]]
}

# write_pi_auth <json> — a synthetic pi auth store under the throwaway HOME.
write_pi_auth() {
  mkdir -p "$HOME/.pi/agent"
  printf '%s\n' "$1" >"$HOME/.pi/agent/auth.json"
}

@test "pi's auth store supplies the OpenRouter key, reaching curl only on stdin" {
  or_key_fixture 10
  write_pi_auth '{"openrouter":{"type":"oauth","access":"sk-or-v1-TESTSENTINELPI"}}'
  SHIM_OR_EXPECT_KEY=sk-or-v1-TESTSENTINELPI run --separate-stderr bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output$stderr" != *"TESTSENTINELPI"* ]]
  grep -q "openrouter_key_on_stdin=yes" "$STUB_LOG"
  run jq -r '.engines.pi.source' "$XDG_DATA_HOME/crew/engine-budget.json"
  [ "$output" = "openrouter_key" ]
  run ! grep -q "TESTSENTINELPI" "$STUB_LOG"
  run ! grep -rq "TESTSENTINELPI" "$XDG_DATA_HOME/crew"
}

@test "pi's auth CLI supplies the OpenRouter key, reaching curl only on stdin" {
  or_key_fixture 10
  SHIM_PI_KEY=sk-or-v1-TESTSENTINELCLI SHIM_OR_EXPECT_KEY=sk-or-v1-TESTSENTINELCLI \
    run --separate-stderr bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output$stderr" != *"TESTSENTINELCLI"* ]]
  grep -q "openrouter_key_on_stdin=yes" "$STUB_LOG"
  run jq -r '.engines.pi.source' "$XDG_DATA_HOME/crew/engine-budget.json"
  [ "$output" = "openrouter_key" ]
  run ! grep -q "TESTSENTINELCLI" "$STUB_LOG"
  run ! grep -rq "TESTSENTINELCLI" "$XDG_DATA_HOME/crew"
  grep -q "pi auth print-api-key --provider openrouter" "$PI_LOG"
  grep -qx "pi-cwd /" "$PI_LOG"
}

@test "a failing pi auth CLI leaves pi unknown" {
  or_key_fixture 10
  SHIM_PI_RC=1 run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"log pi in to OpenRouter"* ]]
  run jq '.engines.pi' "$XDG_DATA_HOME/crew/engine-budget.json"
  [ "$output" = "null" ]
  run ! grep -q openrouter "$STUB_LOG"
  grep -q "pi auth print-api-key --provider openrouter" "$PI_LOG"
}

@test "no pi on PATH leaves pi unknown" {
  or_key_fixture 10
  rm "$STUB_DIR/pi"
  PATH="$(path_without_real pi)" run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"log pi in to OpenRouter"* ]]
  run jq '.engines.pi' "$XDG_DATA_HOME/crew/engine-budget.json"
  [ "$output" = "null" ]
  ! grep -q openrouter "$STUB_LOG"
}

@test "an auth store without a usable key falls back to pi's CLI" {
  or_key_fixture 10
  write_pi_auth '{"openrouter":{"type":"oauth","access":"not-a-key"}}'
  SHIM_PI_KEY=sk-or-v1-TESTSENTINELCLI SHIM_OR_EXPECT_KEY=sk-or-v1-TESTSENTINELCLI run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  grep -q "openrouter_key_on_stdin=yes" "$STUB_LOG"
}

@test "pi CLI output that isn't an OpenRouter key leaves pi unknown" {
  or_key_fixture 10
  SHIM_PI_KEY=not-a-key run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"log pi in to OpenRouter"* ]]
  run jq '.engines.pi' "$XDG_DATA_HOME/crew/engine-budget.json"
  [ "$output" = "null" ]
}

@test "a pi older than 0.83 is never asked for the key" {
  or_key_fixture 10
  SHIM_PI_VERSION=0.82.9 SHIM_PI_KEY=sk-or-v1-TESTSENTINELCLI run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"log pi in to OpenRouter"* ]]
  run jq '.engines.pi' "$XDG_DATA_HOME/crew/engine-budget.json"
  [ "$output" = "null" ]
  grep -q -- '--version' "$PI_LOG"
  ! grep -q 'auth' "$PI_LOG"
}

@test "a hanging pi auth call is bounded and leaves pi unknown" {
  or_key_fixture 10
  SECONDS=0
  SHIM_PI_SLEEP=60 SHIM_PI_KEY=sk-or-v1-TESTSENTINELCLI run bash "$SCRIPT"
  [ "$SECONDS" -lt 30 ]
  [ "$status" -eq 0 ]
  [[ "$output" == *"log pi in to OpenRouter"* ]]
  run jq '.engines.pi' "$XDG_DATA_HOME/crew/engine-budget.json"
  [ "$output" = "null" ]
}

@test "pi's api_key auth-store shape supplies the key without calling the CLI" {
  or_key_fixture 10
  write_pi_auth '{"openrouter":{"type":"api_key","key":"sk-or-v1-TESTSENTINELPI"}}'
  SHIM_OR_EXPECT_KEY=sk-or-v1-TESTSENTINELPI run --separate-stderr bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output$stderr" != *"TESTSENTINELPI"* ]]
  grep -q "openrouter_key_on_stdin=yes" "$STUB_LOG"
  run jq -r '.engines.pi.source' "$XDG_DATA_HOME/crew/engine-budget.json"
  [ "$output" = "openrouter_key" ]
  run ! grep -rq "TESTSENTINELPI" "$XDG_DATA_HOME/crew"
  run ! grep -q auth "$PI_LOG"
}

@test "pi's auth store wins over its CLI" {
  or_key_fixture 10
  write_pi_auth '{"openrouter":{"type":"oauth","access":"sk-or-v1-TESTSENTINELPI"}}'
  SHIM_PI_KEY=sk-or-v1-TESTSENTINELCLI SHIM_OR_EXPECT_KEY=sk-or-v1-TESTSENTINELPI run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  grep -q "openrouter_key_on_stdin=yes" "$STUB_LOG"
  ! grep -q 'auth' "$PI_LOG"
}

@test "PI_CODING_AGENT_DIR relocates pi's auth store" {
  or_key_fixture 10
  dir="$BATS_TEST_TMPDIR/piagent"
  mkdir -p "$dir"
  printf '%s\n' '{"openrouter":{"type":"oauth","access":"sk-or-v1-TESTSENTINELDIR"}}' >"$dir/auth.json"
  PI_CODING_AGENT_DIR="$dir" SHIM_OR_EXPECT_KEY=sk-or-v1-TESTSENTINELDIR run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  grep -q "openrouter_key_on_stdin=yes" "$STUB_LOG"
}

@test "OPENROUTER_API_KEY wins over pi's auth store" {
  or_key_fixture 10
  write_pi_auth '{"openrouter":{"type":"oauth","access":"sk-or-v1-TESTSENTINELPI"}}'
  OPENROUTER_API_KEY=sk-or-v1-TESTSENTINELENV SHIM_OR_EXPECT_KEY=sk-or-v1-TESTSENTINELENV \
    SHIM_PI_KEY=sk-or-v1-TESTSENTINELCLI run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  grep -q "openrouter_key_on_stdin=yes" "$STUB_LOG"
  [ ! -s "$PI_LOG" ]
}

@test "the key file is exclusive: pi's auth store is not consulted" {
  or_key_fixture 10
  write_pi_auth '{"openrouter":{"type":"oauth","access":"sk-or-v1-TESTSENTINELPI"}}'
  keyfile="$BATS_TEST_TMPDIR/missing-key"
  DISPATCH_OPENROUTER_KEY_FILE="$keyfile" SHIM_PI_KEY=sk-or-v1-TESTSENTINELCLI run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  run jq '.engines.pi' "$XDG_DATA_HOME/crew/engine-budget.json"
  [ "$output" = "null" ]
  run ! grep -q openrouter "$STUB_LOG"
  [ ! -s "$PI_LOG" ]
}

@test "a pi auth store without a usable key leaves pi unknown" {
  or_key_fixture 10
  for body in '{"openrouter":{"type":"oauth","access":"not-a-key"}}' 'not json' '{"openrouter":{"type":"api_key","access":"sk-or-v1-TESTSENTINELPI"}}' '{"openrouter":{"access":"sk-or-v1-TESTSENTINELPI"}}' '{"openrouter":{}}' '{"other":{"access":"sk-or-v1-TESTSENTINELPI"}}' '{"openrouter":{"type":"oauth","access":"sk-or-v1-bad key"}}' '{"openrouter":{"type":"api_key","key":"not-a-key"}}' '{"openrouter":{"type":"api_key","key":"sk-or-v1-bad key"}}'; do
    write_pi_auth "$body"
    run bash "$SCRIPT"
    [ "$status" -eq 0 ]
    [[ "$output" == *"log pi in to OpenRouter"* ]]
    run jq '.engines.pi' "$XDG_DATA_HOME/crew/engine-budget.json"
    [ "$output" = "null" ]
  done
  ! grep -q openrouter "$STUB_LOG"
}

@test "an exhausted key credit limit sets pi limit_reached and the summary says so" {
  jq -n '{data: {usage_monthly: 10, limit: 10, limit_remaining: 0}}' >"$FIXTURE_DIR/or_key.json"
  OPENROUTER_API_KEY=sk-or-v1-SENTINELKEY123 run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  run jq -r '.engines.pi.limit_reached.reason' "$XDG_DATA_HOME/crew/engine-budget.json"
  [[ "$output" == *"credit limit reached"* ]]
  run bash "$SCRIPT" --report
  [[ "$output" == *"pi: openrouter"*"LIMIT REACHED"* ]]
}

@test "a null or positive key credit limit sets no pi limit_reached" {
  for body in '{"data":{"usage_monthly":10,"limit":null,"limit_remaining":null}}' '{"data":{"usage_monthly":10,"limit":10,"limit_remaining":3}}'; do
    printf '%s\n' "$body" >"$FIXTURE_DIR/or_key.json"
    OPENROUTER_API_KEY=sk-or-v1-SENTINELKEY123 run bash "$SCRIPT"
    [ "$status" -eq 0 ]
    run jq '.engines.pi.limit_reached' "$XDG_DATA_HOME/crew/engine-budget.json"
    [ "$output" = "null" ]
  done
}

@test "a monthly key limit becomes the target when no config target is set" {
  jq -n '{data: {usage_monthly: 10, limit: 40, limit_remaining: 30, limit_reset: "monthly"}}' >"$FIXTURE_DIR/or_key.json"
  OPENROUTER_API_KEY=sk-or-v1-SENTINELKEY123 run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"of \$40.00 monthly target (key limit)"* ]]
  [[ "$output" == *"[key limit resets: monthly]"* ]]
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  run jq -r '[.engines.pi.target_usd, .engines.pi.target_source, .engines.pi.limit_reset, (.engines.pi.windows.month.used_pct)] | @tsv' "$cache"
  [ "$output" = "$(printf '40\tkey_limit\tmonthly\t25')" ]
}

@test "a configured target overrides the key limit" {
  jq -n '{data: {usage_monthly: 10, limit: 40, limit_remaining: 30, limit_reset: "monthly"}}' >"$FIXTURE_DIR/or_key.json"
  DISPATCH_OPENROUTER_MONTHLY_USD=50 OPENROUTER_API_KEY=sk-or-v1-SENTINELKEY123 run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  run jq -r '[.engines.pi.target_usd, .engines.pi.target_source] | @tsv' "$XDG_DATA_HOME/crew/engine-budget.json"
  [ "$output" = "$(printf '50\tconfig')" ]
  [[ "$(bash "$SCRIPT" --report 2>&1)" != *"(key limit)"* ]]
  run bash "$SCRIPT" --report --json
  run jq -r '.engines.pi | [.target_source, .limit_reset] | @tsv' <<<"$output"
  [ "$output" = "$(printf 'config\tmonthly')" ]
}

@test "a monthly reset with a null or non-positive limit sets no target" {
  for lim in null 0 -5; do
    jq -n --argjson l "$lim" '{data: {usage_monthly: 10, limit: $l, limit_remaining: 5, limit_reset: "monthly"}}' >"$FIXTURE_DIR/or_key.json"
    OPENROUTER_API_KEY=sk-or-v1-SENTINELKEY123 run bash "$SCRIPT"
    [ "$status" -eq 0 ]
    run jq -r '.engines.pi.target_usd | tostring' "$XDG_DATA_HOME/crew/engine-budget.json"
    [ "$output" = "null" ]
  done
}

@test "a non-monthly or null limit_reset sets no target" {
  for reset in '"weekly"' '"daily"' 'null'; do
    jq -n --argjson r "$reset" '{data: {usage_monthly: 10, limit: 40, limit_remaining: 30, limit_reset: $r}}' >"$FIXTURE_DIR/or_key.json"
    OPENROUTER_API_KEY=sk-or-v1-SENTINELKEY123 run bash "$SCRIPT"
    [ "$status" -eq 0 ]
    run jq -r '[(.engines.pi.target_usd | tostring), (.engines.pi.target_source | tostring), (.engines.pi.windows | length | tostring)] | @tsv' "$XDG_DATA_HOME/crew/engine-budget.json"
    [ "$output" = "$(printf 'null\tnull\t0')" ]
  done
}

@test "limit_remaining <= 0 trips limit_reached whatever the reset type" {
  for reset in '"monthly"' '"weekly"' 'null'; do
    jq -n --argjson r "$reset" '{data: {usage_monthly: 10, limit: 10, limit_remaining: 0, limit_reset: $r}}' >"$FIXTURE_DIR/or_key.json"
    OPENROUTER_API_KEY=sk-or-v1-SENTINELKEY123 run bash "$SCRIPT"
    [ "$status" -eq 0 ]
    run jq -e '.engines.pi.limit_reached.reason != null' "$XDG_DATA_HOME/crew/engine-budget.json"
    [ "$status" -eq 0 ]
  done
}

# codex_weekly_cap <weekly_in_s> [individual_in_s] — run with a 7d window and
# an optional monthly (individualLimit) reset; leaves the cache in $cache.
codex_weekly_cap() {
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  SHIM_CODEX_MONTHLY=1 SHIM_CODEX_WEEKLY_RESETS_IN="$1" SHIM_CODEX_INDIVIDUAL_RESETS_IN="${2:-}" run bash "$SCRIPT"
  [ "$status" -eq 0 ]
}

@test "a weekly resets_at later than the monthly reset is capped at it" {
  codex_weekly_cap 432000 172800
  run jq -e '.fetched_epoch as $f | .engines.codex.windows["7d"]
    | (.resets_at - $f) as $d | $d >= 172790 and $d <= 172810 and .reset_source == "month" and .starts_at == null' "$cache"
  [ "$status" -eq 0 ]
  [[ "$output" == *"true"* ]]
}

@test "the capped window shows in the summary and lever lines" {
  codex_weekly_cap 432000 172800
  [[ "$output" == *"7d 90% used (resets "*"capped at monthly reset)"* ]]
  [[ "$output" == *"budget lever: codex 7d at 90% (resets in 1d"*"capped at monthly reset"* ]]
}

@test "the lever's pace figure reads the capped resets_at" {
  # 2d left of 7d -> ~71% elapsed -> ~19 points ahead; uncapped (5d left) -> ~61.
  codex_weekly_cap 432000 172800
  [[ "$output" == *"19 points ahead of pace"* ]]
  codex_weekly_cap 432000 ""
  [[ "$output" == *"61 points ahead of pace"* ]]
}

@test "a weekly resets_at is unchanged when the monthly reset is absent, past or later" {
  for monthly in "" -3600 864000; do
    codex_weekly_cap 432000 "$monthly"
    run jq -e '.fetched_epoch as $f | .engines.codex.windows["7d"]
      | (.resets_at - $f) as $d | $d >= 432000 - 10 and $d <= 432000 + 10 and has("reset_source") == false' "$cache"
    [ "$status" -eq 0 ]
  done
}

@test "--report --json carries reset_source for a capped window" {
  codex_weekly_cap 432000 172800
  run bash "$SCRIPT" --report --json
  [ "$status" -eq 0 ]
  run jq -r '.engines.codex.windows[0].reset_source' <<<"$output"
  [ "$output" = "month" ]
}

# P4b (#1384): the pi anthropic credit window. credit_fixture writes pi
# sessions in both agent dirs with anthropic and openrouter lines on both sides
# of as_of (2026-10-01), plus a malformed line and a file last written before
# as_of whose after-as_of line must stay unread; anthropic lines at or after
# as_of sum to 3.75. credit_grant writes the user settings grant.
credit_grant() {
  local grant='{"anthropicCredits":{"balance_usd":200,"expires":"2026-12-01","as_of":"2026-10-01"}}'
  mkdir -p "$XDG_CONFIG_HOME/dispatcher"
  printf '%s\n' "${1:-$grant}" >"$XDG_CONFIG_HOME/dispatcher/settings.json"
}

credit_fixture() {
  local w="$HOME/.pi/dispatcher-worker/sessions/--home-u-git-a--" a="$HOME/.pi/agent/sessions/--home-u-git-b--"
  mkdir -p "$w" "$a"
  cat >"$w/2026-10-05_one.jsonl" <<'J'
{"type":"session","id":"one"}
{"type":"message","timestamp":"2026-09-30T23:59:59.900Z","message":{"role":"assistant","provider":"anthropic","model":"claude-opus-5-5","usage":{"cost":{"total":100}}}}
{"type":"message","timestamp":"2026-10-01T00:00:00.000Z","message":{"role":"assistant","provider":"anthropic","model":"claude-opus-5-5","usage":{"cost":{"total":1.25}}}}
{"type":"message","timestamp":"2026-10-02T00:00:00.000Z","message":{"role":"assistant","provider":"openrouter","model":"anthropic/claude-opus-5-5","usage":{"cost":{"total":50}}}}
{"type":"message","timestamp":"2026-10-02T00:00:01.000Z","message":{"role":"user","provider":"anthropic","content":"no usage"}}
{"type":"message","message":{"provider":"anthropic","usage":{"cost":{"total":7
J
  touch -d 2026-10-20T00:00:00Z "$w/2026-10-05_one.jsonl"
  # No trailing newline on the anthropic line: grep restores it, so it is not
  # glued to another file's first line.
  printf '%s' '{"type":"message","timestamp":"2026-10-03T12:00:00.000Z","message":{"role":"assistant","provider":"anthropic","model":"claude-sonnet-5-5","usage":{"cost":{"total":2.5}}}}' >"$a/2026-10-03_two.jsonl"
  touch -d 2026-10-25T00:00:00Z "$a/2026-10-03_two.jsonl"
  printf '%s\n' '{"type":"message","timestamp":"2026-10-10T00:00:00.000Z","message":{"role":"assistant","provider":"anthropic","model":"claude-opus-5-5","usage":{"cost":{"total":1000}}}}' >"$a/2026-09-01_old.jsonl"
  touch -d 2026-09-15T00:00:00Z "$a/2026-09-01_old.jsonl"
}

# 2026-10-31T00:00:00Z: 30 of the grant's 61 days elapsed.
CREDIT_NOW=1793404800

@test "anthropic credit: spend is pi's anthropic lines at or after as_of across both agent dirs (AC1)" {
  credit_fixture
  credit_grant
  SHIM_NOW=$CREDIT_NOW run --separate-stderr bash "$SCRIPT"
  [ "$status" -eq 0 ]
  jq -e '.engines.pi == {anthropic: {balance_usd: 200, spent_usd: 3.75, spend_source: "sessions", remaining_usd: 196.25, used_pct: 1.9,
    starts_at: 1790812800, resets_at: 1796083200, expired: false}}' "$XDG_DATA_HOME/crew/engine-budget.json"
  # No OpenRouter key: the OpenRouter side stays unknown, then the credit line.
  [[ "$output" == *$'pi: unknown\nagy: unknown\npi: anthropic credit $196.25 of $200.00 left (1.9% used, spend from sessions, 49.2% of grant period elapsed, expires 2026-12-01T00:00:00Z, in 31d 0h)'* ]]
  SHIM_NOW=$CREDIT_NOW run --separate-stderr bash "$SCRIPT" --report --json
  [ "$status" -eq 0 ]
  jq -e '.engines.pi == null
    and .anthropic_credit == {balance_usd: 200, spent_usd: 3.75, remaining_usd: 196.25, used_pct: 1.9, elapsed_pct: 49.2,
      starts_at: 1790812800, resets_at: 1796083200, resets_in_s: 2678400, expired: false,
      summary: "pi: anthropic credit $196.25 of $200.00 left (1.9% used, spend from sessions, 49.2% of grant period elapsed, expires 2026-12-01T00:00:00Z, in 31d 0h)"}' <<<"$output"
}

@test "anthropic credit: with an OpenRouter key the entry sits beside the openrouter fields, outside windows" {
  credit_fixture
  credit_grant
  or_key_fixture 12
  SHIM_NOW=$CREDIT_NOW OPENROUTER_API_KEY=sk-or-v1-SENTINELKEY123 run --separate-stderr bash "$SCRIPT"
  [ "$status" -eq 0 ]
  jq -e '.engines.pi | .source == "openrouter_key" and .spend_usd == 12 and .windows == {}
    and .anthropic.spent_usd == 3.75' "$XDG_DATA_HOME/crew/engine-budget.json"
  [[ "$output" == *$'pi: openrouter $12.00 month-to-date'*$'\npi: anthropic credit $196.25 of $200.00 left'* ]]
  SHIM_NOW=$CREDIT_NOW run --separate-stderr bash "$SCRIPT" --report --json
  jq -e '.engines.pi.source == "openrouter_key" and .engines.pi.windows == [] and .anthropic_credit.remaining_usd == 196.25' <<<"$output"
}

@test "anthropic credit: unset leaves the cache and the output exactly as before (AC1)" {
  credit_fixture
  or_key_fixture 12
  SHIM_NOW=$CREDIT_NOW OPENROUTER_API_KEY=sk-or-v1-SENTINELKEY123 run --separate-stderr bash "$SCRIPT"
  [ "$status" -eq 0 ]
  local with_sessions="$output" with_err="$stderr" cache_with
  cache_with="$(jq -S 'del(.fetched_at, .fetched_epoch)' "$XDG_DATA_HOME/crew/engine-budget.json")"
  jq -e '.engines.pi | has("anthropic") | not' "$XDG_DATA_HOME/crew/engine-budget.json"
  [[ "$output" != *anthropic* ]]
  rm -rf "$HOME/.pi"
  SHIM_NOW=$CREDIT_NOW OPENROUTER_API_KEY=sk-or-v1-SENTINELKEY123 run --separate-stderr bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [ "${output//$XDG_DATA_HOME/}" = "${with_sessions//$XDG_DATA_HOME/}" ]
  [ "$stderr" = "$with_err" ]
  [ "$(jq -S 'del(.fetched_at, .fetched_epoch)' "$XDG_DATA_HOME/crew/engine-budget.json")" = "$cache_with" ]
  run --separate-stderr bash "$SCRIPT" --report --json
  [ "$status" -eq 0 ]
  jq -e 'has("anthropic_credit") | not' <<<"$output"
}

@test "anthropic credit: the same real dir reached twice is scanned once; a worker-dir or relative PI_CODING_AGENT_DIR means ~/.pi/agent" {
  credit_fixture
  credit_grant
  ln -s "$HOME/.pi/dispatcher-worker" "$HOME/.pi/link"
  local dir want
  while IFS='|' read -r dir want; do
    PI_CODING_AGENT_DIR="$dir" SHIM_NOW=$CREDIT_NOW run --separate-stderr bash "$SCRIPT"
    [ "$status" -eq 0 ]
    jq -e --argjson w "$want" '.engines.pi.anthropic.spent_usd == $w' "$XDG_DATA_HOME/crew/engine-budget.json" ||
      { echo "PI_CODING_AGENT_DIR=$dir: want $want, got $(jq .engines.pi.anthropic.spent_usd "$XDG_DATA_HOME/crew/engine-budget.json")"; false; }
  done <<ROWS
$HOME/.pi/link|1.25
$HOME/.pi/link/|1.25
$HOME/.pi/dispatcher-worker|3.75
rel/agent|3.75
$HOME/.pi/agent|3.75
ROWS
}

@test "anthropic credit: no session records is zero spend, not unknown" {
  credit_grant
  SHIM_NOW=$CREDIT_NOW run --separate-stderr bash "$SCRIPT"
  [ "$status" -eq 0 ]
  jq -e '.engines.pi.anthropic | .spent_usd == 0 and .remaining_usd == 200 and .used_pct == 0' "$XDG_DATA_HOME/crew/engine-budget.json"
}

@test "anthropic credit: a spent and expired grant reports both, clamping what is left at zero" {
  credit_fixture
  credit_grant '{"anthropicCredits":{"balance_usd":3,"expires":"2026-12-01","as_of":"2026-10-01"}}'
  SHIM_NOW=1796083200 run --separate-stderr bash "$SCRIPT"
  [ "$status" -eq 0 ]
  jq -e '.engines.pi.anthropic | .remaining_usd == -0.75 and .used_pct == 125 and .expired == true' "$XDG_DATA_HOME/crew/engine-budget.json"
  [[ "$output" == *'pi: anthropic credit $0.00 of $3.00 left (125% used, spend from sessions, expired 2026-12-01T00:00:00Z)'* ]]
}

@test "anthropic credit: a failed session sum writes no estimate, with a warning" {
  credit_fixture
  credit_grant
  # A jq that fails only on the session sum (its -nR call); every other call
  # runs the real one.
  local real_jq
  real_jq="$(command -v jq)"
  cat >"$STUB_DIR/jq" <<EOF
#!/usr/bin/env bash
[ "\$1" = -nR ] && exit 5
exec "$real_jq" "\$@"
EOF
  chmod +x "$STUB_DIR/jq"
  SHIM_NOW=$CREDIT_NOW run --separate-stderr bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$stderr" == *"anthropic credit unknown"*"scanning pi session records failed"* ]]
  "$real_jq" -e '.engines.pi == null' "$XDG_DATA_HOME/crew/engine-budget.json"
}

@test "anthropic credit: a spaced provider key is still counted" {
  credit_grant
  local w="$HOME/.pi/dispatcher-worker/sessions/--home-u-git-c--"
  mkdir -p "$w"
  printf '%s\n' '{"type": "message", "timestamp": "2026-10-04T00:00:00Z", "message": {"provider": "anthropic", "usage": {"cost": {"total": 0.5}}}}' >"$w/s.jsonl"
  SHIM_NOW=$CREDIT_NOW run --separate-stderr bash "$SCRIPT"
  [ "$status" -eq 0 ]
  jq -e '.engines.pi.anthropic.spent_usd == 0.5' "$XDG_DATA_HOME/crew/engine-budget.json"
}

@test "anthropic credit: an unreadable session file or dir fails the scan rather than undercount" {
  [ "$(id -u)" -ne 0 ] || skip "root reads a mode-000 file"
  credit_fixture
  credit_grant
  local f="$HOME/.pi/agent/sessions/--home-u-git-b--/2026-10-03_two.jsonl" d="$HOME/.pi/dispatcher-worker/sessions/--home-u-git-a--"
  chmod 000 "$f"
  SHIM_NOW=$CREDIT_NOW run --separate-stderr bash "$SCRIPT"
  chmod 644 "$f"
  [ "$status" -eq 0 ]
  [[ "$stderr" == *"anthropic credit unknown"*"scanning pi session records failed"* ]]
  jq -e '.engines.pi == null' "$XDG_DATA_HOME/crew/engine-budget.json"
  chmod 000 "$d"
  SHIM_NOW=$CREDIT_NOW run --separate-stderr bash "$SCRIPT"
  chmod 755 "$d"
  [ "$status" -eq 0 ]
  [[ "$stderr" == *"scanning pi session records failed"* ]]
  jq -e '.engines.pi == null' "$XDG_DATA_HOME/crew/engine-budget.json"
}

# The cost report (#1825): cr_fixture writes a two-page report. Page 1 sums to
# 250 cents, page 2 to 125.5, so org spend is $3.755; as_of is 2026-10-01.
cr_fixture() {
  cat >"$FIXTURE_DIR/cr_page1.json" <<'J'
{"data":[{"starting_at":"2026-10-01T00:00:00Z","ending_at":"2026-10-02T00:00:00Z","results":[{"currency":"USD","amount":"100.5"},{"currency":"USD","amount":"50"}]},{"starting_at":"2026-10-02T00:00:00Z","ending_at":"2026-10-03T00:00:00Z","results":[{"currency":"USD","amount":"99.5"}]}],"has_more":true,"next_page":"pg/2=="}
J
  cat >"$FIXTURE_DIR/cr_page2.json" <<'J'
{"data":[{"starting_at":"2026-10-03T00:00:00Z","ending_at":"2026-10-04T00:00:00Z","results":[{"currency":"USD","amount":"125.5"}]}],"has_more":false,"next_page":null}
J
  CR_KEY=sk-ant-admin01-SENTINELKEY456
  printf '%s\r\n' "  $CR_KEY " >"$HOME/admin.key"
  export DISPATCH_ANTHROPIC_ADMIN_KEY_FILE="$HOME/admin.key"
}

# cr_assert_fell_back <cause> — one warning naming the cause, no key anywhere,
# and the sessions estimate in the cache.
cr_assert_fell_back() {
  [ "$status" -eq 0 ]
  [[ "$stderr" == *"anthropic cost report skipped"*"$1"* ]]
  [ "$(grep -c 'anthropic cost report' <<<"$stderr")" -eq 1 ]
  jq -e '.engines.pi.anthropic | .spend_source == "sessions" and .spent_usd == 3.75' "$XDG_DATA_HOME/crew/engine-budget.json"
  ! grep -q "$CR_KEY" <<<"$stderr"
  ! grep -q "$CR_KEY" "$STUB_LOG"
  ! grep -q "$CR_KEY" "$XDG_DATA_HOME/crew/engine-budget.json"
}

@test "anthropic credit: the cost report pages, sums cents to dollars and replaces the session scan" {
  credit_fixture
  credit_grant
  cr_fixture
  SHIM_NOW=$CREDIT_NOW run --separate-stderr bash "$SCRIPT"
  [ "$status" -eq 0 ]
  ! grep -q 'cost report' <<<"$stderr"
  jq -e '.engines.pi.anthropic == {balance_usd: 200, spent_usd: 3.755, spend_source: "cost_report", remaining_usd: 196.245,
    used_pct: 1.9, starts_at: 1790812800, resets_at: 1796083200, expired: false}' "$XDG_DATA_HOME/crew/engine-budget.json"
  [[ "$output" == *"pi: anthropic credit \$196.25 of \$200.00 left (1.9% used, spend from cost report, 49.2% of grant"* ]]
  [ "$(grep -c 'organizations/cost_report' "$STUB_LOG")" -eq 2 ]
  grep -q -- '-sf --max-time 15 -K - https://api.anthropic.com/v1/organizations/cost_report?starting_at=2026-10-01T00:00:00Z&bucket_width=1d&limit=31$' "$STUB_LOG"
  grep -q -- 'limit=31&page=pg%2F2%3D%3D$' "$STUB_LOG"
  [ "$(grep -c '^cr_key_on_stdin=yes$' "$STUB_LOG")" -eq 2 ]
  # A mid-day as_of floors the query to its UTC day; starts_at keeps the exact as_of.
  credit_grant '{"anthropicCredits":{"balance_usd":200,"expires":"2026-12-01","as_of":"2026-10-01T15:30:00Z"}}'
  : >"$STUB_LOG"
  SHIM_NOW=$CREDIT_NOW run --separate-stderr bash "$SCRIPT"
  grep -q 'starting_at=2026-10-01T00:00:00Z&' "$STUB_LOG"
  jq -e '.engines.pi.anthropic.starts_at == 1790868600' "$XDG_DATA_HOME/crew/engine-budget.json"
}

@test "anthropic credit: no admin key file leaves the sessions path, with spend_source sessions" {
  credit_fixture
  credit_grant
  cr_fixture
  unset DISPATCH_ANTHROPIC_ADMIN_KEY_FILE
  SHIM_NOW=$CREDIT_NOW run --separate-stderr bash "$SCRIPT"
  [ "$status" -eq 0 ]
  ! grep -q 'cost report' <<<"$stderr"
  jq -e '.engines.pi.anthropic | .spend_source == "sessions" and .spent_usd == 3.75' "$XDG_DATA_HOME/crew/engine-budget.json"
  ! grep -q cost_report "$STUB_LOG"
}

@test "anthropic credit: an old cache without spend_source reports sessions" {
  credit_fixture
  credit_grant
  SHIM_NOW=$CREDIT_NOW run --separate-stderr bash "$SCRIPT"
  jq 'del(.engines.pi.anthropic.spend_source)' "$XDG_DATA_HOME/crew/engine-budget.json" >"$STUB_DIR/old.json"
  mv "$STUB_DIR/old.json" "$XDG_DATA_HOME/crew/engine-budget.json"
  SHIM_NOW=$CREDIT_NOW run --separate-stderr bash "$SCRIPT" --report
  [ "$status" -eq 0 ]
  [[ "$output" == *"spend from sessions"* ]]
}

@test "anthropic credit: an unreadable or empty admin key file warns and falls back to sessions" {
  credit_fixture
  credit_grant
  cr_fixture
  export DISPATCH_ANTHROPIC_ADMIN_KEY_FILE="$HOME/missing.key"
  SHIM_NOW=$CREDIT_NOW run --separate-stderr bash "$SCRIPT"
  cr_assert_fell_back "unreadable or empty"
  : >"$HOME/empty.key"
  export DISPATCH_ANTHROPIC_ADMIN_KEY_FILE="$HOME/empty.key"
  SHIM_NOW=$CREDIT_NOW run --separate-stderr bash "$SCRIPT"
  cr_assert_fell_back "unreadable or empty"
  ! grep -q cost_report "$STUB_LOG"
}

@test "anthropic credit: a cost report HTTP 401 warns and falls back to sessions" {
  credit_fixture
  credit_grant
  cr_fixture
  SHIM_CR_FAIL=22 SHIM_NOW=$CREDIT_NOW run --separate-stderr bash "$SCRIPT"
  cr_assert_fell_back "HTTP error"
}

@test "anthropic credit: a cost report timeout warns and falls back to sessions" {
  credit_fixture
  credit_grant
  cr_fixture
  SHIM_CR_FAIL=28 SHIM_NOW=$CREDIT_NOW run --separate-stderr bash "$SCRIPT"
  cr_assert_fell_back "timeout"
}

@test "anthropic credit: a malformed cost report warns and falls back to sessions" {
  credit_fixture
  credit_grant
  cr_fixture
  SHIM_CR_MALFORMED=1 SHIM_NOW=$CREDIT_NOW run --separate-stderr bash "$SCRIPT"
  cr_assert_fell_back "unparseable response"
}

@test "anthropic credit: a non-USD or non-numeric amount, or has_more without next_page, is a failure, never a partial sum" {
  credit_fixture
  credit_grant
  cr_fixture
  jq -c '.has_more = false | .data[0].results[0].currency = "EUR"' "$FIXTURE_DIR/cr_page1.json" >"$STUB_DIR/p" && mv "$STUB_DIR/p" "$FIXTURE_DIR/cr_page1.json"
  SHIM_NOW=$CREDIT_NOW run --separate-stderr bash "$SCRIPT"
  cr_assert_fell_back "unparseable response"
  cr_fixture
  jq -c '.has_more = false | .data[0].results[0].amount = "abc"' "$FIXTURE_DIR/cr_page1.json" >"$STUB_DIR/p" && mv "$STUB_DIR/p" "$FIXTURE_DIR/cr_page1.json"
  SHIM_NOW=$CREDIT_NOW run --separate-stderr bash "$SCRIPT"
  cr_assert_fell_back "unparseable response"
  cr_fixture
  jq -c '.next_page = ""' "$FIXTURE_DIR/cr_page1.json" >"$STUB_DIR/p" && mv "$STUB_DIR/p" "$FIXTURE_DIR/cr_page1.json"
  SHIM_NOW=$CREDIT_NOW run --separate-stderr bash "$SCRIPT"
  cr_assert_fell_back "has_more without next_page"
}

@test "anthropic credit: an endless has_more stops at 24 pages and falls back" {
  credit_fixture
  credit_grant
  cr_fixture
  cp "$FIXTURE_DIR/cr_page1.json" "$FIXTURE_DIR/cr_page2.json"
  SHIM_NOW=$CREDIT_NOW run --separate-stderr bash "$SCRIPT"
  cr_assert_fell_back "more than 24 pages"
  [ "$(grep -c 'organizations/cost_report' "$STUB_LOG")" -eq 24 ]
}

@test "anthropic credit: the admin key never reaches curl's argv, stderr or the cache" {
  credit_fixture
  credit_grant
  cr_fixture
  SHIM_NOW=$CREDIT_NOW run --separate-stderr bash "$SCRIPT"
  [ "$status" -eq 0 ]
  ! grep -q "$CR_KEY" "$STUB_LOG"
  ! grep -q "$CR_KEY" <<<"$stderr$output"
  ! grep -q "$CR_KEY" "$XDG_DATA_HOME/crew/engine-budget.json"
  grep -q '^cr_key_on_stdin=yes$' "$STUB_LOG"
}

@test "anthropic credit: dispatch-config, dispatch and refresh-budget carry the same iso_epoch" {
  local a b c
  a="$(sed -n "/^iso_epoch_def='/,/^    end;'\$/p" "$BATS_TEST_DIRNAME/../adapters/core/dispatch-config.sh")"
  b="$(sed -n "/^iso_epoch_def='/,/^    end;'\$/p" "$SCRIPT")"
  c="$(sed -n "/^iso_epoch_def='/,/^    end;'\$/p" "$BATS_TEST_DIRNAME/../adapters/core/dispatch.sh")"
  [ -n "$a" ]
  [ "$a" = "$b" ]
  [ "$a" = "$c" ]
}

@test "gemini budget: sums google provider spend in the current UTC month when key and monthlyUsd are set" {
  mkdir -p "$XDG_CONFIG_HOME/dispatcher"
  printf '{"gemini":{"monthlyUsd":20}}\n' >"$XDG_CONFIG_HOME/dispatcher/settings.json"
  local w="$HOME/.pi/dispatcher-worker/sessions/--home-u-git-c--"
  mkdir -p "$w"
  printf '%s\n' \
    '{"type":"message","timestamp":"2026-10-04T00:00:00Z","message":{"provider":"google","usage":{"cost":{"total":3.5}}}}' \
    '{"type":"message","timestamp":"2026-10-04T01:00:00Z","message":{"provider":"openrouter","usage":{"cost":{"total":9.0}}}}' \
    '{"type":"message","timestamp":"2026-09-30T23:59:59Z","message":{"provider":"google","usage":{"cost":{"total":5.0}}}}' \
    >"$w/s.jsonl"
  GEMINI_API_KEY="test-key" SHIM_NOW=$CREDIT_NOW run --separate-stderr bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"pi: gemini month \$16.50 of \$20.00 left (17.5% used"* ]]
  jq -e '.engines.pi.gemini.target_usd == 20 and .engines.pi.gemini.spent_usd == 3.5 and .engines.pi.gemini.remaining_usd == 16.5' "$XDG_DATA_HOME/crew/engine-budget.json"
}

@test "gemini budget: skipped without GEMINI_API_KEY or pi google auth" {
  mkdir -p "$XDG_CONFIG_HOME/dispatcher"
  printf '{"gemini":{"monthlyUsd":20}}\n' >"$XDG_CONFIG_HOME/dispatcher/settings.json"
  GEMINI_API_KEY="" SHIM_NOW=$CREDIT_NOW run --separate-stderr bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$stderr" == *"gemini budget skipped"* ]]
  jq -e '.engines.pi == null' "$XDG_DATA_HOME/crew/engine-budget.json"
}

# #1887: engine-budget.json is a versioned contract (docs/engine-budget-schema.md).
# schema_json validates a cache file against the checked-in schema.
schema_json() {
  check-jsonschema --schemafile "$BATS_TEST_DIRNAME/../docs/engine-budget.schema.json" "$@"
}

@test "engine-budget schema: golden fixtures validate" {
  local golden="$BATS_TEST_DIRNAME/fixtures/engine-budget.golden.json"
  local old="$BATS_TEST_TMPDIR/old-cursor.json"
  run schema_json "$golden" \
    "$BATS_TEST_DIRNAME/fixtures/engine-budget.nulls.golden.json" \
    "$BATS_TEST_DIRNAME/fixtures/engine-budget.edges.golden.json"
  [ "$status" -eq 0 ]
  jq '.engines.cursor = .engines.grok | del(.engines.grok)' "$golden" >"$old"
  run schema_json "$old"
  [ "$status" -eq 0 ]
}

@test "engine-budget schema: an extra field, a wrong version or a missing version is rejected" {
  local golden="$BATS_TEST_DIRNAME/fixtures/engine-budget.golden.json" bad="$BATS_TEST_TMPDIR/bad.json"
  jq '.engines.claude.surprise = 1' "$golden" >"$bad"
  run schema_json "$bad"
  [ "$status" -ne 0 ]
  jq '.schema_version = 2' "$golden" >"$bad"
  run schema_json "$bad"
  [ "$status" -ne 0 ]
  jq 'del(.schema_version)' "$golden" >"$bad"
  run schema_json "$bad"
  [ "$status" -ne 0 ]
  jq 'del(.engines.grok, .engines.cursor)' "$golden" >"$bad"
  run schema_json "$bad"
  [ "$status" -ne 0 ]
}

@test "engine-budget schema: a stubbed refresh run writes a schema-valid cache at version 1" {
  or_key_fixture 40
  cursor_auth accessToken
  cursor_config
  cursor_usage '{
    "billingCycleStart": 1788000000000, "billingCycleEnd": 1790592000000,
    "membershipType": "enterprise", "isUnlimited": false,
    "individualUsage": {"overall": {"used": 3000, "limit": 12000}},
    "teamUsage": {"onDemand": {"enabled": true, "used": 500, "limit": 5000}}
  }'
  credit_fixture
  credit_grant
  GEMINI_API_KEY=test-key DISPATCH_GEMINI_MONTHLY_USD=20 SHIM_NOW=$CREDIT_NOW \
    DISPATCH_OPENROUTER_MONTHLY_USD=50 OPENROUTER_API_KEY=sk-or-v1-SENTINELKEY123 \
    run --separate-stderr bash "$SCRIPT"
  [ "$status" -eq 0 ]
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  jq -e '.engines | del(.agy) | all(.[]; . != null) and (.pi | has("anthropic") and has("gemini") and has("windows"))' "$cache"
  run jq '.schema_version' "$cache"
  [ "$output" = "1" ]
  run schema_json "$cache"
  [ "$status" -eq 0 ]
}

@test "engine-budget schema: the gate predicates read the same with and without schema_version" {
  local golden="$BATS_TEST_DIRNAME/fixtures/engine-budget.golden.json"
  local bare="$BATS_TEST_TMPDIR/bare.json" now e
  now=$(jq '.fetched_epoch' "$golden")
  jq 'del(.schema_version)' "$golden" >"$bare"
  # shellcheck disable=SC1091
  source "$BATS_TEST_DIRNAME/../adapters/core/budget-gate.sh"
  run _budget_windows "$golden" codex "$now"
  [ "$status" -eq 0 ]
  [[ "$output" == 7d$'\t'97$'\t'* ]]
  with=$output
  run _budget_windows "$bare" codex "$now"
  [ "$status" -eq 0 ]
  [ "$output" = "$with" ]
  for e in codex cursor pi; do
    run _budget_limit "$golden" "$e" "$now"
    [ "$status" -eq 0 ]
    [ -n "$output" ]
    with=$output
    run _budget_limit "$bare" "$e" "$now"
    [ "$status" -eq 0 ]
    [ "$output" = "$with" ]
  done
}

# agy usage --json and grok usage --json.
@test "agy usage cache: normal envelope writes both pools" {
  install_agy_stub
  agy_usage_json
  run --separate-stderr bash "$SCRIPT"
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  jq -e '.engines.agy.pools.gemini.windows["7d"].used_pct == 28' "$cache"
  jq -e '.engines.agy.pools.claude_gpt.windows["5h"].idle == true' "$cache"
  jq -e '.engines.agy.pools.claude_gpt.windows["5h"].resets_at == null' "$cache"
  jq -e '.engines.agy.pools.gemini.limit_reached == null and .engines.agy.pools.claude_gpt.limit_reached == null' "$cache"
  run schema_json "$cache"
  [ "$status" -eq 0 ]
}

@test "agy usage summary: pool lines" {
  install_agy_stub
  agy_usage_json
  run --separate-stderr bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"agy: gemini 7d 28% used"* ]]
  [[ "$output" == *"claude/gpt 7d 50% used"* ]]
  [[ "$output" == *"claude/gpt 5h idle"* ]]
  [[ "$output" != *"1970"* ]]
}

@test "agy usage cache: one pool exhausted" {
  install_agy_stub
  agy_usage_json
  jq '
    .command.data.groups |= map(
      if .name == "Gemini Models" then
        .buckets |= map(if .window == "weekly" then .remaining_fraction = 0 else . end)
      else . end
    )
  ' "$FIXTURE_DIR/agy_usage.json" >"$STUB_DIR/agy-exhausted.json"
  mv "$STUB_DIR/agy-exhausted.json" "$FIXTURE_DIR/agy_usage.json"
  run --separate-stderr bash "$SCRIPT"
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  jq -e '.engines.agy.pools.gemini.limit_reached.reason == "7d remaining 0%"' "$cache"
  jq -e '.engines.agy.pools.claude_gpt.limit_reached == null' "$cache"
}

@test "agy usage cache: numeric zero reset is idle" {
  install_agy_stub
  agy_usage_json
  jq '.command.data.groups[1].buckets[1].reset_time = 0' "$FIXTURE_DIR/agy_usage.json" >"$STUB_DIR/agy-zero.json"
  mv "$STUB_DIR/agy-zero.json" "$FIXTURE_DIR/agy_usage.json"
  run --separate-stderr bash "$SCRIPT"
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  jq -e '.engines.agy.pools.claude_gpt.windows["5h"].idle == true and .engines.agy.pools.claude_gpt.windows["5h"].resets_at == null' "$cache"
}

@test "agy usage cache: CLI missing" {
  run --separate-stderr bash "$SCRIPT"
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  jq -e '.engines.agy == null and (.engines.agy | type) == "null"' "$cache"
  [[ "$stderr" == *"agy quota unknown — no agy CLI"* ]]
}

@test "agy usage cache: malformed envelope" {
  install_agy_stub
  printf '%s\n' '{"status":"SUCCESS"}' >"$FIXTURE_DIR/agy_usage.json"
  run --separate-stderr bash "$SCRIPT"
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  jq -e '.engines.agy == null' "$cache"
  [[ "$stderr" == *"agy quota unknown — usage output not recognised"* ]]
}

@test "grok usage cache: weekly window and pay as you go" {
  install_grok_stub
  grok_usage_json
  # SHIM_CURSOR_AGENT_VERSION stays unset: the stub reports a legacy
  # cursor-agent version, so this case is the command -v grok arm.
  run --separate-stderr bash "$SCRIPT"
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  jq -e '.engines.grok.source == "grok_usage"' "$cache"
  jq -e '.engines.grok.windows["7d"].used_pct == 14' "$cache"
  jq -e '.engines.grok.plan_type == "Premium"' "$cache"
  jq -e '.engines.grok.unlimited == false' "$cache"
  jq -e '.engines.grok.pay_as_you_go.mode == "unlimited"' "$cache"
  [[ "$output" == *"grok: [Premium] 7d 14% used"* ]]
  ! grep -q 'usage-summary' "$STUB_LOG"
}

@test "grok usage cache: failure does not call usage-summary" {
  install_grok_stub
  SHIM_GROK_FAIL=1 SHIM_CURSOR_AGENT_VERSION='grok 2.0.9' run --separate-stderr bash "$SCRIPT"
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  jq -e '.engines.grok == null' "$cache"
  [[ "$stderr" == *"grok quota unknown — grok usage failed"* ]]
  ! grep -q 'usage-summary' "$STUB_LOG"
}

@test "legacy cursor: non-grok version keeps usage-summary" {
  cursor_auth accessToken
  cursor_config
  cursor_individual_usage
  run --separate-stderr bash "$SCRIPT"
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  jq -e '.engines.grok.source == "usage_summary"' "$cache"
  jq -e '.engines.grok.windows | has("month")' "$cache"
  ! grep -q '^usage --json' "$STUB_LOG"
}

@test "grok usage cache: non-weekly period is a null entry" {
  install_grok_stub
  grok_usage_json
  sed -i 's/"weekly"/"monthly"/' "$FIXTURE_DIR/grok_usage.json"
  run --separate-stderr bash "$SCRIPT"
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  jq -e '.engines.grok == null' "$cache"
  [[ "$stderr" == *"grok quota unknown — grok usage failed"* ]]
}

@test "grok usage cache: grok version without grok binary uses cursor-agent" {
  grok_usage_json
  SHIM_CURSOR_AGENT_VERSION='grok 2.0.9' run --separate-stderr bash "$SCRIPT"
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  jq -e '.engines.grok.source == "grok_usage" and .engines.grok.windows["7d"].used_pct == 14' "$cache"
  grep -qx 'usage --json' "$STUB_LOG"
}

@test "agy usage cache: loosely cased labels map to pools" {
  install_agy_stub
  agy_usage_json
  jq '
    .command.data.groups[0].name = "GEMINI 3 models"
    | .command.data.groups[1].name = "gpt and claude"
    | .command.data.groups[0].buckets[1].window = "5H"
    | .command.data.groups[0].buckets[0].window = "Weekly"
  ' "$FIXTURE_DIR/agy_usage.json" >"$STUB_DIR/agy-cased.json"
  mv "$STUB_DIR/agy-cased.json" "$FIXTURE_DIR/agy_usage.json"
  run --separate-stderr bash "$SCRIPT"
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  jq -e '.engines.agy.pools.gemini.windows["7d"].used_pct == 28 and (.engines.agy.pools.claude_gpt.windows | has("5h"))' "$cache"
}

@test "agy usage cache: two groups mapping to one pool are unknown, not last-wins" {
  install_agy_stub
  agy_usage_json
  jq '.command.data.groups[1].name = "Gemini Flash"' "$FIXTURE_DIR/agy_usage.json" >"$STUB_DIR/agy-dup.json"
  mv "$STUB_DIR/agy-dup.json" "$FIXTURE_DIR/agy_usage.json"
  run --separate-stderr bash "$SCRIPT"
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  jq -e '.engines.agy == null' "$cache"
}

@test "agy usage cache: two buckets mapping to one window are unknown, not last-wins" {
  install_agy_stub
  agy_usage_json
  jq '.command.data.groups[0].buckets[1].window = "7d"' "$FIXTURE_DIR/agy_usage.json" >"$STUB_DIR/agy-dupw.json"
  mv "$STUB_DIR/agy-dupw.json" "$FIXTURE_DIR/agy_usage.json"
  run --separate-stderr bash "$SCRIPT"
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  jq -e '.engines.agy == null' "$cache"
}

# install_crew_stub — a `crew` answering `roster` with $SHIM_CREW_ROSTER
# (failing when $SHIM_CREW_ROSTER_FAIL is set); every other call, including
# engine-cmd, exits 1. Each roster call is logged to $STUB_LOG.
install_crew_stub() {
  cat >"$STUB_DIR/crew" <<'SH'
#!/usr/bin/env bash
if [[ "$1" == roster ]]; then
  printf 'crew_argv %s\n' "$*" >>"$STUB_LOG"
  printf 'crew_roster %s\n' "${@: -1}" >>"$STUB_LOG"
  [[ -z "${SHIM_CREW_ROSTER_FAIL:-}" ]] || exit 1
  printf '%s\n' "$SHIM_CREW_ROSTER"
  exit 0
fi
exit 1
SH
  chmod +x "$STUB_DIR/crew"
}

# pi_session <sid> <responseId>... — a worker session file with one assistant
# reply per responseId (newest last).
pi_session() {
  local sid="$1" dir="$HOME/.pi/dispatcher-worker/sessions/--wt--" r
  shift
  mkdir -p "$dir"
  for r in "$@"; do
    printf '{"type":"message","message":{"role":"assistant","responseId":"%s"}}\n' "$r"
  done >"$dir/2026-12-01T00-00-00_$sid.jsonl"
}

# gen_fixture <id> <provider> <model> — a /api/v1/generation response.
gen_fixture() {
  jq -n --arg p "$2" --arg m "$3" '{data: {id: "x", provider_name: $p, model: $m}}' >"$FIXTURE_DIR/gen_$1.json"
}

# upstream_setup — panes feat/x (no role), feat/y (lead), feat/z (reviewer) in
# crew c1, sessions and roster rows for each, and generation fixtures.
upstream_setup() {
  or_key_fixture 10
  install_crew_stub
  wt="$BATS_TEST_TMPDIR/wt"
  mkdir -p "$wt"
  local s=$'\x1f'
  SHIM_TMUX_CREW_PANES="c1${s}feat/x${s}${s}openrouter/deepseek/deepseek-v4.1-flash${s}pi${s}101${s}${s}$wt"
  SHIM_TMUX_CREW_PANES+=$'\n'"c1${s}feat/y${s}lead${s}openrouter/qwen/qwen3${s}pi${s}102${s}${s}$wt"
  SHIM_TMUX_CREW_PANES+=$'\n'"c1${s}feat/z${s}reviewer${s}openrouter/qwen/qwen3${s}pi${s}103${s}${s}$wt"
  SHIM_CREW_ROSTER='[{"branch":"feat/x","engine_session":"sid-x"},{"branch":"feat/y","engine_session":"sid-y"},{"branch":"feat/z","engine_session":"sid-z"}]'
  export SHIM_TMUX_CREW_PANES SHIM_CREW_ROSTER
  pi_session sid-x gen-x1 gen-x2
  pi_session sid-y gen-y1
  pi_session sid-z gen-z1
  gen_fixture gen-x2 DeepInfra deepseek/deepseek-v4.1-flash-20261101
  gen_fixture gen-y1 Alibaba qwen/qwen3
  gen_fixture gen-z1 Nope qwen/qwen3
  export OPENROUTER_API_KEY=sk-or-v1-SENTINELKEY123
}

@test "upstream: pi lead providers land under engines.pi.workers, key only on stdin" {
  upstream_setup
  run --separate-stderr bash "$SCRIPT"
  [ "$status" -eq 0 ]
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  run jq -r '.engines.pi.workers["feat/x"] | "\(.provider) \(.model) \(.pane_model) \(.response_id)"' "$cache"
  [ "$output" = "DeepInfra deepseek/deepseek-v4.1-flash-20261101 openrouter/deepseek/deepseek-v4.1-flash gen-x2" ]
  run jq -r '.engines.pi.workers["feat/x"].crew' "$cache"
  [ "$output" = "c1" ]
  run jq -r '.engines.pi.workers["feat/y"].provider' "$cache"
  [ "$output" = "Alibaba" ]
  run jq '.engines.pi.workers | has("feat/z")' "$cache"
  [ "$output" = "false" ]
  run jq '.engines.pi.workers["feat/x"].at | type' "$cache"
  [ "$output" = '"number"' ]
  run grep -c "gen_key_on_stdin=yes" "$STUB_LOG"
  [ "$output" = "2" ]
  run ! grep -q "gen_key_on_stdin=no" "$STUB_LOG"
  run ! grep -q SENTINELKEY123 "$STUB_LOG"
  run ! grep -q SENTINELKEY123 "$cache"
  run schema_json "$cache"
  [ "$status" -eq 0 ]
}

@test "upstream: a malformed responseId makes no request and warns" {
  upstream_setup
  pi_session sid-x 'gen-bad id/../x'
  run --separate-stderr bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$stderr" == *"feat/x"* ]]
  run ! grep -q "gen_url=.*bad" "$STUB_LOG"
  run jq '.engines.pi.workers | has("feat/x")' "$XDG_DATA_HOME/crew/engine-budget.json"
  [ "$output" = "false" ]
}

@test "upstream: a failed lookup keeps the previous entry" {
  upstream_setup
  mkdir -p "$XDG_DATA_HOME/crew"
  jq -n '{engines: {pi: {source: "openrouter_key", workers: {"feat/x": {provider: "Old", model: "m", pane_model: "p", response_id: "gen-x1", at: 5}}}}}' \
    >"$XDG_DATA_HOME/crew/engine-budget.json"
  SHIM_GEN_FAIL=1 run --separate-stderr bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$stderr" == *"pi upstream lookup failed for feat/x"* ]]
  grep -q "gen_url=https://openrouter.ai/api/v1/generation?id=gen-x2" "$STUB_LOG"
  run jq -c '.engines.pi.workers["feat/x"]' "$XDG_DATA_HOME/crew/engine-budget.json"
  [ "$output" = '{"provider":"Old","model":"m","pane_model":"p","response_id":"gen-x1","at":5}' ]
}

@test "upstream: --report --json carries engines.pi.workers" {
  upstream_setup
  run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  run bash "$SCRIPT" --report --json
  [ "$status" -eq 0 ]
  run jq -r '.engines.pi.workers["feat/x"].provider' <<<"$output"
  [ "$output" = "DeepInfra" ]
}

@test "upstream: no OpenRouter key makes no generation call and no workers" {
  upstream_setup
  unset OPENROUTER_API_KEY
  run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  run ! grep -q "gen_url=" "$STUB_LOG"
  run jq '.engines.pi | objects | has("workers")' "$XDG_DATA_HOME/crew/engine-budget.json"
  [ "$output" != "true" ]
}

@test "upstream: a failing crew roster warns once per crew and makes no request" {
  upstream_setup
  SHIM_CREW_ROSTER_FAIL=1 run --separate-stderr bash "$SCRIPT"
  [ "$status" -eq 0 ]
  run grep -c "c1" <<<"$stderr"
  [ "$output" = "1" ]
  run grep -c "crew_roster c1" "$STUB_LOG"
  [ "$output" = "1" ]
  run ! grep -q "gen_url=" "$STUB_LOG"
}

@test "upstream: an entry with the same newest response_id is not looked up again" {
  upstream_setup
  mkdir -p "$XDG_DATA_HOME/crew"
  jq -n '{engines: {pi: {source: "openrouter_key", workers: {"feat/x": {provider: "Old", model: "m", pane_model: "p", response_id: "gen-x2", at: 5}}}}}' \
    >"$XDG_DATA_HOME/crew/engine-budget.json"
  run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  run ! grep -q "gen_url=.*gen-x2" "$STUB_LOG"
  run jq -c '.engines.pi.workers["feat/x"]' "$XDG_DATA_HOME/crew/engine-budget.json"
  [ "$output" = '{"provider":"Old","model":"m","pane_model":"p","response_id":"gen-x2","at":5}' ]
}

@test "upstream: roster is read with --live, scoped to this host" {
  upstream_setup
  run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  grep -qx 'crew_argv roster --live c1' "$STUB_LOG"
}

@test "upstream: 9 leads make 8 requests and the map keeps the 64 newest" {
  or_key_fixture 10
  install_crew_stub
  wt="$BATS_TEST_TMPDIR/wt"
  mkdir -p "$wt" "$XDG_DATA_HOME/crew"
  local s=$'\x1f' i panes="" roster="" sep=""
  for i in 1 2 3 4 5 6 7 8 9; do
    panes+="${sep}c1${s}feat/n$i${s}lead${s}openrouter/qwen/qwen3${s}pi${s}$((200 + i))${s}${s}$wt"
    roster+="${sep}{\"branch\":\"feat/n$i\",\"engine_session\":\"sid-n$i\"}"
    sep=$'\n'
    pi_session "sid-n$i" "gen-n$i"
    gen_fixture "gen-n$i" Alibaba qwen/qwen3
  done
  SHIM_TMUX_CREW_PANES="$panes"
  SHIM_CREW_ROSTER="[${roster//$'\n'/,}]"
  export SHIM_TMUX_CREW_PANES SHIM_CREW_ROSTER
  export OPENROUTER_API_KEY=sk-or-v1-SENTINELKEY123
  jq -n '{engines: {pi: {source: "openrouter_key", workers: ([range(70)] | map({key: "old/\(.)", value: {provider: "P", model: "m", pane_model: "p", response_id: "gen-old\(.)", crew: "c0", at: (. + 1)}}) | from_entries)}}}' \
    >"$XDG_DATA_HOME/crew/engine-budget.json"
  run --separate-stderr bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [ "$(grep -c gen_url= "$STUB_LOG")" -eq 8 ]
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  run jq '.engines.pi.workers | length' "$cache"
  [ "$output" = "64" ]
  run jq '[.engines.pi.workers | keys[] | select(startswith("feat/n"))] | length' "$cache"
  [ "$output" = "8" ]
}

@test "refresh-budget writes engines.grok" {
  cursor_auth accessToken
  cursor_config
  cursor_individual_usage
  run bash "$SCRIPT"
  [ "$status" -eq 0 ]
  cache="$XDG_DATA_HOME/crew/engine-budget.json"
  run jq -e '.engines | has("grok") and (has("cursor") | not) and .grok != null' "$cache"
  [ "$status" -eq 0 ]
}

@test "refresh-budget report labels grok" {
  cursor_auth accessToken
  cursor_config
  cursor_individual_usage
  run --separate-stderr bash "$SCRIPT"
  [ "$status" -eq 0 ]
  [[ "$output" == *"grok: [pro] month 63.5% used"* ]]
  [[ "$output" != *"cursor:"* ]]
  run --separate-stderr bash "$SCRIPT" --report
  [ "$status" -eq 0 ]
  [[ "$output" == *"grok: [pro] month 63.5% used"* ]]
  [[ "$output" != *"cursor:"* ]]

  mkdir -p "$XDG_DATA_HOME/crew"
  SHIM_NOW=1700000000
  export SHIM_NOW
  cat >"$XDG_DATA_HOME/crew/engine-budget.json" <<EOF
{
  "fetched_at": "2026-01-01T00:00:00Z",
  "fetched_epoch": $SHIM_NOW,
  "engines": {
    "claude": null,
    "codex": null,
    "cursor": {
      "source": "usage_summary",
      "plan_type": "pro",
      "credits_cover": false,
      "unlimited": false,
      "windows": {"month": {"used_pct": 63.5, "resets_at": $((SHIM_NOW + 86400))}},
      "limit_reached": null
    },
    "pi": null
  }
}
EOF
  run --separate-stderr bash "$SCRIPT" --report
  [ "$status" -eq 0 ]
  [[ "$output" == *"grok: [pro] month 63.5% used"* ]]
  [[ "$output" != *"cursor:"* ]]
  run bash "$SCRIPT" --report --json
  [ "$status" -eq 0 ]
  run jq -e '.engines | has("grok") and (has("cursor") | not) and .grok != null' <<<"$output"
  [ "$status" -eq 0 ]
}

@test "old engines.cursor cache still gates" {
  local cache="$BATS_TEST_TMPDIR/old-cursor-budget.json" now
  now=$(date +%s)
  cat >"$cache" <<EOF
{
  "fetched_epoch": $now,
  "engines": {
    "cursor": {
      "source": "usage_summary",
      "windows": {"month": {"used_pct": 96, "resets_at": $((now + 86400))}},
      "limit_reached": {"reason": "plan usage at 100%", "resets_at": $((now + 86400))}
    }
  }
}
EOF
  # shellcheck disable=SC1091
  source "$BATS_TEST_DIRNAME/../adapters/core/budget-gate.sh"
  run _budget_windows "$cache" grok "$now"
  [ "$status" -eq 0 ]
  [[ "$output" == month$'\t'96$'\t'* ]]
  run _budget_limit "$cache" grok "$now"
  [ "$status" -eq 0 ]
  [[ "$output" == "plan usage at 100%"$'\t'* ]]
}

@test "grok limit_reached drops engine" {
  local cache="$BATS_TEST_TMPDIR/grok-limit-budget.json" now
  now=$(date +%s)
  cat >"$cache" <<EOF
{
  "fetched_epoch": $now,
  "engines": {
    "grok": {
      "source": "usage_summary",
      "windows": {"month": {"used_pct": 60, "resets_at": $((now + 86400))}},
      "limit_reached": {"reason": "plan usage at 100%", "resets_at": $((now + 86400))}
    }
  }
}
EOF
  # shellcheck disable=SC1091
  source "$BATS_TEST_DIRNAME/../adapters/core/budget-gate.sh"
  run _budget_limit "$cache" grok "$now"
  [ "$status" -eq 0 ]
  [[ "$output" == "plan usage at 100%"$'\t'* ]]
}
