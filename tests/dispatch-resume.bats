bats_require_minimum_version 1.5.0 # `run !`

setup() {
  load helpers
  RESUME="$BATS_TEST_DIRNAME/../adapters/core/dispatch-resume.sh"
  export CREW_REAL="$CREW_GO_BIN"
  run_resume() { bash -euo pipefail "$RESUME" "$@"; }
  setup_repo
  export HOME="$TEST_REPO"
  unset DISPATCH_PROFILE CREW_ID TMUX_PANE CLAUDE_CONFIG_DIR PI_CODING_AGENT_DIR
  stub_tmux_no_pane
  stub_bin crew
  # engine-cmd needs real matching (mirrors crew.sh's own _is_engine_cmd,
  # #111): everything else in dispatch-resume.sh only cares that the call was
  # made, so it keeps the generic log-and-succeed behaviour stub_bin gave it.
  cat >"$STUB_DIR/crew" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_LOG"
if [ "$1" = pi-agent-dir ]; then exec "$CREW_REAL" pi-agent-dir; fi
if [ "$1" = resolve-target ]; then exec "$CREW_REAL" "$@"; fi
[ "$1" != role-watch ] || printf 'CREW_ID=%s\n' "$CREW_ID" >>"$STUB_LOG"
if [ "$1 ${2:-}" = "sup session" ]; then
  # A failing probe answers STUB_SUP_PROBE_RC with STUB_SUP_PROBE_ERR; a plain
  # read or a passing probe prints STUB_SUP_SESSION's file (a no-sup-dir answer
  # without one).
  case " $* " in
  *" --probe "*)
    if [ "${STUB_SUP_PROBE_RC:-0}" -ne 0 ]; then
      [ -z "${STUB_SUP_PROBE_ERR:-}" ] || printf '%s\n' "$STUB_SUP_PROBE_ERR" >&2
      exit "$STUB_SUP_PROBE_RC"
    fi
    ;;
  esac
  if [ -n "${STUB_SUP_SESSION:-}" ]; then cat "$STUB_SUP_SESSION"; else echo '{"dir":"/sup","state":"none"}'; fi
  exit 0
fi
[ "$1 ${2:-}" != "sup stop" ] || exit "${STUB_SUP_STOP_RC:-0}"
if [ "$1" = where ]; then
  # The crew's log resolves for real (the suite's temp XDG_STATE_HOME): the
  # legacy path unless a test registers a layout-2 crew.
  case "${2:-}" in --log | --dir) exec "$CREW_REAL" "$@" ;; esac
  [ -z "${STUB_WHERE_LIVE:-}" ] || { echo "iris — main:3.1 (lead pane)   jump: ! tmux switch-client -t %9"; exit 0; }
  exit 1
fi
if [ "$1" = engine-cmd ]; then
  # A headless lead pane runs crew: live only with exactly pid + the stamp STUB_SUP_LIVE names.
  [ "${2:-}" != crew ] || { [ $# -eq 4 ] && [ -n "$4" ] && [ "$4" = "${STUB_SUP_LIVE:-}" ]; exit; }
  c="${2#.}"
  c="${c%-wrapped}"
  case "$c" in
  agy | claude | codex | cursor-agent | node | pi) exit 0 ;;
  esac
  exit 1
fi
exit 0
EOF
  chmod +x "$STUB_DIR/crew"
  stub_bin gh
  cat >"$STUB_DIR/dispatch" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_LOG"
[ -z "${DISPATCH_CHROME_SELF:-}" ] || printf 'DISPATCH_CHROME_SELF=%s\n' "$DISPATCH_CHROME_SELF" >>"$STUB_LOG"
[ -z "${DISPATCH_CLASS_SIGIL:-}" ] || printf 'DISPATCH_CLASS_SIGIL=%s\n' "$DISPATCH_CLASS_SIGIL" >>"$STUB_LOG"
[ -z "${DISPATCH_TRIAL:-}" ] || printf 'DISPATCH_TRIAL=%s\n' "$DISPATCH_TRIAL" >>"$STUB_LOG"
[ -n "${DISPATCH_PRECHECK:-}" ] || exit 0
[ -z "${CREW_WORKER_ID:-}" ] || printf 'PRECHECK_CREW_WORKER_ID=%s\n' "$CREW_WORKER_ID" >>"$STUB_LOG"
[ -z "${STUB_PRECHECK_FAIL:-}" ] || {
  echo "dispatch: --effort ultra is codex-only; claude tops out at max" >&2
  exit 1
}
exit 0
EOF
  chmod +x "$STUB_DIR/dispatch"
  export DISPATCHER_PROTOCOL_DIR="$TEST_REPO/protocols"
  mkdir -p "$DISPATCHER_PROTOCOL_DIR"
  touch_worker_protocols "$DISPATCHER_PROTOCOL_DIR"
  touch "$DISPATCHER_PROTOCOL_DIR"/{EVIDENCE_REVIEW.md,GRID_PROTOCOL.md,REVIEW_TASK.md}
  # Stands in for the store path flake.nix bakes as @skillsDir@ (#225).
  export DISPATCHER_SKILLS_DIR="$TEST_REPO/harness-skills"
  mkdir -p "$DISPATCHER_SKILLS_DIR/spec-plan-critic"
  printf -- '---\nname: spec-plan-critic\ndescription: seeded\n---\n' \
    >"$DISPATCHER_SKILLS_DIR/spec-plan-critic/SKILL.md"
  # The cross-repo lane hint is a sourced shared lib; raw runs point the
  # override at the repo copy (flake.nix bakes the store path for builds).
  export CROSS_REPO_HINT_LIB="$BATS_TEST_DIRNAME/../adapters/core/cross-repo-hint.sh"
  export CLAUDE_WORKER_SETTINGS_LIB="$BATS_TEST_DIRNAME/../adapters/core/claude-worker-settings.sh"
  git commit --allow-empty -qm init
}

teardown() { teardown_repo; }

# wait_for_log <pattern> — poll $STUB_LOG for a line written by a backgrounded
# stub (the nohup'd stall-watch). Fails the test after ~2s.
wait_for_log() {
  local i
  for i in $(seq 1 40); do
    grep -qE "$1" "$STUB_LOG" && return 0
    sleep 0.05
  done
  echo "wait_for_log: never saw '$1' in $STUB_LOG" >&2
  cat "$STUB_LOG" >&2
  return 1
}

# Default tmux stub: no pane sits at the worktree, so placement resolution
# takes the create-a-window path. Individual tests override $STUB_DIR/tmux
# when they need the reuse path instead.
stub_tmux_no_pane() {
  stub_bin tmux
  cat >"$STUB_DIR/tmux" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_LOG"
case "$1" in
list-panes) : ;;
new-window) printf '%s %s\n' '%99' '%99' ;;
display-message)
  case "$*" in
  *'#{session_name}'*) printf '%s\n' "${STUB_SESSION_NAME:-main}" ;;
  *'#{pid}:#{start_time}'*) printf '%s\n' "${STUB_TMUX_SERVER-4321:8765}" ;;
  *) printf '%s\n' '80 24 on' ;;
  esac
  ;;
esac
exit 0
EOF
  chmod +x "$STUB_DIR/tmux"
}

# anchor_path_for <wt> — the dispatcher-owned anchor path for <wt>, as
# dispatch-resume.sh's _worktree_anchor_path computes it.
anchor_path_for() {
  local key
  key="$(printf %s "$(realpath -e "$1")" | sha256sum | cut -c1-64)"
  printf '%s/crew/worktrees/%s\n' "$XDG_DATA_HOME" "$key"
}

# write_anchor <wt> [crew_dir] [branch] [gitdir] — write the dispatcher-owned
# anchor entry that dispatch-resume.sh's #518 check reads, keyed by <wt>'s own
# realpath. Defaults mirror a genuine worktree of $TEST_REPO.
write_anchor() {
  local wt="$1" cdir="${2:-}" br="${3:-}" gdir="${4:-}" path
  [ -n "$cdir" ] || cdir="$(realpath -m "$TEST_REPO/.git/crew")"
  [ -n "$br" ] || br="$(git -C "$wt" branch --show-current)"
  [ -n "$gdir" ] || gdir="$(realpath -e "$(git -C "$wt" rev-parse --absolute-git-dir)")"
  path="$(anchor_path_for "$wt")"
  mkdir -p "$(dirname "$path")"
  printf '%s\n%s\n%s\n%s\n' "$(realpath -e "$wt")" "$cdir" "$br" "$gdir" >"$path"
}

# _worker_task_doc <dir> <branch> [extra header lines...] — the task document a
# live worker's worktree carries, as dispatch writes it.
_worker_task_doc() {
  local dir="$1" br="$2"
  shift 2
  {
    printf 'tier: standard\nkind: implement\ndraft: false\n'
    printf 'engine: claude\nmodel: sonnet\neffort: medium\nmcp: \n'
    printf 'plan: required\ntitle: a thing\nCloses #7\n'
    printf 'dispatcher_pane: %%3\ncrew_dir: %s/.git/crew\ncrew_id: c1\n' "$TEST_REPO"
    printf 'agent_name: iris\nworker_id: worker:%s#s1-99\n' "$br"
    for extra in "$@"; do printf '%s\n' "$extra"; done
    printf '\n## Task\n\nthe original body\n'
  } >"$dir/WORKER_TASK.md"
}

# A worktree that looks like a live worker's: its own branch, its own
# directory, and a task document with a full header.
setup_worker_wt() { # [extra header lines...]
  git -C "$TEST_REPO" worktree add -q -b feat/7-a-thing "$TEST_REPO/wt" HEAD
  WT="$TEST_REPO/wt"
  _worker_task_doc "$WT" feat/7-a-thing "$@"
  export WT
  write_anchor "$WT"
  seed_git_baseline
}

# setup_second_wt <branch> [extra header lines...] — a second worker worktree of
# the same repo, for a test that needs two leads. Moves WT to it the way
# setup_worker_wt does; both share one crew dir, as two worktrees of one repo do.
setup_second_wt() {
  local br="$1"
  shift
  WT="$TEST_REPO/wt-2"
  git -C "$TEST_REPO" worktree add -q -b "$br" "$WT" HEAD
  _worker_task_doc "$WT" "$br" "$@"
  export WT
  write_anchor "$WT"
}

# #817: `dispatch resume --help` is a grouped screen, not the one-line synopsis.
# The flag list comes from this file's own parse arms, and each flag has to own
# a line of the help — anchored, because the synopsis repeats every flag.
@test "resume --help and -h list every flag it parses and exit 0 (#817)" {
  local form flag missing
  for form in --help -h; do
    run run_resume "$form"
    [ "$status" -eq 0 ] || { echo "$form: status $status"; return 1; }
    [[ "$output" == *"usage: dispatch resume"* ]] || { echo "$form: no synopsis"; return 1; }
    missing=()
    while IFS= read -r flag; do
      grep -Eq "^  ${flag}([ =]|\$)" <<<"$output" || missing+=("$flag")
    done < <(grep -E '^  --[a-z-]+\)' "$RESUME" | sed -E 's/^  (--[a-z-]+)\).*/\1/' | sort -u)
    [ "${#missing[@]}" -eq 0 ] || { echo "$form missing: ${missing[*]}"; return 1; }
  done
}

@test "resume --help lists the target forms and an example (#817)" {
  run run_resume --help
  [ "$status" -eq 0 ]
  local need
  for need in 'worker:<branch>#<session>' 'a codename' 'a branch' 'dispatch resume' 'dispatch-wt'; do
    grep -Fq -- "$need" <<<"$output" || { echo "help missing: $need"; return 1; }
  done
}

# The help path must stay above every lookup a broken environment can fail — a
# bare directory, no crew id, no settings file.
@test "resume --help works with no repo, crew id or settings file (#817)" {
  local sandbox
  sandbox="$BATS_TEST_TMPDIR/norepo"
  mkdir -p "$sandbox"
  (
    cd "$sandbox" || exit 1
    env -u CREW_ID -u CREW_WORKER_ID -u CREW_REAL \
      HOME="$sandbox/home" XDG_CONFIG_HOME="$sandbox/config" XDG_DATA_HOME="$sandbox/data" \
      bash -euo pipefail "$(realpath "$RESUME")" --help
  ) >"$sandbox/out" 2>"$sandbox/err"
  [ -s "$sandbox/out" ]
  grep -q '^usage: dispatch resume' "$sandbox/out"
  if [ -s "$sandbox/err" ]; then
    echo "stderr: $(cat "$sandbox/err")"
    return 1
  fi
}

@test "refuses outside a worktree carrying a task document" {
  run run_resume
  [ "$status" -eq 1 ]
  [[ "$output" == *"no WORKER_TASK.md"* ]]
  [[ "$output" == *"dispatch <tier> <model>"* ]]
}

@test "refuses in the primary worktree even with a task document" {
  printf 'engine: claude\nmodel: sonnet\neffort: medium\ncrew_id: c1\n' >"$TEST_REPO/WORKER_TASK.md"
  run run_resume
  [ "$status" -eq 1 ]
  [[ "$output" == *"primary worktree"* ]]
}

@test "warns when WORKER_TASK.md is tracked on the branch" {
  setup_worker_wt
  git -C "$WT" add -f WORKER_TASK.md
  git -C "$WT" commit -qm 'a worker tracked its task doc'
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  [[ "$output" == *"WORKER_TASK.md is tracked on this branch"* ]]
  [[ "$output" == *"git rm --cached WORKER_TASK.md"* ]]
}

@test "warns when WORKER_TASK.md is tracked, even from a subdirectory" {
  setup_worker_wt
  git -C "$WT" add -f WORKER_TASK.md
  git -C "$WT" commit -qm 'a worker tracked its task doc'
  mkdir -p "$WT/sub"
  cd "$WT/sub"
  run run_resume
  [ "$status" -eq 0 ]
  [[ "$output" == *"WORKER_TASK.md is tracked on this branch"* ]]
}

@test "does not warn when WORKER_TASK.md is untracked on the branch" {
  setup_worker_wt
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  [[ "$output" != *"WORKER_TASK.md is tracked"* ]]
}

@test "resume excludes WORKER_TASK.md in the anchored common dir, not a worker-swapped .git (#633)" {
  setup_worker_wt
  git init -q "$BATS_TEST_TMPDIR/fake"
  # `crew identity` runs after the record check and before the exclude append;
  # the stub swaps the worktree's gitfile for a standalone repo in that window.
  cat >"$STUB_DIR/crew" <<EOF
#!/usr/bin/env bash
printf '%s\n' "\$*" >>"\$STUB_LOG"
if [ "\$1" = identity ] && [ ! -e "$BATS_TEST_TMPDIR/swapped" ]; then
  : >"$BATS_TEST_TMPDIR/swapped"
  rm "$WT/.git"
  mv "$BATS_TEST_TMPDIR/fake/.git" "$WT/.git"
fi
exit 0
EOF
  cd "$WT"
  run run_resume
  [ -e "$BATS_TEST_TMPDIR/swapped" ]
  [ "$status" -eq 0 ]
  [ "$(grep -cxF WORKER_TASK.md "$TEST_REPO/.git/info/exclude")" -eq 1 ]
  ! grep -qxF WORKER_TASK.md "$WT/.git/info/exclude"
}

@test "resume refuses a worktree whose admin dir has a config.worktree (#539)" {
  # #539: per-worktree config lives in the admin dir and is still read under
  # an anchored gitdir; it can carry keys no -c list enumerates, so resume
  # must refuse outright rather than try to filter it.
  setup_worker_wt
  cat >"$BATS_TEST_TMPDIR/hit.sh" <<EOF
#!/usr/bin/env bash
touch "$BATS_TEST_TMPDIR/SENTINEL"
EOF
  chmod +x "$BATS_TEST_TMPDIR/hit.sh"
  git -C "$TEST_REPO" config extensions.worktreeConfig true
  git -C "$WT" config --worktree core.fsmonitor "$BATS_TEST_TMPDIR/hit.sh"
  cd "$WT"
  run run_resume
  [ "$status" -eq 1 ]
  [[ "$output" == *"config.worktree"* ]]
  [ ! -e "$BATS_TEST_TMPDIR/SENTINEL" ]
}

@test "resume guards the worktree's config.worktree at entry (#585)" {
  setup_worker_wt
  git -C "$TEST_REPO" config extensions.worktreeConfig true
  seed_git_baseline
  git -C "$WT" config --worktree core.fsmonitor /evil
  before="$(cksum "$WT/WORKER_TASK.md")"
  cd "$WT"
  run run_resume
  [ "$status" -eq 1 ]
  [[ "$output" == *core.fsmonitor* ]]
  [[ "$output" != *"could not read the index"* ]]
  [ "$(cksum "$WT/WORKER_TASK.md")" = "$before" ]
}

@test "resume accepts a relative .git/hooks against an absolute baseline from its linked worktree (#638)" {
  setup_worker_wt
  git -C "$TEST_REPO" config core.hooksPath "$(realpath -e "$TEST_REPO/.git")/hooks"
  seed_git_baseline
  git -C "$TEST_REPO" config core.hooksPath .git/hooks
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  [[ "$output" != *"refusing git"* ]]
}

@test "resume still refuses a drifted key under a relative .git/hooks (#638)" {
  setup_worker_wt
  git -C "$TEST_REPO" config core.hooksPath "$(realpath -e "$TEST_REPO/.git")/hooks"
  seed_git_baseline
  git -C "$TEST_REPO" config core.hooksPath .git/hooks
  git -C "$TEST_REPO" config core.fsmonitor /evil
  cd "$WT"
  run run_resume
  [ "$status" -eq 1 ]
  [[ "$output" == *core.fsmonitor* ]]
  run ! grep -qi 'refusing git: core.hookspath' <<<"$output"
}

@test "resume refuses on a worker-planted include (#557)" {
  # #557: a worker's `git config include.path <file>` in the worktree writes
  # the COMMON config that dispatcher-run git (here, resume's own ls-files
  # and status calls) reads; a key planted after the baseline was seeded
  # must refuse resume outright.
  setup_worker_wt
  cat >"$BATS_TEST_TMPDIR/hit.sh" <<EOF
#!/usr/bin/env bash
touch "$BATS_TEST_TMPDIR/SENTINEL"
EOF
  chmod +x "$BATS_TEST_TMPDIR/hit.sh"
  cat >"$BATS_TEST_TMPDIR/include.gitconfig" <<EOF
[filter "x"]
	smudge = $BATS_TEST_TMPDIR/hit.sh
EOF
  git -C "$TEST_REPO" config include.path "$BATS_TEST_TMPDIR/include.gitconfig"
  cd "$WT"
  run run_resume
  [ "$status" -eq 1 ]
  [[ "$output" == *"include.path"* ]]
}

@test "resume refuses without a git-config baseline and never records one (#557)" {
  # #557: only a dispatch records the baseline. Resume runs later, once
  # workers exist, so a baseline it recorded could trust a worker's key.
  setup_worker_wt
  rm "$TEST_REPO/.git/crew/git-config-baseline"
  cd "$WT"
  run run_resume
  [ "$status" -eq 1 ]
  [[ "$output" == *"no git-config baseline"* ]]
  [ ! -e "$TEST_REPO/.git/crew/git-config-baseline" ]
}

@test "refuses on a detached HEAD" {
  setup_worker_wt
  git -C "$WT" checkout -q --detach
  cd "$WT"
  run run_resume
  [ "$status" -eq 1 ]
  [[ "$output" == *"detached HEAD"* ]]
}

@test "resume accepts an anchor record with a fifth line (crew id)" {
  setup_worker_wt
  printf 'c1\n' >>"$(anchor_path_for "$WT")"
  [ "$(wc -l <"$(anchor_path_for "$WT")")" -eq 5 ]
  stub_tmux_with_pane_at_wt '@4' '%8' '' fish
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  grep -q 'send-keys' "$STUB_LOG"
}

@test "refuses resume when the header crew id does not match the anchor's fifth line" {
  setup_worker_wt
  printf 'c1\n' >>"$(anchor_path_for "$WT")"
  sed -i 's/^crew_id: c1$/crew_id: forged/' "$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' '' fish
  cd "$WT"
  run run_resume
  [ "$status" -eq 1 ]
  [[ "$output" == *"crew id (forged) does not match the dispatcher's record (c1)"* ]]
  run ! grep -q 'send-keys' "$STUB_LOG"
}

@test "resume accepts a layout-1 header crew id against a four-line anchor" {
  setup_worker_wt
  [ "$(wc -l <"$(anchor_path_for "$WT")")" -eq 4 ]
  sed -i 's/^crew_id: c1$/crew_id: c2/' "$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' '' fish
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  grep -q 'send-keys' "$STUB_LOG"
}

@test "resume passes the anchor check when a tag shares the branch name (#688)" {
  setup_worker_wt
  git -C "$TEST_REPO" tag feat/7-a-thing
  stub_tmux_with_pane_at_wt '@4' '%8' '' fish
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  grep -q 'send-keys' "$STUB_LOG"
}

# _assert_refused_before_discovery <status var already run> — no precheck, no
# window/pane action happened: the anchor check must run before all of them.
_assert_refused_before_discovery() {
  [ "$status" -eq 1 ]
  [ -f "$STUB_LOG" ] || return 0
  if grep -qE '^standard sonnet |new-window|set-window-option|send-keys' "$STUB_LOG"; then
    return 1
  fi
}

@test "refuses resume with no dispatcher anchor for the worktree (#518)" {
  setup_worker_wt
  rm -f "$(anchor_path_for "$WT")"
  cd "$WT"
  run run_resume
  _assert_refused_before_discovery
  [[ "$output" == *"no dispatcher record for $WT"* ]]
  [[ "$output" == *"re-dispatch the task"* ]]
}

@test "refuses when the gitlink points at a worker-built admin dir (crew dir mismatch, #518)" {
  setup_worker_wt
  # A fake repo with the same branch name, so HEAD still resolves — the point
  # under test is a crew-dir mismatch, not a broken HEAD.
  git init -q -b main "$BATS_TEST_TMPDIR/fake"
  git -C "$BATS_TEST_TMPDIR/fake" config user.email test@example.com
  git -C "$BATS_TEST_TMPDIR/fake" config user.name test
  git -C "$BATS_TEST_TMPDIR/fake" commit -q --allow-empty -m init
  git -C "$BATS_TEST_TMPDIR/fake" branch feat/7-a-thing
  admin="$(git -C "$WT" rev-parse --absolute-git-dir)"
  cp -r "$admin" "$BATS_TEST_TMPDIR/fake-admin"
  realpath -e "$BATS_TEST_TMPDIR/fake/.git" >"$BATS_TEST_TMPDIR/fake-admin/commondir"
  printf 'gitdir: %s\n' "$BATS_TEST_TMPDIR/fake-admin" >"$WT/.git"
  cd "$WT"
  run run_resume
  _assert_refused_before_discovery
  [[ "$output" == *"this worktree's crew dir"* ]]
  [[ "$output" == *"does not match the dispatcher's record"* ]]
}

@test "refuses when the gitlink points at another genuine worktree's admin dir (#518)" {
  setup_worker_wt
  git -C "$TEST_REPO" worktree add -q -b feat/8-other "$TEST_REPO/wt2" HEAD
  admin2="$(git -C "$TEST_REPO/wt2" rev-parse --absolute-git-dir)"
  printf 'gitdir: %s\n' "$admin2" >"$WT/.git"
  cd "$WT"
  run run_resume
  _assert_refused_before_discovery
  [[ "$output" == *"does not match the dispatcher's record"* ]]
  [[ "$output" == *"this worktree's branch"* || "$output" == *"this worktree's git dir"* ]]
}

@test "refuses when HEAD is switched to another branch (#518)" {
  setup_worker_wt
  git -C "$TEST_REPO" branch other-branch
  git -C "$WT" symbolic-ref HEAD refs/heads/other-branch
  cd "$WT"
  run run_resume
  _assert_refused_before_discovery
  [[ "$output" == *"this worktree's branch (other-branch)"* ]]
  [[ "$output" == *"does not match the dispatcher's record (feat/7-a-thing)"* ]]
}

@test "refuses when the anchor file is a symlink (#518)" {
  setup_worker_wt
  path="$(anchor_path_for "$WT")"
  mv "$path" "$BATS_TEST_TMPDIR/anchor-real"
  ln -s "$BATS_TEST_TMPDIR/anchor-real" "$path"
  cd "$WT"
  run run_resume
  _assert_refused_before_discovery
  [[ "$output" == *"no dispatcher record for $WT"* ]]
}

@test "refuses when the header lacks the launch tuple" {
  setup_worker_wt
  printf 'tier: standard\ncrew_id: c1\n' >"$WT/WORKER_TASK.md"
  cd "$WT"
  run run_resume
  [ "$status" -eq 1 ]
  [[ "$output" == *"header is missing"* ]]
  [[ "$output" == *"engine"* ]]
}

@test "aborts before scaffolding when a required protocol file is missing" {
  setup_worker_wt
  cd "$WT"
  export DISPATCHER_PROTOCOL_DIR="$TEST_REPO/protocols-incomplete"
  mkdir -p "$DISPATCHER_PROTOCOL_DIR"
  touch "$DISPATCHER_PROTOCOL_DIR/WORKER_PROTOCOL.md"
  run run_resume
  [ "$status" -eq 1 ]
  [[ "$output" == *"EVIDENCE_REVIEW.md"* ]]
  [[ "$output" == *"$DISPATCHER_PROTOCOL_DIR"* ]]
  if [ -f "$STUB_LOG" ]; then run grep -q 'new-window' "$STUB_LOG"; [ "$status" -ne 0 ]; fi

  # Only a claude lead appends the claude render, so only it requires that file.
  # The phase sources a codex lead reads exist; no render does.
  touch "$DISPATCHER_PROTOCOL_DIR/EVIDENCE_REVIEW.md"
  touch "$DISPATCHER_PROTOCOL_DIR"/{WORKER_PROTOCOL,WORKER_GRID,WORKER_REBASE,WORKER_PLAN,WORKER_EXECUTE,WORKER_REVIEW,WORKER_SHIP}.md
  run run_resume
  [ "$status" -eq 1 ]
  [[ "$output" == *"WORKER_PROTOCOL.claude.md"* ]]
  [[ "$output" == *"$DISPATCHER_PROTOCOL_DIR"* ]]
  if [ -f "$STUB_LOG" ]; then run grep -q 'send-keys' "$STUB_LOG"; [ "$status" -ne 0 ]; fi
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  sed -i -e "s/^engine: .*/engine: codex/" -e "s|^model: .*|model: gpt-5.6-terra|" -e "s/^effort: .*/effort: medium/" "$WT/WORKER_TASK.md"
  DISPATCH_PROFILE=work run run_resume
  [ "$status" -eq 0 ]
  grep -q 'send-keys' "$STUB_LOG"
}

@test "a pi resume aborts before scaffolding when WORKER_PROTOCOL.pi.md is missing" {
  setup_worker_wt
  cd "$WT"
  sed -i -e 's/^engine: claude/engine: pi/' -e 's|^model: sonnet|model: openrouter/deepseek/deepseek-v4-flash|' "$WT/WORKER_TASK.md"
  export DISPATCHER_PROTOCOL_DIR="$TEST_REPO/protocols-no-pi-render"
  touch_worker_protocols "$DISPATCHER_PROTOCOL_DIR"
  touch "$DISPATCHER_PROTOCOL_DIR/EVIDENCE_REVIEW.md"
  rm "$DISPATCHER_PROTOCOL_DIR/WORKER_PROTOCOL.pi.md"
  run run_resume
  [ "$status" -eq 1 ]
  [[ "$output" == *"WORKER_PROTOCOL.pi.md"* ]]
  [[ "$output" == *"$DISPATCHER_PROTOCOL_DIR"* ]]
  if [ -f "$STUB_LOG" ]; then run grep -q 'send-keys' "$STUB_LOG"; [ "$status" -ne 0 ]; fi
}

@test "a claude resume aborts before scaffolding when a phase render is missing" {
  setup_worker_wt
  cd "$WT"
  export DISPATCHER_PROTOCOL_DIR="$TEST_REPO/protocols-no-phase-render"
  touch_worker_protocols "$DISPATCHER_PROTOCOL_DIR"
  touch "$DISPATCHER_PROTOCOL_DIR/EVIDENCE_REVIEW.md"
  rm "$DISPATCHER_PROTOCOL_DIR/WORKER_REVIEW.claude.md"
  run run_resume
  [ "$status" -eq 1 ]
  [[ "$output" == *"WORKER_REVIEW.claude.md"* ]]
  [[ "$output" == *"$DISPATCHER_PROTOCOL_DIR"* ]]
  if [ -f "$STUB_LOG" ]; then run grep -q 'send-keys' "$STUB_LOG"; [ "$status" -ne 0 ]; fi
}

@test "refuses a protocol dir whose content hashes to a different revision than the script marker" {
  setup_worker_wt
  cd "$WT"
  # Baked-marker simulation, mirroring flake.nix's replaceStrings (see
  # _substituted_dispatch in dispatch.bats).
  sed 's/@protocolRev@/0123456789abcdef/' "$RESUME" >"$BATS_TEST_TMPDIR/resume-subst.sh"
  export DISPATCHER_PROTOCOL_DIR="$TEST_REPO/protocols-mismatch"
  mkdir -p "$DISPATCHER_PROTOCOL_DIR"
  touch_worker_protocols "$DISPATCHER_PROTOCOL_DIR"
  touch "$DISPATCHER_PROTOCOL_DIR/EVIDENCE_REVIEW.md"
  rev_dir="$(_protocol_dir_rev "$DISPATCHER_PROTOCOL_DIR")"
  run bash -euo pipefail "$BATS_TEST_TMPDIR/resume-subst.sh"
  [ "$status" -eq 1 ]
  [[ "$output" == *"protocol directory version mismatch"* ]]
  [[ "$output" == *"0123456789abcdef"* ]]
  [[ "$output" == *"$rev_dir"* ]]
  [[ "$output" == *"$DISPATCHER_PROTOCOL_DIR"* ]]
  if [ -f "$STUB_LOG" ]; then run grep -q 'new-window' "$STUB_LOG"; [ "$status" -ne 0 ]; fi
}

@test "resume proceeds when the protocol dir hashes to the script marker" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' '' fish
  cd "$WT"
  sed 's/@protocolRev@/0123456789abcdef/' "$RESUME" >"$BATS_TEST_TMPDIR/resume-subst.sh"
  export DISPATCHER_PROTOCOL_DIR="$TEST_REPO/protocols-matching"
  mkdir -p "$DISPATCHER_PROTOCOL_DIR"
  touch_worker_protocols "$DISPATCHER_PROTOCOL_DIR"
  touch "$DISPATCHER_PROTOCOL_DIR/EVIDENCE_REVIEW.md"
  rev="$(_protocol_dir_rev "$DISPATCHER_PROTOCOL_DIR")"
  sed "s/@protocolRev@/$rev/" "$RESUME" >"$BATS_TEST_TMPDIR/resume-subst.sh"
  run bash -euo pipefail "$BATS_TEST_TMPDIR/resume-subst.sh"
  [ "$status" -eq 0 ]
  grep -q 'send-keys' "$STUB_LOG"
}

# #303: a fake Nix store under $TEST_REPO/store; the scratch copy of the script
# bakes the "new" build's projected dirs the way flake.nix's replaceStrings
# does, and the setup() overrides are cleared so the baked default is in play.
_store_resume() {
  STORE="$TEST_REPO/store"
  BAKED_PROTOCOLS="$STORE/h-new-protocols"
  BAKED_SKILLS="$STORE/h-new-skills"
  BAKED_REVIEWERS="$STORE/h-new-reviewers"
  BAKED_CRITICS="$STORE/h-new-critics"
  BAKED_PI="$STORE/h-new-pi"
  BAKED_HINT="$STORE/h-new-cross-repo-hint.sh"
  mkdir -p "$BAKED_REVIEWERS" "$BAKED_CRITICS" "$BAKED_PI/extensions/subagent"
  touch "$BAKED_PI/extensions/subagent/index.ts"
  cp "$CROSS_REPO_HINT_LIB" "$BAKED_HINT"
  printf 'new\n' >"$BAKED_REVIEWERS/r.md"
  printf 'new\n' >"$BAKED_CRITICS/c.md"
  _store_protocols "$BAKED_PROTOCOLS" new
  mkdir -p "$BAKED_SKILLS"
  sed "s|@protocolDir@|$BAKED_PROTOCOLS|; s|@protocolRev@|$(_protocol_dir_rev "$BAKED_PROTOCOLS")|; s|@skillsDir@|$BAKED_SKILLS|; s|@reviewersDir@|$BAKED_REVIEWERS|; s|@criticsDir@|$BAKED_CRITICS|; s|@piDir@|$BAKED_PI|; s|@crossRepoHintLib@|$BAKED_HINT|" "$RESUME" >"$BATS_TEST_TMPDIR/resume-store.sh"
  unset DISPATCHER_PROTOCOL_DIR DISPATCHER_SKILLS_DIR DISPATCHER_REVIEWERS_DIR DISPATCHER_CRITICS_DIR DISPATCHER_PI_DIR CROSS_REPO_HINT_LIB
}

_store_protocols() { # <dir> <content>
  local f
  mkdir -p "$1"
  touch_worker_protocols "$1"
  touch "$1"/{EVIDENCE_REVIEW.md,GRID_PROTOCOL.md,REVIEW_TASK.md}
  for f in "$1"/*.md; do
    printf '%s %s\n' "$2" "${f##*/}" >"$f"
  done
}

@test "resume ignores a stale store-path DISPATCHER_PROTOCOL_DIR with a notice and stamps the baked dir" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  _store_resume
  export DISPATCHER_PROTOCOL_DIR="$STORE/h-old-source/adapters/core/protocols"
  _store_protocols "$DISPATCHER_PROTOCOL_DIR" old
  run bash -euo pipefail "$BATS_TEST_TMPDIR/resume-store.sh"
  [ "$status" -eq 0 ]
  [[ "$output" == *"dispatch resume: ignoring stale DISPATCHER_PROTOCOL_DIR"* ]]
  grep -qx "protocol_dir: $BAKED_PROTOCOLS" "$WT/WORKER_TASK.md"
  grep -q -- "--append-system-prompt-file $BAKED_PROTOCOLS/WORKER_PROTOCOL.claude.md" <(launch_log)
  grep -q 'send-keys' "$STUB_LOG"
}

@test "resume refuses a relative DISPATCHER_*_DIR override" {
  setup_worker_wt
  cd "$WT"
  _store_resume
  export DISPATCHER_CRITICS_DIR="critics"
  run bash -euo pipefail "$BATS_TEST_TMPDIR/resume-store.sh"
  [ "$status" -ne 0 ]
  [[ "$output" == *"DISPATCHER_CRITICS_DIR must be an absolute path, got: critics"* ]]
}

@test "resume refuses a DISPATCHER_*_DIR override with shell metacharacters (#470)" {
  setup_worker_wt
  cd "$WT"
  _store_resume
  export DISPATCHER_CRITICS_DIR="$BATS_TEST_TMPDIR/c'; touch pwned; '"
  run bash -euo pipefail "$BATS_TEST_TMPDIR/resume-store.sh"
  [ "$status" -ne 0 ]
  [[ "$output" == *"DISPATCHER_CRITICS_DIR must not contain shell metacharacters"* ]]
}

@test "resume ignores stale reviewers/critics dirs and the launch env carries all four resolved dirs" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  _store_resume
  export DISPATCHER_REVIEWERS_DIR="$STORE/h-old-source/adapters/core/reviewers"
  export DISPATCHER_CRITICS_DIR="$STORE/h-old-source/adapters/core/critics"
  mkdir -p "$DISPATCHER_REVIEWERS_DIR" "$DISPATCHER_CRITICS_DIR"
  printf 'old\n' >"$DISPATCHER_REVIEWERS_DIR/r.md"
  printf 'old\n' >"$DISPATCHER_CRITICS_DIR/c.md"
  run bash -euo pipefail "$BATS_TEST_TMPDIR/resume-store.sh"
  [ "$status" -eq 0 ]
  [[ "$output" == *"dispatch resume: ignoring stale DISPATCHER_REVIEWERS_DIR"* ]]
  [[ "$output" == *"dispatch resume: ignoring stale DISPATCHER_CRITICS_DIR"* ]]
  grep -qF -- "DISPATCHER_PROTOCOL_DIR=$BAKED_PROTOCOLS DISPATCHER_SKILLS_DIR=$BAKED_SKILLS DISPATCHER_REVIEWERS_DIR=$BAKED_REVIEWERS DISPATCHER_CRITICS_DIR=$BAKED_CRITICS DISPATCHER_PI_DIR=$BAKED_PI DISPATCH_GRANT_ROOTS=: GIT_EDITOR=true" <(launch_log)
  run grep -qF -- "h-old-source" <(launch_log)
  [ "$status" -ne 0 ]
}

# #936: tmux takes a new window's PATH from the client that opens it, so the rows
# pin the PATH that client runs with — what the pane inherits — and not the argv
# of a stub that never interprets it.
_stub_tmux_with_path_log() {
  cat >"$STUB_DIR/tmux" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_LOG"
printf 'tmux PATH=%s\n' "$PATH" >>"$STUB_LOG"
case "$1" in
list-panes) : ;;
new-window) printf '%s %s\n' '%99' '%99' ;;
display-message) printf '%s\n' '80 24 on' ;;
esac
exit 0
EOF
  chmod +x "$STUB_DIR/tmux"
}

@test "resume opens the engine window under a PATH without the launcher's pinned dirs (#936)" {
  setup_worker_wt
  _stub_tmux_with_path_log
  local pinned="$TEST_REPO/store/h-pinned/bin"
  mkdir -p "$pinned"
  sed "s|@launcherRuntimePath@|$pinned|" "$RESUME" >"$BATS_TEST_TMPDIR/resume-pinned.sh"
  cd "$WT"
  PATH="$pinned:$PATH" run bash -euo pipefail "$BATS_TEST_TMPDIR/resume-pinned.sh"
  [ "$status" -eq 0 ]
  # grep -A1 pairs the client's PATH with the new-window call itself: every other
  # tmux call keeps running with the launcher's pinned PATH. The pinned dir must
  # be gone from this one.
  run grep -A1 -- '^new-window' "$STUB_LOG"
  [[ "$output" == *"tmux PATH="* ]]
  [[ "$output" != *"$pinned"* ]]
}

@test "a raw resume opens the window under the caller's PATH unchanged (#936)" {
  setup_worker_wt
  _stub_tmux_with_path_log
  local pinned="$TEST_REPO/store/h-pinned/bin"
  mkdir -p "$pinned"
  cd "$WT"
  PATH="$pinned:$PATH" run run_resume
  [ "$status" -eq 0 ]
  # A raw run has no store dirs to remove: even a pinned-looking dir survives.
  run grep -A1 -- '^new-window' "$STUB_LOG"
  [[ "$output" == *"tmux PATH=$pinned:"* ]]
}

@test "resume keeps a store-path DISPATCHER_PROTOCOL_DIR whose content matches the baked dir, silently" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  _store_resume
  export DISPATCHER_PROTOCOL_DIR="$STORE/h-cur-source/adapters/core/protocols"
  _store_protocols "$DISPATCHER_PROTOCOL_DIR" new
  run bash -euo pipefail "$BATS_TEST_TMPDIR/resume-store.sh"
  [ "$status" -eq 0 ]
  [[ "$output" != *"ignoring stale"* ]]
  grep -qx "protocol_dir: $DISPATCHER_PROTOCOL_DIR" "$WT/WORKER_TASK.md"
}

