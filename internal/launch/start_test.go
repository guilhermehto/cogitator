package launch

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/guilhermehto/cogitator/internal/harness"
	"github.com/guilhermehto/cogitator/internal/mux"
)

var errList = errors.New("list windows failed")

// windowBackend keeps the window of each directory as a multiplexer does: a
// window that it opens is found by its directory afterwards. It is no
// mux.BackgroundLauncher.
type windowBackend struct {
	*fakeBackend

	windows map[string]mux.Target
	listErr error
	// reusesSession makes an open return a session that holds the name of the
	// new one: nothing runs, and no window is recorded for the directory.
	reusesSession bool
	paneArgv      []string
}

func emptyMultiplexer() *windowBackend {
	return &windowBackend{
		fakeBackend: &fakeBackend{created: "main:7"},
		windows:     map[string]mux.Target{},
	}
}

func multiplexerWithWindow(dir string, window mux.Target) *windowBackend {
	backend := emptyMultiplexer()
	backend.windows[dir] = window

	return backend
}

func (b *windowBackend) FindWindowByDir(dir string) (mux.Target, error) {
	b.commands = append(b.commands, "find "+dir)
	if b.listErr != nil {
		return "", b.listErr
	}

	window, found := b.windows[dir]
	if !found {
		return "", mux.ErrWindowNotFound
	}

	return window, nil
}

func (b *windowBackend) EnsureWindow(dir, name string, argv []string, mode mux.LaunchMode) (mux.Target, error) {
	return b.open("ensure", dir, name, argv, mode)
}

func (b *windowBackend) open(call, dir, name string, argv []string, mode mux.LaunchMode) (mux.Target, error) {
	b.commands = append(b.commands, fmt.Sprintf("%s %s %s mode=%d %s", call, dir, name, mode, strings.Join(argv, " ")))
	b.paneArgv = argv
	if b.ensureErr != nil {
		return "", b.ensureErr
	}

	if !b.reusesSession {
		b.windows[dir] = b.created
	}

	return b.created, nil
}

// backgroundBackend is a windowBackend that can open a window in the
// background.
type backgroundBackend struct{ *windowBackend }

func (b backgroundBackend) EnsureWindowBackground(dir, name string, argv []string, mode mux.LaunchMode) (mux.Target, error) {
	return b.open("ensure-background", dir, name, argv, mode)
}

func asBackend(backend *windowBackend, background bool) mux.Backend {
	if background {
		return backgroundBackend{backend}
	}

	return backend
}

