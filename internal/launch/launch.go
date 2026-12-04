// Package launch holds the sequences that create a worktree or a workspace
// session and launch a harness in a multiplexer window. The TUI key handlers
// and the feed service both call it, so it returns plain results and must not
// import bubbletea or internal/ui.
package launch

import (
	"github.com/guilhermehto/cogitator/internal/harness"
	"github.com/guilhermehto/cogitator/internal/mux"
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
}

// Options controls how a launch selects its window.
type Options struct {
	Mode        mux.LaunchMode
	DefaultKind string
	// Client is the multiplexer client that the select moves; empty selects
	// for the current client.
	Client string
	// Focus is true for every caller today. Jump moves the focus regardless
	// of its value: a launch that keeps the focus is not implemented yet.
	Focus bool
}

// Result reports what a launch did. It is valid together with a non-nil
// error: a failure after a partial success keeps the fields of the steps that
// succeeded, and nothing is rolled back.
type Result struct {
	Dir      string
	Launched bool
	// HarnessKind is the harness that CreateWorktree launched. Jump sets it
	// only when a configured default overrode the target's recorded harness.
	HarnessKind string
	SessionID   string
	Window      mux.Target
	FocusMoved  bool
}

// Argv resolves the harness launch argv for target. A configured,
// already-validated default kind overrides the target's recorded harness
// unless HarnessAuthoritative is set; overrideKind is the new kind when an
// override happened and empty otherwise, so callers upsert the roster only on
// a real switch. Falls back to opencode when the harness cannot be resolved.
func Argv(target Target, harnesses Harnesses, defaultKind string) (argv []string, overrideKind harness.Kind) {
	kind := kindOrOpenCode(target.Harness)
	if !target.HarnessAuthoritative && defaultKind != "" && harness.Kind(defaultKind) != kind {
		kind = harness.Kind(defaultKind)
		overrideKind = kind
	}

	// On an override the target's ResumeToken belongs to the previous harness
	// and is invalid for the new one; start a fresh session.
	token := target.ResumeToken
	if overrideKind != "" {
		token = ""
	}

	return harnessArgv(harnesses, kind, target.Dir, token), overrideKind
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

	argv, overrideKind := Argv(target, harnesses, opts.DefaultKind)

	window, findErr := backend.FindWindowByDir(target.Dir)
	if findErr != nil {
		created, err := backend.EnsureWindow(target.Dir, target.Name, argv, opts.Mode)
		if err != nil {
			return result, err
		}
		result.Launched = true
		result.HarnessKind = string(overrideKind)
		return selectWindow(backend, result, created, opts.Mode, opts.Client)
	}

	// When liveness cannot be determined, select anyway.
	alive, aliveErr := backend.WindowProcessAlive(window)
	if aliveErr != nil || alive {
		return selectWindow(backend, result, window, opts.Mode, opts.Client)
	}

	if err := backend.RelaunchInWindow(window, argv); err != nil {
		return result, err
	}
	result.Launched = true
	result.HarnessKind = string(overrideKind)
	return selectWindow(backend, result, window, opts.Mode, opts.Client)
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

func harnessArgv(harnesses Harnesses, kind harness.Kind, dir string, token harness.ResumeToken) []string {
	if harnesses != nil {
		if h, err := harnesses.Get(kind); err == nil {
			if argv := h.LaunchArgv(dir, token); len(argv) > 0 {
				return argv
			}
		}
	}
	return []string{"opencode", "--mdns", dir}
}
