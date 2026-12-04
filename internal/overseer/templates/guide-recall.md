## Recall

Use this section when the user asks where some work is, what a session is for, or wants to
go back to a session.

1. Search: `cogitator sessions search <words...>`. Use the words of the user: a task ID, a
   branch, a repository, a topic. Each word must be in the session. A quoted phrase is one
   word.
2. No row: say so. Search one more time with fewer words or other words, then try
   `cogitator sessions list --since 72h`. Do not invent a session.
3. One row: tell the user the purpose, the place and the state of the session, and offer the
   jump. Jump when the user agrees, or when the user asked for the jump.
4. Two or more rows: show the candidates and ask which one. For each candidate give the
   purpose, the repositories and the branch, the state and `updated_at`. Never choose, also
   when one `score` is higher.
5. Jump: `cogitator jump <handle> [--client C]`, with the `handle` of the row.

Rules for the jump:

- `--client C` names the multiplexer client that moves: the tmux client name (for example
  `/dev/ttys003`), or the zellij session name. Do not guess it.
- The snapshot (`cogitator overseer prime`) has the line `client: <name>` when cogitator
  knows the client that shows your session. Pass that name as `--client`. Read the newest
  snapshot, because the client can change.
- When the newest snapshot has no `client:` line, you do not know the client. Run the jump
  with no `--client`. Then tell the user that you do not know their client, and that
  cogitator moved the client that shows its TUI.
- `outcome` is `focused` for a session that runs, and `resumed` for a stopped session that
  cogitator started again in its directory.
- `dir_gone`: the directory of the stopped session does not exist. Say so.
  `cogitator sessions show <handle>` still gives the record.
- `ambiguous_handle`: show `error.candidates` and ask.
