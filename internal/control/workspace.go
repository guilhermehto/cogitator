package control

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"unicode"

	"github.com/guilhermehto/cogitator/internal/agentfeed"
	"github.com/guilhermehto/cogitator/internal/launch"
	"github.com/guilhermehto/cogitator/internal/settings"
	"github.com/guilhermehto/cogitator/internal/workspace"
)

// OpWorkspaceCreate adds a workspace with its member repositories. Its
// arguments are a WorkspaceCreateArgs and its result is a
// WorkspaceCreateResult.
const OpWorkspaceCreate = "workspace_create"

// CodeWorkspaceExists is the error of a create whose name a workspace has
// already.
const CodeWorkspaceExists = "workspace_exists"

// WorkspaceCreateArgs tells what workspace the operation workspace_create
// adds.
type WorkspaceCreateArgs struct {
	// Name is the name of the workspace. The service never changes it.
	Name string `json:"name"`
	// Repos are the words that name the member repositories (see
	// ResolveRepo).
	Repos []string `json:"repos"`
}

// WorkspaceCreateResult is the workspace after the create.
type WorkspaceCreateResult struct {
	Workspace WorkspaceCandidate `json:"workspace"`
}

// WorkspaceFailedState is the state of the error of a create that failed
// part way: what exists now. Nothing is rolled back.
type WorkspaceFailedState struct {
	Workspace string `json:"workspace"`
	Exists    bool   `json:"exists"`
	// Repos are the member repositories that the workspace has.
	Repos []string `json:"repos"`
}

// WorkspaceOptions holds the seams of the operations on workspaces.
type WorkspaceOptions struct {
	// Store is the workspace store of the TUI. With no store, each operation
	// on a workspace fails.
	Store launch.Workspaces
	// LoadConfig defaults to settings.LoadConfig.
	LoadConfig func() (settings.Config, error)
	// Republish makes the TUI build its rows again.
	Republish func()
}

func (o WorkspaceOptions) withDefaults() WorkspaceOptions {
	if o.LoadConfig == nil {
		o.LoadConfig = settings.LoadConfig
	}
	if o.Republish == nil {
		o.Republish = func() {}
	}
	return o
}

// Validate reports why the arguments cannot be a create. It reads no config
// and no workspace, so a client can call it with the TUI closed.
func (a WorkspaceCreateArgs) Validate() *agentfeed.OpError {
	switch {
	case a.Name == "":
		return badArgs("a workspace needs a name")
	case len(a.Repos) == 0:
		return badArgs("a workspace needs one repository or more")
	}
	return checkWorkspaceName(a.Name)
}

// checkWorkspaceName refuses a name that cannot be a row of the TUI or a
// part of a session directory.
func checkWorkspaceName(name string) *agentfeed.OpError {
	switch {
	case name != strings.TrimSpace(name):
		return nameInvalid(errors.New("the name of a workspace cannot start or end with a space"))
	case strings.ContainsFunc(name, unicode.IsControl):
		return nameInvalid(errors.New("the name of a workspace cannot hold a control character"))
	}

	// The directory of each session of the workspace has the slug of the name.
	if _, err := workspace.Slugify(name); err != nil {
		return nameInvalid(err)
	}
	return nil
}

func (s *Service) createWorkspace(raw json.RawMessage) (any, *agentfeed.OpError) {
	var args WorkspaceCreateArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, badArgs("the arguments of workspace_create are not a JSON object of its fields")
	}
	if failed := args.Validate(); failed != nil {
		return nil, failed
	}
	if s.workspaces.Store == nil {
		return nil, noWorkspaceStore()
	}

	repos, failed := s.configuredRepos(args.Repos)
	if failed != nil {
		return nil, failed
	}

	unlock := launch.LockWorkspaces()
	defer unlock()

	if failed := s.refuseExistingWorkspace(args.Name); failed != nil {
		return nil, failed
	}

	created, err := launch.CreateWorkspace(s.workspaces.Store, args.Name, repos)
	exists := created.Name != ""
	members := memberPaths(created)
	if exists {
		// A create that failed part way also left a workspace to show.
		s.workspaces.Republish()
	}
	if err != nil {
		return nil, workspaceCreateFailed(WorkspaceFailedState{Workspace: args.Name, Exists: exists, Repos: members}, err)
	}
	return WorkspaceCreateResult{Workspace: WorkspaceCandidate{Name: created.Name, Repos: members}}, nil
}

// noWorkspaceStore is the error of an operation on the workspaces in a TUI
// that has no workspace store.
func noWorkspaceStore() *agentfeed.OpError {
	failed := agentfeed.NewOpError(CodeInternal, agentfeed.ClassFailed, "this cogitator runs with no workspace store")
	failed.Hint = "the log of cogitator tells why"
	return failed
}

// configuredRepos returns the configured repositories that words name, each
// one time. It never selects a repository: each word must name one.
func (s *Service) configuredRepos(words []string) ([]string, *agentfeed.OpError) {
	cfg, err := s.workspaces.LoadConfig()
	if err != nil {
		return nil, agentfeed.NewOpError(CodeInternal, agentfeed.ClassFailed, "cannot read the cogitator config: "+err.Error())
	}
	return resolveRepos(cfg.Repos, words)
}

// refuseExistingWorkspace refuses a name that a workspace has already. The
// caller holds the workspace lock, so the name stays free until the create.
func (s *Service) refuseExistingWorkspace(name string) *agentfeed.OpError {
	workspaces, err := s.workspaces.Store.LoadWorkspaces()
	if err != nil {
		return agentfeed.NewOpError(CodeInternal, agentfeed.ClassFailed, "cannot read the workspaces: "+err.Error())
	}

	existing, found := workspace.FindByName(workspaces, name)
	if !found {
		return nil
	}

	refused := agentfeed.NewOpError(CodeWorkspaceExists, agentfeed.ClassRefused, "a workspace has the name "+strconv.Quote(name)+" already")
	refused.Hint = "use the workspace of the candidate, or give another name"
	refused.Candidates = workspaceCandidates([]workspace.Workspace{existing})
	return refused
}

func workspaceCreateFailed(state WorkspaceFailedState, err error) *agentfeed.OpError {
	failed := agentfeed.NewOpError(CodeCreateFailed, agentfeed.ClassFailed, "cannot create the workspace: "+err.Error())
	failed.Hint = "nothing is rolled back; error.state tells whether the workspace exists and which repositories it has"

	// A WorkspaceFailedState holds strings and a bool, so the encoding cannot
	// fail.
	if encoded, err := json.Marshal(state); err == nil {
		failed.State = encoded
	}
	return failed
}
