package agentcli_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/guilhermehto/cogitator/internal/agentfeed"
	"github.com/guilhermehto/cogitator/internal/provider"
	"github.com/guilhermehto/cogitator/internal/records"
)

// tokenMigrationRecords are 3 sessions: one whose task is the token
// migration, a newer one whose first prompt names it, and one that does not.
func tokenMigrationRecords(t *testing.T) []records.Record {
	t.Helper()

	inTaskTitle := claudeRecord("in-task-title", sessionDir(t), 3*time.Hour)
	inTaskTitle.Task = records.Task{Tracker: "beads", ID: "lzu.4", Title: "Token migration"}
	inFirstPrompt := claudeRecord("in-first-prompt", sessionDir(t), time.Hour)
	inFirstPrompt.Prompts = records.Prompts{Count: 1, First: provider.Turn{At: now.Add(-time.Hour), Text: "start the token migration of the API"}}
	other := claudeRecord("other", sessionDir(t), 2*time.Hour)
	other.Title = "token refresh"

	return []records.Record{inTaskTitle, inFirstPrompt, other}
}

// foundRows reads the rows of a search, which add a score and the matched
// fields to the row of a list.
func foundRows(t *testing.T, got outcome) []records.SearchRow {
	t.Helper()

	decode(t, got)
	var doc struct {
		Sessions []records.SearchRow `json:"sessions"`
	}
	if err := json.Unmarshal([]byte(got.stdout), &doc); err != nil {
		t.Fatalf("stdout is not a search document: %v\n%s", err, got.stdout)
	}
	return doc.Sessions
}

func foundHandles(rows []records.SearchRow) string {
	list := make([]string, 0, len(rows))
	for _, row := range rows {
		list = append(list, row.Handle)
	}
	return strings.Join(list, " ")
}

func TestSessionsSearch_GivesTheSessionsThatHoldEachWordBestFirst(t *testing.T) {
	recs := tokenMigrationRecords(t)
	feed := runningFeed(workingAgent("in-first-prompt", recs[1].Dir))

	got := run(t, feed, recs, "search", "token", "migration")

	doc := decode(t, got)
	if got.exitCode != 0 || !*doc.OK || doc.TUI != "running" || got.stderr != "" {
		t.Fatalf("exit = %d, stderr = %q, stdout = %s\nwant ok with tui running", got.exitCode, got.stderr, got.stdout)
	}

	rows := foundRows(t, got)
	if order := foundHandles(rows); order != "claude-code:in-task-title claude-code:in-first-prompt" {
		t.Fatalf("rows = %q, want the task title match, then the first prompt match", order)
	}
	if rows[0].Score != 16 || !slices.Contains(rows[0].Matched, "task.title") {
		t.Errorf("first row has score %d and matched %v, want 16 and task.title", rows[0].Score, rows[0].Matched)
	}
	if rows[1].Score != 6 || !slices.Equal(rows[1].Matched, []string{"first_prompt"}) {
		t.Errorf("second row has score %d and matched %v, want 6 and [first_prompt]", rows[1].Score, rows[1].Matched)
	}
	if rows[0].Live != nil || rows[1].Live == nil || rows[1].Live.Group != "working" {
		t.Errorf("live = %+v and %+v, want null and the working agent", rows[0].Live, rows[1].Live)
	}
}

func TestSessionsSearch_GivesAnEmptyListWhenNoSessionHoldsEachWord(t *testing.T) {
	got := run(t, runningFeed(), tokenMigrationRecords(t), "search", "token", "zebra")

	if got.exitCode != 0 || !strings.Contains(got.stdout, `"sessions":[]`) {
		t.Errorf("exit = %d, stdout = %s, want an empty sessions list", got.exitCode, got.stdout)
	}
}

func TestSessionsSearch_ReadsAQuotedPhraseAsOneWord(t *testing.T) {
	recs := tokenMigrationRecords(t)
	recs[2].Title = "migration of the token store"

	got := run(t, runningFeed(), recs, "search", "token migration")

	if rows := foundHandles(foundRows(t, got)); rows != "claude-code:in-task-title claude-code:in-first-prompt" {
		t.Errorf("rows = %q, want only the sessions that hold the phrase", rows)
	}
}

func TestSessionsSearch_AnswersFromTheFilesWhenTheFeedGivesNoList(t *testing.T) {
	got := run(t, fakeFeed{state: agentfeed.NotRunning}, tokenMigrationRecords(t), "search", "migration")

	doc := decode(t, got)
	rows := foundRows(t, got)
	if got.exitCode != 0 || doc.TUI != "not_running" || len(rows) != 2 {
		t.Fatalf("exit = %d, stdout = %s\nwant 2 rows with tui not_running", got.exitCode, got.stdout)
	}
	for _, row := range rows {
		if row.Live != nil {
			t.Errorf("row %s has live = %+v, want null", row.Handle, row.Live)
		}
	}
}

func TestSessionsSearch_GivesTenRowsUnlessTheLimitSaysOtherwise(t *testing.T) {
	recs := make([]records.Record, 0, 12)
	for i := range 12 {
		rec := claudeRecord(fmt.Sprintf("session-%02d", i), sessionDir(t), time.Duration(i)*time.Minute)
		rec.Title = "token migration"
		recs = append(recs, rec)
	}

	cases := []struct {
		args []string
		want int
	}{
		{[]string{"search", "token"}, 10},
		{[]string{"search", "token", "--limit", "12"}, 12},
		{[]string{"--limit", "3", "search", "token"}, 3},
		{[]string{"search", "--limit=1", "token", "migration"}, 1},
	}

	for _, tc := range cases {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			got := run(t, runningFeed(), recs, tc.args...)

			if rows := foundRows(t, got); got.exitCode != 0 || len(rows) != tc.want {
				t.Errorf("exit = %d, got %d rows, want %d", got.exitCode, len(rows), tc.want)
			}
		})
	}
}

func TestSessionsSearch_RefusesBadArgumentsAsAUsageError(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"no word", []string{"search"}},
		{"limit of zero", []string{"search", "token", "--limit", "0"}},
		{"limit that is not a number", []string{"search", "token", "--limit", "x"}},
		{"flag of another verb", []string{"search", "token", "--live"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := run(t, runningFeed(), tokenMigrationRecords(t), tc.args...)

			doc := assertFailure(t, got, "bad_args", "usage", 2)
			if !strings.Contains(doc.Error.Hint, "cogitator sessions search <words...> [--limit N]") {
				t.Errorf("hint = %q, want the usage", doc.Error.Hint)
			}
		})
	}
}
