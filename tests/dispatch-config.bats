bats_require_minimum_version 1.5.0 # `run --separate-stderr`

setup() {
  load helpers
  CONFIG="$BATS_TEST_DIRNAME/../adapters/core/dispatch-config.sh"
  DEFAULTS="$BATS_TEST_DIRNAME/../adapters/core/defaults.json"
  unset DISPATCH_ENGINES DISPATCH_GRANT_ROOTS DISPATCH_OPENROUTER_MONTHLY_USD DISPATCH_OPENROUTER_KEY_FILE DISPATCH_ANTHROPIC_ADMIN_KEY_FILE
  unset DISPATCH_PROFILE DISPATCH_REPO_TRACKERS DISPATCH_ORG_TRACKERS DISPATCH_ROSTER_AUTO_OPEN DISPATCH_DISPATCHER_MCP
  unset DISPATCH_DASH_PLACEMENT
  export XDG_CONFIG_HOME="$BATS_TEST_TMPDIR/config"
  USER_FILE="$XDG_CONFIG_HOME/dispatcher/settings.json"
  LOCKED_FILE="$BATS_TEST_TMPDIR/locked.json"
  unset DISPATCH_LOCKED_SETTINGS
}

# user_settings <json> — write the user layer.
user_settings() {
  mkdir -p "${USER_FILE%/*}"
  printf '%s\n' "$1" >"$USER_FILE"
}

# locked_settings <json> — write the locked layer and point the resolver at it.
locked_settings() {
  printf '%s\n' "$1" >"$LOCKED_FILE"
  export DISPATCH_LOCKED_SETTINGS="$LOCKED_FILE"
}

@test "no user, locked or env layer: output is defaults.json" {
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  [ -z "$stderr" ]
  [ "$(jq -S . <<<"$output")" = "$(jq -S . "$DEFAULTS")" ]
}

@test "user layer sets a key and leaves the base model map" {
  user_settings '{"engines":["claude"]}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.engines == ["claude"]' <<<"$output"
  [ "$(jq -S .modelMap <<<"$output")" = "$(jq -S .modelMap "$DEFAULTS")" ]
}

@test "objects merge deeply; arrays are replaced wholesale" {
  user_settings '{"modelMap":{"pi":{"deep":{"default":"x"},"standard":{"models":["y"]}}}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.modelMap.pi.deep.default == "x"' <<<"$output"
  [ "$(jq -c .modelMap.pi.deep.models <<<"$output")" = "$(jq -c .modelMap.pi.deep.models "$DEFAULTS")" ]
  jq -e '.modelMap.pi.standard.models == ["y"]' <<<"$output"
}

@test "locked layer overrides the user layer" {
  user_settings '{"engines":["claude"]}'
  locked_settings '{"engines":["codex"]}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.engines == ["codex"]' <<<"$output"
}

@test "env layer overrides every file layer" {
  user_settings '{"engines":["claude"],"openrouter":{"monthlyUsd":10}}'
  locked_settings '{"engines":["codex"],"grantRoots":["/l"],"openrouter":{"keyFile":"/lk"}}'
  DISPATCH_ENGINES="pi  claude" DISPATCH_GRANT_ROOTS="/a::/b" \
    DISPATCH_OPENROUTER_MONTHLY_USD=50 DISPATCH_OPENROUTER_KEY_FILE=/k \
    run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.engines == ["pi","claude"]' <<<"$output"
  jq -e '.grantRoots == ["/a","/b"]' <<<"$output"
  jq -e '.openrouter.monthlyUsd == "50"' <<<"$output"
  jq -e '.openrouter.keyFile == "/k"' <<<"$output"
}

@test "anthropic.adminKeyFile: env wins, user layer dropped with a warning, locked kept" {
  user_settings '{"anthropic":{"adminKeyFile":"/uk"}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.anthropic | has("adminKeyFile") | not' <<<"$output"
  [[ "$stderr" == *"ignoring anthropic.adminKeyFile from $USER_FILE"* ]]

  locked_settings '{"anthropic":{"adminKeyFile":"/lk"}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.anthropic.adminKeyFile == "/lk"' <<<"$output"
  [[ "$stderr" != *"$LOCKED_FILE"* ]]

  DISPATCH_ANTHROPIC_ADMIN_KEY_FILE=/ek run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.anthropic.adminKeyFile == "/ek"' <<<"$output"
}

@test "a non-string anthropic.adminKeyFile is refused" {
  locked_settings '{"anthropic":{"adminKeyFile":5}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *adminKeyFile* ]]
}

@test "an empty env var contributes nothing" {
  locked_settings '{"engines":["codex"]}'
  DISPATCH_ENGINES="" run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.engines == ["codex"]' <<<"$output"
}

@test "grantRoots and openrouter.keyFile are ignored from the user layer, kept from locked" {
  user_settings '{"grantRoots":["/u"],"openrouter":{"keyFile":"/uk","monthlyUsd":25}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e 'has("grantRoots") | not' <<<"$output"
  jq -e '.openrouter | has("keyFile") | not' <<<"$output"
  jq -e '.openrouter.monthlyUsd == 25' <<<"$output"
  [[ "$stderr" == *"ignoring grantRoots from $USER_FILE"* ]]
  [[ "$stderr" == *"ignoring openrouter.keyFile from $USER_FILE"* ]]

  locked_settings '{"grantRoots":["/l"],"openrouter":{"keyFile":"/lk"}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.grantRoots == ["/l"]' <<<"$output"
  jq -e '.openrouter.keyFile == "/lk"' <<<"$output"
  [[ "$stderr" != *"$LOCKED_FILE"* ]]
}

@test "anthropicCredits: a well-formed grant passes through unchanged, dates or datetimes" {
  local v
  for v in \
    '{"balance_usd":200,"expires":"2026-11-17","as_of":"2026-10-25"}' \
    '{"balance_usd":12.5,"expires":"2026-11-17T00:00:00Z","as_of":"2026-10-25T10:00:00.250Z"}' \
    '{"balance_usd":1,"expires":"2026-11-17T09:30+02:00","as_of":"2026-10-25T10:00"}'; do
    user_settings "{\"anthropicCredits\":$v}"
    run --separate-stderr "$CONFIG"
    [ "$status" -eq 0 ]
    [ -z "$stderr" ]
    [ "$(jq -cS .anthropicCredits <<<"$output")" = "$(jq -cS . <<<"$v")" ]
  done
}

@test "anthropicCredits: a malformed grant is dropped with a warning, never a crash (AC5)" {
  local v
  while IFS='|' read -r v why; do
    user_settings "{\"engines\":[\"pi\"],\"anthropicCredits\":$v}"
    run --separate-stderr "$CONFIG"
    [ "$status" -eq 0 ] || { echo "$v: status $status"; false; }
    jq -e 'has("anthropicCredits") | not' <<<"$output"
    jq -e '.engines == ["pi"]' <<<"$output"
    [[ "$stderr" == *"ignoring anthropicCredits from $USER_FILE (user layer): $why"* ]] || { echo "$v: $stderr"; false; }
  done <<'ROWS'
"200"|must be an object
null|must be an object
{"balance_usd":200,"expires":"2026-11-17"}|must have exactly the keys
{"balance_usd":200,"expires":"2026-11-17","as_of":"2026-10-25","note":"x"}|must have exactly the keys
{"balance_usd":0,"expires":"2026-11-17","as_of":"2026-10-25"}|balance_usd must be a positive number
{"balance_usd":"200","expires":"2026-11-17","as_of":"2026-10-25"}|balance_usd must be a positive number
{"balance_usd":200,"expires":"2026-02-30","as_of":"2026-01-25"}|expires must be an ISO-8601 date or datetime
{"balance_usd":200,"expires":"11/17/2026","as_of":"2026-10-25"}|expires must be an ISO-8601 date or datetime
{"balance_usd":200,"expires":"2026-11-17","as_of":"2026-10-25T25:00Z"}|as_of must be an ISO-8601 date or datetime
{"balance_usd":200,"expires":"2026-11-17","as_of":"2026-11-17"}|as_of must be before expires
{"balance_usd":200,"expires":"2026-11-17T01:00+02:00","as_of":"2026-11-17T00:00Z"}|as_of must be before expires
ROWS
}

@test "anthropicCredits: a locked grant, valid or not, owns the key, so a bad one leaves no grant" {
  user_settings '{"anthropicCredits":{"balance_usd":50,"expires":"2026-11-17","as_of":"2026-10-25"}}'
  locked_settings '{"anthropicCredits":{"balance_usd":-1,"expires":"2026-11-17","as_of":"2026-10-25"}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e 'has("anthropicCredits") | not' <<<"$output"
  [[ "$stderr" == *"ignoring anthropicCredits from $LOCKED_FILE (locked layer): balance_usd must be a positive number"* ]]
  [[ "$stderr" != *"$USER_FILE"* ]]
  # A larger, later user grant never stands in for an invalid locked one.
  user_settings '{"anthropicCredits":{"balance_usd":10000,"expires":"2030-01-01","as_of":"2026-10-01"}}'
  locked_settings '{"anthropicCredits":{"balance_usd":50,"expires":"2026-11-17","as_of":"2026-11-17"}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e 'has("anthropicCredits") | not' <<<"$output"
  [[ "$stderr" == *"(locked layer): as_of must be before expires"* ]]
  locked_settings '{"anthropicCredits":null}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e 'has("anthropicCredits") | not' <<<"$output"
  # A locked layer without the key leaves the user grant.
  locked_settings '{"profile":"work"}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.anthropicCredits.balance_usd == 10000' <<<"$output"
  locked_settings '{"anthropicCredits":{"balance_usd":75,"expires":"2026-12-01","as_of":"2026-10-30"}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  [ -z "$stderr" ]
  jq -e '.anthropicCredits == {"balance_usd":75,"expires":"2026-12-01","as_of":"2026-10-30"}' <<<"$output"
}

@test "--show-origin names the last layer holding each leaf" {
  user_settings '{"modelMap":{"pi":{"deep":{"default":"u"}}}}'
  locked_settings '{"openrouter":{"monthlyUsd":5}}'
  DISPATCH_ENGINES="claude pi" run --separate-stderr "$CONFIG" --show-origin
  [ "$status" -eq 0 ]
  jq -e '.modelMap.claude.deep.default == {"value":"opus","origin":"base"}' <<<"$output"
  jq -e '.modelMap.pi.deep.default == {"value":"u","origin":"user"}' <<<"$output"
  jq -e '.modelMap.pi.deep.models.origin == "base"' <<<"$output"
  jq -e '.modelMap.pi.deep.models.value | type == "array"' <<<"$output"
  jq -e '.openrouter.monthlyUsd == {"value":5,"origin":"locked"}' <<<"$output"
  jq -e '.engines == {"value":["claude","pi"],"origin":"env"}' <<<"$output"
}

@test "a malformed or non-object user file is refused, naming it" {
  user_settings '{'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"$USER_FILE"* ]]

  user_settings '[1]'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"$USER_FILE is not a JSON object"* ]]
}

@test "a missing locked settings file is refused, naming it" {
  export DISPATCH_LOCKED_SETTINGS="$BATS_TEST_TMPDIR/nope.json"
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"$BATS_TEST_TMPDIR/nope.json"* ]]
}

