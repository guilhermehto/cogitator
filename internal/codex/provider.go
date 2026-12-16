package codex

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/guilhermehto/cogitator/internal/harness"
	"github.com/guilhermehto/cogitator/internal/hookipc"
	"github.com/guilhermehto/cogitator/internal/provider"
	"github.com/guilhermehto/cogitator/internal/records"
	"github.com/guilhermehto/cogitator/internal/sessioncache"
)

// InstanceID is the synthetic instance identifier used for all Codex sessions.
// It is a stable constant so the (provider, sessionID) dedup key in the store
// never collides with opencode's "host:port" instance ids.
const InstanceID = "codex"

// hookOverlay holds the hook-driven attention state for one session.
// It is overlaid on top of the poll-derived base fields when emitting updates.
type hookOverlay struct {
	// statusType is the hook-driven status ("busy", "idle", etc.).
	// Empty means "no hook override" — the poll value is used.
	statusType string

	// hasPermission is true when a PermissionRequest hook has fired and has
	// not yet been cleared by a subsequent Stop/SessionStart.
	hasPermission bool

	// lastError is set when an error-indicator hook fires.
	lastError time.Time

	// lastActivity is the time of the most recent hook event for this session.
	lastActivity time.Time

	// endedAt is the time of the session_end hook. Zero when the session has
	// not ended.
	endedAt time.Time

	// paneID is the multiplexer pane the latest stamped hook ran in.
	paneID string
}

// Provider polls CODEX_HOME on a configurable interval and emits
// provider.SessionUpdates into a Sink. It implements provider.Provider.
//
// The package is intentionally free of internal/ui, bubbletea, internal/oc,
// and internal/state — it is a pure filesystem-in / sink-out adapter.
type Provider struct {
	codexHome     string
	pollInterval  time.Duration
	recencyWindow time.Duration
	logger        *slog.Logger
	transcripts   sessioncache.Cache[Session]

	// mu guards sessions, overlays and turnSink.
	mu       sync.Mutex
	sessions map[string]Session     // keyed by session ID
	overlays map[string]hookOverlay // keyed by session ID
	turnSink provider.TurnSink      // nil sends no turn events
}

// NewProvider constructs a Codex Provider. codexHome may be empty (defaults to
// ~/.codex via ReadSessions). pollInterval and recencyWindow must be positive;
// callers should pass values from config.Config.
func NewProvider(codexHome string, pollInterval, recencyWindow time.Duration, logger *slog.Logger) *Provider {
	if logger == nil {
		logger = slog.Default()
	}
	return &Provider{
		codexHome:     codexHome,
		pollInterval:  pollInterval,
		recencyWindow: recencyWindow,
		logger:        logger,
		sessions:      make(map[string]Session),
		overlays:      make(map[string]hookOverlay),
	}
}

// Kind implements provider.Provider.
func (p *Provider) Kind() harness.Kind { return harness.KindCodex }

// SetTurnSink makes the provider send a provider.TurnEvent to sink for each
// session_start, user_prompt_submit, stopped and session_end hook frame.
// sink.Turn runs on the hook listener, which serves one frame at a time, so
// it must not block. A nil sink sends no events.
func (p *Provider) SetTurnSink(sink provider.TurnSink) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.turnSink = sink
}

// Start implements provider.Provider. It starts the IPC hook listener (if the
// socket is available) and polls CODEX_HOME on each tick. It blocks until ctx
// is cancelled.
func (p *Provider) Start(ctx context.Context, sink provider.Sink) error {
	// Attempt to start the hook listener. If another cogitator instance already
	// owns the socket, log and continue without live hook attention.
	sockPath := HookSocketPath()
	cleanup, listenErr := hookipc.Listen(ctx, sockPath, func(raw []byte) {
		p.handleHookFrame(raw, sink)
	}, p.logger)

	if listenErr != nil {
		if errors.Is(listenErr, hookipc.ErrListenerOwned) {
			p.logger.Info("codex hook: another cogitator instance owns the socket; running without live hook attention",
				"path", sockPath)
		} else {
			p.logger.Warn("codex hook: failed to start listener; running without live hook attention",
				"path", sockPath, "err", listenErr)
		}
	} else {
		defer cleanup()
		p.logger.Debug("codex hook: listener started", "path", sockPath)
	}

	ticker := time.NewTicker(p.pollInterval)
	defer ticker.Stop()

	// Poll immediately on startup so sessions appear without waiting one full
	// interval.
	p.poll(sink)

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			p.poll(sink)
		}
	}
}

