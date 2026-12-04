// Package harness defines the harness-agnostic seam through which cogitator
// launches and resumes coding agents. Every harness (OpenCode, Claude Code,
// Codex, …) implements the Harness interface and registers itself in the
// package-level Registry.
//
// # Live-status capability
//
// Harnesses that can report whether an agent is currently running set
// Capabilities.LiveStatus = true. For those harnesses cogitator can show
// "running" vs "stopped" rows. Harnesses with LiveStatus = false are
// launch+jump-only this pass: rows render as "unknown" rather than a false
// "stopped". Adding live-status support for a new harness requires only a new
// Harness implementation plus a discovery provider; no changes to the launcher,
// roster, merge, or jump/resume call sites are needed.
//
// # Resume tokens
//
// ResumeToken is a string that MAY carry a session id but is treated as
// INFORMATIONAL/optional. OpenCode's session store is per-directory: launching
// in the same working directory automatically resumes the most-recent session
// for that directory (confirmed empirically in step 1; the DB keys sessions by
// their launch CWD). When a real session id is available (e.g. from the roster)
// it is passed as the token and used with --session <id>; when absent, the
// per-directory store handles resume automatically. Step 6's roster schema
// should record the session id as an optional field — not a required key.
//
// No import of bubbletea or internal/ui is permitted in this package.
package harness

import (
	"errors"
	"fmt"
)

// Kind is the stable string identifier for a harness (e.g. "opencode").
// It is stored in the roster and user config; changing a Kind is a breaking
// change to persisted data.
type Kind string

// Capabilities declares what a harness can report to cogitator at runtime.
type Capabilities struct {
	// LiveStatus is true when the harness advertises its running/stopped state
	// via a discovery mechanism (e.g. mDNS + SSE for OpenCode). When false,
	// cogitator cannot distinguish a running agent from a stopped one for this
	// harness; rows render as "unknown" until a discovery provider is added.
	LiveStatus bool
	// FirstPrompt is true when a launch argument can carry the first prompt of
	// a new session.
	FirstPrompt bool
	// SessionIDAtLaunch is true when the launch argv fixes the ID of the new
	// session, so the caller knows it before the harness reports it.
	SessionIDAtLaunch bool
	// NameAtLaunch is true when the launch argv names the new session.
	NameAtLaunch bool
}

// ResumeToken is an optional session identifier passed to LaunchArgv when
// resuming a stopped session. It MAY be a real session id (e.g. the value
// stored in the roster from a prior OpenCode session) or it MAY be empty.
//
// Design note (step-1 finding): OpenCode stores sessions keyed by the literal
// launch CWD. Launching in the same directory automatically resumes the most-
// recent session for that directory — no explicit token is required. When a
// token IS provided, it is used with --session <id> to resume a specific
// session rather than the most-recent one. The roster (step 6) should record
// the session id as an optional field, not a required key.
type ResumeToken = string

// Harness is the interface every coding-agent harness must implement.
//
// Implementations must be safe for concurrent use (they are stateless value
// types in practice, but the interface does not enforce this).
type Harness interface {
	// Kind returns the stable string identifier for this harness.
	Kind() Kind

	// Capabilities returns the runtime capabilities this harness exposes.
	Capabilities() Capabilities

	// LaunchArgv returns the argv (program + arguments, no shell) to launch
	// or resume the harness in the given worktree directory.
	//
	// worktree is the canonical absolute path to the worktree directory; the
	// caller is responsible for setting the process working directory to
	// worktree before exec-ing the returned argv.
	//
	// token is the ResumeToken for the session to resume. When empty, the
	// harness should launch fresh (or rely on its own per-directory store to
	// resume automatically). When non-empty, the harness should attempt to
	// resume the identified session.
	LaunchArgv(worktree string, token ResumeToken) []string
}

// LaunchSpec is what a new session starts with beyond the harness defaults.
// The zero value asks for a plain launch.
type LaunchSpec struct {
	// Prompt is the first prompt of the session.
	Prompt string
	// SessionID is the ID the session must get; empty lets the harness choose.
	SessionID string
	// Name is the display name of the session.
	Name string
	// Tools are the only built-in tools the session gets; empty keeps the
	// tools of the harness. A harness that cannot limit its tools ignores it.
	Tools []string
}

// IsZero reports whether s asks for a plain launch.
func (s LaunchSpec) IsZero() bool {
	return s.Prompt == "" && s.SessionID == "" && s.Name == "" && len(s.Tools) == 0
}

// PromptLauncher is the optional interface of a harness that starts a new
// session from a LaunchSpec.
type PromptLauncher interface {
	// LaunchArgvWith returns the argv that starts a new session from spec. A
	// non-empty spec.Prompt is always the last element, after a "--", so the
	// caller can move it out of the command line. sessionID is the ID the argv
	// fixes; it is empty when the harness cannot set one. Fields the harness
	// has no capability for are ignored.
	LaunchArgvWith(worktree string, spec LaunchSpec) (argv []string, sessionID string)
}

