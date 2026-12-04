package control_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/guilhermehto/cogitator/internal/agentfeed"
	"github.com/guilhermehto/cogitator/internal/control"
	"github.com/guilhermehto/cogitator/internal/records"
)

const jumpClient = "/dev/ttys001"

// jumpTUI is a control service on record files, and the action queue that a
// model reads.
type jumpTUI struct {
	service *control.Service
	actions chan agentfeed.Action
}

// startJumpTUI starts a service on record files that hold recs, with the
// sessions of live as the ones that run now and an action queue of queueSize.
func startJumpTUI(t *testing.T, queueSize int, live []records.LiveSession, recs ...records.Record) jumpTUI {
	t.Helper()

	recordsDir := records.Dir(t.TempDir())
	for _, rec := range recs {
		writeRecord(t, recordsDir, rec)
	}

	actions := make(chan agentfeed.Action, queueSize)
	service := control.New(control.Options{
		// A jump writes no record, so the service has no record writer.
		Records: records.Open(recordsDir),
		Live:    func() []records.LiveSession { return live },
		Actions: actions,
	})
	return jumpTUI{service: service, actions: actions}
}

// jump runs the operation jump for jumpClient and returns its result, or its
// error.
func (app jumpTUI) jump(t *testing.T, ctx context.Context, handle string) (control.JumpResult, *agentfeed.OpError) {
	t.Helper()

	encoded, err := json.Marshal(control.JumpArgs{Handle: handle})
	if err != nil {
		t.Fatal(err)
	}

	result, failed := app.service.Call(ctx, control.OpJump, encoded, jumpClient)
	if failed != nil {
		return control.JumpResult{}, failed
	}

	jumped, isJumpResult := result.(control.JumpResult)
	if !isJumpResult {
		t.Fatalf("result = %#v, want a JumpResult", result)
	}
	return jumped, nil
}

// answerNextAction stands in for the model: it takes the next action of the
// queue, replies to it with launch, and gives the action on the channel.
func (app jumpTUI) answerNextAction(launch agentfeed.ActionResult) <-chan agentfeed.Action {
	taken := make(chan agentfeed.Action, 1)
	go func() {
		action := <-app.actions
		action.Reply <- launch
		taken <- action
	}()
	return taken
}

func (app jumpTUI) assertNoAction(t *testing.T) {
	t.Helper()

	if queued := len(app.actions); queued != 0 {
		t.Errorf("%d actions are in the queue, want none", queued)
	}
}

// unrecordedSession is a session that runs in dir with no record, as each
// opencode session.
func unrecordedSession(sessionID, dir string) records.LiveSession {
	return records.LiveSession{
		Harness:   "opencode",
		SessionID: sessionID,
		Dir:       dir,
		Live:      records.Live{AgentID: dir + "#" + sessionID, Group: "working"},
	}
}

func TestJump_FocusesTheAgentOfASessionThatRuns(t *testing.T) {
	runsNow := claudeRecord("abc", sessionDir(t), time.Hour)
	app := startJumpTUI(t, 1, []records.LiveSession{liveSession(runsNow)}, runsNow)

	jumped, failed := app.jump(t, context.Background(), "claude-code:abc")
	if failed != nil {
		t.Fatalf("jump: %+v", failed)
	}

	want := control.JumpResult{Outcome: control.OutcomeFocused, Handle: "claude-code:abc", Dir: runsNow.Dir}
	if jumped != want {
		t.Errorf("result = %+v, want %+v", jumped, want)
	}

	if queued := len(app.actions); queued != 1 {
		t.Fatalf("%d actions are in the queue, want one", queued)
	}
	wantAction := agentfeed.Action{Kind: agentfeed.ActionFocus, AgentID: runsNow.Dir, Client: jumpClient}
	if action := <-app.actions; action != wantAction {
		t.Errorf("action = %+v, want %+v", action, wantAction)
	}
}

