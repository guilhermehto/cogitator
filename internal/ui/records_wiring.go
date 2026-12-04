package ui

import (
	"context"
	"log/slog"
	"path/filepath"
	"sync"
	"time"

	"github.com/guilhermehto/cogitator/internal/claudecode"
	"github.com/guilhermehto/cogitator/internal/codex"
	"github.com/guilhermehto/cogitator/internal/config"
	"github.com/guilhermehto/cogitator/internal/control"
	"github.com/guilhermehto/cogitator/internal/provider"
	"github.com/guilhermehto/cogitator/internal/records"
	"github.com/guilhermehto/cogitator/internal/settings"
	"github.com/guilhermehto/cogitator/internal/workspace"
)

// placeHolder keeps the directories that cogitator manages, for the record
// store to read from its writer goroutine.
type placeHolder struct {
	mu     sync.RWMutex
	places map[string]records.Place
	isSet  bool
	// firstSet is closed by the first Set. Read it only through signal.
	firstSet chan struct{}
	// added holds a value after a Set that added a directory. Read it only
	// through addedSignal.
	added chan struct{}
}

var _ records.PlaceResolver = (*placeHolder)(nil)

// Set replaces the places. It reads rows and workspaces only during the call
// and does no file system call, so it is safe to call from Update.
func (h *placeHolder) Set(rows []settings.Row, workspaces []workspace.WorkspaceStatus) {
	places := managedPlaces(rows, workspaces)

	h.mu.Lock()
	defer h.mu.Unlock()

	addsPlace := hasNewDir(places, h.places)
	h.places = places
	if !h.isSet {
		h.isSet = true
		close(h.signal())
	}

	if addsPlace {
		// A value that waits already tells the reader about this Set too.
		select {
		case h.addedSignal() <- struct{}{}:
		default:
		}
	}
}

// hasNewDir reports whether places has a directory that known does not have.
func hasNewDir(places, known map[string]records.Place) bool {
	for dir := range places {
		if _, isKnown := known[dir]; !isKnown {
			return true
		}
	}
	return false
}

// ready returns a channel that the first Set closes.
func (h *placeHolder) ready() <-chan struct{} {
	h.mu.Lock()
	defer h.mu.Unlock()

	return h.signal()
}

// signal makes the channel on first use, so the zero placeHolder works. The
// caller holds h.mu.
func (h *placeHolder) signal() chan struct{} {
	if h.firstSet == nil {
		h.firstSet = make(chan struct{})
	}
	return h.firstSet
}

// placesAdded returns a channel that gets a value after each Set that adds a
// directory. A record with no place can get one only after such a Set.
func (h *placeHolder) placesAdded() <-chan struct{} {
	h.mu.Lock()
	defer h.mu.Unlock()

	return h.addedSignal()
}

// addedSignal makes the channel on first use, as signal does. The caller
// holds h.mu.
func (h *placeHolder) addedSignal() chan struct{} {
	if h.added == nil {
		h.added = make(chan struct{}, 1)
	}
	return h.added
}

// Resolve returns the place of canonicalDir: the deepest managed directory
// that is canonicalDir or one of its parents.
func (h *placeHolder) Resolve(canonicalDir string) (records.Place, bool) {
	h.mu.RLock()
	places := h.places
	h.mu.RUnlock()

	dir := canonicalDir
	for {
		if place, managed := places[dir]; managed {
			return place, true
		}

		parent := filepath.Dir(dir)
		if parent == dir {
			return records.Place{}, false
		}
		dir = parent
	}
}

// managedPlaces indexes the worktree rows and the workspace sessions by
// directory. Both hold paths that went through pathnorm.Canonical when they
// were built (settings.Row, workspace.Session), so the keys compare with the
// canonical directory of a record.
func managedPlaces(rows []settings.Row, workspaces []workspace.WorkspaceStatus) map[string]records.Place {
	places := make(map[string]records.Place)

	for _, row := range rows {
		if isPlace(row.Worktree, row.State) {
			places[row.Worktree] = placeOfRow(row)
		}
	}

	for _, ws := range workspaces {
		for _, status := range ws.Sessions {
			if isPlace(status.Session.Dir, status.State) {
				places[status.Session.Dir] = placeOfWorkspaceSession(ws.Workspace.Name, status.Session)
			}
		}
	}
	return places
}

// isPlace leaves out the spinner rows of a create that still runs: their
// directory is not on the disk yet.
func isPlace(dir string, rowState settings.RowState) bool {
	return dir != "" && rowState != settings.StateCreating
}

func placeOfRow(row settings.Row) records.Place {
	if row.Repo == "" {
		return records.Place{Kind: records.PlaceOther, Branch: row.Branch}
	}

	return records.Place{
		Kind:   records.PlaceWorktree,
		Repos:  []string{row.Repo},
		Branch: row.Branch,
	}
}

