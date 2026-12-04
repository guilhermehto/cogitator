package control_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/guilhermehto/cogitator/internal/agentfeed"
	"github.com/guilhermehto/cogitator/internal/control"
	"github.com/guilhermehto/cogitator/internal/launch"
	"github.com/guilhermehto/cogitator/internal/settings"
	"github.com/guilhermehto/cogitator/internal/workspace"
)

var errStoreRefuses = errors.New("workspaces.json is read-only")

// recordingWorkspaces is a workspace store that lists existing and keeps
// each call that it gets. It refuses each new workspace when addErr is set,
// and the repository refusedRepo.
type recordingWorkspaces struct {
	existing    []workspace.Workspace
	loadErr     error
	addErr      error
	refusedRepo string

	mu    sync.Mutex
	calls []string
}

func (w *recordingWorkspaces) record(call string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls = append(w.calls, call)
}

func (w *recordingWorkspaces) received() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.calls)
}

func (w *recordingWorkspaces) LoadWorkspaces() ([]workspace.Workspace, error) {
	w.record("load")
	return w.existing, w.loadErr
}

func (w *recordingWorkspaces) AddWorkspace(name string) (workspace.Workspace, error) {
	w.record("add " + name)
	if w.addErr != nil {
		return workspace.Workspace{}, w.addErr
	}
	return workspace.Workspace{Name: name}, nil
}

func (w *recordingWorkspaces) AttachRepo(workspaceName, repoPath string) error {
	w.record("attach " + workspaceName + " " + repoPath)
	if repoPath == w.refusedRepo {
		return errStoreRefuses
	}
	return nil
}

func (w *recordingWorkspaces) AddSession(string, workspace.Session) error {
	return errors.New("a workspace create adds no session")
}

// workspaceTUI is a control service on a config and a workspace store.
type workspaceTUI struct {
	service     *control.Service
	republishes *int
}

func startWorkspaceTUI(cfg settings.Config, store launch.Workspaces) workspaceTUI {
	republishes := 0
	service := control.New(control.Options{Workspaces: control.WorkspaceOptions{
		Store:      store,
		LoadConfig: func() (settings.Config, error) { return cfg, nil },
		Republish:  func() { republishes++ },
	}})
	return workspaceTUI{service: service, republishes: &republishes}
}

func (app workspaceTUI) create(t *testing.T, name string, repos ...string) (control.WorkspaceCandidate, *agentfeed.OpError) {
	t.Helper()

	raw, err := json.Marshal(control.WorkspaceCreateArgs{Name: name, Repos: repos})
	if err != nil {
		t.Fatal(err)
	}
	return app.call(t, raw)
}

func (app workspaceTUI) call(t *testing.T, raw json.RawMessage) (control.WorkspaceCandidate, *agentfeed.OpError) {
	t.Helper()

	result, failed := app.service.Call(context.Background(), control.OpWorkspaceCreate, raw, "")
	if failed != nil {
		return control.WorkspaceCandidate{}, failed
	}

	created, isResult := result.(control.WorkspaceCreateResult)
	if !isResult {
		t.Fatalf("result = %T, want a WorkspaceCreateResult", result)
	}
	return created.Workspace, nil
}

func workspaceFailedState(t *testing.T, failed *agentfeed.OpError) control.WorkspaceFailedState {
	t.Helper()

	var state control.WorkspaceFailedState
	if err := json.Unmarshal(failed.State, &state); err != nil {
		t.Fatalf("state %q of the error is not a WorkspaceFailedState: %v", failed.State, err)
	}
	return state
}

func TestWorkspaceCreate_AddsTheWorkspaceWithTheRepositoriesThatTheWordsName(t *testing.T) {
	site := newPlaceSite(t)
	store := &recordingWorkspaces{}
	app := startWorkspaceTUI(site.cfg, store)

	created, failed := app.create(t, "frontend", "web", site.docs)
	if failed != nil {
		t.Fatalf("create: %v", failed)
	}

	want := control.WorkspaceCandidate{Name: "frontend", Repos: []string{site.web, site.docs}}
	if !reflect.DeepEqual(created, want) {
		t.Errorf("workspace = %+v, want %+v", created, want)
	}
	wantCalls := []string{"load", "add frontend", "attach frontend " + site.web, "attach frontend " + site.docs}
	if calls := store.received(); !slices.Equal(calls, wantCalls) {
		t.Errorf("store calls = %v, want %v", calls, wantCalls)
	}
	if *app.republishes != 1 {
		t.Errorf("republish calls = %d, want 1: the TUI must build its rows again", *app.republishes)
	}
}

