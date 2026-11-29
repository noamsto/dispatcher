# Evidence-driven model routing

Design and phased plan for issue #1865: let small routing adjustments within a tier happen automatically and safely, by running owner-declared A/B trials between model classes and promoting a per-cohort routing rule when a trial concludes. This is a proposal for owner approval; no code changes ship with it. Every command, flag, file, field and setting below that does not exist at `3cab8e1b` is proposed.

## 1. Summary

- `dispatch` records a small set of cohort features on every dispatch row (`plan`, a spec-lint summary, `task_profile`, a security flag), and the ratings sweep carries them into the store so outcomes compare like for like.
- The owner declares a routing trial (`crew trial start`) for one engine, tier and cohort, with two classes as arms. Arms are assigned inside `dispatch` only when the dispatcher passes the new `@auto` model sigil, by an unpredictable draw with a balance cap.
- Only trial-assigned runs are evidence. When each arm has at least 5 rated runs, the sweep applies the existing D5 guardrails pairwise; a winner that is no costlier than the tier row's class becomes a route `{engine, tier, cohort} → class` in a new sibling state file, with a bus msg and a `crew decide` row.
- `@auto` resolves: active trial arm, else route class, else the tier row's class; then the existing class sigil path picks the model and every gate runs on that id unchanged.
- Guardrails mirror class promotions: per-engine and per-tier opt-out, `crew route revert`, cheaper-or-equal automatic direction, drift suspension. Tier, engine, the security lean and escalation stay dispatcher judgment.
- Approach A (extend the class-promotion machinery with cohort keys) is recommended over a separate trial ledger and routing table. Seven phases, each a separate PR.

## 2. Owner decisions

Open. Each item carries the recommendation this document is written against.

