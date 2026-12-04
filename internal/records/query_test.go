package records_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/guilhermehto/cogitator/internal/harness"
	"github.com/guilhermehto/cogitator/internal/provider"
	"github.com/guilhermehto/cogitator/internal/records"
)

// savedSessions writes recs as record files and returns their join with live.
func savedSessions(t *testing.T, live []records.LiveSession, recs ...records.Record) records.Sessions {
	t.Helper()

	recordsDir := records.Dir(t.TempDir())
	for _, rec := range recs {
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

	sessions, err := records.LoadSessions(records.Open(recordsDir), live)
	if err != nil {
		t.Fatalf("LoadSessions: %v", err)
	}
	return sessions
}

// claudeRecord is a Claude Code record that changed age before sessionStart.
func claudeRecord(sessionID, dir string, age time.Duration) records.Record {
	return records.Record{
		Harness:   harness.KindClaudeCode,
		SessionID: sessionID,
		Dir:       dir,
		Origin:    records.OriginLive,
		UpdatedAt: sessionStart.Add(-age),
	}
}

func inWorktree(rec records.Record, repo string) records.Record {
	rec.Place = records.Place{Kind: records.PlaceWorktree, Repos: []string{repo}, Branch: "feat/x"}
	return rec
}

func liveClaude(sessionID, dir, group string) records.LiveSession {
	return records.LiveSession{
		Harness:   harness.KindClaudeCode,
		SessionID: sessionID,
		Dir:       dir,
		Live:      records.Live{AgentID: dir, State: "running", Attention: "active", Group: group},
	}
}

func rowHandles(rows []records.Row) string {
	handles := make([]string, 0, len(rows))
	for _, row := range rows {
		handles = append(handles, row.Handle)
	}
	return strings.Join(handles, " ")
}

func liveHandles(rows []records.Row) string {
	var live []records.Row
	for _, row := range rows {
		if row.Live != nil {
			live = append(live, row)
		}
	}
	return rowHandles(live)
}

func TestSessions_ListGivesTheNewestRowsFirstUpToTheLimit(t *testing.T) {
	dir := sessionDir(t)
	sessions := savedSessions(t, nil,
		claudeRecord("middle", dir, 2*time.Hour),
		claudeRecord("oldest", dir, 3*time.Hour),
		claudeRecord("newest", dir, time.Hour),
	)

	all := sessions.List(records.ListQuery{Limit: 20})
	if got := rowHandles(all); got != "claude-code:newest claude-code:middle claude-code:oldest" {
		t.Errorf("rows = %q, want all rows, newest first", got)
	}

	limited := sessions.List(records.ListQuery{Limit: 2})
	if got := rowHandles(limited); got != "claude-code:newest claude-code:middle" {
		t.Errorf("rows with limit 2 = %q, want the 2 newest", got)
	}
}

func TestSessions_ListGivesNoMoreThanMaxRows(t *testing.T) {
	dir := sessionDir(t)
	recs := make([]records.Record, 0, records.MaxRows+1)
	for i := range records.MaxRows + 1 {
		recs = append(recs, claudeRecord(fmt.Sprintf("session-%03d", i), dir, time.Duration(i)*time.Minute))
	}
	sessions := savedSessions(t, nil, recs...)

	rows := sessions.List(records.ListQuery{Limit: 1000})

	if len(rows) != records.MaxRows {
		t.Errorf("got %d rows, want %d", len(rows), records.MaxRows)
	}
}

func TestSessions_ListSelectsBySinceRepoTaskAndLiveState(t *testing.T) {
	cogitatorRepo, dotfilesRepo := sessionDir(t), sessionDir(t)
	cogitatorDir, dotfilesDir, looseDir := sessionDir(t), sessionDir(t), sessionDir(t)

	recent := inWorktree(claudeRecord("recent", cogitatorDir, time.Hour), cogitatorRepo)
	recent.Task = records.Task{Tracker: "beads", ID: "lzu.10", Title: "Add the read commands"}
	old := inWorktree(claudeRecord("old", dotfilesDir, 48*time.Hour), dotfilesRepo)
	loose := claudeRecord("loose", looseDir, 2*time.Hour)

	live := []records.LiveSession{liveClaude("old", dotfilesDir, "working")}
	sessions := savedSessions(t, live, recent, old, loose)

	cases := []struct {
		name  string
		query records.ListQuery
		want  string
	}{
		{"changed in the last day", records.ListQuery{Since: sessionStart.Add(-24 * time.Hour)}, "claude-code:recent claude-code:loose"},
		{"repository by absolute path", records.ListQuery{Repo: cogitatorRepo + string(filepath.Separator)}, "claude-code:recent"},
		{"repository by base name", records.ListQuery{Repo: filepath.Base(dotfilesRepo)}, "claude-code:old"},
		{"repository by a part of the base name", records.ListQuery{Repo: filepath.Base(dotfilesRepo)[:2]}, ""},
		{"repository that no record has", records.ListQuery{Repo: looseDir}, ""},
		{"task", records.ListQuery{Task: records.Task{Tracker: "beads", ID: "lzu.10"}}, "claude-code:recent"},
		{"task of another tracker", records.ListQuery{Task: records.Task{Tracker: "jira", ID: "lzu.10"}}, ""},
		{"sessions that run now", records.ListQuery{LiveOnly: true}, "claude-code:old"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.query.Limit = 20
			if got := rowHandles(sessions.List(tc.query)); got != tc.want {
				t.Errorf("rows = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSessions_GivesALiveSessionToTheRecordWithItsHarnessAndSessionID(t *testing.T) {
	dir := sessionDir(t)
	codexTwin := claudeRecord("abc", dir, time.Minute)
	codexTwin.Harness = harness.KindCodex
	live := liveClaude("abc", dir, "needs_you")
	live.LastActivity = "2026-12-04T08:59:00Z"
	sessions := savedSessions(t, []records.LiveSession{live},
		codexTwin,
		claudeRecord("abc", dir, time.Hour),
		claudeRecord("other", dir, 2*time.Hour),
	)

	rows := sessions.List(records.ListQuery{Limit: 20})

	if got := liveHandles(rows); got != "claude-code:abc" {
		t.Fatalf("live rows = %q, want only claude-code:abc", got)
	}
	want := records.Live{AgentID: dir, State: "running", Attention: "active", Group: "needs_you", LastActivity: "2026-12-04T08:59:00Z"}
	if got := *rows[1].Live; got != want {
		t.Errorf("live = %+v, want %+v", got, want)
	}
}

func TestSessions_GivesALiveSessionWithNoRecordToTheNewestRecordInItsDir(t *testing.T) {
	dir, otherDir := sessionDir(t), sessionDir(t)
	recs := []records.Record{
		claudeRecord("newer", dir, time.Hour),
		claudeRecord("older", dir, 2*time.Hour),
		claudeRecord("elsewhere", otherDir, 3*time.Hour),
	}
	windowWithNoSession := records.LiveSession{Dir: dir + string(filepath.Separator), Live: records.Live{AgentID: dir, Group: "idle"}}
	opencodeSession := records.LiveSession{SessionID: "ses_1", Dir: dir, Live: records.Live{AgentID: dir, Group: "working"}}

	cases := []struct {
		name string
		live []records.LiveSession
		want string
	}{
		{"agent with no session ID", []records.LiveSession{windowWithNoSession}, "claude-code:newer"},
		{"resumed session with a new ID", []records.LiveSession{liveClaude("resumed", dir, "working")}, "claude-code:newer"},
		{"second agent in the dir", []records.LiveSession{liveClaude("newer", dir, "working"), windowWithNoSession}, "claude-code:newer claude-code:older"},
		{"session of a harness that has no records", []records.LiveSession{opencodeSession}, ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rows := savedSessions(t, tc.live, recs...).List(records.ListQuery{Limit: 20})
			if got := liveHandles(rows); got != tc.want {
				t.Errorf("live rows = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSessions_RowCutsTextTo240RunesAndTheRecordKeepsAllOfIt(t *testing.T) {
	longPrompt := strings.Repeat("é", 1000)
	rec := claudeRecord("abc", sessionDir(t), time.Hour)
	rec.Prompts = records.Prompts{
		Count:  7,
		First:  provider.Turn{At: sessionStart.Add(-3 * time.Hour), Text: longPrompt},
		Recent: []provider.Turn{{At: sessionStart.Add(-2 * time.Hour), Text: "an earlier prompt"}, {At: sessionStart.Add(-time.Hour), Text: longPrompt}},
	}
	rec.LastReply = provider.Turn{At: sessionStart.Add(-time.Hour), Text: longPrompt}
	sessions := savedSessions(t, nil, rec)

	stored, err := sessions.Resolve("claude-code:abc")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	row := sessions.Row(stored)

	for field, text := range map[string]string{
		"first_prompt": row.FirstPrompt,
		"last_prompt":  row.LastPrompt,
		"last_reply":   row.LastReply,
		"purpose":      row.Purpose,
	} {
		if !utf8.ValidString(text) || utf8.RuneCountInString(text) != 240 {
			t.Errorf("%s has %d runes (valid UTF-8: %v), want 240", field, utf8.RuneCountInString(text), utf8.ValidString(text))
		}
	}
	if row.PromptCount != 7 || row.LastPromptAt != "2026-12-04T08:00:00Z" || row.UpdatedAt != "2026-12-04T08:00:00Z" {
		t.Errorf("prompt_count = %d, last_prompt_at = %q, updated_at = %q", row.PromptCount, row.LastPromptAt, row.UpdatedAt)
	}
	if stored.Prompts.First.Text != longPrompt || stored.LastReply.Text != longPrompt {
		t.Errorf("the record lost stored text: first prompt has %d runes", utf8.RuneCountInString(stored.Prompts.First.Text))
	}
}

func TestSessions_RowTellsAtReadTimeIfTheDirExists(t *testing.T) {
	presentDir := sessionDir(t)
	goneDir := filepath.Join(sessionDir(t), "removed-worktree")
	sessions := savedSessions(t, nil,
		claudeRecord("present", presentDir, time.Hour),
		claudeRecord("gone", goneDir, 2*time.Hour),
	)

	rows := sessions.List(records.ListQuery{Limit: 20})

	if len(rows) != 2 || !rows[0].DirExists || rows[1].DirExists {
		t.Errorf("dir_exists = %v, want true for %s and false for %s", rows, presentDir, goneDir)
	}
}

func TestSessions_RowHasEmptyValuesAndNoNullListForASessionWithFewFacts(t *testing.T) {
	sessions := savedSessions(t, nil, claudeRecord("bare", sessionDir(t), time.Hour))

	row := sessions.List(records.ListQuery{Limit: 20})[0]

	if row.Task != nil || row.Live != nil || row.TaskInherited {
		t.Errorf("task = %v, live = %v, task_inherited = %v, want none", row.Task, row.Live, row.TaskInherited)
	}
	if row.Repos == nil || len(row.Repos) != 0 {
		t.Errorf("repos = %#v, want an empty list", row.Repos)
	}
	if row.Purpose != "" || row.PurposeSource != "" || row.LastPromptAt != "" {
		t.Errorf("purpose = %q (%q), last_prompt_at = %q, want empty", row.Purpose, row.PurposeSource, row.LastPromptAt)
	}
}

func TestSessions_RowTakesThePurposeFromTheBestSourceThatTheRecordHas(t *testing.T) {
	cases := []struct {
		name       string
		purpose    string
		task       records.Task
		title      string
		prompt     string
		want       string
		wantSource records.PurposeSource
	}{
		{"explicit purpose", "ship the read commands", records.Task{Tracker: "beads", ID: "1", Title: "task title"}, "harness title", "first prompt", "ship the read commands", records.PurposeExplicit},
		{"task title", "", records.Task{Tracker: "beads", ID: "1", Title: "task title"}, "harness title", "first prompt", "task title", records.PurposeTask},
		{"task with no title", "", records.Task{Tracker: "beads", ID: "1"}, "harness title", "first prompt", "harness title", records.PurposeTitle},
		{"harness title", "", records.Task{}, "harness title", "first prompt", "harness title", records.PurposeTitle},
		{"first prompt", "", records.Task{}, "", "first prompt", "first prompt", records.PurposePrompt},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := claudeRecord("abc", sessionDir(t), time.Hour)
			rec.Purpose, rec.Task, rec.Title = tc.purpose, tc.task, tc.title
			rec.Prompts = records.Prompts{Count: 1, First: provider.Turn{Text: tc.prompt}}

			row := savedSessions(t, nil, rec).List(records.ListQuery{Limit: 1})[0]

			if row.Purpose != tc.want || row.PurposeSource != tc.wantSource {
				t.Errorf("purpose = %q (%q), want %q (%q)", row.Purpose, row.PurposeSource, tc.want, tc.wantSource)
			}
		})
	}
}

func TestSessions_RowWithNoTaskOrPurposeShowsThoseOfTheNewestRecordInItsManagedDir(t *testing.T) {
	repo, worktree, looseDir := sessionDir(t), sessionDir(t), sessionDir(t)
	task := records.Task{Tracker: "beads", ID: "lzu.10", Title: "Add the read commands"}

	dispatched := inWorktree(claudeRecord("dispatched", worktree, 3*time.Hour), repo)
	dispatched.Task, dispatched.Purpose = task, "read commands for the overseer"
	firstFollowUp := inWorktree(claudeRecord("first-follow-up", worktree, 2*time.Hour), repo)
	firstFollowUp.Purpose = "review of the read commands"
	lastFollowUp := inWorktree(claudeRecord("last-follow-up", worktree, time.Hour), repo)

	looseWithTask := claudeRecord("loose-with-task", looseDir, 3*time.Hour)
	looseWithTask.Task = task
	looseWithNone := claudeRecord("loose-with-none", looseDir, time.Hour)

	sessions := savedSessions(t, nil, dispatched, firstFollowUp, lastFollowUp, looseWithTask, looseWithNone)
	rows := map[string]records.Row{}
	for _, row := range sessions.List(records.ListQuery{Limit: 20}) {
		rows[row.SessionID] = row
	}

	inherited := rows["last-follow-up"]
	if !inherited.TaskInherited || inherited.Task != nil || inherited.Purpose != "review of the read commands" || inherited.PurposeSource != records.PurposeExplicit {
		t.Errorf("row with no task or purpose = %+v, want the purpose of the newest record that has one, inherited", inherited)
	}

	own := rows["dispatched"]
	if own.TaskInherited || own.Task == nil || *own.Task != task || own.Purpose != "read commands for the overseer" {
		t.Errorf("row with a task and a purpose = %+v, want its own", own)
	}

	unmanaged := rows["loose-with-none"]
	if unmanaged.TaskInherited || unmanaged.Task != nil {
		t.Errorf("row in a dir that cogitator does not manage = %+v, want nothing inherited", unmanaged)
	}

	byTask := sessions.List(records.ListQuery{Limit: 20, Task: records.Task{Tracker: "beads", ID: "lzu.10"}})
	if got := rowHandles(byTask); got != "claude-code:dispatched claude-code:loose-with-task" {
		t.Errorf("rows of the task = %q, want the 2 sessions that show it", got)
	}
}

func TestSessions_ResolveFindsOnlyAnExactHandle(t *testing.T) {
	dir := sessionDir(t)
	sessions := savedSessions(t, nil,
		claudeRecord("abc", dir, time.Hour),
		claudeRecord("abcdef", dir, 2*time.Hour),
	)

	rec, err := sessions.Resolve("claude-code:abc")
	if err != nil || rec.SessionID != "abc" {
		t.Errorf("Resolve(claude-code:abc) = %q, %v, want the record abc", rec.SessionID, err)
	}

	notHandles := []string{
		"claude-code:ab",
		"claude-code:abcd",
		"codex:abc",
		"abc",
		"claude-code:",
		"",
		"relative/dir",
		filepath.Join(dir, "child"),
	}
	for _, handle := range notHandles {
		if _, err := sessions.Resolve(handle); !errors.Is(err, records.ErrNotFound) {
			t.Errorf("Resolve(%q): err = %v, want ErrNotFound", handle, err)
		}
	}
}

func TestSessions_ResolveOfADirGivesItsLiveSessionElseItsNewestRecord(t *testing.T) {
	dir := sessionDir(t)
	recs := []records.Record{
		claudeRecord("newer", dir, time.Hour),
		claudeRecord("older", dir, 2*time.Hour),
	}
	dirHandle := dir + string(filepath.Separator)

	withNoneLive := savedSessions(t, nil, recs...)
	if rec, err := withNoneLive.Resolve(dirHandle); err != nil || rec.SessionID != "newer" {
		t.Errorf("no live session: Resolve = %q, %v, want the newest record", rec.SessionID, err)
	}

	withOneLive := savedSessions(t, []records.LiveSession{liveClaude("older", dir, "working")}, recs...)
	if rec, err := withOneLive.Resolve(dirHandle); err != nil || rec.SessionID != "older" {
		t.Errorf("one live session: Resolve = %q, %v, want the live session", rec.SessionID, err)
	}
}

func TestSessions_ResolveOfADirWithTwoLiveSessionsGivesTheCandidates(t *testing.T) {
	dir := sessionDir(t)
	named := claudeRecord("newer", dir, time.Hour)
	named.Name, named.Purpose = "read-commands", "add the read commands"
	live := []records.LiveSession{liveClaude("newer", dir, "working"), liveClaude("older", dir, "needs_you")}
	sessions := savedSessions(t, live,
		named,
		claudeRecord("older", dir, 2*time.Hour),
		claudeRecord("stopped", dir, 3*time.Hour),
	)

	_, err := sessions.Resolve(dir)

	var ambiguous *records.AmbiguousError
	if !errors.As(err, &ambiguous) {
		t.Fatalf("err = %v, want an AmbiguousError", err)
	}
	if len(ambiguous.Candidates) != 2 {
		t.Fatalf("got %d candidates, want the 2 live sessions", len(ambiguous.Candidates))
	}

	first, second := ambiguous.Candidates[0], ambiguous.Candidates[1]
	wantFirst := records.Candidate{Handle: "claude-code:newer", Dir: dir, Name: "read-commands", Purpose: "add the read commands", UpdatedAt: "2026-12-04T08:00:00Z"}
	if first.Live == nil || first.Live.Group != "working" {
		t.Errorf("first candidate live = %+v, want group working", first.Live)
	}
	first.Live = nil
	if first != wantFirst {
		t.Errorf("first candidate = %+v, want %+v", first, wantFirst)
	}
	if second.Handle != "claude-code:older" || second.Live == nil || second.Live.Group != "needs_you" {
		t.Errorf("second candidate = %+v, want claude-code:older in group needs_you", second)
	}
}

func TestParseTaskRef_ReadsATrackerAndAnID(t *testing.T) {
	task, err := records.ParseTaskRef("beads:lzu.10")
	if err != nil || task != (records.Task{Tracker: "beads", ID: "lzu.10"}) {
		t.Errorf("ParseTaskRef = %+v, %v", task, err)
	}

	withColonInID, err := records.ParseTaskRef("github:owner/repo:12")
	if err != nil || withColonInID.ID != "owner/repo:12" {
		t.Errorf("ParseTaskRef with a colon in the ID = %+v, %v", withColonInID, err)
	}

	for _, ref := range []string{"", "beads", "beads:", ":lzu.10", "Beads:lzu.10", "beads:lzu 10"} {
		if _, err := records.ParseTaskRef(ref); !errors.Is(err, records.ErrInvalidTask) {
			t.Errorf("ParseTaskRef(%q): err = %v, want ErrInvalidTask", ref, err)
		}
	}
}
