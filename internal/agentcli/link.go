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

// taskFlags are the flags that name the task of a session.
type taskFlags struct {
	ref   *string
	title *string
	url   *string
}

func bindTask(flags *flag.FlagSet) taskFlags {
	return taskFlags{
		ref:   flags.String("task", "", "the task of the session, as TRACKER:ID"),
		title: flags.String("task-title", "", "the title of the task"),
		url:   flags.String("task-url", "", "the URL of the task"),
	}
}

// parse returns the task that the flags name, and the zero task when they
// name none. A failure has usage as its hint.
func (given taskFlags) parse(usage string) (records.Task, *failure) {
	if *given.ref == "" {
		if *given.title != "" || *given.url != "" {
			return records.Task{}, badArgs("--task-title and --task-url need --task", usage)
		}
		return records.Task{}, nil
	}

	task, err := records.ParseTaskRef(*given.ref)
	if err != nil {
		return records.Task{}, badArgs("--task must be TRACKER:ID", usage)
	}

	task.Title, task.URL = *given.title, *given.url
	return task, nil
}

type linkFlags struct {
	task      taskFlags
	purpose   *string
	clearTask *bool
}

func (c CLI) bindLink(flags *flag.FlagSet) runFunc {
	given := linkFlags{
		task:      bindTask(flags),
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
		if failed := c.write(ctx, control.OpLink, args, agentfeed.DefaultWait, &linked); failed != nil {
			return nil, failed
		}
		return linkReply{okHeader: ok(agentfeed.Running), Session: linked.Session}, nil
	}
}

func (given linkFlags) args(handle string) (control.LinkArgs, *failure) {
	args := control.LinkArgs{Handle: handle, ClearTask: *given.clearTask, Purpose: *given.purpose}

	var failed *failure
	if args.Task, failed = given.task.parse(sessionsUsage); failed != nil {
		return args, failed
	}

	if err := args.Validate(); err != nil {
		return args, badArgs(err.Error(), sessionsUsage)
	}
	return args, nil
}
