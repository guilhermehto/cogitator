package ui

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/guilhermehto/cogitator/internal/agentfeed"
	"github.com/guilhermehto/cogitator/internal/agents"
	"github.com/guilhermehto/cogitator/internal/config"
	"github.com/guilhermehto/cogitator/internal/harness"
	"github.com/guilhermehto/cogitator/internal/mux"
	"github.com/guilhermehto/cogitator/internal/settings"
	"github.com/guilhermehto/cogitator/internal/state"
	"github.com/guilhermehto/cogitator/internal/workspace"
)

type recordingViewMarker struct {
	viewed []string
}

func (r *recordingViewMarker) MarkViewed(_ harness.Kind, _, sessionID string) {
	r.viewed = append(r.viewed, sessionID)
}

func feedTestModel(tmux *fakeMux, rows []settings.Row) model {
	m := makeTestModel(tmux, &fakeGitOps{}, &fakeHarnessOps{}, rows)
	m.cfg = config.Default()
	m.feed = &agentfeed.Holder{}

	return m
}

func worktreeRow(dir string, rowState settings.RowState, attn state.Attention) settings.Row {
	return settings.Row{
		Repo:         "/r/repo",
		Worktree:     dir,
		Branch:       "feat",
		Harness:      "opencode",
		Provider:     "opencode",
		SessionID:    "ses_1",
		State:        rowState,
		Attention:    attn,
		LastActivity: time.Now(),
	}
}

// liveViewsForRunningRows backs each running row with a live session view;
// agents only count as in flight when a live view exists for their dir.
func liveViewsForRunningRows(rows []settings.Row) []state.SessionView {
	var views []state.SessionView
	for _, row := range rows {
		if row.State != settings.StateRunning {
			continue
		}
		views = append(views, state.SessionView{
			SessionID: row.SessionID, Directory: row.Worktree, Source: state.SourceLive,
			Provider: harness.Kind(row.Provider), Attention: row.Attention, LastActivity: row.LastActivity,
		})
	}

	return views
}

// rebuildAgents feeds rows through the model; like a store snapshot, a row's
// live view replaces the earlier view of the same session.
func rebuildAgents(t *testing.T, m model, rows []settings.Row) model {
	t.Helper()

	fresh := liveViewsForRunningRows(rows)
	sessions := slices.DeleteFunc(slices.Clone(m.snap.Sessions), func(sv state.SessionView) bool {
		return slices.ContainsFunc(fresh, func(f state.SessionView) bool { return f.SessionID == sv.SessionID })
	})
	m.snap.Sessions = append(sessions, fresh...)
	updated, _ := m.Update(workspaceRowsMsg{rows: rows})

	return updated.(model)
}

func TestFeedGroupsFinishedWorktreeAgentAsDone(t *testing.T) {
	rows := []settings.Row{worktreeRow(t.TempDir(), settings.StateRunning, state.AttnFinished)}
	m := rebuildAgents(t, feedTestModel(&fakeMux{available: true}, nil), rows)

	if len(m.agents) != 1 || m.agents[0].Group != agents.GroupDone {
		t.Fatalf("agents = %+v, want one agent in Done", m.agents)
	}
}

// zellij has no badges, so nothing else re-reads its panes between session
// events.
func TestFocusTickPicksUpRenamedTabWithoutBadges(t *testing.T) {
	dir := t.TempDir()
	rows := []settings.Row{worktreeRow(dir, settings.StateRunning, state.AttnActive)}
	tabName := ""
	m := feedTestModel(&fakeMux{available: true}, nil)
	m.listPanes = func() ([]mux.Pane, error) {
		return []mux.Pane{{PaneID: "s:terminal_1", WindowID: "s:1", SessionID: "s", Cwd: dir, Command: "opencode", CogDir: dir, TabName: tabName}}, nil
	}
	m = rebuildAgents(t, m, rows)

	tabName = "LEX-456"
	updated, cmd := m.Update(focusTickMsg{})
	m = updated.(model)
	for _, msg := range runBatchWithTimeout(cmd) {
		if panes, ok := msg.(panesMsg); ok {
			updated, _ = m.Update(panes)
			m = updated.(model)
		}
	}

	if len(m.agents) != 1 || m.agents[0].Tab != "LEX-456" {
		t.Fatalf("agents = %+v, want the renamed tab LEX-456", m.agents)
	}
}

