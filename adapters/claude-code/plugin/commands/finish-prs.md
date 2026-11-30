---
description: "Fan out across my open PRs in the current repo: one teammate per PR → babysit each to CI-green + comments-clean"
argument-hint: "[--all] [--repo OWNER/REPO] [--pr N,M,...] [--limit N] [--concurrency N] [--dry-run]"
---

# Finish PRs: Multi-PR Shepherd Fan-Out

> **Claude Code only.** This command drives Claude Code agent teams
> (`TaskCreate`, `SendMessage`, `subagent_type`, `teammateMode`) and the
> `/loop` / `/schedule` skills, which no other engine provides. It ships only to
> Claude Code. Codex and Cursor users get the same fan-out from the
> engine-neutral `dispatcher` launcher — `dispatch` once per PR.

You are the **team lead**. You select a batch of the user's already-open PRs, spawn one teammate per PR, and each teammate babysits its PR through CI failures and reviewer comments until everything is clean. You coordinate; you do not implement.

This is the third member of the autopilot family:

- `/dispatcher:autopilot` — single Linear ticket → PR → green (creates the PR)
- `/dispatcher:project-autopilot` — multi-ticket fan-out (creates PRs)
- `/dispatcher:finish-prs` — multi-PR fan-out for **already-open** PRs (shepherds existing PRs)

**Argument:** `$ARGUMENTS`

Parse the args:

- **Default scope:** the current repo (auto-detected from `gh repo view --json nameWithOwner -q .nameWithOwner` in the invocation directory). If that fails (not in a repo), abort with a friendly error and suggest `--all` or `--repo`.
- `--all` — operate across all repos containing PRs by me (cross-repo mode)
- `--repo OWNER/REPO` — restrict to one specific repo (overrides current-repo detection; mutually exclusive with `--all`)
- `--pr N,M,...` — restrict to specific PR numbers (requires a single repo — current, `--repo`, or first match if `--all`)
- `--limit N` — max PRs to dispatch this run (default: 10)
- `--concurrency N` — max teammates simultaneously (default: 3)
- `--dry-run` — show the batch and exit without spawning anything

---

## Step 1: PR Discovery

Resolve scope first:

- If `--pr` given: fetch each PR directly with `gh pr view <N> --repo <SCOPED-REPO> --json …`
- Else if `--all`: list across all repos
  ```bash
  gh search prs --author @me --state open --json number,title,repository,url,isDraft,headRefName --limit 50
  ```
- Else (default): list PRs in the current/`--repo` repo only
  ```bash
  gh pr list --author @me --state open --repo <OWNER/REPO> --json number,title,url,isDraft,headRefName --limit 50
  ```

Drop drafts unless explicitly listed in `--pr`. Cap to `--limit`.

For each PR, also fetch its current health:

```bash
gh pr checks <N> --repo <OWNER/REPO>
gh api repos/<OWNER/REPO>/pulls/<N>/comments
gh api repos/<OWNER/REPO>/issues/<N>/comments
gh api repos/<OWNER/REPO>/pulls/<N>/reviews
```

Classify each PR:

- **Green** — all checks passing (except Apps Sanity Gate), no unaddressed comments → skip, no work needed
- **Red** — failing check OR unaddressed reviewer comment → dispatch a teammate
- **Stuck** — same failing state >24h with no new commits → flag in the report; still dispatch unless the user opted out

Use `EVIDENCE_REVIEW.md` from `$DISPATCHER_PROTOCOL_DIR`, falling back to
adapter-local `protocols/` (inside the plugin on Claude/Codex, beside `commands/`
on Cursor), to classify feedback and current-head completion. Read all pages of
threads/comments/reviews and restore the PR ledger; commit timestamps do not
establish that a finding was addressed. Incomplete feedback access is blocked,
not Green.

## Step 2: Pre-Flight & Confirmation

Present the batch:

```
## Finish-PRs Plan

**Concurrency:** N teammates at once
**PRs to shepherd:** M (skipped K already-green)

| # | Repo | PR | Title | Failing checks | Unaddressed comments | Last push |
|---|------|----|----|------|------|------|
| 1 | factify-inc/mono | #1234 | … | 2 | 1 bot, 1 human | 4h ago |
| 2 | factify-inc/mono | #1241 | … | 0 | 2 human | 2d ago |
…

Proceed? Any PRs to drop?
```

