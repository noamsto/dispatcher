bats_require_minimum_version 1.5.0 # `run --separate-stderr`

# scripts/trust-mutate.sh on a fixture repo under $BATS_TEST_TMPDIR: grouped rows
# resolve every site's line against the untouched file, and every peer edit gets
# the same no-change and syntax checks as the leader's. The real manifest is
# never read here.

setup() {
  REPO="$BATS_TEST_TMPDIR/repo"
  mkdir -p "$REPO/scripts" "$REPO/tests"
  cp "$BATS_TEST_DIRNAME/../scripts/trust-mutate.sh" "$REPO/scripts/trust-mutate.sh"
  git -C "$REPO" init -q

  cat >"$REPO/lib.sh" <<'EOF'
guard() { return 1; }
f() {
  guard a ||
    guard a || return 1
  echo done
}
EOF
  cat >"$REPO/peer.sh" <<'EOF'
g() {
  guard b || return 1
}
EOF
  printf '%s\n' '@test "f refuses" {' >"$REPO/tests/inner.bats"
  cat >>"$REPO/tests/inner.bats" <<'EOF'
  source "$BATS_TEST_DIRNAME/../lib.sh"
  run f
  [ "$status" -eq 1 ]
}
EOF
}

# write_pins <row>...: writes pins.tsv from tab-joined rows and stages it.
write_pins() {
  : >"$REPO/pins.tsv"
  local row
  for row in "$@"; do printf '%b\n' "$row" >>"$REPO/pins.tsv"; done
  git -C "$REPO" add -A
}

# mutate <row>...: writes pins.tsv from rows, runs the tool on all of them.
mutate() {
  write_pins "$@"
  run --separate-stderr bash "$REPO/scripts/trust-mutate.sh" --manifest pins.tsv --jobs 1
}

# mutate_shard <i>/<n> [ID...]: runs the tool on the staged pins.tsv with
# --shard <i>/<n>; any ID is forwarded as a positional row ID.
mutate_shard() {
  local shard=$1
  shift
  run --separate-stderr bash "$REPO/scripts/trust-mutate.sh" --manifest pins.tsv --jobs 1 --shard "$shard" "$@"
}

@test "trust-mutate: grouped peers sharing one pattern each land on their own site" {
  mutate '@grouped\tG' \
    'G\tlib.sh\tguard a\t2\ttrue\ttests/inner.bats\tf refuses\t"$status" -eq 1' \
    'G\tlib.sh\tguard a\t1\ttrue\ttests/inner.bats\tf refuses\t"$status" -eq 1'
  [ "$status" -eq 0 ]
  [[ $output == *"red     G"* ]]
  [[ $output == *"1 mutations (1 rows): 1 red, 0 failed"* ]]
}

@test "trust-mutate: a peer edit that breaks syntax is reported" {
  mutate '@grouped\tG' \
    'G\tlib.sh\tguard a\t1\ttrue\ttests/inner.bats\tf refuses\t"$status" -eq 1' \
    'G\tpeer.sh\tguard b\t1\tthen\ttests/inner.bats\tf refuses\t"$status" -eq 1'
  [ "$status" -eq 1 ]
  [[ $output == *"FAIL    G"*"peer.sh:2 fails bash -n"* ]]
}

@test "trust-mutate: a peer edit that changes nothing is reported" {
  mutate '@grouped\tG' \
    'G\tlib.sh\tguard a\t1\ttrue\ttests/inner.bats\tf refuses\t"$status" -eq 1' \
    'G\tpeer.sh\tguard b\t1\tguard b\ttests/inner.bats\tf refuses\t"$status" -eq 1'
  [ "$status" -eq 1 ]
  [[ $output == *"FAIL    G"*"changes nothing at peer.sh"* ]]
}

@test "trust-mutate: two sites resolving to one line are reported, not garbled" {
  mutate '@grouped\tG' \
    'G\tlib.sh\tguard a\t1\ttrue\ttests/inner.bats\tf refuses\t"$status" -eq 1' \
    'G\tlib.sh\tguard a\t1\tfalse\ttests/inner.bats\tf refuses\t"$status" -eq 1'
  [ "$status" -eq 1 ]
  [[ $output == *"FAIL    G"*"no longer contains"* ]]
}

@test "trust-mutate: a grouped peer in a missing file is reported" {
  mutate '@grouped\tG' \
    'G\tlib.sh\tguard a\t1\ttrue\ttests/inner.bats\tf refuses\t"$status" -eq 1' \
    'G\tnope.sh\tguard a\t1\ttrue\ttests/inner.bats\tf refuses\t"$status" -eq 1'
  [ "$status" -eq 1 ]
  [[ $output == *"FAIL    G"*"site not found"*"nope.sh"* ]]
}

# The rows below are all red through tests/inner.bats "f refuses": the fixture's
# f() refuses only while both guard a sites hold, so mutating either site (or a
# group holding both) turns it green.
@test "trust-mutate: --shard splits leader rows round-robin" {
  write_pins \
    'A\tlib.sh\tguard a\t1\ttrue\ttests/inner.bats\tf refuses\t"$status" -eq 1' \
    'B\tlib.sh\tguard a\t2\ttrue\ttests/inner.bats\tf refuses\t"$status" -eq 1'
  mutate_shard 1/2
  [ "$status" -eq 0 ]
  [[ $output == *"red     A"* ]]
  [[ $output != *"red     B"* ]]
  [[ $output == *"1 mutations (1 rows)"* ]]
  mutate_shard 2/2
  [ "$status" -eq 0 ]
  [[ $output == *"red     B"* ]]
  [[ $output != *"red     A"* ]]
  [[ $output == *"1 mutations (1 rows)"* ]]
}

