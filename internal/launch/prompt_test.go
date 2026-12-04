package launch

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/guilhermehto/cogitator/internal/harness"
	"github.com/guilhermehto/cogitator/internal/mux"
)

// awkwardPrompt holds what a shell or an option parser can mangle.
const awkwardPrompt = "--help -x \"double\" 'single' `tick` $HOME\n\tline two\n"

var uuidV4 = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

var errExec = errors.New("exec failed")

// paneBackend keeps the argv of the last pane command as a slice, which the
// joined command log of fakeBackend cannot show.
type paneBackend struct {
	*fakeBackend
	paneArgv []string
}

func (b *paneBackend) EnsureWindow(dir, name string, argv []string, mode mux.LaunchMode) (mux.Target, error) {
	b.paneArgv = argv
	return b.fakeBackend.EnsureWindow(dir, name, argv, mode)
}

func (b *paneBackend) RelaunchInWindow(window mux.Target, argv []string) error {
	b.paneArgv = argv
	return b.fakeBackend.RelaunchInWindow(window, argv)
}

func noWindow() *paneBackend {
	return &paneBackend{fakeBackend: &fakeBackend{findErr: mux.ErrWindowNotFound, created: "main:7"}}
}

// promptDir makes a private temp directory the home of every prompt file of
// the test.
func promptDir(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)

	return dir
}

func promptFiles(t *testing.T, dir string) []string {
	t.Helper()

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read prompt dir: %v", err)
	}

	names := make([]string, len(entries))
	for i, entry := range entries {
		names[i] = filepath.Join(dir, entry.Name())
	}

	return names
}

func cogitatorBinary(t *testing.T) string {
	t.Helper()

	binary, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}

	return binary
}

func claudeTarget() Target {
	return Target{Dir: "/wt", Name: "repo/feat", Harness: string(harness.KindClaudeCode)}
}

func promptOptions(prompt string) Options {
	return Options{Mode: mux.ModeWindow, Focus: true, Spec: harness.LaunchSpec{Prompt: prompt, Name: "n"}}
}

func TestJumpWithPromptRunsHarnessExecAndKeepsThePromptInAFile(t *testing.T) {
	dir := promptDir(t)
	backend := noWindow()

	result, err := Jump(backend, harness.DefaultRegistry, claudeTarget(), promptOptions(awkwardPrompt))
	if err != nil {
		t.Fatalf("Jump: %v", err)
	}

	if !uuidV4.MatchString(result.SessionID) {
		t.Errorf("session ID = %q, want a UUID v4", result.SessionID)
	}

	files := promptFiles(t, dir)
	if len(files) != 1 || files[0] != result.PromptFile {
		t.Fatalf("prompt files = %q, want only the reported file %q", files, result.PromptFile)
	}

	wantArgv := []string{
		cogitatorBinary(t), "harness-exec", "--input-file", result.PromptFile, "--",
		"claude", "--session-id", result.SessionID, "--name", "n", "--",
	}
	if !slices.Equal(backend.paneArgv, wantArgv) {
		t.Errorf("pane argv = %q, want %q", backend.paneArgv, wantArgv)
	}

	info, err := os.Stat(result.PromptFile)
	if err != nil {
		t.Fatalf("stat prompt file: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Errorf("prompt file mode = %o, want 600", mode)
	}

	content, err := os.ReadFile(result.PromptFile)
	if err != nil {
		t.Fatalf("read prompt file: %v", err)
	}
	if string(content) != awkwardPrompt {
		t.Errorf("prompt file = %q, want the exact prompt %q", content, awkwardPrompt)
	}
}

// A pane matcher finds a harness by a substring of the pane command. The part
// of the command that cogitator adds must not look like another harness.
func TestJumpWrapperNamesNoHarness(t *testing.T) {
	harnessNames := []string{"omp", "opencode", "codex", "claude"}

	for _, kind := range []harness.Kind{harness.KindClaudeCode, harness.KindCodex} {
		t.Run(string(kind), func(t *testing.T) {
			args, launched := launchedPaneArgs(t, kind, "do X")

			separator := slices.Index(args, "--")
			if separator < 0 {
				t.Fatalf("harness-exec arguments = %q, want a \"--\"", args)
			}
			// The directory of the file is the temp directory of the machine,
			// which a launch does not choose.
			wrapper := strings.Join(args[:separator], " ")
			wrapper = strings.ReplaceAll(wrapper, launched.PromptFile, filepath.Base(launched.PromptFile))
			wrapper = strings.ToLower(HarnessExecCommand + " " + wrapper)

			for _, name := range harnessNames {
				if strings.Contains(wrapper, name) {
					t.Errorf("wrapper %q contains the harness name %q", wrapper, name)
				}
			}
		})
	}
}

func TestJumpWithPromptKeepsThePromptOutOfTheMultiplexer(t *testing.T) {
	const prompt = "review the payments module"

	tests := []struct {
		name    string
		backend *paneBackend
	}{
		{name: "new window", backend: noWindow()},
		{name: "relaunch in a dead window", backend: &paneBackend{fakeBackend: &fakeBackend{window: "main:3"}}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			promptDir(t)

			result, err := Jump(tt.backend, harness.DefaultRegistry, claudeTarget(), promptOptions(prompt))
			if err != nil {
				t.Fatalf("Jump: %v", err)
			}

			if !result.Launched || result.PromptFile == "" {
				t.Errorf("result = %+v, want a launch with a prompt file", result)
			}
			if tt.backend.paneArgv[1] != HarnessExecCommand {
				t.Errorf("pane argv = %q, want the harness-exec wrapper", tt.backend.paneArgv)
			}
			for _, command := range tt.backend.commands {
				if strings.Contains(command, prompt) {
					t.Errorf("multiplexer command %q holds the prompt text", command)
				}
			}
		})
	}
}

