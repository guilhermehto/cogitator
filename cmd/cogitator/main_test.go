package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/guilhermehto/cogitator/internal/agentcli"
	"github.com/guilhermehto/cogitator/internal/agentfeed"
	"github.com/guilhermehto/cogitator/internal/agents"
	"github.com/guilhermehto/cogitator/internal/config"
	"github.com/guilhermehto/cogitator/internal/pathnorm"
	"github.com/guilhermehto/cogitator/internal/records"
	"github.com/guilhermehto/cogitator/internal/tmuxinstall"
	"github.com/guilhermehto/cogitator/internal/zellijinstall"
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

func TestDetachedCodexHookIgnoresInheritedPane(t *testing.T) {
	if os.Getenv("COGITATOR_TEST_DETACHED_HOOK") == "1" {
		payload, err := io.ReadAll(codexHookStdin())
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]string
		if err := json.Unmarshal(payload, &fields); err != nil {
			t.Fatal(err)
		}
		if fields["session_id"] != "current" || fields["cogitator_pane_id"] != "" {
			t.Fatalf("detached hook payload = %s", payload)
		}
		return
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestDetachedCodexHookIgnoresInheritedPane$")
	cmd.Env = append(os.Environ(), "COGITATOR_TEST_DETACHED_HOOK=1", "ZELLIJ=0", "ZELLIJ_SESSION_NAME=elsewhere", "ZELLIJ_PANE_ID=6")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Stdin = strings.NewReader(`{"session_id":"current"}`)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("detached hook: %v\n%s", err, output)
	}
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

func TestRoutesJumpWithoutStartingTUI(t *testing.T) {
	p, calls, out := newTestProgram(t, true)
	row := slices.IndexFunc(p.subcommands, func(sub subcommand) bool { return sub.name == "jump" })
	if row < 0 {
		t.Fatalf("subcommands = %v, want jump", p.subcommands)
	}
	// The real handler exits the process, so only the route is under test.
	p.subcommands[row].run = func(args []string) {
		calls.subcommand = append(calls.subcommand, args)
	}
	jumpArgs := []string{"claude-code:abc", "--client", "/dev/ttys001"}

	routedCode := p.run(append([]string{"jump"}, jumpArgs...))
	unknownCode := p.run([]string{"jmp"})

	if routedCode != 0 || len(calls.subcommand) != 1 || !slices.Equal(calls.subcommand[0], jumpArgs) {
		t.Errorf("exit code = %d, handler calls = %v, want 0 and one call with %v", routedCode, calls.subcommand, jumpArgs)
	}
	if calls.tui != 0 {
		t.Errorf("TUI started %d times, want 0", calls.tui)
	}
	if stderr := out.stderr.String(); unknownCode != 2 || !strings.Contains(stderr, "jump") {
		t.Errorf("unknown command: exit code = %d, stderr = %q, want 2 and jump in the list", unknownCode, stderr)
	}
}

func TestRoutesDispatchWithoutStartingTUI(t *testing.T) {
	p, calls, out := newTestProgram(t, true)
	row := slices.IndexFunc(p.subcommands, func(sub subcommand) bool { return sub.name == "dispatch" })
	if row < 0 {
		t.Fatalf("subcommands = %v, want dispatch", p.subcommands)
	}
	// The real handler exits the process, so only the route is under test.
	p.subcommands[row].run = func(args []string) {
		calls.subcommand = append(calls.subcommand, args)
	}
	dispatchArgs := []string{"--name", "PAY-12", "--repo", "web", "--dry-run"}

	routedCode := p.run(append([]string{"dispatch"}, dispatchArgs...))
	unknownCode := p.run([]string{"dispach"})

	if routedCode != 0 || len(calls.subcommand) != 1 || !slices.Equal(calls.subcommand[0], dispatchArgs) {
		t.Errorf("exit code = %d, handler calls = %v, want 0 and one call with %v", routedCode, calls.subcommand, dispatchArgs)
	}
	if calls.tui != 0 {
		t.Errorf("TUI started %d times, want 0", calls.tui)
	}
	if stderr := out.stderr.String(); unknownCode != 2 || !strings.Contains(stderr, "dispatch") {
		t.Errorf("unknown command: exit code = %d, stderr = %q, want 2 and dispatch in the list", unknownCode, stderr)
	}
}

