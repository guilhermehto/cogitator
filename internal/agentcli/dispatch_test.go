package agentcli_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/guilhermehto/cogitator/internal/agentcli"
	"github.com/guilhermehto/cogitator/internal/agentfeed"
	"github.com/guilhermehto/cogitator/internal/control"
	"github.com/guilhermehto/cogitator/internal/harness"
	"github.com/guilhermehto/cogitator/internal/records"
)

// markerPrompt is a first prompt that no other text of a test holds.
const markerPrompt = "do X with the zebra-quartz tokens"

// sentDispatch is one request that the command sent to the TUI.
type sentDispatch struct {
	op   string
	args control.DispatchArgs
	wait time.Duration
}

// dispatchFeed is the feed of a running TUI that answers each write
// operation with receipt, or with failed, and keeps the requests.
type dispatchFeed struct {
	fakeFeed
	receipt control.Receipt
	failed  error
	sent    *[]sentDispatch
}

func answeringFeed(receipt control.Receipt, failed error) dispatchFeed {
	return dispatchFeed{fakeFeed: runningFeed(), receipt: receipt, failed: failed, sent: &[]sentDispatch{}}
}

func (f dispatchFeed) Do(_ context.Context, op string, raw json.RawMessage, wait time.Duration) (json.RawMessage, error) {
	var args control.DispatchArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, err
	}
	*f.sent = append(*f.sent, sentDispatch{op: op, args: args, wait: wait})

	if f.failed != nil {
		return nil, f.failed
	}
	return json.Marshal(control.DispatchResult{Receipt: f.receipt})
}

// runDispatch runs `cogitator dispatch <args>` with stdin as its input.
func runDispatch(t *testing.T, feed agentcli.Feed, stdin string, args ...string) outcome {
	t.Helper()

	dispatch := func(cli agentcli.CLI, ctx context.Context, args []string) int {
		return cli.Dispatch(ctx, strings.NewReader(stdin), args)
	}
	return runCommand(t, dispatch, feed, saved{}, args...)
}

// onlyRequest returns the one request that the command sent.
func onlyRequest(t *testing.T, feed dispatchFeed) sentDispatch {
	t.Helper()

	if len(*feed.sent) != 1 {
		t.Fatalf("the command sent %d requests, want one", len(*feed.sent))
	}
	return (*feed.sent)[0]
}

func decodeReceipt(t *testing.T, got outcome) control.Receipt {
	t.Helper()

	var doc struct {
		OK      bool            `json:"ok"`
		TUI     string          `json:"tui"`
		Receipt control.Receipt `json:"receipt"`
	}
	if err := json.Unmarshal([]byte(got.stdout), &doc); err != nil {
		t.Fatalf("stdout is not a JSON document: %v\n%s", err, got.stdout)
	}
	if !doc.OK || doc.TUI != "running" {
		t.Fatalf("stdout = %s, want ok from the running TUI", got.stdout)
	}
	return doc.Receipt
}

func createdReceipt() control.Receipt {
	return control.Receipt{
		Outcome:   control.OutcomeCreated,
		Key:       "task:beads:beads-abc",
		Handle:    "claude-code:0b0c",
		Harness:   harness.KindClaudeCode,
		SessionID: "0b0c",
		Dir:       "/worktrees/web-PAY-12",
		Place:     records.PlaceWorktree,
		Repos:     []string{"/src/web"},
		Branch:    "PAY-12",
		Name:      "PAY-12",
		Task:      &records.Task{Tracker: "beads", ID: "beads-abc"},
		Window:    true,
		Delivery:  control.Delivery{State: records.DeliveryUnconfirmed},
	}
}