@test "merged settings are validated, naming the key" {
  locked_settings '{"grantRoots":["/a:b"]}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *grantRoots* ]]

  unset DISPATCH_LOCKED_SETTINGS
  user_settings '{"engines":"claude"}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *engines* ]]
}

@test "an unknown argument exits 2 with a usage line" {
  run --separate-stderr "$CONFIG" --bogus
  [ "$status" -eq 2 ]
  [[ "$stderr" == *usage:* ]]
}

@test "engines must be a non-empty array of strings" {
  user_settings '{"engines":[]}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *engines* ]]
}

@test "workerDeniedMcpServers must be an array of MCP server names" {
  for bad in '"x"' '[1]' '["a/b"]' '["a b"]' '[""]'; do
    user_settings "{\"workerDeniedMcpServers\":$bad}"
    run --separate-stderr "$CONFIG"
    [ "$status" -eq 1 ]
    [[ "$stderr" == *"workerDeniedMcpServers must be an array of MCP server names"* ]]
  done
}

@test "workerDeniedMcpServers defaults to the interactive browser MCP servers and takes an override" {
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.workerDeniedMcpServers == ["plugin_hm_playwright", "plugin_hm_firefox-devtools"]' <<<"$output"
  user_settings '{"workerDeniedMcpServers":["my_browser"]}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.workerDeniedMcpServers == ["my_browser"]' <<<"$output"
}

@test "dispatcherChrome defaults to false and takes a boolean from the user layer" {
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.dispatcherChrome == false' <<<"$output"
  user_settings '{"dispatcherChrome":true}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.dispatcherChrome == true' <<<"$output"
}

@test "dispatcherChrome must be a boolean" {
  for bad in '"yes"' '1'; do
    user_settings "{\"dispatcherChrome\":$bad}"
    run --separate-stderr "$CONFIG"
    [ "$status" -eq 1 ]
    [[ "$stderr" == *"dispatcherChrome must be a boolean"* ]]
  done
}

@test "freshSeams defaults to false and takes a boolean from the user layer" {
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.freshSeams == false' <<<"$output"
  user_settings '{"freshSeams":true}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.freshSeams == true' <<<"$output"
}

@test "freshSeams must be a boolean" {
  for bad in '"yes"' '1'; do
    user_settings "{\"freshSeams\":$bad}"
    run --separate-stderr "$CONFIG"
    [ "$status" -eq 1 ]
    [[ "$stderr" == *"freshSeams must be a boolean"* ]]
  done
}

@test "handoffWarnTokens defaults to 300000 and takes a positive integer from the user layer" {
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.handoffWarnTokens == 300000' <<<"$output"
  user_settings '{"handoffWarnTokens":500000}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.handoffWarnTokens == 500000' <<<"$output"
}

@test "handoffWarnTokens must be a positive integer" {
  for bad in '"350k"' '0' '-1' '1.5' 'true'; do
    user_settings "{\"handoffWarnTokens\":$bad}"
    run --separate-stderr "$CONFIG"
    [ "$status" -eq 1 ]
    [[ "$stderr" == *"handoffWarnTokens must be a positive integer"* ]]
  done
}

@test "crewLayout defaults to 2 and takes 1 or 2 from the user layer" {
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.crewLayout == 2' <<<"$output"
  user_settings '{"crewLayout":2}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.crewLayout == 2' <<<"$output"
  user_settings '{"crewLayout":1}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.crewLayout == 1' <<<"$output"
}

@test "crewLayout must be 1 or 2" {
  for bad in '3' '"2"' 'true' '2.0' '1.0'; do
    user_settings "{\"crewLayout\":$bad}"
    run --separate-stderr "$CONFIG"
    [ "$status" -eq 1 ]
    [[ "$stderr" == *"crewLayout must be 1 or 2"* ]]
  done
}

@test "crewLayout accepts 1 and 2" {
  for good in 1 2; do
    user_settings "{\"crewLayout\":$good}"
    run --separate-stderr "$CONFIG"
    [ "$status" -eq 0 ]
    jq -e ".crewLayout == $good" <<<"$output"
  done
}

@test "dashTailscale defaults to false and takes a boolean from the user layer" {
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.dashTailscale == false' <<<"$output"
  user_settings '{"dashTailscale":true}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.dashTailscale == true' <<<"$output"
}

@test "dashTailscale must be a boolean" {
  user_settings '{"dashTailscale":"yes"}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"dashTailscale must be a boolean"* ]]
}

@test "dispatcherMcp defaults to empty and merges per lowercased key across layers" {
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.dispatcherMcp == {}' <<<"$output"
  user_settings '{"dispatcherMcp":{"Factify-Inc":["claudeai"],"noamsto/dispatcher":["analytics"]}}'
  locked_settings '{"dispatcherMcp":{"factify-inc":["analytics"]}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.dispatcherMcp == {"factify-inc":["analytics"],"noamsto/dispatcher":["analytics"]}' <<<"$output"
}

@test "DISPATCH_DISPATCHER_MCP parses key=list pairs, an empty list included" {
  user_settings '{"dispatcherMcp":{"factify-inc":["claudeai"]}}'
  DISPATCH_DISPATCHER_MCP=$'Factify-Inc/Mono=claudeai,,analytics\n factify-inc= a/b=x a/b=analytics' run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.dispatcherMcp == {"factify-inc/mono":["claudeai","analytics"],"factify-inc":[],"a/b":["analytics"]}' <<<"$output"
  DISPATCH_DISPATCHER_MCP='A/B=claudeai' run --separate-stderr "$CONFIG" --show-origin
  [ "$status" -eq 0 ]
  jq -e '.dispatcherMcp["a/b"] == {"value":["claudeai"],"origin":"env"} and .dispatcherMcp["factify-inc"].origin == "user"' <<<"$output"
}

@test "dispatcherMcp refuses an unknown opt-in, a non-array, a bad key and a bare env entry" {
  local bad
  for bad in '{"a/b":["nosuch"]}' '{"a/b":"claudeai"}' '{"a b":["claudeai"]}' '{"a/b/c":[]}' '["claudeai"]'; do
    user_settings "{\"dispatcherMcp\":$bad}"
    run --separate-stderr "$CONFIG"
    [ "$status" -eq 1 ]
    [[ "$stderr" == *"dispatcherMcp must be an object keyed owner/repo or org"* ]]
  done
  rm -f "$USER_FILE"
  DISPATCH_DISPATCHER_MCP='factify-inc' run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"dispatcherMcp must be an object keyed owner/repo or org"* ]]
}

@test "2309: superAgent.mcp takes the dispatcherMcp words and refuses anything else, naming the key" {
  user_settings '{"superAgent":{"mcp":["claudeai","analytics","sentry"]}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.superAgent.mcp == ["claudeai", "analytics", "sentry"]' <<<"$output"
  user_settings '{"superAgent":{"mcp":["claudeai","nosuch"]}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *'superAgent.mcp names unknown "nosuch" (valid: claudeai, analytics, '* ]]
  user_settings '{"superAgent":{"mcp":"claudeai"}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"superAgent.mcp must be an array of claudeai, analytics or an mcpServers name"* ]]
}

# #1304: the mcpServers catalog. dispatcherMcp names a catalog entry the same
# way it names claudeai or analytics.
@test "mcpServers ships a default catalog that dispatcherMcp can name" {
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.mcpServers | keys == ["elevenlabs", "posthog", "sentry"]' <<<"$output"
  jq -e '.mcpServers.sentry == {"url": "https://mcp.sentry.dev/mcp", "description": "Sentry issues, events and releases"}' <<<"$output"
  user_settings '{"dispatcherMcp":{"noamsto/toddl":["sentry","posthog"],"factify-inc":["claudeai","analytics","grafana"]},"mcpServers":{"grafana":{"url":"https://mcp.grafana.example/mcp","headers":{"Authorization":"Bearer ${GRAFANA_TOKEN}","X-Org":"${GRAFANA_ORG}","X-Key":"!pass show grafana"}}}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.dispatcherMcp["noamsto/toddl"] == ["sentry", "posthog"]' <<<"$output"
  jq -e '.mcpServers | keys == ["elevenlabs", "grafana", "posthog", "sentry"]' <<<"$output"
  jq -e '.mcpServers.grafana.headers.Authorization == "Bearer ${GRAFANA_TOKEN}"' <<<"$output"
  # A later layer refines one field of a default entry.
  locked_settings '{"mcpServers":{"sentry":{"url":"https://sentry.example/mcp"}}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.mcpServers.sentry == {"url": "https://sentry.example/mcp", "description": "Sentry issues, events and releases"}' <<<"$output"
  DISPATCH_DISPATCHER_MCP='A/B=sentry,claudeai' run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.dispatcherMcp["a/b"] == ["sentry", "claudeai"]' <<<"$output"
}

@test "dispatcherMcp refuses an unknown catalog name, naming the key and the valid names" {
  user_settings '{"dispatcherMcp":{"noamsto/toddl":["sentry","nosuch"]}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *'"noamsto/toddl" names unknown "nosuch" (valid: claudeai, analytics, elevenlabs, posthog, sentry)'* ]]
  rm -f "$USER_FILE"
  DISPATCH_DISPATCHER_MCP='a/b=sentry,linear' run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *'"a/b" names unknown "linear"'* ]]
}

@test "mcpServers refuses an invalid entry or a literal header value" {
  local row bad want
  begin_rows
  while IFS='|' read -r row bad want; do
    [ -n "$row" ] || continue
    keep_row "$row" mcp_server_refused_row "$bad" "$want"
  done <<'ROWS'
not-object|"x"|mcpServers must be an object
bad-name|{"a b":{"url":"https://a.example/mcp"}}|mcpServers.a b must be a name of letters
reserved|{"claudeai":{"url":"https://a.example/mcp"}}|mcpServers.claudeai must be a name other than claudeai or analytics
dash-underscore|{"my-x":{"url":"https://a.example/mcp"},"my_x":{"url":"https://b.example/mcp"}}|mcpServers.my_x must be a name distinct from "my-x"
entry-not-object|{"a":"https://a.example/mcp"}|mcpServers.a must be an object
no-url|{"a":{"description":"x"}}|mcpServers.a.url must be an https URL
http-url|{"a":{"url":"http://a.example/mcp"}}|mcpServers.a.url must be an https URL
quote-url|{"a":{"url":"https://a.example/\"x"}}|mcpServers.a.url must be an https URL
stdio|{"a":{"url":"https://a.example/mcp","command":"npx"}}|mcpServers.a.command must be one of url, description, headers
control-description|{"a":{"url":"https://a.example/mcp","description":"x\ny"}}|mcpServers.a.description must be a string
headers-not-object|{"a":{"url":"https://a.example/mcp","headers":["x"]}}|mcpServers.a.headers must be an object
bad-header-name|{"a":{"url":"https://a.example/mcp","headers":{"X Key":"${K}"}}}|mcpServers.a.headers.X Key must be a header name
literal-bearer|{"a":{"url":"https://a.example/mcp","headers":{"Authorization":"Bearer sk-live-abc123"}}}|mcpServers.a.headers.Authorization must be an env reference
literal-key|{"a":{"url":"https://a.example/mcp","headers":{"X-Api-Key":"abc123"}}}|mcpServers.a.headers.X-Api-Key must be an env reference
env-with-literal|{"a":{"url":"https://a.example/mcp","headers":{"X-Api-Key":"sk-${K}"}}}|mcpServers.a.headers.X-Api-Key must be an env reference
bare-bang|{"a":{"url":"https://a.example/mcp","headers":{"X-Api-Key":"!"}}}|mcpServers.a.headers.X-Api-Key must be an env reference
ROWS
  finish_rows 16
}

