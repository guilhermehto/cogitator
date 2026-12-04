# First prompt as a launch argument: observations

Spike for the overseer dispatch (task beads-lzu.2). Date: 2026-12-04.
This file records what Claude Code and Codex do when the first prompt is the last launch argument.
No product code changed.

## Versions

| Harness | Version |
| --- | --- |
| Claude Code | `2.1.336 (Claude Code)` |
| Codex CLI | `codex-cli 0.172.0` |
| Codex shared background server | `0.173.0` (`~/.codex/packages/app-server-daemon`, already running) |
| tmux (private server for the tests) | `3.6a` |
| OS | macOS, Darwin 25.6.0 |

## Result

| Harness | Argv that works | Limits |
| --- | --- | --- |
| Claude Code | `claude --session-id <uuid> --name <name> -- <prompt>` | It works one time for each session ID. After the transcript exists, the same argv fails. Use `claude --resume <uuid>` for each later start. |
| Codex | `codex -- <prompt>` | It works. The session runs in the shared background server, so hook commands do not run in the pane environment. `codex --no-daemon -- <prompt>` runs the session in the pane process. |

No fallback is necessary for the prompt argument.

## Method

- Each harness ran in a pane of a private tmux server (`tmux -L ovs-spike-2`) with a clean environment (`env -i`).
- A small program called `execvp` with the argv, so no shell changed the arguments.
- Each test prompt was `Reply with the word ok`, or the special prompt in the section "Special characters".
- Claude Code hooks: a settings file passed with `--settings <file>` added a command hook for `SessionStart`, `UserPromptSubmit`, `Stop` and `SessionEnd`. The hook appended its stdin to a log. The test runs also had `--model haiku`. One last run used the exact argv with no extra flag.
- Codex hooks: the installed `cogitator codex-hook` forwarder sends each payload to `$TMPDIR/cogitator-codex-hook.sock`. The test process had its own `TMPDIR`, and a listener on that socket logged each frame. Most Codex runs had `-c model_reasoning_effort="low"`. One run used the exact argv.
- No global file was edited. No permission bypass flag was used.

Deviation from the task text: the working sessions did not run in a new temporary git repository.
A new temporary repository is not trusted. Claude Code and Codex save an accepted trust dialog in `~/.claude.json` and `~/.codex/config.toml`, and the spike rules forbid a change to those files.
The new temporary git repository was used only for the trust tests.
All other tests ran in `<worktree>/dist/ovs-spike-2` (ignored by git) and `<worktree>/dist/ovs-spike-2/sub`, inside the cogitator worktree, which is trusted through its main repository.
`<worktree>` is the root of the cogitator git worktree.

The machine had a load average of about 150 during the tests (other agents ran builds). Treat the times as upper values.

## Claude Code

### Is `--` accepted? Does the session start with the prompt?

Yes to both. Argv: `claude --session-id 5261db18-8eb8-4f3e-8bbf-f8605bc47f0c --name ovs-argv -- "Reply with the word ok"` (plus `--settings`, `--model haiku`).

```
❯ Reply with the word ok
⏺ ok
✻ Worked for 15s · done 2:55 PM
──────────────────────────────────────────────────── ovs-argv ─
```

The exact argv with no extra flag gave the same result. The transcript has the prompt as the first user entry (`entrypoint: cli`), and `custom-title` and `agent-name` entries with the name.

`--` is necessary when the prompt starts with `-`. Without it:

```
$ claude --session-id <uuid> --name ovs-nodash "-x reply with the word ok"
error: unknown option '-x reply with the word ok'
exit code: 1
```

### Does the SessionStart hook carry that session ID? Does UserPromptSubmit fire for the argument prompt?

Yes to both. The two payloads (paths shortened):

