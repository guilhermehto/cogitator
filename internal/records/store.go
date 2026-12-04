package records

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/guilhermehto/cogitator/internal/harness"
	"github.com/guilhermehto/cogitator/internal/pathnorm"
	"github.com/guilhermehto/cogitator/internal/provider"
)

const (
	// Record files get mode 0600 from os.CreateTemp.
	dirMode = 0o700

	// queueSize bounds the work that waits for the writer. Turn drops an
	// event when the queue is full; the transcript catch-up repairs the
	// record later.
	queueSize = 256

	// pendingMaxAge is how long a launch waits for its session. After it, the
	// launch is removed, so no unrelated later session in its directory can
	// claim it.
	pendingMaxAge = 24 * time.Hour
)

var (
	// ErrNotFound means that no record has the key.
	ErrNotFound = errors.New("records: no record with this key")
	// ErrInvalidTask means that the tracker or the ID of a task has a wrong
	// shape.
	ErrInvalidTask = errors.New("records: task tracker or id is not valid")
	// ErrNotRecordable means that the session or the launch cannot have a
	// file: an ID that cannot be a file name, a directory that is not
	// absolute, or a directory inside the overseer folder.
	ErrNotRecordable = errors.New("records: session cannot have a record")
)

// Options configures a Store.
type Options struct {
	// Dir is the records directory (see Dir).
	Dir string
	// OverseerDir is the folder of the overseer session. A session inside it
	// gets no record. Empty means that there is no such folder.
	OverseerDir string
	// Places gives the place of a session directory. It can be nil.
	Places PlaceResolver
	// Logger defaults to slog.Default().
	Logger *slog.Logger
	// Now is the clock. It defaults to time.Now.
	Now func() time.Time
}

// LinkUpdate changes the task and the purpose of a record. A nil field keeps
// the stored value. A pointer to the zero value clears it.
type LinkUpdate struct {
	Task    *Task
	Purpose *string
}

// LaunchUpdate is the dispatch data of a session whose ID is known.
type LaunchUpdate struct {
	Harness   harness.Kind
	SessionID string
	// Dir is necessary only when the session has no record yet.
	Dir string
	// Place replaces the stored place when it has a kind.
	Place Place
	// Name replaces the stored name when it is not empty.
	Name   string
	Launch Launch
}

// Store is the only writer of the record files. One goroutine (Run) does all
// writes, so no two writes of one record can interleave. It also answers
// reads from its index, as a Reader.
type Store struct {
	dir         string
	overseerDir string
	places      PlaceResolver
	logger      *slog.Logger
	now         func() time.Time
	queue       chan func()

	// mu guards index. Only the writer goroutine changes the index, so that
	// goroutine reads it with no lock.
	mu    sync.RWMutex
	index *index
}

var _ Reader = (*Store)(nil)
var _ provider.TurnSink = (*Store)(nil)

// NewStore creates a Store. It writes nothing until Run starts.
func NewStore(opts Options) (*Store, error) {
	overseerDir := ""
	if opts.OverseerDir != "" {
		canonical, err := pathnorm.Canonical(opts.OverseerDir)
		if err != nil {
			return nil, fmt.Errorf("resolve overseer dir: %w", err)
		}
		overseerDir = canonical
	}

	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}

	now := opts.Now
	if now == nil {
		now = time.Now
	}

	return &Store{
		dir:         opts.Dir,
		overseerDir: overseerDir,
		places:      opts.Places,
		logger:      logger,
		now:         now,
		queue:       make(chan func(), queueSize),
		index:       newIndex(),
	}, nil
}

// Run loads the stored records, removes the pending launches that are too
// old, and then does the queued work until ctx is done. It is the one writer goroutine: call it one time, in its own
// goroutine.
func (s *Store) Run(ctx context.Context) {
	s.load()

	for {
		select {
		case <-ctx.Done():
			return
		case work := <-s.queue:
			work()
		}
	}
}

