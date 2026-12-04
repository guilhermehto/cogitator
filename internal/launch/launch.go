// Package launch holds the sequences that create a worktree or a workspace
// session and launch a harness in a multiplexer window. The TUI key handlers
// and the feed service both call it, so it returns plain results and must not
// import bubbletea or internal/ui.
package launch

import (
	"errors"
	"fmt"

	"github.com/guilhermehto/cogitator/internal/harness"
	"github.com/guilhermehto/cogitator/internal/mux"
	"github.com/guilhermehto/cogitator/internal/settings"
)

// Harnesses resolves a harness kind to its implementation.
type Harnesses interface {
	Get(kind harness.Kind) (harness.Harness, error)
}

// Target identifies the directory a harness runs in and how to launch it.
type Target struct {
	Dir  string
	Name string
	// Harness is the recorded harness kind; empty means opencode.
	Harness string
	// HarnessAuthoritative stops a configured default kind from overriding
	// Harness.
	HarnessAuthoritative bool
	// ResumeToken resumes a specific session; empty lets the harness resume
	// its most recent session for Dir or launch fresh.
	ResumeToken string
	// SessionDir is the directory that the session of ResumeToken ran in, when
	// that is not Dir. Empty means the session ran in Dir.
	SessionDir string
	// Tools are the only built-in tools of each session of the target, new or
	// resumed; empty keeps the tools of the harness. A harness that cannot
	// limit its tools ignores it.
	Tools []string
}

// Options controls how a launch selects its window.
type Options struct {
	Mode        mux.LaunchMode
	DefaultKind string
	// Client is the multiplexer client that the select moves; empty selects
	// for the current client.
	Client string
	// Focus moves the client to the window of the launch. Start and
	// CreateWorktree obey it; Jump always selects.
	Focus bool
	// Spec starts a new session with a first prompt, a session ID or a name.
	// It takes effect only when the harness is launched: a window whose
	// harness still runs is selected as it is, and Result.Launched stays
	// false. The zero value launches as a jump always did.
	Spec harness.LaunchSpec
}

// ModeFor maps the configured launch mode to the multiplexer mode of a
// launch. Only LaunchWindow gives a window: each other value, the empty
// default too, gives a session.
func ModeFor(configured settings.LaunchMode) mux.LaunchMode {
	if configured == settings.LaunchWindow {
		return mux.ModeWindow
	}
	return mux.ModeSession
}

// ErrSpecNeedsNewSession reports a launch spec for a target that resumes a
// session. A spec describes a new session, so neither side can win silently.
var ErrSpecNeedsNewSession = errors.New("launch: a launch spec cannot resume a session")

// Result reports what a launch did. It is valid together with a non-nil
// error: a failure after a partial success keeps the fields of the steps that
// succeeded, and nothing is rolled back.
type Result struct {
	Dir      string
	Launched bool
	// HarnessKind is the harness that CreateWorktree launched. Jump sets it
	// only when a configured default overrode the target's recorded harness.
	HarnessKind string
	// SessionID is the session ID that the launch fixed through Options.Spec.
	// It is empty when the harness chooses its own ID.
	SessionID string
	// PromptFile is the one-shot file that holds the first prompt until the
	// pane command takes it. It is empty for a launch with no prompt.
	PromptFile string
	Window     mux.Target
	FocusMoved bool
}

// Argv resolves the harness launch argv for target. A configured,
// already-validated default kind overrides the target's recorded harness
// unless HarnessAuthoritative is set; overrideKind is the new kind when an
// override happened and empty otherwise, so callers upsert the roster only on
// a real switch. Falls back to opencode when the harness cannot be resolved.
func Argv(target Target, harnesses Harnesses, defaultKind string) (argv []string, overrideKind harness.Kind) {
	kind, token, overrideKind := launchKind(target, defaultKind)

	return harnessArgv(harnesses, kind, target, token), overrideKind
}

// launchKind resolves the harness kind and the resume token of a launch.
// overrideKind is the default kind when it overrode the target's recorded
// harness, and empty otherwise.
func launchKind(target Target, defaultKind string) (kind harness.Kind, token harness.ResumeToken, overrideKind harness.Kind) {
	kind = kindOrOpenCode(target.Harness)
	if target.HarnessAuthoritative || defaultKind == "" || harness.Kind(defaultKind) == kind {
		return kind, target.ResumeToken, ""
	}

	// On an override the target's ResumeToken belongs to the previous harness
	// and is invalid for the new one; start a fresh session.
	return harness.Kind(defaultKind), "", harness.Kind(defaultKind)
}

// harnessCommand is the harness command line of one launch.
type harnessCommand struct {
	// argv never holds the prompt.
	argv         []string
	prompt       string
	sessionID    string
	overrideKind harness.Kind
}

func newHarnessCommand(target Target, harnesses Harnesses, opts Options) (harnessCommand, error) {
	if opts.Spec.IsZero() {
		argv, overrideKind := Argv(target, harnesses, opts.DefaultKind)
		return harnessCommand{argv: argv, overrideKind: overrideKind}, nil
	}

	kind, token, overrideKind := launchKind(target, opts.DefaultKind)
	if token != "" {
		return harnessCommand{}, ErrSpecNeedsNewSession
	}

	argv, sessionID, err := newSessionArgv(harnesses, kind, target.Dir, specWithin(target, opts.Spec))
	if err != nil {
		return harnessCommand{}, err
	}

	command := harnessCommand{argv: argv, sessionID: sessionID, overrideKind: overrideKind}
	if opts.Spec.Prompt == "" {
		return command, nil
	}

	// The prompt leaves the argv here, so the contract of PromptLauncher is
	// checked: a prompt in another position would reach the multiplexer.
	last := len(argv) - 1
	if last < 0 || argv[last] != opts.Spec.Prompt {
		return harnessCommand{}, fmt.Errorf("launch: harness %s did not put the first prompt last", kind)
	}
	command.argv, command.prompt = argv[:last], argv[last]

	return command, nil
}

