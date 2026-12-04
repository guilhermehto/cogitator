package launch

import (
	"errors"

	"github.com/guilhermehto/cogitator/internal/mux"
)

// Start launches the harness of target in a new window for target.Dir, a
// directory that exists already. With opts.Focus it then moves the client to
// that window. Without it, no client moves when the backend can avoid that,
// and Result.FocusMoved tells when it could not.
//
// Start runs nothing in a window that exists for the directory, dead or
// alive: Result.Launched is false and Result.Window is that window. Jump is
// the call that revives a window.
func Start(backend mux.Backend, harnesses Harnesses, target Target, opts Options) (Result, error) {
	result := Result{Dir: target.Dir}
	if backend == nil || !backend.Available() {
		return result, mux.ErrNotAvailable
	}

	command, err := newHarnessCommand(target, harnesses, opts)
	if err != nil {
		return result, err
	}

	started, err := command.startUnlessWindowExists(backend, result, target, opts)
	if err != nil || !opts.Focus {
		return started, err
	}

	return selectWindow(backend, started, started.Window, opts.Mode, opts.Client)
}

func (c harnessCommand) startUnlessWindowExists(backend mux.Backend, result Result, target Target, opts Options) (Result, error) {
	existing, err := backend.FindWindowByDir(target.Dir)
	if err == nil {
		result.Window = existing
		return result, nil
	}
	if !errors.Is(err, mux.ErrWindowNotFound) {
		return result, err
	}

	launched, err := c.startInNewWindow(backend, result, target, opts)
	if err != nil {
		return launched, err
	}

	return withdrawIfSessionReused(backend, result, launched, opts.Mode), nil
}

// startInNewWindow runs the command in the window that the backend opens for
// target.Dir. Without opts.Focus, Result.FocusMoved tells that the backend
// could not open the window in the background.
func (c harnessCommand) startInNewWindow(backend mux.Backend, result Result, target Target, opts Options) (Result, error) {
	openWindow, takesFocus := windowOpener(backend, opts)

	launched, window, err := c.start(result, func(argv []string) (mux.Target, error) {
		return openWindow(target.Dir, target.Name, argv, opts.Mode)
	})
	if err != nil {
		return launched, err
	}

	launched.Window = window
	launched.FocusMoved = takesFocus

	return launched, nil
}

type openWindowFunc func(dir, name string, argv []string, mode mux.LaunchMode) (mux.Target, error)

// windowOpener picks the backend call that opens the window of a launch.
// takesFocus reports a call that moves a client although the launch must keep
// the focus: a new window of a backend that is no mux.BackgroundLauncher. A
// new session never takes a client.
func windowOpener(backend mux.Backend, opts Options) (open openWindowFunc, takesFocus bool) {
	if opts.Focus {
		return backend.EnsureWindow, false
	}

	if launcher, ok := backend.(mux.BackgroundLauncher); ok {
		return launcher.EnsureWindowBackground, false
	}

	return backend.EnsureWindow, opts.Mode == mux.ModeWindow
}

// withdrawIfSessionReused returns notLaunched with the window of launched
// when the multiplexer ran nothing: it can reuse a session that has the name
// of the new one, and such a session has no window for the directory. Only a
// session has a name that another one can hold, so window mode needs no check.
func withdrawIfSessionReused(backend mux.Backend, notLaunched, launched Result, mode mux.LaunchMode) Result {
	if mode != mux.ModeSession {
		return launched
	}

	if _, err := backend.FindWindowByDir(launched.Dir); !errors.Is(err, mux.ErrWindowNotFound) {
		return launched
	}

	discardPromptFile(launched.PromptFile)
	notLaunched.Window = launched.Window

	return notLaunched
}