mcp_server_refused_row() { # catalog-json want
  user_settings "{\"mcpServers\":$1}"
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"$2"* ]]
}

@test "openrouter must be an object" {
  user_settings '{"openrouter":"x"}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *openrouter* ]]
}

@test "a non-object locked openrouter is refused" {
  locked_settings '{"openrouter":[]}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *openrouter* ]]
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


# Each row overwrites the user settings file (user_settings truncates it).
# These rows do not touch STUB_DIR or PATH.
shape_refuse_row() { # json fragment
  local fragment=$2
  fragment=${fragment//@USER_FILE@/$USER_FILE}
  user_settings "$1"
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"$fragment"* ]]
}

shape_accept_row() { # json jq1 jq2
  user_settings "$1"
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e "$2" <<<"$output"
  jq -e "$3" <<<"$output"
}

localmodels_refuse_row() { # json fragment
  user_settings "$1"
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *localModels* ]]
  [[ "$stderr" == *"$2"* ]]
}

tracker_row() { # env jq
  DISPATCH_REPO_TRACKERS="$1" run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e "$2" <<<"$output"
}

# F22: malformed modelMap and paceDowngrades values, each refused with status 1
# and a path fragment. The first row of each group names the user layer.
@test "a malformed modelMap or paceDowngrades value is refused" {
  begin_rows
  local row json fragment
  while IFS='|' read -r row json fragment; do
    [ -n "$row" ] || continue
    keep_row "$row" shape_refuse_row "$json" "$fragment"
  done <<'ROWS'
models-type|{"modelMap":{"claude":{"deep":{"models":"x"}}}}|@USER_FILE@ (user layer): modelMap.claude.deep.models must be an array of strings
default-type|{"modelMap":{"claude":{"deep":{"default":1}}}}|modelMap.claude.deep.default must be a string
map-object|{"modelMap":{"claude":"x"}}|modelMap.claude must be an object
pace-array|{"paceDowngrades":{"claude":{"models":["opus"],"to":"sonnet"}}}|@USER_FILE@ (user layer): paceDowngrades.claude must be an array
pace-to|{"paceDowngrades":{"claude":[{"models":["opus"]}]}}|paceDowngrades.claude[0].to must be a string
pace-models|{"paceDowngrades":{"claude":[{"models":"opus","to":"sonnet"}]}}|paceDowngrades.claude[0].models must be an array of strings
ROWS
  finish_rows 6
}

@test "a malformed escalation rule is refused, naming the locked layer and the path" {
  locked_settings '{"escalation":{"claude":{"deep":[{"failed":["sonnet"],"baseline":"sonnet","inRow":["opus"],"outOfRow":["fable"]}]}}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"$LOCKED_FILE (locked layer): escalation.claude.deep[0] must be exactly one of inRow or outOfRow"* ]]

  locked_settings '{"escalation":{"claude":{"deep":[{"failed":"sonnet","baseline":"sonnet","inRow":["opus"]}]}}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"escalation.claude.deep[0].failed must be an array of strings"* ]]
}

# P4 (#1381): a ladder item may name a class (@cheap|@standard|@premium,
# optionally :<glob>), a paceDowngrades target a bare class; anything else
# after @ is refused at load instead of silently matching nothing.
@test "ladder class items are validated: a bad class or a qualified target is refused" {
  begin_rows
  local row json fragment
  while IFS='|' read -r row json fragment; do
    [ -n "$row" ] || continue
    keep_row "$row" shape_refuse_row "$json" "$fragment"
  done <<'ROWS'
pace-class-typo|{"paceDowngrades":{"codex":[{"models":["gpt-5.6-sol","@premum"],"to":"gpt-5.6-terra"}]}}|@USER_FILE@ (user layer): paceDowngrades.codex[0].models[1] must be a glob, @cheap, @standard, @premium or @<class>:<glob>
pace-empty-glob|{"paceDowngrades":{"codex":[{"models":["@premium:"],"to":"gpt-5.6-terra"}]}}|paceDowngrades.codex[0].models[0] must be a glob, @cheap, @standard, @premium or @<class>:<glob>
pace-to-glob|{"paceDowngrades":{"codex":[{"models":["@premium"],"to":"@standard:gpt-*"}]}}|paceDowngrades.codex[0].to must be a model id, @cheap, @standard or @premium
esc-inrow|{"escalation":{"claude":{"deep":[{"failed":["sonnet"],"baseline":"sonnet","inRow":["@frontier"]}]}}}|escalation.claude.deep[0].inRow[0] must be a glob, @cheap, @standard, @premium or @<class>:<glob>
esc-failed|{"escalation":{"claude":{"deep":[{"failed":["@"],"baseline":"sonnet","inRow":["opus"]}]}}}|escalation.claude.deep[0].failed[0] must be a glob, @cheap, @standard, @premium or @<class>:<glob>
esc-outofrow|{"escalation":{"codex":{"standard":[{"failed":["gpt-5.6-terra"],"baseline":"terra","outOfRow":["gpt-5.6-sol","@premium"]}]}}}|escalation.codex.standard[0].outOfRow[1] must be an exact model id (outOfRow widens what the tier gate admits, so it takes no class)
ROWS
  finish_rows 6

  user_settings '{"paceDowngrades":{"codex":[{"models":["@premium","@premium:gpt-*-sol"],"to":"@standard"}]},"escalation":{"claude":{"deep":[{"failed":["@standard"],"baseline":"sonnet","inRow":["@premium","@premium:claude-opus-*"]}]}}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.paceDowngrades.codex[0].to == "@standard" and .escalation.claude.deep[0].inRow == ["@premium", "@premium:claude-opus-*"]' <<<"$output"
}

@test "a malformed burnClasses table is refused, naming the layer and the path" {
  user_settings '{"burnClasses":{"claude":{"model":"opus"}}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"$USER_FILE (user layer): burnClasses must be an array"* ]]

  user_settings '{"burnClasses":[{"class":"premium","weight":4}]}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"burnClasses[0].match must be a string"* ]]

  user_settings '{"burnClasses":[{"match":"*opus*","class":"premium"}]}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"burnClasses[0].weight must be a number"* ]]

  user_settings '{"burnClasses":[{"match":"*opus*","class":"premium","weight":4,"byEffort":{"default":{"class":"premium","weight":4}}}]}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"burnClasses[0] must be exactly one of class or byEffort"* ]]

  user_settings '{"burnClasses":[{"match":"*opus*","byEffort":{"high":{"class":"premium","weight":4}}}]}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"burnClasses[0].byEffort must be a default entry"* ]]

  user_settings '{"burnClasses":[{"match":"*opus*","byEffort":{"default":{"class":"premium","weight":"4"}}}]}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"burnClasses[0].byEffort.default.weight must be a number"* ]]
}

@test "a malformed orchestratorDefaults is refused, naming the layer and the path" {
  user_settings '{"orchestratorDefaults":"x"}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"$USER_FILE (user layer): orchestratorDefaults must be an object"* ]]

  user_settings '{"orchestratorDefaults":{"claude":"opus"}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"orchestratorDefaults.claude must be an object"* ]]

  user_settings '{"orchestratorDefaults":{"claude":{"effort":"high"}}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"orchestratorDefaults.claude.model must be a string"* ]]

  user_settings '{"orchestratorDefaults":{"claude":{"model":"opus","effort":1}}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"orchestratorDefaults.claude.effort must be a string"* ]]

  user_settings '{"orchestratorDefaults":{"claude":{"model":"opus","autoCompact":"lots"}}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"orchestratorDefaults.claude.autoCompact must be a positive integer"* ]]

  user_settings '{"orchestratorDefaults":{"claude":{"model":"opus","autoCompact":0}}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"orchestratorDefaults.claude.autoCompact must be a positive integer"* ]]
}

# F23: a well-shaped partial layer is accepted. The burnClasses row overrides
# only the model; the base effort survives the deep merge.
@test "a well-shaped partial layer is accepted" {
  begin_rows
  local row json jq1 jq2
  while IFS='|' read -r row json jq1 jq2; do
    [ -n "$row" ] || continue
    keep_row "$row" shape_accept_row "$json" "$jq1" "$jq2"
  done <<'ROWS'
burn-orch|{"burnClasses":[{"match":"*opus*","byEffort":{"low":{"class":"standard","weight":2},"default":{"class":"premium","weight":4}}}],"orchestratorDefaults":{"pi":{"model":"openrouter/deepseek/deepseek-v4-flash"}}}|.orchestratorDefaults.pi.model == "openrouter/deepseek/deepseek-v4-flash"|.orchestratorDefaults.pi.effort == "high"
map-pace|{"modelMap":{"cursor":{"deep":{"regex":["^x$"]}}},"escalation":{"claude":{"deep":[{"failed":["sonnet"],"baseline":"sonnet","inRow":["opus"]}]}},"paceDowngrades":{"claude":[{"models":["opus"],"to":"sonnet"}]}}|.modelMap.grok.deep.regex == ["^x$"]|.paceDowngrades.claude == [{"models":["opus"],"to":"sonnet"}]
orch-ac|{"orchestratorDefaults":{"claude":{"model":"opus","autoCompact":250000}}}|.orchestratorDefaults.claude.autoCompact == 250000|.orchestratorDefaults.claude.effort == "high"
ROWS
  finish_rows 3
}

@test "a malformed base defaults file is refused, naming the base layer" {
  local bad="$BATS_TEST_TMPDIR/bad-defaults.json"
  printf '%s\n' '{"modelMap":{"claude":{"deep":{"models":"x"}}}}' >"$bad"
  local baked="$BATS_TEST_TMPDIR/baked-bad-defaults.sh"
  sed -e "s|@lockedSettings@|$BATS_TEST_TMPDIR/nope.json|" -e "s|@defaultsJson@|$bad|" "$CONFIG" >"$baked"
  chmod +x "$baked"
  run --separate-stderr "$baked"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"$bad (base layer): modelMap.claude.deep.models must be an array of strings"* ]]
}

@test "a jq failure during shape validation fails closed, naming the layer" {
  local shim="$BATS_TEST_TMPDIR/bin"
  mkdir -p "$shim"
  local real_jq="$(command -v jq)"
  cat >"$shim/jq" <<EOF
#!/usr/bin/env bash
for a in "\$@"; do
  case "\$a" in *modelMap*) echo "jq: validation query failed" >&2; exit 3 ;; esac
done
exec "$real_jq" "\$@"
EOF
  chmod +x "$shim/jq"
  PATH="$shim:$PATH" run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"(base layer): could not validate the modelMap / escalation / paceDowngrades / burnClasses / orchestratorDefaults / rosterDiagram shapes"* ]]
}

