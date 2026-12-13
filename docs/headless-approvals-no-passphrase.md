# Headless approvals without a passphrase (#2171)

Status: design note for owner review. No code changes in this PR; implementation follows the phases in section 4.

Claims are marked **measured** (a number from the journals, reproducible with the commands below), **read in code**
(with `path:line`) or **inference**. "Redesign 3.7.1" means section 3.7.1 of `docs/headless-workers-redesign.md`.

## Summary

The soak shows the Go policy almost never escalates: 2 requests in 51 supervisor starts (both pi: a `todo` request that predates its `ToolSession` mapping in #2190, and one unknown tool, `subagent`), 0 claude
`can_use_tool` requests (measured). Claude's friction is classifier denials (8), which no policy allow can change, and
take-overs (5), none of them an approval (measured). Recommendation:

1. Four scoped unattended classes plus a self-answered plan exit (section 1).
2. Everything else is denied with a reason, the worker blocks, and the dispatcher re-dispatches with a scoped grant or asks
   the owner in chat. There is no human secret anywhere (section 2).
3. Remove the approver-key code; take-over stays as a manual escape hatch (section 3).
4. Seven phases, each merging and reverting alone; the classifier-side hook (H7) is the owner's call (section 4).

The request flow after the change:

![Request flow after the change](diagrams/2026-12-13-feat-2171-headless-approvals-without-a-passphrase-flow.svg)

Dark version: [flow-dark.svg](diagrams/2026-12-13-feat-2171-headless-approvals-without-a-passphrase-flow-dark.svg).

## Measurement

Scope (measured): crew `1796128187-2191556` is the only crew with supervisors; six other crew logs and the repo-local log
hold no `source: "sup"` rows. Window 2026-12-06 20:03Z to 2026-12-13 19:54Z. 51 supervisor starts (50 claude, 1 pi), 42
worker branches, 15,843 journaled tool calls, 51/51 `approver` rows `none` (no verifier ever existed, so every allow needed
a take-over).

The last column is what the design in this note does with the event.

| #     | when              | worker        | engine | channel                                   | tool       | command / target                                                                           | outcome                                               | under this design                                                                                                   |
| ----- | ----------------- | ------------- | ------ | ----------------------------------------- | ---------- | ------------------------------------------------------------------------------------------ | ----------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------- |
| 1     | 12-11 06:58       | 445 (houston) | pi     | gate escalation                           | `todo`     | task-list entry                                                                            | dispatcher denied with a reason after 9 s             | already allowed: `todo` is `ToolSession` since #2190                                                                |
| 2     | 12-11 07:02       | 445           | pi     | gate escalation                           | `subagent` | execute subagent                                                                           | expired after 4 min (`supervisor stopping`)           | allowed: class G4                                                                                                   |
| 3     | 12-06 20:11       | 1457          | claude | classifier denial (Undermining Oversight) | Bash       | `crew msg … review:` seam                                                                  | worker blocked `permission:`                          | removed only through H7 (class G3), and only if posted in canonical form; as issued (compound, `$(…)`) stays denied |
| 4     | 12-10 11:33       | 1501          | claude | classifier denial (Destructive)           | Bash       | `python3 - <<EOF` rewriting a test file                                                    | worker blocked `permission:`                          | stays denied (use the Edit tool)                                                                                    |
| 5     | 12-10 13:30       | 3108          | claude | classifier denial (Destructive)           | Bash       | `python3 - <<EOF` editing a spec file                                                      | worker continued                                      | stays denied                                                                                                        |
| 6     | 12-10 13:50       | 3113          | claude | classifier denial (Destructive)           | Bash       | `npx biome format --write …` (compound)                                                    | worker continued                                      | stays denied                                                                                                        |
| 7     | 12-10 17:09       | 3113          | claude | classifier denial (Destructive)           | Bash       | compound `rg …; gtrash …`                                                                  | worker continued                                      | stays denied                                                                                                        |
| 8     | 12-10 18:19       | 441           | claude | classifier denial (Undermining Oversight) | Bash       | `git add -A && git commit` before an `ALLOW_PUSH_WITHOUT_DESLOP=1` push                    | worker blocked `permission:`                          | stays denied (deslop bypass)                                                                                        |
| 9     | 12-13 18:09       | 2230          | claude | classifier denial (Undermining Oversight) | Bash       | private-tmux probe running `agy --dangerously-skip-permissions`                            | worker continued                                      | stays denied                                                                                                        |
| 10    | 12-13 19:00       | 1504          | claude | classifier denial (Destructive)           | Bash       | `python3 - <<EOF` editing `view.go`                                                        | worker continued                                      | stays denied                                                                                                        |
| 11–12 | 12-09 18:42       | 2169          | claude | take-over ×2                              | —          | nothing pending                                                                            | resumed within seconds                                | unchanged (manual escape hatch)                                                                                     |
| 13    | 12-10 06:33       | 2180          | claude | take-over                                 | —          | nothing pending                                                                            | resumed within a minute                               | unchanged                                                                                                           |
| 14    | 12-10 10:25–11:14 | 3106          | claude | take-over (49 min)                        | —          | owner typed `continue` in the TUI                                                          | resumed                                               | unchanged: steering, not approval                                                                                   |
| 15    | 12-13 18:11–19:54 | 2228          | claude | take-over (1 h 43 min)                    | Bash       | between `git push` and `gh pr create` (the create ran around the pause; no escalation row) | PR #2231 opened; window held a fleet slot after merge | push and PR create: class G1/G2 if ever escalated; the slot problem named in section 3                              |

Every take-over's `pause` row names the supervisor's own process as peer (the pane key); none references a request id
(measured).

Pre-soak reference (measured, pane lane, worker-authored `permission:` blocks 11-25 → 12-07): force-with-lease ×2 (10, 3035) stay denied; `crew msg` review seam ×2 (244, 1940) → G3 via H7; `gh pr create`/commit with
`ALLOW_PUSH_WITHOUT_DESLOP=1` (1809) stays denied; `gh pr edit --body-file` (286, Sensitive Information Leakage) → G2 only
if the leak guard passes it; compound bash (1470), fixture edits (1879), scratch tmux run (2001), console sign-in (1811)
stay denied.

Totals (measured): of 15 soak events (2 gate escalations, 8 classifier denials, 5 take-overs), the design changes 1 for
certain (row 2, by G4). Row 3 is removed only through H7 and only if the seam is posted in the protocol's canonical form;
1457's actual command (`h=$(git rev-parse HEAD) && crew msg … "{\"seam\":…}"`) is compound and has a `$(…)` the G3
tokenizer refuses, so as issued it stays denied. The pre-soak `crew msg` seams (244, 1940) were pane-lane calls with no
journaled argv: "removed if canonical, else unchanged". The rest are correct denials or owner-initiated take-overs.
Escalation volume is already low; the gains are removing a dead approval channel and a clear deny-and-re-dispatch fallback.

Reproduction commands (measured on this host; `J` = `~/.local/state/crew/crews/*/sup/*/journal.jsonl`, `L` =
`~/.local/state/crew/crews/1796128187-2191556/events.jsonl`). The journals are live: a run after the window end counts the
supervisors started since, so restrict `t` to the window to match the numbers above.

```sh
cat $J | jq -r '.kind' | sort | uniq -c                                  # row kinds
cat $J | jq -r 'select(.kind=="start") | .engine' | sort | uniq -c       # 50 claude, 1 pi
cat $J | jq -r 'select(.kind=="approver") | .fingerprint' | sort | uniq -c  # 51 none
cat $J | jq -c 'select(.kind=="escalate" or .kind=="answer" or .kind=="expired")
  | {t, worker, kind, tool, req, verdict, reason}'
cat $J | jq -c 'select(.kind=="pause") | {t, worker, peer_comm, descendant}'
jq -r 'select(.body.source? == "sup") | [(.ts/1000|todate), .from, .body.state, .body.detail]
  | @tsv' "$L"
```

and the classifier-denial pairing, run per journal file with `jq -s -c -f pair.jq "$f"`:

```jq
reduce .[] as $r ({starts: {}, out: []};
  if $r.kind == "tool_start" then .starts[$r.tool_use_id] = $r
  elif $r.kind == "tool_result"
       and (($r.text // "") | test("auto mode classifier")) then
    .out += [{t: $r.t, worker: $r.worker, tool: .starts[$r.tool_use_id].tool,
              cmd: (.starts[$r.tool_use_id].command // "" | .[0:150]),
              reason: ($r.text | capture("Reason: \\[(?<r>[^]]+)\\]").r)}]
  else . end) | .out[]
```

## 1. Request classes the policy allows unattended

### Who reaches `Decide`

Read in code. For **claude**, `Decide` sees: classifier asks, whose `decision_reason_type` is not `workingDir`; they escalate
before any per-kind baseline (`crew/internal/sup/policy/decide.go:101-103`). Working-dir requests (outside-root file calls)
go to the read and write baselines. Questions and plan approvals escalate as answer requests. In the soak (measured), 0
requests of any of these kinds arrived: under `--permission-mode auto` the classifier settled every call, so the policy
neither allowed nor denied a single claude call. For **pi**, `Decide` sees every call. `bash` is already allowed wholesale
(`decide.go:112`, "pi bash baseline"), web tools escalate (`decide.go:116-117`), and MCP tools are allowed.

So for claude the classes below matter only where an allow can fire before the classifier (point (b) below); for pi the
grammars are a best-effort lexical tightening, not a new allow.

### Two enforcement points

- **(a) Inside `Decide`.** Placed before the classifier-ask check (`decide.go:101-103`) and before `claudeBash`'s
  recent-denial check (`decide.go:271-272`); otherwise no claude class ever fires. For pi the same grammars add a lexical
  deny of the out-of-scope forms (force push, another branch, `gh pr merge`), best effort, as all pi-bash rules are.
- **(b) Ahead of claude's classifier.** A `PreToolUse` hook, shipped in the dispatcher plugin (Nix-store immutable) and
  installed by the dispatcher's `--settings` layer, answers allow for the same grammar (phase H7). The hook is a child of
  the claude child, so it cannot read the supervisor's memory. Its scope source is a new read-only socket verb, `scope`,
  that returns the pinned `{branch, worker id, crew id, slug, push url, base}`. The verb is open to descendants (uid check
  only); it grants nothing and holds no secret. The hook finds the socket through `CREW_WORKER_ID` and the sup dir, both
  fixed in claude's own environment at launch, which a Bash call cannot change for later hook runs. No scope file is
  written.

Residuals that (b) adds, stated per class in the threat table:

- A same-uid process can replace the sup socket and answer `scope` with its own values (the relay residual of redesign
  3.7.1; it needs tampering with the protected sup dir).
- A worker can add its own allow-all `PreToolUse` hook to `~/.claude/settings.json`, which `--setting-sources user` still
  loads. This exists today; the classifier decides that bash write.
- Whether a hook `allow` pre-empts the auto-mode classifier at all is **inference**, checked by gate VH (section 4).

### Trusted scope

`policy.Context` has `Branch`, `WorkerID`, `Work` and `CrewDir`; it has no origin URL or repo slug
(`crew/internal/sup/policy/policy.go:39-55`, read in code). Every git config a worker can reach is worker-writable: the
repo's common `.git/config` is shared by all worktrees (`git remote set-url`, `remote.origin.pushurl`,
`url.*.pushInsteadOf`, `gh repo set-default`'s `remote.<n>.gh-resolved`), and so is `~/.gitconfig`. A value `dispatch`
reads from origin at dispatch time is therefore only as trusted as the last worker of that repo.

The pin comes from a dispatcher-owned record (phase H2): a new dispatch config key `repos.<path>.{slug,push_url}` that is
**locked-only**, stricter than `grantRoots` (no env var either). Dispatch config merges base, user, locked, env
(`docs/policy-presets.md:156-157`), and the user layer (`~/.config/dispatcher/settings.json`) is writable by the worker's
uid, also through `dispatch-config set`, which refuses only `policy.*` (`adapters/core/dispatch-config.sh:463-464`). So H2
adds `repos` to `strip()` (`adapters/core/dispatch-config.sh:426-437`, with the security comment at `:28-31`), which drops a
base- or user-layer copy with a warning, and makes `dispatch-config set|unset` refuse `repos.*`. The locked layer is the
home-manager-generated file baked into the build (read-only in the Nix store).

`dispatch` passes the record, plus the PR base (the stacked base or the default branch), on the `crew sup run` line,
refuses `--headless` when the current origin differs from it (naming both), and the supervisor pins the values in memory
before it starts the child. A repo with no entry gets no G1/G2 allows; they deny with a reason, as in section 2.

Threat statement for the record itself:

- On a home-manager build only the owner's switch changes it. A worker that edits the owner's nix-config checkout changes
  nothing until the owner switches.
- On a build without home-manager, the locked file is whatever `DISPATCH_LOCKED_SETTINGS` names in the dispatcher's own
  environment (`adapters/core/dispatch-config.sh:446-451`). A worker cannot set that for the dispatcher's process, but it
  can point it at a file it wrote if it launches `dispatch` itself out of tree. That is redesign 3.7.1's unsupervised-engine
  residual; no approval is involved.

### Why `ParseCommand` cannot be used, and the new tokenizer

Classes G1 to G3 cannot use `ParseCommand` (`crew/internal/sup/policy/grammar.go`). Its `simpleCommand` admits only `cat`,
`head`, `tail`, `wc`, `grep`, `rg` and `ls` (`grammar.go:228-230`), and its lexer refuses `"`, `$`, `(`, `#` and newline
(`grammar.go:89-139`). The protocol's own `crew msg "$CREW_WORKER_ID" "review:$(crew id)" '{…}'` cannot even be tokenised.

Phase H4 adds a tokenizer that extends the lexer with double quotes holding no `$`, backtick or `\`, and accepts exactly two
expansions as fixed tokens: `"$CREW_WORKER_ID"` (resolved to `Context.WorkerID`) and `"…:$(crew id)"` (resolved to the crew
id). Every other `$`, backtick, `$(` or `<<` is refused. PR text goes in a single-quoted `--body` word or a `--body-file`.
Each class is then a single simple command, optionally piped into read-grammar filters (`tail`, `head`, `grep`); no
env-assignment prefix; no `-c`, `--config`, `GIT_*`, `GH_*`; no `;`, `&&`, `||`. The protocol already writes its `crew`
calls this way; if any protocol command form must change to match, phase H4 changes it (routed off claude).

### The classes

- **G1 `git push` to the worker's own branch.** `git push [-u|--set-upstream] [-q] origin <ref>`, with `<ref>` exactly
  `HEAD:refs/heads/<branch>` (explicit destination, no `+`) and `<branch>` = `Context.Branch` (full refs, so a same-named
  tag cannot stand in). A bare `HEAD` or bare `refs/heads/<branch>` is refused: a refspec without `:<dst>` takes its
  destination from `remote.origin.push`, and that mapping keeps a `+`, so a planted `+refs/heads/<branch>:refs/heads/main`
  turns an allowed push into a force-push to `main` (tested in a temp repo by the review, git 2.56). `git symbolic-ref HEAD`
  must equal `refs/heads/<branch>` at decide time (HEAD is still the source).
  `git remote get-url --push --all origin` (which applies `insteadOf`) must print exactly one line, equal to the pinned
  URL; plain `--push` shows only the first push URL while `git push` pushes to every one. The effective config must set
  none of `core.sshCommand`, `core.gitProxy`, `remote.origin.receivepack`, `remote.origin.proxy`, `remote.origin.push`,
  `remote.origin.mirror`, `push.followTags`, `push.recurseSubmodules`, `push.pushOption`, `submodule.recurse` and
  `core.hooksPath` outside the repo default; each lets an allowed push run code or reach a host or ref the worker chose.
  Only when the pinned URL starts with `http://` or `https://`, the check also covers `http.proxy`,
  `http.curloptResolve`, `http.sslVerify=false`, `http.sslCAInfo` and `http.sslCAPath`, each read with
  `git config --get-urlmatch <key> <pinned URL>` because git also reads URL-scoped `http.<url>.<key>`: exit 0 is a deny (for `http.sslVerify`, only when the value is `false`),
  exit 1 is unset, any other exit is a deny. An ssh or scp-form pin (this repo's origin is `git@github.com:…`) skips
  these keys: ssh transport ignores them, `--get-urlmatch` exits 128 on an scp-form URL (measured), and
  `core.sshCommand` is already checked. Other `push.*` and remote-selection keys stay allowed:
  `push.default`, `push.autoSetupRemote`, `remote.pushDefault` and `branch.<b>.pushRemote` have no effect on
  `origin HEAD:refs/heads/<branch>`, and the owner's own config sets the first two (measured). Refused: `--force`, `-f`, `--force-with-lease`, `--force-if-includes`, a `+` refspec, `--delete`/`-d`,
  `--mirror`, `--all`, `--tags`, `--follow-tags`, `--recurse-submodules`, `--no-verify`, `-o`/`--push-option`,
  `--receive-pack`/`--exec`, any other remote or URL. The repo's git pre-push hook still runs. That hook is code the
  worker's tree controls (as `adapters/core/dispatch-migrate.sh` notes for the dispatcher's own push), so an allowed push
  also runs any hook the worker wrote; the deslop gate is not a git hook (it is a Claude `PreToolUse` guard plus the crew
  deslop seam) and is unaffected (read in code). These git checks run at decide time, so config changed between the check
  and git's own read (a background Bash call or a subagent) slips past them; they are a tripwire, not a lock.
- **G2 `gh pr create|edit|view` for the worker's own PR.** Every G2 command carries `--repo <pinned slug>` (the flag
  outranks gh's remote resolution: `gh-resolved`, `upstream`/`github` remotes, `branch.<b>.remote`; the precedence is read
  in gh's manual and stays **inference** until H4's test pins it), and `gh pr create` also carries `--head <branch>`.
  - `gh pr create` flags: `--title/-t`, `--body/-b` (single-quoted), `--body-file/-F` (resolved path inside the worktree or
    the artifacts dir), `--base/-B` (= the pinned base), `--assignee/-a @me`, `--draft/-d`. The current branch must be
    `Context.Branch`.
  - `gh pr edit <N>` with `--title`, `--body`, `--body-file` only. The supervisor resolves `<N>` on the pinned repo (its own
    `gh pr view <N> --repo <slug> --json headRefName`), and its head must be the worker's branch.
  - `gh pr view [<N>|<branch>] --repo <slug> [--json …] [--jq …]` for the worker's own PR only (task scope; a later phase
    may widen read-only `view`).
  - The body text and any `--body-file` content pass the public-leak guard (new `policy.Guards` field, phase H3; today
    `Guards` holds only `SecretRead`, `TmuxServer`, `Bash`, `Env` and `Timeout`, `policy.go:29-35`). The guard's "skipped"
    notice (scanner missing) counts as deny.
  - Refused: `--repo` other than the pin, the `-R` spelling of another slug, `--web`, `merge`, `close`, `reopen`, `review`,
    `comment`, `gh api`, `gh repo`, any `GH_REPO`/`GH_HOST`/`GH_TOKEN` prefix.