// poll reads the current session set from disk, merges with the in-memory
// overlay map, and pushes updates into sink.
//
// Poll-vs-hook merge strategy:
//   - The poll refreshes title/dir/lastActivity/existence from disk.
//   - The hook overlay (statusType, hasPermission, lastError) is preserved
//     across poll cycles — a poll tick NEVER wipes hook-driven attention.
//   - A session is pruned only when it is BOTH absent from disk AND has no
//     live hook overlay (empty overlay with zero lastActivity). This prevents
//     a hook that arrives before the rollout file is flushed from being wiped
//     by the next poll.
func (p *Provider) poll(sink provider.Sink) {
	sessions, err := readSessions(p.codexHome, &p.transcripts)
	if err != nil {
		p.logger.Warn("codex: failed to read sessions", "err", err)
		return
	}
	p.pollOnce(sink, sessions)
}

// pollOnce is the testable core of poll. It accepts the already-read session
// slice so tests can call it deterministically without touching the filesystem.
func (p *Provider) pollOnce(sink provider.Sink, sessions []Session) {
	p.mu.Lock()

	// Build a set of current session IDs from disk.
	current := make(map[string]struct{}, len(sessions))
	for _, s := range sessions {
		current[s.ID] = struct{}{}
		p.sessions[s.ID] = s
		if s.subagent {
			delete(p.overlays, s.ID)
		}
	}

	// Prune sessions that have disappeared from disk, but only when they also
	// have no live hook overlay. A hook-seeded entry (not yet on disk) must
	// survive until its overlay goes stale or a subsequent poll finds it on disk.
	for id := range p.sessions {
		if _, onDisk := current[id]; onDisk {
			continue
		}
		ov := p.overlays[id]
		if ov.lastActivity.IsZero() && !ov.hasPermission && ov.statusType == "" && ov.lastError.IsZero() {
			delete(p.sessions, id)
			delete(p.overlays, id)
		}
		// Otherwise: keep the hook-seeded entry alive until the next disk flush.
	}

	// Snapshot the merged state for emission (under the lock).
	type mergedEntry struct {
		session Session
		overlay hookOverlay
	}
	merged := make([]mergedEntry, 0, len(p.sessions))
	for id, s := range p.sessions {
		if s.subagent {
			continue
		}
		merged = append(merged, mergedEntry{session: s, overlay: p.overlays[id]})
	}

	p.mu.Unlock()

	// Emit the full merged snapshot atomically so the UI never sees a blank
	// intermediate state. ReplaceProviderInstance replaces the prior snapshot
	// in one shot; if merged is empty the view is cleared without a flash.
	now := time.Now()
	updates := make([]provider.SessionUpdate, 0, len(merged))
	for _, e := range merged {
		updates = append(updates, p.mergeToUpdate(e.session, e.overlay, now))
	}
	sink.ReplaceProviderInstance(harness.KindCodex, InstanceID, updates)
}

// handleHookFrame parses a raw hook frame, updates the in-memory overlay for
// the affected session, and emits a SessionUpdate immediately so the UI
// reflects the change without waiting for the next poll tick.
func (p *Provider) handleHookFrame(raw []byte, sink provider.Sink) {
	ev, err := ParseHookEvent(raw)
	if err != nil {
		p.logger.Warn("codex hook: parse event", "err", err)
		return
	}
	if ev.EventName == "" {
		p.logger.Debug("codex hook: ignoring event with no name")
		return
	}
	if ev.IsTitleSession {
		p.logger.Debug("codex hook: ignoring title session event", "event", ev.EventName)
		return
	}

	// Resolve the session key: prefer session ID, fall back to CWD lookup.
	sessionID := ev.SessionID
	if sessionID == "" && ev.CWD != "" {
		sessionID = p.sessionIDForCWD(ev.CWD)
	}
	if sessionID == "" {
		p.logger.Debug("codex hook: cannot resolve session id; ignoring event", "event", ev.EventName)
		return
	}

	now := time.Now()

	source := rolloutSource(ev.TranscriptPath)
	p.mu.Lock()
	if source == records.SourceSubagent || p.sessions[sessionID].subagent {
		turnSink := p.turnSink
		p.mu.Unlock()
		sendTurn(turnSink, ev, now, records.SourceSubagent)
		return
	}
	ov := p.overlays[sessionID]
	ov.paneID = cmp.Or(ev.PaneID, ov.paneID)
	if ev.EventName == "session_end" {
		ov.endedAt = now
	} else {
		ov.lastActivity = now
	}

	switch ev.EventName {
	case "session_start", "user_prompt_submit", "pre_tool_use", "post_tool_use":
		ov.statusType = "busy"
		ov.hasPermission = false

	case "stopped", "session_end":
		ov.statusType = "idle"
		ov.hasPermission = false

	case "permission_request":
		ov.hasPermission = true

	case "notification":
		// Notification → awaiting/attention; keep existing statusType but
		// ensure the session is not marked as actively busy.
		if ov.statusType == "busy" {
			ov.statusType = "idle"
		}
	}

	if ev.IsError {
		ov.lastError = now
	}

	p.overlays[sessionID] = ov

	// Seed a minimal p.sessions entry when the hook arrives before the rollout
	// file is flushed to disk. This ensures the next poll cycle includes the
	// session in its merge and does not drop the live hook overlay.
	if _, known := p.sessions[sessionID]; !known {
		p.sessions[sessionID] = Session{ID: sessionID, Dir: ev.CWD, LastActivity: now}
	}

	sess := p.sessions[sessionID]
	turnSink := p.turnSink
	p.mu.Unlock()

	sink.ApplyUpdate(p.mergeToUpdate(sess, ov, now))
	sendTurn(turnSink, ev, now, source)
}