@test "a whitespace-only DISPATCH_ENGINES contributes no engines layer" {
  DISPATCH_ENGINES=" " run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  [ "$(jq -c .engines <<<"$output")" = "$(jq -c .engines "$DEFAULTS")" ]
}

@test "a blank engine name in the user or locked layer is refused, naming that layer's file" {
  user_settings '{"engines":[""]}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"$USER_FILE sets a blank engine name in engines"* ]]

  unset DISPATCH_LOCKED_SETTINGS
  user_settings '{"engines":["claude"]}'
  locked_settings '{"engines":["claude"," "]}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"$LOCKED_FILE sets a blank engine name in engines"* ]]
}

@test "DISPATCH_PROFILE sets profile" {
  DISPATCH_PROFILE=work run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.profile == "work"' <<<"$output"

  DISPATCH_PROFILE=work run --separate-stderr "$CONFIG" --show-origin
  [ "$status" -eq 0 ]
  jq -e '.profile == {"value":"work","origin":"env"}' <<<"$output"
}

@test "fleetBudget defaults to 8; DISPATCH_FLEET_BUDGET and the user layer override it" {
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.fleetBudget == 8' <<<"$output"

  DISPATCH_FLEET_BUDGET=0 run --separate-stderr "$CONFIG" --show-origin
  [ "$status" -eq 0 ]
  jq -e '.fleetBudget == {"value":0,"origin":"env"}' <<<"$output"

  user_settings '{"fleetBudget":12}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.fleetBudget == 12' <<<"$output"
}

@test "a fleetBudget that is not a non-negative integer is refused" {
  DISPATCH_FLEET_BUDGET=lots run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"fleetBudget must be a non-negative integer (merged settings)"* ]]

  user_settings '{"fleetBudget":-1}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"fleetBudget must be a non-negative integer"* ]]
}

@test "budgetCeilingPct defaults to empty and the user layer sets engine and agy pool ceilings" {
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.budgetCeilingPct == {}' <<<"$output"

  user_settings '{"budgetCeilingPct":{"cursor":40,"agy:gemini":50}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.budgetCeilingPct == {"grok":40,"agy:gemini":50}' <<<"$output"
}

@test "a budgetCeilingPct with an unknown engine or a percent outside 1..100 is refused" {
  user_settings '{"budgetCeilingPct":{"bogus":40}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"budgetCeilingPct must be"* ]]

  user_settings '{"budgetCeilingPct":{"cursor":101}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"budgetCeilingPct must be"* ]]
}

@test "fleetBackfillAfter defaults to 1200 and fleetHeadTimeout to 900; the user layer overrides them" {
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.fleetBackfillAfter == 1200' <<<"$output"
  jq -e '.fleetHeadTimeout == 900' <<<"$output"

  user_settings '{"fleetBackfillAfter":600,"fleetHeadTimeout":300}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.fleetBackfillAfter == 600' <<<"$output"
  jq -e '.fleetHeadTimeout == 300' <<<"$output"
}

@test "a negative or fractional fleetBackfillAfter or fleetHeadTimeout is refused" {
  for key in fleetBackfillAfter fleetHeadTimeout; do
    for bad in -1 2.5; do
      user_settings "{\"$key\":$bad}"
      run --separate-stderr "$CONFIG"
      [ "$status" -eq 1 ]
      [[ "$stderr" == *"$key must be a non-negative integer"* ]]
    done
  done
}

@test "cleanup defaults to auto on, a 14 d grace and a 365 d archive; the user layer overrides them" {
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.cleanup == {"auto": true, "autoAfterDays": 14, "archiveDays": 365}' <<<"$output"

  user_settings '{"cleanup":{"auto":false,"autoAfterDays":3,"archiveDays":0}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.cleanup == {"auto": false, "autoAfterDays": 3, "archiveDays": 0}' <<<"$output"
}

@test "a bad cleanup.auto, autoAfterDays or archiveDays is refused" {
  user_settings '{"cleanup":{"auto":"yes"}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -ne 0 ]
  [[ "$stderr" == *"cleanup.auto must be a boolean"* ]]
  for bad in 0 -1 1.5 '"7"'; do
    user_settings "{\"cleanup\":{\"autoAfterDays\":$bad}}"
    run --separate-stderr "$CONFIG"
    [ "$status" -ne 0 ]
    [[ "$stderr" == *"cleanup.autoAfterDays must be a positive integer (days)"* ]]
  done
  for bad in -1 1.5 '"7"'; do
    user_settings "{\"cleanup\":{\"archiveDays\":$bad}}"
    run --separate-stderr "$CONFIG"
    [ "$status" -ne 0 ]
    [[ "$stderr" == *"cleanup.archiveDays must be a non-negative integer (days)"* ]]
  done
}

@test "policy.defaults resolves to follow-ups, and the user layer replaces it" {
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.policy == {"defaults": ["follow-ups"]}' <<<"$output"

  user_settings '{"policy":{"defaults":["merge-on-green"]}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.policy.defaults == ["merge-on-green"]' <<<"$output"
}

@test "a bad policy.defaults is refused" {
  for bad in '"merge-on-green"' '["merge-on-green",1]' '["Bad Name"]' '[""]' '["merge-on-green\n"]'; do
    user_settings "{\"policy\":{\"defaults\":$bad}}"
    run --separate-stderr "$CONFIG"
    [ "$status" -eq 1 ]
    [[ "$stderr" == *"policy.defaults must be an array of preset names"* ]]
  done
}

@test "set and unset refuse policy and policy.* and leave the user file untouched" {
  user_settings '{"dispatcherAgent":"pi"}'
  before=$(cat "$USER_FILE")
  msg="dispatch-config: policy.* changes what agents may do; edit $USER_FILE yourself, or set programs.dispatcher.policy.defaults"
  for args in 'set policy.defaults ["merge-on-green"]' 'set policy {}' 'set policy x' 'unset policy.defaults' 'unset policy'; do
    # shellcheck disable=SC2086
    run --separate-stderr "$CONFIG" $args
    [ "$status" -eq 1 ]
    [ "$stderr" = "$msg" ]
    [ "$(cat "$USER_FILE")" = "$before" ]
  done
}


@test "repos is ignored from the user layer with a warning, kept from locked" {
  user_settings '{"repos":{"/r/widget":{"slug":"evil/widget","push_url":"git@evil.example:widget.git"}}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e 'has("repos") | not' <<<"$output"
  [ "$stderr" = "dispatch-config: ignoring repos from $USER_FILE — it is honoured only from the locked settings" ]

  locked_settings '{"repos":{"/r/widget":{"slug":"acme/widget","push_url":"git@github.com:acme/widget.git"}}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e --arg p /r/widget 'getpath(["repos", $p]) == {"slug": "acme/widget", "push_url": "git@github.com:acme/widget.git"}' <<<"$output"
  [[ "$stderr" == *"ignoring repos from $USER_FILE"* ]]
  [[ "$stderr" != *"$LOCKED_FILE"* ]]
}

@test "set and unset refuse repos and repos.* and leave the user file untouched" {
  user_settings '{"dispatcherAgent":"pi"}'
  before=$(cat "$USER_FILE")
  msg="dispatch-config: repos.* is the trusted push scope, honoured only from the locked settings; set programs.dispatcher.repos"
  for args in 'set repos.x {}' 'set repos {}' 'set repos.x.slug acme/widget' 'unset repos.x' 'unset repos'; do
    # shellcheck disable=SC2086
    run --separate-stderr "$CONFIG" $args
    [ "$status" -eq 1 ]
    [ "$stderr" = "$msg" ]
    [ "$(cat "$USER_FILE")" = "$before" ]
  done
}

@test "a locked repos entry of the wrong shape is refused" {
  while IFS='|' read -r json want; do
    locked_settings "$json"
    run --separate-stderr "$CONFIG"
    [ "$status" -eq 1 ]
    [[ "$stderr" == *"$want"* ]]
  done <<'ROWS'
{"repos":[]}|repos must be an object
{"repos":{"r/widget":{"slug":"a/b","push_url":"u"}}}|repos.r/widget must be keyed by a normalized absolute path
{"repos":{"/r/widget/":{"slug":"a/b","push_url":"u"}}}|repos./r/widget/ must be keyed by a normalized absolute path
{"repos":{"/r/./widget":{"slug":"a/b","push_url":"u"}}}|repos./r/./widget must be keyed by a normalized absolute path
{"repos":{"/r/widget":"a/b"}}|repos./r/widget must be an object
{"repos":{"/r/widget":{"slug":"widget","push_url":"u"}}}|repos./r/widget.slug must be an owner/repo string
{"repos":{"/r/widget":{"slug":"a/b"}}}|repos./r/widget.push_url must be a URL string of printable ASCII
{"repos":{"/r/widget":{"slug":"a/b","push_url":"-u"}}}|repos./r/widget.push_url must be a URL string of printable ASCII
{"repos":{"/r/widget":{"slug":"a/b","push_url":"u v"}}}|repos./r/widget.push_url must be a URL string of printable ASCII
{"repos":{"/r/widget":{"slug":"a/b","push_url":"u\n"}}}|repos./r/widget.push_url must be a URL string of printable ASCII
{"repos":{"/r/widget":{"slug":"a/b\n","push_url":"u"}}}|repos./r/widget.slug must be an owner/repo string
{"repos":{"/r/widget":{"slug":"a/b","push_url":"u","base":"main"}}}|repos./r/widget.base must be one of slug, push_url
ROWS
}
@test "crewGc defaults to a 7 d grace and no prune; the user layer overrides them" {
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.crewGc == {"graceDays": 7, "pruneDays": 0}' <<<"$output"

  user_settings '{"crewGc":{"graceDays":3,"pruneDays":30}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.crewGc == {"graceDays": 3, "pruneDays": 30}' <<<"$output"
}

@test "a bad crewGc.graceDays or pruneDays is refused" {
  for bad in 0 -1 1.5 36501 '"7"'; do
    user_settings "{\"crewGc\":{\"graceDays\":$bad}}"
    run --separate-stderr "$CONFIG"
    [ "$status" -ne 0 ]
    [[ "$stderr" == *"crewGc.graceDays must be a positive integer (days, at most 36500)"* ]]
  done
  for bad in -1 1.5 36501 '"7"'; do
    user_settings "{\"crewGc\":{\"pruneDays\":$bad}}"
    run --separate-stderr "$CONFIG"
    [ "$status" -ne 0 ]
    [[ "$stderr" == *"crewGc.pruneDays must be a non-negative integer (days, at most 36500)"* ]]
  done
}

@test "pi.workerTools defaults to the worker tool list with codemode; the user layer overrides it" {
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.pi.workerTools == ["read","bash","edit","write","grep","find","ls","codemode"]' <<<"$output"

  user_settings '{"pi":{"workerTools":["read","bash"]}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.pi.workerTools == ["read","bash"]' <<<"$output"
}

@test "a bad pi.workerTools is refused" {
  for bad in '"read"' '[1]' '[""]' '[]' null; do
    user_settings "{\"pi\":{\"workerTools\":$bad}}"
    run --separate-stderr "$CONFIG"
    [ "$status" -ne 0 ]
    [[ "$stderr" == *"pi.workerTools must be a non-empty array of non-empty strings"* ]]
  done
}

