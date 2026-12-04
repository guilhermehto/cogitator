package claudecode

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/guilhermehto/cogitator/internal/hookipc"
)

// hookSocketFilename is the filename of the Unix-domain socket used by the
// Claude Code hook IPC. It is passed to hookipc.SocketPath to form the full
// path. Kept separate from the codex socket so both agents can run side-by-side.
const hookSocketFilename = "cogitator-claude-hook.sock"

// HookSocketPath returns the Unix-domain socket path used by both the
// claude-hook sender and the listener. It is the single source of truth for
// the path so both sides always agree.
//
// Preference order:
//  1. $XDG_RUNTIME_DIR/cogitator-claude-hook.sock
//  2. os.TempDir()/cogitator-claude-hook.sock
func HookSocketPath() string {
	return hookipc.SocketPath(hookSocketFilename)
}

// ErrListenerOwned is returned by hookipc.Listen when a live cogitator instance
// already owns the socket. Re-exported here so callers in the claudecode package
// do not need to import hookipc directly.
var ErrListenerOwned = hookipc.ErrListenerOwned

// ErrListenerUnavailable is returned (wrapped) by hookipc.SendHook when the
// hook listener socket cannot be dialled. Re-exported here so cmd/cogitator
// can check it without importing hookipc directly.
var ErrListenerUnavailable = hookipc.ErrListenerUnavailable

// entrypointEnv is the variable Claude Code sets in each hook process: "cli"
// for an interactive session, "sdk-cli" for `claude -p`. The payload has no
// such field. See testdata/hooks/README.md.
const entrypointEnv = "CLAUDE_CODE_ENTRYPOINT"

// SendHook reads all bytes from stdin, dials the Claude Code hook socket, and
// writes a length-framed message. The payload goes out with the entrypoint of
// the session and with its prompt and its reply cut to a frame-safe size. It
// delegates to hookipc.SendTurnHook with the claude socket path.
func SendHook(ctx context.Context, stdin io.Reader) error {
	return hookipc.SendTurnHook(ctx, HookSocketPath(), stdin, os.Getenv(entrypointEnv))
}

// ListenHooks binds the Claude Code hook socket and calls handler for each
// framed message received. It returns ErrListenerOwned when another live
// cogitator instance already owns the socket. Any other non-nil error is a
// fatal bind failure.
//
// The returned cleanup func stops the listener and unlinks the socket. It is
// safe to call multiple times.
func ListenHooks(ctx context.Context, handler func(raw []byte), logger *slog.Logger) (cleanup func(), err error) {
	return hookipc.Listen(ctx, HookSocketPath(), handler, logger)
}

// HookEvent is the parsed representation of a Claude Code lifecycle hook payload.
//
// Canonical stdin field names per the Claude Code hooks documentation:
//   - hook_event_name    — the lifecycle event name (PascalCase)
//   - session_id         — the session identifier
//   - cwd               — the working directory for the session
//   - notification_type  — present on Notification events (e.g. "permission_prompt")
//   - tool_name          — present on PreToolUse/PostToolUse events
//   - transcript_path    — the transcript file of the session
//   - source             — present on SessionStart events (e.g. "startup")
//   - prompt             — present on UserPromptSubmit events
//   - last_assistant_message — present on Stop events
//   - agent_id           — present on each event of a subagent
//
// The parser is defensive: it tries multiple candidate field names for each
// logical field so that a single correction here fixes all callers.
//
// The authoritative event→status mapping lives in provider.handleHookFrame.
// Known event names (PascalCase wire format from Claude Code):
// UserPromptSubmit, PreToolUse, PostToolUse → busy/active (Claude is generating)
// SessionStart → idle (session opened/resumed; parked at the prompt, not generating)
// Stop → idle (teardown: clear busy→idle, NOT row removal)
// SessionEnd → idle and ended (teardown: transcript persists; poll would resurrect a removed row)
// Notification with notification_type=permission_prompt → permission
// PermissionRequest → permission
type HookEvent struct {
	// EventName is the normalised event name (PascalCase, as sent by Claude Code).
	EventName string

	// SessionID is the session identifier (may be empty; callers fall back to CWD).
	SessionID string

	// CWD is the working directory for the session.
	CWD string

	// NotificationType is the value of the notification_type field, present on
	// Notification events (e.g. "permission_prompt").
	NotificationType string

	// ToolName is the name of the tool being invoked, present on PreToolUse and
	// PostToolUse events (e.g. "AskUserQuestion").
	ToolName string

	// PaneID is the multiplexer pane the hook ran in, if stamped.
	PaneID string

	// Prompt is the text of a UserPromptSubmit event. Claude Code also sends
	// the report of a subagent as a prompt; it starts with "<agent-message ".
	Prompt string

	// LastAssistantMessage is the last reply, present on Stop events.
	LastAssistantMessage string

	// TranscriptPath is the transcript file of the session. The file is absent
	// until the first Stop.
	TranscriptPath string

	// Source is the start reason of a SessionStart event (e.g. "startup"). It
	// is not the kind of session; Entrypoint is.
	Source string

	// Entrypoint is how Claude Code was started, if stamped: "cli" for an
	// interactive session, "sdk-cli" for `claude -p`.
	Entrypoint string

	// Child is true for an event of a subagent: the payload carries agent_id.
	// A subagent shares the session_id and the transcript of its parent.
	Child bool
}

