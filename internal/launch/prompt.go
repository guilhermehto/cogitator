package launch

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
)

// A first prompt never enters the multiplexer command line: tmux types that
// line into a shell and zellij keeps it to run the pane again. The prompt goes
// to a one-shot file, and the pane runs
//
//	<cogitator> harness-exec --input-file <file> -- <harness argv without the prompt>
//
// which takes the prompt from the file and replaces itself with the harness.
//
// The part before the "--" must not hold the name of a harness, not even
// inside another word: the pane matchers find a harness by a substring of the
// pane command, so "--prompt-file" would make every such pane an omp pane.

// HarnessExecCommand is the cogitator subcommand that the pane of a launch
// with a first prompt runs.
const HarnessExecCommand = "harness-exec"

const (
	inputFileFlag    = "--input-file"
	promptFilePrefix = "cogitator-launch-"
	harnessExecUsage = "usage: cogitator " + HarnessExecCommand + " " + inputFileFlag + " FILE -- ARGV..."
)

// paneArgv is the argv that the pane runs. With a prompt it writes the prompt
// file and returns its path.
func (c harnessCommand) paneArgv() (argv []string, promptFile string, err error) {
	if c.prompt == "" {
		return c.argv, "", nil
	}

	binary, err := os.Executable()
	if err != nil {
		return nil, "", fmt.Errorf("launch: resolve the cogitator binary: %w", err)
	}

	promptFile, err = writePromptFile(c.prompt)
	if err != nil {
		return nil, "", err
	}

	return harnessExecArgv(binary, promptFile, c.argv), promptFile, nil
}

func harnessExecArgv(binary, promptFile string, harnessArgv []string) []string {
	return append([]string{binary, HarnessExecCommand, inputFileFlag, promptFile, "--"}, harnessArgv...)
}

func parseHarnessExecArgs(args []string) (promptFile string, harnessArgv []string, err error) {
	if len(args) < 4 || args[0] != inputFileFlag || args[2] != "--" {
		return "", nil, errors.New(harnessExecUsage)
	}

	return args[1], args[3:], nil
}

// writePromptFile relies on os.CreateTemp for the 0600 mode.
func writePromptFile(prompt string) (string, error) {
	file, err := os.CreateTemp("", promptFilePrefix+"*")
	if err != nil {
		return "", fmt.Errorf("launch: create the prompt file: %w", err)
	}

	_, writeErr := file.WriteString(prompt)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		discardPromptFile(file.Name())
		return "", fmt.Errorf("launch: write the prompt file: %w", err)
	}

	return file.Name(), nil
}

func discardPromptFile(path string) {
	if path == "" {
		return
	}

	os.Remove(path) //nolint:errcheck // best-effort cleanup of the temp file
}

// takePrompt reads the prompt and removes its file, so the prompt runs once.
func takePrompt(promptFile string) (string, error) {
	prompt, err := os.ReadFile(promptFile)
	if err != nil {
		return "", err
	}

	if err := os.Remove(promptFile); err != nil {
		return "", err
	}

	return string(prompt), nil
}

// HarnessExec runs `cogitator harness-exec`. Its fields are what the command
// takes from the process.
type HarnessExec struct {
	LookPath func(file string) (string, error)
	// Exec replaces the process with argv. syscall.Exec returns only when it
	// fails.
	Exec func(path string, argv []string) error
	// ResumeArgv gives the argv that resumes the session a launch argv
	// started; ok is false when that argv fixed no session ID.
	ResumeArgv func(launchArgv []string) (argv []string, ok bool)
	Stderr     io.Writer
}

// Run executes the arguments after `harness-exec` and returns the exit code
// of a failure: one line on Stderr and 1.
func (e HarnessExec) Run(args []string) int {
	if err := e.run(args); err != nil {
		fmt.Fprintf(e.Stderr, "cogitator %s: %v\n", HarnessExecCommand, err)
		return 1
	}

	return 0
}

func (e HarnessExec) run(args []string) error {
	promptFile, launchArgv, err := parseHarnessExecArgs(args)
	if err != nil {
		return err
	}

	argv, err := e.harnessArgv(promptFile, launchArgv)
	if err != nil {
		return err
	}

	path, err := e.LookPath(argv[0])
	if err != nil {
		return err
	}

	return e.Exec(path, argv)
}

// harnessArgv is launchArgv with the prompt of promptFile as its last
// argument. A missing file means the pane command runs a second time (zellij
// runs it again when it resurrects a session): the prompt already ran, and a
// launch argv with a session ID starts only once, so the session is resumed.
func (e HarnessExec) harnessArgv(promptFile string, launchArgv []string) ([]string, error) {
	prompt, err := takePrompt(promptFile)
	if err == nil {
		return append(launchArgv, prompt), nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}

	resumeArgv, ok := e.ResumeArgv(launchArgv)
	if !ok {
		return nil, fmt.Errorf("prompt file %s is gone and the launch has no session to resume", promptFile)
	}

	return resumeArgv, nil
}
