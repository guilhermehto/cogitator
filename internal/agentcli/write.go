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

// feedWriter is the part of the feed client that the write commands use. The
// TUI process is the only writer of cogitator state, so a write command asks
// the TUI and changes nothing itself.
type feedWriter interface {
	Do(ctx context.Context, op string, args json.RawMessage, wait time.Duration) (json.RawMessage, error)
	SocketPath() string
}

// clientMover is a feed client that tells the TUI which multiplexer client
// an operation moves.
type clientMover interface {
	DoFor(ctx context.Context, terminalClient, op string, args json.RawMessage, wait time.Duration) (json.RawMessage, error)
}

// write runs the write operation op in the running TUI and reads its result
// into result.
func (c CLI) write(ctx context.Context, op string, args, result any) *failure {
	return c.writeFor(ctx, "", op, args, result)
}

// writeFor is write for an operation that moves the multiplexer client
// terminalClient. An empty terminalClient lets the TUI move its own client.
func (c CLI) writeFor(ctx context.Context, terminalClient, op string, args, result any) *failure {
	feed, sendsWrites := c.Feed.(feedWriter)
	if !sendsWrites {
		return fail(codeInternal, "the feed of this command sends no write operation")
	}

	send := feed.Do
	if terminalClient != "" {
		mover, movesClients := c.Feed.(clientMover)
		if !movesClients {
			return fail(codeInternal, "the feed of this command names no multiplexer client")
		}

		send = func(ctx context.Context, op string, args json.RawMessage, wait time.Duration) (json.RawMessage, error) {
			return mover.DoFor(ctx, terminalClient, op, args, wait)
		}
	}

	encoded, err := json.Marshal(args)
	if err != nil {
		return fail(codeInternal, "cannot encode the request for the TUI")
	}

	reply, err := send(ctx, op, encoded, agentfeed.DefaultWait)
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