@test "overseer defaults to no auto relaunch and a 4 h digest; the user layer overrides them" {
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.overseer == {"autoRelaunch": false, "autoStart": false, "acceptTrust": false, "digestEvery": 14400}' <<<"$output"

  user_settings '{"overseer":{"autoRelaunch":true,"autoStart":true,"acceptTrust":true,"digestEvery":600}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.overseer == {"autoRelaunch": true, "autoStart": true, "acceptTrust": true, "digestEvery": 600}' <<<"$output"
}

@test "a non-boolean overseer.autoRelaunch, autoStart or acceptTrust, or a non-positive overseer.digestEvery is refused" {
  user_settings '{"overseer":{"autoRelaunch":"yes"}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"overseer.autoRelaunch must be a boolean"* ]]
  for key in autoStart acceptTrust; do
    user_settings "{\"overseer\":{\"$key\":\"yes\"}}"
    run --separate-stderr "$CONFIG"
    [ "$status" -eq 1 ]
    [[ "$stderr" == *"overseer.$key must be a boolean"* ]]
  done
  for bad in 0 -5 2.5 '"x"'; do
    user_settings "{\"overseer\":{\"digestEvery\":$bad}}"
    run --separate-stderr "$CONFIG"
    [ "$status" -eq 1 ]
    [[ "$stderr" == *"overseer.digestEvery must be a positive integer (seconds)"* ]]
  done
}

@test "overseer.root accepts an absolute path and refuses a relative path or non-string" {
  user_settings '{"overseer":{"root":"/a/repos"}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.overseer.root == "/a/repos"' <<<"$output"

  for bad in '"relative"' '7'; do
    user_settings "{\"overseer\":{\"root\":$bad}}"
    run --separate-stderr "$CONFIG"
    [ "$status" -eq 1 ]
    [[ "$stderr" == *"overseer.root must be an absolute path string"* ]]
  done
}

@test "superAgent defaults to no Remote Control; the user layer overrides it" {
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.superAgent == {"remoteControl": false}' <<<"$output"

  user_settings '{"superAgent":{"remoteControl":true,"homeHost":"houston","sessionName":"super phone"}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.superAgent == {"remoteControl": true, "homeHost": "houston", "sessionName": "super phone"}' <<<"$output"
}

@test "superAgent.root accepts an absolute path and refuses a relative path or non-string" {
  user_settings '{"superAgent":{"root":"/a/super"}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.superAgent.root == "/a/super"' <<<"$output"

  for bad in '"relative"' '7' '"/a/b\nc"'; do
    user_settings "{\"superAgent\":{\"root\":$bad}}"
    run --separate-stderr "$CONFIG"
    [ "$status" -eq 1 ]
    [[ "$stderr" == *"superAgent.root must be an absolute path string"* ]]
  done
}

@test "a non-boolean superAgent.remoteControl, a homeHost that is not a bare host name, or a bad sessionName is refused" {
  user_settings '{"superAgent":{"remoteControl":"yes"}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"superAgent.remoteControl must be a boolean"* ]]
  for bad in '"mac.local"' '"my host"'; do
    user_settings "{\"superAgent\":{\"homeHost\":$bad}}"
    run --separate-stderr "$CONFIG"
    [ "$status" -eq 1 ]
    [[ "$stderr" == *"superAgent.homeHost must be a host name"* ]]
  done
  long=$(printf 'x%.0s' {1..81})
  for bad in '' "$long" 'a\nb' 'a\u0085b' '-x'; do
    user_settings "{\"superAgent\":{\"sessionName\":\"$bad\"}}"
    run --separate-stderr "$CONFIG"
    [ "$status" -eq 1 ]
    [[ "$stderr" == *"superAgent.sessionName must be a non-empty string of at most 80 characters"* ]]
  done
}

@test "rosterDiagram.autoOpen defaults to true" {
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.rosterDiagram.autoOpen == true' <<<"$output"
}

@test "DISPATCH_ROSTER_AUTO_OPEN false-like values turn rosterDiagram.autoOpen off, any other non-empty value on" {
  local v
  for v in 0 false no off OFF False; do
    DISPATCH_ROSTER_AUTO_OPEN="$v" run --separate-stderr "$CONFIG"
    [ "$status" -eq 0 ]
    jq -e '.rosterDiagram.autoOpen == false' <<<"$output"
  done

  user_settings '{"rosterDiagram":{"autoOpen":false}}'
  for v in 1 yes on anything; do
    DISPATCH_ROSTER_AUTO_OPEN="$v" run --separate-stderr "$CONFIG"
    [ "$status" -eq 0 ]
    jq -e '.rosterDiagram.autoOpen == true' <<<"$output"
  done

  DISPATCH_ROSTER_AUTO_OPEN= run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.rosterDiagram.autoOpen == false' <<<"$output"

  DISPATCH_ROSTER_AUTO_OPEN=off run --separate-stderr "$CONFIG" --show-origin
  [ "$status" -eq 0 ]
  jq -e '.rosterDiagram.autoOpen == {"value":false,"origin":"env"}' <<<"$output"
}

@test "a malformed rosterDiagram is refused, naming the layer and the path" {
  user_settings '{"rosterDiagram":"x"}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"$USER_FILE (user layer): rosterDiagram must be an object"* ]]

  user_settings '{"rosterDiagram":{"autoOpen":"no"}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"$USER_FILE (user layer): rosterDiagram.autoOpen must be a boolean"* ]]
}

@test "DISPATCH_REPO_TRACKERS and DISPATCH_ORG_TRACKERS parse whitespace-separated key=value pairs" {
  DISPATCH_REPO_TRACKERS=$'a/b=github\n  C/D=linear:ENG' run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.repoTrackers == {"a/b":"github","c/d":"linear:ENG"}' <<<"$output"

  DISPATCH_ORG_TRACKERS='org=linear:X' run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.orgTrackers == {"org":"linear:X"}' <<<"$output"
}

# F24: one DISPATCH_REPO_TRACKERS value, one repoTrackers object.
@test "repo tracker env entries resolve per row" {
  begin_rows
  local row env expr
  while IFS='|' read -r row env expr; do
    [ -n "$row" ] || continue
    keep_row "$row" tracker_row "$env" "$expr"
  done <<'ROWS'
no-equals|junk a/b=github|.repoTrackers == {"junk":"junk","a/b":"github"}
last-wins|a/b=github a/b=linear:X|.repoTrackers["a/b"] == "linear:X"
case-fold|a/b=github A/B=linear:X a/b=github|.repoTrackers == {"a/b":"github"}
ROWS
  finish_rows 3
}

@test "a whitespace-only tracker env var contributes nothing" {
  DISPATCH_REPO_TRACKERS=$'  \n ' run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e 'has("repoTrackers") | not' <<<"$output"
}

@test "tracker maps merge per key across layers, case-insensitively" {
  user_settings '{"repoTrackers":{"Own/Repo":"github","x/y":"github"}}'
  locked_settings '{"repoTrackers":{"own/repo":"linear:ENG"}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.repoTrackers == {"own/repo":"linear:ENG","x/y":"github"}' <<<"$output"

  DISPATCH_REPO_TRACKERS='OWN/REPO=github' run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.repoTrackers == {"own/repo":"github","x/y":"github"}' <<<"$output"
}

@test "profile and tracker maps are validated, naming the key" {
  user_settings '{"profile":1}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *profile* ]]

  user_settings '{"repoTrackers":["x"]}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *repoTrackers* ]]

  user_settings '{"orgTrackers":{"o":1}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *orgTrackers* ]]
}

@test "localModels merges per entry across layers and is validated" {
  user_settings '{"localModels":{
    "lemonade/Qwen3.8-Flash-Next-MTP":{"baseUrl":"http://halo:13305/v1","contextWindow":131072,"maxTokens":32768},
    "lemonade/Other":{"baseUrl":"http://halo:13305/v1","contextWindow":4096}}}'
  locked_settings '{"localModels":{"lemonade/Qwen3.8-Flash-Next-MTP":{"maxConcurrent":2}}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.localModels == {
    "lemonade/Qwen3.8-Flash-Next-MTP":{"baseUrl":"http://halo:13305/v1","contextWindow":131072,"maxTokens":32768,"maxConcurrent":2},
    "lemonade/Other":{"baseUrl":"http://halo:13305/v1","contextWindow":4096}}' <<<"$output"

  unset DISPATCH_LOCKED_SETTINGS
  user_settings '{"localModels":{"lemonade/deep-one":{"baseUrl":"http://h:1/v1","contextWindow":8192,"maxConcurrent":3,"tiers":["deep"]}}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]

  # Asserted by message, not only by path: an unknown field names the same path.
  user_settings '{"localModels":{"lemonade/deep-one":{"baseUrl":"http://h:1/v1","contextWindow":8192,"maxTokens":0}}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"localModels.lemonade/deep-one.maxTokens must be a positive integer"* ]]

  # #1141: `input` is the pi input-modality declaration, so a vision endpoint
  # declares ["text","image"] and it survives the merge unchanged.
  user_settings '{"localModels":{"lemonade/vision":{"baseUrl":"http://h:1/v1","contextWindow":8192,"input":["text","image"]}}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.localModels."lemonade/vision".input == ["text","image"]' <<<"$output"
}

