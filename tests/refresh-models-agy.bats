setup() {
  load helpers
  SCRIPT="$BATS_TEST_DIRNAME/../adapters/core/refresh-models.sh"
  STUB_DIR="$(mktemp -d)"
  STUB_LOG="$STUB_DIR/calls.log"
  export STUB_DIR STUB_LOG
  export HOME="$(mktemp -d)"
  TOOLS="$(mktemp -d)"
  for t in bash jq grep sed head date mkdir mv cat find env chmod tr awk wc sort tail; do
    ln -s "$(command -v "$t")" "$TOOLS/$t"
  done
  export PATH="$STUB_DIR:$TOOLS"
}

@test "agy models spinner-prefixed output parses into cache and catalog" {
  printf '#!/usr/bin/env bash\necho "Usage: claude [options]"\n' >"$STUB_DIR/claude"
  printf '#!/usr/bin/env bash\nexit 0\n' >"$STUB_DIR/codex"
  printf '#!/usr/bin/env bash\nexit 0\n' >"$STUB_DIR/cursor-agent"
  printf '#!/usr/bin/env bash\nexit 0\n' >"$STUB_DIR/pi"
  printf '#!/usr/bin/env bash\necho "{}"\n' >"$STUB_DIR/curl"
  cat >"$STUB_DIR/agy" <<'EOF'
#!/usr/bin/env bash
if [[ -n "${SHIM_AGY_FAIL:-}" ]]; then
  exit 1
fi
printf '\r⠋ Loading models...\r⠙ Loading models...\rgemini-4-hydrogen-low  Gemini 4 Hydrogen (Low)\n'
printf 'gemini-4-neon-high  Gemini 4 Neon (High)\n'
printf 'gemini-pro-orchestrator-neon  Gemini Pro Orchestrator (Neon)\n'
printf 'claude-opus-5-5-high  Claude Opus 5.5 (High)\n'
EOF
  chmod +x "$STUB_DIR/claude" "$STUB_DIR/codex" "$STUB_DIR/cursor-agent" "$STUB_DIR/pi" "$STUB_DIR/curl" "$STUB_DIR/agy"

  run bash "$SCRIPT"
  [ "$status" -eq 0 ]

  cache="$XDG_DATA_HOME/crew/agy-models-cache.json"
  [ -f "$cache" ]
  [ "$(jq -r '.models | map(.slug) | join(",")' "$cache")" = "gemini-4-hydrogen-low,gemini-4-neon-high,gemini-pro-orchestrator-neon,claude-opus-5-5-high" ]

  cat="$XDG_DATA_HOME/crew/model-catalog.json"
  [ -f "$cat" ]
  [ "$(jq -r '.agy.source' "$cat")" = "agy models" ]
  [ "$(jq -r '.agy.models | map(.id) | join(",")' "$cat")" = "claude-opus-5-5-high,gemini-4-hydrogen-low,gemini-4-neon-high,gemini-pro-orchestrator-neon" ]
}
