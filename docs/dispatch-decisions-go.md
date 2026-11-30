# dispatch.sh decisions to Go (design C revisit)

**Purpose.** Re-measure the trigger `docs/dispatch-redesign.md` named for a larger move and, because it fires, plan design C: Go makes `dispatch`'s decisions, bash keeps the side effects. Issue: #1970, part of #1660. This revisits "What would change this recommendation" in `docs/dispatch-redesign.md`.

**Status.** Proposal, not implemented. This document changes nothing in `adapters/core/`, `crew/`, the tests or `flake.nix`.

**Pinned revision.** `5168e46a`. Every `path:line` citation and every size is at this commit. Check a citation with `git show 5168e46a:<path>`. History citations written as "`path:line` at `<hash>`" refer to that commit instead. Line numbers stay valid at the pin after `main` moves; they do not track `main`.

**Conventions.** "Measured" means counted at the pin or over the stated commit range with the stated command. "Estimated" means projected from a measured base with the stated method. New names in section 3 (`crew dispatch-plan`, `crew/internal/dispatchplan`, the slices) do not exist yet.

**Why a new document.** Every citation in `docs/dispatch-redesign.md` resolves at `e9da5bef`, and `dispatch.sh` has since lost 1,030 lines to the role-watch port (measured, `ba176df8`) and gained 1,938 in the 32 commits since S9 (measured, section 2). Revising that document in place would mix two pins in one file, and a reader could no longer trust any line number in it. The original stays as the record of what was decided at `e9da5bef`; this one carries the numbers at `5168e46a`. The original links here from its Status line and from "What would change this recommendation".

## 1. Inventory

### File sizes

Measured with `git show <rev>:adapters/core/<file> | wc -l`.

| File                                | `e9da5bef` | `5168e46a` |  Delta |
| ----------------------------------- | ---------: | ---------: | -----: |
| `adapters/core/dispatch.sh`         |      7,353 |      7,003 |   -350 |
| `adapters/core/dispatch-resume.sh`  |      2,042 |      1,493 |   -549 |
| `adapters/core/launcher-common.sh`  |     absent |      1,676 | +1,676 |
| `adapters/core/dispatcher.sh`       |      1,359 |      1,546 |   +187 |
| `adapters/core/lead-launcher.sh`    |        322 |        238 |    -84 |
| `adapters/core/dispatch-notify.sh`  |        190 |        210 |    +20 |
| `adapters/core/dispatch-migrate.sh` |     absent |        666 |   +666 |
| Seven-file total                    |     11,266 |     12,832 | +1,566 |

The sourced predicate libs are `adapters/core/budget-gate.sh` (79 lines) and `adapters/core/local-models.sh` (108 lines), measured at the pin.

### Counting rule

The inventory definition of `docs/dispatch-redesign.md:15-24` is kept. Each line belongs to exactly one row. A comment block counts with the code below it. A blank separator line counts with the region it follows. A column-0 function runs from its `name() {` line to the first later line starting with `}`; `_auto_arm_gates` is a `() (` subshell function that ends at `)` (`adapters/core/dispatch.sh:4350-4368`). A one-liner counts as one line.

At the pin the file has 134 column-0 functions with 2,483 body lines (measured, an awk range script over `rg -n '^[A-Za-z0-9_]+\(\) *[{(]'`). No indented function definitions remain, so the original's "nested in the `--role-watch` arm" bucket is 0 (it was 578). The table is a segment table (each row runs from its start line to the next row's start), so coverage is exact by construction: the 26 row sizes sum to 7,003 and the unassigned remainder is 0 (measured).

Line classes of the whole file (measured, each line classed by `^\s*#`, then `^\s*$`, else code): 1,574 comment-only, 299 blank, 5,130 code. The original had 1,809, 314 and 5,230 at `e9da5bef`.

### Partition of `dispatch.sh`

Line ranges are in `adapters/core/dispatch.sh`. Size is total lines; Fn is column-0 function body lines inside the ranges (measured). The row names follow the original where the row still exists. Rows marked "new" are carved out of old rows or did not exist.

| #   | Row                                           | Ranges                                                                                            |  Size |  Fn | What is in it                                                                                                                                |
| --- | --------------------------------------------- | ------------------------------------------------------------------------------------------------- | ----: | --: | -------------------------------------------------------------------------------------------------------------------------------------------- |
| R01 | Help, usage and file header                   | 1-130                                                                                             |   130 | 107 | header, `usage`, `_dispatch_help`, `--help` arm                                                                                              |
| R02 | Argument parsing and gates                    | 131-170, 3293-3340, 3610-3737, 3750-3816, 3825-3982, 3999-4087, 4635-4643, 4906-4937, 5005-5055   |   622 |  65 | overseer refusal, helpers, `_spec_lint`, positional parse, option loop, post-loop validation, title and owner-auth, entry guard, `--add-dir` |
| R03 | Tier and model resolution                     | 171-199, 1433-1447, 1834-1850, 1861-2018, 2039-2096, 4136-4180, 4236-4344, 4412-4427, 4553-4634   |   529 | 286 | sonnet cap, model helpers and class admission, `model_gate`, class sigil, tier gate, escalation, ultra refusal                               |
| R04 | Routing, `@auto` and trials (new)             | 3281-3292, 4125-4129, 4181-4218, 4345-4411, 4428-4552, 5478-5528, 6150-6164                       |   313 |  59 | `_crew_trial`, `_auto_arm_gates`, `_auto_route_pick`, `@auto` resolution, trial draw and commit                                              |
| R05 | Advisor (new)                                 | 3742-3749, 4659-4669                                                                              |    19 |   0 | `--advisor` arm; claude-only and pair-refusal gate                                                                                           |
| R06 | Code-mode (new)                               | 3738-3741, 4644-4658                                                                              |    19 |   0 | `--code-mode` arm; claude-only, no `--chrome`, opt-in refusal                                                                                |
| R07 | Issue claim and duplicate guards              | 363-1247, 4975-4991, 5056-5063, 5073-5079, 5197-5311, 5372-5407                                   | 1,068 | 692 | mint and label helpers, branch state, claim evidence, claim index, `_claim_decide`, claim gate, issue mint                                   |
| R08 | Worktree scaffolding and trust checks         | 1337-1346, 2319-2441, 5320-5334, 5408-5447, 5453-5477, 5529-5692, 5730-5964, 5978-6032            |   667 | 178 | fetch wrappers, branch-live checks, dispatch and codename locks, `wt switch`, pre-trust                                                      |
| R09 | Engine launch                                 | 1851-1860, 2267-2278, 2539-2547, 4219-4235, 4884-4905, 4949-4974, 4992-5004, 6687-6922, 6953-7003 |   396 |  44 | fresh-seam arming, pi seed, prompt notes, engine `case` launch, restore pin, roster render                                                   |
| R10 | Role grid and role-watch spawning             | 2125-2266, 2279-2318, 2466-2538, 2761-2855, 4701-4839, 6528-6549, 6923-6952                       |   541 | 151 | grid layout helpers, `launch_role`, `watch_role`, `--reap-roles`, `--role-exited`, role topology, pane split                                 |
| R11 | `--host` remote paths                         | 3089-3121, 3155-3280, 3341-3579, 4088-4103, 4130-4135                                             |   420 | 329 | `_remote_*` helpers, `_dispatch_remote`, `--host --recover`, hand-off                                                                        |
| R12 | Reap                                          | 5312-5319, 5693-5729                                                                              |    45 |   0 | `crew reap` call, occupant reclaim                                                                                                           |
| R13 | Resume interplay                              | 3580-3599, 4938-4948, 6193-6256                                                                   |    95 |   0 | `resume` intercept, `DISPATCH_PRECHECK` exit, carried task fields                                                                            |
| R14 | `--spawn-role`                                | 2548-2760                                                                                         |   213 |   0 | the `--spawn-role` arm                                                                                                                       |
| R15 | Informational query arms                      | 2856-2887, 2950-3088                                                                              |   171 |   0 | `--engines`, `--models`, `--profiles`                                                                                                        |
| R16 | Comment posting                               | 1248-1305, 6175-6192                                                                              |    76 |  48 | `_post_dispatch_comment` and its call                                                                                                        |
| R17 | Quota, pace, fleet, slot and chrome gates     | 200-362, 1578-1776, 2019-2038, 2097-2124, 4670-4700, 4840-4883, 5064-5072                         |   494 | 311 | `pace_rule_target`, budget and absolute-limit stops, slot cap, chrome, fleet and hold gates                                                  |
| R18 | Bus, registry and dispatch-row writes         | 1306-1315, 1327-1336, 5965-5977, 6033-6149, 6172-6174                                             |   153 |  13 | `_registry_add`, `_crew_append`, claim row, identity, `dispatch` row with cohort and route stamp                                             |
| R19 | Sourced libs, dir resolution, settings load   | 1364-1432, 1806-1833                                                                              |    97 |   0 | lib sourcing, baked values, protocol, skills and pi dirs                                                                                     |
| R20 | Task document, records, grants, tracker stamp | 1777-1805, 2442-2465, 6257-6315, 6359-6462                                                        |   216 |  47 | tracker resolve, grant and lead records, `WORKER_TASK.md` stamp                                                                              |
| R21 | Tmux window creation and stamping             | 6550-6686                                                                                         |   137 |   0 | new-window, size, window and pane options                                                                                                    |
| R22 | Lane profiles                                 | 1448-1512, 1535-1577                                                                              |   108 |  72 | `_resolve_lane_profile`, `_strip_lane_notes`                                                                                                 |
| R23 | `--attach` (new)                              | 1513-1534, 3817-3824, 3983-3998, 6316-6358                                                        |    89 |  16 | `_strip_attachments`, arm, validation, copy into the artifacts dir                                                                           |
| R24 | Migrate (new)                                 | 1347-1363, 2888-2949, 3600-3609, 4114-4124, 5154-5196, 5448-5452, 6463-6527                       |   213 |  12 | `--migrate-check`, `migrate` intercept, migrate-in fetch and patch apply                                                                     |
| R25 | Layout-2 crew resolution (new)                | 1316-1326, 3122-3154, 4104-4113, 6165-6171                                                        |    61 |  30 | `_crew_log_init`, `_remote_layout_init`, `crew register --visiting`, `crew index add`                                                        |
| R26 | Stacked `--base` and `--pr` (new)             | 5080-5153, 5335-5371                                                                              |   111 |  23 | `_gh_pr_rest`, `_gh_pr_view`, `--base` and `--pr` head resolution                                                                            |
|     | Unassigned remainder                          | none                                                                                              |     0 |   0 |                                                                                                                                              |

Sum check (measured): 130 + 622 + 529 + 313 + 19 + 19 + 1,068 + 667 + 396 + 541 + 420 + 45 + 95 + 213 + 171 + 76 + 494 + 153 + 97 + 216 + 137 + 108 + 89 + 213 + 61 + 111 = 7,003. The Fn column sums to 2,483.

Judgement calls a different reader could cut differently:

- R07's range 5372-5407 starts at the `else` of the `if [ -n "$pr_number" ]` block; the `--pr` half is R26 (5335-5371), the mint half is R07, and R08's 5408-5447 sits in the same `else`.
- `_short_host` sits in the role-grid helper block (R10) although it is used everywhere.
- `_pi_month_target`, `_anthropic_credits` and `_gemini_budget` feed class admission, so they are R03. `_pace_downgrade` and `_pace_burn_weight` feed `pace_rule_target` only, so they are R17.
- R05 and R06 count the contiguous arm and gate only. Their one-line uses in other rows (cohort fields, launch arguments, the task header) stay in those rows.
- The option loop (3678-3937) is R02 except the three arms that are their own rows (`--code-mode`, `--advisor`, `--attach`).

### The four decision regions

The sizing in section 3 rests on these four. Counterparts are the same decision written in a sibling file, measured with the same function-range awk.

| Region                                          | Rows                   | Lines at the pin | Counterpart in `dispatch-resume.sh` and `launcher-common.sh`                                                                                                                                                                     |
| ----------------------------------------------- | ---------------------- | ---------------: | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| (i) Argument parsing and gates                  | R02                    |              622 | `adapters/core/dispatch-resume.sh`: overseer refusal 12-15, help 60-68, flag loop and remote target parse 261-408, header validation 548-583 (197 lines). `adapters/core/launcher-common.sh:268-283` (16)                        |
| (ii) Tier, model, effort, routing, advisor      | R03 + R04 + R05 (+R06) |        861 (880) | `adapters/core/dispatch-resume.sh`: advisor and code-mode carried 513-546, sigil and pair re-check 616-634, precheck 662-715 (107 lines). `adapters/core/launcher-common.sh:521-678` and `:1411-1553` (301)                      |
| (iii) Quota, pace, fleet, slot and chrome gates | R17                    |              494 | none of its own: the precheck block `adapters/core/dispatch-resume.sh:662-715` carries it by calling `dispatch`. The predicates live in `budget-gate.sh` and `local-models.sh`, sourced at `adapters/core/dispatch.sh:1425-1431` |
| (iv) Issue claim and duplicate evidence         | R07                    |            1,068 | none: resume skips the claim by design (`adapters/core/dispatch-resume.sh:6-8`). `adapters/core/launcher-common.sh:13-48` and `:85-129` (81 lines of shared bus and liveness helpers)                                            |

Region (ii) is 861 lines for R03 to R05 and 880 with R06 (code-mode), which the original did not have.

### Side effects that sit between decisions

A single "decide everything first" call would change the order of side effects. These are the measured interleavings the contract in section 3 has to respect.

- **Before the gates.** `crew adopt --reattach` runs at `adapters/core/dispatch.sh:4086`, before the tier, budget and pace decisions at 4553, 4688 and 4842. On a layout-2 remote half `crew register --visiting` runs at 4104-4112 too.
- **The precheck exit.** `DISPATCH_PRECHECK` exits at `adapters/core/dispatch.sh:4945-4947`. Everything above is pure validation, except the `--add-dir` check (5046-5055) and the entry guard, which sit below it and so never run in resume's precheck.
- **Fleet gates run late.** `fleet_hold_gate` and `fleet_gate` run at `adapters/core/dispatch.sh:5070-5071`, after `mkdir -p "$crew_dir"` (5038) and before the claim side effect. The comment at 5064-5066 says this is deliberate.
- **The claim is read-then-write.** `_ensure_dispatched_label` (5231) runs before the label read (5232) and the decision (`_claim_evidence` 5260, `_claim_decide` 5261). `_reclaim_apply` (5267) deletes origin branches after the decision. The `claim-issue` bus row (5290-5291) and the label add (5293) are writes before `crew reap` (5318) and the first `wt switch` (5758).
- **The duplicate-branch decision runs twice.** `_branch_live_elsewhere` runs at 5653 (unlocked, before `wt switch`) and again at 5962-5963 under the codename lock, after the switch, with `_lost_branch_race` (2397) undoing the worktree.
- **`@auto` assigns the model late.** The model-dependent gates for both arms run at 4428-4551. The draw and `crew trial assign` (5505, a state write) run at 5481-5527, after the claim writes and any issue mint. What can still fail after the draw is arm-independent, and `_dispatch_cleanup` (5468) releases the reservation. The trial commit is at 6153, after the `dispatch` row (6149).

### Main flow, and comparison with the original

The main flow starts at line 3610, the first line after the last early-exit mode arm (`migrate`, which ends at 3609). It runs to 7003, so 3,394 lines (comment-only 801, blank 124, code 2,469; measured), 48.5 percent of the file. The original's main flow was 2,274 lines by the same count (from 5080 to 7353). It holds 12 column-0 functions (286 body lines). Lines 1-3609 hold the other 122 functions and ten mode arms (`--spawn-role`, `--reap-roles`, `--role-exited`, `--engines`, `--migrate-check`, `--models`, `--profiles`, `--host --recover`, `resume`, `migrate`).

Row sizes against the original (measured). Row definitions moved, because the new rows took lines out of the old ones, so the deltas show direction, not exact change.

| Row                                  | `e9da5bef` | `5168e46a` |
| ------------------------------------ | ---------: | ---------: |
| Help, usage and file header          |        117 |        130 |
| Argument parsing and gates           |        572 |        622 |
| Tier and model resolution            |        668 |        529 |
| Issue claim and duplicate guards     |        875 |      1,068 |
| Worktree scaffolding, trust checks   |        505 |        667 |
| Engine launch                        |        744 |        396 |
| Role grid (was "and `--role-watch`") |      1,577 |        541 |
| `--host` remote paths                |        380 |        420 |
| Reap                                 |         75 |         45 |
| Resume interplay                     |         88 |         95 |
| `--spawn-role`                       |        191 |        213 |
| Informational query arms             |        172 |        171 |
| Comment posting                      |         72 |         76 |
| Quota, pace, fleet, slot, chrome     |        446 |        494 |
| Bus, registry, dispatch-row writes   |        135 |        153 |
| Sourced libs, dir, settings load     |        107 |         97 |
| Task document, records, grants       |        403 |        216 |
| Tmux window creation and stamping    |        118 |        137 |
| Lane profiles                        |        108 |        108 |
| New rows (R04 to R06, R23 to R26)    |          0 |        825 |

The role-watch arm is gone, so the role-grid row fell from 1,577 to 541. The seven new rows hold 825 lines. Both the claim row (875 to 1,068) and the gate row (446 to 494) grew.

## 2. Evidence since S9

