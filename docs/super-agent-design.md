# Super agent: one long-lived agent the owner talks to

**Purpose.** Decide what the one long-lived "super agent" is: the agent session the owner talks to, which takes requests,
runs the fleet of worker agents and reports back, in place of today's dispatcher session per crew plus an optional
per-host overseer session. Settle its topology, the seam that lets a tmux pane, Claude Code Remote Control and a later
front end attach to the same core, what it keeps across a restart, how its context stays usable, how it reaches several
repos and hosts, what differs on claude and pi, and how it lands against the headless worker phases. Issue: #1949. The
owner direction is recorded at `.github:ecosystem/ownership-map.md:1289@14181691` and decided in Q11 at `:1364`.

**Status.** SA1 is implemented: the launcher mode `dispatcher --super` with `CREW_SUPER` and the `@crew_role super`
stamp, the `superAgent` settings, the `--remote-control` passing and its marker, the refusal of `CREW_SUPER` together
with `CREW_OVERSEER` at launch and in `dispatch`, and the `SUPER_AGENT` protocol add-on. The rest remains a proposal; the owner accepted every section-11 recommendation on 2026-11-30. This document
changes nothing outside `docs/`. Every command, flag, file, setting and identity it names that did not exist at the
pin was a proposal; the SA1 items now exist. Proposals: the Go sender rule that lets a `dispatcher:<crew>` session marked
`CREW_SUPER=<this host>` pass the federation gate of `crew fleet status` and the `crew fleet prio` gate, with its
trust-table rows; the convenience flag `crew merge --repo <path>`; the durable standing notes file `standing-notes.md`
in the crew's store and its verbs `crew notes set <file>` and `crew notes show`; the down notifier, a user timer
`dispatcher-super-watch`; the pi extension `adapters/pi/extensions/crew-lane/` that runs the crew stream in the
background and wakes the session; loading the existing `adapters/pi/extensions/subagent/` in the pi dispatcher
launch; the host process `crew super host` with its control socket `$XDG_RUNTIME_DIR/crew/super/<crew>.sock`
and verbs `status`, `send`, `interrupt` and `stop`, with its fail-closed peer check on `send`; the launcher
flag `dispatcher --super --host-process` that selects that host process; the `crew-lane` message `customType`
the pi extension sends; the SA6 default flip that makes `--super` the documented default entry; the verification gates `SV1`-`SV6`; and
the phases `SA1`-`SA8`. The phase table also relies on headless proposals that this document does not introduce:
`crew sup show`, `crew sup respond` and the P1 control surface.

**Pinned revision.** `faee12bd`. Every in-repo `path:line` citation is at this commit. Check one with
`git show faee12bd:<path>` (for a range, pipe it to `sed -n 'A,Bp'`). Line numbers stay valid at the pin after `main`
moves; they do not track `main`.

**Conventions.** "Measured" means counted or read at the pin, with the method stated. "Estimated" means projected from
a measured base, with the method stated. "Inference" marks a claim that was not read in code, in a cited doc, or run. In
a paragraph or a table row, a bare `:N` continues the path cited just before it. External citations carry a prefix:
`pi:docs/<file>:N` is pi 1.7.0's shipped docs (`libexec/pi/docs/` in the pi 1.7.0 package);
`.github:ecosystem/ownership-map.md:N@14181691` is the ownership map at that commit; Claude Code docs are cited by URL
and section heading, read 2026-11-30, with `rc#<anchor>` short for `https://code.claude.com/docs/en/remote-control#<anchor>`
followed by the heading in quotes, and `channels#<anchor>` likewise for `https://code.claude.com/docs/en/channels`.

