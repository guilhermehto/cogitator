package launch

import (
	"errors"
	"fmt"
	"sync"

	"github.com/guilhermehto/cogitator/internal/settings"
	"github.com/guilhermehto/cogitator/internal/workspace"
)

// Workspaces is the part of the workspace store that create sequences use.
type Workspaces interface {
	LoadWorkspaces() ([]workspace.Workspace, error)
	AddWorkspace(name string) (workspace.Workspace, error)
	AddSession(workspaceName string, session workspace.Session) error
	AttachRepo(workspaceName, repoPath string) error
}

var errNoWorkspaceStore = errors.New("workspace store is not available")

// ponytail: serialize workspace mutations process-wide; use per-workspace locks if parallel operations become necessary.
var workspacesMu sync.Mutex

// LockWorkspaces takes the process-wide workspace mutation lock and returns
// the function that releases it. TUI key handlers and the feed service share
// this one lock.
func LockWorkspaces() (unlock func()) {
	workspacesMu.Lock()
	return workspacesMu.Unlock
}

// AssembleSession loads workspaceName fresh from store, assembles a new
// session inside it — one git worktree per member repo, all on one new
// branch — and persists it. It does not launch a harness. The caller holds
// LockWorkspaces.
//
// workspace.AssembleSession rolls back its own partial work on failure. When
// AddSession then fails (for example another writer added a session of the
// same name in the interim), the assembled worktrees have no store entry, so
// they are torn down, best-effort, before the error is returned.
func AssembleSession(store Workspaces, workspaceName, sessionName, harnessKind string) (workspace.Session, error) {
	if store == nil {
		return workspace.Session{}, errNoWorkspaceStore
	}

	workspaces, err := store.LoadWorkspaces()
	if err != nil {
		return workspace.Session{}, err
	}
	ws, ok := findWorkspace(workspaces, workspaceName)
	if !ok {
		return workspace.Session{}, fmt.Errorf("workspace %q does not exist", workspaceName)
	}

	cfg, err := settings.LoadConfig()
	if err != nil {
		return workspace.Session{}, err
	}
	root, err := settings.ResolveWorkspaceRoot(cfg)
	if err != nil {
		return workspace.Session{}, err
	}

	session, err := workspace.AssembleSession(ws, root, sessionName, harnessKind)
	if err != nil {
		return workspace.Session{}, err
	}
	if err := store.AddSession(workspaceName, session); err != nil {
		_ = workspace.TeardownSession(session)
		return workspace.Session{}, err
	}
	return session, nil
}

func findWorkspace(workspaces []workspace.Workspace, name string) (workspace.Workspace, bool) {
	for _, ws := range workspaces {
		if ws.Name == name {
			return ws, true
		}
	}
	return workspace.Workspace{}, false
}
