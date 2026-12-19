# shellcheck shell=bash

Describe 'canonical harness manifest'

It 'refresh-models-a-realistic-list-models-fixture-parses-into-the-expected-cache-shape'
When run script "$SHELLSPEC_PROJECT_ROOT/case-runner.sh" "refresh-models-a-realistic-list-models-fixture-parses-into-the-expected-cache-shape"
The status should be success
The output should be blank
The stderr should be blank
End

It 'refresh-models-the-grok-cli-list-stores-printed-base-ids-and-no-blank-slugs'
When run script "$SHELLSPEC_PROJECT_ROOT/case-runner.sh" "refresh-models-the-grok-cli-list-stores-printed-base-ids-and-no-blank-slugs"
The status should be success
The output should be blank
The stderr should be blank
End

It 'refresh-models-the-write-is-atomic-and-lands-at-the-cursor-models-cache-path'
When run script "$SHELLSPEC_PROJECT_ROOT/case-runner.sh" "refresh-models-the-write-is-atomic-and-lands-at-the-cursor-models-cache-path"
The status should be success
The output should be blank
The stderr should be blank
End

It 'refresh-models-a-stubbed-cursor-agent-failure-exits-nonzero-and-leaves-an-existing-cache-untouched'
When run script "$SHELLSPEC_PROJECT_ROOT/case-runner.sh" "refresh-models-a-stubbed-cursor-agent-failure-exits-nonzero-and-leaves-an-existing-cache-untouched"
The status should be success
The output should be blank
The stderr should be blank
End

It 'refresh-models-cursor-agent-absent-from-path-exits-nonzero-and-leaves-an-existing-cache-untouched'
When run script "$SHELLSPEC_PROJECT_ROOT/case-runner.sh" "refresh-models-cursor-agent-absent-from-path-exits-nonzero-and-leaves-an-existing-cache-untouched"
The status should be success
The output should be blank
The stderr should be blank
End

It 'refresh-models-the-catalog-holds-all-four-engines-in-the-section-5-shape'
When run script "$SHELLSPEC_PROJECT_ROOT/case-runner.sh" "refresh-models-the-catalog-holds-all-four-engines-in-the-section-5-shape"
The status should be success
The output should be blank
The stderr should be blank
End

It 'refresh-models-a-failing-pi-probe-keeps-pi-s-previous-snapshot-and-refreshes-the-rest'
When run script "$SHELLSPEC_PROJECT_ROOT/case-runner.sh" "refresh-models-a-failing-pi-probe-keeps-pi-s-previous-snapshot-and-refreshes-the-rest"
The status should be success
The output should be blank
The stderr should be blank
End

It 'refresh-models-ids-with-control-bytes-or-outside-the-shape-regex-are-dropped'
When run script "$SHELLSPEC_PROJECT_ROOT/case-runner.sh" "refresh-models-ids-with-control-bytes-or-outside-the-shape-regex-are-dropped"
The status should be success
The output should be blank
The stderr should be blank
End

It 'refresh-models-an-engine-list-past-128-kib-is-capped-at-2000-models-and-still-written-with-the-other-engines'
When run script "$SHELLSPEC_PROJECT_ROOT/case-runner.sh" "refresh-models-an-engine-list-past-128-kib-is-capped-at-2000-models-and-still-written-with-the-other-engines"
The status should be success
The output should be blank
The stderr should be blank
End

It 'refresh-models-the-cursor-cache-is-unchanged-by-the-catalog-and-the-openrouter-fetch-goes-through-the-stub'
When run script "$SHELLSPEC_PROJECT_ROOT/case-runner.sh" "refresh-models-the-cursor-cache-is-unchanged-by-the-catalog-and-the-openrouter-fetch-goes-through-the-stub"
The status should be success
The output should be blank
The stderr should be blank
End

It 'refresh-models-the-openrouter-cacheread-price-is-kept-only-when-it-is-a-non-negative-number'
When run script "$SHELLSPEC_PROJECT_ROOT/case-runner.sh" "refresh-models-the-openrouter-cacheread-price-is-kept-only-when-it-is-a-non-negative-number"
The status should be success
The output should be blank
The stderr should be blank
End

It 'refresh-models-cursor-failing-while-another-engine-refreshes-still-exits-zero-and-warns'
When run script "$SHELLSPEC_PROJECT_ROOT/case-runner.sh" "refresh-models-cursor-failing-while-another-engine-refreshes-still-exits-zero-and-warns"
The status should be success
The output should be blank
The stderr should be blank
End

