# Dispatcher harness

`crew`, `dispatch` and `dispatcher` are on your PATH.

- `dispatcher` promotes a session into an orchestrator: it judges each task into
  tier + engine + model + effort, scaffolds one worker per task via `dispatch`,
  and watches the `crew` bus. A dispatcher never implements, gates, or opens PRs.
- A dispatched worker reads `WORKER_PROTOCOL.md` and runs its task end-to-end.
  `dispatch` passes that path to the worker on the command line, so a worker
  never has to resolve it. To read it yourself, use
  `$DISPATCHER_PROTOCOL_DIR/WORKER_PROTOCOL.md` when that variable is set.
- `agy` workers run the plan-critic and the code-review gate like any other
  engine, and delegate execute subagents per `WORKER_PROTOCOL.md` rule 1:
  `invoke_subagent` (`TypeName: "self"`, `Model: "flash"` for judgment steps,
  `Model: "flash_lite"` for named-edit steps, `Model: "pro"` / `"inherit"` for
  high-risk steps). Critics and read-only reviewers spawn via `invoke_subagent`
  (`TypeName: "research"`, `Model: "pro"`) carrying the shipped role body from
  `$DISPATCHER_CRITICS_DIR` / `$DISPATCHER_REVIEWERS_DIR` (falling back to the
  plugin-local `critics/` / `reviewers/` dirs). Emit a real
  `plan_critic_first_pass` verdict alongside `review_high` and `review_mode`.
- The review gate resolves the roster with `reviewer-roster` (repo-local
  `.dispatcher/reviewers` at base plus harness `aliases:`) and inlines each
  `brief`.

Run `crew` with no arguments for the full subcommand surface.