func placeOfWorkspaceSession(workspaceName string, session workspace.Session) records.Place {
	repos := make([]string, 0, len(session.Members))
	for _, member := range session.Members {
		repos = append(repos, member.RepoPath)
	}

	return records.Place{
		Kind:             records.PlaceWorkspace,
		Repos:            repos,
		Branch:           session.Branch,
		Workspace:        workspaceName,
		WorkspaceSession: session.Name,
	}
}

// refreshPlaces publishes the managed directories to the record store.
func (m *model) refreshPlaces() {
	if m.places == nil {
		return
	}

	m.places.Set(m.workspaceRows, m.wsStatuses)
}

// turnSource is a provider that reports the turns of its sessions.
type turnSource interface {
	SetTurnSink(provider.TurnSink)
}

// startRecords starts the one writer of the session records, which stops with
// ctx, and returns it with the place holder that it reads. A failure is not
// fatal: both results are then nil and the TUI runs with no records.
func startRecords(ctx context.Context, logger *slog.Logger) (*records.Store, *placeHolder) {
	stateDir, err := settings.StateDir()
	if err != nil {
		logger.Warn("records: state dir not resolved; sessions get no records", "err", err)
		return nil, nil
	}

	// Without the overseer folder the store cannot keep the overseer session
	// out of the records.
	overseerDir, err := settings.OverseerDir()
	if err != nil {
		logger.Warn("records: overseer dir not resolved; sessions get no records", "err", err)
		return nil, nil
	}

	places := &placeHolder{}
	store, err := records.NewStore(records.Options{
		Dir:         records.Dir(stateDir),
		OverseerDir: overseerDir,
		Places:      places,
		Logger:      logger,
	})
	if err != nil {
		logger.Warn("records: store init failed; sessions get no records", "err", err)
		return nil, nil
	}

	go store.Run(ctx)

	return store, places
}

// turnTeeOf returns the turn sink of the hook providers: it passes each turn
// event to store, and to the dispatches that wait for their first prompt. A
// TUI with no records has no tee.
func turnTeeOf(store *records.Store) *control.TurnTee {
	if store == nil {
		return nil
	}

	return control.NewTurnTee(store)
}

// recordTurnsOf makes source send its turn events to turns. Call it before
// the provider starts: a hook frame that comes earlier sends no event.
func recordTurnsOf(source turnSource, turns *control.TurnTee) {
	if turns == nil {
		return
	}

	source.SetTurnSink(turns)
}

// placesWait is how long the catch-up waits for the first places. After it,
// the catch-up runs and the records of that run can have no place.
const placesWait = 10 * time.Second

// catchUpRecords brings the records up to date with the transcripts on the
// disk: the sessions that ran before the records existed or while the TUI was
// closed. It blocks until the run ends or ctx is done, so call it on its own
// goroutine.
//
// A record of that run has no place when the places did not have its
// directory yet, and an unchanged transcript is not read again. Thus the
// records with no place get a new lookup after the run, and after each later
// Set that adds a directory, until ctx is done.
func catchUpRecords(ctx context.Context, store *records.Store, places *placeHolder, cfg *config.Config) {
	if store == nil {
		return
	}

	go fillPlacesWhenAdded(ctx, store, places)

	select {
	case <-places.ready():
	case <-time.After(placesWait):
	case <-ctx.Done():
		return
	}

	store.CatchUp(ctx, transcriptSources(cfg))
	fillPlaces(ctx, store)
}

// fillPlacesWhenAdded blocks until ctx is done.
func fillPlacesWhenAdded(ctx context.Context, store *records.Store, places *placeHolder) {
	added := places.placesAdded()

	for {
		select {
		case <-added:
			fillPlaces(ctx, store)
		case <-ctx.Done():
			return
		}
	}
}

func fillPlaces(ctx context.Context, store *records.Store) {
	// The only error is the end of ctx, and the caller stops with ctx.
	_ = store.FillPlaces(ctx)
}

// transcriptSources lists the transcripts of the harnesses that have session
// records.
func transcriptSources(cfg *config.Config) []records.Source {
	var sources []records.Source

	if cfg.ClaudeCodeEnabled {
		sources = append(sources, records.Source{
			Paths: claudecode.TranscriptPaths(cfg.ClaudeCodeHome),
			Read:  claudecode.ReadHistoryReport,
		})
	}
	if cfg.CodexEnabled {
		sources = append(sources, records.Source{
			Paths: codex.RolloutPaths(cfg.CodexHome),
			Read:  codex.ReadHistoryReport,
		})
	}
	return sources
}