func TestWorkspaceCreate_AttachesARepositoryThatTwoWordsNameOneTime(t *testing.T) {
	site := newPlaceSite(t)
	store := &recordingWorkspaces{}
	app := startWorkspaceTUI(site.cfg, store)

	created, failed := app.create(t, "frontend", "web", site.web)
	if failed != nil {
		t.Fatalf("create: %v", failed)
	}

	if !slices.Equal(created.Repos, []string{site.web}) {
		t.Errorf("repos = %v, want %s one time", created.Repos, site.web)
	}
	wantCalls := []string{"load", "add frontend", "attach frontend " + site.web}
	if calls := store.received(); !slices.Equal(calls, wantCalls) {
		t.Errorf("store calls = %v, want %v", calls, wantCalls)
	}
}

func TestWorkspaceCreate_RefusesARepositoryThatTheConfigDoesNotName(t *testing.T) {
	site := newPlaceSite(t)

	for _, word := range []string{"zzz", site.web + "-other"} {
		t.Run(word, func(t *testing.T) {
			store := &recordingWorkspaces{}
			app := startWorkspaceTUI(site.cfg, store)

			_, failed := app.create(t, "frontend", "web", word)

			assertError(t, failed, control.CodeUnknownRepo, agentfeed.ClassRefused)
			if len(failed.Candidates) != 0 {
				t.Errorf("candidates = %s, want none: the service offers no repository", failed.Candidates)
			}
			if calls := store.received(); len(calls) != 0 || *app.republishes != 0 {
				t.Errorf("store calls = %v, republish calls = %d, want none", calls, *app.republishes)
			}
		})
	}
}

func TestWorkspaceCreate_ReturnsTheRepositoriesOfAnAmbiguousBaseName(t *testing.T) {
	site := newPlaceSite(t)
	store := &recordingWorkspaces{}
	app := startWorkspaceTUI(site.cfg, store)

	_, failed := app.create(t, "backend", "api")

	assertError(t, failed, control.CodeAmbiguousRepo, agentfeed.ClassAmbiguous)
	if candidates := candidateNames(t, failed); !slices.Equal(candidates, []string{site.api, site.legacyAPI}) {
		t.Errorf("candidates = %v, want both repositories named api", candidates)
	}
	if calls := store.received(); len(calls) != 0 {
		t.Errorf("store calls = %v, want none", calls)
	}
}

func TestWorkspaceCreate_RefusesANameThatAWorkspaceHas(t *testing.T) {
	site := newPlaceSite(t)
	store := &recordingWorkspaces{existing: []workspace.Workspace{workspaceOf("frontend", site.web)}}
	app := startWorkspaceTUI(site.cfg, store)

	_, failed := app.create(t, "frontend", "web", "docs")

	assertError(t, failed, control.CodeWorkspaceExists, agentfeed.ClassRefused)
	if candidates := candidateNames(t, failed); !slices.Equal(candidates, []string{"frontend"}) {
		t.Errorf("candidates = %v, want the workspace frontend", candidates)
	}
	if calls := store.received(); !slices.Equal(calls, []string{"load"}) || *app.republishes != 0 {
		t.Errorf("store calls = %v, republish calls = %d, want one load and no change", calls, *app.republishes)
	}
}

