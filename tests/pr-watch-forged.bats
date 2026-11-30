bats_require_minimum_version 1.5.0 # `run --separate-stderr`

# pr-watch reading PR state through `forged pr view` (reviewThreads included).
# The stub helpers mirror tests/pr-watch.bats.

setup() {
  load helpers
  PR_WATCH="$BATS_TEST_DIRNAME/../adapters/core/pr-watch.sh"
  run_pr_watch() { bash -euo pipefail "$PR_WATCH" "$@"; }
  setup_repo
  export XDG_DATA_HOME="$BATS_TEST_TMPDIR/data"
  export PR_WATCH_CLOCK="$BATS_TEST_TMPDIR/clock"
  unset CREW_ID
  stub_gh
  FORGED_THREADS="$BATS_TEST_TMPDIR/forged-threads.json"
  export FORGED_THREADS
  echo '[]' >"$FORGED_THREADS"
  PR_BODY='jq -c --slurpfile t "$FORGED_THREADS" ". + {reviewThreads: \$t[0]}" "$GH_VIEW"; exit 0'
  stub_forged 'exit 1' "$PR_BODY"
}

teardown() {
  teardown_repo
}

stub_gh() {
  stub_bin gh
  cat >"$STUB_DIR/gh" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_LOG"
case "$1" in
pr) cat "$GH_VIEW" ;;
api) cat "$GH_THREADS" ;;
esac
exit 0
STUB
  chmod +x "$STUB_DIR/gh"
  GH_VIEW="$BATS_TEST_TMPDIR/view.json"
  GH_THREADS="$BATS_TEST_TMPDIR/threads.txt"
  export GH_VIEW GH_THREADS
  : >"$GH_THREADS"
  set_view aaa11 OPEN SUCCESS
}

# forged stub: `watch` logs to forged.log and runs $1; `pr` logs to
# forged-pr.log and runs $2 (default: fail, so pr-watch falls back to gh).
stub_forged() {
  cat >"$STUB_DIR/forged" <<STUB
#!/usr/bin/env bash
if [ "\$1" = pr ]; then
  echo "\$*" >>"$BATS_TEST_TMPDIR/forged-pr.log"
  ${2:-exit 1}
fi
echo "\$*" >>"$BATS_TEST_TMPDIR/forged.log"
$1
STUB
  chmod +x "$STUB_DIR/forged"
}

set_view() { # <head-sha> <state> <check-conclusion>
  cat >"$GH_VIEW" <<VIEW
{"headRefOid":"$1","state":"$2","reviewDecision":"","latestReviews":[],
 "statusCheckRollup":[{"name":"check","status":"COMPLETED","conclusion":"$3"}],
 "comments":[],"baseRefOid":"baseaaa","baseRefName":"main","mergeable":"MERGEABLE"}
VIEW
}

seed() {
  run --separate-stderr run_pr_watch 42 --repo o/r --timeout 1 --interval 1
  [ "$status" -eq 0 ]
  [ -z "$output" ]
}

@test "forged: a poll reads reviewThreads through forged pr view and never calls gh api" {
  seed
  echo '[{"comments":[{"createdAt":"2026-08-04T10:00:00Z"}],"commentsTruncated":false}]' >"$FORGED_THREADS"
  run run_pr_watch 42 --repo o/r --timeout 30 --interval 1
  [ "$status" -eq 0 ]
  echo "$output" | jq -e '.changed | sort == ["thread_at","thread_n"]'
  echo "$output" | jq -e '.state.thread_n == 1 and .state.thread_at == "2026-08-04T10:00:00Z"'
  grep -q 'reviewThreads' "$BATS_TEST_TMPDIR/forged-pr.log"
  run ! grep -q '^api' "$STUB_LOG"
  run ! grep -q '^pr' "$STUB_LOG"
}

@test "forged: the baseline poll reads fresh" {
  seed
  head -1 "$BATS_TEST_TMPDIR/forged-pr.log" | grep -q -- '--max-age 0'
}

@test "forged: a truncated thread falls back to gh api" {
  seed
  echo '[{"comments":[{"createdAt":"2026-08-04T10:00:00Z"}],"commentsTruncated":true}]' >"$FORGED_THREADS"
  printf '%s\n' '2026-08-05T10:00:00Z' >"$GH_THREADS"
  run run_pr_watch 42 --repo o/r --timeout 30 --interval 1
  [ "$status" -eq 0 ]
  grep -q '^api' "$STUB_LOG"
  echo "$output" | jq -e '.state.thread_at == "2026-08-05T10:00:00Z" and .state.thread_n == 1'
}

@test "forged: an answer without reviewThreads falls back to gh api" {
  seed
  # shellcheck disable=SC2016
  stub_forged 'exit 1' 'cat "$GH_VIEW"; exit 0'
  printf '%s\n' '2026-08-05T10:00:00Z' >"$GH_THREADS"
  run run_pr_watch 42 --repo o/r --timeout 30 --interval 1
  [ "$status" -eq 0 ]
  grep -q '^api' "$STUB_LOG"
  echo "$output" | jq -e '.state.thread_at == "2026-08-05T10:00:00Z" and .state.thread_n == 1'
}

@test "forged: a failing forged pr falls back to gh and gh api" {
  stub_forged 'exit 1' 'exit 1'
  seed
  set_view bbb22 OPEN SUCCESS
  printf '%s\n' '2026-08-05T10:00:00Z' >"$GH_THREADS"
  run run_pr_watch 42 --repo o/r --timeout 30 --interval 1
  [ "$status" -eq 0 ]
  echo "$output" | jq -e '.changed | index("head_sha") != null'
  grep -q '^pr view' "$STUB_LOG"
  grep -q '^api' "$STUB_LOG"
}

@test "forged: a poll after a forged event reads fresh, one after an interval timeout does not" {
  seed
  rm -f "$BATS_TEST_TMPDIR/forged-pr.log"
  unset PR_WATCH_CLOCK
  stub_forged 'echo "{}"; exec sleep 30' "$PR_BODY"
  run --separate-stderr run_pr_watch 42 --repo o/r --timeout 3 --interval 30
  [ "$status" -eq 0 ]
  sed -n 2p "$BATS_TEST_TMPDIR/forged-pr.log" | grep -q -- '--max-age 0'

  rm -f "$BATS_TEST_TMPDIR/forged-pr.log"
  stub_forged 'exec sleep 30' "$PR_BODY"
  run --separate-stderr run_pr_watch 42 --repo o/r --timeout 3 --interval 1
  [ "$status" -eq 0 ]
  [ "$(wc -l <"$BATS_TEST_TMPDIR/forged-pr.log")" -ge 2 ]
  run ! grep -q -- '--max-age' <(sed -n 2p "$BATS_TEST_TMPDIR/forged-pr.log")
}