func TestFeedFocusSelectsRunningAgentWindowForClientAndClearsBadge(t *testing.T) {
	dir := t.TempDir()
	rows := []settings.Row{worktreeRow(dir, settings.StateRunning, state.AttnFinished)}
	tmux := &fakeMux{available: true, findWindowResult: "s:1", processAlive: true}
	marker := &recordingViewMarker{}
	m := feedTestModel(tmux, nil)
	m.viewMarker = marker
	m = rebuildAgents(t, m, rows)

	cmd := m.handleFeedAction(agentfeed.Action{Kind: agentfeed.ActionFocus, AgentID: m.agents[0].ID, Client: "/dev/ttys009"})
	updated, _ := m.Update(cmd())
	m = updated.(model)

	want := clientSelectCall{target: "s:1", client: "/dev/ttys009"}
	if len(tmux.clientSelectCalls) != 1 || tmux.clientSelectCalls[0] != want {
		t.Fatalf("client selects = %+v, want [%+v]", tmux.clientSelectCalls, want)
	}
	if len(marker.viewed) != 1 || marker.viewed[0] != "ses_1" {
		t.Fatalf("viewed = %v, want [ses_1]", marker.viewed)
	}
	if !m.hasSwitchRecord(dir) {
		t.Fatal("focus not recorded for MRU ordering")
	}
}

func TestFeedFocusResumesStoppedAgentInSessionModeForClient(t *testing.T) {
	rows := []settings.Row{worktreeRow(t.TempDir(), settings.StateStopped, state.AttnInactive)}
	tmux := &fakeMux{available: true, findWindowResult: "s:1", processAlive: false}
	m := feedTestModel(tmux, nil)
	m = rebuildAgents(t, m, rows)
	m.launchMode = mux.ModeSession

	cmd := m.handleFeedAction(agentfeed.Action{Kind: agentfeed.ActionFocus, AgentID: m.agents[0].ID, Client: "/dev/ttys009"})
	cmd()

	if len(tmux.relaunchCalls) != 1 {
		t.Fatalf("relaunch calls = %d, want 1", len(tmux.relaunchCalls))
	}
	want := clientSelectCall{target: "s:1", session: true, client: "/dev/ttys009"}
	if len(tmux.clientSelectCalls) != 1 || tmux.clientSelectCalls[0] != want {
		t.Fatalf("client selects = %+v, want [%+v]", tmux.clientSelectCalls, want)
	}
}

func TestFeedFocusSelectsStrayPaneForClient(t *testing.T) {
	dir := t.TempDir()
	tmux := &fakeMux{available: true}
	m := feedTestModel(tmux, nil)
	m.snap = state.Snapshot{Sessions: []state.SessionView{{
		Source: state.SourceLive, Directory: dir, SessionID: "ses_stray", LastActivity: time.Now(),
	}}}
	m.panes = []mux.Pane{{PaneID: "%7", WindowID: "@1", SessionID: "$1", Cwd: dir}}
	m.refreshAgents()

	if len(m.agents) != 1 || m.agents[0].Kind != agents.KindStray {
		t.Fatalf("agents = %+v, want one stray", m.agents)
	}

	cmd := m.handleFeedAction(agentfeed.Action{Kind: agentfeed.ActionFocus, AgentID: m.agents[0].ID, Client: "/dev/ttys009"})
	cmd()

	want := clientSelectCall{paneID: "%7", client: "/dev/ttys009"}
	if len(tmux.clientSelectCalls) != 1 || tmux.clientSelectCalls[0] != want {
		t.Fatalf("client selects = %+v, want [%+v]", tmux.clientSelectCalls, want)
	}
}