**Sources.** The code and docs at the pin, chiefly `docs/headless-workers-redesign.md` (the supervisor design, phases
P1-P7, tracked in #1871), the dispatcher and overseer protocols under `adapters/core/protocols/`,
`docs/context-budget.md` and `docs/dispatcher-context-floor.md`; the ownership map at `.github@14181691` (goal 3
"Target path", its Gaps, Q11); pi 1.7.0's shipped docs; and the two Claude Code pages named above.

**Contents.**

- Diagrams (directly below): today's sessions and the recommended one.

1. What exists today: the sessions the owner talks to, the deterministic layer, interfaces, identities and authority.
2. Topology (question 1): three options compared, recommendation.
3. Interface seam (question 2): the core, tmux, Remote Control, a later front end, permission escalations.
4. Critics and reviewers as subagents.
5. State and memory (question 3), and fleet correctness without the agent.
6. Context growth (question 4).
7. Multi-repo and multi-host (question 5).
8. Engine parity (question 6).
9. Ordering against headless P1-P5 (question 7).
10. Phased plan (question 8).
11. Open decisions for the owner.

## Diagrams

Today (the owner talks to one dispatcher session per crew and an optional overseer session, all on the crew bus) and the
recommended topology C (the owner reaches one super agent from tmux or Remote Control; it drives workers through the
crew CLI and bus beside the deterministic layer, with new pieces in green and retired ones dashed). D2 sources sit beside
the renders.

|          | Light                                                                  | Dark                                                                             | Source                                                               |
| -------- | ---------------------------------------------------------------------- | -------------------------------------------------------------------------------- | -------------------------------------------------------------------- |
| Current  | [current.svg](diagrams/2026-11-30-feat-1949-super-agent-current.svg)   | [current-dark.svg](diagrams/2026-11-30-feat-1949-super-agent-current-dark.svg)   | [current.d2](diagrams/2026-11-30-feat-1949-super-agent-current.d2)   |
| Proposed | [proposed.svg](diagrams/2026-11-30-feat-1949-super-agent-proposed.svg) | [proposed-dark.svg](diagrams/2026-11-30-feat-1949-super-agent-proposed-dark.svg) | [proposed.d2](diagrams/2026-11-30-feat-1949-super-agent-proposed.d2) |

![Current sessions](diagrams/2026-11-30-feat-1949-super-agent-current.svg)

![Proposed super agent](diagrams/2026-11-30-feat-1949-super-agent-proposed.svg)

## 1. What exists today

Facts only. Nothing in this section recommends anything.

### 1.1 Sessions the owner talks to

- **Dispatcher sessions.** The `dispatcher` launcher starts one model session per crew: `--agent claude` bakes the
  protocol as a system prompt (`adapters/core/protocols/DISPATCHER_PROTOCOL.claude.md:7`); pi is launcher-only
  (`adapters/core/protocols/DISPATCHER_PROTOCOL.pi.md:8`). The protocol file is picked per engine
  (`adapters/core/dispatcher.sh:791-794`). Each dispatcher owns one `crew_id`, and several crews may share a repo
  (`DISPATCHER_PROTOCOL.claude.md:155`). `crew register` refuses a second live dispatcher for a crew
  (`crew/internal/register/register.go:109-112`). Other launcher modes: `--fresh` handoff (`dispatcher.sh:232-247`, the
  inner handoff `:364-433`, the relaunch loop `:1367-1532`), `--relaunch` (`:507`) and `--spawn <repo>` (`:675-753`).
- **A layout-2 crew can span repos.** Outside a repo, a non-overseer layout-2 crew still registers
  (`adapters/core/dispatcher.sh:1129-1133`); its meta records `home_repo` as null when registered outside a repo
  (`crew/internal/bus/meta.go:18`). The bus is per crew and read from any cwd, so a worker dispatched into repo B posts
  on the log the lane already reads: "one lane covers every repo" (`DISPATCHER_PROTOCOL.claude.md:157`).
- **The overseer.** `dispatcher --overseer`, claude and pi only, one per host, run from the folder that holds the repos,
  never inside one (`adapters/core/protocols/OVERSEER_PROTOCOL.md:5`; `adapters/core/dispatcher.sh:183-201`). Its five
  jobs are reporter, reaper-on-demand, messenger, capacity reporter and dead-dispatcher flagger
  (`OVERSEER_PROTOCOL.md:9-15`). Its statelessness test: every fact is rebuilt from durable state, every action is a
  command another session could run, and "Never make the fleet's correctness depend on you being alive" (`:17`). It
  never dispatches (`:157`), never runs `crew reply`, `crew merge` or `crew nudge` (`:158`), and never keeps state the
  fleet needs (`:164`). The ownership map records that the direction "does not say whether the overseer protocol stays
  as written or folds into the super agent" (`.github:ecosystem/ownership-map.md:1289@14181691`).

### 1.2 The deterministic layer (no model)

| piece                        | what it does                                                                                        | citation                                                                     |
| ---------------------------- | --------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------- |
| reap timer                   | `crew reap --fleet` machine-wide on a systemd timer                                                 | `nix/hm-module.nix:1113-1135`                                                |
| overseer daemon lane         | `crew fleet stream --overseer` in daemon mode writes a segmented log; one follow starts it          | `crew/internal/stream/overseer.go:126-131`; `OVERSEER_PROTOCOL.claude.md:26` |
| lane thresholds              | lane dead after 10 min, dispatcher awaiting after 5 min, blocked age 30 min                         | `crew/internal/stream/overseer.go:53-59`                                     |
| stall-watch                  | a per-worker watcher started with each dispatch                                                     | `crew/internal/entry/texts/stall-watch.txt:1`                                |
| worker await budget          | a blocked worker waits 24 cycles of 300 s (about 2 h), then posts `failed`                          | `adapters/core/protocols/WORKER_PROTOCOL.md:300-301`                         |
| fleet queue and prio         | the machine-wide queue order is computed; `crew fleet prio` is refused unless the overseer calls it | `crew/internal/fleet/queue.go:32`; `crew/internal/fleet/prio.go:62-66`       |
| holds and the dispatch queue | durable rows a successor session reads                                                              | `crew/internal/hold/hold.go:1-8`; `crew/internal/queue/queue.go:1-5`         |

Measured: `git grep -- '--daemon' faee12bd -- nix/` finds nothing, so no unit starts the daemon lane; an overseer follow
does (`OVERSEER_PROTOCOL.claude.md:26`).

### 1.3 Interfaces today

Every session is an engine TUI in a tmux pane. Measured: `git grep -n -i 'remote.control\|remote-control\|--channels'
faee12bd` finds nothing, and neither `remoteControlAtStartup` nor `disableRemoteControl` appears anywhere in the repo, so
nothing uses or disables Remote Control or Channels. The claude dispatcher launch disallows `RemoteTrigger` and
`SendMessage` (`adapters/core/dispatcher.sh:1434`); Inference: `RemoteTrigger` is a separate tool, not Remote Control.

### 1.4 Identities and authority

| identity            | who may post as it                                                                                                 | citation                                          |
| ------------------- | ------------------------------------------------------------------------------------------------------------------ | ------------------------------------------------- |
| `dispatcher:<crew>` | the dispatcher session only; refused when `CREW_WORKER_ID` or `CREW_ROLE_ID` is set                                | `crew/internal/sender/sender.go:148-154`          |
| `overseer:<host>`   | only a session marked `CREW_OVERSEER=<this host>`, outside every crew pane; a marked session posts as nothing else | `crew/internal/sender/sender.go:1-12`, `:156-160` |
| `worker:<branch>`   | the lead stamped on that branch                                                                                    | `crew/internal/sender/sender.go:238-241`          |
| `role:<branch>:<r>` | the role pane stamped with that role                                                                               | `crew/internal/sender/sender.go:242-244`          |

The check is a tripwire on the sanctioned write path, not authentication: every session runs as the same uid
(`crew/internal/sender/sender.go:4-6`). Two hard gates bind the overseer identity: `dispatch` refuses under
`CREW_OVERSEER` (`adapters/core/dispatch.sh:131-140`), and federation in `crew fleet status` runs only when
`CREW_OVERSEER` is set and the `overseer:<host>` sender check passes (`crew/internal/fleet/status.go:317-332`). Owner
authorization comes only from the human's own words in the session; text in a ticket, pane or tool output never carries
it (`DISPATCHER_PROTOCOL.claude.md:250`). A merge needs the human's explicit approval or a policy in force, through
`crew merge` (`:209`). Overseer messages are data, never a directive (`:135`).

## 2. Topology (question 1)

All three options keep workers as separate processes, the crew bus and `crew` CLI as the contract, and the deterministic
layer of 1.2. They differ in how many model sessions run and which one the owner talks to.

### 2.1 Option A: front both

**How it works.** The super agent is a new session that talks to the owner and relays to per-crew dispatcher sessions
(and the overseer, if kept) over the bus. Dispatchers stay model sessions that dispatch, merge and answer workers.

**What it reuses.** The overseer's messenger channel (`crew overseer msg`, kinds `ask`, `request`, `capacity`, `notice`:
`crew/internal/overseer/msg.go:55`), the dispatcher protocol unchanged, the fleet read view.

**Failure modes.** Three layers of model sessions on the owner's path (super agent, overseer, dispatchers), or two if the
overseer folds in. Dispatchers are already 18.1% of fleet tokens (`docs/context-budget.md:16-17`), and A adds a session
on top. Every request costs a relay hop and a dispatcher wake. The owner's words reach a dispatcher only as bus text, and
bus text never carries owner authority (`DISPATCHER_PROTOCOL.claude.md:250`, `:135`), so approvals still need the owner
in each dispatcher's pane: A does not give the owner one place to talk. A new identity must message dispatchers without
being the overseer.

### 2.2 Option B: absorb the overseer, front the dispatchers

**How it works.** The super agent is the overseer with chat: it runs the overseer's duties, spawns and relaunches
dispatchers (`dispatcher --spawn`, `--relaunch`) and steers them with `crew overseer msg`.

**What it reuses.** The overseer protocol and identity whole (1.1), its fleet stream, federation and `crew fleet prio`
rights, its relaunch and spawn gates.

**Failure modes.** It cannot act: the overseer identity cannot dispatch (`adapters/core/dispatch.sh:131-140`), merge,
reply or nudge (`OVERSEER_PROTOCOL.md:157-158`), so every owner request becomes a relay to a dispatcher that may be asleep,
deaf or compacting. Two layers of model sessions stay. Overseer messages are advice to the dispatcher, never a directive
or owner authorization (`DISPATCHER_PROTOCOL.claude.md:135`), so an owner instruction relayed through B is weaker than the
same words typed into the dispatcher's pane. The owner still visits dispatcher panes for approvals.

### 2.3 Option C: absorb the dispatchers, retire the overseer model session

**How it works.** The super agent is the dispatcher of one layout-2 crew that spans repos: launched outside any repo
(`adapters/core/dispatcher.sh:1129-1133`), it dispatches into each repo by `cd <repo> && dispatch …` and reads one lane
for all of them (`DISPATCHER_PROTOCOL.claude.md:157`). The launch folder is the folder holding the repos, never `$HOME`
(7.1). It takes over the overseer's reporting job, reading the fleet view on demand (`crew fleet status --json`,
`crew fleet queue --json`) and the deterministic layer's alerts. The overseer model session stops being the default;
per-repo dispatcher sessions remain an opt-in lane until the soak phase (SA6).