func TestWorkspaceCreate_TellsWhatExistsWhenTheStoreRefusesAStep(t *testing.T) {
	site := newPlaceSite(t)

	cases := []struct {
		name            string
		store           *recordingWorkspaces
		wantState       control.WorkspaceFailedState
		wantRepublishes int
	}{
		{
			name:            "the second repository",
			store:           &recordingWorkspaces{refusedRepo: site.docs},
			wantState:       control.WorkspaceFailedState{Workspace: "frontend", Exists: true, Repos: []string{site.web}},
			wantRepublishes: 1,
		},
		{
			name:      "the workspace",
			store:     &recordingWorkspaces{addErr: errStoreRefuses},
			wantState: control.WorkspaceFailedState{Workspace: "frontend", Exists: false, Repos: []string{}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app := startWorkspaceTUI(site.cfg, tc.store)

			_, failed := app.create(t, "frontend", "web", "docs")

			assertError(t, failed, control.CodeCreateFailed, agentfeed.ClassFailed)
			if state := workspaceFailedState(t, failed); !reflect.DeepEqual(state, tc.wantState) {
				t.Errorf("state = %+v, want %+v", state, tc.wantState)
			}
			if *app.republishes != tc.wantRepublishes {
				t.Errorf("republish calls = %d, want %d", *app.republishes, tc.wantRepublishes)
			}
		})
	}
}

func TestWorkspaceCreate_RefusesArgumentsThatNameNoWorkspace(t *testing.T) {
	site := newPlaceSite(t)

	cases := []struct {
		name     string
		args     string
		wantCode string
	}{
		{name: "no name", args: `{"repos":["web"]}`, wantCode: control.CodeBadArgs},
		{name: "no repository", args: `{"name":"frontend","repos":[]}`, wantCode: control.CodeBadArgs},
		{name: "arguments that are no object", args: `["frontend"]`, wantCode: control.CodeBadArgs},
		{name: "a name that starts with a space", args: `{"name":" frontend","repos":["web"]}`, wantCode: control.CodeNameInvalid},
		{name: "a name with a line break", args: `{"name":"front\nend","repos":["web"]}`, wantCode: control.CodeNameInvalid},
		{name: "a name with no letter and no digit", args: `{"name":"///","repos":["web"]}`, wantCode: control.CodeNameInvalid},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := &recordingWorkspaces{}
			app := startWorkspaceTUI(site.cfg, store)

			_, failed := app.call(t, json.RawMessage(tc.args))

			assertError(t, failed, tc.wantCode, agentfeed.ClassUsage)
			if calls := store.received(); len(calls) != 0 {
				t.Errorf("store calls = %v, want none", calls)
			}
		})
	}
}

func TestWorkspaceCreate_FailsWhenTheTUICannotReadItsWorkspaces(t *testing.T) {
	site := newPlaceSite(t)
	unreadableConfig := control.Options{Workspaces: control.WorkspaceOptions{
		Store:      &recordingWorkspaces{},
		LoadConfig: func() (settings.Config, error) { return settings.Config{}, errors.New("config.json is corrupt") },
	}}

	cases := []struct {
		name string
		app  workspaceTUI
	}{
		{name: "no workspace store", app: startWorkspaceTUI(site.cfg, nil)},
		{name: "a config that cannot be read", app: workspaceTUI{service: control.New(unreadableConfig)}},
		{name: "workspaces that cannot be read", app: startWorkspaceTUI(site.cfg, &recordingWorkspaces{loadErr: errStoreRefuses})},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, failed := tc.app.create(t, "frontend", "web")

			assertError(t, failed, control.CodeInternal, agentfeed.ClassFailed)
		})
	}
}

func TestWorkspaceCreate_WaitsForTheWorkspaceLockOfTheTUI(t *testing.T) {
	site := newPlaceSite(t)
	store := &recordingWorkspaces{}
	app := startWorkspaceTUI(site.cfg, store)

	args, err := json.Marshal(control.WorkspaceCreateArgs{Name: "frontend", Repos: []string{"web"}})
	if err != nil {
		t.Fatal(err)
	}

	unlock := launch.LockWorkspaces()
	done := make(chan *agentfeed.OpError, 1)
	go func() {
		_, failed := app.service.Call(context.Background(), control.OpWorkspaceCreate, args, "")
		done <- failed
	}()

	select {
	case failed := <-done:
		unlock()
		t.Fatalf("the create returned %v while a key of the TUI held the workspace lock", failed)
	case <-time.After(50 * time.Millisecond):
	}
	if calls := store.received(); len(calls) != 0 {
		t.Errorf("store calls = %v while the lock was held, want none", calls)
	}

	unlock()
	if failed := <-done; failed != nil {
		t.Fatalf("create after the unlock: %v", failed)
	}
	if calls := store.received(); len(calls) != 3 {
		t.Errorf("store calls = %v, want the load, the workspace and its repository", calls)
	}
}
