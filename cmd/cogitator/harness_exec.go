package main

import (
	"os"
	"os/exec"
	"syscall"

	"github.com/guilhermehto/cogitator/internal/harness"
	"github.com/guilhermehto/cogitator/internal/launch"
)

// runHarnessExecCommand replaces this process with the harness of a launch
// that has a first prompt. Only the pane command that internal/launch writes
// calls it.
func runHarnessExecCommand(args []string) {
	harnessExec := launch.HarnessExec{
		LookPath: exec.LookPath,
		Exec: func(path string, argv []string) error {
			return syscall.Exec(path, argv, os.Environ())
		},
		ResumeArgv: harness.DefaultRegistry.ResumeArgv,
		Stderr:     os.Stderr,
	}

	os.Exit(harnessExec.Run(args))
}