// SessionDirResumer is the optional interface of a harness that asks the user
// for a working directory when a session resumes from a directory it did not
// run in.
type SessionDirResumer interface {
	// ResumeArgvIn returns the argv that resumes the session of token, which
	// ran in sessionDir, from a process that starts in another directory.
	ResumeArgvIn(sessionDir string, token ResumeToken) []string
}

// ErrFirstPromptUnsupported reports a first prompt for a harness that cannot
// take one at launch.
var ErrFirstPromptUnsupported = errors.New("harness: no first prompt at launch")

// NewSessionArgv returns the argv that starts a new session of h from spec,
// and the session ID that argv fixes. An empty spec gives the plain launch
// argv. A name or session ID the harness cannot set is ignored; a prompt it
// cannot take is ErrFirstPromptUnsupported, because a session that silently
// starts without its prompt looks like a delivered dispatch.
func NewSessionArgv(h Harness, worktree string, spec LaunchSpec) (argv []string, sessionID string, err error) {
	if spec.IsZero() {
		return h.LaunchArgv(worktree, ""), "", nil
	}

	launcher, launchesWithSpec := h.(PromptLauncher)
	if spec.Prompt != "" && (!launchesWithSpec || !h.Capabilities().FirstPrompt) {
		return nil, "", fmt.Errorf("%w: %s", ErrFirstPromptUnsupported, h.Kind())
	}
	if !launchesWithSpec {
		return LimitTools(h, h.LaunchArgv(worktree, ""), spec.Tools), "", nil
	}

	argv, sessionID = launcher.LaunchArgvWith(worktree, spec)

	return argv, sessionID, nil
}

// appendPrompt puts prompt last, behind a "--": without it a prompt that
// starts with "-" is read as an option.
func appendPrompt(argv []string, prompt string) []string {
	if prompt == "" {
		return argv
	}

	return append(argv, "--", prompt)
}

// toolLimiter is implemented by a harness that can start a session with only
// some of its built-in tools.
type toolLimiter interface {
	// limitTools returns argv with the option that leaves the session only
	// tools. argv has no prompt and tools is not empty.
	limitTools(argv, tools []string) []string
}

// LimitTools returns argv, a launch or resume argv of h with no prompt, for a
// session that has only tools. An empty list keeps the tools of the harness,
// and a harness that cannot limit its tools returns argv as it is.
func LimitTools(h Harness, argv, tools []string) []string {
	limiter, limitsTools := h.(toolLimiter)
	if len(tools) == 0 || !limitsTools {
		return argv
	}

	return limiter.limitTools(argv, tools)
}

// launchResumer is implemented by a harness whose launch argv fixes the
// session ID. That argv starts the session only once, so a pane command that
// runs again must resume instead.
type launchResumer interface {
	// resumeArgv returns the argv that resumes the session launchArgv started.
	// ok is false when launchArgv is not a launch of this harness with a
	// session ID.
	resumeArgv(launchArgv []string) (argv []string, ok bool)
}

// Registry maps Kind strings to registered Harness implementations.
// Use the package-level DefaultRegistry for normal operation.
type Registry struct {
	harnesses map[Kind]Harness
}

// newRegistry returns an empty Registry.
func newRegistry() *Registry {
	return &Registry{harnesses: make(map[Kind]Harness)}
}

// register adds h to r. It panics if a harness with the same Kind is already
// registered (registration happens at init time; a duplicate is a programmer
// error, not a runtime condition).
func (r *Registry) register(h Harness) {
	k := h.Kind()
	if _, exists := r.harnesses[k]; exists {
		panic(fmt.Sprintf("harness: duplicate registration for kind %q", k))
	}
	r.harnesses[k] = h
}

// Get returns the Harness registered under kind, or an error if no harness
// with that kind has been registered.
func (r *Registry) Get(kind Kind) (Harness, error) {
	h, ok := r.harnesses[kind]
	if !ok {
		return nil, fmt.Errorf("harness: unknown kind %q", kind)
	}
	return h, nil
}

// Kinds returns the registered Kind values in an unspecified order.
// Callers that need a stable order (e.g. UI choosers) must sort the result.
func (r *Registry) Kinds() []Kind {
	out := make([]Kind, 0, len(r.harnesses))
	for k := range r.harnesses {
		out = append(out, k)
	}
	return out
}

// ResumeArgv returns the argv that resumes the session a LaunchArgvWith argv
// started, with or without its prompt. ok is false when no registered harness
// fixed a session ID in launchArgv.
func (r *Registry) ResumeArgv(launchArgv []string) (argv []string, ok bool) {
	for _, h := range r.harnesses {
		resumer, canResume := h.(launchResumer)
		if !canResume {
			continue
		}

		if argv, ok := resumer.resumeArgv(launchArgv); ok {
			return argv, true
		}
	}

	return nil, false
}

// DefaultRegistry is the package-level registry populated by init functions
// in each harness implementation file (e.g. opencode.go).
var DefaultRegistry = newRegistry()