- **G3 `crew` verbs on the worker's own id.** `crew status <self> …`; `crew msg <self> <to> <body>` with `<to>` one of
  `dispatcher:<crew>`, `review:<crew>`, `metrics:<crew>`, `retro:<crew>`, `role:<branch>:<role>`; `crew inbox <self>
[--since N]`; `crew await <self> [--from …] [--timeout N]`; `crew id`; `crew verify`; `crew ci wait <N>`. `<self>` =
  `Context.WorkerID`; the literal `"$CREW_WORKER_ID"` expansion is resolved against it. Refused: every other `crew` verb, in
  particular `crew sup *`, `crew policy attach|accept|set`, `crew merge`, `crew reply` and `crew remote-run`.
- **G4 pi `subagent`.** Mapped to `ToolSession` in the pi table (`crew/internal/sup/capability/capability.go`, where `todo`
  is mapped at `:279`). `ToolSession` is allowed by name with no input inspected (`decide.go:123-124`); `ToolBash` would
  deny `subagent`, since the bash screen requires a `command` field (`decide.go:148-151`). The decision row's reason names it
  a subagent. Justified because pi bash can start the same `pi -p` child itself; superseded when phase P4's subagent request
  path (redesign 3.3) gates the child.
- **P: plan exit.** Today a plan approval is an `allow_once` through the approver gate (`crew/internal/sup/verbs.go:580-581`,
  `:621-628`). With no secret, the policy answers it itself.
  - claude: `allow_once` only when the child was launched in `auto` and leaving plan mode returns it to `auto`. That
    return is **inference and doubtful**: the recorded plan transcript
    (`crew/internal/sup/testdata/transcripts/claude-plan.jsonl:15`, `:18`) shows a plan-mode launch reporting
    `permissionMode: default` after `ExitPlanMode` and the next `Write` arriving as `can_use_tool`. Phase H1 therefore
    carries verification gate VP: in a throwaway worktree, launched `-p --permission-mode auto`, the model enters and exits
    plan mode; which mode follows? Passing means allow. Failing means the policy denies `EnterPlanMode`/`ExitPlanMode` with
    a reason ("headless workers do not use plan mode; continue in auto"), which the worker protocol already implies (no
    plan-mode skills). Claude classifies only `ExitPlanMode` as `ClassPlan` (`crew/internal/sup/claude/frames.go:236-243`),
    so VP also records whether `EnterPlanMode` reaches `can_use_tool`. If it cannot be refused, the deny reason for
    `ExitPlanMode` tells the model it stays read-only and should post `blocked`, and the dispatcher re-dispatches it. H1 adds `Context.LaunchMode`, fed by a `crew sup run` flag the launch line sets.
  - pi: its plan class is the plan extension's "Execute" choice (`crew/internal/sup/pi/frames.go:253-258`). pi has no
    permission mode, so executing returns to the every-call gate and the policy answers `allow_once`.
  - Plan requests no longer escalate; `verdictFits` for `ClassPlan` keeps `deny` only.

