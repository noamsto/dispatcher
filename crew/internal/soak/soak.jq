# One crew's rows in, per-engine counts out. $since is epoch ms, $crew a crew id
# (null reads every row; set it for a log that crews share). Rows are never
# assumed well-formed: body, from and detail may be missing or the wrong type, and a status row's `from` can be null.
def body: if (.body | type) == "object" then .body else {} end;
def str: if type == "string" then . else "" end;
def detail: body.detail | str;
def state: body.state | str;
def src: body.source | str;
def cap($re): [capture($re)] | first;
def terminal: IN("pr_open", "done", "failed", "exited", "reaped", "migrated");
def known: ["permission:", "question:", "takeover:", "quota:", "auth:", "load:", "budget:", "unknown-request:", "unread:", "quiet:"];
def base: sub("#s[^#]*$"; "");
def last_state: sort_by(.ts) | (last // {}) | state;
# A takeover: row that opens a hold: not a refusal, a failed pause or a TUI
# that never got the session (no hand-off happened, so no round trip follows).
# The TUI row also cancels the hold the take-over opened.
def hold: startswith("takeover:") and (startswith("takeover: refused") or startswith("takeover: pause failed") or startswith("takeover: TUI could not take") | not);

map(select(type == "object" and (.ts | type) == "number" and .ts >= $since
    and ($crew == null or .crew_id == $crew))) as $rows

# Sessions: dispatch and resume rows, chained by prev_worker_id so a resumed
# session is one. A resume whose prev is not in the window heads its own chain.
| ($rows | map(select((.kind == "dispatch" or .kind == "resume")
    and (.worker_id | type) == "string" and .worker_id != "")) | sort_by(.ts)) as $disp
| (reduce $disp[] as $r ({};
    if has($r.worker_id) then .
    else .[$r.worker_id] = (if $r.kind == "resume" and ($r.prev_worker_id | type) == "string" and has($r.prev_worker_id)
      then .[$r.prev_worker_id] else $r.worker_id end) end)) as $head
| ($rows | map(select(.kind == "status" and (.from | type) == "string"))) as $status
| (reduce $status[] as $s ({}; .[$s.from] += [$s])) as $by_from
| ($rows | map(select((.from | type) == "string")) | reduce .[] as $r ({}; .[$r.from] = ([.[$r.from], $r.ts] | map(select(. != null)) | max))) as $last_ts
| ($rows | map(select(.kind == "msg" and ((.from | str) | startswith("dispatcher:")) and (.to | type) == "string"))) as $msgs

| ($disp | group_by($head[.worker_id]) | map(sort_by(.ts)) | map(
    . as $rows_
    | map(.worker_id) | unique as $members
    | ($members | map(base) | unique) as $bases
    | ([$members[] | $by_from[.] // [] | .[]] | sort_by(.ts)) as $srows
    | ($rows_ | last) as $last
    | ($srows | last_state) as $ls
    | ($members | map($last_ts[.]) | map(select(. != null)) | max // 0) as $own
    | {
        engine: ($last.engine | str | if . == "" then "unknown" else . end),
        lane: ($last.lane | str | if . == "" then "pane" else . end),
        remote: any($rows_[]; .kind == "dispatch" and .remote == true),
        ran: any($srows[]; src != "reap" and src != "watchdog" and (state | IN("pr_open", "done", "failed"))),
        migrated: any($rows_[]; (.migrated_from | str) != ""),
        fresh: any($rows_[]; .fresh_seams == true),
        last: $ls,
        resumed: any($rows_[] | select(.kind == "resume");
            (($by_from[.worker_id] // []) | any(.[]; src == "sup" and (detail | test("^sup: start .* prev [^ ]+ gone"))))
            or ((.prev_worker_id | type) == "string" and (($by_from[.prev_worker_id] // []) | length) > 0
                and (($by_from[.prev_worker_id] | last_state) | terminal | not))),
        q2b: any($msgs[]; .ts > $own and (.to | IN($members[], $bases[]))),
        unread: ($srows | map(select(src == "watchdog" and (detail | startswith("unread:")))) | length),
        q4a: ($srows | map(select(state == "blocked" and (src == "watchdog" or src == "sup")
            and (detail as $d | known | any(. as $p | $d | startswith($p)) | not))) | length),
        unknown: ($srows | map(select(state == "blocked" and (src == "watchdog" or src == "sup")
            and (detail | startswith("unknown-request:")))) | unique_by([.from, detail]) | length),
        q4b: ($srows | map(select(state == "failed" and (detail | startswith("dead: supervisor gone")))) | length),
        escalations: ($srows | map(select(src == "sup" and state == "blocked" and (detail | test("^(permission|question):")))
            | {from, id: ((detail | cap("\\[req (?<id>[0-9a-f]{8})\\]").id) // detail)}) | unique | length),
        pane_prompts: ([range(0; $srows | length) as $i
            | $srows[$i] | select(src == "watchdog" and state == "blocked" and (detail | startswith("prompt: permission"))
                and ($i == 0 or ($srows[$i - 1] | (src == "watchdog" and state == "blocked" and (detail | startswith("prompt: permission"))) | not)))]
            | length),
        takeover: ($srows | map(select(src == "sup")) | reduce .[] as $r ({trips: 0, failed: 0, open: false, ep_failed: false};
            if ($r | state) == "blocked" and ($r | detail | hold) then
              .open = true
              | if ($r | detail | contains("resume failed")) then (if .ep_failed then . else .failed += 1 | .ep_failed = true end)
                else .ep_failed = false end
            elif ($r | state) == "blocked" and ($r | detail | startswith("takeover: TUI could not take")) then
              .open = false | .ep_failed = false
            elif .open and ($r | state) == "working" and ($r | detail | startswith("sup: resumed after takeover")) then
              .trips += 1 | .open = false | .ep_failed = false
            else . end))
      })) as $sessions

# Q3: a second supervisor started for a worker key before the first ended.
| ($rows | map(select(.kind == "status" and ((.from | str) | (startswith("worker:") or startswith("role:")))))
    | group_by(.from | base) | map(
      reduce sort_by(.ts)[] as $r ({open: null, bad: []};
        if ($r | src) == "sup" and ($r | detail | startswith("sup: start")) then
          ($r | detail) as $d
          | (($d | cap("pid (?<p>[0-9]+@[^ ]+)").p) // null) as $p
          | (($d | cap(" prev (?<q>[0-9]+@[^ ]+) (ended|gone)").q) // null) as $prev
          | (($d | cap("^sup: start (?<e>[^ ]+)").e) // "unknown") as $e
          | (if .open != null and .open != $p and .open != $prev then .bad += [$e] else . end)
          | .open = $p
        elif ($r | state | IN("done", "failed", "exited", "reaped", "migrated")) then .open = null
        else . end) | .bad[]) | group_by(.) | map({engine: .[0], n: length})) as $locks

| ($sessions | map(.engine) + ($locks | map(.engine)) | unique) as $engines
| {
    engines: ($engines | map(. as $e | {key: $e, value: (
        ($sessions | map(select(.engine == $e and .lane == "headless"))) as $h
        | ($h | map(select(.ran))) as $runs
        | ($sessions | map(select(.engine == $e and .lane != "headless"))) as $pane
        | {
            sessions: ($h | length),
            runs: ($runs | length),
            remote: ($h | map(select(.remote)) | length),
            migrated: ($runs | map(select(.migrated)) | length),
            resumed: ($runs | map(select(.resumed)) | length),
            fresh_sessions: ($h | map(select(.fresh)) | length),
            fresh_runs: ($runs | map(select(.fresh)) | length),
            unread: ($h | map(.unread) | add // 0),
            q2b: ($h | map(select(.q2b)) | length),
            locks: ($locks | map(select(.engine == $e) | .n) | add // 0),
            q4a: ($h | map(.q4a) | add // 0),
            q4b: ($h | map(.q4b) | add // 0),
            unknown_requests: ($h | map(.unknown) | add // 0),
            escalations: ($h | map(.escalations) | add // 0),
            takeovers: ($h | map(.takeover.trips) | add // 0),
            failed_takeovers: ($h | map(.takeover.failed) | add // 0),
            open_takeovers: ($h | map(select(.takeover.open)) | length),
            pane_sessions: ($pane | length),
            pane_prompts: ($pane | map(.pane_prompts) | add // 0)
          })}) | from_entries),
    role_rows: ($rows | map(select(.kind == "status" and ((.from | str) | startswith("role:")))) | length)
  }
