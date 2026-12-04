package ui

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/guilhermehto/cogitator/internal/harness"
	"github.com/guilhermehto/cogitator/internal/pathnorm"
	"github.com/guilhermehto/cogitator/internal/provider"
	"github.com/guilhermehto/cogitator/internal/records"
	"github.com/guilhermehto/cogitator/internal/settings"
	"github.com/guilhermehto/cogitator/internal/workspace"
)

const (
	placeRepo   = "/r/repo"
	placeBranch = "feat/places"
	placeDir    = "/w/repo/feat-places"
)

func placeRow(repo, dir, branch string) settings.Row {
	return settings.Row{Repo: repo, Worktree: dir, Branch: branch, State: settings.StateStopped}
}

func holderWithRows(rows ...settings.Row) *placeHolder {
	holder := &placeHolder{}
	holder.Set(rows, nil)

	return holder
}

func wantPlace(t *testing.T, holder *placeHolder, dir string, want records.Place) {
	t.Helper()

	got, known := holder.Resolve(dir)
	if !known {
		t.Fatalf("Resolve(%q) reported an unknown dir, want %+v", dir, want)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Resolve(%q) = %+v, want %+v", dir, got, want)
	}
}

func wantUnknown(t *testing.T, holder *placeHolder, dir string) {
	t.Helper()

	if got, known := holder.Resolve(dir); known {
		t.Errorf("Resolve(%q) = %+v, want an unknown dir", dir, got)
	}
}

func TestPlaceHolderResolvesWorktreeRowAndDirsBelowIt(t *testing.T) {
	holder := holderWithRows(placeRow(placeRepo, placeDir, placeBranch))
	want := records.Place{Kind: records.PlaceWorktree, Repos: []string{placeRepo}, Branch: placeBranch}

	wantPlace(t, holder, placeDir, want)
	wantPlace(t, holder, filepath.Join(placeDir, "sub"), want)
}

func TestPlaceHolderReportsUnknownDirs(t *testing.T) {
	holder := holderWithRows(placeRow(placeRepo, placeDir, placeBranch))

	wantUnknown(t, holder, "/somewhere/else")
	wantUnknown(t, holder, filepath.Dir(placeDir))
	wantUnknown(t, holder, placeDir+"-sibling")
}

func TestPlaceHolderKnowsNoDirBeforeTheFirstSet(t *testing.T) {
	wantUnknown(t, &placeHolder{}, placeDir)
}

func TestPlaceHolderResolvesToTheDeepestPlace(t *testing.T) {
	nestedDir := filepath.Join(placeRepo, ".worktrees", "nested")
	holder := holderWithRows(
		placeRow(placeRepo, placeRepo, "main"),
		placeRow(placeRepo, nestedDir, placeBranch),
	)

	wantPlace(t, holder, filepath.Join(nestedDir, "sub"),
		records.Place{Kind: records.PlaceWorktree, Repos: []string{placeRepo}, Branch: placeBranch})
	wantPlace(t, holder, filepath.Join(placeRepo, "sub"),
		records.Place{Kind: records.PlaceWorktree, Repos: []string{placeRepo}, Branch: "main"})
}

func TestPlaceHolderResolvesWorkspaceSessionAndItsMemberWorktrees(t *testing.T) {
	sessionDir := "/ws/platform/login"
	session := workspace.Session{
		Name:   "login",
		Dir:    sessionDir,
		Branch: "feat/login",
		Members: []workspace.SessionMember{
			{RepoPath: "/r/api", WorktreePath: sessionDir + "/api"},
			{RepoPath: "/r/web", WorktreePath: sessionDir + "/web"},
		},
	}
	holder := &placeHolder{}
	holder.Set(nil, []workspace.WorkspaceStatus{{
		Workspace: workspace.Workspace{Name: "platform", Sessions: []workspace.Session{session}},
		Sessions:  []workspace.SessionStatus{{Session: session, State: settings.StateStopped}},
	}})
	want := records.Place{
		Kind:             records.PlaceWorkspace,
		Repos:            []string{"/r/api", "/r/web"},
		Branch:           "feat/login",
		Workspace:        "platform",
		WorkspaceSession: "login",
	}

	wantPlace(t, holder, sessionDir, want)
	wantPlace(t, holder, sessionDir+"/api", want)
}

