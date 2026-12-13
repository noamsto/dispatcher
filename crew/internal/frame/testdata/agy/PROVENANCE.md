# agy TUI frame fixtures

- agy version: 1.5.30 (`agy --version`)
- Captured: 2026-12-13
- Terminal size: 160x45 (tmux `new-session -x 160 -y 45`)
- Command: `agy --model gemini-4-hydrogen-low` in a fresh `git init`
  workspace, inside a scratch tmux server, with the CREW_* worker
  variables unset (except permission_dialog, below). Workspace trust
  accepted with Enter.
- Each frame has `<name>.txt` (`tmux capture-pane -p`) and
  `<name>.color.txt` (`capture-pane -p -e`).

## Live captures

trust_dialog, idle_fresh, typed_inbox, typed_other, busy,
idle_after_turn. No NORMAL footer appeared live (Ctrl-U cleared the
box and the footer stayed `-- INSERT --`).

permission_dialog: live tool-permission dialog for a shell command
(`crew status ... done`) from a live hook run with CREW_* set to a
scratch crew, footer `↑/↓ Navigate · tab Amend · ctrl+g
edit/expand command` with no `Confirm`.

## Hand-derived

- idle_novim: idle_fresh with `-- INSERT -- ` removed from the footer
  (vim mode off); `? for shortcuts` kept.
- idle_normal: idle_fresh with `-- INSERT --` replaced by
  `-- NORMAL --`.
- quota: idle_after_turn with one plain transcript line
  `  Error: RESOURCE_EXHAUSTED: You have exhausted your quota for this
  model.` inserted above the upper input-box rule. The wording is
  assumed, not observed.

## Scrub

The account email was replaced with `user@example.com` (plan label
kept) and the scratch workspace path with `/tmp/ws`; nothing else was
altered.
