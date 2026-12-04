package main

import (
	"bytes"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/guilhermehto/cogitator/internal/config"
)

// entryCalls records which entry points a command line reached.
type entryCalls struct {
	tui        int
	tuiVersion string
	status     int
	demo       int
	subcommand [][]string
}

type programOutput struct {
	stdout bytes.Buffer
	stderr bytes.Buffer
}

// newTestProgram returns a program whose entry points only record the call.
// Its log file goes to a temp state directory.
func newTestProgram(t *testing.T, interactive bool) (program, *entryCalls, *programOutput) {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())

	calls := &entryCalls{}
	out := &programOutput{}
	p := program{
		subcommands: subcommands(),
		hidden:      hiddenSubcommands(),
		stdout:      &out.stdout,
		stderr:      &out.stderr,
		interactive: func() bool { return interactive },
		tui: func(_ *config.Config, _ *slog.Logger, version string, _, _ bool) error {
			calls.tui++
			calls.tuiVersion = version

			return nil
		},
		status: func(*config.Config, *slog.Logger) error {
			calls.status++

			return nil
		},
		demo: func(*config.Config, *slog.Logger) error {
			calls.demo++

			return nil
		},
	}

	return p, calls, out
}

func TestRefusesUnknownCommandWithoutStartingTUI(t *testing.T) {
	p, calls, out := newTestProgram(t, true)

	code := p.run([]string{"sesions"})

	if code != 2 {
		t.Errorf("exit code = %d, want 2", code)
	}
	if calls.tui != 0 {
		t.Errorf("TUI started %d times, want 0", calls.tui)
	}

	stderr := out.stderr.String()
	if !strings.Contains(stderr, "unknown command sesions") {
		t.Errorf("stderr = %q, want it to name the unknown command", stderr)
	}
	for _, name := range []string{"pick", "next", "agents", "tmux", "zellij", "setup", "hooks", "claude-hook", "codex-hook", "omp-hook"} {
		if !strings.Contains(stderr, name) {
			t.Errorf("stderr = %q, want it to list subcommand %q", stderr, name)
		}
	}
}

func TestRefusesWordAfterFlagWithoutStartingTUI(t *testing.T) {
	tests := []struct {
		name string
		args []string
		word string
	}{
		{name: "unknown word", args: []string{"--bell", "sesions"}, word: "sesions"},
		{name: "subcommand name", args: []string{"--bell", "pick"}, word: "pick"},
		{name: "after a flag value", args: []string{"--log-level", "debug", "sesions"}, word: "sesions"},
		{name: "after a one-shot flag", args: []string{"--status", "sesions"}, word: "sesions"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, calls, out := newTestProgram(t, true)

			code := p.run(tt.args)

			if code != 2 {
				t.Errorf("exit code = %d, want 2", code)
			}
			if calls.tui != 0 || calls.status != 0 || calls.demo != 0 {
				t.Errorf("calls = %+v, want no entry point", *calls)
			}

			stderr := out.stderr.String()
			if !strings.Contains(stderr, "unknown command "+tt.word) || !strings.Contains(stderr, "subcommands: pick, next, agents") {
				t.Errorf("stderr = %q, want the unknown command and the subcommands", stderr)
			}
		})
	}
}

func TestRunsKnownSubcommandWithItsArguments(t *testing.T) {
	p, calls, _ := newTestProgram(t, false)
	p.subcommands = []subcommand{{"pick", func(args []string) {
		calls.subcommand = append(calls.subcommand, args)
	}}}

	code := p.run([]string{"pick", "--client", "/dev/ttys001"})

	if code != 0 {
		t.Errorf("exit code = %d, want 0", code)
	}
	if len(calls.subcommand) != 1 || !slices.Equal(calls.subcommand[0], []string{"--client", "/dev/ttys001"}) {
		t.Errorf("subcommand calls = %v, want one call with the remaining arguments", calls.subcommand)
	}
	if calls.tui != 0 {
		t.Errorf("TUI started %d times, want 0", calls.tui)
	}
}

func TestRoutesHarnessExecWithoutListingIt(t *testing.T) {
	p, calls, out := newTestProgram(t, false)
	row := slices.IndexFunc(p.hidden, func(sub subcommand) bool { return sub.name == "harness-exec" })
	if row < 0 {
		t.Fatalf("hidden subcommands = %v, want harness-exec", p.hidden)
	}
	// The real handler replaces the process, so only the route is under test.
	p.hidden[row].run = func(args []string) {
		calls.subcommand = append(calls.subcommand, args)
	}
	harnessExecArgs := []string{"--input-file", "/tmp/launch-file", "--", "claude", "--"}

	routedCode := p.run(append([]string{"harness-exec"}, harnessExecArgs...))
	unknownCode := p.run([]string{"sesions"})

	if routedCode != 0 || len(calls.subcommand) != 1 || !slices.Equal(calls.subcommand[0], harnessExecArgs) {
		t.Errorf("exit code = %d, handler calls = %v, want 0 and one call with %v", routedCode, calls.subcommand, harnessExecArgs)
	}
	if calls.tui != 0 {
		t.Errorf("TUI started %d times, want 0", calls.tui)
	}
	if stderr := out.stderr.String(); unknownCode != 2 || strings.Contains(stderr, "harness-exec") {
		t.Errorf("unknown command: exit code = %d, stderr = %q, want 2 and no harness-exec in the list", unknownCode, stderr)
	}
}

