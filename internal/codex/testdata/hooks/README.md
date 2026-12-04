# Codex hook payloads

Real hook payloads, captured on 2026-12-04 with codex-cli 0.172.0 on macOS (model `gpt-6.2-astra`, feature `hooks` stable, `multi_agent_version` `v2`).
Session IDs, turn IDs, call IDs, account IDs, paths and encrypted text are replaced with neutral values. The field names, the field order and the other values are as captured.

## Files

| Directory | Run | Content |
| --- | --- | --- |
| `interactive/` | `codex` in a tmux pane, one prompt, then `/quit` | One file for each of `SessionStart`, `UserPromptSubmit`, `Stop`, `SessionEnd` |
| `interactive-title/` | The same run | The 4 events of a second session that Codex itself starts to make the thread title |
| `subagent/` | An interactive session where the model starts one subagent (tool name `collaborationspawn_agent`) | All frames of that turn, in order (`NN-<event>[-<tool>].json`). All are from the parent session |
| `headless/` | `codex exec "<prompt>"` | `SessionStart`, `UserPromptSubmit`, `Stop`. `codex exec` fired no `SessionEnd` |
| `rollout/` | The rollout files of the runs | Line 1 (`session_meta`) of an interactive, a headless and a subagent rollout, without `base_instructions` |

## Capture method

Codex runs a new hook only after the user approves it, and it stores the approval in `~/.codex/config.toml`. The capture did not add a hook and did not change that file. It read the input of hooks that were already installed and approved:

- `headless/` and `subagent/`: the installed `cogitator codex-hook` sent each payload to a stand-in listener. The test process had its own `XDG_RUNTIME_DIR`, and the listener owned `cogitator-codex-hook.sock` there. The frames are equal to the hook stdin: the installed build added no field.
- `interactive/` and `interactive-title/`: the installed hook set has one command on `SessionEnd`, a shell script that calls `tmux`. A wrapper named `tmux`, first in the `PATH` of the test process, saved the stdin and the environment and then ran the real tmux.

The sessions ran in a private tmux server that was started with `env -i`.

## Answers

### Which events carry `prompt`, `last_assistant_message`, `transcript_path` and `source`?

| Field | Events |
| --- | --- |
| `transcript_path` | All events. The value is `null` in the title session |
| `source` | `SessionStart` only. Value seen: `startup` (interactive and headless). It is the start reason. It is not `session_meta.payload.source` |
| `prompt` | `UserPromptSubmit` only |
| `last_assistant_message` | `Stop` only |

Other fields seen:

| Event | Fields besides `session_id`, `transcript_path`, `cwd`, `hook_event_name` |
| --- | --- |
| `SessionStart` | `model`, `permission_mode`, `source` |
| `UserPromptSubmit` | `turn_id`, `model`, `permission_mode`, `prompt` |
| `Stop` | `turn_id`, `model`, `permission_mode`, `stop_hook_active`, `last_assistant_message` |
| `SessionEnd` | `reason` (`other` after `/quit`). No `model`, no `permission_mode` |
| `PreToolUse`, `PostToolUse` | `turn_id`, `model`, `permission_mode`, `tool_name`, `tool_input`, `tool_use_id`; `PostToolUse` also `tool_response` |

`hook_event_name` is PascalCase (`SessionStart`, `UserPromptSubmit`, `Stop`, `SessionEnd`).

When the events fire:

| Run | Events |
| --- | --- |
| Interactive, before the first prompt | None. `SessionStart` fires when the user submits the first prompt |
| Interactive, started and closed with no prompt | None: no `SessionStart` and no `SessionEnd` |
| Interactive, after `/quit` | `SessionEnd` for the session and `SessionEnd` for its title session |
| `codex exec` | `SessionStart`, `UserPromptSubmit`, `Stop`. No `SessionEnd` |
| Subagent thread | No frame. `SubagentStart` and `SubagentStop` are event names in the binary, but cogitator installs no hook for them |

The installer of cogitator has no `SessionEnd` in its Codex event list (`internal/codex/install.go`), so the TUI gets no `SessionEnd` frame from Codex today.

### The title session

After the first `Stop` of an interactive session, Codex starts a second session in the same `cwd` to write the thread title. This session fires `SessionStart`, `UserPromptSubmit`, `Stop` and later `SessionEnd`. Its marks:

- another `session_id`
- `transcript_path` is `null` (it has no rollout)
- `model` is `gpt-5.6-luna`
- `prompt` starts with `Generate a concise, single-line task title`
- `last_assistant_message` is a JSON object with a `title` key

`codex exec` did not start a title session.

### Does `session_meta.payload.source` tell `cli`, `vscode`, `exec` and a subagent apart? Does the rollout exist at SessionStart?

| Run | `source` | `thread_source` | `originator` |
| --- | --- | --- | --- |
| Interactive `codex` | `"cli"` | `"user"` | `"codex-tui"` |
| `codex exec` | `"exec"` | `"user"` | `"codex_exec"` |
| Subagent | object: `{"subagent": {"thread_spawn": {"parent_thread_id", "depth", "agent_path", "agent_nickname", "agent_role"}}}` | `"subagent"` | `"codex-tui"` |
| VS Code extension | not checked | not checked | not checked |

Two more facts about the subagent rollout:

- `payload.session_id` is the ID of the parent. `payload.id` is the ID of the subagent thread. In the other rollouts the two are equal.
- The file has a second `session_meta` line, a copy of the line of the parent with `source` `"cli"`. Only line 1 gives the class.

The rollout exists at `SessionStart`: the listener found the file each time (about 200 kB), for the interactive run and for `codex exec`. The check ran when the frame arrived, a few milliseconds after the hook started. Before the first prompt of an interactive session there is no rollout file. A session that was closed with no prompt leaves a rollout with the `session_meta` line only.

Events in the rollouts of 0.172.0: `event_msg` with `payload.type` `item_completed` (`item.type` `UserMessage` or `AgentMessage`) and `task_complete` (`last_agent_message`). No `event_msg` with `payload.type` `user_message`.

### If a marker is absent: which other field tells the kinds apart?

The hook environment has no Codex variable (no `CODEX_*` name), so the environment gives no class. These fields tell the kinds apart:

| Kind | Signal |
| --- | --- |
| Interactive | Line 1 of the file at `transcript_path`: `payload.source` is `"cli"` |
| Headless | Line 1 of the file at `transcript_path`: `payload.source` is `"exec"`. No `SessionEnd` |
| Title session | Payload: `transcript_path` is `null` |
| Subagent | No hook frame. In the rollout: `payload.source` is an object, `payload.thread_source` is `"subagent"` |

## Not checked

- `session_meta.payload.source` of the VS Code extension. No extension session ran.
- The payloads of `SubagentStart` and `SubagentStop`, and the hook environment of `codex exec`. No installed hook gives them, and a new hook needs an approval that Codex writes to `~/.codex/config.toml`.
- `SessionStart` of a session that starts with a prompt on the command line (`codex "<prompt>"`), and of `codex resume`.
