# The arm's review-thread ingest from `forged pr view --json reviewThreads`:
# the one field that call answers. One patch, same reason as view.jq: gh's
# response arrives as $gh because jqrun hands its input as an array.
$gh | $p + {unresolved_notes: ([ ($gh.reviewThreads // [])[]
                           | select(.isResolved == false) ] | length)}
