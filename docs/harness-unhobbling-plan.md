# Harness unhobbling plan

Status: in progress, 2026-12-13 — Shipped: Phase 0 `plan_arms`/`reverted` and `protocol` recording/`crew rate --report` split; Phase 1 `crew verify` and `crew spec-lint`; Phase 2 `crew peek`/`ask`/`flag`/`base` and PR-watch (`crew pr-watch` / `crew watch`); Phase 3 (`WORKER_PROTOCOL_LIGHT`); and Phase 4 default cutover (`protocolDefaults`). Remaining: retro taxonomy cleanup, full manual-ledger removal, pacing output on `crew status working`, and batch file-overlap warnings.

## Why

The worker protocol was written for the weakest model in the roster and is
applied unchanged to opus and fable. A standard claude worker reads about
90 KB of process text before it writes code, must delegate every plan step to
a lesser model, and passes a plan critic, a fast gate, a reviewer batch, a
test-runner subagent, a targeted re-review, `/deslop`, the dispatcher's ledger
check and CI.

The ratings store (3,521 runs, all repos, owned-PR implement runs) does not
show the plan critic paying for itself on claude standard:

| Lead, tier      | Plan mode | First verdict | n   | Merged | First CI green | Rework | Review HIGH | Cost (median) | Min to PR |
| --------------- | --------- | ------------- | --- | ------ | -------------- | ------ | ----------- | ------------- | --------- |
| sonnet standard | provided  | none          | 259 | 94%    | 61%            | 0.27   | 0.52        | 1.5           | 12        |
| sonnet standard | required  | accept        | 147 | 93%    | 59%            | 0.44   | 0.61        | 2.5           | 21        |
| sonnet standard | required  | revise        | 382 | 97%    | 66%            | 0.69   | 0.99        | 4.5           | 37        |
| sonnet standard | required  | skipped       | 88  | 92%    | 75%            | 0.70   | 0.68        | 2.1           | 18        |
| opus standard   | provided  | none          | 125 | 99%    | 35%            | 0.88   | 0.61        | 3.9           | 16        |
| opus standard   | required  | accept        | 133 | 97%    | 35%            | 0.99   | 0.57        | 5.3           | 22        |
| opus standard   | required  | revise        | 130 | 97%    | 42%            | 1.63   | 1.12        | 9.8           | 41        |

These arms are not randomised: provided-plan tasks are the fully specified
ones and revise runs are probably the harder ones. The table is supporting
evidence, not proof.

## Two approaches

**A. Trim the pipeline per model class.** Keep the stage pipeline; add a
light render that drops stages and rules for strong models. Small change,
reuses `render-engine.sh`, but the worker is still judged by whether it
followed the process.

**B. Outcome contract.** Each task carries acceptance checks the harness can
run. The harness, not the worker's own report, decides whether the task is
done. Process becomes the worker's choice; boundaries stay enforced in code.

Chosen: B as the spine, with A's per-class render as the way to keep the full
protocol for models that still need it. B is what makes the cuts in A safe:
a stage can go once a functional check covers what it was guarding.

## Target shape

The cuts fall into two groups, and they roll out differently.

**Stage cuts, every engine.** Mandated delegation, the default plan and spec
critics, the test-runner subagent, the mandated re-review and the default
diverse reviewer go for all models. The ratings store shows no critic benefit
on the weaker engines either (deepseek v4.1 flash and local Qwen merge at the
same rate with a provided plan as with a critic-reviewed one).

**Procedure cuts, by model strength.** The step-by-step bus and stage
procedure is what weaker models have actually tripped on (a direct push to
main, a turn that ended on intent, a wrong PR base).

| Model class                                                                   | Protocol text                                                 |
| ----------------------------------------------------------------------------- | ------------------------------------------------------------- |
| claude (opus, fable, sonnet, haiku) and pi on Anthropic models                | light, from the start                                         |
| frontier models on other engines (codex premium, Gemini neon high, Grok high) | light, from the start                                         |
| cheap and local models (Qwen, deepseek flash, Gemini hydrogen, Grok low)      | full procedure until phase 2 moves it into `crew`, then light |

The light protocol is one file: the goal, the acceptance checks, the
boundaries, three bus commands, when delegation is worth it, and when to ask
for help. Target size: a quarter of today's standard-tier reading or less.

Kept for every class, because they enforce a boundary in code or are the one
completion check: the secret-read, tmux-server, test-scope and public-leak
guards; owner authorization and the permission-block path; the final review
batch; the pre-push gate; revision and retry caps as backstops; retro notes;
`crew rate`.

Removed from the light protocol:

- Rule 1's mandate to delegate all implementation to a lesser model.
- The plan critic and spec critic as default stages. The lead may still
  spawn one when it judges the design risky.
- The test-runner subagent and the mandated targeted re-review. The
  acceptance run replaces both.
- The diverse-engine reviewer as a deep-tier default.
- Phase files and the rule to re-read them at every stage.
- The gate-thrash ledger, replan counters and bounded-recovery algorithm.
- Prose that restates what a guard hook already refuses.
- Mandatory issue and plan diagrams. The worker draws them when the change
  is complex enough that a picture saves the reviewer reading: several
  components or files interacting, a changed data or control flow, or a state
  machine. A linear or single-file change gets none (owner decision,
  2026-12-13).

## Phases

### 0. Measure first

- Stamp `protocol: light|full` in the task header and carry it into the
  ratings store.
- Add the plan-critic verdict arms and the `reverted` rate to
  `crew rate --report`.
- Fix the retro taxonomy: 332 notes are tagged `other`, so the channel where
  workers report harness problems cannot be read in aggregate.

Size: 2 to 3 standard worker tasks.

### 1. Executable acceptance

- Each `## Acceptance` item names a command and what passing looks like.
  `crew spec-lint` refuses a standard or deep spec with no runnable item; an
  item that truly cannot be automated is marked manual with a reason.
- New `crew verify`: runs the items against the current head, writes the
  ledger itself, and prints the specific failures.
- `crew status … pr_open` reads the ledger `crew verify` wrote. The worker no
  longer formats ledger strings, and the dispatcher no longer checks them by
  eye.
- A failed check goes back to the worker with its output; retries are capped.
- The dispatcher protocol's spec section changes to match: write the goal,
  the reason and the checks, not the steps.

This phase helps every engine and is worth shipping even if nothing else is.

Size: 1 deep task for `crew verify` and the gate, 2 to 3 standard tasks for
spec-lint, the dispatcher spec section and the docs.

### 2. Code instead of prose

- `crew peek`: tracks its own cursor.
- `crew ask "<question>"`: posts blocked, messages the dispatcher, waits,
  re-stamps liveness and returns the reply.
- `crew base`: prints the resolved base ref.
- Have `crew status … working <stage>` print elapsed time, the tier's median
  and the quota window, so the worker can pace itself.
- Delete the matching prose from every render.

After `pr_open`, a PR has no owner today: the worker exits, and a failed check
or a merge conflict reaches nobody unless the dispatcher remembered to arm
`crew pr-watch`. Three additions close that gap:

- `crew watch` follows every open PR of the crew and wakes on a failed check,
  a conflict or a merge, with no arming step.
