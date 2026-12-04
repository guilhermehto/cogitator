## Errors

The exit code of a command is the class of its outcome. An error document has the same
class in `error.class`.

| Exit | Class         | Meaning                                       | What to do                                                    |
| ---- | ------------- | --------------------------------------------- | ------------------------------------------------------------- |
| 0    | `ok`          | success                                       | read the payload                                              |
| 1    | `failed`      | the command started and failed                | report `error.message`; do not run the command again          |
| 2    | `usage`       | bad arguments; nothing changed                | correct the command with the usage in `error.hint`            |
| 3    | `unavailable` | the command needs the TUI and cannot reach it | see the codes below                                           |
| 4    | `not_found`   | no session has this handle                    | search again; do not guess a handle                           |
| 5    | `ambiguous`   | `error.candidates` lists the choices          | show the candidates and ask the user                          |
| 6    | `refused`     | a rule refused the request; nothing changed   | tell the user the reason in `error.code`; do not go around it |
| 7    | `retry`       | the TUI is busy; the same command is safe     | run the same command again                                    |

Codes of the class `unavailable`:

- `not_running`: no TUI runs. Ask the user to start cogitator.
- `unreachable`: this process must not connect to the feed socket. `error.hint` names the
  socket to allow in the sandbox.
- `tui_outdated`: the TUI is older than the command. Ask the user to start cogitator again.

Retry rule: run a command again only when `error.retry` is `same_command`. Run the same
command with the same arguments, 2 more times at most. When `error.retry` is `none`, do not
repeat the command: report the error, or change the request.
