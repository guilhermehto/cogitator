package records

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/guilhermehto/cogitator/internal/harness"
	"github.com/guilhermehto/cogitator/internal/provider"
)

const (
	importIndexName     = "import.json"
	importSchemaVersion = 1

	// importSaveInterval is the number of new index entries between two writes
	// of the index, so a run that stops loses that many reads at most.
	importSaveInterval = 50
)

// Reasons why an interactive transcript gives no record. A transcript of the
// class excluded has the reason that its reader gives:
// provider.HistoryReport.ExcludedReason.
const (
	reasonUnknownClass  = "unknown_class"
	reasonOverseer      = "overseer"
	reasonNotRecordable = "not_recordable"
)

// Source is the transcripts of one harness and the function that reads one.
type Source struct {
	Paths []string
	Read  func(path string) (provider.HistoryReport, error)
}

// CatchUpReport counts the files of one CatchUp run.
type CatchUpReport struct {
	// Files is the number of files that the run looked at before it stopped.
	Files int
	// Unchanged files have the size and the mtime of their index entry. The
	// run did not read them.
	Unchanged int
	Merged    int
	Excluded  int
	// Unreadable files gave a stat error or a read error.
	Unreadable int
	// NotWritten files were read, but the write of their record failed.
	NotWritten int
	// Stopped tells that the context ended the run.
	Stopped  bool
	Duration time.Duration
}

// importIndex is the content of import.json: what the last read of each
// transcript gave.
type importIndex struct {
	Schema int                     `json:"schema"`
	Files  map[string]importedFile `json:"files"`
}

type fileStamp struct {
	Size    int64 `json:"size"`
	MtimeNS int64 `json:"mtime_ns"`
}

type importedFile struct {
	fileStamp
	Harness   string `json:"harness"`
	SessionID string `json:"session_id"`
	// Class is ClassInteractive for a file that has a record, else
	// ClassExcluded.
	Class  Class  `json:"class"`
	Reason string `json:"reason"`
}

// launchSite is where a pending launch waits for its session.
type launchSite struct {
	harness harness.Kind
	dir     string
}

type transcript struct {
	path    string
	stamp   fileStamp
	history provider.History
}

// catchUpRun is the state of one CatchUp call.
type catchUpRun struct {
	store *Store
	index importIndex
	// unsaved counts the index entries that are not on the disk yet.
	unsaved int
	waiting map[launchSite]bool
	// held are the sessions in a directory where a launch waits. They merge
	// after all files are read, oldest first, so that the session that the
	// launch started claims it and not a later session.
	held   []transcript
	report CatchUpReport
}

// CatchUp brings the records up to date with the transcripts of sources. It
// reads each file that is new or changed since the last run and merges each
// interactive session. The first run is the import of the old sessions.
//
// A bad file is counted and the run continues. When ctx ends, the run stops
// and the next run continues from the index. Call it from one goroutine at a
// time, while Run runs.
func (s *Store) CatchUp(ctx context.Context, sources []Source) CatchUpReport {
	started := time.Now()
	run := &catchUpRun{store: s, index: s.loadImportIndex()}

	// The flush waits until the writer has loaded the stored launches.
	if err := s.Flush(ctx); err == nil {
		run.waiting = s.launchSites()
		run.readAll(ctx, sources)
		run.mergeHeld(ctx)
		run.saveIndex()
	}

	report := run.report
	report.Stopped = ctx.Err() != nil
	report.Duration = time.Since(started)
	s.logger.Info("records: catch-up done",
		"files", report.Files, "unchanged", report.Unchanged,
		"merged", report.Merged, "excluded", report.Excluded,
		"unreadable", report.Unreadable, "not_written", report.NotWritten,
		"stopped", report.Stopped, "duration", report.Duration)
	return report
}

func (c *catchUpRun) readAll(ctx context.Context, sources []Source) {
	for _, source := range sources {
		for _, path := range source.Paths {
			if ctx.Err() != nil {
				return
			}
			c.readFile(ctx, path, source.Read)
		}
	}
}

func (c *catchUpRun) readFile(ctx context.Context, path string, read func(string) (provider.HistoryReport, error)) {
	c.report.Files++

	// The stamp is from before the read. If the harness writes during the
	// read, the next run sees another stamp and reads the file again.
	stamp, err := stampOf(path)
	if err != nil {
		c.report.Unreadable++
		return
	}
	if known, indexed := c.index.Files[path]; indexed && known.fileStamp == stamp {
		c.report.Unchanged++
		return
	}

	historyReport, err := read(path)
	if err != nil {
		c.report.Unreadable++
		return
	}

	history := historyReport.History
	file := transcript{path: path, stamp: stamp, history: history}
	dir, reason, recordable := c.store.importTarget(historyReport)
	switch {
	case !recordable:
		c.report.Excluded++
		c.indexFile(file, ClassExcluded, reason)
	case c.waiting[launchSite{harness: harness.Kind(history.Harness), dir: dir}]:
		c.held = append(c.held, file)
	default:
		c.merge(ctx, file)
	}
}