- A failed check or a conflict goes back to the worker that owns the PR, with
  the specific failure, for a capped number of rounds, then to the dispatcher.
  Reuse the mechanism that lets a session act on an event after it would have
  stopped (#2220).
- `dispatch` warns when two specs in one batch will touch the same files, so
  the dispatcher stacks them or merges them one at a time.

Behaviour does not change, so this needs tests, not an A/B.

Test rule for this phase and phase 3: a bats test that pins protocol wording
is deleted in the same PR as the wording it pins, and a Go test of the
behaviour replaces it. A pin stays when code parses the string the protocol
names (the `[voice` markers, the ledger format): that is a wire contract.
Behaviour tests of guards, `dispatch` and resume are never removed or skipped
to get a change merged.

Size: 3 to 5 standard tasks.

### 3. Light render

- Write the light protocol and wire it into `render-engine.sh` as a per-class
  variant chosen at dispatch.
- Slim rules 7 and 10 to two lines on engines where the guard hook runs.

Size: 1 deep task. Protocol text edits go to pi or local workers, because the
claude classifier blocks them.

Status: implemented (including Phase 0 `plan_arms`/`reverted` and `protocol: light|full` recording in `WORKER_TASK.md`, `dispatch`/`resume` bus rows, and `crew rate --report`, Phase 1 `crew verify`/`spec-lint`, and Phase 2 `crew peek`/`ask`/`flag`/`base`/PR-watch).

### 4. Rollout

Status: default cutover implemented via `protocolDefaults` (`light` default for claude, pi Anthropic models, and codex/agy/cursor `premium`; `--protocol full` escape hatch); ongoing monitoring and tripwire watch below.

No A/B (owner decision, 2026-12-13): the cuts follow Anthropic's published
guidance, and a small quality dip is acceptable for the saving. Light becomes
the default as soon as phase 3 lands; `--protocol full` stays as the escape
hatch.

- Watch `crew rate --report` by protocol against the pre-change baseline.
- Tripwire: if merge rate or first-CI green for a model drops more than about
  10 points over its first 20 light runs, that model goes back to full and the
  cause is written up.

Size: no build work beyond the flag and the report column from phase 0.

### 5. Dispatcher side

`DISPATCHER_PROTOCOL` and `dispatch-orchestration.md` were audited (below) and
need no structural cut, only the stale-fact fixes. Phase 1 still rewrites the
spec-writing section.

## What the audit tools found

Anthropic's `prompt-audit` and `harness-audit` (from the `claude-api` skill)
were run read-only over the canonical sources in `adapters/core` and the
harness code on 2026-12-13. Result: 54 findings, 5 high, and no pressure
language, reasoning scaffolds or "double-check" lines anywhere. The tools
check wording and mechanics, not pipeline shape: they did not flag the plan
and spec critics (the harness audit rates the stage gates a low-confidence
finding and lists higher-tier critics among things to keep). The stage cuts
in this plan rest on the article and the ratings store, not on these tools.

Fixes to fold into phase 0 (small, independent of the rest):

- `crew/internal/rate/canon.go:14` maps `fable` to `claude-fable-5-1`; the
  model is 5-2, so rating rows split.
- `public-leak-guard.sh:165-170` tells unattended workers to "ask the user in
  chat"; point it at `crew status blocked`.
- Stale facts: `crew.sh` references in `reviewers/shell-reviewer.md:39`,
  `skills/stacked/SKILL.md:12` and `dispatch-orchestration.md:248`;
  auto-compact 300K in `dispatch-orchestration.md:743` against 400K in
  `defaults.json`; "ten reserved prefixes" in `DISPATCHER_PROTOCOL.md:275`
  against twelve in `playbook.go`; a dead `dispatch.sh:532-533` citation;
  `commands/finish-prs.md:60` contradicting its own lines 168, 222 and 325.
- Issue numbers, opaque labels ("B1 race", "G4 self-heal") and "now the
  default" phrasing in protocol text.
- The reviewer footer "findings the run is rated on" (13 files, one fixture,
  one `cmp` test; change them together).

Additions to phase 2 (code instead of prose):

- Reviewer routing: the worker runs shebang and glob matching by hand
  (`WORKER_REVIEW.md:12,20`) although `resolve-roster.sh` has the probe.
- Move the tmux-og hint-contract table (`GRID_PROTOCOL.md:151-188`) out of
  every role pane's prompt into docs.
- A non-blocking `crew report` verb for environment problems. Today a worker
  can only report by blocking and waiting for a reply.

To measure once light is live:

- Haiku trivial runs at low effort under a 46 KB protocol, the combination
  the Haiku 5.5 guidance links to early stops.
- Hand-off at 300K instead of compaction (`dispatcher-hook.sh:127-146`); the
  study behind it predates current cache pricing.
- `dispatch resume` rebuilds the system prompt and may switch model on the
  same conversation; preserved-thinking behaviour is unverified.
- Directives delivered inside tool results on pi routes that run Claude
  models may be read as injection.
- Claude subagent spawns have no code ceiling (codex has 3).

Super agent (`SUPER_AGENT.md`, owner decision 2026-12-13), in phase 0:

- Voice replies: replace the how-and-how-much rules with the situation and
  its reason. For driving: the owner is driving, hears the reply read aloud
  and cannot look at the screen; give what they need to decide or carry on,
  and offer the rest. This drops the "one to three sentences" cap and the
  list of formats to avoid.
- Keep as explicit rules: never ask the owner to look at the screen; never
  read out an id, hash, path or URL; put anything to be read in one short
  line at the end; the grammatical-gender marker.
- Apply the same checklist to the rest of the file. The prompt audit found
  nothing else there.

Kept against the tools' suggestion or the earlier draft of this plan:

- Rule 7's full secrets list on engines without the guard hook (codex,
  cursor, agy, pi without hookyard). Only the claude render gets the short
  form.

`EVIDENCE_REVIEW.md`, `GRID_PROTOCOL.md` and `REVIEW_TASK.md` are copied to
every engine with no per-engine render, so any edit there also lands on the
cheap and local models.

## Risks

- Repos other than dispatcher have no required CI check, so there the
  acceptance run and the final review batch are the only gates. Light must
  not ship to those repos until phase 1 is in place.
- Acceptance checks written by the dispatcher can be weak. The final review
  batch stays for that reason, and reviewers get the checks as part of their
  brief.
- A worker can edit the checks it is judged by. `crew verify` must read them
  from the dispatched task doc, not the worktree copy.

## Owner decisions

1. The tripwire threshold in phase 4.
2. Whether to start with phase 1 alone or run phases 1 and 2 in parallel.
