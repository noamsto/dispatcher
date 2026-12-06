# Accepting standing-policy proposals across repos

A standing policy is the repo owner's own words for an unattended dispatcher. Any session may propose one with
`crew policy propose`; only the owner activates it, from their own terminal, with `crew policy accept` (#1927).
Before this change accept took one proposal id and resolved it only in the cwd checkout's repo, so a super agent
spanning N repos (`docs/super-agent-design.md`) handed the owner N commands, each needing a `cd`, even after the owner
had said yes in the session.

## Chosen channel: one accept from the owner's terminal, many proposals

```text
crew policy accept [--repo PATH]... <id> [<id>...]
```

- The requested repo set is each `--repo PATH` resolved to its git common dir (worktrees of one repo count once), in
  the order given. Without `--repo` it is the cwd's repo, and one id without `--repo` behaves and prints exactly as
  before. With `--repo` the command also runs outside any repo, such as the super agent's launch folder.
- Each id is looked up only in the requested repos. Ids are explicit: there is no `--all-pending`.
- Every proposal is shown verbatim, grouped by repo, with the policy it replaces, followed by one prompt:
  `Activate N standing policies in M repos? Type yes to confirm:`.
- Each stored record keeps `channel: "accept"` and its own `proposal` id, so its provenance line reads
  `… via crew policy accept of proposal <id>`.

So N repos' pending proposals need one owner action: one command, read, one `yes`.

## Rejected channel: the engine's structured-question UI

The candidate was an in-session question (Claude Code's AskUserQuestion, or an equivalent), on the argument that an
agent cannot answer its own question. It is rejected because nothing binds the answer to the activation:

- The answer is a tool result in the agent's context, and the agent then runs the activation command itself. For that
  command to work from the agent's shell, the owner gate (no crew env markers, a terminal on stdin, not a crew pane)
  has to be dropped for it. Anything the agent's shell may run, a prompt-injected agent may run without asking, or
  after inventing the answer.
- `crew` has nothing it could verify. The interactive transcript is a file written by the same uid as the agent. In
  headless mode the question is answered through `crew sup respond`, which the dispatcher agent drives itself.
  Claude Code's permission prompt and auto-mode classifier are not the owner either.
- It exists on one engine only; codex, pi, cursor and agy have no question channel the supervisor could bind to.

## Why no `--all-pending`

Accepting every pending proposal in a set of repos would activate proposals the owner was never shown by id in the
session, including one a worker proposed between the owner's yes and the command. Naming ids keeps the set the owner
confirms equal to the set the session discussed, and the prompt still shows each one verbatim.

## Trust argument: an agent cannot self-accept

As in #1927, the write path is a tripwire, not authentication: every session runs as the same uid.

- `OwnerRefusal` runs first, before any `--repo` path is resolved or any proposal is read: a crew env marker
  (`CREW_WORKER_ID`, `CREW_ROLE_ID`, `CREW_OVERSEER`, `CREW_ID`, `DISPATCHER_LAUNCHER_PID`, `DISPATCHER_HANDOFF_DIR`),
  no terminal on stdin (an agent's shell tool, Claude Code's `!` prefix) or a stamped crew pane refuses the call.
  This is why `--repo` resolution sits inside `crew/internal/policy`, behind the gate, rather than in the CLI layer.
- The owner types `yes` on that terminal after seeing every proposal verbatim. Each record stores the text read once
  before the prompt, so a proposal file swapped while the owner reads cannot change what is stored.
- Batching changes only how many named, displayed proposals one `yes` covers. It adds no path around the gate.
- The channel value stays `accept`. The batch form is the same owner channel, and `policy.Load` refuses unknown
  channel values and unknown fields, so a new value or field would make every older `crew` refuse the record.

## Failure behaviour

All-or-nothing up to and through the confirmation. Any of these activates nothing in any repo and leaves every
proposal pending:

- the owner gate refuses;
- an id is named twice or is not 32 lowercase hex;
- a `--repo` path is not in a git repo;
- an id has no proposal in the requested repos (including a proposal for a repo outside the set);
- a proposal is expired, tampered with or unreadable;
- two proposals would set the same policy in one repo;
- the owner answers anything but `yes`;
- a proposal expires while the owner reads;
- the provenance stamp (user, host) cannot be read.

The writes themselves land in separate per-repo dirs, so they cannot be made atomic. If a write fails after the
`yes`, accept stops at that proposal. The records already written stay in force, and their proposals are removed.
The failed proposal and the ones after it in the displayed order (grouped by repo, in `--repo` order) stay pending.
Accept prints `activated <ids>; not activated, still pending: <ids> — <error>` and exits 1. It rolls nothing back;
the owner can re-run accept for the pending ids.