func (s *Store) load() {
	loaded, skipped, err := loadIndex(s.dir)
	if err != nil {
		s.logger.Error("records: load failed, start with no records", "err", err)
		return
	}
	if skipped > 0 {
		s.logger.Warn("records: files that are not valid records left out", "count", skipped)
	}

	s.mu.Lock()
	s.index = loaded
	s.mu.Unlock()

	s.expirePending()
}

// Turn queues a live event of a session. It never blocks.
func (s *Store) Turn(event provider.TurnEvent) {
	select {
	case s.queue <- func() { s.applyTurn(event) }:
	default:
		s.logger.Warn("records: queue full, turn event dropped", "harness", event.Harness, "kind", event.Kind)
	}
}

// Merge stores what a transcript says about a session. It writes only the
// fields that a transcript owns. A history that cannot have a record (class
// not interactive, overseer folder, bad ID) is left out with no error. A
// session with no record claims a pending launch as a live event does, with
// the start of the history as the time.
func (s *Store) Merge(ctx context.Context, history provider.History) error {
	return s.do(ctx, func() error {
		return s.applyHistory(history)
	})
}

// Link sets the task and the purpose of a record and returns the new record.
func (s *Store) Link(ctx context.Context, key Key, update LinkUpdate) (Record, error) {
	var linked Record
	err := s.do(ctx, func() error {
		var err error
		linked, err = s.applyLink(key, update)
		return err
	})
	return linked, err
}

// PutLaunch stores the dispatch data of a session: place, name, origin
// dispatch and launch. It creates the record when the session has none.
func (s *Store) PutLaunch(ctx context.Context, update LaunchUpdate) (Record, error) {
	var launched Record
	err := s.do(ctx, func() error {
		var err error
		launched, err = s.applyLaunch(update)
		return err
	})
	return launched, err
}

// PutPending stores a launch whose session ID is not known yet. A launch
// with no time gets the time of the call. It also removes the pending
// launches that are too old.
func (s *Store) PutPending(ctx context.Context, launch Pending) error {
	return s.do(ctx, func() error {
		s.expirePending()
		return s.applyPending(launch)
	})
}

// DropPending removes a pending launch, for a dispatch that failed. A launch
// ID with no pending launch is not an error.
func (s *Store) DropPending(ctx context.Context, launchID string) error {
	return s.do(ctx, func() error {
		if !fileNamePattern.MatchString(launchID) {
			return nil
		}
		return s.removePending(launchID)
	})
}

// FillPlaces gives each record with no place a new lookup of the place of its
// directory, and writes the records that get one. It does not write a record
// that has a place. A write that fails goes to the log, so the error is only
// that of ctx.
func (s *Store) FillPlaces(ctx context.Context) error {
	return s.do(ctx, func() error {
		s.fillPlaces()
		return nil
	})
}

// Flush waits until the writer has done all work that was queued before the
// call.
func (s *Store) Flush(ctx context.Context) error {
	return s.do(ctx, func() error {
		return nil
	})
}