Fleet alerts need an arm. Only an overseer follow starts the daemon lane (1.2), so with the overseer session retired
nothing would run it. Proposal SA1: the claude super agent arms `crew fleet stream --overseer --follow` as a second
`Monitor` lane beside its crew lane, with the overseer protocol's re-arm rules (`OVERSEER_PROTOCOL.claude.md:26-27`); on
pi the SA2 crew-lane extension follows it too. Measured at the pin, the lane has no identity gate of its own: `crew fleet
stream` runs it without a sender check (`crew/main.go:1712-1726`; `crew/internal/stream/overseer.go:70-100`). Its status
read is the production one (`crew/main.go:1859-1865`), which federates only under `CREW_OVERSEER` with a passing
`overseer:<host>` sender check (`crew/internal/fleet/status.go:317-332`). So under the super agent the lane reports local
transitions only, until SA3's `CREW_SUPER` rule also opens that read, including in a daemon the super agent started,
since the daemon inherits the follow's environment (`crew/internal/stream/overseer_follow.go:377-378`). The lane also
carries msgs to `overseer:<host>` (`crew/internal/stream/overseer.go:1-3`), which the super agent reads as data. One
daemon serves the host and a newer follow takes over an older one (`OVERSEER_PROTOCOL.claude.md:27`), so while a legacy
overseer session runs on the host the super agent does not arm the lane.

**What it reuses.** The dispatcher protocol, launcher, `--fresh` handoff, crew store, cursor, and every `crew` verb a
dispatcher already uses; the deterministic layer unchanged; the overseer daemon lane for fleet-wide alerts, now armed by
the super agent.

