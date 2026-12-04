package launch

import (
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/guilhermehto/cogitator/internal/harness"
	"github.com/guilhermehto/cogitator/internal/mux"
	"github.com/guilhermehto/cogitator/internal/pathnorm"
	"github.com/guilhermehto/cogitator/internal/settings"
	"github.com/guilhermehto/cogitator/internal/workspace"
)

var (
	errRelaunch = errors.New("relaunch failed")
	errEnsure   = errors.New("ensure window failed")
	errSelect   = errors.New("select failed")
	errBranch   = errors.New("branch already exists")
)

// fakeBackend answers from canned values and records every multiplexer
// command it receives. The embedded interface panics on any method a launch
// sequence is not expected to call.
type fakeBackend struct {
	mux.Backend

	unavailable bool
	window      mux.Target
	findErr     error
	alive       bool
	aliveErr    error
	relaunchErr error
	created     mux.Target
	ensureErr   error
	selectErr   error

	commands []string
}

func (f *fakeBackend) Available() bool { return !f.unavailable }

func (f *fakeBackend) FindWindowByDir(dir string) (mux.Target, error) {
	f.commands = append(f.commands, "find "+dir)
	return f.window, f.findErr
}

func (f *fakeBackend) WindowProcessAlive(window mux.Target) (bool, error) {
	f.commands = append(f.commands, fmt.Sprintf("alive %s", window))
	return f.alive, f.aliveErr
}

func (f *fakeBackend) RelaunchInWindow(window mux.Target, argv []string) error {
	f.commands = append(f.commands, fmt.Sprintf("relaunch %s %s", window, strings.Join(argv, " ")))
	return f.relaunchErr
}

func (f *fakeBackend) EnsureWindow(dir, name string, argv []string, mode mux.LaunchMode) (mux.Target, error) {
	f.commands = append(f.commands, fmt.Sprintf("ensure %s %s mode=%d %s", dir, name, mode, strings.Join(argv, " ")))
	return f.created, f.ensureErr
}

func (f *fakeBackend) Select(window mux.Target, mode mux.LaunchMode, client string) error {
	f.commands = append(f.commands, fmt.Sprintf("select %s mode=%d client=%q", window, mode, client))
	return f.selectErr
}

// fakeHarnesses knows the kinds "claude-code" and "codex". Each launches as
// "<kind> <dir>", plus "--resume <token>" when a token is given. Only "codex"
// can name the directory of the session that it resumes.
type fakeHarnesses struct{}

func (fakeHarnesses) Get(kind harness.Kind) (harness.Harness, error) {
	switch kind {
	case "claude-code":
		return fakeHarness{kind: kind}, nil
	case "codex":
		return sessionDirHarness{fakeHarness{kind: kind}}, nil
	default:
		return nil, fmt.Errorf("unknown harness %q", kind)
	}
}

type fakeHarness struct{ kind harness.Kind }

func (h fakeHarness) Kind() harness.Kind { return h.kind }

func (h fakeHarness) Capabilities() harness.Capabilities { return harness.Capabilities{} }

func (h fakeHarness) LaunchArgv(worktree string, token harness.ResumeToken) []string {
	argv := []string{string(h.kind), worktree}
	if token != "" {
		argv = append(argv, "--resume", token)
	}
	return argv
}

// sessionDirHarness resumes a session from another directory as
// "<kind> --resume <token> --session-dir <dir>".
type sessionDirHarness struct{ fakeHarness }

func (h sessionDirHarness) ResumeArgvIn(sessionDir string, token harness.ResumeToken) []string {
	return []string{string(h.kind), "--resume", token, "--session-dir", sessionDir}
}

type fakeGit struct {
	canonDest string
	err       error
	calls     []string
}

func (g *fakeGit) AddWorktree(repoPath, branch, dest string) (string, error) {
	g.calls = append(g.calls, fmt.Sprintf("add %s %s %s", repoPath, branch, dest))
	return g.canonDest, g.err
}

func (g *fakeGit) FetchAndAddWorktree(repoPath, branch, dest string) (string, error) {
	g.calls = append(g.calls, fmt.Sprintf("fetch-add %s %s %s", repoPath, branch, dest))
	return g.canonDest, g.err
}