func TestFeedSeenMarksAgentViewed(t *testing.T) {
	rows := []settings.Row{worktreeRow(t.TempDir(), settings.StateRunning, state.AttnFinished)}
	marker := &recordingViewMarker{}
	m := feedTestModel(&fakeMux{available: true}, nil)
	m.viewMarker = marker
	m = rebuildAgents(t, m, rows)

	m.handleFeedAction(agentfeed.Action{Kind: agentfeed.ActionSeen, AgentID: m.agents[0].ID})

	if len(marker.viewed) != 1 || marker.viewed[0] != "ses_1" {
		t.Fatalf("viewed = %v, want [ses_1]", marker.viewed)
	}
}

func TestFeedJumpFailureIsShownOnRequestingClient(t *testing.T) {
	tmux := &fakeMux{available: true}
	m := feedTestModel(tmux, nil)

	updated, cmd := m.Update(launchResultMsg{dir: "/r/a", client: "/dev/ttys009", err: errors.New("boom")})
	m = updated.(model)
	cmd()

	if len(tmux.displayMessageCalls) != 1 || tmux.displayMessageCalls[0].client != "/dev/ttys009" {
		t.Fatalf("display messages = %+v, want one for /dev/ttys009", tmux.displayMessageCalls)
	}
	if m.tmuxHint == "" {
		t.Fatal("tmuxHint not set")
	}
}

// jumpAction is a jump action of the client /dev/ttys009 and the channel that
// gets its result.
func jumpAction(target agentfeed.Target) (agentfeed.Action, <-chan agentfeed.ActionResult) {
	reply := make(chan agentfeed.ActionResult, 1)
	action := agentfeed.Action{Kind: agentfeed.ActionJump, Client: "/dev/ttys009", Target: target, Reply: reply}

	return action, reply
}

// jumpTestModel launches with the argv of the real harnesses.
func jumpTestModel(tmux *fakeMux) model {
	m := feedTestModel(tmux, nil)
	m.harnOp = realHarnessOps{}
	m.launchMode = mux.ModeWindow

	return m
}

func TestFeedJumpResumesTheSessionWithTheResumeArgvOfItsHarness(t *testing.T) {
	tests := []struct {
		harness string
		argv    []string
	}{
		{"claude-code", []string{"claude", "--resume", "ses_S"}},
		{"codex", []string{"codex", "resume", "ses_S"}},
	}

	for _, tt := range tests {
		t.Run(tt.harness, func(t *testing.T) {
			dir := canonicalTempDir(t)
			tmux := &fakeMux{available: true, findWindowErr: mux.ErrWindowNotFound, ensureWindowResult: "s:9"}
			marker := &recordingViewMarker{}
			m := jumpTestModel(tmux)
			m.viewMarker = marker
			action, reply := jumpAction(agentfeed.Target{Dir: dir, Name: "LEX-123", Harness: tt.harness, SessionID: "ses_S"})

			cmd := m.handleFeedAction(action)
			updated, _ := m.Update(cmd())
			m = updated.(model)

			wantLaunch := ensureWindowCall{dir: dir, name: "LEX-123", argv: tt.argv, mode: mux.ModeWindow}
			if len(tmux.ensureWindowCalls) != 1 || !reflect.DeepEqual(tmux.ensureWindowCalls[0], wantLaunch) {
				t.Fatalf("window launches = %+v, want [%+v]", tmux.ensureWindowCalls, wantLaunch)
			}
			wantSelect := clientSelectCall{target: "s:9", client: "/dev/ttys009"}
			if len(tmux.clientSelectCalls) != 1 || tmux.clientSelectCalls[0] != wantSelect {
				t.Fatalf("client selects = %+v, want [%+v]", tmux.clientSelectCalls, wantSelect)
			}
			if result := <-reply; !result.Launched || result.Err != nil {
				t.Fatalf("reply = %+v, want a launch with no error", result)
			}
			if len(marker.viewed) != 1 || marker.viewed[0] != "ses_S" {
				t.Fatalf("viewed = %v, want [ses_S]", marker.viewed)
			}
			if !m.hasSwitchRecord(dir) {
				t.Fatal("jump not recorded for MRU ordering")
			}
		})
	}
}