### Threat table

Same-uid threat rows in the style of redesign 3.7.1. Every row carries that section's residual: a same-uid worker can stop
its supervisor and run its own, or start an unsupervised engine out of tree.

| class                       | scope source (a) in Decide                                            | scope source (b) in the hook | what a same-uid worker can still do                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                   | trace                                             | verdict                                          |
| --------------------------- | --------------------------------------------------------------------- | ---------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------- | ------------------------------------------------ |
| G1 `git push`               | the H2 pin and `Context.Branch`                                       | the `scope` verb             | push any content to its own branch (its job); run a pre-push hook it wrote, with the push; a git config key not on the checked list that runs code at push time is allowed with the push (the allow carries git config's trust, as the classifier's does today); change config between the decide-time check and git's read (TOCTOU; the checks are a tripwire); redirect or proxy the push through non-git transport config such as `~/.ssh/config` (`ProxyCommand`, `HostName`), which is same-uid writable and outside these checks; an added push URL, a `remote.origin.push` mapping, or a checked key set at decide time is a deny; push out of tree (3.7.1's residual, no approval involved); under (b), a relayed `scope` socket or a planted user-scope hook | journal `decision` row with the argv              | allow                                            |
| G2 `gh pr create/edit/view` | the pin, the branch, and GitHub's answer for `<N>` on the pinned slug | the same, through `scope`    | put misleading text in its own PR (review gate; same as today); leak through encodings the pattern guard misses (same as the classifier today); swap a `--body-file` between the guard's read and gh's read (TOCTOU; the guard is a tripwire); `--repo` other than the pin is a deny                                                                                                                                                                                                                                                                                                                                                                                                                                                                                  | journal `decision` row with the argv              | allow, with the guard                            |
| G3 `crew` verbs on own id   | `Context.WorkerID` and the crew id                                    | `scope`                      | post a false status or seam under its own id (bus `from` is self-asserted, B8). Allowing `review:` seams ahead of the classifier makes `crew status pr_open`'s seam gate fully self-attested, which is likely why the classifier called 1457's post Undermining Oversight; under (a) alone nothing changes for claude, since the classifier still decides first                                                                                                                                                                                                                                                                                                                                                                                                       | journal `decision` row with the argv; the bus row | allow under (a); under (b) the owner's call (H7) |
| G4 pi `subagent`            | (a) only                                                              | none                         | the child runs ungated at pi-bash trust, exactly what pi bash allows today                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                            | journal `decision` row naming the subagent        | allow until P4                                   |
| P plan exit                 | (a) only                                                              | none                         | claude: if VP passes, the worker leaves plan mode without a human (it could have stayed out of it) and the plan critic remains the review; if VP fails, plan mode is denied outright. pi: executing returns to the every-call gate                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                    | journal `decision` row                            | as VP decides for claude; allow for pi           |