// hookEventNames maps both PascalCase and snake_case wire names to a canonical
// PascalCase form. Unknown names are passed through as-is.
var hookEventNames = map[string]string{
	"SessionStart":       "SessionStart",
	"session_start":      "SessionStart",
	"UserPromptSubmit":   "UserPromptSubmit",
	"user_prompt_submit": "UserPromptSubmit",
	"PreToolUse":         "PreToolUse",
	"pre_tool_use":       "PreToolUse",
	"PostToolUse":        "PostToolUse",
	"post_tool_use":      "PostToolUse",
	"Stop":               "Stop",
	"stopped":            "Stop",
	"SessionEnd":         "SessionEnd",
	"session_end":        "SessionEnd",
	"Notification":       "Notification",
	"notification":       "Notification",
	"PermissionRequest":  "PermissionRequest",
	"permission_request": "PermissionRequest",
}

// ParseHookEvent parses a raw hook JSON payload into a HookEvent.
// Unknown fields are ignored; an unrecognised event name is stored as-is
// (no panic, no error). Returns an error only for malformed JSON.
//
// Field extraction is centralised here so live verification can correct field
// names in ONE place.
func ParseHookEvent(raw []byte) (HookEvent, error) {
	// Use a loose map to tolerate any field layout.
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return HookEvent{}, fmt.Errorf("claudecode hook: parse event JSON: %w", err)
	}

	ev := HookEvent{}

	// Event name: try hook_event_name, event, type (in that order).
	// hook_event_name is the canonical key per the Claude Code hooks docs.
	// Fallback candidates are kept for defensive tolerance.
	for _, key := range []string{"hook_event_name", "event", "type"} {
		if v, ok := m[key]; ok {
			var s string
			if err := json.Unmarshal(v, &s); err == nil && s != "" {
				if canonical, ok := hookEventNames[s]; ok {
					ev.EventName = canonical
				} else {
					ev.EventName = s
				}
				break
			}
		}
	}

	// Session ID: try session_id, sessionId, id.
	// session_id is the canonical key per the Claude Code hooks docs.
	// Fallback candidates are kept for defensive tolerance.
	for _, key := range []string{"session_id", "sessionId", "id"} {
		if v, ok := m[key]; ok {
			var s string
			if err := json.Unmarshal(v, &s); err == nil && s != "" {
				ev.SessionID = s
				break
			}
		}
	}

	// CWD: try cwd, directory.
	// cwd is the canonical key per the Claude Code hooks docs.
	// Fallback candidates are kept for defensive tolerance.
	for _, key := range []string{"cwd", "directory"} {
		if v, ok := m[key]; ok {
			var s string
			if err := json.Unmarshal(v, &s); err == nil && s != "" {
				ev.CWD = s
				break
			}
		}
	}

	// notification_type: present on Notification events.
	if v, ok := m["notification_type"]; ok {
		var s string
		if err := json.Unmarshal(v, &s); err == nil {
			ev.NotificationType = s
		}
	}

	// tool_name: present on PreToolUse/PostToolUse events.
	// Try tool_name, tool, toolName (first non-empty wins).
	for _, key := range []string{"tool_name", "tool", "toolName"} {
		if v, ok := m[key]; ok {
			var s string
			if err := json.Unmarshal(v, &s); err == nil && s != "" {
				ev.ToolName = s
				break
			}
		}
	}

	ev.PaneID = hookipc.PaneID(m)
	ev.Prompt = hookipc.StringField(m, "prompt")
	ev.LastAssistantMessage = hookipc.StringField(m, "last_assistant_message")
	ev.TranscriptPath = hookipc.StringField(m, "transcript_path")
	ev.Source = hookipc.StringField(m, "source")
	ev.Entrypoint = hookipc.Entrypoint(m)
	ev.Child = hookipc.StringField(m, "agent_id") != ""

	return ev, nil
}

// HasPermission reports whether this event signals a pending permission request.
// True for PermissionRequest events and Notification events with
// notification_type=permission_prompt.
func (e HookEvent) HasPermission() bool {
	switch e.EventName {
	case "PermissionRequest":
		return true
	case "Notification":
		return e.NotificationType == "permission_prompt"
	default:
		return false
	}
}

// IsQuestionTool reports whether this event is a PreToolUse for the
// AskUserQuestion tool — Claude's mechanism for asking the user a question
// mid-session. This is distinct from a real permission prompt.
func (e HookEvent) IsQuestionTool() bool {
	return e.EventName == "PreToolUse" && e.ToolName == "AskUserQuestion"
}