// do runs work on the writer goroutine and waits for its result.
func (s *Store) do(ctx context.Context, work func() error) error {
	result := make(chan error, 1)

	select {
	case s.queue <- func() { result <- work() }:
	case <-ctx.Done():
		return ctx.Err()
	}

	select {
	case err := <-result:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Store) All() ([]Record, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.index.all(), nil
}

func (s *Store) Get(kind harness.Kind, sessionID string) (Record, bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	rec, ok := s.index.byKey[Key{Harness: kind, SessionID: sessionID}]
	return rec, ok, nil
}

func (s *Store) ByDir(dir string) ([]Record, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.index.inDir(dir)
}

func (s *Store) ByTask(tracker, id string) ([]Record, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.index.withTask(tracker, id), nil
}

func (s *Store) Pending() ([]Pending, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.index.pendingLaunches(), nil
}

func (s *Store) applyTurn(event provider.TurnEvent) {
	key := Key{Harness: event.Harness, SessionID: event.SessionID}
	dir, err := s.recordDir(key, event.Dir)
	if err != nil {
		return
	}
	if Classify(event.Harness, event.Source, event.TranscriptPath) != ClassInteractive {
		return
	}

	at := event.At.UTC()
	if event.At.IsZero() {
		at = s.now().UTC()
	}

	rec, claimedLaunchID := s.recordOfSession(key, dir, at, OriginLive)
	if err := s.saveAndClaim(withTurn(rec, event, at), claimedLaunchID); err != nil {
		s.logger.Error("records: write failed, turn event dropped", "key", key.String(), "err", err)
	}
}

// recordOfSession returns the record that an event or a transcript changes.
// A session with no record gets a new one with the given origin; if a pending
// launch waits for a session of that harness in dir, first seen at the given
// time, the new record claims it, and the launch ID comes back.
func (s *Store) recordOfSession(key Key, dir string, firstSeen time.Time, origin Origin) (rec Record, claimedLaunchID string) {
	if rec, exists := s.index.byKey[key]; exists {
		return rec, ""
	}

	if launch, claims := s.index.claimable(key.Harness, dir, firstSeen); claims {
		return recordOfLaunch(key, launch), launch.LaunchID
	}
	return newRecord(key, dir, origin), ""
}

// saveAndClaim saves rec and then removes the pending launch that it claimed,
// if any, so a failed write keeps the launch for the next event.
func (s *Store) saveAndClaim(rec Record, claimedLaunchID string) error {
	if err := s.save(rec); err != nil {
		return err
	}

	if claimedLaunchID != "" {
		s.discardPending(claimedLaunchID, "claimed")
	}
	return nil
}

func (s *Store) applyHistory(history provider.History) error {
	key := Key{Harness: harness.Kind(history.Harness), SessionID: history.SessionID}
	dir, err := s.recordDir(key, history.Dir)
	if err != nil {
		return nil
	}
	if Class(history.Class) != ClassInteractive {
		return nil
	}

	rec, claimedLaunchID := s.recordOfSession(key, dir, history.StartedAt, OriginImport)
	return s.saveAndClaim(withHistory(rec, history), claimedLaunchID)
}

func (s *Store) applyLink(key Key, update LinkUpdate) (Record, error) {
	rec, exists := s.index.byKey[key]
	if !exists {
		return Record{}, ErrNotFound
	}

	if update.Task != nil {
		clears := *update.Task == Task{}
		if !clears && !update.Task.valid() {
			return Record{}, ErrInvalidTask
		}
		rec.Task = *update.Task
	}
	if update.Purpose != nil {
		rec.Purpose, _ = cutRunes(*update.Purpose, maxPurposeRunes)
	}

	if err := s.save(rec); err != nil {
		return Record{}, err
	}
	return rec, nil
}

func (s *Store) applyLaunch(update LaunchUpdate) (Record, error) {
	key := Key{Harness: update.Harness, SessionID: update.SessionID}
	rec, exists := s.index.byKey[key]
	if !exists {
		dir, err := s.recordDir(key, update.Dir)
		if err != nil {
			return Record{}, err
		}
		rec = newRecord(key, dir, OriginDispatch)
	}

	if update.Place.Kind != "" {
		rec.Place = update.Place
	}
	if update.Name != "" {
		rec.Name = update.Name
	}
	rec.Origin = OriginDispatch
	rec.Launch = launchInUTC(update.Launch)

	if err := s.save(rec); err != nil {
		return Record{}, err
	}
	return rec, nil
}

func (s *Store) applyPending(launch Pending) error {
	if !fileNamePattern.MatchString(launch.LaunchID) || !validHarnessName(launch.Harness) {
		return ErrNotRecordable
	}
	dir, err := canonicalDir(launch.Dir)
	if err != nil {
		return ErrNotRecordable
	}

	launch.Schema = schemaVersion
	launch.Dir = dir
	launch.Purpose, _ = cutRunes(launch.Purpose, maxPurposeRunes)
	launch.Launch = launchInUTC(launch.Launch)
	if launch.Launch.At.IsZero() {
		launch.Launch.At = s.now().UTC()
	}
	if err := writeJSON(pendingPath(s.dir, launch.LaunchID), launch); err != nil {
		return err
	}

	s.mu.Lock()
	s.index.pending[launch.LaunchID] = launch
	s.mu.Unlock()
	return nil
}

// recordDir returns the canonical directory of a session that can have a
// record, else ErrNotRecordable.
func (s *Store) recordDir(key Key, dir string) (string, error) {
	if !key.valid() {
		// The ID can be any text of the sender, so the log gets its length only.
		s.logger.Warn("records: ID cannot be a file name, dropped",
			"harness_length", len(key.Harness), "session_id_length", len(key.SessionID))
		return "", ErrNotRecordable
	}

	canonical, err := canonicalDir(dir)
	if err != nil {
		s.logger.Warn("records: session directory not usable, dropped", "key", key.String())
		return "", ErrNotRecordable
	}
	if s.inOverseerDir(canonical) {
		return "", ErrNotRecordable
	}
	return canonical, nil
}

func (s *Store) inOverseerDir(canonical string) bool {
	if s.overseerDir == "" {
		return false
	}
	return canonical == s.overseerDir ||
		strings.HasPrefix(canonical, s.overseerDir+string(filepath.Separator))
}

// save writes rec to its file and then to the index, so the index never holds
// what the disk does not.
func (s *Store) save(rec Record) error {
	rec, _ = s.withKnownPlace(rec)

	if err := writeJSON(recordPath(s.dir, rec.Key()), rec); err != nil {
		return err
	}

	s.mu.Lock()
	s.index.put(rec)
	s.mu.Unlock()
	return nil
}

// withKnownPlace returns rec with the place of its directory, when rec has no
// place and the resolver knows the directory. Else it returns rec unchanged
// and false.
func (s *Store) withKnownPlace(rec Record) (placed Record, filled bool) {
	if rec.Place.Kind != "" || s.places == nil {
		return rec, false
	}

	place, known := s.places.Resolve(rec.Dir)
	if !known {
		return rec, false
	}

	rec.Place = place
	return rec, true
}

func (s *Store) fillPlaces() {
	filled := 0

	for _, rec := range s.index.all() {
		placed, hasNewPlace := s.withKnownPlace(rec)
		if !hasNewPlace {
			continue
		}

		if err := s.save(placed); err != nil {
			s.logger.Error("records: write failed, place not filled", "key", rec.Key().String(), "err", err)
			continue
		}
		filled++
	}

	if filled > 0 {
		s.logger.Info("records: places filled", "records", filled)
	}
}

// expirePending removes the pending launches that are older than
// pendingMaxAge.
func (s *Store) expirePending() {
	oldestKept := s.now().Add(-pendingMaxAge)

	for _, launch := range s.index.pendingLaunches() {
		if launch.Launch.At.Before(oldestKept) {
			s.discardPending(launch.LaunchID, "expired")
		}
	}
}

// discardPending removes a pending launch that the store itself gives up, so
// a failure goes to the log and not to a caller.
func (s *Store) discardPending(launchID, reason string) {
	if err := s.removePending(launchID); err != nil {
		s.logger.Error("records: remove of pending launch failed", "launch_id", launchID, "reason", reason, "err", err)
	}
}

// removePending removes a pending launch from the disk and from the index.
// The index entry goes also when the file stays, so no session claims the
// launch after this call.
func (s *Store) removePending(launchID string) error {
	err := os.Remove(pendingPath(s.dir, launchID))

	s.mu.Lock()
	delete(s.index.pending, launchID)
	s.mu.Unlock()

	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove pending launch: %w", err)
	}
	return nil
}