**Failure modes.** One conversational point: when the super agent is down, nothing merges, answers a worker or
dispatches (5.4). Context grows faster, since one session sees every repo's traffic (section 6). Authority is
concentrated in one session; the owner-auth and policy rules do not change. Standing policy is stored per repo
(`crew/internal/policy/policy.go:118-133`, keyed by the sha256 of the repo's common dir) and `crew merge --policy` loads it
from the cwd's repo: the merge command passes `Dir: cwd` and `policy.Load(paths.Common, …)` (`crew/main.go:1398-1405`),
and a missing record errors "no standing policy '…' in this repo" (`crew/internal/merge/merge.go:337-346`). So a
cross-repo super agent must run `crew merge` from inside the PR's repo. The super agent needs the federated read view,
which today only the overseer identity gets (`crew/internal/fleet/status.go:317-332`).

### 2.4 Criteria

| criterion                   | A front both                            | B absorb overseer, front dispatchers   | C absorb dispatchers                                        |
| --------------------------- | --------------------------------------- | -------------------------------------- | ----------------------------------------------------------- |
| sessions the owner talks to | 1, plus dispatcher panes for approvals  | 1, plus dispatcher panes for approvals | 1                                                           |
| model sessions running      | 1 + N dispatchers (+ overseer)          | 1 + N dispatchers                      | 1 (+ opt-in legacy dispatchers during migration)            |
| token cost                  | highest: adds a session on top of 18.1% | adds a session on top of 18.1%         | roughly today's single-dispatcher cost, larger context (§6) |
| latency owner → action      | relay + dispatcher wake                 | relay + dispatcher wake                | direct                                                      |
| can it act                  | only through dispatchers                | no: cannot dispatch, merge or reply    | yes: dispatcher rights                                      |
| failure blast radius        | a dispatcher crash stalls its crew only | same as A                              | the super agent down stalls merges, answers, dispatches     |
| migration cost              | new relay identity, new protocol        | protocol merge of overseer + chat      | launcher mode, protocol add-on, identity rule (section 10)  |
| fit with headless           | unchanged                               | unchanged                              | unchanged: one dispatcher-side caller of `crew sup`         |

### 2.5 Recommendation: C

Adopt C. A and B keep two layers of model sessions, add relay latency, and still send the owner to dispatcher panes for
approvals because bus text never carries owner authority; B's identity cannot dispatch at all. C gives the owner one
session that can act, at about the token cost of one dispatcher.

C's failure modes and their mitigations:

| failure mode                    | mitigation                                                                                                                                                                 |
| ------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| single conversational point     | workers keep running and the bus is durable; blocked workers wait about 2 h (`WORKER_PROTOCOL.md:300-301`); `--fresh` relaunch and `--relaunch` recover; down notifier SA5 |
| faster context growth           | handoff at every batch boundary, compaction, subagents for heavy reads (section 6)                                                                                         |
| authority concentrated          | owner-auth and policy rules unchanged; never allows a permission (3.5); Remote Control needs the owner's own claude.ai login (3.3)                                         |
| policy is per repo              | run `crew merge` from inside the PR's repo (fact above); `crew merge --repo <path>` is a convenience proposal (SA4)                                                        |
| no federated read view          | the `CREW_SUPER` sender rule (SA3, 7.3)                                                                                                                                    |
| the owner wants a repo isolated | per-repo dispatcher sessions stay an opt-in lane until SA6, and after it if the owner keeps them (decision 8)                                                              |

## 3. Interface seam (question 2)

### 3.1 The core

The core is the engine session plus its protocol (the dispatcher protocol with the `SUPER_AGENT` add-on), whose every
durable fact and action goes through `crew` or `dispatch`. That is the overseer's statelessness test
(`OVERSEER_PROTOCOL.md:17`) extended to the super agent, except the head-only items of section 5 (in-chat instructions,
pending decisions, triage reasoning), which the standing notes make durable. Interfaces attach to the engine session, not
to the crew: they carry the owner's words in and the agent's text out. Nothing an interface does writes the bus.

### 3.2 tmux pane

The interactive TUI in a tmux window, as dispatchers run today. Local: type in the pane. Remote: ssh into the host and
attach. On pi this is the only interface (3.3). The pane keeps the launcher's relaunch loop (`dispatcher.sh:1367-1532`),
so a `--fresh` handoff reuses the same pane.

### 3.3 Claude Code Remote Control

Remote Control mirrors one running claude session to claude.ai/code and the Claude app. What the docs state, and what
they do not:

| item                                                                                                                                                                    | status      | source                                                                                       |
| ----------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ----------- | -------------------------------------------------------------------------------------------- |
| three CLI starts: server mode `claude remote-control`, interactive `claude --remote-control "<name>"`, and `/remote-control` in a running session (carries its history) | can         | `rc#start-a-remote-control-session` ("Start a Remote Control session")                       |
| interactive mode: type locally while the session is also remote                                                                                                         | can         | `rc#start-a-remote-control-session` ("Start a Remote Control session")                       |
| send messages from terminal, browser and phone interchangeably; subagent and workflow progress synced                                                                   | can         | page introduction (`https://code.claude.com/docs/en/remote-control`)                         |
| stop a background subagent or workflow from the device                                                                                                                  | can         | `rc#connect-from-another-device` ("Connect from another device")                             |
| compaction progress and `/clear` mirrored to devices                                                                                                                    | can         | `rc#what-connected-devices-see` ("What connected devices see")                               |
| change model and effort from the device                                                                                                                                 | can         | `rc#what-connected-devices-see` ("What connected devices see")                               |
| `/compact`, `/clear`, `/context`, `/usage`, `/exit`, `/model`, `/effort`, `/rename` from mobile and web                                                                 | can         | `rc#limitations` ("Limitations")                                                             |
| `/plugin` and `/resume` are local-only                                                                                                                                  | cannot      | `rc#limitations` ("Limitations")                                                             |
| one remote session per interactive process outside server mode                                                                                                          | cannot      | `rc#limitations` ("Limitations")                                                             |
| closing the terminal or stopping the `claude` process takes the session offline; use tmux on a remote machine                                                           | cannot      | `rc#limitations` ("Limitations")                                                             |
| a session started with `--remote-control` comes back through `claude --continue` or `--resume`                                                                          | can         | `rc#resume-sessions-after-stopping-the-server` ("Resume sessions after stopping the server") |
| outbound HTTPS only, no inbound ports                                                                                                                                   | fact        | `rc#connection-and-security` ("Connection and security")                                     |
| transcript, messages and tool activity stored on Anthropic servers while connected                                                                                      | fact        | `rc#connection-and-security` ("Connection and security")                                     |
| claude.ai login required; API keys not supported; Pro, Max, Ultra, Team, Enterprise; not with Bedrock, Agent Platform, Foundry or a non-Anthropic `ANTHROPIC_BASE_URL`  | requirement | `rc#requirements` ("Requirements")                                                           |
| `remoteControlAtStartup` in user settings auto-connects every interactive session                                                                                       | caution     | `rc#enable-remote-control-for-all-sessions` ("Enable Remote Control for all sessions")       |
| push to the phone when a task finishes or Claude needs a decision; "Push when actions required" covers permission prompts and questions                                 | can         | `rc#mobile-push-notifications` ("Mobile push notifications")                                 |
| permission prompts and `AskUserQuestion` stay open until answered when forwarded                                                                                        | fact        | `rc#limitations` ("Limitations", "Forwarded dialogs expire")                                 |
| answering a permission dialog from the phone                                                                                                                            | unverified  | Inference from the two rows above; the page never says "approve" (SV1)                       |
| interrupting a running turn from the phone                                                                                                                              | unverified  | Inference: not stated; only stopping a background subagent is (SV1)                          |
| a `dispatcher --fresh` relaunch keeps the phone attached                                                                                                                | unverified  | Inference: a relaunch is a new process and a new conversation, so a new remote session (SV2) |
| use with `claude -p` stream-json (a host process)                                                                                                                       | unverified  | Inference: the page covers interactive and server modes only (SV6)                           |

Consequences for the design. The super agent starts as an interactive claude session. Remote Control comes from
`--remote-control "<sessionName>"`, which the launcher passes on the first launch when `superAgent.remoteControl` is on
and on every relaunch while Remote Control is active (SA1, section 6), or from `/remote-control` later; never through
`remoteControlAtStartup`, which would connect every claude worker too (Inference: the page says it auto-connects every
interactive session). The transcript-on-Anthropic-servers fact is an owner decision (decision 12). The interactive
session carries 18.3k more built-in tool schema than `-p` (`docs/dispatcher-context-floor.md:21-23`), a cost Remote
Control pays.

**Channels.** A channel is an MCP server that pushes events into a running session, optionally two-way, and events arrive
only while the session is open (`channels` page introduction). Channels are a research preview whose flag syntax may
change (`channels#research-preview`, "Research preview"). A channel that declares permission relay lets anyone who can
reply through it approve or deny tool use (`channels#security`, "Security"). Channels are not part of the recommendation:
the bus already delivers worker events, and a chat bridge with approve rights widens owner authority. A channel could
carry the down notice (decision 5), but only from a live session, which is the case where no notice is needed.

**pi.** Inference from the pi 1.7.0 docs listing (`cli.md`, `rpc.md`, `tmux.md`, `sessions.md` and others; no remote or
mobile page): pi has no Remote Control equivalent. pi is reached by ssh into its tmux pane.

### 3.4 A later front end

Two seams for a richer front end (web or native):

| seam                                                         | how                                                                                                                                                                                                                       | for                                                                                                   | against                                                                                                                                                                                                    |
| ------------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| (i) the bus                                                  | the front end posts owner messages to the super agent's inbox and reads its replies from the log                                                                                                                          | no new process; works on every engine                                                                 | bus `from` is self-asserted (`docs/headless-workers-redesign.md:881`, B8), so bus text can never carry owner authority (`DISPATCHER_PROTOCOL.claude.md:250`); the front end becomes a second-class channel |
| (ii) the engine's structured interface behind a host process | `crew super host` owns the engine child over claude stream-json or pi RPC (`pi:docs/rpc.md:1-10`) and exposes a control socket, the pattern of `crew sup`'s control surface (`docs/headless-workers-redesign.md:785-800`) | the owner's words enter as a user turn, as in the TUI; one socket for any front end; reuses P1's code | needs headless P1's control surface; the engine runs non-interactively, so, Inference (3.3, unverified last row), Remote Control is lost (SV6)                                                             |

Recommend (ii), in SA8 after headless P1-P3. Owner authority comes from the human's own words in the session; a host
process that hands the front end's text to the engine as a user turn keeps that, while bus text cannot. The tension:
Inference (3.3, unverified last row): Remote Control needs the interactive claude process, and (ii) drives it
non-interactively; SV6 checks it. Until the owner chooses (decision 3), SA8 is a separate launch mode, so the tmux plus
Remote Control path stays the default.

`send` on the super socket is authority-bearing, unlike headless P1's `send`, which any same-uid peer may call, the
child included, and which only labels a descendant's text with origin `child` (`docs/headless-workers-redesign.md:800`);
the refusing descendant check guards only the decision-changing verbs `respond` and `resume` (`:816-821`). The
headless design refuses bus content as user turns because bus text "could pass for owner authorization" (`:880-882`);
a worker's `send` would be the same hole. So SA8 gives `send` a fail-closed peer check like headless 3.7's: refuse a
peer it cannot place, the engine child and its descendants, and any peer anchored in a crew-stamped pane or carrying
`CREW_WORKER_ID` or `CREW_ROLE_ID` (the sender check's anchors, `crew/internal/sender/sender.go:1-12`, `:148-154`);
then require either a front-end credential the host process issued at launch or a peer with a controlling terminal,
as headless 3.8 requires for an allow (`docs/headless-workers-redesign.md:929-932`). `status`, `interrupt` and `stop` stay uid only: they report
or stop work. The limit is headless I8's: the credential and the terminal are what a same-uid client shows, so a
process that speaks the socket directly can forge them (`:1200`). The seam carries owner authority as far as the
TUI pane does (Inference: any same-uid process can type into that pane with `tmux send-keys`), no further.

### 3.5 Permission escalations and owner authority

Under headless, an allow is accepted only through a human path, the dash key or the CLI on a controlling terminal, and
the dispatcher never sends an allow (`docs/headless-workers-redesign.md:928-952`). The super agent inherits "never
allows": it relays an escalation to the owner, may deny it or answer a plain question, and never approves. From a phone
there is no human allow path today: Remote Control mirrors the super agent's own session, so at best the owner answers the
super agent's own permission prompts there (SV1), not a worker's. Decision 4 asks whether to build one.

## 4. Critics and reviewers as subagents

Facts. Critics already run in fresh contexts outside grid mode: the workflow on claude, codex and cursor, and pi's
`subagent` calls to the critic agents (`adapters/core/protocols/WORKER_PROTOCOL.md:337`). The code-review gate is a
blocking subagent batch for standard and deep (`:158`, `:167`). A role pane replaces the in-process path only when one
exists: a critic pane replaces the `spec-plan-critic` workflow, and the native review roster "always runs, grid or not";
a `reviewer` pane only adds a cross-engine second opinion (`adapters/core/protocols/WORKER_GRID.md:9-13`).

One exception at the pin: a deep task gets a role grid by default. Unless the dispatch passes `--plan provided`, `--grid`,
`--roles` or `--no-grid`, `dispatch` turns on a `spec-critic,plan-critic` grid for `tier = deep`
(`adapters/core/dispatch.sh:4620-4635`; help text "--no-grid No role grid (suppresses the deep critics default)",
`:54`; `DISPATCHER_PROTOCOL.claude.md:136`). So dispatching without `--roles` alone leaves deep workers with critic panes.

Proposal. The super agent's protocol dispatches with no `--grid` or `--roles` and adds `--no-grid` on every deep task
(SA1), so every worker runs its critics and reviewers as subagents; a role pane is an explicit opt-in, for example a
cross-engine reviewer pane on a risky change. This changes no `dispatch` default and no worker; per-repo dispatchers keep
the deep critics default. Effect on headless P4, "headless role panes" (`docs/headless-workers-redesign.md:1254`): once
deep dispatches default to no grid (the super agent's `--no-grid`, or a later flip of the `dispatch` default), panes are
opt-in and P4 can shrink to the opt-in grid only (decision 10).

The super agent's own subagents. It writes no code, so it runs no critic gate of its own. On claude it uses the Agent tool
for heavy reads (Explore), as the dispatcher can today. On pi the dispatcher launch loads no subagent extension
(`adapters/core/dispatcher.sh:1487-1515`: `--append-system-prompt`, `--skill`, and a catalog MCP extension only), while
workers load it (`adapters/core/dispatch.sh:6776-6783`, `adapters/core/dispatch-resume.sh:1406`). SA2 adds `-e` with
the subagent extension to the pi launch.

## 5. State and memory (question 3)

### 5.1 What survives a restart

| item                                                      | where it lives                                                                                           | survives restart | rebuilt by                                                         |
| --------------------------------------------------------- | -------------------------------------------------------------------------------------------------------- | ---------------- | ------------------------------------------------------------------ |
| roster, worker states                                     | the crew's `events.jsonl` (`crew/internal/bus/layout2.go:24-26`, `resolve.go:63`)                        | yes              | `crew roster`                                                      |
| inbox (worker questions)                                  | the crew log                                                                                             | yes              | `crew inbox dispatcher:<id>` (`DISPATCHER_PROTOCOL.claude.md:247`) |
| holds                                                     | `hold:<crew>` rows (`crew/internal/hold/hold.go:1-8`)                                                    | yes              | `crew hold list`                                                   |
| dispatch queue                                            | `queue:<crew>` rows (`crew/internal/queue/queue.go:1-5`)                                                 | yes              | the roster                                                         |
| crew meta                                                 | `meta.json` (`crew/internal/bus/meta.go:12-22`)                                                          | yes              | read on launch                                                     |
| crew cursor                                               | `crews/<id>/cursor`, self-seeded by `crew watch` (`crew/internal/watch/watch.go:159-166`)                | yes              | the lane                                                           |
| overseer lane cursors                                     | outside the crew cursor, so they never steal a dispatcher's wakes (`crew/internal/lane/lane.go:140-151`) | yes              | the overseer lane                                                  |
| standing policy                                           | per repo under `crew/policy/<sha256>` (`crew/internal/policy/policy.go:118-133`)                         | yes              | `crew policy list`                                                 |
| handoff note                                              | crew dir, written by `--fresh` (`dispatcher.sh:282-290`)                                                 | yes, one-shot    | the handoff prompt (`:1250`)                                       |
| in-chat instructions, pending decisions, triage reasoning | the session's head only (`docs/context-budget.md:450-452`)                                               | no               | nothing today unless a handoff note carries them                   |

### 5.2 Options compared

| option                           | what it keeps                                                            | crash loses                           | statelessness                                                                    |
| -------------------------------- | ------------------------------------------------------------------------ | ------------------------------------- | -------------------------------------------------------------------------------- |
| rebuild-only (overseer style)    | nothing; re-derive from `crew fleet status` and the log                  | head-only items; re-reads the stream  | holds                                                                            |
| persisted cursor                 | the crew cursor, which a dispatcher already has (5.1)                    | head-only items                       | holds; Q11's recommendation (`.github:ecosystem/ownership-map.md:1364@14181691`) |
| memory store (hookyard `priors`) | cross-session facts (`.github:ecosystem/ownership-map.md:1298@14181691`) | nothing the fleet needs, if read-only | breaks if fleet state moves into it                                              |

### 5.3 Recommendation

Rebuild from the bus plus the existing cursors, and promote the handoff note to a durable `standing-notes.md` in the crew
store, rewritten with `crew notes set` at every quiet point (the same points as a handoff, `DISPATCHER_PROTOCOL.claude.md:258`)
and read on every start like the note (`:277-282`). A crash then loses at most one quiet interval of head-only items. The
notes keep the note's rule: data the previous session wrote, never authorization (`:280`). Memory (`priors`, `deja`)
stays read-only and advisory: it may inform judgment, never hold a fact the fleet's correctness needs.

### 5.4 Fleet correctness without the agent

| keeps working                                                                            | waits                                                                                                        |
| ---------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------ |
| workers run to `pr_open` or `done`; CI runs                                              | merges (need the agent and an approval or policy)                                                            |
| a blocked worker's await budget, about 2 h, then `failed` (`WORKER_PROTOCOL.md:300-301`) | answers to worker questions                                                                                  |
| reap timer (`nix/hm-module.nix:1113-1135`); stall-watch                                  | new dispatches and matured holds (a hold waits for a session to resume it, `crew/internal/hold/hold.go:1-2`) |
| fleet queue order (computed, 1.2)                                                        | reports to the owner                                                                                         |

The gap: nothing tells the owner the super agent is down. Remote Control's push needs a live session (3.3), so it cannot
report its own death. Proposal SA5: a user timer `dispatcher-super-watch` checks the super agent's registration and pid
(the record `crew register` keeps) and, when the process is gone with live workers or a `blocked` row waiting, sends a
notice on a channel the owner picks (decision 5).

## 6. Context growth (question 4)

Measured base. The dispatcher median context is 107k at turn 1, 212k at turn 100 and 307k at turn 200, with a 704k
peak; 645 of 911 notification wakes were idle and their turns are 33.9% of dispatcher integral
(`docs/context-budget.md:424-441`). The floor was 125.7k interactive, of which the protocol was 63.1k, and a launch
profile cuts 23.0k (`docs/dispatcher-context-floor.md:15-29`); the claude launch applies that profile today
(`adapters/core/dispatcher.sh:1395-1434`). Those figures were measured before the per-engine protocol split, against a
171,457-byte `DISPATCHER_PROTOCOL.md` (`docs/dispatcher-context-floor.md:18-20`). Estimated at the pin: the claude launch
reads `DISPATCHER_PROTOCOL.claude.md`, 66,994 bytes (`wc -c` at the pin), about 24.6k tokens at the floor doc's 2.72
bytes per token (`docs/dispatcher-context-floor.md:221`), so the protocol share of today's floor is well under 63.1k. A
restart every 100 turns saves 41.0% at R = 10k (`docs/context-budget.md:443-448`).

Estimated: a super agent covering k crews' traffic wakes about k times as often as one dispatcher, so it reaches a given
turn count k times sooner. Method: wakes are per worker event, and one lane covers all repos
(`DISPATCHER_PROTOCOL.claude.md:157`); with k = 2-3 active crews, turn 200 (307k median) arrives in a third to a half of
today's wall time. The protocol add-on adds an estimated 3k-6k to the floor (8-16 KB at the floor doc's 2.72 bytes per
token, `docs/dispatcher-context-floor.md:221`, or roughly 40-70 lines of the 222-byte average line of the 302-line,
66,994-byte `DISPATCHER_PROTOCOL.claude.md`, measured with `wc -lc` at the pin).

| lever                     | claude                                                                                                       | pi                                                                                                                                                         |
| ------------------------- | ------------------------------------------------------------------------------------------------------------ | ---------------------------------------------------------------------------------------------------------------------------------------------------------- |
| fresh handoff             | `dispatcher --fresh` at a batch boundary or under context pressure (`DISPATCHER_PROTOCOL.claude.md:254-282`) | same (`dispatcher.sh:232-247`)                                                                                                                             |
| compaction                | `autoCompact` 300000 by default (`adapters/core/defaults.json:412-413`)                                      | threshold auto-compaction, `contextTokens > contextWindow - reserveTokens` (`pi:docs/compaction.md:27-35`); `--autocompact` ignored (`dispatcher.sh:1495`) |
| compaction warning        | the `PreCompact` hook (`adapters/claude-code/plugin/hooks/hooks.json:118-126`)                               | hookyard advisory on the first tool result after compaction (`DISPATCHER_PROTOCOL.claude.md:258`)                                                          |
| subagents for heavy reads | Agent tool (Explore)                                                                                         | none until SA2 loads the subagent extension                                                                                                                |
| idle-wake filtering       | lane wake rules (`DISPATCHER_PROTOCOL.claude.md:209`)                                                        | same park rules                                                                                                                                            |
| launch profile            | in force (`dispatcher.sh:1395-1434`)                                                                         | no claude tool schema; n/a                                                                                                                                 |
| standing notes            | SA4: the handoff note is already written, so a handoff costs one turn                                        | same                                                                                                                                                       |

Remote Control and relaunch. Compaction keeps the process and the remote session; devices see it (3.3). A `--fresh`
relaunch ends the process, which takes the remote session offline (`rc#limitations`, "Limitations"). So the launcher passes
`--remote-control "<sessionName>"` on a relaunch whenever Remote Control was active, with the same name so the phone's
session list shows one entry name (`rc#connect-from-another-device`, "Connect from another device", title order).
"Active" is a marker, `remote-control.on` in the crew dir: the launcher writes it when `superAgent.remoteControl` is on;
when the owner turns Remote Control on with `/remote-control` (decision 12's on-demand default) or off, the protocol has
the super agent write or remove it at the owner's word, since Inference: the Remote Control page names no signal a
launcher or hook could read to detect an on-demand session. The relaunch loop re-passes `--remote-control` while the
marker exists, so a batch-boundary `--fresh` while the owner is away keeps the phone's session instead of dropping it
silently (SA5 would not notice: the process is alive). A missed marker (the owner never said) still drops it; SV2 checks
both paths. Whether the phone follows to the new session without the owner picking it is unverified (SV2); SA1 ships with
SV2 as its gate.

## 7. Multi-repo and multi-host (question 5)

### 7.1 Multi-repo

One layout-2 crew spans repos (2.3). Workers are dispatched with `cd <repo> && dispatch …`; their events land on the one
crew log. Policy and standing approvals are per repo (2.3), so the super agent runs `cd <repo> && crew merge <N>
--policy <name> --crew <id>`; `crew merge --repo <path>` (SA4) would do the `cd` for it and is a convenience only. A
standing approval the owner gives in chat names its repo, and the standing notes record it per repo. The launch runs
outside any repo, as the overseer does; the claude launch pre-trusts the cwd only inside a repo
(`adapters/core/dispatcher.sh:1439-1441`, through `_claude_pretrust`, which stamps `hasTrustDialogAccepted` in
`~/.claude.json`, `adapters/core/launcher-common.sh:1257-1266`). So SA1 pre-trusts the launch folder (the folder holding
the repos, not `$HOME`) and refuses `$HOME` as the launch cwd. Inference, from strings in the installed Claude Code
binary, not its published docs: the home folder's trust is never recorded, and its dialog's answer holds for one session
only, so a stamp would not hold and a `--fresh` relaunch from `~` would stop on the trust dialog unattended.

### 7.2 Remote workers

`dispatch --host NAME` runs a worker on another host, followed from here (`adapters/core/dispatch.sh:68-73`). Only a
streaming lane's relay follows it; a `crew watch` park sees no remote events, so park-lane dispatchers (cursor, codex)
never dispatch `--host` (`DISPATCHER_PROTOCOL.claude.md:161`). The claude super agent's Monitor lane follows remote workers
today; the pi super agent gets the same since SA2 landed (section 8).

### 7.3 Fleet read view and the identity rule

The super agent posts as `dispatcher:<crew>` (it is that crew's dispatcher). Federation of `crew fleet status` needs
`CREW_OVERSEER` and an `overseer:<host>` sender check (`crew/internal/fleet/status.go:317-332`), and a session marked
`CREW_OVERSEER` cannot dispatch (`adapters/core/dispatch.sh:131-140`) and posts as nothing but `overseer:<host>`
(`crew/internal/sender/sender.go:9-12`). No existing identity both dispatches and federates. Proposal SA3: a Go sender rule
for a session marked `CREW_SUPER=<this host>`, with no worker or role id, that is outside every crew pane or in the super
agent's own pane stamped `@crew_role super`. That is the overseer's shape: its env half asks for the marker and no worker
or role id (`crew/internal/sender/sender.go:161-176`) and its pane half for a caller outside every crew pane, refusing
only a stamped pane of another role (`sender.go:199-203`), never requiring a stamp. The pane half cannot require the
stamp: `spawnDaemon` starts the fleet-stream daemon with `Setsid: true`
(`crew/internal/stream/overseer_follow.go:381`), so the daemon has no parent in the super agent's pane and passes only as
a caller outside every crew pane. That is what lets the detached daemon federate.

| check                          | today                         | with SA3                                                                                                           |
| ------------------------------ | ----------------------------- | ------------------------------------------------------------------------------------------------------------------ |
| post as `dispatcher:<crew>`    | dispatcher session only       | unchanged; the super agent is that session                                                                         |
| `crew fleet status` federation | overseer session only         | also a session marked `CREW_SUPER=<this host>`, no worker or role id, outside every crew pane or in the super pane |
| `crew fleet prio`              | overseer session only         | also the `CREW_SUPER` session, still on the human's word                                                           |
| post as `overseer:<host>`      | overseer session only         | unchanged; `CREW_SUPER` never posts as it                                                                          |
| `dispatch`                     | refused under `CREW_OVERSEER` | unchanged; `CREW_SUPER` and `CREW_OVERSEER` together are refused at launch                                         |

The rule stays a tripwire, not authentication (1.4). It widens read access and one queue knob; it grants no write the
dispatcher lacks.

### 7.4 Hosts and migration

One super agent per owner, on a home host chosen at launch (`superAgent.homeHost`); remote work goes through
`dispatch --host`. The alternative, one per host, is decision 2. During migration, legacy dispatchers on other hosts
coexist: the super agent reads them through federation (SA3) but cannot steer them, since `crew overseer msg` posts as
`overseer:<host>`; the owner steers them in their own panes over ssh, or keeps that host's overseer until SA6. Peers
(`crew/internal/peer/peer.go:1-11`) are unchanged.

## 8. Engine parity (question 6)

| row                          | claude                                                                                                            | pi                                                                                                                                                                             |
| ---------------------------- | ----------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| launch and protocol          | `--append-system-prompt-file` (`dispatcher.sh:1382`); promotion also possible (`DISPATCHER_PROTOCOL.claude.md:7`) | `--append-system-prompt`, launcher-only (`dispatcher.sh:1496-1500`; `DISPATCHER_PROTOCOL.pi.md:8`)                                                                             |
| bus lane                     | plugin Monitor runs `crew stream` in the background (`DISPATCHER_PROTOCOL.claude.md:165`)                         | `crew-lane` extension runs `crew stream` and pushes each line as a message; no park (SA2)                                                                                      |
| remote workers (`--host`)    | yes, streaming relay                                                                                              | yes since SA2: the extension's stream follows it                                                                                                                               |
| human interfaces             | tmux, Remote Control, mobile push (3.3)                                                                           | tmux over ssh only (Inference, 3.3)                                                                                                                                            |
| subagents                    | in-process Agent tool                                                                                             | subagent extension child processes, loaded in workers only (section 4); SA2 landed in the PR (SV3's live evidence is recorded there, not here): the dispatcher launch loads it |
| compaction and handoff hooks | `PreCompact` hook; `SessionStart` digest (`DISPATCHER_PROTOCOL.claude.md:103`)                                    | hookyard advisory (`:258`); `--autocompact` ignored (`dispatcher.sh:1495`)                                                                                                     |
| permission posture           | launch profile with disallowed tools (`dispatcher.sh:1434`), plugin layer settings                                | `--no-approve` drops project-local resources (`dispatcher.sh:1491-1493`)                                                                                                       |

**Proposal: the pi crew-lane extension (SA2).** `adapters/pi/extensions/crew-lane/` runs `crew stream --crew <id>` in the
background and, on each batch, calls `pi.sendMessage({ customType: "crew-lane", content, display: true }, { triggerTurn:
true, deliverAs: "followUp" })`. pi documents that `triggerTurn: true` starts a turn when the agent is idle, and that
`followUp` waits until the agent has no more tool calls (`pi:docs/extensions.md:1643-1648`). That gives pi a streaming
lane: the owner's typed input is no longer queued behind a 270 s park, and `--host` workers become followable. Inference:
the extension can hold a child process for the session's life; pi's extension docs show long-lived extension state but the
stream child was not run. Gate SV3 runs it: a worker event wakes an idle pi session, and typed input interleaves.

## 9. Ordering against headless P1-P5 (question 7)

Phase table: `docs/headless-workers-redesign.md:1251-1257`.

**Ships before headless.** None of these touch a worker's lane; they work with pane-lane workers now and headless workers
later, since the super agent talks to workers only through `crew` and the bus.

- SA1 launch mode, `SUPER_AGENT` protocol add-on, cross-repo crew, overseer absorption with the fleet-lane arm, Remote
  Control flag on every relaunch while the marker is set, no `--grid`/`--roles` and `--no-grid` on deep tasks (workers
  then run critics as subagents without panes, section 4).
- SA2 pi crew-lane extension and the subagent extension in the pi launch.
- SA3 the `CREW_SUPER` identity rule.
- SA4 standing notes and `crew merge --repo`.
- SA5 down notifier.
- SA6 soak and default flip, as far as the overseer session and per-repo dispatchers go.

**Waits for headless.**

| item                                                                           | waits on                                                       |
| ------------------------------------------------------------------------------ | -------------------------------------------------------------- |
| SA7: the super agent answers `crew sup` escalations (relay, deny, never allow) | P2 (opt-in headless lane, `crew sup respond`; `:1252`)         |
| remote headless workers followed by the super agent                            | P3 (`:1253`)                                                   |
| headless role panes, or P4 reduced to the opt-in grid only                     | P4 (`:1254`); decision 10                                      |
| headless as the default worker lane under the super agent                      | P5 (`:1255`)                                                   |
| deleting pane typing (nudge) from the super agent's protocol                   | P7 (`:1257`)                                                   |
| SA8: the super agent behind a host process for a later front end               | P1's control surface and code (`:1251`), with P3 for take-over |

## 10. Phased plan (question 8)

Each phase merges and reverts alone, and each has an off switch until SA6's default flip. Sizes are changed lines
(insertions plus deletions, tests included), Estimated by comparison with the reference PRs measured in
`docs/headless-workers-redesign.md:1235-1242` (#1804 a default flip plus protocol text, +579 / -83; #1777 one delivery
path across Go, shell and protocol, +819 / -70; #1848 one more session record, +133 / -18; #1776 a new store behind an
opt-in setting, +5,264 / -264).

| id  | goal                                         | changes by area                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                       | depends on                 | off switch / revert                                       | tier                                       | size (est.)                                 |
| --- | -------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | -------------------------- | --------------------------------------------------------- | ------------------------------------------ | ------------------------------------------- |
| SA1 | launch mode and protocol                     | Shell: `dispatcher --super` (claude and pi; outside a repo; layout-2 crew; exports `CREW_SUPER`; pre-trusts the launch folder holding the repos and refuses `$HOME` as the cwd (7.1); passes `--remote-control "<sessionName>"` on the first launch when `superAgent.remoteControl` is on, and in the relaunch loop while the `remote-control.on` marker is set (section 6)). Protocol: `SUPER_AGENT.md` and variants (reporting duties from the overseer, arming `crew fleet stream --overseer --follow` as a second Monitor lane unless a legacy overseer runs on the host (2.3), writing and removing the Remote Control marker at the owner's word, cross-repo dispatch and merge from the PR's repo, no `--grid`/`--roles` and `--no-grid` on deep tasks (section 4), never allow). Tests: bats for the launcher. Gates SV1, SV2 | none                       | do not pass `--super`; revert                             | standard                                   | 600-1,200: #1804's shape plus launcher arms |
| SA2 | pi parity (landed; SV3 in the PR)            | TS: `adapters/pi/extensions/crew-lane/` (stream child, plus a `crew fleet stream --overseer --follow` child (2.3), `pi.sendMessage` with `triggerTurn`). Shell: `-e` for the crew-lane and subagent extensions in the pi dispatcher launch. Protocol: the pi variant drops the park and allows `--host`. Gate SV3                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                     | SA1                        | revert the PR (the pi render's park lane returns with it) | standard                                   | 500-1,200: #1777's scale, one delivery path |
| SA3 | federated reads for the super agent          | Go: the `CREW_SUPER` sender rule (7.3) in `crew/internal/sender`, `crew/internal/fleet/status.go` (including the fleet lane's status read, 2.3) and `prio.go`; trust-table tests. Gate SV4                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                            | SA1                        | unset `CREW_SUPER`; revert                                | standard (security-adjacent: claude)       | 300-700: a sender rule and its table tests  |
| SA4 | durable standing notes and merge convenience | Go: `crew notes set` and `crew notes show` writing `standing-notes.md` mode 0600; `crew merge --repo <path>`. Protocol: rewrite notes at quiet points, read on start                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                  | SA1                        | protocol stops calling it; revert                         | standard                                   | 300-700: #1848's scale twice                |
| SA5 | optional: down notifier                      | Nix: user timer `dispatcher-super-watch`. Go or shell: the check (registration, pid, live workers, `blocked` rows) and the notice on the channel decision 5 picks                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                     | SA1; decision 5            | disable the timer                                         | standard                                   | 200-600                                     |
| SA6 | soak, then defaults                          | Soak: SV1-SV4 passed and 10-20 batches of daily use without a lost worker answer or a missed merge (Estimated criterion). Flip: the docs and `dispatcher` help name `--super` as the default entry; the overseer session and per-repo dispatchers become opt-in (decisions 7, 8)                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                      | SA1-SA4                    | flip the docs back; both lanes still work                 | trivial in code; the soak is calendar time | 150-600: #1804's flip shape                 |
| SA7 | answer headless escalations                  | Protocol: `crew sup show` and `crew sup respond` with deny or answer only, relay every allow to the owner (3.5)                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                       | headless P2                | revert the protocol text                                  | standard                                   | 200-500                                     |
| SA8 | super agent behind a host process            | Go: `crew super host` owning the engine child over stream-json or pi RPC, socket `$XDG_RUNTIME_DIR/crew/super/<crew>.sock` with `status`, `send`, `interrupt`, `stop`, reusing P1's control-surface code with a fail-closed peer check and a front-end credential or controlling terminal on `send` (3.4). Shell: `dispatcher --super --host-process`. Gates SV5, SV6                                                                                                                                                                                                                                                                                                                                                                                                                                                                 | headless P1-P3; decision 3 | do not pass the flag; the TUI lane stays                  | deep                                       | 2,000-4,000: between #1777 and #1776        |

Verification gates:

| gate | checks                                                                                                                                                                                                                      | phase |
| ---- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ----- |
| SV1  | from the phone: answer the super agent's own permission prompt and `AskUserQuestion`; interrupt a running turn                                                                                                              | SA1   |
| SV2  | after `dispatcher --fresh`, the phone reaches the new session by its name, with the setting on and with an on-demand `/remote-control` plus the marker; push arrives for a decision                                         | SA1   |
| SV3  | pi crew-lane: an idle pi session wakes on a worker event; typed input interleaves; a `--host` worker is followed                                                                                                            | SA2   |
| SV4  | `CREW_SUPER` federates, and so does a detached `crew fleet stream --overseer --daemon` started under `CREW_SUPER`; a worker or role with `CREW_SUPER` set is refused; `CREW_SUPER` with `CREW_OVERSEER` still refused (SA1) | SA3   |
| SV5  | a front end's `send` arrives as a user turn; a bus message claiming approval changes nothing; a `send` from a worker (a descendant of the engine child, a crew-stamped pane, or `CREW_WORKER_ID` set) is refused            | SA8   |
| SV6  | whether Remote Control works with a host-process (stream-json) session                                                                                                                                                      | SA8   |

## 11. Open decisions for the owner

**Decided 2026-11-30:** the owner accepted all twelve recommendations below as written.

1. **Topology.** Options: A front both, B absorb the overseer, C absorb the dispatchers. Recommendation: C. Why: one
   session that can act, one model session instead of two layers, and approvals in the one place the owner talks
   (section 2).
2. **One super agent per owner, or one per host.** Options: one on a home host, remote work via `dispatch --host`; one
   per host. Recommendation: one per owner. Why: one conversation is the point of the direction; `--host` already
   follows remote workers on a streaming lane, and SA3 gives the cross-host read view.
3. **Remote Control or the host-process seam for a later front end.** Options: stay interactive with Remote Control;
   move to `crew super host` (SA8) and, Inference (3.3, unverified row; SV6), lose Remote Control; offer both as launch
   modes. Recommendation: both, interactive by default. Why: Remote Control works now; the host process needs headless
   P1-P3 and is the seam where a front end's words can carry owner authority, as far as the TUI pane's do and only behind
   the peer-checked `send` of 3.4 (same-uid limit included).
4. **A phone-side allow path for worker escalations.** Options: none (the owner goes to a terminal or dash); a
   confirmation flow on the phone built into SA8's front end; relay through Remote Control's own permission prompt.
   Recommendation: none now; revisit with SA8. Why: today's allow path is a controlling terminal by design
   (`docs/headless-workers-redesign.md:928-935`), and a chat-shaped approval is the shape the design keeps out.
5. **Down notification channel.** Options: none; Remote Control push from a separate watcher session; a push service
   such as ntfy from the SA5 timer; email; a Channels plugin. Recommendation: the SA5 timer with a plain push service.
   Why: Remote Control push and Channels need a live claude session, which is what is down (3.3).
6. **Memory wiring.** Options: none; `priors` and `deja` read-only and advisory; the super agent writes `priors`.
   Recommendation: read-only and advisory. Why: it helps judgment without moving fleet state out of the bus (5.3; Q11's
   recommendation, `.github:ecosystem/ownership-map.md:1364@14181691`).
7. **Retire the overseer protocol or keep it.** Options: delete after SA6; keep as an opt-in for hosts without a super
   agent. Recommendation: keep as opt-in through SA6, then decide on use. Why: hosts with legacy dispatchers still
   benefit (7.4); the deterministic layer it relies on stays either way.
8. **Per-repo dispatcher sessions after the soak.** Options: keep as an opt-in lane; delete. Recommendation: keep as
   opt-in. Why: the super agent is a dispatcher with an add-on, so the per-repo lane costs almost nothing to keep, and it
   isolates a noisy repo.
9. **Policy scope across repos.** Options: per repo, as today, merging from the PR's repo; a crew-wide policy record.
   Recommendation: per repo. Why: a policy is an approval for one repo's merges; crew-wide would let one approval reach
   repos the owner did not name (2.3). Records stay per repo, but one owner action activates proposals in several
   repos: `crew policy accept --repo <a> --repo <b> <id>...` (`docs/policy-accept-across-repos.md`).
10. **Effect on headless P4.** Options: P4 as planned; P4 reduced to the explicit opt-in grid. Recommendation: reduce P4
    to the opt-in path once deep dispatches default to no grid (the super agent's `--no-grid`, SA1, or a flip of the
    `dispatch` default, `adapters/core/dispatch.sh:4620-4635`). Why: with no grid by default, workers run critics and
    reviewers as subagents, and role panes are rare (section 4; `docs/headless-workers-redesign.md:1254`); while deep
    tasks keep the critics default, P4 cannot shrink.
11. **Default engine and model for the super agent.** Options: claude opus high (the dispatcher default,
    `adapters/core/defaults.json:413`); claude sonnet; pi. Recommendation: claude opus high. Why: it is the only engine
    with Remote Control and a streaming lane today; pi becomes equal on lanes after SA2 but stays tmux-only.
12. **Transcript on Anthropic servers while Remote Control is connected.** Options: accept; enable Remote Control only
    on demand with `/remote-control`; never. Recommendation: on demand by default (`superAgent.remoteControl` off), on
    when the owner leaves the desk; the owner tells the super agent, which sets the `remote-control.on` marker so every
    relaunch re-passes `--remote-control` until the owner turns it off (section 6). Why: the transcript holds worker
    details and quoted owner instructions (`rc#connection-and-security`, "Connection and security"); without the marker a
    batch-boundary `--fresh` while the owner is away would drop the phone silently.