func TestPlaceHolderResolvesRowWithNoRepoToOther(t *testing.T) {
	holder := holderWithRows(placeRow("", placeDir, placeBranch))

	wantPlace(t, holder, placeDir, records.Place{Kind: records.PlaceOther, Branch: placeBranch})
}

func TestPlaceHolderLeavesOutPlacesStillInCreation(t *testing.T) {
	creating := placeRow(placeRepo, placeDir, placeBranch)
	creating.State = settings.StateCreating
	holder := &placeHolder{}
	holder.Set([]settings.Row{creating}, []workspace.WorkspaceStatus{
		makeWsStatus("platform", makeSessionStatus("login", "creating login", settings.StateCreating)),
	})

	wantUnknown(t, holder, placeDir)
	wantUnknown(t, holder, "")
}

func TestPlaceHolderForgetsRowsThatALaterSetLeavesOut(t *testing.T) {
	holder := holderWithRows(placeRow(placeRepo, placeDir, placeBranch))

	holder.Set(nil, nil)

	wantUnknown(t, holder, placeDir)
}

func TestUpdatePublishesWorktreeRowsAndWorkspaceSessionsAsPlaces(t *testing.T) {
	sessionDir := "/ws/platform/login"
	sessionStatus := makeSessionStatus("login", "feat/login", settings.StateStopped, "/r/api")
	sessionStatus.Session.Dir = sessionDir
	m := makeTestModel(&fakeMux{available: true}, &fakeGitOps{}, &fakeHarnessOps{}, nil)
	m.places = &placeHolder{}

	updated, _ := m.Update(workspaceRowsMsg{rows: []settings.Row{placeRow(placeRepo, placeDir, placeBranch)}})
	updated, _ = updated.(model).Update(wsStatusMsg{statuses: []workspace.WorkspaceStatus{makeWsStatus("platform", sessionStatus)}})

	holder := updated.(model).places
	wantPlace(t, holder, placeDir,
		records.Place{Kind: records.PlaceWorktree, Repos: []string{placeRepo}, Branch: placeBranch})
	wantPlace(t, holder, sessionDir, records.Place{
		Kind:             records.PlaceWorkspace,
		Repos:            []string{"/r/api"},
		Branch:           "feat/login",
		Workspace:        "platform",
		WorkspaceSession: "login",
	})
}

type fakeTurnSource struct {
	sink provider.TurnSink
}

func (f *fakeTurnSource) SetTurnSink(sink provider.TurnSink) {
	f.sink = sink
}

// recordsFixture is a record store that runs on temporary state and data
// directories, wired to a fake provider as RunTUI wires the hook providers.
type recordsFixture struct {
	store       *records.Store
	places      *placeHolder
	source      *fakeTurnSource
	logs        *bytes.Buffer
	recordsDir  string
	overseerDir string
}

func startRecordsFixture(t *testing.T) recordsFixture {
	t.Helper()

	stateHome := t.TempDir()
	t.Setenv("XDG_STATE_HOME", stateHome)
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	overseerDir, err := settings.OverseerDir()
	if err != nil {
		t.Fatalf("OverseerDir: %v", err)
	}
	if err := os.MkdirAll(overseerDir, 0o700); err != nil {
		t.Fatalf("create overseer dir: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	logs := &bytes.Buffer{}
	logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))

	store, places := startRecords(ctx, logger)
	if store == nil || places == nil {
		t.Fatalf("startRecords returned no store; logs: %s", logs)
	}

	source := &fakeTurnSource{}
	recordTurnsOf(source, turnTeeOf(store))
	if source.sink == nil {
		t.Fatal("recordTurnsOf did not give the provider a turn sink")
	}

	return recordsFixture{
		store:       store,
		places:      places,
		source:      source,
		logs:        logs,
		recordsDir:  filepath.Join(stateHome, "cogitator", "records"),
		overseerDir: overseerDir,
	}
}

// send delivers event as a hook provider does and waits until the writer has
// handled it.
func (f recordsFixture) send(t *testing.T, event provider.TurnEvent) {
	t.Helper()

	f.source.sink.Turn(event)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := f.store.Flush(ctx); err != nil {
		t.Fatalf("Flush: %v", err)
	}
}