func (c *catchUpRun) mergeHeld(ctx context.Context) {
	slices.SortStableFunc(c.held, func(a, b transcript) int {
		return a.history.StartedAt.Compare(b.history.StartedAt)
	})

	for _, file := range c.held {
		c.merge(ctx, file)
	}
}

// merge stores the session of file. A file with no index entry is read again
// by the next run, so a merge that failed is tried again.
func (c *catchUpRun) merge(ctx context.Context, file transcript) {
	// The writer stops with ctx. After that, a merge succeeds or fails by
	// chance.
	if ctx.Err() != nil {
		return
	}

	if err := c.store.Merge(ctx, file.history); err != nil {
		if ctx.Err() == nil {
			c.report.NotWritten++
		}
		return
	}

	c.report.Merged++
	c.indexFile(file, ClassInteractive, "")
}

func (c *catchUpRun) indexFile(file transcript, class Class, reason string) {
	harnessName, sessionID := indexedKey(file.history)
	c.index.Files[file.path] = importedFile{
		fileStamp: file.stamp,
		Harness:   harnessName,
		SessionID: sessionID,
		Class:     class,
		Reason:    reason,
	}

	c.unsaved++
	if c.unsaved%importSaveInterval == 0 {
		c.saveIndex()
	}
}

func (c *catchUpRun) saveIndex() {
	if c.unsaved == 0 {
		return
	}

	if err := writeJSON(importIndexPath(c.store.dir), c.index); err != nil {
		c.store.logger.Warn("records: write of the import index failed", "err", err)
		return
	}
	c.unsaved = 0
}

// importTarget returns the canonical directory of the record that the
// history of historyReport gives. When it gives no record, recordable is
// false and reason tells why, if the reason is known. The rules are those of
// Merge.
func (s *Store) importTarget(historyReport provider.HistoryReport) (dir, reason string, recordable bool) {
	history := historyReport.History
	class := Class(history.Class)
	if class == ClassExcluded {
		return "", historyReport.ExcludedReason, false
	}
	if class != ClassInteractive {
		return "", reasonUnknownClass, false
	}

	key := Key{Harness: harness.Kind(history.Harness), SessionID: history.SessionID}
	if !key.valid() {
		return "", reasonNotRecordable, false
	}

	canonical, err := canonicalDir(history.Dir)
	if err != nil {
		return "", reasonNotRecordable, false
	}
	if s.inOverseerDir(canonical) {
		return "", reasonOverseer, false
	}
	return canonical, "", true
}

// launchSites returns the harness and the directory of each pending launch.
func (s *Store) launchSites() map[launchSite]bool {
	s.mu.RLock()
	defer s.mu.RUnlock()

	sites := make(map[launchSite]bool, len(s.index.pending))
	for _, launch := range s.index.pending {
		sites[launchSite{harness: launch.Harness, dir: launch.Dir}] = true
	}
	return sites
}

// loadImportIndex reads the index of the last run. With no usable index, the
// run reads all transcripts again; the merge of a known session changes
// nothing.
func (s *Store) loadImportIndex() importIndex {
	empty := importIndex{Schema: importSchemaVersion, Files: make(map[string]importedFile)}

	index, err := readJSON[importIndex](importIndexPath(s.dir))
	if errors.Is(err, fs.ErrNotExist) {
		return empty
	}
	if err != nil || index.Schema != importSchemaVersion || index.Files == nil {
		s.logger.Warn("records: import index not usable, all transcripts are read again")
		return empty
	}
	return index
}

func importIndexPath(dir string) string {
	return filepath.Join(dir, importIndexName)
}

func stampOf(path string) (fileStamp, error) {
	info, err := os.Stat(path)
	if err != nil {
		return fileStamp{}, err
	}
	return fileStamp{Size: info.Size(), MtimeNS: info.ModTime().UnixNano()}, nil
}

// indexedKey returns the harness and the session ID for the index. An ID that
// cannot be a file name can be any text of the transcript, so it stays out.
func indexedKey(history provider.History) (harnessName, sessionID string) {
	key := Key{Harness: harness.Kind(history.Harness), SessionID: history.SessionID}
	if !key.valid() {
		return "", ""
	}
	return history.Harness, history.SessionID
}
