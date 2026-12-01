# The arm's review-thread ingest from `forged pr view --json reviewThreads`:
# the one field that call answers. One patch, same reason as view.jq: gh's
# response arrives as $gh because jqrun hands its input as an array. A
# response with no reviewThreads array is a fold ERROR, not a measured zero:
# an unresolved count must never be invented from a shape we did not expect.
$gh | $p + {unresolved_notes: ([ (if ($gh.reviewThreads | type) == "array" then $gh.reviewThreads else error("no reviewThreads array") end)[]
                           | select(.isResolved == false) ] | length)}