func TestJumpWithCodexPromptReportsNoSessionID(t *testing.T) {
	promptDir(t)
	backend := noWindow()
	target := Target{Dir: "/wt", Name: "repo/feat", Harness: string(harness.KindCodex)}

	result, err := Jump(backend, harness.DefaultRegistry, target, promptOptions("do X"))
	if err != nil {
		t.Fatalf("Jump: %v", err)
	}

	if result.SessionID != "" {
		t.Errorf("session ID = %q, want empty: Codex chooses its own", result.SessionID)
	}
	wantArgv := []string{cogitatorBinary(t), "harness-exec", "--input-file", result.PromptFile, "--", "codex", "--"}
	if !slices.Equal(backend.paneArgv, wantArgv) {
		t.Errorf("pane argv = %q, want %q", backend.paneArgv, wantArgv)
	}
}

func TestJumpWithSpecWithoutPromptRunsTheHarnessDirectly(t *testing.T) {
	dir := promptDir(t)
	backend := noWindow()
	opts := Options{Mode: mux.ModeWindow, Focus: true, Spec: harness.LaunchSpec{Name: "n"}}

	result, err := Jump(backend, harness.DefaultRegistry, claudeTarget(), opts)
	if err != nil {
		t.Fatalf("Jump: %v", err)
	}

	wantArgv := []string{"claude", "--session-id", result.SessionID, "--name", "n"}
	if !slices.Equal(backend.paneArgv, wantArgv) {
		t.Errorf("pane argv = %q, want %q", backend.paneArgv, wantArgv)
	}
	if !uuidV4.MatchString(result.SessionID) {
		t.Errorf("session ID = %q, want a UUID v4", result.SessionID)
	}
	if files := promptFiles(t, dir); len(files) != 0 || result.PromptFile != "" {
		t.Errorf("prompt files = %q, reported %q, want none", files, result.PromptFile)
	}
}

