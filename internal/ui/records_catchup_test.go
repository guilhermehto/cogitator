package ui

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/guilhermehto/cogitator/internal/config"
	"github.com/guilhermehto/cogitator/internal/harness"
	"github.com/guilhermehto/cogitator/internal/provider"
	"github.com/guilhermehto/cogitator/internal/records"
	"github.com/guilhermehto/cogitator/internal/settings"
)

const (
	claudeHistoryFixtures = "../claudecode/testdata/history"
	codexHistoryFixtures  = "../codex/testdata/history"
)

func copyFixture(t *testing.T, fixture, dest string) string {
	t.Helper()

	data, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dest, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return dest
}

// harnessHomes makes a Claude Code home and a Codex home with one interactive
// session each, one headless Claude Code run, and one subagent transcript
// below the top level.
func harnessHomes(t *testing.T) *config.Config {
	t.Helper()

	claudeHome := t.TempDir()
	project := filepath.Join(claudeHome, "projects", "-work-project")
	copyFixture(t, filepath.Join(claudeHistoryFixtures, "interactive", "00000000-0000-4000-8000-000000000001.jsonl"),
		filepath.Join(project, "00000000-0000-4000-8000-000000000001.jsonl"))
	copyFixture(t, filepath.Join(claudeHistoryFixtures, "headless", "00000000-0000-4000-8000-000000000002.jsonl"),
		filepath.Join(project, "00000000-0000-4000-8000-000000000002.jsonl"))
	copyFixture(t, filepath.Join(claudeHistoryFixtures, "subagent", "agent-a000000000000001.jsonl"),
		filepath.Join(project, "00000000-0000-4000-8000-000000000001", "subagents", "agent-a000000000000001.jsonl"))

	codexHome := t.TempDir()
	copyFixture(t, filepath.Join(codexHistoryFixtures, "user_message.jsonl"),
		filepath.Join(codexHome, "sessions", "2026", "12", "04", "rollout-2026-12-04T11-00-00-00000000-0000-4000-8000-000000000011.jsonl"))
	copyFixture(t, filepath.Join(codexHistoryFixtures, "user_message.jsonl"),
		filepath.Join(codexHome, "sessions", "2026", "12", "04", "notes.jsonl"))

	return &config.Config{
		ClaudeCodeEnabled: true,
		ClaudeCodeHome:    claudeHome,
		CodexEnabled:      true,
		CodexHome:         codexHome,
	}
}

// startTestRecords runs a record store that reads its places from places, as
// startRecords wires them.
func startTestRecords(t *testing.T, ctx context.Context, places *placeHolder) (*records.Store, string) {
	t.Helper()

	recordsDir := records.Dir(t.TempDir())
	store, err := records.NewStore(records.Options{
		Dir:    recordsDir,
		Places: places,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		store.Run(ctx)
	}()
	t.Cleanup(func() { <-stopped })
	return store, recordsDir
}

// subagentRolloutLine is the meta line of a Codex subagent: its source is an
// object.
const subagentRolloutLine = `{"timestamp":"2026-12-04T11:10:00.000Z","type":"session_meta","payload":{"id":"00000000-0000-4000-8000-000000000013","cwd":"/tmp/history/project","source":{"subagent":{"thread_spawn":{"parent_thread_id":"00000000-0000-4000-8000-000000000011","depth":1}}}}}` + "\n"

// importReasons returns the reason of each transcript in the import index.
func importReasons(t *testing.T, recordsDir string) map[string]string {
	t.Helper()

	data, err := os.ReadFile(filepath.Join(recordsDir, "import.json"))
	if err != nil {
		t.Fatalf("read import index: %v", err)
	}

	var index struct {
		Files map[string]struct {
			Reason string `json:"reason"`
		} `json:"files"`
	}
	if err := json.Unmarshal(data, &index); err != nil {
		t.Fatalf("parse import index: %v", err)
	}

	reasons := make(map[string]string, len(index.Files))
	for path, file := range index.Files {
		reasons[path] = file.Reason
	}
	return reasons
}

func isClosed(signal <-chan struct{}) bool {
	select {
	case <-signal:
		return true
	default:
		return false
	}
}

func hasValue(signal <-chan struct{}) bool {
	select {
	case <-signal:
		return true
	default:
		return false
	}
}

// importedRecord returns the one record of kind that the catch-up made.
func importedRecord(t *testing.T, reader records.Reader, kind harness.Kind) records.Record {
	t.Helper()

	all, err := reader.All()
	if err != nil {
		t.Fatalf("All: %v", err)
	}
	position := slices.IndexFunc(all, func(rec records.Record) bool {
		return rec.Harness == kind
	})
	if position < 0 {
		t.Fatalf("no record for %s in %d records", kind, len(all))
	}
	return all[position]
}

// waitForPlaceOnDisk reads the record file of key until it has a place. The
// repair runs on its own goroutine, so the test cannot wait for it directly.
func waitForPlaceOnDisk(t *testing.T, recordsDir string, key records.Key) records.Place {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		rec, found, err := records.Open(recordsDir).Get(key.Harness, key.SessionID)
		if err == nil && found && rec.Place.Kind != "" {
			return rec.Place
		}
		time.Sleep(10 * time.Millisecond)
	}

	t.Fatalf("the record file of %s got no place", key)
	return records.Place{}
}

