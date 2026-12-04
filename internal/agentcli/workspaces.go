package agentcli

import (
	"context"
	"flag"

	"github.com/guilhermehto/cogitator/internal/agentfeed"
	"github.com/guilhermehto/cogitator/internal/control"
)

const (
	workspacesUsage = "usage: cogitator workspaces create --name NAME --repo R [--repo R ...]"

	workspacesCreateVerb = "create"
)

type workspaceReply struct {
	okHeader
	Workspace control.WorkspaceCandidate `json:"workspace"`
}

type workspaceCreateFlags struct {
	name  *string
	repos wordList
}

func bindWorkspaceCreate(flags *flag.FlagSet) *workspaceCreateFlags {
	given := &workspaceCreateFlags{
		name: flags.String("name", "", "the name of the workspace"),
	}
	flags.Var(&given.repos, "repo", "a member repository: an absolute path, a relative path or an exact base name")
	return given
}

// Workspaces runs `cogitator workspaces <verb>` and returns the exit code.
func (c CLI) Workspaces(ctx context.Context, args []string) int {
	reply, failed := c.workspaces(ctx, args)
	return respond(c.Stdout, c.Stderr, reply, failed)
}

func (c CLI) workspaces(ctx context.Context, args []string) (any, *failure) {
	flags := newFlagSet()
	given := bindWorkspaceCreate(flags)

	words, err := parseArgs(flags, args)
	if err != nil {
		return nil, badArgs(err.Error(), workspacesUsage)
	}
	if len(words) != 1 || words[0] != workspacesCreateVerb {
		return nil, badArgs("workspaces takes the verb create and its options", workspacesUsage)
	}

	request, failed := given.args()
	if failed != nil {
		return nil, failed
	}

	var created control.WorkspaceCreateResult
	if failed := c.write(ctx, control.OpWorkspaceCreate, request, agentfeed.DefaultWait, &created); failed != nil {
		return nil, failed
	}
	return workspaceReply{okHeader: ok(agentfeed.Running), Workspace: created.Workspace}, nil
}

// args returns the request that the flags name. It checks what the command
// line alone can tell, so a wrong command fails also with the TUI closed.
func (given *workspaceCreateFlags) args() (control.WorkspaceCreateArgs, *failure) {
	args := control.WorkspaceCreateArgs{Name: *given.name}

	repos, failed := absoluteRepos(given.repos)
	if failed != nil {
		return args, failed.withHint(workspacesUsage)
	}
	args.Repos = repos

	if refused := args.Validate(); refused != nil {
		return args, failureOf(refused).withHint(workspacesUsage)
	}
	return args, nil
}