func TestJumpWithPromptLeavesNoPromptFileWhenNothingIsLaunched(t *testing.T) {
	tests := []struct {
		name    string
		backend *paneBackend
		wantErr error
	}{
		{
			name:    "the harness of the window still runs",
			backend: &paneBackend{fakeBackend: &fakeBackend{window: "main:3", alive: true}},
		},
		{
			name:    "the window cannot be created",
			backend: &paneBackend{fakeBackend: &fakeBackend{findErr: mux.ErrWindowNotFound, ensureErr: errEnsure}},
			wantErr: errEnsure,
		},
		{
			name:    "the relaunch fails",
			backend: &paneBackend{fakeBackend: &fakeBackend{window: "main:3", relaunchErr: errRelaunch}},
			wantErr: errRelaunch,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := promptDir(t)

			result, err := Jump(tt.backend, harness.DefaultRegistry, claudeTarget(), promptOptions("do X"))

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

func TestJumpRefusesPromptForHarnessWithoutFirstPrompt(t *testing.T) {
	tests := []struct {
		name      string
		harnesses Harnesses
		kind      string
	}{
		{name: "omp", harnesses: harness.DefaultRegistry, kind: string(harness.KindOmp)},
		{name: "opencode", harnesses: harness.DefaultRegistry, kind: string(harness.KindOpenCode)},
		{name: "unknown harness that falls back to opencode", harnesses: harness.DefaultRegistry, kind: "mystery"},
		{name: "no harness registry", kind: string(harness.KindClaudeCode)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := promptDir(t)
			backend := noWindow()
			target := Target{Dir: "/wt", Name: "repo/feat", Harness: tt.kind}

			result, err := Jump(backend, tt.harnesses, target, promptOptions("do X"))

			if !errors.Is(err, harness.ErrFirstPromptUnsupported) {
				t.Fatalf("err = %v, want %v", err, harness.ErrFirstPromptUnsupported)
			}
			if strings.Contains(err.Error(), "do X") {
				t.Errorf("err = %q holds the prompt text", err)
			}
			if result.Launched || len(backend.commands) != 0 {
				t.Errorf("result = %+v, commands = %q, want no multiplexer command", result, backend.commands)
			}
			if files := promptFiles(t, dir); len(files) != 0 {
				t.Errorf("prompt files = %q, want none", files)
			}
		})
	}
}

func TestJumpRefusesSpecForTargetThatResumesASession(t *testing.T) {
	backend := noWindow()
	target := claudeTarget()
	target.ResumeToken = "5261db18-8eb8-4f3e-8bbf-f8605bc47f0c"

	_, err := Jump(backend, harness.DefaultRegistry, target, promptOptions("do X"))

	if !errors.Is(err, ErrSpecNeedsNewSession) {
		t.Errorf("err = %v, want %v", err, ErrSpecNeedsNewSession)
	}
	if len(backend.commands) != 0 {
		t.Errorf("commands = %q, want no multiplexer command", backend.commands)
	}
}

func TestJumpWithSpecStartsNewSessionWhenDefaultKindDropsTheResumeToken(t *testing.T) {
	promptDir(t)
	backend := noWindow()
	target := Target{Dir: "/wt", Name: "repo/feat", Harness: string(harness.KindCodex), ResumeToken: "codex-session"}
	opts := promptOptions("do X")
	opts.DefaultKind = string(harness.KindClaudeCode)

	result, err := Jump(backend, harness.DefaultRegistry, target, opts)
	if err != nil {
		t.Fatalf("Jump: %v", err)
	}

	if result.HarnessKind != string(harness.KindClaudeCode) || !uuidV4.MatchString(result.SessionID) {
		t.Errorf("result = %+v, want a new claude-code session", result)
	}
}

// execRecorder stands in for the process replacement of harness-exec.
type execRecorder struct {
	path   string
	argv   []string
	calls  int
	err    error
	stderr bytes.Buffer
}

func (r *execRecorder) command() HarnessExec {
	return HarnessExec{
		LookPath: func(file string) (string, error) { return "/bin/" + file, nil },
		Exec: func(path string, argv []string) error {
			r.calls++
			r.path, r.argv = path, argv

			return r.err
		},
		ResumeArgv: harness.DefaultRegistry.ResumeArgv,
		Stderr:     &r.stderr,
	}
}

func (r *execRecorder) stderrLines() int {
	return strings.Count(r.stderr.String(), "\n")
}

// launchedPaneArgs launches kind with prompt and returns the arguments its
// pane passes to harness-exec, with the launch result.
func launchedPaneArgs(t *testing.T, kind harness.Kind, prompt string) ([]string, Result) {
	t.Helper()

	promptDir(t)
	backend := noWindow()
	target := Target{Dir: "/wt", Name: "repo/feat", Harness: string(kind)}

	result, err := Jump(backend, harness.DefaultRegistry, target, promptOptions(prompt))
	if err != nil {
		t.Fatalf("Jump: %v", err)
	}

	return backend.paneArgv[2:], result
}

func TestHarnessExecAppendsTheExactPromptAndRemovesTheFile(t *testing.T) {
	args, launched := launchedPaneArgs(t, harness.KindClaudeCode, awkwardPrompt)
	recorder := &execRecorder{}

	code := recorder.command().Run(args)

	if code != 0 {
		t.Errorf("exit code = %d, want 0; stderr %q", code, recorder.stderr.String())
	}
	wantArgv := []string{"claude", "--session-id", launched.SessionID, "--name", "n", "--", awkwardPrompt}
	if recorder.path != "/bin/claude" || !slices.Equal(recorder.argv, wantArgv) {
		t.Errorf("exec = %q %q, want /bin/claude %q", recorder.path, recorder.argv, wantArgv)
	}
	if _, err := os.Stat(launched.PromptFile); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stat prompt file: %v, want the file gone", err)
	}
}

func TestHarnessExecResumesTheClaudeCodeSessionWhenThePromptFileIsGone(t *testing.T) {
	args, launched := launchedPaneArgs(t, harness.KindClaudeCode, "do X")
	if code := (&execRecorder{}).command().Run(args); code != 0 {
		t.Fatalf("first run: exit code = %d, want 0", code)
	}
	secondRun := &execRecorder{}

	code := secondRun.command().Run(args)

	if code != 0 {
		t.Errorf("exit code = %d, want 0; stderr %q", code, secondRun.stderr.String())
	}
	if want := []string{"claude", "--resume", launched.SessionID}; !slices.Equal(secondRun.argv, want) {
		t.Errorf("exec argv = %q, want %q", secondRun.argv, want)
	}
}

func TestHarnessExecFailsWhenThePromptFileIsGoneAndNoSessionCanResume(t *testing.T) {
	args, launched := launchedPaneArgs(t, harness.KindCodex, "do X")
	if err := os.Remove(launched.PromptFile); err != nil {
		t.Fatalf("remove prompt file: %v", err)
	}
	recorder := &execRecorder{}

	code := recorder.command().Run(args)

	if code != 1 {
		t.Errorf("exit code = %d, want 1", code)
	}
	if recorder.calls != 0 {
		t.Errorf("exec ran %d times with %q, want no exec", recorder.calls, recorder.argv)
	}
	if recorder.stderrLines() != 1 || !strings.Contains(recorder.stderr.String(), launched.PromptFile) {
		t.Errorf("stderr = %q, want one line that names the prompt file", recorder.stderr.String())
	}
}

func TestHarnessExecReportsFailuresWithoutThePromptText(t *testing.T) {
	const prompt = "review the payments module"

	tests := []struct {
		name    string
		command func(*execRecorder) HarnessExec
	}{
		{
			name: "the exec fails",
			command: func(r *execRecorder) HarnessExec {
				r.err = errExec
				return r.command()
			},
		},
		{
			name: "the harness is not on the PATH",
			command: func(r *execRecorder) HarnessExec {
				command := r.command()
				command.LookPath = func(string) (string, error) { return "", errExec }
				return command
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args, _ := launchedPaneArgs(t, harness.KindClaudeCode, prompt)
			recorder := &execRecorder{}

			code := tt.command(recorder).Run(args)

			if code != 1 {
				t.Errorf("exit code = %d, want 1", code)
			}
			stderr := recorder.stderr.String()
			if recorder.stderrLines() != 1 || strings.Contains(stderr, prompt) {
				t.Errorf("stderr = %q, want one line without the prompt text", stderr)
			}
		})
	}
}

func TestHarnessExecRejectsACommandLineItDidNotWrite(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{name: "no arguments", args: nil},
		{name: "no harness argv", args: []string{"--input-file", "/tmp/prompt", "--"}},
		{name: "no input file flag", args: []string{"--", "claude", "--session-id", "id"}},
		{name: "no separator", args: []string{"--input-file", "/tmp/prompt", "claude", "--"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recorder := &execRecorder{}

			code := recorder.command().Run(tt.args)

			if code != 1 || recorder.calls != 0 {
				t.Errorf("exit code = %d after %d execs, want 1 and no exec", code, recorder.calls)
			}
			if recorder.stderrLines() != 1 || !strings.Contains(recorder.stderr.String(), "usage:") {
				t.Errorf("stderr = %q, want one usage line", recorder.stderr.String())
			}
		})
	}
}
