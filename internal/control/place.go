package control

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/guilhermehto/cogitator/internal/agentfeed"
	"github.com/guilhermehto/cogitator/internal/git"
	"github.com/guilhermehto/cogitator/internal/harness"
	"github.com/guilhermehto/cogitator/internal/launch"
	"github.com/guilhermehto/cogitator/internal/pathnorm"
	"github.com/guilhermehto/cogitator/internal/records"
	"github.com/guilhermehto/cogitator/internal/settings"
	"github.com/guilhermehto/cogitator/internal/workspace"
)

// The codes of the errors of a placement.
const (
	CodeUnknownRepo        = "unknown_repo"
	CodeAmbiguousRepo      = "ambiguous_repo"
	CodeUnknownWorkspace   = "unknown_workspace"
	CodeAmbiguousWorkspace = "ambiguous_workspace"
	CodeRepoNotMember      = "repo_not_member"
	CodeNoWorkspace        = "no_workspace"
	CodeNoHarness          = "no_harness"
	CodeUnsupportedHarness = "unsupported_harness"
	CodeNameInvalid        = "name_invalid"
)

// PlaceRequest tells where the caller wants a new session.
type PlaceRequest struct {
	// Name is the name of the session. The code never changes it.
	Name string
	// Repos are the words that name the repositories (see ResolveRepo).
	Repos []string
	// Workspace is the name of a workspace; empty lets Repos decide.
	Workspace string
	// Branch is the branch of a worktree; empty gives Name.
	Branch string
	// Harness is a harness kind; empty gives the configured default.
	Harness string
	// HasPrompt is true when the session starts with a first prompt.
	HasPrompt bool
}

// Plan is the one place that a request names. A Plan is a decision only:
// nothing of it exists yet.
type Plan struct {
	Name string
	// Dir is the canonical directory of the new session.
	Dir string
	// Place holds the canonical paths of the repositories that get a
	// worktree: the one repository of a worktree, or all members of the
	// workspace.
	Place   records.Place
	Harness harness.Kind
}

// RepoCandidate is one configured repository that an ambiguous word names.
type RepoCandidate struct {
	Repo string `json:"repo"`
}

// WorkspaceCandidate is one workspace that the caller can name.
type WorkspaceCandidate struct {
	Name  string   `json:"name"`
	Repos []string `json:"repos"`
}

// Place decides where the session of request goes: a worktree of one
// repository, or a session of one workspace. It never selects from a list. A
// request that does not name one place gives an error, with the choices as
// its candidates. Place creates nothing.
func Place(cfg settings.Config, workspaces []workspace.Workspace, request PlaceRequest) (Plan, *agentfeed.OpError) {
	if failed := checkNames(request); failed != nil {
		return Plan{}, failed
	}

	repos, failed := resolveRepos(cfg.Repos, request.Repos)
	if failed != nil {
		return Plan{}, failed
	}

	plan, failed := placeOf(cfg, workspaces, request, repos)
	if failed != nil {
		return Plan{}, failed
	}

	plan.Harness, failed = harnessOf(cfg, request)
	if failed != nil {
		return Plan{}, failed
	}
	return plan, nil
}

func placeOf(cfg settings.Config, workspaces []workspace.Workspace, request PlaceRequest, repos []string) (Plan, *agentfeed.OpError) {
	switch {
	case request.Workspace != "":
		named, failed := namedWorkspace(workspaces, request.Workspace, repos)
		if failed != nil {
			return Plan{}, failed
		}
		return workspacePlan(cfg, named, request)
	case len(repos) == 0:
		return Plan{}, badArgs("a placement needs a repository or a workspace")
	case len(repos) == 1:
		return worktreePlan(cfg, repos[0], request)
	}

	matched, failed := workspaceOfRepos(workspaces, repos)
	if failed != nil {
		return Plan{}, failed
	}
	return workspacePlan(cfg, matched, request)
}

// checkNames refuses a name or a branch that cannot be a git branch. The
// name is the branch of a worktree when the request gives no branch.
func checkNames(request PlaceRequest) *agentfeed.OpError {
	names := []string{request.Name}
	if request.Branch != "" {
		names = append(names, request.Branch)
	}

	for _, name := range names {
		if err := workspace.ValidBranchShape(name); err != nil {
			return nameInvalid(err)
		}
		if err := git.CheckRefFormat(name); err != nil {
			return nameInvalid(err)
		}
	}
	return nil
}

func nameInvalid(err error) *agentfeed.OpError {
	return agentfeed.NewOpError(CodeNameInvalid, agentfeed.ClassUsage, err.Error())
}