// specWithin returns spec with the tool limit of target. The limit of the
// target wins, so a spec cannot give a session more tools than its target has.
func specWithin(target Target, spec harness.LaunchSpec) harness.LaunchSpec {
	if len(target.Tools) > 0 {
		spec.Tools = target.Tools
	}

	return spec
}

// start runs the command in the pane that open creates or revives, and
// records the launch in result.
func (c harnessCommand) start(result Result, open func(argv []string) (mux.Target, error)) (Result, mux.Target, error) {
	argv, promptFile, err := c.paneArgv()
	if err != nil {
		return result, "", err
	}

	window, err := open(argv)
	if err != nil {
		discardPromptFile(promptFile)
		return result, "", err
	}

	result.Launched = true
	result.HarnessKind = string(c.overrideKind)
	result.SessionID = c.sessionID
	result.PromptFile = promptFile

	return result, window, nil
}

// Jump moves the client to the window of target and makes sure a harness runs
// there:
//
//   - window alive: Select
//   - window dead: RelaunchInWindow → Select
//   - no window: EnsureWindow → Select
//
// It asks the multiplexer instead of trusting the caller's cached state. A
// running target can be stale if its process or window died before the next
// discovery update, so every resumable target takes the same recovery path.
func Jump(backend mux.Backend, harnesses Harnesses, target Target, opts Options) (Result, error) {
	result := Result{Dir: target.Dir}
	if backend == nil || !backend.Available() {
		return result, mux.ErrNotAvailable
	}

	command, err := newHarnessCommand(target, harnesses, opts)
	if err != nil {
		return result, err
	}

	window, findErr := backend.FindWindowByDir(target.Dir)
	if findErr != nil {
		launched, created, err := command.start(result, func(argv []string) (mux.Target, error) {
			return backend.EnsureWindow(target.Dir, target.Name, argv, opts.Mode)
		})
		if err != nil {
			return launched, err
		}
		return selectWindow(backend, launched, created, opts.Mode, opts.Client)
	}

	// When liveness cannot be determined, select anyway.
	alive, aliveErr := backend.WindowProcessAlive(window)
	if aliveErr != nil || alive {
		return selectWindow(backend, result, window, opts.Mode, opts.Client)
	}

	launched, _, err := command.start(result, func(argv []string) (mux.Target, error) {
		return window, backend.RelaunchInWindow(window, argv)
	})
	if err != nil {
		return launched, err
	}
	return selectWindow(backend, launched, window, opts.Mode, opts.Client)
}

// selectWindow moves client to window. In session mode the multiplexer
// switches to the session and restores its last-active window; in window mode
// it focuses the exact window.
func selectWindow(backend mux.Backend, result Result, window mux.Target, mode mux.LaunchMode, client string) (Result, error) {
	result.Window = window
	if err := backend.Select(window, mode, client); err != nil {
		return result, err
	}
	result.FocusMoved = true
	return result, nil
}

func kindOrOpenCode(kind string) harness.Kind {
	if kind == "" {
		return harness.KindOpenCode
	}
	return harness.Kind(kind)
}

func harnessArgv(harnesses Harnesses, kind harness.Kind, target Target, token harness.ResumeToken) []string {
	if harnesses != nil {
		if h, err := harnesses.Get(kind); err == nil {
			if argv := launchOrResumeArgv(h, target, token); len(argv) > 0 {
				return harness.LimitTools(h, argv, target.Tools)
			}
		}
	}
	return fallbackArgv(target.Dir)
}

// launchOrResumeArgv names the session directory of target for a harness that
// needs it to resume from another directory. token is the resume token that
// survived a harness override, so it wins over target.ResumeToken.
func launchOrResumeArgv(h harness.Harness, target Target, token harness.ResumeToken) []string {
	resumer, namesSessionDir := h.(harness.SessionDirResumer)
	if namesSessionDir && token != "" && target.SessionDir != "" {
		return resumer.ResumeArgvIn(target.SessionDir, token)
	}

	return h.LaunchArgv(target.Dir, token)
}

// newSessionArgv resolves the argv of a new session from spec. A harness that
// cannot be resolved launches the opencode fallback, which takes no prompt.
func newSessionArgv(harnesses Harnesses, kind harness.Kind, dir string, spec harness.LaunchSpec) (argv []string, sessionID string, err error) {
	if harnesses != nil {
		if h, err := harnesses.Get(kind); err == nil {
			return harness.NewSessionArgv(h, dir, spec)
		}
	}

	if spec.Prompt != "" {
		return nil, "", fmt.Errorf("%w: %s", harness.ErrFirstPromptUnsupported, kind)
	}

	return fallbackArgv(dir), "", nil
}

func fallbackArgv(dir string) []string {
	return []string{"opencode", "--mdns", dir}
}
