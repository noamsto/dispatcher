# Super agent dreaming: phased plan (#2277)

Design: `docs/superpowers/specs/2026-12-14-super-agent-dreaming-design.md`. Each phase is one issue, a sub-issue of
#2277, in the repo that owns it. Each issue opens with an outsider summary and carries its own acceptance.

## Order

```
DR1 ──► DR2
DR3 ──► DR4 ──► DR5
HP1 ──► HP2 ──► HP3 ──► (DR4 memory step on)
DR3 + DR4 + HP1 ──► N-DR (retro on) ──► + HP2 + HP3 (memory on)
```

- DR1 ships with #2277. It needs nothing else and reaches every worker from the next dispatch.
- DR2 is protocol prose, so a non-claude worker takes it (claude classifiers block a claude agent editing its own
  protocol).
- DR3 needs no hookyard change; its priors health read degrades to "priors not on PATH" or plain-text counts until HP1
  and HP3 add JSON.
- DR4's Dreaming section and `dream` skill are protocol prose too, so a non-claude worker takes them. The section's
  memory step stays read-only until HP1-HP3 land.
- HP1-HP3 are hookyard PRs, separate from any dispatcher PR. HP2 shares its verb implementation with the memory lane's
  H3, so whichever lands first owns it.
- N-DR is the owner's switch: retro first, memory once HP2 and HP3 land.

## Phases

| phase | repo       | issue                  | deliverable                                                                                                   | acceptance (summary)                                                                                                    |
| ----- | ---------- | ---------------------- | ------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------- |
| DR1   | dispatcher | #2279                  | `crew recall`; dispatch appends `## Recall` to `WORKER_TASK.md`, replaced on re-dispatch, skipped for reviews | `crew/internal/recall` tests, incl. hostile blocks against the acceptance parser; `tests/dispatch.bats` `recall:` cases |
| DR2   | dispatcher | #2280                  | protocols name `## Recall` as data; metrics `recall.offered`/`opened`; `crew rate` uptake column              | protocol drift and render tests; `crew rate` test                                                                       |
| DR3   | dispatcher | #2281                  | `crew dream [--since] [--json] [--apply]`: fleet fold, sweep plans, priors health, window stamp               | Go tests: fold, stamp, digest-matched apply, torn bus                                                                   |
| DR4   | dispatcher | #2282                  | `dream.enable` timer (default off), `crew dream --notify`, SUPER_AGENT Dreaming section, `dream` skill        | `tests/module.bats` timer cases; `--notify` dedup test; render tests                                                    |
| DR5   | dispatcher | #2283                  | `dream-fix` standing policy; `fix-eligible` marking; policy-gated dispatch                                    | policy schema and accept tests; eligibility tests                                                                       |
| HP1   | hookyard   | noamsto/hookyard#342   | import: fetch before review, dangling links as findings, held-back chains, no-repo scoping, `--json`          | importer tests; fixture dry run from 0 writes to expected                                                               |
| HP2   | hookyard   | noamsto/hookyard#343   | `verify`, `check`, `supersede`, `archive`, `lint --fix-links` for checkout stores                             | verb tests; the OpenRouter supersede fixture                                                                            |
| HP3   | hookyard   | noamsto/hookyard#344   | `list --any-repo`, `stats --json`                                                                             | two-repo fixture tests                                                                                                  |
| N-DR  | nix-config | noamsto/nix-config#426 | input bumps; `dream.enable` on the home host                                                                  | owner switch and first-dream check                                                                                      |

## DR1 as built (this PR)

- `crew/internal/recall/recall.go`: keywords, the deja JSON parse and repo filter, the priors fenced-block parse and
  dedupe, caps (5 deja, 6 priors), per-tool 4-second timeout, rendering through `fold`.
- `crew/main.go`, `crew/commands.go`, `crew/internal/entry/texts/{recall,top}.txt`: the `recall` subcommand,
  usage refusal (`--repo owner/name` and a non-blank `--title`), help screen.
- `adapters/core/dispatch.sh`: `crew recall` before the doc write (non-review, GitHub origin only), the block after
  the refs block, and `_strip_block recall Recall` on the carried body.
- Tests: `crew/internal/recall/recall_test.go`, the `recall` refusal rows in `crew/main_test.go`, and the `recall:`
  cases in `tests/dispatch.bats`.
