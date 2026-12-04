package records_test

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/guilhermehto/cogitator/internal/provider"
	"github.com/guilhermehto/cogitator/internal/records"
)

func search(sessions records.Sessions, terms ...string) []records.SearchRow {
	return sessions.Search(records.SearchQuery{Terms: terms})
}

func foundHandles(rows []records.SearchRow) string {
	handles := make([]string, 0, len(rows))
	for _, row := range rows {
		handles = append(handles, row.Handle)
	}
	return strings.Join(handles, " ")
}

func promptAt(age time.Duration, text string) provider.Turn {
	return provider.Turn{At: sessionStart.Add(-age), Text: text}
}

func TestSessions_SearchGivesTheSessionsThatHoldEachTermBestFirst(t *testing.T) {
	inTaskTitle := claudeRecord("in-task-title", sessionDir(t), 3*time.Hour)
	inTaskTitle.Task = records.Task{Tracker: "beads", ID: "lzu.4", Title: "Token migration"}
	inFirstPrompt := claudeRecord("in-first-prompt", sessionDir(t), time.Hour)
	inFirstPrompt.Prompts = records.Prompts{Count: 1, First: promptAt(time.Hour, "start the token migration of the API")}
	onlyOneTerm := claudeRecord("only-one-term", sessionDir(t), 2*time.Hour)
	onlyOneTerm.Title = "token refresh"
	sessions := savedSessions(t, nil, inTaskTitle, inFirstPrompt, onlyOneTerm)

	rows := search(sessions, "token", "migration")

	if got := foundHandles(rows); got != "claude-code:in-task-title claude-code:in-first-prompt" {
		t.Fatalf("rows = %q, want the task title match, then the first prompt match", got)
	}
	if rows[0].Score != 16 || !slices.Equal(rows[0].Matched, []string{"task.title"}) {
		t.Errorf("task title row has score %d and matched %v, want 16 and [task.title]", rows[0].Score, rows[0].Matched)
	}
	if rows[1].Score != 6 || !slices.Equal(rows[1].Matched, []string{"first_prompt"}) {
		t.Errorf("first prompt row has score %d and matched %v, want 6 and [first_prompt]", rows[1].Score, rows[1].Matched)
	}
}

func TestSessions_SearchGivesNoRowWhenOneTermIsInNoSession(t *testing.T) {
	rec := claudeRecord("abc", sessionDir(t), time.Hour)
	rec.Title = "token migration"
	sessions := savedSessions(t, nil, rec)

	for _, terms := range [][]string{{"token", "zebra"}, {}, {"", "  "}} {
		t.Run(strings.Join(terms, ","), func(t *testing.T) {
			rows := search(sessions, terms...)

			if rows == nil || len(rows) != 0 {
				t.Errorf("rows = %v, want an empty list", rows)
			}
		})
	}
}

func TestSessions_SearchWeighsEachField(t *testing.T) {
	cases := []struct {
		field  string
		weight int
		put    func(rec *records.Record)
	}{
		{"task.id", 8, func(rec *records.Record) { rec.Task = records.Task{Tracker: "jira", ID: "ZEBRA-12"} }},
		{"task.title", 8, func(rec *records.Record) {
			rec.Task = records.Task{Tracker: "jira", ID: "X-1", Title: "Zebra crossing"}
		}},
		{"purpose", 6, func(rec *records.Record) { rec.Purpose = "paint the zebra crossing" }},
		{"name", 5, func(rec *records.Record) { rec.Name = "zebra-crossing" }},
		{"branch", 5, func(rec *records.Record) { rec.Branch = "feat/zebra" }},
		{"repos", 5, func(rec *records.Record) { rec.Repos = []string{"/src/other", "/src/zebra-api"} }},
		{"workspace", 5, func(rec *records.Record) { rec.Workspace = "zebra" }},
		{"workspace_session", 5, func(rec *records.Record) { rec.WorkspaceSession = "zebra-crossing" }},
		{"title", 4, func(rec *records.Record) { rec.Title = "Paint a Zebra" }},
		{"first_prompt", 3, func(rec *records.Record) {
			rec.Prompts = records.Prompts{Count: 9, First: promptAt(time.Hour, "paint the zebra")}
		}},
		{"recent_prompts", 2, func(rec *records.Record) {
			rec.Prompts = records.Prompts{Count: 9, First: promptAt(3*time.Hour, "hello"), Recent: []provider.Turn{
				promptAt(2*time.Hour, "now the zebra"), promptAt(time.Hour, "and the zebra again"),
			}}
		}},
		{"last_reply", 1, func(rec *records.Record) { rec.LastReply = promptAt(time.Hour, "The zebra is done.") }},
	}

	for _, tc := range cases {
		t.Run(tc.field, func(t *testing.T) {
			rec := claudeRecord("abc", sessionDir(t), time.Hour)
			tc.put(&rec)
			sessions := savedSessions(t, nil, rec, claudeRecord("other", sessionDir(t), 2*time.Hour))

			rows := search(sessions, "zebra")

			if got := foundHandles(rows); got != "claude-code:abc" {
				t.Fatalf("rows = %q, want claude-code:abc", got)
			}
			if rows[0].Score != tc.weight || !slices.Equal(rows[0].Matched, []string{tc.field}) {
				t.Errorf("score = %d, matched = %v, want %d and [%s]", rows[0].Score, rows[0].Matched, tc.weight, tc.field)
			}
		})
	}
}

