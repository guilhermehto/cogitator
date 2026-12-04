package control_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/guilhermehto/cogitator/internal/agentfeed"
	"github.com/guilhermehto/cogitator/internal/control"
	"github.com/guilhermehto/cogitator/internal/harness"
	"github.com/guilhermehto/cogitator/internal/pathnorm"
	"github.com/guilhermehto/cogitator/internal/records"
)

var (
	now = time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)

	tokenTask = records.Task{Tracker: "beads", ID: "beads-abc", Title: "Migrate the tokens", URL: "https://tracker.example/beads-abc"}
)

// tui is a control service on the record store of a TUI, and a reader of the
// record files that the store writes.
type tui struct {
	service *control.Service
	files   records.Reader
}

// startTUI starts a service on a record store that holds recs, with the
// sessions of live as the ones that run now.
func startTUI(t *testing.T, live []records.LiveSession, recs ...records.Record) tui {
	t.Helper()

	recordsDir := records.Dir(t.TempDir())
	for _, rec := range recs {
		writeRecord(t, recordsDir, rec)
	}

	store, err := records.NewStore(records.Options{Dir: recordsDir, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go store.Run(ctx)
	if err := store.Flush(ctx); err != nil {
		t.Fatal(err)
	}

	service := control.New(control.Options{
		Writer:  store,
		Records: store,
		Live:    func() []records.LiveSession { return live },
	})
	return tui{service: service, files: records.Open(recordsDir)}
}

func writeRecord(t *testing.T, recordsDir string, rec records.Record) {
	t.Helper()

	rec.Schema = 1
	data, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(recordsDir, string(rec.Harness), rec.SessionID+".json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// link runs the operation link and returns its result, or its error.
func (app tui) link(t *testing.T, args control.LinkArgs) (control.LinkResult, *agentfeed.OpError) {
	t.Helper()

	encoded, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}

	result, failed := app.service.Call(context.Background(), control.OpLink, encoded, "")
	if failed != nil {
		return control.LinkResult{}, failed
	}

	linked, isLinkResult := result.(control.LinkResult)
	if !isLinkResult {
		t.Fatalf("result = %#v, want a LinkResult", result)
	}
	return linked, nil
}

// stored returns the record file of the session.
func (app tui) stored(t *testing.T, sessionID string) records.Record {
	t.Helper()

	rec, exists, err := app.files.Get(harness.KindClaudeCode, sessionID)
	if err != nil || !exists {
		t.Fatalf("record file of %s: exists = %v, err = %v", sessionID, exists, err)
	}
	return rec
}

// claudeRecord is a Claude Code record that changed age before now.
func claudeRecord(sessionID, dir string, age time.Duration) records.Record {
	return records.Record{
		Harness:   harness.KindClaudeCode,
		SessionID: sessionID,
		Dir:       dir,
		Origin:    records.OriginLive,
		UpdatedAt: now.Add(-age),
	}
}

func withTask(rec records.Record, task records.Task) records.Record {
	rec.Task = task
	return rec
}

func liveSession(rec records.Record) records.LiveSession {
	return records.LiveSession{
		Harness:   rec.Harness,
		SessionID: rec.SessionID,
		Dir:       rec.Dir,
		Live:      records.Live{AgentID: rec.Dir, Group: "working"},
	}
}

func sessionDir(t *testing.T) string {
	t.Helper()

	dir, err := pathnorm.Canonical(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func assertError(t *testing.T, failed *agentfeed.OpError, wantCode, wantClass string) {
	t.Helper()

	if failed == nil {
		t.Fatalf("the operation gave no error, want %s", wantCode)
	}
	if failed.Code != wantCode || failed.Class != wantClass || failed.Message == "" {
		t.Errorf("error = %+v, want code %s, class %s and a message", failed, wantCode, wantClass)
	}
}

func candidateHandles(t *testing.T, failed *agentfeed.OpError) []string {
	t.Helper()

	var handles []string
	for _, encoded := range failed.Candidates {
		var candidate records.Candidate
		if err := json.Unmarshal(encoded, &candidate); err != nil {
			t.Fatal(err)
		}
		handles = append(handles, candidate.Handle)
	}
	return handles
}

func TestLink_WritesTheTaskAndThePurposeToTheRecordFile(t *testing.T) {
	app := startTUI(t, nil, claudeRecord("abc", sessionDir(t), time.Hour))

	linked, failed := app.link(t, control.LinkArgs{Handle: "claude-code:abc", Task: tokenTask, Purpose: "Move the tokens to the new store"})
	if failed != nil {
		t.Fatalf("link: %+v", failed)
	}

	stored := app.stored(t, "abc")
	if stored.Task != tokenTask || stored.Purpose != "Move the tokens to the new store" {
		t.Errorf("record file has task %+v and purpose %q, want those of the link", stored.Task, stored.Purpose)
	}

	row := linked.Session
	if row.Handle != "claude-code:abc" || row.Task == nil || *row.Task != tokenTask ||
		row.Purpose != "Move the tokens to the new store" || row.PurposeSource != records.PurposeExplicit {
		t.Errorf("session = %+v, want the row of claude-code:abc with the task and the purpose", row)
	}
}

func TestLink_RefusesATaskThatASessionInAnotherDirHolds(t *testing.T) {
	holder := withTask(claudeRecord("holder", sessionDir(t), time.Hour), tokenTask)
	app := startTUI(t, nil, holder, claudeRecord("abc", sessionDir(t), 2*time.Hour))

	_, failed := app.link(t, control.LinkArgs{Handle: "claude-code:abc", Task: tokenTask, Purpose: "A second place for the tokens"})

	assertError(t, failed, control.CodeDuplicateTask, agentfeed.ClassRefused)
	if handles := candidateHandles(t, failed); len(handles) != 1 || handles[0] != "claude-code:holder" {
		t.Errorf("candidates = %q, want the session that holds the task", handles)
	}

	if stored := app.stored(t, "abc"); stored.Task != (records.Task{}) || stored.Purpose != "" {
		t.Errorf("record file has task %+v and purpose %q, want no change", stored.Task, stored.Purpose)
	}
}

func TestLink_AllowsATaskThatNoOtherPlaceOfWorkHolds(t *testing.T) {
	dir := sessionDir(t)
	cases := []struct {
		name      string
		holderDir string
	}{
		{"a session in the same directory holds it", dir},
		{"the directory of the session that holds it is gone", filepath.Join(dir, "removed-worktree")},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			holder := withTask(claudeRecord("holder", tc.holderDir, time.Hour), tokenTask)
			app := startTUI(t, nil, holder, claudeRecord("abc", dir, 2*time.Hour))

			if _, failed := app.link(t, control.LinkArgs{Handle: "claude-code:abc", Task: tokenTask}); failed != nil {
				t.Fatalf("link: %+v", failed)
			}

			if stored := app.stored(t, "abc"); stored.Task != tokenTask {
				t.Errorf("record file has task %+v, want the task of the link", stored.Task)
			}
		})
	}
}

func TestLink_KeepsWhatTheArgumentsDoNotName(t *testing.T) {
	linkedRecord := withTask(claudeRecord("abc", sessionDir(t), time.Hour), tokenTask)
	linkedRecord.Purpose = "Move the tokens"

	cases := []struct {
		name        string
		args        control.LinkArgs
		wantTask    records.Task
		wantPurpose string
	}{
		{"a purpose alone keeps the task", control.LinkArgs{Purpose: "Remove the old store"}, tokenTask, "Remove the old store"},
		{"a clear of the task keeps the purpose", control.LinkArgs{ClearTask: true}, records.Task{}, "Move the tokens"},
		{"a task alone keeps the purpose", control.LinkArgs{Task: records.Task{Tracker: "jira", ID: "ABC-1"}}, records.Task{Tracker: "jira", ID: "ABC-1"}, "Move the tokens"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app := startTUI(t, nil, linkedRecord)
			tc.args.Handle = "claude-code:abc"

			if _, failed := app.link(t, tc.args); failed != nil {
				t.Fatalf("link: %+v", failed)
			}

			if stored := app.stored(t, "abc"); stored.Task != tc.wantTask || stored.Purpose != tc.wantPurpose {
				t.Errorf("record file has task %+v and purpose %q, want %+v and %q", stored.Task, stored.Purpose, tc.wantTask, tc.wantPurpose)
			}
		})
	}
}

func TestLink_ADirectoryNamesItsLiveSession(t *testing.T) {
	dir := sessionDir(t)
	runsNow := claudeRecord("runs-now", dir, 3*time.Hour)
	app := startTUI(t, []records.LiveSession{liveSession(runsNow)}, claudeRecord("ended-later", dir, time.Hour), runsNow)

	linked, failed := app.link(t, control.LinkArgs{Handle: dir, Purpose: "Move the tokens"})
	if failed != nil {
		t.Fatalf("link: %+v", failed)
	}

	if linked.Session.Handle != "claude-code:runs-now" || linked.Session.Live == nil {
		t.Errorf("session = %+v, want the live session claude-code:runs-now", linked.Session)
	}
	if app.stored(t, "runs-now").Purpose != "Move the tokens" || app.stored(t, "ended-later").Purpose != "" {
		t.Error("the purpose is not in the record of the live session alone")
	}
}

func TestLink_GivesTheCandidatesForADirWithTwoLiveSessions(t *testing.T) {
	dir := sessionDir(t)
	first, second := claudeRecord("first", dir, time.Hour), claudeRecord("second", dir, 2*time.Hour)
	app := startTUI(t, []records.LiveSession{liveSession(first), liveSession(second)}, first, second)

	_, failed := app.link(t, control.LinkArgs{Handle: dir, Purpose: "Move the tokens"})

	assertError(t, failed, control.CodeAmbiguousHandle, agentfeed.ClassAmbiguous)
	if handles := candidateHandles(t, failed); len(handles) != 2 {
		t.Errorf("candidates = %q, want the two live sessions", handles)
	}
	if app.stored(t, "first").Purpose != "" || app.stored(t, "second").Purpose != "" {
		t.Error("a record changed, want no change")
	}
}

func TestLink_ReportsAHandleThatNoSessionHas(t *testing.T) {
	app := startTUI(t, nil, claudeRecord("abc", sessionDir(t), time.Hour))

	for _, handle := range []string{"claude-code:ab", "codex:abc", sessionDir(t)} {
		_, failed := app.link(t, control.LinkArgs{Handle: handle, Purpose: "Move the tokens"})

		assertError(t, failed, control.CodeUnknownHandle, agentfeed.ClassNotFound)
	}
}

func TestLink_RefusesBadArgumentsAsAUsageError(t *testing.T) {
	cases := []struct {
		name string
		args string
	}{
		{"tracker with a capital letter", `{"handle":"claude-code:abc","task":{"tracker":"Beads","id":"beads-abc"}}`},
		{"task ID with a space", `{"handle":"claude-code:abc","task":{"tracker":"beads","id":"BAD ID"}}`},
		{"task with no ID", `{"handle":"claude-code:abc","task":{"tracker":"beads","title":"Migrate the tokens"}}`},
		{"task to set and to clear", `{"handle":"claude-code:abc","task":{"tracker":"beads","id":"beads-abc"},"clear_task":true}`},
		{"nothing to change", `{"handle":"claude-code:abc"}`},
		{"no handle", `{"purpose":"Move the tokens"}`},
		{"arguments that are no object", `"claude-code:abc"`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app := startTUI(t, nil, claudeRecord("abc", sessionDir(t), time.Hour))

			_, failed := app.service.Call(context.Background(), control.OpLink, json.RawMessage(tc.args), "")

			assertError(t, failed, control.CodeBadArgs, agentfeed.ClassUsage)
			if stored := app.stored(t, "abc"); stored.Task != (records.Task{}) || stored.Purpose != "" {
				t.Errorf("record file has task %+v and purpose %q, want no change", stored.Task, stored.Purpose)
			}
		})
	}
}

// stuckWriter is a record writer that does not finish before the caller
// stops its wait.
type stuckWriter struct{}

func (stuckWriter) Link(ctx context.Context, _ records.Key, _ records.LinkUpdate) (records.Record, error) {
	<-ctx.Done()
	return records.Record{}, ctx.Err()
}

func TestLink_TellsTheCallerToRetryWhenTheWriterDoesNotFinishInTime(t *testing.T) {
	app := startTUI(t, nil, claudeRecord("abc", sessionDir(t), time.Hour))
	service := control.New(control.Options{Writer: stuckWriter{}, Records: app.files})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	_, failed := service.Call(ctx, control.OpLink, json.RawMessage(`{"handle":"claude-code:abc","purpose":"Move the tokens"}`), "")

	assertError(t, failed, control.CodeBusy, agentfeed.ClassRetry)
	if failed.Retry != agentfeed.RetrySameCommand {
		t.Errorf("retry = %q, want %q", failed.Retry, agentfeed.RetrySameCommand)
	}
}

func TestLink_FailsWhenTheTUIHasNoRecords(t *testing.T) {
	service := control.New(control.Options{})

	_, failed := service.Call(context.Background(), control.OpLink, json.RawMessage(`{"handle":"claude-code:abc","purpose":"Move the tokens"}`), "")

	assertError(t, failed, control.CodeInternal, agentfeed.ClassFailed)
}

func TestLink_FailsWhenTheTUIHasNoRecordWriter(t *testing.T) {
	app := startTUI(t, nil, claudeRecord("abc", sessionDir(t), time.Hour))
	service := control.New(control.Options{Records: app.files})

	_, failed := service.Call(context.Background(), control.OpLink, json.RawMessage(`{"handle":"claude-code:abc","purpose":"Move the tokens"}`), "")

	assertError(t, failed, control.CodeInternal, agentfeed.ClassFailed)
}

func TestCall_ReportsAnOperationThatItDoesNotHaveAsOutdated(t *testing.T) {
	service := control.New(control.Options{})

	_, failed := service.Call(context.Background(), "teleport", nil, "")

	assertError(t, failed, agentfeed.CodeOutdated, agentfeed.ClassUnavailable)
}
