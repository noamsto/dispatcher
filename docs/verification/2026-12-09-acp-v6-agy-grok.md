# V6 wire checks: `agy acp` and `grok agent stdio` (2026-12-09)

Phase 3.5 of headless workers (#2104) adds a shared ACP v1 client to `crew sup`. This note is the hand-driven check of
both first-party ACP binaries that the client was built against. A Python driver spawned each binary in a throwaway
directory, sent newline-delimited JSON-RPC 2.0 on stdin, logged every frame, and answered `session/request_permission` with
the `reject_once` option. The trimmed transcripts are in [`acp-v6/`](acp-v6/): one JSON object per line, `dir` is `out`
(client to agent) or `in`, scratch paths are rewritten to `/work/…`, `/outside/…` and `/scratch/…` (`file://` links in agent text use `/scratch/` as the common parent of the work and outside dirs), grok's hostname and agent id are replaced by `<host>` and `<agent-id>`, thought chunks,
`usage_update` and grok's `_x.ai/*` notifications are dropped, and runs of `agent_message_chunk` are merged into one frame.

Binaries: `agy` 1.5.25 (`agy acp --stdio --disable-telemetry --process-per-session`) and `grok` 2.0.15 unified
(`grok agent --no-leader stdio`). The client advertised `fs.readTextFile: false`, `fs.writeTextFile: false` and
`terminal: false`.

## Verdict

Both binaries speak ACP v1 as claimed. Every method the client needs answered as the specification describes.

**Neither binary routes every tool through `session/request_permission`.** That is the finding that shapes the adapters, and both are refused at `crew sup` start:

- **agy never asks before a file edit.** In mode `default`, the strictest it offers, `write_file` and `edit_file` ran
  without a permission request, inside the session cwd and outside it: agy wrote `/outside/…/escaped.txt`
  ([`agy-escape.jsonl`](acp-v6/agy-escape.jsonl)). Passing `agy --settings '{"allowNonWorkspaceAccess":false}' acp` changed
  nothing ([`agy-escape-settings.jsonl`](acp-v6/agy-escape-settings.jsonl)). Only `run_command` asks. `crew sup`'s policy
  therefore cannot gate agy writes, so the agy adapter is registered but `crew sup` refuses to start it.
- **grok asks for nothing unless auto mode is switched off.** With no override, grok seeds auto permission mode from
  `~/.claude/settings.json` `defaultMode: "auto"` (its log says `auto permission mode seeded from Claude defaultMode`), and the
  echo, the read and the write all ran unasked ([`grok-basic-auto.jsonl`](acp-v6/grok-basic-auto.jsonl)). `--permission-mode
default` did not prevent the seeding. With `GROK_AUTO_PERMISSION_MODE=false` in the child environment the session stays in
  ask mode and every edit asks ([`grok-ask-mode.jsonl`](acp-v6/grok-ask-mode.jsonl),
  [`grok-escape.jsonl`](acp-v6/grok-escape.jsonl)). The grok adapter always sets that variable, but see the next point: ask mode alone does not make grok safe to start.
- **grok still runs some calls unasked in ask mode:** read-only tools (`read_file`, `list_dir`, `grep`, `glob`) anywhere on
  disk, its built-in read-only shell commands plus bare `mkdir` and `touch` (`date` ran unasked in
  [`grok-loop.jsonl`](acp-v6/grok-loop.jsonl), `touch made-by-shell.txt` in [`grok-mutate.jsonl`](acp-v6/grok-mutate.jsonl)),
  and any call an `allow` rule in the owner's `~/.claude/settings.json` covers. Grok merges those rules into its own and has
  no switch that stops the import (its `[compat.claude]` cells cover skills, rules, agents, MCP and hooks, not permissions).
  Unlike pi, whose `Gate: true` turns every read into a permission request judged by policy and the secret-read guard,
  grok's unasked reads and allow-rule calls reach neither policy nor the guard (whether grok runs Claude `PreToolUse` hooks
  for its own tool names is unverified); `touch` can create an empty file or bump a
  timestamp without policy seeing it (grok's own docs say a protected target such as `.git/hooks` still prompts).
  Because of this residual, the grok adapter is registered but `crew sup` refuses to start it: grok runs reads anywhere
  and calls covered by imported Claude allow rules without asking, so crew policy and the secret-read guard never see them.
- **Every mutating call V6 tried in ask mode did ask:** a shell redirect (`echo hi > redirected.txt`), `rm -f`, the `Delete`
  tool, `search_replace` and `write` each sent `session/request_permission`
  ([`grok-mutate.jsonl`](acp-v6/grok-mutate.jsonl), [`grok-escape.jsonl`](acp-v6/grok-escape.jsonl)). The bash request's
  `rawInput` carries `command`. The `Delete` request carries `kind: "delete"`, a title and `rawInput.file_path` but no
  `_meta["x.ai/tool"].name`; the earlier `tool_call` with the same `toolCallId` names it `Delete`.

## Wire, method by method

| Method                       | agy 1.5.25                                                                                                                                                                                                                                 | grok 2.0.15                                                                                                                                                                                  |
| ---------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `initialize`                 | `protocolVersion: 1`; `agentCapabilities.loadSession`, `sessionCapabilities` `{resume, close, load, list, additionalDirectories, fork}`, `mcpCapabilities.http`; also sends snake_case duplicates (`load_session`, `session_capabilities`) | `protocolVersion: 1`; `loadSession`, `sessionCapabilities` `{list, resume, close}`, `mcpCapabilities` `{http, sse}`; `_meta["x.ai/hooks"]` lists blocking `pre_tool_use` with `deny`/`block` |
| Before `initialize` answers  | nothing                                                                                                                                                                                                                                    | an unsolicited `_x.ai/settings/update` notification arrives first                                                                                                                            |
| `session/new`                | `sessionId` is a UUID; returns `models`, `modes` (`default`, `accept-edits`, `auto`, `plan`) and `configOptions` `model`, `thought_level`, `mode`                                                                                          | `sessionId` is a UUID; `modes` (`default`=Agent, `plan`, `ask`); `configOptions` `model`, `reasoning_effort` (category `thought_level`), `fast`                                              |
| `session/resume`             | result echoes `sessionId`; a prompt after resume recalled a word from the first process ([`agy-resume.jsonl`](acp-v6/agy-resume.jsonl))                                                                                                    | result has **no** `sessionId`; the client keeps the id it asked for; recall worked ([`grok-resume.jsonl`](acp-v6/grok-resume.jsonl))                                                         |
| `session/prompt`             | `session/update` notifications (`agent_message_chunk`, `tool_call`, `tool_call_update`, `usage_update`, `session_info_update`, `available_commands_update`), then the response `{stopReason: "end_turn", usage}`                           | same update kinds plus `agent_thought_chunk`; response `{stopReason, _meta: {usage…}}`                                                                                                       |
| `session/cancel`             | notification; the pending prompt answers `stopReason: "cancelled"` ([`agy-cancel.jsonl`](acp-v6/agy-cancel.jsonl))                                                                                                                         | same, `_meta.cancellationCategory: "MidTurnAbort"` ([`grok-cancel.jsonl`](acp-v6/grok-cancel.jsonl))                                                                                         |
| `session/set_config_option`  | `{configId: "thought_level", value: "low"}` returns the full `configOptions` and emits `config_option_update`; an unknown value is error `-32602`                                                                                          | `{configId: "reasoning_effort", value: "low"}` the same; an unknown value is `-32602 Invalid params`                                                                                         |
| `session/request_permission` | request id is a **string** (`"jetski-acp-front:2"`); options `allow` (`allow_once`), `deny` (`reject_once`); sent only for `run_command`                                                                                                   | request id is an **integer starting at 0**; options `allow-edits-session` (`allow_always`), `allow-once`, `reject-once`; sent for edits in ask mode                                          |
| After a reject               | the tool call fails with agy's own text ("user denied permission … Do not attempt to circumvent this denial") and the turn ends `end_turn`                                                                                                 | the prompt answers `stopReason: "cancelled"`, `cancellationCategory: "PermissionRejected"`                                                                                                   |
| Client `fs/*`, `terminal/*`  | never called (not advertised)                                                                                                                                                                                                              | never called (not advertised)                                                                                                                                                                |

Neither binary retried a denied call in these runs. agy gave up after one denied `date` even though the prompt told it to
keep retrying ([`agy-loop.jsonl`](acp-v6/agy-loop.jsonl)); grok's `date` ran unasked, so its loop run never saw a deny, and
each rejected grok edit ended the turn. The client still carries a consecutive-deny circuit breaker: ACP's permission
response has no field for a reason, and another model or version may loop.

## What the client takes from this

- Request ids are strings or integers, and `0` is a valid id.
- A permission request may omit the tool name; the client takes it from the `tool_call` announced with the same
  `toolCallId`.
- An agent may send notifications before it answers `initialize`; the client must not treat the first frame as the answer.
- `session/resume` may omit `sessionId`; the client keeps the requested id.
- agy gets `session/set_config_option` with the base model (`gemini-4-neon`) and `thought_level` after `session/new` or
  `session/resume`; the grok adapter passes `-m`/`--model` and `--reasoning-effort` on argv instead (`Config` is nil).
- The grok binary reads many inherited permission and config variables: a `strings` scan of 2.0.15 finds `GROK_HOME`,
  `GROK_CONFIG`, `GROK_CONFIG_PATH`, `GROK_DEFAULT_SELECTED_PERMISSION`, `GROK_REMEMBER_TOOL_APPROVALS`,
  `GROK_WORKTREE_INHERITS_MAIN_APPROVALS`, `GROK_SANDBOX_AUTO_ALLOW_BASH`, `GROK_AUTH_PROVIDER_COMMAND` and `CURSOR_*`
  among others. The child environment therefore drops every inherited `GROK_*`, `CURSOR_*` and `XAI_*` variable except
  `XAI_API_KEY`, `GROK_AUTH` and `GROK_AUTH_PATH`, and sets `GROK_AUTO_PERMISSION_MODE=false`,
  `GROK_WORKTREE_INHERITS_MAIN_APPROVALS=false` (grok's default lets a worktree use the main checkout's saved "always
  allow" answers) and `GROK_REMEMBER_TOOL_APPROVALS=false`, so no inherited variable can turn always-approve or auto mode
  back on. grok's own config files and saved grants for the worktree itself are not covered by this; `session/new` and `session/resume` send
  `_meta: {yoloMode: false, autoMode: false}`; the adapter puts `--permission-mode default` first and accepts only model and
  effort flags in the worker's argv, so `--always-approve`, `--yolo` and a second `--permission-mode` are refused.
- agy is refused at `crew sup` start until it can gate file edits.
- grok is refused at `crew sup` start until its unasked calls can reach policy; the planned fix is to route every tool
  through grok's blocking `pre_tool_use` hook.
