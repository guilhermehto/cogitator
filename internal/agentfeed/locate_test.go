package agentfeed

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// useStateDir points the runtime pointer at an empty state directory and
// returns the pointer's path.
func useStateDir(t *testing.T) string {
	t.Helper()

	stateHome := t.TempDir()
	t.Setenv("XDG_STATE_HOME", stateHome)

	return filepath.Join(stateHome, "cogitator", "runtime.json")
}

func writePointerFile(t *testing.T, path, content string) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("create state dir: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write pointer: %v", err)
	}
}

func publish(t *testing.T, sockPath string) (withdraw func()) {
	t.Helper()

	withdraw, err := Publish(sockPath, "1.2.3")
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}

	return withdraw
}

func TestLocateReturnsPublishedSocket(t *testing.T) {
	useStateDir(t)
	publish(t, "/run/user/501/cogitator-feed.sock")

	if got := Locate(); got != "/run/user/501/cogitator-feed.sock" {
		t.Fatalf("Locate() = %q, want the published socket", got)
	}
}

func TestLocateFallsBackToDefaultSocketWithoutPointer(t *testing.T) {
	useStateDir(t)

	if got := Locate(); got != SocketPath() {
		t.Fatalf("Locate() = %q, want %q", got, SocketPath())
	}
}

func TestLocateIgnoresUnusablePointer(t *testing.T) {
	tests := map[string]string{
		"malformed":       `{"schema":1,"feed_socket":`,
		"unknown schema":  `{"schema":2,"feed_socket":"/run/feed.sock"}`,
		"no socket":       `{"schema":1}`,
		"relative socket": `{"schema":1,"feed_socket":"feed.sock"}`,
	}

	for name, content := range tests {
		t.Run(name, func(t *testing.T) {
			writePointerFile(t, useStateDir(t), content)

			if got := Locate(); got != SocketPath() {
				t.Fatalf("Locate() = %q, want %q", got, SocketPath())
			}
		})
	}
}

func TestPublishWritesOwnerOnlyPointer(t *testing.T) {
	path := useStateDir(t)
	before := time.Now().UTC().Truncate(time.Second)
	publish(t, "/run/user/501/cogitator-feed.sock")

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat pointer: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Errorf("pointer mode = %o, want 600", mode)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read pointer: %v", err)
	}
	var got struct {
		Schema     int       `json:"schema"`
		PID        int       `json:"pid"`
		StartedAt  time.Time `json:"started_at"`
		Version    string    `json:"version"`
		Protocol   int       `json:"protocol"`
		FeedSocket string    `json:"feed_socket"`
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("decode pointer %s: %v", data, err)
	}

	if got.Schema != 1 || got.Protocol != 2 || got.Version != "1.2.3" || got.FeedSocket != "/run/user/501/cogitator-feed.sock" {
		t.Errorf("pointer = %s", data)
	}
	if got.PID != os.Getpid() {
		t.Errorf("pid = %d, want %d", got.PID, os.Getpid())
	}
	if got.StartedAt.Before(before) || got.StartedAt.After(time.Now()) {
		t.Errorf("started_at = %v, want the publish time", got.StartedAt)
	}
}

func TestPublishLeavesNoTempFile(t *testing.T) {
	path := useStateDir(t)
	publish(t, "/run/user/501/cogitator-feed.sock")

	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatalf("read state dir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "runtime.json" {
		t.Fatalf("state dir = %v, want only runtime.json", entries)
	}
}

func TestWithdrawRemovesPointer(t *testing.T) {
	path := useStateDir(t)
	withdraw := publish(t, "/run/user/501/cogitator-feed.sock")

	withdraw()

	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("stat pointer after withdraw: err = %v, want not exist", err)
	}
	if got := Locate(); got != SocketPath() {
		t.Fatalf("Locate() = %q, want %q", got, SocketPath())
	}
}

func TestWithdrawKeepsPointerOfAnotherTUI(t *testing.T) {
	path := useStateDir(t)
	withdraw := publish(t, "/run/user/501/cogitator-feed.sock")
	newer := fmt.Sprintf(`{"schema":1,"pid":%d,"protocol":2,"feed_socket":"/run/newer/cogitator-feed.sock"}`, os.Getpid()+1)
	writePointerFile(t, path, newer)

	withdraw()

	if got := Locate(); got != "/run/newer/cogitator-feed.sock" {
		t.Fatalf("Locate() = %q, want the other TUI's socket", got)
	}
}

func TestNewClientDialsPublishedSocket(t *testing.T) {
	useStateDir(t)
	_, sockPath, _ := startServer(t, twoAgents(), 1)
	publish(t, sockPath)

	client := NewClient()

	if client.SocketPath() != sockPath {
		t.Fatalf("SocketPath() = %q, want %q", client.SocketPath(), sockPath)
	}
	got, err := client.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("List = %+v, want the server's two agents", got)
	}
}

func TestProbeReportsRunningWhenServerAnswers(t *testing.T) {
	client, _, _ := startServer(t, twoAgents(), 1)

	if got := client.Probe(context.Background()); got != Running {
		t.Fatalf("Probe() = %q, want %q", got, Running)
	}
}

func TestProbeReportsNotRunningWithoutSocket(t *testing.T) {
	client := NewClientAt(shortSockPath(t))

	if got := client.Probe(context.Background()); got != NotRunning {
		t.Fatalf("Probe() = %q, want %q", got, NotRunning)
	}
}

func TestProbeReportsNotRunningForSocketNobodyServes(t *testing.T) {
	path := shortSockPath(t)
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	listener.(*net.UnixListener).SetUnlinkOnClose(false)
	listener.Close()

	if got := NewClientAt(path).Probe(context.Background()); got != NotRunning {
		t.Fatalf("Probe() = %q, want %q", got, NotRunning)
	}
}

func TestProbeReportsUnreachableWithoutPermission(t *testing.T) {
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

	if got := client.Probe(context.Background()); got != Unreachable {
		t.Fatalf("Probe() = %q, want %q", got, Unreachable)
	}
}

func TestDialStateFromDialError(t *testing.T) {
	tests := []struct {
		errno syscall.Errno
		want  DialState
	}{
		{syscall.ENOENT, NotRunning},
		{syscall.ECONNREFUSED, NotRunning},
		{syscall.EPERM, Unreachable},
		{syscall.EACCES, Unreachable},
	}

	for _, tt := range tests {
		t.Run(tt.errno.Error(), func(t *testing.T) {
			dialErr := &net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", tt.errno)}

			if got := dialState(dialErr); got != tt.want {
				t.Fatalf("dialState(%v) = %q, want %q", dialErr, got, tt.want)
			}
		})
	}
}
