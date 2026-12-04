package ui

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/guilhermehto/cogitator/internal/agentfeed"
	"github.com/guilhermehto/cogitator/internal/claudecode"
	"github.com/guilhermehto/cogitator/internal/codex"
	"github.com/guilhermehto/cogitator/internal/config"
	"github.com/guilhermehto/cogitator/internal/control"
	"github.com/guilhermehto/cogitator/internal/omp"
	"github.com/guilhermehto/cogitator/internal/overseer"
	"github.com/guilhermehto/cogitator/internal/provider"
	"github.com/guilhermehto/cogitator/internal/records"
	"github.com/guilhermehto/cogitator/internal/settings"
	"github.com/guilhermehto/cogitator/internal/singleinstance"
	"github.com/guilhermehto/cogitator/internal/state"
	"github.com/guilhermehto/cogitator/internal/supervisor"
	"github.com/guilhermehto/cogitator/internal/workspace"
)

func RunTUI(cfg *config.Config, logger *slog.Logger, version string, bellEnabled, debug bool) error {
	if cfg == nil {
		cfg = config.Default()
	}
	if logger == nil {
		logger = slog.Default()
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Enforce a single live cogitator: a newer process evicts an older one so a
	// freshly built binary always becomes the hook-socket owner instead of
	// degrading to poll-only mode behind a stale instance. A failure here is
	// non-fatal — the TUI still runs, just without the single-instance guarantee.
	if release, err := singleinstance.New(logger).Acquire(); err != nil {
		logger.Warn("single-instance acquire failed; continuing without it", "err", err)
	} else {
		defer release()
	}

	store := state.New(ctx, cfg, logger)

	// Seed the store with last-known attention from the persisted roster so
	// badges (finished, errored, permission, question) survive restarts.
	// settings.Load prunes missing dirs and returns an empty map when the
	// file is absent; on any other error we fall back to an empty seed rather
	// than aborting startup.
	if roster, err := settings.Load(); err == nil {
		store.RestoreSessions(rosterToRestored(roster))
	} else {
		logger.Warn("roster load failed; starting without restored badges", "err", err)
	}

	// This process is the single writer of the session records. The writer
	// stops with ctx. The hook providers send their turn events to it through
	// a tee, which a dispatch also reads. They get the tee before mgr.Start,
	// because a hook frame that comes before the sink is set sends no turn
	// event.
	sessionRecords, places := startRecords(ctx, logger)
	turns := turnTeeOf(sessionRecords)

	// Boot providers through the generic manager. The opencode provider owns
	// its own mDNS discovery loop (discovery.Browse) and feeds the supervisor
	// via OnAdd/OnRemove. The manager starts each provider in its own goroutine.
	sup := supervisor.New(store, cfg, logger)
	ocProvider := supervisor.NewOpenCodeProvider(sup, cfg, logger)
	var mgr provider.Manager
	mgr.Register(ocProvider)
	if cfg.CodexEnabled {
		codexProvider := codex.NewProvider(cfg.CodexHome, cfg.CodexPollInterval, cfg.CodexRecencyWindow, logger)
		recordTurnsOf(codexProvider, turns)
		mgr.Register(codexProvider)
	}
	if cfg.ClaudeCodeEnabled {
		claudeProvider := claudecode.NewProvider(cfg.ClaudeCodeHome, cfg.ClaudeCodePollInterval, cfg.ClaudeCodeRecencyWindow, logger)
		recordTurnsOf(claudeProvider, turns)
		mgr.Register(claudeProvider)
	}
	if cfg.OmpEnabled {
		ompProvider := omp.NewProvider(cfg.OmpHome, cfg.OmpPollInterval, cfg.OmpRecencyWindow, logger)
		mgr.Register(ompProvider)
	}
	mgr.Start(ctx, store)

	// The sessions that ran before the records existed, or while no TUI ran,
	// get their record from the transcripts. The run waits for the first
	// places and stops with ctx.
	go catchUpRecords(ctx, sessionRecords, places, cfg)

	// Start the roster recorder as a distinct subscriber. It drains snapshots
	// in its own goroutine and writes roster.json atomically off the hot path.
	// Cancelled by the existing defer cancel() above.
	rec := settings.NewRecorder()
	rec.Run(ctx, store.Subscribe())

	// Construct the workspace store beside the roster recorder: it is the
	// single writer of workspaces.json for the lifetime of this process,
	// mirroring how rec is the single writer of roster.json. A construction
	// failure (e.g. an unresolvable config directory) is non-fatal — the
	// Workspaces view falls back to its empty state rather than aborting
	// startup, exactly like the roster-restore and single-instance guards
	// above.
	var wsStore storeOps
	if s, err := workspace.NewStore(); err != nil {
		logger.Warn("workspace store init failed; workspaces view will be unavailable", "err", err)
	} else {
		wsStore = realStoreOps{store: s}
	}

	m := newModel(store.Subscribe(), cfg, bellEnabled, debug)
	// Wire the recorder's Upserts channel so the model can inject create-time
	// roster entries (e.g. for Codex worktrees that are never live-discovered).
	m.rosterUpserts = rec.Upserts
	// Wire the store so jump/resume clears the AttnFinished badge.
	m.viewMarker = store
	// Wire the workspace store so the Workspaces view can load workspaces.json.
	m.store = wsStore
	// Wire the place holder so the records get the worktree or the workspace
	// session of their directory.
	m.places = places
	m.selfPaneID = m.mux.SelfPaneID()
	feedSocket := agentfeed.SocketPath()
	// A dispatch creates and launches as a key of the TUI does, so it gets the
	// seams of the model, the roster recorder and the snapshot publisher. The
	// tee tells it that the first prompt arrived.
	dispatch := control.DispatchOptions{
		Backend:    m.mux,
		Git:        m.gitOp,
		Harnesses:  m.harnOp,
		Workspaces: wsStore,
		Upserts:    rec.Upserts,
		Republish:  store.Republish,
		Turns:      turns,
		Limits:     cfg,
		Logger:     logger,
	}
	feedHolder, feedActions, stopFeed := startControlFeed(ctx, feedSocket, sessionRecords, dispatch, logger)
	defer stopFeed()
	if feedHolder != nil {
		m.attachFeed(feedHolder, feedActions, m.mux.ListPanes)
		m.attachBadges(m.mux)

		if withdrawPointer, err := agentfeed.Publish(feedSocket, version); err != nil {
			logger.Warn("runtime pointer not written; sandboxed shells will not find the feed", "err", err)
		} else {
			defer withdrawPointer()
		}
	}

	// The overseer folder gets the files of this build and the path of this
	// feed socket. The write stays off the UI goroutine.
	go ensureOverseerFolder(feedSocket, logger)

	m.agentPreview.theme = queryTheme(logger)

	p := tea.NewProgram(m, tea.WithAltScreen())
	badges, hasBadges := m.mux.(badgeBackend)
	if hasBadges {
		stopHangupWatch := quitOnHangup(p)
		defer stopHangupWatch()
	}

	_, err := p.Run()
	if feedHolder != nil && hasBadges {
		clearBadges(badges, shutdownClearTimeout)
	}

	return err
}

// startControlFeed is startAgentFeed for the TUI that runs: its feed also
// answers the write operations, on the session records in sessionRecords. A
// nil sessionRecords gives operations that report that the TUI has no
// records. dispatch holds the seams of the operation dispatch, without the
// record store. The operations on workspaces use its workspace store and its
// publisher.
func startControlFeed(ctx context.Context, sockPath string, sessionRecords *records.Store, dispatch control.DispatchOptions, logger *slog.Logger) (holder *agentfeed.Holder, actions <-chan agentfeed.Action, cleanup func()) {
	queue := make(chan agentfeed.Action, feedActionQueueSize)
	feedHolder := &agentfeed.Holder{}

	// A nil *records.Store in an interface field is not a nil interface, so
	// the store goes into the options only when there is one.
	ops := control.Options{
		Live:       feedHolder.LiveSessions,
		Actions:    queue,
		Dispatch:   dispatch,
		Workspaces: control.WorkspaceOptions{Store: dispatch.Workspaces, Republish: dispatch.Republish},
	}
	if sessionRecords != nil {
		ops.Writer = sessionRecords
		ops.Records = sessionRecords
		ops.Dispatch.Launches = sessionRecords
	}

	stop, err := agentfeed.ServeWith(ctx, sockPath, feedHolder, queue, control.New(ops), logger)
	if err != nil {
		logger.Warn("agent feed unavailable; pick/next/status will not work", "err", err)

		return nil, nil, func() {}
	}

	return feedHolder, queue, stop
}

// ensureOverseerFolder writes the role, the profile and the session start
// hook of the overseer session into its folder. A failure costs the overseer
// its role and its snapshot, not the TUI.
func ensureOverseerFolder(sockPath string, logger *slog.Logger) {
	if err := writeOverseerFolder(sockPath); err != nil {
		logger.Warn("overseer folder not written; the overseer starts with no role and no snapshot", "err", err)
	}
}

func writeOverseerFolder(sockPath string) error {
	dir, err := settings.OverseerDir()
	if err != nil {
		return err
	}

	binary, err := os.Executable()
	if err != nil {
		return err
	}

	feedSocket, err := filepath.Abs(sockPath)
	if err != nil {
		return err
	}
	return overseer.Ensure(dir, binary, feedSocket)
}
