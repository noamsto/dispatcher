---
name: watchdog
description: Use when a watchdog detail prefix, a prompt dialog or a role-pane watch arrives, to verify then act
---

# watchdog

- `prompt:` — parked on an interactive prompt (commonly a fresh worktree's
  workspace-trust question). Answer it **in the pane**; the worker resumes and the watchdog clears. Never escalates.
  Exception to answering in the pane: Claude's add-dir trust dialog (`prompt: add-dir trust dialog …`). Injected keys and `permission-check` cannot answer it: relay it to the human with the dir shown in the pane. The human answers it by hand, or records trust for that dir in `~/.claude.json` before you re-dispatch (`dispatch` stamps the protocol dirs and the branch's artifacts dir, so this dialog means a user-granted dir). Still never escalates.
  - **Tool-permission dialogs are answered only by `permission-check`.** For Claude's
    dialog (#435) the watchdog posts `prompt: permission — <tool>: <request> — pane <%id>`
    (one line, ≤160 chars: a relay hint, never the request).
    From the worker's repo, run `permission-check --pane <%id> --branch <branch> --answer`,
    with `<branch>` from your own `kind:"dispatch"` row whose `branch` matches the woken
    event's `worker:<branch>#…` id (match branch, not session: a resumed worker's
    session is on a `resume` row). Never take it from a `crew roster` row
    (self-asserted), the pane, the `prompt:` detail or `WORKER_TASK.md`; no such row →
    relay to the human. The checker derives the worktree and crew dir itself.
    `allow-once`: it re-verified the frame and answered `1`; do nothing more.
    `human: <reason>` or any non-zero exit: relay the exact captured request and reason. Never answer a dialog any other way (not
    from the detail or your own reading of a frame; never option 2 "don't ask again",
    option 3 or `Esc`); never override a refusal.
    `prompt: permission auto-blocked — lead idle — pane <%id>` means the dialog timed out and Claude Code blocked the call: the lead sits on `Interrupted` and nothing is left to answer, so never run `permission-check` on it. Post direction with `crew reply worker:<branch> "<what to do instead>"` — the reply starts the wait itself (its stderr line names it; `--no-nudge` skips it); run `crew nudge <lead>` by hand only if it reported no nudge. The block clears when the frame moves on.
    Posted only for the lead: a role pane's timed-out dialog keeps the role-pane rule (relay to the human).
    **Classifier escalations always go to the human**: the `│` "Auto mode classifier requires confirmation"
    frame; answering pre-empts the classifier, which `dispatcher:blocked-replies` says the
    harness never does. The checker trusts the session transcript's exact bytes, never
    the attacker-influenceable pane (residual risks: `docs/superpowers/specs/2026-09-27-permission-auto-approve-design.md`).

    Each role pane has its own watch (`role:<branch>:<role>`): `budget:` for the role's
    engine and, on claude role panes, `prompt:`/`quota:` naming the pane; verify, then
    act as above. Send a role pane's permission dialog straight to the human; never run `permission-check` on it.