func (f recordsFixture) recordFile(event provider.TurnEvent) string {
	return filepath.Join(f.recordsDir, string(event.Harness), event.SessionID+".json")
}

func canonicalTempDir(t *testing.T) string {
	t.Helper()

	dir, err := pathnorm.Canonical(t.TempDir())
	if err != nil {
		t.Fatalf("Canonical: %v", err)
	}

	return dir
}

func promptEvent(dir, source string) provider.TurnEvent {
	return provider.TurnEvent{
		Harness:        harness.KindClaudeCode,
		SessionID:      "5f0c9d2e-session",
		Dir:            dir,
		TranscriptPath: "/transcripts/5f0c9d2e-session.jsonl",
		Source:         source,
		Text:           "MARKER-PROMPT-123",
		Kind:           provider.TurnPrompt,
		At:             time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC),
	}
}

func TestRecordStoreWritesPromptOfInteractiveSessionAndKeepsItOutOfLogs(t *testing.T) {
	fixture := startRecordsFixture(t)
	event := promptEvent(canonicalTempDir(t), "cli")

	fixture.send(t, event)

	recordJSON, err := os.ReadFile(fixture.recordFile(event))
	if err != nil {
		t.Fatalf("read record file: %v", err)
	}
	if !strings.Contains(string(recordJSON), event.Text) {
		t.Errorf("record file (%d bytes) does not hold the prompt", len(recordJSON))
	}
	if strings.Contains(fixture.logs.String(), event.Text) {
		t.Error("log output holds the prompt text")
	}
}

func TestRecordStoreGivesRecordThePlaceOfItsDirectory(t *testing.T) {
	fixture := startRecordsFixture(t)
	worktree := canonicalTempDir(t)
	fixture.places.Set([]settings.Row{placeRow(placeRepo, worktree, placeBranch)}, nil)
	event := promptEvent(filepath.Join(worktree, "sub"), "cli")
	if err := os.Mkdir(event.Dir, 0o700); err != nil {
		t.Fatalf("create session dir: %v", err)
	}

	fixture.send(t, event)

	rec, found, err := fixture.store.Get(event.Harness, event.SessionID)
	if err != nil || !found {
		t.Fatalf("Get = found %v, err %v; want the record", found, err)
	}
	want := records.Place{Kind: records.PlaceWorktree, Repos: []string{placeRepo}, Branch: placeBranch}
	if !reflect.DeepEqual(rec.Place, want) {
		t.Errorf("record place = %+v, want %+v", rec.Place, want)
	}
}

func TestRecordStoreWritesNoFileForExcludedSessions(t *testing.T) {
	tests := []struct {
		name   string
		source string
		// dirIn returns the session directory.
		dirIn func(t *testing.T, fixture recordsFixture) string
	}{
		{name: "subagent", source: records.SourceSubagent, dirIn: sessionDirOutsideOverseer},
		{name: "headless run", source: "sdk-cli", dirIn: sessionDirOutsideOverseer},
		{name: "unknown class", source: "", dirIn: sessionDirOutsideOverseer},
		{name: "session in the overseer folder", source: "cli", dirIn: sessionDirInOverseer},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fixture := startRecordsFixture(t)
			event := promptEvent(tc.dirIn(t, fixture), tc.source)

			fixture.send(t, event)

			if _, err := os.Stat(fixture.recordFile(event)); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("record file exists for an excluded session (stat err: %v)", err)
			}
			if strings.Contains(fixture.logs.String(), event.Text) {
				t.Error("log output holds the prompt text")
			}
		})
	}
}

func sessionDirOutsideOverseer(t *testing.T, _ recordsFixture) string {
	return canonicalTempDir(t)
}

func sessionDirInOverseer(_ *testing.T, fixture recordsFixture) string {
	return fixture.overseerDir
}

func TestRecordTurnsOfLeavesProviderAloneWhenNoStoreRuns(t *testing.T) {
	source := &fakeTurnSource{}

	recordTurnsOf(source, turnTeeOf(nil))

	if source.sink != nil {
		t.Errorf("provider got sink %v, want none: a nil store must not become a sink", source.sink)
	}
}
