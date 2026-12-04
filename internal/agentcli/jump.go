package agentcli

import (
	"context"

	"github.com/guilhermehto/cogitator/internal/agentfeed"
	"github.com/guilhermehto/cogitator/internal/control"
)

const jumpUsage = "usage: cogitator jump <handle> [--client C]"

type jumpReply struct {
	okHeader
	Jump control.JumpResult `json:"jump"`
}

// Jump runs `cogitator jump` and returns the exit code.
func (c CLI) Jump(ctx context.Context, args []string) int {
	reply, failed := c.jump(ctx, args)
	return respond(c.Stdout, c.Stderr, reply, failed)
}

func (c CLI) jump(ctx context.Context, args []string) (any, *failure) {
	flags := newFlagSet()
	terminalClient := flags.String("client", "", "the multiplexer client to move (default: the client of the TUI)")

	words, err := parseArgs(flags, args)
	if err != nil {
		return nil, badArgs(err.Error(), jumpUsage)
	}
	if len(words) != 1 {
		return nil, badArgs("jump takes one handle", jumpUsage)
	}

	var jumped control.JumpResult
	if failed := c.writeFor(ctx, *terminalClient, control.OpJump, control.JumpArgs{Handle: words[0]}, agentfeed.DefaultWait, &jumped); failed != nil {
		return nil, failed
	}
	return jumpReply{okHeader: ok(agentfeed.Running), Jump: jumped}, nil
}