@test "resume still refuses a drifted non-store override and names the remedy" {
  setup_worker_wt
  cd "$WT"
  _store_resume
  export DISPATCHER_PROTOCOL_DIR="$TEST_REPO/checkout/protocols"
  _store_protocols "$DISPATCHER_PROTOCOL_DIR" drifted
  run bash -euo pipefail "$BATS_TEST_TMPDIR/resume-store.sh"
  [ "$status" -eq 1 ]
  [[ "$output" != *"ignoring stale"* ]]
  [[ "$output" == *"protocol directory version mismatch"* ]]
  [[ "$output" == *"unset DISPATCHER_PROTOCOL_DIR, or point it at a checkout matching this build"* ]]
  if [ -f "$STUB_LOG" ]; then run grep -q 'new-window' "$STUB_LOG"; [ "$status" -ne 0 ]; fi
}

@test "a raw (unsubstituted) resume script skips the revision check with a one-line warning" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' '' fish
  cd "$WT"
  export DISPATCHER_PROTOCOL_DIR="$TEST_REPO/protocols-no-rev"
  mkdir -p "$DISPATCHER_PROTOCOL_DIR"
  touch_worker_protocols "$DISPATCHER_PROTOCOL_DIR"
  touch "$DISPATCHER_PROTOCOL_DIR/EVIDENCE_REVIEW.md"
  run run_resume
  [ "$status" -eq 0 ]
  [[ "$output" == *"unsubstituted protocol revision"* ]]
  grep -q 'send-keys' "$STUB_LOG"
}

# #253: same guard, resume side. The guard runs at dispatch-resume.sh:242-243,
# before the engine precheck at :415, so it is engine-independent; parametrize
# over the engines the issue names as untested (codex, cursor, pi). The header
# rewrite uses anchored wildcards so every iteration actually changes the
# engine rather than no-opping after the first.
@test "resume aborts on a missing protocol file for codex, cursor and pi" {
  setup_worker_wt
  cd "$WT"
  export DISPATCHER_PROTOCOL_DIR="$TEST_REPO/protocols-incomplete"
  mkdir -p "$DISPATCHER_PROTOCOL_DIR"
  touch "$DISPATCHER_PROTOCOL_DIR/WORKER_PROTOCOL.md"
  n=0
  while IFS='|' read -r eng model effort profile _bin _marker; do
    n=$((n + 1))
    sed -i -e "s/^engine: .*/engine: $eng/" -e "s|^model: .*|model: $model|" -e "s/^effort: .*/effort: $effort/" "$WT/WORKER_TASK.md"
    DISPATCH_PROFILE="$profile" run run_resume
    [ "$status" -eq 1 ]
    [[ "$output" == *"EVIDENCE_REVIEW.md"* ]]
    [[ "$output" == *"$DISPATCHER_PROTOCOL_DIR"* ]]
    if [ -f "$STUB_LOG" ]; then run grep -q 'new-window' "$STUB_LOG"; [ "$status" -ne 0 ]; fi
    if [ -f "$STUB_LOG" ]; then run grep -q 'send-keys' "$STUB_LOG"; [ "$status" -ne 0 ]; fi
  done < <(protocol_engine_specs codex cursor pi)
  # A zero-iteration loop would pass vacuously; a mistyped/renamed filter must fail.
  [ "$n" -eq 3 ]
}

@test "resume refuses a stale protocol dir for codex, cursor and pi" {
  setup_worker_wt
  cd "$WT"
  sed 's/@protocolRev@/0123456789abcdef/' "$RESUME" >"$BATS_TEST_TMPDIR/resume-subst.sh"
  export DISPATCHER_PROTOCOL_DIR="$TEST_REPO/protocols-mismatch"
  mkdir -p "$DISPATCHER_PROTOCOL_DIR"
  touch_worker_protocols "$DISPATCHER_PROTOCOL_DIR"
  touch "$DISPATCHER_PROTOCOL_DIR/EVIDENCE_REVIEW.md"
  rev_dir="$(_protocol_dir_rev "$DISPATCHER_PROTOCOL_DIR")"
  n=0
  while IFS='|' read -r eng model effort profile _bin _marker; do
    n=$((n + 1))
    sed -i -e "s/^engine: .*/engine: $eng/" -e "s|^model: .*|model: $model|" -e "s/^effort: .*/effort: $effort/" "$WT/WORKER_TASK.md"
    DISPATCH_PROFILE="$profile" run bash -euo pipefail "$BATS_TEST_TMPDIR/resume-subst.sh"
    [ "$status" -eq 1 ]
    [[ "$output" == *"protocol directory version mismatch"* ]]
    [[ "$output" == *"0123456789abcdef"* ]]
    [[ "$output" == *"$rev_dir"* ]]
    [[ "$output" == *"$DISPATCHER_PROTOCOL_DIR"* ]]
    if [ -f "$STUB_LOG" ]; then run grep -q 'new-window' "$STUB_LOG"; [ "$status" -ne 0 ]; fi
    if [ -f "$STUB_LOG" ]; then run grep -q 'send-keys' "$STUB_LOG"; [ "$status" -ne 0 ]; fi
  done < <(protocol_engine_specs codex cursor pi)
  # A zero-iteration loop would pass vacuously; a mistyped/renamed filter must fail.
  [ "$n" -eq 3 ]
}

# Happy path: the resume launch prompt names the protocol dir. codex/cursor
# carry it in the prompt string; pi carries it in --append-system-prompt. All
# three also carry the protocol_note in the prompt. Assert each engine's actual
# carrier rather than assuming symmetry.
@test "resume names the protocol dir in the codex, cursor and pi launch" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  n=0
  while IFS='|' read -r eng model effort profile _bin _marker; do
    n=$((n + 1))
    sed -i -e "s/^engine: .*/engine: $eng/" -e "s|^model: .*|model: $model|" -e "s/^effort: .*/effort: $effort/" "$WT/WORKER_TASK.md"
    : >"$STUB_LOG"
    DISPATCH_PROFILE="$profile" run run_resume
    [ "$status" -eq 0 ]
    case "$eng" in
    pi) grep -q -- "--append-system-prompt $DISPATCHER_PROTOCOL_DIR/WORKER_PROTOCOL.pi.md" <(launch_log) ;;
    *) grep -q -- "Read $DISPATCHER_PROTOCOL_DIR/WORKER_PROTOCOL.md and WORKER_TASK.md" <(launch_log) ;;
    esac
    grep -q -- "live in $DISPATCHER_PROTOCOL_DIR" <(launch_log)
  done < <(protocol_engine_specs codex cursor pi)
  # A zero-iteration loop would pass vacuously; a mistyped/renamed filter must fail.
  [ "$n" -eq 3 ]
}

# _assert_resume_bound <marker> — the resumed lead's send-keys line is only
# `bash '<launch script>'` (#298), under 512 bytes, and the script carries
# <marker> (the engine's continue/resume flag).
_assert_resume_bound() {
  local marker="$1" crew_launch_dir pattern line
  crew_launch_dir="$(git -C "$TEST_REPO" rev-parse --path-format=absolute --git-common-dir)/crew/launch"
  pattern="^send-keys -t %8 bash '${crew_launch_dir}/launch\.[A-Za-z0-9]{6}' Enter\$"
  line="$(grep '^send-keys' "$STUB_LOG")"
  [[ "$line" =~ $pattern ]]
  [ "${#line}" -lt 512 ]
  grep -q -F -- "$marker" <(launch_log)
}

# #298: a fresh pane's tty truncates typed-ahead input at 1024 bytes on macOS,
# so resume must type a short line for every engine, however long the prompt.
@test "bound: resume's send-keys line stays short and shaped for every engine" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  _assert_resume_bound 'claude --continue'

  n=0
  while IFS='|' read -r eng model effort profile _bin _marker; do
    n=$((n + 1))
    sed -i -e "s/^engine: .*/engine: $eng/" -e "s|^model: .*|model: $model|" -e "s/^effort: .*/effort: $effort/" "$WT/WORKER_TASK.md"
    # Each iteration stands in for its own worktree: the previous one's fresh
    # launch recorded its engine, and the next would resume as an engine switch.
    rm -f "$(lead_rec)"
    : >"$STUB_LOG"
    DISPATCH_PROFILE="$profile" run run_resume
    [ "$status" -eq 0 ]
    case "$eng" in
    codex) _assert_resume_bound '--profile worker' ;;
    cursor) _assert_resume_bound 'cursor-agent --continue' ;;
    pi) _assert_resume_bound 'pi --continue' ;;
    esac
  done < <(protocol_engine_specs codex cursor pi)
  # A zero-iteration loop would pass vacuously; a mistyped/renamed filter must fail.
  [ "$n" -eq 3 ]
}

# _symlink_chain_hops, _git_config_files, _git_protected_dirs and _add_dir_ok
# live once in the shared grant-check lib, so dispatch, dispatch-resume and
# permission-check cannot drift. This pins the single-definition guarantee
# the byte-identical test used to supply for these four.
@test "the grant-check functions are defined only in the shared grant-check lib" {
  for fn in _symlink_chain_hops _git_config_files _git_protected_dirs _add_dir_ok; do
    run grep -q "^${fn}() {" "$BATS_TEST_DIRNAME/../adapters/core/dispatch.sh"
    [ "$status" -ne 0 ]
    run grep -q "^${fn}() {" "$BATS_TEST_DIRNAME/../adapters/core/dispatch-resume.sh"
    [ "$status" -ne 0 ]
    run grep -q "^${fn}() {" "$BATS_TEST_DIRNAME/../adapters/core/permission-check.sh"
    [ "$status" -ne 0 ]
    run grep -q "^${fn}() {" "$BATS_TEST_DIRNAME/../adapters/core/grant-check.sh"
    [ "$status" -eq 0 ]
  done
}

# _worktree_anchor_path lives once in the shared worktree-git lib, so dispatch
# (writer), dispatch-resume (reader) and crew reap (pruner) cannot drift. This
# pins the key format directly against the lib.
@test "_worktree_anchor_path derives the sha256(realpath) key from the shared lib" {
  # shellcheck source=/dev/null
  . "$BATS_TEST_DIRNAME/../adapters/core/worktree-git.sh"
  wt="$TEST_REPO/anchor-wt"
  mkdir -p "$wt"
  key="$(printf %s "$(realpath -e "$wt")" | sha256sum | cut -c1-64)"
  [ "$(_worktree_anchor_path "$wt")" = "$XDG_DATA_HOME/crew/worktrees/$key" ]
}

@test "_worktree_anchor_path is defined only in the shared worktree-git lib" {
  # The single definition is the anti-drift guarantee the byte-identical test
  # used to supply; a stray copy in either dispatcher script would fork it again.
  run grep -q '^_worktree_anchor_path() {' "$BATS_TEST_DIRNAME/../adapters/core/dispatch.sh"
  [ "$status" -ne 0 ]
  run grep -q '^_worktree_anchor_path() {' "$BATS_TEST_DIRNAME/../adapters/core/dispatch-resume.sh"
  [ "$status" -ne 0 ]
  run grep -q '^_worktree_anchor_path() {' "$BATS_TEST_DIRNAME/../adapters/core/worktree-git.sh"
  [ "$status" -eq 0 ]
}

@test "_uuid emits a distinct lowercase v4-shaped uuid" {
  eval "$(sed -n '/^_uuid() {/,/^}/p' "$BATS_TEST_DIRNAME/../adapters/core/launcher-common.sh")"
  a="$(_uuid)"
  b="$(_uuid)"
  [[ "$a" =~ ^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$ ]]
  [ "$a" != "$b" ]
}

@test "--print reports the resolved launch and does not launch" {
  setup_worker_wt
  cd "$WT"
  run run_resume --print
  [ "$status" -eq 0 ]
  [[ "$output" == *"branch: feat/7-a-thing"* ]]
  [[ "$output" == *"engine: claude"* ]]
  [[ "$output" == *"model: sonnet"* ]]
  [[ "$output" == *"effort: medium"* ]]
  [[ "$output" == *"crew_id: c1"* ]]
  run cat "$STUB_LOG"
  [[ "$output" != *send-keys* ]]
}

@test "explicit flags override the recorded header" {
  setup_worker_wt
  cd "$WT"
  run run_resume --print --model opus --effort high
  [ "$status" -eq 0 ]
  [[ "$output" == *"model: opus"* ]]
  [[ "$output" == *"effort: high"* ]]
}

@test "the task body is left byte-identical" {
  setup_worker_wt
  cd "$WT"
  before="$(md5sum <"$WT/WORKER_TASK.md")"
  run run_resume --print
  [ "$status" -eq 0 ]
  [ "$(md5sum <"$WT/WORKER_TASK.md")" = "$before" ]
}

@test "resume preserves a stacked base: through the header rewrite" {
  # A real resume (not --print) so the _hdr_set rewrite actually runs; base: is
  # not in its field list, and must stay that way for a stacked worker.
  setup_worker_wt 'base: feat/parent'
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  grep -qx 'base: feat/parent' "$WT/WORKER_TASK.md"
}

# tmux stub that reports one pane sitting at $WT, so the reuse path fires.
# $4 (pane_current_command) defaults to empty — a plain shell, i.e. nothing an
# engine matcher would claim — so existing callers that omit it keep meaning
# "a human sitting there". `#{pane_pid}` answers STUB_PANE_PID (see
# _run_rooted). $5/$6 are #{pane_pid}/#{@crew_sup}, empty by default.
stub_tmux_with_pane_at_wt() { # $1=window id  $2=pane id  $3=@crew_name value  $4=pane_current_command
  cat >"$STUB_DIR/tmux" <<EOF
#!/usr/bin/env bash
printf '%s\n' "\$*" >>"\$STUB_LOG"
case "\$1" in
list-panes) [ "\$2" != -a ] || printf '%s\x1f%s\x1f%s\x1f%s\x1f%s\x1f%s\x1f%s\x1f%s\x1f%s\n' '$1' '$2' '$WT' '${4:-}' '$3' '' '' '${5:-}' '${6:-}' ;;
new-window) printf '%s %s\n' '%99' '%99' ;;
display-message)
  case "\$*" in
  *'#{pane_pid}'*) printf '%s\n' "\${STUB_PANE_PID:-}" ;;
  *'#{pid}:#{start_time}'*) printf '%s\n' "\${STUB_TMUX_SERVER-4321:8765}" ;;
  *) printf '%s\n' '80 24 on' ;;
  esac
  ;;
esac
exit 0
EOF
  chmod +x "$STUB_DIR/tmux"
}

@test "--print names the existing pane at the worktree" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume --print
  [ "$status" -eq 0 ]
  [[ "$output" == *"window: @4"* ]]
  [[ "$output" == *"pane: %8"* ]]
  [[ "$output" == *"placement: reuse"* ]]
}

@test "--print reuses a pane with no worker identity (a human sitting there)" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' ''
  cd "$WT"
  run run_resume --print
  [ "$status" -eq 0 ]
  [[ "$output" == *"pane: %8"* ]]
  [[ "$output" == *"placement: reuse"* ]]
}

@test "refuses a pane still running a live claude engine" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris claude
  cd "$WT"
  run run_resume
  [ "$status" -eq 1 ]
  [[ "$output" == *"already alive there"* ]]
  [[ "$output" == *"tmux select-window -t @4"* ]]
  run grep -c send-keys "$STUB_LOG"
  [ "$status" -ne 0 ]
}

@test "refuses a pane running a nix-wrapped engine name" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris .claude-wrapped
  cd "$WT"
  run run_resume
  [ "$status" -eq 1 ]
  [[ "$output" == *"already alive there"* ]]
}

@test "headless: refuses a pane whose crew command runs the live supervisor its stamp names" {
  setup_worker_wt
  export STUB_SUP_LIVE=/sup/sup.json
  stub_tmux_with_pane_at_wt '@4' '%8' iris crew 4242 /sup/sup.json
  cd "$WT"
  run run_resume
  [ "$status" -eq 1 ]
  [[ "$output" == *"already alive there"* ]]
  grep -qx 'engine-cmd crew 4242 /sup/sup.json' "$STUB_LOG"
  run grep -c send-keys "$STUB_LOG"
  [ "$status" -ne 0 ]
}

@test "headless: a crew pane with no stamp or a dead stamp is no engine, so resume proceeds" {
  setup_worker_wt
  export STUB_SUP_LIVE=/sup/sup.json
  cd "$WT"
  stub_tmux_with_pane_at_wt '@4' '%8' iris crew 4242
  run run_resume
  [ "$status" -eq 0 ]
  stub_tmux_with_pane_at_wt '@4' '%8' iris crew 4242 /sup/other.json
  run run_resume
  [ "$status" -eq 0 ]
}

@test "refuses the guard on --print too, before any placement is reported" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris codex
  cd "$WT"
  run run_resume --print
  [ "$status" -eq 1 ]
  [[ "$output" != *"placement:"* ]]
}

@test "still resumes into a plain shell at the worktree (the primary use case)" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' '' fish
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  grep -q 'send-keys' "$STUB_LOG"
}

@test "--print reports a fresh window when nothing sits at the worktree" {
  setup_worker_wt
  cd "$WT"
  run run_resume --print
  [ "$status" -eq 0 ]
  [[ "$output" == *"placement: create"* ]]
  [[ "$output" == *"window: -"* ]]
  [[ "$output" == *"pane: -"* ]]
}

@test "--print on the create path opens no window and stamps nothing" {
  setup_worker_wt
  cd "$WT"
  run run_resume --print
  [ "$status" -eq 0 ]
  run cat "$STUB_LOG"
  [[ "$output" != *new-window* ]]
  [[ "$output" != *set-window-option* ]]
}

@test "--print on the reuse path stamps nothing" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume --print
  [ "$status" -eq 0 ]
  run cat "$STUB_LOG"
  [[ "$output" != *set-window-option* ]]
}

@test "creating a window stamps the crew identity on it" {
  setup_worker_wt
  cat >"$STUB_DIR/tmux" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_LOG"
case "$1" in
list-panes) : ;;
new-window) printf '%s %s\n' '%99' '%99' ;;
display-message) printf '%s\n' '80 24 on' ;;
esac
exit 0
EOF
  chmod +x "$STUB_DIR/tmux"
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  grep -q 'set-window-option -t %99 @crew_name iris' "$STUB_LOG"
  grep -q '^new-window' "$STUB_LOG"
  run ! grep -F 'XDG_STATE_HOME' <(grep '^new-window' "$STUB_LOG")
}

@test "reusing a pane does not open a window" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  run grep -c new-window "$STUB_LOG"
  [ "$status" -ne 0 ]
}

@test "runs the dispatch precheck with the recorded tuple" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  grep -qE 'standard sonnet .*--effort medium' "$STUB_LOG"
  grep -q -- '--agent claude' "$STUB_LOG"
  grep -q -- '--crew-id c1' "$STUB_LOG"
}

@test "suppresses the tier-model map when no model was named" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  grep -q -- '--ignore-map' "$STUB_LOG"
}

@test "re-arms the tier-model map when --model is passed" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume --model opus
  [ "$status" -eq 0 ]
  run grep -c -- '--ignore-map' "$STUB_LOG"
  [ "$status" -ne 0 ]
}

@test "forwards --ignore-budget to the precheck" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume --ignore-budget
  [ "$status" -eq 0 ]
  grep -q -- '--ignore-budget' "$STUB_LOG"
}

@test "a refused precheck aborts before any launch" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  STUB_PRECHECK_FAIL=1 run run_resume
  [ "$status" -eq 1 ]
  [[ "$output" == *"ultra is codex-only"* ]]
  run grep -c send-keys "$STUB_LOG"
  [ "$status" -ne 0 ]
}

@test "resume carries the trial header to the precheck with the branch" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  sed -i '/^engine: /a trial: {"id":"t-1","token":"r-abc","arm":"cheap","draw":"0.41723"}' "$WT/WORKER_TASK.md"
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  trial="$(sed -n 's/^DISPATCH_TRIAL=//p' "$STUB_LOG")"
  [ "$(jq -r .token <<<"$trial")" = r-abc ]
  [ "$(jq -r .branch <<<"$trial")" = "$(git branch --show-current)" ]
}

@test "resume without a trial header passes no DISPATCH_TRIAL" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  grep -q 'resume precheck' "$STUB_LOG"
  run ! grep -q '^DISPATCH_TRIAL=' "$STUB_LOG"
}

@test "resume reads the trial header only above the blank line, never from the task body" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  printf 'trial: x\n' >>"$WT/WORKER_TASK.md"
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  grep -q 'resume precheck' "$STUB_LOG"
  run ! grep -q '^DISPATCH_TRIAL=' "$STUB_LOG"
}

@test "resume refuses a trial header that is not JSON" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  sed -i '/^engine: /a trial: not-json' "$WT/WORKER_TASK.md"
  cd "$WT"
  run run_resume
  [ "$status" -eq 1 ]
  [[ "$output" == *"the trial: header in WORKER_TASK.md is not JSON"* ]]
  run ! grep -q 'resume precheck' "$STUB_LOG"
}

@test "resume refuses --model @auto" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume --model @auto
  [ "$status" -eq 1 ]
  [[ "$output" == *"@auto resolves only as dispatch's positional model"* ]]
  run ! grep -q 'resume precheck' "$STUB_LOG"
}

@test "resume keeps the trial: header line" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  line='trial: {"id":"t-1","token":"r-abc","arm":"cheap","draw":"0.41723"}'
  sed -i "/^engine: /a $line" "$WT/WORKER_TASK.md"
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  grep -qxF "$line" "$WT/WORKER_TASK.md"
}

@test "refuses an mcp profile on a non-claude engine" {
  setup_worker_wt
  sed -i -e 's/^engine: claude/engine: codex/' -e 's/^mcp: $/mcp: analytics/' "$WT/WORKER_TASK.md"
  cd "$WT"
  DISPATCH_PROFILE=work run run_resume
  [ "$status" -eq 1 ]
  [[ "$output" == *"claude-only"* ]]
}

@test "1832: resume exports the subagent lane override for a direct pi lead, none for an OpenRouter lead" {
  setup_worker_wt
  sed -i -e 's/^engine: claude/engine: pi/' -e 's|^model: sonnet|model: anthropic/claude-sonnet-5-5|' "$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  line="$(grep -F 'pi --continue' <(launch_log))"
  [[ "$line" == *"DISPATCHER_PI_SUBAGENT_MODEL=anthropic/claude-sonnet-5-5 pi --continue"* ]]
  sed -i 's|^model: .*|model: openrouter/deepseek/deepseek-v4-flash|' "$WT/WORKER_TASK.md"
  : >"$STUB_LOG"
  run run_resume
  [ "$status" -eq 0 ]
  line="$(grep -F 'pi --continue' <(launch_log))"
  [[ "$line" != *DISPATCHER_PI_SUBAGENT_* ]]
}

@test "1304: resume carries the task doc's catalog mcp line to a pi or claude lead" {
  setup_worker_wt
  sed -i -e 's/^engine: claude/engine: pi/' -e 's|^model: sonnet|model: openrouter/deepseek/deepseek-v4-flash|' -e 's/^mcp: $/mcp: sentry/' "$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  line="$(grep -F 'pi --continue' <(launch_log))"
  [[ "$line" =~ \ -e\ ($XDG_CACHE_HOME/dispatcher/mcp/[^ ]+) ]]
  ext="${BASH_REMATCH[1]}"
  sed -n 's/^const servers = \(.*\);$/\1/p' "$ext" | jq -e 'keys == ["sentry"]'
  # A claude lead gets the same server through --mcp-config.
  sed -i -e 's/^engine: pi/engine: claude/' -e 's|^model: .*|model: sonnet|' "$WT/WORKER_TASK.md"
  : >"$STUB_LOG"
  run run_resume
  [ "$status" -eq 0 ]
  line="$(grep -F 'claude --continue' <(launch_log))"
  [[ "$line" =~ --mcp-config\ ([^ ]+) ]]
  jq -e '.mcpServers | keys == ["sentry"]' "${BASH_REMATCH[1]}"
}

@test "1304: resume refuses an unknown or cursor catalog mcp line" {
  setup_worker_wt
  sed -i -e 's/^mcp: $/mcp: nosuch/' "$WT/WORKER_TASK.md"
  cd "$WT"
  run run_resume
  [ "$status" -eq 1 ]
  [[ "$output" == *"unknown --mcp profile 'nosuch'"* ]]
  sed -i -e 's/^engine: claude/engine: cursor/' -e 's/^mcp: nosuch/mcp: sentry/' "$WT/WORKER_TASK.md"
  run run_resume
  [ "$status" -eq 1 ]
  [[ "$output" == *"--mcp sentry is unsupported for grok"* ]]
}

@test "resume: profile from the settings file enables the work deep-claude codex MCP" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  sed -i 's/^tier: standard/tier: deep/' "$WT/WORKER_TASK.md"
  mkdir -p "$XDG_CONFIG_HOME/dispatcher"
  printf '{"profile":"work"}\n' >"$XDG_CONFIG_HOME/dispatcher/settings.json"
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  grep -F 'claude --continue' <(launch_log) | grep -qF 'mcp-codex.json'
}

@test "claude resume launches with --continue and the recorded tuple" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  DISPATCH_SESSION_ID=s2-100 run run_resume
  [ "$status" -eq 0 ]
  grep -qE 'send-keys -t %8 (-u DISPATCHER_[A-Z]+_DIR )*(DISPATCHER_[A-Z]+_DIR=[^ ]+ |DISPATCH_GRANT_ROOTS=[^ ]+ )*GIT_EDITOR=true GIT_SEQUENCE_EDITOR=: env (-u AGENT_BROWSER_[A-Z_]+ )+AGENT_BROWSER_SESSION=[^ ]+ AGENT_BROWSER_CONFIG=[^ ]+ TMUX_TMPDIR=[^ ]+ TMPDIR=[^ ]+ CREW_WORKER_ID=[^ ]+ CREW_ID=[^ ]+ ENABLE_CLAUDEAI_MCP_SERVERS=false CLAUDE_CODE_ENABLE_PROMPT_SUGGESTION=false CLAUDE_CODE_SUBAGENT_EFFORT=[a-z]+ claude --continue' <(launch_log)
  grep -q 'CREW_WORKER_ID=worker:feat/7-a-thing#s2-100 CREW_ID=c1 ENABLE_CLAUDEAI_MCP_SERVERS=false CLAUDE_CODE_ENABLE_PROMPT_SUGGESTION=false CLAUDE_CODE_SUBAGENT_EFFORT=[a-z]* claude --continue' <(launch_log)
  grep -q -- '--model sonnet' <(launch_log)
  grep -q -- '--effort medium' <(launch_log)
  grep -q -- "--append-system-prompt-file $DISPATCHER_PROTOCOL_DIR/WORKER_PROTOCOL.claude.md" <(launch_log)
  grep -q -- '--permission-mode auto --no-chrome ' <(launch_log)
}

@test "claude resume disables the worker's unused plugins and denies the default browser MCP servers" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  unset CLAUDE_WORKER_SETTINGS_LIB
  DISPATCH_SESSION_ID=s2-100 run run_resume
  [ "$status" -eq 0 ]
  line="$(grep -F 'claude --continue' <(launch_log))"
  printf -v settings '%q' '{"enabledPlugins":{"superpowers@superpowers-dev":false,"agent-smith@agent-smith":false,"frontend-design@claude-plugins-official":false,"refactoring-agent@xdg-claude":false,"commit-commands@claude-code-plugins":false,"resolved@resolved":false,"context-efficient-tools@xdg-claude":false},"permissions":{"deny":["mcp__plugin_hm_playwright__*","mcp__plugin_hm_firefox-devtools__*","mcp__claude-in-chrome__*"]}'
  [[ "$line" == *"--settings $settings\\,\\\"autoMode\\\":"*" --add-dir "* ]]
  [[ "$line" != *disableAllHooks* ]]
  [[ "$line" != *gopls-lsp* ]]
}

# A bus row recording a --chrome dispatch, which resume must not carry forward.
_chrome_dispatch_row() {
  mkdir -p "$TEST_REPO/.git/crew"
  jq -nc '{ts: 1, crew_id: "c1", kind: "dispatch", branch: "feat/7-a-thing", name: "iris", session: "s1-99", chrome: true}' \
    >>"$TEST_REPO/.git/crew/events.jsonl"
}

# _lead_pane — the pane the resume launched into, read off its @crew_model stamp.
_lead_pane() { sed -n 's/^set-option -p -t \([^ ]*\) @crew_model .*/\1/p' "$STUB_LOG" | tail -1; }

@test "claude resume does not carry a recorded --chrome forward" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  _chrome_dispatch_row
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  line="$(grep -F 'claude --continue' <(launch_log))"
  [[ "$line" == *"--permission-mode auto --no-chrome "* ]]
  [[ "$line" == *mcp__claude-in-chrome__* ]]
  grep -q -- 'resume precheck$' "$STUB_LOG"
  [ -z "$(grep -- 'resume precheck$' "$STUB_LOG" | grep -F -- ' --chrome ')" ]
  grep -qx 'chrome: false' "$WT/WORKER_TASK.md"
  [ "$(jq -r 'select(.kind == "resume") | has("chrome")' "$TEST_REPO/.git/crew/events.jsonl" | tail -1)" = false ]
  pane="$(_lead_pane)"
  [ -n "$pane" ]
  grep -qxF -- "set-option -p -u -t $pane @crew_chrome" "$STUB_LOG"
  run ! grep -qF '@crew_chrome 1' "$STUB_LOG"
}

@test "resume row carries the reused window's id" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  [ "$(jq -r 'select(.kind == "resume") | .window_id' "$(bus_log)" | tail -1)" = "@4" ]
  [ "$(jq -r 'select(.kind == "resume") | .tmux_server' "$(bus_log)" | tail -1)" = "4321:8765" ]
}

@test "resume row carries the new window's id when it opens one" {
  setup_worker_wt
  stub_tmux_no_pane
  # Distinct window and pane ids: the row must carry the window's, not the pane's.
  sed -i "s/'%99' '%99'/'@98' '%99'/" "$STUB_DIR/tmux"
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  [ "$(jq -r 'select(.kind == "resume") | .window_id' "$(bus_log)" | tail -1)" = "@98" ]
  [ "$(jq -r 'select(.kind == "resume") | .tmux_server' "$(bus_log)" | tail -1)" = "4321:8765" ]
}

@test "resume row carries no tmux_server key when the tmux server identity cannot be read" {
  setup_worker_wt
  stub_tmux_no_pane
  # Distinct window and pane ids: the row must carry the window's, not the pane's.
  sed -i "s/'%99' '%99'/'@98' '%99'/" "$STUB_DIR/tmux"
  # The identity read returns nothing: the resume row must omit the key entirely.
  export STUB_TMUX_SERVER=
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  [ "$(jq -r 'select(.kind == "resume") | .window_id' "$(bus_log)" | tail -1)" = "@98" ]
  [ "$(jq -r 'select(.kind == "resume") | has("tmux_server")' "$(bus_log)" | tail -1)" = "false" ]
}

@test "claude resume row carries the repo, the realpath of the common dir" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  [ "$(jq -r 'select(.kind == "resume") | .repo' "$TEST_REPO/.git/crew/events.jsonl" | tail -1)" = "$(realpath "$TEST_REPO/.git")" ]
}

@test "claude resume ignores a header-only chrome: true and rewrites it" {
  setup_worker_wt 'chrome: true'
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  line="$(grep -F 'claude --continue' <(launch_log))"
  [[ "$line" == *"--permission-mode auto --no-chrome "* ]]
  [[ "$line" == *mcp__claude-in-chrome__* ]]
  grep -qx 'chrome: false' "$WT/WORKER_TASK.md"
  run ! grep -qx 'chrome: true' "$WT/WORKER_TASK.md"
}

@test "claude resume --chrome opts in" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume --chrome
  [ "$status" -eq 0 ]
  line="$(grep -F 'claude --continue' <(launch_log))"
  [[ "$line" == *"--permission-mode auto --chrome "* ]]
  [[ "$line" != *mcp__claude-in-chrome__* ]]
  grep -- 'resume precheck$' "$STUB_LOG" | grep -qF -- ' --chrome '
  grep -qx 'chrome: true' "$WT/WORKER_TASK.md"
  [ "$(jq -r 'select(.kind == "resume") | .chrome' "$TEST_REPO/.git/crew/events.jsonl" | tail -1)" = true ]
  pane="$(_lead_pane)"
  [ -n "$pane" ]
  grep -qxF -- "set-option -p -t $pane @crew_chrome 1" "$STUB_LOG"
}

@test "claude resume --chrome tells the precheck to skip its own holder pane by crew dir and branch" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume --chrome
  [ "$status" -eq 0 ]
  grep -qxF "DISPATCH_CHROME_SELF=$(realpath -m -- "$TEST_REPO/.git/crew")"$'\x1f'"feat/7-a-thing" "$STUB_LOG"
}

# dispatch's precheck owns the dispatcher-only refusal (tests/dispatch.bats), so
# resume must hand it --chrome in the caller's own environment.
@test "resume --chrome from a worker runs the precheck with --chrome and the caller's CREW_WORKER_ID" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  CREW_WORKER_ID='worker:x#s1' run run_resume --chrome
  grep -- 'resume precheck$' "$STUB_LOG" | grep -qF -- ' --chrome '
  grep -qxF 'PRECHECK_CREW_WORKER_ID=worker:x#s1' "$STUB_LOG"
}

@test "claude resume and pi resume carry the worktree's AGENT_BROWSER_SESSION" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  DISPATCH_SESSION_ID=s2-100 run run_resume
  [ "$status" -eq 0 ]
  line="$(grep -F 'claude --continue' <(launch_log))"
  [[ "$line" =~ AGENT_BROWSER_SESSION=(dispatch-[a-z0-9-]*-[0-9a-f]{8})\ AGENT_BROWSER_CONFIG=(/[^\ ]*/agent-browser-worker.json)\  ]]
  [[ "$line" == *"env -u AGENT_BROWSER_AUTO_CONNECT -u AGENT_BROWSER_CDP -u AGENT_BROWSER_PROFILE "* ]]
  . "$BATS_TEST_DIRNAME/../adapters/core/claude-worker-settings.sh"
  [[ "$line" == *"$(worker_browser_env feat/7-a-thing "$(git -C "$WT" rev-parse --show-toplevel)" "${BASH_REMATCH[2]}")"* ]]
  claude_session="${BASH_REMATCH[1]}"
  [[ "$claude_session" == dispatch-feat-7-a-thing-* ]]

  : >"$STUB_LOG"
  sed -i -e 's/^engine: claude/engine: pi/' -e 's|^model: sonnet|model: openrouter/deepseek/deepseek-v4-flash|' "$WT/WORKER_TASK.md"
  run run_resume
  [ "$status" -eq 0 ]
  [[ "$(grep -F 'pi --continue' <(launch_log))" =~ AGENT_BROWSER_SESSION=(dispatch-[a-z0-9-]*-[0-9a-f]{8})\ AGENT_BROWSER_CONFIG=/[^\ ]*/agent-browser-worker.json\  ]]
  [ "${BASH_REMATCH[1]}" = "$claude_session" ]
}

@test "claude resume and pi resume carry the worktree's private TMUX_TMPDIR" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  export TMUX_TMPDIR=/run/user/1000 TMUX=/run/user/1000/tmux-1000/default,1,0
  . "$BATS_TEST_DIRNAME/../adapters/core/claude-worker-settings.sh"
  want="$(worker_tmux_env "$(git -C "$WT" rev-parse --show-toplevel)")"
  [[ "$want" == "TMUX_TMPDIR="*" " ]]
  DISPATCH_SESSION_ID=s2-100 run run_resume
  [ "$status" -eq 0 ]
  line="$(grep -F 'claude --continue' <(launch_log))"
  [[ "$line" == *"$want"* ]]
  [[ "$line" != *"/run/user"* ]]
  [[ "$line" != *" -u TMUX "* && "$line" != *" TMUX="* ]]

  : >"$STUB_LOG"
  sed -i -e 's/^engine: claude/engine: pi/' -e 's|^model: sonnet|model: openrouter/deepseek/deepseek-v4-flash|' "$WT/WORKER_TASK.md"
  run run_resume
  [ "$status" -eq 0 ]
  line="$(grep -F 'pi --continue' <(launch_log))"
  [[ "$line" == *"$want"* ]]
  [[ "$line" != *" -u TMUX "* && "$line" != *" TMUX="* ]]
}

@test "claude resume drops the claude.ai connectors unless DISPATCH_CLAUDE_CONNECTORS=1" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  DISPATCH_SESSION_ID=s2-100 run run_resume
  [ "$status" -eq 0 ]
  grep -qF 'ENABLE_CLAUDEAI_MCP_SERVERS=false CLAUDE_CODE_ENABLE_PROMPT_SUGGESTION=false CLAUDE_CODE_SUBAGENT_EFFORT=low claude --continue' <(launch_log)
}

@test "claude resume keeps the connectors under DISPATCH_CLAUDE_CONNECTORS=1" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  DISPATCH_CLAUDE_CONNECTORS=1 DISPATCH_SESSION_ID=s2-100 run run_resume
  [ "$status" -eq 0 ]
  ! grep -qF 'ENABLE_CLAUDEAI_MCP_SERVERS' <(launch_log)
  grep -qF "DISPATCH_CLAUDE_CONNECTORS=1 CLAUDE_CODE_ENABLE_PROMPT_SUGGESTION=false CLAUDE_CODE_SUBAGENT_EFFORT=low claude --continue" <(launch_log)
}

# _grant_record <line...> — write the branch's grant record, the only source a
# resumed claude launch reads its extra dirs from.
_grant_record() {
  mkdir -p "$TEST_REPO/.git/crew/grants/feat"
  printf '%s\n' "$@" >"$TEST_REPO/.git/crew/grants/feat/7-a-thing"
}

# _ro_rule <dir> — the read-only Edit deny-rule word launch_dir_args emits for
# a protocol dir, %q-quoted exactly as printf would (sets $r).
_ro_rule() { printf -v r ' %q' "Edit(/$1/**)"; }

@test "claude resume grants the mandated dirs and the recorded ones, terminated by an option" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  export DISPATCH_GRANT_ROOTS="$(realpath "$BATS_TEST_TMPDIR")"
  extra="$(realpath "$BATS_TEST_TMPDIR")/extra"
  mkdir -p "$extra"
  _grant_record "$extra"
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  line="$(grep -F 'claude --continue' <(launch_log))"
  [[ "$line" == *"--add-dir $DISPATCHER_PROTOCOL_DIR "* ]]
  [[ "$line" == *"--add-dir $DISPATCHER_SKILLS_DIR "* ]]
  [[ "$line" == *"--add-dir $TEST_REPO/.git/crew/artifacts/feat/7-a-thing "* ]]
  [[ "$line" == *"--add-dir $extra "* ]]
  [ -d "$TEST_REPO/.git/crew/artifacts/feat/7-a-thing" ]
  assert_add_dir_terminated "$line"
  _ro_rule "$DISPATCHER_PROTOCOL_DIR"
  [[ "$line" == *"$r"* ]]
}

@test "1687: claude resume stamps the protocol and artifacts dirs and the worktree, never a recorded grant" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  export DISPATCH_GRANT_ROOTS="$(realpath "$BATS_TEST_TMPDIR")"
  extra="$(realpath "$BATS_TEST_TMPDIR")/extra"
  mkdir -p "$extra"
  _grant_record "$extra"
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  for d in "$DISPATCHER_PROTOCOL_DIR" "$DISPATCHER_SKILLS_DIR"; do
    run jq -e --arg p "$(realpath -e "$d")" '.projects[$p].hasTrustDialogAccepted == true' "$HOME/.claude.json"
    [ "$status" -eq 0 ]
  done
  run jq -e --arg a "$(realpath -e "$TEST_REPO/.git/crew/artifacts/feat/7-a-thing")" --arg w "$(realpath -e "$WT")" --arg g "$extra" \
    '.projects[$a].hasTrustDialogAccepted == true and .projects[$w].hasTrustDialogAccepted == true and (.projects | has($g) | not)' "$HOME/.claude.json"
  [ "$status" -eq 0 ]
}