func TestSessions_SearchAddsTheWeightOfEachFieldThatHoldsATerm(t *testing.T) {
	rec := claudeRecord("abc", sessionDir(t), time.Hour)
	rec.Title = "Token refresh"
	rec.Branch = "feat/MIGRATION"
	rec.LastReply = promptAt(time.Hour, "The token is fresh.")
	sessions := savedSessions(t, nil, rec)

	rows := search(sessions, "TOKEN", "Migration")

	if len(rows) != 1 {
		t.Fatalf("got %d rows, want the one session that holds the terms in other letter case", len(rows))
	}
	if rows[0].Score != 4+1+5 || !slices.Equal(rows[0].Matched, []string{"branch", "title", "last_reply"}) {
		t.Errorf("score = %d, matched = %v, want 10 and [branch title last_reply]", rows[0].Score, rows[0].Matched)
	}
}

func TestSessions_SearchCountsTheFirstPromptOneTime(t *testing.T) {
	first := promptAt(2*time.Hour, "paint the zebra")
	rec := claudeRecord("abc", sessionDir(t), time.Hour)
	rec.Prompts = records.Prompts{Count: 2, First: first, Recent: []provider.Turn{first, promptAt(time.Hour, "thanks")}}
	sessions := savedSessions(t, nil, rec)

	rows := search(sessions, "zebra")

	if len(rows) != 1 || rows[0].Score != 3 || !slices.Equal(rows[0].Matched, []string{"first_prompt"}) {
		t.Errorf("rows = %+v, want one row with score 3 and matched [first_prompt]", rows)
	}
}

func TestSessions_SearchReadsTheNameOfARepositoryAndNotItsParents(t *testing.T) {
	rec := claudeRecord("abc", sessionDir(t), time.Hour)
	rec.Repos = []string{filepath.Join(string(filepath.Separator), "home", "zebra", "src", "api")}
	sessions := savedSessions(t, nil, rec)

	if rows := search(sessions, "zebra"); len(rows) != 0 {
		t.Errorf("a term in a parent directory of the repository gave %q, want no row", foundHandles(rows))
	}
	if rows := search(sessions, "api"); len(rows) != 1 {
		t.Errorf("the name of the repository gave %d rows, want 1", len(rows))
	}
}

func TestSessions_SearchReadsTheTextThatTheRowCuts(t *testing.T) {
	rec := claudeRecord("abc", sessionDir(t), time.Hour)
	rec.LastReply = promptAt(time.Hour, strings.Repeat("ü", 1000)+" zebra")
	sessions := savedSessions(t, nil, rec)

	rows := search(sessions, "zebra")

	if len(rows) != 1 {
		t.Fatalf("got %d rows, want the session that holds the term after rune 240", len(rows))
	}
	if strings.Contains(rows[0].LastReply, "zebra") {
		t.Errorf("the row holds the text after rune 240: %q", rows[0].LastReply)
	}
}

func TestSessions_SearchFindsASessionByTheTaskThatItInherits(t *testing.T) {
	repo, worktree := sessionDir(t), sessionDir(t)
	dispatched := inWorktree(claudeRecord("dispatched", worktree, 2*time.Hour), repo)
	dispatched.Task = records.Task{Tracker: "beads", ID: "lzu.11", Title: "Zebra crossing"}
	later := inWorktree(claudeRecord("later", worktree, time.Hour), repo)
	sessions := savedSessions(t, nil, dispatched, later)

	rows := search(sessions, "zebra")

	if got := foundHandles(rows); got != "claude-code:later claude-code:dispatched" {
		t.Fatalf("rows = %q, want the 2 sessions of the worktree, newest first", got)
	}
	if !rows[0].TaskInherited || rows[0].Task == nil || rows[0].Task.ID != "lzu.11" {
		t.Errorf("row of the later session = %+v, want the inherited task", rows[0].Row)
	}
}

func TestSessions_SearchGivesTheBestRowsUpToTheLimit(t *testing.T) {
	recs := make([]records.Record, 0, records.MaxRows+2)
	for i := range records.MaxRows + 1 {
		rec := claudeRecord(fmt.Sprintf("session-%03d", i), sessionDir(t), time.Duration(i)*time.Minute)
		rec.Title = "paint the zebra"
		recs = append(recs, rec)
	}
	best := claudeRecord("best", sessionDir(t), 24*time.Hour)
	best.Purpose = "paint the zebra"
	sessions := savedSessions(t, nil, append(recs, best)...)

	limited := sessions.Search(records.SearchQuery{Terms: []string{"zebra"}, Limit: 3})
	if got := foundHandles(limited); got != "claude-code:best claude-code:session-000 claude-code:session-001" {
		t.Errorf("rows with limit 3 = %q, want the best row, then the newest of the same score", got)
	}

	for _, limit := range []int{0, 1000} {
		if rows := sessions.Search(records.SearchQuery{Terms: []string{"zebra"}, Limit: limit}); len(rows) != records.MaxRows {
			t.Errorf("limit %d gave %d rows, want %d", limit, len(rows), records.MaxRows)
		}
	}
}
