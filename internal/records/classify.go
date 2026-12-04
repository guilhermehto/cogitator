package records

import (
	"github.com/guilhermehto/cogitator/internal/harness"
	"github.com/guilhermehto/cogitator/internal/provider"
)

// Class tells whether a session gets a record.
type Class string

const (
	// ClassInteractive is a session that a user drives in a terminal.
	ClassInteractive Class = "interactive"
	// ClassExcluded is a headless run, a subagent or a helper session.
	ClassExcluded Class = "excluded"
	// ClassUnknown is a session whose markers are absent or not known. It
	// gets no record until a later event or the transcript tells its class.
	ClassUnknown Class = "unknown"
)

// SourceSubagent is the source value that a provider or a transcript reader
// sets for a subagent: a Claude Code payload that carries agent_id, or a Codex
// rollout whose payload.source is an object.
const SourceSubagent = "subagent"

// Classify tells the class of a session from the markers that the hook
// payload captures name (internal/claudecode/testdata/hooks/README.md and
// internal/codex/testdata/hooks/README.md). It serves live capture and
// import.
//
// source is the class marker, see provider.TurnEvent.Source. transcriptPath
// is the transcript path of the session, empty when the harness gave none.
func Classify(kind harness.Kind, source, transcriptPath string) Class {
	switch kind {
	case harness.KindClaudeCode:
		return classifyClaudeCode(source)
	case harness.KindCodex:
		return classifyCodex(source, transcriptPath)
	default:
		return ClassUnknown
	}
}

// ExcludedReason tells why a session of class has no record:
// provider.ExcludedSubagent or provider.ExcludedHeadless. It is empty when
// class is not ClassExcluded. source is the marker that Classify got.
func ExcludedReason(class Class, source string) string {
	if class != ClassExcluded {
		return ""
	}
	if source == SourceSubagent {
		return provider.ExcludedSubagent
	}
	return provider.ExcludedHeadless
}

func classifyClaudeCode(entrypoint string) Class {
	switch entrypoint {
	case "cli":
		return ClassInteractive
	case "sdk-cli", SourceSubagent:
		return ClassExcluded
	default:
		return ClassUnknown
	}
}

func classifyCodex(rolloutSource, transcriptPath string) Class {
	// The session that Codex starts to write a thread title has no rollout.
	if transcriptPath == "" {
		return ClassExcluded
	}

	switch rolloutSource {
	case "cli", "vscode":
		return ClassInteractive
	case "exec", SourceSubagent:
		return ClassExcluded
	default:
		return ClassUnknown
	}
}