### Considered, not recommended

- **claude WebFetch/WebSearch.** Exfiltration through URLs and a prompt-injection ingress; 0 measured.
- **Reads outside the roots.** The dispatcher grants dirs with `--add-dir`.
- **MCP tools.** The settings decide first; 0 measured.
- **`gh pr view` of other PRs.** Harmless but outside the task's scope; a later phase.
- **pi `fetch_content` and `web_search`.** They become a hard deny under section 2 (today they escalate and expire, since no
  host has a key). Accepted, with 0 measured uses; revisit with V2 data.

## 2. Everything else, with no human secret

### The flow

`Decide`'s permission path stays as it is. Its `escalate` outcome is the contract that the shared case table
(`crew/internal/sup/policy/testdata/cases.json`, 58 `escalate` rows, run by `cases_test.go`) and the pane lane rely on:
the grammar rows of that table also run through `tests/permission-check.bats` against `permission-check.sh`, and trust
pin SP11 (`tests/trust-pins.tsv`, the unresolvable-path escalate in `decide.go`) pins it. If `Decide` itself returned deny, those rows would flip and the pane-lane parity test would fail, or the Go and bash lanes
would stop sharing one contract (read in code).

The supervisor converts instead. In `Run.decide` (`crew/internal/sup/run.go:267-274`) a `ClassPermission` request whose
outcome has `Escalate` set is delivered as a deny; questions still go to `r.escalate`. Plan requests no longer reach this
path (section 1, class P). So the pane lane keeps its refusals and the headless lane never waits for a human.