func TestRoutesWorkspacesWithoutStartingTUI(t *testing.T) {
	p, calls, out := newTestProgram(t, true)
	row := slices.IndexFunc(p.subcommands, func(sub subcommand) bool { return sub.name == "workspaces" })
	if row < 0 {
		t.Fatalf("subcommands = %v, want workspaces", p.subcommands)
	}
	// The real handler exits the process, so only the route is under test.
	p.subcommands[row].run = func(args []string) {
		calls.subcommand = append(calls.subcommand, args)
	}
	workspacesArgs := []string{"create", "--name", "frontend", "--repo", "web", "--repo", "docs"}

	routedCode := p.run(append([]string{"workspaces"}, workspacesArgs...))
	unknownCode := p.run([]string{"workspace"})

	if routedCode != 0 || len(calls.subcommand) != 1 || !slices.Equal(calls.subcommand[0], workspacesArgs) {
		t.Errorf("exit code = %d, handler calls = %v, want 0 and one call with %v", routedCode, calls.subcommand, workspacesArgs)
	}
	if calls.tui != 0 {
		t.Errorf("TUI started %d times, want 0", calls.tui)
	}
	if stderr := out.stderr.String(); unknownCode != 2 || !strings.Contains(stderr, "workspaces") {
		t.Errorf("unknown command: exit code = %d, stderr = %q, want 2 and workspaces in the list", unknownCode, stderr)
	}
}

func TestRoutesGuideWithoutStartingTUI(t *testing.T) {
	p, calls, out := newTestProgram(t, true)
	row := slices.IndexFunc(p.subcommands, func(sub subcommand) bool { return sub.name == "guide" })
	if row < 0 {
		t.Fatalf("subcommands = %v, want guide", p.subcommands)
	}
	// The real handler exits the process, so only the route is under test.
	p.subcommands[row].run = func(args []string) {
		calls.subcommand = append(calls.subcommand, args)
	}
	guideArgs := []string{"errors", "--skill"}

	routedCode := p.run(append([]string{"guide"}, guideArgs...))
	unknownCode := p.run([]string{"giude"})

	if routedCode != 0 || len(calls.subcommand) != 1 || !slices.Equal(calls.subcommand[0], guideArgs) {
		t.Errorf("exit code = %d, handler calls = %v, want 0 and one call with %v", routedCode, calls.subcommand, guideArgs)
	}
	if calls.tui != 0 {
		t.Errorf("TUI started %d times, want 0", calls.tui)
	}
	if stderr := out.stderr.String(); unknownCode != 2 || !strings.Contains(stderr, "guide") {
		t.Errorf("unknown command: exit code = %d, stderr = %q, want 2 and guide in the list", unknownCode, stderr)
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

type focusCall struct {
	id     string
	client string
}

// fakeAgentFeed stands in for the feed of a running TUI. Its embedded Feed is
// nil: the commands of these tests send no write operation.
type fakeAgentFeed struct {
	agentcli.Feed
	agents     []agents.Agent
	focusErr   error
	focusCalls []focusCall
}

func (f *fakeAgentFeed) List(context.Context) ([]agents.Agent, error) {
	return f.agents, nil
}

func (f *fakeAgentFeed) Focus(_ context.Context, id, client string) error {
	f.focusCalls = append(f.focusCalls, focusCall{id: id, client: client})

	return f.focusErr
}

func (f *fakeAgentFeed) Probe(context.Context) agentfeed.DialState {
	return agentfeed.Running
}

// newOverseerCommand returns the overseer command on feed, run from the
// multiplexer client "current-client", and the ID of its overseer agent. Its
// snapshot reads feed and a records directory with no file.
func newOverseerCommand(t *testing.T, feed *fakeAgentFeed) (overseerCommand, string, *bytes.Buffer) {
	t.Helper()

	folder := filepath.Join(t.TempDir(), "overseer")
	agentID, err := pathnorm.Canonical(folder)
	if err != nil {
		t.Fatalf("canonical overseer folder: %v", err)
	}

	recordsDir := records.Dir(t.TempDir())
	stderr := &bytes.Buffer{}
	command := overseerCommand{
		feed:          feed,
		folder:        func() (string, error) { return folder, nil },
		currentClient: func() string { return "current-client" },
		snapshot: agentcli.CLI{
			Feed:        feed,
			OpenRecords: func() (records.Reader, error) { return records.Open(recordsDir), nil },
			Stdout:      io.Discard,
			Stderr:      stderr,
			Now:         time.Now,
		},
		stderr: stderr,
	}

	return command, agentID, stderr
}

func TestOverseerFocusesTheOverseerFolder(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantClient string
	}{
		{"for the named client", []string{"--client", "/dev/ttys009"}, "/dev/ttys009"},
		{"for the invoking client by default", nil, "current-client"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			feed := &fakeAgentFeed{}
			command, agentID, stderr := newOverseerCommand(t, feed)

			code := command.run(context.Background(), tt.args)

			want := []focusCall{{id: agentID, client: tt.wantClient}}
			if code != 0 || !slices.Equal(feed.focusCalls, want) {
				t.Errorf("exit code = %d, focus calls = %+v, want 0 and %+v", code, feed.focusCalls, want)
			}
			if stderr.Len() != 0 {
				t.Errorf("stderr = %q, want empty", stderr.String())
			}
		})
	}
}