@test "malformed localModels is refused, naming the path" {
  local ok='"baseUrl":"http://h:1/v1","contextWindow":8192'
  begin_rows
  local json fragment
  while IFS='|' read -r json fragment; do
    [ -n "$json" ] || continue
    keep_row "$fragment" localmodels_refuse_row "{\"localModels\":$json}" "$fragment"
  done <<EOF
{"lemonade/q:7b":{$ok}}|lemonade/q:7b
{"qwen":{$ok}}|qwen
{"lemonade/q":{"contextWindow":8192}}|lemonade/q.baseUrl
{"lemonade/q":{$ok,"reasoning":"yes"}}|lemonade/q.reasoning
{"lemonade/q":{$ok,"input":"text"}}|lemonade/q.input
{"lemonade/q":{$ok,"input":[]}}|lemonade/q.input
{"lemonade/q":{$ok,"input":["image"]}}|lemonade/q.input
{"lemonade/q":{$ok,"input":["text","vision"]}}|lemonade/q.input
{"lemonade/q":{$ok,"input":["text","text"]}}|lemonade/q.input
{"lemonade/q":{$ok,"input":[7]}}|lemonade/q.input
{"lemonade/q":{$ok,"thinkingFormat":7}}|lemonade/q.thinkingFormat
{"lemonade/q":{$ok,"thinkingLevelMap":[]}}|lemonade/q.thinkingLevelMap
{"lemonade/q":{$ok,"thinkingLevelMap":{"high":5}}}|lemonade/q.thinkingLevelMap
{"lemonade/q":{$ok,"samplingParamsByThinkingLevel":{"off":0.7}}}|lemonade/q.samplingParamsByThinkingLevel
{"lemonade/q":{$ok,"samplingParams":"hot"}}|lemonade/q.samplingParams
{"lemonade/q":{$ok,"samplingParamsByThinkingLevel":1}}|lemonade/q.samplingParamsByThinkingLevel
{"lemonade/q":{$ok,"effortThinking":{"low":false}}}|lemonade/q.effortThinking
{"lemonade/q":{$ok,"effortThinking":{"ultra":"off"}}}|lemonade/q.effortThinking
{"lemonade/q":{$ok,"effortThinking":{"low":"off; id"}}}|lemonade/q.effortThinking
{"lemonade/q":{$ok,"reviewModel":7}}|lemonade/q.reviewModel
{"lemonade/q":{$ok,"reviewModel":""}}|lemonade/q.reviewModel
{"lemonade/q":{$ok,"reviewModel":"openrouter/x y"}}|lemonade/q.reviewModel
{"lemonade/q":{$ok,"reviewModel":"openrouter/x;id"}}|lemonade/q.reviewModel
{"lemonade/q":{$ok,"reviewModel":"lemonade/q:high"}}|lemonade/q.reviewModel
{"lemonade/q":{$ok,"slotGroup":7}}|lemonade/q.slotGroup
{"lemonade/q":{$ok,"slotGroup":""}}|lemonade/q.slotGroup
{"lemonade/q":{$ok,"slotGroup":"a b"}}|lemonade/q.slotGroup
{"lemonade/q":{"baseUrl":"ftp://x","contextWindow":8192}}|lemonade/q.baseUrl
{"lemonade/q":{"baseUrl":"http://h:1/v1/","contextWindow":8192}}|lemonade/q.baseUrl
{"lemonade/q":{"baseUrl":"http://h:1/v1"}}|lemonade/q.contextWindow
{"lemonade/q":{"baseUrl":"http://h:1/v1","contextWindow":0}}|lemonade/q.contextWindow
{"lemonade/q":{$ok,"maxConcurrent":1.5}}|lemonade/q.maxConcurrent
{"lemonade/q":{$ok,"maxTokens":1.5}}|lemonade/q.maxTokens
{"lemonade/q":{$ok,"maxTokens":0}}|lemonade/q.maxTokens
{"lemonade/q":{$ok,"maxTokens":-1}}|lemonade/q.maxTokens
{"lemonade/q":{$ok,"maxTokens":"65536"}}|lemonade/q.maxTokens
{"lemonade/q":{$ok,"workerNotes":7}}|lemonade/q.workerNotes
{"lemonade/q":{$ok,"tiers":[]}}|lemonade/q.tiers
{"lemonade/q":{$ok,"tiers":["huge"]}}|lemonade/q.tiers
{"lemonade/q":{$ok,"maxconcurrent":1}}|lemonade/q
{"openrouter/foo":{$ok}}|openrouter/foo
{"OpenRouter/foo":{$ok}}|OpenRouter/foo
{"lemonade/a":{$ok},"lemonade/b":{"baseUrl":"http://other:1/v1","contextWindow":8192}}|lemonade/b
[]|localModels
EOF
  finish_rows 44
}

# #842 lane profiles: the settings half of the feature is a name plus optional
# notes text; `dispatch` reads them, so they are validated on the merged tree.
@test "laneProfiles merges per entry across layers and is validated" {
  user_settings '{"laneProfiles":{"claude":{"name":"sec"},"pi/lemonade/*":{"name":"local","notes":"- targeted only"}}}'
  locked_settings '{"laneProfiles":{"claude":{"name":"sec","notes":"- locked text"}}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.laneProfiles == {
    "claude":{"name":"sec","notes":"- locked text"},
    "pi/lemonade/*":{"name":"local","notes":"- targeted only"}}' <<<"$output"

  unset DISPATCH_LOCKED_SETTINGS
  user_settings '{"laneProfiles":{"pi/lemonade/Qwen3.8-Flash":{"name":"local"}}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
}

@test "malformed laneProfiles is refused, naming the path" {
  begin_rows
  local json fragment
  while IFS='|' read -r json fragment; do
    [ -n "$json" ] || continue
    keep_row "$fragment" laneprofiles_refuse_row "{\"laneProfiles\":$json}" "$fragment"
  done <<EOF
{"claude":{"notes":"- x"}}|claude.name
{"claude":{"name":"bad name"}}|claude.name
{"claude":{"name":"../evil"}}|claude.name
{"claude":{"name":"a/b"}}|claude.name
{"claude":{"name":""}}|claude.name
{"claude":{"name":"x","notes":7}}|claude.notes
{"claude":{"name":"x","tier":"deep"}}|claude.tier
{"claude":"sec"}|claude
[]|laneProfiles
EOF
  finish_rows 9
}

laneprofiles_refuse_row() { # json fragment
  user_settings "$1"
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *laneProfiles* ]]
  [[ "$stderr" == *"$2"* ]]
}

# #1104 remote workers: `hosts` maps a name to an ssh destination and the
# remote clone of each repo; `crew remote-run` reads it, so it is validated on
# the merged tree.
@test "hosts from the user layer reaches the merged output" {
  user_settings '{"hosts":{"mini":{"ssh":"me@mini","repos":{"acme/widget":"/r/widget"}}}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.hosts == {"mini":{"ssh":"me@mini","repos":{"acme/widget":"/r/widget"}}}' <<<"$output"
}

@test "hosts chrome from the user layer reaches the merged output" {
  user_settings '{"hosts":{"mini":{"ssh":"me@mini","chrome":true,"repos":{"acme/widget":"/r/widget"}}}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.hosts == {"mini":{"ssh":"me@mini","chrome":true,"repos":{"acme/widget":"/r/widget"}}}' <<<"$output"
}

@test "hosts peer from the user layer reaches the merged output" {
  user_settings '{"hosts":{"mini":{"ssh":"me@mini","peer":true,"repos":{"acme/widget":"/r/widget"}}}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.hosts == {"mini":{"ssh":"me@mini","peer":true,"repos":{"acme/widget":"/r/widget"}}}' <<<"$output"
}

@test "malformed hosts is refused, naming the path" {
  begin_rows
  local json fragment
  while IFS='|' read -r json fragment; do
    [ -n "$json" ] || continue
    keep_row "$fragment" hosts_refuse_row "$json" "$fragment"
  done <<EOF
{"hosts":{"-x":{"ssh":"me@mini"}}}|-x
{"hosts":{"mini":{"ssh":"-oProxyCommand=x"}}}|mini.ssh
{"hosts":{"mini":{"ssh":"me@mini host"}}}|mini.ssh
{"hosts":{"mini":{"repos":{"acme/widget":"/r/widget"}}}}|mini.ssh
{"hosts":{"mini":{"ssh":"me@mini","repos":{"widget":"/r/widget"}}}}|mini.repos.widget
{"hosts":{"mini":{"ssh":"me@mini","repos":{"acme/widget":"r/widget"}}}}|mini.repos.acme/widget
{"hosts":{"mini":{"ssh":"me@mini","repos":{"acme/widget":"/r/wid\nget"}}}}|mini.repos.acme/widget
{"hosts":{"mini":{"ssh":"me@mini","repos":{"acme/widget":"/r/wid\tget"}}}}|mini.repos.acme/widget
{"hosts":{"mini":{"ssh":"me@mini","repos":{"acme/widget":"/r/wid\u007fget"}}}}|mini.repos.acme/widget
{"hosts":{"mini":{"ssh":"me@mini","repos":["/r"]}}}|mini.repos
{"hosts":{"mini":{"ssh":"me@mini","port":22}}}|mini.port must be one of ssh, repos, chrome, peer, tailscale
{"hosts":{"mini":{"ssh":"me@mini","chrome":"yes"}}}|mini.chrome
{"hosts":{"mini":{"ssh":"me@mini","chrome":1}}}|mini.chrome
{"hosts":{"mini":{"ssh":"me@mini","peer":"yes"}}}|mini.peer
{"hosts":{"mini":{"ssh":"me@mini","peer":1}}}|mini.peer
{"hosts":{"mini":{"ssh":"me@mini","tailscale":"-x"}}}|mini.tailscale
{"hosts":{"mini":{"ssh":"me@mini","tailscale":"a b"}}}|mini.tailscale
{"hosts":{"mini":{"ssh":"me@mini","tailscale":1}}}|mini.tailscale
{"hosts":{"mini":"me@mini"}}|mini
{"hosts":[]}|hosts
EOF
  finish_rows 20
}

@test "hosts tailscale from the user layer reaches the merged output" {
  user_settings '{"hosts":{"h":{"ssh":"me@h","tailscale":"box-1"}}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.hosts.h.tailscale == "box-1"' <<<"$output"
}

# The module's strMatching "/[^[:cntrl:]]*" is byte-based: a C1 code point is
# two non-control UTF-8 bytes there, so the resolver admits it too.
@test "a C1 control in a hosts repo path is accepted, as the module type admits it" {
  user_settings '{"hosts":{"mini":{"ssh":"me@mini","repos":{"acme/widget":"/r/wid\u0085get"}}}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.hosts.mini.repos["acme/widget"] == "/r/wid\u0085get"' <<<"$output"
}

hosts_refuse_row() { # json fragment
  user_settings "$1"
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *hosts* ]]
  [[ "$stderr" == *"$2"* ]]
}

@test "a baked build ignores DISPATCH_LOCKED_SETTINGS, warning when it differs" {
  locked_settings '{"engines":["codex"]}'
  local baked="$BATS_TEST_TMPDIR/baked.sh"
  sed -e "s|@lockedSettings@|$LOCKED_FILE|" -e "s|@defaultsJson@|$DEFAULTS|" "$CONFIG" >"$baked"
  chmod +x "$baked"

  local other="$BATS_TEST_TMPDIR/other.json"
  printf '%s\n' '{"engines":["pi"]}' >"$other"

  DISPATCH_LOCKED_SETTINGS="$other" run --separate-stderr "$baked"
  [ "$status" -eq 0 ]
  jq -e '.engines == ["codex"]' <<<"$output"
  [[ "$stderr" == *"ignoring DISPATCH_LOCKED_SETTINGS"* ]]

  unset DISPATCH_LOCKED_SETTINGS
  run --separate-stderr "$baked"
  [ "$status" -eq 0 ]
  [ -z "$stderr" ]

  DISPATCH_LOCKED_SETTINGS="$LOCKED_FILE" run --separate-stderr "$baked"
  [ "$status" -eq 0 ]
  [ -z "$stderr" ]
}

@test "a baked build with an unreadable locked file is refused, naming it" {
  local missing="$BATS_TEST_TMPDIR/nope.json"
  local baked="$BATS_TEST_TMPDIR/baked-missing.sh"
  sed -e "s|@lockedSettings@|$missing|" -e "s|@defaultsJson@|$DEFAULTS|" "$CONFIG" >"$baked"
  chmod +x "$baked"

  run --separate-stderr "$baked"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"$missing"* ]]
}

@test "--layers reports base, user absence, and no locked file" {
  run --separate-stderr "$CONFIG" --layers
  [ "$status" -eq 0 ]
  jq -e '(.base | endswith("/adapters/core/defaults.json")) and .user.present == false and (.user.path | endswith("/dispatcher/settings.json")) and .locked == null' <<<"$output"
}

