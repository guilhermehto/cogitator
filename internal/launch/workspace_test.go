package launch

import (
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/guilhermehto/cogitator/internal/workspace"
)

// memberStore is a workspace store that keeps the workspaces that a create
// adds. It refuses the repository failingRepo.
type memberStore struct {
	Workspaces

	stored      map[string][]string
	addErr      error
	failingRepo string
}

var errAttach = errors.New("workspaces.json is read-only")

func newMemberStore() *memberStore {
	return &memberStore{stored: map[string][]string{}}
}

func (s *memberStore) AddWorkspace(name string) (workspace.Workspace, error) {
	if s.addErr != nil {
		return workspace.Workspace{}, s.addErr
	}

	s.stored[name] = []string{}
	return workspace.Workspace{Name: name}, nil
}

func (s *memberStore) AttachRepo(workspaceName, repoPath string) error {
	if repoPath == s.failingRepo {
		return errAttach
	}

	s.stored[workspaceName] = append(s.stored[workspaceName], repoPath)
	return nil
}

func memberPaths(ws workspace.Workspace) []string {
	paths := []string{}
	for _, member := range ws.Members {
		paths = append(paths, member.Path)
	}
	return paths
}

func TestCreateWorkspaceAddsTheWorkspaceWithItsRepositoriesInOrder(t *testing.T) {
	store := newMemberStore()
	repos := []string{"/src/web", "/src/api"}

	created, err := CreateWorkspace(store, "payments", repos)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}

	if created.Name != "payments" || !slices.Equal(memberPaths(created), repos) {
		t.Errorf("created = %+v, want payments with %v", created, repos)
	}
	if want := map[string][]string{"payments": repos}; !reflect.DeepEqual(store.stored, want) {
		t.Errorf("stored = %v, want %v", store.stored, want)
	}
}

func TestCreateWorkspaceWithNoRepositoryAddsAnEmptyWorkspace(t *testing.T) {
	store := newMemberStore()

	created, err := CreateWorkspace(store, "payments", nil)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}

	if created.Name != "payments" || len(created.Members) != 0 {
		t.Errorf("created = %+v, want payments with no member", created)
	}
	if want := map[string][]string{"payments": {}}; !reflect.DeepEqual(store.stored, want) {
		t.Errorf("stored = %v, want %v", store.stored, want)
	}
}

func TestCreateWorkspaceReturnsWhatExistsWhenARepositoryIsRefused(t *testing.T) {
	store := newMemberStore()
	store.failingRepo = "/src/api"

	created, err := CreateWorkspace(store, "payments", []string{"/src/web", "/src/api", "/src/docs"})

	if !errors.Is(err, errAttach) {
		t.Errorf("err = %v, want %v", err, errAttach)
	}
	attached := []string{"/src/web"}
	if created.Name != "payments" || !slices.Equal(memberPaths(created), attached) {
		t.Errorf("created = %+v, want payments with %v", created, attached)
	}
	if want := map[string][]string{"payments": attached}; !reflect.DeepEqual(store.stored, want) {
		t.Errorf("stored = %v, want %v: the create stops at the first failure and rolls nothing back", store.stored, want)
	}
}

func TestCreateWorkspaceCreatesNothingWhenTheWorkspaceIsRefused(t *testing.T) {
	errExists := errors.New(`workspace "payments" already exists`)

	cases := []struct {
		name    string
		store   Workspaces
		wantErr string
	}{
		{
			name:    "without a workspace store",
			wantErr: "workspace store is not available",
		},
		{
			name:    "when the store refuses the workspace",
			store:   &memberStore{stored: map[string][]string{}, addErr: errExists},
			wantErr: errExists.Error(),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			created, err := CreateWorkspace(tc.store, "payments", []string{"/src/web"})

			if err == nil || err.Error() != tc.wantErr {
				t.Errorf("err = %v, want %q", err, tc.wantErr)
			}
			if !reflect.DeepEqual(created, workspace.Workspace{}) {
				t.Errorf("created = %+v, want the zero workspace", created)
			}
			if store, isMemberStore := tc.store.(*memberStore); isMemberStore && len(store.stored) != 0 {
				t.Errorf("stored = %v, want nothing", store.stored)
			}
		})
	}
}