// turnKinds names the hook events that mark a moment of a session. No other
// event makes a turn event.
var turnKinds = map[string]provider.TurnKind{
	"session_start":      provider.TurnStart,
	"user_prompt_submit": provider.TurnPrompt,
	"stopped":            provider.TurnReply,
	"session_end":        provider.TurnEnd,
}

// sendTurn sends the turn event of ev to sink, when ev marks a turn and a
// sink is set.
func sendTurn(sink provider.TurnSink, ev HookEvent, at time.Time, source string) {
	if sink == nil {
		return
	}

	if turn, marksTurn := turnEvent(ev, at, source); marksTurn {
		sink.Turn(turn)
	}
}

// turnEvent returns the turn event of ev, and false when ev marks no turn.
// Identity comes from the payload only: a session ID that the directory
// lookup found is a guess, and a record must not hold a guess.
func turnEvent(ev HookEvent, at time.Time, source string) (provider.TurnEvent, bool) {
	kind, marksTurn := turnKinds[ev.EventName]
	if !marksTurn || ev.SessionID == "" {
		return provider.TurnEvent{}, false
	}

	turn := provider.TurnEvent{
		Harness:        harness.KindCodex,
		SessionID:      ev.SessionID,
		Dir:            ev.CWD,
		TranscriptPath: ev.TranscriptPath,
		Source:         source,
		Kind:           kind,
		At:             at,
	}

	switch kind {
	case provider.TurnPrompt:
		turn.Text = ev.Prompt
	case provider.TurnReply:
		turn.Text = ev.LastAssistantMessage
	}
	return turn, true
}

// maxSessionMetaBytes bounds the read of line 1 of a rollout. It is the
// longest line that parseRolloutFile accepts.
const maxSessionMetaBytes = 1 << 20

// rolloutSource returns the class marker of the session whose rollout is at
// path: the metaSource of line 1. It returns "" when the file has no such
// value. The hook payload and the hook environment have no class marker, and
// the rollout exists at session_start. See testdata/hooks/README.md.
func rolloutSource(path string) string {
	if path == "" {
		return ""
	}

	rollout, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer rollout.Close()

	var firstLine struct {
		Type    string `json:"type"`
		Payload struct {
			Source json.RawMessage `json:"source"`
		} `json:"payload"`
	}
	firstValue := json.NewDecoder(io.LimitReader(rollout, maxSessionMetaBytes))
	if err := firstValue.Decode(&firstLine); err != nil || firstLine.Type != "session_meta" {
		return ""
	}

	return metaSource(firstLine.Payload.Source)
}

// sessionIDForCWD returns the session ID whose Dir matches cwd, or "" if none.
// Must NOT be called with p.mu held.
func (p *Provider) sessionIDForCWD(cwd string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	for id, s := range p.sessions {
		if s.Dir == cwd {
			return id
		}
	}
	return ""
}

// mergeToUpdate builds a provider.SessionUpdate from a poll-derived Session
// and its hook overlay. The hook overlay's statusType/hasPermission/lastError
// take precedence over the poll-derived defaults.
func (p *Provider) mergeToUpdate(s Session, ov hookOverlay, now time.Time) provider.SessionUpdate {
	// Use the more recent of poll and hook lastActivity. A recent hook makes
	// the session live regardless of mtime.
	lastActivity := s.LastActivity
	if ov.lastActivity.After(lastActivity) {
		lastActivity = ov.lastActivity
	}
	// An end is not activity: a session that ended after its last activity is
	// over, however recently it ended.
	ended := !ov.endedAt.IsZero() && !ov.endedAt.Before(lastActivity)

	src := "recent"
	if !ended && p.recencyWindow > 0 && now.Sub(lastActivity) <= p.recencyWindow {
		src = "live"
	}

	statusType := ov.statusType // hook overlay wins
	if statusType == "" {
		// No hook override — derive from recency (matches Phase B behaviour).
		if src == "live" {
			statusType = "busy"
		}
	}

	return provider.SessionUpdate{
		Provider:      harness.KindCodex,
		InstanceID:    InstanceID,
		InstanceName:  InstanceID,
		SessionID:     s.ID,
		Title:         s.Title,
		Directory:     s.Dir,
		StatusType:    statusType,
		HasPermission: ov.hasPermission,
		LastError:     ov.lastError,
		LastActivity:  lastActivity,
		Created:       s.Created,
		Source:        src,
		PaneID:        ov.paneID,
	}
}