func TestStart(t *testing.T) {
	target := Target{Dir: "/wt", Name: "ws/task", Harness: "codex"}
	keepFocus := Options{Mode: mux.ModeWindow}
	keepFocusInSession := Options{Mode: mux.ModeSession}
	takeFocus := Options{Mode: mux.ModeWindow, Client: "/dev/ttys004", Focus: true}

	reusedSession := emptyMultiplexer()
	reusedSession.reusesSession = true
	cannotOpen := emptyMultiplexer()
	cannotOpen.ensureErr = errEnsure
	cannotList := emptyMultiplexer()
	cannotList.listErr = errList
	cannotSelect := emptyMultiplexer()
	cannotSelect.selectErr = errSelect
	outsideMultiplexer := emptyMultiplexer()
	outsideMultiplexer.unavailable = true

	cases := []struct {
		name         string
		backend      *windowBackend
		background   bool
		opts         Options
		wantResult   Result
		wantErr      error
		wantCommands []string
	}{
		{
			name:         "opens the window in the background and selects nothing",
			backend:      emptyMultiplexer(),
			background:   true,
			opts:         keepFocus,
			wantResult:   Result{Dir: "/wt", Launched: true, Window: "main:7"},
			wantCommands: []string{"find /wt", "ensure-background /wt ws/task mode=0 codex /wt"},
		},
		{
			name:         "reports a moved focus for a new window of a backend with no background launch",
			backend:      emptyMultiplexer(),
			opts:         keepFocus,
			wantResult:   Result{Dir: "/wt", Launched: true, Window: "main:7", FocusMoved: true},
			wantCommands: []string{"find /wt", "ensure /wt ws/task mode=0 codex /wt"},
		},
		{
			name:         "reports no moved focus for a new session of a backend with no background launch",
			backend:      emptyMultiplexer(),
			opts:         keepFocusInSession,
			wantResult:   Result{Dir: "/wt", Launched: true, Window: "main:7"},
			wantCommands: []string{"find /wt", "ensure /wt ws/task mode=1 codex /wt", "find /wt"},
		},
		{
			name:       "selects the new window for the client when the launch takes the focus",
			backend:    emptyMultiplexer(),
			background: true,
			opts:       takeFocus,
			wantResult: Result{Dir: "/wt", Launched: true, Window: "main:7", FocusMoved: true},
			wantCommands: []string{
				"find /wt",
				"ensure /wt ws/task mode=0 codex /wt",
				`select main:7 mode=0 client="/dev/ttys004"`,
			},
		},
		{
			name:         "launches nothing in a window that exists for the directory",
			backend:      multiplexerWithWindow("/wt", "main:3"),
			background:   true,
			opts:         keepFocus,
			wantResult:   Result{Dir: "/wt", Window: "main:3"},
			wantCommands: []string{"find /wt"},
		},
		{
			name:         "selects a window that exists when the launch takes the focus",
			backend:      multiplexerWithWindow("/wt", "main:3"),
			opts:         takeFocus,
			wantResult:   Result{Dir: "/wt", Window: "main:3", FocusMoved: true},
			wantCommands: []string{"find /wt", `select main:3 mode=0 client="/dev/ttys004"`},
		},
		{
			name:         "reports no launch when the multiplexer reuses a session of the same name",
			backend:      reusedSession,
			opts:         keepFocusInSession,
			wantResult:   Result{Dir: "/wt", Window: "main:7"},
			wantCommands: []string{"find /wt", "ensure /wt ws/task mode=1 codex /wt", "find /wt"},
		},
		{
			name:         "returns the error when the window cannot be opened",
			backend:      cannotOpen,
			background:   true,
			opts:         keepFocus,
			wantResult:   Result{Dir: "/wt"},
			wantErr:      errEnsure,
			wantCommands: []string{"find /wt", "ensure-background /wt ws/task mode=0 codex /wt"},
		},
		{
			name:         "opens no window when the windows cannot be listed",
			backend:      cannotList,
			opts:         keepFocus,
			wantResult:   Result{Dir: "/wt"},
			wantErr:      errList,
			wantCommands: []string{"find /wt"},
		},
		{
			name:       "reports a launch whose select failed",
			backend:    cannotSelect,
			opts:       takeFocus,
			wantResult: Result{Dir: "/wt", Launched: true, Window: "main:7"},
			wantErr:    errSelect,
			wantCommands: []string{
				"find /wt",
				"ensure /wt ws/task mode=0 codex /wt",
				`select main:7 mode=0 client="/dev/ttys004"`,
			},
		},
		{
			name:       "refuses outside a multiplexer",
			backend:    outsideMultiplexer,
			opts:       keepFocus,
			wantResult: Result{Dir: "/wt"},
			wantErr:    mux.ErrNotAvailable,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result, err := Start(asBackend(tc.backend, tc.background), fakeHarnesses{}, target, tc.opts)

			if !errors.Is(err, tc.wantErr) {
				t.Errorf("err = %v, want %v", err, tc.wantErr)
			}
			if result != tc.wantResult {
				t.Errorf("result = %+v, want %+v", result, tc.wantResult)
			}
			if !reflect.DeepEqual(tc.backend.commands, tc.wantCommands) {
				t.Errorf("commands = %q, want %q", tc.backend.commands, tc.wantCommands)
			}
		})
	}
}

