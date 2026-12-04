## Dispatch

Use this section when the user asks to start a session for some work.

1. Recall first (section Recall). When a session has the work, offer the jump and do not
   dispatch.
2. Find the target: the repositories of the work, and its task when it has one. Take them
   from the user or from the task. Do not guess a repository.
3. Dispatch at once when the repositories and the task give one target. Ask the user when a
   repository, the workspace or the name is not clear. When you are not sure, add
   `--dry-run` first: it plans the dispatch and changes nothing (`outcome` `would_create`).
4. Run `cogitator dispatch --name NAME --repo R [--repo R ...] --prompt TEXT`, with the
   options below.
5. Read `receipt`. Tell the user the `outcome`, the `dir`, the `branch` and
   `delivery.state`, and keep the `handle` for a jump. A dispatch does not move the user.

Options:

- `--name NAME` is necessary. The name comes from the caller: the user, or the skill that
  sent you here. Ask when you have none. cogitator never makes a name and never changes it.
  It is also the branch of a new worktree, unless `--branch B` gives one.
- `--repo R` is an absolute path, or the exact base name of a configured repository. One
  repository gives a new worktree. Two or more give a new session of the one workspace that
  has exactly those repositories. `--workspace W` names the workspace.
- When a task exists, always pass `--task TRACKER:ID` and `--purpose TEXT`. Add
  `--task-title T` and `--task-url U` when you know them. The task stops a second session
  for the same work.
- The first prompt is `--prompt TEXT`, or `--prompt-file -` with the text on stdin. With no
  prompt the session starts and waits.
- `--harness K`: only when the user names a harness.

The receipt:

- `outcome` `created`: a new session runs.
- `outcome` `existing`: the session exists, and nothing was created. Offer the jump:
  `cogitator jump <handle>`. Do not dispatch again with another name.
- `delivery.state` `delivered`: the session took the first prompt.
- `delivery.state` `unconfirmed`: cogitator did not see the prompt arrive
  (`delivery.reason`: `timeout` or `hooks_not_installed`). A dialog of the harness can hold
  it. Tell the user. Do not retry, and do not send the prompt again.
- `delivery.state` `none`: the dispatch had no prompt.

Errors (the section Errors has the classes):

- `no_workspace`: no workspace has exactly these repositories. Ask the user before you
  create one. `error.candidates` lists the larger workspaces that `--workspace` can name.
  When the user agrees: `cogitator workspaces create --name NAME --repo R --repo R`, then
  the same dispatch again.
- `ambiguous_repo`, `ambiguous_workspace`: show `error.candidates` and ask. Never choose.
- `unknown_repo`, `unknown_workspace`, `repo_not_member`: cogitator does not have what the
  request names. Report it. Do not try another repository.
- `place_taken`: the directory or the branch is in use. Show the candidate and ask.
- `pending`, `busy`: run the same command again; `pending` then gives the receipt. Retry
  only when `error.retry` is `same_command`.
- `launch_failed`, `create_failed`: nothing is rolled back. `error.state` tells if the
  directory exists. Report it. Do not dispatch again.
