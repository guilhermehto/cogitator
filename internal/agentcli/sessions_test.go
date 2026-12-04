package agentcli_test

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/guilhermehto/cogitator/internal/agentfeed"
	"github.com/guilhermehto/cogitator/internal/agents"
	"github.com/guilhermehto/cogitator/internal/provider"
	"github.com/guilhermehto/cogitator/internal/records"
	"github.com/guilhermehto/cogitator/internal/settings"
	"github.com/guilhermehto/cogitator/internal/state"
)

// workingAgent is the agent of a Claude Code session that works in dir.
func workingAgent(sessionID, dir string) agents.Agent {
	return agents.Agent{
		ID:           dir,
		Dir:          dir,
		Kind:         agents.KindWorktree,
		Harness:      "claude-code",
		Provider:     "claude-code",
		SessionID:    sessionID,
		State:        settings.StateRunning,
		Attention:    state.AttnActive,
		Group:        agents.GroupWorking,
		LastActivity: now.Add(-time.Minute),
	}
}

func threeRecords(t *testing.T) []records.Record {
	t.Helper()

	return []records.Record{
		claudeRecord("middle", sessionDir(t), 2*time.Hour),
		claudeRecord("newest", sessionDir(t), time.Hour),
		claudeRecord("oldest", sessionDir(t), 3*time.Hour),
	}
}

func handles(rows []records.Row) string {
	list := make([]string, 0, len(rows))
	for _, row := range rows {
		list = append(list, row.Handle)
	}
	return strings.Join(list, " ")
}

func TestSessionsList_GivesTheRowsNewestFirstWithTheLiveStateOfTheTUI(t *testing.T) {
	recs := threeRecords(t)
	feed := runningFeed(workingAgent("middle", recs[0].Dir))

	got := run(t, feed, recs, "list")

	doc := decode(t, got)
	if got.exitCode != 0 || !*doc.OK || doc.TUI != "running" || got.stderr != "" {
		t.Fatalf("exit = %d, stderr = %q, stdout = %s\nwant ok with tui running", got.exitCode, got.stderr, got.stdout)
	}
	if order := handles(doc.Sessions); order != "claude-code:newest claude-code:middle claude-code:oldest" {
		t.Fatalf("rows = %q, want 3 rows, newest first", order)
	}

	if doc.Sessions[0].Live != nil || doc.Sessions[2].Live != nil {
		t.Errorf("rows of sessions that do not run have live = %+v and %+v, want null", doc.Sessions[0].Live, doc.Sessions[2].Live)
	}
	wantLive := records.Live{AgentID: recs[0].Dir, State: "running", Attention: "active", Group: "working", LastActivity: "2026-12-04T08:59:00Z"}
	if live := doc.Sessions[1].Live; live == nil || *live != wantLive {
		t.Errorf("live = %+v, want %+v", live, wantLive)
	}
}

func TestSessionsList_AnswersFromTheFilesWhenTheFeedGivesNoList(t *testing.T) {
	for _, feedState := range []agentfeed.DialState{agentfeed.NotRunning, agentfeed.Unreachable} {
		t.Run(string(feedState), func(t *testing.T) {
			got := run(t, fakeFeed{state: feedState}, threeRecords(t), "list")

			doc := decode(t, got)
			if got.exitCode != 0 || !*doc.OK || doc.TUI != string(feedState) {
				t.Fatalf("exit = %d, stdout = %s\nwant ok with tui %s", got.exitCode, got.stdout, feedState)
			}
			if len(doc.Sessions) != 3 {
				t.Fatalf("got %d rows, want 3", len(doc.Sessions))
			}
			for _, row := range doc.Sessions {
				if row.Live != nil {
					t.Errorf("row %s has live = %+v, want null", row.Handle, row.Live)
				}
			}
		})
	}
}

func TestSessionsList_GivesAnEmptyListWhenNoRecordExists(t *testing.T) {
	got := run(t, fakeFeed{state: agentfeed.NotRunning}, nil, "list")

	if got.exitCode != 0 || !strings.Contains(got.stdout, `"sessions":[]`) {
		t.Errorf("exit = %d, stdout = %s, want an empty sessions list", got.exitCode, got.stdout)
	}
}