Any permission request outside section 1 and the baselines is therefore denied with this reason:

```text
outside the unattended policy: <class> — post blocked "permission: <tool> <summary>" and wait for the dispatcher
```

The worker follows the permission-block path it already has (worker protocol, "Report to the bus"), the same one a
classifier denial uses (measured: rows 3, 4 and 8 of the measurement table ended in a `permission:` block). The
dispatcher then has these levers (read in code and in `docs/policy-presets.md`):

- `--add-dir <dir>` re-dispatches the worker with an out-of-tree directory granted.
- `--owner-auth` records an owner-approved action that the classifier gates.
- Presets are not tool grants: they cover `merge`, `follow-ups`, `idle-pickup` and `deploy`. A tool-grant record exists
  only if a later phase defines one.
- Or the dispatcher asks the owner in chat.

Questions still escalate. The dispatcher answers them with the `respond` verb's `answer` (it may already; redesign 3.8
step 5) and relays the owner from chat when the answer is the owner's. No take-over is offered as part of any of this.

### Comparison

Every row carries redesign 3.7.1's residual: a same-uid worker can stop its supervisor and run its own, or start an
unsupervised engine out of tree. The rows list what else it can still do (inference from 3.7.1 unless marked).

| option                           | what a same-uid worker can still do                                                                                                                                                                                                                                                                                                                                      | owner friction                                 | remote and away                                                                    | build cost                                                                | verdict                                            |
| -------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ | ---------------------------------------------- | ---------------------------------------------------------------------------------- | ------------------------------------------------------------------------- | -------------------------------------------------- |
| Deny + re-dispatch (recommended) | There is no approval channel, so nothing to forge, sniff or replay. It can still stop its own supervisor and run its own, or run a denied command out of tree (3.7.1's residual, unchanged), or post a misleading `permission:` line (the dispatcher reads the journal's request, not the line).                                                                         | One chat answer, or none.                      | Works: the worker waits within its 24-cycle block budget (B1 in the redesign doc). | Small: H1.                                                                | Recommended.                                       |
| Houston one-tap passkey          | It cannot forge a WebAuthn assertion, but it can replace the registered credential's public key for later supervisors (same uid), tamper with the same-uid houston server so the phone shows benign text while the challenge binds the real digest, and flood the owner with requests. It can also stop its own supervisor and run its own, or run out of tree.          | A phone tap per request, plus registration.    | Needs houston reachable and a push channel.                                        | Large: houston UI, WebAuthn verification in Go, push, credential storage. | Rejected: not justified by 2 measured escalations. |
| OS keyring or biometric          | An unlocked Linux Secret Service keyring is readable by any same-uid process over D-Bus, which is 3.7.1's rejected candidate A again. polkit/fprintd or macOS Touch ID gate the requesting process, and a replaced supervisor simply skips the gate; the dialog text is partly the requester's. It can also stop its own supervisor and run its own, or run out of tree. | A touch per request, at the desk.              | Fails on an ssh or headless host: no agent shows the dialog.                       | Medium per OS.                                                            | Rejected.                                          |
| Approver key (status quo)        | Pty sniffing, offline guessing of the passphrase and verifier replacement (3.7.1), plus stopping its own supervisor and running its own, or running out of tree.                                                                                                                                                                                                         | A passphrase per allow; the owner rejected it. | Needs a terminal on the host.                                                      | Already built; to be removed (section 3).                                 | Rejected by the owner.                             |
| Take-over as the approval path   | The TUI runs at pane-lane trust: a worker can take itself over and type into the window (3.7.1), as well as stop its own supervisor and run its own, or run out of tree.                                                                                                                                                                                                 | A window to attend per request.                | Needs the window; it holds a fleet slot while open (row 15).                       | Small, but it already exists.                                             | Rejected as an approval path.                      |