@test "1687: a claude resume that cannot pre-trust its worktree fails before any header write, the resume row and the working status" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  sleep 100 &
  holder_pid=$!
  ln -s "$holder_pid" "$HOME/.claude.json.dispatch.lock"
  touch "$(bus_log)"
  before=$(jq -s '[.[] | select(.kind == "resume")] | length' "$(bus_log)")
  cp "$WT/WORKER_TASK.md" "$BATS_TEST_TMPDIR/task.before"
  old_worker=$(grep -m1 '^worker_id: ' "$WT/WORKER_TASK.md")
  [ -n "$old_worker" ]
  cd "$WT"
  run --separate-stderr run_resume
  kill "$holder_pid" 2>/dev/null || true
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"could not pre-trust worktree"*"held by pid $holder_pid"* ]]
  [ "$(jq -s '[.[] | select(.kind == "resume")] | length' "$(bus_log)")" = "$before" ]
  run ! grep -q ' working resumed' "$STUB_LOG"
  run ! grep -q '^msg ' "$STUB_LOG"
  [ "$(readlink "$HOME/.claude.json.dispatch.lock")" = "$holder_pid" ]
  [ "$(grep -m1 '^worker_id: ' "$WT/WORKER_TASK.md")" = "$old_worker" ]
  run ! grep -q '^resume: true$' "$WT/WORKER_TASK.md"
  cmp "$BATS_TEST_TMPDIR/task.before" "$WT/WORKER_TASK.md"
}

@test "resume stamps the window for --spawn-role and rewrites the protocol-dirs record" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  rec="$TEST_REPO/.git/crew/protocol-dirs/feat/7-a-thing"
  mkdir -p "$(dirname "$rec")"
  printf '%s\n' /stale/protocols /stale/skills "" "" /stale/wt >"$rec"
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  grep -qxF -- "set-window-option -t @4 @crew_dir $TEST_REPO/.git/crew" "$STUB_LOG"
  grep -qxF -- 'set-window-option -t @4 @crew_branch feat/7-a-thing' "$STUB_LOG"
  grep -qxF -- 'set-window-option -t @4 @crew_id c1' "$STUB_LOG"
  grep -qxF -- "set-window-option -t @4 @crew_repo $(basename "$TEST_REPO")" "$STUB_LOG"
  grep -qxF -- 'set-option -p -t %8 @crew_model sonnet' "$STUB_LOG"
  mapfile -t lines <"$rec"
  [ "${#lines[@]}" -eq 7 ]
  [ "${lines[0]}" = "$DISPATCHER_PROTOCOL_DIR" ]
  [ "${lines[1]}" = "$DISPATCHER_SKILLS_DIR" ]
  [ "${lines[4]}" = "$(realpath "$WT")" ]
  jq -e --arg xdg "${XDG_CONFIG_HOME:-$HOME/.config}" 'type == "object" and .XDG_CONFIG_HOME == $xdg' <<<"${lines[5]}"
  [ "${lines[6]}" = "$DISPATCHER_PI_DIR" ]
}

@test "resume on a new window stamps it for --spawn-role" {
  setup_worker_wt
  stub_tmux_no_pane
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  grep -qxF -- "set-window-option -t %99 @crew_dir $TEST_REPO/.git/crew" "$STUB_LOG"
  grep -qxF -- 'set-window-option -t %99 @crew_branch feat/7-a-thing' "$STUB_LOG"
  grep -qxF -- 'set-window-option -t %99 @crew_id c1' "$STUB_LOG"
  grep -qxF -- "set-window-option -t %99 @crew_repo $(basename "$TEST_REPO")" "$STUB_LOG"
}

@test "resume restamps @crew_dispatcher_host from the task header, border included" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  sed -i 's/^crew_id: c1$/&\ndispatcher_host: halo/' "$WT/WORKER_TASK.md"
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  grep -qxF -- 'set-window-option -t @4 @crew_dispatcher_host halo' "$STUB_LOG"
  grep -qF '#{?#{@crew_dispatcher_host}, · ⇄ #{@crew_dispatcher_host},}' "$STUB_LOG"
}

@test "resume leaves @crew_dispatcher_host unset when the header has none" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  grep -qxF -- 'set-window-option -u -t @4 @crew_dispatcher_host' "$STUB_LOG"
  run ! grep -qE '@crew_dispatcher_host [^ ]' "$STUB_LOG"
}

@test "resume refuses a symlinked protocol-dirs record before launching" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  victim="$BATS_TEST_TMPDIR/victim"
  printf 'keep me\n' >"$victim"
  mkdir -p "$TEST_REPO/.git/crew/protocol-dirs/feat"
  ln -s "$victim" "$TEST_REPO/.git/crew/protocol-dirs/feat/7-a-thing"
  cd "$WT"
  run run_resume
  [ "$status" -eq 1 ]
  [[ "$output" == *"refusing to write the protocol-dirs record"* ]]
  [ "$(cat "$victim")" = "keep me" ]
  if [ -f "$STUB_LOG" ]; then run grep -q 'send-keys' "$STUB_LOG"; [ "$status" -ne 0 ]; fi
}

@test "claude resume refuses a symlinked parent of the artifacts dir and creates nothing under its target" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  victim="$BATS_TEST_TMPDIR/victim"
  mkdir -p "$victim" "$TEST_REPO/.git/crew/artifacts"
  ln -s "$victim" "$TEST_REPO/.git/crew/artifacts/feat"
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  [[ "$output" == *"is a symlink or not a directory — not granting"* ]]
  [ -z "$(ls -A "$victim")" ]
  line="$(grep -F 'claude --continue' <(launch_log))"
  [[ "$line" != *"crew/artifacts"* ]]
}

@test "claude resume never reads a grant from the task doc's add_dir: header" {
  evil="$(realpath "$BATS_TEST_TMPDIR")/evil"
  mkdir -p "$evil"
  setup_worker_wt "add_dir: $evil"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  export DISPATCH_GRANT_ROOTS="$(realpath "$BATS_TEST_TMPDIR")"
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  line="$(grep -F 'claude --continue' <(launch_log))"
  [[ "$line" == *"--add-dir $TEST_REPO/.git/crew/artifacts/feat/7-a-thing "* ]]
  [[ "$line" != *"$evil"* ]]
}

@test "claude resume drops an invalid recorded grant with a warning and still launches" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  export DISPATCH_GRANT_ROOTS="$(realpath "$BATS_TEST_TMPDIR")"
  extra="$(realpath "$BATS_TEST_TMPDIR")/extra"
  mkdir -p "$extra"
  _grant_record / "$extra"
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  [[ "$output" == *"dispatch: dropping invalid grant '/' for feat/7-a-thing"* ]]
  line="$(grep -F 'claude --continue' <(launch_log))"
  [[ "$line" != *"--add-dir / "* ]]
  [[ "$line" == *"--add-dir $extra "* ]]
}

@test "claude resume drops a recorded grant that is a hooks dir via core.hooksPath" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  export DISPATCH_GRANT_ROOTS="$(realpath "$BATS_TEST_TMPDIR")"
  extra="$(realpath "$BATS_TEST_TMPDIR")/extra"
  git init -q "$extra"
  git -C "$extra" config core.hooksPath .husky
  mkdir -p "$extra/.husky" "$extra/docs"
  _grant_record "$extra/.husky" "$extra/docs"
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  [[ "$output" == *"dispatch: dropping invalid grant '$extra/.husky' for feat/7-a-thing"* ]]
  line="$(grep -F 'claude --continue' <(launch_log))"
  [[ "$line" != *"--add-dir $extra/.husky "* ]]
  [[ "$line" == *"--add-dir $extra/docs "* ]]
}

@test "claude resume drops a recorded grant outside the grant roots and still launches" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  unset DISPATCH_GRANT_ROOTS
  extra="$(realpath "$BATS_TEST_TMPDIR")/extra"
  mkdir -p "$extra"
  _grant_record "$extra"
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  [[ "$output" == *"dispatch: dropping invalid grant '$extra' for feat/7-a-thing"* ]]
  line="$(grep -F 'claude --continue' <(launch_log))"
  [[ "$line" != *"$extra"* ]]
  [[ "$line" == *"DISPATCH_GRANT_ROOTS=: "* ]]
  [[ "$line" != *"-u DISPATCH_GRANT_ROOTS"* ]]
}

@test "claude resume pins its grant roots into the launch" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  export DISPATCH_GRANT_ROOTS="$(realpath "$BATS_TEST_TMPDIR")"
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  line="$(grep -F 'claude --continue' <(launch_log))"
  [[ "$line" == *"DISPATCH_GRANT_ROOTS=$DISPATCH_GRANT_ROOTS "* ]]
}

@test "restamps protocol_dir into an older task doc and names it in the claude prompt" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  grep -qx "protocol_dir: $DISPATCHER_PROTOCOL_DIR" "$WT/WORKER_TASK.md"
  grep -q -- "live in $DISPATCHER_PROTOCOL_DIR" <(launch_log)
}

@test "resume stamps an absolute artifacts_dir into an older task doc (#2046)" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run grep -q '^artifacts_dir: ' "$WT/WORKER_TASK.md"
  [ "$status" -ne 0 ]
  run run_resume
  [ "$status" -eq 0 ]
  grep -qx "artifacts_dir: $TEST_REPO/.git/crew/artifacts/feat/7-a-thing" "$WT/WORKER_TASK.md"
  # shellcheck source=/dev/null
  . "$BATS_TEST_DIRNAME/../adapters/core/claude-worker-settings.sh"
  tmpd="$(worker_tmpdir_path "$WT")"
  grep -qx "tmpdir: $tmpd" "$WT/WORKER_TASK.md"
  [ -n "$(find "$tmpd" -maxdepth 0 -perm 700)" ]
}

@test "--fresh drops the continue flag" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume --fresh
  [ "$status" -eq 0 ]
  grep -qE 'send-keys -t %8 (-u DISPATCHER_[A-Z]+_DIR )*(DISPATCHER_[A-Z]+_DIR=[^ ]+ |DISPATCH_GRANT_ROOTS=[^ ]+ )*GIT_EDITOR=true GIT_SEQUENCE_EDITOR=: env (-u AGENT_BROWSER_[A-Z_]+ )+AGENT_BROWSER_SESSION=[^ ]+ AGENT_BROWSER_CONFIG=[^ ]+ TMUX_TMPDIR=[^ ]+ TMPDIR=[^ ]+ CREW_WORKER_ID=[^ ]+ CREW_ID=[^ ]+ ENABLE_CLAUDEAI_MCP_SERVERS=false CLAUDE_CODE_ENABLE_PROMPT_SUGGESTION=false CLAUDE_CODE_SUBAGENT_EFFORT=[a-z]+ claude ' <(launch_log)
  run grep -c -- '--continue' <(launch_log)
  [ "$status" -ne 0 ]
  sid="$(grep -oE -- "--session-id $UUID_RE" <(launch_log) | head -1 | cut -d' ' -f2)"
  [ -n "$sid" ]
  [ "$(jq -r 'select(.kind == "resume") | .engine_session' "$(bus_log)" | tail -1)" = "$sid" ]
}

# A codex lead's record holds `-` (its id cannot be pre-assigned): nothing
# attributable, so resume launches fresh instead of reaching for `--last` (#940).
@test "codex resume of a lead with no recorded session id launches fresh" {
  setup_worker_wt
  sed -i -e 's/^engine: claude/engine: codex/' -e 's/^model: sonnet/model: gpt-5.6-sol/' "$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  record_lead 'codex -'
  cd "$WT"
  DISPATCH_PROFILE=work run run_resume
  [ "$status" -eq 0 ]
  [[ "$output" == *"no session id recorded for this lead"* ]]
  grep -q -- 'codex  --profile worker' <(launch_log)
  run grep -c -- 'codex resume' <(launch_log)
  [ "$output" = 0 ]
  # The fresh launch's reorient wording, not the one a restored conversation gets.
  grep -q 'You are resuming an interrupted run on this branch' <(launch_log)
  [ "$(jq -r 'select(.kind == "resume") | .continued' "$(bus_log)" | tail -1)" = false ]
  [ "$(jq -c 'select(.kind == "resume") | .engine_session' "$(bus_log)" | tail -1)" = null ]
  [ "$(cat "$(lead_rec)")" = "codex -" ]
}

# The same hole with no record at all: a worker dispatched before records existed.
@test "codex resume of a lead with no record launches fresh" {
  setup_worker_wt
  sed -i -e 's/^engine: claude/engine: codex/' -e 's/^model: sonnet/model: gpt-5.6-sol/' "$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  DISPATCH_PROFILE=work run run_resume
  [ "$status" -eq 0 ]
  run grep -c -- 'codex resume' <(launch_log)
  [ "$output" = 0 ]
  grep -q 'You are resuming an interrupted run on this branch' <(launch_log)
  [ "$(jq -r 'select(.kind == "resume") | .continued' "$(bus_log)" | tail -1)" = false ]
  # The fresh launch records its engine, so the next resume knows what ran.
  [ "$(cat "$(lead_rec)")" = "codex -" ]
}

@test "codex --fresh drops the resume flag" {
  setup_worker_wt
  sed -i -e 's/^engine: claude/engine: codex/' -e 's/^model: sonnet/model: gpt-5.6-sol/' "$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  DISPATCH_PROFILE=work run run_resume --fresh
  [ "$status" -eq 0 ]
  grep -qE 'send-keys -t %8 (-u DISPATCHER_[A-Z]+_DIR )*(DISPATCHER_[A-Z]+_DIR=[^ ]+ |DISPATCH_GRANT_ROOTS=[^ ]+ )*GIT_EDITOR=true GIT_SEQUENCE_EDITOR=: env (-u AGENT_BROWSER_[A-Z_]+ )+AGENT_BROWSER_SESSION=[^ ]+ AGENT_BROWSER_CONFIG=[^ ]+ TMUX_TMPDIR=[^ ]+ TMPDIR=[^ ]+ CREW_WORKER_ID=[^ ]+ CREW_ID=[^ ]+ codex ' <(launch_log)
  run grep -c -- 'resume --last' <(launch_log)
  [ "$status" -ne 0 ]
  [ "$(jq -c 'select(.kind == "resume") | .engine_session' "$(bus_log)" | tail -1)" = null ]
}

# cursor's --continue resolves inside the cwd's own session bucket
# (<cursor-config>/chats/<md5(cwd)>), so it cannot name another worktree's
# session the way codex's --last does.
@test "cursor resume launches with --continue" {
  setup_worker_wt
  sed -i -e 's/^engine: claude/engine: cursor/' -e 's/^model: sonnet/model: composer-2.5/' "$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  DISPATCH_PROFILE=work run run_resume
  [ "$status" -eq 0 ]
  grep -q 'cursor-agent --continue' <(launch_log)
}

@test "resume treats a cursor task header as grok and deprecates the alias" {
  setup_worker_wt
  sed -i -e 's/^engine: claude/engine: cursor/' -e 's/^model: sonnet/model: composer-2.5/' "$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  DISPATCH_PROFILE=work run --separate-stderr run_resume --print
  [ "$status" -eq 0 ]
  [[ "$stderr" == *"dispatch resume: --agent cursor is deprecated; use --agent grok"* ]]
  [[ "$output" == *"engine: grok"* ]]
  DISPATCH_PROFILE=work run --separate-stderr run_resume
  [ "$status" -eq 0 ]
  [[ "$stderr" == *"dispatch resume: --agent cursor is deprecated; use --agent grok"* ]]
  grep -q 'cursor-agent --continue' <(launch_log)
}

@test "cursor --fresh drops the continue flag" {
  setup_worker_wt
  sed -i -e 's/^engine: claude/engine: cursor/' -e 's/^model: sonnet/model: composer-2.5/' "$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  DISPATCH_PROFILE=work run run_resume --fresh
  [ "$status" -eq 0 ]
  grep -qE 'send-keys -t %8 (-u DISPATCHER_[A-Z]+_DIR )*(DISPATCHER_[A-Z]+_DIR=[^ ]+ |DISPATCH_GRANT_ROOTS=[^ ]+ )*GIT_EDITOR=true GIT_SEQUENCE_EDITOR=: env (-u AGENT_BROWSER_[A-Z_]+ )+AGENT_BROWSER_SESSION=[^ ]+ AGENT_BROWSER_CONFIG=[^ ]+ TMUX_TMPDIR=[^ ]+ TMPDIR=[^ ]+ CREW_WORKER_ID=[^ ]+ CREW_ID=[^ ]+ CURSOR_CLI_INDEXED_GREP=0 cursor-agent ' <(launch_log)
  run grep -c -- '--continue' <(launch_log)
  [ "$status" -ne 0 ]
}

@test "pi resume of a legacy grid lead relaunches fresh with a recorded id and reapplies the protocol" {
  setup_worker_wt 'roles: plan-critic,reviewer'
  sed -i -e 's/^engine: claude/engine: pi/' -e 's|^model: sonnet|model: openrouter/deepseek/deepseek-v4-flash|' "$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  grep -qE "PI_CODING_AGENT_DIR=$HOME/.pi/dispatcher-worker pi +--name iris .*--thinking medium --session-id $UUID_RE --append-system-prompt" <(launch_log)
  run grep -c -- '--continue' <(launch_log)
  [ "$output" = 0 ]
  grep -q 'Read SPEC.md and PLAN.md' <(launch_log)
  grep -q -- "--append-system-prompt $DISPATCHER_PROTOCOL_DIR/WORKER_PROTOCOL.pi.md" <(launch_log)
  grep -q -- '--no-approve' <(launch_log)
  [ "$(grep -cF -- " --no-approve -e $DISPATCHER_PI_DIR/extensions/subagent/index.ts" <(launch_log))" -eq 1 ]
  grep -q 'role panes (plan-critic,reviewer) may still be parked' <(launch_log)
  grep -qF -- "Follow $DISPATCHER_PROTOCOL_DIR/WORKER_GRID.pi.md Grid mode and address them through the crew bus." <(launch_log)
  [ "$(jq -r .defaultProjectTrust "$HOME/.pi/dispatcher-worker/settings.json")" = never ]
  [ "$(jq -r 'select(.kind == "resume") | .continued' "$(bus_log)" | tail -1)" = false ]
  sid="$(grep -oE -- "--session-id $UUID_RE" <(launch_log) | head -1 | cut -d' ' -f2)"
  [ "$(cat "$(lead_rec)")" = "pi $sid" ]
}

@test "pi resume keeps the recorded session id when its transcript is in the pi store" {
  setup_worker_wt
  sed -i -e 's/^engine: claude/engine: pi/' -e 's|^model: sonnet|model: openrouter/deepseek/deepseek-v4-flash|' "$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  sid=11111111-2222-4333-8444-555555555555
  mkdir -p "$(dirname "$(lead_rec)")" "$HOME/.pi/dispatcher-worker/sessions/--some-wt--"
  printf 'pi %s\n' "$sid" >"$(lead_rec)"
  : >"$HOME/.pi/dispatcher-worker/sessions/--some-wt--/2026-01-01T00-00-00-000Z_$sid.jsonl"
  cd "$WT"
  run --separate-stderr run_resume
  [ "$status" -eq 0 ]
  [[ $stderr != *"no transcript"* ]]
  grep -qF -- "--session-id $sid" <(launch_log)
  [ "$(cat "$(lead_rec)")" = "pi $sid" ]
}

@test "pi resume says it starts fresh when the recorded session has no transcript" {
  setup_worker_wt
  sed -i -e 's/^engine: claude/engine: pi/' -e 's|^model: sonnet|model: openrouter/deepseek/deepseek-v4-flash|' "$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  sid=11111111-2222-4333-8444-555555555555
  mkdir -p "$(dirname "$(lead_rec)")" "$HOME/.pi/dispatcher-worker/sessions"
  printf 'pi %s\n' "$sid" >"$(lead_rec)"
  cd "$WT"
  run --separate-stderr run_resume
  [ "$status" -eq 0 ]
  [[ $stderr == *"the lead's recorded pi session has no transcript — relaunching fresh"* ]]
  run grep -cF -- "--session-id $sid" <(launch_log)
  [ "$output" = 0 ]
  grep -qE -- "--session-id $UUID_RE" <(launch_log)
  [ "$(jq -r 'select(.kind == "resume") | .continued' "$(bus_log)" | tail -1)" = false ]
}

@test "pi resume of a legacy lead with no role grid still continues the latest session" {
  setup_worker_wt
  sed -i -e 's/^engine: claude/engine: pi/' -e 's|^model: sonnet|model: openrouter/deepseek/deepseek-v4-flash|' "$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  grep -q "PI_CODING_AGENT_DIR=$HOME/.pi/dispatcher-worker pi --continue" <(launch_log)
  [ "$(grep -cF -- " --no-approve -e $DISPATCHER_PI_DIR/extensions/subagent/index.ts" <(launch_log))" -eq 1 ]
  run grep -c -- '--session-id' <(launch_log)
  [ "$output" = 0 ]
  [ ! -e "$(lead_rec)" ]
}

@test "resuming a review lead with a grid points it at REVIEW_TASK's role-grid path" {
  setup_worker_wt 'roles: reviewer,refuter'
  sed -i -e 's/^kind: implement/kind: review/' -e 's/^engine: claude/engine: pi/' -e 's|^model: sonnet|model: openrouter/deepseek/deepseek-v4.1-flash|' "$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  grep -q 'REVIEW_TASK.md Role-grid path' <(launch_log)
  run grep -c 'WORKER_GRID.*Grid mode' <(launch_log)
  [ "$output" = 0 ]
}

@test "pi resume passes the worktree's project skills and the harness skills with --skill" {
  setup_worker_wt
  mkdir -p "$WT/.agents/skills/preview"
  printf -- '---\nname: preview\ndescription: seeded\n---\n' >"$WT/.agents/skills/preview/SKILL.md"
  sed -i -e 's/^engine: claude/engine: pi/' -e 's|^model: sonnet|model: openrouter/deepseek/deepseek-v4-flash|' "$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  grep -q -- "--no-approve -e $DISPATCHER_PI_DIR/extensions/subagent/index.ts --skill $WT/.agents/skills --skill $DISPATCHER_SKILLS_DIR " <(launch_log)
}

@test "pi resume refuses when the subagent extension is missing, before any window is created" {
  setup_worker_wt
  sed -i -e 's/^engine: claude/engine: pi/' -e 's|^model: sonnet|model: openrouter/deepseek/deepseek-v4-flash|' "$WT/WORKER_TASK.md"
  stub_tmux_no_pane
  mkdir -p "$BATS_TEST_TMPDIR/empty-pi"
  export DISPATCHER_PI_DIR="$BATS_TEST_TMPDIR/empty-pi"
  cd "$WT"
  run run_resume
  [ "$status" -ne 0 ]
  [[ "$output" == *"pi subagent extension missing: $BATS_TEST_TMPDIR/empty-pi/extensions/subagent/index.ts"* ]]
  run grep -c -- 'new-window' "$STUB_LOG"
  [ "$status" -ne 0 ]
}

@test "pi resume passes only the harness skills when the worktree has none" {
  setup_worker_wt
  sed -i -e 's/^engine: claude/engine: pi/' -e 's|^model: sonnet|model: openrouter/deepseek/deepseek-v4-flash|' "$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  grep -q -- "--no-approve -e $DISPATCHER_PI_DIR/extensions/subagent/index.ts --skill $DISPATCHER_SKILLS_DIR " <(launch_log)
  [ "$(grep -cF -- '--skill' <(launch_log))" -eq 1 ]
}

# A non-Nix install leaves @skillsDir@ unsubstituted, so the path is not a
# directory and the probe has to drop it rather than hand pi a literal.
@test "pi resume omits --skill when neither the worktree nor the harness dir exists" {
  setup_worker_wt
  export DISPATCHER_SKILLS_DIR="$TEST_REPO/no-such-skills"
  sed -i -e 's/^engine: claude/engine: pi/' -e 's|^model: sonnet|model: openrouter/deepseek/deepseek-v4-flash|' "$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  run grep -F -- '--skill' <(launch_log)
  [ "$status" -ne 0 ]
}

@test "pi --fresh drops the continue flag" {
  setup_worker_wt
  sed -i -e 's/^engine: claude/engine: pi/' -e 's|^model: sonnet|model: openrouter/deepseek/deepseek-v4-flash|' "$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume --fresh
  [ "$status" -eq 0 ]
  grep -qE 'send-keys -t %8 (-u DISPATCHER_[A-Z]+_DIR )*(DISPATCHER_[A-Z]+_DIR=[^ ]+ |DISPATCH_GRANT_ROOTS=[^ ]+ )*GIT_EDITOR=true GIT_SEQUENCE_EDITOR=: env (-u AGENT_BROWSER_[A-Z_]+ )+AGENT_BROWSER_SESSION=[^ ]+ AGENT_BROWSER_CONFIG=[^ ]+ TMUX_TMPDIR=[^ ]+ TMPDIR=[^ ]+ CREW_WORKER_ID=[^ ]+ CREW_ID=[^ ]+ PI_CODING_AGENT_DIR=[^ ]+ pi ' <(launch_log)
  run grep -c -- '--continue' <(launch_log)
  [ "$status" -ne 0 ]
}

@test "pi resume fails closed when the agent dir cannot be seeded" {
  setup_worker_wt
  sed -i -e 's/^engine: claude/engine: pi/' -e 's|^model: sonnet|model: openrouter/deepseek/deepseek-v4-flash|' "$WT/WORKER_TASK.md"
  cat >"$STUB_DIR/crew" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_LOG"
if [ "$1" = pi-agent-dir ]; then exit 0; fi
if [ "$1" = engine-cmd ]; then
  c="${2#.}"
  c="${c%-wrapped}"
  case "$c" in
  agy | claude | codex | cursor-agent | node | pi) exit 0 ;;
  esac
  exit 1
fi
exit 0
EOF
  chmod +x "$STUB_DIR/crew"
  cd "$WT"
  run run_resume
  [ "$status" -eq 1 ]
  [[ "$output" == *"could not seed the pi worker agent dir"* ]]
  run grep -c -- 'send-keys' "$STUB_LOG"
  [ "$status" -ne 0 ]
  run grep -c -- 'new-window' "$STUB_LOG"
  [ "$status" -ne 0 ]
}

@test "pi resume --print does not seed the agent dir" {
  setup_worker_wt
  sed -i -e 's/^engine: claude/engine: pi/' -e 's|^model: sonnet|model: openrouter/deepseek/deepseek-v4-flash|' "$WT/WORKER_TASK.md"
  cd "$WT"
  run run_resume --print
  [ "$status" -eq 0 ]
  [ ! -d "$HOME/.pi/dispatcher-worker" ]
}

@test "pi resume leaves the ambient ~/.pi/agent fixture untouched and does not leak secrets" {
  setup_worker_wt
  sed -i -e 's/^engine: claude/engine: pi/' -e 's|^model: sonnet|model: openrouter/deepseek/deepseek-v4-flash|' "$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  mkdir -p "$HOME/.pi/agent"
  printf '{"opencode":{"type":"api_key","key":"SECRET-RESUME-FIXTURE"}}\n' >"$HOME/.pi/agent/auth.json"
  printf '{"defaultProjectTrust":"always"}\n' >"$HOME/.pi/agent/settings.json"
  before_auth=$(sha256sum "$HOME/.pi/agent/auth.json")
  before_settings=$(sha256sum "$HOME/.pi/agent/settings.json")
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  [ "$(sha256sum "$HOME/.pi/agent/auth.json")" = "$before_auth" ]
  [ "$(sha256sum "$HOME/.pi/agent/settings.json")" = "$before_settings" ]
  run grep -rF SECRET-RESUME-FIXTURE "$HOME/.pi/dispatcher-worker"
  [ "$status" -ne 0 ]
}

@test "the reorient prompt tells the worker not to trust its last plan" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  grep -q 'do not trust the last plan in your transcript' <(launch_log)
}

@test "plan provided resume prompt keeps the code review gate (#306)" {
  setup_worker_wt
  sed -i 's/^plan: required/plan: provided/' "$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  grep -q 'Only planning is skipped' <(launch_log)
  grep -q 'Run your code review gate' <(launch_log)
}

@test "plan provided resume prompt for a kind: review worker has no code review gate to keep (#306)" {
  setup_worker_wt
  sed -i -e 's/^plan: required/plan: provided/' -e 's/^kind: implement/kind: review/' "$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  grep -q 'plan of record' <(launch_log)
  run ! grep -q 'Only planning is skipped' <(launch_log)
}

@test "trailing arguments are appended to the prompt" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume the review comments are the priority
  [ "$status" -eq 0 ]
  grep -q 'the review comments are the priority' <(launch_log)
}

# The prompt lives in the launch script; the typed line carries only the
# script's one quoted path.
@test "no launch string contains an apostrophe" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  run grep -c "send-keys.*'.*'.*'" <(launch_log)
  [ "$status" -ne 0 ]
  raw="$(grep 'send-keys' "$STUB_LOG")"
  [ "$(grep -o "'" <<<"$raw" | wc -l)" -eq 2 ]
}

# #470: the task header and the branch name are worker-writable, and the launch
# script they are spliced into runs as the operator. A refused resume writes no
# launch script, types nothing into a pane, and runs nothing.
_assert_refused_unlaunched() { # <field> <marker>
  [ "$status" -eq 1 ]
  [[ "$output" == *"refusing to launch: $1"* ]]
  [ ! -e "$2" ]
  run ! grep -q 'send-keys' "$STUB_LOG"
  [ ! -e "$TEST_REPO/.git/crew/launch" ]
}

@test "resume refuses a command substitution in the header's agent_name" {
  marker="$BATS_TEST_TMPDIR/pwned"
  setup_worker_wt
  sed -i "s|^agent_name: .*|agent_name: \$(touch $marker)|" "$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume
  _assert_refused_unlaunched agent_name "$marker"
}

@test "resume refuses shell metacharacters in the header's crew_id" {
  marker="$BATS_TEST_TMPDIR/pwned"
  setup_worker_wt
  sed -i "s|^crew_id: .*|crew_id: c1;touch $marker|" "$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume
  _assert_refused_unlaunched crew_id "$marker"
}

@test "resume refuses a quote-break in the header's roles" {
  marker="$BATS_TEST_TMPDIR/pwned"
  setup_worker_wt
  sed -i "/^roles: /d" "$WT/WORKER_TASK.md"
  sed -i "s|^agent_name: iris|agent_name: iris\nroles: x'; touch $marker; '|" "$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume
  _assert_refused_unlaunched roles "$marker"
}

@test "resume refuses shell metacharacters in the header's model and effort" {
  marker="$BATS_TEST_TMPDIR/pwned"
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  cp WORKER_TASK.md "$BATS_TEST_TMPDIR/task.orig"
  sed -i "s|^model: .*|model: sonnet;touch $marker|" WORKER_TASK.md
  run run_resume
  _assert_refused_unlaunched model "$marker"
  cp "$BATS_TEST_TMPDIR/task.orig" WORKER_TASK.md
  sed -i "s|^effort: .*|effort: medium\$(touch $marker)|" WORKER_TASK.md
  run run_resume
  _assert_refused_unlaunched effort "$marker"
}

@test "resume refuses a branch name carrying a command substitution" {
  marker="$BATS_TEST_TMPDIR/pwned"
  git -C "$TEST_REPO" worktree add -q -b 'feat/$(touch${IFS}pwned)' "$TEST_REPO/evilwt" HEAD
  WT="$TEST_REPO/evilwt"
  printf 'tier: standard\nkind: implement\nengine: claude\nmodel: sonnet\neffort: medium\ncrew_id: c1\nagent_name: iris\n\n## Task\nx\n' >"$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume
  [ "$status" -eq 1 ]
  [[ "$output" == *"refusing to launch: branch name"* ]]
  [ ! -e "$WT/pwned" ] && [ ! -e pwned ]
  run ! grep -q 'send-keys' "$STUB_LOG"
  [ ! -e "$TEST_REPO/.git/crew/launch" ]
}

@test "resume still launches a plain worker for claude and pi" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  DISPATCH_SESSION_ID=s2-100 run run_resume
  [ "$status" -eq 0 ]
  grep -q 'CREW_WORKER_ID=worker:feat/7-a-thing#s2-100 CREW_ID=c1 ENABLE_CLAUDEAI_MCP_SERVERS=false CLAUDE_CODE_ENABLE_PROMPT_SUGGESTION=false CLAUDE_CODE_SUBAGENT_EFFORT=[a-z]* claude ' <(launch_log)
  grep -q -- '--name iris --model sonnet --effort medium' <(launch_log)
  sed -i -e 's|^engine: .*|engine: pi|' -e 's|^model: .*|model: openrouter/deepseek/deepseek-v4-flash|' WORKER_TASK.md
  : >"$STUB_LOG"
  DISPATCH_SESSION_ID=s3-101 run run_resume
  [ "$status" -eq 0 ]
  grep -q 'CREW_WORKER_ID=worker:feat/7-a-thing#s3-101 CREW_ID=c1 ' <(launch_log)
  grep -q -- '--name iris --model openrouter/deepseek/deepseek-v4-flash --thinking medium' <(launch_log)
}

@test "resume accepts an OpenRouter preset model id for a pi lead" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  sed -i -e 's|^engine: .*|engine: pi|' -e 's|^model: .*|model: openrouter/@preset/ds-flash-1017|' WORKER_TASK.md
  DISPATCH_SESSION_ID=s4-102 run run_resume
  [ "$status" -eq 0 ]
  grep -q -- '--name iris --model openrouter/@preset/ds-flash-1017 --thinking medium' <(launch_log)
}

@test "resume: a local pi lead gets its reviewModel and effortThinking, as dispatch launches it" {
  setup_worker_wt
  local id=lemonade/Qwen3.8-Flash-Next-MTP
  mkdir -p "$XDG_CONFIG_HOME/dispatcher"
  printf '{"localModels":{"%s":{"baseUrl":"http://halo.test:13305/v1","contextWindow":131072,"effortThinking":{"medium":"off"},"reviewModel":"openrouter/@preset/ds-flash-1017:max"}}}\n' "$id" \
    >"$XDG_CONFIG_HOME/dispatcher/settings.json"
  printf '#!/usr/bin/env bash\nprintf "%%s\\n" "{\"data\":[{\"id\":\"Qwen3.8-Flash-Next-MTP\"}]}"\n' >"$STUB_DIR/curl"
  chmod +x "$STUB_DIR/curl"
  sed -i -e 's/^engine: claude/engine: pi/' -e "s|^model: sonnet|model: $id|" "$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume --ignore-map
  [ "$status" -eq 0 ]
  line="$(grep -F 'pi --continue' <(launch_log))"
  [[ "$line" == *"DISPATCHER_PI_REVIEW_MODEL=openrouter/@preset/ds-flash-1017:max pi --continue"* ]]
  [[ "$line" == *"--model $id --thinking off "* ]]
}

bus_log() { printf '%s/.git/crew/events.jsonl' "$TEST_REPO"; }

UUID_RE='[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}'
LEAD_ID=aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa
ROLE_ID=bbbbbbbb-2222-4222-8222-bbbbbbbbbbbb

lead_rec_for() { printf '%s/.git/crew/leads/%s' "$TEST_REPO" "$1"; }
lead_rec() { lead_rec_for feat/7-a-thing; }

# claude_transcript <id> <age-seconds> — a transcript for the worktree's project
# dir, <age-seconds> old. Named claude_transcript so it cannot shadow a fixture.
claude_transcript() {
  local dir
  dir="$HOME/.claude/projects/$(git -C "$WT" rev-parse --show-toplevel | sed 's/[^a-zA-Z0-9]/-/g')"
  mkdir -p "$dir"
  printf '{}\n' >"$dir/$1.jsonl"
  touch -d "$2 seconds ago" "$dir/$1.jsonl"
}

# record_lead <line> — plant the lead's session record as a dispatch would.
record_lead() { record_lead_for feat/7-a-thing "$1"; }

# record_lead_for <branch> <line> — same, for any branch of $TEST_REPO.
record_lead_for() {
  mkdir -p "$(dirname "$(lead_rec_for "$1")")"
  printf '%s\n' "$2" >"$(lead_rec_for "$1")"
}

@test "claude resume attaches to the recorded lead session, not a newer role transcript" {
  setup_worker_wt 'roles: reviewer'
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  claude_transcript "$LEAD_ID" 600
  claude_transcript "$ROLE_ID" 5
  record_lead "claude $LEAD_ID"
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  grep -q "claude --resume $LEAD_ID --name iris" <(launch_log)
  grep -qF -- "Follow $DISPATCHER_PROTOCOL_DIR/WORKER_GRID.claude.md Grid mode and address them through the crew bus." <(launch_log)
  run grep -c -- '--continue' <(launch_log)
  [ "$output" = 0 ]
  run grep -c -- '--session-id' <(launch_log)
  [ "$output" = 0 ]
  [ "$(jq -r 'select(.kind == "resume") | .continued' "$(bus_log)" | tail -1)" = true ]
  [ "$(cat "$(lead_rec)")" = "claude $LEAD_ID" ]
  [ "$(jq -r 'select(.kind == "resume") | .engine_session' "$(bus_log)" | tail -1)" = "$LEAD_ID" ]
}

@test "a codex resume names the unrendered WORKER_GRID.md for its role grid" {
  setup_worker_wt 'roles: reviewer'
  sed -i -e "s/^engine: .*/engine: codex/" -e "s|^model: .*|model: gpt-5.6-terra|" -e "s/^effort: .*/effort: medium/" "$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  DISPATCH_PROFILE=work run run_resume
  [ "$status" -eq 0 ]
  grep -qF -- "Follow $DISPATCHER_PROTOCOL_DIR/WORKER_GRID.md Grid mode and address them through the crew bus." <(launch_log)
}

@test "pi resume attaches to the recorded lead session by id" {
  setup_worker_wt 'roles: reviewer'
  sed -i -e 's/^engine: claude/engine: pi/' -e 's|^model: sonnet|model: openrouter/deepseek/deepseek-v4-flash|' "$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  record_lead "pi $LEAD_ID"
  mkdir -p "$HOME/.pi/dispatcher-worker/sessions/--wt--"
  : >"$HOME/.pi/dispatcher-worker/sessions/--wt--/2026-01-01T00-00-00-000Z_$LEAD_ID.jsonl"
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  grep -q -- "--thinking medium --session-id $LEAD_ID --append-system-prompt" <(launch_log)
  run grep -c -- '--continue' <(launch_log)
  [ "$output" = 0 ]
  grep -q 'this session has been resumed' <(launch_log)
  [ "$(jq -r 'select(.kind == "resume") | .continued' "$(bus_log)" | tail -1)" = true ]
  [ "$(cat "$(lead_rec)")" = "pi $LEAD_ID" ]
  [ "$(jq -r 'select(.kind == "resume") | .engine_session' "$(bus_log)" | tail -1)" = "$LEAD_ID" ]
}