// claimable returns the oldest pending launch that a new session of kind in
// dir, first seen at the given time, claims.
func (ix *index) claimable(kind harness.Kind, dir string, at time.Time) (Pending, bool) {
	for _, launch := range ix.pendingLaunches() {
		if launch.Harness == kind && launch.Dir == dir && !at.Before(launch.Launch.At) {
			return launch, true
		}
	}
	return Pending{}, false
}

func newRecord(key Key, dir string, origin Origin) Record {
	return Record{
		Schema:    schemaVersion,
		Harness:   key.Harness,
		SessionID: key.SessionID,
		Dir:       dir,
		Origin:    origin,
	}
}

func recordOfLaunch(key Key, launch Pending) Record {
	rec := newRecord(key, launch.Dir, OriginDispatch)
	rec.Place = launch.Place
	rec.Name = launch.Name
	rec.Purpose = launch.Purpose
	rec.Task = launch.Task
	rec.Launch = launch.Launch
	return rec
}

func launchInUTC(launch Launch) Launch {
	launch.At = launch.At.UTC()
	launch.DeliveryAt = launch.DeliveryAt.UTC()
	return launch
}

// withTurn returns rec with one live event applied.
func withTurn(rec Record, event provider.TurnEvent, at time.Time) Record {
	if rec.StartedAt.IsZero() {
		rec.StartedAt = at
	}
	if at.After(rec.UpdatedAt) {
		rec.UpdatedAt = at
	}
	if event.TranscriptPath != "" {
		rec.TranscriptPath = event.TranscriptPath
	}

	// An event after an end means that the session runs again (a resume).
	rec.EndedAt = time.Time{}

	turn := boundedTurn(provider.Turn{At: at, Text: event.Text})
	switch {
	case event.Kind == provider.TurnPrompt && isUserPrompt(event.Text):
		rec.Prompts = rec.Prompts.withPrompt(turn)
	case event.Kind == provider.TurnReply && event.Text != "":
		rec.LastReply = turn
	case event.Kind == provider.TurnEnd:
		rec.EndedAt = at
	}
	return rec
}