```json
{"session_id":"5261db18-8eb8-4f3e-8bbf-f8605bc47f0c",
 "transcript_path":"~/.claude/projects/<slug of cwd>/5261db18-8eb8-4f3e-8bbf-f8605bc47f0c.jsonl",
 "cwd":"<worktree>/dist/ovs-spike-2","scratchpad_dir":"...",
 "hook_event_name":"SessionStart","source":"startup","model":"claude-haiku-5-5","session_title":"ovs-argv"}
{"session_id":"5261db18-8eb8-4f3e-8bbf-f8605bc47f0c",
 "transcript_path":"~/.claude/projects/<slug of cwd>/5261db18-8eb8-4f3e-8bbf-f8605bc47f0c.jsonl",
 "cwd":"<worktree>/dist/ovs-spike-2","scratchpad_dir":"...",
 "prompt_id":"d9428704-0dde-4ee1-bf86-784df037aed4","permission_mode":"auto",
 "hook_event_name":"UserPromptSubmit","prompt":"Reply with the word ok","session_title":"ovs-argv"}
```

- `session_title` holds the `--name` value.
- `Stop` followed with `last_assistant_message`. `SessionEnd` came at `/exit` with `reason: prompt_input_exit`.
- Time from `SessionStart` to `UserPromptSubmit` in three runs: 9 s, 10 s, 22 s.

### What does a second start with the same session ID do?

It fails when the transcript of that session exists. It does not matter if the first process still runs.

```
$ claude --session-id 5261db18-8eb8-4f3e-8bbf-f8605bc47f0c --name ovs-argv -- "Reply with the word ok"
Error: Session ID 5261db18-8eb8-4f3e-8bbf-f8605bc47f0c is already in use.
exit code: 1
```

- First process alive: this error, exit code 1, no hook event.
- First process ended with `/exit`: the same error, exit code 1, no hook event.
- First start had no prompt, so no transcript file was written: the second start works and `SessionStart` has `source: startup` again.

Related errors:

```
$ claude --resume <uuid> --session-id <uuid>
Error: --session-id with --continue or --resume also needs --fork-session.
exit code: 1

$ claude --resume <uuid that does not exist>
No conversation found with session ID: 20b4d7c5-6d7d-4b6b-b9bb-cf99bf58dadd
exit code: 1
```

So no single argv both creates and resumes a session. A pane command that zellij runs again after a resurrection fails with exit code 1.

### Not trusted directory: does a trust dialog hold the prompt? Does the prompt run after the user accepts?

The trust dialog holds the prompt. Directory: a new temporary git repository outside all trusted paths.

```
 Accessing workspace:
 <temporary repository>
 Quick safety check: Is this a project you created or one you trust? ...
 Claude Code'll be able to read, edit, and execute files here.
 ❯ No, exit
   Yes, I trust this folder
 Enter to confirm · Esc to cancel
```

- The default choice is `No, exit`.
- In 30 s no hook event fired: no `SessionStart`, no `UserPromptSubmit`.
- `No, exit` printed `Claude Code didn't start because this folder isn't trusted.` and gave exit code 1. No project entry and no transcript were written.

Not checked: if the prompt runs after the user accepts.
Reason: the accepted answer is saved in `~/.claude.json`, and the spike rules forbid a change to that file. The spike found no flag or environment variable that keeps the answer in the test process only.

### Does a prompt that starts with `-` or contains quotes and newlines arrive unchanged?

Yes. The prompt as a JSON string:

```json
"--help -x \"double\" 'single' `tick` $HOME \\n {json: [1]}\n\tline two after a real newline and tab\n\nReply with the word ok"
```

- The `prompt` field of `UserPromptSubmit` was equal to the argv string, byte for byte.
- The first user entry of the transcript was equal to the argv string.
- The TUI showed three lines and removed the backticks in the display only.

## Codex

### `codex -- "<prompt>"`: does UserPromptSubmit fire for the first prompt? Does its payload have `transcript_path`?

Yes to both, when the hook commands run in the pane process. The payload (paths shortened):

```json
{"session_id":"01a23ecf-1e4e-7090-8f52-fb3f02313ae0","turn_id":"01a23ecf-1f21-7880-a14c-bfccefa7dcb3",
 "transcript_path":"~/.codex/sessions/2026/12/04/rollout-2026-12-04T15-08-10-01a23ecf-1e4e-7090-8f52-fb3f02313ae0.jsonl",
 "cwd":"<worktree>/dist/ovs-spike-2","hook_event_name":"UserPromptSubmit",
 "model":"...","permission_mode":"default","prompt":"Reply with the word ok"}
```