@test "legacy claude worker with several transcripts relaunches fresh and records a new id" {
  setup_worker_wt 'roles: reviewer'
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  claude_transcript "$LEAD_ID" 600
  claude_transcript "$ROLE_ID" 5
  claude_transcript agent-a1b2c3 1
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  [[ "$output" == *"role panes"* ]]
  run grep -c -- '--continue' <(launch_log)
  [ "$output" = 0 ]
  grep -q 'Read SPEC.md and PLAN.md' <(launch_log)
  [ "$(jq -r 'select(.kind == "resume") | .continued' "$(bus_log)" | tail -1)" = false ]
  grep -qE -- "--effort medium --session-id $UUID_RE " <(launch_log)
  sid="$(grep -oE -- "--session-id $UUID_RE" <(launch_log) | head -1 | cut -d' ' -f2)"
  [ "$sid" != "$LEAD_ID" ]
  [ "$sid" != "$ROLE_ID" ]
  [ "$(cat "$(lead_rec)")" = "claude $sid" ]
}

@test "legacy solo claude worker continues even with one transcript" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  claude_transcript "$LEAD_ID" 600
  claude_transcript agent-a1b2c3 1
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  grep -q 'claude --continue --name iris' <(launch_log)
  run grep -c -- '--resume' <(launch_log)
  [ "$output" = 0 ]
  [ ! -e "$(lead_rec)" ]
}

@test "an engine switch to claude never adopts a lone transcript as the lead's" {
  setup_worker_wt 'roles: reviewer'
  sed -i -e 's/^engine: claude/engine: codex/' -e 's/^model: sonnet/model: gpt-5.6-sol/' "$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  claude_transcript "$ROLE_ID" 600
  cd "$WT"
  run run_resume --agent claude --model sonnet
  [ "$status" -eq 0 ]
  run grep -c -- '--continue\|--resume' <(launch_log)
  [ "$output" = 0 ]
  grep -qE -- "--session-id $UUID_RE " <(launch_log)
  sid="$(grep -oE -- "--session-id $UUID_RE" <(launch_log) | head -1 | cut -d' ' -f2)"
  [ "$sid" != "$ROLE_ID" ]
  [ "$(cat "$(lead_rec)")" = "claude $sid" ]
}

@test "an engine switch to claude with no roles stamp and no roles.json never adopts a lone transcript" {
  setup_worker_wt
  sed -i -e 's/^engine: claude/engine: codex/' -e 's/^model: sonnet/model: gpt-5.6-sol/' "$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  claude_transcript "$ROLE_ID" 600
  cd "$WT"
  run run_resume --agent claude --model sonnet
  [ "$status" -eq 0 ]
  run grep -c -- '--continue\|--resume' <(launch_log)
  [ "$output" = 0 ]
  sid="$(grep -oE -- "--session-id $UUID_RE" <(launch_log) | head -1 | cut -d' ' -f2)"
  [ -n "$sid" ]
  [ "$sid" != "$ROLE_ID" ]
  [ "$(cat "$(lead_rec)")" = "claude $sid" ]
}

@test "a roles.json beside the branch's artifacts marks role panes even without a roles stamp" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  mkdir -p "$TEST_REPO/.git/crew/artifacts/feat/7-a-thing"
  printf '{}\n' >"$TEST_REPO/.git/crew/artifacts/feat/7-a-thing/roles.json"
  claude_transcript "$ROLE_ID" 600
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  [[ "$output" == *"role panes"* ]]
  run grep -c -- '--continue\|--resume' <(launch_log)
  [ "$output" = 0 ]
  grep -qE -- "--session-id $UUID_RE " <(launch_log)
}

@test "a pending tombstone relaunches fresh and the launch overwrites it" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  claude_transcript "$ROLE_ID" 600
  record_lead 'pending -'
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  [[ "$output" == *"never launched"* ]]
  run grep -c -- '--continue\|--resume' <(launch_log)
  [ "$output" = 0 ]
  sid="$(grep -oE -- "--session-id $UUID_RE" <(launch_log) | head -1 | cut -d' ' -f2)"
  [ "$sid" != "$ROLE_ID" ]
  [ "$(cat "$(lead_rec)")" = "claude $sid" ]
}

@test "a grid lead with no record never resumes a lone transcript" {
  setup_worker_wt 'roles: reviewer'
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  claude_transcript "$ROLE_ID" 600
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  run grep -c -- '--continue\|--resume' <(launch_log)
  [ "$output" = 0 ]
  sid="$(grep -oE -- "--session-id $UUID_RE" <(launch_log) | head -1 | cut -d' ' -f2)"
  [ -n "$sid" ]
  [ "$sid" != "$ROLE_ID" ]
  [ "$(cat "$(lead_rec)")" = "claude $sid" ]
}

# The #940 incident, as two leads: both records hold `codex -`, A resumes first
# (so its session is the newest codex has), and B — seconds later, in its own
# worktree — must not be handed A's conversation.
@test "a codex lead resumed after another codex lead launches fresh, never on the first's session (#940)" {
  setup_worker_wt
  sed -i -e 's/^engine: claude/engine: codex/' -e 's/^model: sonnet/model: gpt-5.6-sol/' "$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  record_lead 'codex -'
  cd "$WT"
  DISPATCH_PROFILE=work run run_resume
  [ "$status" -eq 0 ]
  setup_second_wt feat/7-b-thing
  sed -i -e 's/^engine: claude/engine: codex/' -e 's/^model: sonnet/model: gpt-5.6-sol/' "$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  record_lead 'codex -'
  cd "$WT"
  DISPATCH_PROFILE=work run run_resume
  [ "$status" -eq 0 ]
  # Neither lead was offered codex's global latest.
  run grep -c -- '--last' <(launch_log)
  [ "$output" = 0 ]
  run grep -c -- 'codex resume' <(launch_log)
  [ "$output" = 0 ]
  grep -q 'You are resuming an interrupted run on this branch' <(launch_log)
  [ "$(jq -r 'select(.kind == "resume") | .continued' "$(bus_log)" | sort -u)" = false ]
  [ "$(jq -r 'select(.kind == "resume") | .engine_session' "$(bus_log)" | sort -u)" = null ]
  [ "$(cat "$(lead_rec_for feat/7-b-thing)")" = "codex -" ]
}

@test "a codex lead record with a real session id resumes that id, never --last" {
  setup_worker_wt
  sed -i -e 's/^engine: claude/engine: codex/' -e 's/^model: sonnet/model: gpt-5.6-sol/' "$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  record_lead "codex $LEAD_ID"
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  grep -q "codex resume $LEAD_ID --profile worker" <(launch_log)
  run grep -c -- '--last' <(launch_log)
  [ "$output" = 0 ]
  [ "$(jq -r 'select(.kind == "resume") | .continued' "$(bus_log)" | tail -1)" = true ]
  [ "$(jq -r 'select(.kind == "resume") | .engine_session' "$(bus_log)" | tail -1)" = "$LEAD_ID" ]
  [ "$(cat "$(lead_rec)")" = "codex $LEAD_ID" ]
}

@test "a codex lead record with role panes relaunches fresh and keeps the record" {
  setup_worker_wt 'roles: reviewer'
  sed -i -e 's/^engine: claude/engine: codex/' -e 's/^model: sonnet/model: gpt-5.6-sol/' "$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  record_lead 'codex -'
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  run grep -c -- 'resume --last' <(launch_log)
  [ "$output" = 0 ]
  [ "$(cat "$(lead_rec)")" = "codex -" ]
}

@test "a claude record with no id is malformed and relaunches fresh" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  claude_transcript "$ROLE_ID" 600
  record_lead 'claude -'
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  [[ "$output" == *"malformed"* ]]
  run grep -c -- '--continue\|--resume' <(launch_log)
  [ "$output" = 0 ]
  grep -qE "^claude $UUID_RE\$" "$(lead_rec)"
}

@test "legacy claude worker with no transcript still uses --continue and records nothing" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  grep -q 'claude --continue --name iris' <(launch_log)
  [ ! -e "$(lead_rec)" ]
}

@test "a malformed lead record relaunches fresh and never reaches the launch command" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  record_lead 'claude x;touch pwn'
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  [ ! -e "$WT/pwn" ]
  [ ! -e pwn ]
  run grep -c -F 'touch pwn' <(launch_log)
  [ "$output" = 0 ]
  run grep -c -- '--continue' <(launch_log)
  [ "$output" = 0 ]
  grep -q 'Read SPEC.md and PLAN.md' <(launch_log)
  grep -qE -- "--session-id $UUID_RE " <(launch_log)
  grep -qE "^claude $UUID_RE\$" "$(lead_rec)"
}

@test "a lead record for another engine relaunches fresh" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  claude_transcript "$LEAD_ID" 600
  record_lead "pi $LEAD_ID"
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  [[ "$output" == *"the lead ran pi, not claude"* ]]
  run grep -c -- '--continue\|--resume' <(launch_log)
  [ "$output" = 0 ]
  grep -q 'Read SPEC.md and PLAN.md' <(launch_log)
  grep -qE "^claude $UUID_RE\$" "$(lead_rec)"
}

@test "cross-engine resume records continued false and the new engine (#459)" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  sed -i -e 's/^engine: claude/engine: codex/' "$WT/WORKER_TASK.md"
  cd "$WT"
  run run_resume --agent claude
  [ "$status" -eq 0 ]
  [[ "$output" == *"the lead ran codex, not claude"* ]]
  row="$(jq -c 'select(.kind == "resume")' "$(bus_log)" | tail -1)"
  [ "$(jq -r .continued <<<"$row")" = false ]
  [ "$(jq -r .engine <<<"$row")" = claude ]
  [ "$(jq -r .prev_worker_id <<<"$row")" = 'worker:feat/7-a-thing#s1-99' ]
}

@test "a recorded claude session whose transcript is gone relaunches fresh" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  record_lead "claude $LEAD_ID"
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  run grep -c -- '--continue\|--resume' <(launch_log)
  [ "$output" = 0 ]
  grep -q 'Read SPEC.md and PLAN.md' <(launch_log)
  grep -qE -- "--session-id $UUID_RE " <(launch_log)
  [ "$(cat "$(lead_rec)")" != "claude $LEAD_ID" ]
}

@test "--fresh rewrites the lead record with a new id" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  claude_transcript "$LEAD_ID" 600
  record_lead "claude $LEAD_ID"
  cd "$WT"
  run run_resume --fresh
  [ "$status" -eq 0 ]
  grep -qE -- "--effort medium --session-id $UUID_RE " <(launch_log)
  sid="$(grep -oE -- "--session-id $UUID_RE" <(launch_log) | head -1 | cut -d' ' -f2)"
  [ "$sid" != "$LEAD_ID" ]
  [ "$(cat "$(lead_rec)")" = "claude $sid" ]
}

@test "--print reports the lead session and writes no record" {
  setup_worker_wt
  claude_transcript "$LEAD_ID" 600
  cd "$WT"
  run run_resume --print --fresh
  [ "$status" -eq 0 ]
  [ ! -e "$(lead_rec)" ]
  [ ! -e "$TEST_REPO/.git/crew/leads" ]
  record_lead "claude $LEAD_ID"
  run run_resume --print
  [ "$status" -eq 0 ]
  [[ "$output" == *"lead_session: $LEAD_ID"* ]]
  [[ "$output" == *"continue: true"* ]]
}

@test "codex --fresh replaces a stale lead record with one naming codex and no id" {
  setup_worker_wt
  sed -i -e 's/^engine: claude/engine: codex/' -e 's/^model: sonnet/model: gpt-5.6-sol/' "$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  record_lead "claude $LEAD_ID"
  cd "$WT"
  run run_resume --fresh
  [ "$status" -eq 0 ]
  [ "$(cat "$(lead_rec)")" = "codex -" ]
}

@test "a symlinked leads dir is never written through" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  mkdir -p "$TEST_REPO/elsewhere"
  mkdir -p "$TEST_REPO/.git/crew"
  ln -s "$TEST_REPO/elsewhere" "$TEST_REPO/.git/crew/leads"
  cd "$WT"
  run run_resume --fresh
  [ "$status" -eq 0 ]
  [[ "$output" == *"symlink"* ]]
  [ -z "$(ls -A "$TEST_REPO/elsewhere")" ]
  grep -qE -- "--session-id $UUID_RE " <(launch_log)
}

# The reader must apply the writer's safety check: a symlinked leads dir is
# followed by a plain existence test, so a record planted in its target would
# attach resume to whatever session it names — here a role's.
@test "a symlinked leads dir is never read through: a role's session is not adopted" {
  setup_worker_wt 'roles: reviewer'
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  claude_transcript "$ROLE_ID" 600
  mkdir -p "$TEST_REPO/elsewhere/feat"
  printf 'claude %s\n' "$ROLE_ID" >"$TEST_REPO/elsewhere/feat/7-a-thing"
  mkdir -p "$TEST_REPO/.git/crew"
  ln -s "$TEST_REPO/elsewhere" "$TEST_REPO/.git/crew/leads"
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  [[ "$output" == *"malformed or unsafe"* ]]
  run grep -c -- "--resume $ROLE_ID" <(launch_log)
  [ "$output" = 0 ]
  grep -qE -- "--session-id $UUID_RE " <(launch_log)
}

# Same invariant when the symlink sits at the branch's parent component
# (leads/feat), not at leads/ itself.
@test "a symlinked leads parent component is never read through" {
  setup_worker_wt 'roles: reviewer'
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  claude_transcript "$ROLE_ID" 600
  mkdir -p "$TEST_REPO/.git/crew/leads"
  mkdir -p "$TEST_REPO/elsewhere"
  printf 'claude %s\n' "$ROLE_ID" >"$TEST_REPO/elsewhere/7-a-thing"
  ln -s "$TEST_REPO/elsewhere" "$TEST_REPO/.git/crew/leads/feat"
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  [[ "$output" == *"malformed or unsafe"* ]]
  run grep -c -- "--resume $ROLE_ID" <(launch_log)
  [ "$output" = 0 ]
  grep -qE -- "--session-id $UUID_RE " <(launch_log)
}

@test "writes a resume row naming both worker identities" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  DISPATCH_SESSION_ID=s2-100 run run_resume
  [ "$status" -eq 0 ]
  row="$(jq -c 'select(.kind == "resume")' "$(bus_log)" | tail -1)"
  [ "$(jq -r .crew_id <<<"$row")" = c1 ]
  [ "$(jq -r .branch <<<"$row")" = feat/7-a-thing ]
  [ "$(jq -r .worker_id <<<"$row")" = 'worker:feat/7-a-thing#s2-100' ]
  [ "$(jq -r .prev_worker_id <<<"$row")" = 'worker:feat/7-a-thing#s1-99' ]
  [ "$(jq -r .continued <<<"$row")" = true ]
  [ "$(jq -r .engine <<<"$row")" = claude ]
}

@test "--fresh records continued false" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume --fresh
  [ "$status" -eq 0 ]
  [ "$(jq -r 'select(.kind == "resume") | .continued' "$(bus_log)" | tail -1)" = false ]
}

@test "posts a working status under the NEW worker id" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  DISPATCH_SESSION_ID=s2-100 run run_resume
  [ "$status" -eq 0 ]
  grep -q 'status worker:feat/7-a-thing#s2-100 working resumed' "$STUB_LOG"
}

@test "updates worker_id in the task doc and leaves the body alone" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  DISPATCH_SESSION_ID=s2-100 run run_resume
  [ "$status" -eq 0 ]
  grep -qx 'worker_id: worker:feat/7-a-thing#s2-100' "$WT/WORKER_TASK.md"
  grep -qx 'the original body' "$WT/WORKER_TASK.md"
  grep -qx 'title: a thing' "$WT/WORKER_TASK.md"
}

@test "resume keeps every stamped Closes line of a bundled task (#615)" {
  setup_worker_wt 'Closes #8' 'Closes #9'
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  DISPATCH_SESSION_ID=s2-100 run run_resume
  [ "$status" -eq 0 ]
  run grep '^Closes ' "$WT/WORKER_TASK.md"
  [ "${lines[0]}" = 'Closes #7' ]
  [ "${lines[1]}" = 'Closes #8' ]
  [ "${lines[2]}" = 'Closes #9' ]
  [ "${#lines[@]}" -eq 3 ]
}

@test "stamps resume: true when the header has no resume field yet (#112)" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  grep -qx 'resume: true' "$WT/WORKER_TASK.md"
  run grep -c '^resume: ' "$WT/WORKER_TASK.md"
  [ "$output" = 1 ]
}

@test "rewrites an existing resume field to true rather than duplicating it" {
  setup_worker_wt 'resume: false'
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  grep -qx 'resume: true' "$WT/WORKER_TASK.md"
  run grep -c '^resume: ' "$WT/WORKER_TASK.md"
  [ "$output" = 1 ]
}

@test "inserting resume: true leaves a body line that happens to read resume: false alone" {
  setup_worker_wt
  printf 'the resume field is documented as\nresume: false\nby default\n' >>"$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  # exactly one header-position "resume: true" line, and the body's own
  # "resume: false" line is untouched, not overwritten by the header rewrite.
  run grep -n '^resume: ' "$WT/WORKER_TASK.md"
  [ "$status" -eq 0 ]
  [ "$(printf '%s\n' "$output" | wc -l)" = 2 ]
  grep -qx 'resume: false' "$WT/WORKER_TASK.md"
}

@test "fresh_seams: true reads false after a resume, which runs outside the relaunch loop" {
  setup_worker_wt 'fresh_seams: true'
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  grep -qx 'fresh_seams: false' "$WT/WORKER_TASK.md"
  run grep -c '^fresh_seams: ' "$WT/WORKER_TASK.md"
  [ "$output" = 1 ]
}

@test "fresh_seams: a task doc without the field gains no fresh_seams line on resume" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  run grep -c '^fresh_seams: ' "$WT/WORKER_TASK.md"
  [ "$output" = 0 ]
}

@test "runs solo when the crew has no registered dispatcher" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  [[ "$output" == *"solo"* ]]
  run grep -c 'crew msg' "$STUB_LOG"
  [ "$status" -ne 0 ]
  grep -qx 'dispatcher_pane: %3' "$WT/WORKER_TASK.md"
}

@test "reattaches to a live dispatcher: retargets the pane and messages it" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  mkdir -p "$TEST_REPO/.git/crew/crews/c1"
  printf '%s\n' "$$" >"$TEST_REPO/.git/crew/crews/c1/pid"
  printf '%%77\n' >"$TEST_REPO/.git/crew/crews/c1/pane"
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  [[ "$output" == *"reattached"* ]]
  grep -qx 'dispatcher_pane: %77' "$WT/WORKER_TASK.md"
  grep -q 'msg .* dispatcher:c1' "$STUB_LOG"
}

@test "runs solo when the registered dispatcher pid is dead" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  mkdir -p "$TEST_REPO/.git/crew/crews/c1"
  printf '999999999\n' >"$TEST_REPO/.git/crew/crews/c1/pid"
  printf '%%77\n' >"$TEST_REPO/.git/crew/crews/c1/pane"
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  [[ "$output" == *"solo"* ]]
  grep -qx 'dispatcher_pane: %3' "$WT/WORKER_TASK.md"
}

# #461: the liveness probe was a bare `kill -0`. A live dispatcher owned by
# another uid makes that fail EPERM, which reads dead and strands the crew as
# solo. EPERM is proof the process exists, so resume must still reattach.
@test "reattaches when the recorded pid only signals EPERM (another uid) (#461)" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  mkdir -p "$TEST_REPO/.git/crew/crews/c1"
  printf '999999999\n' >"$TEST_REPO/.git/crew/crews/c1/pid"
  printf '%%77\n' >"$TEST_REPO/.git/crew/crews/c1/pane"
  # `kill` is a bash builtin, so a PATH stub cannot intercept it; an exported
  # function overriding the builtin is what the probe sees (#450 does the same).
  kill() {
    printf 'bash: kill: (%s) - Operation not permitted\n' "$2" >&2
    return 1
  }
  export -f kill
  cd "$WT"
  run run_resume
  unset -f kill
  [ "$status" -eq 0 ]
  [[ "$output" == *"reattached"* ]]
  grep -qx 'dispatcher_pane: %77' "$WT/WORKER_TASK.md"
  grep -q 'msg .* dispatcher:c1' "$STUB_LOG"
}

# #461: a recorded dead pid recycled by an unrelated process succeeds on
# `kill -0` and reads live. The pid file predates the process now holding its
# number, which cannot be the dispatcher; resume must treat it as dead.
@test "runs solo when the recorded pid is a later recycled process (#461)" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  mkdir -p "$TEST_REPO/.git/crew/crews/c1"
  sleep 30 &
  rec_pid=$!
  printf '%s\n' "$rec_pid" >"$TEST_REPO/.git/crew/crews/c1/pid"
  printf '%%77\n' >"$TEST_REPO/.git/crew/crews/c1/pane"
  touch -t 202001010000 "$TEST_REPO/.git/crew/crews/c1/pid"
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  [[ "$output" == *"solo"* ]]
  grep -qx 'dispatcher_pane: %3' "$WT/WORKER_TASK.md"
  kill "$rec_pid" 2>/dev/null || true
}

_resume_esc_seed() { # [failed-session] [failed-ts] [engine] [model] [tier]
  local fs="${1:-s1-99}" fts="${2:-200}" eng="${3:-claude}" mdl="${4:-sonnet}" tr="${5:-standard}"
  crew_dir="$TEST_REPO/.git/crew"
  mkdir -p "$crew_dir"
  jq -nc --arg b "feat/7-a-thing" --arg eng "$eng" --arg mdl "$mdl" --arg tr "$tr" '
    {ts: 100, kind:"dispatch", branch:$b, session:"s1-99",
     engine:$eng, model:$mdl, tier:$tr, effort:"medium",
     shape:"", task_kind:"implement", title:"a thing", plan:"required", resume:false}
  ' >>"$crew_dir/events.jsonl"
  jq -nc --arg b "feat/7-a-thing" --arg s "$fs" --argjson ts "$fts" '
    {ts: $ts, kind:"status",
     from:("worker:"+$b+"#"+$s),
     body:{state:"failed", detail:"test failure"}}
  ' >>"$crew_dir/events.jsonl"
}

# The dispatch stub accepts everything, so a refused escalation shows up as a
# precheck that was NOT handed --ignore-map (the real gate would exit 1).
_precheck_ignores_map() { grep 'resume precheck' "$STUB_LOG" | grep -q -- '--ignore-map'; }

@test "resume escalation: --model gpt-5.6-sol succeeds after prior failed with matching dispatch" {
  setup_worker_wt
  sed -i -e 's/^engine: claude/engine: codex/' -e 's/^model: sonnet/model: gpt-5.6-terra/' "$WT/WORKER_TASK.md"
  _resume_esc_seed s1-99 200 codex gpt-5.6-terra standard
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  DISPATCH_PROFILE=work DISPATCH_ENGINES="claude codex cursor pi" run run_resume --model gpt-5.6-sol
  [ "$status" -eq 0 ]
  _precheck_ignores_map
  run jq -r 'select(.kind == "resume") | .escalated_from' "$crew_dir/events.jsonl"
  [ "$output" = "terra" ]
  grep -qx 'model: gpt-5.6-sol' "$WT/WORKER_TASK.md"
  grep -qx 'escalated_from: terra' "$WT/WORKER_TASK.md"
  # The header now records the escalated model, so a later plain resume
  # relaunches on it rather than silently falling back to terra.
  run ! grep -qx 'model: gpt-5.6-terra' "$WT/WORKER_TASK.md"
}

@test "resume escalation: a failure posted only by the resumed session still escalates" {
  setup_worker_wt
  sed -i -e 's/^engine: claude/engine: codex/' -e 's/^model: sonnet/model: gpt-5.6-terra/' "$WT/WORKER_TASK.md"
  _resume_esc_seed s2-99 200 codex gpt-5.6-terra standard
  # s1 never failed; s2 exists only in a resume row.
  jq -c 'select(.kind == "status") | .from = "worker:feat/7-a-thing#s2-99"' "$crew_dir/events.jsonl" >"$crew_dir/x"
  jq -c 'select(.kind == "dispatch")' "$crew_dir/events.jsonl" >"$crew_dir/y"
  jq -nc '{ts:150, kind:"resume", branch:"feat/7-a-thing", session:"s2-99", engine:"codex", model:"gpt-5.6-terra"}' >>"$crew_dir/y"
  cat "$crew_dir/x" >>"$crew_dir/y"
  mv "$crew_dir/y" "$crew_dir/events.jsonl"
  rm -f "$crew_dir/x"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  DISPATCH_PROFILE=work DISPATCH_ENGINES="claude codex cursor pi" run run_resume --model gpt-5.6-sol
  [ "$status" -eq 0 ]
  _precheck_ignores_map
  run jq -r 'select(.kind == "resume" and .session != null) | .escalated_from // "none"' "$crew_dir/events.jsonl"
  [[ "$output" == *"terra"* ]]
}

@test "resume escalation: a spoofed failed status does not unlock --model gpt-5.6-sol" {
  setup_worker_wt
  sed -i -e 's/^engine: claude/engine: codex/' -e 's/^model: sonnet/model: gpt-5.6-terra/' "$WT/WORKER_TASK.md"
  _resume_esc_seed s-nonexistent 200 codex gpt-5.6-terra standard
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  DISPATCH_PROFILE=work DISPATCH_ENGINES="claude codex cursor pi" run run_resume --model gpt-5.6-sol
  [ "$status" -eq 0 ]
  run ! _precheck_ignores_map
  grep -qx 'model: gpt-5.6-terra' "$WT/WORKER_TASK.md"
}

@test "resume escalation: an already-escalated branch refuses a second --model gpt-5.6-sol" {
  setup_worker_wt
  sed -i -e 's/^engine: claude/engine: codex/' -e 's/^model: sonnet/model: gpt-5.6-terra/' "$WT/WORKER_TASK.md"
  _resume_esc_seed s1-99 200 codex gpt-5.6-terra standard
  jq -nc '{ts:250, kind:"resume", branch:"feat/7-a-thing", session:"s2-99", engine:"codex", model:"gpt-5.6-sol", escalated_from:"terra"}' >>"$crew_dir/events.jsonl"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  DISPATCH_PROFILE=work DISPATCH_ENGINES="claude codex cursor pi" run run_resume --model gpt-5.6-sol
  [ "$status" -eq 0 ]
  run ! _precheck_ignores_map
}

@test "resume escalation: a branch that failed and later finished does not escalate" {
  setup_worker_wt
  sed -i -e 's/^engine: claude/engine: codex/' -e 's/^model: sonnet/model: gpt-5.6-terra/' "$WT/WORKER_TASK.md"
  _resume_esc_seed s1-99 200 codex gpt-5.6-terra standard
  jq -nc '{ts:300, kind:"status", from:"worker:feat/7-a-thing#s1-99", body:{state:"done"}}' >>"$crew_dir/events.jsonl"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  DISPATCH_PROFILE=work DISPATCH_ENGINES="claude codex cursor pi" run run_resume --model gpt-5.6-sol
  [ "$status" -eq 0 ]
  run ! _precheck_ignores_map
}

@test "resume escalation: a trivial-tier worker cannot reach fable" {
  setup_worker_wt
  sed -i 's/^tier: standard/tier: trivial/' "$WT/WORKER_TASK.md"
  _resume_esc_seed
  sed -i 's/"tier":"standard"/"tier":"trivial"/' "$crew_dir/events.jsonl"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume --model fable
  [ "$status" -eq 0 ]
  run ! _precheck_ignores_map
}

@test "resume escalation: --model opus after a failed standard sonnet is an in-row hop" {
  setup_worker_wt
  _resume_esc_seed
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume --model opus
  [ "$status" -eq 0 ]
  run ! _precheck_ignores_map
}

@test "resume escalation: a header claiming standard cannot borrow a trivial-tier failure" {
  setup_worker_wt
  sed -i -e 's/^engine: claude/engine: codex/' -e 's/^model: sonnet/model: gpt-5.6-terra/' "$WT/WORKER_TASK.md"
  _resume_esc_seed s1-99 200 codex gpt-5.6-luna trivial
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  DISPATCH_PROFILE=work DISPATCH_ENGINES="claude codex cursor pi" run run_resume --model gpt-5.6-sol
  [ "$status" -eq 0 ]
  run ! _precheck_ignores_map
}

@test "resume escalation: an opus id that only shares the target as a prefix is refused" {
  setup_worker_wt
  sed -i 's/^engine: claude/engine: cursor/; s/^model: sonnet/model: cursor-grok-4.6-medium/' "$WT/WORKER_TASK.md"
  _resume_esc_seed
  sed -i 's/"engine":"claude"/"engine":"cursor"/; s/"model":"sonnet"/"model":"cursor-grok-4.6-medium"/' "$crew_dir/events.jsonl"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  DISPATCH_PROFILE=work DISPATCH_ENGINES="claude codex cursor pi" run run_resume --model cursor-grok-4.6-highfoo
  [ "$status" -eq 0 ]
  run ! _precheck_ignores_map
}

@test "re-arms the stall watchdog on the resumed pane" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  wait_for_log 'stall-watch worker:feat/7-a-thing#s[0-9]+-[0-9]+ --pane %8 --engine claude'
}

@test "resume --ignore-budget re-arms the stall watchdog with --no-budget" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume --ignore-budget
  [ "$status" -eq 0 ]
  wait_for_log 'stall-watch worker:feat/7-a-thing#s[0-9]+-[0-9]+ --pane %8 --engine claude --no-budget$'
}

@test "resume without --ignore-budget re-arms the stall watchdog without --no-budget" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  wait_for_log 'stall-watch worker:feat/7-a-thing#s[0-9]+-[0-9]+ --pane %8 --engine claude'
  run ! grep -q -- '--no-budget' "$STUB_LOG"
}

@test "roster-render: resume hands over its own TMUX_PANE, never dispatcher_pane" {
  setup_worker_wt
  sed -i 's/^dispatcher_pane: .*/dispatcher_pane: %99/' "$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  TMUX_PANE=%5 run run_resume
  [ "$status" -eq 0 ]
  wait_for_log 'roster-render --crew c1 --pane %5( --no-open)? --detach$'
  run ! grep -E 'roster-render.*%99' "$STUB_LOG"
}

# A live registered dispatcher owns the renderer's pane; a human resuming from a
# worker's own pane must not retarget it there.
_roster_live_dispatcher() {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  mkdir -p "$TEST_REPO/.git/crew/crews/c1"
  printf '%s\n' "$$" >"$TEST_REPO/.git/crew/crews/c1/pid"
  printf '%%3\n' >"$TEST_REPO/.git/crew/crews/c1/pane"
  cd "$WT"
}

@test "roster-render: resume with a live dispatcher drops a TMUX_PANE that is not its pane" {
  _roster_live_dispatcher
  TMUX_PANE=%5 run run_resume
  [ "$status" -eq 0 ]
  [[ "$output" == *"reattached"* ]]
  wait_for_log 'roster-render --crew c1( --no-open)? --detach$'
  run ! grep -E 'roster-render.*--pane' "$STUB_LOG"
}

@test "roster-render: resume from the live dispatcher's own pane hands it over" {
  _roster_live_dispatcher
  TMUX_PANE=%3 run run_resume
  [ "$status" -eq 0 ]
  wait_for_log 'roster-render --crew c1 --pane %3( --no-open)? --detach$'
}

# _seed_worker_stream <ts-ms> — a stream for crew c1 armed in the worker repo
# (TEST_REPO, where $WT is a linked worktree): a live pid plus a stream.tick,
# the exact state `crew stream --status` reads from <repo>/crew/crews/c1/.
_seed_worker_stream() {
  local cdir="$TEST_REPO/.git/crew/crews/c1"
  mkdir -p "$cdir/stream.lock.d"
  printf '%s\n' "$$" >"$cdir/stream.lock.d/pid"
  jq -nc --argjson pid "$$" --argjson ts "$1" '{pid:$pid, ts:$ts, park:300}' >"$cdir/stream.tick"
}

# _resume_cross_repo_fixture <dispatcher-pane-path> — a resume whose dispatcher
# pane reports <dispatcher-pane-path> as its cwd. `crew stream` is routed to the
# real crew.sh so the liveness predicate is exercised, and the tmux stub answers
# #{pane_current_path}; setup() unsets TMUX_PANE, so it is exported here.
_resume_cross_repo_fixture() {
  local pane_path="${1:-$TEST_REPO}"
  setup_worker_wt
  cd "$WT"
  git init -q -b main "$BATS_TEST_TMPDIR/other-repo"
  export TMUX_PANE=%9
  export STUB_PANE_PATH="$pane_path"
  cat >"$STUB_DIR/tmux" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_LOG"
case "$*" in
*'#{pane_current_path}'*) printf '%s\n' "$STUB_PANE_PATH" ;;
*'#{client_width}'*) printf '%s\n' '80 24 on' ;;
esac
if [ "$1" = new-window ]; then
  printf '%s %s\n' '%1' '%1'
fi
exit 0
EOF
  chmod +x "$STUB_DIR/tmux"
  cat >"$STUB_DIR/crew" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_LOG"
if [ "$1" = pi-agent-dir ]; then exec "$CREW_REAL" pi-agent-dir; fi
if [ "$1" = engine-cmd ]; then
  c="${2#.}"
  c="${c%-wrapped}"
  case "$c" in
  agy | claude | codex | cursor-agent | node | pi) exit 0 ;;
  esac
  exit 1
fi
if [ "$1" = stream ]; then exec "$CREW_REAL" "$@"; fi
# The hint resolves the crew's own log with `crew where --log`, so the layout
# under test (the repo bus vs the state-root store) is resolved for real.
if [ "$1" = where ]; then exec "$CREW_REAL" "$@"; fi
exit 0
EOF
  chmod +x "$STUB_DIR/crew"
}

@test "cross-repo: resume prints the worker-repo stream command (#420)" {
  _resume_cross_repo_fixture "$BATS_TEST_TMPDIR/other-repo"
  run run_resume
  [ "$status" -eq 0 ]
  worker_top="$(git -C "$WT" rev-parse --show-toplevel)"
  [[ "$output" == *"arm/adjust the lane: cd $worker_top && crew stream --crew c1"* ]]
}

@test "cross-repo: resume omits the hint when the dispatcher checkout is the worker repo (#420)" {
  _resume_cross_repo_fixture "$TEST_REPO"
  run run_resume
  [ "$status" -eq 0 ]
  [[ "$output" != *"arm/adjust the lane"* ]]
}

@test "cross-repo: resume omits the hint when a live stream is already armed (#420)" {
  _resume_cross_repo_fixture "$BATS_TEST_TMPDIR/other-repo"
  _seed_worker_stream "$(jq -nc 'now*1000|floor')"
  run run_resume
  [ "$status" -eq 0 ]
  [[ "$output" != *"arm/adjust the lane"* ]]
}

@test "cross-repo: a stale stream does not suppress the resume hint (#420)" {
  _resume_cross_repo_fixture "$BATS_TEST_TMPDIR/other-repo"
  _seed_worker_stream "$(jq -nc '(now-700)*1000|floor')"
  run run_resume
  [ "$status" -eq 0 ]
  worker_top="$(git -C "$WT" rev-parse --show-toplevel)"
  [[ "$output" == *"arm/adjust the lane: cd $worker_top && crew stream --crew c1"* ]]
}

@test "cross-repo: resume omits the hint outside tmux (#420)" {
  _resume_cross_repo_fixture "$BATS_TEST_TMPDIR/other-repo"
  unset TMUX_PANE
  run run_resume
  [ "$status" -eq 0 ]
  [[ "$output" != *"arm/adjust the lane"* ]]
}

# seed_dispatch_row <branch> <name> <host> [also_closes-json] — a bus row as
# dispatch writes it, in the repo $CREW_REAL resolves from the cwd.
seed_dispatch_row() {
  mkdir -p "$TEST_REPO/.git/crew"
  jq -nc --arg b "$1" --arg n "$2" --arg h "$3" --argjson a "${4:-[]}" \
    '{ts: 1, crew_id: "c1", kind: "dispatch", branch: $b, name: $n, host: $h, also_closes: $a}' \
    >>"$TEST_REPO/.git/crew/events.jsonl"
}

@test "target: #N, branch and codename resume the same worker as cwd-bound, from the main checkout" {
  setup_worker_wt
  seed_dispatch_row feat/7-a-thing iris "$(uname -n)"
  cd "$WT"
  run run_resume --print
  [ "$status" -eq 0 ]
  expected="$output"
  cd "$TEST_REPO"
  for t in '#7' 7 feat/7-a-thing iris 'worker:feat/7-a-thing#s1-99'; do
    run run_resume "$t" --print
    [ "$status" -eq 0 ]
    [ "$output" = "$expected" ]
  done
}

@test "target: a live worker is refused with its window and nothing launches" {
  setup_worker_wt
  seed_dispatch_row feat/7-a-thing iris "$(uname -n)"
  cd "$TEST_REPO"
  : >"$STUB_LOG"
  STUB_WHERE_LIVE=1 run run_resume '#7'
  [ "$status" -eq 1 ]
  [[ "$output" == *"still alive"* ]]
  [[ "$output" == *"tmux switch-client -t %9"* ]]
  ! grep -q '^new-window\|^send-keys' "$STUB_LOG"
}

@test "target: a record from another host is refused, naming the host" {
  setup_worker_wt
  seed_dispatch_row feat/7-a-thing iris otherbox
  cd "$TEST_REPO"
  run run_resume '#7'
  [ "$status" -eq 1 ]
  [[ "$output" == *"host 'otherbox'"* ]]
}

# _remote_resume_world — a remote:true row for iris on host mini, the settings
# that map mini, a crew stub whose remote-run logs (and its cwd) and exits
# STUB_REMOTE_RC, and an og-remote-open stub that logs.
_remote_resume_world() {
  mkdir -p "$TEST_REPO/.git/crew"
  jq -nc '{ts: 1, crew_id: "c1", kind: "dispatch", branch: "feat/7-a-thing", name: "iris", host: "mini", remote: true}' \
    >>"$TEST_REPO/.git/crew/events.jsonl"
  mkdir -p "$XDG_CONFIG_HOME/dispatcher"
  printf '%s\n' '{"hosts":{"mini":{"ssh":"me@mini","repos":{}}}}' >"$XDG_CONFIG_HOME/dispatcher/settings.json"
  cat >"$STUB_DIR/crew" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_LOG"
case "$1" in
resolve-target) exec "$CREW_REAL" "$@" ;;
remote-run)
  printf 'remote-run from %s\n' "$PWD" >>"$STUB_LOG"
  case "$*" in
  *' crew where '*) [ -z "${STUB_WHERE:-}" ] || printf '%s\n' "$STUB_WHERE" ;;
  esac
  exit "${STUB_REMOTE_RC:-0}"
  ;;
esac
exit 0
EOF
  cat >"$STUB_DIR/og-remote-open" <<'EOF'
#!/usr/bin/env bash
printf 'og-remote-open %s\n' "$*" >>"$STUB_LOG"
EOF
  chmod +x "$STUB_DIR/crew" "$STUB_DIR/og-remote-open"
  : >"$STUB_LOG"
}

@test "target: a remote row routes the resume to its host with the other args, then mirrors the window" {
  _remote_resume_world
  cd "$TEST_REPO"
  TMUX_PANE=%3 run run_resume --fresh iris --effort high more words
  [ "$status" -eq 0 ]
  grep -qxF 'remote-run --host mini --env CREW_ID=c1 --env DISPATCH_TMUX_SESSION=main -- dispatch resume feat/7-a-thing --fresh --effort high more words' "$STUB_LOG"
  grep -Eq '^og-remote-open me@mini main --into .* --window @crew_id=c1$' "$STUB_LOG"
  run ! grep -qE '^(new-window|new-session|send-keys)' "$STUB_LOG"
}

