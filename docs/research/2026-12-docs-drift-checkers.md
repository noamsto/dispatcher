# Docs drift checkers: evaluation on dispatcher and nix-config

Issue #2303. Date: 2026-12-16. Question: which off-the-shelf checker should
run on a schedule to catch agent instruction files (AGENTS.md, CLAUDE.md,
skills, protocol docs) drifting from the code, compared with agent-smith's
freshness scan (about to be archived)?

## Result

- Recommend **docrot**, run as a **fleet-wide scheduled scan** (full-history
  checkout, one issue per repo), with a small per-repo `docrot.toml`.
- On the real repos no tool found live drift (every hit is a false positive or
  a stale mention in a historical document), so recall was measured by
  injecting known drift. Tuned docrot caught every injected dead path and
  dead markdown link with no false positives.
- Default settings are not enough anywhere: docrot is noisy on history docs and
  needs full git history; etymd and instruction-files do not look at
  dispatcher's nested instruction trees at all.

## Candidates

All four still exist, install without root, and run without network or LLM
calls (installing needs network).

| Tool                                           | Version                                                 | Source                                                                                   | Install used (scratch dir)                                                                                                |
| ---------------------------------------------- | ------------------------------------------------------- | ---------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------- |
| ctxops                                         | 0.2.0 (npm, 2026-04-25)                                 | github.com/yuxfeng275/ctxops                                                             | `npm install --prefix tools/npm ctxops@0.2.0`                                                                             |
| etymd                                          | 0.22.0 (npm, 2026-11-24)                                | github.com/fleetorders/etymd (the `triartleet/etymd` URL in the task now redirects here) | `npm install --prefix tools/npm etymd@0.22.0`                                                                             |
| instruction-files                              | 0.3.0 (crates.io, 2026-06-08)                           | github.com/btakita/instruction-files                                                     | `nix shell nixpkgs#cargo nixpkgs#rustc nixpkgs#gcc -c cargo install instruction-files --version 0.3.0 --root tools/cargo` |
| docrot                                         | 0.1.0 (PyPI, 2026-09-13)                                | github.com/dager23/docrot                                                                | `uv venv tools/venv; uv pip install --python tools/venv/bin/python docrot`                                                |
| baseline: agent-smith `analyst freshness scan` | agent-smith origin/main @ 2a2c0a5, built with go 1.27.4 | read-only export                                                                         | `go build -o tools/bin-analyst ./cmd/analyst` (from a copy)                                                               |

Runtimes: Node v24.22.3, Python 3.13.18 (uv).

## Method

Corpora (all scratch copies; the repos were never modified):

- dispatcher @ 300cbbf5: a `git archive` snapshot (one synthetic commit) and a
  full-history clone. It has no root AGENTS.md or CLAUDE.md; its instruction
  trees are 111 `SKILL.md`, protocols, reviewers and rules under `adapters/`,
  plus a 1438-line README and `docs/`.
- nix-config: the read-only export @ 11e042e (snapshot, one synthetic commit),
  plus a full clone at f087147 (HEAD at run time) for history-aware runs.
  Root `AGENTS.md` is a symlink to `CLAUDE.md`; skills under `.agents/`,
  `.claude/` and `home/ai/claude-code/skills/`.

Commands (cwd = the repo copy; `--no-ledger` keeps etymd read-only):

```
docrot check
etymd audit --no-ledger
instruction-files audit
ctx init; ctx link --auto; ctx doctor --base <ref>
analyst freshness scan --db "" --out out.json --artifact <file> ...
```

ctxops needs `ctx init` (it writes `.ctxops/`, `docs/ai/`, an AGENTS.md and a
skill into the repo) and only compares a git diff against a base. Its
auto-linker found no document-to-code links in either repo ("0 linked"), so
`doctor` reports "No links found" and checks nothing. For the baseline the
artifact list was every tracked AGENTS.md, CLAUDE.md, `SKILL.md`,
`*/protocols/*.md` and `*/(reviewers|critics)/*.md` (293 files in dispatcher,
17 in nix-config); the real tool takes this set from its incidents DB.

Verdict mapping used in the findings list: **true** = a live instruction names
something that is gone; **historical** = true but in a dated plan, spec or
audit that records the past (accurate history, nothing to fix); **false** =
the claim holds or is not a repo path.

## Per-tool table (real repos, default settings)

Findings counted per location; verdicts below. docrot is reported in its
history-aware form (full clone), which is how a scheduled scan would run it.

