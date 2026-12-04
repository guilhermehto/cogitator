// Package agentfeed exposes the running TUI's attention-ordered agent list over
// a local socket so short-lived processes (pick, next, --status) can read it
// and request focus/seen actions without taking the single-instance lock. It
// must not import bubbletea or internal/ui.
package agentfeed

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/guilhermehto/cogitator/internal/agents"
	"github.com/guilhermehto/cogitator/internal/harness"
	"github.com/guilhermehto/cogitator/internal/hookipc"
	"github.com/guilhermehto/cogitator/internal/records"
)

const (
	socketFilename = "cogitator-feed.sock"

	// protocolVersion is bumped on any incompatible wire change; a mismatch is
	// reported explicitly rather than guessed around.
	protocolVersion = 2

	// callTimeout keeps pick and next feeling instant when the TUI is wedged.
	callTimeout = 1500 * time.Millisecond
)

const (
	opList  = "list"
	opFocus = "focus"
	opSeen  = "seen"
)

var (
	// ErrNotRunning means no cogitator TUI is serving the feed socket.
	ErrNotRunning = errors.New("cogitator is not running")

	// ErrBusy means the TUI's action queue was full.
	ErrBusy = errors.New("cogitator busy")

	// ErrUnknownAgent means the id matched no agent in the latest list.
	ErrUnknownAgent = errors.New("unknown agent")
)

// ActionKind names what the TUI should do with an agent.
type ActionKind string

const (
	ActionFocus ActionKind = "focus"
	ActionSeen  ActionKind = "seen"
	// ActionJump launches the session of Action.Target in its directory, as a
	// key press in the TUI does, and reports the launch on Action.Reply.
	ActionJump ActionKind = "jump"
)

// Action is a validated request handed to the TUI for asynchronous execution.
type Action struct {
	Kind    ActionKind
	AgentID string
	Client  string
	// Target and Reply belong to ActionJump. Reply has a buffer of 1, so the
	// TUI sends the one result of the launch and never waits for a reader.
	Target Target
	Reply  chan<- ActionResult
}

// Target is the stopped session that an ActionJump resumes.
type Target struct {
	// Dir is the canonical directory that the session ran in.
	Dir string
	// Name is the window name for a directory that the TUI does not manage.
	Name      string
	Harness   string
	SessionID string
}

// ActionResult is what the launch of an ActionJump did.
type ActionResult struct {
	// Launched is true when the launch started the harness. It is false when
	// the window of the directory still ran a process and was only selected.
	Launched bool
	Err      error
}

type request struct {
	Version int    `json:"version"`
	Op      string `json:"op"`
	ID      string `json:"id,omitempty"`
	Client  string `json:"client,omitempty"`
	// Args and WaitMS are for the write operations (see Ops).
	Args   json.RawMessage `json:"args,omitempty"`
	WaitMS int64           `json:"wait_ms,omitempty"`
}

type response struct {
	Version int            `json:"version"`
	Agents  []agents.Agent `json:"agents,omitempty"`
	// Result and Err are the outcome of a write operation. Error holds the
	// message of Err too, for a client that knows only Error.
	Result json.RawMessage `json:"result,omitempty"`
	Err    *OpError        `json:"err,omitempty"`
	Error  string          `json:"error,omitempty"`
}

// SocketPath returns the feed socket path, owner-only once bound.
func SocketPath() string {
	return hookipc.RuntimePath(socketFilename)
}

// Holder keeps the latest agent list for the server to answer from.
type Holder struct {
	mu     sync.RWMutex
	agents []agents.Agent
}

// Set replaces the list. It only swaps a slice header under a lock, so it is
// safe to call from Update.
func (h *Holder) Set(list []agents.Agent) {
	h.mu.Lock()
	h.agents = list
	h.mu.Unlock()
}

func (h *Holder) snapshot() []agents.Agent {
	h.mu.RLock()
	defer h.mu.RUnlock()

	return h.agents
}

// LiveSessions returns the agents of the latest list that run now.
func (h *Holder) LiveSessions() []records.LiveSession {
	return LiveSessions(h.snapshot())
}

// LiveSessions returns the agents of list that run now, in the same order and
// in the words of `cogitator agents list`. A stopped agent is a place with no
// session, so it is left out.
func LiveSessions(list []agents.Agent) []records.LiveSession {
	var live []records.LiveSession
	for _, agent := range list {
		if agent.Group == agents.GroupStopped {
			continue
		}

		exported := exportAgent(agent)
		live = append(live, records.LiveSession{
			Harness:   harness.Kind(agent.Provider),
			SessionID: agent.SessionID,
			Dir:       agent.Dir,
			Live: records.Live{
				AgentID:      exported.ID,
				State:        exported.State,
				Attention:    exported.Attention,
				Group:        exported.Group,
				LastActivity: exported.LastActivity,
			},
		})
	}
	return live
}

func (h *Holder) has(id string) bool {
	for _, a := range h.snapshot() {
		if a.ID == id {
			return true
		}
	}

	return false
}

// Serve answers feed requests on sockPath until ctx is cancelled or the
// returned cleanup runs. list is answered from holder directly; focus and seen
// are validated, then enqueued on actions without blocking.
func Serve(ctx context.Context, sockPath string, holder *Holder, actions chan<- Action, logger *slog.Logger) (cleanup func(), err error) {
	return ServeWith(ctx, sockPath, holder, actions, nil, logger)
}