// withHistory returns rec with the fields that a transcript owns replaced. It
// keeps the stored prompts when the transcript has fewer, and the stored
// reply when the transcript has an older one: the live events are then ahead
// of the file.
func withHistory(rec Record, history provider.History) Record {
	if history.Title != "" {
		rec.Title, _ = cutRunes(history.Title, maxTitleRunes)
	}
	if history.TranscriptPath != "" {
		rec.TranscriptPath = history.TranscriptPath
	}
	if len(history.Prompts) > 0 && history.PromptCount >= rec.Prompts.Count {
		rec.Prompts = promptsOfHistory(history)
	}
	if history.LastReply.Text != "" && !history.LastReply.At.Before(rec.LastReply.At) {
		rec.LastReply = boundedTurn(history.LastReply)
	}

	startsEarlier := rec.StartedAt.IsZero() || history.StartedAt.Before(rec.StartedAt)
	if !history.StartedAt.IsZero() && startsEarlier {
		rec.StartedAt = history.StartedAt.UTC()
	}
	if history.UpdatedAt.After(rec.UpdatedAt) {
		rec.UpdatedAt = history.UpdatedAt.UTC()
	}
	return rec
}

func promptsOfHistory(history provider.History) Prompts {
	turns := make([]provider.Turn, 0, len(history.Prompts))
	for _, turn := range history.Prompts {
		turns = append(turns, boundedTurn(turn))
	}

	return Prompts{
		Count:  max(history.PromptCount, len(turns)),
		First:  turns[0],
		Recent: lastTurns(turns),
	}
}

// writeJSON writes value to path through a temp file and a rename, so a
// reader never sees a partial file.
func writeJSON(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal %s: %w", path, err)
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return fmt.Errorf("create records dir %s: %w", dir, err)
	}

	tmp, err := os.CreateTemp(dir, "record-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp file in %s: %w", dir, err)
	}
	tmpName := tmp.Name()

	if err := writeAndClose(tmp, data); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("write temp file %s: %w", tmpName, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("rename to %s: %w", path, err)
	}
	return nil
}

func writeAndClose(file *os.File, data []byte) error {
	if _, err := file.Write(data); err != nil {
		file.Close()
		return err
	}
	return file.Close()
}