func TestJump_ResumesAStoppedSessionInItsDirectory(t *testing.T) {
	dir := sessionDir(t)
	named := claudeRecord("abc", dir, time.Hour)
	named.Name = "LEX-123"
	codexRecord := claudeRecord("019a-codex", dir, time.Hour)
	codexRecord.Harness = "codex"

	cases := []struct {
		name        string
		session     records.Record
		launch      agentfeed.ActionResult
		wantWindow  string
		wantOutcome string
	}{
		{"the harness starts again", named, agentfeed.ActionResult{Launched: true}, "LEX-123", control.OutcomeResumed},
		{"a session of another harness", codexRecord, agentfeed.ActionResult{Launched: true}, filepath.Base(dir), control.OutcomeResumed},
		{"the window of the directory still runs a process", named, agentfeed.ActionResult{}, "LEX-123", control.OutcomeFocused},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app := startJumpTUI(t, 1, nil, tc.session)
			taken := app.answerNextAction(tc.launch)

			jumped, failed := app.jump(t, context.Background(), tc.session.Key().String())
			if failed != nil {
				t.Fatalf("jump: %+v", failed)
			}

			want := control.JumpResult{Outcome: tc.wantOutcome, Handle: tc.session.Key().String(), Dir: dir}
			if jumped != want {
				t.Errorf("result = %+v, want %+v", jumped, want)
			}

			action := <-taken
			wantTarget := agentfeed.Target{
				Dir:       dir,
				Name:      tc.wantWindow,
				Harness:   string(tc.session.Harness),
				SessionID: tc.session.SessionID,
			}
			if action.Kind != agentfeed.ActionJump || action.Client != jumpClient || action.Target != wantTarget {
				t.Errorf("action = %+v, want a jump of %s to %+v", action, jumpClient, wantTarget)
			}
			app.assertNoAction(t)
		})
	}
}

func TestJump_ADirectoryWithNoLiveSessionResumesItsNewestSession(t *testing.T) {
	dir := sessionDir(t)
	app := startJumpTUI(t, 1, nil, claudeRecord("older", dir, 2*time.Hour), claudeRecord("newer", dir, time.Hour))
	taken := app.answerNextAction(agentfeed.ActionResult{Launched: true})

	jumped, failed := app.jump(t, context.Background(), dir)
	if failed != nil {
		t.Fatalf("jump: %+v", failed)
	}

	if jumped.Handle != "claude-code:newer" || jumped.Outcome != control.OutcomeResumed {
		t.Errorf("result = %+v, want claude-code:newer resumed", jumped)
	}
	if action := <-taken; action.Target.SessionID != "newer" {
		t.Errorf("the jump resumes session %q, want newer", action.Target.SessionID)
	}
}

func TestJump_ReportsALaunchThatFailed(t *testing.T) {
	stopped := claudeRecord("abc", sessionDir(t), time.Hour)
	app := startJumpTUI(t, 1, nil, stopped)
	app.answerNextAction(agentfeed.ActionResult{Err: errors.New("no multiplexer")})

	_, failed := app.jump(t, context.Background(), "claude-code:abc")

	assertError(t, failed, control.CodeLaunchFailed, agentfeed.ClassFailed)
}

func TestJump_RefusesASessionWhoseDirectoryIsGone(t *testing.T) {
	gone := claudeRecord("abc", filepath.Join(sessionDir(t), "removed-worktree"), time.Hour)
	app := startJumpTUI(t, 1, nil, gone)

	_, failed := app.jump(t, context.Background(), "claude-code:abc")

	assertError(t, failed, control.CodeDirGone, agentfeed.ClassRefused)
	app.assertNoAction(t)
}

func TestJump_GivesTheCandidatesForADirWithTwoLiveSessions(t *testing.T) {
	dir := sessionDir(t)
	first, second := claudeRecord("first", dir, time.Hour), claudeRecord("second", dir, 2*time.Hour)
	app := startJumpTUI(t, 1, []records.LiveSession{liveSession(first), liveSession(second)}, first, second)

	_, failed := app.jump(t, context.Background(), dir)

	assertError(t, failed, control.CodeAmbiguousHandle, agentfeed.ClassAmbiguous)
	handles := candidateHandles(t, failed)
	slices.Sort(handles)
	if !slices.Equal(handles, []string{"claude-code:first", "claude-code:second"}) {
		t.Errorf("candidates = %q, want the two live sessions", handles)
	}
	app.assertNoAction(t)
}