It 'refresh-models-refresh-models-catalog-key-grok'
When run script "$SHELLSPEC_PROJECT_ROOT/case-runner.sh" "refresh-models-refresh-models-catalog-key-grok"
The status should be success
The output should be blank
The stderr should be blank
End

It 'pr-watch-the-first-park-seeds-the-cursor-and-reports-nothing'
When run script "$SHELLSPEC_PROJECT_ROOT/case-runner.sh" "pr-watch-the-first-park-seeds-the-cursor-and-reports-nothing"
The status should be success
The output should be blank
The stderr should be blank
End

It 'pr-watch-fires-on-a-head-sha-move'
When run script "$SHELLSPEC_PROJECT_ROOT/case-runner.sh" "pr-watch-fires-on-a-head-sha-move"
The status should be success
The output should be blank
The stderr should be blank
End

It 'pr-watch-fires-on-a-new-review-thread-reply'
When run script "$SHELLSPEC_PROJECT_ROOT/case-runner.sh" "pr-watch-fires-on-a-new-review-thread-reply"
The status should be success
The output should be blank
The stderr should be blank
End

It 'pr-watch-fires-when-the-check-rollup-conclusion-flips'
When run script "$SHELLSPEC_PROJECT_ROOT/case-runner.sh" "pr-watch-fires-when-the-check-rollup-conclusion-flips"
The status should be success
The output should be blank
The stderr should be blank
End

It 'pr-watch-one-in-flight-check-keeps-the-rollup-pending-not-successful'
When run script "$SHELLSPEC_PROJECT_ROOT/case-runner.sh" "pr-watch-one-in-flight-check-keeps-the-rollup-pending-not-successful"
The status should be success
The output should be blank
The stderr should be blank
End

It 'pr-watch-fires-when-the-base-tip-advances'
When run script "$SHELLSPEC_PROJECT_ROOT/case-runner.sh" "pr-watch-fires-when-the-base-tip-advances"
The status should be success
The output should be blank
The stderr should be blank
End

It 'pr-watch-fires-when-mergeable-flips-to-conflicting'
When run script "$SHELLSPEC_PROJECT_ROOT/case-runner.sh" "pr-watch-fires-when-mergeable-flips-to-conflicting"
The status should be success
The output should be blank
The stderr should be blank
End

It 'pr-watch-an-old-cursor-missing-base-sha-stays-quiet-until-the-base-moves'
When run script "$SHELLSPEC_PROJECT_ROOT/case-runner.sh" "pr-watch-an-old-cursor-missing-base-sha-stays-quiet-until-the-base-moves"
The status should be success
The output should be blank
The stderr should be blank
End

It 'pr-watch-unknown-mergeable-is-not-an-event-and-the-cursor-keeps-the-last-known-value'
When run script "$SHELLSPEC_PROJECT_ROOT/case-runner.sh" "pr-watch-unknown-mergeable-is-not-an-event-and-the-cursor-keeps-the-last-known-value"
The status should be success
The output should be blank
The stderr should be blank
End

It 'pr-watch-fires-when-the-pr-merges'
When run script "$SHELLSPEC_PROJECT_ROOT/case-runner.sh" "pr-watch-fires-when-the-pr-merges"
The status should be success
The output should be blank
The stderr should be blank
End

It 'pr-watch-an-unchanged-poll-reports-nothing-and-exits-0'
When run script "$SHELLSPEC_PROJECT_ROOT/case-runner.sh" "pr-watch-an-unchanged-poll-reports-nothing-and-exits-0"
The status should be success
The output should be blank
The stderr should be blank
End

It 'pr-watch-the-cursor-prevents-re-delivery-across-restarts'
When run script "$SHELLSPEC_PROJECT_ROOT/case-runner.sh" "pr-watch-the-cursor-prevents-re-delivery-across-restarts"
The status should be success
The output should be blank
The stderr should be blank
End

It 'pr-watch-runs-with-crew-id-unset-and-never-touches-the-bus'
When run script "$SHELLSPEC_PROJECT_ROOT/case-runner.sh" "pr-watch-runs-with-crew-id-unset-and-never-touches-the-bus"
The status should be success
The output should be blank
The stderr should be blank
End

It 'pr-watch-works-with-no-git-repo-at-all-when-repo-is-given'
When run script "$SHELLSPEC_PROJECT_ROOT/case-runner.sh" "pr-watch-works-with-no-git-repo-at-all-when-repo-is-given"
The status should be success
The output should be blank
The stderr should be blank
End