func TestRoutesStandupWithoutStartingTUI(t *testing.T) {
	p, calls, out := newTestProgram(t, true)
	row := slices.IndexFunc(p.subcommands, func(sub subcommand) bool { return sub.name == "standup" })
	if row < 0 {
		t.Fatalf("subcommands = %v, want standup", p.subcommands)
	}
	// The real handler exits the process, so only the route is under test.
	p.subcommands[row].run = func(args []string) {
		calls.subcommand = append(calls.subcommand, args)
	}

	routedCode := p.run([]string{"standup", "--all"})
	unknownCode := p.run([]string{"sesions"})

	if routedCode != 0 || len(calls.subcommand) != 1 || !slices.Equal(calls.subcommand[0], []string{"--all"}) {
		t.Errorf("exit code = %d, handler calls = %v, want 0 and one call with [--all]", routedCode, calls.subcommand)
	}
	if calls.tui != 0 {
		t.Errorf("TUI started %d times, want 0", calls.tui)
	}
	if stderr := out.stderr.String(); unknownCode != 2 || !strings.Contains(stderr, "standup") {
		t.Errorf("unknown command: exit code = %d, stderr = %q, want 2 and standup in the list", unknownCode, stderr)
	}
}

func TestRefusesTUIWithoutTerminal(t *testing.T) {
	for _, args := range [][]string{nil, {"--bell"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			p, calls, out := newTestProgram(t, false)

			code := p.run(args)

			if code != 2 {
				t.Errorf("exit code = %d, want 2", code)
			}
			if calls.tui != 0 {
				t.Errorf("TUI started %d times, want 0", calls.tui)
			}

			stderr := out.stderr.String()
			if !strings.Contains(stderr, "terminal") || !strings.Contains(stderr, "subcommands: pick, next, agents") {
				t.Errorf("stderr = %q, want the terminal requirement and the subcommands", stderr)
			}
		})
	}
}

func TestStartsTUIOnTerminal(t *testing.T) {
	p, calls, out := newTestProgram(t, true)

	code := p.run(nil)

	if code != 0 {
		t.Errorf("exit code = %d, want 0", code)
	}
	if calls.tui != 1 {
		t.Errorf("TUI started %d times, want 1", calls.tui)
	}
	if calls.tuiVersion != version {
		t.Errorf("TUI version = %q, want %q", calls.tuiVersion, version)
	}
	if out.stderr.Len() != 0 {
		t.Errorf("stderr = %q, want empty", out.stderr.String())
	}
}

func TestOneShotFlagsRunWithoutTerminal(t *testing.T) {
	tests := []struct {
		flag string
		want entryCalls
	}{
		{flag: "--status", want: entryCalls{status: 1}},
		{flag: "--demo", want: entryCalls{demo: 1}},
		{flag: "--version", want: entryCalls{}},
	}

	for _, tt := range tests {
		t.Run(tt.flag, func(t *testing.T) {
			p, calls, out := newTestProgram(t, false)

			code := p.run([]string{tt.flag})

			if code != 0 {
				t.Errorf("exit code = %d, want 0", code)
			}
			if calls.status != tt.want.status || calls.demo != tt.want.demo || calls.tui != 0 {
				t.Errorf("calls = %+v, want %+v", *calls, tt.want)
			}
			if out.stderr.Len() != 0 {
				t.Errorf("stderr = %q, want empty", out.stderr.String())
			}
		})
	}
}

func TestVersionFlagPrintsVersionLine(t *testing.T) {
	p, _, out := newTestProgram(t, false)

	p.run([]string{"--version"})

	if got := out.stdout.String(); got != versionLine()+"\n" {
		t.Errorf("stdout = %q, want the version line", got)
	}
}

func TestRejectsUnknownFlagWithoutStartingTUI(t *testing.T) {
	p, calls, _ := newTestProgram(t, true)

	code := p.run([]string{"--no-such-flag"})

	if code != 2 {
		t.Errorf("exit code = %d, want 2", code)
	}
	if calls.tui != 0 {
		t.Errorf("TUI started %d times, want 0", calls.tui)
	}
}
