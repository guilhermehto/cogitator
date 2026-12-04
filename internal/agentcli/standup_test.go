package agentcli_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/guilhermehto/cogitator/internal/agentcli"
	"github.com/guilhermehto/cogitator/internal/agentfeed"
	"github.com/guilhermehto/cogitator/internal/agents"
	"github.com/guilhermehto/cogitator/internal/harness"
	"github.com/guilhermehto/cogitator/internal/records"
	"github.com/guilhermehto/cogitator/internal/settings"
	"github.com/guilhermehto/cogitator/internal/state"
)

// runStandup runs `cogitator standup <args>` on record files that hold files.
func runStandup(t *testing.T, feed agentcli.Feed, files saved, args ...string) outcome {
	t.Helper()

	return runCommand(t, agentcli.CLI.Standup, feed, files, args...)
}

// agentInGroup is workingAgent in another attention group of the feed.
func agentInGroup(sessionID, dir string, group agents.Group, attention state.Attention) agents.Agent {
	agent := workingAgent(sessionID, dir)
	agent.Group, agent.Attention = group, attention
	return agent
}

func decodeCounts(t *testing.T, got outcome) map[string]int {
	t.Helper()

	var doc struct {
		Counts map[string]int `json:"counts"`
	}
	if err := json.Unmarshal([]byte(got.stdout), &doc); err != nil {
		t.Fatalf("stdout is not a JSON document: %v\n%s", err, got.stdout)
	}
	return doc.Counts
}

func assertCounts(t *testing.T, got outcome, needsYou, working, done, idle int) {
	t.Helper()

	want := fmt.Sprintf(`"counts":{"needs_you":%d,"working":%d,"done":%d,"idle":%d}`, needsYou, working, done, idle)
	if !strings.Contains(got.stdout, want) {
		t.Errorf("counts = %v, want %s", decodeCounts(t, got), want)
	}
}

func TestStandup_GivesTheAgentsThatRunNowAndTheLaunchesThatWait(t *testing.T) {
	recordedDir, unrecordedDir, launchDir, stoppedDir := sessionDir(t), sessionDir(t), sessionDir(t), sessionDir(t)
	recorded := claudeRecord("recorded", recordedDir, time.Hour)
	recorded.Purpose = "add the standup command"
	stopped := agentInGroup("stopped", stoppedDir, agents.GroupStopped, state.AttnInactive)
	stopped.State = settings.StateStopped
	feed := runningFeed(
		agentInGroup("unrecorded", unrecordedDir, agents.GroupNeedsYou, state.AttnQuestionPending),
		workingAgent("recorded", recordedDir),
		stopped,
	)
	files := saved{
		records: []records.Record{recorded, claudeRecord("runs-no-more", sessionDir(t), 2*time.Hour)},
		launches: []records.Pending{{
			LaunchID: "launch-1",
			Harness:  harness.KindCodex,
			Dir:      launchDir,
			Place:    records.Place{Kind: records.PlaceWorktree, Repos: []string{"/src/api"}, Branch: "feat/tokens"},
			Name:     "tokens",
			Task:     records.Task{Tracker: "beads", ID: "lzu.11", Title: "Token migration"},
			Launch:   records.Launch{At: now.Add(-time.Minute)},
		}},
	}

	got := runStandup(t, feed, files)

	doc := decode(t, got)
	if got.exitCode != 0 || !*doc.OK || doc.TUI != "running" || got.stderr != "" {
		t.Fatalf("exit = %d, stderr = %q, stdout = %s\nwant ok with tui running", got.exitCode, got.stderr, got.stdout)
	}
	if order := handles(doc.Sessions); order != unrecordedDir+" claude-code:recorded "+launchDir {
		t.Fatalf("rows = %q, want the agent with no record, the recorded agent, then the launch", order)
	}
	assertCounts(t, got, 1, 1, 0, 0)

	unrecordedRow, recordedRow, launchRow := doc.Sessions[0], doc.Sessions[1], doc.Sessions[2]
	if unrecordedRow.SessionID != "unrecorded" || unrecordedRow.Dir != unrecordedDir || !unrecordedRow.DirExists ||
		unrecordedRow.Live == nil || unrecordedRow.Live.Group != "needs_you" || unrecordedRow.Live.Attention != "question" {
		t.Errorf("row of the agent with no record = %+v, want its session in its directory, live in needs_you", unrecordedRow)
	}
	if recordedRow.Purpose != "add the standup command" || recordedRow.Live == nil || recordedRow.Live.Group != "working" {
		t.Errorf("row of the recorded agent = %+v, want the purpose of its record, live in working", recordedRow)
	}

	wantTask := records.Task{Tracker: "beads", ID: "lzu.11", Title: "Token migration"}
	if launchRow.SessionID != "" || launchRow.Harness != harness.KindCodex || launchRow.Live != nil ||
		launchRow.Name != "tokens" || launchRow.Branch != "feat/tokens" || launchRow.Task == nil || *launchRow.Task != wantTask ||
		launchRow.Purpose != "Token migration" || launchRow.UpdatedAt != "2026-12-04T08:59:00Z" {
		t.Errorf("row of the launch = %+v, want the facts of the launch, no session and no live state", launchRow)
	}
}