func TestSessionsList_LeavesAStoppedAgentOutOfTheLiveSessions(t *testing.T) {
	recs := threeRecords(t)
	stopped := workingAgent("middle", recs[0].Dir)
	stopped.State, stopped.Group = settings.StateStopped, agents.GroupStopped

	got := run(t, runningFeed(stopped), recs, "list", "--live")

	doc := decode(t, got)
	if got.exitCode != 0 || len(doc.Sessions) != 0 {
		t.Errorf("exit = %d, rows = %q, want no live row", got.exitCode, handles(doc.Sessions))
	}
}

func TestSessionsList_SelectsWithItsFlags(t *testing.T) {
	repo, worktree := sessionDir(t), sessionDir(t)
	inRepo := claudeRecord("in-repo", worktree, 30*time.Hour)
	inRepo.Place = records.Place{Kind: records.PlaceWorktree, Repos: []string{repo}}
	inRepo.Task = records.Task{Tracker: "beads", ID: "lzu.10"}
	recs := append(threeRecords(t), inRepo)
	feed := runningFeed(workingAgent("oldest", recs[2].Dir))

	cases := []struct {
		args []string
		want string
	}{
		{[]string{"list", "--since", "150m"}, "claude-code:newest claude-code:middle"},
		{[]string{"list", "--repo", filepath.Base(repo)}, "claude-code:in-repo"},
		{[]string{"list", "--repo", repo}, "claude-code:in-repo"},
		{[]string{"list", "--task", "beads:lzu.10"}, "claude-code:in-repo"},
		{[]string{"list", "--live"}, "claude-code:oldest"},
		{[]string{"list", "--limit", "1"}, "claude-code:newest"},
	}

	for _, tc := range cases {
		t.Run(strings.Join(tc.args[1:], " "), func(t *testing.T) {
			got := run(t, feed, recs, tc.args...)

			if rows := handles(decode(t, got).Sessions); got.exitCode != 0 || rows != tc.want {
				t.Errorf("exit = %d, rows = %q, want %q", got.exitCode, rows, tc.want)
			}
		})
	}
}

func TestSessionsShow_GivesTheRowAndTheFullStoredRecord(t *testing.T) {
	longPrompt := strings.Repeat("ü", 1000)
	rec := claudeRecord("abc", sessionDir(t), time.Hour)
	rec.Prompts = records.Prompts{Count: 1, First: provider.Turn{At: now.Add(-time.Hour), Text: longPrompt}}
	rec.Task = records.Task{Tracker: "beads", ID: "lzu.10", Title: "Add the read commands"}
	feed := runningFeed(workingAgent("abc", rec.Dir))

	got := run(t, feed, []records.Record{rec, claudeRecord("abcdef", rec.Dir, 2*time.Hour)}, "show", "claude-code:abc")

	doc := decode(t, got)
	if got.exitCode != 0 || !*doc.OK || doc.TUI != "running" || doc.Session == nil {
		t.Fatalf("exit = %d, stdout = %s\nwant ok with a session", got.exitCode, got.stdout)
	}

	row := doc.Session
	if row.Handle != "claude-code:abc" || row.Dir != rec.Dir || !row.DirExists || row.Live == nil {
		t.Errorf("session = %+v, want the live session claude-code:abc in %s", row, rec.Dir)
	}
	if row.Task == nil || *row.Task != rec.Task || row.Purpose != "Add the read commands" || row.PurposeSource != records.PurposeTask {
		t.Errorf("task = %+v, purpose = %q (%q), want the task and its title", row.Task, row.Purpose, row.PurposeSource)
	}
	if runes := utf8.RuneCountInString(row.FirstPrompt); runes != 240 {
		t.Errorf("first_prompt of the row has %d runes, want 240", runes)
	}

	var stored records.Record
	if err := json.Unmarshal(doc.Record, &stored); err != nil {
		t.Fatalf("record: %v", err)
	}
	if stored.SessionID != "abc" || stored.Prompts.First.Text != longPrompt || stored.Task != rec.Task {
		t.Errorf("record has session %q and a first prompt of %d runes, want abc and the full 1000", stored.SessionID, utf8.RuneCountInString(stored.Prompts.First.Text))
	}
}

