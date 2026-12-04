package agentfeed

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/guilhermehto/cogitator/internal/hookipc"
)

// opCall is what one call of an operation got.
type opCall struct {
	op       string
	args     string
	client   string
	timeLeft time.Duration
}

// fakeOps answers each operation with result or failed, after hold.
type fakeOps struct {
	result any
	failed *OpError
	// hold is how long a call takes. It does not end with the context.
	hold  time.Duration
	calls chan opCall
}

func newFakeOps() *fakeOps {
	return &fakeOps{calls: make(chan opCall, 1)}
}

func (f *fakeOps) Call(ctx context.Context, op string, args json.RawMessage, client string) (any, *OpError) {
	deadline, _ := ctx.Deadline()
	f.calls <- opCall{op: op, args: string(args), client: client, timeLeft: time.Until(deadline)}

	time.Sleep(f.hold)
	return f.result, f.failed
}

func startOpsServer(t *testing.T, ops Ops) (Client, string) {
	t.Helper()

	path := shortSockPath(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	cleanup, err := ServeWith(ctx, path, &Holder{}, make(chan Action, 1), ops, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("ServeWith: %v", err)
	}
	t.Cleanup(cleanup)

	return NewClientAt(path), path
}

// assertTimeLeft checks that a call got want to finish, less the time that
// the request took to reach it.
func assertTimeLeft(t *testing.T, got, want time.Duration) {
	t.Helper()

	const transit = 900 * time.Millisecond
	if got > want || got < want-transit {
		t.Errorf("the operation got %v to finish, want %v", got, want)
	}
}

func TestDoGivesTheOperationItsArgsAndReturnsItsResult(t *testing.T) {
	ops := newFakeOps()
	ops.result = map[string]string{"outcome": "linked"}
	client, _ := startOpsServer(t, ops)

	result, err := client.Do(context.Background(), "x", json.RawMessage(`{"handle":"claude-code:abc"}`), 3*time.Second)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}

	if string(result) != `{"outcome":"linked"}` {
		t.Errorf("result = %s, want the result of the operation", result)
	}

	call := <-ops.calls
	if call.op != "x" || call.args != `{"handle":"claude-code:abc"}` {
		t.Errorf("the operation got op %q and args %s, want those of the request", call.op, call.args)
	}
	assertTimeLeft(t, call.timeLeft, 3*time.Second)
}

func TestServerBoundsTheTimeOfAnOperation(t *testing.T) {
	cases := []struct {
		name    string
		request string
		want    time.Duration
	}{
		{"no time asked", `{"version":2,"op":"x"}`, 10 * time.Second},
		{"less than the minimum", `{"version":2,"op":"x","wait_ms":1}`, time.Second},
		{"inside the limits", `{"version":2,"op":"x","wait_ms":5000}`, 5 * time.Second},
		{"more than the maximum", `{"version":2,"op":"x","wait_ms":600000}`, 120 * time.Second},
		{"too large for a duration", `{"version":2,"op":"x","wait_ms":9223372036854775807}`, 120 * time.Second},
		{"negative", `{"version":2,"op":"x","wait_ms":-5}`, 10 * time.Second},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ops := newFakeOps()
			_, path := startOpsServer(t, ops)

			if _, err := hookipc.Call(context.Background(), path, []byte(tc.request)); err != nil {
				t.Fatalf("Call: %v", err)
			}

			assertTimeLeft(t, (<-ops.calls).timeLeft, tc.want)
		})
	}
}

func TestServerGivesTheOperationTheClientOfTheRequest(t *testing.T) {
	ops := newFakeOps()
	_, path := startOpsServer(t, ops)

	if _, err := hookipc.Call(context.Background(), path, []byte(`{"version":2,"op":"x","client":"/dev/ttys001"}`)); err != nil {
		t.Fatalf("Call: %v", err)
	}

	if call := <-ops.calls; call.client != "/dev/ttys001" {
		t.Errorf("the operation got client %q, want /dev/ttys001", call.client)
	}
}

