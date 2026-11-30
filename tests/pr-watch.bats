bats_require_minimum_version 1.5.0 # `run --separate-stderr`

setup() {
  load helpers
  PR_WATCH="$BATS_TEST_DIRNAME/../adapters/core/pr-watch.sh"
  run_pr_watch() { bash -euo pipefail "$PR_WATCH" "$@"; }
  run_crew() { "$CREW" "$@"; }
  setup_repo
  # The cursor lives under $XDG_DATA_HOME — keep it out of the developer's own.
  export XDG_DATA_HOME="$BATS_TEST_TMPDIR/data"
  # Virtual clock: parks advance instantly instead of sleeping real seconds.
  export PR_WATCH_CLOCK="$BATS_TEST_TMPDIR/clock"
  unset CREW_ID
  stub_gh
  # Never reach a real forged daemon: the default stream is down.
  stub_forged 'exit 1'
}

teardown() {
  teardown_repo
}

# gh stub serving the two calls a poll makes, each from a file the test rewrites
# between runs. $GH_THREADS holds what the real `gh api -q` would print — one
# timestamp per review-thread comment — because gh, not pr-watch, applies -q.
stub_gh() {
  stub_bin gh
  cat >"$STUB_DIR/gh" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_LOG"
case "$1" in
pr) cat "$GH_VIEW" ;;
api) cat "$GH_THREADS" ;;
esac
exit 0
EOF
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
  cat >"$STUB_DIR/forged" <<EOF
#!/usr/bin/env bash
if [ "\$1" = pr ]; then
  echo "\$*" >>"$BATS_TEST_TMPDIR/forged-pr.log"
  ${2:-exit 1}
fi
echo "\$*" >>"$BATS_TEST_TMPDIR/forged.log"
$1
EOF
  chmod +x "$STUB_DIR/forged"
}

forged_calls() { wc -l <"$BATS_TEST_TMPDIR/forged.log" 2>/dev/null || echo 0; }

set_view() { # <head-sha> <state> <check-conclusion> [base-sha] [mergeable]
  local base="${4:-baseaaa}" mergeable="${5:-MERGEABLE}"
  cat >"$GH_VIEW" <<EOF
{"headRefOid":"$1","state":"$2","reviewDecision":"","latestReviews":[],
 "statusCheckRollup":[{"name":"check","status":"COMPLETED","conclusion":"$3"}],
 "comments":[],"baseRefOid":"$base","baseRefName":"main","mergeable":"$mergeable"}
EOF
}

# Seed the cursor: the first ever poll is a baseline, never an event.
# --separate-stderr: the park's end-of-timeout notice goes to stderr, and empty
# *stdout* is the contract a caller keys off.
seed() {
  run --separate-stderr run_pr_watch 42 --repo o/r --timeout 1 --interval 1
  [ "$status" -eq 0 ]
  [ -z "$output" ]
  [[ "$stderr" == *"park ended after 1s"* ]]
}

@test "the first park seeds the cursor and reports nothing" {
  seed
  [ -f "$XDG_DATA_HOME/crew/pr-watch/o/r/42.json" ]
}

@test "fires on a head SHA move" {
  seed
  set_view bbb22 OPEN SUCCESS
  run run_pr_watch 42 --repo o/r --timeout 30 --interval 1
  [ "$status" -eq 0 ]
  echo "$output" | jq -e '.changed == ["head_sha"] and .pr == 42 and .repo == "o/r"'
  echo "$output" | jq -e '.state.head_sha == "bbb22" and .was.head_sha == "aaa11"'
}

@test "fires on a new review-thread reply" {
  seed
  printf '%s\n' '2026-08-04T10:00:00Z' >"$GH_THREADS"
  run run_pr_watch 42 --repo o/r --timeout 30 --interval 1
  [ "$status" -eq 0 ]
  echo "$output" | jq -e '.changed | sort == ["thread_at","thread_n"]'
  echo "$output" | jq -e '.state.thread_n == 1'
}

@test "fires when the check rollup conclusion flips" {
  seed
  set_view aaa11 OPEN FAILURE
  run run_pr_watch 42 --repo o/r --timeout 30 --interval 1
  [ "$status" -eq 0 ]
  echo "$output" | jq -e '.changed == ["checks"] and .state.checks == "FAILURE"'
}