func TestPlaceHolderIsReadyAfterTheFirstSet(t *testing.T) {
	holder := &placeHolder{}
	ready := holder.ready()

	if isClosed(ready) {
		t.Fatal("ready before the first Set")
	}

	holder.Set(nil, nil)
	holder.Set(nil, nil)

	if !isClosed(ready) || !isClosed(holder.ready()) {
		t.Error("not ready after the first Set")
	}
}

func TestPlaceHolderTellsOnlyOfASetThatAddsADirectory(t *testing.T) {
	row := placeRow(placeRepo, placeDir, placeBranch)
	tests := []struct {
		name      string
		rows      []settings.Row
		wantAdded bool
	}{
		{name: "first set with no directory", rows: nil, wantAdded: false},
		{name: "set with a new directory", rows: []settings.Row{row}, wantAdded: true},
		{name: "set with the same directory", rows: []settings.Row{row}, wantAdded: false},
		{name: "set that removes the directory", rows: nil, wantAdded: false},
		{name: "set that brings the directory back", rows: []settings.Row{row}, wantAdded: true},
	}
	holder := &placeHolder{}
	added := holder.placesAdded()

	for _, tc := range tests {
		holder.Set(tc.rows, nil)

		if got := hasValue(added); got != tc.wantAdded {
			t.Errorf("%s: told of added places = %v, want %v", tc.name, got, tc.wantAdded)
		}
	}
}

func TestTranscriptSourcesListTopLevelTranscriptsAndRollouts(t *testing.T) {
	cfg := harnessHomes(t)

	sources := transcriptSources(cfg)

	if len(sources) != 2 {
		t.Fatalf("got %d sources, want 2", len(sources))
	}
	wantClaude := []string{
		filepath.Join(cfg.ClaudeCodeHome, "projects", "-work-project", "00000000-0000-4000-8000-000000000001.jsonl"),
		filepath.Join(cfg.ClaudeCodeHome, "projects", "-work-project", "00000000-0000-4000-8000-000000000002.jsonl"),
	}
	if !slices.Equal(sources[0].Paths, wantClaude) {
		t.Errorf("claude code transcripts = %v, want %v", sources[0].Paths, wantClaude)
	}
	wantCodex := []string{
		filepath.Join(cfg.CodexHome, "sessions", "2026", "12", "04", "rollout-2026-12-04T11-00-00-00000000-0000-4000-8000-000000000011.jsonl"),
	}
	if !slices.Equal(sources[1].Paths, wantCodex) {
		t.Errorf("codex rollouts = %v, want %v", sources[1].Paths, wantCodex)
	}
}

func TestTranscriptSourcesLeaveOutADisabledHarnessAndAMissingHome(t *testing.T) {
	cfg := harnessHomes(t)
	cfg.CodexEnabled = false
	cfg.ClaudeCodeHome = filepath.Join(t.TempDir(), "absent")

	sources := transcriptSources(cfg)

	if len(sources) != 1 || len(sources[0].Paths) != 0 {
		t.Errorf("sources = %+v, want one source with no path", sources)
	}
}

func TestCatchUpRecordsImportsTheSessionsOfBothHarnesses(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	places := &placeHolder{}
	store, recordsDir := startTestRecords(t, ctx, places)
	places.Set(nil, nil)

	catchUpRecords(ctx, store, places, harnessHomes(t))

	all, err := store.All()
	if err != nil || len(all) != 2 {
		t.Fatalf("All = %d records (error %v), want 2", len(all), err)
	}
	index, err := os.ReadFile(filepath.Join(recordsDir, "import.json"))
	if err != nil {
		t.Fatalf("read import index: %v", err)
	}
	if entries, excluded := strings.Count(string(index), `"class"`), strings.Count(string(index), `"class": "excluded"`); entries != 3 || excluded != 1 {
		t.Errorf("import index has %d entries, %d excluded; want 3 and 1", entries, excluded)
	}
	for _, kind := range []harness.Kind{harness.KindClaudeCode, harness.KindCodex} {
		found := slices.ContainsFunc(all, func(rec records.Record) bool {
			return rec.Harness == kind && rec.Origin == records.OriginImport && rec.Prompts.Count > 0
		})
		if !found {
			t.Errorf("no imported record with prompts for %s: %+v", kind, all)
		}
	}
}

