# Key bindings

| Key       | Context                                | Action                                                                                                                                                            |
| --------- | --------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `ctrl+P`  | anywhere (outside a prompt)             | open the switcher for the active tab and jump to the chosen item, most recently used first: repo/branch worktrees in Repos, workspace sessions (listed as `<workspace>/<session>`) in Workspaces, agents in Agents. The tab's cursor follows the jump (`cmd+P` is not supported; terminals don't forward it to TUI apps) |
| `Tab`     | anywhere (outside a prompt)             | cycle Workspaces (shown on launch) → Repos → Agents                                                                                   |
| `Enter`   | Agents tab                              | jump to the highlighted agent (resuming it if stopped); its Done badge clears once you leave it                                                                        |
| `x`       | Agents tab                              | mark the highlighted agent seen without jumping                                                                                                                |
| `/`       | Agents tab                              | filter agents by name; `Esc` clears the filter                                                                                                                 |
| `/` | Repos pane focused | fuzzy-search repo/branch names; Enter moves the list cursor to the selected session without jumping into it |
| `a`       | Repos pane focused                   | toggle collapsed/expanded recent sessions                                                                                                                       |
| `A`       | Repos pane focused                   | fuzzy-find and add a repository to the worktree roster                                                                                                         |
| `P`       | Repos pane focused                   | pull latest into the highlighted worktree's branch (`git pull --ff-only --no-tags origin <branch>`); handy for refreshing a base branch before branching off it |
| `N`       | Workspaces pane focused                 | create a new, empty workspace                                                                                                                                   |
| `n`       | Workspaces pane focused                 | create a session in the workspace under the cursor: prompts for a session name, then a harness, then checks out one new branch across every member repo        |
| `e`       | Workspaces pane focused                 | open the repo-membership modal for the workspace under the cursor: attach a repo found under `$HOME`, or detach a current member                               |
| `D`       | Workspaces pane focused                 | delete the session or workspace under the cursor, behind a two-step `y`/`y` confirm that shows each member repo's branch merge status                          |
| `P`       | Workspaces pane focused                 | pull (`--ff-only`) every member repo concurrently: on a workspace header, each member's base checkout on its current branch; on a session row, the session branch in each member worktree (members whose branch was never pushed report `no upstream`) |
| `Enter`   | Workspaces pane focused, on a session row | launch the session in tmux                                                                                                                                    |
| `Esc`     | inside add/edit prompt                  | cancel the prompt without quitting                                                                                                                              |
| `Enter`   | inside add/edit prompt                  | submit the prompt                                                                                                                                               |
| `prefix` + `O` | tmux or zellij, after `cogitator setup`, `cogitator tmux install` or `cogitator zellij install` | jump to the overseer session from any pane; the running TUI starts the session when it is not up. `--overseer-key KEY` of the two install commands changes the key, and a later install keeps it |

::: info
`Tab` inside the inline add/edit prompt is consumed by the text input widget (cursor
movement / suggestion acceptance is disabled, so Tab does nothing there). Use `Esc` to cancel
the prompt without quitting.
:::

See [Configuration → Workspaces](/guide/configuration#workspaces) for what a workspace is,
disk cost, and how membership works.
