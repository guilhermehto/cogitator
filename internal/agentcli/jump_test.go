package agentcli_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/guilhermehto/cogitator/internal/agentcli"
	"github.com/guilhermehto/cogitator/internal/agentfeed"
	"github.com/guilhermehto/cogitator/internal/control"
	"github.com/guilhermehto/cogitator/internal/records"
)

// unusedWriter is the record writer of a TUI whose command writes no record.
type unusedWriter struct{}

func (unusedWriter) Link(context.Context, records.Key, records.LinkUpdate) (records.Record, error) {
	return records.Record{}, errors.New("a jump writes no record")
}

// jumpTUI is the feed of a TUI and the action queue that its model reads.
type jumpTUI struct {
	feed    agentfeed.Client
	actions chan agentfeed.Action
}

// startJumpTUI serves the feed of a TUI whose records are recs and whose
// sessions of live run now. Its action queue holds one action.
func startJumpTUI(t *testing.T, live []records.LiveSession, recs ...records.Record) jumpTUI {
	t.Helper()

	recordsDir := records.Dir(t.TempDir())
	for _, rec := range recs {
		writeRecord(t, recordsDir, rec)
	}

	actions := make(chan agentfeed.Action, 1)
	service := control.New(control.Options{
		Writer:  unusedWriter{},
		Records: records.Open(recordsDir),
		Live:    func() []records.LiveSession { return live },
		Actions: actions,
	})
	return jumpTUI{feed: serveFeed(t, service), actions: actions}
}

// answerNextAction stands in for the model: it takes the next action of the
// queue, replies to it with launch, and gives the action on the channel.
func (tui jumpTUI) answerNextAction(launch agentfeed.ActionResult) <-chan agentfeed.Action {
	taken := make(chan agentfeed.Action, 1)
	go func() {
		action := <-tui.actions
		action.Reply <- launch
		taken <- action
	}()
	return taken
}

func runJump(t *testing.T, feed agentcli.Feed, args ...string) outcome {
	t.Helper()

	return runCommand(t, agentcli.CLI.Jump, feed, saved{}, args...)
}

// runsNow is the live session of rec, as the agent with the ID agentID.
func runsNow(rec records.Record, agentID string) records.LiveSession {
	return records.LiveSession{
		Harness:   rec.Harness,
		SessionID: rec.SessionID,
		Dir:       rec.Dir,
		Live:      records.Live{AgentID: agentID, Group: "working"},
	}
}