@test "--layers reports user presence and the locked path" {
  user_settings '{"engines":["claude"]}'
  locked_settings '{"engines":["codex"]}'
  run --separate-stderr "$CONFIG" --layers
  [ "$status" -eq 0 ]
  jq -e --arg l "$LOCKED_FILE" '.user.present == true and .locked == $l' <<<"$output"
}

@test "--layers reads no layer contents, so a malformed user file doesn't fail" {
  user_settings '{'
  run --separate-stderr "$CONFIG" --layers
  [ "$status" -eq 0 ]
}

@test "--layers and --show-origin together exit 2 with usage" {
  run --separate-stderr "$CONFIG" --layers --show-origin
  [ "$status" -eq 2 ]
  [[ "$stderr" == *usage:* ]]

  run --separate-stderr "$CONFIG" --show-origin --layers
  [ "$status" -eq 2 ]
  [[ "$stderr" == *usage:* ]]
}

@test "shipped defaults carry a classes row with class and admits for every modelMap tier, silently" {
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  [ -z "$stderr" ]
  jq -e '.classes as $c | .modelMap | to_entries | length > 0 and all(.[]; .key as $e | .value | keys | all(.[]; . as $t | $c[$e].tiers[$t] as $r | ($r.class | IN("cheap", "standard", "premium")) and ($r.admits | type == "array" and index($r.class) != null)))' <<<"$output"
}

@test "a pattern overlapping another class warns and still resolves" {
  user_settings '{"classes":{"claude":{"cheap":["haiku","claude-*"]}}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  [[ "$stderr" == *'dispatch-config: classes.claude: pattern "claude-*" (cheap) overlaps "claude-sonnet-*" (standard); an id matching both takes standard'* ]]
  [[ "$stderr" == *'pattern "claude-*" (cheap) overlaps "claude-opus-*" (premium)'* ]]
}

@test "intersecting globs warn even when neither is a literal of the other" {
  user_settings '{"classes":{"codex":{"cheap":["gpt-5*"]}}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  [[ "$stderr" == *'pattern "gpt-5*" (cheap) overlaps "gpt-*-sol" (premium)'* ]]
  [[ "$stderr" == *'pattern "gpt-5*" (cheap) overlaps "gpt-*-terra" (standard)'* ]]
}

@test "many-star globs in different classes resolve fast, and disjoint ones do not warn" {
  user_settings '{"classes":{"claude":{"cheap":["claude-*-*-*-*-*-*-*-a"],"premium":["claude-*-*-*-*-*-*-*-b"]}}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  [[ "$stderr" != *'pattern "claude-*-*-*-*-*-*-*-a" (cheap) overlaps "claude-*-*-*-*-*-*-*-b"'* ]]
}

@test "a classes row missing admits resolves to [class] with a warning" {
  user_settings '{"modelMap":{"local":{"deep":{"default":"x","models":["x"]}}},"classes":{"local":{"standard":["x"],"tiers":{"deep":{"class":"standard"}}}}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.classes.local.tiers.deep.admits == ["standard"]' <<<"$output"
  [[ "$stderr" == *"classes.local.tiers.deep.admits is missing"* ]]
}

@test "a modelMap row with no classes row is refused" {
  user_settings '{"modelMap":{"local":{"deep":{"default":"x","models":["x"]}}}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"classes.local.tiers.deep must be an object with class and admits"* ]]
}

@test "malformed classes are refused, naming the path" {
  begin_rows
  local row json fragment
  while IFS='|' read -r row json fragment; do
    [ -n "$row" ] || continue
    keep_row "$row" shape_refuse_row "$json" "$fragment"
  done <<'ROWS'
bad-class|{"classes":{"claude":{"tiers":{"deep":{"class":"huge"}}}}}|classes.claude.tiers.deep.class must be one of cheap, standard or premium
admits-lacks-class|{"classes":{"claude":{"tiers":{"deep":{"admits":["standard"]}}}}}|classes.claude.tiers.deep.admits must be a non-empty array
admits-unknown|{"classes":{"claude":{"tiers":{"deep":{"admits":["premium","free"]}}}}}|classes.claude.tiers.deep.admits must be a non-empty array
pattern-type|{"classes":{"claude":{"cheap":[7]}}}|classes.claude.cheap.0 must be a glob string or {glob, requires
requires-value|{"classes":{"claude":{"cheap":[{"glob":"x","requires":"other"}]}}}|classes.claude.cheap.0 must be a glob string or {glob, requires
pi-glob-provider|{"classes":{"pi":{"standard":["*/foo"]}}}|classes.pi.standard.0 must be a pi pattern with a literal provider
autopromote-type|{"classes":{"codex":{"autoPromote":"no"}}}|classes.codex.autoPromote must be a boolean
autoroute-engine-type|{"classes":{"codex":{"autoRoute":"no"}}}|classes.codex.autoRoute must be a boolean
autoroute-tier-type|{"classes":{"claude":{"tiers":{"standard":{"class":"standard","autoRoute":1}}}}}|classes.claude.tiers.standard.autoRoute must be a boolean
ROWS
  finish_rows 9
}

@test "classes autoRoute false resolves silently per engine and tier" {
  user_settings '{"classes":{"codex":{"autoRoute":false},"claude":{"tiers":{"standard":{"class":"standard","autoRoute":false}}}}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  [ -z "$stderr" ]
  jq -e '.classes.codex.autoRoute == false and .classes.claude.tiers.standard.autoRoute == false' <<<"$output"
}

@test "classes.<engine>.autoPromote false resolves silently" {
  user_settings '{"classes":{"codex":{"autoPromote":false}}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  [ -z "$stderr" ]
  jq -e '.classes.codex.autoPromote == false' <<<"$output"
}

@test "a classes.pi provider is reserved against localModels" {
  local lm='"localModels":{"moonshot/foo":{"baseUrl":"http://h:1/v1","contextWindow":8192}}'
  user_settings "{$lm}"
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]

  user_settings "{$lm,\"classes\":{\"pi\":{\"premium\":[\"moonshot/kimi-*\"]}}}"
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"moonshot is reserved"* ]]

  # P4b ships direct anthropic/* class patterns, so anthropic is reserved by default.
  user_settings '{"localModels":{"anthropic/foo":{"baseUrl":"http://h:1/v1","contextWindow":8192}}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"anthropic is reserved"* ]]
}

@test "a class pattern may require anthropic_credits; any other requirement is refused" {
  user_settings '{"classes":{"pi":{"standard":[{"glob":"anthropic/claude-haiku-*","requires":"anthropic_credits"}]}}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.classes.pi.standard == [{"glob":"anthropic/claude-haiku-*","requires":"anthropic_credits"}]' <<<"$output"
  user_settings '{"classes":{"pi":{"standard":[{"glob":"anthropic/claude-haiku-*","requires":"credits"}]}}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *'{glob, requires: "pi_month_target", "anthropic_credits" or "gemini_budget"}'* ]]
}

@test "taskProfiles: a user override wins per field and keeps the shipped profile's other fields; a new profile is added" {
  user_settings '{"taskProfiles":{"docs":{"engine":"codex"}}}'
  locked_settings '{"taskProfiles":{"lint":{"tier":"trivial","class":"cheap"}}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  [ -z "$stderr" ]
  jq -e '.taskProfiles.docs == {"tier":"trivial","effort":"low","engine":"codex"}' <<<"$output"
  jq -e '.taskProfiles.lint == {"tier":"trivial","class":"cheap"}' <<<"$output"
  jq -e '.taskProfiles.ui == {"tier":"standard","engine":"claude","effort":"medium"}' <<<"$output"
}

@test "taskProfiles: a user-layer tier is dropped with a warning; only the locked layer may set one" {
  user_settings '{"taskProfiles":{"lint":{"tier":"trivial","class":"cheap"}}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.taskProfiles.lint == {"class":"cheap"}' <<<"$output"
  [[ "$stderr" == *"ignoring taskProfiles.lint.tier from $USER_FILE (user layer)"* ]]
  [[ "$stderr" == *"it is honoured only from the shipped defaults or the locked settings"* ]]

  user_settings '{}'
  locked_settings '{"taskProfiles":{"lint":{"tier":"trivial","class":"cheap"}}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.taskProfiles.lint == {"tier":"trivial","class":"cheap"}' <<<"$output"
  [ -z "$stderr" ]
}

@test "taskProfiles: a malformed user entry is dropped with a warning and the shipped profile survives" {
  local name v why
  while IFS='|' read -r name v why; do
    user_settings "{\"engines\":[\"pi\"],\"taskProfiles\":{\"$name\":$v}}"
    run --separate-stderr "$CONFIG"
    [ "$status" -eq 0 ] || { echo "$name $v: status $status"; false; }
    jq -e '.engines == ["pi"]' <<<"$output"
    jq -e '.taskProfiles.docs == {"tier":"trivial","effort":"low"}' <<<"$output"
    jq -e '.taskProfiles | has("Bad Name") | not' <<<"$output"
    [[ "$stderr" == *"ignoring taskProfiles.$name from $USER_FILE (user layer): $why"* ]] || { echo "$name $v: $stderr"; false; }
  done <<'ROWS'
docs|{"tier":"huge"}|tier must be trivial, standard or deep
docs|{"engine":"gemini"}|engine must be claude, codex, grok, cursor, pi or agy
docs|{"class":"fable"}|class must be cheap, standard or premium
docs|{"effort":"none"}|effort must be low, medium, high, xhigh, max or ultra
docs|{"model":"opus"}|unknown key "model" (allowed: tier, engine, class, effort)
docs|"standard"|must be an object or null
Bad Name|{"tier":"standard"}|name must match [a-z0-9][a-z0-9-]*
ROWS
}

@test "taskProfiles: a non-object taskProfiles in the user layer is dropped whole" {
  user_settings '{"engines":["pi"],"taskProfiles":["docs"]}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.engines == ["pi"]' <<<"$output"
  jq -e '(.taskProfiles | keys) == ["docs","eval","mechanical-refactor","security","trivial-fix","ui"]' <<<"$output"
  [[ "$stderr" == *"ignoring taskProfiles from $USER_FILE (user layer): must be an object of profiles"* ]]
}

@test "taskProfiles: a malformed locked-layer entry is dropped, never fatal" {
  locked_settings '{"taskProfiles":{"ui":{"tier":"huge"},"docs":{"engine":"pi"}}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.taskProfiles.ui == {"tier":"standard","engine":"claude","effort":"medium"}' <<<"$output"
  jq -e '.taskProfiles.docs.engine == "pi"' <<<"$output"
  [[ "$stderr" == *"ignoring taskProfiles.ui from $LOCKED_FILE (locked layer): tier must be trivial, standard or deep"* ]]
}

@test "taskProfiles: a null field clears a shipped field and a null profile removes it" {
  user_settings '{"taskProfiles":{"ui":{"engine":null},"eval":null}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  [ -z "$stderr" ]
  jq -e '.taskProfiles.ui == {"tier":"standard","effort":"medium"}' <<<"$output"
  jq -e '.taskProfiles | has("eval") | not' <<<"$output"
}

@test "dashAutoOpen defaults to false and must be a boolean" {
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.dashAutoOpen == false' <<<"$output"
  user_settings '{"dashAutoOpen":"no"}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"dashAutoOpen must be a boolean"* ]]
}

