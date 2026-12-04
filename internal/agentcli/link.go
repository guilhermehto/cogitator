package agentcli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"time"

	"github.com/guilhermehto/cogitator/internal/agentfeed"
	"github.com/guilhermehto/cogitator/internal/control"
	"github.com/guilhermehto/cogitator/internal/records"
)

var (
	codeNotRunning  = errorCode{"not_running", classUnavailable}
	codeUnreachable = errorCode{"unreachable", classUnavailable}
)

// feedWriter is the part of the feed client that the write commands use. The
// TUI process is the only writer of cogitator state, so a write command asks
// the TUI and changes nothing itself.
type feedWriter interface {
	Do(ctx context.Context, op string, args json.RawMessage, wait time.Duration) (json.RawMessage, error)
	SocketPath() string
}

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

// write runs the write operation op in the running TUI and reads its result
// into result.
func (c CLI) write(ctx context.Context, op string, args, result any) *failure {
	feed, sendsWrites := c.Feed.(feedWriter)
	if !sendsWrites {
		return fail(codeInternal, "the feed of this command sends no write operation")
	}

	encoded, err := json.Marshal(args)
	if err != nil {
		return fail(codeInternal, "cannot encode the request for the TUI")
	}

	reply, err := feed.Do(ctx, op, encoded, agentfeed.DefaultWait)
	if err != nil {
		return writeFailure(err, feed.SocketPath())
	}

	if err := json.Unmarshal(reply, result); err != nil {
		return fail(codeInternal, "cannot read the result that the TUI gave")
	}
	return nil
}

// writeFailure tells why a write operation gave no result.
func writeFailure(err error, socketPath string) *failure {
	var refused *agentfeed.OpError

	switch {
	case errors.As(err, &refused):
		return failureOf(refused)
	case errors.Is(err, agentfeed.ErrNotRunning):
		return fail(codeNotRunning, "cogitator is not running").
			withHint("start cogitator; a command that changes state needs the running TUI")
	case errors.Is(err, agentfeed.ErrUnreachable):
		return fail(codeUnreachable, "this process cannot connect to the feed socket of cogitator").
			withHint("allow the unix socket " + socketPath + " in the sandbox of this process")
	}

	// The request can have reached the TUI, so the state can have changed.
	return fail(codeInternal, "the TUI gave no result: "+err.Error())
}

// failureOf returns the error of the TUI as the error of the command. A class
// that this build does not know is a failure, so its exit code is never 0.
func failureOf(opErr *agentfeed.OpError) *failure {
	code := errorCode{name: opErr.Code, class: class(opErr.Class)}
	if _, known := exitCodes[code.class]; !known {
		code.class = classFailed
	}

	failed := fail(code, opErr.Message).withHint(opErr.Hint)
	for _, candidate := range opErr.Candidates {
		failed.candidates = append(failed.candidates, candidate)
	}
	return failed
}
