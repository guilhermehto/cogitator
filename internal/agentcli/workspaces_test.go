package agentcli_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"

	"github.com/guilhermehto/cogitator/internal/agentcli"
	"github.com/guilhermehto/cogitator/internal/agentfeed"
	"github.com/guilhermehto/cogitator/internal/control"
	"github.com/guilhermehto/cogitator/internal/settings"
	"github.com/guilhermehto/cogitator/internal/workspace"
)

// workspaceStore is the workspace store of a TUI. It lists existing, keeps
// each change that it gets, and refuses the repository refusedRepo.
type workspaceStore struct {
	existing    []workspace.Workspace
	refusedRepo string

	mu      sync.Mutex
	changes []string
}

func (s *workspaceStore) record(change string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.changes = append(s.changes, change)
}

func (s *workspaceStore) received() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.changes)
}

func (s *workspaceStore) LoadWorkspaces() ([]workspace.Workspace, error) {
	return s.existing, nil
}

func (s *workspaceStore) AddWorkspace(name string) (workspace.Workspace, error) {
	s.record("add " + name)
	return workspace.Workspace{Name: name}, nil
}

func (s *workspaceStore) AttachRepo(workspaceName, repoPath string) error {
	s.record("attach " + workspaceName + " " + repoPath)
	if repoPath == s.refusedRepo {
		return errors.New("workspaces.json is read-only")
	}
	return nil
}

func (s *workspaceStore) AddSession(string, workspace.Session) error {
	return errors.New("a workspace create adds no session")
}

// repoSite holds the repositories of a cogitator config: a and b below r,
// and a second repository with the base name a.
type repoSite struct {
	root, a, b, otherA string
}