func TestSessionsShow_AnswersForARecordWithTheTUIClosed(t *testing.T) {
	rec := claudeRecord("abc", filepath.Join(sessionDir(t), "removed-worktree"), time.Hour)

	got := run(t, fakeFeed{state: agentfeed.NotRunning}, []records.Record{rec}, "show", rec.Dir)

	doc := decode(t, got)
	if got.exitCode != 0 || doc.TUI != "not_running" || doc.Session == nil {
		t.Fatalf("exit = %d, stdout = %s\nwant ok with tui not_running", got.exitCode, got.stdout)
	}
	if doc.Session.Handle != "claude-code:abc" || doc.Session.DirExists || doc.Session.Live != nil {
		t.Errorf("session = %+v, want claude-code:abc, not live, with a dir that is gone", doc.Session)
	}
}

func TestSessionsShow_FindsNoSessionForAHandleThatIsNotExact(t *testing.T) {
	rec := claudeRecord("abc", sessionDir(t), time.Hour)

	for _, handle := range []string{"claude-code:ab", "codex:abc", "abc", sessionDir(t)} {
		t.Run(handle, func(t *testing.T) {
			got := run(t, runningFeed(), []records.Record{rec}, "show", handle)

			doc := assertFailure(t, got, "unknown_handle", "not_found", 4)
			if len(doc.Error.Candidates) != 0 {
				t.Errorf("candidates = %+v, want none: the command never guesses", doc.Error.Candidates)
			}
		})
	}
}

func TestSessionsShow_GivesTheCandidatesForADirWithTwoLiveSessions(t *testing.T) {
	dir := sessionDir(t)
	first := claudeRecord("first", dir, time.Hour)
	first.Name, first.Purpose = "read-commands", "add the read commands"
	second := claudeRecord("second", dir, 2*time.Hour)
	sibling := func(sessionID string) agents.Agent {
		agent := workingAgent(sessionID, dir)
		agent.ID = dir + "#" + sessionID
		return agent
	}

	got := run(t, runningFeed(sibling("first"), sibling("second")), []records.Record{first, second}, "show", dir)

	doc := assertFailure(t, got, "ambiguous_handle", "ambiguous", 5)
	if len(doc.Error.Candidates) != 2 {
		t.Fatalf("got %d candidates, want 2: %s", len(doc.Error.Candidates), got.stdout)
	}

	candidate := doc.Error.Candidates[0]
	if candidate.Handle != "claude-code:first" || candidate.Dir != dir || candidate.Name != "read-commands" ||
		candidate.Purpose != "add the read commands" || candidate.UpdatedAt != "2026-12-04T08:00:00Z" ||
		candidate.Live == nil || candidate.Live.Group != "working" {
		t.Errorf("first candidate = %+v, want the short row of claude-code:first", candidate)
	}
	if doc.Error.Candidates[1].Handle != "claude-code:second" {
		t.Errorf("second candidate = %+v, want claude-code:second", doc.Error.Candidates[1])
	}
}

func TestSessions_KeepsSessionTextOutOfTheErrorMessageAndTheHint(t *testing.T) {
	const sessionText = "secret words of the user"
	dir := sessionDir(t)
	first, second := claudeRecord("first", dir, time.Hour), claudeRecord("second", dir, 2*time.Hour)
	first.Prompts = records.Prompts{Count: 1, First: provider.Turn{Text: sessionText}}
	first.LastReply = provider.Turn{Text: sessionText}

	got := run(t, runningFeed(workingAgent("first", dir), workingAgent("second", dir)), []records.Record{first, second}, "show", dir)

	doc := assertFailure(t, got, "ambiguous_handle", "ambiguous", 5)
	if strings.Contains(doc.Error.Message, sessionText) || strings.Contains(doc.Error.Hint, sessionText) || strings.Contains(got.stderr, sessionText) {
		t.Errorf("session text is in the message, the hint or stderr:\n%s\n%s", got.stdout, got.stderr)
	}
	if purpose := doc.Error.Candidates[0].Purpose; purpose != sessionText {
		t.Errorf("candidate purpose = %q, want the session text in its named field", purpose)
	}
}