func TestDispatch_SendsTheRequestToTheTUIAndPrintsItsReceipt(t *testing.T) {
	existing := createdReceipt()
	existing.Outcome, existing.ExistingReason = control.OutcomeExisting, control.ReasonSameTask

	for _, receipt := range []control.Receipt{createdReceipt(), existing} {
		t.Run(receipt.Outcome, func(t *testing.T) {
			feed := answeringFeed(receipt, nil)

			got := runDispatch(t, feed, "", "--name", "PAY-12", "--repo", "web", "--prompt", markerPrompt,
				"--task", "beads:beads-abc", "--task-title", tokenTask.Title, "--task-url", tokenTask.URL,
				"--purpose", "Move the tokens", "--branch", "pay/12", "--harness", "codex", "--key", "attempt-1")

			if got.exitCode != 0 || got.stderr != "" {
				t.Fatalf("exit = %d, stderr = %q, stdout = %s, want exit 0", got.exitCode, got.stderr, got.stdout)
			}
			if printed := decodeReceipt(t, got); !reflect.DeepEqual(printed, receipt) {
				t.Errorf("receipt = %+v, want that of the TUI %+v", printed, receipt)
			}

			wantArgs := control.DispatchArgs{
				Name:    "PAY-12",
				Repos:   []string{"web"},
				Branch:  "pay/12",
				Harness: "codex",
				Prompt:  markerPrompt,
				Task:    tokenTask,
				Purpose: "Move the tokens",
				Key:     "attempt-1",
			}
			sent := onlyRequest(t, feed)
			if sent.op != control.OpDispatch || !reflect.DeepEqual(sent.args, wantArgs) || sent.wait != 60*time.Second {
				t.Errorf("request = %+v, want the operation dispatch with %+v and a wait of 60s", sent, wantArgs)
			}
		})
	}
}

func TestDispatch_SendsTheWorkspaceTheDryRunAndTheWait(t *testing.T) {
	feed := answeringFeed(createdReceipt(), nil)

	got := runDispatch(t, feed, "", "--dry-run", "--workspace", "shop", "--name", "PAY-12", "--wait", "90s")

	sent := onlyRequest(t, feed)
	if got.exitCode != 0 || sent.args.Workspace != "shop" || !sent.args.DryRun || len(sent.args.Repos) != 0 || sent.wait != 90*time.Second {
		t.Errorf("exit = %d, request = %+v, want a dry run for the workspace shop with a wait of 90s", got.exitCode, sent)
	}
}

func TestDispatch_MakesARelativeRepositoryPathAbsoluteAndKeepsABaseName(t *testing.T) {
	feed := answeringFeed(createdReceipt(), nil)
	workDir := sessionDir(t)
	t.Chdir(workDir)

	runDispatch(t, feed, "", "--name", "PAY-12", "--workspace", "shop", "--repo", "./api", "--repo", "web", "--repo", "/src/docs")

	want := []string{filepath.Join(workDir, "api"), "web", "/src/docs"}
	if sent := onlyRequest(t, feed); !slices.Equal(sent.args.Repos, want) {
		t.Errorf("repos = %v, want %v", sent.args.Repos, want)
	}
}

func TestDispatch_ReadsTheFirstPromptFromAFileOrFromStdin(t *testing.T) {
	promptFile := filepath.Join(t.TempDir(), "prompt.md")
	if err := os.WriteFile(promptFile, []byte(markerPrompt), 0o600); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name  string
		stdin string
		file  string
	}{
		{name: "a file", file: promptFile},
		{name: "stdin", stdin: markerPrompt, file: "-"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			feed := answeringFeed(createdReceipt(), nil)

			got := runDispatch(t, feed, tc.stdin, "--name", "PAY-12", "--repo", "web", "--prompt-file", tc.file)

			if sent := onlyRequest(t, feed); got.exitCode != 0 || sent.args.Prompt != markerPrompt {
				t.Errorf("exit = %d, prompt = %q, want the text of %s", got.exitCode, sent.args.Prompt, tc.name)
			}
		})
	}
}