### Recommendation

Deny, block and re-dispatch. The soak has 2 escalations in 51 supervisor starts and 0 claude requests (measured), so the
human-secret channel guards almost nothing, while every alternative in the table adds a forgeable or phone-dependent
step that a same-uid worker can route around by running out of tree. Denying with a reason turns a dead channel into the
path the dispatcher already handles for classifier denials, leaves the pane lane and the case table's permission and grammar rows unchanged (H1 changes only the two plan rows and `base-pi-unknown-tool`), and costs one
conversion in `Run.decide`.

## 3. The approver key and take-over

### Remove the approver key

Remove it; do not keep it off by default. 0 of 51 supervisors pinned a key (measured). The code is a security surface
(verifier parsing, `/dev/tty` reads, signature checks) with no user. Keeping it would invite the passphrase back as the
"real" path. And `docs/policy-presets.md` phase 3 ("approver-key signatures for widening attach") must change to the
terminal gate it already uses.

The footprint is the full hit set of `rg -il approver --glob '!docs/diagrams/**'` (read in code), each path with its
disposition:

| hit                                                                                                                                                                                                               | disposition                                                                          |
| ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------ |
| `crew/internal/sup/approver/approver.go`, `approver_test.go`                                                                                                                                                      | delete                                                                               |
| `crew/internal/sup/approver_cli.go`, `approver_cli_test.go`                                                                                                                                                       | delete                                                                               |
| `crew/internal/sup/cli.go` (`pinApprover`, `selectPolicy`'s `ApproverFile`, `approverField`)                                                                                                                      | rewrite: drop the pin and the field                                                  |
| `crew/internal/sup/client.go` (passphrase prompt, `confirmAllow`, refusal text naming take-over)                                                                                                                  | rewrite: allow verbs refused locally with the new text                               |
| `crew/internal/sup/verbs.go` (`respond`'s allow branch, `:621-628`; `verdictFits`)                                                                                                                                | rewrite: deny and answer only                                                        |
| `crew/internal/sup/server.go` (pinned key, `approver` in `status`/`show`)                                                                                                                                         | rewrite                                                                              |
| `crew/internal/supctl/wire.go` (`Approval`, `Approver` fields)                                                                                                                                                    | keep fields decoded and ignored for skew, or delete; this note picks keep-and-ignore |
| `crew/commands.go` (`Approver supApproverCmd` field `:701`, `supApproverCmd`/`supApproverInitCmd` types `:754-759`, `supUsage` `:1034`), `crew/main.go` (verb wiring)                                             | delete the verb types; rewrite usage                                                 |
| `crew/internal/entry/texts/sup.txt` (usage and help lines naming the approver)                                                                                                                                    | rewrite                                                                              |
| `crew/internal/sup/policy/policy.go` (`ApproverFile`), `protect.go` (protected target and pi-bash needles, `:309-315`)                                                                                            | delete the field, target and needles                                                 |
| tests: `client_test.go`, `cli_policy_test.go`, `e2e_test.go`, `run_test.go`, `server_test.go`, `takeover_e2e_test.go`, `verbs_test.go`, `policy/decide_test.go`, `policy/protect_test.go`, `crew/sup_cli_test.go` | rewrite: allow refused for every caller                                              |
| `tests/trust-pins.tsv` row SP6 (pins `case allow && !approver.Verify(`)                                                                                                                                           | replace with a pin on the new allow refusal                                          |
| skills `blocked-replies`, `remote-host` (core and every adapter copy)                                                                                                                                             | rewrite through `adapters/core` + gen-adapters                                       |
| `docs/headless-workers-redesign.md` (3.7, 3.7.1, 3.8, I5, I8), `docs/policy-presets.md` (safe attach, phase 3)                                                                                                    | rewrite in H5                                                                        |
| `docs/headless-engines-review.md`, `docs/diagrams/*`                                                                                                                                                              | historical, leave                                                                    |

After removal `respond` takes `deny` and `answer` only. It refuses an allow with `allows are decided by policy; ask the
dispatcher for a scoped grant`. `ProtocolV` is unchanged, and an older CLI's `approval` field is ignored.

### Take-over stays as a manual escape hatch

`crew sup takeover`, the pane key and the window are unchanged. Nothing (refusal text, banner, skills, dispatcher
protocol) points to take-over as the way to approve. Residuals:

- The child can take itself over and type into the window (3.7.1, "Take over itself"). It is traced by the `takeover:`
  row and by the peer fields of the `pause` row.
- The open window holds a fleet slot even after the PR merged (row 15 of the measurement table, measured). This note names
  it; the fix is out of scope.

## 4. Phased implementation plan

No code ships in this PR. Each phase merges and reverts alone. `docs/headless-workers-redesign.md` (3.7, 3.7.1, 3.8, I5,
I8) and `docs/policy-presets.md` are updated in the phases named below, not in this PR.

| id  | goal                                                                                                                                            | changes                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                  | tests                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                 | depends on                                                  | rollback                                                                                                                               |
| --- | ----------------------------------------------------------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------- |
| H1  | Deny instead of escalate, plan exit, pi subagent                                                                                                | `crew/internal/sup/run.go` (`Run.decide`, `:267-274`: a permission `Escalate` outcome is delivered as deny with the section 2 reason; questions still escalate; `Decide`'s permission path, `permission-check.bats` and SP11 are unchanged). `crew/internal/sup/policy/decide.go` (the plan self-answer at the `ClassPlan` branch, `:77-79`, before `toolKind`; the matching `cases.json` plan rows change with it). `crew/internal/sup/capability/capability.go` (pi `subagent` to `ToolSession`). `crew/internal/sup/policy/policy.go` (`Context.LaunchMode`). `crew/internal/sup/cli.go` and the headless claude launch line in `adapters/core/dispatch.sh` (pass the launch mode). `crew/internal/sup/verbs.go` (`verdictFits`: plan is deny only). Redesign doc 3.5 and 3.8 updates. Gate VP first. | `run_test.go` and `e2e_test.go` (permission escalate becomes a deny row; a question still escalates); `decide_test.go` (its unknown-tool example `subagent`, `:219`, changes); the `cases.json` plan rows `base-claude-plan` (`:171`) and `base-pi-plan` (`:187`) and the `base-pi-unknown-tool` row (`:190`); `verbs_test.go`; `crew/internal/sup/capability/capability_test.go` (`TestToolSessionOnlyPi`, `:176-197`, admits `subagent`)                                                                                                                                                                                                                            | none                                                        | Before H5 merges: revert; escalations return. After H5: revert H5 first, or accept that escalations can then only be denied or expire. |
| H2  | Trusted scope record                                                                                                                            | `adapters/core/dispatch-config.sh` gains the locked-only `repos.<path>.{slug,push_url}` key (validation; `strip()` drops base and user copies with a warning; `set` and `unset` refuse `repos.*`; keyed by the main checkout's toplevel path on the worker's host, looked up with jq `getpath(["repos", $path])` since the path holds `.` and `/`). `nix/hm-module.nix` (`lockedSettings`, `:40-41`, written at `:178`) gains the option. `adapters/core/dispatch.sh` passes slug, push URL and base on the `crew sup run` line and refuses `--headless` on an origin mismatch. `crew/internal/sup/cli.go` flags; `policy.Context` fields; the read-only `scope` socket verb (uid check only) in `crew/internal/sup/verbs.go`                                                                            | dispatch-config bats cases (a user-layer `repos` copy is ignored with the warning; `set repos.x` is refused); `tests/module.bats`; cli and policy context tests; a dispatch bats case for the mismatch refusal; a `scope` verb test from a descendant                                                                                                                                                                                                                                                                                                                                                                                                                 | none                                                        | Revert; the fields are unused.                                                                                                         |
| H3  | Public-leak guard in the policy                                                                                                                 | `policy.Guards` gains `PublicLeak`, wired like `publicLeakGuard` (`flake.nix`, `crew/main.go`)                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                           | fail-closed runner cases                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                              | none                                                        | Revert.                                                                                                                                |
| H4  | Classes G1 to G3 inside `Decide`, plus pi lexical denies; any protocol command form the tokenizer refuses is rewritten here (routed off claude) | A new tokenizer and the class grammars in a new file in `crew/internal/sup/policy/`, placed before the classifier-ask check; decide-time git checks (`symbolic-ref`, `get-url --push --all`, the config keys); the protocol command-form rewrite                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                         | Table tests per refused flag, per refused expansion, a trusted-scope mismatch, a set `core.sshCommand`, a `--repo` other than the pin, a second `remote.origin.pushurl`, a `remote.origin.push` mapping, a set `push.followTags`, a URL-scoped `http.<url>.proxy` on an https pin, an scp-form pin with no proxy set allowed, a global `http.proxy` on an ssh pin allowed, a bare `HEAD` refspec, a push still allowed with `push.default=current` and `push.autoSetupRemote=true` set, and the protocol's canonical `crew msg` seam form accepted; one gh precedence test (`--repo` against a planted `gh-resolved` remote, in a temp repo with a fake `gh` on PATH) | H2, H3                                                      | Revert; requests fall back to H1's deny, or escalate without H1.                                                                       |
| H5  | Remove the approver key                                                                                                                         | The footprint table in section 3; trust pin SP6 replaced; skill text through `adapters/core` + gen-adapters, routed to a pi or local worker (claude classifiers block protocol and skill edits); redesign 3.7, 3.7.1, I5, I8 and `docs/policy-presets.md` updated; `client.go`'s take-over refusal text changes here                                                                                                                                                                                                                                                                                                                                                                                                                                                                                     | Tests rewritten (`respond` refuses allow); the SP6 replacement pin                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                    | H1 merged first (plan approvals must stop needing an allow) | Revert.                                                                                                                                |
| H6  | Take-over reframed; dispatcher handling                                                                                                         | The pane banner text in `crew/internal/sup/pane.go`; the watchdog and blocked-replies skills and the dispatcher protocol treat a policy `permission:` block like a classifier one (re-dispatch with a grant or ask the owner) and stop pointing to take-over for approvals; routed off claude                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                            | Text only; the existing skill and protocol checks                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                     | none                                                        | Revert.                                                                                                                                |
| H7  | Optional, owner decision: the classifier-side `PreToolUse` hook for G1 to G3 in the dispatcher plugin, reading its scope from the `scope` verb  | The hook in the dispatcher plugin; installation through the `--settings` layer. Gate VH first                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                            | Hook unit tests against the `scope` verb; the VH measurements                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                         | H2, H4 (shared grammar)                                     | Unregister the hook.                                                                                                                   |

### Verification gates

- **VP (in H1).** In a throwaway worktree, launched `-p --permission-mode auto`, the model enters and exits plan mode.
  Record which permission mode follows `ExitPlanMode`, and whether `EnterPlanMode` reaches `can_use_tool`. Pass: the policy
  allows the plan exit. Fail: the policy denies it with the reason in section 1.
- **VH (in H7).** In a throwaway worktree under `-p --permission-mode auto`: does a hook `allow` pre-empt the classifier,
  does the hook fire for Task subagents, and does `--setting-sources user` keep the worktree from overriding it? A failure
  drops H7.

Order: H1 ∥ H2 ∥ H3 ∥ H6 → H4 (after H2, H3) → H5 (after H1) → H7 (after H2, H4)
