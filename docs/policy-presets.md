# Policy presets: named grants attached to repos (#2169)

## Problem

A standing policy is free text today (`docs/superpowers/specs/2026-11-19-standing-policy-design.md`). The owner writes a
sentence per repo with `crew policy set` (or accepts an agent's `propose`), and the dispatcher reads the words and judges
what they allow. The tools that act on a policy check almost nothing:

- `crew merge <N> --policy <name>` (`crew/internal/merge/merge.go`, `loadPolicy`) accepts any free-text policy in force under
  that name. A policy that says "file follow-ups, never merge" passes the merge gate as well as one that says "merge on
  green". What a policy allows lives only in the model's reading of it.
- The same sentence ("Merge on green CI with a valid PR ledger…") is retyped per repo, and it differs slightly between repos.
- There is no expiry. A "night" policy stays in force until someone runs `crew policy clear`.
- Nothing is on by default. Every new repo needs the owner at a terminal before anything merges unattended.

## Goal

A catalog of named **presets** in code. Each preset grants a fixed set of capabilities. The owner **attaches** presets to
repos, and some presets are attached by default from the owner's settings. The tools that act check a structured
**grant**, not prose: `crew merge --policy` needs a preset that grants `merge`. Free-text policies stay for one-off custom
rules and keep working during migration.

## Non-goals

- No new authority for workers, roles, the overseer or bus messages. The write path keeps today's tripwire.
- No preset parameters in phase 1. `idle-pickup`'s caps and allowlist are schema in this doc and ship in phase 2.
- No cross-host sync of attachments. Like free-text records, they are per host.
- No change to what workers receive. A preset is never `--owner-auth` text.
- No automatic conversion of free-text records. Migration is offered and the owner accepts it (below).
- No agent-facing preset surface in phase 1 (see Consumer map): the skill, the protocol, the human `list` output and
  `--brief` learn presets in phase 2, together.

## Catalog

The catalog is a Go table in `crew/internal/policy` (`preset.go`). Neither a repo file nor a settings file can add
presets or change their grants. Every consumer reads this table.

| preset           | grants                 | defaultable | `--until`                | attachable in phase 1 | enforcement point                  |
| ---------------- | ---------------------- | ----------- | ------------------------ | --------------------- | ---------------------------------- |
| `merge-on-green` | `merge`                | yes         | optional                 | yes                   | `crew merge --policy` (phase 1)    |
| `follow-ups`     | `follow-ups`           | yes         | optional                 | yes                   | `crew followups --apply` (phase 2) |
| `idle-pickup`    | `idle-pickup`          | no          | optional                 | no                    | `dispatch --pickup` (phase 2)      |
| `night`          | `merge`, `idle-pickup` | no          | required, at most 24h    | no                    | through its grants (phase 2)       |
| `auto-deploy`    | `deploy:<target>`      | never       | required, at most 7 days | no                    | deploy step (phase 3)              |

- **Grant**: a capability name a tool checks.
  - `merge`: `crew merge --policy` may merge a PR when CI is green, the ledger validates and the re-review gate passes. It
    never waives a gate: `--policy` still refuses `--no-ledger`, `--allow-no-ci` and `--waive-check`. A PR whose design
    changed or whose review failed waits for the owner, and under a preset `crew merge` enforces that in code (see
    Enforcement).
  - No grant authorizes force-push, closing issues or PRs by hand, budget overrides, flag writes, or anything in the
    owner-auth classes. Only `deploy:<target>` authorizes a deploy, and only for that target.
- **Widening**: all five presets widen what agents may do, so attaching any of them needs owner proof (Verbs). A later narrowing
  preset (for example "no merges in this repo") would add a field that lets attach skip the proof; phase 1 has none, so attach always asks for it.
- **Defaultable**: whether `policy.defaults` in the settings may name the preset. `night` is time-boxed by design.
  `auto-deploy` must always be attached on purpose, with an expiry. `idle-pickup` needs its phase-2 caps first.
- **`follow-ups` in phase 1**: attachable, detachable and defaultable, so its records and the base default exist before
  phase 2 adds the check on `crew followups --apply`. Until then nothing reads it: a phase-1 tombstone takes effect only
  when that check ships.
- **Attachable in phase 1**: `idle-pickup`, `night` and `auto-deploy` are in the catalog so their names, schema and
  refusals are fixed now, but attach refuses them until their consumer ships:
  `crew policy: preset night is not available yet — phase 2 adds the dispatcher's idle pickup it grants`. Their grants
  have no code check and no agent-facing reader in phase 1, so attaching them would grant prose again. `auto-deploy`
  follows the owner decision of 2026-12-09: designed, shipped disabled.

### Grant schema in phase 2 and phase 3

These parameters are recorded in this doc and are not implemented in phase 1. An attachment record will gain one optional
`params` object, validated per preset:

- `idle-pickup`: `{"max_weight": <int ≥ 1>, "max_concurrent": <int ≥ 1>, "labels": [<label>...], "issues": [<int>...]}`.
  An empty `labels` and `issues` means any open issue of the repo's tracker. `dispatch --pickup <issue>` refuses an issue
  outside the allowlist, a weight over the cap, or a crew already at `max_concurrent` live workers.
- `auto-deploy`: one attachment per target, file `auto-deploy@<target>.json` (target `^[a-z0-9][a-z0-9-]{0,31}$`). The
  deploy step (`crew deploy <target> --policy auto-deploy`, phase 3) refuses unless an attachment for that exact target is
  in force and the merge that triggered it was a green-CI `crew merge`.

A phase-1 `crew` refuses a record with a `params` field (unknown field). This is the fail-closed direction: a newer record
that an older binary cannot read grants nothing.

## Attachment records

Location: the repo's existing policy dir, in a sibling subdir:
`${XDG_STATE_HOME:-$HOME/.local/state}/crew/policy/<sha256(realpath common)>/presets/<preset>.json`. It sits beside the
free-text `<name>.json` files and the `proposals/` subdir. It is outside the git common dir, the worktrees and every
`--add-dir` root, so no worker grant reaches it. Dirs are 0700, files 0600, written atomically (temp file and rename in
the same dir). Each level is checked for symlinks before the next is created, as `Propose` does.

```json
{
  "preset": "merge-on-green",
  "state": "attached",
  "repo": "/home/u/git/x/.git",
  "by": "u",
  "host": "halo",
  "uid": 1000,
  "tty": "/dev/pts/5",
  "at": "2026-12-09T20:00:00Z",
  "until": "2026-12-10T08:00:00Z",
  "prior": "detached"
}
```

- `state`: `attached` or `detached`. A `detached` record is a tombstone. It keeps a default preset off in this repo.
- `until`: optional RFC 3339 UTC time. It is required for presets that require it. `until - at` must be positive and at
  most the preset's maximum lifetime. A tombstone never has one.
- `prior`: present only on an `attached` record with `until`, with the value `detached`. It records what the repo returns
  to at expiry (Resolution step 2). An `--until` attach stores it when the record it replaces is off for the repo's own
  reasons and must stay off afterwards, that is when the replaced record is:
  - a tombstone;
  - a refused record (refused means off, whatever the defaults say);
  - an `attached` record, in force or expired, that itself carries `prior: detached`.

  So `prior` carries forward through repeated or extended time-boxed attaches. An attach without `--until` never stores
  it: a permanent attach has no expiry to return from.

- The maximum lifetime of a preset whose `--until` is optional (`merge-on-green`, `follow-ups`) is unbounded; the caps in
  the catalog apply to the presets that require `--until`.
- `by`, `host`, `uid`, `tty`, `at`: provenance stamped exactly as `stamp` does for free-text records. A tombstone written
  from an agent session records that session's values (`tty` is the readlink of fd 0, or `tty`, as today).

A record is **in force** only when all of these hold. Otherwise it is **refused**, and the reason is reported:

- the policy dir, the `presets/` dir and the file are not symlinks, and the file is a regular file owned by this uid with no
  group or other permission bits (`readOwned`);
- the JSON decodes with unknown fields disallowed, every required field is present, `preset` equals the file name and is in
  the catalog, `repo` equals this repo's realpath common dir, and `uid` equals the file owner;
- `state` is `attached` or `detached`; `at` parses; `until` and `prior` follow the rules above;
- an `attached` record names a preset attachable in this build.

Records are keyed by the repo's realpath common dir, like free-text records. Moving or renaming a checkout's main repo
gives it a new key: its attachments and tombstones stay behind under the old key, and defaults apply afresh. The owner
re-runs detach (or attach) after such a move. `crew policy list --json` shows the presets in force for the new path.

## Resolution

`policy.Resolve(common, o)` returns, for each catalog preset, one state for this repo:

1. A refused record → **refused**: not in force, whatever the defaults say. It fails closed, so a tampered tombstone
   cannot turn a default back on, and a tampered attach record grants nothing.
2. An `attached` record whose `until` has passed → **expired**: not in force when it carries `prior: detached` (the repo
   returns to the tombstone it had before the attach). Otherwise the preset falls through to step 4, the owner's baseline.
   Either way, expiry never leaves the repo with more than it had before the attach.
3. An `attached` record in force → **attached**. A `detached` record → **detached** (not in force).
4. No record, or an expired one without `prior`: the preset is **default** (in force) when the settings' `policy.defaults`
   names it. Otherwise it is **absent** when there is no record, and stays **expired** (not in force) when the record
   expired. An expired record therefore never counts as absent, so `crew merge` refuses it rather than falling back to a
   free-text record (Enforcement), and `list --json` shows it as `source: expired` unless a default took over
   (`source: default`).

A preset in force grants its grants. `crew merge --policy <name>` asks whether the preset _named_ is in force and grants
`merge` (Enforcement).

## Defaults from the owner's settings

`dispatch-config` resolves a new key, `policy.defaults`: an array of preset names. It merges like every key (base, user,
locked, env; a later layer wins, and arrays are replaced whole).

- Base (`adapters/core/defaults.json`): `"policy": {"defaults": ["follow-ups"]}`. Filing follow-ups is allowed everywhere
  today, so phase 2's check on `crew followups --apply` keeps today's behaviour on a host that never sets the key. The
  shipped product does not turn `merge-on-green` on.
- User (`~/.config/dispatcher/settings.json`) and locked (home-manager): the owner's choice. The home-manager module gains
  `programs.dispatcher.policy.defaults` (null, or a list of the defaultable preset names; null leaves the key to the user
  file). The owner's decision (merge-on-green on by default) goes there or in the user file.
- `dispatch-config set <path> <value>` and `unset <path>` refuse any path that is `policy` or starts with `policy.`:
  `dispatch-config: policy.* changes what agents may do; edit <user file> yourself, or set programs.dispatcher.policy.defaults`.
  That verb writes the real user settings file from any session, with no owner check, so without the refusal a dispatcher
  or agent shell could add `merge-on-green` to every repo's defaults in one call, with less proof than one
  `crew policy attach`. `unset` is refused too: removing the key returns to the base default, which can be wider than the
  owner's own list. Writing the file by hand is the same-uid case the threat model below covers, and no worker grant
  reaches `~/.config`.
- No `DISPATCH_*` environment variable carries the key. An env var is set by whoever launches the process, including an
  agent's shell. No repo file is read, so a worker that edits its worktree cannot add a default.
- `dispatch-config` validates the shape: an array of strings matching the name pattern. `crew` validates the names against
  the catalog: an unknown or non-defaultable name is dropped with a stderr line
  (`crew: policy: settings policy.defaults names night, which is not defaultable; ignored`), and the rest stay in force.
- `crew` reads the defaults by running `dispatch-config` (`remote.ConfigBin()`), as `readCleanupSettings` does. If that
  fails or prints invalid JSON, there are no defaults (fail closed). `list --json` warns on stderr, and `crew merge` names
  the reason when the preset was not attached explicitly. Only the verbs that resolve presets (`attach`, `detach`,
  `list --json`, `crew merge --policy`) run `dispatch-config`. `--brief`, `show` and the human `list` never do, so a
  defaults problem cannot add the "reported a problem at launch" note to a handoff prompt (`dispatcher.sh:1705`).

"Default for new repos" means: a repo with no record for the preset gets the default. A repo that already exists counts as
new unless it holds a tombstone. This rollout order avoids a window where the repos the owner merges by hand pick
up `merge-on-green`:

1. This change ships with `merge-on-green` off in the base defaults. Nothing that grants `merge` is in force anywhere new.
2. In each repo where the owner merges by hand, anyone (detach needs no proof) runs
   `crew policy detach merge-on-green --repo <checkout>`. The tombstones persist. Records are per host and per checkout:
   run it on every host whose dispatcher works in that repo and in every clone of it, and again after a re-clone or a
   move of the main checkout (Attachment records), since a checkout with no tombstone counts as new.
3. The owner sets `policy.defaults` to `["merge-on-green", "follow-ups"]` in nix-config or the user settings file. The
   list replaces the base, so `follow-ups` must stay in it. This step is an owner follow-up outside this PR, and it
   comes after step 2.

The threat model is the same as for free-text records: same uid, so a tripwire. A process that controls its own
environment can point `XDG_STATE_HOME` (the record store), `XDG_CONFIG_HOME` (the user settings file),
`DISPATCH_LOCKED_SETTINGS` (the locked layer of a build without home-manager) or `DISPATCH_CONFIG_BIN` (the config binary
`crew` runs) at files it wrote, and any same-uid process can edit the user settings file directly. The sanctioned writer,
`dispatch-config set`, refuses `policy.*` (above). The defenses are that no worker grant reaches those paths and that `crew merge` refuses
workers and roles (`sender.Check`). That is today's bar.

## Verbs

```text
crew policy attach [--repo PATH]... <preset> [--until TIME]
crew policy detach [--repo PATH]... <preset>
crew policy list   [--crew ID] [--json | --brief]
```

- `--repo PATH` (repeatable, `sep:"none"`): a checkout of each repo to act on, resolved to its git common dir; worktrees of
  one repo count once. The default is the cwd's repo. With `--repo` the verb also runs outside any repo, like
  `policy accept`.
- `--until TIME`: an RFC 3339 time, or a Go duration from now (`8h`, `90m`). It must be in the future and within the
  preset's maximum lifetime.

**attach** (widening, so the owner only):

- `OwnerRefusal` runs first, before any `--repo` path is resolved: it refuses a crew env marker, no terminal on stdin, or a
  crew-stamped pane, with today's messages.
- Then it refuses an unknown or unattachable preset, a missing `--until` where the preset requires it, or a `--until` that
  is in the past or over the maximum lifetime. Any refusal writes nothing in any repo.
- It writes one `attached` record per repo, replacing any record of that preset. With `--until` it stores `prior: detached`
  under the rules in Attachment records (replacing a tombstone, a refused record, or an attach that carries `prior`). It
  prints one line per repo:
  `attached preset merge-on-green in <repo> — by u@halo from /dev/pts/5 at <at>, until <until>; grants merge`. When the
  preset is also on by default in that repo, the line ends `; it is also on by default, so it stays on after <until>`.
- It decides `prior` from the record it read, then re-reads the record under an exclusive lock on the repo's presets
  dir and holds the lock through the write and rename; detach takes the same lock, so a detach either lands before the
  re-read (and `prior` is recomputed from it) or waits until the attach is written.
- There is no `yes` prompt. `set` has none either, and the gate is the same one. Writes to several repos are not atomic:
  if a write fails, attach stops there and reports which repos it changed, like `accept`.

**detach** (narrowing, so open to anyone):

- No owner gate: `crew` refuses no session, terminal or not. A dispatcher, crew dash or the owner may detach. A worker
  whose grants do not reach the state dir is stopped by its sandbox or permission mode, not by `crew`, which is fine,
  since that only keeps a preset on that the owner attached.
- It writes a `detached` tombstone per repo, replacing any record, and prints
  `detached preset merge-on-green in <repo> (it was attached|default|absent|expired|refused) — by <by>@<host> from <tty>`.
  The provenance in the output and in the record is the trace: `list --json` shows who detached and when. Detaching a
  preset that is already off still writes the tombstone, so a later default stays off. Exit 0.
- Removing a tombstone would bring a default back, which widens, so there is no "undetach". The owner runs `attach`.

**Expiry** happens on read. Nothing deletes expired records; the next attach or detach replaces them.

**Free-text verbs** (`set`, `clear`, `show`, `propose`, `accept`) are unchanged. A free-text record may still use a catalog
name such as `night`, since that is today's name in use. `show night` keeps showing the free-text record. How
`crew merge --policy night` chooses between the two is under Enforcement.

**list** (open to anyone):

- Human form and `--brief`: unchanged in phase 1 (Consumer map).
- `--json`: still one array, now with a `kind` on every element. Free-text records are emitted with all their fields plus
  `"kind":"text"`. Each preset whose state is attached, default, detached or expired adds one element:
  `{"kind":"preset","name":"merge-on-green","grants":["merge"],"source":"attached","in_force":true,"repo":…,"by":…,"host":…,"uid":…,"tty":…,"at":…,"until":…}`.
  `source` is `attached`, `default`, `detached` or `expired`. `in_force` is true for `attached` and `default`. A default
  carries only `kind`, `name`, `grants`, `source`, `in_force` and `repo`. Refused records and unreadable defaults go to
  stderr, and the exit code stays 0, as it does today for a refused free-text record. A consumer that decodes elements
  leniently keeps working, and one that ignores unknown `kind` values can skip presets. `--crew` outside a repo merges both
  kinds per repo, as today.

## Enforcement

`crew merge <N> --policy <name>` resolves `<name>` after the sender check and before any GitHub call.

1. `<name>` is a catalog preset whose state is attached, default, detached, expired or refused: the preset decides.
   - It must be in force and grant `merge`. Otherwise merge refuses with exit 1 and one of these reasons:
     `preset follow-ups does not grant merge`, `preset merge-on-green is detached in this repo`,
     `preset merge-on-green expired at <until>`, `preset merge-on-green is refused — <reason>`.
   - A free-text record of the same name is not consulted, so a stray sentence cannot stand in for a detached, expired or
     refused preset.
   - When the owner's defaults cannot be read, a preset with no record counts as absent here and goes to step 2. If step 2
     finds no free-text record either, the refusal names the defaults error.
2. `<name>` is not a catalog preset, or its preset state is **absent** (no record, not a default): the legacy path. A
   free-text record of that name in force authorizes the merge exactly as today, so today's `crew merge --policy night`
   keeps working while `night` the preset is unattachable or unattached. The report labels it
   `policy: free-text 'night' (legacy) set by …`. With no record either: `no standing policy or preset '<name>' in this repo`.
   Phase 3 removes this path once migration has run.

Under a preset (step 1 only), more refusals implement "a PR whose design changed or whose review failed waits for the
owner". Every one reads a signal the worker protocol actually writes.

What already stops a failed review for every merge, preset or not:

- `crew status pr_open` refuses a standard or deep implement session without a review seam (`review_mode` `full` or
  `downgraded`). A review that cannot run goes `blocked`/`failed`, never `pr_open`. On pi, a reviewer pane's `reject`
  blocks `pr_open` (`crew/internal/status/gate.go`).
- `crew merge` re-checks the newest `pr_open` ledger (`ledger.Check`) and the re-review gate (`rereview.Check`), which
  refuses a fix round with no targeted re-review after it.

What a preset adds, for what can change between `pr_open` and the merge:

- **Design changed**: the PR body has a line that is exactly `## Escalated`. Workers put the critics' unresolved escalations
  there (worker protocol rule 3), so the spec or plan was not accepted as is. The body is read with one more
  `gh pr view <N> --json body` call, made only under a preset, so the stubs of the shared `readPR` query stay as they are.
  Refusal: `PR #<N> has an ## Escalated section — the owner decides`. The worker writes the body, so this check is a
  tripwire, not a guarantee.
- **Pipeline reopened**: scoped to the branch, not to the session that opened the PR. Standard and deep workers post `done`
  right after `pr_open`, and work reopened after `done` runs in a new session (`dispatch --pr` or resume), since a stopped
  session never reads a directive. `crew merge` finds the branch's newest session the way `checkUnread` already does
  (`sessions.Fold` over the rows of every crew in the bus log `crew merge` reads: the `--crew` crew's log when crews keep
  separate logs). It refuses when that newest session is not the session of the `pr_open` row the other checks read, or
  when the newest session's latest status is anything but `pr_open` or `done`. Refusal: `<branch> was re-dispatched
(session <id>, newest status <state>) — wait for its pr_open`, plus `; its pr_open is under crew <c>, so merge with
--crew <c> or without --crew` when that session's `pr_open` sits under another crew, or `<worker> re-opened its pipeline
(newest status <state>) — wait for its pr_open`.
- **Review seam no longer passes**: for a standard or deep implement task doc, `crew merge` re-runs the review-seam check
  that `crew status pr_open` applies (`gate.go`), on the bus as it is now. A later pi reviewer `reject`, or a re-request
  that cancelled the earlier verdict and seam, refuses:
  `the review gate of <worker> no longer passes — <the gate's reason>`. Under a preset, a missing or unreadable task doc
  fails closed: `cannot read the task doc of <worker>, so its review gate cannot be re-checked — the owner decides`.

What stays out of code: trivial and non-implement (`kind: review`) PRs have no review gate by design. `merge-on-green`
merges them on green CI and a valid ledger, as today's night sentence does. A worker that posts a false seam or edits its
PR body is the same-uid tripwire case.

Free-text policies keep today's behaviour: the dispatcher applies their words, and the legacy path adds no new checks.

The report, the `--dry-run` output and the worker release message carry the provenance. For a preset:
`policy: preset 'merge-on-green' attached by u@halo at <at>, until <until>; grants merge`, or
`policy: preset 'merge-on-green' on by default (owner settings); grants merge`. The release message stays
`approved — PR #<N> is merged under standing policy '<name>'; post done`.

Later enforcement points: `crew followups --apply` checks `follow-ups` (phase 2), `dispatch --pickup` checks `idle-pickup`
and its params (phase 2), and the deploy step checks `auto-deploy@<target>` (phase 3). Each one refuses without its grant.
None of them reads prose.

## Consumer map (phase 1)

| consumer                                                                                        | reads                                                  | phase 1 disposition                                                                        |
| ----------------------------------------------------------------------------------------------- | ------------------------------------------------------ | ------------------------------------------------------------------------------------------ |
| `crew merge --policy` (`merge.go` `loadPolicy`)                                                 | a policy by name                                       | changed: preset first, legacy fallback (Enforcement)                                       |
| `crew policy list --json` and `policyListAll` (`crew/outside_repo_reads.go`)                    | array of records                                       | changed: `kind` added, preset elements; both paths build one element type                  |
| `crew policy list` human, `policyListAll` human merge                                           | text, the exact `no standing policy in this repo` line | unchanged: no preset lines, so the line and its filter keep their meaning                  |
| `crew policy list --brief`, `adapters/core/dispatcher.sh:1700` `_handoff_prompt`                | verbatim free-text lines                               | unchanged: no `dispatch-config` call, no preset lines                                      |
| `dispatcher.sh:539` crash relaunch ("unless crew policy list shows a standing policy in force") | human `list`                                           | unchanged: defaults do not show there, so they cannot trigger a queue-from-policy relaunch |
| skill `standing-policy` (`crew policy show <name>` re-check)                                    | `show` of a free-text name                             | unchanged: `show` stays free-text only; the skill does not know presets until phase 2      |
| `SUPER_AGENT*.md` (`crew policy list` from the repos folder)                                    | human `list`                                           | unchanged                                                                                  |
| `DISPATCHER_PROTOCOL*.md` line on standing approval                                             | prose                                                  | unchanged; a free-text policy in force stays a standing approval through the legacy path   |
| night-shift command (`crew policy show night`)                                                  | free-text `night`                                      | unchanged: `night` the preset cannot be attached in phase 1                                |
| crew dash (`dash/` in this repo)                                                                | nothing today                                          | absent: no policy view yet; phase 2 adds one reading `list --json`                         |
| `dispatch-config set` / `unset` (`adapters/core/dispatch-config.sh`)                            | writes the user settings file                          | changed: refuses any path under `policy` (Defaults)                                        |

So in phase 1, presets reach an agent only through an explicit `crew merge --policy <preset>` call, which enforces the grant
and its limits in code. The owner sees presets through attach and detach output and `list --json`.

## Safe attach from a TUI (crew dash)

The problem is the one `docs/headless-workers-redesign.md` §3.7.1 solves for approvals. Every session runs as the same uid
and the tmux server is reachable, so a worker can inject keys into the owner's crew dash or shell pane
(`tmux send-keys`), or start its own pty (`script`, `systemd-run --pty`). A keystroke in a TUI therefore proves nothing.
Today's `crew policy set` and `accept` share this residual risk: injecting `crew policy accept <id>` and `yes` into the
owner's idle shell pane passes the tripwire. This design does not make attach weaker than that, and it adds no TUI path
that is weaker.

- **crew dash shows and narrows.** It reads `crew policy list --json` and shows each preset with its source, provenance
  and expiry. A detach key runs `crew policy detach <preset> --repo <checkout>`. That is safe from any session, because
  narrowing needs no proof.
- **crew dash never attaches a widening preset by itself.** Its attach action files a proposal (phase 2:
  `crew policy propose --preset <preset> [--until] [--repo]`, stored like a free-text proposal with the same one-hour
  expiry) and shows the paste-ready `crew policy accept <id>` line. The owner activates it from their own terminal under
  today's gate, after reading what it grants. That is the channel agent-drafted policies use now.
- **Stronger proof, phase 3.** When the host has an approver verifier (`crew sup approver init`, §3.7.1), accepting or
  attaching a widening preset requires a signature from the approver key over
  `"crew-policy-attach\x00v1\x00" + repo + "\x00" + preset + "\x00" + until + "\x00" + nonce`, the same way an allow
  requires one. A keystroke injected into a TUI cannot produce the passphrase, so crew dash can then attach directly
  behind a passphrase dialog. Until that ships, widening goes through the terminal gate only.

## Migration from free-text policies

- Phase 1: free-text policies keep working, through `crew merge --policy <name>` (the legacy path) and through the skill.
  One interaction is deliberate: a `night` tombstone (anyone may detach) sends `crew merge --policy night` into the preset
  path, which refuses, so any session can stop a free-text night shift's merges. That narrows, as detach is meant to; the
  phase-2 night-shift command names it.
- Phase 2: `crew policy migrate [--repo PATH]...`, owner-gated like `accept`. For each free-text record in force it proposes
  a mapping and shows the record verbatim next to the presets it would attach. A record whose text is exactly the night
  sentence in use today ("Merge on green CI with a valid PR ledger (crew merge --policy). A PR whose design changed or
  whose review failed waits for the owner. No deploys.") maps to `merge-on-green`, not `night`, because it has no idle
  pickup and no expiry. Any other text maps to nothing, and the owner picks presets by hand. One `yes` attaches the mapped
  presets and clears the mapped free-text records. Records left unmapped stay as free text.
- Phase 3: once no repo holds a free-text record that authorizes merging, `crew merge --policy` drops the legacy path.

## Protocol and skill changes (phase 2)

Phase 1 changes no protocol or skill text. Phase 2 changes, through the protocol-edit route (adapters/core, then
gen-adapters), all together with the human `list` and `--brief` preset lines:

- skill `standing-policy`: grants first, with `crew policy list --json` as the source. Merge with
  `crew merge <N> --policy <preset>` when a preset granting `merge` is in force. Re-check by running the tool, which
  refuses when the grant is gone, not by reading text. State the `merge` limits (design changed or review failed waits) and
  that free text never stands in for a detached preset. Free text authorizes only what its words name, as today.
- `crew policy show <preset>`: preset-aware, so the skill's re-check agrees with `list`.
- DISPATCHER_PROTOCOL.md "Merge any PR only on … a standing approval": name the `merge` grant as the standing approval.
- `adapters/core/dispatcher.sh`: the `--brief` block gains preset lines under a separate heading ("Presets in force,
  attached by the owner or on by default in the owner's settings"), so a claude dispatcher's classifier sees the grant at
  handoff; the crash-relaunch line (`:539`) takes the queue only from a policy or preset that grants `idle-pickup`.
- night-shift command: start on `night` (attached with `--until`) instead of reading a sentence.

## Phases

1. This PR: the catalog (five presets; `merge-on-green` and `follow-ups` attachable), attachment records, `attach`,
   `detach`, resolution with expiry and `prior`, `policy.defaults` (dispatch-config validation, base default
   `["follow-ups"]`, `set`/`unset` refusing `policy.*`, the home-manager option), `list --json`, and `crew merge --policy`
   enforcing `merge` by preset with its three limits and the legacy free-text path.
2. The skill, protocol, human `list`, `--brief` and preset-aware `show` changes; `propose --preset` and accept of preset
   proposals; the crew dash detach and propose actions; `params` for `idle-pickup`, `dispatch --pickup`, and `idle-pickup`
   and `night` made attachable; `crew followups --apply` checking `follow-ups`; `crew policy migrate`.
3. `auto-deploy` made attachable, with its deploy step; approver-key signatures for widening attach; removal of the legacy
   free-text merge path.

## Acceptance (phase 1)

- Go tests (red first) for: attach, detach and expiry (an expired attach with `prior: detached` stays detached; without
  `prior` it falls back to the default; `prior` carries forward through a second time-boxed attach after an expiry, through
  extending a running time-boxed attach, and through an `--until` attach over a refused record, each ending detached);
  default resolution from settings (a default in force, a tombstone overriding it,
  unreadable settings giving no defaults, an unknown or non-defaultable name dropped); refusal of non-owner sessions for
  attach (each env marker, no TTY, a stamped pane) and detach allowed from them; unattachable presets refused; record
  refusals (symlink, mode, owner, unknown field, name mismatch, repo mismatch, bad `until` or `prior`).
- `crew merge --policy`: a preset in force merges (attached and default); each preset refusal above; the `## Escalated`,
  pipeline-reopened (a `dispatch --pr` re-dispatch after `done`: new session `working` with no new `pr_open` refuses, and
  merges again once that session posts `pr_open`; also a `blocked` status after `pr_open` in the same session), missing
  task doc, and review-seam (a pi reviewer `reject` after `pr_open`) refusals,
  with the bus and PR body built the way the protocol writes them, and none of them applied on the legacy path; the legacy free-text path (a free-text `night` with no `night` preset record
  merges; a `merge-on-green` tombstone plus a free-text `merge-on-green` record refuses).
- `list --json` shape for both kinds, inside a repo and through `--crew`.
- dispatch-config (bats): `policy.defaults` shape validation, the base default, and `set`/`unset` refusing `policy.*`.
- home-manager module (`tests/module.bats`): `programs.dispatcher.policy.defaults` renders into the locked settings, and
  null leaves the key out.
- Help text, usage lines, README and completions for the new verbs.
- Every test sets `XDG_STATE_HOME`, `HOME` and the defaults source to temp values or stubs, so no test touches the owner's
  state.