// ServeWith is Serve with the write operations of ops: a request whose op is
// not list, focus or seen goes to ops.Call. The call runs on the goroutine of
// its connection, so it can wait for its result. A nil ops answers such a
// request as Serve does: unknown op.
func ServeWith(ctx context.Context, sockPath string, holder *Holder, actions chan<- Action, ops Ops, logger *slog.Logger) (cleanup func(), err error) {
	handler := func(raw []byte) []byte {
		return encode(handle(ctx, raw, holder, actions, ops))
	}

	return hookipc.ListenRPC(ctx, sockPath, handler, logger)
}

func handle(ctx context.Context, raw []byte, holder *Holder, actions chan<- Action, ops Ops) response {
	var req request
	if err := json.Unmarshal(raw, &req); err != nil {
		return failure("malformed request")
	}

	if req.Version != protocolVersion {
		return failure(fmt.Sprintf("version mismatch: server %d, client %d", protocolVersion, req.Version))
	}

	switch req.Op {
	case opList:
		return response{Version: protocolVersion, Agents: holder.snapshot()}
	case opFocus:
		return enqueue(ActionFocus, req, holder, actions)
	case opSeen:
		return enqueue(ActionSeen, req, holder, actions)
	}

	if ops == nil {
		return failure(unknownOpPrefix + req.Op)
	}
	return callOp(ctx, ops, req)
}

func enqueue(kind ActionKind, req request, holder *Holder, actions chan<- Action) response {
	if !holder.has(req.ID) {
		return failure(ErrUnknownAgent.Error())
	}

	select {
	case actions <- Action{Kind: kind, AgentID: req.ID, Client: req.Client}:
		return response{Version: protocolVersion}
	default:
		return failure(ErrBusy.Error())
	}
}

func failure(message string) response {
	return response{Version: protocolVersion, Error: message}
}

func encode(resp response) []byte {
	out, err := json.Marshal(resp)
	if err != nil {
		out, _ = json.Marshal(failure("encode response"))
	}

	return out
}

// Client talks to a running cogitator's feed socket.
type Client struct {
	sockPath string
	// terminalClient is the multiplexer client that a write operation moves.
	// Empty lets the TUI move its own client.
	terminalClient string
}

// NewClient returns a client for the running TUI's feed socket.
func NewClient() Client {
	return Client{sockPath: Locate()}
}

// NewClientAt returns a client for sockPath.
func NewClientAt(sockPath string) Client {
	return Client{sockPath: sockPath}
}

// List returns the TUI's agents in attention order.
func (c Client) List(ctx context.Context) ([]agents.Agent, error) {
	resp, err := c.call(ctx, request{Op: opList})
	if err != nil {
		return nil, err
	}

	return resp.Agents, nil
}

// Focus asks the TUI to jump the given tmux client to the agent.
func (c Client) Focus(ctx context.Context, id, client string) error {
	_, err := c.call(ctx, request{Op: opFocus, ID: id, Client: client})

	return err
}

// Seen asks the TUI to mark the agent as seen.
func (c Client) Seen(ctx context.Context, id string) error {
	_, err := c.call(ctx, request{Op: opSeen, ID: id})

	return err
}

func (c Client) call(ctx context.Context, req request) (response, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	resp, err := c.exchange(ctx, req, hookipc.Call)
	if errors.Is(err, hookipc.ErrListenerUnavailable) {
		return response{}, ErrNotRunning
	}
	if err != nil {
		return response{}, err
	}

	if resp.Error != "" {
		return response{}, remoteError(resp.Error)
	}

	return resp, nil
}

// DoFor is Do for a caller at the multiplexer client terminalClient: an
// operation that moves the focus moves that client.
func (c Client) DoFor(ctx context.Context, terminalClient, op string, args json.RawMessage, wait time.Duration) (json.RawMessage, error) {
	c.terminalClient = terminalClient

	return c.Do(ctx, op, args, wait)
}

// sendFunc sends one request frame to the socket and returns the reply frame.
type sendFunc func(ctx context.Context, sockPath string, payload []byte) ([]byte, error)

// exchange sends req with send and returns the reply as the TUI wrote it.
func (c Client) exchange(ctx context.Context, req request, send sendFunc) (response, error) {
	req.Version = protocolVersion
	if req.Client == "" {
		req.Client = c.terminalClient
	}

	payload, err := json.Marshal(req)
	if err != nil {
		return response{}, fmt.Errorf("agentfeed: encode request: %w", err)
	}

	raw, err := send(ctx, c.sockPath, payload)
	if err != nil {
		return response{}, fmt.Errorf("agentfeed: %w", err)
	}

	var resp response
	if err := json.Unmarshal(raw, &resp); err != nil {
		return response{}, fmt.Errorf("agentfeed: decode response: %w", err)
	}

	return resp, nil
}

func remoteError(message string) error {
	switch message {
	case ErrBusy.Error():
		return ErrBusy
	case ErrUnknownAgent.Error():
		return ErrUnknownAgent
	default:
		return errors.New("agentfeed: " + message)
	}
}