func TestCatchUpRecordsWritesTheReasonOfEachExcludedTranscriptIntoTheIndex(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	places := &placeHolder{}
	store, recordsDir := startTestRecords(t, ctx, places)
	places.Set(nil, nil)
	cfg := harnessHomes(t)
	interactiveTranscript := filepath.Join(cfg.ClaudeCodeHome, "projects", "-work-project", "00000000-0000-4000-8000-000000000001.jsonl")
	headlessTranscript := filepath.Join(cfg.ClaudeCodeHome, "projects", "-work-project", "00000000-0000-4000-8000-000000000002.jsonl")
	subagentRollout := filepath.Join(cfg.CodexHome, "sessions", "2026", "12", "04", "rollout-2026-12-04T11-10-00-00000000-0000-4000-8000-000000000013.jsonl")
	if err := os.WriteFile(subagentRollout, []byte(subagentRolloutLine), 0o600); err != nil {
		t.Fatal(err)
	}

	catchUpRecords(ctx, store, places, cfg)

	reasons := importReasons(t, recordsDir)
	want := map[string]string{
		interactiveTranscript: "",
		headlessTranscript:    "headless",
		subagentRollout:       "subagent",
	}
	for path, wantReason := range want {
		got, indexed := reasons[path]
		if !indexed || got != wantReason {
			t.Errorf("reason of %s = %q (indexed %v), want %q", filepath.Base(path), got, indexed, wantReason)
		}
	}
}

func TestCatchUpRecordsFillsThePlaceOfAnImportedRecordWhenALaterSetAddsItsDirectory(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	places := &placeHolder{}
	store, recordsDir := startTestRecords(t, ctx, places)
	places.Set(nil, nil)
	catchUpRecords(ctx, store, places, harnessHomes(t))
	imported := importedRecord(t, store, harness.KindClaudeCode)
	if imported.Place.Kind != "" {
		t.Fatalf("place = %+v, want none while the places do not have the directory", imported.Place)
	}

	places.Set([]settings.Row{placeRow(placeRepo, imported.Dir, placeBranch)}, nil)

	got := waitForPlaceOnDisk(t, recordsDir, imported.Key())
	want := records.Place{Kind: records.PlaceWorktree, Repos: []string{placeRepo}, Branch: placeBranch}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("place in the record file = %+v, want %+v", got, want)
	}
}

func TestCatchUpRecordsFillsThePlaceOfAStoredRecordAfterTheRun(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	places := &placeHolder{}
	store, recordsDir := startTestRecords(t, ctx, places)
	stored := provider.History{
		Harness:   string(harness.KindCodex),
		SessionID: "stored-with-no-place",
		Dir:       canonicalTempDir(t),
		Class:     string(records.ClassInteractive),
	}
	if err := store.Merge(ctx, stored); err != nil {
		t.Fatalf("Merge: %v", err)
	}
	// The places get the directory and nothing waits for the signal, as when
	// the signal was handled before the record was written.
	places.Set([]settings.Row{placeRow(placeRepo, stored.Dir, placeBranch)}, nil)
	<-places.placesAdded()

	catchUpRecords(ctx, store, places, &config.Config{})

	rec, found, err := records.Open(recordsDir).Get(harness.KindCodex, stored.SessionID)
	if err != nil || !found {
		t.Fatalf("Get = found %v, err %v; want the record", found, err)
	}
	want := records.Place{Kind: records.PlaceWorktree, Repos: []string{placeRepo}, Branch: placeBranch}
	if !reflect.DeepEqual(rec.Place, want) {
		t.Errorf("place in the record file = %+v, want %+v", rec.Place, want)
	}
}

func TestCatchUpRecordsWaitsForTheFirstPlaces(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	places := &placeHolder{}
	store, recordsDir := startTestRecords(t, ctx, places)
	cfg := harnessHomes(t)
	done := make(chan struct{})

	go func() {
		defer close(done)
		catchUpRecords(ctx, store, places, cfg)
	}()

	select {
	case <-done:
		t.Fatal("the catch-up ran before the first places")
	case <-time.After(50 * time.Millisecond):
	}
	if _, err := os.Stat(filepath.Join(recordsDir, "import.json")); err == nil {
		t.Fatal("the catch-up wrote the index before the first places")
	}

	places.Set(nil, nil)
	<-done

	if all, _ := store.All(); len(all) != 2 {
		t.Errorf("All = %d records, want 2 after the first places", len(all))
	}
}

func TestCatchUpRecordsStopsWithTheContextWhileItWaits(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	places := &placeHolder{}
	store, recordsDir := startTestRecords(t, ctx, places)
	cancel()

	catchUpRecords(ctx, store, places, harnessHomes(t))

	if _, err := os.Stat(filepath.Join(recordsDir, "import.json")); err == nil {
		t.Error("the catch-up ran after the context was done")
	}
}

func TestCatchUpRecordsDoesNothingWithNoStore(t *testing.T) {
	catchUpRecords(context.Background(), nil, nil, harnessHomes(t))
}