| Tool                    | Findings (dispatcher / nix-config)    | True live | Historical | False                   | Unique claims                   | Runtime dispatcher / nix-config | CI, non-interactive                                                              |
| ----------------------- | ------------------------------------- | --------- | ---------- | ----------------------- | ------------------------------- | ------------------------------- | -------------------------------------------------------------------------------- |
| docrot 0.1.0            | 240 / 2                               | 0         | 228        | 14                      | 7 (all historical or false)     | 48 s / 1.0 s                    | Yes: exit 1 on findings, `--fail-on`, github/json/sarif output                   |
| etymd 0.22.0            | 21 / 0                                | 0         | 6          | 14 (+1 true, not drift) | 4 false + the no-AGENTS.md note | 2.1 s / 0.3 s                   | Yes: `--json`, `--fail-on`; default `audit` writes a ledger unless `--no-ledger` |
| instruction-files 0.3.0 | 0 / 33                                | 0         | 0          | 33 (hygiene, not drift) | 0                               | 4 ms / 6 ms                     | Yes: exit 1 on issues; no config options                                         |
| ctxops 0.2.0            | 0 / 0                                 | 0         | 0          | 0                       | 0                               | 0.1 s                           | Needs `ctx init` writes first; PR-diff tool, `--mode strict`                     |
| agent-smith baseline    | 0 / 1 (+371 / 18 "ambiguous-missing") | 0         | 0          | 1                       | 0                               | 0.4 s / 0.03 s                  | Yes (Go binary, JSON); needs the artifact list                                   |

Notes:

- docrot on the one-commit snapshots (no history) printed 0 findings on
  dispatcher and 1 on nix-config, because its git temporal gate drops
  medium-confidence findings; I did not find out why nix-config differed.
  Without the gate (`--no-temporal`) it reports ~10k lines of home-path and URL
  tokens on dispatcher. Use a full-history checkout.