type fakeWorkspaces struct {
	Workspaces

	workspaces []workspace.Workspace
	loadErr    error
}

func (w fakeWorkspaces) LoadWorkspaces() ([]workspace.Workspace, error) {
	return w.workspaces, w.loadErr
}

func TestModeFor_GivesAWindowOnlyForTheWindowMode(t *testing.T) {
	cases := []struct {
		configured settings.LaunchMode
		want       mux.LaunchMode
	}{
		{"", mux.ModeSession},
		{settings.LaunchSession, mux.ModeSession},
		{settings.LaunchWindow, mux.ModeWindow},
		{"bogus", mux.ModeSession},
	}

	for _, tc := range cases {
		if got := ModeFor(tc.configured); got != tc.want {
			t.Errorf("ModeFor(%q) = %v, want %v", tc.configured, got, tc.want)
		}
	}
}

func TestArgv(t *testing.T) {
	cases := []struct {
		name         string
		target       Target
		harnesses    Harnesses
		defaultKind  string
		wantArgv     []string
		wantOverride harness.Kind
	}{
		{
			name:      "launches fresh without a resume token",
			target:    Target{Dir: "/wt", Harness: "codex"},
			harnesses: fakeHarnesses{},
			wantArgv:  []string{"codex", "/wt"},
		},
		{
			name:      "resumes the session of a resume token",
			target:    Target{Dir: "/wt", Harness: "codex", ResumeToken: "sess-1"},
			harnesses: fakeHarnesses{},
			wantArgv:  []string{"codex", "/wt", "--resume", "sess-1"},
		},
		{
			name:         "a default kind overrides the recorded harness and drops its resume token",
			target:       Target{Dir: "/wt", Harness: "codex", ResumeToken: "sess-1"},
			harnesses:    fakeHarnesses{},
			defaultKind:  "claude-code",
			wantArgv:     []string{"claude-code", "/wt"},
			wantOverride: "claude-code",
		},
		{
			name:        "a default kind equal to the recorded harness is no override",
			target:      Target{Dir: "/wt", Harness: "codex", ResumeToken: "sess-1"},
			harnesses:   fakeHarnesses{},
			defaultKind: "codex",
			wantArgv:    []string{"codex", "/wt", "--resume", "sess-1"},
		},
		{
			name:        "an authoritative harness ignores the default kind",
			target:      Target{Dir: "/wt", Harness: "codex", HarnessAuthoritative: true, ResumeToken: "sess-1"},
			harnesses:   fakeHarnesses{},
			defaultKind: "claude-code",
			wantArgv:    []string{"codex", "/wt", "--resume", "sess-1"},
		},
		{
			name:      "names the session directory of a resume from another directory",
			target:    Target{Dir: "/wt", Harness: "codex", ResumeToken: "sess-1", SessionDir: "/wt/api"},
			harnesses: fakeHarnesses{},
			wantArgv:  []string{"codex", "--resume", "sess-1", "--session-dir", "/wt/api"},
		},
		{
			name:      "resumes as before with a harness that needs no session directory",
			target:    Target{Dir: "/wt", Harness: "claude-code", ResumeToken: "sess-1", SessionDir: "/wt/api"},
			harnesses: fakeHarnesses{},
			wantArgv:  []string{"claude-code", "/wt", "--resume", "sess-1"},
		},
		{
			name:      "launches fresh with a session directory and no resume token",
			target:    Target{Dir: "/wt", Harness: "codex", SessionDir: "/wt/api"},
			harnesses: fakeHarnesses{},
			wantArgv:  []string{"codex", "/wt"},
		},
		{
			name:         "a default kind that overrides the harness drops the session directory",
			target:       Target{Dir: "/wt", Harness: "claude-code", ResumeToken: "sess-1", SessionDir: "/wt/api"},
			harnesses:    fakeHarnesses{},
			defaultKind:  "codex",
			wantArgv:     []string{"codex", "/wt"},
			wantOverride: "codex",
		},
		{
			name:      "falls back to opencode when the harness is unknown",
			target:    Target{Dir: "/wt", Harness: "mystery"},
			harnesses: fakeHarnesses{},
			wantArgv:  []string{"opencode", "--mdns", "/wt"},
		},
		{
			name:     "falls back to opencode without a harness registry",
			target:   Target{Dir: "/wt"},
			wantArgv: []string{"opencode", "--mdns", "/wt"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			argv, override := Argv(tc.target, tc.harnesses, tc.defaultKind)

			if !reflect.DeepEqual(argv, tc.wantArgv) {
				t.Errorf("argv = %v, want %v", argv, tc.wantArgv)
			}
			if override != tc.wantOverride {
				t.Errorf("override kind = %q, want %q", override, tc.wantOverride)
			}
		})
	}
}