func TestDispatch_RefusesAWrongCommandLineWithoutACallOfTheTUI(t *testing.T) {
	dir := t.TempDir()
	largePrompt := filepath.Join(dir, "large.md")
	if err := os.WriteFile(largePrompt, []byte(strings.Repeat("x", 20<<10)), 0o600); err != nil {
		t.Fatal(err)
	}
	emptyPrompt := filepath.Join(dir, "empty.md")
	if err := os.WriteFile(emptyPrompt, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name     string
		args     []string
		wantCode string
	}{
		{name: "no name", args: []string{"--repo", "web"}, wantCode: "bad_args"},
		{name: "no repository and no workspace", args: []string{"--name", "PAY-12"}, wantCode: "bad_args"},
		{name: "a prompt file of 20 KiB", args: []string{"--name", "PAY-12", "--repo", "web", "--prompt-file", largePrompt}, wantCode: "prompt_too_large"},
		{name: "a prompt of 20 KiB", args: []string{"--name", "PAY-12", "--repo", "web", "--prompt", strings.Repeat("x", 20<<10)}, wantCode: "prompt_too_large"},
		{name: "an empty prompt file", args: []string{"--name", "PAY-12", "--repo", "web", "--prompt-file", emptyPrompt}, wantCode: "bad_args"},
		{name: "a prompt file that does not exist", args: []string{"--name", "PAY-12", "--repo", "web", "--prompt-file", filepath.Join(dir, "none.md")}, wantCode: "bad_args"},
		{name: "a prompt and a prompt file", args: []string{"--name", "PAY-12", "--repo", "web", "--prompt", "do X", "--prompt-file", emptyPrompt}, wantCode: "bad_args"},
		{name: "a task with no ID", args: []string{"--name", "PAY-12", "--repo", "web", "--task", "beads"}, wantCode: "bad_args"},
		{name: "a task title with no task", args: []string{"--name", "PAY-12", "--repo", "web", "--task-title", "Migrate"}, wantCode: "bad_args"},
		{name: "a wait above 110 seconds", args: []string{"--name", "PAY-12", "--repo", "web", "--wait", "111s"}, wantCode: "bad_args"},
		{name: "a wait below 1 second", args: []string{"--name", "PAY-12", "--repo", "web", "--wait", "0s"}, wantCode: "bad_args"},
		{name: "a word that is no option", args: []string{"--name", "PAY-12", "--repo", "web", "now"}, wantCode: "bad_args"},
		{name: "an option that does not exist", args: []string{"--name", "PAY-12", "--repo", "web", "--force"}, wantCode: "bad_args"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			feed := answeringFeed(createdReceipt(), nil)

			got := runDispatch(t, feed, "", tc.args...)

			doc := decode(t, got)
			if got.exitCode != 2 || doc.Error == nil || doc.Error.Code != tc.wantCode || doc.Error.Class != "usage" {
				t.Errorf("exit = %d, stdout = %s, want %s with exit 2", got.exitCode, got.stdout, tc.wantCode)
			}
			if len(*feed.sent) != 0 {
				t.Errorf("the command sent %d requests, want none", len(*feed.sent))
			}
		})
	}
}

func opError(code, class string) *agentfeed.OpError {
	return agentfeed.NewOpError(code, class, "the TUI tells why")
}

