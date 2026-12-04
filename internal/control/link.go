package control

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/guilhermehto/cogitator/internal/agentfeed"
	"github.com/guilhermehto/cogitator/internal/records"
)

// OpLink sets the task and the purpose of one session. Its arguments are a
// LinkArgs and its result is a LinkResult.
const OpLink = "link"

// LinkArgs tells what the operation link changes.
type LinkArgs struct {
	Handle string `json:"handle"`
	// Task is the new task. The zero value keeps the stored task. The service
	// does not interpret the tracker or the ID.
	Task records.Task `json:"task"`
	// ClearTask removes the stored task.
	ClearTask bool `json:"clear_task"`
	// Purpose is the new purpose. An empty text keeps the stored purpose.
	Purpose string `json:"purpose"`
}

// LinkResult is the session after the link.
type LinkResult struct {
	Session records.Row `json:"session"`
}

// Validate reports why the arguments cannot be a link. The shape of the task
// is the rule of the record store, so the store checks it.
func (a LinkArgs) Validate() error {
	setsTask := a.Task != (records.Task{})

	switch {
	case a.Handle == "":
		return errors.New("a link needs the handle of a session")
	case setsTask && a.ClearTask:
		return errors.New("a link cannot set a task and clear the task")
	case !setsTask && !a.ClearTask && a.Purpose == "":
		return errors.New("a link needs a task, a purpose or a clear of the task")
	}
	return nil
}

func (a LinkArgs) update() records.LinkUpdate {
	var update records.LinkUpdate

	switch {
	case a.ClearTask:
		update.Task = &records.Task{}
	case a.Task != (records.Task{}):
		update.Task = &a.Task
	}
	if a.Purpose != "" {
		update.Purpose = &a.Purpose
	}
	return update
}

func (s *Service) link(ctx context.Context, raw json.RawMessage) (any, *agentfeed.OpError) {
	var args LinkArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, badArgs("the arguments of link are not a JSON object of its fields")
	}
	if err := args.Validate(); err != nil {
		return nil, badArgs(err.Error())
	}
	if s.writer == nil {
		return nil, noRecords()
	}

	s.writes.Lock()
	defer s.writes.Unlock()

	sessions, failed := s.sessions()
	if failed != nil {
		return nil, failed
	}

	target, err := sessions.Resolve(args.Handle)
	if err != nil {
		return nil, handleError(err)
	}
	if failed := s.refuseDuplicateTask(sessions, target, args.Task); failed != nil {
		return nil, failed
	}

	linked, err := s.writer.Link(ctx, target.Key(), args.update())
	if err != nil {
		return nil, linkError(err)
	}

	// The row of a session can show the intent of another record, so it comes
	// from the records as they are after the write.
	sessions, failed = s.sessions()
	if failed != nil {
		return nil, failed
	}
	return LinkResult{Session: sessions.Row(linked)}, nil
}

// refuseDuplicateTask returns an error when a session in another directory
// that still exists holds task: one task has one place of work. Sessions in
// the directory of target can share its task.
func (s *Service) refuseDuplicateTask(sessions records.Sessions, target records.Record, task records.Task) *agentfeed.OpError {
	if task == (records.Task{}) {
		return nil
	}

	holders, err := s.records.ByTask(task.Tracker, task.ID)
	if err != nil {
		return agentfeed.NewOpError(CodeInternal, agentfeed.ClassFailed, "cannot read the session records: "+err.Error())
	}

	for _, holder := range holders {
		row := sessions.Row(holder)
		if holder.Dir == target.Dir || !row.DirExists {
			continue
		}

		refused := agentfeed.NewOpError(CodeDuplicateTask, agentfeed.ClassRefused, "a session in another directory holds this task")
		refused.Hint = "continue in the candidate, or clear its task first"
		refused.Candidates = encodeCandidates([]records.Candidate{records.CandidateOf(row)})
		return refused
	}
	return nil
}

func linkError(err error) *agentfeed.OpError {
	switch {
	case errors.Is(err, records.ErrInvalidTask):
		return badArgs("a task needs a tracker of 1 to 32 characters from a-z, 0-9, _ and -, and an ID of 1 to 128 characters with no space")
	case errors.Is(err, records.ErrNotFound):
		return handleError(err)
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		// The writer can still do the link later. The same link gives the
		// same record, so the caller can send it again.
		return agentfeed.NewOpError(CodeBusy, agentfeed.ClassRetry, "the record writer did not finish in time")
	}
	return agentfeed.NewOpError(CodeWriteFailed, agentfeed.ClassFailed, "cannot write the record: "+err.Error())
}