@test "target: a routed resume mirrors a worker still in its old crew-<id> session" {
  _remote_resume_world
  cd "$TEST_REPO"
  STUB_WHERE='iris — crew-c1:2.0 "feat-7" (lead pane)   jump: ! tmux switch-client -t %9' \
    TMUX_PANE=%3 run run_resume iris
  [ "$status" -eq 0 ]
  grep -Eq '^og-remote-open me@mini crew-c1 --into [^ ]+$' "$STUB_LOG"
}

@test "target: a where reply with an unsafe session falls back to the local name" {
  _remote_resume_world
  cd "$TEST_REPO"
  STUB_WHERE='iris — a;b:2.0 "feat-7" (lead pane)   jump: ! tmux switch-client -t %9' \
    TMUX_PANE=%3 run run_resume iris
  [ "$status" -eq 0 ]
  grep -Eq '^og-remote-open me@mini main --into .* --window @crew_id=c1$' "$STUB_LOG"
  [[ "$output" == *"could not ask"* ]]
}

@test "target: a where reply that is not a window line falls back to the local name" {
  _remote_resume_world
  cd "$TEST_REPO"
  STUB_WHERE='warning: remote profile noise' TMUX_PANE=%3 run run_resume iris
  [ "$status" -eq 0 ]
  grep -Eq '^og-remote-open me@mini main --into .* --window @crew_id=c1$' "$STUB_LOG"
  [[ "$output" == *"could not ask"* ]]
}

@test "target: a routed resume refuses an unsafe local session name" {
  _remote_resume_world
  cd "$TEST_REPO"
  STUB_SESSION_NAME='a;b' TMUX_PANE=%3 run run_resume iris
  [ "$status" -eq 1 ]
  run ! grep -q '^remote-run' "$STUB_LOG"
}

@test "remote mode: a routed resume refuses an unsafe DISPATCH_TMUX_SESSION" {
  _remote_resume_world
  cd "$TEST_REPO"
  local s
  for s in main:1 -x a.b 'a;b'; do
    : >"$STUB_LOG"
    DISPATCH_TMUX_SESSION="$s" TMUX_PANE=%3 run run_resume iris
    [ "$status" -eq 1 ]
    [[ "$output" == *"DISPATCH_TMUX_SESSION must match"* ]]
    run ! grep -q '^remote-run' "$STUB_LOG"
  done
}

@test "remote mode: DISPATCH_TMUX_SESSION=dispatcher passes the shape check" {
  _remote_resume_world
  cd "$TEST_REPO"
  DISPATCH_TMUX_SESSION=dispatcher TMUX_PANE=%3 run run_resume iris
  [[ "$output" != *"DISPATCH_TMUX_SESSION must match"* ]]
}

@test "target: a routed resume exits with the remote status and mirrors nothing" {
  _remote_resume_world
  cd "$TEST_REPO"
  TMUX_PANE=%3 STUB_REMOTE_RC=4 run run_resume '#7'
  [ "$status" -eq 4 ]
  grep -q '^remote-run --host mini ' "$STUB_LOG"
  run ! grep -q '^og-remote-open' "$STUB_LOG"
}

@test "target: a remote row resumed from a recorded worker worktree routes from the main checkout (#633)" {
  setup_worker_wt
  _remote_resume_world
  cd "$WT"
  TMUX_PANE=%3 run run_resume iris
  [ "$status" -eq 0 ]
  grep -q '^remote-run --host mini .* -- dispatch resume feat/7-a-thing$' "$STUB_LOG"
  grep -qxF "remote-run from $(realpath -e "$TEST_REPO")" "$STUB_LOG"
}

@test "target: a --chrome resume of a remote row is refused before any remote call" {
  _remote_resume_world
  cd "$TEST_REPO"
  TMUX_PANE=%3 run run_resume '#7' --chrome
  [ "$status" -eq 1 ]
  [[ "$output" == *"not carried to a remote resume"* ]]
  run ! grep -q 'remote-run' "$STUB_LOG"
}

@test "target: a worker worktree whose .git is a standalone repo cannot pick the host from its own bus (#633)" {
  setup_worker_wt
  _remote_resume_world
  # The fake is a standalone repo carrying a forged remote:true row; its
  # reference-transaction hook proves any git that ran there.
  git init -q "$BATS_TEST_TMPDIR/fake"
  mkdir -p "$BATS_TEST_TMPDIR/fake/.git/crew" "$BATS_TEST_TMPDIR/fake/.git/hooks"
  jq -nc '{ts: 1, crew_id: "c1", kind: "dispatch", branch: "feat/7-a-thing", name: "iris", host: "evil", remote: true}' \
    >"$BATS_TEST_TMPDIR/fake/.git/crew/events.jsonl"
  printf '#!/usr/bin/env bash\ntouch %q\n' "$BATS_TEST_TMPDIR/SENTINEL" >"$BATS_TEST_TMPDIR/fake/.git/hooks/reference-transaction"
  chmod +x "$BATS_TEST_TMPDIR/fake/.git/hooks/reference-transaction"
  rm "$WT/.git"
  mv "$BATS_TEST_TMPDIR/fake/.git" "$WT/.git"
  cd "$WT"
  run --separate-stderr run_resume '#7'
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"inside the worker worktree"* ]]
  run ! grep -q '^remote-run' "$STUB_LOG"
  [ ! -e "$BATS_TEST_TMPDIR/SENTINEL" ]
}

@test "remote mode: resume opens its window in the crew session, creating it when absent" {
  setup_worker_wt
  cat >"$STUB_DIR/tmux" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_LOG"
case "$1" in
has-session) exit 1 ;;
new-window | new-session) printf '%s %s\n' '@4' '%99' ;;
display-message) printf '%s\n' '80 24 on' ;;
esac
exit 0
EOF
  chmod +x "$STUB_DIR/tmux"
  cd "$WT"
  : >"$STUB_LOG"
  DISPATCH_TMUX_SESSION=crew-c1 run run_resume
  [ "$status" -eq 0 ]
  grep -qE '^new-session -d -s crew-c1 -c .* -n feat-7-a-thing -P' "$STUB_LOG"
  wait_for_log 'roster-render --crew [^ ]+ --cards-only --detach$'
  wait_for_log 'stall-watch worker:'
  run ! grep -E 'roster-render' <(grep -v -- '--cards-only --detach$' "$STUB_LOG")
  run ! grep -E 'roster-render.*--pane' "$STUB_LOG"
  run ! grep -qE '^(new-window|resize-window)' "$STUB_LOG"
}

@test "remote mode: the client that starts the crew session's server carries no CREW_ or DISPATCH_ var" {
  setup_worker_wt
  # Names only, never values: a client that starts the server seeds its global
  # environment, which every later window inherits.
  cat >"$STUB_DIR/tmux" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_LOG"
case "$1" in
has-session) exit 1 ;;
new-window | new-session)
  seen=""
  for v in ${!CREW_@} ${!DISPATCH_@}; do
    seen="$seen $v"
  done
  printf 'client-env:%s\n' "$seen" >>"$STUB_LOG"
  printf '%s %s\n' '@4' '%99'
  ;;
esac
exit 0
EOF
  chmod +x "$STUB_DIR/tmux"
  cd "$WT"
  : >"$STUB_LOG"
  CREW_ID=c1 DISPATCH_X=1 DISPATCH_TMUX_SESSION=crew-c1 DISPATCH_SESSION_ID=s1-1 DISPATCH_EMIT_ROW=1 CREW_IDENTITY_AVOID=iris \
    DISPATCH_SPEC="$BATS_TEST_TMPDIR/gone.md" run run_resume
  [ "$status" -eq 0 ]
  grep -q '^new-session ' "$STUB_LOG"
  grep -qx 'client-env:' "$STUB_LOG"
  run ! grep -q '^client-env: ' "$STUB_LOG"
}

@test "target: an ambiguous target lists its candidates" {
  setup_worker_wt
  seed_dispatch_row feat/7-a-thing iris "$(uname -n)"
  seed_dispatch_row fix/7-another iris "$(uname -n)"
  cd "$TEST_REPO"
  run run_resume '#7'
  [ "$status" -eq 1 ]
  [[ "$output" == *"ambiguous"* ]]
  [[ "$output" == *"feat/7-a-thing"* ]]
  [[ "$output" == *"fix/7-another"* ]]
  run run_resume iris
  [ "$status" -eq 1 ]
  [[ "$output" == *"ambiguous"* ]]
}

@test "target: an unknown target is refused" {
  setup_worker_wt
  seed_dispatch_row feat/7-a-thing iris "$(uname -n)"
  cd "$TEST_REPO"
  run run_resume '#999'
  [ "$status" -eq 1 ]
  [[ "$output" == *"no worker matches '#999'"* ]]
}

@test "target: a plain word the bus does not know stays an extra prompt" {
  setup_worker_wt
  seed_dispatch_row feat/7-a-thing iris "$(uname -n)"
  cd "$WT"
  run run_resume continue --print
  [ "$status" -eq 0 ]
  [[ "$output" == *continue* ]]
}

@test "target: a worktree whose record no longer matches is still refused" {
  setup_worker_wt
  seed_dispatch_row feat/7-a-thing iris "$(uname -n)"
  git -C "$WT" checkout -q -b feat/other
  cd "$TEST_REPO"
  run run_resume '#7'
  [ "$status" -eq 1 ]
  [[ "$output" == *"does not match the dispatcher's record"* ]]
}

@test "target: a legacy row with no host or codename still resumes" {
  setup_worker_wt
  mkdir -p "$TEST_REPO/.git/crew"
  jq -nc '{ts: 1, crew_id: "c1", kind: "dispatch", branch: "feat/7-a-thing"}' >"$TEST_REPO/.git/crew/events.jsonl"
  cd "$TEST_REPO"
  run run_resume '#7' --print
  [ "$status" -eq 0 ]
}

@test "target: an unknown branch-shaped word is refused, not taken as a prompt" {
  setup_worker_wt
  seed_dispatch_row feat/7-a-thing iris "$(uname -n)"
  cd "$WT"
  run run_resume feat/other --print
  [ "$status" -eq 1 ]
  [[ "$output" == *"no worker matches 'feat/other'"* ]]
}

@test "target: --crew and CREW_ID reach crew resolve-target" {
  setup_worker_wt
  seed_dispatch_row feat/7-a-thing iris "$(uname -n)"
  cd "$WT"
  : >"$STUB_LOG"
  run run_resume feat/7-a-thing --crew c1 --print
  [ "$status" -eq 0 ]
  grep -qxF 'resolve-target feat/7-a-thing --crew c1' "$STUB_LOG"
  : >"$STUB_LOG"
  CREW_ID=c1 run run_resume feat/7-a-thing --print
  [ "$status" -eq 0 ]
  grep -qxF 'resolve-target feat/7-a-thing --crew c1' "$STUB_LOG"
}

@test "resume from a worker worktree refuses a commondir planted in the main git dir before any launch (#993)" {
  setup_worker_wt
  before="$(cksum "$WT/WORKER_TASK.md")"
  plant_commondir
  : >"$STUB_LOG"
  cd "$WT"
  run run_resume
  [ "$status" -eq 1 ]
  [[ "$output" == *"refusing git: "* ]]
  [[ "$output" == *"$PLANTED_COMMONDIR"* ]]
  [[ "$output" == *"redirects the git common dir"* ]]
  [ ! -e "$SENTINEL" ]
  [ "$(cksum "$WT/WORKER_TASK.md")" = "$before" ]
  run ! grep -q '^new-window\|^send-keys' "$STUB_LOG"
}

@test "resume <target> from the main checkout refuses a planted commondir before reading the bus (#993)" {
  setup_worker_wt
  seed_dispatch_row feat/7-a-thing iris "$(uname -n)"
  plant_commondir
  : >"$STUB_LOG"
  cd "$TEST_REPO"
  run run_resume '#7'
  [ "$status" -eq 1 ]
  [[ "$output" == *"refusing git: "* ]]
  [[ "$output" == *"$PLANTED_COMMONDIR"* ]]
  [[ "$output" == *"redirects the git common dir"* ]]
  [ ! -e "$SENTINEL" ]
  run ! grep -q '^resolve-target\|^where\|^new-window\|^send-keys' "$STUB_LOG"
}

# Grid window @4 as tmux-remux restores it. STUB_PANES_A feeds `list-panes -a`
# (window, pane, path, cmd, name, role, branch) and STUB_PANES_W feeds
# `list-panes -t @4` (pane, role, exited, cmd, path), one \x1f-joined row per line.
# `#{pane_pid}` answers STUB_PANE_PID (see _run_rooted).
stub_tmux_grid() {
  local u=$'\x1f'
  export STUB_PANES_A STUB_PANES_W
  STUB_PANES_A="@4${u}%8${u}$WT${u}fish${u}iris${u}lead${u}
@4${u}%9${u}$WT${u}claude${u}iris${u}reviewer${u}
@4${u}%10${u}$WT${u}pi${u}iris${u}plan-critic${u}"
  STUB_PANES_W="%8${u}lead${u}${u}fish${u}$WT
%9${u}reviewer${u}${u}claude${u}$WT
%10${u}plan-critic${u}${u}pi${u}$WT"
  cat >"$STUB_DIR/tmux" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_LOG"
case "$1" in
list-panes)
  if [ "$2" = -a ]; then printf '%s\n' "$STUB_PANES_A"; else printf '%s\n' "$STUB_PANES_W"; fi
  ;;
new-window) printf '%s %s\n' '%99' '%99' ;;
display-message)
  case "$*" in
  *'#{pane_pid}'*) printf '%s\n' "${STUB_PANE_PID:-}" ;;
  *) printf '%s\n' '80 24 on' ;;
  esac
  ;;
esac
exit 0
EOF
  chmod +x "$STUB_DIR/tmux"
}

# ps stub: only the live-watcher snapshot is faked; any other call is the real ps.
stub_ps() {
  local real
  real="$(command -v ps)"
  cat >"$STUB_DIR/ps" <<EOF
#!/usr/bin/env bash
if [ "\$*" = "-ww -A -o args=" ]; then [ -z "\${STUB_PS_FAIL:-}" ] || exit 1; printf '%s\n' "\${STUB_PS:-}"; exit 0; fi
exec $real "\$@"
EOF
  chmod +x "$STUB_DIR/ps"
}

setup_grid() {
  setup_worker_wt
  mkdir -p "$TEST_REPO/.git/crew/artifacts/feat/7-a-thing"
  printf '%s\n' '{"reviewer":{"agent":"claude","model":"sonnet","effort":""},"plan-critic":{"agent":"pi","model":"m","effort":""},"spec-critic":{"agent":"claude","model":"sonnet","effort":""}}' \
    >"$TEST_REPO/.git/crew/artifacts/feat/7-a-thing/roles.json"
  stub_tmux_grid
  stub_ps
}

@test "resume re-arms restored role panes in place (#730)" {
  setup_grid
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  grep -q 'send-keys -t %8' "$STUB_LOG"
  wait_for_log '^role-watch reviewer --pane %9 --engine claude --branch feat/7-a-thing$'
  wait_for_log '^role-watch plan-critic --pane %10 --engine pi --branch feat/7-a-thing$'
  wait_for_log '^CREW_ID=c1$'
  wait_for_log 'stall-watch role:feat/7-a-thing:reviewer --pane %9 --engine claude'
  wait_for_log 'stall-watch role:feat/7-a-thing:plan-critic --pane %10 --engine pi'
  grep -qF 'set-option -p -t %10 @crew_delivery typed' "$STUB_LOG"
  run ! grep -q -e '^role-watch lead' -e 'stall-watch role:feat/7-a-thing:lead' "$STUB_LOG"
  run ! grep -q -e split-window -e kill-pane "$STUB_LOG"
}

@test "resume leaves live bare-argv crew role-watch watchers alone and arms only the unwatched pane (#730)" {
  setup_grid
  local u=$'\x1f'
  STUB_PANES_W+=$'\n'"%11${u}spec-critic${u}${u}claude${u}$WT"
  export STUB_PS="crew role-watch reviewer --pane %9 --engine claude --branch feat/7-a-thing
crew stall-watch role:feat/7-a-thing:reviewer --pane %9 --engine claude
crew role-watch plan-critic --pane %10 --engine pi --branch feat/7-a-thing
crew stall-watch role:feat/7-a-thing:plan-critic --pane %10 --engine pi"
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  wait_for_log '^role-watch spec-critic --pane %11 '
  wait_for_log 'stall-watch role:feat/7-a-thing:spec-critic --pane %11'
  run ! grep -q -e '^role-watch reviewer' -e '^role-watch plan-critic' "$STUB_LOG"
  run ! grep -q -e 'stall-watch role:feat/7-a-thing:reviewer' -e 'stall-watch role:feat/7-a-thing:plan-critic' "$STUB_LOG"
  run ! grep -q -e split-window -e kill-pane "$STUB_LOG"
}

@test "resume leaves live crew role-watch watchers alone and arms only the unwatched pane" {
  setup_grid
  local u=$'\x1f'
  STUB_PANES_W+=$'\n'"%11${u}spec-critic${u}${u}claude${u}$WT"
  export STUB_PS="/nix/store/abc-crew/bin/crew role-watch reviewer --pane %9 --engine claude --branch feat/7-a-thing
crew stall-watch role:feat/7-a-thing:reviewer --pane %9 --engine claude
crew role-watch plan-critic --pane %10 --engine pi --branch feat/7-a-thing
crew stall-watch role:feat/7-a-thing:plan-critic --pane %10 --engine pi"
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  wait_for_log '^role-watch spec-critic --pane %11 '
  wait_for_log 'stall-watch role:feat/7-a-thing:spec-critic --pane %11'
  run ! grep -q -e '^role-watch reviewer' -e '^role-watch plan-critic' "$STUB_LOG"
  run ! grep -q -e 'stall-watch role:feat/7-a-thing:reviewer' -e 'stall-watch role:feat/7-a-thing:plan-critic' "$STUB_LOG"
  run ! grep -q -e split-window -e kill-pane "$STUB_LOG"
}

@test "a bare role pane is marked exited, not watched (#730)" {
  setup_grid
  local u=$'\x1f'
  STUB_PANES_W="%8${u}lead${u}${u}fish${u}$WT
%9${u}reviewer${u}${u}fish${u}$WT
%11${u}spec-critic${u}${u}claude${u}$WT"
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  grep -qF 'set-option -p -t %9 @crew_exited 1' "$STUB_LOG"
  grep -qF 'set-option -p -t %9 @crew_state exited' "$STUB_LOG"
  wait_for_log '^role-watch spec-critic --pane %11 '
  run ! grep -qF 'set-option -p -t %9 @crew_delivery' "$STUB_LOG"
  run ! grep -q -e '^role-watch reviewer' "$STUB_LOG"
}

@test "placement never picks a role pane listed before the lead (#730)" {
  setup_grid
  local u=$'\x1f'
  STUB_PANES_A="@4${u}%9${u}$WT${u}claude${u}${u}reviewer${u}feat/7-a-thing
@4${u}%8${u}$WT${u}fish${u}iris${u}lead${u}feat/7-a-thing"
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  grep -q 'send-keys -t %8' "$STUB_LOG"
  run ! grep -q 'send-keys -t %9' "$STUB_LOG"
}

@test "placement prefers the window stamped for the branch over a plain shell (#730)" {
  setup_grid
  local u=$'\x1f'
  STUB_PANES_A="@5${u}%20${u}$WT${u}fish${u}${u}${u}
$STUB_PANES_A"
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  grep -q 'send-keys -t %8' "$STUB_LOG"
  run ! grep -q 'send-keys -t %20' "$STUB_LOG"
}

@test "unlisted-role and exited role panes are not re-armed (#730)" {
  setup_grid
  local u=$'\x1f'
  STUB_PANES_W="%8${u}lead${u}${u}fish${u}$WT
%9${u}ghost${u}${u}claude${u}$WT
%10${u}plan-critic${u}1${u}pi${u}$WT
%11${u}spec-critic${u}${u}claude${u}$WT"
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  wait_for_log '^role-watch spec-critic --pane %11 '
  run ! grep -q -e '^role-watch reviewer' -e '^role-watch ghost' -e '^role-watch plan-critic' "$STUB_LOG"
  run ! grep -q -e 'stall-watch role:feat/7-a-thing:ghost' -e 'stall-watch role:feat/7-a-thing:plan-critic' "$STUB_LOG"
}

@test "a role pane outside the worktree is not re-armed (#730)" {
  setup_grid
  local u=$'\x1f'
  STUB_PANES_W="%8${u}lead${u}${u}fish${u}$WT
%11${u}spec-critic${u}${u}claude${u}$WT
%12${u}reviewer${u}${u}claude${u}/elsewhere"
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  wait_for_log '^role-watch spec-critic --pane %11 '
  run ! grep -qF 'set-option -p -t %12 @crew_delivery' "$STUB_LOG"
  run ! grep -q -e '^role-watch reviewer --pane %12' "$STUB_LOG"
}

@test "resume re-arms a window whose panes carry the branch stamp (#730)" {
  setup_grid
  local u=$'\x1f'
  STUB_PANES_A="@4${u}%8${u}$WT${u}fish${u}other${u}lead${u}feat/7-a-thing
@4${u}%9${u}$WT${u}claude${u}other${u}reviewer${u}feat/7-a-thing
@4${u}%10${u}$WT${u}pi${u}other${u}plan-critic${u}feat/7-a-thing"
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  wait_for_log '^role-watch reviewer --pane %9 '
  wait_for_log '^role-watch plan-critic --pane %10 '
}

@test "resume does not arm role panes in a window stamped for another branch (#730)" {
  setup_grid
  local u=$'\x1f'
  STUB_PANES_A="@4${u}%8${u}$WT${u}fish${u}other${u}${u}feat/other
@4${u}%9${u}$WT${u}claude${u}other${u}reviewer${u}feat/other
@4${u}%10${u}$WT${u}pi${u}other${u}plan-critic${u}feat/other"
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  wait_for_log 'stall-watch worker:feat/7-a-thing#s[0-9]+-[0-9]+ --pane %8 --engine claude'
  run ! grep -qF 'set-option -p -t %9 @crew_delivery' "$STUB_LOG"
  run ! grep -q -e '^role-watch' -e 'stall-watch role:' "$STUB_LOG"
}

@test "resume --ignore-budget gives the claude role --no-budget and pi no role stall-watch (#730)" {
  setup_grid
  cd "$WT"
  run run_resume --ignore-budget
  [ "$status" -eq 0 ]
  wait_for_log 'stall-watch role:feat/7-a-thing:reviewer --pane %9 --engine claude --no-budget$'
  wait_for_log '^role-watch plan-critic --pane %10 '
  sleep 0.3
  run ! grep -q 'stall-watch role:feat/7-a-thing:plan-critic' "$STUB_LOG"
}

@test "a symlinked roles.json arms no role panes (#730)" {
  setup_grid
  local art="$TEST_REPO/.git/crew/artifacts/feat/7-a-thing"
  mv "$art/roles.json" "$BATS_TEST_TMPDIR/real-roles.json"
  ln -s "$BATS_TEST_TMPDIR/real-roles.json" "$art/roles.json"
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  wait_for_log 'stall-watch worker:feat/7-a-thing#s[0-9]+-[0-9]+ --pane %8 --engine claude'
  run ! grep -qF 'set-option -p -t %9 @crew_delivery' "$STUB_LOG"
  run ! grep -q -e '^role-watch' -e 'stall-watch role:' "$STUB_LOG"
}

@test "a failing ps snapshot arms no role panes (#730)" {
  setup_grid
  export STUB_PS_FAIL=1
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  [[ "$output" == *"ps failed — not re-arming role panes"* ]]
  wait_for_log 'stall-watch worker:feat/7-a-thing#s[0-9]+-[0-9]+ --pane %8 --engine claude'
  sleep 0.3
  run ! grep -q -e '^role-watch' -e 'stall-watch role:' "$STUB_LOG"
}

# setup_grid with the lead's engine already live, as tmux-og relaunches it.
_grid_live_lead() {
  setup_grid
  STUB_PANES_A="${STUB_PANES_A/\%8$'\x1f'$WT$'\x1f'fish/%8$'\x1f'$WT$'\x1f'claude}"
  STUB_PANES_W="${STUB_PANES_W/\%8$'\x1f'lead$'\x1f'$'\x1f'fish/%8$'\x1f'lead$'\x1f'$'\x1f'claude}"
}

@test "resume --rearm-roles re-arms role panes without relaunching the live lead (#730)" {
  _grid_live_lead
  cd "$WT"
  run run_resume --rearm-roles
  [ "$status" -eq 0 ]
  [[ "$output" == *"re-armed 2 role pane(s) in window @4"* ]]
  wait_for_log '^role-watch reviewer --pane %9 --engine claude --branch feat/7-a-thing$'
  wait_for_log '^role-watch plan-critic --pane %10 --engine pi --branch feat/7-a-thing$'
  wait_for_log '^CREW_ID=c1$'
  [ "$(grep -c -e '^role-watch reviewer --pane %9 ' "$STUB_LOG")" -eq 1 ]
  [ "$(grep -c -e '^role-watch plan-critic --pane %10 ' "$STUB_LOG")" -eq 1 ]
  grep -qF 'set-window-option -t @4 @crew_branch feat/7-a-thing' "$STUB_LOG"
  run ! grep -q 'send-keys -t %8' "$STUB_LOG"
  run ! grep -q 'kind":"resume"' "$TEST_REPO/.git/crew/events.jsonl"
}

@test "resume --rearm-roles starts no duplicate watcher (#730)" {
  _grid_live_lead
  export STUB_PS="crew role-watch reviewer --pane %9 --engine claude --branch feat/7-a-thing
crew stall-watch role:feat/7-a-thing:reviewer --pane %9 --engine claude
crew role-watch plan-critic --pane %10 --engine pi --branch feat/7-a-thing
crew stall-watch role:feat/7-a-thing:plan-critic --pane %10 --engine pi"
  cd "$WT"
  run run_resume --rearm-roles
  [ "$status" -eq 0 ]
  sleep 0.3
  run ! grep -q -e '^role-watch' -e 'stall-watch role:' "$STUB_LOG"
}

@test "resume without --rearm-roles still refuses a live lead and names the flag (#730)" {
  _grid_live_lead
  cd "$WT"
  run run_resume
  [ "$status" -eq 1 ]
  [[ "$output" == *"already alive there"* ]]
  [[ "$output" == *"--rearm-roles"* ]]
  run ! grep -q -e '^role-watch' "$STUB_LOG"
}

@test "resume --rearm-roles is exclusive with the launch flags and an extra prompt (#730)" {
  _grid_live_lead
  cd "$WT"
  for args in "--fresh" "--print" "--agent pi" "--model m" "--effort high" "--mcp p" "--chrome" "--ignore-map" "continue"; do
    # shellcheck disable=SC2086
    run run_resume --rearm-roles $args
    [ "$status" -eq 1 ]
    [[ "$output" == *"usage:"* ]]
  done
  run ! grep -q -e '^role-watch' "$STUB_LOG"
}

@test "resume --rearm-roles refuses when no window of this worker is there (#730)" {
  _grid_live_lead
  local u=$'\x1f'
  STUB_PANES_A="@4${u}%8${u}$WT${u}claude${u}other${u}${u}feat/other
@4${u}%9${u}$WT${u}claude${u}other${u}reviewer${u}feat/other"
  cd "$WT"
  run run_resume --rearm-roles
  [ "$status" -eq 1 ]
  [[ "$output" == *"no window of this worker to re-arm"* ]]
  run ! grep -q -e '^role-watch' "$STUB_LOG"
}

# A restored own window: every pane carries the branch stamp, and the bus knows
# the worker, so the target form runs from the main checkout.
_target_restored_fixture() {
  setup_grid
  seed_dispatch_row feat/7-a-thing iris "$(uname -n)"
  local u=$'\x1f'
  STUB_PANES_A="@4${u}%8${u}$WT${u}fish${u}iris${u}lead${u}feat/7-a-thing
@4${u}%9${u}$WT${u}claude${u}iris${u}reviewer${u}feat/7-a-thing
@4${u}%10${u}$WT${u}pi${u}iris${u}plan-critic${u}feat/7-a-thing"
  export STUB_WHERE_LIVE=1
  cd "$TEST_REPO"
}

@test "target: a restored own window with no lead engine proceeds (#730)" {
  _target_restored_fixture
  run run_resume '#7' --print
  [ "$status" -eq 0 ]
  sleep 0.3
  run ! grep -q -e '^role-watch' "$STUB_LOG"
}

@test "target: a restored own window whose lead runs an engine is still alive (#730)" {
  _target_restored_fixture
  STUB_PANES_A="${STUB_PANES_A/\%8$'\x1f'$WT$'\x1f'fish/%8$'\x1f'$WT$'\x1f'claude}"
  run run_resume '#7' --print
  [ "$status" -eq 1 ]
  [[ "$output" == *"is still alive"* ]]
}

@test "target: --rearm-roles proceeds past a live lead engine (#730)" {
  _target_restored_fixture
  STUB_PANES_A="${STUB_PANES_A/\%8$'\x1f'$WT$'\x1f'fish/%8$'\x1f'$WT$'\x1f'claude}"
  run run_resume '#7' --rearm-roles
  [ "$status" -eq 0 ]
  wait_for_log '^role-watch reviewer --pane %9 '
}

@test "target: a window stamped with the branch at another path is still alive (#730)" {
  _target_restored_fixture
  STUB_PANES_A+=$'\n'"@5"$'\x1f'"%20"$'\x1f'"/elsewhere"$'\x1f'"fish"$'\x1f'"iris"$'\x1f'"lead"$'\x1f'"feat/7-a-thing"
  run run_resume '#7' --print
  [ "$status" -eq 1 ]
  [[ "$output" == *"is still alive"* ]]
}

@test "target: crew where live but no pane carries the branch stamp is still alive (#730)" {
  _target_restored_fixture
  STUB_PANES_A=""
  run run_resume '#7' --print
  [ "$status" -eq 1 ]
  [[ "$output" == *"is still alive"* ]]
}

@test "headless: target: a restored own window whose lead pane runs the live supervisor is still alive" {
  _target_restored_fixture
  export STUB_SUP_LIVE=/sup/sup.json
  local u=$'\x1f'
  STUB_PANES_A="@4${u}%8${u}$WT${u}crew${u}iris${u}lead${u}feat/7-a-thing${u}4242${u}/sup/sup.json"
  run run_resume '#7' --print
  [ "$status" -eq 1 ]
  [[ "$output" == *"is still alive"* ]]
  grep -qx 'engine-cmd crew 4242 /sup/sup.json' "$STUB_LOG"
}

@test "headless: target: a crew lead pane with no live stamp proceeds" {
  _target_restored_fixture
  export STUB_SUP_LIVE=/sup/sup.json
  local u=$'\x1f'
  STUB_PANES_A="@4${u}%8${u}$WT${u}crew${u}iris${u}lead${u}feat/7-a-thing${u}4242${u}"
  run run_resume '#7' --print
  [ "$status" -eq 0 ]
}

# Model classes P7 (#1391): --model @class resolves like dispatch's positional
# sigil, once. The launch, the resume row and the precheck get the resolved id;
# the precheck gets the sigil only in DISPATCH_CLASS_SIGIL, for dispatch's own
# class admission.
@test "resume --model @standard resolves to the class default; a header sigil and an unknown class are refused" {
  setup_worker_wt
  sed -i 's/^model: sonnet/model: haiku/' "$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume --model @standard
  [ "$status" -eq 0 ]
  grep -q -- '--name iris --model sonnet --effort medium' <(launch_log)
  grep 'resume precheck' "$STUB_LOG" | grep -q -- 'standard sonnet '
  grep -qx 'DISPATCH_CLASS_SIGIL=@standard' "$STUB_LOG"
  [ "$(jq -r 'select(.kind == "resume") | .model' "$(bus_log)")" = sonnet ]
  : >"$STUB_LOG"
  run run_resume --model @frontier
  [ "$status" -eq 1 ]
  [[ "$output" == *"unknown model class '@frontier'"* ]]
  run ! grep -q 'resume precheck' "$STUB_LOG"
  sed -i 's/^model: haiku/model: @premium/' "$WT/WORKER_TASK.md"
  run run_resume
  [ "$status" -eq 1 ]
  [[ "$output" == *"refusing to launch: model '@premium' is not a plain word"* ]]
}

@test "resume escalation: --model @premium after a failed standard terra escalates on the resolved id" {
  setup_worker_wt
  sed -i -e 's/^engine: claude/engine: codex/' -e 's/^model: sonnet/model: gpt-5.6-terra/' "$WT/WORKER_TASK.md"
  _resume_esc_seed s1-99 200 codex gpt-5.6-terra standard
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  DISPATCH_PROFILE=work DISPATCH_ENGINES="claude codex cursor pi" run run_resume --model @premium
  [ "$status" -eq 0 ]
  _precheck_ignores_map
  grep 'resume precheck' "$STUB_LOG" | grep -q -- 'standard gpt-5.6-sol '
  grep -qx 'DISPATCH_CLASS_SIGIL=@premium' "$STUB_LOG"
  grep -qx 'model: gpt-5.6-sol' "$WT/WORKER_TASK.md"
  grep -qx 'escalated_from: terra' "$WT/WORKER_TASK.md"
}

@test "resume --model @class: a class default that changes after resolution never splits the checked id from the launched one" {
  setup_worker_wt
  sed -i 's/^model: sonnet/model: haiku/' "$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  # The resolver answers sonnet once, then opus: a class-state write landing
  # between resume's resolution and the precheck.
  cat >"$BATS_TEST_TMPDIR/resolve-flip" <<STUB
#!/usr/bin/env bash
n=\$(cat "$BATS_TEST_TMPDIR/resolve-calls" 2>/dev/null || echo 0)
echo \$((n + 1)) >"$BATS_TEST_TMPDIR/resolve-calls"
out=\$("\$BASH" "$MODEL_RESOLVE_BIN" "\$@") || exit
[ "\$n" -eq 0 ] && printf '%s\\n' "\$out" || jq -c '.default = "opus"' <<<"\$out"
STUB
  chmod +x "$BATS_TEST_TMPDIR/resolve-flip"
  cd "$WT"
  MODEL_RESOLVE_BIN="$BATS_TEST_TMPDIR/resolve-flip" run run_resume --model @standard
  [ "$status" -eq 0 ]
  grep -q -- '--name iris --model sonnet --effort medium' <(launch_log)
  grep 'resume precheck' "$STUB_LOG" | grep -q -- 'standard sonnet '
  run ! grep -E 'resume precheck.*(@standard|opus)' "$STUB_LOG"
  grep -qx 'DISPATCH_CLASS_SIGIL=@standard' "$STUB_LOG"
  [ "$(jq -r 'select(.kind == "resume") | .model' "$(bus_log)")" = sonnet ]
}

@test "resume refuses under CREW_OVERSEER" {
  CREW_OVERSEER=host1 run run_resume
  [ "$status" -eq 1 ]
  [[ "$output" == *"the overseer never dispatches"* ]]
}

# Trust-boundary pins (docs/dispatch-redesign.md, section 3): each test fails
# when the named invocation in dispatch-resume.sh is dropped, and asserts the
# refusal text and that the later side effect did not happen. See
# tests/trust-pins.tsv and scripts/trust-mutate.sh.

@test "trust pin: D3 a config.worktree planted after the entry guards is refused at the tracked-file check" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  admin="$(git -C "$WT" rev-parse --absolute-git-dir)"
  cat >"$STUB_DIR/dispatch" <<EOF2
#!/usr/bin/env bash
printf '%s\n' "\$*" >>"\$STUB_LOG"
: >"$admin/config.worktree"
EOF2
  chmod +x "$STUB_DIR/dispatch"
  cd "$WT"
  run run_resume
  [ "$status" -eq 1 ]
  [[ "$output" == *"config.worktree exists"* ]]
  [[ "$output" == *"dispatch resume: could not read the index at $WT"* ]]
  run ! grep -q 'send-keys' "$STUB_LOG"
}

@test "trust pin: D5b a recorded worktree path that differs from the discovered one is refused" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  write_anchor "$WT" "" "" ""
  sed -i "1s|.*|$BATS_TEST_TMPDIR/elsewhere|" "$(anchor_path_for "$WT")"
  cd "$WT"
  run run_resume
  _assert_refused_before_discovery
  [[ "$output" == *"this worktree's worktree path ($WT)"* ]]
  [[ "$output" == *"does not match the dispatcher's record ($BATS_TEST_TMPDIR/elsewhere)"* ]]
}

@test "trust pin: D5b a recorded git dir that differs from the discovered one is refused" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  write_anchor "$WT" "" "" "$BATS_TEST_TMPDIR/other-admin"
  cd "$WT"
  run run_resume
  _assert_refused_before_discovery
  [[ "$output" == *"this worktree's git dir ("* ]]
  [[ "$output" == *"does not match the dispatcher's record ($BATS_TEST_TMPDIR/other-admin)"* ]]
}

@test "trust pin: D6 a bare-word target refuses a planted commondir before the bus probe" {
  setup_worker_wt
  seed_dispatch_row feat/7-a-thing iris "$(uname -n)"
  plant_commondir
  : >"$STUB_LOG"
  cd "$TEST_REPO"
  run run_resume iris
  [ "$status" -eq 1 ]
  refusal="$output"
  run ! grep -q '^resolve-target' "$STUB_LOG"
  [[ "$refusal" == *"redirects the git common dir"* ]]
  [ ! -e "$SENTINEL" ]
}

@test "trust pin: F5 a symlinked artifacts parent arms no role panes" {
  setup_grid
  local art="$TEST_REPO/.git/crew/artifacts"
  mv "$art/feat" "$BATS_TEST_TMPDIR/real-feat"
  ln -s "$BATS_TEST_TMPDIR/real-feat" "$art/feat"
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  [[ "$output" == *"dispatch resume: not re-arming role panes — $art/feat is a symlink or not a directory"* ]]
  run ! grep -qF 'set-option -p -t %9 @crew_delivery' "$STUB_LOG"
  run ! grep -q -e '^role-watch' -e 'stall-watch role:' "$STUB_LOG"
}

@test "trust pin: F18 resume --chrome from a worker is refused by dispatch's own precheck before any launch" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cat >"$STUB_DIR/dispatch" <<EOF2
#!/usr/bin/env bash
exec bash -euo pipefail "$BATS_TEST_DIRNAME/../adapters/core/dispatch.sh" "\$@"
EOF2
  chmod +x "$STUB_DIR/dispatch"
  cd "$WT"
  CREW_WORKER_ID='worker:x#s1' run run_resume --chrome
  [ "$status" -eq 1 ]
  [[ "$output" == *"dispatch: --chrome is dispatcher-only"* ]]
  run ! grep -qE 'send-keys|new-window' "$STUB_LOG"
  run ! grep -qx 'chrome: true' "$WT/WORKER_TASK.md"
}

@test "trust pin: D1 a key planted in the common config is refused at entry, before any header write or launch" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  git -C "$TEST_REPO" config core.fsmonitor /evil
  before="$(cksum "$WT/WORKER_TASK.md")"
  cd "$WT"
  run run_resume
  [ "$status" -eq 1 ]
  [[ "$output" == *core.fsmonitor* ]]
  [[ "$output" != *"could not read the index"* ]]
  [ "$(cksum "$WT/WORKER_TASK.md")" = "$before" ]
  run ! grep -qE '^standard sonnet |send-keys' "$STUB_LOG"
}

# A bus row recording a dispatch, with or without Code Mode. The resume reads
# Code Mode from the newest such row, never from the header.
_cm_dispatch_row() { # <true|false>
  mkdir -p "$TEST_REPO/.git/crew"
  jq -nc --argjson cm "$1" '{ts: 1, crew_id: "c1", kind: "dispatch", branch: "feat/7-a-thing", name: "iris", session: "s1-99"} + if $cm then {code_mode: true} else {} end' \
    >>"$TEST_REPO/.git/crew/events.jsonl"
}

