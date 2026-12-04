package records

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/guilhermehto/cogitator/internal/harness"
	"github.com/guilhermehto/cogitator/internal/pathnorm"
)

const recordFileSuffix = ".json"

// Reader gives read access to the records. Record lists are newest first by
// updated_at. A file that is not a valid record is left out.
type Reader interface {
	All() ([]Record, error)
	Get(kind harness.Kind, sessionID string) (Record, bool, error)
	// ByDir returns the records of the sessions that ran in dir.
	ByDir(dir string) ([]Record, error)
	ByTask(tracker, id string) ([]Record, error)
	// Pending returns the launches that no session has claimed, oldest first.
	Pending() ([]Pending, error)
}

// Open returns a Reader over the record files in dir (see Dir). It needs no
// Store and no lock: the writer replaces each file with a rename. Each call
// reads the files again.
func Open(dir string) Reader {
	return fileReader{dir: dir}
}

type fileReader struct {
	dir string
}

func (r fileReader) All() ([]Record, error) {
	ix, _, err := loadIndex(r.dir)
	if err != nil {
		return nil, err
	}
	return ix.all(), nil
}

func (r fileReader) Get(kind harness.Kind, sessionID string) (Record, bool, error) {
	key := Key{Harness: kind, SessionID: sessionID}
	if !key.valid() {
		return Record{}, false, nil
	}

	rec, err := readJSON[Record](recordPath(r.dir, key))
	if errors.Is(err, fs.ErrNotExist) {
		return Record{}, false, nil
	}
	if err != nil {
		return Record{}, false, err
	}
	return rec, rec.Key() == key, nil
}

func (r fileReader) ByDir(dir string) ([]Record, error) {
	ix, _, err := loadIndex(r.dir)
	if err != nil {
		return nil, err
	}
	return ix.inDir(dir)
}

func (r fileReader) ByTask(tracker, id string) ([]Record, error) {
	ix, _, err := loadIndex(r.dir)
	if err != nil {
		return nil, err
	}
	return ix.withTask(tracker, id), nil
}

func (r fileReader) Pending() ([]Pending, error) {
	ix, _, err := loadIndex(r.dir)
	if err != nil {
		return nil, err
	}
	return ix.pendingLaunches(), nil
}

type taskRef struct {
	tracker string
	id      string
}

type keySet map[Key]struct{}

// index holds the records by key, by canonical dir and by task, and the
// pending launches by launch ID.
type index struct {
	byKey   map[Key]Record
	byDir   map[string]keySet
	byTask  map[taskRef]keySet
	pending map[string]Pending
}

func newIndex() *index {
	return &index{
		byKey:   map[Key]Record{},
		byDir:   map[string]keySet{},
		byTask:  map[taskRef]keySet{},
		pending: map[string]Pending{},
	}
}

func (ix *index) put(rec Record) {
	key := rec.Key()
	if old, ok := ix.byKey[key]; ok {
		delete(ix.byDir[old.Dir], key)
		delete(ix.byTask[taskRefOf(old.Task)], key)
	}

	ix.byKey[key] = rec
	addKey(ix.byDir, rec.Dir, key)
	if rec.Task != (Task{}) {
		addKey(ix.byTask, taskRefOf(rec.Task), key)
	}
}

func taskRefOf(task Task) taskRef {
	return taskRef{tracker: task.Tracker, id: task.ID}
}

func addKey[K comparable](sets map[K]keySet, group K, key Key) {
	if sets[group] == nil {
		sets[group] = keySet{}
	}
	sets[group][key] = struct{}{}
}

func (ix *index) all() []Record {
	records := make([]Record, 0, len(ix.byKey))
	for _, rec := range ix.byKey {
		records = append(records, rec)
	}
	return newestFirst(records)
}

func (ix *index) inDir(dir string) ([]Record, error) {
	canonical, err := canonicalDir(dir)
	if err != nil {
		return nil, err
	}
	return ix.records(ix.byDir[canonical]), nil
}