func TestStandup_CountsTheAgentsOfEachGroupOfTheFeed(t *testing.T) {
	stopped := agentInGroup("stopped", sessionDir(t), agents.GroupStopped, state.AttnInactive)
	feed := runningFeed(
		agentInGroup("asks", sessionDir(t), agents.GroupNeedsYou, state.AttnPermissionPending),
		agentInGroup("finished-1", sessionDir(t), agents.GroupDone, state.AttnFinished),
		agentInGroup("finished-2", sessionDir(t), agents.GroupDone, state.AttnFinished),
		workingAgent("works-1", sessionDir(t)),
		workingAgent("works-2", sessionDir(t)),
		workingAgent("works-3", sessionDir(t)),
		agentInGroup("waits", sessionDir(t), agents.GroupIdle, state.AttnInactive),
		stopped,
	)

	got := runStandup(t, feed, saved{})

	assertCounts(t, got, 1, 3, 2, 1)
	if rows := decode(t, got).Sessions; len(rows) != 7 {
		t.Errorf("got %d rows, want the 7 agents that run", len(rows))
	}
}

func TestStandup_DescribesAnAgentWithNoRecordFromTheFeed(t *testing.T) {
	worktree := workingAgent("ses_1", sessionDir(t))
	worktree.Provider, worktree.Harness = "opencode", "opencode"
	worktree.Repo, worktree.Branch, worktree.Title = "/src/api", "feat/tokens", "Token migration"
	workspaceSession := workingAgent("ses_2", sessionDir(t))
	workspaceSession.Kind = agents.KindWorkspace
	workspaceSession.Workspace, workspaceSession.SessionName = "platform", "tokens"
	workspaceSession.Members = []string{"/src/api", "/src/web"}
	stray := workingAgent("ses_3", sessionDir(t))
	stray.Kind = agents.KindStray

	got := runStandup(t, runningFeed(worktree, workspaceSession, stray), saved{})

	rows := decode(t, got).Sessions
	if len(rows) != 3 {
		t.Fatalf("got %d rows, want 3: %s", len(rows), got.stdout)
	}

	inWorktree := rows[0]
	if inWorktree.Handle != worktree.Dir || inWorktree.Harness != "opencode" || inWorktree.Place != records.PlaceWorktree ||
		strings.Join(inWorktree.Repos, " ") != "/src/api" || inWorktree.Branch != "feat/tokens" ||
		inWorktree.Purpose != "Token migration" || inWorktree.PurposeSource != records.PurposeTitle {
		t.Errorf("worktree row = %+v, want the place and the title of the agent", inWorktree)
	}

	inWorkspace := rows[1]
	if inWorkspace.Place != records.PlaceWorkspace || strings.Join(inWorkspace.Repos, " ") != "/src/api /src/web" ||
		inWorkspace.Workspace != "platform" || inWorkspace.WorkspaceSession != "tokens" {
		t.Errorf("workspace row = %+v, want the workspace session of the agent", inWorkspace)
	}

	if rows[2].Place != records.PlaceOther || rows[2].Repos == nil || len(rows[2].Repos) != 0 {
		t.Errorf("stray row = %+v, want place other with an empty list of repos", rows[2])
	}
}