**Always pause here.** If `--dry-run`, stop after the table.

## Step 3: Task Setup

**Pre-flight:** keep `teammateMode` in `~/.claude/settings.json` at `"in-process"` (the upstream default since 2.1.179). Split-pane modes (`"tmux"`/`"auto"`) still crash teammates on spawn — the pane dies with `Error: Input must be provided … --print` (exit 1): CC launches the teammate with a non-TTY stdin, Claude auto-enables `--print`, and no prompt is passed. Confirmed still broken on 2.1.195. The upstream reports ([#27729](https://github.com/anthropics/claude-code/issues/27729) → [#29293](https://github.com/anthropics/claude-code/issues/29293) → [#58724](https://github.com/anthropics/claude-code/issues/58724)) were all bot-closed as duplicates, never fixed — re-test split-pane only after a release explicitly fixes the chain.

Teams are implicit (CC ≥ 2.1.178) — there is no team to create. The shared team is set up the moment you spawn the first named teammate via the Agent tool, provided `CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS=1` is set (it is, in `settings.json`).

Create one task per PR with `TaskCreate`:

- `subject`: `<repo>#<N>: <PR title>`
- `description`: PR URL + branch name + current failing checks summary + unaddressed comments summary
- `metadata`: `{"repo": "factify-inc/mono", "pr": 1234, "branch": "noamsto/pl-344-…", "url": "https://github.com/…"}`

## Step 4: Dispatch

Stamp every PR in the batch on the tmux status bar before spawning (skip silently if the command isn't on PATH). Use the Linear key from the branch name when there is one, else `GH-<N>`:

```bash
command -v claude-status-update >/dev/null && claude-status-update issue add <ID>
```

Spawn teammates **in a single message, multiple Agent tool calls in parallel**, up to `--concurrency`. Hold the rest unassigned — idle teammates will claim them.

Each teammate spawn:

- `subagent_type`: `general-purpose`
- `name`: `shepherd-<repo-slug>-<PR>` (e.g., `shepherd-mono-1234`)
- `prompt`: see template below

### Teammate prompt template

```
You are a Finish-PRs teammate. Your job: take ONE already-open PR and drive it to CI-green + all-comments-addressed. You do NOT implement new features — you fix CI breakage and respond to review feedback only.

## Your PR
**Repo:** <OWNER/REPO>
**PR:** #<N> — <title>
**URL:** <pr-url>
**Branch:** <branch-name>

## Setup

1. Worktree on the PR branch with worktrunk:
   ```bash
   branch=<branch-name>
   if git show-ref --verify --quiet "refs/heads/$branch"; then
     WTPATH=$(wt switch "$branch" --no-cd --format json -y | jq -r '.path')
   else
     WTPATH=$(wt switch --create "$branch" --no-cd --format json -y | jq -r '.path')
   fi
   [ -n "$WTPATH" ] || { echo "wt switch failed — stop and ask the user" >&2; exit 1; }
   cd "$WTPATH"
   gh pr checkout <N> --repo <OWNER/REPO>
   git pull --ff-only
   ```
   `wt switch --create` is **not** idempotent: on a branch that already exists it prints `Branch … already exists` to stderr and nothing to stdout, so `WTPATH` comes back empty. The branch-exists split above takes the plain `wt switch "$branch"` path, which is the idempotent one. The `lazytmux` post-switch hook short-circuits inside Claude so no spurious tmux window spawns.

2. Read `EVIDENCE_REVIEW.md` from `$DISPATCHER_PROTOCOL_DIR` or the adapter-local
   `protocols/` directory. Restore the PR's ledger — the collapsed
   `<details><summary>Agent ledger</summary>` block, or the legacy `## Review
   notes` section on a PR opened before this contract existed — and budgets.
   Follow its evidence, stronger review, recurrence, and completion rules. A
   targeted read-only reviewer subagent is allowed; it is not another PR teammate.

3. Read the current PR state (paginate all feedback, including GraphQL threads):
   ```bash
   gh pr view <N> --repo <OWNER/REPO> --json title,body,statusCheckRollup,reviews,comments,headRefOid
   gh pr checks <N> --repo <OWNER/REPO>
   gh api repos/<OWNER/REPO>/pulls/<N>/comments
   gh api repos/<OWNER/REPO>/issues/<N>/comments
   ```

## Loop

Repeat until exit conditions (below) are met. Cap at **20 iterations**.

### A. CI failures

Read the failures once with `gh pr checks <N> --repo <OWNER/REPO>` (waiting is step C's `crew ci wait`).

- **Ignore "Apps Sanity Gate"** (flaky) for `factify-inc/mono`.
- For every other failing check:
  1. `gh run view <run-id> --log-failed` — read the actual failure
  2. Diagnose root cause. If it's a flake on a re-run-able check (network, transient infra), `gh run rerun <run-id> --failed` once and continue. Don't keep re-running flakes.
  3. Otherwise fix the underlying code, run affected checks/proof, and commit (`fix(ci): <what>`). Behavioral fixes also pass `EVIDENCE_REVIEW.md` targeted review before push.

### B. Reviewer comments (bot + human)

Read all feedback and current-head dispositions per `EVIDENCE_REVIEW.md`.
Verify each finding against the tree before acting, deduplicate bot/human
reports, and persist the ledger. Check recurrence before another local patch.

For each comment, decide:

| Comment type | Action |
|--------------|--------|
| Clear, actionable, in-scope | Batch verified fixes, obtain regression proof, commit, then obtain required targeted re-review before push and reply with fix SHA and evidence. |
| Trivial unrelated cleanup (one-liner, no behavior change) | Fix it inline. Mention in the reply. |
| **Non-trivial unrelated work** | **Defer with an explicit scope decision.** Follow the user’s ticket/issue approval rules, then link the tracking reference in the thread. Until approved/tracked, report pending rather than claiming completion. |
| Ambiguous / judgment call | Use your best judgment. Implement what makes sense. Reply explaining what you decided and why. |
| Product/architecture question you genuinely can't answer | Reply on the thread asking the specific question. Mark it pending in your final report — don't loop on it. |
| Already-addressed / stale | Reply briefly noting the commit that addressed it. |

**Reply mechanics:**

- Inline file comments: `gh api -X POST repos/<OWNER/REPO>/pulls/<N>/comments/<comment-id>/replies -f body='…'`
- Top-level PR comments: `gh pr comment <N> --repo <OWNER/REPO> --body '…'`

### C. Push & re-check

After commits, push and wait for CI on the new head (blocks until checks finish; exit 0 green; 1 a check failed, the PR is closed/merged, or the call errored (read the stderr line); 3 timed out or the PR has no checks). On exit 3 run `crew ci wait` once more; a second exit 3, or a PR with no checks, goes in the report as blocked. For a check this command says to ignore (below), add `--ignore "<check name>"`:

```bash
git push
crew ci wait <N> --repo <OWNER/REPO> --head "$(git rev-parse HEAD)" # --ignore "<check name>" skips a known-flaky check
```

Then read checks and comments once to act on any failure.

## Defer Rule — when in doubt

Ask yourself: **"Would the user expect this fix to land in *this* PR, or as a follow-up?"**

- Touches the same files / same feature → land it here
- Touches unrelated code that the reviewer noticed in passing → defer with a tracking ticket/issue
- Reviewer literally says "non-blocking" or "follow-up ok" → defer
- Reviewer literally says "must fix before merge" → land it here

When deferring, the reply should be short, polite, and link to the tracking ticket.

## Exit Conditions

Exit when ALL true:

- All CI checks green (except Apps Sanity Gate on `factify-inc/mono`)
- The current-head completion check in `EVIDENCE_REVIEW.md` passes
- Questions, pending deferrals, exhausted review budgets, and recurrence blocks
  are reported as pending/blocked, never Green

Mark your task **completed** via `TaskUpdate` with a one-line note: "Green: <N commits>, <K approved/tracked deferrals>, no pending questions".

## Stuck / blocked

If you hit any of these, mark your task **completed** with a "BLOCKED: …" note, include PR URL, and `SendMessage` the team lead:

- A recurrence or review-budget stop from `EVIDENCE_REVIEW.md`
- Same mechanical fix attempted 3 times with the same failure
- Reviewer comment requires product context you don't have
- Conflict-resolution would touch unrelated files significantly
- You can't reproduce a CI failure locally and the logs are unclear

## Boundaries

- **Never merge.** Never push to main. Never force-push without strong justification (only to fix a bad rebase that the reviewer asked for).
- Stay on this branch. Do not touch other teammates' branches or worktrees.
- Do not message other teammates.
- Do not create new tasks unless deferring (one ticket/issue per deferred comment is fine).
```

## Step 5: Monitor Loop

Poll roughly every 3 minutes. **Don't sleep — messages drive the loop.**

Each iteration:

1. `TaskList` — count completed / in_progress / blocked
2. When a task flips to completed → `claude-status-update issue done <ID>` for its PR
3. If a slot opened AND unassigned tasks remain → spawn the next teammate
4. BLOCKED teammates → read their note:
   - Triable: `SendMessage` with missing context, ask them to retry
   - Hard fail: leave it, surface in report
5. Silent `in_progress` >15min → `SendMessage` asking for status

### Exit when

- No `pending` or `in_progress` tasks
- All teammates idle or shut down
- All blockers triaged

**Safety cap:** 60 minutes wall-clock. Past that, snapshot state, surface in report, ask for guidance.

## Step 6: Teardown

For each completed teammate: `SendMessage` `{type: "shutdown_request", reason: "PR shepherding done"}`.

The task list persists on disk for audit and session resume — nothing to delete (the team is implicit and ends with the session).

## Step 7: Report

Unstamp any ids still left from this run (blocked PRs included — the run is over):

```bash
command -v claude-status-update >/dev/null && claude-status-update issue done <ID>
```

```
## Finish-PRs Complete

**Dispatched:** N PRs
**Wall time:** Xm

### Green (ready for re-review or merge)
- factify-inc/mono#1234 — <title> → <url> (fixed lint, addressed 2 comments)
- noamsto/nix-config#42 — <title> → <url>

### Deferred work (created follow-up tickets)
- factify-inc/mono#1234 → PL-512 "Refactor X" (linked in PR thread)
- factify-inc/mono#1241 → PL-513 "Add metric Y"

### Blocked (need human attention)
- factify-inc/mono#1250 — BLOCKED: <reason>

### Open questions (left as comments on PR)
- factify-inc/mono#1241 — asked reviewer about <X>

### Notes
- <cross-cutting observations>
```

---

## Running this on a schedule

This command is invocation-driven. To shepherd PRs continuously:

- **Local loop** (you're at the machine): `/loop 30m /dispatcher:finish-prs` — re-runs every 30 minutes, scoped to whatever repo you're in. Add `--all` to sweep everything. The `Green` skip in Step 1 makes repeat runs cheap.
- **Remote schedule**: `/schedule` → create a routine that runs `/dispatcher:finish-prs --repo <OWNER/REPO>` (or `--all`) on cron (min interval 1h). The routine has its own git source repo, so always pass the scope explicitly. Needs the Linear MCP connector if any of your PRs are in `factify-inc/*`.

---

## Important Rules

- **Never merge PRs** — same as `/dispatcher:autopilot`
- **No nested teams** — teammates don't spawn their own teammates; targeted read-only reviewer subagents remain available for the evidence gate
- **One PR per teammate** — fresh context per PR, less drift
- **Concurrency cap is real** — >5 simultaneous CI runs against the same repo saturates the runner pool. Default 3 is conservative on purpose.
- **Default scope is the current repo** — auto-detected via `gh repo view`. Use `--all` for cross-repo, `--repo OWNER/REPO` for an explicit override. Unlike `/dispatcher:autopilot` and `/dispatcher:project-autopilot` (which hard-code `factify-inc/mono`), this command supports any repo. Always pass `--repo` to `gh` commands inside teammate prompts.
- **Apps Sanity Gate** flaky exception applies to `factify-inc/mono` only.
- **Defer non-trivial unrelated work, fix trivial unrelated work** — the user's explicit rule. When in doubt, defer with a tracking ticket and a polite reply.
