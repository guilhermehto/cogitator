package agentfeed

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/guilhermehto/cogitator/internal/installkit"
	"github.com/guilhermehto/cogitator/internal/settings"
)

const (
	pointerFilename = "runtime.json"
	pointerSchema   = 1
)

// pointer is the runtime.json document: where the running TUI serves the feed.
type pointer struct {
	Schema     int    `json:"schema"`
	PID        int    `json:"pid"`
	StartedAt  string `json:"started_at"`
	Version    string `json:"version"`
	Protocol   int    `json:"protocol"`
	FeedSocket string `json:"feed_socket"`
}

func pointerPath() (string, error) {
	dir, err := settings.StateDir()
	if err != nil {
		return "", err
	}

	return filepath.Join(dir, pointerFilename), nil
}

func readPointer(path string) (pointer, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return pointer{}, err
	}

	var published pointer
	if err := json.Unmarshal(data, &published); err != nil {
		return pointer{}, err
	}

	return published, nil
}

// Publish records sockPath in the state directory, so a process whose runtime
// directory differs from the TUI's still finds the feed: a sandboxed shell has
// its own temp directory. The returned func withdraws the pointer.
func Publish(sockPath, version string) (withdraw func(), err error) {
	path, err := pointerPath()
	if err != nil {
		return func() {}, err
	}

	feedSocket, err := filepath.Abs(sockPath)
	if err != nil {
		return func() {}, fmt.Errorf("agentfeed: resolve socket path: %w", err)
	}

	published := pointer{
		Schema:     pointerSchema,
		PID:        os.Getpid(),
		StartedAt:  time.Now().UTC().Format(time.RFC3339),
		Version:    version,
		Protocol:   protocolVersion,
		FeedSocket: feedSocket,
	}
	data, err := json.Marshal(published)
	if err != nil {
		return func() {}, fmt.Errorf("agentfeed: encode runtime pointer: %w", err)
	}

	if err := installkit.WriteFileAtomic(path, data, 0o600); err != nil {
		return func() {}, fmt.Errorf("agentfeed: write runtime pointer: %w", err)
	}

	return func() { withdrawPointer(path, published.PID) }, nil
}

// withdrawPointer leaves in place a pointer that another TUI wrote since.
func withdrawPointer(path string, pid int) {
	current, err := readPointer(path)
	if err == nil && current.PID != pid {
		return
	}

	os.Remove(path) //nolint:errcheck // best-effort unlink
}

// Locate returns the feed socket the running TUI published, else the default
// path. It does not dial: a pointer left by a dead TUI names a socket that
// refuses the connection.
func Locate() string {
	path, err := pointerPath()
	if err != nil {
		return SocketPath()
	}

	published, err := readPointer(path)
	if err != nil || published.Schema != pointerSchema || !filepath.IsAbs(published.FeedSocket) {
		return SocketPath()
	}

	return published.FeedSocket
}

// DialState says whether a TUI serves the feed socket.
type DialState string

const (
	// Running means the socket accepted a connection.
	Running DialState = "running"

	// NotRunning means no TUI listens on the socket.
	NotRunning DialState = "not_running"

	// Unreachable means this process may not connect to the socket, as in a
	// sandbox. SocketPath names the socket to allow.
	Unreachable DialState = "unreachable"
)

// SocketPath returns the socket the client dials.
func (c Client) SocketPath() string {
	return c.sockPath
}

// Probe dials the feed socket once and classifies the result. The dial is the
// only evidence it uses: it never signals the TUI's process.
func (c Client) Probe(ctx context.Context) DialState {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", c.sockPath)
	if err != nil {
		return dialState(err)
	}
	conn.Close()

	return Running
}

func dialState(dialErr error) DialState {
	// fs.ErrPermission matches both EPERM and EACCES.
	if errors.Is(dialErr, fs.ErrPermission) {
		return Unreachable
	}

	return NotRunning
}
