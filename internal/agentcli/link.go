package agentcli

import (
	"context"
	"flag"

	"github.com/guilhermehto/cogitator/internal/agentfeed"
	"github.com/guilhermehto/cogitator/internal/control"
	"github.com/guilhermehto/cogitator/internal/records"
)

type linkReply struct {
	okHeader
	Session records.Row `json:"session"`
}

type linkFlags struct {
	task      *string
	taskTitle *string
	taskURL   *string
	purpose   *string
	clearTask *bool
}

func (c CLI) bindLink(flags *flag.FlagSet) runFunc {
	given := linkFlags{
		task:      flags.String("task", "", "the task of the session, as TRACKER:ID"),
		taskTitle: flags.String("task-title", "", "the title of the task"),
		taskURL:   flags.String("task-url", "", "the URL of the task"),
		purpose:   flags.String("purpose", "", "what the session is for"),
		clearTask: flags.Bool("clear-task", false, "remove the task of the session"),
	}

	return func(ctx context.Context, operands []string) (any, *failure) {
		if len(operands) != 1 {
			return nil, badArgs("sessions link takes one handle", sessionsUsage)
		}

		args, failed := given.args(operands[0])
		if failed != nil {
			return nil, failed
		}

		var linked control.LinkResult
		if failed := c.write(ctx, control.OpLink, args, &linked); failed != nil {
			return nil, failed
		}
		return linkReply{okHeader: ok(agentfeed.Running), Session: linked.Session}, nil
	}
}

func (given linkFlags) args(handle string) (control.LinkArgs, *failure) {
	args := control.LinkArgs{Handle: handle, ClearTask: *given.clearTask, Purpose: *given.purpose}

	describesTask := *given.taskTitle != "" || *given.taskURL != ""
	if *given.task == "" && describesTask {
		return args, badArgs("--task-title and --task-url need --task", sessionsUsage)
	}

	if *given.task != "" {
		task, err := records.ParseTaskRef(*given.task)
		if err != nil {
			return args, badArgs("--task must be TRACKER:ID", sessionsUsage)
		}

		task.Title, task.URL = *given.taskTitle, *given.taskURL
		args.Task = task
	}

	if err := args.Validate(); err != nil {
		return args, badArgs(err.Error(), sessionsUsage)
	}
	return args, nil
}
