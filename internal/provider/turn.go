package provider

import (
	"time"

	"github.com/guilhermehto/cogitator/internal/harness"
)

// TurnKind names the moment of a session that a TurnEvent reports.
type TurnKind string

const (
	TurnStart  TurnKind = "start"
	TurnPrompt TurnKind = "prompt"
	TurnReply  TurnKind = "reply"
	TurnEnd    TurnKind = "end"
)

// TurnEvent is one live moment of a session, taken from a hook frame.
type TurnEvent struct {
	Harness        harness.Kind
	SessionID      string
	Dir            string
	TranscriptPath string

	// Source is the class marker of the session, not the start reason that
	// the hook payload calls "source". Claude Code: the value of
	// CLAUDE_CODE_ENTRYPOINT ("cli", "sdk-cli"). Codex: payload.source of
	// line 1 of the rollout ("cli", "exec"), or "subagent" when that value is
	// an object. A payload that carries agent_id also gets "subagent".
	Source string

	// Text is the prompt for TurnPrompt and the reply for TurnReply.
	Text string
	Kind TurnKind
	At   time.Time
}

// TurnSink receives turn events. Turn must not block: the hook listener
// serves one frame at a time.
type TurnSink interface {
	Turn(TurnEvent)
}

// Turn is one stored prompt or reply.
type Turn struct {
	At        time.Time `json:"at,omitzero"`
	Text      string    `json:"text"`
	Truncated bool      `json:"truncated"`
}

// History is what a transcript reader knows about one session.
type History struct {
	Harness        string
	SessionID      string
	Dir            string
	TranscriptPath string

	// Class is "interactive", "excluded" or "unknown".
	Class string
	Title string

	// Prompts holds the first prompt and the last 5, oldest first, each
	// prompt one time. It holds all prompts when PromptCount is 6 or less.
	Prompts     []Turn
	PromptCount int
	LastReply   Turn

	StartedAt time.Time
	UpdatedAt time.Time
}
