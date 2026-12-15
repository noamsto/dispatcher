# Worker protocol: plan

Phase file of `WORKER_PROTOCOL.md`: it binds like the core. References to "this protocol" or a section of it resolve through the core's Phase files table.

## Plan of record (does the plan already exist?)

`resume: true` is read first and outranks `plan:` (Resuming a killed run), so this applies only when not resuming or resume artifacts are absent or contradicted by the tree. Read `plan:` (re-stamped every dispatch, default `required`) from `WORKER_TASK.md` before any plan phase:

- `provided`: the task doc holds the dispatcher's plan (root cause/mechanism, explicit file list, named approach, acceptance criteria), your plan of record. Skip the `spec-plan-critic` plan phase (Scope): extract bite-sized steps → execute → fast gate → review; both gates still run before push. No override into re-planning (Process authority, launch prompt).
- `required` is binding: always run the tier's plan phase; a detailed doc is drafting input, not a skip. Plan phase redundant? Raise it on the bus (block→await, "Report to the bus"); never self-downgrade to `provided`. After the plan critic's first verdict (`spec-plan-critic` subagent or `plan-critic` pane), every engine, post the plan seam: `crew msg "$CREW_WORKER_ID" "review:$(crew id)" '{"seam":"plan","plan_critic_first_pass":"<accept|revise|reject>"}'`. Without it `crew status` refuses `pr_open`/`done` (not under `resume: true` or after a `dispatch resume` of this branch) and `crew msg` refuses your review seam, so a skipped plan phase surfaces at the review gate, before push; never paper over it: block→await. Plan phase over (plan accepted, or revision cap reached with `escalations[]` returned, carried in the handoff note) and the post-plan peek clean, `fresh_seams: true` → the execute-seam relaunch ("Fresh seam relaunch") before execute. `provided`/legacy runs have no execute seam.
- Field absent (legacy / hand-authored doc; only case for extraction): self-assess by extraction, not judgement: (i) quote the exact file list, (ii) state the mechanism in one sentence quoting the doc, (iii) enumerate acceptance criteria as checkboxes. All succeed → that extraction is your plan of record; proceed as `provided`, audit as `self-gate` (rule 5). Any fails → `required`.
- Re-entry (both skip paths): repo contradicts the plan of record at execute time (named file missing, approach doesn't fit) → stop improvising; per Bounded plan-shaped recovery (provided/legacy contradiction): consume the shared execute-time budget at the current rung, set `replan_used = true` and `replanned = true` as the planning episode begins, run `spec-plan-critic` once, normally, write an `approach_abandoned` retro note. Budget spent → block, no such note. One fallback (like deep false-negative recovery), not a loop.
- Scope: only the plan phase (plan-critic included) is skipped; deep still runs its spec-critic and orchestration consult (a task doc doesn't settle framing), except under `resume: true` (the recovered `SPEC.md` passed spec-critic in the interrupted run).
- Keep the checkpoint-peek after the extracted plan of record.

## Diagrams (standard/deep; trivial draws none)

Two small D2 diagrams give reviewers and the owner the mechanism and the intended change without reading the whole spec or plan. The lead draws them from context it already holds: no subagent, no reads beyond the task doc, spec, plan and files already read. Skip both when the change is docs or config only.

- Issue diagram: `<crew_dir>/artifacts/<branch>/issue.d2`, the current mechanism and where it breaks or what is missing; 5–12 nodes naming real files and functions. Deep: after the spec critic approves the spec. Standard: once the plan draft exists, before the plan critic (`plan: provided`: right after you extract the plan of record).
- Plan diagram: `<crew_dir>/artifacts/<branch>/plan.d2`, the same scope with the change applied, new or changed pieces marked. After the plan critic approves; under `plan: provided`, right after you extract the plan of record (deep: after `issue.d2`). Resuming: keep existing files, draw only a missing one whose trigger has passed.
- The D2 source is the portable artifact; every engine writes it.
- Layout: both diagrams set `direction: down` at the top level and stay narrow, since GitHub's PR column scales a wide image until its labels are unreadable. Keep each node to about three short lines — its width follows the longest line. Stack nodes or nest them in containers rather than running long horizontal chains; aim for at most ~3 nodes side by side.
- At ship time render each source twice with plain `d2` (the CLI, not the `aeye` wrapper): light `d2 --theme 0 <src>.d2 <dir>/<name>.svg`, dark `d2 --theme 200 <src>.d2 <dir>/<name>-dark.svg`.
- Commit the `.d2` and both SVGs with the work so the push carries them, into the repo's existing diagrams directory if it has one, else `docs/diagrams/`, named `<YYYY-MM-DD>-<branch-slug>-{issue,plan}{.d2,.svg,-dark.svg}` (`<branch-slug>` = the branch with `/` replaced by `-`); the PR body pins the URLs to that pushed SHA. Only the two final diagrams, never drafts (each SVG embeds its font, so the pair is tens of KB). On the fallback below commit the `.d2` alone; a skipped diagram commits nothing.
<!-- only:claude -->
- claude: also copy each file to `/tmp/claude-status/images/diagrams/src/<branch-slug>-{issue,plan}.d2`, only if that directory exists (the aeye carousel renders it). A refused or failed copy is skipped silently: not a blocker or a bus question.
<!-- /only -->
<!-- only:pi -->
- pi: also copy each file to `/tmp/claude-status/images/diagrams/src/<branch-slug>-{issue,plan}.d2`, only if that directory exists (the aeye carousel renders it). A refused or failed copy is skipped silently: not a blocker or a bus question.
<!-- /only -->
- Cost guardrail: `d2` on PATH → `d2 validate` each file; a parse failure gets one fix attempt, then skip that diagram with a one-line note in the PR body; `d2` missing, or a render failing after one fix attempt → that diagram falls back to a fenced `d2` block in the PR body with a one-line note. A missing diagram never blocks `pr_open` and is not a ledger item. The PR body carries the committed renders (`WORKER_SHIP`, PR body contract).

## Orchestration consult (deep only)

Unless resuming (check Resuming a killed run first), decide once before the plan phase, in the worktree (never at dispatch time), whether a top-tier consultant decomposes the task, and which.

1. Survey (cheap, in-worktree; a few `Grep`/`Glob` passes, no subagent): modules/packages touched, blast radius (shared interfaces, cross-cutting seams) → one boolean: _does this need a stronger decomposition than an opus plan alone?_
2. Trips → pick a consultant by per-task fit and consult; one plan line: which, why. Eligible: engine (in parentheses) passes the `dispatch --engines --in-budget` gate; neutral fit → opus if `claude` is in the roster, else first available. One-shots work from any lead.

   | consultant | mechanism | lean |
   | ---------- | --------- | ---- |
   | opus (default; `claude`) | claude one-shot `--model opus`; claude lead: ephemeral Agent-tool subagent, `model: opus`, `effort: <session effort>` | neutral fit |
   | fable (`claude`) | claude one-shot `--model fable`; claude lead: ephemeral Agent-tool subagent, `model: fable`, `effort: <session effort>`, in this worktree (only form with in-worktree write access) | architecture-heavy decompositions |
   | codex premium (`codex`) | codex one-shot; claude lead: read-only codex MCP injected into claude deep work-profile workers | non-claude-family decomposition, diverse from the opus planner |
   | cursor Grok premium (`cursor`) | cursor one-shot | third-family perspective |

   Claude premium is `opus`; codex premium = `.engines.codex.tiers.deep.default` (`dispatch --models --json`); cursor Grok premium is not cursor's premium default (kimi): take the `grok-*-high` id from `.engines.cursor.tiers.deep.models`.

   Commands, gate: Cross-engine one-shots. `consult_engine` names the family (`opus`|`fable`|`codex`|`cursor`). Every mechanism's ask: read `WORKER_TASK.md` and the relevant code, produce the `DECOMPOSITION.md` body: `components` (each a stable id + one-line + `boundaries` may/must-not-touch + `risk` tag), `ordering` (dependency order, `∥` = parallel-safe), `interfaces` (contracts stable across the split). One-shot: that ask is the prompt, the reply is the body. The Agent-tool form writes the file at the worktree root; else you do, from the reply. A decomposition, not the plan or a plan-mode plan: no plan-schema step tags; names no author or consulting engine (plan-critic reads it author-less; rule 2).
3. Fallback, a should, not a blocker: refusal, timeout or engine unavailable (gate) → drop the consult for the plain plan path (`spec-plan-critic` plan schema), byte-identical to a non-consulted deep worker; a failed codex/cursor pick may first retry once with `opus` (`fable` if architecture-heavy) if `claude` passes that gate. Never fail the worker on a missing consult (like the diverse-engine reviewer, "Code review gate"). Retro note `consult_failed`: consultant, reason.
4. Seed: an existing `DECOMPOSITION.md` hard-constrains the `spec-plan-critic` plan phase; `plan-critic` checks conformance. Never hand-author the plan.
5. False-negative recovery: no trip, then the plain plan exhausts the revision cap (rule 3) unaccepted → consult once now, re-plan from `DECOMPOSITION.md`: one attempt past the cap (cap + 1 total). Consulted already, cap exhausted → `escalations[]`, no extra attempt. Recovery consult refuses or times out → `escalations[]`, stop, no plain-path re-loop.

## Cross-engine one-shots (consult and diverse reviewer)

Any lead reaches other engines' models as stateless, read-only shell one-shots, for the Orchestration consult and the diverse-engine reviewer ("Code review gate").

- Gate: `dispatch --engines --in-budget | grep -qx <engine>` (one per line: enabled, installed here, not at ≥95% of a quota window or a limit per the budget cache). Absent engine, or refusal, timeout, sandbox, network or auth failure → unavailable, a should, not a blocker: drop it (consult step 3; diverse-engine reviewer bullet).
- Read-only by construction; run from the worktree root. Keep the `env -u` prefix (else the nested SessionEnd/stop hook `dispatch-notify.sh` posts `exited` for the lead) and coreutils `timeout 540` (`gtimeout` on macOS; neither on PATH → unavailable); shell tool timeout above it, lower ceiling → background and poll. Prompt as argument, context (a diff) on stdin (the claude one-shot has no Bash): `git diff "$base_ref"...HEAD | <one-shot> '<prompt>'`; final message = stdout. Empty stdout is a failed one-shot whatever the exit code: drop it. Every prompt says: never read dotenv files, credentials, or keys; never print a secret value.
<!-- only:claude -->
  Claude Code's shell tool timeout: 600000 ms, its maximum.
<!-- /only -->

  | engine | one-shot |
  | ------ | -------- |
  | claude | `env -u CREW_WORKER_ID -u CREW_ID timeout 540 claude -p --model <fable\|opus> --tools "Read,Grep,Glob" --no-session-persistence --no-chrome '<prompt>'` |
  | codex | `env -u CREW_WORKER_ID -u CREW_ID timeout 540 codex exec -m <codex-premium-id> -s read-only --ephemeral '<prompt>'`; stdin is appended as a `<stdin>` block |
  | cursor | `env -u CREW_WORKER_ID -u CREW_ID timeout 540 cursor-agent -p --mode ask --trust --model <cursor-grok-high-id> '<prompt>'`; `--mode ask` keeps it read-only; never add `--force` (not read-only) |
  | pi | `env -u CREW_WORKER_ID -u CREW_ID PI_CODING_AGENT_DIR="${PI_CODING_AGENT_DIR:-$HOME/.pi/dispatcher-worker}" timeout 540 pi -p --model openrouter/@preset/ds-flash-1017 --tools read,grep,find,ls --no-session --no-mcp --no-approve '<prompt>'`; non-Anthropic model, so a genuinely different family from a claude lead; `--tools read,grep,find,ls` is read-only (no write/edit/bash), `--no-session` keeps it stateless, `--no-approve` ignores project-local `.pi` settings and extensions, and `--no-mcp` drops the MCP tools `--tools` alone would keep |
  | agy | `env -u CREW_WORKER_ID -u CREW_ID timeout 540 agy --model <agy-premium-id> --mode plan -p='<prompt>'`; the prompt attaches to `-p=` (a detached `-p` takes the next flag as its prompt); `--mode plan` keeps it read-only; never add `--dangerously-skip-permissions`; headless agy auto-denies a shell-command tool and still exits 0, so the prompt says to use only read tools and the diff on stdin |

  The codex and cursor `-m`/`--model` ids are each engine's premium class (cursor: its Grok `-high`, not its premium default). A one-shot takes no `@class`, so resolve both first: `dispatch --models --json | jq -r '.engines.codex.tiers.deep.default'`, and for cursor the newest catalogued non-fast Grok `-high`: `dispatch --models --json | jq -r '[.engines.cursor.tiers.deep.models[] | select(test("^grok-[0-9.]+-high$"))] | max_by(ltrimstr("grok-") | rtrimstr("-high") | split(".") | map(tonumber)) // empty'`. The pi row pins a literal model id rather than resolving one, so it can never resolve to an Anthropic model: it is the pi tier map's non-Anthropic deep default, `openrouter/@preset/ds-flash-1017`, and the row must never substitute an id starting `anthropic` or `openrouter/anthropic`.

- Diverse reviewer: first available in `dispatch --engines --in-budget` of a different family from the lead's model; a reply citing no changed file is a failed one-shot: drop it. The pick must differ in model family, not merely in engine: a claude lead may pick pi (pinned to a non-Anthropic model) when codex and cursor are unavailable, and a pi lead on a non-Anthropic model may pick claude.
<!-- only:claude -->
  - claude lead → codex (premium), else cursor (Grok premium), else pi (`--model openrouter/@preset/ds-flash-1017`).
<!-- /only -->
<!-- only:codex -->
  - codex lead → claude (`--model opus`), else cursor.
<!-- /only -->
<!-- only:cursor -->
  - cursor lead → claude (`--model opus`), else codex.
<!-- /only -->
<!-- only:pi -->
  - pi lead → claude (`--model opus`) when its own model is non-Anthropic; then codex (premium), else cursor (Grok premium). On an Anthropic model claude is the same family, so it starts at codex (premium), else cursor (Grok premium).
<!-- /only -->
<!-- only:agy -->
  - agy lead → claude (`--model opus`), else codex (premium), else cursor (Grok premium).
<!-- /only -->
- A `--roles reviewer=<other-engine>` pane is explicit opt-in, never a default on non-claude deep leads: one-shots are stateless, bounded, need no extra tmux pane per deep worker, and work for `kind: review` workers (no grid).