@test "one in-flight check keeps the rollup pending, not successful" {
  cat >"$GH_VIEW" <<'EOF'
{"headRefOid":"aaa11","state":"OPEN","reviewDecision":"","latestReviews":[],
 "statusCheckRollup":[{"name":"a","status":"COMPLETED","conclusion":"SUCCESS"},
                      {"name":"b","status":"IN_PROGRESS","conclusion":""}],
 "comments":[]}
EOF
  seed
  jq -e '.checks == "PENDING"' "$XDG_DATA_HOME/crew/pr-watch/o/r/42.json"
}

@test "fires when the base tip advances" {
  set_view aaa11 OPEN SUCCESS baseaaa MERGEABLE
  seed
  set_view aaa11 OPEN SUCCESS basebbb MERGEABLE
  run run_pr_watch 42 --repo o/r --timeout 30 --interval 1
  [ "$status" -eq 0 ]
  echo "$output" | jq -e '.changed == ["base_sha"]'
  echo "$output" | jq -e '.state.base_sha == "basebbb" and .was.base_sha == "baseaaa"'
}

@test "fires when mergeable flips to CONFLICTING" {
  set_view aaa11 OPEN SUCCESS baseaaa MERGEABLE
  seed
  set_view aaa11 OPEN SUCCESS baseaaa CONFLICTING
  run run_pr_watch 42 --repo o/r --timeout 30 --interval 1
  [ "$status" -eq 0 ]
  echo "$output" | jq -e '.changed == ["mergeable"]'
  echo "$output" | jq -e '.state.mergeable == "CONFLICTING" and .was.mergeable == "MERGEABLE"'
}

@test "an old cursor missing base_sha stays quiet until the base moves" {
  mkdir -p "$XDG_DATA_HOME/crew/pr-watch/o/r"
  jq -nc '{head_sha:"aaa11",state:"OPEN",review_decision:"",review_at:"",checks:"SUCCESS",thread_at:"",thread_n:0}' \
    >"$XDG_DATA_HOME/crew/pr-watch/o/r/42.json"
  set_view aaa11 OPEN SUCCESS baseaaa MERGEABLE
  run --separate-stderr run_pr_watch 42 --repo o/r --timeout 1 --interval 1
  [ "$status" -eq 0 ]
  [ -z "$output" ]
  jq -e '.base_sha == "baseaaa"' "$XDG_DATA_HOME/crew/pr-watch/o/r/42.json"
  set_view aaa11 OPEN SUCCESS basebbb MERGEABLE
  run run_pr_watch 42 --repo o/r --timeout 30 --interval 1
  [ "$status" -eq 0 ]
  echo "$output" | jq -e '.changed == ["base_sha"] and .was.base_sha == "baseaaa"'
}

@test "UNKNOWN mergeable is not an event and the cursor keeps the last known value" {
  set_view aaa11 OPEN SUCCESS baseaaa MERGEABLE
  seed
  set_view aaa11 OPEN SUCCESS baseaaa UNKNOWN
  run --separate-stderr run_pr_watch 42 --repo o/r --timeout 1 --interval 1
  [ "$status" -eq 0 ]
  [ -z "$output" ]
  jq -e '.mergeable == "MERGEABLE"' "$XDG_DATA_HOME/crew/pr-watch/o/r/42.json"
  set_view aaa11 OPEN SUCCESS baseaaa MERGEABLE
  run --separate-stderr run_pr_watch 42 --repo o/r --timeout 1 --interval 1
  [ "$status" -eq 0 ]
  [ -z "$output" ]
}

@test "fires when the PR merges" {
  seed
  set_view aaa11 MERGED SUCCESS
  run run_pr_watch 42 --repo o/r --timeout 30 --interval 1
  [ "$status" -eq 0 ]
  echo "$output" | jq -e '.changed == ["state"] and .state.state == "MERGED"'
}

@test "an unchanged poll reports nothing and exits 0" {
  seed
  run --separate-stderr run_pr_watch 42 --repo o/r --timeout 1 --interval 1
  [ "$status" -eq 0 ]
  [ -z "$output" ]
}

@test "the cursor prevents re-delivery across restarts" {
  seed
  set_view bbb22 OPEN SUCCESS
  run run_pr_watch 42 --repo o/r --timeout 30 --interval 1
  [ "$status" -eq 0 ]
  [ -n "$output" ]
  # Same state, fresh process: the event was already handed to a caller once.
  run --separate-stderr run_pr_watch 42 --repo o/r --timeout 1 --interval 1
  [ "$status" -eq 0 ]
  [ -z "$output" ]
}

