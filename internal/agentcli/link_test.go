package agentcli_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/guilhermehto/cogitator/internal/agentcli"
	"github.com/guilhermehto/cogitator/internal/agentfeed"
	"github.com/guilhermehto/cogitator/internal/control"
	"github.com/guilhermehto/cogitator/internal/harness"
	"github.com/guilhermehto/cogitator/internal/records"
)

var tokenTask = records.Task{Tracker: "beads", ID: "beads-abc", Title: "Migrate the tokens", URL: "https://tracker.example/beads-abc"}

// socketPath returns a path for a feed socket that is short enough for the
// sun_path limit.
func socketPath(t *testing.T) string {
	t.Helper()

	file, err := os.CreateTemp("", "feed*.sock")
	if err != nil {
		t.Fatal(err)
	}
	path := file.Name()
	file.Close()
	os.Remove(path)
	t.Cleanup(func() { os.Remove(path) })

	return path
}

// serveFeed serves a feed socket with the write operations of ops and returns
// its client. A nil ops gives the feed of a TUI that has no write operation.
func serveFeed(t *testing.T, ops agentfeed.Ops) agentfeed.Client {
	t.Helper()

	path := socketPath(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cleanup, err := agentfeed.ServeWith(ctx, path, &agentfeed.Holder{}, make(chan agentfeed.Action, 1), ops, logger)
	if err != nil {
		t.Fatalf("ServeWith: %v", err)
	}
	t.Cleanup(cleanup)

	return agentfeed.NewClientAt(path)
}

// runLink runs `cogitator sessions <args>` against a TUI whose record store
// holds recs. It also returns a reader of the record files of that TUI.
func runLink(t *testing.T, recs []records.Record, args ...string) (outcome, records.Reader) {
	t.Helper()

	recordsDir := records.Dir(t.TempDir())
	for _, rec := range recs {
		writeRecord(t, recordsDir, rec)
	}

	store, err := records.NewStore(records.Options{Dir: recordsDir})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go store.Run(ctx)
	if err := store.Flush(ctx); err != nil {
		t.Fatal(err)
	}

	feed := serveFeed(t, control.New(control.Options{Writer: store, Records: store}))
	return runWithFeed(t, feed, args...), records.Open(recordsDir)
}

// runWithFeed runs `cogitator sessions <args>` with feed as the way to the
// TUI.
func runWithFeed(t *testing.T, feed agentcli.Feed, args ...string) outcome {
	t.Helper()

	return runCommand(t, agentcli.CLI.Sessions, feed, saved{}, args...)
}

func storedRecord(t *testing.T, files records.Reader, sessionID string) records.Record {
	t.Helper()

	rec, exists, err := files.Get(harness.KindClaudeCode, sessionID)
	if err != nil || !exists {
		t.Fatalf("record file of %s: exists = %v, err = %v", sessionID, exists, err)
	}
	return rec
}

func TestSessionsLink_WritesTheTaskAndThePurposeAndGivesTheRow(t *testing.T) {
	recs := []records.Record{claudeRecord("abc", sessionDir(t), time.Hour)}

	got, files := runLink(t, recs, "link", "claude-code:abc",
		"--task", "beads:beads-abc", "--task-title", tokenTask.Title, "--task-url", tokenTask.URL,
		"--purpose", "Move the tokens to the new store")

	doc := decode(t, got)
	if got.exitCode != 0 || !*doc.OK || doc.TUI != "running" || got.stderr != "" {
		t.Fatalf("exit = %d, stdout = %s, stderr = %q, want ok from the running TUI", got.exitCode, got.stdout, got.stderr)
	}

	row := doc.Session
	if row == nil || row.Handle != "claude-code:abc" || row.Task == nil || *row.Task != tokenTask ||
		row.Purpose != "Move the tokens to the new store" {
		t.Errorf("session = %+v, want the row of claude-code:abc with the task and the purpose", row)
	}

	stored := storedRecord(t, files, "abc")
	if stored.Task != tokenTask || stored.Purpose != "Move the tokens to the new store" {
		t.Errorf("record file has task %+v and purpose %q, want those of the command", stored.Task, stored.Purpose)
	}
}

func TestSessionsLink_RefusesATaskThatASessionInAnotherDirHolds(t *testing.T) {
	holder := claudeRecord("holder", sessionDir(t), time.Hour)
	holder.Task = tokenTask
	recs := []records.Record{holder, claudeRecord("abc", sessionDir(t), 2*time.Hour)}

	got, files := runLink(t, recs, "link", "claude-code:abc", "--task", "beads:beads-abc")

	doc := assertFailure(t, got, "duplicate_task", "refused", 6)
	if candidates := doc.Error.Candidates; len(candidates) != 1 || candidates[0].Handle != "claude-code:holder" {
		t.Errorf("candidates = %+v, want the session that holds the task", candidates)
	}
	if stored := storedRecord(t, files, "abc"); stored.Task != (records.Task{}) {
		t.Errorf("record file has task %+v, want no change", stored.Task)
	}
}

func TestSessionsLink_ReportsAHandleThatNoSessionHas(t *testing.T) {
	got, _ := runLink(t, nil, "link", "claude-code:abc", "--purpose", "Move the tokens")

	assertFailure(t, got, "unknown_handle", "not_found", 4)
}

func TestSessionsLink_RefusesBadArgumentsBeforeItAsksTheTUI(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"task with a space", []string{"link", "claude-code:abc", "--task", "BAD ID"}},
		{"task ID as a second word", []string{"link", "claude-code:abc", "--task", "BAD", "ID"}},
		{"task with no ID", []string{"link", "claude-code:abc", "--task", "beads"}},
		{"task title with no task", []string{"link", "claude-code:abc", "--task-title", "Migrate the tokens"}},
		{"task URL with no task", []string{"link", "claude-code:abc", "--task-url", "https://tracker.example/1"}},
		{"task to set and to clear", []string{"link", "claude-code:abc", "--task", "beads:beads-abc", "--clear-task"}},
		{"nothing to change", []string{"link", "claude-code:abc"}},
		{"no handle", []string{"link", "--purpose", "Move the tokens"}},
		{"two handles", []string{"link", "claude-code:abc", "claude-code:def", "--purpose", "Move the tokens"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			noTUI := fakeFeed{state: agentfeed.NotRunning}

			got := runWithFeed(t, noTUI, tc.args...)

			doc := assertFailure(t, got, "bad_args", "usage", 2)
			if !strings.Contains(doc.Error.Hint, "cogitator sessions link") {
				t.Errorf("hint = %q, want the usage", doc.Error.Hint)
			}
		})
	}
}