// ResolveRepo returns the canonical path of the one configured repository
// that word names. word is an absolute path, compared in canonical form, or
// the exact base name of a repository. ResolveRepo never guesses: no match is
// unknown_repo with no candidates, and a base name of 2 or more repositories
// is ambiguous_repo with those repositories.
func ResolveRepo(configured []settings.RepoConfig, word string) (string, *agentfeed.OpError) {
	matches := reposNamed(configured, word)

	switch len(matches) {
	case 0:
		unknown := agentfeed.NewOpError(CodeUnknownRepo, agentfeed.ClassRefused, "no configured repository is "+strconv.Quote(word))
		unknown.Hint = "name a repository of the cogitator config by its absolute path or by its exact base name"
		return "", unknown
	case 1:
		return matches[0], nil
	}

	candidates := make([]RepoCandidate, 0, len(matches))
	for _, repo := range matches {
		candidates = append(candidates, RepoCandidate{Repo: repo})
	}

	ambiguous := agentfeed.NewOpError(CodeAmbiguousRepo, agentfeed.ClassAmbiguous, "more than one configured repository has the name "+strconv.Quote(word))
	ambiguous.Hint = "use the absolute path of one candidate"
	ambiguous.Candidates = encodeCandidates(candidates)
	return "", ambiguous
}

func reposNamed(configured []settings.RepoConfig, word string) []string {
	isNamed := func(repo string) bool { return filepath.Base(repo) == word }
	if filepath.IsAbs(word) {
		wanted, err := pathnorm.Canonical(word)
		if err != nil {
			return nil
		}
		isNamed = func(repo string) bool { return repo == wanted }
	}

	paths := make([]string, 0, len(configured))
	for _, repo := range configured {
		paths = append(paths, repo.Path)
	}

	var matches []string
	for _, repo := range canonicalPaths(paths) {
		if isNamed(repo) {
			matches = append(matches, repo)
		}
	}
	return matches
}

// resolveRepos returns the repositories that words name, each one time, in
// the order of words.
func resolveRepos(configured []settings.RepoConfig, words []string) ([]string, *agentfeed.OpError) {
	var repos []string
	for _, word := range words {
		repo, failed := ResolveRepo(configured, word)
		if failed != nil {
			return nil, failed
		}
		if !slices.Contains(repos, repo) {
			repos = append(repos, repo)
		}
	}
	return repos, nil
}

// canonicalPaths returns the canonical form of each path, each one time, in
// the order of paths. A path that the OS refuses to resolve is left out: it
// can equal no other path.
func canonicalPaths(paths []string) []string {
	canonical := make([]string, 0, len(paths))
	for _, path := range paths {
		resolved, err := pathnorm.Canonical(path)
		if err != nil || slices.Contains(canonical, resolved) {
			continue
		}
		canonical = append(canonical, resolved)
	}
	return canonical
}

func memberPaths(ws workspace.Workspace) []string {
	paths := make([]string, 0, len(ws.Members))
	for _, member := range ws.Members {
		paths = append(paths, member.Path)
	}
	return canonicalPaths(paths)
}

func workspaceCandidates(workspaces []workspace.Workspace) []json.RawMessage {
	candidates := make([]WorkspaceCandidate, 0, len(workspaces))
	for _, ws := range workspaces {
		candidates = append(candidates, WorkspaceCandidate{Name: ws.Name, Repos: memberPaths(ws)})
	}
	return encodeCandidates(candidates)
}

// namedWorkspace returns the workspace named name. Each repository of repos
// must be one of its members.
func namedWorkspace(workspaces []workspace.Workspace, name string, repos []string) (workspace.Workspace, *agentfeed.OpError) {
	named, found := workspace.FindByName(workspaces, name)
	if !found {
		unknown := agentfeed.NewOpError(CodeUnknownWorkspace, agentfeed.ClassNotFound, "no workspace has the name "+strconv.Quote(name))
		return workspace.Workspace{}, unknown
	}

	members := memberPaths(named)
	for _, repo := range repos {
		if slices.Contains(members, repo) {
			continue
		}

		refused := agentfeed.NewOpError(CodeRepoNotMember, agentfeed.ClassRefused, "the repository "+strconv.Quote(repo)+" is not a member of the workspace")
		refused.Hint = "name only members of the workspace, or name no workspace"
		refused.Candidates = workspaceCandidates([]workspace.Workspace{named})
		return workspace.Workspace{}, refused
	}
	return named, nil
}

