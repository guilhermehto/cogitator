package launch

import "github.com/guilhermehto/cogitator/internal/workspace"

// CreateWorkspace adds the workspace named name to store and attaches each
// repository of repos to it, in order. The caller holds LockWorkspaces.
//
// Nothing is rolled back. When a step fails, the returned workspace is what
// the store holds of it: the zero value when the workspace was not added,
// else the workspace with the repositories that were attached.
func CreateWorkspace(store Workspaces, name string, repos []string) (workspace.Workspace, error) {
	if store == nil {
		return workspace.Workspace{}, errNoWorkspaceStore
	}

	created, err := store.AddWorkspace(name)
	if err != nil {
		return workspace.Workspace{}, err
	}

	for _, repo := range repos {
		if err := store.AttachRepo(name, repo); err != nil {
			return created, err
		}
		created.Members = append(created.Members, workspace.MemberRepo{Path: repo})
	}
	return created, nil
}
