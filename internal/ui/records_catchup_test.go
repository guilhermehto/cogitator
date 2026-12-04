package ui

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/guilhermehto/cogitator/internal/config"
	"github.com/guilhermehto/cogitator/internal/harness"
	"github.com/guilhermehto/cogitator/internal/records"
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

func startTestRecords(t *testing.T, ctx context.Context) (*records.Store, string) {
	t.Helper()

	recordsDir := records.Dir(t.TempDir())
	store, err := records.NewStore(records.Options{
		Dir:    recordsDir,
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

func isClosed(signal <-chan struct{}) bool {
	select {
	case <-signal:
		return true
	default:
		return false
	}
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
	store, recordsDir := startTestRecords(t, ctx)
	places := &placeHolder{}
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

func TestCatchUpRecordsWaitsForTheFirstPlaces(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store, recordsDir := startTestRecords(t, ctx)
	places := &placeHolder{}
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
	store, recordsDir := startTestRecords(t, ctx)
	cancel()

	catchUpRecords(ctx, store, &placeHolder{}, harnessHomes(t))

	if _, err := os.Stat(filepath.Join(recordsDir, "import.json")); err == nil {
		t.Error("the catch-up ran after the context was done")
	}
}

func TestCatchUpRecordsDoesNothingWithNoStore(t *testing.T) {
	catchUpRecords(context.Background(), nil, nil, harnessHomes(t))
}
