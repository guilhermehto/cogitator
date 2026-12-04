// Package control runs the write operations that a client asks of the running
// TUI over the feed socket. The TUI process is the only writer of cogitator
// state, so a command that changes state is a client of this service. The
// package must not import bubbletea or internal/ui.
package control

import (
	"context"
	"encoding/json"
	"errors"
	"sync"

	"github.com/guilhermehto/cogitator/internal/agentfeed"
	"github.com/guilhermehto/cogitator/internal/records"
)

// The codes of the errors of the operations.
const (
	CodeBadArgs         = "bad_args"
	CodeUnknownHandle   = "unknown_handle"
	CodeAmbiguousHandle = "ambiguous_handle"
	CodeDuplicateTask   = "duplicate_task"
	CodeBusy            = "busy"
	CodeWriteFailed     = "write_failed"
	CodeInternal        = "internal"
	CodeDirGone         = "dir_gone"
	CodeLaunchFailed    = "launch_failed"
)

// RecordWriter is the part of the record store that changes a record.
type RecordWriter interface {
	Link(ctx context.Context, key records.Key, update records.LinkUpdate) (records.Record, error)
}

// Options holds the seams of a Service.
type Options struct {
	// Writer and Records are the record store of the TUI. With no store, each
	// operation on a record fails.
	Writer  RecordWriter
	Records records.Reader
	// Live gives the sessions that run now. Nil means that none runs.
	Live func() []records.LiveSession
	// Actions is the action queue of the TUI. With no queue, each operation
	// that moves the focus fails.
	Actions chan<- agentfeed.Action
	// Dispatch holds the seams of the operation dispatch.
	Dispatch DispatchOptions
	// Workspaces holds the seams of the operations on workspaces.
	Workspaces WorkspaceOptions
}

// Service runs the write operations. Its methods are safe for concurrent
// use: the feed calls it from the goroutine of each connection.
type Service struct {
	writer  RecordWriter
	records records.Reader
	live    func() []records.LiveSession
	actions chan<- agentfeed.Action

	dispatcher *dispatcher
	workspaces WorkspaceOptions

	// writes lets one operation at a time read the records and then change
	// them, so a rule that it checked still holds when it writes.
	writes sync.Mutex
}

var _ agentfeed.Ops = (*Service)(nil)

// New returns a Service on the seams of opts.
func New(opts Options) *Service {
	live := opts.Live
	if live == nil {
		live = func() []records.LiveSession { return nil }
	}

	return &Service{
		writer:     opts.Writer,
		records:    opts.Records,
		live:       live,
		actions:    opts.Actions,
		dispatcher: newDispatcher(opts),
		workspaces: opts.Workspaces.withDefaults(),
	}
}

// Call runs the operation op with args. client is the multiplexer client that
// an operation moves; empty is the client of the TUI.
func (s *Service) Call(ctx context.Context, op string, args json.RawMessage, client string) (any, *agentfeed.OpError) {
	switch op {
	case OpLink:
		return s.link(ctx, args)
	case OpJump:
		return s.jump(ctx, args, client)
	case OpDispatch:
		return s.dispatcher.call(ctx, args)
	case OpWorkspaceCreate:
		return s.createWorkspace(args)
	}
	return nil, agentfeed.UnknownOp(op)
}

// sessions returns the records joined with the sessions that run now.
func (s *Service) sessions() (records.Sessions, *agentfeed.OpError) {
	if s.writer == nil || s.records == nil {
		return records.Sessions{}, noRecords()
	}

	sessions, err := records.LoadSessions(s.records, s.live())
	if err != nil {
		return records.Sessions{}, agentfeed.NewOpError(CodeInternal, agentfeed.ClassFailed, "cannot read the session records: "+err.Error())
	}
	return sessions, nil
}

// noRecords is the error of an operation on the session records in a TUI
// that has none.
func noRecords() *agentfeed.OpError {
	failed := agentfeed.NewOpError(CodeInternal, agentfeed.ClassFailed, "this cogitator runs with no session records")
	failed.Hint = "the log of cogitator tells why"
	return failed
}

func badArgs(message string) *agentfeed.OpError {
	return agentfeed.NewOpError(CodeBadArgs, agentfeed.ClassUsage, message)
}

// handleError returns the error of a handle that names no one session.
func handleError(err error) *agentfeed.OpError {
	var ambiguous *records.AmbiguousError
	if !errors.As(err, &ambiguous) {
		unknown := agentfeed.NewOpError(CodeUnknownHandle, agentfeed.ClassNotFound, "no session has this handle")
		unknown.Hint = "a handle is <harness>:<session-id> or an absolute directory"
		return unknown
	}

	failed := agentfeed.NewOpError(CodeAmbiguousHandle, agentfeed.ClassAmbiguous, "the directory has more than one live session")
	failed.Hint = "use the handle of one candidate"
	for _, candidate := range ambiguous.Candidates {
		failed.Candidates = appendCandidate(failed.Candidates, candidate)
	}
	return failed
}

// candidateOf returns the short row of a session, for the candidates of an
// error.
func candidateOf(row records.Row) records.Candidate {
	candidate := records.Candidate{
		Handle:    row.Handle,
		Dir:       row.Dir,
		Name:      row.Name,
		Purpose:   row.Purpose,
		UpdatedAt: row.UpdatedAt,
	}
	if row.Live != nil {
		candidate.Live = &records.CandidateLive{Group: row.Live.Group}
	}
	return candidate
}

func appendCandidate(candidates []json.RawMessage, candidate records.Candidate) []json.RawMessage {
	encoded, err := json.Marshal(candidate)
	if err != nil {
		// A Candidate holds only strings, so this cannot happen.
		return candidates
	}
	return append(candidates, encoded)
}