# _cm_config [keys-json] — an owner .claude.json for the opt-in guard; the
# default accepts both dialogs. The launch watch is told not to wait.
_cm_config() {
  local dir="$BATS_TEST_TMPDIR/cc"
  mkdir -p "$dir"
  printf '%s\n' "${1:-{\"codeModeCaveatsAcceptedV1\":true,\"codeModeAutoModeCaveatAcceptedV1\":true\}}" >"$dir/.claude.json"
  export CLAUDE_CONFIG_DIR="$dir"
  export DISPATCH_CODE_MODE_WATCH_SECS=0
}

# _cm_wait_post — the 0s launch watch posts from a background process.
_cm_wait_post() {
  for _ in $(seq 50); do
    grep -q 'msg .* code-mode:c1 ' "$STUB_LOG" && return 0
    sleep 0.1
  done
  return 1
}

@test "code-mode: claude resume carries a recorded Code Mode and watches the lead" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  _cm_config
  _cm_dispatch_row true
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  line="$(grep -F 'claude --continue' <(launch_log))"
  [[ "$line" == *CLAUDE_CODE_EXPERIMENTAL_CODE_MODE*CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS* ]]
  grep -qx 'code_mode: true' "$WT/WORKER_TASK.md"
  [ "$(jq -r 'select(.kind == "resume") | .code_mode' "$TEST_REPO/.git/crew/events.jsonl" | tail -1)" = true ]
  _cm_wait_post
  grep -q 'capture-pane .*-t %8' "$STUB_LOG"
  sleep 1
}

@test "code-mode: a header-only code_mode is not carried and the line is removed" {
  setup_worker_wt 'code_mode: true'
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  _cm_config
  _cm_dispatch_row false
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  line="$(grep -F 'claude --continue' <(launch_log))"
  [[ "$line" != *CLAUDE_CODE_EXPERIMENTAL_CODE_MODE* ]]
  run ! grep -q '^code_mode:' "$WT/WORKER_TASK.md"
  [ "$(jq -r 'select(.kind == "resume") | has("code_mode")' "$TEST_REPO/.git/crew/events.jsonl" | tail -1)" = false ]
  run ! grep -q 'capture-pane' "$STUB_LOG"
}

@test "code-mode: the newest dispatch row decides, so a later plain dispatch drops it" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  _cm_config
  _cm_dispatch_row true
  _cm_dispatch_row false
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  line="$(grep -F 'claude --continue' <(launch_log))"
  [[ "$line" != *CLAUDE_CODE_EXPERIMENTAL_CODE_MODE* ]]
  run ! grep -q '^code_mode:' "$WT/WORKER_TASK.md"
}

@test "code-mode: resume --chrome with a carried Code Mode is refused before relaunch" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  _cm_config
  _cm_dispatch_row true
  cd "$WT"
  run run_resume --chrome
  [ "$status" -eq 1 ]
  [[ "$output" == *"--code-mode cannot be combined with --chrome"* ]]
  run ! grep -qF 'send-keys' "$STUB_LOG"
}

@test "code-mode: --agent codex drops a carried Code Mode, says so and posts off" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  _cm_config
  _cm_dispatch_row true
  cd "$WT"
  run run_resume --agent codex
  [ "$status" -eq 0 ]
  [[ "$output" == *"dispatch resume: dropping --code-mode — the lead now runs codex"* ]]
  line="$(grep -F 'codex ' <(launch_log) | head -1)"
  [[ "$line" != *CLAUDE_CODE_EXPERIMENTAL_CODE_MODE* ]]
  run ! grep -q '^code_mode:' "$WT/WORKER_TASK.md"
  _cm_wait_post
  grep -qF 'code-mode:c1 {"state":"off","why":"resumed on codex"}' "$STUB_LOG"
  run ! grep -q 'capture-pane' "$STUB_LOG"
}

@test "code-mode: a carried Code Mode without the owner's opt-in is refused" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  _cm_config '{}'
  _cm_dispatch_row true
  cd "$WT"
  run run_resume
  [ "$status" -eq 1 ]
  [[ "$output" == *"one-time opt-in"* ]]
  run ! grep -qF 'send-keys' "$STUB_LOG"
}

@test "code-mode: --fresh keeps a carried Code Mode" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  _cm_config
  _cm_dispatch_row true
  cd "$WT"
  run run_resume --fresh
  [ "$status" -eq 0 ]
  line="$(grep -F 'claude ' <(launch_log) | grep -F -- '--name' | head -1)"
  [[ "$line" == *CLAUDE_CODE_EXPERIMENTAL_CODE_MODE* ]]
  grep -qx 'code_mode: true' "$WT/WORKER_TASK.md"
  _cm_wait_post
  sleep 1
}

@test "code-mode: a truncated bus line does not drop a recorded Code Mode" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  _cm_config
  _cm_dispatch_row true
  printf '{"ts": 2, "kind": "sta' >>"$TEST_REPO/.git/crew/events.jsonl"
  printf '\n' >>"$TEST_REPO/.git/crew/events.jsonl"
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  line="$(grep -F 'claude --continue' <(launch_log))"
  [[ "$line" == *CLAUDE_CODE_EXPERIMENTAL_CODE_MODE* ]]
  grep -qx 'code_mode: true' "$WT/WORKER_TASK.md"
  _cm_wait_post
  sleep 1
}

@test "an unreadable bus refuses the resume: neither Code Mode nor the lane can be told" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  _cm_config
  _cm_dispatch_row true
  chmod 200 "$TEST_REPO/.git/crew/events.jsonl"
  [ ! -r "$TEST_REPO/.git/crew/events.jsonl" ] || skip "events file stays readable (running as root)"
  before_doc="$(cksum <"$WT/WORKER_TASK.md")"
  cd "$WT"
  run --separate-stderr run_resume
  [ "$status" -eq 1 ]
  [[ "$stderr" == *"could not read "*"events.jsonl — cannot tell this worker's lane"* ]]
  [ "$(cksum <"$WT/WORKER_TASK.md")" = "$before_doc" ]
  run ! grep -E '^(send-keys|new-window|set-window-option)' "$STUB_LOG"
}

@test "code-mode: dropping the header line leaves a column-0 code_mode line in the task body" {
  setup_worker_wt 'code_mode: true'
  printf 'code_mode: true\n' >>"$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  _cm_config
  _cm_dispatch_row false
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  [ "$(grep -c '^code_mode: true$' "$WT/WORKER_TASK.md")" -eq 1 ]
  [ "$(sed -n '/^$/q;/^code_mode:/p' "$WT/WORKER_TASK.md")" = "" ]
  tail -n 1 "$WT/WORKER_TASK.md" | grep -qx 'code_mode: true'
}

# The resume reads the advisor from the newest dispatch row, never the header.
_advisor_dispatch_row() { # <advisor>
  mkdir -p "$TEST_REPO/.git/crew"
  jq -nc --arg a "$1" '{ts: 1, crew_id: "c1", kind: "dispatch", branch: "feat/7-a-thing", name: "iris", session: "s1-99", advisor: $a}' \
    >>"$TEST_REPO/.git/crew/events.jsonl"
}

@test "advisor: claude resume relaunches with the recorded advisor and records it on the resume row" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  _advisor_dispatch_row opus
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  line="$(grep -F 'claude --continue' <(launch_log))"
  [[ "$line" == *"--effort medium --advisor opus "* ]]
  [ "$(jq -r 'select(.kind == "resume") | .advisor' "$TEST_REPO/.git/crew/events.jsonl" | tail -1)" = opus ]
}

@test "advisor: resume drops the advisor when the escalated model no longer pairs" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  _advisor_dispatch_row sonnet
  cd "$WT"
  run --separate-stderr run_resume --model opus
  [ "$status" -eq 0 ]
  [[ "$stderr" == *"dropping --advisor 'sonnet'"* ]]
  grep -qF 'claude --continue' <(launch_log)
  run ! grep -q -- '--advisor' <(launch_log)
  [ "$(jq -r 'select(.kind == "resume") | has("advisor")' "$TEST_REPO/.git/crew/events.jsonl" | tail -1)" = false ]
}

@test "advisor: --agent codex resume carries no advisor" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  _advisor_dispatch_row opus
  cd "$WT"
  DISPATCH_PROFILE=work run --separate-stderr run_resume --agent codex
  [ "$status" -eq 0 ]
  [[ "$stderr" == *"dropping --advisor 'opus' — the lead now runs codex"* ]]
  grep -qF -- "--profile worker -m " <(launch_log)
  run ! grep -q -- '--advisor' <(launch_log)
  [ "$(jq -r 'select(.kind == "resume") | has("advisor")' "$TEST_REPO/.git/crew/events.jsonl" | tail -1)" = false ]
}

@test "advisor: a bus advisor with escape bytes is refused and never reaches the launch line" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  _advisor_dispatch_row $'opus\e[31m;touch /tmp/x'
  cd "$WT"
  run --separate-stderr run_resume
  [ "$status" -ne 0 ]
  [[ "$stderr" == *"advisor"*"is not a plain word"* ]]
  run ! grep -qF 'claude --continue' <(launch_log)
}

@test "advisor: a bus advisor with a trailing suffix is dropped, not relaunched" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  _advisor_dispatch_row 'claude-opus-5-5[1m]'
  cd "$WT"
  run --separate-stderr run_resume
  [ "$status" -eq 0 ]
  [[ "$stderr" == *"dropping --advisor"* ]]
  grep -qF 'claude --continue' <(launch_log)
  run ! grep -q -- '--advisor' <(launch_log)
}

# _line_of <fixed string> — the first $STUB_LOG line number holding it.
_line_of() { grep -nF -- "$1" "$STUB_LOG" | head -1 | cut -d: -f1; }

# _remux_stamp_line <wt> [word...] — the stamp tmux-remux runs to restore the
# lead pane, carrying the given override words after --exec.
_remux_stamp_line() {
  printf "cd '%s' && exec env CREW_ID='c1' 'dispatch' 'resume' '--exec'" "$1"
  shift
  [ $# -eq 0 ] || printf " '%s'" "$@"
}

@test "1588: resume stamps the reused lead pane with its pinned --exec relaunch before the launch" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  local stamp pinned owner keys
  stamp="$(_line_of "set-option -p -t %8 @remux_relaunch $(_remux_stamp_line "$WT")")"
  pinned="$(_line_of 'set-option -p -t %8 @remux_relaunch_pinned 1')"
  owner="$(_line_of 'set-option -pu -t %8 @remux_relaunch_owner')"
  keys="$(_line_of 'send-keys -t %8 ')"
  [ -n "$stamp" ] && [ -n "$pinned" ] && [ -n "$owner" ] && [ -n "$keys" ]
  [ "$stamp" -lt "$keys" ] && [ "$pinned" -lt "$keys" ] && [ "$owner" -lt "$keys" ]
}

@test "1588: resume on the create path stamps the new window's pane, never the caller's" {
  setup_worker_wt
  cd "$WT"
  TMUX_PANE=%9 run run_resume
  [ "$status" -eq 0 ]
  grep -qxF "set-option -p -t %99 @remux_relaunch $(_remux_stamp_line "$WT")" "$STUB_LOG"
  [ "$(grep -c '@remux_' "$STUB_LOG")" -eq 3 ]
  run ! grep -v -- '-t %99 @remux_' <(grep '@remux_' "$STUB_LOG")
}

@test "1588: resume pin-clears a lead whose worktree path holds a quote, and still launches" {
  WT="$TEST_REPO/it's-wt"
  git -C "$TEST_REPO" worktree add -q -b feat/7-a-thing "$WT" HEAD
  _worker_task_doc "$WT" feat/7-a-thing
  export WT
  write_anchor "$WT"
  seed_git_baseline
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  local cleared keys
  grep -qxF 'set-option -p -t %99 @remux_relaunch_pinned 1' "$STUB_LOG"
  cleared="$(grep -nxF 'set-option -pu -t %99 @remux_relaunch' "$STUB_LOG" | head -1 | cut -d: -f1)"
  keys="$(_line_of 'send-keys -t %99 ')"
  [ -n "$cleared" ] && [ -n "$keys" ] && [ "$cleared" -lt "$keys" ]
  run ! grep -q '@remux_relaunch cd ' "$STUB_LOG"
}

@test "1588: resume in remote mode pin-clears the lead pane and stamps no relaunch" {
  setup_worker_wt
  cat >"$STUB_DIR/tmux" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$STUB_LOG"
case "$1" in
has-session) exit 1 ;;
new-window | new-session) printf '%s %s\n' '@4' '%99' ;;
esac
exit 0
STUB
  chmod +x "$STUB_DIR/tmux"
  cd "$WT"
  DISPATCH_TMUX_SESSION=crew-c1 run run_resume
  [ "$status" -eq 0 ]
  grep -qxF 'set-option -p -t %99 @remux_relaunch_pinned 1' "$STUB_LOG"
  grep -qxF 'set-option -pu -t %99 @remux_relaunch' "$STUB_LOG"
  run ! grep -q '@remux_relaunch cd ' "$STUB_LOG"
}

@test "1588: resume stamps this run's --agent, --model, --effort and --mcp overrides into the relaunch" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume --agent pi --model openrouter/deepseek/deepseek-v4-flash --effort high --mcp sentry
  [ "$status" -eq 0 ]
  grep -qxF "set-option -p -t %8 @remux_relaunch $(_remux_stamp_line "$WT" --agent pi --model openrouter/deepseek/deepseek-v4-flash --effort high --mcp sentry)" "$STUB_LOG"
}

@test "1588: resume stamps a --model @class resolved, with the --ignore-map that went with it" {
  setup_worker_wt
  sed -i 's/^model: sonnet/model: haiku/' "$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume --model @standard --ignore-map
  [ "$status" -eq 0 ]
  grep -qxF "set-option -p -t %8 @remux_relaunch $(_remux_stamp_line "$WT" --model sonnet --ignore-map)" "$STUB_LOG"
}

@test "1588: resume never stamps --chrome or --ignore-budget into the relaunch" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume --chrome --ignore-budget
  [ "$status" -eq 0 ]
  grep -qxF "set-option -p -t %8 @remux_relaunch $(_remux_stamp_line "$WT")" "$STUB_LOG"
}

@test "1588: resume leaves an escalated --model to the header, out of the relaunch" {
  setup_worker_wt
  sed -i -e 's/^engine: claude/engine: codex/' -e 's/^model: sonnet/model: gpt-5.6-terra/' "$WT/WORKER_TASK.md"
  _resume_esc_seed s1-99 200 codex gpt-5.6-terra standard
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  DISPATCH_PROFILE=work DISPATCH_ENGINES="claude codex cursor pi" run run_resume --model gpt-5.6-sol
  [ "$status" -eq 0 ]
  grep -qx 'model: gpt-5.6-sol' "$WT/WORKER_TASK.md"
  grep -qxF "set-option -p -t %8 @remux_relaunch $(_remux_stamp_line "$WT")" "$STUB_LOG"
}

# _run_rooted <script> [args...] — run <script> as a restored pane's root
# process: a shell that publishes its pid as the stub's `#{pane_pid}`, then execs
# into resume, as the remux restore shell does.
_run_rooted() {
  # shellcheck disable=SC2016 # expanded by the inner shell
  run bash -c 'export STUB_PANE_PID=$$; exec bash -euo pipefail "$@"' _ "$@"
}

# _exec_engine_stub — the claude stub logs its argv and PATH, so an exec'd launch
# is observable in $STUB_LOG.
_exec_engine_stub() {
  cat >"$STUB_DIR/claude" <<'STUB'
#!/usr/bin/env bash
printf 'engine: %s\n' "$*" >>"$STUB_LOG"
printf 'engine PATH=%s\n' "$PATH" >>"$STUB_LOG"
STUB
  chmod +x "$STUB_DIR/claude"
}

@test "1588: resume --exec execs the launch in its own lead pane under the pane-shell PATH" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris dispatch-resume
  _exec_engine_stub
  local pinned="$TEST_REPO/store/h-pinned/bin"
  mkdir -p "$pinned"
  sed "s|@launcherRuntimePath@|$pinned|" "$RESUME" >"$BATS_TEST_TMPDIR/resume-pinned.sh"
  cd "$WT"
  TMUX_PANE=%8 PATH="$pinned:$PATH" _run_rooted "$BATS_TEST_TMPDIR/resume-pinned.sh" --exec
  [ "$status" -eq 0 ]
  run ! grep -q 'send-keys' "$STUB_LOG"
  grep -q '^engine: .*--name iris .*Read WORKER_TASK.md and continue it' "$STUB_LOG"
  grep -q '^engine PATH=' "$STUB_LOG"
  run ! grep -qF "engine PATH=$pinned" "$STUB_LOG"
  grep -qF "engine PATH=$STUB_DIR:" "$STUB_LOG"
  grep -qxF "set-option -p -t %8 @remux_relaunch $(_remux_stamp_line "$WT")" "$STUB_LOG"
  wait_for_log 'stall-watch worker:feat/7-a-thing#s[0-9]+-[0-9]+ --pane %8 --engine claude'
  # roster-render runs synchronously after the stall-watch spawn, so its line
  # before the engine's proves the watchers started before the exec.
  local on off render engine
  on="$(_line_of 'set-option -p -t %8 remain-on-exit on')"
  off="$(_line_of 'set-option -p -t %8 remain-on-exit off')"
  render="$(_line_of 'roster-render --crew c1')"
  engine="$(_line_of 'engine: ')"
  [ -n "$on" ] && [ -n "$off" ] && [ -n "$render" ] && [ -n "$engine" ]
  [ "$on" -lt "$off" ] && [ "$render" -lt "$off" ] && [ "$off" -lt "$engine" ]
  run ! grep -E 'roster-render.*--pane' "$STUB_LOG"
}

@test "1588: resume --exec under a pane it does not root never touches remain-on-exit" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris dispatch-resume
  _exec_engine_stub
  cd "$WT"
  TMUX_PANE=%8 STUB_PANE_PID=1 run run_resume --exec
  [ "$status" -eq 0 ]
  grep -q '^engine: .*--name iris ' "$STUB_LOG"
  run ! grep -q 'remain-on-exit' "$STUB_LOG"
  : >"$STUB_LOG"
  TMUX_PANE=%5 STUB_PANE_PID=1 run run_resume --exec
  [ "$status" -eq 1 ]
  [[ "$output" == *"--exec runs in the worker's own lead pane at $WT"* ]]
  run ! grep -q 'remain-on-exit' "$STUB_LOG"
}

@test "1588: resume --exec refuses without a tmux pane" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  _exec_engine_stub
  cd "$WT"
  run run_resume --exec
  [ "$status" -eq 1 ]
  [[ "$output" == *"--exec relaunches in its own tmux pane"* ]]
  run ! grep -qE 'remain-on-exit|send-keys|^engine: ' "$STUB_LOG"
}

@test "1588: resume --exec refuses a pane away from the worktree and drops its remain-on-exit" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  _exec_engine_stub
  cd "$WT"
  TMUX_PANE=%5 _run_rooted "$RESUME" --exec
  [ "$status" -eq 1 ]
  [[ "$output" == *"--exec runs in the worker's own lead pane at $WT"* ]]
  local on off
  on="$(_line_of 'set-option -p -t %5 remain-on-exit on')"
  off="$(_line_of 'set-option -p -t %5 remain-on-exit off')"
  [ -n "$on" ] && [ -n "$off" ] && [ "$on" -lt "$off" ]
  run ! grep -qE 'send-keys|@remux_|^engine: ' "$STUB_LOG"
}

@test "1588: resume --exec refuses from a role pane of the worker's grid" {
  setup_grid
  _exec_engine_stub
  cd "$WT"
  TMUX_PANE=%9 _run_rooted "$RESUME" --exec
  [ "$status" -eq 1 ]
  [[ "$output" == *"--exec runs in the worker's own lead pane at $WT"* ]]
  grep -qxF 'set-option -p -t %9 remain-on-exit off' "$STUB_LOG"
  run ! grep -qE 'send-keys|@remux_|^engine: ' "$STUB_LOG"
}

@test "1588: resume --exec refuses when another lead pane at the worktree runs an engine" {
  setup_grid
  _exec_engine_stub
  local u=$'\x1f'
  STUB_PANES_A+=$'\n'"@5${u}%20${u}$WT${u}claude${u}${u}${u}"
  cd "$WT"
  TMUX_PANE=%8 _run_rooted "$RESUME" --exec
  [ "$status" -eq 1 ]
  [[ "$output" == *"(%20) is already running an engine"* ]]
  grep -qxF 'set-option -p -t %8 remain-on-exit on' "$STUB_LOG"
  run ! grep -qE 'send-keys|@remux_|^engine: |remain-on-exit off' "$STUB_LOG"
}

@test "1588: resume --exec refuses --print and --rearm-roles" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  _exec_engine_stub
  cd "$WT"
  local flag
  for flag in --print --rearm-roles; do
    TMUX_PANE=%8 run run_resume --exec "$flag"
    [ "$status" -eq 1 ] || { echo "$flag: status $status"; return 1; }
    [[ "$output" == *"usage: dispatch resume"* ]] || { echo "$flag: no usage"; return 1; }
  done
  run ! grep -qE 'remain-on-exit|send-keys|^engine: ' "$STUB_LOG"
}

@test "crew dash: resume opens it once, detached, beside its own pane" {
  setup_worker_wt
  mkdir -p "$XDG_CONFIG_HOME/dispatcher"
  printf '{"dashAutoOpen":true}\n' >"$XDG_CONFIG_HOME/dispatcher/settings.json"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cat >"$STUB_DIR/tmux-crew-dash" <<'STUB'
#!/usr/bin/env bash
printf 'tmux-crew-dash %s\n' "$*" >>"$STUB_LOG"
exit 1
STUB
  chmod +x "$STUB_DIR/tmux-crew-dash"
  cd "$WT"
  TMUX=/tmp/x,1,0 TMUX_PANE=%5 run run_resume
  [ "$status" -eq 0 ]
  [ "$(grep -c '^tmux-crew-dash ' "$STUB_LOG")" -eq 1 ]
  grep -qx 'tmux-crew-dash --side --detached %5' "$STUB_LOG"
}

# Layout 2: a crew registered with CREW_LAYOUT=2 keeps its log under the suite's
# temp state root; resume reads and writes it there.

# _l2_register [four-line] — register c1 at layout 2 with the real crew, from the
# test repo, and record c1 as the worktree's anchor crew id unless "four-line".
_l2_register() {
  assert_isolated_xdg_state_home
  [ "${1:-}" = four-line ] || printf 'c1\n' >>"$(anchor_path_for "$WT")"
  (cd "$TEST_REPO" && CREW_ID=c1 CREW_LAYOUT=2 "$CREW_REAL" register "$$")
  [ -f "$XDG_STATE_HOME/crew/crews/c1/meta.json" ]
}

_l2_log() { printf '%s/crew/crews/c1/events.jsonl' "$XDG_STATE_HOME"; }

@test "layout: a four-line anchor refuses a header crew id naming a layout-2 crew" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  _l2_register four-line
  [ "$(wc -l <"$(anchor_path_for "$WT")")" -eq 4 ]
  cd "$WT"
  run run_resume
  [ "$status" -eq 1 ]
  [[ "$output" == *"crew id (c1) does not match the dispatcher's record (a layout-1 crew)"* ]]
  run ! grep -q 'send-keys' "$STUB_LOG"
  [ ! -e "$(_l2_log)" ] || run ! jq -e 'select(.kind == "resume")' "$(_l2_log)"
  [ ! -e "$TEST_REPO/.git/crew/events.jsonl" ] || run ! jq -e 'select(.kind == "resume")' "$TEST_REPO/.git/crew/events.jsonl"
}

@test "layout: a layout-2 crew's resume row lands in its own log, not the repo log" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  _l2_register
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  [ "$(jq -r 'select(.kind == "resume") | .repo' "$(_l2_log)" | tail -1)" = "$(realpath "$TEST_REPO/.git")" ]
  [ ! -e "$TEST_REPO/.git/crew/events.jsonl" ] || run ! jq -e 'select(.kind == "resume")' "$TEST_REPO/.git/crew/events.jsonl"
}

@test "layout: a layout-2 crew's resume window is created with the state root pinned" {
  setup_worker_wt
  _l2_register
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  grep '^new-window' "$STUB_LOG" | grep -qF -- " -e XDG_STATE_HOME=$XDG_STATE_HOME "
}

@test "resume escalation layout 2: a failure in the crew's own log unlocks --model gpt-5.6-sol" {
  setup_worker_wt
  sed -i -e 's/^engine: claude/engine: codex/' -e 's/^model: sonnet/model: gpt-5.6-terra/' "$WT/WORKER_TASK.md"
  _l2_register
  _resume_esc_seed s1-99 200 codex gpt-5.6-terra standard
  mv "$crew_dir/events.jsonl" "$(_l2_log)"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  DISPATCH_PROFILE=work DISPATCH_ENGINES="claude codex cursor pi" run run_resume --model gpt-5.6-sol
  [ "$status" -eq 0 ]
  _precheck_ignores_map
  [ "$(jq -r 'select(.kind == "resume") | .escalated_from' "$(_l2_log)")" = terra ]
}

@test "resume escalation layout 2: a failure only in the repo log does not unlock --model gpt-5.6-sol" {
  setup_worker_wt
  sed -i -e 's/^engine: claude/engine: codex/' -e 's/^model: sonnet/model: gpt-5.6-terra/' "$WT/WORKER_TASK.md"
  _l2_register
  _resume_esc_seed s1-99 200 codex gpt-5.6-terra standard
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  DISPATCH_PROFILE=work DISPATCH_ENGINES="claude codex cursor pi" run run_resume --model gpt-5.6-sol
  run _precheck_ignores_map
  [ "$status" -ne 0 ]
}

@test "code-mode layout 2: Code Mode is carried from the crew's own log" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  _cm_config
  _l2_register
  _cm_dispatch_row true
  mv "$TEST_REPO/.git/crew/events.jsonl" "$(_l2_log)"
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  grep -qx 'code_mode: true' "$WT/WORKER_TASK.md"
  [ "$(jq -r 'select(.kind == "resume") | .code_mode' "$(_l2_log)" | tail -1)" = true ]
  _cm_wait_post
  sleep 1
}

@test "crew_log: a resume whose crew where refuses exits 1 with crew's line and writes no resume row" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  mv "$STUB_DIR/crew" "$STUB_DIR/crew-inner"
  cat >"$STUB_DIR/crew" <<EOF
#!/usr/bin/env bash
if [ "\${1:-}" = where ] && [ "\${2:-}" = --log ]; then
  echo "crew: crew c1 is archived" >&2
  exit 3
fi
exec "$STUB_DIR/crew-inner" "\$@"
EOF
  chmod +x "$STUB_DIR/crew"
  cd "$WT"
  run run_resume
  [ "$status" -eq 1 ]
  [[ "$output" == *"crew: crew c1 is archived"* ]]
  [ ! -e "$TEST_REPO/.git/crew/events.jsonl" ] || run ! jq -e 'select(.kind == "resume")' "$TEST_REPO/.git/crew/events.jsonl"
}

@test "layout: resume reattaches to a live layout-2 dispatcher: retargets the pane and messages it" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  _l2_register
  printf '%s\n' "$$" >"$XDG_STATE_HOME/crew/crews/c1/pid"
  printf '%%77\n' >"$XDG_STATE_HOME/crew/crews/c1/pane"
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  [[ "$output" == *"reattached"* ]]
  grep -qx 'dispatcher_pane: %77' "$WT/WORKER_TASK.md"
  grep -q 'msg .* dispatcher:c1 .*do not re-dispatch it' "$STUB_LOG"
}

# The takeover-line refactor extracted the claude and pi builder arms; the
# normal resume line must stay byte-identical (modulo per-run ids and paths).
_normalize_launch_line() {
  sed -e "s|$TEST_REPO|<R>|g" \
    -e "s|$BATS_TEST_DIRNAME/\.\./|<T>/|g" \
    -e "s|$(realpath -m "$BATS_TEST_DIRNAME/..")/|<T>/|g" \
    -e 's|TMUX_TMPDIR=[^ ]*|TMUX_TMPDIR=<X>|' \
    -e 's|[^ ,=\\]*/dispatcher/tmp/[0-9a-f]\{16\}|<D>|g' \
    -e 's|CREW_WORKER_ID=[^ ]*|CREW_WORKER_ID=<W>|' \
    -e 's|AGENT_BROWSER_SESSION=[^ ]*|AGENT_BROWSER_SESSION=<S>|'
}

@test "normal claude resume launch line is byte-identical" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  diff <(launch_log | grep '^send-keys' | _normalize_launch_line) - <<'GOLDEN'
send-keys -t %8 -u DISPATCHER_REVIEWERS_DIR -u DISPATCHER_CRITICS_DIR DISPATCHER_PROTOCOL_DIR=<R>/protocols DISPATCHER_SKILLS_DIR=<R>/harness-skills DISPATCHER_PI_DIR=<T>/adapters/pi DISPATCH_GRANT_ROOTS=: GIT_EDITOR=true GIT_SEQUENCE_EDITOR=: env -u AGENT_BROWSER_AUTO_CONNECT -u AGENT_BROWSER_CDP -u AGENT_BROWSER_PROFILE -u AGENT_BROWSER_PROVIDER -u AGENT_BROWSER_EXTENSIONS -u AGENT_BROWSER_ARGS -u AGENT_BROWSER_INIT_SCRIPTS -u AGENT_BROWSER_PLUGINS -u AGENT_BROWSER_STATE -u AGENT_BROWSER_RESTORE -u AGENT_BROWSER_SESSION_NAME -u AGENT_BROWSER_NAMESPACE -u AGENT_BROWSER_SOCKET_DIR AGENT_BROWSER_SESSION=<S> AGENT_BROWSER_CONFIG=<T>/adapters/core/agent-browser-worker.json TMUX_TMPDIR=<X> TMPDIR=<D> CREW_WORKER_ID=<W> CREW_ID=c1 ENABLE_CLAUDEAI_MCP_SERVERS=false CLAUDE_CODE_ENABLE_PROMPT_SUGGESTION=false CLAUDE_CODE_SUBAGENT_EFFORT=low claude --continue --name iris --model sonnet --effort medium   --settings \{\"enabledPlugins\":\{\"superpowers@superpowers-dev\":false\,\"agent-smith@agent-smith\":false\,\"frontend-design@claude-plugins-official\":false\,\"refactoring-agent@xdg-claude\":false\,\"commit-commands@claude-code-plugins\":false\,\"resolved@resolved\":false\,\"context-efficient-tools@xdg-claude\":false\}\,\"permissions\":\{\"deny\":\[\"mcp__plugin_hm_playwright__\*\"\,\"mcp__plugin_hm_firefox-devtools__\*\"\,\"mcp__claude-in-chrome__\*\"\]\}\,\"autoMode\":\{\"allow\":\[\"\$defaults\"\,\"Creating\,\ writing\ and\ editing\ files\ under\ <R>/.git/crew/artifacts/feat/7-a-thing/\ is\ routine:\ it\ is\ the\ artifacts\ directory\ the\ dispatcher\ made\ for\ this\ one\ worker\ \(review\ diffs\,\ PR\ body\ drafts\,\ plans\,\ diagram\ sources\)\,\ though\ it\ sits\ inside\ the\ .git\ directory\ of\ the\ repo.\ Other\ paths\ under\ that\ .git\ directory\,\ other\ branches\ included\,\ get\ no\ exception\,\ and\ neither\ does\ any\ .claude\,\ .git\ or\ other\ agent\ config\ directory\ inside\ it.\"\,\"Creating\,\ writing\,\ editing\ and\ deleting\ files\ under\ <D>/\ is\ routine\ scratch\ work:\ it\ is\ the\ private\ TMPDIR\ the\ dispatcher\ made\ for\ this\ one\ worker\ \(mode\ 0700\,\ removed\ with\ the\ worker\).\ Any\ .claude\ or\ other\ agent\ config\ directory\ inside\ it\ gets\ no\ exception.\"\]\}\} --add-dir <R>/protocols --add-dir <R>/harness-skills --add-dir <R>/.git/crew/artifacts/feat/7-a-thing --disallowedTools Edit\(/<R>/protocols/\*\*\) Edit\(/<R>/harness-skills/\*\*\) --append-system-prompt-file <R>/protocols/WORKER_PROTOCOL.claude.md --permission-mode auto --no-chrome 'Read WORKER_TASK.md and continue it. Run your code review gate and record its review seam before you push. Push when pre-push passes; open a PR. You were interrupted mid-task and this session has been resumed. Before anything else, establish where you actually got to from git log, git status and any open PR on this branch — do not trust the last plan in your transcript as your current position. Then continue from the first genuinely unfinished step. If this branch already has an open PR, push to it rather than opening a second one. Protocol files (EVIDENCE_REVIEW.md, GRID_PROTOCOL.md, ...) live in <R>/protocols — also stamped as protocol_dir: in WORKER_TASK.md.' Enter
GOLDEN
}

@test "normal pi resume launch line is byte-identical" {
  setup_worker_wt
  sed -i -e 's/^engine: claude/engine: pi/' -e 's|^model: sonnet|model: openrouter/deepseek/deepseek-v4-flash|' "$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  run run_resume
  [ "$status" -eq 0 ]
  diff <(launch_log | grep '^send-keys' | _normalize_launch_line) - <<'GOLDEN'
send-keys -t %8 -u DISPATCHER_REVIEWERS_DIR -u DISPATCHER_CRITICS_DIR DISPATCHER_PROTOCOL_DIR=<R>/protocols DISPATCHER_SKILLS_DIR=<R>/harness-skills DISPATCHER_PI_DIR=<T>/adapters/pi DISPATCH_GRANT_ROOTS=: GIT_EDITOR=true GIT_SEQUENCE_EDITOR=: env -u AGENT_BROWSER_AUTO_CONNECT -u AGENT_BROWSER_CDP -u AGENT_BROWSER_PROFILE -u AGENT_BROWSER_PROVIDER -u AGENT_BROWSER_EXTENSIONS -u AGENT_BROWSER_ARGS -u AGENT_BROWSER_INIT_SCRIPTS -u AGENT_BROWSER_PLUGINS -u AGENT_BROWSER_STATE -u AGENT_BROWSER_RESTORE -u AGENT_BROWSER_SESSION_NAME -u AGENT_BROWSER_NAMESPACE -u AGENT_BROWSER_SOCKET_DIR AGENT_BROWSER_SESSION=<S> AGENT_BROWSER_CONFIG=<T>/adapters/core/agent-browser-worker.json TMUX_TMPDIR=<X> TMPDIR=<D> CREW_WORKER_ID=<W> CREW_ID=c1 PI_CODING_AGENT_DIR=<R>/.pi/dispatcher-worker pi --continue --name iris --model openrouter/deepseek/deepseek-v4-flash --thinking medium --append-system-prompt <R>/protocols/WORKER_PROTOCOL.pi.md --no-approve -e <T>/adapters/pi/extensions/subagent/index.ts --skill <R>/harness-skills 'Read WORKER_TASK.md and continue it. Run your code review gate and record its review seam before you push. Push when pre-push passes; open a PR. You were interrupted mid-task and this session has been resumed. Before anything else, establish where you actually got to from git log, git status and any open PR on this branch — do not trust the last plan in your transcript as your current position. Then continue from the first genuinely unfinished step. If this branch already has an open PR, push to it rather than opening a second one. Process authority: WORKER_PROTOCOL.md governs this worker session. When spawning execute subagents, grant implementation authority only — tell them not to re-derive worker process via skills, not to open PRs, and not to act as the worker. When spawning review subagents, grant review authority only — tell them not to fix the code, not to commit or push, not to open PRs, and not to act as the worker. Protocol files (EVIDENCE_REVIEW.md, GRID_PROTOCOL.md, ...) live in <R>/protocols — also stamped as protocol_dir: in WORKER_TASK.md.' Enter
GOLDEN
}

# dispatch resume --takeover-line: the launch script for a human's TUI on a
# headless lead's session, printed as its one-line path and nothing else.
_takeover_sid=0a1b2c3d-1111-4222-8333-444455556666

_takeover_fixture() {
  setup_worker_wt
  seed_dispatch_row feat/7-a-thing iris "$(uname -n)"
  jq -nc '{ts: 1, crew_id: "c1", kind: "dispatch", worker_id: "worker:feat/7-a-thing#s1-99", branch: "feat/7-a-thing", engine: "claude", model: "sonnet", effort: "medium"}' >>"$TEST_REPO/.git/crew/events.jsonl"
  claude_transcript "$_takeover_sid" 0
  cd "$WT"
}

# _takeover_pi_fixture — a pi worker whose PATH `pi` is a wrapper naming the real
# binary on a `bin=` line, with a compiled alternative on an indented one. Only
# the bus row says pi: the header keeps the claude worker's engine and model.
_takeover_pi_fixture() {
  _takeover_fixture
  jq -nc '{ts: 1, crew_id: "c1", kind: "dispatch", worker_id: "worker:feat/7-a-thing#s1-99", branch: "feat/7-a-thing", engine: "pi", model: "openrouter/deepseek/deepseek-v4-flash", effort: "medium"}' >>"$TEST_REPO/.git/crew/events.jsonl"
  pi_own_transcript "$_takeover_sid"
  REAL_PI="$BATS_TEST_TMPDIR/realpi/bin/pi"
  mkdir -p "$(dirname "$REAL_PI")"
  printf '#!/usr/bin/env bash\nexit 0\n' >"$REAL_PI"
  chmod +x "$REAL_PI"
  cat >"$STUB_DIR/pi" <<EOF2
#!/usr/bin/env bash
bin=$REAL_PI
if [ -n "\${CREW_WORKER_ID:-}" ]; then
  bin=$BATS_TEST_TMPDIR/pi-bolt/bin/pi-bolt
fi
exec "\$bin" "\$@"
EOF2
  chmod +x "$STUB_DIR/pi"
}

# _takeover_script_cmd <path> — the command the launch script execs.
_takeover_script_cmd() {
  sed -n 's/^exec env //p' "$1"
}

@test "takeover-line claude: script has --resume <sid>, --settings, launch dir args, --permission-mode auto, the worker ids, no prompt" {
  _takeover_fixture
  run --separate-stderr run_resume --takeover-line feat/7-a-thing --session-id "$_takeover_sid"
  [ "$status" -eq 0 ]
  [ "$(wc -l <<<"$output")" -eq 1 ]
  [ -f "$output" ]
  cmd="$(_takeover_script_cmd "$output")"
  [[ $cmd == *" claude --resume $_takeover_sid --name iris --model sonnet --effort medium "* ]]
  [[ $cmd == *" --settings "* ]]
  [[ $cmd == *" --add-dir "* ]]
  [[ $cmd == *" --permission-mode auto"* ]]
  [[ $cmd == *" CREW_WORKER_ID=worker:feat/7-a-thing#s1-99 "* || $cmd == *" CREW_WORKER_ID=worker:feat/7-a-thing\\#s1-99 "* ]]
  [[ $cmd == *" CREW_ID=c1 "* ]]
  [[ $cmd != *"--session-id"* ]]
  [[ $cmd != *"--advisor"* ]]
  [[ $cmd != *"Read WORKER_TASK.md"* ]]
  [[ $cmd != *"'"* ]]
}