Where the session runs decides where the hook commands run:

| Argv | Process that ran the turn | Hook frames in the pane environment |
| --- | --- | --- |
| `codex -- <prompt>` (exact) | shared background server | none |
| `codex --no-daemon -- <prompt>` | the pane process | SessionStart, UserPromptSubmit, Stop |
| `codex -c model_reasoning_effort="low" -- <prompt>` (3 runs) | the pane process | SessionStart, UserPromptSubmit, Stop |
| `codex resume <id>` (3 runs, 1 with a typed prompt) | shared background server | none |

- The process came from the `process_uuid` column of `~/.codex/logs_2.sqlite` for each session ID.
- The shared background server keeps the environment of the shell that started it (two days before the test). That environment has its own `TMPDIR` and the `ZELLIJ_*` values of another pane.
- With the exact argv the prompt ran and the reply came. The window name did not change, which a user hook does on `UserPromptSubmit` in the pane-process runs.
- Not checked: if the hooks fire inside the shared background server. The test could not listen there with no change to a global file.

Codex starts a second, hidden session for the task title. It fires hooks too, in the same `cwd`:

```
at            event             session_id                             transcript_path
1796350946.3  SessionStart      01a23edc-22a0-7800-b83f-5f33314b5717   set
1796350948.0  UserPromptSubmit  01a23edc-22a0-7800-b83f-5f33314b5717   set     prompt: "Reply with the word ok"
1796350951.6  SessionStart      01a23edc-3704-7b42-9d8a-be5d5994ac0f   null
1796350951.9  Stop              01a23edc-22a0-7800-b83f-5f33314b5717   set
1796350953.8  UserPromptSubmit  01a23edc-3704-7b42-9d8a-be5d5994ac0f   null    prompt: "Generate a concise, single-line task title ..."
1796350956.0  Stop              01a23edc-3704-7b42-9d8a-be5d5994ac0f   null
```

- The title session has `source: startup`, another `model`, and `transcript_path: null`. It writes no rollout file.
- It came in each of the 4 pane-process runs. It can start before the `Stop` of the real session.
- Its prompt contains the text of the user prompt.

A prompt that starts with `-` needs `--`:

```
$ codex "-x reply with the word ok"
error: unexpected argument '-x' found
  tip: to pass '-x' as a value, use '-- -x'
exit code: 2
```

With `--`, the special prompt of the Claude Code test arrived unchanged in the `prompt` field of `UserPromptSubmit`.

The rollout file has the newer format: `session_meta` (`originator: codex-tui`, `source: cli`), then `event_msg` entries with `item_completed` (`UserMessage`, `AgentMessage`) and `task_complete.last_agent_message`.

### Does SessionStart give the session ID before the prompt event?

Yes. `SessionStart` came 2 s to 3 s before `UserPromptSubmit` in each run, with the same `session_id` and `transcript_path`.

```json
{"session_id":"01a23ecf-1e4e-7090-8f52-fb3f02313ae0",
 "transcript_path":"~/.codex/sessions/2026/12/04/rollout-2026-12-04T15-08-10-01a23ecf-1e4e-7090-8f52-fb3f02313ae0.jsonl",
 "cwd":"<worktree>/dist/ovs-spike-2","hook_event_name":"SessionStart",
 "model":"...","permission_mode":"default","source":"startup"}
```

`SessionStart` fires when the first turn starts, not when the process starts:

- `codex` with no prompt: no hook event in 40 s. The rollout file name shows that the session ID existed from the start.
- A prompt typed after those 40 s: `SessionStart` came less than 2 s after the Enter key, and `UserPromptSubmit` 2.1 s after that.
- With a prompt argument: process start to `SessionStart` 5.6 s, to `UserPromptSubmit` 8.9 s.

### `codex resume <session-id>` from the directory of the session: does it resume with no question?

Yes. The TUI showed the old turns and an empty input line. Exit code 0 at `/quit`.

