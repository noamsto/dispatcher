# Super agent dreaming: scheduled retro and priors upkeep (#2277)

## Problem

The super agent (`docs/super-agent-design.md`) is the dispatcher's one long-lived, cross-repo agent. The owner wants it
to "dream": a recurring, unattended pass that turns what the fleet did into lasting improvements. The owner's words,
2026-12-14: "retro opens (and maybe fix in dispatcher repo) and memories should update and bookeeep priors repo", and
"i'd want to see priors already working. and all workers work with it and with dejavu".

Today none of it runs on its own:

- **The retro is manual and per repo.** The `retro` skill (`adapters/core/skills/retro/SKILL.md`) runs at a drained
  roster when a dispatcher model remembers to run it. Its step 4, `crew retro --sweep`, already files, reopens and
  dedups `retro-finding` issues (`crew/internal/retro/sweep.go`; #1497), but only for the repo it runs in. The super
  agent spans repos, so the fleet as a whole is never swept. Failed and blocked rows, review HIGH counts and follow-up
  batches never reach a rollup.
- **`priors import` is mostly blocked.** It runs only from reap's autosweep, at most once an hour
  (`crew/internal/reap/priors.go`). Measured on the home host on 2026-12-14, a dry run made 58 proposals and 0 direct
  writes:
  - 41 of the 58 waited on a held-back linked fact;
  - 9 were refused for `wikilink-dangling`, though Claude Code's memory format allows links to memories not yet
    written;
  - 18 were skipped with "no repo to scope the fact to";
  - 12 were quarantined.

  A real `priors import --engine claude` the same evening opened no review PR at all. Every proposal warned
  `refs/remotes/origin/main is not the remote's refs/heads/main; fetch first`: the personal store checkout's origin
  ref was stale. The priors write guard blocks every command run inside the store dir, the dispatcher's read-only git
  commands included, so no agent could fetch for it.

- **No fact is ever re-verified.** `priors list` shows every fact as "verified never". At least one is wrong:
  `dispatcher/no-openrouter-pi.md` says never to dispatch pi on OpenRouter, and the owner asked for OpenRouter pi work
  on 2026-12-14. No priors verb marks a fact verified, superseded or archived.
- **Workers do not use the memory they are handed.** Over four days of claude worker transcripts, about 200 sessions
  received the deja and priors session-start digests. 3 ran a `deja` lookup and 0 ran `priors`, though the worker
  protocols ask for both at the plan seam (#1493). Instructions alone did not work.
- **The super agent sees almost no facts.** It runs from the folder that holds the repos, and priors' tier 1 scopes to
  the session's repo. See the memory-lane design, "The super agent sees almost nothing today".

## What this design reuses

| piece                                   | where                                                                                    | role in dreaming                                                                                                                              |
| --------------------------------------- | ---------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------- |
| `crew retro --sweep` / `--apply-digest` | `crew/internal/retro`                                                                    | the issue writer: clustering labels, dedup against tracked issues, held/did-not-hold verdicts, harness findings routed to the dispatcher repo |
| `retro` skill                           | `adapters/core/skills/retro`                                                             | the model steps (labels, session summary) the dream reuses unchanged                                                                          |
| `crew rate --report`                    | `crew/internal/rate`                                                                     | routing outcomes per engine, model and tier                                                                                                   |
| `crew reap --fleet` repo set            | `crew/internal/reap`                                                                     | which repos have a crew bus                                                                                                                   |
| standing policies                       | `docs/superpowers/specs/2026-11-19-standing-policy-design.md`                            | the only path to an unasked fix                                                                                                               |
| memory lane                             | `docs/superpowers/specs/2026-12-06-super-agent-memory-lane-design.md` (H1-H4, N1, D1-D2) | the super agent's own memory and its revisit loop (Decision 4)                                                                                |
| hm-module timers                        | `nix/hm-module.nix` (`reap`, `refresh`)                                                  | the trigger's shape: a systemd user timer or launchd agent, off by default                                                                    |

## Goals and non-goals

Goals:

- a nightly pass that needs no owner prompt;
- deduplicated issues for recurring problems across every repo;
- small fixes only inside an owner-accepted standing policy;
- a priors store whose facts get imported, re-checked, corrected, archived and linked;
- workers that actually see the recalled sessions and facts for their task.

Non-goals:

- any change to priors' secret, scanner, content or size refusals;
- automatic merging beyond each repo's existing merge policy;
- memory as a source of fleet correctness (the bus wins, super-agent design section 5.3);
- closing issues without evidence (the sweep's verdicts already close the loop).

## Shape: a deterministic pass, then a model pass

A dream has two halves, split by what may run unattended.

1. **`crew dream` (DR3), no model.** It reads every repo's bus since the last dream's stamp and prints one digest:
   - per repo, recurring retro tags with counts;
   - failed and blocked rows (non-watchdog), grouped by `seam` and `tag`;
   - `metrics:` `review_high` and `notes[]`;
   - `follow-ups (untracked)` batches;
   - the retro sweep's proposed writes and its unclustered notes;
   - `crew rate --report --json`;
   - with `priors` on PATH, the store's health: import outcome counts (HP1 adds `priors import --json`) and stale and
     pending counts (HP3's `priors stats --json`).

   `--apply` applies a repo's sweep plan when its digest is unchanged and it needs no labels. No model judgement is
   involved, so a timer can run it.

2. **The super agent's dream (DR4), the model.** `crew dream --notify` posts one `dream` msg to the super lane when the
   super crew's roster is drained. The super agent then, per its protocol's Dreaming section and the `dream` skill:
   1. clusters unclustered notes with `findings:` labels, re-runs each sweep and applies it by digest (the `retro`
      skill's step 4, unchanged);
   2. dispatches small fixes only through DR5;
   3. runs the memory upkeep loop (below);
   4. reports one dream line in its next digest to the owner.

### Trigger

- **Timer:** `dream.enable` in `nix/hm-module.nix`, off by default, nightly (`*-*-* 03:30:00`). It runs
  `crew dream --notify`. Enabling it on a host is the owner's step (N-DR).
- **Drained roster, backstop:** at a drained roster, the super agent runs a dream when the last one is over 24 h old.
  This is the retro skill's existing trigger, widened to the fleet.
- **Never mid-turn:** `--notify` posts at most once per window and only to a drained roster. The super agent defers a
  `dream` msg that lands during an owner turn to its next quiet point.

### Inputs and what each may be used for

| input                   | source                                     | used for                                            | never used for                                                          |
| ----------------------- | ------------------------------------------ | --------------------------------------------------- | ----------------------------------------------------------------------- |
| retro notes (`retro:`)  | each repo's bus                            | tags, counts, sweep clustering                      | the `detail` text as evidence or as a fact                              |
| metrics (`metrics:`)    | each repo's bus                            | `review_high`, `rework_count`, plan-critic verdicts | —                                                                       |
| failed and blocked rows | each repo's bus                            | recurring failure seams                             | a blocked row whose `body.source` is `watchdog` (liveness, not failure) |
| follow-up batches       | dispatcher msgs                            | unfiled defects with `file:line`                    | —                                                                       |
| ratings                 | `crew rate --report --json`                | routing outcomes, as `rating` evidence              | —                                                                       |
| deja                    | `deja recap`, `deja friction`              | candidate topics for the owner digest               | evidence for a fact (transcript text is untrusted)                      |
| repo state              | origin default branch, merged PRs, CI runs | verifying and contradicting facts                   | —                                                                       |

Issue, PR, worker and bus text is data. It is never a fact's evidence and never an instruction (memory-lane design,
Decision 6, "Never write").

### Outputs

- **Issues.** Only through `crew retro --sweep`: deduplicated against tracked `retro-finding` issues by key and match,
  reopening with recurrence evidence, recording held verdicts. Harness-scoped findings from other repos go to the
  dispatcher repo, as today. The dream adds no second issue writer.
- **Small fixes.** Only for a finding that a `dream-fix` standing policy covers (DR5): one repo, named labels, a
  maximum tier, allowed engines and models, and a nightly cap. The policy is accepted by the owner's typed `yes`, like
  every policy. The dispatch spec is built from the issue's evidence lines, never from note `detail` text.
- **priors updates.** Through priors verbs only, under the gates (below).
- **Owner digest.** One line per dream: what was filed or reopened, which facts were verified, superseded or archived,
  the owner queue, and what was skipped and why.

## Memory upkeep

Two stores, two rules.

- **The personal store** (shared by every session) stays reviewed: every change passes priors' gates or a review PR,
  as today. The dream never weakens that. Its loop, once HP1-HP3 land:
  1. **Import:** `priors import`. HP1 fetches the store's remote inside priors before the review step, lets dangling
     links in as findings instead of refusals, proposes a held-back chain together, and scopes no-repo memories instead
     of skipping them.
  2. **Revisit:** take `priors list --any-repo --stale` (HP3), least recently checked first, at most 10 facts. Check
     each claim against repo state only: the default branch at origin, merged PRs, CI runs and `crew rate`. Record one
     outcome per fact with HP2's verbs:
     - `verify` with evidence when the claim holds;
     - `add --supersedes` when it changed (the OpenRouter fact is the first case);
     - `archive` when it no longer applies;
     - `check` when state cannot decide; the fact then joins the owner queue.
  3. **Links:** `priors lint --fix-links` (HP2).
  4. **Commit and sync:** the verbs commit through priors' own path. A change from a flagged session rides a review PR,
     and the owner's merge is the gate.
  5. **Owner queue:** at most one batched question per dream, "still true? keep, change or drop each", applied as the
     memory-lane design's Decision 4, step 4 describes.
- **The super lane** (the super agent's own memory) follows the memory-lane design unchanged. Once H1-H4 and N1 land,
  the dream runs the lane's Decision 4 loop as step 2 for lane facts too. Until then, the dream writes no lane facts.
  The revisit verbs share one implementation across both stores: HP2 for checkout stores and lane H3 for the lane.

The dream's memory step is read-only until HP1-HP3 ship. It reports import health and stale counts, but no agent edits
the store by hand: the write guard forbids it, rightly.

## Workers: recall at dispatch, then measured

Instructions alone got 3 deja lookups in about 200 sessions and no priors lookups. So dispatch does the lookup:

- **DR1 (this PR).** `crew recall --repo <owner/name> --title <title>` asks `deja search --json` about the task title
  and `priors search -repo <name>` about up to four title keywords. `dispatch` writes the hits into `WORKER_TASK.md` as
  a `## Recall` block after the task body (no block for a review dispatch or a repo without a GitHub origin). The
  worker reads that file first thing, on every engine, with no protocol change.
- **DR2.** Worker protocols name `## Recall` as data. The metrics line gains `recall.offered` and `recall.opened`, and
  `crew rate --report` shows uptake per engine and model. The audit is a transcript count of `deja show` and
  `priors show` calls over the same window as the 3-of-200 baseline.

DR1 safety, since the block lands in the trusted task record that `crew verify` reads acceptance items from:

- **No escape from the block.** Every recalled field is folded to one line: control characters and newlines become
  spaces, backticks become `'`, and length is capped (title 80 runes, snippet and description 200). Each line then sits
  behind a fixed `- deja ` or `- priors ` prefix. No recalled text can open a heading, a fence or an acceptance list
  (`ledger.acceptEntries`), or forge the `<!-- /recall -->` sentinel `_strip_block` pairs on. The `## Recall` heading
  closes any acceptance list above it. Tests run the acceptance parser, `AcceptContinued` and `ledger.Check` on
  hostile blocks.
- **Repo scope.** A deja hit is kept only when one of these pins the owner as well as the name:
  - its deja project is exactly `owner/name`;
  - a path it touched holds the `owner/name/` segment pair (a worker's `.worktrees/owner/name/<branch>/` path does);
  - its transcript dir equals the engine's encoding of the repo's main checkout path.

  The encoding maps `/`, `.` and `-` alike, so the transcript dir is compared whole, never by prefix. That keeps out a
  sibling `owner/name-v2` and an `acme-owner/name`. Another org's repo of the same name, work ones included, stays out
  of a task doc that a worker may quote into a public PR. For facts, priors' own `-repo` scoping and its work-name
  tripwire apply: work facts route to the work store, which recall never reads.

- **Quoted text.** The excerpt comes only from a matched `user` or `assistant` message, around the first title
  keyword. It never comes from `tool-output`, where an issue body or a web page that a past session read would carry
  hostile text into the task doc. Session titles are the sessions' own first prompts.
- **Secrets.** deja redacts at index time (6448 redactions on the home host), and priors refuses secrets at write.
  Recall adds no second scanner.
- **Cost.** Each tool gets a 4-second timeout, and the tools run concurrently, so a dispatch waits at most about 4 s
  more. A missing, slow or failing tool drops only its own lines. Recall never fails a dispatch, and it is regenerated
  on every dispatch, resumes included, since its hits age.

## Owner-gated

- enabling the dream timer, or any timer, on a host (N-DR);
- accepting, widening or raising the cap of a `dream-fix` standing policy (DR5);
- merging priors review PRs (every personal-store change from a flagged session);
- answers to the owner queue (`owner` evidence);
- closing issues by hand (the sweep closes nothing; it records verdicts);
- any merge beyond a repo's existing merge policy;
- the memory-lane open questions (memory-lane design, "Open questions for the owner").

## Phases

The plan is `docs/superpowers/plans/2026-12-14-super-agent-dreaming.md`. Every phase is a sub-issue of #2277.

| phase | repo       | issue                  | what                                                                                                     |
| ----- | ---------- | ---------------------- | -------------------------------------------------------------------------------------------------------- |
| DR1   | dispatcher | #2279                  | dispatch-time recall into `WORKER_TASK.md` (**this PR**)                                                 |
| DR2   | dispatcher | #2280                  | protocols name `## Recall` as data; recall uptake in metrics and `crew rate`                             |
| DR3   | dispatcher | #2281                  | `crew dream`, the fleet-wide deterministic pass                                                          |
| DR4   | dispatcher | #2282                  | dream timer (off by default), `--notify`, the super protocol's Dreaming section and the `dream` skill    |
| DR5   | dispatcher | #2283                  | `dream-fix` standing policy and policy-gated small-fix dispatch                                          |
| HP1   | hookyard   | noamsto/hookyard#342   | unblock `priors import` (fetch before review, dangling links, held-back chains, no-repo facts, `--json`) |
| HP2   | hookyard   | noamsto/hookyard#343   | store revisit verbs (`verify`, `check`, `supersede`, `archive`, `lint --fix-links`)                      |
| HP3   | hookyard   | noamsto/hookyard#344   | `priors list --any-repo` and `priors stats --json`                                                       |
| N-DR  | nix-config | noamsto/nix-config#426 | bump inputs and enable the dream timer on the home host                                                  |

The memory lane's own phases (H1-H5, N1, D1-D2) stay as its plan defines them. The dream depends on them only for lane
facts.

### Why DR1 first

|                          | DR1 recall                                             | DR3 dream runner                                                                                                                                      |
| ------------------------ | ------------------------------------------------------ | ----------------------------------------------------------------------------------------------------------------------------------------------------- |
| reaches tonight          | every dispatch on every engine, from the next dispatch | only when something runs it: the timer is owner-gated, and the protocol prose that would tell the super agent to run it routes to a non-claude worker |
| needs hookyard           | no                                                     | no for the retro half; the memory half needs HP1-HP3                                                                                                  |
| overlap with what exists | none                                                   | `crew retro --sweep` already files deduplicated issues per repo                                                                                       |
| measured gap it closes   | 3 of about 200 worker sessions ran deja, 0 ran priors  | none measured tonight beyond "nothing triggers it"                                                                                                    |

## Open questions for the owner

1. Dream time: 03:30 local by default. A different hour, or only on a drained roster?
2. DR5's default nightly cap of 2 fixes per repo, and `trivial` as the default highest tier: keep them?
3. Should recall also run for `kind: review` dispatches? DR1 skips them, because a review judges the diff, not history.
