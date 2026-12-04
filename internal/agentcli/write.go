package agentcli

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/guilhermehto/cogitator/internal/agentfeed"
)

var (
	codeNotRunning  = errorCode{"not_running", classUnavailable}
	codeUnreachable = errorCode{"unreachable", classUnavailable}
)

// write runs the write operation op in the running TUI, waits for its result
// for wait at most, and reads the result into result.
func (c CLI) write(ctx context.Context, op string, args any, wait time.Duration, result any) *failure {
	return c.writeFor(ctx, "", op, args, wait, result)
}

// writeFor is write for an operation that moves the multiplexer client
// terminalClient. An empty terminalClient lets the TUI move its own client.
func (c CLI) writeFor(ctx context.Context, terminalClient, op string, args any, wait time.Duration, result any) *failure {
	encoded, err := json.Marshal(args)
	if err != nil {
		return fail(codeInternal, "cannot encode the request for the TUI")
	}

	var reply json.RawMessage
	if terminalClient == "" {
		reply, err = c.Feed.Do(ctx, op, encoded, wait)
	} else {
		reply, err = c.Feed.DoFor(ctx, terminalClient, op, encoded, wait)
	}
	if err != nil {
		return writeFailure(err, c.Feed.SocketPath())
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
	failed.state = stateOf(opErr)
	return failed
}

// stateOf returns the state of the error of an operation; nil when the error
// has none.
func stateOf(opErr *agentfeed.OpError) map[string]any {
	var state map[string]any
	if len(opErr.State) == 0 || json.Unmarshal(opErr.State, &state) != nil {
		return nil
	}
	return state
}