func TestJump_FocusesALiveAgentThatHasNoRecord(t *testing.T) {
	dir := sessionDir(t)
	session := unrecordedSession("ses_1", dir)

	for _, handle := range []string{dir, "opencode:ses_1"} {
		t.Run(handle, func(t *testing.T) {
			app := startJumpTUI(t, 1, []records.LiveSession{session})

			jumped, failed := app.jump(t, context.Background(), handle)
			if failed != nil {
				t.Fatalf("jump: %+v", failed)
			}

			want := control.JumpResult{Outcome: control.OutcomeFocused, Handle: "opencode:ses_1", Dir: dir}
			if jumped != want {
				t.Errorf("result = %+v, want %+v", jumped, want)
			}

			wantAction := agentfeed.Action{Kind: agentfeed.ActionFocus, AgentID: session.AgentID, Client: jumpClient}
			if action := <-app.actions; action != wantAction {
				t.Errorf("action = %+v, want %+v", action, wantAction)
			}
		})
	}
}

func TestJump_GivesTheCandidatesForADirWithTwoLiveAgentsThatHaveNoRecord(t *testing.T) {
	dir := sessionDir(t)
	app := startJumpTUI(t, 1, []records.LiveSession{unrecordedSession("ses_1", dir), unrecordedSession("ses_2", dir)})

	_, failed := app.jump(t, context.Background(), dir)

	assertError(t, failed, control.CodeAmbiguousHandle, agentfeed.ClassAmbiguous)
	if handles := candidateHandles(t, failed); !slices.Equal(handles, []string{"opencode:ses_1", "opencode:ses_2"}) {
		t.Errorf("candidates = %q, want a handle for each live agent", handles)
	}
	app.assertNoAction(t)
}

func TestJump_ReportsAHandleThatNoSessionHas(t *testing.T) {
	runsElsewhere := unrecordedSession("ses_1", sessionDir(t))
	app := startJumpTUI(t, 1, []records.LiveSession{runsElsewhere}, claudeRecord("abc", sessionDir(t), time.Hour))

	for _, handle := range []string{"claude-code:ab", "opencode:ses", sessionDir(t)} {
		_, failed := app.jump(t, context.Background(), handle)

		assertError(t, failed, control.CodeUnknownHandle, agentfeed.ClassNotFound)
	}
	app.assertNoAction(t)
}

func TestJump_TellsTheCallerToRetryWhenTheActionQueueIsFull(t *testing.T) {
	runsNow := claudeRecord("runs-now", sessionDir(t), time.Hour)
	stopped := claudeRecord("stopped", sessionDir(t), time.Hour)

	for _, handle := range []string{"claude-code:runs-now", "claude-code:stopped"} {
		t.Run(handle, func(t *testing.T) {
			app := startJumpTUI(t, 1, []records.LiveSession{liveSession(runsNow)}, runsNow, stopped)
			app.actions <- agentfeed.Action{Kind: agentfeed.ActionSeen}

			_, failed := app.jump(t, context.Background(), handle)

			assertError(t, failed, control.CodeBusy, agentfeed.ClassRetry)
			if failed.Retry != agentfeed.RetrySameCommand {
				t.Errorf("retry = %q, want %q", failed.Retry, agentfeed.RetrySameCommand)
			}
		})
	}
}

func TestJump_TellsTheCallerToRetryWhenTheLaunchDoesNotFinishInTime(t *testing.T) {
	app := startJumpTUI(t, 1, nil, claudeRecord("abc", sessionDir(t), time.Hour))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	_, failed := app.jump(t, ctx, "claude-code:abc")

	assertError(t, failed, control.CodeBusy, agentfeed.ClassRetry)
}

func TestJump_RefusesArgumentsWithNoHandleAsAUsageError(t *testing.T) {
	app := startJumpTUI(t, 1, nil, claudeRecord("abc", sessionDir(t), time.Hour))

	for _, args := range []string{`{}`, `{"handle":""}`, `"claude-code:abc"`} {
		_, failed := app.service.Call(context.Background(), control.OpJump, json.RawMessage(args), jumpClient)

		assertError(t, failed, control.CodeBadArgs, agentfeed.ClassUsage)
	}
	app.assertNoAction(t)
}

func TestJump_FailsWhenTheTUITakesNoAction(t *testing.T) {
	runsNow := claudeRecord("abc", sessionDir(t), time.Hour)
	app := startTUI(t, []records.LiveSession{liveSession(runsNow)}, runsNow)

	_, failed := app.service.Call(context.Background(), control.OpJump, json.RawMessage(`{"handle":"claude-code:abc"}`), jumpClient)

	assertError(t, failed, control.CodeInternal, agentfeed.ClassFailed)
}