@test "trust-mutate: --shard keeps a grouped ID on its leader's shard" {
  write_pins \
    'A\tlib.sh\tguard a\t1\ttrue\ttests/inner.bats\tf refuses\t"$status" -eq 1' \
    '@grouped\tG' \
    'G\tlib.sh\tguard a\t1\ttrue\ttests/inner.bats\tf refuses\t"$status" -eq 1' \
    'G\tlib.sh\tguard a\t2\ttrue\ttests/inner.bats\tf refuses\t"$status" -eq 1'
  mutate_shard 1/2
  [ "$status" -eq 0 ]
  [[ $output == *"red     A"* ]]
  [[ $output != *"red     G"* ]]
  mutate_shard 2/2
  [ "$status" -eq 0 ]
  [[ $output == *"red     G"* ]]
  [[ $output != *"red     A"* ]]
  [[ $output == *"1 mutations (1 rows)"* ]]
}

@test "trust-mutate: --shard splits a repeated non-grouped ID across shards" {
  write_pins \
    'A\tlib.sh\tguard a\t1\ttrue\ttests/inner.bats\tf refuses\t"$status" -eq 1' \
    'A\tlib.sh\tguard a\t2\ttrue\ttests/inner.bats\tf refuses\t"$status" -eq 1'
  mutate_shard 1/2
  [ "$status" -eq 0 ]
  [[ $output == *"red     A"* ]]
  [[ $output == *"1 mutations (1 rows)"* ]]
  mutate_shard 2/2
  [ "$status" -eq 0 ]
  [[ $output == *"red     A"* ]]
  [[ $output == *"1 mutations (1 rows)"* ]]
}

@test "trust-mutate: --shard composes with a positional row ID" {
  write_pins \
    'A\tlib.sh\tguard a\t1\ttrue\ttests/inner.bats\tf refuses\t"$status" -eq 1' \
    'B\tlib.sh\tguard a\t2\ttrue\ttests/inner.bats\tf refuses\t"$status" -eq 1'
  mutate_shard 1/2 A
  [ "$status" -eq 0 ]
  [[ $output == *"red     A"* ]]
  mutate_shard 2/2 A
  [ "$status" -eq 0 ]
  [[ $output != *"red     A"* ]]
  [[ $output == *"0 mutations (0 rows)"* ]]
}

@test "trust-mutate: --shard rejects an out-of-range or zero shard" {
  write_pins \
    'A\tlib.sh\tguard a\t1\ttrue\ttests/inner.bats\tf refuses\t"$status" -eq 1'
  mutate_shard 3/2
  [ "$status" -eq 2 ]
  [[ $stderr == *"usage:"* ]]
  mutate_shard 0/2
  [ "$status" -eq 2 ]
  [[ $stderr == *"usage:"* ]]
  mutate_shard ''
  [ "$status" -eq 2 ]
  [[ $stderr == *"usage:"* ]]
}

# affected_ids <file>...: commits the fixture rows as the base, then changes the
# given files in a second commit and runs --affected-ids against the base.
affected_ids() {
  git -C "$REPO" add -A
  git -C "$REPO" -c user.name=t -c user.email=t@t commit -qm base
  local f
  for f in "$@"; do echo "# touched" >>"$REPO/$f"; done
  git -C "$REPO" add -A
  git -C "$REPO" -c user.name=t -c user.email=t@t commit -qm change
  run --separate-stderr bash "$REPO/scripts/trust-mutate.sh" --manifest pins.tsv --affected-ids HEAD~1
}

affected_ids_rows() {
  printf '%b\n' \
    'A\tlib.sh\tguard a\t1\ttrue\ttests/inner.bats\tf refuses\t"$status" -eq 1' \
    'B\tpeer.sh\tguard b\t1\tthen\ttests/inner.bats\tf refuses\t"$status" -eq 1' \
    'A\tlib.sh\tguard a\t2\ttrue\ttests/inner.bats\tf refuses\t"$status" -eq 1' \
    >"$REPO/pins.tsv"
}

@test "trust-mutate: affected-ids prints only the rows whose guarded file changed, each ID once" {
  affected_ids_rows
  affected_ids lib.sh
  [ "$status" -eq 0 ]
  [ "$output" = A ]
}

@test "trust-mutate: affected-ids prints every row whose test file changed, each ID once" {
  affected_ids_rows
  affected_ids tests/inner.bats
  [ "$status" -eq 0 ]
  [ "$output" = $'A\nB' ]
}

@test "trust-mutate: affected-ids prints all when the tool changed" {
  affected_ids_rows
  affected_ids scripts/trust-mutate.sh
  [ "$status" -eq 0 ]
  [ "$output" = all ]
}

@test "trust-mutate: affected-ids prints all when the manifest changed" {
  affected_ids_rows
  affected_ids pins.tsv
  [ "$status" -eq 0 ]
  [ "$output" = all ]
}

@test "trust-mutate: affected-ids prints nothing for an unrelated change" {
  affected_ids_rows
  affected_ids README.md
  [ "$status" -eq 0 ]
  [ -z "$output" ]
}

@test "trust-mutate: affected-ids prints all when the diff cannot be read" {
  affected_ids_rows
  run --separate-stderr bash "$REPO/scripts/trust-mutate.sh" --manifest pins.tsv --affected-ids no-such-ref
  [ "$status" -eq 0 ]
  [ "$output" = all ]
}