func newRepoSite(t *testing.T) repoSite {
	t.Helper()

	root := sessionDir(t)
	site := repoSite{
		root:   root,
		a:      filepath.Join(root, "r", "a"),
		b:      filepath.Join(root, "r", "b"),
		otherA: filepath.Join(root, "legacy", "a"),
	}
	for _, repo := range []string{site.a, site.b, site.otherA} {
		if err := os.MkdirAll(repo, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return site
}

// runWorkspaces runs `cogitator workspaces <args>` against a TUI whose
// config names repos and whose workspaces are in store.
func runWorkspaces(t *testing.T, repos []string, store *workspaceStore, args ...string) outcome {
	t.Helper()

	var cfg settings.Config
	for _, repo := range repos {
		cfg.Repos = append(cfg.Repos, settings.RepoConfig{Path: repo})
	}

	service := control.New(control.Options{Workspaces: control.WorkspaceOptions{
		Store:      store,
		LoadConfig: func() (settings.Config, error) { return cfg, nil },
	}})
	return runCommand(t, agentcli.CLI.Workspaces, serveFeed(t, service), saved{}, args...)
}

func createdWorkspace(t *testing.T, got outcome) control.WorkspaceCandidate {
	t.Helper()

	var doc struct {
		OK        bool                       `json:"ok"`
		TUI       string                     `json:"tui"`
		Workspace control.WorkspaceCandidate `json:"workspace"`
	}
	if err := json.Unmarshal([]byte(got.stdout), &doc); err != nil {
		t.Fatalf("stdout is not a JSON document: %v\n%s", err, got.stdout)
	}
	if got.exitCode != 0 || got.stderr != "" || !doc.OK || doc.TUI != "running" {
		t.Fatalf("exit = %d, stderr = %q, stdout = %s, want ok from the running TUI", got.exitCode, got.stderr, got.stdout)
	}
	return doc.Workspace
}

func TestWorkspacesCreate_CreatesTheWorkspaceInTheTUIAndPrintsIt(t *testing.T) {
	site := newRepoSite(t)
	store := &workspaceStore{}

	got := runWorkspaces(t, []string{site.a, site.b}, store, "create", "--name", "w", "--repo", "a", "--repo", site.b)

	want := control.WorkspaceCandidate{Name: "w", Repos: []string{site.a, site.b}}
	if created := createdWorkspace(t, got); !reflect.DeepEqual(created, want) {
		t.Errorf("workspace = %+v, want %+v", created, want)
	}
	wantChanges := []string{"add w", "attach w " + site.a, "attach w " + site.b}
	if changes := store.received(); !slices.Equal(changes, wantChanges) {
		t.Errorf("store changes = %v, want %v", changes, wantChanges)
	}
}

func TestWorkspacesCreate_MakesARelativeRepositoryPathAbsolute(t *testing.T) {
	site := newRepoSite(t)
	store := &workspaceStore{}
	t.Chdir(filepath.Join(site.root, "r"))

	got := runWorkspaces(t, []string{site.a, site.b}, store, "create", "--name", "w", "--repo", "./b")

	if created := createdWorkspace(t, got); !slices.Equal(created.Repos, []string{site.b}) {
		t.Errorf("repos = %v, want %s: the TUI has another working directory", created.Repos, site.b)
	}
}

func TestWorkspacesCreate_RefusesARepositoryThatTheConfigDoesNotName(t *testing.T) {
	site := newRepoSite(t)
	store := &workspaceStore{}

	got := runWorkspaces(t, []string{site.a, site.b}, store, "create", "--name", "w", "--repo", "a", "--repo", "zzz")

	doc := assertFailure(t, got, "unknown_repo", "refused", 6)
	if len(doc.Error.Candidates) != 0 {
		t.Errorf("stdout = %s, want no candidates", got.stdout)
	}
	if changes := store.received(); len(changes) != 0 {
		t.Errorf("store changes = %v, want none", changes)
	}
}

func TestWorkspacesCreate_GivesTheRepositoriesOfAnAmbiguousBaseName(t *testing.T) {
	site := newRepoSite(t)
	store := &workspaceStore{}

	got := runWorkspaces(t, []string{site.a, site.b, site.otherA}, store, "create", "--name", "w", "--repo", "a", "--repo", "b")

	assertFailure(t, got, "ambiguous_repo", "ambiguous", 5)

	var doc struct {
		Error struct {
			Candidates []control.RepoCandidate `json:"candidates"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(got.stdout), &doc); err != nil {
		t.Fatal(err)
	}
	want := []control.RepoCandidate{{Repo: site.a}, {Repo: site.otherA}}
	if !slices.Equal(doc.Error.Candidates, want) {
		t.Errorf("candidates = %v, want %v", doc.Error.Candidates, want)
	}
	if changes := store.received(); len(changes) != 0 {
		t.Errorf("store changes = %v, want none", changes)
	}
}

func TestWorkspacesCreate_RefusesANameThatAWorkspaceHas(t *testing.T) {
	site := newRepoSite(t)
	store := &workspaceStore{existing: []workspace.Workspace{{Name: "w"}}}

	got := runWorkspaces(t, []string{site.a, site.b}, store, "create", "--name", "w", "--repo", "a")

	assertFailure(t, got, "workspace_exists", "refused", 6)
	if changes := store.received(); len(changes) != 0 {
		t.Errorf("store changes = %v, want none", changes)
	}
}

func TestWorkspacesCreate_TellsThatTheWorkspaceExistsWhenARepositoryIsRefused(t *testing.T) {
	site := newRepoSite(t)
	store := &workspaceStore{refusedRepo: site.b}

	got := runWorkspaces(t, []string{site.a, site.b}, store, "create", "--name", "w", "--repo", "a", "--repo", "b")

	doc := assertFailure(t, got, "create_failed", "failed", 1)
	wantState := map[string]any{"workspace": "w", "exists": true, "repos": []any{site.a}}
	if !reflect.DeepEqual(doc.Error.State, wantState) {
		t.Errorf("state = %v, want %v", doc.Error.State, wantState)
	}
}

func TestWorkspacesCreate_NeedsTheRunningTUI(t *testing.T) {
	closed := fakeFeed{state: agentfeed.NotRunning}

	got := runCommand(t, agentcli.CLI.Workspaces, closed, saved{}, "create", "--name", "w", "--repo", "a")

	assertFailure(t, got, "not_running", "unavailable", 3)
}

func TestWorkspaces_RefusesAWrongCommandLineBeforeItAsksTheTUI(t *testing.T) {
	cases := []struct {
		name     string
		args     []string
		wantCode string
	}{
		{name: "no verb", args: []string{"--name", "w", "--repo", "a"}, wantCode: "bad_args"},
		{name: "an unknown verb", args: []string{"delete", "--name", "w"}, wantCode: "bad_args"},
		{name: "a word after the verb", args: []string{"create", "w", "--repo", "a"}, wantCode: "bad_args"},
		{name: "an unknown option", args: []string{"create", "--name", "w", "--repo", "a", "--force"}, wantCode: "bad_args"},
		{name: "no name", args: []string{"create", "--repo", "a"}, wantCode: "bad_args"},
		{name: "no repository", args: []string{"create", "--name", "w"}, wantCode: "bad_args"},
		{name: "a name that no directory can have", args: []string{"create", "--name", "///", "--repo", "a"}, wantCode: "name_invalid"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// A request to this feed gives not_running, not a usage error.
			closed := fakeFeed{state: agentfeed.NotRunning}

			got := runCommand(t, agentcli.CLI.Workspaces, closed, saved{}, tc.args...)

			doc := assertFailure(t, got, tc.wantCode, "usage", 2)
			if doc.Error.Hint == "" {
				t.Errorf("stdout = %s, want the usage as the hint", got.stdout)
			}
		})
	}
}