func TestOverseerReportsAFailedFocusInOneLine(t *testing.T) {
	tests := []struct {
		name     string
		focusErr error
		wantCode int
	}{
		{"no TUI runs", agentfeed.ErrNotRunning, 3},
		{"the TUI refuses", errors.New("agentfeed: busy"), 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			command, _, stderr := newOverseerCommand(t, &fakeAgentFeed{focusErr: tt.focusErr})

			code := command.run(context.Background(), nil)

			if code != tt.wantCode {
				t.Errorf("exit code = %d, want %d", code, tt.wantCode)
			}
			if got := stderr.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, tt.focusErr.Error()) {
				t.Errorf("stderr = %q, want one line with %q", got, tt.focusErr)
			}
		})
	}
}

func TestOverseerRefusesAnExtraWordWithoutAFocus(t *testing.T) {
	feed := &fakeAgentFeed{}
	command, _, stderr := newOverseerCommand(t, feed)

	code := command.run(context.Background(), []string{"sesions"})

	if code != 2 || len(feed.focusCalls) != 0 {
		t.Errorf("exit code = %d, focus calls = %+v, want 2 and none", code, feed.focusCalls)
	}
	if !strings.Contains(stderr.String(), "usage: cogitator overseer") {
		t.Errorf("stderr = %q, want the usage line", stderr.String())
	}
}

func TestOverseerPrimePrintsTheSnapshotWithoutAFocus(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{"as the session start hook runs it", []string{"prime"}},
		{"with a word after it", []string{"prime", "--client", "/dev/ttys009"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			feed := &fakeAgentFeed{}
			command, _, stderr := newOverseerCommand(t, feed)
			stdout := &bytes.Buffer{}
			command.snapshot.Stdout = stdout

			code := command.run(context.Background(), tt.args)

			if code != 0 || len(feed.focusCalls) != 0 {
				t.Errorf("exit code = %d, focus calls = %+v, want 0 and none", code, feed.focusCalls)
			}
			if snapshot := stdout.String(); !strings.HasPrefix(snapshot, "cogitator overseer snapshot of ") || !strings.Contains(snapshot, "\nclient: current-client\n") {
				t.Errorf("stdout = %q, want the snapshot with the client that runs the command", snapshot)
			}
			if stderr.Len() != 0 {
				t.Errorf("stderr = %q, want empty", stderr.String())
			}
		})
	}
}

func TestOverseerPrimeNamesNoClientWhenTheMultiplexerGivesNone(t *testing.T) {
	command, _, stderr := newOverseerCommand(t, &fakeAgentFeed{})
	command.currentClient = func() string { return "" }
	stdout := &bytes.Buffer{}
	command.snapshot.Stdout = stdout

	code := command.run(context.Background(), []string{"prime"})

	if code != 0 || stderr.Len() != 0 {
		t.Errorf("exit code = %d, stderr = %q, want 0 and empty", code, stderr.String())
	}
	if snapshot := stdout.String(); !strings.HasPrefix(snapshot, "cogitator overseer snapshot of ") || strings.Contains(snapshot, "\nclient: ") {
		t.Errorf("stdout = %q, want the snapshot with no client line", snapshot)
	}
}