- `quota:` — stop dispatching to this engine; don't answer a question. Two frames. The
  rate-limit prompt ("Stop and wait for limit to reset"), a `prompt:` variant with the
  opposite response: `Esc` dismisses it, keeping full context; a resume nudge
  continues on the next quota window (measured). The session-limit refusal
  ("You've hit your session limit" / `/upgrade to increase your usage limit` / a
  `/low-priority` hint; normal status bar, no option-select) differs: `Esc`/`Enter`
  will not submit a queued prompt while the limit holds (#93). Only the pane's reset
  window or a human running `/low-priority` there (spends weekly budget: a
  human spend decision, never automated) recovers it. **Never re-dispatch** a worker
  wedged on `quota:` (it discards hours of intact work). Neither frame escalates to `dead:`.
- `turn-stall:` — the clock advanced 30 min against a static token count with no live
  subagent row: a dead turn.
- `quiet:` (`source:"watchdog"`; a `source:"sup"` one is the headless bullet below) — the
  pane is byte-identical for 30 min; reaching `dead:` also needs the engine process gone. A claude pane with a finished turn (`· done HH:MM`) and a
  non-zero `N shell still running` is **waiting**: `quiet:` and `stalled:` stay silent
  until the frame is unchanged for `--bg-wait` (default 2h).
- `stalled:` — a static startup-window pane the watchdog could **not** classify (unrecognised prompt family, shell waiting on `direnv allow`, dead
  process). `stalled: launch-not-started`: still a bare shell `--launch` seconds
  (default 150) after the watchdog started, no engine ever seen (binary missing or
  launch script failed). Clears itself if the engine appears late; otherwise
  re-dispatch.
- `unread:` — a `working` lead has a `role:<branch>:<role>` msg (a verdict) to its
  session undelivered for `--unread` (default 10 min, the bounded-wait ceiling), with no
  reply to that role. **Nudge it**: run `crew nudge <lead>` — for a role verdict there
  is nothing to post (the undelivered msg is the nudge reason); for your own directive
  post it first. If it refuses (a codex/cursor lead, or typed-but-unaccepted), give the
  human the `crew where <lead branch>` line and let them poke the pane. Clears on delivery; never escalates, never `failed`.
  `unread: dispatcher directive …` is the same for your own msg. The watchdog auto-nudges an idle claude/pi lead once per msg (`crew nudge` in the core protocol);
  on `auto-nudge typed but not accepted`, verify the pane with `crew where`.
  Else run `crew nudge <target> --wait` by hand only for a role verdict (no post), a
  reply that reported no nudge, or a directive still unread later — `crew reply` starts
  that wait itself (its stderr line names it; `--no-nudge` skips it). Mid-stage, the
  lead reads at its next seam; `tmux kill-window` is the hard stop. A codex/cursor lead,
  or a refused or unaccepted nudge → the human nudges its pane (`crew where`).
- `load:` — the host's 1-minute load stayed above the core count for `--load` (default
  5 min); the detail lists load, core count and top CPU consumers (`cwd`, `comm`,
  `pid`). **Attribute, then act**; never kill the pane it names:
  - live worker worktrees running builds/lint → the machine-drag ceiling: stop
    dispatching, let the roster drain.
  - a bare-burner `comm` (`yes`/`stress`/`lookbusy`) whose `cwd` is a sibling's or
    reaped worktree, empty, or `/` → orphaned hogs: kill those pids, then check whether
    the owning worker is still alive.
  Never escalates. Per-worker `load:` events arrive in
  a burst: handle it in one turn; none is a false positive.
- `runaway:` — Claude and pi only. A model sentinel (`<｜end▁of▁thinking｜>`, `<|im_end|>`,
  `<|endoftext|>`, …) sits in assistant prose on a repainting pane, outside any
  tool-output block, for `--runaway-hits` samples (default 3) while output tokens grew
  by `--runaway-tokens` (default 1500; provisional). The turn is
  unrecoverable word-salad; the worktree usually isn't. **Verify, then kill and
  re-dispatch**: `tmux capture-pane -p -t %<id>` to confirm model output, not a worker
  discussing these strings; check `git log` for a good local commit; kill the window and
  re-dispatch (another engine if the model keeps derailing). Never escalates to `dead:`;
  clears when the sentinel leaves the frame. Own prefix, never `prompt:`/`quota:`.