// workspaceOfRepos returns the one workspace whose members are exactly repos.
// A workspace with more members is a candidate only: its session has a
// worktree in repositories that the request does not name.
func workspaceOfRepos(workspaces []workspace.Workspace, repos []string) (workspace.Workspace, *agentfeed.OpError) {
	var equal, larger []workspace.Workspace
	for _, ws := range workspaces {
		members := memberPaths(ws)
		if !containsAll(members, repos) {
			continue
		}

		if len(members) == len(repos) {
			equal = append(equal, ws)
		} else {
			larger = append(larger, ws)
		}
	}

	switch len(equal) {
	case 0:
		refused := agentfeed.NewOpError(CodeNoWorkspace, agentfeed.ClassRefused, "no workspace has exactly these repositories")
		refused.Hint = "ask the user, then name a candidate with --workspace or create the workspace: " + createWorkspaceCommand(repos)
		refused.Candidates = workspaceCandidates(larger)
		return workspace.Workspace{}, refused
	case 1:
		return equal[0], nil
	}

	ambiguous := agentfeed.NewOpError(CodeAmbiguousWorkspace, agentfeed.ClassAmbiguous, "more than one workspace has exactly these repositories")
	ambiguous.Hint = "name one candidate with --workspace"
	ambiguous.Candidates = workspaceCandidates(equal)
	return workspace.Workspace{}, ambiguous
}

func containsAll(paths, wanted []string) bool {
	for _, path := range wanted {
		if !slices.Contains(paths, path) {
			return false
		}
	}
	return true
}

func createWorkspaceCommand(repos []string) string {
	command := []string{"cogitator workspaces create --name NAME"}
	for _, repo := range repos {
		command = append(command, "--repo", shellQuote(repo))
	}
	return strings.Join(command, " ")
}

func shellQuote(word string) string {
	return "'" + strings.ReplaceAll(word, "'", `'\''`) + "'"
}

func worktreePlan(cfg settings.Config, repo string, request PlaceRequest) (Plan, *agentfeed.OpError) {
	root, err := settings.ResolveWorktreeRoot(cfg)
	if err != nil {
		return Plan{}, rootError(err)
	}

	branch := request.Branch
	if branch == "" {
		branch = request.Name
	}

	dir, err := launch.WorktreeDest(root, repo, branch)
	if err != nil {
		return Plan{}, rootError(err)
	}

	place := records.Place{Kind: records.PlaceWorktree, Repos: []string{repo}, Branch: branch}
	return Plan{Name: request.Name, Dir: dir, Place: place}, nil
}

func workspacePlan(cfg settings.Config, target workspace.Workspace, request PlaceRequest) (Plan, *agentfeed.OpError) {
	if request.Branch != "" {
		return Plan{}, badArgs("a workspace session takes its branch from its name; give no branch")
	}

	branch, err := workspace.SessionBranch(request.Name)
	if err != nil {
		return Plan{}, nameInvalid(err)
	}

	root, err := settings.ResolveWorkspaceRoot(cfg)
	if err != nil {
		return Plan{}, rootError(err)
	}
	dir, err := workspace.SessionDir(root, target.Name, request.Name)
	if err != nil {
		return Plan{}, rootError(err)
	}

	place := records.Place{
		Kind:             records.PlaceWorkspace,
		Repos:            memberPaths(target),
		Branch:           branch,
		Workspace:        target.Name,
		WorkspaceSession: request.Name,
	}
	return Plan{Name: request.Name, Dir: dir, Place: place}, nil
}

func rootError(err error) *agentfeed.OpError {
	return agentfeed.NewOpError(CodeInternal, agentfeed.ClassFailed, "cannot resolve the directory of the session: "+err.Error())
}

// harnessOf returns the harness of the request, else the configured default.
func harnessOf(cfg settings.Config, request PlaceRequest) (harness.Kind, *agentfeed.OpError) {
	kind := harness.Kind(request.Harness)
	if kind == "" {
		kind = harness.Kind(cfg.DefaultHarness)
	}
	if kind == "" {
		refused := agentfeed.NewOpError(CodeNoHarness, agentfeed.ClassRefused, "the request names no harness and cogitator has no default harness")
		refused.Hint = "name a harness with --harness"
		return "", refused
	}

	launched, err := harness.DefaultRegistry.Get(kind)
	if err != nil {
		return "", agentfeed.NewOpError(CodeUnsupportedHarness, agentfeed.ClassRefused, "cogitator has no harness "+strconv.Quote(string(kind)))
	}
	if request.HasPrompt && !launched.Capabilities().FirstPrompt {
		refused := agentfeed.NewOpError(CodeUnsupportedHarness, agentfeed.ClassRefused, "the harness "+strconv.Quote(string(kind))+" cannot take a first prompt at launch")
		refused.Hint = "give no prompt, or name a harness that can take one"
		return "", refused
	}
	return kind, nil
}

func encodeCandidates[T any](candidates []T) []json.RawMessage {
	encoded := make([]json.RawMessage, 0, len(candidates))
	for _, candidate := range candidates {
		raw, err := json.Marshal(candidate)
		if err != nil {
			// A candidate holds only strings, so this cannot happen.
			continue
		}
		encoded = append(encoded, raw)
	}
	return encoded
}