@test "runs with CREW_ID unset and never touches the bus" {
  seed
  set_view bbb22 OPEN SUCCESS
  run run_pr_watch 42 --repo o/r --timeout 30 --interval 1
  [ "$status" -eq 0 ]
  [ -n "$output" ]
  [ ! -e "$(git rev-parse --path-format=absolute --git-common-dir)/crew" ]
}

@test "works with no git repo at all when --repo is given" {
  cd /
  run run_pr_watch 42 --repo o/r --timeout 1 --interval 1
  [ "$status" -eq 0 ]
  [ -f "$XDG_DATA_HOME/crew/pr-watch/o/r/42.json" ]
}

@test "derives the repo from the origin remote" {
  git remote add origin git@github.com:o/derived.git
  run run_pr_watch 42 --timeout 1 --interval 1
  [ "$status" -eq 0 ]
  [ -f "$XDG_DATA_HOME/crew/pr-watch/o/derived/42.json" ]
}

@test "aborts without a PR number" {
  run run_pr_watch --repo o/r
  [ "$status" -eq 1 ]
  [[ "$output" == *"usage: pr-watch"* ]]
}

@test "rejects an unbounded park" {
  run run_pr_watch 42 --repo o/r --timeout 0
  [ "$status" -eq 1 ]
  [[ "$output" == *"must be > 0"* ]]
}

@test "rejects an unknown flag" {
  run run_pr_watch 42 --bogus
  [ "$status" -eq 1 ]
  [[ "$output" == *"unknown arg"* ]]
}

@test "a first poll that cannot read the PR fails loudly" {
  cat >"$STUB_DIR/gh" <<'EOF'
#!/usr/bin/env bash
exit 1
EOF
  chmod +x "$STUB_DIR/gh"
  run run_pr_watch 42 --repo o/r --timeout 1 --interval 1
  [ "$status" -eq 1 ]
  [[ "$output" == *"could not read PR 42"* ]]
}

@test "crew pr-watch posts the event to the crew's dispatcher" {
  seed
  set_view bbb22 OPEN SUCCESS
  # crew shells out to `pr-watch` on PATH; point that at the source under test.
  cat >"$STUB_DIR/pr-watch" <<EOF
#!/usr/bin/env bash
exec bash -euo pipefail "$PR_WATCH" "\$@"
EOF
  chmod +x "$STUB_DIR/pr-watch"

  CREW_ID=c1 run run_crew pr-watch 42 --repo o/r --timeout 30 --interval 1
  [ "$status" -eq 0 ]
  [ -n "$output" ]
  log="$(git rev-parse --path-format=absolute --git-common-dir)/crew/events.jsonl"
  run jq -r 'select(.kind=="msg") | "\(.from)|\(.to)|\(.body | fromjson | .changed[0])"' "$log"
  [ "$output" = "pr-watch:42|dispatcher:c1|head_sha" ]
}

@test "crew pr-watch posts nothing when the park times out" {
  seed
  cat >"$STUB_DIR/pr-watch" <<EOF
#!/usr/bin/env bash
exec bash -euo pipefail "$PR_WATCH" "\$@"
EOF
  chmod +x "$STUB_DIR/pr-watch"

  CREW_ID=c1 run --separate-stderr run_crew pr-watch 42 --repo o/r --timeout 1 --interval 1
  [ "$status" -eq 0 ]
  [ -z "$output" ]
  [ ! -f "$(git rev-parse --path-format=absolute --git-common-dir)/crew/events.jsonl" ]
}

@test "crew pr-watch exits with the child's status and posts nothing" {
  # The arm ran under `set -e`, so a failed park ended it with the child's status
  # — before the post and before the print, the partial stdout included.
  cat > "$STUB_DIR/pr-watch" <<'SH'
#!/usr/bin/env bash
echo '{"pr":42,"changed":["head_sha"]}'
echo 'gh: something went wrong' >&2
exit 3
SH
  chmod +x "$STUB_DIR/pr-watch"
  run env CREW_ID=c1 PATH="$STUB_DIR:$PATH" "$CREW" pr-watch 42
  [ "$status" -eq 3 ]
  [[ "$output" == *"gh: something went wrong"* ]]
  [[ "$output" != *'"changed"'* ]]
  [ ! -f "$(git rev-parse --path-format=absolute --git-common-dir)/crew/events.jsonl" ]
}