func TestFeedJumpResumesASessionBelowAManagedPlaceInTheWindowOfThePlace(t *testing.T) {
	place := canonicalTempDir(t)
	subdir := filepath.Join(place, "services", "api")
	if err := os.MkdirAll(subdir, 0o755); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		harness string
		argv    []string
	}{
		{"claude-code", []string{"claude", "--resume", "ses_S"}},
		{"codex", []string{"codex", "resume", "ses_S", "-C", subdir}},
	}

	for _, tt := range tests {
		t.Run(tt.harness, func(t *testing.T) {
			tmux := &fakeMux{available: true, findWindowResult: "s:1", processAlive: false}
			m := rebuildAgents(t, jumpTestModel(tmux), []settings.Row{worktreeRow(place, settings.StateStopped, state.AttnInactive)})
			action, reply := jumpAction(agentfeed.Target{Dir: subdir, Name: "api", Harness: tt.harness, SessionID: "ses_S"})

			m.handleFeedAction(action)()

			if !slices.Equal(tmux.findWindowCalls, []string{place}) {
				t.Fatalf("window lookups = %v, want [%s]", tmux.findWindowCalls, place)
			}
			wantRelaunch := relaunchCall{target: "s:1", argv: tt.argv}
			if len(tmux.relaunchCalls) != 1 || !reflect.DeepEqual(tmux.relaunchCalls[0], wantRelaunch) {
				t.Fatalf("relaunches = %+v, want [%+v]", tmux.relaunchCalls, wantRelaunch)
			}
			if result := <-reply; !result.Launched || result.Err != nil {
				t.Fatalf("reply = %+v, want a launch with no error", result)
			}
		})
	}
}

func TestFeedJumpResumesACodexSessionOfAManagedPlaceWithNoSessionDirectory(t *testing.T) {
	place := canonicalTempDir(t)
	tmux := &fakeMux{available: true, findWindowResult: "s:1", processAlive: false}
	m := rebuildAgents(t, jumpTestModel(tmux), []settings.Row{worktreeRow(place, settings.StateStopped, state.AttnInactive)})
	action, _ := jumpAction(agentfeed.Target{Dir: place, Name: "feat", Harness: "codex", SessionID: "ses_S"})

	m.handleFeedAction(action)()

	wantRelaunch := relaunchCall{target: "s:1", argv: []string{"codex", "resume", "ses_S"}}
	if len(tmux.relaunchCalls) != 1 || !reflect.DeepEqual(tmux.relaunchCalls[0], wantRelaunch) {
		t.Fatalf("relaunches = %+v, want [%+v]", tmux.relaunchCalls, wantRelaunch)
	}
}

func TestFeedJumpSelectsAWindowThatStillRunsAProcess(t *testing.T) {
	tmux := &fakeMux{available: true, findWindowResult: "s:1", processAlive: true}
	m := jumpTestModel(tmux)
	action, reply := jumpAction(agentfeed.Target{Dir: canonicalTempDir(t), Name: "LEX-123", Harness: "claude-code", SessionID: "ses_S"})

	m.handleFeedAction(action)()

	if len(tmux.relaunchCalls) != 0 || len(tmux.ensureWindowCalls) != 0 {
		t.Fatalf("relaunches = %+v, window launches = %+v, want none", tmux.relaunchCalls, tmux.ensureWindowCalls)
	}
	if result := <-reply; result.Launched || result.Err != nil {
		t.Fatalf("reply = %+v, want a select with no launch and no error", result)
	}
}

func TestFeedJumpSendsALaunchFailureToTheReply(t *testing.T) {
	tmux := &fakeMux{available: false}
	m := jumpTestModel(tmux)
	action, reply := jumpAction(agentfeed.Target{Dir: canonicalTempDir(t), Name: "LEX-123", Harness: "claude-code", SessionID: "ses_S"})

	msg := m.handleFeedAction(action)()

	if result := <-reply; !errors.Is(result.Err, mux.ErrNotAvailable) {
		t.Fatalf("reply = %+v, want the error %v", result, mux.ErrNotAvailable)
	}
	if launched, ok := msg.(launchResultMsg); !ok || launched.client != "/dev/ttys009" || launched.err == nil {
		t.Fatalf("message = %+v, want the failed launch for /dev/ttys009", msg)
	}
}