func TestDoReturnsTheErrorOfTheOperation(t *testing.T) {
	ops := newFakeOps()
	ops.failed = NewOpError("duplicate_task", ClassRefused, "a session in another directory holds this task")
	ops.failed.Hint = "continue in the candidate"
	ops.failed.Candidates = []json.RawMessage{json.RawMessage(`{"handle":"claude-code:other"}`)}
	client, _ := startOpsServer(t, ops)

	_, err := client.Do(context.Background(), "x", nil, 0)

	var got *OpError
	if !errors.As(err, &got) {
		t.Fatalf("err = %v, want an *OpError", err)
	}
	if got.Code != "duplicate_task" || got.Class != ClassRefused || got.Hint != "continue in the candidate" || got.Retry != RetryNone {
		t.Errorf("error = %+v, want the error of the operation", got)
	}
	if len(got.Candidates) != 1 || string(got.Candidates[0]) != `{"handle":"claude-code:other"}` {
		t.Errorf("candidates = %s, want the candidate of the operation", got.Candidates)
	}
}

func TestServerRepeatsTheMessageOfAnOperationErrorForOldClients(t *testing.T) {
	ops := newFakeOps()
	ops.failed = NewOpError("busy", ClassRetry, "the record writer did not finish in time")
	_, path := startOpsServer(t, ops)

	raw, err := hookipc.Call(context.Background(), path, []byte(`{"version":2,"op":"x"}`))
	if err != nil {
		t.Fatalf("Call: %v", err)
	}

	var reply struct {
		Error string `json:"error"`
		Err   struct {
			Retry string `json:"retry"`
		} `json:"err"`
	}
	if err := json.Unmarshal(raw, &reply); err != nil {
		t.Fatal(err)
	}
	if reply.Error != "the record writer did not finish in time" || reply.Err.Retry != RetrySameCommand {
		t.Errorf("reply = %s, want the message in error and retry same_command", raw)
	}
}

func TestDoReportsATUIWithoutTheOperationAsOutdated(t *testing.T) {
	client, path, _ := startServer(t, twoAgents(), 1)

	raw, err := hookipc.Call(context.Background(), path, []byte(`{"version":2,"op":"x","args":{"handle":"h"},"wait_ms":1000}`))
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	if !strings.Contains(string(raw), `"error":"unknown op x"`) {
		t.Errorf("reply = %s, want the error unknown op x", raw)
	}

	_, err = client.Do(context.Background(), "x", json.RawMessage(`{"handle":"h"}`), time.Second)

	var got *OpError
	if !errors.As(err, &got) || got.Code != CodeOutdated || got.Class != ClassUnavailable || got.Hint == "" {
		t.Errorf("err = %v, want an *OpError with the code %s and a hint", err, CodeOutdated)
	}
}

func TestDoReportsNotRunningWithoutServer(t *testing.T) {
	client := NewClientAt(shortSockPath(t))

	if _, err := client.Do(context.Background(), "x", nil, 0); !errors.Is(err, ErrNotRunning) {
		t.Errorf("err = %v, want ErrNotRunning", err)
	}
}

func TestDoReportsUnreachableWithoutPermission(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}

	// A short directory keeps the socket path under the sun_path limit.
	dir, err := os.MkdirTemp("", "feed")
	if err != nil {
		t.Fatalf("create socket dir: %v", err)
	}
	t.Cleanup(func() { os.Remove(dir) })
	if err := os.Chmod(dir, 0o000); err != nil {
		t.Fatalf("lock socket dir: %v", err)
	}

	client := NewClientAt(filepath.Join(dir, "feed.sock"))

	if _, err := client.Do(context.Background(), "x", nil, 0); !errors.Is(err, ErrUnreachable) {
		t.Errorf("err = %v, want ErrUnreachable", err)
	}
}

func TestDoGivesUpWhenTheOperationRunsPastItsTime(t *testing.T) {
	t.Parallel()

	ops := newFakeOps()
	ops.hold = 4 * time.Second
	client, _ := startOpsServer(t, ops)
	started := time.Now()

	_, err := client.Do(context.Background(), "x", nil, time.Second)

	waited := time.Since(started)
	if err == nil || waited < 3*time.Second || waited > 4500*time.Millisecond {
		t.Errorf("Do returned %v after %v, want an error 2 s after the 1 s of the operation", err, waited)
	}
}
