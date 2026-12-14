# The sweep's run fold. One record per RUN: a dispatch plus the branch events
# until the next dispatch on that branch. The non-dispatch events are indexed
# per branch once ($byb), so each run scans only its own branch's events
# instead of the whole bus. $repo and $costmap arrive as jqrun vars, which
# jqrun hands over in memory.
(map(select(.kind=="dispatch"))) as $disp
  # An empty $disp skips the index so a bus with no dispatches never evaluates
  # the `.from` key. group_by is a stable sort: events keep bus order within a
  # branch, which the `last` calls below depend on.
  | (if ($disp|length) == 0 then {} else
      (map(select(.kind != "dispatch"))
       | group_by(((.from // "") | ltrimstr("worker:") | sub("#[^#]*$";"")))
       | map({key: (.[0] | ((.from // "") | ltrimstr("worker:") | sub("#[^#]*$";""))), value: .})
       | from_entries)
    end) as $byb
  | (map(select(.kind=="resume"))) as $resumes
  | [ ($disp | map(.branch) | unique)[] as $b
      | ($disp | map(select(.branch==$b)) | sort_by(.ts)) as $runs
      | ($runs|length) as $n
      | (if ($b|type)=="string" then ($byb[$b] // []) else [] end) as $bev
      # Branch reuse (spec §Branch reuse and t2): the PR owner is the
      # earliest run on this branch whose OWN window contains a status
      # carrying a pr_url. Computed once per branch, entirely bus-derived,
      # before any per-run field depends on it.
      | ([ range(0; $n) as $k
          | $runs[$k] as $dk
          | $dk.ts as $tk0
          | (if $k+1 < $n then $runs[$k+1].ts else 9999999999999 end) as $tk1
          | ($bev | map(select(.ts >= $tk0 and .ts < $tk1))
             | map(select(.kind=="status"))
             | map(.body.pr_url) | map(select(.!=null)) | last)
        ]) as $owner_prs
      | ($owner_prs | to_entries | map(select(.value != null)) | (.[0].key // null)) as $owner_idx
      | range(0; $n) as $i
      | $runs[$i] as $d
      | ($d.ts) as $t0
      | (if $i+1 < $n then $runs[$i+1].ts else 9999999999999 end) as $t1
      | (if $i+1 < $n then $runs[$i+1].ts else null end) as $window_end
      | ($bev | map(select(.ts >= $t0 and .ts < $t1))) as $ev
      # Reap's closing row is not the worker's own outcome.
      | ($ev | map(select(.kind=="status" and .body.state != "reaped"))) as $st
      | ($st | sort_by(.ts) | (.[-1] // null)) as $last
      | ($last.body.state) as $ls
      # The run continues on another host and is rated there.
      | select($ls != "migrated")
      | ($st | map(.body.pr_url) | map(select(.!=null)) | last) as $pr
      | ($st | map(select(.body.state=="pr_open")) | sort_by(.ts) | (.[0] // null)) as $propen
      | ($pr != null and $i == $owner_idx) as $owns_pr
      # Narrower than the terminal set below on purpose (spec §Cost): a
      # zombie has an unbounded wall clock, not a zero one.
      | ($st | map(select(.body.state=="done" or .body.state=="failed")) | sort_by(.ts) | (.[-1] // null)) as $term
      | (if $term != null then ($term.ts - $t0) else null end) as $wall
      | (($d.shape // null) | if . == "" then null else . end) as $shape
      | ($costmap[($d.engine // "") + "\t" + ($d.model // "") + "\t" + ($d.effort // "")] // null) as $cw
      | (null) as $pr_state
      # Split rather than replace. `blocked_count` feeds an append-only,
      # cross-run ratings store whose rows are compared against rows written
      # before the watchdog existed; changing what populates that field in place
      # would make old and new rows silently non-comparable in the same field.
      # A new field leaves historical rows simply absent (null), which every
      # reader there already tolerates — and watchdog_blocked_count is direct
      # evidence of how often a model/tier wedges. A budget: row is a host-wide
      # quota crossing, not a model/tier wedge, so it stays out of
      # watchdog_blocked_count.
      | ($st | map(select(.body.state=="blocked" and (.body.source // "") != "watchdog")) | length) as $blocked
      | ($st | map(select(.body.state=="blocked" and (.body.source // "") == "watchdog"
                          and (((.body.detail // "") | if type == "string" then startswith("budget:") else false end) | not))) | length) as $wblocked
      # `try fromjson catch null` so ONE unparseable body cannot abort the whole
      # sweep and lose every other run with it (#25). Such a run folds with null
      # metrics — the same shape a run that never emitted metrics already takes.
      | ($ev | map(select(.kind=="msg" and ((.to // "") | startswith("metrics:"))))
             | sort_by(.ts) | (.[-1] // null)
             | if . == null then null else (.body | try fromjson catch null) end) as $m
      # The latest code-mode sink body decides: a later refusal clears an earlier
      # "on". A junk body has no readable state and folds to "unknown".
      | ($ev | map(select(.kind=="msg" and ((.to // "") | startswith("code-mode:"))))
             | sort_by(.ts) | (.[-1] // null)
             | if . == null then null else (.body | try fromjson catch null) end) as $cm
      | ($resumes | map(select(
            .branch == $b and .ts >= $t0 and .ts < $t1
            and ($d.crew_id == null or .crew_id == $d.crew_id)
            and ((.protocol // "") | IN("light", "full"))))
         | sort_by(.ts) | (.[-1] // null)) as $resume
      | {
          run_id: ($repo + ":" + $b + ":" + ($t0|tostring)),
          repo: $repo, branch: $b,
          session: ($d.session // null),
          engine: $d.engine, model: $d.model, tier: $d.tier,
          effort: $d.effort, title: $d.title,
          shape: $shape,
          # null for a run scaffolded by a `dispatch` older than this field.
          task_kind: ($d.task_kind // null),
          t0_ms: $t0,
          window_end_ms: $window_end,
          reached_pr: ($propen != null),
          pr_url: $pr,
          owns_pr: $owns_pr,
          time_to_pr_ms: (if $owns_pr and $propen != null then ($propen.ts - $t0) else null end),
          wall_clock_ms: $wall,
          wall_clock_raw_ms: $wall,
          dead_gap_ms: 0,
          cost_class: (if $cw == null then null else $cw[0] end),
          cost_proxy: (if $cw == null or $wall == null then null else ($cw[1] * $wall) end),
          # `done` is the success signal a worker posts for itself, and plenty
          # of dispatched work (reviews, measurements, experiments) has no PR
          # as its deliverable — so a missing PR is not evidence of failure.
          # Only a worker-reported `failed` is. Rows swept before this split
          # carry "failed" for both, so a reader spanning them must fold on
          # terminal_state, not on outcome.
          outcome: (
            if ($owns_pr and $pr_state == "MERGED") then "merged"
            elif ($ls == "working" or $ls == "blocked") then "running"
            elif ($pr != null) then "pr_open"
            elif ($ls == "done") then "done"
            elif ($ls == "failed") then "failed"
            else "incomplete" end),
          terminal_state: ($ls // null),
          rework_count: ($m.rework_count // null),
          replanned: (
            if $m == null or (($m | has("replanned")) | not)
            then null
            else $m.replanned
            end
          ),
          review_high: ($m.review_high // null),
          review_mode: ($m.review_mode // null),
          plan_critic_first_pass: ($m.plan_critic_first_pass // null),
          consulted: (if $m == null then null else $m.consulted end),
          blocked_count: $blocked,
          watchdog_blocked_count: $wblocked,
          reported_ok: (($m != null) and ($ls != null)),
          # t2 placeholders. Emitted null by the local fold so every row has
          # one shape from its first sweep; the reconcile below fills them.
          pr_state: $pr_state,
          last_query_ok: null,
          merged: null,
          closed_at_ms: null,
          merged_at_ms: null,
          merge_commit: null,
          time_to_merge_ms: null,
          review_rounds: null,
          first_ci_green: null,
          unresolved_notes: null,
          reverted: null,
          swept_at: (now*1000|floor)
        }
        # Key absent for ordinary runs, so merge.jq's equality does not re-append
        # every stored run once. Only an explicit refused/off state
        # means the run used ordinary tools; a missing or unreadable outcome
        # is "unknown", which no rating arm may count.
        + (if $d.code_mode != true then {}
           else ((($cm | objects | .state) // null) as $s
                 | if $s == "on" then {code_mode: true}
                   elif ($s == "refused" or $s == "off") then {}
                   else {code_mode: "unknown"} end)
           end)
        # Cohort features, each only when the dispatch row has it: a stored run
        # from before they were recorded folds with the keys absent.
        + ([ ["plan","protocol","task_profile","security_adjacent","model_sigil","spec_lint","cohort","trial","route","advisor"][] as $k
             | select($d | has($k)) | {($k): $d[$k]} ] | add // {})
        + (if $resume != null then {protocol: $resume.protocol} else {} end)
        # Burn is class weight x wall clock from bus rows; it never sees token
        # usage, so an advisor's consumption is not in it. The sweep's Go side
        # (advisor.go) replaces "unmeasured" from the run's transcript.
        + (if $d | has("advisor") then {advisor_burn: "unmeasured"} else {} end)
        # A reaped trial run is closed for good; the trial fold settles on it.
        + (if ($d | has("trial")) and ($ev | any(.kind=="status" and .body.state=="reaped"))
           then {reaped: true} else {} end)
  ]