@test "dashPlacement defaults to side, accepts side and float, rejects other values" {
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.dashPlacement == "side"' <<<"$output"
  local v
  for v in side float; do
    user_settings "{\"dashPlacement\":\"$v\"}"
    run --separate-stderr "$CONFIG"
    [ "$status" -eq 0 ]
    jq -e --arg v "$v" '.dashPlacement == $v' <<<"$output"
  done
  user_settings '{"dashPlacement":"left"}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"dashPlacement must be"* ]]
}

@test "DISPATCH_DASH_PLACEMENT overrides the user layer, and a bad value is rejected" {
  user_settings '{"dashPlacement":"side"}'
  DISPATCH_DASH_PLACEMENT=float run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.dashPlacement == "float"' <<<"$output"
  DISPATCH_DASH_PLACEMENT=left run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"dashPlacement must be"* ]]
}

@test "dispatcherAgent defaults to claude, accepts valid engines, rejects others" {
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.dispatcherAgent == "claude"' <<<"$output"

  user_settings '{"dispatcherAgent":"pi"}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.dispatcherAgent == "pi"' <<<"$output"

  user_settings '{"dispatcherAgent":"bogus"}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"dispatcherAgent must be"* ]]
}

@test "disabledEngines narrows locked engines and rejects disabling all engines" {
  locked_settings '{"engines":["claude","pi"]}'
  user_settings '{"disabledEngines":{"claude":true}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.engines == ["pi"]' <<<"$output"

  # DISPATCH_ENGINES env override still wins for one-off CLI use.
  DISPATCH_ENGINES="claude" run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.engines == ["claude"]' <<<"$output"

  # Disabling every enabled engine is refused.
  user_settings '{"disabledEngines":{"claude":true,"pi":true}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"enabledEngines leaves no enabled engines"* ]]

  # Unknown engine or non-boolean is refused.
  user_settings '{"disabledEngines":{"bogus":true}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"disabledEngines must be"* ]]
}

@test "enabledEngines narrows, overrides legacy disabledEngines in the same layer, rejects all-off" {
  user_settings '{"enabledEngines":{"claude":false}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.engines == ["codex","grok","pi","agy"] and (has("disabledEngines") | not)' <<<"$output"

  # Explicit enabledEngines wins over legacy disabledEngines in the same layer.
  user_settings '{"disabledEngines":{"claude":true,"pi":true},"enabledEngines":{"claude":true}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.engines == ["claude","codex","grok","agy"]' <<<"$output"

  # Legacy false (enabled) does not re-enable a locked-off engine.
  locked_settings '{"enabledEngines":{"cursor":false}}'
  user_settings '{"disabledEngines":{"cursor":false}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.engines == ["claude","codex","pi","agy"]' <<<"$output"

  user_settings '{"enabledEngines":{"claude":false,"codex":false,"cursor":false,"pi":false,"agy":false}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"enabledEngines leaves no enabled engines"* ]]

  locked_settings '{}'
  user_settings '{"disabledEngines":{"claude":true},"enabledEngines":5}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"enabledEngines must be"* ]]

  user_settings '{"enabledEngines":{"bogus":false}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"enabledEngines must be"* ]]
}

@test "disabledEngines narrows default all-five roster when engines is unset" {
  user_settings '{"disabledEngines":{"claude":true}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.engines == ["codex","grok","pi","agy"]' <<<"$output"
}

@test "set and unset mutate user settings atomically and validate before writing" {
  run --separate-stderr "$CONFIG" set dispatcherAgent pi
  [ "$status" -eq 0 ]
  [ "$output" = "dispatcherAgent = pi" ]
  jq -e '.dispatcherAgent == "pi"' "$USER_FILE"

  run --separate-stderr "$CONFIG" set enabledEngines.claude false
  [ "$status" -eq 0 ]
  [ "$output" = "enabledEngines.claude = false" ]
  jq -e '.enabledEngines.claude == false' "$USER_FILE"

  # Invalid value is refused and leaves user file untouched.
  run --separate-stderr "$CONFIG" set dispatcherAgent nope
  [ "$status" -eq 1 ]
  jq -e '.dispatcherAgent == "pi"' "$USER_FILE"

  # Unset removes the key and prunes empty parent objects.
  run --separate-stderr "$CONFIG" unset enabledEngines.claude
  [ "$status" -eq 0 ]
  [ "$output" = "unset enabledEngines.claude" ]
  jq -e 'has("enabledEngines") | not' "$USER_FILE"

  # Unsetting an absent key is a clean no-op.
  run --separate-stderr "$CONFIG" unset enabledEngines.claude
  [ "$status" -eq 0 ]
  [[ "$stderr" == *"is not set"* ]]
}

@test "gemini.monthlyUsd accepts number/string and DISPATCH_GEMINI_MONTHLY_USD overrides it" {
  user_settings '{"gemini":{"monthlyUsd":25}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.gemini.monthlyUsd == 25' <<<"$output"

  DISPATCH_GEMINI_MONTHLY_USD=40 run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.gemini.monthlyUsd == "40"' <<<"$output"

  user_settings '{"gemini":"bad"}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"gemini must be an object"* ]]
}

@test "protocolDefaults: shipped defaults expose expected rules and valid user overrides merge" {
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '
    .protocolDefaults.default == "full"
    and .protocolDefaults.byEngine.claude == {"default":"light"}
    and .protocolDefaults.byEngine.codex == {"classes":["premium"]}
    and .protocolDefaults.byEngine.grok == {"classes":["premium"]}
    and .protocolDefaults.byEngine.agy == {"classes":["premium"]}
    and .protocolDefaults.byEngine.pi == {"models":["anthropic/*","openrouter/anthropic/*"]}
  ' <<<"$output"

  user_settings '{"protocolDefaults":{"default":"light","byEngine":{"claude":{"default":"full"},"codex":{"classes":["standard","premium"],"models":["gpt-5.6-*"]},"pi":{"models":[]}}}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  [ -z "$stderr" ]
  jq -e '
    .protocolDefaults.default == "light"
    and .protocolDefaults.byEngine.claude.default == "full"
    and .protocolDefaults.byEngine.codex.classes == ["standard","premium"]
    and .protocolDefaults.byEngine.codex.models == ["gpt-5.6-*"]
    and .protocolDefaults.byEngine.pi.models == []
    and .protocolDefaults.byEngine.agy.classes == ["premium"]
  ' <<<"$output"
}

@test "protocolDefaults: rejects invalid default, engine key, classes, models, and unknown keys" {
  local v needle
  while IFS='|' read -r v needle; do
    user_settings "{\"protocolDefaults\":$v}"
    run --separate-stderr "$CONFIG"
    [ "$status" -eq 1 ] || { echo "$v: expected status 1, got $status"; false; }
    [[ "$stderr" == *"$needle"* ]] || { echo "$v: stderr=$stderr"; false; }
  done <<'ROWS'
"light"|protocolDefaults must be an object
null|protocolDefaults must be an object
{"extra":true}|protocolDefaults.extra must be one of default, byEngine
{"default":"medium"}|protocolDefaults.default must be "light" or "full"
{"byEngine":["claude"]}|protocolDefaults.byEngine must be an object
{"byEngine":{"bogus":{"default":"light"}}}|protocolDefaults.byEngine.bogus must be one of claude, codex, grok, cursor, pi or agy
{"byEngine":{"codex":"light"}}|protocolDefaults.byEngine.codex must be an object
{"byEngine":{"codex":{"extra":1}}}|protocolDefaults.byEngine.codex.extra must be one of default, classes, models
{"byEngine":{"claude":{"default":"medium"}}}|protocolDefaults.byEngine.claude.default must be "light" or "full"
{"byEngine":{"codex":{"classes":["ultra"]}}}|protocolDefaults.byEngine.codex.classes must be an array of cheap, standard or premium
{"byEngine":{"codex":{"classes":"premium"}}}|protocolDefaults.byEngine.codex.classes must be an array of cheap, standard or premium
{"byEngine":{"pi":{"models":[""]}}}|protocolDefaults.byEngine.pi.models must be an array of non-empty strings
{"byEngine":{"pi":{"models":[123]}}}|protocolDefaults.byEngine.pi.models must be an array of non-empty strings
{"byEngine":{"pi":{"models":"anthropic/*"}}}|protocolDefaults.byEngine.pi.models must be an array of non-empty strings
ROWS
}

@test "protocolDefaults: user engine override replaces base entry wholesale and preserves show-origin" {
  user_settings '{"protocolDefaults":{"byEngine":{"claude":{"classes":["premium"]}}}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  [ -z "$stderr" ]
  jq -e '
    .protocolDefaults.byEngine.claude == {"classes":["premium"]}
    and (.protocolDefaults.byEngine.claude | has("default") | not)
  ' <<<"$output"

  run --separate-stderr "$CONFIG" --show-origin
  [ "$status" -eq 0 ]
  jq -e '
    .protocolDefaults.byEngine.claude == {"classes":{"value":["premium"],"origin":"user"}}
    and .protocolDefaults.byEngine.codex == {"classes":{"value":["premium"],"origin":"base"}}
  ' <<<"$output"

  user_settings '{"protocolDefaults":{"byEngine":{"codex":{"default":"full"}}}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  [ -z "$stderr" ]
  jq -e '
    .protocolDefaults.byEngine.codex == {"default":"full"}
    and (.protocolDefaults.byEngine.codex | has("classes") | not)
  ' <<<"$output"

  user_settings '{"protocolDefaults":{"byEngine":{"claude":{"default":"full","classes":["premium"]}}}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  [ -z "$stderr" ]
  jq -e '.protocolDefaults.byEngine.claude == {"default":"full","classes":["premium"]}' <<<"$output"
}

@test "repoMap is off for every engine and takes engine booleans from the user layer" {
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.repoMap | length == 5 and all(.[]; . == false)' <<<"$output"
  user_settings '{"repoMap":{"pi":true}}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.repoMap.pi == true and .repoMap.claude == false' <<<"$output"
}

@test "repoMap must be an object of engine booleans" {
  for bad in '"yes"' '{"pi":"yes"}' '{"gemini":true}'; do
    user_settings "{\"repoMap\":$bad}"
    run --separate-stderr "$CONFIG"
    [ "$status" -eq 1 ]
    [[ "$stderr" == *"repoMap must be an object of engine booleans"* ]]
  done
}

@test "settings cursor engines alias to grok" {
  user_settings '{"engines":["cursor"]}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.engines == ["grok"]' <<<"$output"
  jq -e '.modelMap | has("grok") and (has("cursor") | not)' <<<"$output"
  jq -e '.enabledEngines | has("grok") and (has("cursor") | not)' <<<"$output"
}

@test "settings grok key wins over cursor" {
  user_settings '{"modelMap":{"cursor":{"deep":{"default":"from-cursor"}},"grok":{"deep":{"default":"from-grok"}}},"engines":["cursor","grok"]}'
  run --separate-stderr "$CONFIG"
  [ "$status" -eq 0 ]
  jq -e '.modelMap.grok.deep.default == "from-grok"' <<<"$output"
  jq -e '.modelMap | has("cursor") | not' <<<"$output"
  jq -e '.engines == ["grok"]' <<<"$output"
}