func TestOverseerFocusStartsClaudeCodeWithNoEditTools(t *testing.T) {
	tests := []struct {
		name  string
		entry settings.RosterEntry
		argv  []string
	}{
		{
			name: "new session",
			argv: []string{"claude", "--tools", "Bash,Read,Glob,Grep,Skill"},
		},
		{
			name:  "resumed session",
			entry: settings.RosterEntry{Harness: "claude-code", Provider: "claude-code", SessionID: "ses_S"},
			argv:  []string{"claude", "--resume", "ses_S", "--tools", "Bash,Read,Glob,Grep,Skill"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmux := &fakeMux{available: true, findWindowErr: mux.ErrWindowNotFound, ensureWindowResult: "s:9"}
			m, folder := overseerTestModel(t, tmux, tt.entry)
			m.harnOp = realHarnessOps{}
			m.launchMode = mux.ModeWindow

			m.handleFeedAction(agentfeed.Action{Kind: agentfeed.ActionFocus, AgentID: folder, Client: "/dev/ttys009"})()

			wantLaunch := ensureWindowCall{dir: folder, name: "overseer", argv: tt.argv, mode: mux.ModeWindow}
			if len(tmux.ensureWindowCalls) != 1 || !reflect.DeepEqual(tmux.ensureWindowCalls[0], wantLaunch) {
				t.Fatalf("window launches = %+v, want [%+v]", tmux.ensureWindowCalls, wantLaunch)
			}
		})
	}
}

func TestLaunchOfAManagedPlaceKeepsTheToolsOfClaudeCode(t *testing.T) {
	row := worktreeRow("/r/repo-feat", settings.StateStopped, state.AttnInactive)
	row.Harness, row.Provider = "claude-code", "claude-code"
	session := workspace.SessionStatus{
		Session:   workspace.Session{Name: "feat", Dir: "/ws/feat", Harness: "claude-code"},
		SessionID: "ses_1",
	}

	targets := map[string]launchTarget{
		"worktree row":      rowLaunchTarget(row),
		"workspace session": wsSessionLaunchTarget("ws", session),
	}

	for name, target := range targets {
		t.Run(name, func(t *testing.T) {
			argv, _ := launchArgv(target, realHarnessOps{}, "")

			if want := []string{"claude", "--resume", "ses_1"}; !slices.Equal(argv, want) {
				t.Fatalf("argv = %q, want %q", argv, want)
			}
		})
	}
}

func TestFeedBindFailureIsNonFatal(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	missingDir := filepath.Join(t.TempDir(), "missing", "feed.sock")

	holder, actions, stop := startAgentFeed(context.Background(), missingDir, nil, logger)
	defer stop()

	if holder != nil || actions != nil {
		t.Fatalf("holder = %v, actions = %v, want nil on bind failure", holder, actions)
	}
}

// queueingOps answers each write operation with its name, and sends it as an
// action to the queue of its feed.
type queueingOps struct {
	actions chan<- agentfeed.Action
}

func (ops queueingOps) Call(_ context.Context, op string, _ json.RawMessage, _ string) (any, *agentfeed.OpError) {
	ops.actions <- agentfeed.Action{Kind: agentfeed.ActionSeen, AgentID: op}

	return op, nil
}

func TestFeedAnswersAWriteOperationWithItsOps(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	// A short directory keeps the socket path under the sun_path limit.
	sockDir, err := os.MkdirTemp("", "feed")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "feed.sock")

	buildOps := func(_ *agentfeed.Holder, actions chan<- agentfeed.Action) agentfeed.Ops {
		return queueingOps{actions: actions}
	}
	holder, actions, stop := startAgentFeed(context.Background(), sockPath, buildOps, logger)
	defer stop()
	if holder == nil {
		t.Fatal("the feed did not start")
	}

	reply, err := agentfeed.NewClientAt(sockPath).Do(context.Background(), "relay", nil, time.Second)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}

	if string(reply) != `"relay"` {
		t.Errorf("reply = %s, want the name of the operation", reply)
	}
	if action := <-actions; action.AgentID != "relay" {
		t.Errorf("action = %+v, want the one that the operation sent", action)
	}
}
