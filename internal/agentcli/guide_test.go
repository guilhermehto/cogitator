package agentcli_test

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/guilhermehto/cogitator/internal/agentcli"
)

// runGuide runs `cogitator guide <args>`.
func runGuide(args ...string) outcome {
	var stdout, stderr bytes.Buffer
	cli := agentcli.CLI{Stdout: &stdout, Stderr: &stderr}

	exitCode := cli.Guide(args)
	return outcome{exitCode: exitCode, stdout: stdout.String(), stderr: stderr.String()}
}

func TestGuide_ErrorsListsTheEightExitClasses(t *testing.T) {
	got := runGuide("errors")

	if got.exitCode != 0 || got.stderr != "" {
		t.Fatalf("exit = %d, stderr = %q, want 0 and no line on stderr", got.exitCode, got.stderr)
	}

	classes := []string{"ok", "failed", "usage", "unavailable", "not_found", "ambiguous", "refused", "retry"}
	for exitCode, class := range classes {
		row := fmt.Sprintf("\n| %d    | `%s`", exitCode, class)
		if !strings.Contains(got.stdout, row) {
			t.Errorf("the section errors lacks the row of exit code %d, class %s:\n%s", exitCode, class, got.stdout)
		}
	}
	if !strings.Contains(got.stdout, "run a command again only when `error.retry` is `same_command`") {
		t.Errorf("the section errors lacks the retry rule:\n%s", got.stdout)
	}
}

func TestGuide_PrintsTheFullGuideWithNoSection(t *testing.T) {
	got := runGuide()

	if got.exitCode != 0 || got.stderr != "" {
		t.Fatalf("exit = %d, stderr = %q, want 0 and no line on stderr", got.exitCode, got.stderr)
	}
	for _, heading := range []string{"# cogitator guide\n", "\n## Rules\n", "\n## Commands\n", "\n## Recall\n", "\n## Standup\n", "\n## Errors\n"} {
		if !strings.Contains(got.stdout, heading) {
			t.Errorf("the guide lacks the heading %q", heading)
		}
	}
}

func TestGuide_PrintsOneSectionAlone(t *testing.T) {
	got := runGuide("standup")

	if got.exitCode != 0 || !strings.HasPrefix(got.stdout, "## Standup\n") {
		t.Errorf("exit = %d, stdout starts with %q, want the section standup", got.exitCode, strings.SplitN(got.stdout, "\n", 2)[0])
	}
	if strings.Contains(got.stdout, "## Recall") || strings.Contains(got.stdout, "## Errors") {
		t.Errorf("stdout holds another section:\n%s", got.stdout)
	}
}

func TestGuide_PrintsTheSkillStubWithSkill(t *testing.T) {
	got := runGuide("--skill")

	if got.exitCode != 0 || !strings.HasPrefix(got.stdout, "---\nname: cogitator\n") ||
		!strings.HasSuffix(got.stdout, "\nRun `cogitator guide` and follow it.\n") {
		t.Errorf("exit = %d, stdout = %q, want the skill file that sends an agent to the guide", got.exitCode, got.stdout)
	}
}

func TestGuide_RefusesBadArgumentsAsAUsageError(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"section that does not exist", []string{"dispach"}},
		{"two sections", []string{"recall", "errors"}},
		{"skill with a section", []string{"--skill", "recall"}},
		{"flag that does not exist", []string{"--json"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := runGuide(tc.args...)

			if got.exitCode != 2 || got.stdout != "" {
				t.Errorf("exit = %d, stdout = %q, want 2 and no text on stdout", got.exitCode, got.stdout)
			}
			if !strings.Contains(got.stderr, "usage: cogitator guide [recall|standup|errors] [--skill]") {
				t.Errorf("stderr = %q, want the usage", got.stderr)
			}
		})
	}
}