- No `SessionStart` came in the pane environment, before or after a typed prompt. The turn ran in the shared background server.
- `/quit` then printed `Disconnected from this task. Any running work continues.` and `To reconnect, run: codex resume <id>`.
- After that, `codex resume --no-daemon <id>` showed `This conversation is open in another app. Close it there and press R to continue here.`

### Not trusted directory (extra observation)

`codex -- <prompt>` in the new temporary git repository showed a dialog and held the prompt:

```
  Trust this folder? Codex can read, edit, and run files here, ... Your trust decision will be saved.
› 1. Trust and continue
  2. Back to Agent Command Center
```

- The default choice is `Trust and continue`.
- `-c 'projects."<dir>".trust_level="trusted"'` did not remove the dialog.
- The dialog was not accepted, for the same reason as for Claude Code.

## Both: resume from the worktree root when the session started in a subdirectory

### Claude Code

`claude --resume <id>` works with no question. The session started in `<worktree>/dist/ovs-spike-2/sub`.

| Current directory | Result |
| --- | --- |
| `<worktree>/dist/ovs-spike-2` (parent) | Resumed. `SessionStart` with `source: resume`. |
| `<worktree>` (worktree root) | Resumed. `SessionStart` with `source: resume`. A new prompt ran. |

The transcript stays in the project directory of the first `cwd`. The `SessionStart` payload of the resume names a file that does not exist:

```
SessionStart      cwd: <worktree>   transcript_path: ~/.claude/projects/<slug of worktree>/99a329ca-....jsonl          (no such file)
UserPromptSubmit  cwd: <worktree>   transcript_path: ~/.claude/projects/<slug of worktree>-dist-ovs-spike-2-sub/99a329ca-....jsonl
Stop              cwd: <worktree>   transcript_path: ~/.claude/projects/<slug of worktree>-dist-ovs-spike-2-sub/99a329ca-....jsonl
```

The resume `SessionStart` payload has no `model` key. It has `context_tokens`, `seconds_since_last_response`, `prompt_cache_likely_expired` and `estimated_cache_write_usd`.

Not checked: a resume from a directory outside the repository of the session.

### Codex

`codex resume <id>` from another directory asks a question. The session started in `<worktree>/dist/ovs-spike-2`, and the current directory was `<worktree>`.

```
  Working directory · resume
  Session = latest cwd recorded in the resumed session
  Current = your current working directory
› 1. Use session directory (<worktree>/dist/ovs-spike-2)
  2. Use current directory (<worktree>)
  3. Always use session directory
  4. Always use current directory
  enter continue · esc use session · ⌃c quit
```

- Esc resumed the session in the session directory.
- `codex resume <id> -C <session directory>` from `<worktree>` resumed with no question.

## Differences from the assumed argv forms

Assumed: `claude --session-id <uuid> --name <name> -- <prompt>` and `codex -- <prompt>`.

1. Claude Code: the form works, but only for the first start. A second start with the same `--session-id` fails with `Session ID <uuid> is already in use.` after the transcript exists.
2. Claude Code: `--session-id` together with `--resume` is an error unless `--fork-session` is given. A restart must use `claude --resume <uuid>`.
3. Claude Code: a trust dialog holds the prompt, fires no hook, and has `No, exit` as the default choice.
4. Claude Code: on a resume from another directory, the `transcript_path` of `SessionStart` is not the real file. `UserPromptSubmit` and `Stop` have the real file.
5. Codex: the form works, but the session runs in the shared background server. Hook commands then do not get the pane environment. `--no-daemon` or a `-c` override keeps the session in the pane process.
6. Codex: `SessionStart` fires at the first turn. A launch with no prompt gives no hook event until the user sends a prompt.
7. Codex: each first prompt starts a second, hidden title session in the same directory. Its hooks have `transcript_path: null` and a prompt that contains the user prompt.
8. Codex: `codex resume <id>` asks for the working directory when the current directory is not the session directory. `-C <session directory>` prevents the question.
9. Codex: a trust dialog holds the prompt, and `Trust and continue` is the default choice.