func TestSessionsLink_NeedsTheRunningTUI(t *testing.T) {
	noTUI := agentfeed.NewClientAt(socketPath(t))

	got := runWithFeed(t, noTUI, "link", "claude-code:abc", "--purpose", "Move the tokens")

	doc := assertFailure(t, got, "not_running", "unavailable", 3)
	if doc.Error.Hint == "" {
		t.Error("hint is empty, want what to do")
	}
}

func TestSessionsLink_NamesTheSocketThatItCannotReach(t *testing.T) {
	blocked := fakeFeed{state: agentfeed.Unreachable}

	got := runWithFeed(t, blocked, "link", "claude-code:abc", "--purpose", "Move the tokens")

	doc := assertFailure(t, got, "unreachable", "unavailable", 3)
	if !strings.Contains(doc.Error.Hint, fakeSocketPath) {
		t.Errorf("hint = %q, want the socket path %s", doc.Error.Hint, fakeSocketPath)
	}
}

func TestSessionsLink_ReportsATUIWithoutWriteOperationsAsOutdated(t *testing.T) {
	olderTUI := serveFeed(t, nil)

	got := runWithFeed(t, olderTUI, "link", "claude-code:abc", "--purpose", "Move the tokens")

	doc := assertFailure(t, got, "tui_outdated", "unavailable", 3)
	if !strings.Contains(doc.Error.Hint, "restart") {
		t.Errorf("hint = %q, want the instruction to restart cogitator", doc.Error.Hint)
	}
}

func TestSessionsLink_GivesTheStateOfAnErrorOfTheTUI(t *testing.T) {
	writeFailed := opError(control.CodeWriteFailed, agentfeed.ClassFailed)
	writeFailed.State = json.RawMessage(`{"dir":"/worktrees/web-PAY-12"}`)
	feed := serveFeed(t, failingOps{failed: writeFailed})

	got := runWithFeed(t, feed, "link", "claude-code:abc", "--purpose", "Move the tokens")

	doc := assertFailure(t, got, "write_failed", "failed", 1)
	wantState := map[string]any{"dir": "/worktrees/web-PAY-12"}
	if !reflect.DeepEqual(doc.Error.State, wantState) {
		t.Errorf("state = %v, want %v", doc.Error.State, wantState)
	}
}

func TestSessionsLink_KeepsSessionTextOutOfTheMessageAndTheHint(t *testing.T) {
	holder := claudeRecord("holder", sessionDir(t), time.Hour)
	holder.Task = tokenTask
	holder.Purpose = "SECRET-PURPOSE"
	recs := []records.Record{holder, claudeRecord("abc", sessionDir(t), 2*time.Hour)}

	got, _ := runLink(t, recs, "link", "claude-code:abc", "--task", "beads:beads-abc", "--task-title", "SECRET-TITLE")

	doc := assertFailure(t, got, "duplicate_task", "refused", 6)
	for _, text := range []string{doc.Error.Message, doc.Error.Hint, got.stderr} {
		if strings.Contains(text, "SECRET") {
			t.Errorf("%q holds text of a session", text)
		}
	}
}