func (ix *index) withTask(tracker, id string) []Record {
	return ix.records(ix.byTask[taskRef{tracker: tracker, id: id}])
}

func (ix *index) records(keys keySet) []Record {
	records := make([]Record, 0, len(keys))
	for key := range keys {
		records = append(records, ix.byKey[key])
	}
	return newestFirst(records)
}

func newestFirst(records []Record) []Record {
	slices.SortFunc(records, func(a, b Record) int {
		if byTime := b.UpdatedAt.Compare(a.UpdatedAt); byTime != 0 {
			return byTime
		}
		return cmp.Compare(a.Key().String(), b.Key().String())
	})
	return records
}

func (ix *index) pendingLaunches() []Pending {
	launches := make([]Pending, 0, len(ix.pending))
	for _, launch := range ix.pending {
		launches = append(launches, launch)
	}

	slices.SortFunc(launches, func(a, b Pending) int {
		if byTime := a.Launch.At.Compare(b.Launch.At); byTime != 0 {
			return byTime
		}
		return cmp.Compare(a.LaunchID, b.LaunchID)
	})
	return launches
}

// canonicalDir returns the canonical form of an absolute directory. It
// refuses a relative path, because pathnorm.Canonical resolves that against
// the working directory of this process.
func canonicalDir(dir string) (string, error) {
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("records: directory is not an absolute path")
	}
	return pathnorm.Canonical(dir)
}

func recordPath(dir string, key Key) string {
	return filepath.Join(dir, string(key.Harness), key.SessionID+recordFileSuffix)
}

func pendingPath(dir, launchID string) string {
	return filepath.Join(dir, pendingDirName, launchID+recordFileSuffix)
}

// loadIndex reads all record and pending files below dir. It also returns the
// number of files that it left out because they are not valid. A missing dir
// gives an empty index.
func loadIndex(dir string) (*index, int, error) {
	ix := newIndex()

	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return ix, 0, nil
	}
	if err != nil {
		return nil, 0, fmt.Errorf("read records dir %s: %w", dir, err)
	}

	skipped := 0
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		names, err := jsonFileNames(filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, 0, err
		}
		if entry.Name() == pendingDirName {
			skipped += ix.loadPending(dir, names)
		} else {
			skipped += ix.loadRecords(dir, harness.Kind(entry.Name()), names)
		}
	}
	return ix, skipped, nil
}

// jsonFileNames returns the base names, with no suffix, of the JSON files in
// dir.
func jsonFileNames(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read records dir %s: %w", dir, err)
	}

	var names []string
	for _, entry := range entries {
		name, isJSON := strings.CutSuffix(entry.Name(), recordFileSuffix)
		if isJSON && !entry.IsDir() {
			names = append(names, name)
		}
	}
	return names, nil
}

func (ix *index) loadRecords(dir string, kind harness.Kind, sessionIDs []string) (skipped int) {
	for _, sessionID := range sessionIDs {
		key := Key{Harness: kind, SessionID: sessionID}
		rec, err := readJSON[Record](recordPath(dir, key))
		if err != nil || !key.valid() || rec.Key() != key {
			skipped++
			continue
		}
		ix.put(rec)
	}
	return skipped
}

func (ix *index) loadPending(dir string, launchIDs []string) (skipped int) {
	for _, launchID := range launchIDs {
		launch, err := readJSON[Pending](pendingPath(dir, launchID))
		if err != nil || launch.LaunchID != launchID {
			skipped++
			continue
		}
		ix.pending[launchID] = launch
	}
	return skipped
}

func readJSON[T any](path string) (T, error) {
	var value T

	data, err := os.ReadFile(path)
	if err != nil {
		return value, err
	}
	if err := json.Unmarshal(data, &value); err != nil {
		return value, fmt.Errorf("parse %s: %w", path, err)
	}
	return value, nil
}