func TestStartRefusesWithoutBackend(t *testing.T) {
	result, err := Start(nil, fakeHarnesses{}, Target{Dir: "/wt"}, Options{})

	if !errors.Is(err, mux.ErrNotAvailable) {
		t.Errorf("err = %v, want %v", err, mux.ErrNotAvailable)
	}
	if want := (Result{Dir: "/wt"}); result != want {
		t.Errorf("result = %+v, want %+v", result, want)
	}
}

func backgroundPromptOptions(mode mux.LaunchMode) Options {
	return Options{Mode: mode, Spec: harness.LaunchSpec{Prompt: "review the payments module", Name: "n"}}
}

func TestStartRunsTheSessionOfTheSpecInTheBackgroundWindow(t *testing.T) {
	promptDir(t)
	backend := emptyMultiplexer()
	opts := backgroundPromptOptions(mux.ModeWindow)

	result, err := Start(backgroundBackend{backend}, harness.DefaultRegistry, claudeTarget(), opts)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	if !result.Launched || !uuidV4.MatchString(result.SessionID) {
		t.Errorf("result = %+v, want a launch with a UUID v4 session ID", result)
	}

	wantArgv := []string{
		cogitatorBinary(t), "harness-exec", "--input-file", result.PromptFile, "--",
		"claude", "--session-id", result.SessionID, "--name", "n", "--",
	}
	if !slices.Equal(backend.paneArgv, wantArgv) {
		t.Errorf("pane argv = %q, want %q", backend.paneArgv, wantArgv)
	}

	for _, command := range backend.commands {
		if strings.HasPrefix(command, "select") || strings.Contains(command, opts.Spec.Prompt) {
			t.Errorf("multiplexer command %q selects a window or holds the prompt text", command)
		}
	}
}

func TestStartWithPromptLeavesNoPromptFileWhenNothingIsLaunched(t *testing.T) {
	reusedSession := emptyMultiplexer()
	reusedSession.reusesSession = true
	cannotOpen := emptyMultiplexer()
	cannotOpen.ensureErr = errEnsure

	tests := []struct {
		name    string
		backend *windowBackend
		wantErr error
	}{
		{name: "a window exists for the directory", backend: multiplexerWithWindow("/wt", "main:3")},
		{name: "the multiplexer reuses a session of the same name", backend: reusedSession},
		{name: "the window cannot be opened", backend: cannotOpen, wantErr: errEnsure},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := promptDir(t)

			result, err := Start(tt.backend, harness.DefaultRegistry, claudeTarget(), backgroundPromptOptions(mux.ModeSession))

			if !errors.Is(err, tt.wantErr) {
				t.Errorf("err = %v, want %v", err, tt.wantErr)
			}
			if result.Launched || result.SessionID != "" || result.PromptFile != "" {
				t.Errorf("result = %+v, want no launch, session ID or prompt file", result)
			}
			if files := promptFiles(t, dir); len(files) != 0 {
				t.Errorf("prompt files = %q, want none", files)
			}
		})
	}
}

