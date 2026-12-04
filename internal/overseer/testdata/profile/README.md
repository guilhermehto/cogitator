# Overseer folder profile: observed Claude Code behaviour

This file records a spike. It ran real Claude Code sessions in a temporary folder with the overseer profile. `settings.json` in this directory is the profile that worked.

## Environment

- Claude Code 2.1.336, interactive sessions, macOS (Darwin 25.6.0), 2026-12-04.
- The folder was outside all git repositories. No parent folder was trusted.
- The sessions ran in a private tmux server (tmux 3.6a) with a clean environment.
- `cogitator` was a stub script first on `PATH`. The installed binary starts the TUI on an unknown first word, so it was not safe to call.
- User settings: `permissions.defaultMode` is `auto`. There is no `permissions.allow`, no `permissions.deny` and no `sandbox.network.allowUnixSockets`.
- Organization-managed settings apply on this machine. The parts that changed the results:
  - `allowManagedPermissionRulesOnly: true`
  - `sandbox.enabled: true`, with one path in `sandbox.network.allowUnixSockets`
  - `permissions.allow` with `Edit`, `Write` and Bash rules such as `Bash(ls *)`, `Bash(python3 *)`, `Bash(mkdir *)`

## Result in short

The assumed profile does not work on this machine. Claude Code ignores `permissions.allow` and `permissions.deny` of the folder, because the managed settings permit managed rules only. A `PreToolUse` hook in the folder settings replaces the two lists. `permissions.defaultMode`, `sandbox.network.allowUnixSockets` and `hooks.SessionStart` work as assumed.

## Question 1: permissions

### Assumed profile (allow list, deny list, `dontAsk`, no `PreToolUse` hook)

The mode line showed `don't ask on`. No call showed a prompt.

| Call | Result |
| --- | --- |
| Bash `bd --version` (in the allow list) | Refused |
| Write tool, new file in the folder (in the deny list) | Ran. The file was written. |
| Read tool, file in the folder | Ran |
| Bash `echo $PATH` | Refused |
| `--allowedTools 'Bash(bd:*)'` on the command line, then `bd --version` | Refused. The flag has no effect. |
| `--tools 'Bash,Read,Glob,Grep,Skill'` on the command line | Works. The session has no Write, Edit, NotebookEdit, WebFetch or WebSearch tool. |

Refusal text: `Permission to use Bash has been denied because Claude Code is running in don't ask mode.`

The debug log shows the cause: `Replacing all allow rules for destination 'projectSettings' with 0 rule(s): []`. The same line exists for the deny rules.

Calls that the folder profile does not list, in `dontAsk` mode, when no hook decides:

| Call | Result |
| --- | --- |
| Bash `cogitator overseer`, `touch probe4.txt`, `cp .claude/settings.json copy.json` | Refused, no prompt |
| Bash `cogitator sessions list > out.txt`, `cogitator sessions list; touch probe5.txt` | Refused, no prompt |
| Read tool, file outside the folder | Refused, no prompt |
| Bash `date`, `ls -la`, `python3 -c "print(1)"`, `mkdir probe-dir` | Ran, no prompt. `mkdir` made the directory. |
| Skill tool | Ran |

Thus `dontAsk` alone does not refuse each command that is not in the list. The managed allow rules stay active, and they include commands that can write files.

### Profile that worked (`settings.json` in this directory)

A `PreToolUse` hook makes each decision. `dontAsk` stays as the second barrier.

| Call | Hook decision | Result |
| --- | --- | --- |
| Bash `bd --version`, `cogitator sessions list`, `cogitator standup` | `allow` | Ran, no prompt |
| Read tool, file outside the folder | `allow` | Ran, no prompt |
| Write tool | `deny` | Refused, no prompt: `PreToolUse:Write hook error: overseer gate: deny Write` |
| Bash `python3 -c "print(1)"`, `date` | `deny` | Refused, no prompt: `PreToolUse:Bash hook error: overseer gate: deny Bash` |

A hook `allow` runs a command in `dontAsk` mode. A hook `deny` is stronger than a managed allow rule.

The gate of the spike used these rules:

- Input on stdin: JSON with `tool_name` and `tool_input.command`.
- `Edit`, `Write`, `NotebookEdit`, `WebFetch`, `WebSearch`: `deny`.
- `Read`, `Glob`, `Grep`, `Skill`: `allow`.
- `Bash`: `allow` when the command is equal to a listed prefix or starts with the prefix and a space, and has none of the characters ``; & | ` $ < >`` or a newline. All other commands: `deny`.
- Output on stdout, exit code 0:

```json
{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"allow","permissionDecisionReason":"overseer gate: allow Bash"}}
```

In `settings.json`, `<bin> overseer gate` is the placeholder for that command, `<bin> overseer prime` for the marker script, and `<feed socket>` for the socket path. The tested allow prefixes were `cogitator sessions`, `cogitator standup` and `bd`.

## Question 2: `allowUnixSockets` and the sandbox

- Bash commands of the session ran in the sandbox. The managed settings turn it on.
- The lists merge. The sandbox section of the system prompt showed the folder path and the managed path together.
- The user settings have no `allowUnixSockets` list, so the merge was observed between the folder settings and the managed settings.
- A sandboxed command connected to the listed socket: `"connect":"ok"`.
- The same command with a socket that is not in the list failed: `connect: operation not permitted`.
- Symbolic links do not matter. A canonical path in the list (`/private/tmp/...`) also permits the `/tmp/...` form. A `/tmp/...` path in the list permits the two forms.

## Question 3: the `SessionStart` hook

The hook printed a marker with the event source. After each event, the session was asked to quote the hook output in its context.

| Event | `source` in the hook input | Output in the context | Session ID |
| --- | --- | --- | --- |
| First start | `startup` | Yes | New |
| `claude --continue` | `resume` | Yes. The older output of the session stays in the context too. | Same |
| `/clear` | `clear` | Yes | New |
| `/compact` | `compact` | Yes. The older output is gone. | Same |

- The model receives the text as `<system-reminder>SessionStart:<source> hook success: <stdout></system-reminder>`.
- The hook input has these fields: `session_id`, `transcript_path`, `cwd`, `scratchpad_dir`, `hook_event_name`, `source`, `model`.
- At the first start, the hook does not run before the user accepts the trust dialog.

Size limit: Claude Code removes the last newline and then counts UTF-16 code units. The limit is 10,000.

| Hook stdout | Result |
| --- | --- |
| 10,000 and 10,001 characters (9,999 and 10,000 after the trim) | Complete text in the context |
| 10,002, 12,000 and 30,000 characters | Replaced |
| 9,000 times `é` plus markers (9,031 characters, 18,031 bytes) | Complete text in the context |
| 6,000 emoji plus markers (6,023 code points, 12,023 UTF-16 code units) | Replaced |

A replaced output is a `<persisted-output>` block: `Output too large (9.8KB). Full output saved to: ~/.claude/projects/<project>/<session-id>/tool-results/hook-<id>-stdout.txt`, then `Preview (first 2KB):` with the first 2,000 characters.

The planned limit of 8,000 characters for `cogitator overseer prime` is safe only if the count is in UTF-16 code units. 8,000 emoji are 16,000 code units.

## Question 4: trust dialog

- The dialog shows at the first start in the folder.
- It names the 7 allow rules and the hooks of `.claude/settings.json`.
- The selected option is `No, exit`. Enter alone closes Claude Code.
- After `Yes, I trust this folder`, Claude Code stores `hasTrustDialogAccepted` for the folder in `~/.claude.json`.
- The next starts showed no dialog. A changed `settings.json` (a new hook, a new socket path) showed no dialog.

## Other observations

- Sessions of Claude Code 2.1.336 have no `Glob` tool and no `Grep` tool. The rules and the `--tools` names for them cause no error.
- The Bash tool takes `PATH` from the shell snapshot of the session. A bare `cogitator` resolves through that `PATH`, not through `<bin>`.
- The trust dialog text says that the folder "pre-approves 7 tool permissions". This is not true when the managed settings permit managed rules only.

## Not checked

- A machine with no managed settings. The plain allow and deny lists can work there. The test needs a second config directory, and that directory has no login.
- A merge with an `allowUnixSockets` list in the user settings. The spike must not change the user settings.
- Automatic compaction. Only `/compact` was run.
- The `Edit`, `NotebookEdit`, `WebFetch` and `WebSearch` tools. Only `Write` was called.
- A folder below a trusted parent folder.