func TestRoutesOverseerWithoutStartingTUI(t *testing.T) {
	p, calls, out := newTestProgram(t, true)
	row := slices.IndexFunc(p.subcommands, func(sub subcommand) bool { return sub.name == "overseer" })
	if row < 0 {
		t.Fatalf("subcommands = %v, want overseer", p.subcommands)
	}
	// The real handler exits the process, so only the route is under test.
	p.subcommands[row].run = func(args []string) {
		calls.subcommand = append(calls.subcommand, args)
	}
	overseerArgs := []string{"--client", "/dev/ttys001"}

	routedCode := p.run(append([]string{"overseer"}, overseerArgs...))
	unknownCode := p.run([]string{"sesions"})

	if routedCode != 0 || len(calls.subcommand) != 1 || !slices.Equal(calls.subcommand[0], overseerArgs) {
		t.Errorf("exit code = %d, handler calls = %v, want 0 and one call with %v", routedCode, calls.subcommand, overseerArgs)
	}
	if calls.tui != 0 {
		t.Errorf("TUI started %d times, want 0", calls.tui)
	}
	if stderr := out.stderr.String(); unknownCode != 2 || !strings.Contains(stderr, "overseer") {
		t.Errorf("unknown command: exit code = %d, stderr = %q, want 2 and overseer in the list", unknownCode, stderr)
	}
}

func TestAgentsListGivesTheRoleKeyToTheOverseerOnly(t *testing.T) {
	feed := &fakeAgentFeed{agents: []agents.Agent{
		{ID: "/data/overseer", Dir: "/data/overseer", Kind: agents.KindWorktree, Role: agents.RoleOverseer},
		{ID: "/w/feat", Dir: "/w/feat", Kind: agents.KindWorktree, Repo: "/r/api", Branch: "feat"},
	}}
	stdout := &bytes.Buffer{}

	if err := printAgents(context.Background(), feed, stdout); err != nil {
		t.Fatalf("agents list: %v", err)
	}

	var listed struct {
		Version int              `json:"version"`
		Agents  []map[string]any `json:"agents"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &listed); err != nil {
		t.Fatalf("decode %q: %v", stdout.String(), err)
	}
	if listed.Version != 1 || len(listed.Agents) != 2 {
		t.Fatalf("output = %s, want version 1 and two agents", stdout.String())
	}
	if role := listed.Agents[0]["role"]; role != "overseer" {
		t.Errorf("overseer role = %v, want overseer", role)
	}
	if role, has := listed.Agents[1]["role"]; has {
		t.Errorf("worktree agent has role %v, want no role key", role)
	}
}

const installedBinary = "/opt/bin/cogitator"

func readInstalled(t *testing.T, path string) string {
	t.Helper()

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	return string(content)
}

func TestTmuxInstallKeepsTheOverseerKeyOfTheLastInstall(t *testing.T) {
	home := t.TempDir()
	installer := tmuxinstall.Installer{
		Home:      home,
		OwnedPath: filepath.Join(home, ".config", "cogitator", "tmux.conf"),
		Out:       &bytes.Buffer{},
		Warn:      &bytes.Buffer{},
	}
	steps := []struct {
		name        string
		overseerKey string
		wantBind    string
	}{
		{name: "no flag on a new install", wantBind: "bind O run-shell"},
		{name: "--overseer-key g", overseerKey: "g", wantBind: "bind g run-shell"},
		{name: "no flag after --overseer-key g", wantBind: "bind g run-shell"},
	}

	for _, step := range steps {
		opts := tmuxinstall.Options{Binary: installedBinary, OverseerKey: step.overseerKey, NoReload: true}
		if err := installTmuxKeys(installer, opts); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}

		owned := readInstalled(t, installer.OwnedPath)
		if strings.Count(owned, " overseer --client") != 1 || !strings.Contains(owned, step.wantBind) {
			t.Fatalf("%s: want one overseer line with %q in:\n%s", step.name, step.wantBind, owned)
		}
	}
}

func TestZellijInstallKeepsTheOverseerKeyOfTheLastInstall(t *testing.T) {
	home := t.TempDir()
	conf := filepath.Join(home, "config.kdl")
	installer := zellijinstall.Installer{Home: home, Out: &bytes.Buffer{}}
	steps := []struct {
		name        string
		overseerKey string
		wantBind    string
	}{
		{name: "no flag on a new install", wantBind: `bind "O" { Run`},
		{name: "--overseer-key G", overseerKey: "G", wantBind: `bind "G" { Run`},
		{name: "no flag after --overseer-key G", wantBind: `bind "G" { Run`},
	}

	for _, step := range steps {
		opts := zellijinstall.Options{Binary: installedBinary, OverseerKey: step.overseerKey, ConfigPath: conf}
		if err := installZellijKeys(installer, opts); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}

		content := readInstalled(t, conf)
		if strings.Count(content, `"overseer"`) != 1 || !strings.Contains(content, step.wantBind+` "`+installedBinary+`" "overseer"`) {
			t.Fatalf("%s: want one overseer bind with %q in:\n%s", step.name, step.wantBind, content)
		}
	}
}