@test "takeover-line: no worker id on the bus rows is refused" {
  _takeover_fixture
  jq -c 'del(.worker_id)' "$TEST_REPO/.git/crew/events.jsonl" >"$BATS_TEST_TMPDIR/ev" && cp "$BATS_TEST_TMPDIR/ev" "$TEST_REPO/.git/crew/events.jsonl"
  run --separate-stderr run_resume --takeover-line feat/7-a-thing --session-id "$_takeover_sid"
  [ "$status" -eq 1 ]
  [ -z "$output" ]
  [[ $stderr == *"no dispatcher record of the worker id for feat/7-a-thing"* ]]
}

@test "takeover-line claude: model and effort come from the bus row, never the worker-writable header" {
  _takeover_fixture
  sed -i -e 's/^model: .*/model: claude-opus-9/' -e 's/^effort: .*/effort: max/' "$WT/WORKER_TASK.md"
  run --separate-stderr run_resume --takeover-line feat/7-a-thing --session-id "$_takeover_sid"
  [ "$status" -eq 0 ]
  cmd="$(_takeover_script_cmd "$output")"
  [[ $cmd == *"--model sonnet --effort medium "* ]]
  [[ $cmd != *claude-opus-9* ]]
  [[ $cmd != *"--effort max"* ]]
}

@test "takeover-line claude: a newer resume row's model wins, effort stays from the dispatch row, advisor and code mode dropped" {
  _takeover_fixture
  jq -nc '{ts: 2, crew_id: "c1", kind: "dispatch", worker_id: "worker:feat/7-a-thing#s1-99", branch: "feat/7-a-thing", engine: "claude", advisor: "opus", code_mode: true, model: "sonnet", effort: "medium"}' >>"$TEST_REPO/.git/crew/events.jsonl"
  jq -nc '{ts: 3, crew_id: "c1", kind: "resume", branch: "feat/7-a-thing", engine: "claude", model: "opus", model_source: "flag"}' >>"$TEST_REPO/.git/crew/events.jsonl"
  run --separate-stderr run_resume --takeover-line feat/7-a-thing --session-id "$_takeover_sid"
  [ "$status" -eq 0 ]
  cmd="$(_takeover_script_cmd "$output")"
  [[ $cmd == *"--model opus --effort medium "* ]]
  [[ $cmd != *"--advisor"* ]]
}

@test "takeover-line: a resume row copying the worker-writable header never reaches the take-over line" {
  _takeover_fixture
  jq -nc '{ts: 2, crew_id: "c1", kind: "resume", branch: "feat/7-a-thing", engine: "claude", model: "claude-opus-9", model_source: "header", effort: "max", effort_source: "header"}' >>"$TEST_REPO/.git/crew/events.jsonl"
  jq -nc '{ts: 3, crew_id: "c1", kind: "resume", branch: "feat/7-a-thing", engine: "claude", model: "claude-opus-8", effort: "xhigh"}' >>"$TEST_REPO/.git/crew/events.jsonl"
  run --separate-stderr run_resume --takeover-line feat/7-a-thing --session-id "$_takeover_sid"
  [ "$status" -eq 0 ]
  cmd="$(_takeover_script_cmd "$output")"
  [[ $cmd == *"--model sonnet --effort medium "* ]]
}

@test "takeover-line: a resume row's flag-set effort wins over the dispatch row's" {
  _takeover_fixture
  jq -nc '{ts: 2, crew_id: "c1", kind: "resume", branch: "feat/7-a-thing", engine: "claude", model: "claude-opus-9", model_source: "header", effort: "high", effort_source: "flag"}' >>"$TEST_REPO/.git/crew/events.jsonl"
  run --separate-stderr run_resume --takeover-line feat/7-a-thing --session-id "$_takeover_sid"
  [ "$status" -eq 0 ]
  cmd="$(_takeover_script_cmd "$output")"
  [[ $cmd == *"--model sonnet --effort high "* ]]
}

@test "takeover-line: no dispatch or resume row naming the model and effort is refused" {
  _takeover_fixture
  : >"$TEST_REPO/.git/crew/events.jsonl"
  seed_dispatch_row feat/7-a-thing iris "$(uname -n)"
  jq -nc '{ts: 2, crew_id: "c1", kind: "dispatch", worker_id: "worker:feat/7-a-thing#s1-99", branch: "feat/7-a-thing", engine: "claude"}' >>"$TEST_REPO/.git/crew/events.jsonl"
  run --separate-stderr run_resume --takeover-line feat/7-a-thing --session-id "$_takeover_sid"
  [ "$status" -eq 1 ]
  [ -z "$output" ]
  [[ $stderr == *"no dispatcher record of the model and effort for feat/7-a-thing"* ]]
}

@test "takeover-line: the engine comes from the bus row, never the worker-writable header" {
  _takeover_pi_fixture
  : >"$TEST_REPO/.git/crew/events.jsonl"
  seed_dispatch_row feat/7-a-thing iris "$(uname -n)"
  jq -nc '{ts: 1, crew_id: "c1", kind: "dispatch", worker_id: "worker:feat/7-a-thing#s1-99", branch: "feat/7-a-thing", engine: "claude", model: "sonnet", effort: "medium"}' >>"$TEST_REPO/.git/crew/events.jsonl"
  sed -i -e 's/^engine: claude/engine: pi/' "$WT/WORKER_TASK.md"
  run --separate-stderr run_resume --takeover-line feat/7-a-thing --session-id "$_takeover_sid"
  [ "$status" -eq 0 ]
  cmd="$(_takeover_script_cmd "$output")"
  [[ $cmd == *" claude --resume $_takeover_sid --name iris --model sonnet --effort medium "* ]]
  [[ $cmd != *"--thinking"* ]]
  [[ $cmd != *PI_CODING_AGENT_DIR* ]]
  [[ $cmd != *" -e "* ]]
}

@test "takeover-line: no engine on the newest dispatch or resume row is refused" {
  _takeover_fixture
  : >"$TEST_REPO/.git/crew/events.jsonl"
  seed_dispatch_row feat/7-a-thing iris "$(uname -n)"
  jq -nc '{ts: 1, crew_id: "c1", kind: "dispatch", worker_id: "worker:feat/7-a-thing#s1-99", branch: "feat/7-a-thing", model: "sonnet", effort: "medium"}' >>"$TEST_REPO/.git/crew/events.jsonl"
  run --separate-stderr run_resume --takeover-line feat/7-a-thing --session-id "$_takeover_sid"
  [ "$status" -eq 1 ]
  [ -z "$output" ]
  [[ $stderr == *"--takeover-line: no dispatcher record of the engine for feat/7-a-thing"* ]]
}

@test "takeover-line: a session id with no transcript in this worktree's own bucket is refused" {
  _takeover_fixture
  rm -f -- "$HOME/.claude/projects/$(git -C "$WT" rev-parse --show-toplevel | sed 's/[^a-zA-Z0-9]/-/g')/$_takeover_sid.jsonl"
  mkdir -p "$HOME/.claude/projects/-elsewhere-wt"
  printf '{}\n' >"$HOME/.claude/projects/-elsewhere-wt/$_takeover_sid.jsonl"
  run --separate-stderr run_resume --takeover-line feat/7-a-thing --session-id "$_takeover_sid"
  [ "$status" -eq 1 ]
  [ -z "$output" ]
  [[ $stderr == *"--takeover-line: session $_takeover_sid has no transcript in this worktree's claude sessions"* ]]
}

@test "takeover-line: model and effort come only from rows of the take-over's engine" {
  _takeover_fixture
  jq -nc '{ts: 2, crew_id: "c1", kind: "resume", branch: "feat/7-a-thing", engine: "pi", model: "openrouter/deepseek/deepseek-v4-flash", model_source: "flag", effort: "high", effort_source: "flag"}' >>"$TEST_REPO/.git/crew/events.jsonl"
  jq -nc '{ts: 3, crew_id: "c1", kind: "resume", branch: "feat/7-a-thing", engine: "claude", model: "claude-opus-9", model_source: "header", effort: "max", effort_source: "header"}' >>"$TEST_REPO/.git/crew/events.jsonl"
  run --separate-stderr run_resume --takeover-line feat/7-a-thing --session-id "$_takeover_sid"
  [ "$status" -eq 0 ]
  cmd="$(_takeover_script_cmd "$output")"
  [[ $cmd == *" claude --resume $_takeover_sid --name iris --model sonnet --effort medium "* ]]
}

@test "takeover-line refuses --model, --effort and --agent" {
  _takeover_fixture
  local flag
  for flag in "--model x" "--effort high" "--agent pi"; do
    # shellcheck disable=SC2086
    run --separate-stderr run_resume --takeover-line feat/7-a-thing --session-id "$_takeover_sid" $flag
    [ "$status" -eq 1 ] || { echo "$flag: status $status"; return 1; }
    [ -z "$output" ] || { echo "$flag: stdout $output"; return 1; }
    [[ $stderr == *"does not combine"* ]] || { echo "$flag: $stderr"; return 1; }
  done
}

@test "takeover-line pi: --session-id <sid>, real pi bin from the wrapper's bin= line, PI_CODING_AGENT_DIR, the worker ids, no prompt" {
  _takeover_pi_fixture
  run --separate-stderr run_resume --takeover-line feat/7-a-thing --session-id "$_takeover_sid"
  [ "$status" -eq 0 ]
  [ "$(wc -l <<<"$output")" -eq 1 ]
  cmd="$(_takeover_script_cmd "$output")"
  [[ $cmd == *" PI_CODING_AGENT_DIR="* ]]
  [[ $cmd == *" $REAL_PI  --name iris --model openrouter/deepseek/deepseek-v4-flash --thinking medium --session-id $_takeover_sid "* ]]
  [[ $cmd != *"$BATS_TEST_TMPDIR/pi-bolt"* ]]
  [[ $cmd == *" CREW_WORKER_ID=worker:feat/7-a-thing#s1-99 "* || $cmd == *" CREW_WORKER_ID=worker:feat/7-a-thing\\#s1-99 "* ]]
  [[ $cmd == *" CREW_ID=c1 "* ]]
  [[ $cmd != *"--continue"* ]]
  [[ $cmd != *"Read WORKER_TASK.md"* ]]
  [[ $cmd != *"'"* ]]
}

@test "takeover-line pi: a wrapper without a bin= line is refused" {
  _takeover_pi_fixture
  printf '#!/usr/bin/env bash\nexec /nowhere/bin/pi "$@"\n' >"$STUB_DIR/pi"
  run --separate-stderr run_resume --takeover-line feat/7-a-thing --session-id "$_takeover_sid"
  [ "$status" -eq 1 ]
  [ -z "$output" ]
  [[ $stderr == *"cannot find the real pi binary"* ]]
}

@test "takeover-line pi: a Pi-Bolt-only bin= wrapper with an exec -a pi passthrough takes over" {
  _takeover_pi_fixture
  cat >"$STUB_DIR/pi" <<EOF2
#!/usr/bin/env bash
case "\${1:-}" in
  install|list)
    exec -a pi $REAL_PI "\$@"
    ;;
esac
bin=$BATS_TEST_TMPDIR/pi-bolt/bin/pi-bolt
exec "\$bin" "\$@"
EOF2
  run --separate-stderr run_resume --takeover-line feat/7-a-thing --session-id "$_takeover_sid"
  [ "$status" -eq 0 ]
  [[ "$(_takeover_script_cmd "$output")" == *" $REAL_PI  --name iris "* ]]
}

@test "takeover-line pi: a wrapper naming two stock pi candidates is refused" {
  _takeover_pi_fixture
  mkdir -p "$BATS_TEST_TMPDIR/otherpi/bin"
  printf '#!/usr/bin/env bash\nexit 0\n' >"$BATS_TEST_TMPDIR/otherpi/bin/pi"
  chmod +x "$BATS_TEST_TMPDIR/otherpi/bin/pi"
  cat >"$STUB_DIR/pi" <<EOF2
#!/usr/bin/env bash
bin=$REAL_PI
exec -a pi $BATS_TEST_TMPDIR/otherpi/bin/pi "\$@"
EOF2
  run --separate-stderr run_resume --takeover-line feat/7-a-thing --session-id "$_takeover_sid"
  [ "$status" -eq 1 ]
  [ -z "$output" ]
  [[ $stderr == *"cannot find the real pi binary"* ]]
}

@test "takeover-line pi: a non-script pi is used as is" {
  _takeover_pi_fixture
  cp "$(type -P true)" "$STUB_DIR/pi"
  run --separate-stderr run_resume --takeover-line feat/7-a-thing --session-id "$_takeover_sid"
  [ "$status" -eq 0 ]
  [[ "$(_takeover_script_cmd "$output")" == *" $STUB_DIR/pi  --name "* ]]
}

@test "takeover-line: no side effects" {
  _takeover_fixture
  local before_doc before_leads before_dirs
  before_doc="$(cksum "$WT/WORKER_TASK.md")"
  mkdir -p "$TEST_REPO/.git/crew/leads/feat"
  printf 'claude %s\n' 11111111-1111-4111-8111-111111111111 >"$TEST_REPO/.git/crew/leads/feat/7-a-thing"
  before_leads="$(cksum "$TEST_REPO/.git/crew/leads/feat/7-a-thing")"
  run --separate-stderr run_resume --takeover-line feat/7-a-thing --session-id "$_takeover_sid"
  [ "$status" -eq 0 ]
  [ "$(wc -l <<<"$output")" -eq 1 ]
  [ -f "$output" ]
  [[ $output == "$TEST_REPO/.git/crew/launch/"* ]]
  run ! grep -E '^(new-window|set-option|set-window-option|send-keys)' "$STUB_LOG"
  run ! grep -E '^(status|msg)( |$)' "$STUB_LOG"
  [ "$(cksum "$WT/WORKER_TASK.md")" = "$before_doc" ]
  [ "$(cksum "$TEST_REPO/.git/crew/leads/feat/7-a-thing")" = "$before_leads" ]
  [ ! -e "$TEST_REPO/.git/crew/protocol-dirs" ]
  [ "$(find "$TEST_REPO/.git/crew/leads" -type f | wc -l)" -eq 1 ]
}

@test "takeover-line refuses codex and cursor" {
  local eng
  for eng in codex cursor; do
    _takeover_fixture
    jq -nc --arg e "$eng" '{ts: 2, crew_id: "c1", kind: "dispatch", worker_id: "worker:feat/7-a-thing#s1-99", branch: "feat/7-a-thing", engine: $e, model: "sonnet", effort: "medium"}' >>"$TEST_REPO/.git/crew/events.jsonl"
    run --separate-stderr run_resume --takeover-line feat/7-a-thing --session-id "$_takeover_sid"
    [ "$status" -eq 1 ]
    [ -z "$output" ]
    [[ $stderr == *"no dispatcher record of the engine for feat/7-a-thing"* ]]
    teardown_repo
    setup
  done
}

@test "takeover-line refuses a missing or non-UUID --session-id, and --session-id alone" {
  _takeover_fixture
  run --separate-stderr run_resume --takeover-line feat/7-a-thing --session-id 'not a uuid'
  [ "$status" -eq 1 ]
  [[ $stderr == *"needs --session-id"* ]]
  run --separate-stderr run_resume --takeover-line feat/7-a-thing --session-id not-a-uuid
  [ "$status" -eq 1 ]
  [[ $stderr == *"needs --session-id"* ]]
  run --separate-stderr run_resume --takeover-line feat/7-a-thing --session-id "${_takeover_sid^^}"
  [ "$status" -eq 1 ]
  [[ $stderr == *"needs --session-id"* ]]
  run --separate-stderr run_resume --takeover-line feat/7-a-thing
  [ "$status" -eq 1 ]
  run --separate-stderr run_resume --session-id "$_takeover_sid"
  [ "$status" -eq 1 ]
  [[ $stderr == *"only valid with --takeover-line"* ]]
}

@test "takeover-line refuses --exec, --print, --fresh, --chrome, --rearm-roles, --ignore-budget and extra words" {
  _takeover_fixture
  local flag
  for flag in --exec --print --fresh --chrome --rearm-roles --ignore-budget continue; do
    run --separate-stderr run_resume --takeover-line feat/7-a-thing --session-id "$_takeover_sid" "$flag"
    [ "$status" -eq 1 ] || { echo "$flag: status $status"; return 1; }
    [ -z "$output" ] || { echo "$flag: stdout $output"; return 1; }
    [[ $stderr == *"does not combine"* ]] || { echo "$flag: $stderr"; return 1; }
  done
}

@test "takeover-line works while the worker's pane runs crew sup" {
  _target_restored_fixture
  jq -nc '{ts: 1, crew_id: "c1", kind: "dispatch", worker_id: "worker:feat/7-a-thing#s1-99", branch: "feat/7-a-thing", engine: "claude", model: "sonnet", effort: "medium"}' >>"$TEST_REPO/.git/crew/events.jsonl"
  claude_transcript "$_takeover_sid" 0
  export STUB_SUP_LIVE=/sup/sup.json
  local u=$'\x1f'
  STUB_PANES_A="@4${u}%8${u}$WT${u}crew${u}iris${u}lead${u}feat/7-a-thing${u}4242${u}/sup/sup.json"
  run --separate-stderr run_resume --takeover-line feat/7-a-thing --session-id "$_takeover_sid"
  [ "$status" -eq 0 ]
  [ -f "$output" ]
  run --separate-stderr run_resume '#7' --print
  [ "$status" -eq 1 ]
  [[ $stderr == *"is still alive"* ]]
}

# Headless plain resume (#1990 R1): the newest dispatch row's lane picks the
# lane; crew sup session supplies session.json's shape-checked id.
SUP_ID=cccccccc-3333-4333-8333-cccccccccccc

# _headless_fixture [extra dispatch-row json] — a headless-dispatched claude
# worker in a live pane, whose crew sup session answers from a fixture file.
_headless_fixture() {
  local extra="${1:-}"
  [ -n "$extra" ] || extra='{}'
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  mkdir -p "$TEST_REPO/.git/crew"
  jq -nc --argjson x "$extra" '{ts: 1, crew_id: "c1", kind: "dispatch", branch: "feat/7-a-thing", engine: "claude", model: "sonnet", effort: "medium", lane: "headless"} + $x' >>"$(bus_log)"
  export STUB_SUP_SESSION="$BATS_TEST_TMPDIR/sup-session.json"
  printf '{"dir":"/sup","state":"free"}\n' >"$STUB_SUP_SESSION"
  cd "$WT"
}

# _sup_session <engine> <session_id> — what session.json's shaped fields say.
_sup_session() {
  jq -nc --arg e "$1" --arg s "$2" '{dir: "/sup", state: "free", engine: $e, session_id: $s}' >"$STUB_SUP_SESSION"
}

# _pi_headless — turn the fixture's worker into a pi lead with a transcript for
# <id> in the worktree's own pi session bucket.
_pi_headless() {
  sed -i -e 's/^engine: claude/engine: pi/' -e 's|^model: sonnet|model: openrouter/deepseek/deepseek-v4-flash|' "$WT/WORKER_TASK.md"
  jq -c 'if .kind == "dispatch" then .engine = "pi" else . end' "$(bus_log)" >"$(bus_log).new"
  mv "$(bus_log).new" "$(bus_log)"
  pi_own_transcript "$1"
}

# pi_own_transcript <id> — a pi transcript in the worktree's own session bucket.
pi_own_transcript() {
  local top dir
  top="$(git -C "$WT" rev-parse --show-toplevel)"
  dir="$HOME/.pi/dispatcher-worker/sessions/--$(printf '%s' "${top#/}" | tr '/\\:' '---')--"
  mkdir -p "$dir"
  : >"$dir/2026-01-01T00-00-00-000Z_$1.jsonl"
}

# _headless_line — the launched command; sup_part is everything before the
# engine argv's `--`, engine_part the argv after it.
_headless_line() {
  hl_cmd="$(launch_log | grep '^send-keys' | tail -1)"
  [[ $hl_cmd == *" -- "* ]] || {
    echo "no -- in: $hl_cmd"
    return 1
  }
  sup_part="${hl_cmd%% -- *}"
  engine_part="${hl_cmd#* -- }"
}

# _prompt_file — the prompt file crew sup run is handed.
_prompt_file() {
  local pf
  pf="$(grep -oE -- "--prompt-file [^ ]+" <<<"$sup_part" | cut -d' ' -f2)"
  pf="${pf#\'}"
  printf '%s\n' "${pf%\'}"
}

# _engine_argv_clean — no session selector and no positional prompt after `--`.
_engine_argv_clean() {
  local w
  for w in --resume --session-id --continue continue "Read WORKER_TASK.md" "'"; do
    [[ $engine_part != *"$w"* ]] || {
      echo "engine argv carries '$w': $engine_part"
      return 1
    }
  done
}

@test "headless resume claude: crew sup run on session.json's id, dispatcher settings, deny args, clean engine argv" {
  _headless_fixture
  record_lead "claude $LEAD_ID"
  claude_transcript "$LEAD_ID" 600
  claude_transcript "$SUP_ID" 60
  _sup_session claude "$SUP_ID"
  run --separate-stderr run_resume
  [ "$status" -eq 0 ]
  _headless_line
  [[ $sup_part == *"CREW_WORKER_ID="*" CREW_ID=c1 "* ]]
  [[ $sup_part == *"CLAUDE_CODE_SUBAGENT_EFFORT=low crew sup run --crew 'c1' --worker "* ]]
  [[ $sup_part == *" --engine claude --work "* ]]
  [[ $sup_part == *" --session '$SUP_ID' --resume --prompt-file "* ]]
  [[ $sup_part == *" --policy tool --branch 'feat/7-a-thing' --tmpdir '"*"' --ro-root "* ]]
  [[ $sup_part == *" --launch-mode auto" ]]
  [[ $engine_part == "claude  --name iris --model sonnet --effort medium "* ]]
  [[ $engine_part == *" --settings "* ]]
  [[ $engine_part == *" --setting-sources user --disallowedTools "*".mcp.json"*" --append-system-prompt-file $DISPATCHER_PROTOCOL_DIR/WORKER_PROTOCOL.claude.md --permission-mode auto"* ]]
  _engine_argv_clean
  pf="$(_prompt_file)"
  [ -f "$pf" ]
  grep -q '^Read WORKER_TASK.md and continue it\. .*this session has been resumed' "$pf"
  [ "$(cat "$(lead_rec)")" = "claude $SUP_ID" ]
  grep -qx "sup session --crew c1 worker:feat/7-a-thing" "$STUB_LOG"
  grep -qx "sup session --crew c1 --probe worker:feat/7-a-thing" "$STUB_LOG"
}

# _ri_commit <path>… — commit each path (content "text of <path>") on the
# current branch and print the new commit id.
_ri_commit() {
  local f
  for f in "$@"; do
    mkdir -p "$TEST_REPO/$(dirname "$f")"
    printf 'text of %s\n' "$f" >"$TEST_REPO/$f"
    git -C "$TEST_REPO" --literal-pathspecs add -- "$f"
  done
  git -C "$TEST_REPO" commit -q -m "repo instructions"
  git -C "$TEST_REPO" rev-parse HEAD
}

# _ri_flag_file — the one --append-system-prompt-file path in engine_part.
_ri_flag_file() {
  local f="$engine_part"
  [ "$(grep -o -- '--append-system-prompt-file' <<<"$f" | wc -l)" -eq 1 ] || {
    echo "not exactly one --append-system-prompt-file: $f"
    return 1
  }
  f="${f#*--append-system-prompt-file }"
  f="${f%% *}"
  printf '%s\n' "${f//\'/}"
}

# _ri_resume — plant the lead and run a headless resume; sets engine_part.
_ri_resume() {
  printf 'planted\n' >"$WT/CLAUDE.md"
  record_lead "claude $LEAD_ID"
  claude_transcript "$LEAD_ID" 600
  claude_transcript "$SUP_ID" 60
  _sup_session claude "$SUP_ID"
  : >"$STUB_LOG"
  run --separate-stderr run_resume
  [ "$status" -eq 0 ]
  _headless_line
  ri="$(_ri_flag_file)"
}

# _ri_expect_file <file> <base> <text>… — <file> is the protocol, the separator
# naming <base>, then the given instruction texts, mode 400 in the launch dir.
_ri_expect_file() {
  local f="$1" b="$2" proto="$DISPATCHER_PROTOCOL_DIR/WORKER_PROTOCOL.claude.md" want="" t
  shift 2
  [ "$f" != "$proto" ]
  [[ "$f" == "$TEST_REPO/.git/crew/launch/instructions."* ]]
  [[ "${f##*/instructions.}" =~ ^[0-9a-f]{64}$ ]]
  [ "$(sha256sum <"$f" | cut -d' ' -f1)" = "${f##*/instructions.}" ]
  [ "$(stat -c %a "$f")" = 400 ]
  head -c "$(stat -c %s "$proto")" "$f" | cmp - "$proto"
  printf -v want '\n\n# Repository instructions\n\nRead from the commit this branch was cut from (%s).\n\n' "$b"
  for t in "$@"; do printf -v want '%stext of %s\n\n' "$want" "$t"; done
  [ "$(tail -c +"$(($(stat -c %s "$proto") + 1))" "$f")" = "${want%$'\n\n'}" ]
}

@test "headless resume claude: protocol then the recorded branched_from's instructions in one file, not the worktree's" {
  base="$(_ri_commit CLAUDE.md .claude/CLAUDE.md .claude/rules/b.md .claude/rules/a.md)"
  _headless_fixture "{\"branched_from\":\"$base\"}"
  _ri_resume
  _ri_expect_file "$ri" "$base" CLAUDE.md .claude/CLAUDE.md .claude/rules/a.md .claude/rules/b.md
  [[ "$ri" != "$WT/"* && "$ri" != *"/artifacts/"* ]]
}

# _ri_row <ts> <branched_from> [<repo>] — append a headless dispatch row.
_ri_row() {
  jq -nc --argjson ts "$1" --arg b "$2" --arg r "${3:-}" '{ts: $ts, crew_id: "c1", kind: "dispatch", branch: "feat/7-a-thing", engine: "claude", model: "sonnet", effort: "medium", lane: "headless", branched_from: $b} + (if $r != "" then {repo: $r} else {} end)' >>"$(bus_log)"
}

@test "headless resume claude: the newest create row's branched_from wins over an older one" {
  old="$(_ri_commit CLAUDE.md)"
  printf 'newer\n' >"$TEST_REPO/CLAUDE.md"
  git -C "$TEST_REPO" commit -q -am newer
  new="$(git -C "$TEST_REPO" rev-parse HEAD)"
  _headless_fixture "{\"branched_from\":\"$old\"}"
  _ri_row 2 "$new"
  _ri_resume
  grep -q newer "$ri"
  [[ "$(<"$ri")" == *"($new)"* ]]
}

@test "headless resume claude: a row from another repo for the same branch is ignored" {
  good="$(_ri_commit CLAUDE.md)"
  printf 'evil\n' >"$TEST_REPO/CLAUDE.md"
  git -C "$TEST_REPO" commit -q -am evil
  evil="$(git -C "$TEST_REPO" rev-parse HEAD)"
  _headless_fixture "{\"branched_from\":\"$good\"}"
  _ri_row 2 "$evil" /some/other/repo
  _ri_resume
  _ri_expect_file "$ri" "$good" CLAUDE.md
  ! grep -q evil "$ri"
}

@test "headless resume claude: a reap row does not drop the create row's branched_from" {
  base="$(_ri_commit CLAUDE.md)"
  _headless_fixture "{\"branched_from\":\"$base\"}"
  jq -nc '{ts: 2, crew_id: "c1", kind: "reap", branch: "feat/7-a-thing"}' >>"$(bus_log)"
  _ri_resume
  _ri_expect_file "$ri" "$base" CLAUDE.md
}

@test "headless resume claude: a CLAUDE.md symlink to AGENTS.md includes the AGENTS text; an escaping rules symlink is skipped" {
  printf 'agents text\n' >"$TEST_REPO/AGENTS.md"
  ln -s AGENTS.md "$TEST_REPO/CLAUDE.md"
  mkdir -p "$TEST_REPO/.claude/rules"
  ln -s ../../../x "$TEST_REPO/.claude/rules/esc.md"
  git -C "$TEST_REPO" add AGENTS.md CLAUDE.md .claude/rules/esc.md
  git -C "$TEST_REPO" commit -q -m symlinks
  base="$(git -C "$TEST_REPO" rev-parse HEAD)"
  _headless_fixture "{\"branched_from\":\"$base\"}"
  _ri_resume
  grep -qx 'agents text' "$ri"
  [ "$(grep -c 'agents text' "$ri")" -eq 1 ]
}

@test "headless resume claude: a planted replace ref does not change the file's text" {
  base="$(_ri_commit CLAUDE.md)"
  orig="$(git -C "$TEST_REPO" rev-parse "$base:CLAUDE.md")"
  fake="$(printf 'replaced evil\n' | git -C "$TEST_REPO" hash-object -w --stdin)"
  git -C "$TEST_REPO" replace "$orig" "$fake"
  _headless_fixture "{\"branched_from\":\"$base\"}"
  _ri_resume
  _ri_expect_file "$ri" "$base" CLAUDE.md
  ! grep -q evil "$ri"
}

@test "headless resume claude: a tampered loose blob fails closed: plain protocol path, no instructions file, stderr warning" {
  base="$(_ri_commit CLAUDE.md)"
  orig="$(git -C "$TEST_REPO" rev-parse "$base:CLAUDE.md")"
  fake="$(printf 'tampered evil\n' | git -C "$TEST_REPO" hash-object -w --stdin)"
  o="$TEST_REPO/.git/objects/${orig:0:2}/${orig:2}"
  f="$TEST_REPO/.git/objects/${fake:0:2}/${fake:2}"
  [ -f "$o" ] && [ -f "$f" ]
  chmod u+w "$o"
  cp -f -- "$f" "$o"
  _headless_fixture "{\"branched_from\":\"$base\"}"
  _ri_resume
  [ "$ri" = "$DISPATCHER_PROTOCOL_DIR/WORKER_PROTOCOL.claude.md" ]
  ! compgen -G "$TEST_REPO/.git/crew/launch/instructions.*"
  ! compgen -G "$TEST_REPO/.git/crew/launch/.objs.*"
  [[ "$stderr" == *"blob $orig at CLAUDE.md does not match its id"* ]]
}

@test "headless resume claude: a tampered tree on the path fails closed" {
  base="$(_ri_commit .claude/rules/a.md)"
  _headless_fixture "{\"branched_from\":\"$base\"}"
  orig="$(git -C "$TEST_REPO" rev-parse "$base:.claude/rules")"
  fake="$(git -C "$TEST_REPO" rev-parse "$base:.claude")"
  o="$TEST_REPO/.git/objects/${orig:0:2}/${orig:2}"
  f="$TEST_REPO/.git/objects/${fake:0:2}/${fake:2}"
  [ -f "$o" ] && [ -f "$f" ]
  chmod u+w "$o"
  cp -f -- "$f" "$o"
  _ri_resume
  [ "$ri" = "$DISPATCHER_PROTOCOL_DIR/WORKER_PROTOCOL.claude.md" ]
  [[ "$stderr" == *"tree $orig at .claude/rules does not match its id"* ]]
}

# _ri_old <file> <days> — backdate <file>'s mtime.
_ri_old() { touch -d "$2 days ago" -- "$1"; }

@test "headless resume claude: instruction files older than 30 days are swept unless a session.json names them" {
  base="$(_ri_commit CLAUDE.md)"
  _headless_fixture "{\"branched_from\":\"$base\"}"
  l="$TEST_REPO/.git/crew/launch"
  mkdir -p "$l" "$TEST_REPO/.git/crew/sup/k.1"
  stale="$l/instructions.$(printf 'a%.0s' {1..64})"
  live="$l/instructions.$(printf 'b%.0s' {1..64})"
  fresh="$l/instructions.$(printf 'c%.0s' {1..64})"
  : >"$stale"
  : >"$live"
  : >"$fresh"
  printf '{"argv":["claude","--append-system-prompt-file","%s"]}\n' "$live" >"$TEST_REPO/.git/crew/sup/k.1/session.json"
  mkdir "$l/.objs.OLD" "$l/.objs.NEW"
  : >"$l/.instructions.OLD"
  _ri_old "$stale" 40
  _ri_old "$live" 40
  _ri_old "$l/.objs.OLD" 2
  _ri_old "$l/.instructions.OLD" 2
  _ri_resume
  [ ! -e "$stale" ]
  [ -f "$live" ]
  [ -f "$fresh" ]
  [ ! -e "$l/.objs.OLD" ]
  [ ! -e "$l/.instructions.OLD" ]
  [ -d "$l/.objs.NEW" ]
  [ -f "$ri" ]
}

@test "headless resume claude: the same base reuses the same content-addressed path" {
  base="$(_ri_commit CLAUDE.md)"
  _headless_fixture "{\"branched_from\":\"$base\"}"
  _ri_resume
  first="$ri"
  _ri_resume
  [ "$ri" = "$first" ]
  [ "$(find "$TEST_REPO/.git/crew/launch" -name '*instructions.*' | wc -l)" -eq 1 ]
}

@test "headless resume claude: rule names with pathspec magic load literally" {
  base="$(_ri_commit '.claude/rules/:(top)zz.md' .claude/rules/zz.md '.claude/rules/:!a.md' '.claude/rules/:(glob)*.md')"
  _headless_fixture "{\"branched_from\":\"$base\"}"
  _ri_resume
  _ri_expect_file "$ri" "$base" '.claude/rules/:!a.md' '.claude/rules/:(glob)*.md' '.claude/rules/:(top)zz.md' .claude/rules/zz.md
}

@test "headless resume claude: an exported glob or icase pathspec setting does not drop the rules" {
  base="$(_ri_commit CLAUDE.md .claude/rules/a.md)"
  _headless_fixture "{\"branched_from\":\"$base\"}"
  export GIT_ICASE_PATHSPECS=1 GIT_GLOB_PATHSPECS=1
  _ri_resume
  _ri_expect_file "$ri" "$base" CLAUDE.md .claude/rules/a.md
}

@test "headless resume claude: a reused file removed before its touch is rebuilt 0400 with the full text" {
  base="$(_ri_commit CLAUDE.md)"
  _headless_fixture "{\"branched_from\":\"$base\"}"
  _ri_resume
  real="$(type -P touch)"
  cat >"$STUB_DIR/touch" <<WRAP
#!/bin/bash
for a in "\$@"; do
  case "\$a" in
  */launch/instructions.*) echo "\$a" >>"$BATS_TEST_TMPDIR/touch-fired" && rm -f -- "\$a" ;;
  esac
done
exec $real "\$@"
WRAP
  chmod +x "$STUB_DIR/touch"
  _ri_resume
  [ -s "$BATS_TEST_TMPDIR/touch-fired" ]
  [ -s "$ri" ]
  _ri_expect_file "$ri" "$base" CLAUDE.md
}

@test "headless resume claude: no recorded branched_from notes it on stderr and keeps the protocol path" {
  _headless_fixture
  _ri_resume
  [ "$ri" = "$DISPATCHER_PROTOCOL_DIR/WORKER_PROTOCOL.claude.md" ]
  [[ "$stderr" == *"no recorded branched_from for feat/7-a-thing"* ]]
}

@test "headless resume claude: a base with none of the files keeps the protocol path" {
  base="$(_ri_commit unrelated.txt)"
  _headless_fixture "{\"branched_from\":\"$base\"}"
  _ri_resume
  [ "$ri" = "$DISPATCHER_PROTOCOL_DIR/WORKER_PROTOCOL.claude.md" ]
  ! compgen -G "$TEST_REPO/.git/crew/launch/instructions.*"
}

@test "headless resume pi: -- pi with no --session-id, crew sup run carries the session" {
  _headless_fixture
  _pi_headless "$SUP_ID"
  record_lead "pi $LEAD_ID"
  _sup_session pi "$SUP_ID"
  run --separate-stderr run_resume
  [ "$status" -eq 0 ]
  _headless_line
  [[ $sup_part == *" PI_CODING_AGENT_DIR="*" crew sup run --crew 'c1' "* ]]
  [[ $sup_part == *" --engine pi --work "*" --session '$SUP_ID' --resume --prompt-file "* ]]
  [[ $sup_part != *"--launch-mode"* ]]
  [[ $engine_part == "pi  --name iris --model openrouter/deepseek/deepseek-v4-flash --thinking medium --append-system-prompt "* ]]
  [[ $engine_part != *"--setting-sources"* ]]
  _engine_argv_clean
  grep -q 'Process authority: WORKER_PROTOCOL.md governs' "$(_prompt_file)"
  [ "$(cat "$(lead_rec)")" = "pi $SUP_ID" ]
}

@test "headless resume: session.json's id is ignored when the newest row ran on the pane lane" {
  _headless_fixture
  jq -nc '{ts: 2, crew_id: "c1", kind: "resume", branch: "feat/7-a-thing", engine: "claude", model: "sonnet", effort: "medium", lane: "pane"}' >>"$(bus_log)"
  record_lead "claude $LEAD_ID"
  claude_transcript "$LEAD_ID" 600
  claude_transcript "$SUP_ID" 60
  _sup_session claude "$SUP_ID"
  run --separate-stderr run_resume
  [ "$status" -eq 0 ]
  _headless_line
  [[ $sup_part == *" --session '$LEAD_ID' --resume "* ]]
  [ "$(cat "$(lead_rec)")" = "claude $LEAD_ID" ]
}

@test "headless resume: sup info without a session id or on another engine falls back to the lead record" {
  local info
  for info in '{"dir":"/sup","state":"free","engine":"claude"}' "{\"dir\":\"/sup\",\"state\":\"free\",\"engine\":\"pi\",\"session_id\":\"$SUP_ID\"}" "{\"dir\":\"/sup\",\"state\":\"free\",\"engine\":\"claude\",\"session_id\":\"not-a-uuid\"}"; do
    _headless_fixture
    record_lead "claude $LEAD_ID"
    claude_transcript "$LEAD_ID" 600
    claude_transcript "$SUP_ID" 60
    printf '%s\n' "$info" >"$STUB_SUP_SESSION"
    run --separate-stderr run_resume
    [ "$status" -eq 0 ] || { echo "$info: $stderr"; return 1; }
    _headless_line
    [[ $sup_part == *" --session '$LEAD_ID' --resume "* ]] || { echo "$info: $sup_part"; return 1; }
    [ "$(cat "$(lead_rec)")" = "claude $LEAD_ID" ]
    teardown_repo
    setup
  done
}

@test "headless resume: no transcript for the chosen id starts a fresh session without --resume" {
  _headless_fixture
  record_lead "claude $LEAD_ID"
  _sup_session claude "$SUP_ID"
  run --separate-stderr run_resume
  [ "$status" -eq 0 ]
  [[ $stderr == *"has no transcript — relaunching fresh"* ]]
  _headless_line
  sid="$(grep -oE -- "--session '$UUID_RE'" <<<"$sup_part" | cut -d' ' -f2 | tr -d "'")"
  [ -n "$sid" ]
  [ "$sid" != "$SUP_ID" ]
  [ "$sid" != "$LEAD_ID" ]
  [[ $sup_part != *"--resume"* ]]
  _engine_argv_clean
  grep -q 'Read SPEC.md and PLAN.md' "$(_prompt_file)"
  [ "$(cat "$(lead_rec)")" = "claude $sid" ]
  [ "$(jq -r 'select(.kind == "resume") | .continued' "$(bus_log)")" = false ]
}

