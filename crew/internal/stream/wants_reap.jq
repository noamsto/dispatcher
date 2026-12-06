# `crew stream`'s reap trigger, verbatim from the arm's `jq -e -s` in
# adapters/core/crew.sh (before the #914 Go port), run through gojq by
# internal/jqrun. Unpatched but for one addition: no regex, and gojq's
# `fromjson?` and `startswith` are the same reads the arm's jq made.
#
# The input is the slurped batch, one event object per line, so `.` is the
# array the arm's `-s` built. True when the batch carries a terminal status,
# a pr-watch msg reporting the PR itself landed, or a pr_event reporting the
# PR merged or closed (an addition, not in the arm) — any of these is worth a
# reap now rather than at the next cadence tick.
any(.[]; .events[]? as $e |
  if $e.kind == "status" then
    (["done","failed","exited","migrated"] | index($e.body.state)) != null
  elif $e.kind == "msg" and (($e.from // "") | startswith("pr-watch:")) then
    ($e.body | fromjson? // {}) as $b |
    ((($b.changed // []) | index("state")) != null)
      and ((["MERGED","CLOSED"] | index($b.state.state)) != null)
  elif $e.kind == "pr_event" then
    ($e.body | type) == "object"
      and ((["merged","closed"] | index($e.body.event)) != null)
  else false end
)
