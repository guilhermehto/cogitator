package agentcli

import (
	"context"
	"encoding/json"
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
	flags := newFlagSet()
	given := bindWorkspaceCreate(flags)

	words, err := parseArgs(flags, args)
	if err != nil {
		return respond(c.Stdout, c.Stderr, nil, badArgs(err.Error(), workspacesUsage))
	}
	if len(words) != 1 || words[0] != workspacesCreateVerb {
		return respond(c.Stdout, c.Stderr, nil, badArgs("workspaces takes the verb create and its options", workspacesUsage))
	}

	request, failed := given.args()
	if failed != nil {
		return respond(c.Stdout, c.Stderr, nil, failed)
	}

	created, failed, state := c.sendWorkspaceCreate(ctx, request)
	switch {
	case failed == nil:
		return respond(c.Stdout, c.Stderr, workspaceReply{okHeader: ok(agentfeed.Running), Workspace: created}, nil)
	case len(state) == 0:
		return respond(c.Stdout, c.Stderr, nil, failed)
	}
	return respondWithState(c.Stdout, c.Stderr, failed, state)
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

// sendWorkspaceCreate runs the create in the running TUI. state tells what a
// create that failed part way left behind.
func (c CLI) sendWorkspaceCreate(ctx context.Context, args control.WorkspaceCreateArgs) (created control.WorkspaceCandidate, failed *failure, state map[string]any) {
	feed, sendsWrites := c.Feed.(feedWriter)
	if !sendsWrites {
		return created, fail(codeInternal, "the feed of this command sends no write operation"), nil
	}

	encoded, err := json.Marshal(args)
	if err != nil {
		return created, fail(codeInternal, "cannot encode the request for the TUI"), nil
	}

	reply, err := feed.Do(ctx, control.OpWorkspaceCreate, encoded, agentfeed.DefaultWait)
	if err != nil {
		return created, writeFailure(err, feed.SocketPath()), stateOf(err)
	}

	var result control.WorkspaceCreateResult
	if err := json.Unmarshal(reply, &result); err != nil {
		return created, fail(codeInternal, "cannot read the result that the TUI gave"), nil
	}
	return result.Workspace, nil, nil
}
