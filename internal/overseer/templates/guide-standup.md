## Standup

Use this section when the user asks what the agents do now.

1. Run `cogitator standup`. Add `--all` when the user also asks about the work of the last
   24 hours that does not run now.
2. Give one line for each session: the purpose, the place, the state, and the last prompt in
   a few words. The place is the repository and the branch, or the workspace and its
   session. The state is `live.group`: `needs_you`, `working`, `done` or `idle`.
3. Put the sessions that need the user first. `counts` gives the number of agents in each
   group.
4. A row with an empty `session_id` and `live` `null` is a launch that waits for its
   session.
5. When `tui` is not `running`, no live state is known: the rows are the sessions that
   changed in the last 24 hours. Say so.

Do not show the JSON. Do not add a session that is not in the output.