// assertJumped checks the document of a jump that worked.
func assertJumped(t *testing.T, got outcome, want control.JumpResult) {
	t.Helper()

	doc := decode(t, got)
	if got.exitCode != 0 || !*doc.OK || doc.TUI != "running" || got.stderr != "" {
		t.Fatalf("exit = %d, stdout = %s, stderr = %q, want ok from the running TUI", got.exitCode, got.stdout, got.stderr)
	}

	var payload struct {
		Jump *control.JumpResult `json:"jump"`
	}
	if err := json.Unmarshal([]byte(got.stdout), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Jump == nil || *payload.Jump != want {
		t.Errorf("jump = %+v, want %+v", payload.Jump, want)
	}
}

func TestJump_FocusesASessionThatRunsForTheClientOfTheCaller(t *testing.T) {
	session := claudeRecord("abc", sessionDir(t), time.Hour)
	tui := startJumpTUI(t, []records.LiveSession{runsNow(session, "agent-abc")}, session)

	got := runJump(t, tui.feed, "claude-code:abc", "--client", "/dev/ttys001")

	assertJumped(t, got, control.JumpResult{Outcome: "focused", Handle: "claude-code:abc", Dir: session.Dir})
	wantAction := agentfeed.Action{Kind: agentfeed.ActionFocus, AgentID: "agent-abc", Client: "/dev/ttys001"}
	if action := <-tui.actions; action != wantAction {
		t.Errorf("action = %+v, want %+v", action, wantAction)
	}
}

func TestJump_WithNoClientLetsTheTUIMoveItsOwnClient(t *testing.T) {
	session := claudeRecord("abc", sessionDir(t), time.Hour)
	tui := startJumpTUI(t, []records.LiveSession{runsNow(session, "agent-abc")}, session)

	got := runJump(t, tui.feed, session.Dir)

	assertJumped(t, got, control.JumpResult{Outcome: "focused", Handle: "claude-code:abc", Dir: session.Dir})
	if action := <-tui.actions; action.Client != "" {
		t.Errorf("the action moves client %q, want the client of the TUI", action.Client)
	}
}

func TestJump_ResumesAStoppedSessionInItsDirectory(t *testing.T) {
	session := claudeRecord("abc", sessionDir(t), time.Hour)
	tui := startJumpTUI(t, nil, session)
	taken := tui.answerNextAction(agentfeed.ActionResult{Launched: true})

	got := runJump(t, tui.feed, "--client", "/dev/ttys001", "claude-code:abc")

	assertJumped(t, got, control.JumpResult{Outcome: "resumed", Handle: "claude-code:abc", Dir: session.Dir})
	action := <-taken
	wantTarget := agentfeed.Target{Dir: session.Dir, Name: filepath.Base(session.Dir), Harness: "claude-code", SessionID: "abc"}
	if action.Kind != agentfeed.ActionJump || action.Client != "/dev/ttys001" || action.Target != wantTarget {
		t.Errorf("action = %+v, want a jump of /dev/ttys001 to %+v", action, wantTarget)
	}
}

func TestJump_ReportsALaunchThatFailed(t *testing.T) {
	tui := startJumpTUI(t, nil, claudeRecord("abc", sessionDir(t), time.Hour))
	tui.answerNextAction(agentfeed.ActionResult{Err: errors.New("no multiplexer")})

	got := runJump(t, tui.feed, "claude-code:abc")

	assertFailure(t, got, "launch_failed", "failed", 1)
}

func TestJump_RefusesASessionWhoseDirectoryIsGone(t *testing.T) {
	gone := claudeRecord("abc", filepath.Join(sessionDir(t), "removed-worktree"), time.Hour)
	tui := startJumpTUI(t, nil, gone)

	got := runJump(t, tui.feed, "claude-code:abc")

	doc := assertFailure(t, got, "dir_gone", "refused", 6)
	if !strings.Contains(doc.Error.Hint, "cogitator sessions show") {
		t.Errorf("hint = %q, want the command that still answers", doc.Error.Hint)
	}
	if queued := len(tui.actions); queued != 0 {
		t.Errorf("%d actions are in the queue, want none", queued)
	}
}

func TestJump_GivesTheCandidatesForADirWithTwoLiveSessions(t *testing.T) {
	dir := sessionDir(t)
	first, second := claudeRecord("first", dir, time.Hour), claudeRecord("second", dir, 2*time.Hour)
	live := []records.LiveSession{runsNow(first, "agent-first"), runsNow(second, "agent-second")}
	tui := startJumpTUI(t, live, first, second)

	got := runJump(t, tui.feed, dir)

	doc := assertFailure(t, got, "ambiguous_handle", "ambiguous", 5)
	if len(doc.Error.Candidates) != 2 {
		t.Errorf("candidates = %+v, want the two live sessions", doc.Error.Candidates)
	}
}

func TestJump_ReportsAHandleThatNoSessionHas(t *testing.T) {
	tui := startJumpTUI(t, nil, claudeRecord("abc", sessionDir(t), time.Hour))

	got := runJump(t, tui.feed, "claude-code:ab")

	assertFailure(t, got, "unknown_handle", "not_found", 4)
}

func TestJump_TellsTheCallerToRetryWhenTheActionQueueIsFull(t *testing.T) {
	session := claudeRecord("abc", sessionDir(t), time.Hour)
	tui := startJumpTUI(t, []records.LiveSession{runsNow(session, "agent-abc")}, session)
	tui.actions <- agentfeed.Action{Kind: agentfeed.ActionSeen}

	got := runJump(t, tui.feed, "claude-code:abc")

	doc := decode(t, got)
	if got.exitCode != 7 || doc.Error == nil || doc.Error.Code != "busy" || doc.Error.Class != "retry" || doc.Error.Retry != "same_command" {
		t.Errorf("exit = %d, stdout = %s, want exit 7 and the error busy with retry same_command", got.exitCode, got.stdout)
	}
}

func TestJump_NeedsTheRunningTUI(t *testing.T) {
	noTUI := agentfeed.NewClientAt(socketPath(t))

	got := runJump(t, noTUI, "claude-code:abc", "--client", "/dev/ttys001")

	assertFailure(t, got, "not_running", "unavailable", 3)
}

func TestJump_RefusesBadArgumentsBeforeItAsksTheTUI(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"no handle", []string{"--client", "/dev/ttys001"}},
		{"two handles", []string{"claude-code:abc", "claude-code:def"}},
		{"a flag that jump does not have", []string{"claude-code:abc", "--limit", "2"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			noTUI := fakeFeed{state: agentfeed.NotRunning}

			got := runJump(t, noTUI, tc.args...)

			doc := assertFailure(t, got, "bad_args", "usage", 2)
			if !strings.Contains(doc.Error.Hint, "cogitator jump") {
				t.Errorf("hint = %q, want the usage", doc.Error.Hint)
			}
		})
	}
}