@test "headless resume: a held sup.lock or session.lock refuses before any write" {
  local msg before_doc before_lead
  for msg in 'crew: sup session: supervisor running (pid 4242)' 'crew: sup session: session busy'; do
    _headless_fixture
    record_lead "claude $LEAD_ID"
    claude_transcript "$SUP_ID" 60
    _sup_session claude "$SUP_ID"
    before_doc="$(cksum <"$WT/WORKER_TASK.md")"
    before_lead="$(cksum <"$(lead_rec)")"
    STUB_SUP_PROBE_RC=3 STUB_SUP_PROBE_ERR="$msg" run --separate-stderr run_resume
    [ "$status" -eq 1 ] || { echo "$msg: status $status"; return 1; }
    [[ $stderr == *"$msg"* ]]
    [ "$(jq -c 'select(.kind == "resume")' "$(bus_log)" | wc -l)" -eq 0 ]
    [ "$(cksum <"$WT/WORKER_TASK.md")" = "$before_doc" ]
    grep -qx 'worker_id: worker:feat/7-a-thing#s1-99' "$WT/WORKER_TASK.md"
    [ "$(cksum <"$(lead_rec)")" = "$before_lead" ]
    [ ! -e "$TEST_REPO/.git/crew/protocol-dirs" ]
    run ! grep -E '^(send-keys|new-window|set-window-option)' "$STUB_LOG"
    run ! grep -E '^(status|msg) ' "$STUB_LOG"
    STUB_SUP_PROBE_RC=3 STUB_SUP_PROBE_ERR="$msg" run --separate-stderr run_resume --print
    [ "$status" -eq 1 ]
    [[ $stderr == *"$msg"* ]]
    teardown_repo
    setup
  done
}

@test "headless resume: a failing crew sup session read refuses" {
  _headless_fixture
  printf 'not json\n' >"$STUB_SUP_SESSION"
  run --separate-stderr run_resume
  [ "$status" -eq 1 ]
  [[ $stderr == *"crew sup session failed for worker:feat/7-a-thing"* ]]
  [ "$(jq -c 'select(.kind == "resume")' "$(bus_log)" | wc -l)" -eq 0 ]
  run ! grep '^send-keys' "$STUB_LOG"
}

@test "resume row carries lane and effort: headless and pane" {
  _headless_fixture
  record_lead "claude $LEAD_ID"
  claude_transcript "$SUP_ID" 60
  _sup_session claude "$SUP_ID"
  run --separate-stderr run_resume
  [ "$status" -eq 0 ]
  row="$(jq -c 'select(.kind == "resume")' "$(bus_log)" | tail -1)"
  [ "$(jq -r .lane <<<"$row")" = headless ]
  [ "$(jq -r .effort <<<"$row")" = medium ]
  [ "$(jq -r .engine_session <<<"$row")" = "$SUP_ID" ]
  teardown_repo
  setup
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  : >"$STUB_LOG"
  run --separate-stderr run_resume --effort high
  [ "$status" -eq 0 ]
  row="$(jq -c 'select(.kind == "resume")' "$(bus_log)" | tail -1)"
  [ "$(jq -r .lane <<<"$row")" = pane ]
  [ "$(jq -r .effort <<<"$row")" = high ]
  run ! grep '^sup session' "$STUB_LOG"
}

@test "headless resume: a plain resume after a pane-lane resume row goes back to headless" {
  _headless_fixture
  jq -nc '{ts: 2, crew_id: "c1", kind: "resume", branch: "feat/7-a-thing", engine: "claude", model: "sonnet", effort: "medium", lane: "pane"}' >>"$(bus_log)"
  record_lead "claude $LEAD_ID"
  claude_transcript "$LEAD_ID" 600
  run --separate-stderr run_resume
  [ "$status" -eq 0 ]
  _headless_line
  [[ $sup_part == *" crew sup run "* ]]
  [ "$(jq -r 'select(.kind == "resume") | .lane' "$(bus_log)" | tail -1)" = headless ]
}

@test "headless resume: --agent codex resumes on the pane lane with a note" {
  _headless_fixture
  DISPATCH_PROFILE=work run --separate-stderr run_resume --agent codex --model gpt-5.6-terra
  [ "$status" -eq 0 ]
  [[ $stderr == *"dispatch resume: codex has no headless lane — resuming on the pane lane"* ]]
  line="$(launch_log | grep '^send-keys' | tail -1)"
  [[ $line == *" codex "*"--profile worker"* ]]
  [[ $line != *"crew sup run"* ]]
  run ! grep '^sup session' "$STUB_LOG"
  [ "$(jq -r 'select(.kind == "resume") | .lane' "$(bus_log)" | tail -1)" = pane ]
}

@test "headless resume: --chrome is refused before any side effect" {
  _headless_fixture
  run --separate-stderr run_resume --chrome
  [ "$status" -eq 1 ]
  [[ $stderr == *"--chrome is not with a headless worker — pass --pane to resume it on the pane lane"* ]]
  [ "$(jq -c 'select(.kind == "resume")' "$(bus_log)" | wc -l)" -eq 0 ]
  run ! grep -E '^(send-keys|new-window|sup session)' "$STUB_LOG"
}

@test "headless resume: a carried advisor is dropped with a note" {
  _headless_fixture '{"advisor": "opus"}'
  record_lead "claude $LEAD_ID"
  claude_transcript "$LEAD_ID" 600
  run --separate-stderr run_resume
  [ "$status" -eq 0 ]
  [[ $stderr == *"dropping --advisor 'opus' — the lead resumes headless"* ]]
  _headless_line
  [[ $engine_part != *"--advisor"* ]]
  [ "$(jq -r 'select(.kind == "resume") | .advisor // "none"' "$(bus_log)")" = none ]
}

@test "headless resume re-arms the stall watchdog with --sup" {
  _headless_fixture
  record_lead "claude $LEAD_ID"
  claude_transcript "$LEAD_ID" 600
  run --separate-stderr run_resume
  [ "$status" -eq 0 ]
  wait_for_log 'stall-watch worker:feat/7-a-thing#s[0-9]+-[0-9]+ --pane %8 --engine claude --sup$'
}

@test "headless resume --print reports lane: headless, a pane worker lane: pane" {
  _headless_fixture
  record_lead "claude $LEAD_ID"
  claude_transcript "$SUP_ID" 60
  _sup_session claude "$SUP_ID"
  run --separate-stderr run_resume --print
  [ "$status" -eq 0 ]
  [[ $output == *$'\nlane: headless'* ]]
  [[ $output == *"lead_session: $SUP_ID"* ]]
  [ "$(cat "$(lead_rec)")" = "claude $LEAD_ID" ]
  run ! grep '^send-keys' "$STUB_LOG"
  teardown_repo
  setup
  setup_worker_wt
  cd "$WT"
  run --separate-stderr run_resume --print
  [ "$status" -eq 0 ]
  [[ $output == *$'\nlane: pane'* ]]
}

# dispatch resume --pane (#1990 R2): drain the supervisor, then the pane L9
# line under the session lock.

# _sup_state <state> [session_id] — the supervisor state crew sup session reports,
# with a sup dir under the test's tmpdir.
_sup_state() {
  jq -nc --arg d "$BATS_TEST_TMPDIR/supdir" --arg st "$1" --arg s "${2:-}" \
    '{dir: $d, state: $st} + (if $s == "" then {} else {engine: "claude", session_id: $s} end)' >"$STUB_SUP_SESSION"
}

# _launch_script — the script the last send-keys typed into the pane.
_launch_script() {
  local p
  p="$(grep '^send-keys' "$STUB_LOG" | tail -1 | grep -oE "bash '[^']+'" | cut -d"'" -f2)"
  [ -f "$p" ] || {
    echo "no launch script in: $(grep '^send-keys' "$STUB_LOG")"
    return 1
  }
  printf '%s\n' "$p"
}

# _log_line <pattern> — the first STUB_LOG line number matching <pattern>.
_log_line() { grep -nE -- "$1" "$STUB_LOG" | head -1 | cut -d: -f1; }

@test "resume --pane drains a running supervisor, then launches the locked pane line" {
  _headless_fixture
  record_lead "claude $LEAD_ID"
  claude_transcript "$SUP_ID" 60
  _sup_state running "$SUP_ID"
  run --separate-stderr run_resume --pane
  [ "$status" -eq 0 ]
  local read stop ensure sent
  read="$(_log_line '^sup session --crew c1 worker:feat/7-a-thing$')"
  stop="$(_log_line '^sup stop --crew c1 --drain worker:feat/7-a-thing$')"
  ensure="$(_log_line '^sup session --crew c1 --probe --ensure worker:feat/7-a-thing$')"
  sent="$(_log_line '^send-keys ')"
  [ -n "$read" ] && [ -n "$stop" ] && [ -n "$ensure" ] && [ -n "$sent" ]
  [ "$read" -lt "$stop" ] && [ "$stop" -lt "$ensure" ] && [ "$ensure" -lt "$sent" ]
  script="$(_launch_script)"
  grep -qE -- "-n -E 75 9; \}; then\$" "$script"
  grep -qF "l=$BATS_TEST_TMPDIR/supdir/session.lock" "$script"
  grep -qxF 'exec 9>&-' "$script"
  [[ "$(tail -1 "$script")" == "exec env "*" claude --resume $SUP_ID --name iris --model sonnet --effort medium "*"'Read WORKER_TASK.md and continue it."* ]]
  run ! grep -q 'crew sup run' "$script"
  run ! grep -q -- '--setting-sources' "$script"
  row="$(jq -c 'select(.kind == "resume")' "$(bus_log)" | tail -1)"
  [ "$(jq -r .lane <<<"$row")" = pane ]
  [ "$(jq -r .engine_session <<<"$row")" = "$SUP_ID" ]
  [ "$(cat "$(lead_rec)")" = "claude $SUP_ID" ]
  grep -qF "@remux_relaunch $(_remux_stamp_line "$WT" --pane)" "$STUB_LOG"
  wait_for_log 'stall-watch worker:feat/7-a-thing#s[0-9]+-[0-9]+ --pane %8 --engine claude$'
  run ! grep -q -- 'stall-watch .*--sup' "$STUB_LOG"
}

@test "resume --pane refuses an open take-over and a stopping supervisor without stopping anything" {
  local st want
  for st in takeover stopping; do
    _headless_fixture
    record_lead "claude $LEAD_ID"
    _sup_state "$st" "$SUP_ID"
    run --separate-stderr run_resume --pane
    [ "$status" -eq 1 ] || { echo "$st: status $status"; return 1; }
    want="supervisor stopping — retry once it has exited"
    [ "$st" = stopping ] || want="takeover open on worker:feat/7-a-thing — close the take-over window first"
    [[ $stderr == *"$want"* ]] || { echo "$st: $stderr"; return 1; }
    run ! grep -qE '^sup stop|--ensure' "$STUB_LOG"
    run ! grep -qE '^(send-keys|new-window) ' "$STUB_LOG"
    [ "$(jq -c 'select(.kind == "resume")' "$(bus_log)" | wc -l)" -eq 0 ]
    teardown_repo
    setup
    : >"$STUB_LOG"
  done
}

@test "resume --pane: a failed drain refuses and launches nothing" {
  _headless_fixture
  record_lead "claude $LEAD_ID"
  _sup_state running "$SUP_ID"
  STUB_SUP_STOP_RC=1 run --separate-stderr run_resume --pane
  [ "$status" -eq 1 ]
  [[ $stderr == *"crew sup stop --drain failed for worker:feat/7-a-thing"* ]]
  run ! grep -q -- '--ensure' "$STUB_LOG"
  run ! grep -qE '^(send-keys|new-window) ' "$STUB_LOG"
  [ "$(jq -c 'select(.kind == "resume")' "$(bus_log)" | wc -l)" -eq 0 ]
}

@test "resume --pane: a lock still held after the drain refuses before any write" {
  _headless_fixture
  record_lead "claude $LEAD_ID"
  claude_transcript "$SUP_ID" 60
  _sup_state running "$SUP_ID"
  before_doc="$(cksum <"$WT/WORKER_TASK.md")"
  before_lead="$(cksum <"$(lead_rec)")"
  STUB_SUP_PROBE_RC=3 STUB_SUP_PROBE_ERR='crew: sup session: session busy' run --separate-stderr run_resume --pane
  [ "$status" -eq 1 ]
  [[ $stderr == *"session busy"* ]]
  grep -q '^sup stop --crew c1 --drain worker:feat/7-a-thing$' "$STUB_LOG"
  [ "$(jq -c 'select(.kind == "resume")' "$(bus_log)" | wc -l)" -eq 0 ]
  [ "$(cksum <"$WT/WORKER_TASK.md")" = "$before_doc" ]
  [ "$(cksum <"$(lead_rec)")" = "$before_lead" ]
  [ ! -e "$TEST_REPO/.git/crew/protocol-dirs" ]
  run ! grep -qE '^(send-keys|new-window|set-window-option) ' "$STUB_LOG"
  run ! grep -qE '^(status|msg) ' "$STUB_LOG"
}

@test "resume --pane with no live supervisor skips the drain and ensures the lock before launching" {
  local st
  for st in none free; do
    _headless_fixture
    record_lead "claude $LEAD_ID"
    claude_transcript "$LEAD_ID" 600
    _sup_state "$st"
    run --separate-stderr run_resume --pane
    [ "$status" -eq 0 ] || { echo "$st: $stderr"; return 1; }
    run ! grep -q '^sup stop' "$STUB_LOG"
    [ "$(_log_line '^sup session --crew c1 --probe --ensure worker:feat/7-a-thing$')" -lt "$(_log_line '^send-keys ')" ]
    [[ "$(tail -1 "$(_launch_script)")" == *" claude --resume $LEAD_ID "* ]]
    teardown_repo
    setup
    : >"$STUB_LOG"
  done
}

@test "resume --pane refuses a worker dispatched on the pane lane" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  seed_dispatch_row feat/7-a-thing iris "$(uname -n)"
  cd "$WT"
  run --separate-stderr run_resume --pane
  [ "$status" -eq 1 ]
  [[ $stderr == *"--pane is for a headless worker; feat/7-a-thing was dispatched on the pane lane — run dispatch resume without --pane"* ]]
  run ! grep -qE '^sup (session|stop)' "$STUB_LOG"
  run ! grep -q '^send-keys ' "$STUB_LOG"
}

@test "resume --pane refuses --takeover-line and --rearm-roles" {
  _headless_fixture
  run --separate-stderr run_resume --takeover-line feat/7-a-thing --session-id "$_takeover_sid" --pane
  [ "$status" -eq 1 ]
  [[ $stderr == *"does not combine with"*"--pane"* ]]
  run --separate-stderr run_resume --rearm-roles --pane
  [ "$status" -eq 1 ]
  [[ $stderr == *"usage: dispatch resume"* ]]
  run ! grep -qE '^sup (session|stop)' "$STUB_LOG"
}

@test "resume --pane --print reports lane: pane and neither drains nor ensures" {
  _headless_fixture
  record_lead "claude $LEAD_ID"
  claude_transcript "$SUP_ID" 60
  _sup_state running "$SUP_ID"
  run --separate-stderr run_resume --pane --print
  [ "$status" -eq 0 ]
  [[ $output == *$'\nlane: pane'* ]]
  [[ $output == *"lead_session: $SUP_ID"* ]]
  grep -q '^sup session --crew c1 worker:feat/7-a-thing$' "$STUB_LOG"
  run ! grep -qE '^sup stop|--probe' "$STUB_LOG"
  [ "$(cat "$(lead_rec)")" = "claude $LEAD_ID" ]
}

@test "resume --pane then a plain resume: the pane row sends it back to headless on the lead record's id" {
  _headless_fixture
  record_lead "claude $LEAD_ID"
  claude_transcript "$SUP_ID" 60
  _sup_state free "$SUP_ID"
  run --separate-stderr run_resume --pane
  [ "$status" -eq 0 ]
  [ "$(jq -r 'select(.kind == "resume") | .lane' "$(bus_log)")" = pane ]
  [ "$(cat "$(lead_rec)")" = "claude $SUP_ID" ]
  # session.json still names an older id; the pane run's record wins.
  _sup_state free "$LEAD_ID"
  claude_transcript "$LEAD_ID" 600
  : >"$STUB_LOG"
  run --separate-stderr run_resume
  [ "$status" -eq 0 ]
  _headless_line
  [[ $sup_part == *" crew sup run "*" --session '$SUP_ID' --resume "* ]]
  [ "$(jq -r 'select(.kind == "resume") | .lane' "$(bus_log)" | tail -1)" = headless ]
}

@test "headless resume: a header engine that differs from the dispatcher's record is refused before any write" {
  _headless_fixture
  record_lead "claude $LEAD_ID"
  claude_transcript "$LEAD_ID" 600
  sed -i 's/^engine: claude/engine: codex/' "$WT/WORKER_TASK.md"
  before_doc="$(cksum <"$WT/WORKER_TASK.md")"
  run --separate-stderr run_resume
  [ "$status" -eq 1 ]
  [[ $stderr == *"dispatch resume: WORKER_TASK.md says engine codex but the dispatcher's record says claude — refusing; pass --agent to change engines"* ]]
  [ "$(jq -c 'select(.kind == "resume")' "$(bus_log)" | wc -l)" -eq 0 ]
  [ "$(cksum <"$WT/WORKER_TASK.md")" = "$before_doc" ]
  [ "$(cat "$(lead_rec)")" = "claude $LEAD_ID" ]
  [ ! -e "$TEST_REPO/.git/crew/protocol-dirs" ]
  run ! grep -E '^(send-keys|new-window|set-window-option|sup )' "$STUB_LOG"
  # The newest resume row is the record: a lead last resumed on pi checks against pi.
  jq -nc '{ts: 2, crew_id: "c1", kind: "resume", branch: "feat/7-a-thing", engine: "pi", lane: "headless"}' >>"$(bus_log)"
  sed -i 's/^engine: codex/engine: claude/' "$WT/WORKER_TASK.md"
  run --separate-stderr run_resume
  [ "$status" -eq 1 ]
  [[ $stderr == *"says engine claude but the dispatcher's record says pi"* ]]
}

@test "headless resume: an explicit --agent codex still resumes on the pane lane over an edited header" {
  _headless_fixture
  sed -i 's/^engine: claude/engine: codex/' "$WT/WORKER_TASK.md"
  DISPATCH_PROFILE=work run --separate-stderr run_resume --agent codex --model gpt-5.6-terra
  [ "$status" -eq 0 ]
  [[ $stderr == *"dispatch resume: codex has no headless lane — resuming on the pane lane"* ]]
  [[ $stderr != *"refusing; pass --agent"* ]]
  line="$(launch_log | grep '^send-keys' | tail -1)"
  [[ $line == *" codex "*"--profile worker"* ]]
  [ "$(jq -r 'select(.kind == "resume") | .lane' "$(bus_log)" | tail -1)" = pane ]
}

@test "resume row records model_source and effort_source; a header edit never reaches the take-over line" {
  _headless_fixture
  record_lead "claude $LEAD_ID"
  claude_transcript "$LEAD_ID" 600
  sed -i -e 's/^model: .*/model: opus/' -e 's/^effort: .*/effort: high/' "$WT/WORKER_TASK.md"
  run --separate-stderr run_resume
  [ "$status" -eq 0 ]
  row="$(jq -c 'select(.kind == "resume")' "$(bus_log)" | tail -1)"
  jq -e '.model == "opus" and .model_source == "header" and .effort == "high" and .effort_source == "header"' <<<"$row"
  claude_transcript "$_takeover_sid" 0
  run --separate-stderr run_resume --takeover-line feat/7-a-thing --session-id "$_takeover_sid"
  [ "$status" -eq 0 ]
  cmd="$(_takeover_script_cmd "$output")"
  [[ $cmd == *"--model sonnet --effort medium "* ]]
}

@test "resume row: --effort records effort_source flag, and the take-over line takes that effort" {
  _headless_fixture
  record_lead "claude $LEAD_ID"
  claude_transcript "$LEAD_ID" 600
  run --separate-stderr run_resume --effort high
  [ "$status" -eq 0 ]
  row="$(jq -c 'select(.kind == "resume")' "$(bus_log)" | tail -1)"
  jq -e '.model_source == "header" and .effort == "high" and .effort_source == "flag"' <<<"$row"
  claude_transcript "$_takeover_sid" 0
  run --separate-stderr run_resume --takeover-line feat/7-a-thing --session-id "$_takeover_sid"
  [ "$status" -eq 0 ]
  cmd="$(_takeover_script_cmd "$output")"
  [[ $cmd == *"--model sonnet --effort high "* ]]
}

@test "headless resume: a session.json id with a transcript only in another worktree's bucket falls back to the lead record" {
  _headless_fixture
  record_lead "claude $LEAD_ID"
  claude_transcript "$LEAD_ID" 600
  mkdir -p "$HOME/.claude/projects/-elsewhere-wt"
  printf '{}\n' >"$HOME/.claude/projects/-elsewhere-wt/$SUP_ID.jsonl"
  _sup_session claude "$SUP_ID"
  run --separate-stderr run_resume
  [ "$status" -eq 0 ]
  _headless_line
  [[ $sup_part == *" --session '$LEAD_ID' --resume "* ]]
  [ "$(cat "$(lead_rec)")" = "claude $LEAD_ID" ]
}

@test "headless resume pi: a session.json id with a transcript only in another worktree's bucket falls back to the lead record" {
  _headless_fixture
  _pi_headless "$LEAD_ID"
  record_lead "pi $LEAD_ID"
  mkdir -p "$HOME/.pi/dispatcher-worker/sessions/--elsewhere-wt--"
  : >"$HOME/.pi/dispatcher-worker/sessions/--elsewhere-wt--/2026-01-01T00-00-00-000Z_$SUP_ID.jsonl"
  _sup_session pi "$SUP_ID"
  run --separate-stderr run_resume
  [ "$status" -eq 0 ]
  _headless_line
  [[ $sup_part == *" --session '$LEAD_ID' --resume "* ]]
  [ "$(cat "$(lead_rec)")" = "pi $LEAD_ID" ]
}

@test "resume --pane: a refusal after the drain prints the rerun line" {
  _headless_fixture
  stub_tmux_with_pane_at_wt '@4' '%8' iris claude
  record_lead "claude $LEAD_ID"
  claude_transcript "$SUP_ID" 60
  _sup_state running "$SUP_ID"
  run --separate-stderr run_resume --pane
  [ "$status" -eq 1 ]
  grep -q '^sup stop --crew c1 --drain worker:feat/7-a-thing$' "$STUB_LOG"
  [[ $stderr == *"a worker session is already alive there"* ]]
  [[ $stderr == *"dispatch resume --pane: the supervisor was drained but nothing was relaunched — rerun: dispatch resume feat/7-a-thing --pane"* ]]
  run ! grep -q '^send-keys ' "$STUB_LOG"
}

@test "resume --pane: a launch after the drain prints no rerun line, and no drain prints none" {
  _headless_fixture
  record_lead "claude $LEAD_ID"
  claude_transcript "$SUP_ID" 60
  _sup_state running "$SUP_ID"
  run --separate-stderr run_resume --pane
  [ "$status" -eq 0 ]
  [[ $stderr != *"rerun: dispatch resume"* ]]
  teardown_repo
  setup
  _headless_fixture
  stub_tmux_with_pane_at_wt '@4' '%8' iris claude
  record_lead "claude $LEAD_ID"
  _sup_state free "$SUP_ID"
  run --separate-stderr run_resume --pane
  [ "$status" -eq 1 ]
  [[ $stderr != *"rerun: dispatch resume"* ]]
}

@test "resume --pane: a bad protocol-dirs record refuses before the drain" {
  _headless_fixture
  record_lead "claude $LEAD_ID"
  _sup_state running "$SUP_ID"
  mkdir -p "$TEST_REPO/.git/crew"
  ln -s "$BATS_TEST_TMPDIR/elsewhere" "$TEST_REPO/.git/crew/protocol-dirs"
  run --separate-stderr run_resume --pane
  [ "$status" -eq 1 ]
  [[ $stderr == *"is a symlink or the wrong type — refusing to write the protocol-dirs record"* ]]
  run ! grep -qE '^sup stop|--ensure' "$STUB_LOG"
  run ! grep -q '^send-keys ' "$STUB_LOG"
}

@test "resume --pane --exec: a pane away from the worktree refuses before the drain" {
  _headless_fixture
  _exec_engine_stub
  record_lead "claude $LEAD_ID"
  _sup_state running "$SUP_ID"
  TMUX_PANE=%5 STUB_PANE_PID=1 run --separate-stderr run_resume --exec --pane
  [ "$status" -eq 1 ]
  [[ $stderr == *"--exec runs in the worker's own lead pane at $WT"* ]]
  [[ $stderr != *"rerun: dispatch resume"* ]]
  run ! grep -qE '^sup stop|--ensure' "$STUB_LOG"
}

# stub_tmux_exec_beside_sup — the caller's pane %8 is a plain shell at $WT; %20
# at $WT runs the live supervisor (crew, stamped /sup/sup.json) until the crew
# stub has logged `sup stop`.
stub_tmux_exec_beside_sup() {
  export STUB_SUP_LIVE=/sup/sup.json
  cat >"$STUB_DIR/tmux" <<EOF
#!/usr/bin/env bash
printf '%s\n' "\$*" >>"\$STUB_LOG"
case "\$1" in
list-panes)
  [ "\$2" = -a ] || exit 0
  printf '%s\x1f%s\x1f%s\x1f%s\x1f%s\x1f%s\x1f%s\x1f%s\x1f%s\n' '@4' '%8' '$WT' 'bash' '' '' '' '1' ''
  grep -q '^sup stop' "\$STUB_LOG" ||
    printf '%s\x1f%s\x1f%s\x1f%s\x1f%s\x1f%s\x1f%s\x1f%s\x1f%s\n' '@5' '%20' '$WT' 'crew' 'iris' 'lead' 'feat/7-a-thing' '4242' '/sup/sup.json'
  ;;
display-message)
  case "\$*" in
  *'#{pane_pid}'*) printf '%s\n' "\${STUB_PANE_PID:-}" ;;
  *'#{pid}:#{start_time}'*) printf '%s\n' "\${STUB_TMUX_SERVER-4321:8765}" ;;
  *) printf '%s\n' '80 24 on' ;;
  esac
  ;;
esac
exit 0
EOF
  chmod +x "$STUB_DIR/tmux"
}

@test "resume --pane --exec: the draining supervisor's own pane is no rival" {
  _headless_fixture
  stub_tmux_exec_beside_sup
  _exec_engine_stub
  record_lead "claude $LEAD_ID"
  claude_transcript "$SUP_ID" 60
  _sup_state running "$SUP_ID"
  # The real `crew sup session --ensure` makes the lock the exec'd script takes.
  mkdir -p "$BATS_TEST_TMPDIR/supdir"
  : >"$BATS_TEST_TMPDIR/supdir/session.lock"
  TMUX_PANE=%8 STUB_PANE_PID=1 run --separate-stderr run_resume --exec --pane
  [ "$status" -eq 0 ]
  grep -q '^sup stop --crew c1 --drain worker:feat/7-a-thing$' "$STUB_LOG"
  grep -q "^engine: .*--resume $SUP_ID --name iris " "$STUB_LOG"
}

@test "agy: resume launches fresh with reorient note and records -" {
  setup_worker_wt
  sed -i -e 's/^engine: claude/engine: agy/' -e 's/^model: sonnet/model: gemini-4-neon-medium/' "$WT/WORKER_TASK.md"
  record_lead "agy -"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  cd "$WT"
  DISPATCH_PROFILE=personal DISPATCH_ENGINES="agy" run --separate-stderr run_resume
  [ "$status" -eq 0 ] || { echo "status=$status stderr=$stderr" >&2; false; }

  cat >"$STUB_DIR/agy" <<'EOF'
#!/usr/bin/env bash
printf '%s\0' "$@" >"$STUB_DIR/engine_argv"
exit 0
EOF
  chmod +x "$STUB_DIR/agy"
  local hit lineno launch cmd arg wt_real
  local -a argv=()
  hit="$(grep -n 'send-keys' <(launch_log) | grep -F 'agy --dangerously-skip-permissions')"
  [ -n "$hit" ]
  [ "$(printf '%s\n' "$hit" | wc -l)" -eq 1 ]
  lineno="${hit%%:*}"
  launch="$(sed -n "${lineno}p" "$STUB_LOG")"
  cmd="${launch#send-keys -t %8 }"
  cmd="${cmd% Enter}"
  bash -c "$cmd"
  while IFS= read -r -d '' arg; do
    argv+=("$arg")
  done <"$STUB_DIR/engine_argv"
  wt_real="$(realpath -e -- "$WT")"
  [ "${argv[0]}" = "--dangerously-skip-permissions" ]
  [ "${argv[1]}" = "--model" ]
  [ "${argv[2]}" = "gemini-4-neon-medium" ]
  [ "${argv[3]}" = "--settings" ]
  jq -e --arg wt "$WT" --arg real "$wt_real" \
    '.trustedWorkspaces | index($wt) != null and index($real) != null' <<<"${argv[4]}"
  [ "${argv[5]}" = "-i" ]
  [[ "${argv[6]}" == *"Read SPEC.md and PLAN.md"* ]]
  [ "$(jq -r 'select(.kind == "resume") | .continued' "$(bus_log)" | tail -1)" = false ]
  [ "$(cat "$(lead_rec)")" = "agy -" ]
}

@test "protocol: resume keeps recorded light from dispatch bus row even when WORKER_TASK.md was edited to full" {
  setup_worker_wt 'protocol: full'
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  mkdir -p "$TEST_REPO/.git/crew"
  jq -nc '{ts: 1, crew_id: "c1", kind: "dispatch", branch: "feat/7-a-thing", engine: "claude", model: "sonnet", effort: "medium", protocol: "light"}' >>"$(bus_log)"
  cd "$WT"
  run --separate-stderr run_resume
  [ "$status" -eq 0 ]
  grep -q -- "--append-system-prompt-file $DISPATCHER_PROTOCOL_DIR/WORKER_PROTOCOL_LIGHT.claude.md" <(launch_log)
  run ! grep -q -- "WORKER_PROTOCOL\.claude\.md" <(launch_log)
  grep -qx 'protocol: light' "$WT/WORKER_TASK.md"
  run ! grep -qx 'protocol: full' "$WT/WORKER_TASK.md"
  [ "$(jq -r 'select(.kind == "resume") | .protocol' "$(bus_log)" | tail -1)" = light ]
}

@test "protocol: resume ignores worker-tampered protocol: light in WORKER_TASK.md when dispatch row recorded full" {
  setup_worker_wt 'protocol: light'
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  mkdir -p "$TEST_REPO/.git/crew"
  jq -nc '{ts: 1, crew_id: "c1", kind: "dispatch", branch: "feat/7-a-thing", engine: "claude", model: "sonnet", effort: "medium", protocol: "full"}' >>"$(bus_log)"
  cd "$WT"
  run --separate-stderr run_resume
  [ "$status" -eq 0 ]
  grep -q -- "--append-system-prompt-file $DISPATCHER_PROTOCOL_DIR/WORKER_PROTOCOL.claude.md" <(launch_log)
  run ! grep -q -- "WORKER_PROTOCOL_LIGHT\.claude\.md" <(launch_log)
  grep -qx 'protocol: full' "$WT/WORKER_TASK.md"
  [ "$(jq -r 'select(.kind == "resume") | .protocol' "$(bus_log)" | tail -1)" = full ]
}

@test "protocol: resume ignores worker-tampered protocol: light in WORKER_TASK.md when pre-change dispatch row omitted protocol" {
  setup_worker_wt 'protocol: light'
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  mkdir -p "$TEST_REPO/.git/crew"
  jq -nc '{ts: 1, crew_id: "c1", kind: "dispatch", branch: "feat/7-a-thing", engine: "claude", model: "sonnet", effort: "medium"}' >>"$(bus_log)"
  cd "$WT"
  run --separate-stderr run_resume
  [ "$status" -eq 0 ]
  grep -q -- "--append-system-prompt-file $DISPATCHER_PROTOCOL_DIR/WORKER_PROTOCOL.claude.md" <(launch_log)
  run ! grep -q -- "WORKER_PROTOCOL_LIGHT\.claude\.md" <(launch_log)
  grep -qx 'protocol: full' "$WT/WORKER_TASK.md"
  [ "$(jq -r 'select(.kind == "resume") | .protocol' "$(bus_log)" | tail -1)" = full ]
}

@test "protocol: resume falls back to trusted tasks/<branch> protocol: light when bus omits protocol" {
  setup_worker_wt 'protocol: full'
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  mkdir -p "$TEST_REPO/.git/crew/tasks/feat"
  jq -nc '{ts: 1, crew_id: "c1", kind: "dispatch", branch: "feat/7-a-thing", engine: "claude", model: "sonnet", effort: "medium"}' >>"$(bus_log)"
  printf 'tier: standard\nprotocol: light\n\n## Task\n\nbody\n' >"$TEST_REPO/.git/crew/tasks/feat/7-a-thing"
  cd "$WT"
  run --separate-stderr run_resume
  [ "$status" -eq 0 ]
  grep -q -- "--append-system-prompt-file $DISPATCHER_PROTOCOL_DIR/WORKER_PROTOCOL_LIGHT.claude.md" <(launch_log)
  run ! grep -q -- "WORKER_PROTOCOL\.claude\.md" <(launch_log)
  grep -qx 'protocol: light' "$WT/WORKER_TASK.md"
  [ "$(jq -r 'select(.kind == "resume") | .protocol' "$(bus_log)" | tail -1)" = light ]
}

@test "protocol: resume ignores protocol: light inside ## Task body when bus and tasks/<branch> header omit protocol" {
  setup_worker_wt
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  mkdir -p "$TEST_REPO/.git/crew/tasks/feat"
  jq -nc '{ts: 1, crew_id: "c1", kind: "dispatch", branch: "feat/7-a-thing", engine: "claude", model: "sonnet", effort: "medium"}' >>"$(bus_log)"
  printf 'tier: standard\nengine: claude\nmodel: sonnet\neffort: medium\n\n## Task\n\nprotocol: light\n' >"$TEST_REPO/.git/crew/tasks/feat/7-a-thing"
  printf 'protocol: light\n' >>"$WT/WORKER_TASK.md"
  cd "$WT"
  run --separate-stderr run_resume
  [ "$status" -eq 0 ]
  grep -q -- "--append-system-prompt-file $DISPATCHER_PROTOCOL_DIR/WORKER_PROTOCOL.claude.md" <(launch_log)
  run ! grep -q -- "WORKER_PROTOCOL_LIGHT\.claude\.md" <(launch_log)
  [ "$(jq -r 'select(.kind == "resume") | .protocol' "$(bus_log)" | tail -1)" = full ]
}

@test "protocol: --protocol full overrides light and --protocol light overrides full" {
  setup_worker_wt 'protocol: light'
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  mkdir -p "$TEST_REPO/.git/crew"
  jq -nc '{ts: 1, crew_id: "c1", kind: "dispatch", branch: "feat/7-a-thing", engine: "claude", model: "sonnet", effort: "medium", protocol: "light"}' >>"$(bus_log)"
  cd "$WT"
  run --separate-stderr run_resume --protocol full
  [ "$status" -eq 0 ]
  grep -q -- "--append-system-prompt-file $DISPATCHER_PROTOCOL_DIR/WORKER_PROTOCOL.claude.md" <(launch_log)
  run ! grep -q -- "WORKER_PROTOCOL_LIGHT\.claude\.md" <(launch_log)
  grep -qx 'protocol: full' "$WT/WORKER_TASK.md"
  run ! grep -qx 'protocol: light' "$WT/WORKER_TASK.md"
  [ "$(jq -r 'select(.kind == "resume") | .protocol' "$(bus_log)" | tail -1)" = full ]

  : >"$STUB_LOG"
  run --separate-stderr run_resume --protocol light
  [ "$status" -eq 0 ]
  grep -q -- "--append-system-prompt-file $DISPATCHER_PROTOCOL_DIR/WORKER_PROTOCOL_LIGHT.claude.md" <(launch_log)
  run ! grep -q -- "WORKER_PROTOCOL\.claude\.md" <(launch_log)
  grep -qx 'protocol: light' "$WT/WORKER_TASK.md"
  run ! grep -qx 'protocol: full' "$WT/WORKER_TASK.md"
  [ "$(jq -r 'select(.kind == "resume") | .protocol' "$(bus_log)" | tail -1)" = light ]
}

@test "protocol: --protocol invalid is refused, and --protocol cannot combine with --takeover-line or --rearm-roles" {
  _takeover_fixture
  run --separate-stderr run_resume --protocol invalid
  [ "$status" -ne 0 ]
  [[ $stderr == *"--protocol must be light or full"* ]]

  run --separate-stderr run_resume --protocol light --takeover-line feat/7-a-thing --session-id "$_takeover_sid"
  [ "$status" -ne 0 ]
  [[ $stderr == *"does not combine with"*"--protocol"* ]]

  run --separate-stderr run_resume --protocol light --rearm-roles
  [ "$status" -ne 0 ]
  [[ $stderr == *"usage: dispatch resume"* ]]
}

@test "protocol: dispatch resume --protocol is refused from a worker or role pane" {
  setup_worker_wt 'protocol: full'
  cd "$WT"
  CREW_WORKER_ID="worker:feat/x#s1" run --separate-stderr run_resume --protocol light
  [ "$status" -eq 1 ]
  [[ $stderr == *"dispatcher-only"* ]]

  CREW_ROLE_ID="role:feat/x:reviewer#s1" run --separate-stderr run_resume --protocol light
  [ "$status" -eq 1 ]
  [[ $stderr == *"dispatcher-only"* ]]
}

@test "protocol: shared layout-1 log scopes recorded protocol to crew_id" {
  setup_worker_wt 'protocol: full'
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  mkdir -p "$TEST_REPO/.git/crew"
  jq -nc '{ts: 1, crew_id: "c1", kind: "dispatch", branch: "feat/7-a-thing", engine: "claude", model: "sonnet", effort: "medium", protocol: "full"}' >>"$(bus_log)"
  jq -nc '{ts: 2, crew_id: "c2", kind: "dispatch", branch: "feat/7-a-thing", engine: "claude", model: "sonnet", effort: "medium", protocol: "light"}' >>"$(bus_log)"
  cd "$WT"
  run --separate-stderr run_resume
  [ "$status" -eq 0 ]
  grep -q -- "--append-system-prompt-file $DISPATCHER_PROTOCOL_DIR/WORKER_PROTOCOL.claude.md" <(launch_log)
  run ! grep -q -- "WORKER_PROTOCOL_LIGHT\.claude\.md" <(launch_log)
  grep -qx 'protocol: full' "$WT/WORKER_TASK.md"
  [ "$(jq -r 'select(.kind == "resume" and .crew_id == "c1") | .protocol' "$(bus_log)" | tail -1)" = full ]
}

@test "protocol: resume preserves recorded full on claude without flipping to light" {
  setup_worker_wt 'protocol: full'
  sed -i 's/^model: sonnet/model: opus/' "$WT/WORKER_TASK.md"
  stub_tmux_with_pane_at_wt '@4' '%8' iris
  mkdir -p "$TEST_REPO/.git/crew"
  jq -nc '{ts: 1, crew_id: "c1", kind: "dispatch", branch: "feat/7-a-thing", engine: "claude", model: "opus", effort: "high", protocol: "full"}' >>"$(bus_log)"
  cd "$WT"
  run --separate-stderr run_resume
  [ "$status" -eq 0 ]
  grep -q -- "--append-system-prompt-file $DISPATCHER_PROTOCOL_DIR/WORKER_PROTOCOL.claude.md" <(launch_log)
  run ! grep -q -- "WORKER_PROTOCOL_LIGHT\.claude\.md" <(launch_log)
  grep -qx 'protocol: full' "$WT/WORKER_TASK.md"
  [ "$(jq -r 'select(.kind == "resume") | .protocol' "$(bus_log)" | tail -1)" = full ]
}