S9 merged as `42e900c4` (#1537). The window is `git log --format='%h %ad %s' --date=short 42e900c4..5168e46a -- adapters/core/dispatch.sh adapters/core/dispatch-resume.sh`: 32 commits, 2026-11-13 to 2026-11-30 (measured). 31 touch `dispatch.sh`; `8e3080cd` touches only `dispatch-resume.sh`.

Churn, summed from per-commit `--numstat` over the 32 (measured):

| File                                | Added | Removed | Commits                                                 |
| ----------------------------------- | ----: | ------: | ------------------------------------------------------- |
| `adapters/core/dispatch.sh`         | 1,938 |     327 | 31                                                      |
| `adapters/core/dispatch-resume.sh`  |   291 |      52 | 17                                                      |
| `adapters/core/dispatch-migrate.sh` |   674 |      11 | 3 (648 of the added lines are its creation, `427b431b`) |
| `adapters/core/launcher-common.sh`  |   500 |      21 | 13                                                      |

`dispatch.sh` grew by 1,611 lines net over the window, from 5,392 to 7,003 (the endpoint diff gives the same net).

A region is a partition row (R01 to R26 above). A hunk maps to a row by its enclosing column-0 function, otherwise by its top-level arm at the pin.

### Decision rule

Fixed before measuring. The signal holds if either:

- **(a)** at least 25% of the feature commits in the window, and at least 4 commits, are collisions. One feature in four paying a repeated edit is "routine"; the floor stops a tiny window firing on one or two.
- **(b)** the S11 and S12 triggers of open decision 6 (`docs/dispatch-redesign.md:497`) each recur at least once. S11 is a claim-evidence reader defect. S12 is tier or model gate work that needed changes in both dispatch and resume.

The original names the trigger as "the **same** edits in several parts of the main flow" (`docs/dispatch-redesign.md:445`), so the headline metric is the **collision**. A collision is a feature commit whose own diff writes one decision, predicate or rule at two or more sites: parallel edits in different rows of `dispatch.sh`, or the same decision in both `dispatch.sh` and `dispatch-resume.sh` or `dispatch-migrate.sh`, or a new copy of logic that already exists elsewhere. A flag parsed in one place and consumed in another is not a collision. Neither is a value threaded through call sites of one shared helper: that is plumbing. A commit counts once. The raw "touched two or more rows" count is context only. Each of S10, S11 and S12 is also reported on its own, so a slice can fire when the whole signal does not.

### Type counts

Measured over the 32: feature 25, fix 5, chore 2, refactor 0. `47b555f8` is a feature in Go but comment-only in the launchers, so it is typed chore here; `d2a3a018` removes the dead `--role-watch` shim and is the other chore. Fix classes, by the rule at `docs/dispatch-redesign.md:88`: OBC 4 (`e46ecdf1`, `3e48f52b`, `c6ffceca`, `c2d26af3`), DUP 1 (`c2fbc7c8`), and none in IMP, ORD, RDR, CONV, SMG or UNT.

### Per-commit table

Abbreviations: res = `dispatch-resume.sh`, mig = `dispatch-migrate.sh`, lc = `launcher-common.sh`. The three file columns say whether that file changed (yes, or a dash). Collision: S strong, W weak, plumbing, or a dash.

| Commit     | Date  | Subject (PR)                                                     | Type    | Fix class | Rows in `dispatch.sh`                            | res | mig | lc  | Collision |
| ---------- | ----- | ---------------------------------------------------------------- | ------- | --------- | ------------------------------------------------ | --- | --- | --- | --------- |
| `e46ecdf1` | 11-30 | REST fallback when GraphQL rate-limited (#1950)                  | fix     | OBC       | R07, R16, R26                                    | -   | -   | -   | -         |
| `b06ed35c` | 11-30 | refuse @auto/trials/routes on deep (#1948)                       | feature |           | R03                                              | -   | -   | -   | -         |
| `d8247158` | 11-30 | read PR state through forged pr (#1947)                          | feature |           | R07, R26                                         | -   | -   | -   | plumbing  |
| `3a8df8c9` | 11-30 | name GitHub rate limits in --pr/--base (#1936)                   | feature |           | R26                                              | -   | -   | -   | -         |
| `c036c350` | 11-29 | conclude trials into routes, consume in @auto (#1911)            | feature |           | R03, R04, R18                                    | -   | -   | -   | S         |
| `56384ecb` | 11-29 | @auto sigil and routing-trial assignment (#1904)                 | feature |           | R01, R02, R03, R04, R07, R08, R10, R11, R18, R20 | yes | -   | yes | S         |
| `5e8c2ebe` | 11-29 | --reclaim overrides empty origin claims (#1895)                  | feature |           | R01, R02, R07                                    | -   | -   | -   | -         |
| `d6387d59` | 11-29 | --advisor for claude workers (#1890)                             | feature |           | R01, R02, R05, R09, R11, R18                     | yes | -   | yes | S         |
| `f64c548f` | 11-29 | cohort features on dispatch/ratings rows (#1880)                 | feature |           | R02, R11, R18                                    | -   | -   | -   | S         |
| `1597434b` | 11-26 | carry pi lead session across migrate (#1848)                     | feature |           | R09, R18                                         | yes | yes | -   | S         |
| `cf938e40` | 11-26 | pi subagents follow the lead's billing lane (#1842)              | feature |           | R09                                              | yes | -   | -   | plumbing  |
| `c2fbc7c8` | 11-26 | skip OpenRouter budget stops for direct pi ids (#1833)           | fix     | DUP       | R03, R14, R17                                    | -   | -   | -   | -         |
| `2dd093a0` | 11-25 | Gemini 4 to the pi pool with monthlyUsd gate (#1824)             | feature |           | R03, R15, R17                                    | -   | -   | -   | S         |
| `47b555f8` | 11-24 | bus phase 4, layout 2 default (#1804)                            | chore   |           | R21                                              | yes | -   | -   | -         |
| `f497301b` | 11-24 | window match bound to tmux server identity (#1805)               | feature |           | R21                                              | yes | -   | -   | W         |
| `fe9bd05a` | 11-24 | window match bound to recorded window id (#1801)                 | feature |           | R18, R21                                         | yes | -   | -   | plumbing  |
| `50fcaccf` | 11-24 | bus phase 2b, layout 2 on remote hosts (#1782)                   | feature |           | R10, R11, R14, R21, R25                          | yes | -   | yes | S         |
| `384e4383` | 11-24 | bus phase 2, layout-2 store per-crew pin (#1776)                 | feature |           | R02, R03, R07, R08, R09, R10, R11, R18, R25      | yes | yes | yes | S         |
| `2ba01dd7` | 11-24 | bus phase 1 resolver seam, row tags, same-branch refusal (#1765) | feature |           | R07, R08, R11, R18, R20                          | -   | -   | -   | plumbing  |
| `8e3080cd` | 11-20 | overseer: owner-gated spawn and workspace trust (#1694)          | feature |           | none                                             | yes | -   | yes | W         |
| `3e48f52b` | 11-19 | migrate-in retry refuses cleanly on missing scaffold (#1701)     | fix     | OBC       | R24                                              | -   | -   | -   | -         |
| `ef5b5ea0` | 11-19 | --attach FILE via the artifacts dir (#1685)                      | feature |           | R01, R02, R11, R13, R20, R23                     | -   | -   | yes | W         |
| `427b431b` | 11-18 | dispatch migrate (#1659)                                         | feature |           | R01, R07, R09, R11, R18, R20, R24                | -   | yes | yes | S         |
| `63ffb1ca` | 11-18 | auto-open the crew dash float (#1635)                            | feature |           | R09                                              | yes | -   | yes | plumbing  |
| `38f3e82b` | 11-18 | private TMUX_TMPDIR for workers (#1623)                          | feature |           | R09, R10                                         | yes | -   | -   | plumbing  |
| `c6ffceca` | 11-18 | name First action as step 1 in every launch prompt (#1622)       | fix     | OBC       | R09                                              | -   | -   | -   | -         |
| `f26086de` | 11-17 | stamp @crew_repo on worker windows (#1608)                       | feature |           | R21                                              | yes | -   | yes | plumbing  |
| `c2d26af3` | 11-17 | no add-dir trust dialog for granted protocol dirs (#1605)        | fix     | OBC       | R08                                              | -   | -   | yes | -         |
| `afaad24f` | 11-17 | pinned tmux-remux relaunch stamps (#1591)                        | feature |           | R09, R10, R13                                    | yes | -   | yes | S         |
| `a7dff96e` | 11-15 | subagent effort one rung below the session (#1570)               | feature |           | R09                                              | yes | -   | yes | plumbing  |
| `f19f5e2d` | 11-15 | opt-in --code-mode trial lane (#1566)                            | feature |           | R01, R02, R06, R09, R11, R18, R20                | yes | -   | yes | S         |
| `d2a3a018` | 11-13 | remove the --role-watch shim (#1552)                             | chore   |           | R01, R10                                         | yes | -   | -   | -         |

Notes on the fix commits (what differed for the defect not to exist):

- `e46ecdf1` (OBC): a GraphQL rate limit failed every issue and PR read and write. The fix touched 8 hand-rolled `gh` sites because no single GitHub-call seam existed; the fix created one.
- `c2fbc7c8` (DUP): budget stops refused pi leads on direct-billed ids. The gate choice per agent and model is written at each call site, and `pace_rule_target` had the exemption inline, so the new provider landed there (`2dd093a0`, one day earlier) and not at the stops.
- `c6ffceca` (OBC): the fix landed 4 times because each engine arm builds its own prompt sentence.
- `3e48f52b` (OBC): a missing case in one block (the first #1660 follow-up). `c2d26af3` (OBC): a missing case, and the fix moved pre-trust into `launcher-common.sh`.

### Collisions

14 commits, 11 strong and 3 weak (`f497301b`, `8e3080cd`, `ef5b5ea0`; weak means a one-line derivation, a copy of existing logic or a parsing convention rather than a decision). Every site below was printed from `git show <hash>:<path>` at that commit, and 13 of them (the sites of `c036c350`, `d6387d59`, `f19f5e2d`, `afaad24f` and `56384ecb`) were re-opened at their commits in a second pass, and each prints the logic named. Judgement calls kept: `47b555f8` is a chore, `8e3080cd`, `f497301b` and `ef5b5ea0` are weak collisions.

1. **`c036c350`** (S). The admitted-class set, `.classes[$a].tiers[$t] // {} | (.admits // [.class // empty])`, gets a third inline copy.
   - `adapters/core/dispatch.sh:4283` at `c036c350`: `_auto_route_pick` (R04).
   - `adapters/core/dispatch.sh:4477` at `c036c350`: the tier gate (R03).
   - `adapters/core/dispatch.sh:4255` at `c036c350`: `_auto_arm_gates` (R04).
2. **`56384ecb`** (S).
   - The tier gate's class-admission check, re-implemented for each arm: `adapters/core/dispatch.sh:4255-4256` at `56384ecb` (R04) against `adapters/core/dispatch.sh:4419` and `:4425` at `56384ecb` (R03).
   - The cohort key formula, now in three copies: `adapters/core/dispatch.sh:4317` (`auto_cohort`, R04), `:5922` (`cohort`, R18) and `:3443` (`_dispatch_remote` jq, R11, with `advisor=none` hard-coded), all at `56384ecb`.
3. **`d6387d59`** (S).
   - The advisor gate (claude-only plus pair refusal): `adapters/core/dispatch.sh:4095` and `:4099` at `d6387d59` (R05) against `adapters/core/dispatch-resume.sh:542` and `:629` at `d6387d59`.
   - The advisor launch flag: `adapters/core/dispatch.sh:6238-6240` (R09) against `adapters/core/dispatch-resume.sh:1403-1405`, both at `d6387d59`.
   - The cohort formula, extended at both sites: `adapters/core/dispatch.sh:3229` (R11) and `:5451` (R18) at `d6387d59`.
4. **`f64c548f`** (S). The cohort key formula, written twice: `adapters/core/dispatch.sh:3226` (R11, jq) and `:5428` (R18, shell), both at `f64c548f`.
5. **`1597434b`** (S). Where a pi session file lives (`<agent dir>/sessions/<cwd key>/*_<id>.jsonl`), in three files: `adapters/core/dispatch-resume.sh:964`, `adapters/core/dispatch-migrate.sh:560`, and `adapters/core/dispatch.sh:5377` and `:5383` (R18), all at `1597434b`.
6. **`2dd093a0`** (S).
   - The mapping from a class requirement to its check (`anthropic_credits`, `gemini_budget`): `adapters/core/dispatch.sh:1699-1700` at `2dd093a0` (`_model_class_admitted`, R03) against `:2671` and `:2684` at `2dd093a0` (`--models`, R15).
   - The direct-billed pi predicate, inline twice in `pace_rule_target` (`:249` and `:262` at `2dd093a0`, R17). At the pin it is still inline at `adapters/core/dispatch.sh:255` and `:268`, beside `_pi_direct_id` (`:1443`).
7. **`f497301b`** (W). The tmux server identity derivation and its conditional stamp: `adapters/core/dispatch.sh:5834` and `:5842` at `f497301b` (R21) against `adapters/core/dispatch-resume.sh:1215` and `:1236` at `f497301b`.
8. **`50fcaccf`** (S). The window-open state pin, with its session-env unset workaround and `@crew_state_home` stamp: `adapters/core/dispatch.sh:5779`, `:5794` and `:5855` at `50fcaccf` (R21) against `adapters/core/dispatch-resume.sh:498`, `:1043`, `:1089` (and `:848`) at `50fcaccf`.
9. **`384e4383`** (S).
   - Crew layout and state dir inferred from the log path: `adapters/core/dispatch.sh:1018-1019` at `384e4383` (`_crew_log_init`, R25) and `:6114` (`rr_cdir`, R09) against `adapters/core/dispatch-resume.sh:496` and `:1117` at `384e4383`.
   - The layout-2 repo-index add after a repo-tagged row: `adapters/core/dispatch.sh:2798` (`_remote_recover_row`, R11) and `:5324` (main flow, R25) at `384e4383`.
10. **`8e3080cd`** (W, a copy of existing logic). The pre-trust failure diagnosis (lock held against stale lock): `adapters/core/dispatch-resume.sh:1130` and `:1132` at `8e3080cd` copy `adapters/core/dispatch.sh:4894` and `:4896` at `8e3080cd`, which the commit leaves unchanged.
11. **`ef5b5ea0`** (W). Sentinel-paired block stripping, where the closer pairs with the nearest opener followed by its heading: `adapters/core/dispatch.sh:1199-1201` at `ef5b5ea0` (`_strip_attachments`, R23) against `:1229` at `ef5b5ea0` (`_strip_lane_notes`, R22).
12. **`427b431b`** (S).
    - The newest-session chain (the non-remote dispatch row, followed through each resume's `prev_worker_id`): `adapters/core/dispatch.sh:396` at `427b431b` (`_branch_finished`) against `:419` at `427b431b` (`_branch_release_host`, new). Both are claim readers in R07.
    - The one-day aging rule for remote rows: `adapters/core/dispatch.sh:2690` at `427b431b` (`_remote_dup_holder`, R11) against `:4281-4282` at `427b431b` (the migrated-away guard, R07, main flow).
    - The claude transcript path formula: `adapters/core/dispatch.sh:4950` at `427b431b` against `adapters/core/dispatch-migrate.sh:540` at `427b431b`.
13. **`afaad24f`** (S). The remux relaunch stamp decision (remote then pin-clear; stamp when the command is shell-safe; else pin-clear), verbatim in both: `adapters/core/dispatch.sh:5387-5392` at `afaad24f` (R09) against `adapters/core/dispatch-resume.sh:1337-1343` at `afaad24f`.
14. **`f19f5e2d`** (S). The code-mode gate (the chrome exclusion plus the opt-in refusal): `adapters/core/dispatch.sh:3601` and `:3604` at `f19f5e2d` (R06) against `adapters/core/dispatch-resume.sh:612` and `:615` at `f19f5e2d`. The claude-only predicate is in both too, as a refusal at `adapters/core/dispatch.sh:3597` and a drop at `adapters/core/dispatch-resume.sh:485`, at `f19f5e2d`.

By place (measured): 8 collisions are `dispatch.sh` against `dispatch-resume.sh` (`d6387d59`, `1597434b`, `f497301b`, `50fcaccf`, `384e4383`, `8e3080cd`, `afaad24f`, `f19f5e2d`). 5 are inside `dispatch.sh` only (`c036c350`, `56384ecb`, `f64c548f`, `2dd093a0`, `ef5b5ea0`). `427b431b` is inside `dispatch.sh` and also against `dispatch-migrate.sh`. The cohort key formula alone collided in three commits in one day (`f64c548f`, `d6387d59`, `56384ecb`).

Repeats inside one row are not counted: the `claim-issue` row is built twice in R07 (`2ba01dd7` added `repo` to both copies, `e46ecdf1` later edited both label paths), the trial-token "held" check appears twice in R04 (`56384ecb`), and the direct-billed predicate twice in R17.

### Plumbing fan-out (context, not collisions)

Values hand-threaded through many sites with no single plan or record to carry them (estimated counts where "about"):

- `384e4383`: `crew_log` replaced `$crew_dir/events.jsonl` at about 20 reader sites across the launchers.
- `50fcaccf`: `state_home` at about 13 sites.
- `38f3e82b`: `tmux_env` at 12 engine launch arms.
- `f19f5e2d`: `code_mode` at about 8 sites in `dispatch.sh` and 6 in resume.
- `d6387d59`: `advisor` at about 8 and 5.
- `2ba01dd7`: the `repo` tag at 5 row writers. `ef5b5ea0`: `--attach` at 6 sites. `fe9bd05a`: `window_id` at 3 rows.

A typed plan record would absorb part of this fan-out, but it is not what the decision rule counts.

### Triggers of open decision 6

| Trigger                                   | Fired                               | Evidence                                                                                                                                                                                                                                                                                                                                                                                                                                                                       |
| ----------------------------------------- | ----------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| S10, collisions in the main flow          | yes                                 | 6 collisions have at least one site at or after line 3610: `c036c350`, `56384ecb`, `f64c548f`, `d6387d59`, `384e4383`, `427b431b`. 2 have every site there: `c036c350` and `56384ecb` (R03 tier gate, R04 `_auto_arm_gates` and `_auto_route_pick`, R18). The other four pair a main-flow site with R11, which the main flow's `--host` branch calls                                                                                                                           |
| S11, claim-evidence reader defect         | yes (2)                             | An open defect (a #1660 comment of 2026-11-29, from `5e8c2ebe`): `_claim_origin_hit` (R07) ages a claim branch by last push, only the create arm pushes (`_push_new_branch`), and resume never refreshes it, so a resumed worker can be reclaimed. Class DUP, unfixed. And `427b431b`: a new "released to host" claim state honoured by three readers through a new reader that copies `_branch_finished`'s chain. No fix commit in the window touched a claim-evidence reader |
| S12, tier or model gate in both launchers | no on the strict reading, 1 literal | The literal instance is `56384ecb`: resume forwards `DISPATCH_TRIAL` to the precheck, where dispatch validates the token (`adapters/core/dispatch-resume.sh:714` at `56384ecb`, `adapters/core/dispatch.sh:4085` at `56384ecb`). The decision stays in dispatch, so strict S12 is 0. Adjacent: `d6387d59` re-runs the advisor-pair gate in resume (model-dependent, not the tier gate)                                                                                         |

### Raw context count

17 of the 25 feature commits touched two or more rows of `dispatch.sh` (measured, context only): `d8247158`, `c036c350`, `56384ecb`, `5e8c2ebe`, `d6387d59`, `f64c548f`, `1597434b`, `2dd093a0`, `fe9bd05a`, `50fcaccf`, `384e4383`, `2ba01dd7`, `ef5b5ea0`, `427b431b`, `38f3e82b`, `afaad24f`, `f19f5e2d`. The decision rule does not use this count: several are plumbing.

### Issues

Closes links come from the PR bodies (`gh api repos/noamsto/dispatcher/pulls/<n>`). Compressed to the issues the task names and the issues the window's feature commits closed.

| Issue                                                  | State  | Relation to the file                                                                                                                    |
| ------------------------------------------------------ | ------ | --------------------------------------------------------------------------------------------------------------------------------------- |
| #1660                                                  | open   | Follow-up tracker for the file (from #1599 and PR #1659); two items, below                                                              |
| #1943, #1950                                           | closed | GraphQL rate-limit REST fallback, `e46ecdf1`; R07, R16, R26                                                                             |
| #1947, #1944                                           | closed | read PR state through forged pr, `d8247158`; R07 `_claim_origin_hit`, R26                                                               |
| #1934, #1932                                           | closed | `3a8df8c9` (R26 rate-limit names); `b06ed35c` (R03 `@auto` refusal on deep)                                                             |
| #1908, #1898                                           | closed | routing P5 and P4: `c036c350` (R03, R04, R18), `56384ecb` (10 rows plus resume)                                                         |
| #1886, #1885, #1870                                    | closed | `5e8c2ebe` `--reclaim` (R07; spawned the open #1660 item 2), `d6387d59` `--advisor` (R05 plus resume), `f64c548f` cohort (R11, R18)     |
| #1829, #1832, #1809                                    | closed | `1597434b` pi session across migrate, `cf938e40` pi subagent lane, `c2fbc7c8` direct-billed budget stops                                |
| (PR #1824 names no issue)                              | n/a    | `2dd093a0`, Gemini 4 to the pi pool; R03, R15, R17                                                                                      |
| #1800, #1802, #1799                                    | closed | bus phase 4 comments (`47b555f8`), tmux server identity (`f497301b`), window id on rows (`fe9bd05a`)                                    |
| #1767, #1747, #1746                                    | closed | bus phase 2b, 2 and 1: `50fcaccf`, `384e4383` (9 rows plus resume and migrate), `2ba01dd7`                                              |
| #1687, #1696, #1680                                    | closed | overseer spawn (`8e3080cd`), migrate-in retry (`3e48f52b`, was #1660 item 1), `--attach` (`ef5b5ea0`)                                   |
| #1599                                                  | closed | `dispatch migrate`, `427b431b`; seven rows plus the new migrate script; parent of #1660                                                 |
| #1590, #1596, #1617, #1603, #1592, #1588, #1569, #1565 | closed | the plumbing and launch-prompt commits (`63ffb1ca`, `38f3e82b`, `c6ffceca`, `f26086de`, `c2d26af3`, `afaad24f`, `a7dff96e`, `f19f5e2d`) |
| #1428                                                  | closed | the original redesign issue; `d2a3a018` (#1552) removed the shim (open decision 3)                                                      |

Issue #1660 records two open follow-up items. Its body names earlier follow-ups #730, #1428, #1492 and #1499, all closed.

- **R24, migrate-in.** The retry fallback died on a missing scaffold file. Fixed by `3e48f52b` (#1696).
- **R07 and R08, plus `dispatch-resume.sh`.** Resume does not refresh an empty claim branch's push time (`_claim_origin_hit` against `_push_new_branch`), so a resumed worker can be reclaimed. Open. It needs a design decision: re-push on resume, or age by the newest dispatch or resume row. This is the S11 defect above. The comment on the issue says the file's follow-up threshold is tripped (6 marker issues in 30 days).

### Robustness of the count

| Reading                                                  | Collisions | Share (of) |
| -------------------------------------------------------- | ---------: | ---------: |
| As counted (strong and weak)                             |         14 |   56% (25) |
| Strong only                                              |         11 |   44% (25) |
| `47b555f8` counted as a feature, all collisions          |         14 |   54% (26) |
| Decision collisions only (the 7 design C answers, below) |          7 |   28% (25) |

Every reading is at or above 25% and at or above 4 commits. The 14 split by what would have prevented the repeat:

- **Decisions, 7, answered by design C:** `c036c350` and `56384ecb` (class admission and cohort), `f64c548f` (cohort), `d6387d59` (advisor gate across dispatch and resume, cohort), `2dd093a0` (class requirement to check), `f19f5e2d` (code-mode gate across dispatch and resume), `427b431b` (claim session chain and the aging rule). A single Go decision function called by dispatch, by resume's precheck and by `--models` holds each of them once.
- **Side-effect helpers, 7, answered by a bash shared-lib move:** `1597434b` (pi session path), `f497301b` (tmux server identity), `50fcaccf` (window-open state pin), `384e4383` (layout and state-dir inference), `8e3080cd` (pre-trust diagnosis), `afaad24f` (remux stamp), `ef5b5ea0` (sentinel strip). These are copies between dispatch and resume of code that touches tmux or files. They belong in `launcher-common.sh`, not Go. One, the layout and state-dir inference, is deleted at its cause by crew bus phase 6 and is not moved.

So design C is half of the answer. The other half is a cheap bash slice, L1 below, which takes six of the seven helper collisions. The seventh, `384e4383` (layout and state-dir inference), waits for crew bus phase 6, which deletes the layout-1 branch that makes the inference necessary.

### Verdict

Rule (a): 14 of 25 feature commits are collisions, 56%, against a threshold of 25% and 4 commits. Rule (b): S11 is 2, at least 1, but S12 on the strict reading is 0, so (b) does not hold; on the literal reading S12 is 1 and (b) would hold. The outcome rests on (a) alone, and (a) survives every exclusion in the robustness table.

**The signal holds**: 14 of 25 feature commits (56%) are collisions, against a threshold of 25% and 4 commits. Rule (b) does not hold on the strict reading, so the outcome rests on (a). Section 3 carries the design C plan.

## 3. Design C plan

### Scope

Go makes the decisions. Bash keeps every side effect.

| Moves to Go                                                                                          | Stays in bash                                                                                                                                                                                                                |
| ---------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Tier, model and effort resolution, class admission, escalation, the `@auto` pick and its arm gates   | tmux: windows, panes, stamping, role grid, the pane lane                                                                                                                                                                     |
| Advisor and code-mode gates, the cohort key                                                          | `wt`, worktree creation, locks, trust checks, pre-trust                                                                                                                                                                      |
| Pace predicate (C1); budget, absolute-limit, fleet, hold and queue gates (C2); chrome and slot (C2b) | Engine launch, launch prompts, `WORKER_TASK.md`, grants and records                                                                                                                                                          |
| Claim evidence reads, `_claim_decide`, the bundle carry, the duplicate-branch decision (C3)          | Bus and claim side effects: `claim-issue`, `dispatch` and trial rows, claim-index append, `crew trial assign`, label add, issue mint, the claim's `git ls-remote`, `_push_new_branch`, `_reclaim_apply`, `_lost_branch_race` |
| The option loop and post-loop validation (C4)                                                        | The tmux probes behind the chrome and slot gates (bash passes the holders in), protocol file gates F10 and F13                                                                                                               |

The split in one picture: bash keeps the phase order, and each decision round asks `crew dispatch-plan`.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="diagrams/2026-11-30-dispatch-decisions-go-split-dark.svg">
  <img alt="dispatch.sh phases with crew dispatch-plan decision rounds and deferred slices" src="diagrams/2026-11-30-dispatch-decisions-go-split.svg">
</picture>

A whole-file port (design A) is out of scope by owner decision. Idiomatic Go over bash parity applies (`docs/crew-go-port.md:914-916`): the contract is exit codes, refusal lines and strings agents match on exact, JSON value-equal.

### Contract

**Invocation.** One subcommand, `crew dispatch-plan <round>`, in crew-go, with `<round>` one of `model`, `gates`, `claim`, and later `args`. One round per call. Not a separate binary: `crew` is already on dispatch's run-time PATH (`rt` lists it, `flake.nix:257`), ships in the same closure as `dispatch` and `dispatch-resume`, and needs no new Nix input.

**Input.** One JSON object on stdin, built by a single bash helper from already-parsed globals and the env values bash reads today (the settings path from `dispatch-config`, the budget file, `wire_side`, the `DISPATCH_*` knobs). Go reads settings, the class catalog, the budget file and the bus files itself, read-only. The input carries `"v":1` and `"caller": "dispatch" | "resume"`. The `gates` and `claim` rounds also carry `"stage"`; at the `targets` stage the role targets that bash resolved (agent, model, effort, sigil and name per eager role) are part of the input.

**Output.** JSON on stdout. The `model` round, as an example (field list, all keys always present):

```json
{
  "v": 1,
  "round": "model",
  "agent": "claude",
  "tier": "standard",
  "model": "claude-sonnet-5-5",
  "effort": "medium",
  "escalated_from": null,
  "class": "standard-default",
  "cohort": "claude/standard/none/...",
  "route": { "arm": "A", "trial": "t-2026-11-29-1", "token": "..." },
  "advisor": null,
  "code_mode": false,
  "notes": ["dispatch: ..."]
}
```

`route` is `null` when no `@auto` draw applies. `escalated_from` is the model the escalation hop replaced, or `null`. `notes` are lines that bash prints to stderr unchanged. The example values are illustrative; the field list is the contract. The `gates` round returns, per stage, the chrome verdicts (`chrome`), the budget and absolute-limit verdicts (`lead-budget`), the effective pace targets, the role budget verdicts and the chrome-holder, slot and local-endpoint verdicts (`targets`), or the fleet verdict (`fleet`). The `claim` round returns, per stage, the carried bundle (`bundle`), the migrated-away verdict (`guard`), whether claim evidence is needed (`label`), or the claim decision (`decide`: proceed, refuse, reclaim, with the evidence it used).

The dispatch and resume launchers differ on a claude-only field that no longer applies. For a non-claude lead, dispatch refuses `--advisor` and `--code-mode` (`adapters/core/dispatch.sh:4644-4669`), while resume drops them with a note (`adapters/core/dispatch-resume.sh:526-530`, `:542-545`) and also drops an advisor that no longer pairs with the resolved model (`adapters/core/dispatch-resume.sh:628-634`). The `caller` field carries that policy: with `"caller": "dispatch"` the `model` round exits 1 with the refusal line; with `"caller": "resume"` it exits 0, returns the dropped field (`advisor` or `code_mode`) as `null`, and adds a `notes` line carrying the same text that resume prints today.

**Exit codes.**

| Exit | Meaning                                                                                                             |
| ---: | ------------------------------------------------------------------------------------------------------------------- |
|    0 | Proceed with the plan. Warnings and notes go to stderr unchanged.                                                   |
|    1 | Refusal. Go has printed the exact refusal line or lines to stderr; bash exits 1 and adds no text.                   |
|    2 | Contract error: unknown round, `v` mismatch, unreadable input. Bash fails closed with a `dispatch: internal:` line. |

**Reading.** Bash reads the plan with one helper, `_plan_field <name>` over the saved JSON through `jq -r`, and never `eval`s plan text.

**Rounds and ordering against side effects.** Rounds keep today's order relative to the side effects listed in section 1.

| Round                        | Runs where it runs now                                                                                                                                                              | Pin lines                                                                                               |
| ---------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------- |
| `model`                      | tier gate and `@auto` pick, before the precheck exit                                                                                                                                | engine gate and class sigil `adapters/core/dispatch.sh:4136-4180`, `model_gate` 4553, tier gate to 4634 |
| `gates`, stage `chrome`      | the chrome refusals, first of the gates: `_refuse_chrome_from_worker` (F16), the `workerDeniedMcpServers` ban, the remote `--chrome` refusal, before the lead budget stop           | `adapters/core/dispatch.sh:4670-4681`                                                                   |
| `gates`, stage `lead-budget` | lead budget stop, claude-blind warning and lead absolute-limit stop, before role-topology resolution                                                                                | `adapters/core/dispatch.sh:4688-4699`; topology 4701-4839 stays bash                                    |
| `gates`, stage `targets`     | lead and eager-role pace targets and role budget and absolute-limit stops, then the chrome-holder, slot-cap and local-probe checks, after role topology (role targets in the input) | `adapters/core/dispatch.sh:4842-4851`, 4853-4883; exit at 4945-4947                                     |
| `gates`, stage `fleet`       | fleet and hold gates, after `mkdir -p "$crew_dir"`                                                                                                                                  | `adapters/core/dispatch.sh:5070-5071`, `mkdir` at 5038                                                  |
| `claim`, stage `bundle`      | the bundle carry, after the fleet gates and before the claim gate                                                                                                                   | `adapters/core/dispatch.sh:5073-5078`                                                                   |
| `claim`, stage `guard`       | the migrated-away and runs-on-host refusals, before `_ensure_dispatched_label` (a `gh label create` write)                                                                          | `adapters/core/dispatch.sh:5197-5220`, label ensure at 5231                                             |
| `claim`, stage `label`       | after `_ensure_dispatched_label`: the label read, the resume exemption and the other-branch refusal; returns whether evidence is needed                                             | `adapters/core/dispatch.sh:5232-5259`                                                                   |
| `claim`, stage `decide`      | `_claim_evidence`'s reads, `_claim_decide` and the extras checks, after bash's guarded probe when one was needed                                                                    | `adapters/core/dispatch.sh:5260-5266`                                                                   |

One `gates` call cannot keep today's refusal order, so it is split into stages. The chrome refusals (`adapters/core/dispatch.sh:4670-4681`) run first, before the lead budget stop (4688), which runs before role-topology resolution (4701-4839); the topology stays bash and has its own refusal exits. The lead and role pace and budget gates (4842-4851) and the chrome-holder, slot and local-probe checks (4853-4883) run after it and need the resolved role targets. Bash calls `chrome`, `lead-budget`, resolves the topology, calls `targets`, and later calls `fleet`, so every refusal keeps its place. Until C2b, `chrome` does not exist and the 4670-4681 checks stay in bash at the same line. The stage is part of the input. Resume asks for `lead-budget` and `targets` only, plus `chrome` once C2b lands (its precheck runs the chrome checks today): its precheck exits before the fleet gates today, and the precheck argv it builds names no `--roles` or `--grid` (`adapters/core/dispatch-resume.sh:672-714`; the file mentions neither flag, measured with `rg`), so the topology is empty and `targets` carries the lead alone. The `@auto` draw's `crew trial assign` write stays at its line (`adapters/core/dispatch.sh:5505`); only the pick (`_auto_route_pick`, 4379-4410) becomes plan data, so a draw that loses still releases through `_dispatch_cleanup`. The duplicate-branch decision that runs twice (5653, before `wt switch`, and 5962-5963 under the lock) stays two calls of one Go function, so the second call still sees the world after the switch.

**Resume.** `dispatch-resume.sh` today runs the gates by calling `DISPATCH_PRECHECK=1 dispatch ...` (`adapters/core/dispatch-resume.sh:714`), and re-implements the advisor and code-mode gates (`adapters/core/dispatch-resume.sh:628-634`, `676-686`). After C1 and C2 it calls `crew dispatch-plan model` (with `"caller": "resume"`, so the drop-with-note policy above holds and its bats cases stay green) and `crew dispatch-plan gates` (stages `lead-budget` and `targets`, plus `chrome` after C2b) directly for those rounds, which removes both re-implementations.

That call at line 714 also passes `DISPATCH_CHROME_SELF` and forwards `--chrome` (line 675), so the chrome gate runs inside the precheck as well. `DISPATCH_PRECHECK` can therefore retire only after C2b (chrome and slot), not after C2. Until C2b resume keeps the precheck call, for the chrome gate. The precheck then evaluates the model and gates plan calls once more; that is a second call of the same Go function, not a second copy of the logic.

**`--host` and `crew remote-run`.** The plan never crosses the wire. The controller runs `crew remote-run ... -- dispatch <argv>` (`adapters/core/dispatch.sh:3511-3512`) and the peer computes its own plan with its own `crew`. `crew/internal/remote/exec.go:441` allows any `dispatch` argv, so the argv is the peer-facing surface, and it stays unchanged. Mixed-version peers keep working because neither the argv nor the env contract changes. Version skew between `dispatch` and `crew` cannot happen locally: they ship in one closure.

### External callers

Every caller below reaches `dispatch` through its argv and env. The plan changes none of them.

| Caller                 | Where                                                                                                                                                                                                                                                                                                                                        | Surface                                                                                                                                                                        |
| ---------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `dispatch-migrate.sh`  | `adapters/core/dispatch-migrate.sh:360` (`dispatch --engines`), `:365` (`dispatch --migrate-check <branch>`), `:647` builds `dispatch "$tier" "$model" --host ...`, run at `:659` (env built at `:655-658`, rc checked at `:660`) with `DISPATCH_SKIP_SPEC_LINT`, `DISPATCH_MIGRATE_BUNDLE`, `DISPATCH_SPEC`, `DISPATCH_DRAFT_PR`            | argv and env, all through `crew remote-run`                                                                                                                                    |
| `dispatch-resume.sh`   | `adapters/core/dispatch-resume.sh:714` (the precheck, with `DISPATCH_TRIAL`, `DISPATCH_CHROME_SELF`, `DISPATCH_CLASS_SIGIL`, `DISPATCH_PRECHECK`), `:153` (`dispatch resume "$1"`)                                                                                                                                                           | the precheck call goes away in stages (see Resume); `dispatch resume` stays                                                                                                    |
| `dispatch.sh` itself   | `_dispatch_remote`: `crew remote-run` at `adapters/core/dispatch.sh:3425` (`-- dispatch --engines`) and `:3511-3512` (`-- dispatch "$tier" "$model" ...`, env `CREW_ID`, `DISPATCH_TMUX_SESSION`, `DISPATCH_EMIT_ROW`, `DISPATCH_SESSION_ID`, `DISPATCH_ORIGIN_HOST`)                                                                        | forwarded flags come from the parse loop, so C4 has to keep the forward list                                                                                                   |
| `crew/internal/remote` | `crew/internal/remote/exec.go:118` (`dispatch` argv run via tmux or detached), `:219` (migrate bundle only with `dispatch <tier> ...`), `:441` (`allowedArgv`: `dispatch` or `permission-check` or a `crew` subcommand)                                                                                                                      | the peer runs whatever argv it is sent, so every flag `dispatch` accepts is remote surface                                                                                     |
| skills and protocols   | `rg -l 'dispatch --' adapters/core/skills adapters/core/protocols` lists 22 files (measured). Top flags by mentions (measured): `--engines` 30, `--models` 24, `--spawn-role` 19, `--host` 7, `--profiles` 5, `--profile` 5, `--reap-roles` 4, `--agent` 4. `dispatch resume` is mentioned 55 times in 15 files, `dispatch migrate` 13 times | the introspection flags are the heaviest agent-facing surface (54 of about 120 flag uses). Their arms are R15, not a decision region, but they read the decision regions' data |
| houston (out of repo)  | `docs/crew-bus-redesign.md:186-187`: row X4 (the writer) and row X5 (a shell-out); the doc scopes the `houston:` lines as unpinned. Houston's exact argv was not verified here                                                                                                                                                               | unchanged by construction, since the argv does not change                                                                                                                      |

The CLI surface they call does not change in any slice. `--engines`, `--models` and `--profiles` keep their output; slices C1 and C2 change only who computes the class and gate checks behind them.

### Slices

Each slice is one PR for one worker. Sizes are bash decision lines in the cited ranges (measured, `git show 5168e46a:adapters/core/dispatch.sh | sed -n 'A,Bp' | wc -l` summed over the ranges). The Go estimates multiply those lines by the calibration range in Sizing.

| Slice | Tier     | What moves                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                         | Ranges in `adapters/core/dispatch.sh` (measured lines)                                                                                                                          | When                             |
| ----- | -------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | -------------------------------- |
| L1    | standard | Bash only. Moves the side-effect copies into `launcher-common.sh`: pi session path, transcript path, tmux server identity, pre-trust diagnosis, sentinel strip, window-open state pin, remux stamp decision. Not the layout and state-dir inference (crew bus phase 6) or fresh seams (headless P3, P7). Headless P2 part B changes the worker pane command the remux stamp reads, so landing L1 first means P2 part B edits that decision once                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                    | sites per collision list above; pin ranges not measured                                                                                                                         | now                              |
| C1    | deep     | `crew dispatch-plan model`: tier, model and effort resolution, class admission, escalation, the `@auto` pick and arm gates, `model_gate`, the pace predicate (`pace_rule_target` with `_pace_downgrade` and `_pace_burn_weight`, because `_auto_arm_gates` calls it at `adapters/core/dispatch.sh:4367`), advisor and code-mode gates, cohort key. Callers: the dispatch tier gate, resume's precheck, `--models` class checks                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                     | 171-322, 1433-1447, 1834-1850, 1861-2124, 4125-4129, 4136-4180, 4181-4218, 4236-4344, 4345-4411, 4412-4427, 4428-4552, 4553-4634, 4644-4658, 4659-4669 (961)                    | now (no deferred region)         |
| C2    | standard | `crew dispatch-plan gates`, stages `lead-budget`, `targets` and `fleet`: budget, absolute limit, fleet, hold and queue gates (`budget_stop`, `absolute_limit_stop`, `fleet_gate`), and the calls of C1's pace predicate for the lead and the eager roles. Chrome and slot caps stay in bash until C2b                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                              | 323-362, 1683-1766, 4682-4700, 4840-4852, 5064-5072 (165)                                                                                                                       | after C1                         |
| C2b   | standard | Chrome, slot-cap and local-endpoint (`local_probe_gate`) decisions into `gates`: the 4670-4681 checks (F16, the `workerDeniedMcpServers` ban, the remote `--chrome` refusal) become a `chrome` stage at the head of the sequence, before `lead-budget`; the 4853-4883 checks (chrome holder, slot cap, local probe) join `targets`. Bash keeps the tmux probe and passes the holders in. `DISPATCH_PRECHECK` retires here                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                          | 1578-1682, 1767-1776, 4670-4681, 4853-4883 (158)                                                                                                                                | after headless P2 part B (#1873) |
| C3    | deep     | `crew dispatch-plan claim`, in stages `bundle`, `guard`, `label` and `decide`: the read-and-decide half of the claim. The `_branch_finished` and `_branch_release_host` chains, `_claim_origin_hit`, the evidence part of `_claim_evidence`, claim index reads, `_claim_check_extra`, `_claim_decide`, the migrated-away decision (`guard`), the label read and resume exemption (`label`), and the duplicate-branch decision (`_branch_live_*`, `_repo_branch_checked_out`). It also takes the bundle carry (`_bundle_recorded`, `_bundle_orphans`, `_bundle_carry` and its call block), which reads the bus and refuses at `adapters/core/dispatch.sh:1120` and `:1127`, so it is claim and duplicate evidence, and the also-closes helpers `_also_closes_label` and `_also_closes_token`, which the carry calls (1124, 1131) and C4's option loop calls at 4050, so C3 lands the Go function once and C4 reuses it. Pushes, deletes, writers, the label add and worktree removal stay in bash (below the table) | 475-519, 584-596, 633-689, 691-701, 733-805, 866-1002, 1004-1051, 1053-1067, 1069-1141, 1143-1216, 2319-2386, 5073-5078, 5197-5220, 5232-5266, 5310, 5650-5658, 5959-5962 (693) | after crew bus phase 6 (#1750)   |
| C4    | deep     | `crew dispatch-plan args`: the option loop and post-loop validation, returning normalised args as JSON                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                             | 131-170, 3293-3340, 3610-3737, 3738-3749, 3750-3816, 3825-3982, 3999-4087, 4635-4643, 4906-4937, 5046-5055 (593)                                                                | after headless P5 (#1876)        |

The five Go slices total 2,570 bash decision lines (961 + 165 + 158 + 693 + 593, measured; no line is in two slices, checked with a per-line owner map over the five range lists), against 2,561 in the original's design C row.

C3 takes decisions only. The ranges above exclude these side effects, which stay in bash because the Scope table keeps every side effect there. The two bullets after them name helpers whose bash copy also stays, because bash callers remain:

- `_push_new_branch` (`adapters/core/dispatch.sh:542-558`, a `git push`; trust pin M6 at 546).
- The guarded `git ls-remote` inside `_claim_evidence` (`adapters/core/dispatch.sh:702-732`; trust pin M7 at 713), `_claim_default_tip` (602-631, a `git fetch`), and `_wait_bounded`.
- The claim-index writers `_claim_index_append` and `_claim_index_dispatch` (837-864).
- The claim-index path and clone helpers `_claim_index_file` and `_claim_index_clone` (813-835). Bash callers remain: the writers (842, 844, 855, 859) and the remote claim rows (3255, 3263). They are not counted in C3, because Go already derives the index path (`crew/internal/claimindex/claimindex.go:56`, `Slug` at :34) and the clone name is one input field.
- `_reclaim_apply` (1218-1246, deletes origin branches) and `_lost_branch_race` (2388-2440, removes the worktree; trust pins SB3 at 2400 and SB4 at 2412).
- Helpers whose Go counterpart C3 writes but whose bash copy stays beside it, because bash callers remain: `_evidence_text` (1002; `_reclaim_apply` calls it at 1238) and `_also_closes_label` (1004-1010; the dispatch comment at 1277 and the `Closes` lines of `WORKER_TASK.md` at 6385 call it). Their lines are counted in C3, since Go needs its own copy. C3 deletes only bash bodies with no remaining bash caller: `_bundle_recorded`, `_bundle_orphans`, `_bundle_carry` (their callers are each other, `_claim_check_extra` at 1168 and the call block, all moving). `_also_closes_token` (1017-1051) keeps its bash body until C4 removes the call at 4050.
- In the claim gate: `_ensure_dispatched_label` (5231), the notes print and `_reclaim_apply` call (5267-5268), the `claim-issue` row append, the claim-index append and the label add with its rollback (5269-5309), and the `_lost_branch_race` call (5963).

The `claim` round is staged like `gates`, because one call after `_ensure_dispatched_label` cannot keep today's order. The migrated-away and runs-on-host refusals (`adapters/core/dispatch.sh:5197-5220`) run before `_ensure_dispatched_label` (5231), a `gh label create` write, so they are the `guard` stage. After bash ensures the label, the `label` stage does the label read and the resume exemption (5232-5259) and returns whether evidence is needed. The `ls-remote` and default-tip probe runs today only when the issue is labelled, the branch is absent and no other `feat/N-*` branch exists (5245-5260), under `DISPATCH_CLAIM_LS_REMOTE_TIMEOUT_S` (default 20, `adapters/core/dispatch.sh:709`). Bash runs the probe only when the `label` stage says so, then calls `decide` (5260-5266). The `bundle` stage runs earlier, at 5073-5078, and its carried extras are part of the later stages' input, because `_claim_check_extra` loops over them at 5265.

For `_claim_evidence`, the Go claim round does not run the `git ls-remote` itself. Bash runs the guarded probe (the `_wt_cfg_guard` check of M7, then `ls-remote`, bounded by `_wait_bounded`) and `_claim_default_tip`, and passes the outcome in the `decide` input: the probe state (`ok`, `config drift` or `origin unreachable`, which Go maps to today's evidence lines at 714, 718 and 730), the refs, and the default branch and oid. M7 therefore stays a bash row, and the Go round has no path to run `ls-remote` against a drifted config. Go reads `gh` and runs the read-only `git cat-file` and `git merge-base` that `_claim_origin_hit` uses (`adapters/core/dispatch.sh:629`, `:647`, `:650`). Today those run through `_wt_common_argv` (`adapters/core/worktree-git.sh:100-105`): `git --git-dir=<common>` with `_wt_neutral_cfg` (`adapters/core/worktree-git.sh:74-79`, including `core.fsmonitor=false` and `core.hooksPath=/dev/null`) plus `gc.auto=0` and `maintenance.auto=false`. Go must run them the same way, through `wtgit.CommonCommand` (`crew/internal/wtgit/wtgit.go:161-168`, with `NeutralCfg` at :37-41 and `CommonExtra` at :45), which is the existing Go port of that argv. It also runs `gitguard.Check` first; the M7 guard has already passed by the time any origin hit is classified, so that adds no new refusal. This is simpler than bash running them and passing results in, since the oids to test come from the origin hits Go classifies. C3 needs a test row for it (see the slice table).

Why this order:

- **L1 first.** The cheapest slice, no Go, and it answers 6 of the 14 collisions (`1597434b`, `f497301b`, `50fcaccf`, `8e3080cd`, `afaad24f`, `ef5b5ea0`).
- **C1 next.** Highest collision count (6 of the 7 decision collisions) and existing Go to build on (`classes`, `routes`). No deferred region overlaps it.
- **C2 after C1.** Free of deferred regions, reuses `fleet`, `hold` and `queue`, and reuses C1's input helper. C1 owns the pace predicate, since `_auto_arm_gates` (`adapters/core/dispatch.sh:4350-4368`) calls `pace_rule_target` at 4367; C2's `targets` stage calls the same Go function.
- **C2b after headless P2 part B.** The chrome holder and slot probes (`_chrome_holders`, `local_slot_cap`) are rewritten by part B to learn the supervisor.
- **C3 after crew bus phase 6.** Phase 6 deletes the layout-1 and peer-sync reads inside claim evidence, and the S11 defect gets a bash fix now (open decision 5), so the Go claim round is written once against the surviving reads.
- **C4 after headless P5.** P5 adds lane flags to the option loop and P7 drops `--fresh-seams`; parsing is the widest surface, since every flag is peer-facing.

For each slice, the test change, the trust-pin rows that move, how to roll back, and where to stop:

| Slice | Tests                                                                                                                                                                                                                                                                                                                                                                                                                                   | Trust-pin rows moved                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                              | Rollback                                                                                                        | Earliest stop point                                                                                                                                                                                                                                  |
| ----- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| L1    | bats stays; a single-definition guard per moved helper replaces the compare-both-copies cases                                                                                                                                                                                                                                                                                                                                           | none known; confirm per helper before the PR                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                      | revert the PR                                                                                                   | Closes 6 of 14 collisions with no Go. A valid place to stop                                                                                                                                                                                          |
| C1    | bats stays green with the bash bodies deleted, including the resume cases that drop `--advisor` and `--code-mode` with a note (the `caller: resume` path); Go table tests per decision; golden cases for each refusal line (exit code and exact stderr) and value-equal plan JSON                                                                                                                                                       | none: F10 and F13 (protocol gates, `adapters/core/dispatch.sh:4889-4890`) check files the launch needs and stay bash                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                              | revert the PR; dispatch, resume and crew ship together, so the revert is atomic. The Go package may stay unused | The advisor, code-mode, class-admission and cohort repeats end. 6 of the 7 decision collisions answered                                                                                                                                              |
| C2    | as C1, for the gate refusals                                                                                                                                                                                                                                                                                                                                                                                                            | none                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                              | as C1                                                                                                           | Resume's gate re-runs go through one Go function. Chrome and slot checks are still in bash                                                                                                                                                           |
| C2b   | as C1; the tmux probe keeps its bats                                                                                                                                                                                                                                                                                                                                                                                                    | F16 (`adapters/core/dispatch.sh:4670`) moves to a Go row. F17 (`:3410`, the `--host` copy) stays a bash row unless the remote path calls the plan. F18 (resume forwarding `--chrome`) goes with the precheck                                                                                                                                                                                                                                                                                                                                                                                                                                                      | as C1                                                                                                           | `DISPATCH_PRECHECK` and its resume call are gone. All gates are one function                                                                                                                                                                         |
| C3    | as C1, for the claim and duplicate refusals, with the bash bodies deleted only where no bash caller remains (the helpers named under C3 stay); the claim read-then-write order keeps its bats, including the guard-before-label-create and probe-only-when-needed orders. A Go test runs `cat-file` and `merge-base` against a repo whose config sets `core.fsmonitor` and `core.hooksPath` to marker programs and asserts neither runs | none move. SB1 and SB2 (`adapters/core/dispatch.sh:5653`, `:5962`) sit inside C3 ranges and stay bash rows, repointed to the new call. M6 (`adapters/core/dispatch.sh:546`, the guard before `_push_new_branch`) and M7 (`:713`, the guard before the claim `ls-remote`) guard side effects that stay in bash, so both stay bash rows: bash runs the guarded probe and passes the result in. The `cat-file` and `merge-base` overrides get a new row (id to assign): deleting `NeutralCfg` or `CommonExtra` from the `wtgit.CommonCommand` call must go red. SB3 (`:2400`) and SB4 (`:2412`) guard `_lost_branch_race`, which removes the worktree and stays bash | as C1                                                                                                           | S11 closes: claim evidence has one reader                                                                                                                                                                                                            |
| C4    | as C1, for usage and flag refusals; every flag keeps its bats                                                                                                                                                                                                                                                                                                                                                                           | F26 (`adapters/core/dispatch.sh:5047`, the `--add-dir` check) becomes a Go row                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                    | as C1                                                                                                           | `dispatch.sh` keeps side effects, the plan-handling helper and the bash-caller helpers named under C3 (`_evidence_text`, `_also_closes_label`, the claim-index path helpers); `_also_closes_token` has no bash caller left. The end of the programme |

Moved sites become Go rows in `tests/trust-pins.tsv`. `scripts/trust-mutate.sh:10-18` accepts a Go `_test.go` test file and rewrites a Go pattern with `gofmt -e` and `go build ./...`. The `trust-pins` CI job (`.github/workflows/ci.yml:167`) has no `paths` filter and computes the affected ids at `.github/workflows/ci.yml:185`, so a moved row reruns on the PR. The 59 `adapters/core/dispatch.sh` rows of the 94 manifest rows in the three launcher files (measured) were each resolved to a line at the pin and mapped to the partition in section 1. Nine sit in a decision-region row: M12 and M13 (`adapters/core/dispatch.sh:5015`), M1 and M2 (`adapters/core/dispatch.sh:5042`) and F26 (`adapters/core/dispatch.sh:5047`) in R02, M6 (`adapters/core/dispatch.sh:546`), M7 (`adapters/core/dispatch.sh:713`) and F9 (`adapters/core/dispatch.sh:4989`) in R07, and F16 (`adapters/core/dispatch.sh:4670`) in R17. F10 and F13 (`adapters/core/dispatch.sh:4889-4890`) sit in R09 and F17 (`adapters/core/dispatch.sh:3410`) in R11, outside every decision region. SB1 and SB2 (`adapters/core/dispatch.sh:5653`, `:5962`) sit in R08 but on lines C3 takes, and SB3 and SB4 (`adapters/core/dispatch.sh:2400`, `:2412`) sit in R08 inside `_lost_branch_race`, which C3 leaves in bash. F18 (resume forwarding `--chrome`) forwards into a region. Only F16 (C2b) and F26 (C4) move into Go. The entry-guard rows M1, M2, M12 and M13, the claim side-effect guards M6 and M7, F9 and the SB rows stay bash.

### Sequencing and deferred regions

Status at the pin (measured by `git log` and `gh pr list`; issue numbers from the redesign documents):

| Phase                                                                          | Status at the pin                                                                                                                                                                                               |
| ------------------------------------------------------------------------------ | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Headless spike and design (#1854, #1859)                                       | merged (`e77c4d23`, `7cefe953`)                                                                                                                                                                                 |
| Headless P1 (#1872): `crew sup` core (#1906), tool policy and sup-gate (#1951) | merged (`104b50e0`, `35f58809`)                                                                                                                                                                                 |
| Headless P2 (#1873): part A (#1967)                                            | merged (`c81d7a02`, 2026-11-30). Part B, the shell half, is not merged: the pinned `dispatch.sh` has no `--headless` or `--sup`, and `crew engine-cmd` appears only in resume                                   |
| Headless P3 (#1874), P4 (#1875), P5 (#1876), P6 (#1877), P7 (#1878)            | open issues, not started, no PR. P5 needs a 14-day soak first                                                                                                                                                   |
| Crew bus phases 1, 2, 2b, 3a-3d, 4                                             | merged (`2ba01dd7`, `384e4383`, `50fcaccf`, `58b1120a`, `e68eec7a`, `47b555f8`)                                                                                                                                 |
| Crew bus phases 7, 8, 10 (#1751, #1753, #1755)                                 | merged (`9fea428b`, #1958, `11e25872`)                                                                                                                                                                          |
| Crew bus phases 5 (#1752), 9 (#1754)                                           | open issues, not started, optional                                                                                                                                                                              |
| Crew bus phase 6 (#1750)                                                       | open issue, not started, no PR. Gate not met: `crew crews --legacy` must be empty on every host, houston on layout 2 (phase 3h, an external repo, not verifiable here), legacy crews rated, no `hosts.<h>.peer` |

Regions the slices must leave alone, with the phase that rewrites or deletes them. Ranges are at the pin; the first line of each was quoted when found.

| Region                       | Ranges (`adapters/core/dispatch.sh` unless named)                                                                                                                                                                                                                                                         | Blocking phase                                                                                         | Merge status at the pin                              |
| ---------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------ | ---------------------------------------------------- |
| Fresh-seam arming and prefix | 1853-1859 (`_fresh_seams_requested`), 3394-3396 (`--host` refusal), 4951-4973 (arming), 6793-6821 (`_fresh_seams_prefix`) with calls 6884-6888 and 6910-6914. Resume: `adapters/core/dispatch-resume.sh:930-1045`, `:1232`                                                                                | headless P3 (lifts `--host`, moves the loop into `crew sup`), P7 (deletes the armed launch)            | P3 and P7 not started                                |
| Role panes                   | 2469 (`role_delivery`), 2480-2513 (`launch_role`), 2521-2523 (`watch_role`), 2532-2537, calls 2748-2749 and 6968-6969, 2243-2265 (`guard_role_width`)                                                                                                                                                     | headless P4                                                                                            | not started                                          |
| Chrome holders, slot cap     | `_chrome_holders` 1635-1655, `_refuse_chrome_from_worker` 1658-1664, `local_slot_cap` 1584-1606, `adapters/core/local-models.sh:22` and `:36`; resume `adapters/core/dispatch-resume.sh:232`, `:767`, `:842`, `:903`                                                                                      | headless P2 part B (#1873)                                                                             | part B not merged. C2b waits; port the decision only |
| Argument loop                | 3678-3937 and the `--fresh-seams` flag in it; the dispatch row writer 6126-6149                                                                                                                                                                                                                           | headless P5 (lane flags and a lane field), P7 (drops `--fresh-seams`), P3 (`--headless` with `--host`) | not started. C4 waits                                |
| Peer claim reads             | `_peer_claim_evidence` 917-924, the peer fallback in `_claim_offhost_evidence` 929-937, called from `_claim_evidence` 699-805 (calls at 749 and 802)                                                                                                                                                      | crew bus phase 6                                                                                       | not started; gate unmet. C3 waits                    |
| Layout-1 reads and resolver  | `_crew_log_init` 1319-1325; `adapters/core/launcher-common.sh:33` (`_crew_log`) and `:53` (`_crew_state_home`); `_remote_layout_init` 3122-3139, `_remote_pre2b_guard` 3141-3153, remote claim rows 3202-3264; `crew index add` 6165-6171; resume `adapters/core/dispatch-resume.sh:499`, `:505`, `:1179` | crew bus phase 6                                                                                       | not started. C3 reads the layout-2 path only         |
| Registry and repo index      | `_registry_add` 1309-1314 and its call in `_crew_append` 1329-1335                                                                                                                                                                                                                                        | crew bus phase 6                                                                                       | not started                                          |
| Cross-repo hint              | 6636-6646; `adapters/core/dispatch-resume.sh:1381-1385`                                                                                                                                                                                                                                                   | crew bus phase 6                                                                                       | not started                                          |
| Claim write                  | the `claim-issue` row append 5287-5292                                                                                                                                                                                                                                                                    | crew bus phase 6 touches only the registry call                                                        | not started                                          |

Which of the four decision regions overlap a deferred region:

- **(i) Arguments:** the option loop itself (3678-3937). C4 waits for P5.
- **(ii) Tier and model:** none. No headless or bus range covers 4136-4634 or the class helpers. P5 matters only if engine choice starts to read the lane.
- **(iii) Gates:** the chrome and slot cap only (the table row above). Pace, budget and fleet gates (`pace_rule_target` 217-322, `_pace_downgrade` 2023-2037, `budget_stop` 330-342, `fleet_gate` 1725-1754) are free to port. `model_gate` (4243-4343) is the model-slug shape gate in R03 and belongs to C1 and the `model` round, not to the gate rounds.
- **(iv) Claim:** the peer and layout-1 reads inside `_claim_evidence` and `_branch_finished` (483-496), and the remote claim rows. The claim index (`_claim_index_*` 813-912: its reader `_claim_index_evidence` 866-912 goes to C3, the path and clone helpers 813-835 and the writers at 837-864 stay bash), `_claim_pid_live` (962) and `_branch_live_elsewhere` (2371-2386) are not named by phase 6 and stay. C3 waits for phase 6.

Other redesigns: `docs/auto-routing.md` P4 to P7 and `docs/model-classes.md` P3 to P7 are all merged, so the `@auto` and class code in C1 is settled. `docs/super-agent-design.md` SA3 adds one refusal to the entry gates (small, additive); SA1 (#1969) is open and touches `dispatcher.sh`, not `dispatch.sh`.

### Tests

Black-box bats stays: `tests/dispatch.bats` and `tests/dispatch-resume.bats`, with each slice's PR keeping them green while the bash body is deleted. New Go tests live in a new package, `crew/internal/dispatchplan`, as table tests per decision. Parity is shown by golden cases, not by a dual-run harness: each refusal line that bats asserts today is a golden case (exit code plus exact stderr), and the plan JSON is compared value-equal (`docs/crew-go-port.md:914-916`, behaviour not bytes).

### Trust boundary and pins

See the trust-pin column of the slice table. The invariant is the original's: a refactor drops or reorders an invocation, not a check body. C2b (F16) and C4 (F26) are the only slices that move a pinned site into Go. C3 repoints SB1 and SB2 at the plan call and leaves M6, M7, SB3 and SB4 in bash. Each moved row is proved red under `scripts/trust-mutate.sh` before merge. The protocol file gates (F10, F13) deliberately stay in bash, because they check files the launch needs, and moving them would also force `protocolDir` and `protocolRev` to be baked into crew-go.

### Nix

No new input and no cycle in any slice. Re-checked at the pin against the original's constraints:

- crew-go's `src` is `lib.fileset.toSource` over `./crew` and `./buswatch` (`flake.nix:119-123`, `modRoot = "crew"`), so it still cannot read `adapters/core/` at build time. The original's `src = ./crew` is stale; the conclusion holds.
- `ldflags` (`flake.nix:129`) carry nine `-X` values. Of dispatch's placeholders the same four are baked as before: `publicLeakGuard`, `localModelsLib`, `budgetGateLib` and `modelResolveScript`. The decision rounds need only the last three; the gate libs are already baked, and `crew/main.go:1936-2009` already takes `modelResolveScript`.
- Baking `protocolDir` or `protocolRev` into crew-go would rebuild it on every protocol edit (`flake.nix:72`, `:92-95`, `:140-143`). The decision rounds do not need them: F10 and F13 stay in bash.
- `worktreeGitLib` bakes `crewGo` (`flake.nix:136-139`) and `launcherPath` (`flake.nix:163-164`) takes `rt`, which for dispatch includes `crew` (`flake.nix:257`). crew-go references nothing in the flake, so neither can be baked into it. No decision round needs either.
- `dispatch-config` is in crew's `runtimeInputs` (`flake.nix:208`) and `gh` trails crew's PATH (`flake.nix:215`), so the claim round has what it reads.

`@modelResolve@` (`adapters/core/dispatch.sh:1400`, used by `_model_resolve` at 1888) is the one wrinkle: the class resolver is `model-resolve.sh`, a bash script that crew-go wraps (`crew/main.go:2009`). C1 either keeps calling that script under `bashBin` or ports it; the first is the smaller step and is the plan.

### Sizing

**Method.** Bash decision lines per slice are measured from the cited ranges (the slice table). Go production is estimated at 1.3 to 3.0 Go lines per bash line. A line counts in a slice when the Go round needs a new Go copy of that code, even where the bash copy stays for its remaining callers (`_evidence_text`, `_also_closes_label`); the claim-index path helpers are not counted, since Go already has them. Go tests are estimated only where bats lines can be attributed to the decision; here they cannot be cleanly (the bats cases exercise a decision through the whole script), so tests are not estimated.

**Calibration.** The original used 2.2 to 3.0 Go production lines per bash line (the crew.sh port, `docs/dispatch-redesign.md:281`) and 0.85 Go test lines per bats line removed. A new measured point exists: the role-watch port (S6 to S8).

| Figure (measured)                                                             | Value                                                                 |
| ----------------------------------------------------------------------------- | --------------------------------------------------------------------- |
| `crew/internal/rolewatch/` production at S8 (`ba176df8`)                      | 949 lines (non-test files; 988 at the pin)                            |
| All S6 to S8 Go production, including `frame`, `main.go` and `tmux` additions | about 1,192 lines                                                     |
| Bash removed by S8                                                            | 1,030 lines from `dispatch.sh` (`git show --numstat ba176df8`)        |
| Original estimate for it                                                      | 766 bash lines outside the already-ported block, so 1,685 to 2,298 Go |
| Ratio, Go production to the 766                                               | 1.24 (rolewatch alone) to 1.56 (all S6 to S8 Go)                      |
| Ratio, Go production to the 1,030 bash removed                                | 0.92 to 1.16                                                          |

The original range over-estimated role-watch: the 949 to 1,192 Go lines actually written are 0.41 to 0.71 of its 1,685 to 2,298 estimate (computed). The caveat is that role-watch is a self-contained loop with the frame detector already in Go. Decision code that is interleaved with side effects, and that has to match refusal lines exactly, may not port at the same ratio. So the plan uses a range that spans both: 1.3 (the measured point) to 3.0 (the original's upper bound). All Go figures below are estimated.

| Slice | Bash decision lines (measured) | Go production, estimated (1.3 to 3.0) | Go tests, estimated |
| ----- | -----------------------------: | ------------------------------------: | ------------------- |
| L1    |                   not measured |                           none (bash) | none                |
| C1    |                            961 |                        1,249 to 2,883 | not estimated       |
| C2    |                            165 |                            215 to 495 | not estimated       |
| C2b   |                            158 |                            205 to 474 | not estimated       |
| C3    |                            693 |                          901 to 2,079 | not estimated       |
| C4    |                            593 |                          771 to 1,779 | not estimated       |
| Total |                          2,570 |                        3,341 to 7,710 | not estimated       |

Bash lines fall by the decision lines moved, less the plan-handling helper in bash (150 to 300 lines in the original's estimate, carried unchanged here; estimated), so about 2,270 to 2,420 fewer bash lines if every slice lands. The Go grows by more than the bash shrinks. This is a statement about the estimate, not a promise: the plan is justified by the collision count, not by line count.

### S10's role

S10 (named bash phases) fired, with 6 collisions in the main flow, but there is no standalone S10 slice. Each of C1 to C4 leaves its call site as a named phase function in `dispatch.sh` (one phase per round: arguments, model, gates, claim), which gives S10's result as a by-product and avoids a phase refactor of code that is about to move.

### What would change this plan

- A second look at the collision share after L1 and C1. If the collisions that remain are all side-effect helpers (the bash half), C2 to C4 lose their evidence and stop.
- Headless P5 making the pane lane optional in a way that moves chrome and slot decisions out of `dispatch.sh` entirely: C2b becomes unnecessary.
- Crew bus phase 6 slipping, or its gate staying unmet: C3 stays blocked; the bash fix for the #1660 reclaim defect and L1 then carry S11.
- The measured Go-to-bash ratio of C1 landing near 3.0 rather than 1.3: re-size C3 and C4 before approving them, since they hold 1,286 of the 2,570 lines.
- Any requirement that a `--host` peer compute its plan with a different `crew` than its `dispatch` (a split closure): the contract would need the plan to cross the wire, which this plan avoids.

## 4. Open decisions

Each is the owner's call. Nothing above blocks on them; these are the recommendations.

| #   | Decision                                                                                                                       | Recommendation                                                                                                                                                                                                                                                                         |
| --- | ------------------------------------------------------------------------------------------------------------------------------ | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| 1   | Approve the slice order: L1, C1, C2, then C2b, C3 and C4 gated on their phases.                                                | Approve. L1 and C1 cover 12 of the 14 collisions between them (6 and 6) and touch no deferred region; C3 takes `427b431b` and crew bus phase 6 removes `384e4383`'s cause. C2b, C3 and C4 each wait for the phase that rewrites their code, so none ports code scheduled for deletion. |
| 2   | S10's role.                                                                                                                    | Fold into the C slices: each leaves its call site as a named phase function. No standalone S10.                                                                                                                                                                                        |
| 3   | Contract form: a `crew` subcommand or a separate binary.                                                                       | A `crew dispatch-plan` subcommand. `crew` is already on dispatch's PATH and in the same closure, so there is no new input, no version skew locally, and no new binary for `--host` peers to install.                                                                                   |
| 4   | Start time relative to headless P3 to P5 and crew bus phase 6.                                                                 | Start L1 and C1 now (no deferred region), C2 once C1 lands. C2b after headless P2 part B, C3 after bus phase 6, C4 after headless P5. Do not wait for P3 to P5 to start the first three.                                                                                               |
| 5   | The #1660 resume-reclaim gap: re-push the empty claim branch on resume, or age the claim by the newest dispatch or resume row. | Fix in bash now, by aging the claim by the newest dispatch or resume row. Re-pushing adds a git write and a network call to resume; aging reads rows that resume already writes, and it is the form C3 will carry into Go (it is the same newest-session chain as `427b431b`).         |
| 6   | Which calibration to plan with: 1.3 to 3.0, or the original 2.2 to 3.0.                                                        | 1.3 to 3.0, with the upper end as the planning number for C3 and C4, which are the least like role-watch (interleaved with side effects). Re-measure after C1 and use C1's actual ratio for the rest.                                                                                  |
| 7   | Whether L1, a bash slice, belongs in this programme or under #1660.                                                            | Under this programme, as its first slice. Its sites are the collision list above, it is the cheapest answer to 6 of the 14 collisions, and splitting it off would let the Go slices land with the bash copies still diverging.                                                         |