@test "default clock: a 1s park really waits" {
  unset PR_WATCH_CLOCK
  t0=$SECONDS
  run --separate-stderr run_pr_watch 42 --repo o/r --timeout 1 --interval 1
  [ "$status" -eq 0 ]
  [[ "$stderr" == *"park ended after 1s"* ]]
  [ $((SECONDS - t0)) -ge 1 ]
}

@test "forged: an event wakes the watcher before the interval and the re-poll decides" {
  seed
  set_view bbb22 OPEN SUCCESS
  unset PR_WATCH_CLOCK
  stub_forged 'echo "{}"; exec sleep 30'
  t0=$SECONDS
  run run_pr_watch 42 --repo o/r --timeout 60 --interval 30
  [ "$status" -eq 0 ]
  echo "$output" | jq -e '.changed == ["head_sha"]'
  [ $((SECONDS - t0)) -lt 15 ]
}

@test "forged: an event with an unchanged fingerprint does not emit" {
  seed
  unset PR_WATCH_CLOCK
  stub_forged '[ "$(wc -l <"$BATS_TEST_TMPDIR/forged.log")" -gt 1 ] || echo "{}"; exec sleep 30'
  run --separate-stderr run_pr_watch 42 --repo o/r --timeout 2 --interval 1
  [ "$status" -eq 0 ]
  [ -z "$output" ]
  [[ "$stderr" == *"park ended"* ]]
  [ "$(forged_calls)" -ge 1 ]
  [ "$(forged_calls)" -le 5 ]
}

@test "forged: SIGTERM mid-park exits promptly and leaves no forged child" {
  seed
  unset PR_WATCH_CLOCK
  stub_forged 'echo $$ >"$BATS_TEST_TMPDIR/forged.pid"; exec sleep 46'
  export BATS_TEST_TMPDIR
  bash -euo pipefail "$PR_WATCH" 42 --repo o/r --timeout 60 --interval 30 >/dev/null 2>&1 &
  w=$!
  for _ in 1 2 3 4 5 6 7 8 9 10; do
    [ -s "$BATS_TEST_TMPDIR/forged.pid" ] && break
    sleep 0.5
  done
  [ -s "$BATS_TEST_TMPDIR/forged.pid" ]
  kill "$w"
  t0=$SECONDS
  wait "$w" || true
  [ $((SECONDS - t0)) -lt 5 ]
  p=$(cat "$BATS_TEST_TMPDIR/forged.pid")
  for _ in 1 2 3 4 5 6 7 8 9 10; do
    kill -0 "$p" 2>/dev/null || break
    sleep 0.2
  done
  ! kill -0 "$p" 2>/dev/null
}

@test "forged: a stream that exits at once falls back to sleeping, not a tight loop" {
  seed
  unset PR_WATCH_CLOCK
  stub_forged 'exit 1'
  run --separate-stderr run_pr_watch 42 --repo o/r --timeout 3 --interval 1
  [ "$status" -eq 0 ]
  [ -z "$output" ]
  [ "$(forged_calls)" -ge 1 ]
  [ "$(forged_calls)" -le 5 ]
}

@test "forged: no forged child outlives the watcher" {
  seed
  unset PR_WATCH_CLOCK
  stub_forged 'echo "{}"; exec sleep 47'
  run --separate-stderr run_pr_watch 42 --repo o/r --timeout 2 --interval 1
  [ "$status" -eq 0 ]
  run pgrep -f "[s]leep 47"
  [ "$status" -ne 0 ]
}

@test "no forged on PATH behaves as before" {
  seed
  unset PR_WATCH_CLOCK
  bin="$BATS_TEST_TMPDIR/nobin"
  mkdir -p "$bin"
  for t in bash jq git sed sort tail grep cat mktemp mv sleep timeout mkdir rm env mkfifo kill date wc head; do
    ln -s "$(command -v "$t")" "$bin/$t"
  done
  cp "$STUB_DIR/gh" "$bin/gh"
  rm -f "$BATS_TEST_TMPDIR/forged.log"
  set_view bbb22 OPEN SUCCESS
  PATH="$bin" run bash -euo pipefail "$PR_WATCH" 42 --repo o/r --timeout 5 --interval 1
  [ "$status" -eq 0 ]
  echo "$output" | jq -e '.changed == ["head_sha"]'
  [ ! -e "$BATS_TEST_TMPDIR/forged.log" ]
}