It 'pr-watch-derives-the-repo-from-the-origin-remote'
When run script "$SHELLSPEC_PROJECT_ROOT/case-runner.sh" "pr-watch-derives-the-repo-from-the-origin-remote"
The status should be success
The output should be blank
The stderr should be blank
End

It 'pr-watch-aborts-without-a-pr-number'
When run script "$SHELLSPEC_PROJECT_ROOT/case-runner.sh" "pr-watch-aborts-without-a-pr-number"
The status should be success
The output should be blank
The stderr should be blank
End

It 'pr-watch-rejects-an-unbounded-park'
When run script "$SHELLSPEC_PROJECT_ROOT/case-runner.sh" "pr-watch-rejects-an-unbounded-park"
The status should be success
The output should be blank
The stderr should be blank
End

It 'pr-watch-rejects-an-unknown-flag'
When run script "$SHELLSPEC_PROJECT_ROOT/case-runner.sh" "pr-watch-rejects-an-unknown-flag"
The status should be success
The output should be blank
The stderr should be blank
End

It 'pr-watch-a-first-poll-that-cannot-read-the-pr-fails-loudly'
When run script "$SHELLSPEC_PROJECT_ROOT/case-runner.sh" "pr-watch-a-first-poll-that-cannot-read-the-pr-fails-loudly"
The status should be success
The output should be blank
The stderr should be blank
End

It 'pr-watch-crew-pr-watch-posts-the-event-to-the-crew-s-dispatcher'
When run script "$SHELLSPEC_PROJECT_ROOT/case-runner.sh" "pr-watch-crew-pr-watch-posts-the-event-to-the-crew-s-dispatcher"
The status should be success
The output should be blank
The stderr should be blank
End

It 'pr-watch-crew-pr-watch-posts-nothing-when-the-park-times-out'
When run script "$SHELLSPEC_PROJECT_ROOT/case-runner.sh" "pr-watch-crew-pr-watch-posts-nothing-when-the-park-times-out"
The status should be success
The output should be blank
The stderr should be blank
End

It 'pr-watch-crew-pr-watch-exits-with-the-child-s-status-and-posts-nothing'
When run script "$SHELLSPEC_PROJECT_ROOT/case-runner.sh" "pr-watch-crew-pr-watch-exits-with-the-child-s-status-and-posts-nothing"
The status should be success
The output should be blank
The stderr should be blank
End

It 'pr-watch-default-clock-a-1s-park-really-waits'
When run script "$SHELLSPEC_PROJECT_ROOT/case-runner.sh" "pr-watch-default-clock-a-1s-park-really-waits"
The status should be success
The output should be blank
The stderr should be blank
End

It 'pr-watch-forged-an-event-wakes-the-watcher-before-the-interval-and-the-re-poll-decides'
When run script "$SHELLSPEC_PROJECT_ROOT/case-runner.sh" "pr-watch-forged-an-event-wakes-the-watcher-before-the-interval-and-the-re-poll-decides"
The status should be success
The output should be blank
The stderr should be blank
End

It 'pr-watch-forged-an-event-with-an-unchanged-fingerprint-does-not-emit'
When run script "$SHELLSPEC_PROJECT_ROOT/case-runner.sh" "pr-watch-forged-an-event-with-an-unchanged-fingerprint-does-not-emit"
The status should be success
The output should be blank
The stderr should be blank
End

It 'pr-watch-forged-sigterm-mid-park-exits-promptly-and-leaves-no-forged-child'
When run script "$SHELLSPEC_PROJECT_ROOT/case-runner.sh" "pr-watch-forged-sigterm-mid-park-exits-promptly-and-leaves-no-forged-child"
The status should be success
The output should be blank
The stderr should be blank
End

It 'pr-watch-forged-a-stream-that-exits-at-once-falls-back-to-sleeping-not-a-tight-loop'
When run script "$SHELLSPEC_PROJECT_ROOT/case-runner.sh" "pr-watch-forged-a-stream-that-exits-at-once-falls-back-to-sleeping-not-a-tight-loop"
The status should be success
The output should be blank
The stderr should be blank
End

It 'pr-watch-forged-no-forged-child-outlives-the-watcher'
When run script "$SHELLSPEC_PROJECT_ROOT/case-runner.sh" "pr-watch-forged-no-forged-child-outlives-the-watcher"
The status should be success
The output should be blank
The stderr should be blank
End

It 'pr-watch-no-forged-on-path-behaves-as-before'
When run script "$SHELLSPEC_PROJECT_ROOT/case-runner.sh" "pr-watch-no-forged-on-path-behaves-as-before"
The status should be success
The output should be blank
The stderr should be blank
End

End
