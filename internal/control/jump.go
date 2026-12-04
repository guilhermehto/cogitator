package control

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"

	"github.com/guilhermehto/cogitator/internal/agentfeed"
	"github.com/guilhermehto/cogitator/internal/pathnorm"
	"github.com/guilhermehto/cogitator/internal/records"
)

// OpJump moves the multiplexer client to one session: it focuses a session
// that runs, and resumes a stopped one in its directory. Its arguments are a
// JumpArgs and its result is a JumpResult.
const OpJump = "jump"

// The outcomes of a jump.
const (
	// OutcomeFocused means the client moved to a session, or to a window,
	// that ran already.
	OutcomeFocused = "focused"
	// OutcomeResumed means the harness started again with the session.
	OutcomeResumed = "resumed"
)

// JumpArgs names the session of a jump.
type JumpArgs struct {
	Handle string `json:"handle"`
}

// JumpResult tells where the client went.
type JumpResult struct {
	Outcome string `json:"outcome"`
	Handle  string `json:"handle"`
	Dir     string `json:"dir"`
}

func (s *Service) jump(ctx context.Context, raw json.RawMessage, client string) (any, *agentfeed.OpError) {
	var args JumpArgs
	if err := json.Unmarshal(raw, &args); err != nil || args.Handle == "" {
		return nil, badArgs("a jump needs the handle of a session")
	}

	sessions, failed := s.sessions()
	if failed != nil {
		return nil, failed
	}

	session, err := sessions.Resolve(args.Handle)
	if errors.Is(err, records.ErrNotFound) {
		return s.focusUnrecorded(args.Handle, client)
	}
	if err != nil {
		return nil, handleError(err)
	}

	row := sessions.Row(session)
	switch {
	case row.Live != nil:
		return s.focus(row.Live.AgentID, client, JumpResult{Handle: row.Handle, Dir: row.Dir})
	case !row.DirExists:
		gone := agentfeed.NewOpError(CodeDirGone, agentfeed.ClassRefused, "the directory of the session does not exist")
		gone.Hint = "`cogitator sessions show` with this handle still tells what the session did"
		return nil, gone
	}
	return s.resume(ctx, session, client)
}

// focusUnrecorded focuses the one session that runs under handle and has no
// record. A harness that cogitator keeps no records for has only such
// sessions.
func (s *Service) focusUnrecorded(handle, client string) (any, *agentfeed.OpError) {
	names := liveMatcher(handle)

	var named []records.LiveSession
	for _, session := range s.live() {
		if names(session) {
			named = append(named, session)
		}
	}

	switch len(named) {
	case 0:
		return nil, handleError(records.ErrNotFound)
	case 1:
		return s.focus(named[0].AgentID, client, JumpResult{Handle: liveHandle(named[0]), Dir: named[0].Dir})
	}

	candidates := make([]records.Candidate, 0, len(named))
	for _, session := range named {
		candidates = append(candidates, records.Candidate{
			Handle: liveHandle(session),
			Dir:    session.Dir,
			Live:   &records.CandidateLive{Group: session.Group},
		})
	}
	return nil, handleError(&records.AmbiguousError{Candidates: candidates})
}

// liveMatcher reports whether a session that runs is one that handle names:
// a directory names each session in it, and <harness>:<session-id> names the
// session with that ID.
func liveMatcher(handle string) func(records.LiveSession) bool {
	if !filepath.IsAbs(handle) {
		return func(session records.LiveSession) bool {
			return session.SessionID != "" && liveHandle(session) == handle
		}
	}

	dir, err := pathnorm.Canonical(handle)
	if err != nil {
		return func(records.LiveSession) bool { return false }
	}
	return func(session records.LiveSession) bool {
		sessionDir, err := pathnorm.Canonical(session.Dir)
		return err == nil && sessionDir == dir
	}
}

// liveHandle returns the handle of a session that has no record. A session
// that has no ID yet has only its directory as a handle.
func liveHandle(session records.LiveSession) string {
	if session.SessionID == "" {
		return session.Dir
	}
	return records.Key{Harness: session.Harness, SessionID: session.SessionID}.String()
}

func (s *Service) focus(agentID, client string, result JumpResult) (any, *agentfeed.OpError) {
	action := agentfeed.Action{Kind: agentfeed.ActionFocus, AgentID: agentID, Client: client}
	if failed := s.enqueue(action); failed != nil {
		return nil, failed
	}

	result.Outcome = OutcomeFocused
	return result, nil
}

// resume asks the TUI to launch the harness of session with its session ID,
// in the directory of the session, and waits for the launch until ctx ends.
func (s *Service) resume(ctx context.Context, session records.Record, client string) (any, *agentfeed.OpError) {
	reply := make(chan agentfeed.ActionResult, 1)
	action := agentfeed.Action{
		Kind:   agentfeed.ActionJump,
		Client: client,
		Target: agentfeed.Target{
			Dir:       session.Dir,
			Name:      windowName(session),
			Harness:   string(session.Harness),
			SessionID: session.SessionID,
		},
		Reply: reply,
	}
	if failed := s.enqueue(action); failed != nil {
		return nil, failed
	}

	select {
	case launch := <-reply:
		return resumeResult(session, launch)
	case <-ctx.Done():
		// The TUI can still run the launch later. A second jump then finds the
		// session or its window, so the caller can send it again.
		return nil, agentfeed.NewOpError(CodeBusy, agentfeed.ClassRetry, "the TUI did not finish the launch in time")
	}
}

func resumeResult(session records.Record, launch agentfeed.ActionResult) (any, *agentfeed.OpError) {
	if launch.Err != nil {
		return nil, agentfeed.NewOpError(CodeLaunchFailed, agentfeed.ClassFailed, "cannot launch the session: "+launch.Err.Error())
	}

	result := JumpResult{Outcome: OutcomeFocused, Handle: session.Key().String(), Dir: session.Dir}
	if launch.Launched {
		result.Outcome = OutcomeResumed
	}
	return result, nil
}

// windowName returns the window name for a session in a directory that the
// TUI does not manage. It never holds text of the session.
func windowName(session records.Record) string {
	if session.Name != "" {
		return session.Name
	}
	return filepath.Base(session.Dir)
}

// enqueue gives action to the TUI. It never waits for room in the queue.
func (s *Service) enqueue(action agentfeed.Action) *agentfeed.OpError {
	if s.actions == nil {
		return agentfeed.NewOpError(CodeInternal, agentfeed.ClassFailed, "this cogitator takes no action from its feed")
	}

	select {
	case s.actions <- action:
		return nil
	default:
		return agentfeed.NewOpError(CodeBusy, agentfeed.ClassRetry, "the action queue of the TUI is full")
	}
}