// The tool limit is an option of the real harnesses, so its tests launch with
// harness.DefaultRegistry.
var readOnlyTools = []string{"Bash", "Read", "Glob", "Grep", "Skill"}

func TestArgv_LimitsTheToolsOfATarget(t *testing.T) {
	cases := []struct {
		name     string
		target   Target
		wantArgv []string
	}{
		{
			name:     "a new Claude Code session gets only the tools of the target",
			target:   Target{Dir: "/wt", Harness: "claude-code", Tools: readOnlyTools},
			wantArgv: []string{"claude", "--tools", "Bash,Read,Glob,Grep,Skill"},
		},
		{
			name:     "a resumed Claude Code session gets only the tools of the target",
			target:   Target{Dir: "/wt", Harness: "claude-code", ResumeToken: "sess-1", Tools: readOnlyTools},
			wantArgv: []string{"claude", "--resume", "sess-1", "--tools", "Bash,Read,Glob,Grep,Skill"},
		},
		{
			name:     "a target with no tool list launches Claude Code as before",
			target:   Target{Dir: "/wt", Harness: "claude-code", ResumeToken: "sess-1"},
			wantArgv: []string{"claude", "--resume", "sess-1"},
		},
		{
			name:     "a new Codex session ignores the tool list",
			target:   Target{Dir: "/wt", Harness: "codex", Tools: readOnlyTools},
			wantArgv: []string{"codex"},
		},
		{
			name:     "a Codex resume from another directory ignores the tool list",
			target:   Target{Dir: "/wt", Harness: "codex", ResumeToken: "sess-1", SessionDir: "/wt/api", Tools: readOnlyTools},
			wantArgv: []string{"codex", "resume", "sess-1", "-C", "/wt/api"},
		},
		{
			name:     "a new omp session ignores the tool list",
			target:   Target{Dir: "/wt", Harness: "omp", Tools: readOnlyTools},
			wantArgv: []string{"omp"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			argv, _ := Argv(tc.target, harness.DefaultRegistry, "")

			if !reflect.DeepEqual(argv, tc.wantArgv) {
				t.Errorf("argv = %v, want %v", argv, tc.wantArgv)
			}
		})
	}
}

func TestJump_ASpecCannotLiftTheToolLimitOfItsTarget(t *testing.T) {
	const sessionID = "5261db18-8eb8-4f3e-8bbf-f8605bc47f0c"
	target := Target{Dir: "/wt", Name: "overseer", Harness: "claude-code", Tools: readOnlyTools}

	specs := map[string]harness.LaunchSpec{
		"a spec with no tool list":  {SessionID: sessionID},
		"a spec with its own tools": {SessionID: sessionID, Tools: []string{"Bash", "Edit", "Write"}},
	}

	for name, spec := range specs {
		t.Run(name, func(t *testing.T) {
			backend := &fakeBackend{findErr: mux.ErrWindowNotFound, created: "main:7"}

			_, err := Jump(backend, harness.DefaultRegistry, target, Options{Mode: mux.ModeWindow, Spec: spec})
			if err != nil {
				t.Fatalf("Jump: %v", err)
			}

			wantLaunch := "ensure /wt overseer mode=0 claude --session-id " + sessionID + " --tools Bash,Read,Glob,Grep,Skill"
			if len(backend.commands) < 2 || backend.commands[1] != wantLaunch {
				t.Errorf("commands = %q, want the launch %q", backend.commands, wantLaunch)
			}
		})
	}
}

