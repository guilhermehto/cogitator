package ui

import (
	"context"
	"log/slog"
	"path/filepath"
	"sync"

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
}

var _ records.PlaceResolver = (*placeHolder)(nil)

// Set replaces the places. It reads rows and workspaces only during the call
// and does no file system call, so it is safe to call from Update.
func (h *placeHolder) Set(rows []settings.Row, workspaces []workspace.WorkspaceStatus) {
	places := managedPlaces(rows, workspaces)

	h.mu.Lock()
	h.places = places
	h.mu.Unlock()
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

// recordTurnsOf makes source send its turn events to store. Call it before
// the provider starts: a hook frame that comes earlier sends no event.
func recordTurnsOf(source turnSource, store *records.Store) {
	if store == nil {
		return
	}

	source.SetTurnSink(store)
}