- `quota:` on a pi lead — an `Error:` row naming a usage, credit or key limit (HTTP 402,
  `Key limit exceeded`) at an idle empty box. Never auto-continued (a retry can't clear it):
  treat like any `quota:`: never re-dispatch the worker, send no new work to that provider;
  the human tops up or switches. Posts after two samples; clears when the pane moves on.
- `truncated:` / `provider-error:` — pi only. The lead's turn ended on the red
  `Response was truncated before completion.` (output cap) or `Error: <provider message>`
  (provider failure, except a usage/credit/key limit, which is the pi `quota:` bullet above; e.g. a local engine crash: "the next request restarts it") at an
  empty, idle input box. After two samples the watchdog types the constant line
  `continue from where you stopped; if a command's result is missing, re-run it` under
  the `unread:` auto-nudge gate (lead pane only; never a live turn, unsent input, a
  dialog, a role pane or a codex/cursor pane; once per episode), logs a `kind:"nudge"`
  row with `msg_ts` 0, and posts `working "<prefix> auto-continued — pane %N"`; at most
  3 attempts per watch (`not resumed (auto-continue limit reached …)`). On
  `blocked "<prefix> … not resumed"` (frame persisted, line not accepted, or
  auto-continue refused or off via `--no-nudge`), verify with `crew where`, then have
  the human type `continue` in the pane (per skill `dispatcher:pane-injection`) or re-dispatch. Never escalates to `dead:`; clears when
  the pane moves on.
- `budget:` — the worker's (or role's) engine crossed ≥95% on a window whose
  `resets_at` is null or ahead, or carries `limit_reached`: the `dispatch` ≥95% /
  absolute-limit stop's predicate, from `engine-budget.json`. The detail names engine,
  window, `used_pct` and reset (`resets <ISO>, in <4h 19m>`) or the limit reason, plus
  `credits cover: may be drawing paid credits` when the entry has `credits_cover: true`.
  The watchdog refreshes the cache (host-wide `refresh-budget`, at most every 15 min
  while workers run). The worker keeps running; let it finish or stop it (`crew reply` a
  stop directive for its next seam, or `tmux kill-window` for a hard stop). Under
  `credits_cover: true`, continuing spends paid credits: the human decides (relay it). **Never re-dispatch** on `budget:` (it discards
  intact work); dispatch no new work to that engine.
  Bursts across the engine's workers and roles: one turn. Skipped while
  the worker is self-blocked in `crew await` or at `pr_open`. A worker launched with
  `--ignore-budget` (the human's spend decision) never gets it; a resume without
  `--ignore-budget` re-arms it. Clears (`budget: cleared`) once the window resets or the
  cache drops below the line; a stale or blind cache neither posts nor clears.
  Never escalates.
- `dead:` — a `turn-stall:`/`quiet:` episode whose evidence held a further 30 min
  (for `quiet:`, with the engine process gone). The **only** watchdog `failed`. Also
  `dead: supervisor gone`: a `--headless` lead's supervisor gone for the dead window
  (still `source:"watchdog"`); handle it per the headless bullet.
- Headless leads (`--headless`, under `crew sup run`) — the supervisor posts status rows
  as the worker with `source:"sup"`. `permission:`/`question:` rows (`blocked`):
  `dispatcher:blocked-replies`; a `permission:` row is a policy block, handled like a
  classifier one (re-dispatch with a grant or ask the owner), never by take-over.
  `working "sup: start <engine> <session> pid …"` and the
  plain `working` after the last request closes: informational, no action.
  - `failed "dead: supervisor gone"` (from the stall watch under `--sup`,
    `source:"watchdog"`): the supervisor and its engine are gone. Handle it as a dead
    worker: `dispatch resume <branch>` relaunches it on the pane lane (the headless
    lane does not resume headless yet).
  - `blocked "quiet: lead idle with no terminal status after N auto-continues …"`
    (`source:"sup"`): the turn ended and stayed ended (`--idle-after`, default 5m)
    with no `crew await`, request or hold; the supervisor already sent N constant
    continues. Read `crew sup status <worker>`, then `crew sup send <worker>
    "<direction>"` (lifts it, `working "sup: resumed"`) or re-dispatch.
  - `blocked "quota: <engine> <class>: <reason>"` (`source:"sup"`): lifts itself 60s
    after a claude-reported reset (`working "sup: resumed"`, then a continue); a pi
    hold stays: never re-dispatch, send no new work to that provider.
  - `blocked "takeover: <session>:takeover-<slug> since <time>"`, or the in-place form
    `blocked "takeover: <session>:<window> in place since <time>; hands back once idle and unwatched"`
    (`source:"sup"`, re-stamped
    ` (cycle K of 24)`): a human holds the session in its TUI. Leave it: no `crew reply`,
    no `crew sup respond`; bus messages wait unread until hand-back. After 24 cycles
    (~2 h) the supervisor sends you one msg: ask the human to close the TUI. Never run
    `crew sup takeover` yourself (it opens a TUI with nobody in it and blocks): relay
    `crew sup takeover <worker>` for the human to run in a tmux pane, and never the
    engine's own resume command (e.g. a bare `claude --resume`; the session lock is
    advisory). `working "sup: resumed after takeover"` (or `sup: resumed`): informational.
    Failure rows leave the worker paused:
    - `takeover: refused, session.lock held`, `takeover: TUI could not take session.lock`,
      `takeover: pause failed: <error>` (each `; paused since <t>`): once any lock holder
      has ended, run `crew sup resume <worker>`.
    - `takeover: TUI exit not confirmed` (`; paused since <t>`): the take-over TUI may have
      outlived its window. Ask the human to confirm no engine process still runs on the worker's
      `session_id` (from `crew sup status <worker>`) on the host where the take-over ran; a
      closed window is not proof. Then `crew sup resume <worker>`; never resume while that
      process may be alive.
    - `takeover: resume failed: <error>` (hand-back) and `paused: resume failed: <error>`
      (a plain `crew sup resume`): run `crew sup resume <worker>` to retry, or `crew sup
      stop <worker>` and re-dispatch. To inspect first, relay `crew sup takeover <worker>`
      for the human.
  - **Peeking:** the pane shows crew sup's read-only peek of the session, or, under an
    in-place `takeover:` hold, the human's own engine TUI; never send keys to it or answer
    its dialogs. Read `crew sup status <worker>` (state; `awaiting: true` while the lead
    sits in `crew await`) instead. The `prompt:` / `permission-check` paths never apply to
    a headless lead.
