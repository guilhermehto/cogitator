package control

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/guilhermehto/cogitator/internal/agentfeed"
)

const jobRetention = 10 * time.Minute

// jobClock is a clock that a test moves.
type jobClock struct {
	nanos atomic.Int64
}

func (c *jobClock) now() time.Time {
	return time.Unix(0, c.nanos.Load())
}

func (c *jobClock) advance(by time.Duration) {
	c.nanos.Add(int64(by))
}

func newTestJobs(maxRunning int) (*jobs, *jobClock) {
	clock := &jobClock{}
	return newJobs(maxRunning, jobRetention, clock.now), clock
}

// heldRun is the work of a job that ends when the test releases it. It
// counts how many times it ran.
type heldRun struct {
	release chan struct{}
	runs    atomic.Int32
}

func newHeldRun() *heldRun {
	return &heldRun{release: make(chan struct{})}
}

func (r *heldRun) run() (Receipt, *agentfeed.OpError) {
	r.runs.Add(1)
	<-r.release
	return Receipt{Outcome: OutcomeCreated}, nil
}

func mustStart(t *testing.T, registry *jobs, key string, claims []string, run func() (Receipt, *agentfeed.OpError)) *job {
	t.Helper()

	started, failed := registry.start(key, claims, run)
	if failed != nil {
		t.Fatalf("start %s: %+v", key, failed)
	}
	return started
}

func expired() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

func assertRetryError(t *testing.T, failed *agentfeed.OpError, wantCode string) {
	t.Helper()

	if failed == nil || failed.Code != wantCode || failed.Class != agentfeed.ClassRetry || failed.Retry != agentfeed.RetrySameCommand {
		t.Errorf("error = %+v, want %s of class retry with retry same_command", failed, wantCode)
	}
}

func TestJobs_ASecondStartWithTheKeyOfAJobAttachesToIt(t *testing.T) {
	registry, _ := newTestJobs(4)
	work := newHeldRun()
	first := mustStart(t, registry, "task:beads:abc", nil, work.run)

	second := mustStart(t, registry, "task:beads:abc", nil, work.run)
	close(work.release)
	receipt, failed := registry.wait(context.Background(), second)

	if second != first || work.runs.Load() != 1 {
		t.Errorf("second start gave another job or ran the work %d times, want the first job and one run", work.runs.Load())
	}
	if failed != nil || receipt.Outcome != OutcomeCreated {
		t.Errorf("result = %+v, %+v, want the receipt of the job", receipt, failed)
	}
}

func TestJobs_RefusesANewJobWhileTheLimitOfJobsRuns(t *testing.T) {
	registry, _ := newTestJobs(2)
	work := newHeldRun()
	first := mustStart(t, registry, "a", nil, work.run)
	mustStart(t, registry, "b", nil, work.run)

	_, failed := registry.start("c", nil, work.run)

	assertRetryError(t, failed, CodeBusy)

	close(work.release)
	<-first.done
	third := mustStart(t, registry, "c", nil, work.run)
	if _, failed := registry.wait(context.Background(), third); failed != nil {
		t.Errorf("job after the first one finished: %+v, want a result", failed)
	}
}

func TestJobs_RefusesAJobForThePlaceOrTheTaskOfAJobThatRuns(t *testing.T) {
	registry, _ := newTestJobs(4)
	work := newHeldRun()
	holder := mustStart(t, registry, "attempt-1", []string{"dir:/wt/web-PAY-12", "task:beads:abc"}, work.run)

	_, failed := registry.start("attempt-2", []string{"dir:/wt/web-other", "task:beads:abc"}, work.run)

	assertRetryError(t, failed, CodeBusy)

	close(work.release)
	<-holder.done
	if work.runs.Load() != 1 {
		t.Errorf("the work ran %d times, want one run: the second job must not start", work.runs.Load())
	}
	mustStart(t, registry, "attempt-2", []string{"dir:/wt/web-other", "task:beads:abc"}, work.run)
}

func TestJobs_ACallerThatEndsFirstGetsPendingAndALaterCallerGetsTheResult(t *testing.T) {
	registry, _ := newTestJobs(4)
	work := newHeldRun()
	running := mustStart(t, registry, "a", nil, work.run)

	_, failed := registry.wait(expired(), running)

	assertRetryError(t, failed, CodePending)

	close(work.release)
	<-running.done
	kept, found := registry.find("a")
	if !found || kept != running {
		t.Fatalf("find = %v, %v, want the finished job: no caller took its result", kept, found)
	}

	receipt, failed := registry.wait(expired(), kept)
	if failed != nil || receipt.Outcome != OutcomeCreated {
		t.Errorf("result = %+v, %+v, want the receipt also for a caller with no time left", receipt, failed)
	}
	if _, found := registry.find("a"); found {
		t.Error("the job is still there after a caller took its result")
	}
}

func TestJobs_DropsAResultThatNoCallerTookInTheRetention(t *testing.T) {
	registry, clock := newTestJobs(4)
	work := newHeldRun()
	close(work.release)
	finished := mustStart(t, registry, "a", nil, work.run)
	<-finished.done

	clock.advance(jobRetention - time.Second)
	if _, found := registry.find("a"); !found {
		t.Fatal("the result is gone before the retention ended")
	}

	clock.advance(time.Second)
	if _, found := registry.find("a"); found {
		t.Error("the result is still there after the retention")
	}
}