func TestCreateWorktreeInBackground(t *testing.T) {
	const canonDest = "/private/wt/repo-feat"
	inWindow := WorktreeRequest{Repo: "/src/repo", Branch: "feat", Dest: "/wt/repo-feat", Harness: "codex", Background: true}
	inSession := inWindow
	inSession.Mode = mux.ModeSession

	reusedSession := emptyMultiplexer()
	reusedSession.reusesSession = true

	cases := []struct {
		name         string
		backend      *windowBackend
		background   bool
		request      WorktreeRequest
		wantResult   Result
		wantCommands []string
	}{
		{
			name:         "opens the window in the background and selects nothing",
			backend:      emptyMultiplexer(),
			background:   true,
			request:      inWindow,
			wantResult:   Result{Dir: canonDest, Launched: true, HarnessKind: "codex", Window: "main:7"},
			wantCommands: []string{"ensure-background /private/wt/repo-feat repo/feat mode=0 codex /private/wt/repo-feat"},
		},
		{
			name:         "reports a moved focus for a new window of a backend with no background launch",
			backend:      emptyMultiplexer(),
			request:      inWindow,
			wantResult:   Result{Dir: canonDest, Launched: true, HarnessKind: "codex", Window: "main:7", FocusMoved: true},
			wantCommands: []string{"ensure /private/wt/repo-feat repo/feat mode=0 codex /private/wt/repo-feat"},
		},
		{
			name:       "reports no moved focus for a new session",
			backend:    emptyMultiplexer(),
			request:    inSession,
			wantResult: Result{Dir: canonDest, Launched: true, HarnessKind: "codex", Window: "main:7"},
			wantCommands: []string{
				"ensure /private/wt/repo-feat repo/feat mode=1 codex /private/wt/repo-feat",
				"find /private/wt/repo-feat",
			},
		},
		{
			name:       "reports no launch when the multiplexer reuses a session of the same name",
			backend:    reusedSession,
			request:    inSession,
			wantResult: Result{Dir: canonDest, HarnessKind: "codex", Window: "main:7"},
			wantCommands: []string{
				"ensure /private/wt/repo-feat repo/feat mode=1 codex /private/wt/repo-feat",
				"find /private/wt/repo-feat",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			git := &fakeGit{canonDest: canonDest}

			result, err := CreateWorktree(asBackend(tc.backend, tc.background), git, fakeHarnesses{}, tc.request)
			if err != nil {
				t.Fatalf("CreateWorktree: %v", err)
			}

			if result != tc.wantResult {
				t.Errorf("result = %+v, want %+v", result, tc.wantResult)
			}
			if !reflect.DeepEqual(tc.backend.commands, tc.wantCommands) {
				t.Errorf("commands = %q, want %q", tc.backend.commands, tc.wantCommands)
			}
		})
	}
}

func specRequest(kind harness.Kind) WorktreeRequest {
	return WorktreeRequest{
		Repo:       "/src/repo",
		Branch:     "feat",
		Dest:       "/wt/repo-feat",
		Harness:    string(kind),
		Background: true,
		Spec:       harness.LaunchSpec{Prompt: "review the payments module", Name: "n"},
	}
}

func TestCreateWorktreeRunsTheSessionOfTheSpec(t *testing.T) {
	promptDir(t)
	backend := emptyMultiplexer()
	git := &fakeGit{canonDest: "/private/wt/repo-feat"}

	result, err := CreateWorktree(backgroundBackend{backend}, git, harness.DefaultRegistry, specRequest(harness.KindClaudeCode))
	if err != nil {
		t.Fatalf("CreateWorktree: %v", err)
	}

	if !result.Launched || result.HarnessKind != string(harness.KindClaudeCode) || !uuidV4.MatchString(result.SessionID) {
		t.Errorf("result = %+v, want a claude-code launch with a UUID v4 session ID", result)
	}

	wantArgv := []string{
		cogitatorBinary(t), "harness-exec", "--input-file", result.PromptFile, "--",
		"claude", "--session-id", result.SessionID, "--name", "n", "--",
	}
	if !slices.Equal(backend.paneArgv, wantArgv) {
		t.Errorf("pane argv = %q, want %q", backend.paneArgv, wantArgv)
	}
}

func TestCreateWorktreeCreatesNoWorktreeForASpecTheHarnessRefuses(t *testing.T) {
	dir := promptDir(t)
	backend := emptyMultiplexer()
	git := &fakeGit{canonDest: "/private/wt/repo-feat"}

	result, err := CreateWorktree(backgroundBackend{backend}, git, harness.DefaultRegistry, specRequest(harness.KindOpenCode))

	if !errors.Is(err, harness.ErrFirstPromptUnsupported) {
		t.Errorf("err = %v, want %v", err, harness.ErrFirstPromptUnsupported)
	}
	if result != (Result{}) {
		t.Errorf("result = %+v, want the zero result", result)
	}
	if len(git.calls) != 0 || len(backend.commands) != 0 {
		t.Errorf("git calls = %q, multiplexer commands = %q, want none", git.calls, backend.commands)
	}
	if files := promptFiles(t, dir); len(files) != 0 {
		t.Errorf("prompt files = %q, want none", files)
	}
}
