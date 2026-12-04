package agentfeed

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/guilhermehto/cogitator/internal/hookipc"
)

// The classes of an OpError. The class tells a caller what to do next.
const (
	ClassFailed      = "failed"
	ClassUsage       = "usage"
	ClassUnavailable = "unavailable"
	ClassNotFound    = "not_found"
	ClassAmbiguous   = "ambiguous"
	ClassRefused     = "refused"
	ClassRetry       = "retry"
)

const (
	RetryNone        = "none"
	RetrySameCommand = "same_command"
)

// CodeOutdated is the code of UnknownOp.
const CodeOutdated = "tui_outdated"

const (
	// DefaultWait is how long the TUI gives a write operation when the client
	// names no time.
	DefaultWait = 10 * time.Second

	minWait = time.Second
	maxWait = 120 * time.Second

	// replyMargin is how long the client waits for the reply after the time
	// of the operation ended, so it gets the error of the TUI and not a read
	// timeout.
	replyMargin = 2 * time.Second

	unknownOpPrefix = "unknown op "
)

// ErrUnreachable means this process may not connect to the feed socket, as in
// a sandbox. Client.SocketPath names the socket to allow.
var ErrUnreachable = errors.New("cogitator feed socket is not reachable")

// Ops runs the write operations of the feed. Call runs on the goroutine of a
// connection: it can block until ctx is done, and several calls can run at
// the same time. client is the terminal client of the caller; it can be
// empty.
type Ops interface {
	Call(ctx context.Context, op string, args json.RawMessage, client string) (result any, err *OpError)
}

// OpError is the error of a write operation. Message and Hint are fixed text
// or text of the request: they never hold text of a session.
type OpError struct {
	Code    string `json:"code"`
	Class   string `json:"class"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
	Retry   string `json:"retry,omitempty"`
	// Candidates lists the choices that the caller can name instead.
	Candidates []json.RawMessage `json:"candidates,omitempty"`
	// State tells what exists after an operation that failed part way.
	State json.RawMessage `json:"state,omitempty"`
}

// NewOpError returns an OpError whose Retry follows from class.
func NewOpError(code, class, message string) *OpError {
	retry := RetryNone
	if class == ClassRetry {
		retry = RetrySameCommand
	}
	return &OpError{Code: code, Class: class, Message: message, Retry: retry}
}

func (e *OpError) Error() string {
	return e.Code + ": " + e.Message
}

// UnknownOp is the error of a TUI that does not have the operation op: the
// TUI is older than its client.
func UnknownOp(op string) *OpError {
	outdated := NewOpError(CodeOutdated, ClassUnavailable, unknownOpPrefix+op)
	outdated.Hint = "the cogitator that runs is older than this command; restart it"
	return outdated
}

// callOp gives the request to ops, with the time that the client asked for.
func callOp(ctx context.Context, ops Ops, req request) response {
	askedMS := min(req.WaitMS, maxWait.Milliseconds())
	ctx, cancel := context.WithTimeout(ctx, boundedWait(time.Duration(askedMS)*time.Millisecond))
	defer cancel()

	result, opErr := ops.Call(ctx, req.Op, req.Args, req.Client)
	if opErr != nil {
		return response{Version: protocolVersion, Err: opErr, Error: opErr.Message}
	}

	encoded, err := json.Marshal(result)
	if err != nil {
		return failure("encode result")
	}
	return response{Version: protocolVersion, Result: encoded}
}

// boundedWait returns the time that an operation gets when the client asks
// for wait. Zero or less gives DefaultWait.
func boundedWait(wait time.Duration) time.Duration {
	if wait <= 0 {
		return DefaultWait
	}
	return min(max(wait, minWait), maxWait)
}

// Do runs the write operation op in the TUI and returns its result. The TUI
// gives the operation wait, between 1 s and 120 s; zero gives DefaultWait.
//
// An error of the operation is an *OpError. A TUI that does not have the
// operation gives UnknownOp. ErrNotRunning and ErrUnreachable tell why no TUI
// got the request.
func (c Client) Do(ctx context.Context, op string, args json.RawMessage, wait time.Duration) (json.RawMessage, error) {
	wait = boundedWait(wait)
	send := func(ctx context.Context, sockPath string, payload []byte) ([]byte, error) {
		return hookipc.CallWithTimeout(ctx, sockPath, payload, wait+replyMargin)
	}

	resp, err := c.exchange(ctx, request{Op: op, Args: args, WaitMS: wait.Milliseconds()}, send)
	if errors.Is(err, hookipc.ErrListenerUnavailable) {
		return nil, notServed(err)
	}
	if err != nil {
		return nil, err
	}

	switch {
	case resp.Err != nil:
		return nil, resp.Err
	case strings.HasPrefix(resp.Error, unknownOpPrefix):
		return nil, UnknownOp(op)
	case resp.Error != "":
		return nil, remoteError(resp.Error)
	}
	return resp.Result, nil
}

// notServed returns the reason that the dial of the feed socket failed.
func notServed(dialErr error) error {
	if dialState(dialErr) == Unreachable {
		return ErrUnreachable
	}
	return ErrNotRunning
}