- instruction-files lists README.md but, on dispatcher, finds 0 instruction
  files; on nix-config its 33 issues are style warnings (line budget, "move
  tables to README", `~/` paths), duplicated across `.agents/` and `.claude/`.
- etymd found 0 instruction files on dispatcher ("Checked 0") and 1 note, "No
  agent instruction files exist". Its other 20 hits come from its
  source-comment lens.
- The baseline's "ambiguous-missing" bucket is meant for later adjudication;
  none of it is a finding by itself.

## Verified findings (real repos)

Every distinct claim, hand-checked against the working tree.

| #   | Tool              | Location                                                                                                                                                                                                    | Claim                                                                                                                                                         | Verdict            | Why                                                                                                                                                    |
| --- | ----------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------ |
| 1   | docrot            | nix-config `AGENTS.md:40` (also `CLAUDE.md:40`)                                                                                                                                                             | `github.com/noctalia-dev/noctalia-plugins` not found                                                                                                          | false              | Names a GitHub repo in prose, not a repo path                                                                                                          |
| 2   | docrot            | nix-config `home/ai/claude-code/skills/worktrunk/SKILL.md:23`                                                                                                                                               | `~/.config/worktrunk/config.toml` existed once and is gone                                                                                                    | false              | User home config path, not in this repo; docrot matched a deleted unrelated file (history-aware run only)                                              |
| 3   | baseline          | nix-config `home/ai/claude-code/skills/bootstrap-python-project/SKILL.md:41`                                                                                                                                | `.github/workflows/ci.yml` missing                                                                                                                            | false              | Step says "create ... from it": the file is to be generated (etymd skips this class)                                                                   |
| 4   | instruction-files | nix-config, 16 locations x2 + budget                                                                                                                                                                        | machine-local `~/`, "Overview", large tables, 1182 > 1000 lines                                                                                               | false (not drift)  | Style/size checks; intentional user-level paths                                                                                                        |
| 5   | etymd             | dispatcher `adapters/*/scripts/public-leak-guard.sh:19`, `secret-read-guard.sh:26` (5 adapters, 10 hits)                                                                                                    | `permission/user_message` missing                                                                                                                             | false              | Cursor hook JSON field written as `permission/user_message/` in a table                                                                                |
| 6   | etymd             | dispatcher `adapters/core/dispatcher-hook.sh:8` (+ claude-code copy)                                                                                                                                        | `internal/verdict/capability.go` missing                                                                                                                      | false              | Names a file of the separate hookyard project (`HasAdvisorySlot`); not checkable in this repo                                                          |
| 7   | etymd             | dispatcher `adapters/core/claude-worker-settings.sh:61`                                                                                                                                                     | `./agent-browser.json` missing                                                                                                                                | false              | Describes the file in the repo a worker works on, not this one                                                                                         |
| 8   | etymd             | dispatcher `crew/internal/sup/state.go:122`                                                                                                                                                                 | `crew/sup` missing                                                                                                                                            | false              | Runtime socket dirs `crew/` and `crew/sup/` under a root, not repo paths                                                                               |
| 9   | etymd, docrot     | dispatcher `crew/internal/{crews,rate,report,retro,roster}/*.go:2-6`, `sessions/sessions_test.go:14` (etymd); `docs/test-suite-audit.md:242`, `docs/crew-go-port.md`, `docs/context-budget.md:413` (docrot) | `adapters/core/crew.sh` / `crew.sh` missing                                                                                                                   | historical         | Provenance ("original jq programs from crew.sh") of a script ported to Go; accurate history                                                            |
| 10  | docrot            | dispatcher `adapters/core/commands/autopilot.md:198`, `protocols/EVIDENCE_REVIEW.md:41,122` (+ copies, 12 hits)                                                                                             | `REVIEW_NOTES.md` gone                                                                                                                                        | false              | Gitignored worktree-root scratch file by design; the text says "worktree-root, local file"; Go code still refers to it (`crew/internal/git/git.go:18`) |
| 11  | docrot            | dispatcher `docs/jsonv-removal.md:62,152`, `docs/test-harness-decision.md:12`                                                                                                                               | `testdata/jqcolors.tsv`, `tests/crew.bats`, `tests/crew-id.bats` gone                                                                                         | historical         | Design/audit docs describing removed tests                                                                                                             |
| 12  | docrot            | dispatcher `docs/superpowers/plans                                                                                                                                                                          | specs/*`(40 files, 217 hits, 5 targets:`crew.sh`, `tests/crew.bats`, `adapters/core/crew.sh`, `home/ai/claude-code/crew.sh`, `workflows/spec-plan-critic.js`) | gone               | historical                                                                                                                                             | Dated plans/specs, e.g. `plans/2026-08-10-worker-liveness-detection.md`; records, not instructions |
| 13  | etymd             | dispatcher (repo)                                                                                                                                                                                           | no AGENTS.md exists                                                                                                                                           | true but not drift | Absence by design; dispatcher keeps instructions under `adapters/`                                                                                     |

Live true drift found by any tool: **none**. Rows 9 and 11-12 are real stale
mentions but sit in history documents.

## Recall probe (injected drift)

Because real live drift was zero, known drift lines were added to scratch
copies (appended to existing instruction files; no repo touched) and the tools
rerun.

nix-config, 7 lines (CLAUDE.md: N1 dead script path, N2 dead `.nix` path, N3
`just fmt` with no justfile, N4 invented flag, N5 dead markdown link, N6 dead
flake output; nix-rebuild SKILL.md: N7 invented command):

| Tool                 | Caught | Which              |
| -------------------- | ------ | ------------------ |
| docrot               | 3/7    | N1, N2, N5         |
| agent-smith baseline | 3/7    | N1, N2, N5         |
| etymd                | 1/7    | N1 (missed N2, N5) |
| instruction-files    | 0/7    | none               |
| ctxops               | 0/7    | nothing linked     |

dispatcher, 8 lines (nested `adapters/agy/plugin/rules/AGENTS.md`, a protocol
and a `SKILL.md`: D1 dead script, D2 dead Go path, D3 invented subcommand, D4
and D6 invented flags, D5 dead markdown link, D7 dead config path, D8 dead doc
path):

| Tool                                                   | Caught        | Which                                                                        |
| ------------------------------------------------------ | ------------- | ---------------------------------------------------------------------------- |
| agent-smith baseline                                   | 5/8           | D1, D2, D5, D7, D8 (all path-type)                                           |
| docrot, full history, root AGENTS.md copy of the lines | 4/5 path-type | D1, D5, D7, D8 (missed D2); also caught D8 in the nested peers `SKILL.md:27` |
| etymd, nested files only                               | 0/8           | it found no instruction files                                                |
| etymd, same lines in a root AGENTS.md                  | 4/8           | D1, D2, D7, D8 (missed link D5)                                              |
| docrot on a one-commit snapshot                        | 0/8           | temporal gate                                                                |
| instruction-files, ctxops                              | 0/8           | none                                                                         |

No tool detects invented flags, subcommands or flake outputs (N3, N4, N6, N7,
D3, D4, D6): all of them check paths only (etymd also checks `npm run` script
names).

Tuning docrot: with this `docrot.toml` on the injected dispatcher clone, the
findings fell from 245 to exactly the 5 injected path findings (0 false
positives), runtime 28 s:

```toml
exclude_docs = ["docs/superpowers/**", "docs/crew-go-port.md", "docs/context-budget.md", "docs/jsonv-removal.md", "docs/test-harness-decision.md", "docs/test-suite-audit.md"]
ignore_refs = ["REVIEW_NOTES.md"]
```

## Recommendation

**docrot**, pinned (0.1.0), on a schedule across the fleet:

- Shape: one scheduled scan (weekly) over full-history checkouts of each repo,
  `docrot check --format json --fail-on error`, filing or updating one issue per
  repo (key it on a hash of the finding list so unchanged findings do not
  reopen). A per-repo PR check is optional (`--changed-only`); the scan is the
  primary gate because the temporal gate needs history and 28-50 s on
  dispatcher is fine on a schedule.
- Per-repo `docrot.toml` excluding dated plans/specs/audits and local scratch
  files, as above. Without it the first run reports ~240 historical hits.
- Why not the others: etymd is fast and precise on a root AGENTS.md but its
  source-comment lens produced 20 hits (14 false, 6 historical, none live drift) and it ignores nested
  instruction trees; instruction-files checks size/style, not drift; ctxops is
  a PR-time staleness tool that needs hand-written links.
- Keep in mind: docrot is 0.1.0 from a single maintainer, finds dead paths and
  links only, and a temporal-gated run on a snapshot silently returns nothing.
  The baseline had the best recall on nested trees with an explicit file list;
  if docrot's discovery misses a tree, pass paths explicitly
  (`docrot check adapters/`).
- Not covered by any candidate: invented flags and subcommands. That needs a
  separate check, for example `--help` output compared with documented flags.

Drift found is listed above and not fixed here (per the task limits).