func TestStandup_AddsTheSessionsOfTheLastDayWithAll(t *testing.T) {
	liveDir := sessionDir(t)
	files := saved{records: []records.Record{
		claudeRecord("live", liveDir, 30*time.Hour),
		claudeRecord("this-morning", sessionDir(t), 2*time.Hour),
		claudeRecord("yesterday", sessionDir(t), 23*time.Hour),
		claudeRecord("last-week", sessionDir(t), 25*time.Hour),
	}}
	feed := runningFeed(workingAgent("live", liveDir))

	withoutAll := runStandup(t, feed, files)
	if rows := handles(decode(t, withoutAll).Sessions); rows != "claude-code:live" {
		t.Errorf("rows = %q, want only the agent that runs", rows)
	}

	withAll := runStandup(t, feed, files, "--all")
	if rows := handles(decode(t, withAll).Sessions); rows != "claude-code:live claude-code:this-morning claude-code:yesterday" {
		t.Errorf("rows with --all = %q, want the agent that runs, then the sessions of the last 24 hours", rows)
	}
	assertCounts(t, withAll, 0, 1, 0, 0)
}

func TestStandup_ListsEachSessionOneTimeWithAll(t *testing.T) {
	liveDir := sessionDir(t)
	files := saved{records: []records.Record{
		claudeRecord("live", liveDir, time.Hour),
		claudeRecord("this-morning", sessionDir(t), 2*time.Hour),
	}}

	got := runStandup(t, runningFeed(workingAgent("live", liveDir)), files, "--all")

	if rows := handles(decode(t, got).Sessions); rows != "claude-code:live claude-code:this-morning" {
		t.Errorf("rows = %q, want each session one time", rows)
	}
}

func TestStandup_AnswersFromTheFilesWhenTheFeedGivesNoList(t *testing.T) {
	files := saved{
		records: []records.Record{
			claudeRecord("this-morning", sessionDir(t), 2*time.Hour),
			claudeRecord("last-week", sessionDir(t), 25*time.Hour),
		},
		launches: []records.Pending{{LaunchID: "launch-1", Harness: harness.KindCodex, Dir: sessionDir(t)}},
	}

	for _, feedState := range []agentfeed.DialState{agentfeed.NotRunning, agentfeed.Unreachable} {
		t.Run(string(feedState), func(t *testing.T) {
			got := runStandup(t, fakeFeed{state: feedState}, files)

			doc := decode(t, got)
			if got.exitCode != 0 || !*doc.OK || doc.TUI != string(feedState) {
				t.Fatalf("exit = %d, stdout = %s\nwant ok with tui %s", got.exitCode, got.stdout, feedState)
			}
			if rows := handles(doc.Sessions); rows != "claude-code:this-morning" {
				t.Fatalf("rows = %q, want only the record of the last 24 hours", rows)
			}
			if doc.Sessions[0].Live != nil {
				t.Errorf("live = %+v, want null", doc.Sessions[0].Live)
			}
			assertCounts(t, got, 0, 0, 0, 0)
		})
	}
}

func TestStandup_GivesAnEmptyListWhenNothingRunsAndNoRecordExists(t *testing.T) {
	got := runStandup(t, runningFeed(), saved{})

	if got.exitCode != 0 || !strings.Contains(got.stdout, `"sessions":[]`) {
		t.Errorf("exit = %d, stdout = %s, want an empty sessions list", got.exitCode, got.stdout)
	}
	assertCounts(t, got, 0, 0, 0, 0)
}

func TestStandup_GivesNoMoreThanTheMostRowsOfACommand(t *testing.T) {
	recs := make([]records.Record, 0, records.MaxRows)
	for i := range records.MaxRows {
		recs = append(recs, claudeRecord(fmt.Sprintf("session-%03d", i), sessionDir(t), time.Duration(i)*time.Minute))
	}
	feed := runningFeed(workingAgent("no-record", sessionDir(t)))

	got := runStandup(t, feed, saved{records: recs}, "--all")

	if rows := decode(t, got).Sessions; len(rows) != records.MaxRows {
		t.Errorf("got %d rows, want %d", len(rows), records.MaxRows)
	}
}

func TestStandup_RefusesBadArgumentsAsAUsageError(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"word", []string{"today"}},
		{"flag that does not exist", []string{"--json"}},
		{"flag of another command", []string{"--limit", "2"}},
		{"help flag", []string{"--help"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := runStandup(t, runningFeed(), saved{}, tc.args...)

			doc := assertFailure(t, got, "bad_args", "usage", 2)
			if !strings.Contains(doc.Error.Hint, "cogitator standup [--all]") {
				t.Errorf("hint = %q, want the usage", doc.Error.Hint)
			}
		})
	}
}
