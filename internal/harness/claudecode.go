package harness

import (
	"crypto/rand"
	"fmt"
)

// claudeCodeHarness implements Harness for the Claude Code CLI coding agent.
//
// # Resume mechanism (claude --help, step 2)
//
// Claude Code takes no directory positional argument; it operates on the
// process CWD. The caller must set the process working directory to the
// worktree before exec-ing the returned argv.
//
//   - Fresh launch (empty token): argv = ["claude"]
//   - Resume a specific session (non-empty token = session UUID from roster):
//     argv = ["claude", "--resume", "<token>"]
//   - New session from a LaunchSpec:
//     argv = ["claude", "--session-id", "<uuid>", "--name", "<name>", "--", "<prompt>"]
//     (testdata/launch/README.md). It works once for each session ID: after
//     the transcript exists the same argv fails with "already in use", so a
//     later start must use --resume.
//
// Note: a compacted or deleted session UUID passed to --resume may error rather
// than fall back to a fresh session — a known limitation matching codex's
// resume convention. Empty token always means fresh launch.
//
// # Live-status capability
//
// Claude Code advertises its running state via mDNS, which cogitator's
// discovery layer consumes. LiveStatus is true.
type claudeCodeHarness struct{}

// KindClaudeCode is the stable Kind string for the Claude Code harness.
const KindClaudeCode Kind = "claude-code"

func init() {
	DefaultRegistry.register(claudeCodeHarness{})
}

// Kind returns "claude-code".
func (claudeCodeHarness) Kind() Kind { return KindClaudeCode }

// Capabilities reports LiveStatus = true because Claude Code advertises its
// running state via mDNS, which cogitator's discovery layer consumes.
func (claudeCodeHarness) Capabilities() Capabilities {
	return Capabilities{LiveStatus: true, FirstPrompt: true, SessionIDAtLaunch: true, NameAtLaunch: true}
}

// LaunchArgv returns the argv to launch or resume Claude Code in a worktree.
//
// The caller must set the process working directory to worktree before exec-ing
// the returned argv; Claude Code uses the CWD as its project root and does not
// accept a directory positional argument.
//
// When token is non-empty it is treated as a session UUID and passed via
// --resume <token>. When token is empty, Claude Code starts a fresh session.
func (claudeCodeHarness) LaunchArgv(_ string, token ResumeToken) []string {
	if token != "" {
		return []string{"claude", "--resume", token}
	}
	return []string{"claude"}
}

const claudeSessionIDFlag = "--session-id"

// LaunchArgvWith returns the argv that starts a new Claude Code session with
// the session ID, name and first prompt of spec. A spec with no session ID
// gets a random UUID v4, which Claude Code requires as the ID format.
func (claudeCodeHarness) LaunchArgvWith(_ string, spec LaunchSpec) (argv []string, sessionID string) {
	sessionID = spec.SessionID
	if sessionID == "" {
		sessionID = newUUIDv4()
	}

	argv = []string{"claude", claudeSessionIDFlag, sessionID}
	if spec.Name != "" {
		argv = append(argv, "--name", spec.Name)
	}

	return appendPrompt(argv, spec.Prompt), sessionID
}

func (h claudeCodeHarness) resumeArgv(launchArgv []string) (argv []string, ok bool) {
	if len(launchArgv) < 3 || launchArgv[0] != "claude" || launchArgv[1] != claudeSessionIDFlag {
		return nil, false
	}

	return h.LaunchArgv("", launchArgv[2]), true
}

func newUUIDv4() string {
	var id [16]byte
	// crypto/rand.Read never fails: it aborts the program instead.
	_, _ = rand.Read(id[:])

	id[6] = id[6]&0x0f | 0x40
	id[8] = id[8]&0x3f | 0x80

	return fmt.Sprintf("%x-%x-%x-%x-%x", id[0:4], id[4:6], id[6:8], id[8:10], id[10:16])
}
