# Claude Code hook payloads

Real hook payloads, captured on 2026-12-04 with Claude Code 2.1.336 on macOS (model `claude-haiku-5-5`).
Session IDs, agent IDs, tool-use IDs, paths and reply text are replaced with neutral values. The field names, the field order and the other values are as captured.

## Files

| Directory | Run | Content |
| --- | --- | --- |
| `interactive/` | `claude` in a tmux pane, one prompt, then `/exit` | One file for each of `SessionStart`, `UserPromptSubmit`, `Stop`, `SessionEnd` |
| `subagent/` | Second prompt of the same interactive session: the model starts one `general-purpose` subagent with the Agent tool | All hook events of that turn, in order (`NN-<event>[-<tool>].json`). The two `SubagentHandback` tool events are left out |
| `headless/` | `claude -p "<prompt>"` | One file for each of the 4 events |

## Capture method

A project settings file in a temporary directory outside all repositories (`<dir>/.claude/settings.json`) registered one command for `SessionStart`, `UserPromptSubmit`, `Stop`, `SessionEnd`, `SubagentStart`, `SubagentStop`, `PreToolUse` and `PostToolUse`:

```json
{"hooks": {"SessionStart": [{"hooks": [{"type": "command", "command": "<dir>/capture.sh"}]}]}}
```

`capture.sh` wrote its stdin, its environment and `ls -l <transcript_path>` to files. The sessions ran in a private tmux server that was started with `env -i`, so no variable came from another Claude Code session. One more interactive session and one more headless session started from a shell of a Claude Code session, to see the inherited case.

## Answers

### Which events carry `prompt`, `last_assistant_message`, `transcript_path` and `source`?

| Field | Events |
| --- | --- |
| `transcript_path` | All events |
| `source` | `SessionStart` only. Value seen: `startup`. It is the start reason, not the kind of session |
| `prompt` | `UserPromptSubmit` only |
| `last_assistant_message` | `Stop` only. `SubagentStop` and `SessionEnd` do not have it |

Other fields seen:

| Event | Fields besides `session_id`, `transcript_path`, `cwd`, `hook_event_name` |
| --- | --- |
| `SessionStart` | `source`; interactive only: `scratchpad_dir`, `model` |
| `UserPromptSubmit` | `prompt_id`, `permission_mode`, `prompt`; interactive only: `scratchpad_dir` |
| `Stop` | `prompt_id`, `permission_mode`, `effort`, `stop_hook_active`, `last_assistant_message`, `background_tasks`, `session_crons`; interactive only: `scratchpad_dir` |
| `SessionEnd` | `prompt_id`, `reason` (`prompt_input_exit` after `/exit`, `other` after `claude -p`); interactive only: `scratchpad_dir` |
| `SubagentStart` | `prompt_id`, `agent_id`, `agent_type` |
| `SubagentStop` | `prompt_id`, `permission_mode`, `agent_id`, `agent_type`, `effort`, `stop_hook_active`, `agent_transcript_path`, `background_tasks`, `session_crons` |

The transcript file and `transcript_path`:

| Moment | File at `transcript_path` |
| --- | --- |
| `SessionStart` | Absent (interactive and headless) |
| First `UserPromptSubmit` | Absent (interactive and headless) |
| `Stop` and later | Present |
| `SessionEnd` of a session with no prompt | Absent. The file is never written |

### Are `CLAUDE_CODE_ENTRYPOINT` and `CLAUDE_CODE_CHILD_SESSION` in the hook environment?

Yes, both are in the environment of each hook process.

| Run | `CLAUDE_CODE_ENTRYPOINT` | `CLAUDE_CODE_CHILD_SESSION` | `CLAUDE_CODE_SESSION_ATTENDED` |
| --- | --- | --- | --- |
| Interactive, clean environment | `cli` | `1` | `1` |
| Interactive, started from a shell of a Claude Code session | `cli` | `1` | `1` |
| Subagent (Agent tool) | `cli` (the process of its parent session) | `1` | `1` |
| Headless `claude -p`, clean environment | `sdk-cli` | `1` | `0` |
| Headless `claude -p`, started from a shell of a Claude Code session | `sdk-cli` | `1` | `0` |

`CLAUDE_CODE_CHILD_SESSION=1` is in each hook environment, also when the session started with an empty environment. Claude Code sets it for the processes that it starts, and a hook is one of them. It does not tell a top-level session from a nested session.

Other variables in the hook environment: `CLAUDECODE=1`, `CLAUDE_CODE_SESSION_ID` (equal to the payload `session_id`), `CLAUDE_PROJECT_DIR`, `CLAUDE_PID`, `CLAUDE_EFFORT` (on `Stop`, `SubagentStop` and the tool events), `CLAUDE_ENV_FILE` (`SessionStart` only).

### Subagent run

A subagent of the Agent tool is not a session. It has no `SessionStart`, `UserPromptSubmit`, `Stop` or `SessionEnd` of its own.

- All its events have the `session_id` and the `transcript_path` of the parent session.
- `SubagentStart` and `SubagentStop` have `agent_id` and `agent_type`. Tool events from inside the subagent (`07`, `08`) have the same two fields. Events of the parent do not have them.
- The transcript of the subagent is `<project>/<session-id>/subagents/agent-<agent_id>.jsonl` (`agent_transcript_path` in `SubagentStop`). It is not at the top level of the project directory.
- The subagent ran in the background. The `Stop` of the parent fired while the subagent ran (`05-Stop.json`: `background_tasks` has one entry with status `running`).
- The report of the subagent comes to the parent as a `UserPromptSubmit` event with a new `prompt_id` (`09-UserPromptSubmit.json`). Its `prompt` starts with `<agent-message from="<agent_id>">`. The user did not type this prompt.
- Two `SubagentStop` events have `agent_type` `""` and an `agent_id` with no `SubagentStart` (`06`, `12`). They are helper agents of Claude Code itself.

### If a marker is absent: which other field tells the kinds apart?

No marker is absent, but `CLAUDE_CODE_CHILD_SESSION` has no use. These fields tell the kinds apart:

| Kind | Signal |
| --- | --- |
| Interactive | Environment: `CLAUDE_CODE_ENTRYPOINT=cli`, `CLAUDE_CODE_SESSION_ATTENDED=1`. Payload: `scratchpad_dir` is present; `SessionStart` has `model` |
| Headless | Environment: `CLAUDE_CODE_ENTRYPOINT=sdk-cli`, `CLAUDE_CODE_SESSION_ATTENDED=0`. Payload: no `scratchpad_dir`; `SessionStart` has no `model` |
| Subagent | Payload: `agent_id` is present. Event names `SubagentStart` and `SubagentStop`. Same `session_id` as the parent |
| Prompt that the user did not type | `prompt` starts with `<agent-message ` |

The transcript has the same signal for an import: each `user` and `assistant` line has `"entrypoint": "cli"` or `"entrypoint": "sdk-cli"`.

## Not checked

- `SessionStart` with `source` `resume`, `clear` or `compact`.
- Sessions of the Agent SDK, of the desktop app and of the IDE extensions (other `CLAUDE_CODE_ENTRYPOINT` values).
- Background agents of the agents view (`claude --bg`).