func TestDispatch_GivesTheErrorOfTheTUIWithTheExitCodeOfItsClass(t *testing.T) {
	launchFailed := opError(control.CodeLaunchFailed, agentfeed.ClassFailed)
	launchFailed.State = json.RawMessage(`{"dir":"/worktrees/web-PAY-12","created":true}`)

	cases := []struct {
		name      string
		failed    error
		wantExit  int
		wantCode  string
		wantRetry string
		wantState map[string]any
	}{
		{name: "busy", failed: opError(control.CodeBusy, agentfeed.ClassRetry), wantExit: 7, wantCode: "busy", wantRetry: "same_command"},
		{name: "pending", failed: opError(control.CodePending, agentfeed.ClassRetry), wantExit: 7, wantCode: "pending", wantRetry: "same_command"},
		{name: "a taken place", failed: opError(control.CodePlaceTaken, agentfeed.ClassRefused), wantExit: 6, wantCode: "place_taken", wantRetry: "none"},
		{name: "an ambiguous repository", failed: opError(control.CodeAmbiguousRepo, agentfeed.ClassAmbiguous), wantExit: 5, wantCode: "ambiguous_repo", wantRetry: "none"},
		{name: "an unknown workspace", failed: opError(control.CodeUnknownWorkspace, agentfeed.ClassNotFound), wantExit: 4, wantCode: "unknown_workspace", wantRetry: "none"},
		{
			name:      "a launch that failed after the create",
			failed:    launchFailed,
			wantExit:  1,
			wantCode:  "launch_failed",
			wantRetry: "none",
			wantState: map[string]any{"dir": "/worktrees/web-PAY-12", "created": true},
		},
		{name: "no TUI", failed: agentfeed.ErrNotRunning, wantExit: 3, wantCode: "not_running", wantRetry: "none"},
		{name: "a feed socket out of reach", failed: agentfeed.ErrUnreachable, wantExit: 3, wantCode: "unreachable", wantRetry: "none"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			feed := answeringFeed(control.Receipt{}, tc.failed)

			got := runDispatch(t, feed, "", "--name", "PAY-12", "--repo", "web", "--prompt", markerPrompt)

			doc := decode(t, got)
			if got.exitCode != tc.wantExit || doc.Error == nil || doc.Error.Code != tc.wantCode || doc.Error.Retry != tc.wantRetry {
				t.Fatalf("exit = %d, stdout = %s, want %s with exit %d and retry %s", got.exitCode, got.stdout, tc.wantCode, tc.wantExit, tc.wantRetry)
			}

			wantState := tc.wantState
			if wantState == nil {
				wantState = map[string]any{}
			}
			if !reflect.DeepEqual(doc.Error.State, wantState) {
				t.Errorf("state = %v, want %v", doc.Error.State, wantState)
			}
			if !strings.Contains(got.stderr, tc.wantCode) || strings.Contains(got.stdout+got.stderr, "zebra-quartz") {
				t.Errorf("stderr = %q, stdout = %s, want one line with the code and no text of the prompt", got.stderr, got.stdout)
			}
		})
	}
}

func TestDispatch_GivesTheCandidatesOfATakenPlace(t *testing.T) {
	placeTaken := opError(control.CodePlaceTaken, agentfeed.ClassRefused)
	placeTaken.Candidates = []json.RawMessage{json.RawMessage(`{"handle":"claude-code:abc","dir":"/worktrees/web-PAY-12","name":"PAY-12"}`)}

	got := runDispatch(t, answeringFeed(control.Receipt{}, placeTaken), "", "--name", "PAY-12", "--repo", "web")

	doc := decode(t, got)
	if doc.Error == nil || len(doc.Error.Candidates) != 1 || doc.Error.Candidates[0].Handle != "claude-code:abc" {
		t.Errorf("stdout = %s, want the session claude-code:abc as the candidate", got.stdout)
	}
}

// failingOps is the write operations of a TUI whose dispatch fails with
// failed.
type failingOps struct {
	failed *agentfeed.OpError
}

func (o failingOps) Call(context.Context, string, json.RawMessage, string) (any, *agentfeed.OpError) {
	return nil, o.failed
}

func TestDispatch_GetsTheStateOfAFailedDispatchOverTheFeedSocket(t *testing.T) {
	launchFailed := opError(control.CodeLaunchFailed, agentfeed.ClassFailed)
	launchFailed.State = json.RawMessage(`{"dir":"/worktrees/web-PAY-12","created":true}`)
	feed := serveFeed(t, failingOps{failed: launchFailed})

	got := runDispatch(t, feed, "", "--name", "PAY-12", "--repo", "web")

	doc := decode(t, got)
	wantState := map[string]any{"dir": "/worktrees/web-PAY-12", "created": true}
	if got.exitCode != 1 || doc.Error == nil || doc.Error.Code != "launch_failed" || !reflect.DeepEqual(doc.Error.State, wantState) {
		t.Errorf("exit = %d, stdout = %s, want launch_failed with exit 1 and the state %v", got.exitCode, got.stdout, wantState)
	}
}
