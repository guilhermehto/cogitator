package control

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/guilhermehto/cogitator/internal/agentfeed"
)

// CodePending is the code of a dispatch that still runs when the time of its
// caller ends.
const CodePending = "pending"

// job is one dispatch that runs, or one that finished and whose result no
// caller took yet.
type job struct {
	key string
	// claims name the place and the task that the job makes a session for.
	claims []string
	done   chan struct{}

	// The fields below are set before done closes. A caller reads the result
	// only after done closed; finishedAt is guarded by the lock of jobs.
	receipt    Receipt
	failed     *agentfeed.OpError
	finishedAt time.Time
}

func (j *job) hasFinished() bool {
	select {
	case <-j.done:
		return true
	default:
		return false
	}
}

// jobs holds the dispatches by key, so a caller that repeats a command gets
// the dispatch that it started and no second one. A job outlives the call
// that started it: the call can end with the error pending, and a later call
// with the same key gets the result.
type jobs struct {
	maxRunning int
	// retention is how long a result waits for a caller.
	retention time.Duration
	now       func() time.Time

	mu    sync.Mutex
	byKey map[string]*job
}

func newJobs(maxRunning int, retention time.Duration, now func() time.Time) *jobs {
	return &jobs{maxRunning: maxRunning, retention: retention, now: now, byKey: map[string]*job{}}
}

// find returns the job with key.
func (j *jobs) find(key string) (*job, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()

	j.dropExpired()
	found, exists := j.byKey[key]
	return found, exists
}

// start returns the job with key. When there is none, it starts run on its
// own goroutine as that job. It refuses a new job with the error busy when
// maxRunning jobs run, or when a job that runs holds one of claims: two jobs
// must not make a session for one place or one task.
func (j *jobs) start(key string, claims []string, run func() (Receipt, *agentfeed.OpError)) (*job, *agentfeed.OpError) {
	j.mu.Lock()
	defer j.mu.Unlock()

	j.dropExpired()
	if existing, exists := j.byKey[key]; exists {
		return existing, nil
	}
	if failed := j.refuse(claims); failed != nil {
		return nil, failed
	}

	started := &job{key: key, claims: claims, done: make(chan struct{})}
	j.byKey[key] = started

	go func() {
		receipt, failed := run()

		j.mu.Lock()
		started.receipt, started.failed = receipt, failed
		started.finishedAt = j.now()
		j.mu.Unlock()

		close(started.done)
	}()
	return started, nil
}

// refuse tells why no new job with claims can start now. The caller holds
// the lock.
func (j *jobs) refuse(claims []string) *agentfeed.OpError {
	running := 0
	for _, other := range j.byKey {
		if !other.finishedAt.IsZero() {
			continue
		}

		running++
		holdsClaim := slices.ContainsFunc(claims, func(claim string) bool {
			return slices.Contains(other.claims, claim)
		})
		if holdsClaim {
			return busy("another dispatch for this place or this task runs now")
		}
	}

	if running >= j.maxRunning {
		return busy("the TUI runs as many dispatches as it can")
	}
	return nil
}

func busy(message string) *agentfeed.OpError {
	failed := agentfeed.NewOpError(CodeBusy, agentfeed.ClassRetry, message)
	failed.Hint = "run the same command again in some seconds"
	return failed
}

// wait returns the result of running. When ctx ends first, the job continues
// and the caller gets the error pending. A result that a caller got is not
// kept: the next call with the key of the job asks the session records, which
// then know the session.
func (j *jobs) wait(ctx context.Context, running *job) (Receipt, *agentfeed.OpError) {
	select {
	case <-running.done:
	case <-ctx.Done():
		if !running.hasFinished() {
			pending := agentfeed.NewOpError(CodePending, agentfeed.ClassRetry, "the dispatch still runs")
			pending.Hint = "run the same command again to get its receipt"
			return Receipt{}, pending
		}
	}

	j.mu.Lock()
	if j.byKey[running.key] == running {
		delete(j.byKey, running.key)
	}
	j.mu.Unlock()

	return running.receipt, running.failed
}

// dropExpired removes the results that waited longer than retention for a
// caller. The caller holds the lock.
func (j *jobs) dropExpired() {
	now := j.now()
	for key, kept := range j.byKey {
		if !kept.finishedAt.IsZero() && now.Sub(kept.finishedAt) >= j.retention {
			delete(j.byKey, key)
		}
	}
}