- [ ] **O1 arms are classes.** Trial arms name `cheap|standard|premium`, not model ids. Same-class version comparisons already belong to class trials (`crew/internal/classes/promote.go:277`), and class arms compose with class promotions.
- [ ] **O2 assignment.** A crypto-random draw inside `crew trial assign`, made after the dispatcher has committed to `@auto` and the cohort is fixed, with a balance cap (committed counts per arm never differ by more than 2) and the draw stamped on the row. Rejected: alternation and any hash of dispatcher-chosen inputs.
- [ ] **O3 `security_adjacent` input.** True when `--profile security` is used or a new `dispatch --security` flag is passed; default false. `@auto` with it set is refused.
- [ ] **O4 `spec_clean` categories.** Zero spec-content findings (structure, premise "already referenced", path missing, CI command). Host-dependent warnings are recorded and never count.
- [ ] **O5 evidence per arm.** 5 rated trial runs per arm (the owner's n≥5), with 8 as the alternative.
- [ ] **O6 automatic direction.** Automatic promotion only moves a cohort to a class cheaper than or equal to the tier row's class. A costlier route needs `crew route promote`.
- [ ] **O7 drift response.** Drift suspends a route automatically; revert and veto stay the owner's.
- [ ] **O8 drift thresholds.** Over the last 5 rated routed runs: merge rate below the losing arm's trial merge rate, or mean rework above 1.5× the winning arm's trial mean.
- [ ] **O9 `@auto` is explicit.** An omitted model stays a usage error; profiles do not fill `@auto` (open question 3).
- [ ] **O10 sibling state file.** Routes and trials live in `model-route-state.json` beside `model-class-state.json`, never inside it.

## 3. Today's mechanism

Every claim below cites `3cab8e1b`.

### Model choice

- The dispatcher picks a model per task by judgment against the tier table (`adapters/core/protocols/dispatch-orchestration.md:107-112`). The claude `standard` row leads on `@standard`, or `@cheap` when fully specified and `--plan provided`, with security-adjacent work on `@premium` (`adapters/core/protocols/dispatch-orchestration.md:110`). The haiku criteria are root cause or mechanism, an explicit file list, a named approach and acceptance criteria, and not security-adjacent, UI or underspecified (`adapters/core/protocols/dispatch-orchestration.md:116`). The dispatcher protocol repeats the haiku rule and the security lean (`adapters/core/protocols/DISPATCHER_PROTOCOL.md:69`).
- A positional model is required: `dispatch` prints usage when tier or model is empty (`adapters/core/dispatch.sh:3591`), unless `--profile` filled them first (`adapters/core/dispatch.sh:3587-3590`). `_apply_task_profile` fills an unset model as `@<class>`, the profile's class or else the tier row's class (`adapters/core/dispatch.sh:1756-1793`).
- Sigils are `@cheap|@standard|@premium` only (`_class_sigil`, `adapters/core/launcher-common.sh:636-669`). The positional sigil resolves before every gate and `model_sigil` keeps the typed form (`adapters/core/dispatch.sh:3796-3809`). `DISPATCH_CLASS_SIGIL` accepts only the three sigils (`adapters/core/dispatch.sh:3800-3807`) and is how the resume precheck passes a sigil beside the resolved id (`adapters/core/dispatch-resume.sh:603`, `adapters/core/dispatch-resume.sh:683`). There is no `@auto`.
- `--plan` takes `provided|required` (`adapters/core/dispatch.sh:3445-3456`); the default is `required` (`adapters/core/dispatch.sh:3330`).
- The tier→class map is `classes.<engine>.tiers.<tier>.class` with `admits` (`adapters/core/defaults.json:152-167`); claude `standard` takes class `standard` and admits all three (`adapters/core/defaults.json:159-161`). The Go side decodes only `class` (`crew/internal/classes/settings.go:30-32`, `TiersOf` `crew/internal/classes/settings.go:48-57`).
- `taskProfiles.security` (deep, claude, premium, high) is opt-in (`adapters/core/defaults.json:476-481`). The security rule is protocol text only (`adapters/core/protocols/DISPATCHER_PROTOCOL.md:69`, `adapters/core/protocols/dispatch-orchestration.md:116`, `adapters/core/protocols/dispatch-orchestration.md:759`); no code enforces it.

### Ratings and the dispatch row

- The dispatch row (`adapters/core/dispatch.sh:5409-5437`) carries engine, model (the resolved id), tier, effort, `task_kind`, repo and `plan` (`adapters/core/dispatch.sh:5414`, `adapters/core/dispatch.sh:5427`), and `task_profile` when set (`adapters/core/dispatch.sh:5435`). It carries no sigil, no spec-lint result and no security flag.
- `crew spec-lint` prints findings and a summary to stderr only (`crew/internal/speclint/speclint.go:79-99`). `_spec_lint` reads only the exit status and summary line (`adapters/core/dispatch.sh:2981-3010`) and returns early with no `DISPATCH_SPEC` (`adapters/core/dispatch.sh:2982`).
- The sweep builds one record per dispatch row (`crew/internal/rate/records.jq:16-38`); `run_id` is `repo:branch:t0` (`crew/internal/rate/records.jq:79`). The record copies engine, model, tier, effort and `task_kind` (`crew/internal/rate/records.jq:82-86`) and drops `plan` and `task_profile` (`crew/internal/rate/records.jq:78-148`). `dispatch resume` writes a `kind:"resume"` row (`adapters/core/dispatch-resume.sh:1251`), so it starts no new record (the fold selects `kind=="dispatch"`, `crew/internal/rate/records.jq:6`); a re-dispatch on the same branch does.
- `crew rate --report` groups by `[.engine, .model, .tier, code_mode]` (`crew/internal/rate/report.jq:111-113`) and scopes to the current repo unless `--pooled` (`crew/internal/rate/report.jq:13`). There is no plan, profile or cohort key.
- `crew rate --advise <engine> <tier>` (`crew/internal/rate/advise.go:62-136`) ranks models over a 60-day window (`crew/internal/rate/advise.go:15`), drops code-mode rows (`crew/internal/rate/advise.go:75-77`) and folds an alias with its current full id (`crew/internal/rate/canon.go:64-78`, table `crew/internal/rate/canon.go:10-15`). It is advice only (`crew/internal/rate/advise.go:22`).
- The owner's 2026-11-29 read (60 days, claude `standard`): burn per merged PR haiku 0.35h, sonnet 1.70h, opus 3.03h; merge about 100% for all; rework 0.1 / 0.6 / 1.3. These are observational and confounded by selection: haiku gets bounded, fully specified work; opus gets escalations and security work.

### Class promotions (D5)

- `rate.Run` runs `o.ClassCheck` after a successful default-mode sweep (`crew/internal/rate/rate.go:167-170`); `--sweep-all` returns before it (`crew/internal/rate/rate.go:156-160`). It is wired at `crew/main.go:1261` for `crew rate` and `crew/main.go:1844` for reap, whose sweeps run at `crew/internal/reap/autosweep.go:84` and `crew/internal/reap/autosweep.go:140`.
- `Rated` keeps settled owned PRs and PR-less failed runs, and drops review and code-mode runs (`crew/internal/classes/stats.go:18-39`). `Collect` keys stats by raw `(engine, tier, model)` (`crew/internal/classes/stats.go:6`, `crew/internal/classes/stats.go:42-75`).
- `minRuns = 5` and `burnSlack = 1.25` (`crew/internal/classes/promote.go:29-34`). `guardrails` checks merge rate no lower, rework no higher and burn per merged at most 1.25× (`crew/internal/classes/promote.go:342-373`); `candidates` adds the non-numeric reasons, including "incumbent has no rated runs" (`crew/internal/classes/promote.go:277-339`); `verdict` blocks on conflicting trials (`crew/internal/classes/promote.go:220-259`).
- `Check` (`crew/internal/classes/promote.go:428-490`), `Promote` (`crew/internal/classes/promote.go:494-528`) and `Revert` (`crew/internal/classes/promote.go:532-566`) all write through `apply` (`crew/internal/classes/promote.go:606-682`): a mkdir lock (`crew/internal/classes/promote.go:638-642`), a refusal when peers would drop the announcement (`crew/internal/classes/promote.go:669-671`), then a bus msg from `crew:class` (`crew/internal/classes/promote.go:676`, `msgRow` `crew/internal/classes/promote.go:695-702`) and a decision row (`peer.DecisionRow`, `crew/internal/peer/decisions.go:20-32`). A change that cannot be announced is not made.
- State: `Change{from,to,ts,by,why}` (`crew/internal/classes/state.go:37-44`), `Entry{default,history,vetoed}` (`crew/internal/classes/state.go:49-53`), `State = map[engine]map[class]Entry` (`crew/internal/classes/state.go:56`), `StatePath` (`crew/internal/classes/state.go:68-70`), lock name (`crew/internal/classes/state.go:33`). `Load` treats every top-level key as an engine (`crew/internal/classes/state.go:140-161`), and a writer refuses on any warning (`crew/internal/classes/state.go:77-83`, `crew/internal/classes/promote.go:645-648`). `model-resolve.sh` reads `.default` per engine and class (`adapters/core/model-resolve.sh:185`).
- Opt-out: `Settings.AutoPromote`, absent means on (`crew/internal/classes/settings.go:59-64`), validated as a boolean (`adapters/core/dispatch-config.sh:566-567`). The worker refusal is an accident guard (`crew/internal/classes/promote.go:142-149`, `crew/main.go:768-773`). `crew decide` is `crew/internal/status/decide.go:15-40`. Protocol text: `adapters/core/protocols/DISPATCHER_PROTOCOL.md:93`, `adapters/core/protocols/DISPATCHER_PROTOCOL.md:97`.

### Gates

Local order in `dispatch`, all before any scaffolding:

1. Sigil resolution (`adapters/core/dispatch.sh:3796-3809`).
2. `model_gate` (`adapters/core/dispatch.sh:3839`, called `adapters/core/dispatch.sh:3941`).
3. Tier gate, skipped by `--ignore-map` (`adapters/core/dispatch.sh:3974`, flag `adapters/core/dispatch.sh:3539-3541`); a sigil's class must be in `admits` (`adapters/core/dispatch.sh:3978-3984`); refusal `adapters/core/dispatch.sh:4012`.
4. `refuse_claude_sonnet_cap` (`adapters/core/dispatch.sh:183-192`, called `adapters/core/dispatch.sh:4038`).
5. `budget_stop` (`adapters/core/dispatch.sh:324-336`, called `adapters/core/dispatch.sh:4081`) and `absolute_limit_stop` for `limit_reached` (`adapters/core/dispatch.sh:344`, called `adapters/core/dispatch.sh:4092`).
6. `pace_rule_target` (`adapters/core/dispatch.sh:211`, lead call with `model_sigil` `adapters/core/dispatch.sh:4234`).
7. The `DISPATCH_PRECHECK` exit (`adapters/core/dispatch.sh:4337`).
8. Local `_spec_lint` (`adapters/core/dispatch.sh:4410`).

The EXIT cleanup trap is installed later still (`adapters/core/dispatch.sh:4952`). On `--host` the controller runs `_spec_lint --no-host-checks` (`adapters/core/dispatch.sh:3060`) and the remote half skips it (`adapters/core/dispatch.sh:4410`). `--host` refuses `--profile` (`adapters/core/dispatch.sh:3023`) and refuses `DISPATCH_CLASS_SIGIL` in its environment (`adapters/core/dispatch.sh:3027`); it forwards the typed positional model to the remote (`adapters/core/dispatch.sh:3182`), which resolves a sigil against its own caches, while the controller resolves claude sigils only for its own gates (`adapters/core/dispatch.sh:3105-3112`).

### What is missing

- No cohort features in the ratings store: `plan` and `task_profile` stop at the dispatch row, spec-lint stops at stderr.
- No randomized evidence. Every comparison is observational and confounded by the dispatcher's selection.
- Class promotion compares models within one class; it cannot say which class leads a tier for a kind of task.
- spec-lint never checks the haiku criteria. Its host-dependent warnings say nothing about the spec: no origin default branch (`crew/internal/speclint/speclint.go:148`), cannot list the tree (`crew/internal/speclint/speclint.go:153`), cannot search for the issue (`crew/internal/speclint/speclint.go:272`), a foreign-platform tool (`crew/internal/speclint/speclint.go:398`), not on PATH (`crew/internal/speclint/speclint.go:402`), cannot read workflows (`crew/internal/speclint/speclint.go:483`). The check name does not separate them: `premise`, `path` and `ci` each mix host and content findings (`crew/internal/speclint/speclint.go:300`, `crew/internal/speclint/speclint.go:352`, `crew/internal/speclint/speclint.go:472`, `crew/internal/speclint/speclint.go:497`).

## 4. Approaches compared

All three must record cohort features (§5.1); they differ in what consumes them.

### A: extend class promotions with cohort keys

Reuse `Rated`, `guardrails`, `apply`, the class lock, the announcement, the veto list and the opt-out shape. Add trial declarations and cohort-keyed route entries in a sibling state file, a `crew trial` and `crew route` command pair modelled on `crew class`, and the `@auto` sigil that consumes them.

### B: separate trial ledger and routing table

An append-only `routing-trials.jsonl` and a `routing.json` table, each with its own CLI, stats fold, announcer and opt-out key. Nothing in `crew/internal/classes` changes.

### C: advice only

`crew rate --advise` gains a cohort filter and the dispatcher applies what it reads. No new state, no `dispatch` change. This is the status quo extended, and it is P2's interim.

### Criteria

| criterion                | A: extend class promotions                                     | B: separate ledger and table                                           | C: advice only              |
| ------------------------ | -------------------------------------------------------------- | ---------------------------------------------------------------------- | --------------------------- |
| guardrail engine         | one: `guardrails` (`crew/internal/classes/promote.go:342-373`) | two, which can drift apart                                             | none                        |
| announce path            | one: `apply`, so an unannounceable change is never made        | a second announcer that must re-implement the drop check               | none                        |
| opt-out vocabulary       | `autoRoute` beside `autoPromote`                               | a new key with its own semantics                                       | not needed                  |
| composition with classes | route picks the class, class-state picks the model             | must be re-solved; a table naming models would bypass class promotions | dispatcher composes by hand |
| randomized evidence      | yes, assignment inside `dispatch`                              | yes                                                                    | no; selection bias stays    |
| new surface              | route file, trial state, `@auto`, `crew trial`, `crew route`   | the same plus a stats fold and announcer                               | one flag                    |
| risk to class promotions | `Collect` and `apply` widen; class tests must stay green       | none                                                                   | none                        |
| audit trail              | `history` in the state file plus bus and decision rows         | append-only ledger                                                     | none                        |

**Pick: A.** One guardrail engine, one announce path and one opt-out vocabulary mean an owner who understands class promotions already understands routes. Routes and class promotions compose as two orthogonal layers. B's one gain, isolation from the class code, costs a second copy of the safety rules most likely to drift. C keeps the owner tuning by hand and never removes selection bias.

**What A costs.** `Collect` keys stats by raw model id; trial evaluation needs stats keyed by `(trial id, arm)` from the row's `trial` stamp, so the fold is generalized or a sibling fold added. `apply` is keyed by `(engine, class)` and resolves tiers through `TiersOf`; it is generalized to take a state path and a key, or the route writer gets a thin twin sharing the lock, the drop check and `announce`. `guardrails` is exported to the new package.

## 5. Design

All schemas below are proposed.

### 5.1 Cohorts and recorded features

| signal                   | at dispatch time                                           | on dispatch row today                       | in ratings rows today                                                             | proposed role                         |
| ------------------------ | ---------------------------------------------------------- | ------------------------------------------- | --------------------------------------------------------------------------------- | ------------------------------------- |
| engine                   | yes                                                        | yes (`adapters/core/dispatch.sh:5427`)      | yes (`crew/internal/rate/records.jq:82`)                                          | key                                   |
| tier                     | yes                                                        | yes                                         | yes                                                                               | key                                   |
| `--plan`                 | yes (`adapters/core/dispatch.sh:3445`)                     | yes (`adapters/core/dispatch.sh:5427`)      | no                                                                                | key                                   |
| spec-lint result         | yes, if `DISPATCH_SPEC` (`adapters/core/dispatch.sh:2982`) | no                                          | no                                                                                | key as `spec_clean`; summary recorded |
| `task_profile`           | yes (`adapters/core/dispatch.sh:3589`)                     | when set (`adapters/core/dispatch.sh:5435`) | no                                                                                | key (`none` when unset)               |
| security-adjacent        | only as `--profile security`                               | only as `task_profile`                      | no                                                                                | exclusion                             |
| `--ignore-map`           | yes (`adapters/core/dispatch.sh:3539`)                     | no                                          | no                                                                                | exclusion (`@auto` refused)           |
| repo                     | yes                                                        | yes                                         | yes (`crew/internal/rate/records.jq:80`)                                          | scope, not key                        |
| files touched            | no                                                         | no                                          | no                                                                                | auxiliary: spec path count only       |
| effort                   | yes                                                        | yes                                         | yes (`crew/internal/rate/records.jq:83`)                                          | recorded; future axis                 |
| `task_kind`, `code_mode` | yes                                                        | yes                                         | yes (`crew/internal/rate/records.jq:86`, `crew/internal/rate/records.jq:143-148`) | filter, as `Rated` does today         |
| typed sigil              | yes (`adapters/core/dispatch.sh:3796`)                     | no                                          | no                                                                                | recorded for the opt-out audit        |
| title, branch            | yes                                                        | yes                                         | yes                                                                               | never a key: dispatcher-chosen        |

**Cohort key** (proposed): `(engine, tier, plan, spec_clean, task_profile|none)`, written as `claude/standard/plan=provided,spec_clean=true,profile=none`. A trial or route names a cohort pattern over the last three dimensions; an unnamed dimension matches any value.

**Why it stays small.** Every binary dimension halves the runs per cell, and the stopping rule needs 5 rated runs per arm. Repo is a scope, not a dimension: a route is global unless a trial was declared `--repo`, which keeps every repo's runs pooled into one cell by default. Files touched is unknown before the worker plans; spec-lint's path count is recorded only as an auxiliary field. Effort is recorded but not keyed (open question 2).

**`spec_clean`** (proposed): spec-lint ran on a `DISPATCH_SPEC` with zero spec-content findings: structure errors (`crew/internal/speclint/speclint.go:205`, `crew/internal/speclint/speclint.go:211`, `crew/internal/speclint/speclint.go:215`), issue already referenced (`crew/internal/speclint/speclint.go:300`), path not on the default branch (`crew/internal/speclint/speclint.go:352`), and CI command findings (`crew/internal/speclint/speclint.go:472`, `crew/internal/speclint/speclint.go:497`). The host-dependent findings listed in §3 are recorded by category and never count. `DISPATCH_SKIP_SPEC_LINT=1` (`adapters/core/dispatch.sh:2998-3002`) or no spec gives `spec_clean=false`. P1 adds a `--json` mode to spec-lint that marks each finding `host: true|false`, so the split is code, not message matching. The row keeps the counts, so the definition can change later without re-dispatch.

`spec_clean` is a necessary, not sufficient, proxy. spec-lint does not check root cause, file list, approach or acceptance quality, so `--plan provided` remains the dispatcher's assertion that the task meets `adapters/core/protocols/dispatch-orchestration.md:116`. Loose use of `--plan provided` is a gaming risk that the opt-out audit (§5.2) and drift (§6) catch only in part.

**`security_adjacent`** (proposed): true when `--profile security` is used or the new `dispatch --security` flag is passed; default false. Leaving it unset makes a security-adjacent run eligible for `@auto`. The proposed audit signal (a run whose review roster included `security-reviewer`, `adapters/core/protocols/WORKER_REVIEW.md:47`, is flagged in the routing report) is open question 4, not a gate.

**New dispatch-row fields** (proposed):

```json
{
  "kind": "dispatch",
  "plan": "provided",
  "model_sigil": "@auto",
  "security_adjacent": false,
  "spec_lint": {
    "ran": true,
    "by_category": { "structure": 0, "premise": 0, "path": 0, "ci": 0 },
    "host_by_category": { "premise": 0, "path": 0, "runnable": 1, "ci": 0 },
    "spec_paths": 7
  },
  "cohort": "claude/standard/plan=provided,spec_clean=true,profile=none",
  "trial": {
    "id": "t-1795900000",
    "arm": "cheap",
    "draw": "0.41723",
    "forced": false
  },
  "route": { "rule": null, "source": "trial" }
}
```

`trial` is absent when no trial matched; `{id, arm: null, opted_out: true}` when an eligible cohort was dispatched with an explicit model or `@class`. `route.source` is `trial|route|tier|explicit`, and `route.rule` names the route key when `source` is `route`. `records.jq` carries `plan`, `task_profile`, `security_adjacent`, `model_sigil`, `spec_lint`, `cohort`, `trial` and `route` into the store; older rows fold with null, as `task_kind` already does (`crew/internal/rate/records.jq:85-86`).

**Ordering requirement.** Local `_spec_lint` runs at `adapters/core/dispatch.sh:4410`, after sigil resolution (`adapters/core/dispatch.sh:3796`), `model_gate` and the pace gate. P1 needs no move: the row is written after it. P4 must run the spec-lint summary ahead of model resolution when the model is `@auto`, keeping the relative-path fix it relies on (`adapters/core/dispatch.sh:4404-4406`). On `--host` the controller reuses its existing run (`adapters/core/dispatch.sh:3060`). The cohort is computed once, on the controller.

### 5.2 Trials

**Declaration** (proposed), from the dispatcher pane only, refused under `CREW_WORKER_ID` like `crew class`:

```text
crew trial start <engine> <tier> --cohort <k=v,...> --arms <class>,<class> [--per-arm N] [--max-days D] [--repo]
crew trial stop <id>
crew trial status [<id>]
```

Both arms must be in the tier row's `admits`. `--repo` scopes the trial to the current repo slug. Only the owner starts a trial. The sweep may propose one (a msg, never a start) when `--advise` data shows a cheaper admitted class with thin evidence in a cohort.

The word "trial" already names a newer model inside a class (`crew/internal/classes/promote.go:277`, "Class trials" in `crew/internal/classes/report.go:16`). This design calls its trials routing trials in every message and report line.

**Assignment.** Inside `dispatch`, only when the dispatcher passes `@auto` and the resolved cohort matches an active trial. An explicit model or `@class` is dispatcher judgment, not a trial run; it is stamped `opted_out` when the cohort was eligible, so the report can show the opt-out rate per cohort.

| method                                   | predictable by the dispatcher                                   | balance               | verdict     |
| ---------------------------------------- | --------------------------------------------------------------- | --------------------- | ----------- |
| alternation                              | yes: the last arm is visible in `crew trial status` and the bus | exact                 | rejected    |
| hash of branch or title                  | yes: the dispatcher chooses both                                | approximate           | rejected    |
| hash of timestamp or run id              | computable before the call                                      | approximate           | rejected    |
| crypto-random draw at assign, with a cap | no: drawn after `@auto` and the cohort are fixed                | cap of 2 on committed | recommended |

The draw uses `crypto/rand`; the arm is the draw's half unless committed counts differ by 2, in which case the lagging arm is forced (`forced: true`). The draw value is stamped on the row for audit.

**State** (proposed), in `model-route-state.json` under `trials`, beside `routes`:

```json
{
  "trials": [
    {
      "id": "t-1795900000",
      "engine": "claude",
      "tier": "standard",
      "cohort": "plan=provided,spec_clean=true",
      "repo": null,
      "arms": ["cheap", "standard"],
      "arm_models": { "cheap": "haiku", "standard": "sonnet" },
      "per_arm": 5,
      "max_days": 60,
      "started_ts": 1795900000000,
      "state": "active",
      "assigned": { "cheap": 3, "standard": 2 },
      "refused": { "cheap": 0, "standard": 1 },
      "reserved": { "r-8f1c": { "arm": "cheap", "ts": 1795990000000 } }
    }
  ],
  "routes": {},
  "repo_routes": {}
}
```

`state` is `active|paused|concluded|inconclusive|stopped`. The file is new, so it never collides with `model-class-state.json`'s `map[engine]map[class]Entry`. It lives in the same per-machine data directory (`crew/internal/classes/state.go:59-65`).

**Mechanics** (proposed).

- **Reserve and commit.** `dispatch` calls `crew trial assign`, which takes the class lock (`crew/internal/classes/state.go:33`), picks the arm and records a reservation; concurrent dispatches on one machine serialize. After the dispatch row is appended (`adapters/core/dispatch.sh:5438`), `crew trial commit <token>` moves it into `assigned`. Any earlier exit (a gate refusal, `model_gate`, a claim conflict, a worktree failure) runs `crew trial release <token>` from an EXIT trap armed at the reservation, since today's trap is installed only at `adapters/core/dispatch.sh:4952`. A gate refusal also increments `refused[arm]`. The balance cap counts committed assignments only. A reservation older than one hour is dropped by the next assign.
- **Idempotency.** Only a real controller-side launch assigns. `DISPATCH_PRECHECK`, the resume precheck, `dispatch resume` and the remote half of `--host` never assign; they carry the controller's resolved id and the trial stamp: a new `DISPATCH_TRIAL` variable beside `DISPATCH_CLASS_SIGIL`, forwarded on `--host` as an `--env` entry beside `DISPATCH_SESSION_ID` (`adapters/core/dispatch.sh:3169`), plus a `trial:` header in `WORKER_TASK.md` so a resume re-stamps the same `{id, arm, draw}`. On `--host` the controller forwards the concrete id it resolved, not a sigil, so the remote's class-state cannot change the arm's model.
- **One outcome per (trial id, branch).** A resume adds no record; a later dispatch on the same branch adds one, which evaluation ignores for the trial.
- **Intent to treat.** A run counts for its assigned arm even if it later escalates. The escalated re-dispatch names its model explicitly, so it is not a new trial run.
- **Class change mid-trial.** If the class default behind an arm moves off `arm_models` (a class promotion), the trial pauses: assign returns nothing, the sweep posts a msg, and the owner restarts or stops it. Runs are never pooled across models.

**Stopping.** Evaluate when each arm has at least `per_arm` rated trial runs (default 5). At `--max-days` (default 60, matching `crew/internal/rate/advise.go:15`) without that, the trial concludes `inconclusive`. Only trial-assigned runs are evidence; observational rows only propose trials.

**Decision rule.** Reuse `guardrails` pairwise. Arm X wins if `guardrails(X, Y)` is empty and `guardrails(Y, X)` is not. If both pass (which means merge rate and rework tie and burn is within 1.25× either way), the arm with the lower burn per merged PR wins. If neither passes, nothing changes. `guardrails` already fails on unmeasured rework and on no merged PR (`crew/internal/classes/promote.go:352-360`).

**Statistical honesty.** Five runs per arm has little power. Merge rate is about 100% on every claude model, so it rarely discriminates; rework and burn do. A rework mean over 5 runs moves by 0.2 per rework event, so one event can flip the rework check. "No worse" deliberately favours the cheaper arm on ties, and burn differences between classes are large (about 5× haiku to sonnet in the 60-day read), so burn is the most reliable signal. The design trades power for speed and relies on drift detection (§6) to catch a wrong call.

**Reporting.** A concluded trial posts a bus msg from `crew:route` and a `crew decide` row through the same `apply` path. `crew rate --report` gains a "Routing trials" section (arms, assigned, refused, opted out, rated, the guardrail each arm fails). `crew trial status` prints the same for one trial.

### 5.3 Routing rules

A concluded trial writes a route in `model-route-state.json` (proposed):

```json
{
  "routes": {
    "claude/standard/plan=provided,spec_clean=true": {
      "default": "cheap",
      "history": [
        {
          "from": "standard",
          "to": "cheap",
          "ts": 1796000000000,
          "by": "auto",
          "why": "trial t-1795900000: runs 5 vs 5, merge 100% ≥ 100%, rework 0.2 ≤ 0.6, burn/merged 0.35h ≤ 1.25×1.70h"
        }
      ],
      "vetoed": [],
      "trial": "t-1795900000",
      "baseline": { "loser_merge": 1.0, "winner_rework": 0.2 },
      "suspended": null,
      "stale": false
    }
  },
  "repo_routes": { "noamsto/dispatcher": {} }
}
```

Each route reuses the `Entry` and `Change` shape, with `default` naming a class. A promotion that would overlap an existing route at equal specificity is blocked, as conflicting class trials are (`blockedConflicts`, `crew/internal/classes/promote.go:253-254`).

**Why a sibling file.** `State` is `map[engine]map[class]Entry` (`crew/internal/classes/state.go:56`), read by `model-resolve.sh` per engine and class (`adapters/core/model-resolve.sh:185`). A top-level `routes` key would be read as an engine by `Load` (`crew/internal/classes/state.go:140-161`); its entries would raise warnings, and a writer refuses on any warning, which would block every class change. The sibling file shares the directory, the lock and the announce path, and no existing reader sees it.

**Scope.** Global by default. A trial declared `--repo` writes to `repo_routes.<slug>`, which wins over a global route for that repo.

**`@auto` resolution** (proposed):

1. Refuse `@auto` with `--ignore-map`, `--security` or `--profile security`: the dispatcher must name the model.
2. Compute the cohort from the spec-lint summary, `--plan` and `task_profile`.
3. An active, unpaused trial matching the cohort (repo trial first): `crew trial assign` gives the arm.
4. Else the most specific unsuspended route (repo, then global). A route to a class the tier row does not admit is ignored with a warning.
5. Else the tier row's class (`classes.<engine>.tiers.<tier>.class`).
6. The class becomes `@<class>` and goes through `_class_sigil` (`adapters/core/launcher-common.sh:636-669`) to the class default in class-state, then to a model id. `model_sigil` is set to `@<class>`, so the tier gate's `admits` check (`adapters/core/dispatch.sh:3978-3984`) and every later gate run on the resolved id unchanged.

Routes and class promotions are orthogonal: the route picks the class, class-state picks the model behind it. An omitted model does not mean `@auto` (O9).

**Interim behaviour.** With no route (no trial yet, or an inconclusive one), `@auto` falls back to the tier row's class. For claude `standard` that is sonnet (`adapters/core/defaults.json:159-161`), which contradicts the owner's 2026-11-29 haiku rule (`adapters/core/protocols/dispatch-orchestration.md:116`). P5 therefore seeds that rule as an owner-forced route: `crew route promote claude standard plan=provided,spec_clean=true cheap` (`by: "promote"`). Until P5 ships, the dispatcher keeps passing explicit models outside a trial.

**Advice only as the end state** (approach C) is rejected: it is phase P2's interim, and it never removes selection bias.

### 5.4 The loop

```mermaid
flowchart TD
  OWN["Owner: crew trial start"] --> TS["model-route-state.json: trials"]
  DSP["Dispatcher: dispatch tier @auto"] --> REFQ{"--ignore-map or security_adjacent?"}
  REFQ -->|yes| REF["Refused: name the model"]
  REFQ -->|no| COH["Cohort computed on the controller"]
  COH --> TRQ{"Active trial matches cohort?"}
  TS --> TRQ
  TRQ -->|yes| ASN["crew trial assign: crypto draw, balance cap"]
  TRQ -->|no| RTQ{"Unsuspended route matches?"}
  RTQ -->|yes| RCL["Route class"]
  RTQ -->|no| TCL["Tier row class"]
  ASN --> CLS["Class"]
  RCL --> CLS
  TCL --> CLS
  CLS --> SIG["_class_sigil: class-state default to model id"]
  SIG --> GAT["Gates: model_gate, admits, sonnet cap, budget_stop, limit_reached, pace"]
  GAT -->|refused| REL["Reservation released, refused per arm"]
  GAT -->|pass| ROW["Dispatch row: cohort, trial, route"]
  ROW --> RUN["Worker run"]
  RUN --> SWP["Ratings sweep: cohort fields in the store"]
  SWP --> EVL{"Each arm at per_arm rated runs? Guardrails pairwise"}
  EVL -->|"cheaper-or-equal winner, autoRoute on"| RWR["Route written via apply: bus msg and crew decide"]
  EVL -->|"autoRoute off or costlier winner"| PRO["Propose only: crew route promote"]
  EVL -->|"neither passes or max-days"| INC["Inconclusive: no change"]
  RWR --> RS["model-route-state.json: routes"]
  RS --> RTQ
  SWP --> DRQ{"Drift over last 5 routed runs?"}
  DRQ -->|yes| SUS["Route suspended, bus msg"]
  SUS --> RS
```

## 6. Guardrails and trust

**Opt-out** (proposed). `classes.<engine>.autoRoute` and `classes.<engine>.tiers.<tier>.autoRoute`, boolean, absent means on, mirroring `autoPromote` (`crew/internal/classes/settings.go:59-64`). False makes conclusions propose-only: the sweep prints the `crew route promote` line instead of writing. `dispatch-config.sh` validates both, extending the key allowlist at `adapters/core/dispatch-config.sh:566`.

**Commands** (proposed). `crew route revert <engine> <tier> <cohort>` pops the route's last change and vetoes that class for that cohort, as `Revert` does for a class (`crew/internal/classes/promote.go:532-566`). `crew route promote <engine> <tier> <cohort> <class>` writes an owner-forced route, clears its veto and lifts a suspension. Both refuse under `CREW_WORKER_ID` and write through `apply`.

**Precedence.** Route resolution happens before the gates and never bypasses them:

- The pace gate (`adapters/core/dispatch.sh:211`), `budget_stop` (`adapters/core/dispatch.sh:324`) and `limit_reached` (`adapters/core/dispatch.sh:344`) see the resolved id as if typed.
- Tier rows and `admits`: a route to a class the row does not admit is ignored with a warning; the tier gate still refuses an id the row does not admit.
- The sonnet cap (`adapters/core/dispatch.sh:183`) applies to the resolved id.
- `@auto` with `--ignore-map` is refused: an ignored map is the human's model decision, and an automatic choice cannot borrow it.
- `@auto` with `security_adjacent` is refused, so the security lean (`adapters/core/protocols/DISPATCHER_PROTOCOL.md:69`, `adapters/core/protocols/dispatch-orchestration.md:110`) stays judgment and the exclusion can never lower the model to the tier class.
- Routing never changes the tier, so "a small change to a condition, guard or error path is never `trivial`" (`adapters/core/protocols/dispatch-orchestration.md:116`, `adapters/core/protocols/dispatch-orchestration.md:759`) stays the dispatcher's call.

**Direction.** Automatic promotion only writes a class cheaper than or equal to the tier row's class, in the order cheap < standard < premium, the order of the resolver's burn floor weights 1 < 2 < 4 (`crew/internal/classes/settings.go:68-71`). A costlier winner is propose-only.

**Minimum evidence.** The stopping rule of §5.2: `per_arm` rated trial runs per arm, intent to treat, one outcome per branch.

**Drift.** After promotion the sweep tracks runs stamped `route.rule`. Over the last 5 rated routed runs, a merge rate below the trial's losing-arm merge rate, or mean rework above 1.5× the winning arm's trial mean (thresholds: O8), suspends the route: `@auto` falls back to the tier class, and the sweep posts a msg from `crew:route` and a decision row. Revert and veto stay the owner's.

**Stale routes.** A class promotion behind a routed class marks the route `stale` in the report and proposes a re-trial; the route keeps applying.

**Trust.** The state file is untrusted crew data, like class-state (`docs/model-classes.md` §7).

| attack                                      | bound                                                                                                                                                                                                         |
| ------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| forged route naming a costlier class        | the cheaper-only rule binds only the automatic writer; a direct write is bounded by `admits` (`adapters/core/dispatch.sh:3978-3984`) and the pace gate on premium rungs, the residual class-state already has |
| forged trial or reservation                 | an arm must be a class the row admits; the reservation TTL drops orphans; the report shows `assigned`, `refused` and opt-out counts                                                                           |
| dispatcher sends only easy tasks to `@auto` | eligible runs with explicit models are stamped `opted_out`; the report shows opt-out rate per cohort                                                                                                          |
| dispatcher aborts and retries to redraw     | the arm is printed only after commit; pre-row exits count in `refused` per arm                                                                                                                                |
| loose `--plan provided`                     | partly caught by drift and the opt-out audit; `spec_clean` requires a linted spec                                                                                                                             |
| `security_adjacent` left unset              | not bounded by code; audit signal is open question 4                                                                                                                                                          |
| a worker runs `crew trial` or `crew route`  | `WorkerRefusal`, an accident guard only (`crew/internal/classes/promote.go:142-149`)                                                                                                                          |
| a change peers would drop                   | not made (`crew/internal/classes/promote.go:669-671`)                                                                                                                                                         |
| garbled or oversized state file             | read like class-state: bounded, regular file only, writers refuse on any warning (`crew/internal/classes/state.go:77-125`); `@auto` then falls back to the tier class with a warning                          |

## 7. What is automatic

| action                                                                     | mode                       | reason                                                   |
| -------------------------------------------------------------------------- | -------------------------- | -------------------------------------------------------- |
| record cohort features                                                     | automatic                  | read-only facts about the dispatch                       |
| assign an arm within a declared trial                                      | automatic                  | the owner declared the trial; randomness is the point    |
| conclude a trial and promote a cheaper-or-equal route                      | automatic unless opted out | mirrors D5: bounded by guardrails, announced, revertible |
| suspend a drifting route                                                   | automatic                  | fails toward the tier row's class, the status quo        |
| propose a trial                                                            | propose-only               | starting an experiment spends quota on a hypothesis      |
| promote a costlier route                                                   | propose-only               | spends more by default; the owner's call                 |
| re-trial after a class change                                              | propose-only               | the old evidence is about a different model              |
| revert or veto a route                                                     | propose-only               | the owner's undo, as for classes                         |
| tier, engine, honest cohort fit, explicit model, escalation, security flag | dispatcher judgment        | needs task context no recorded feature captures          |

**Each new mechanism against "extend class promotions".**

- **Trial declarations.** Class trials need none: the catalog supplies the candidate and the incumbent is the control. A routing trial compares two existing classes on one cohort, which no catalog entry implies, so someone must declare it; declaring is the owner's because it spends quota.
- **Route file.** Required by the class-state reader contract (§5.3). It reuses `Entry`, `Change`, the lock and `apply`.
- **`@auto`.** Class promotions change what `@standard` means; they never change which class a task gets. Assignment and routing need a sigil the dispatcher passes on purpose, so explicit models keep their meaning.
- **`crew trial assign`.** Assignment must be atomic across concurrent dispatches and unpredictable to the caller, which shell in `dispatch` cannot provide alone; it reuses the class lock.

## 8. Phased plan

Each phase is a separate PR. Tiers and engines are proposed. CI labels, copied from `.github/workflows/ci.yml`:

- **K1** plain `nix flake check` (CI evaluates it with `nix flake check --no-build`, `.github/workflows/ci.yml:200`, then builds every check, `.github/workflows/ci.yml:211-214`)
- **K2** `nix develop -c shellcheck adapters/core/*.sh adapters/core/reviewers/*.sh scripts/*.sh` (`.github/workflows/ci.yml:26`)
- **K3** `go vet` and `golangci-lint` for crew and dash (`.github/workflows/ci.yml:28`)
- **K4** `CREW_DRIFT_REQUIRED=1 go test ./...` plus the drift oracles (`.github/workflows/ci.yml:35`)
- **K5** `nix develop -c ./scripts/gen-adapters.sh`, then `git diff --exit-code` (`.github/workflows/ci.yml:37-39`)
- **K6** `nix develop -c bash scripts/bats-shard.sh --check` (`.github/workflows/ci.yml:44`)
- **K7** `scripts/harness-manifest.sh --check` and `scripts/harness-inventory.sh --check` (`.github/workflows/ci.yml:51-53`)
- **K9** the sharded bats suite (`.github/workflows/ci.yml:88`, shard list `.github/workflows/ci.yml:98`, `bats --jobs` `.github/workflows/ci.yml:120`)

K6 and K7 apply to any phase that adds bats cases; K5 to any phase that edits protocol text. `tests/module.bats` (`.github/workflows/ci.yml:69`) is not touched. Phases that edit protocol text route to a non-claude engine, because the claude permission classifier blocks protocol edits (`docs/model-classes.md:357`).

| phase                         | tier     | engine          | files                                                                                                                                                                                                                                                                                                   | acceptance                                                                                                                                                                                                                                                                                                                                                                                                                                              | CI                   | protocol? |
| ----------------------------- | -------- | --------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | -------------------- | --------- |
| P1 record cohort features     | standard | claude          | `crew/internal/speclint/speclint.go` (`--json`, per-finding `host`), `adapters/core/dispatch.sh` (row fields), `crew/internal/rate/records.jq`, `crew/internal/rate/sweep_cases_test.go`, `crew/internal/rate/testdata/`, speclint tests, `tests/dispatch.bats`                                         | new rows carry `spec_lint`, `security_adjacent` (from `--profile security`), `model_sigil`, `cohort`; ratings rows carry `plan`, `task_profile`, `security_adjacent`, `model_sigil`, `spec_lint`, `cohort`, `trial`, `route`; old rows fold with null; host findings never count toward `spec_clean`; no model choice changes                                                                                                                           | K1 K2 K3 K4 K6 K7 K9 | no        |
| P2 cohort view in `crew rate` | standard | claude or codex | `crew/internal/rate/report.jq`, `crew/internal/rate/advise.go`, `crew/internal/rate/report_cases_test.go`, `crew/internal/rate/advise_test.go`                                                                                                                                                          | `crew rate --report --cohort` groups by cohort; `--advise <engine> <tier> --cohort <k=v,...>` filters; rows without a cohort show `unknown`; read-only                                                                                                                                                                                                                                                                                                  | K1 K3 K4             | no        |
| P3 trial declarations         | standard | claude          | a new `crew/internal/routes/` package (state file, `Load`, `Save`), `crew/main.go` (`crew trial start\|stop\|status`), Go tests                                                                                                                                                                         | `crew trial start` writes a trial under the class lock and announces it; arms must be admitted classes; refused under `CREW_WORKER_ID`; a garbled file refuses writes; nothing assigns yet                                                                                                                                                                                                                                                              | K1 K3 K4             | no        |
| P4 `@auto` and assignment     | deep     | claude (opus)   | `adapters/core/dispatch.sh`, `adapters/core/dispatch-resume.sh`, `adapters/core/launcher-common.sh`, `crew/internal/routes/` (`assign`, `commit`, `release`), `crew/main.go`, `tests/dispatch.bats`, `tests/dispatch-resume.bats`                                                                       | `@auto` resolves trial arm, else tier class; refused with `--ignore-map`, `--security` or `--profile security`; spec-lint summary runs before model resolution locally and reuses the `--host` controller run; reserve, commit and release with an EXIT trap; `refused` counted per arm; row and `WORKER_TASK.md` carry `trial:`; precheck, resume and remote half never assign; a concurrent-dispatch test holds the cap; existing gate bats unchanged | K1 K2 K3 K4 K6 K7 K9 | no        |
| P5 conclusion and routes      | standard | claude          | `crew/internal/routes/`, `crew/internal/classes/promote.go` (export `guardrails`, generalize `apply`), `crew/main.go` (`crew route promote\|revert`), `adapters/core/dispatch.sh` (route lookup), `adapters/core/dispatch-config.sh` (`autoRoute`), `tests/dispatch-config.bats`, `tests/dispatch.bats` | the sweep concludes trials by pairwise guardrails; a cheaper-or-equal winner is written through `apply` with a `crew:route` msg and a decision row; opt-out or costlier winner prints the promote line; `autoRoute` validated per engine and tier; `@auto` consumes routes; class tests unchanged; owner seeds the claude `standard` haiku route                                                                                                        | K1 K2 K3 K4 K6 K7 K9 | no        |
| P6 drift and stale marking    | standard | claude          | `crew/internal/routes/`, its report lines, Go tests                                                                                                                                                                                                                                                     | drift thresholds suspend a route with a msg and a decision row; a class promotion behind a route marks it stale and proposes a re-trial; report shows both                                                                                                                                                                                                                                                                                              | K1 K3 K4             | no        |
| P7 protocol text              | standard | pi (non-claude) | `adapters/core/protocols/DISPATCHER_PROTOCOL.md`, `adapters/core/protocols/dispatch-orchestration.md`, generated copies via `scripts/gen-adapters.sh`                                                                                                                                                   | the edits in §9 land; generated copies match                                                                                                                                                                                                                                                                                                                                                                                                            | K1 K5 K9             | yes       |

P1 and P2 change no behaviour; P2 needs P1's ratings fields. P3 needs nothing from P2. P4 needs P1 (row fields) and P3 (state). P5 needs P4. P7 follows P5, so the protocol never describes routes that do not resolve.

**After P4.** The owner's hand A/B on claude `standard` becomes the first declared trial: `crew trial start claude standard --cohort plan=provided,spec_clean=true --arms cheap,standard`. The dispatcher passes `@auto` for fully specified standard tasks and stops alternating by hand. Until P5 lands, a task outside that cohort keeps an explicit model.

## 9. Proposed protocol edits

Listed, not made. P7 lands them.

- `adapters/core/protocols/DISPATCHER_PROTOCOL.md:93-97`: a "Routing trials and routes" paragraph after "Model-class promotions": `@auto` and when to pass it (the task honestly fits the cohort; never for security-adjacent work, which names its model), the `crew:route` msg as a report, `crew route revert` and `crew route promote` from the dispatcher pane only, the `autoRoute` opt-out, and that workers never run `crew trial` or `crew route`.
- `adapters/core/protocols/dispatch-orchestration.md:107-116`: the claude `standard` cell and "Haiku on claude" state that the fully specified haiku lead is a route (`@auto` with `--plan provided` and a clean spec), that the dispatcher still owns the haiku criteria spec-lint cannot check, and that `@auto` is refused with `--ignore-map` or a security flag.
- Generated protocol copies via `scripts/gen-adapters.sh`, checked by K5.

## 10. Open questions

1. **Statistics beyond guardrails.** A sequential test or a Bayesian posterior on burn would use runs more efficiently than a fixed n=5. Out of scope here; the guardrails stay the decision rule.
2. **Effort as a cohort axis.** Effort is recorded on every row (`crew/internal/rate/records.jq:83`). Keying on it would split cells further; a later trial could use effort arms instead.
3. **Profiles filling `@auto`.** `_apply_task_profile` fills an unset model as `@<class>` (`adapters/core/dispatch.sh:1756-1793`). A profile could fill `@auto` instead once routes exist; O9 keeps it out for now.
4. **Security audit signal.** Flag in the routing report any `@auto` run whose review roster included `security-reviewer` (`adapters/core/protocols/WORKER_REVIEW.md:47`). This is a report line, not a gate.
5. **Cross-host trials.** Trial and route state are per machine, like class-state. A `--host` run is assigned on the controller and counted there; peer dispatchers on other machines run their own trials. Sharing trial counts across peers would need the peer decision channel.
6. **Evidence per arm: 5 or 8.** O5. Eight halves the chance that one rework event decides a trial, at roughly 60% more runs per trial.
