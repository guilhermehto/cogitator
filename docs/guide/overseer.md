# Overseer

The overseer is one agent session that knows what each other session is for. Ask it where
some work is, what the agents do now, or tell it to start a session for a task.

## What it is

- A pinned Claude Code session. cogitator starts it in its own folder, outside all
  repositories: `$XDG_DATA_HOME/cogitator/overseer` (`~/.local/share/cogitator/overseer`
  when unset). The overseer runs on Claude Code only.
- The row `overseer` is the first row of the Agents tab, of the picker and of the zellij
  sidebar, above the sections. It counts in no section. `Enter` on the row jumps to the
  session; the TUI starts the session when it is not up.
- It reads the [record files](#record-files) and the live state of the running TUI through
  the [agent commands](/reference/cli#agent-commands). It writes no code. A session that it
  dispatches does the work.
- At each start, at a resume, after `/clear` and after a compaction, the session gets a
  snapshot of the sessions (`cogitator overseer prime`). The session reads its commands
  from `cogitator guide`, which the binary prints, so the guide always describes the
  version that runs. See [Guide and snapshot](/reference/cli#guide-and-snapshot).

The same guide works in each other Claude Code session. `cogitator setup` has the row
`Claude Code skill`: it writes the skill `cogitator` to `~/.claude/skills/cogitator/SKILL.md`
(`$CLAUDE_HOME` when set). The skill has one instruction: run `cogitator guide` and follow
it. Setup shows the row as `install`, as `update` when the file differs from the skill of
the binary, and as `not installed, skip` on a machine with no Claude Code home.

## The key

`prefix` + `O` jumps to the overseer from any pane, in tmux and in zellij. In zellij the key
is in the mode that holds the other cogitator keys. `cogitator setup`,
`cogitator tmux install` and `cogitator zellij install` bind it.

- `--overseer-key KEY` of the two install commands changes the key. An install with no
  `--overseer-key` keeps the key of the last install.
- The key runs `cogitator overseer`. That command needs the running TUI: with no TUI it
  exits 3 and starts nothing. See the [CLI reference](/reference/cli#subcommands).
- At the first start, Claude Code shows its trust dialog for the overseer folder. The
  default choice of the dialog is `No, exit`. Accept the folder one time. The snapshot hook
  does not run before you accept.

## The three questions

### Where is that work?

> Where is the work on the token migration?

The overseer runs `cogitator sessions search token migration`. With one result it tells you
the purpose, the place and the state of the session, and offers the jump
(`cogitator jump <handle>`). With two or more results it shows the candidates and asks. It
never chooses.

### What do the agents do now?

> What runs now?

The overseer runs `cogitator standup` and gives one line for each session: the purpose, the
place, the state and the last prompt. The sessions that need you come first.

### Start a session for this task

> Start a session in `api` for the task PROJ-12: add the rate limit to the login route.

The overseer first looks for a session that has the work. If none has it, it runs:

```sh
cogitator dispatch --name proj-12-rate-limit --repo api \
  --task jira:PROJ-12 --purpose "Rate limit on the login route" \
  --prompt "Add the rate limit to the login route. ..."
```

- One repository gives a new worktree. Two or more repositories give a new session of the
  one workspace that has exactly those repositories.
- The overseer dispatches at once when the repositories and the task give one target. It
  asks when they do not. When no workspace has the repositories (`no_workspace`), it asks
  before it runs `cogitator workspaces create`.
- A task has one place of work. When a session holds the task already, the receipt has the
  outcome `existing` and the overseer offers the jump.
- A dispatch moves the focus of no client. The new session runs with your harness settings:
  the launch has no permission option and no bypass option.
- `delivery.state` in the receipt tells if the first prompt arrived: `delivered`,
  `unconfirmed` or `none`. The overseer reports `unconfirmed` to you and does not retry.

cogitator does not know a tracker. `--task` takes a pair `TRACKER:ID` that cogitator stores
and compares. A skill outside cogitator can read a tracker and give the overseer the name,
the task and the prompt.

## Commands

The [CLI reference](/reference/cli#agent-commands) has each command, the JSON documents and
the exit codes.

| Command                       | Use                                               | Reference                                  |
| ----------------------------- | ------------------------------------------------- | ------------------------------------------ |
| `cogitator sessions search`   | find the sessions that hold each word             | [Search](/reference/cli#search)            |
| `cogitator sessions list`     | the sessions, newest first                        | [Agent commands](/reference/cli#agent-commands) |
| `cogitator sessions show`     | one session with its full record                  | [Row](/reference/cli#row)                  |
| `cogitator sessions link`     | set the task and the purpose of one session       | [Link](/reference/cli#link)                |
| `cogitator standup`           | what each agent does now                          | [Standup](/reference/cli#standup)          |
| `cogitator jump`              | move a multiplexer client to one session          | [Jump](/reference/cli#jump)                |
| `cogitator dispatch`          | start a new session with a first prompt           | [Dispatch](/reference/cli#dispatch)        |
| `cogitator workspaces create` | add a workspace with its member repositories      | [Workspaces](/reference/cli#workspaces)    |
| `cogitator guide`             | the guide to these commands, for an agent         | [Guide and snapshot](/reference/cli#guide-and-snapshot) |
| `cogitator overseer prime`    | the snapshot that the overseer gets at its start  | [Guide and snapshot](/reference/cli#guide-and-snapshot) |
| `cogitator overseer`          | jump to the overseer session                      | [Subcommands](/reference/cli#subcommands)  |

The commands that read (`sessions list`, `sessions search`, `sessions show`, `standup`)
also answer when the TUI is closed. `sessions link`, `jump`, `dispatch` and
`workspaces create` need the running TUI: with no TUI they change nothing and return
`not_running`.

## What the overseer cannot do

- **No edit tools.** The overseer session starts with
  `--tools Bash,Read,Glob,Grep,Skill`. It has no `Write`, `Edit`, `NotebookEdit`,
  `WebFetch` and `WebSearch` tool. `Bash` stays, because the overseer runs `cogitator`
  through it. A shell command can thus still write a file; the role file of the folder
  tells the overseer not to edit files.
- **Permission lists that some machines ignore.** `.claude/settings.json` of the folder has
  an allow list and a deny list. The allow list has `cogitator sessions`,
  `cogitator standup`, `cogitator jump`, `cogitator dispatch`, `cogitator workspaces`,
  `cogitator guide`, `cogitator overseer prime`, one tracker command (`bd`), `Read`, `Glob`,
  `Grep` and `Skill`. The deny list has `Edit`, `Write`, `NotebookEdit`, `WebFetch` and
  `WebSearch`. The file sets no permission mode, so your permission mode applies. On a machine
  whose managed settings have `allowManagedPermissionRulesOnly`, Claude Code ignores the
  two lists and shows no error. The `--tools` option still applies there.
- **No delete.** No agent command removes a session, a worktree, a branch or a workspace.
  Use the TUI for that.
- **No prompts to sessions that run.** `dispatch` gives a first prompt to a new session
  only. No command sends text to a session that exists.
- **No choice for you.** A handle, a repository or a workspace that names more than one
  thing gives an error with the candidates. The overseer shows them and asks.
- **No change with the TUI closed.** The TUI is the only writer of cogitator state.

## Record files

cogitator keeps one JSON file for each interactive Claude Code and Codex session.

| Item             | Value                                                                                       |
| ---------------- | ------------------------------------------------------------------------------------------- |
| Location         | `$XDG_STATE_HOME/cogitator/records` (`~/.local/state/cogitator/records` when unset)         |
| One session      | `records/<harness>/<session-id>.json`, for example `records/claude-code/<id>.json`          |
| A waiting launch | `records/pending/<launch-id>.json`: a dispatch whose harness did not tell its session ID yet |
| Directory mode   | `0700`                                                                                      |
| File mode        | `0600`                                                                                      |

- A record holds the directory, the place (repositories, branch, workspace), the name, the
  title, the purpose, the task, the launch data of a dispatch, the first prompt, the last 5
  prompts and the last reply. Each prompt and reply is cut to 2,000 runes.
- The records hold prompt and reply text. That is the reason for the modes. The text is
  not in the log, not in `roster.json` and not in a window name.
- The running TUI is the only writer. It writes each file to a temporary file and renames
  it. The agent commands read the files in their own process.
- At each start, the TUI imports the sessions that have no record from the transcripts
  that still exist. A session that ran with the TUI closed thus gets its record then.
- Subagent sessions, headless runs and the sessions of the overseer folder get no record.
  omp and opencode sessions get no record; `standup` still lists them from the live state.
- A record stays when its directory is gone. `sessions show` still answers, and `jump`
  returns `dir_gone`.

## Trust dialogs

A trust dialog of the harness holds the first prompt of a dispatch. While the dialog shows,
the session reports nothing, so the receipt says `unconfirmed` with the reason `timeout`.
cogitator sends no key to the dialog and does not send the prompt again. After you accept
the dialog, look at the session: cogitator does not know if the prompt ran.

- **Workspace sessions.** A new workspace session directory is not a git repository, so
  Claude Code shows the dialog unless a parent directory is trusted. Trust the workspace
  root one time in Claude Code, or a first prompt waits behind the trust dialog: start
  `claude` in the workspace root and accept the dialog. The workspace root is
  [`workspaceRoot`](/guide/configuration), by default `$XDG_DATA_HOME/cogitator/workspaces`
  (`~/.local/share/cogitator/workspaces` when unset).
- **The overseer folder.** The dialog shows one time, at the first start of the overseer.
- **Codex.** A Codex session with a first prompt runs in the shared background server of
  Codex. If its hooks do not reach the running TUI, the receipt says `unconfirmed` with the
  reason `timeout`, and `standup` keeps the launch as a row that waits for its session.
- **No hooks.** When the hooks of the harness are not installed, the receipt says
  `unconfirmed` with the reason `hooks_not_installed`, with no wait. Run
  `cogitator hooks install`.

## Sandbox and the feed socket

The commands that need the TUI connect to its feed socket: `cogitator-feed.sock` in
`$XDG_RUNTIME_DIR`, else in the temporary directory of the TUI process.

- A sandboxed shell can have another temporary directory. The TUI therefore writes the path
  of its socket to `runtime.json` in the state directory (`$XDG_STATE_HOME/cogitator`,
  `~/.local/state/cogitator` when unset), and each command reads the path from that file.
- The sandbox must also permit the connection. If it does not, a command that needs the
  TUI returns `unreachable`, and `error.hint` names the socket to allow. The commands that
  read still answer from the record files, with `tui` `unreachable` and each `live` `null`.
- The overseer folder has the socket in `sandbox.network.allowUnixSockets` of its
  `.claude/settings.json`. cogitator writes that file at each start of the TUI.
- For another Claude Code session that runs its shell in a sandbox, add the socket path of
  `error.hint` to `sandbox.network.allowUnixSockets` in your Claude Code settings.