func TestJump(t *testing.T) {
	target := Target{Dir: "/wt", Name: "repo/feat", Harness: "codex", ResumeToken: "sess-1"}
	windowMode := Options{Mode: mux.ModeWindow, Focus: true}

	cases := []struct {
		name         string
		backend      *fakeBackend
		opts         Options
		wantResult   Result
		wantErr      error
		wantCommands []string
	}{
		{
			name:         "selects a window whose process is alive",
			backend:      &fakeBackend{window: "main:3", alive: true},
			opts:         windowMode,
			wantResult:   Result{Dir: "/wt", Window: "main:3", FocusMoved: true},
			wantCommands: []string{"find /wt", "alive main:3", `select main:3 mode=0 client=""`},
		},
		{
			name:         "selects a window whose liveness is unknown",
			backend:      &fakeBackend{window: "main:3", aliveErr: errors.New("no pane")},
			opts:         windowMode,
			wantResult:   Result{Dir: "/wt", Window: "main:3", FocusMoved: true},
			wantCommands: []string{"find /wt", "alive main:3", `select main:3 mode=0 client=""`},
		},
		{
			name:       "relaunches the harness in a window whose process is dead",
			backend:    &fakeBackend{window: "main:3"},
			opts:       windowMode,
			wantResult: Result{Dir: "/wt", Launched: true, Window: "main:3", FocusMoved: true},
			wantCommands: []string{
				"find /wt",
				"alive main:3",
				"relaunch main:3 codex /wt --resume sess-1",
				`select main:3 mode=0 client=""`,
			},
		},
		{
			name:         "does not select when the relaunch fails",
			backend:      &fakeBackend{window: "main:3", relaunchErr: errRelaunch},
			opts:         windowMode,
			wantResult:   Result{Dir: "/wt"},
			wantErr:      errRelaunch,
			wantCommands: []string{"find /wt", "alive main:3", "relaunch main:3 codex /wt --resume sess-1"},
		},
		{
			name:       "creates and selects a window when none exists",
			backend:    &fakeBackend{findErr: mux.ErrWindowNotFound, created: "main:7"},
			opts:       windowMode,
			wantResult: Result{Dir: "/wt", Launched: true, Window: "main:7", FocusMoved: true},
			wantCommands: []string{
				"find /wt",
				"ensure /wt repo/feat mode=0 codex /wt --resume sess-1",
				`select main:7 mode=0 client=""`,
			},
		},
		{
			name:         "does not select when the window cannot be created",
			backend:      &fakeBackend{findErr: mux.ErrWindowNotFound, ensureErr: errEnsure},
			opts:         windowMode,
			wantResult:   Result{Dir: "/wt"},
			wantErr:      errEnsure,
			wantCommands: []string{"find /wt", "ensure /wt repo/feat mode=0 codex /wt --resume sess-1"},
		},
		{
			name:       "reports a launch whose select failed",
			backend:    &fakeBackend{findErr: mux.ErrWindowNotFound, created: "main:7", selectErr: errSelect},
			opts:       windowMode,
			wantResult: Result{Dir: "/wt", Launched: true, Window: "main:7"},
			wantErr:    errSelect,
			wantCommands: []string{
				"find /wt",
				"ensure /wt repo/feat mode=0 codex /wt --resume sess-1",
				`select main:7 mode=0 client=""`,
			},
		},
		{
			name:       "reports the harness kind when the default kind overrides on a launch",
			backend:    &fakeBackend{findErr: mux.ErrWindowNotFound, created: "main:7"},
			opts:       Options{Mode: mux.ModeWindow, DefaultKind: "claude-code", Focus: true},
			wantResult: Result{Dir: "/wt", Launched: true, HarnessKind: "claude-code", Window: "main:7", FocusMoved: true},
			wantCommands: []string{
				"find /wt",
				"ensure /wt repo/feat mode=0 claude-code /wt",
				`select main:7 mode=0 client=""`,
			},
		},
		{
			name:         "reports no harness kind when a live window is only selected",
			backend:      &fakeBackend{window: "main:3", alive: true},
			opts:         Options{Mode: mux.ModeWindow, DefaultKind: "claude-code", Focus: true},
			wantResult:   Result{Dir: "/wt", Window: "main:3", FocusMoved: true},
			wantCommands: []string{"find /wt", "alive main:3", `select main:3 mode=0 client=""`},
		},
		{
			name:         "selects in session mode for the named client",
			backend:      &fakeBackend{window: "repo-feat", alive: true},
			opts:         Options{Mode: mux.ModeSession, Client: "/dev/ttys004", Focus: true},
			wantResult:   Result{Dir: "/wt", Window: "repo-feat", FocusMoved: true},
			wantCommands: []string{"find /wt", "alive repo-feat", `select repo-feat mode=1 client="/dev/ttys004"`},
		},
		{
			name:       "refuses outside a multiplexer",
			backend:    &fakeBackend{unavailable: true},
			opts:       windowMode,
			wantResult: Result{Dir: "/wt"},
			wantErr:    mux.ErrNotAvailable,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result, err := Jump(tc.backend, fakeHarnesses{}, target, tc.opts)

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

func TestJumpRefusesWithoutBackend(t *testing.T) {
	result, err := Jump(nil, fakeHarnesses{}, Target{Dir: "/wt"}, Options{Focus: true})

	if !errors.Is(err, mux.ErrNotAvailable) {
		t.Errorf("err = %v, want %v", err, mux.ErrNotAvailable)
	}
	if want := (Result{Dir: "/wt"}); result != want {
		t.Errorf("result = %+v, want %+v", result, want)
	}
}

func TestCreateWorktree(t *testing.T) {
	request := WorktreeRequest{Repo: "/src/repo", Branch: "feat", Dest: "/wt/repo-feat", Harness: "codex", Mode: mux.ModeSession}
	fromRemote := request
	fromRemote.FromRemote = true
	defaultHarness := request
	defaultHarness.Harness = ""

	const canonDest = "/private/wt/repo-feat"
	ensureCodex := "ensure /private/wt/repo-feat repo/feat mode=1 codex /private/wt/repo-feat"
	selectCreated := `select main:6 mode=0 client=""`

	cases := []struct {
		name         string
		backend      *fakeBackend
		git          *fakeGit
		request      WorktreeRequest
		wantResult   Result
		wantErr      error
		wantGit      []string
		wantCommands []string
	}{
		{
			name:         "creates the worktree, launches the harness and selects its window",
			backend:      &fakeBackend{created: "main:6"},
			git:          &fakeGit{canonDest: canonDest},
			request:      request,
			wantResult:   Result{Dir: canonDest, Launched: true, HarnessKind: "codex", Window: "main:6", FocusMoved: true},
			wantGit:      []string{"add /src/repo feat /wt/repo-feat"},
			wantCommands: []string{ensureCodex, selectCreated},
		},
		{
			name:         "fetches the branch when it comes from the remote",
			backend:      &fakeBackend{created: "main:6"},
			git:          &fakeGit{canonDest: canonDest},
			request:      fromRemote,
			wantResult:   Result{Dir: canonDest, Launched: true, HarnessKind: "codex", Window: "main:6", FocusMoved: true},
			wantGit:      []string{"fetch-add /src/repo feat /wt/repo-feat"},
			wantCommands: []string{ensureCodex, selectCreated},
		},
		{
			name:       "launches opencode when the request names no harness",
			backend:    &fakeBackend{created: "main:6"},
			git:        &fakeGit{canonDest: canonDest},
			request:    defaultHarness,
			wantResult: Result{Dir: canonDest, Launched: true, HarnessKind: "opencode", Window: "main:6", FocusMoved: true},
			wantGit:    []string{"add /src/repo feat /wt/repo-feat"},
			wantCommands: []string{
				"ensure /private/wt/repo-feat repo/feat mode=1 opencode --mdns /private/wt/repo-feat",
				selectCreated,
			},
		},
		{
			name:    "opens no window when the branch already exists",
			backend: &fakeBackend{created: "main:6"},
			git:     &fakeGit{err: errBranch},
			request: request,
			wantErr: errBranch,
			wantGit: []string{"add /src/repo feat /wt/repo-feat"},
		},
		{
			name:         "returns the created dir when the window cannot be created",
			backend:      &fakeBackend{ensureErr: errEnsure},
			git:          &fakeGit{canonDest: canonDest},
			request:      request,
			wantResult:   Result{Dir: canonDest, HarnessKind: "codex"},
			wantErr:      errEnsure,
			wantGit:      []string{"add /src/repo feat /wt/repo-feat"},
			wantCommands: []string{ensureCodex},
		},
		{
			name:         "returns the created dir when the select fails",
			backend:      &fakeBackend{created: "main:6", selectErr: errSelect},
			git:          &fakeGit{canonDest: canonDest},
			request:      request,
			wantResult:   Result{Dir: canonDest, Launched: true, HarnessKind: "codex", Window: "main:6"},
			wantErr:      errSelect,
			wantGit:      []string{"add /src/repo feat /wt/repo-feat"},
			wantCommands: []string{ensureCodex, selectCreated},
		},
		{
			name:    "creates no worktree outside a multiplexer",
			backend: &fakeBackend{unavailable: true},
			git:     &fakeGit{canonDest: canonDest},
			request: request,
			wantErr: mux.ErrNotAvailable,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result, err := CreateWorktree(tc.backend, tc.git, fakeHarnesses{}, tc.request)

			if !errors.Is(err, tc.wantErr) {
				t.Errorf("err = %v, want %v", err, tc.wantErr)
			}
			if result != tc.wantResult {
				t.Errorf("result = %+v, want %+v", result, tc.wantResult)
			}
			if !reflect.DeepEqual(tc.git.calls, tc.wantGit) {
				t.Errorf("git calls = %q, want %q", tc.git.calls, tc.wantGit)
			}
			if !reflect.DeepEqual(tc.backend.commands, tc.wantCommands) {
				t.Errorf("commands = %q, want %q", tc.backend.commands, tc.wantCommands)
			}
		})
	}
}

func TestWorktreeDestJoinsRepoNameAndBranchUnderRoot(t *testing.T) {
	root, err := pathnorm.Canonical(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	dest, err := WorktreeDest(root, "/src/repo", "feat")

	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(root, "repo-feat"); dest != want {
		t.Errorf("dest = %q, want %q", dest, want)
	}
}

func TestAssembleSessionRefusesBeforeItCreatesAnything(t *testing.T) {
	errLoad := errors.New("workspaces.json is corrupt")

	cases := []struct {
		name    string
		store   Workspaces
		wantErr string
	}{
		{
			name:    "without a workspace store",
			wantErr: "workspace store is not available",
		},
		{
			name:    "when the workspaces cannot be loaded",
			store:   fakeWorkspaces{loadErr: errLoad},
			wantErr: errLoad.Error(),
		},
		{
			name:    "when the workspace does not exist",
			store:   fakeWorkspaces{workspaces: []workspace.Workspace{{Name: "payments"}}},
			wantErr: `workspace "billing" does not exist`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			session, err := AssembleSession(tc.store, "billing", "feature", "codex")

			if err == nil || err.Error() != tc.wantErr {
				t.Errorf("err = %v, want %q", err, tc.wantErr)
			}
			if !reflect.DeepEqual(session, workspace.Session{}) {
				t.Errorf("session = %+v, want the zero session", session)
			}
		})
	}
}

func TestLockWorkspacesBlocksASecondHolderUntilUnlock(t *testing.T) {
	unlock := LockWorkspaces()

	acquired := make(chan struct{})
	go func() {
		secondUnlock := LockWorkspaces()
		close(acquired)
		secondUnlock()
	}()

	select {
	case <-acquired:
		t.Fatal("a second holder took the lock while the first held it")
	case <-time.After(50 * time.Millisecond):
	}

	unlock()

	select {
	case <-acquired:
	case <-time.After(5 * time.Second):
		t.Fatal("the second holder did not get the lock after unlock")
	}
}
