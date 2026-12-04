package records_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/guilhermehto/cogitator/internal/harness"
	"github.com/guilhermehto/cogitator/internal/provider"
	"github.com/guilhermehto/cogitator/internal/records"
)

// transcriptReader reads the test transcripts: files that hold a
// provider.HistoryReport as JSON. It keeps the paths that it read.
type transcriptReader struct {
	paths []string
	// onRead, if set, runs before each read.
	onRead func(path string)
}

func (r *transcriptReader) read(path string) (provider.HistoryReport, error) {
	if r.onRead != nil {
		r.onRead(path)
	}
	r.paths = append(r.paths, path)

	var report provider.HistoryReport
	data, err := os.ReadFile(path)
	if err != nil {
		return report, err
	}
	err = json.Unmarshal(data, &report)
	return report, err
}

func (r *transcriptReader) sources(paths ...string) []records.Source {
	return []records.Source{{Paths: paths, Read: r.read}}
}

// catchUp runs one catch-up of paths and returns its report and the paths
// that this run read.
func (r *transcriptReader) catchUp(ctx context.Context, store *records.Store, paths ...string) (records.CatchUpReport, []string) {
	r.paths = nil
	report := store.CatchUp(ctx, r.sources(paths...))
	return report, r.paths
}

// writeTranscript writes history as the transcript of its session in dir.
func writeTranscript(t *testing.T, dir string, history provider.History) string {
	t.Helper()

	return writeReadReport(t, dir, provider.HistoryReport{History: history})
}

// writeReadReport writes the transcript of a session in dir. The reader
// returns report when it reads that transcript.
func writeReadReport(t *testing.T, dir string, report provider.HistoryReport) string {
	t.Helper()

	history := report.History
	path := filepath.Join(dir, fmt.Sprintf("%s-%s.jsonl", history.Harness, filepath.Base(history.SessionID)))
	writeReadReportAt(t, path, report)
	return path
}

func writeTranscriptAt(t *testing.T, path string, history provider.History) {
	t.Helper()

	writeReadReportAt(t, path, provider.HistoryReport{History: history})
}

func writeReadReportAt(t *testing.T, path string, report provider.HistoryReport) {
	t.Helper()

	data, err := json.Marshal(report)
	if err != nil {
		t.Fatalf("marshal history report: %v", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write transcript: %v", err)
	}
}

func claudeHistory(sessionID, dir string, startedAt time.Time) provider.History {
	history := codexHistory(sessionID, dir, startedAt)
	history.Harness = string(harness.KindClaudeCode)
	history.TranscriptPath = "/transcripts/" + sessionID + ".jsonl"
	return history
}

// withPrompts returns history with count prompts, of which it holds the
// first and the last 5, as a transcript reader gives them.
func withPrompts(history provider.History, count int) provider.History {
	const recent = 5

	history.Prompts = nil
	for n := 1; n <= count; n++ {
		if n == 1 || n > count-recent {
			history.Prompts = append(history.Prompts, provider.Turn{At: history.StartedAt, Text: fmt.Sprintf("transcript prompt %d", n)})
		}
	}
	history.PromptCount = count
	return history
}

type importEntry struct {
	Size      int64  `json:"size"`
	MtimeNS   int64  `json:"mtime_ns"`
	Harness   string `json:"harness"`
	SessionID string `json:"session_id"`
	Class     string `json:"class"`
	Reason    string `json:"reason"`
}

func importIndexFile(recordsDir string) string {
	return filepath.Join(recordsDir, "import.json")
}

func readImportIndex(t *testing.T, recordsDir string) map[string]importEntry {
	t.Helper()

	data, err := os.ReadFile(importIndexFile(recordsDir))
	if err != nil {
		t.Fatalf("read import index: %v", err)
	}

	var index struct {
		Schema int                    `json:"schema"`
		Files  map[string]importEntry `json:"files"`
	}
	if err := json.Unmarshal(data, &index); err != nil {
		t.Fatalf("parse import index: %v", err)
	}
	if index.Schema != 1 {
		t.Errorf("import index schema = %d, want 1", index.Schema)
	}
	return index.Files
}

func assertRead(t *testing.T, got []string, want ...string) {
	t.Helper()

	if !slices.Equal(got, want) {
		t.Errorf("the run read %v, want %v", got, want)
	}
}

func TestCatchUp_ImportsTheInteractiveSessionsAndMarksTheOthersExcluded(t *testing.T) {
	store, recordsDir := startStore(t, records.Options{})
	transcripts := t.TempDir()
	dir := sessionDir(t)
	headless := claudeHistory("headless", dir, sessionStart)
	headless.Class = string(records.ClassExcluded)
	claudePath := writeTranscript(t, transcripts, claudeHistory("claude-1", dir, sessionStart))
	codexPath := writeTranscript(t, transcripts, codexHistory("codex-1", dir, sessionStart))
	headlessPath := writeTranscript(t, transcripts, headless)
	reader := &transcriptReader{}

	report := store.CatchUp(context.Background(), []records.Source{
		{Paths: []string{claudePath, headlessPath}, Read: reader.read},
		{Paths: []string{codexPath}, Read: reader.read},
	})

	if report.Files != 3 || report.Merged != 2 || report.Excluded != 1 {
		t.Errorf("report = %+v, want 3 files, 2 merged, 1 excluded", report)
	}
	all, err := store.All()
	if err != nil || len(all) != 2 {
		t.Fatalf("All = %d records (error %v), want 2", len(all), err)
	}
	for _, rec := range all {
		if rec.Origin != records.OriginImport || rec.Prompts.Count != 1 {
			t.Errorf("record %s: origin = %q, prompts.count = %d", rec.Key(), rec.Origin, rec.Prompts.Count)
		}
	}

	index := readImportIndex(t, recordsDir)
	if len(index) != 3 {
		t.Fatalf("import index has %d entries, want 3", len(index))
	}
	if got := index[claudePath]; got.Class != "interactive" || got.Harness != "claude-code" || got.SessionID != "claude-1" {
		t.Errorf("entry of the claude code transcript = %+v", got)
	}
	if got := index[codexPath]; got.Class != "interactive" || got.Harness != "codex" || got.SessionID != "codex-1" {
		t.Errorf("entry of the codex rollout = %+v", got)
	}
	if got := index[headlessPath]; got.Class != "excluded" || got.Size == 0 || got.MtimeNS == 0 {
		t.Errorf("entry of the headless transcript = %+v", got)
	}
	assertMode(t, importIndexFile(recordsDir), 0o600)
}

func TestCatchUp_ReadsOnlyTheFilesThatChanged(t *testing.T) {
	ctx := context.Background()
	store, _ := startStore(t, records.Options{})
	transcripts := t.TempDir()
	dir := sessionDir(t)
	grows := codexHistory("grows", dir, sessionStart)
	headless := codexHistory("headless", dir, sessionStart)
	headless.Class = string(records.ClassExcluded)
	paths := []string{
		writeTranscript(t, transcripts, codexHistory("stays", dir, sessionStart)),
		writeTranscript(t, transcripts, grows),
		writeTranscript(t, transcripts, headless),
	}
	reader := &transcriptReader{}
	reader.catchUp(ctx, store, paths...)

	report, read := reader.catchUp(ctx, store, paths...)
	assertRead(t, read)
	if report.Unchanged != 3 {
		t.Errorf("report = %+v, want 3 unchanged files", report)
	}

	writeTranscript(t, transcripts, withPrompts(grows, 4))
	_, read = reader.catchUp(ctx, store, paths...)
	assertRead(t, read, paths[1])
	if got := mustGet(t, store, harness.KindCodex, "grows").Prompts.Count; got != 4 {
		t.Errorf("prompts.count = %d, want 4 after the transcript grew", got)
	}
}

func TestCatchUp_KeepsTheTaskLinkAndTheHigherPromptCountOfTheRecord(t *testing.T) {
	ctx := context.Background()
	store, _ := startStore(t, records.Options{})
	dir := sessionDir(t)
	key := records.Key{Harness: harness.KindClaudeCode, SessionID: "linked"}
	task := records.Task{Tracker: "beads", ID: "lzu.8", Title: "Import the records"}
	for n := 1; n <= 9; n++ {
		at := sessionStart.Add(time.Duration(n) * time.Minute)
		store.Turn(claudeTurn(key.SessionID, dir, provider.TurnPrompt, fmt.Sprintf("live %d", n), at))
	}
	if _, err := store.Link(ctx, key, records.LinkUpdate{Task: &task}); err != nil {
		t.Fatalf("Link: %v", err)
	}
	behind := withPrompts(claudeHistory(key.SessionID, dir, sessionStart), 7)
	reader := &transcriptReader{}

	report, _ := reader.catchUp(ctx, store, writeTranscript(t, t.TempDir(), behind))

	if report.Merged != 1 {
		t.Fatalf("report = %+v, want 1 merged file", report)
	}
	rec := mustGet(t, store, key.Harness, key.SessionID)
	if rec.Task != task {
		t.Errorf("task = %+v, want %+v", rec.Task, task)
	}
	if rec.Prompts.Count != 9 || rec.Prompts.First.Text != "live 1" {
		t.Errorf("prompts = %+v, want the 9 live prompts", rec.Prompts)
	}
	if rec.Origin != records.OriginLive {
		t.Errorf("origin = %q, want live", rec.Origin)
	}
}

func TestCatchUp_ContinuesAStoppedRunFromTheIndex(t *testing.T) {
	store, recordsDir := startStore(t, records.Options{})
	transcripts := t.TempDir()
	dir := sessionDir(t)
	paths := []string{
		writeTranscript(t, transcripts, codexHistory("first", dir, sessionStart)),
		writeTranscript(t, transcripts, codexHistory("second", dir, sessionStart)),
		writeTranscript(t, transcripts, codexHistory("third", dir, sessionStart)),
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reader := &transcriptReader{onRead: func(path string) {
		if path == paths[1] {
			cancel()
		}
	}}

	report, read := reader.catchUp(ctx, store, paths...)

	assertRead(t, read, paths[0], paths[1])
	if !report.Stopped {
		t.Errorf("report = %+v, want a stopped run", report)
	}
	if index := readImportIndex(t, recordsDir); len(index) != 1 || index[paths[0]].SessionID != "first" {
		t.Fatalf("import index after the stop = %+v, want only the first file", index)
	}

	reader.onRead = nil
	_, read = reader.catchUp(context.Background(), store, paths...)

	assertRead(t, read, paths[1], paths[2])
	if all, err := store.All(); err != nil || len(all) != 3 {
		t.Errorf("All = %d records (error %v), want 3", len(all), err)
	}
}

func TestCatchUp_SavesTheIndexWhileTheRunGoesOn(t *testing.T) {
	store, recordsDir := startStore(t, records.Options{})
	transcripts := t.TempDir()
	dir := sessionDir(t)
	var paths []string
	for n := range 60 {
		paths = append(paths, writeTranscript(t, transcripts, codexHistory(fmt.Sprintf("session-%d", n), dir, sessionStart)))
	}
	lastPath := paths[len(paths)-1]
	entriesAtLastRead := 0
	reader := &transcriptReader{onRead: func(path string) {
		if path == lastPath {
			entriesAtLastRead = len(readImportIndex(t, recordsDir))
		}
	}}

	reader.catchUp(context.Background(), store, paths...)

	if entriesAtLastRead == 0 {
		t.Error("the index on the disk was empty at the read of the last file")
	}
	if got := len(readImportIndex(t, recordsDir)); got != len(paths) {
		t.Errorf("import index has %d entries at the end, want %d", got, len(paths))
	}
}

func TestCatchUp_CountsABadFileAndContinues(t *testing.T) {
	ctx := context.Background()
	store, recordsDir := startStore(t, records.Options{})
	transcripts := t.TempDir()
	missingPath := filepath.Join(transcripts, "missing.jsonl")
	brokenPath := filepath.Join(transcripts, "broken.jsonl")
	if err := os.WriteFile(brokenPath, []byte("not a transcript"), 0o600); err != nil {
		t.Fatal(err)
	}
	goodPath := writeTranscript(t, transcripts, codexHistory("good", sessionDir(t), sessionStart))
	reader := &transcriptReader{}

	report, _ := reader.catchUp(ctx, store, missingPath, brokenPath, goodPath)

	if report.Unreadable != 2 || report.Merged != 1 {
		t.Errorf("report = %+v, want 2 unreadable files and 1 merged file", report)
	}
	mustGet(t, store, harness.KindCodex, "good")
	if index := readImportIndex(t, recordsDir); len(index) != 1 || index[goodPath].Class != "interactive" {
		t.Errorf("import index = %+v, want only the good file", index)
	}

	_, read := reader.catchUp(ctx, store, missingPath, brokenPath, goodPath)
	assertRead(t, read, brokenPath)
}

func TestCatchUp_MarksEachTranscriptThatGivesNoRecord(t *testing.T) {
	overseerDir := sessionDir(t)
	dir := sessionDir(t)
	unknownClass := claudeHistory("unknown", dir, sessionStart)
	unknownClass.Class = string(records.ClassUnknown)
	readOf := func(history provider.History) provider.HistoryReport {
		return provider.HistoryReport{History: history}
	}
	excludedRead := func(sessionID, reason string) provider.HistoryReport {
		history := claudeHistory(sessionID, dir, sessionStart)
		history.Class = string(records.ClassExcluded)
		return provider.HistoryReport{History: history, ExcludedReason: reason}
	}

	cases := []struct {
		name          string
		read          provider.HistoryReport
		wantReason    string
		wantSessionID string
	}{
		{"a session in the overseer dir", readOf(claudeHistory("overseer", filepath.Join(overseerDir, "sub"), sessionStart)), "overseer", "overseer"},
		{"a session of an unknown class", readOf(unknownClass), "unknown_class", "unknown"},
		{"a subagent", excludedRead("subagent-1", provider.ExcludedSubagent), "subagent", "subagent-1"},
		{"a headless run", excludedRead("headless-1", provider.ExcludedHeadless), "headless", "headless-1"},
		{"an excluded session with no reason from the reader", excludedRead("no-reason", ""), "", "no-reason"},
		{"a session with a relative dir", readOf(claudeHistory("relative", "some/dir", sessionStart)), "not_recordable", "relative"},
		{"a session ID that cannot be a file name", readOf(claudeHistory("../escape", dir, sessionStart)), "not_recordable", ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store, recordsDir := startStore(t, records.Options{OverseerDir: overseerDir})
			path := writeReadReport(t, t.TempDir(), tc.read)
			reader := &transcriptReader{}

			report, _ := reader.catchUp(context.Background(), store, path)

			if report.Excluded != 1 || report.Merged != 0 {
				t.Errorf("report = %+v, want 1 excluded file", report)
			}
			assertNoRecords(t, store)
			got := readImportIndex(t, recordsDir)[path]
			if got.Class != "excluded" || got.Reason != tc.wantReason || got.SessionID != tc.wantSessionID {
				t.Errorf("index entry = %+v, want class excluded, reason %q, session ID %q", got, tc.wantReason, tc.wantSessionID)
			}

			_, read := reader.catchUp(context.Background(), store, path)
			assertRead(t, read)
		})
	}
}

func TestCatchUp_TheOldestSessionInTheDirClaimsThePendingLaunch(t *testing.T) {
	store, recordsDir := startStore(t, records.Options{})
	transcripts := t.TempDir()
	dir := sessionDir(t)
	mustPutPending(t, store, codexLaunch("launch-1", dir, sessionStart))
	laterPath := writeTranscript(t, transcripts, codexHistory("later", dir, sessionStart.Add(30*time.Minute)))
	dispatchedPath := writeTranscript(t, transcripts, codexHistory("dispatched", dir, sessionStart.Add(time.Minute)))
	reader := &transcriptReader{}

	report, _ := reader.catchUp(context.Background(), store, laterPath, dispatchedPath)

	if report.Merged != 2 {
		t.Fatalf("report = %+v, want 2 merged files", report)
	}
	dispatched := mustGet(t, store, harness.KindCodex, "dispatched")
	if dispatched.Origin != records.OriginDispatch || dispatched.Name != "store" {
		t.Errorf("oldest session: origin = %q, name = %q; want it to claim the launch", dispatched.Origin, dispatched.Name)
	}
	if later := mustGet(t, store, harness.KindCodex, "later"); later.Origin != records.OriginImport {
		t.Errorf("later session: origin = %q, want import", later.Origin)
	}
	assertPendingLaunches(t, store, recordsDir)
	if got := len(readImportIndex(t, recordsDir)); got != 2 {
		t.Errorf("import index has %d entries, want 2", got)
	}
}

func TestCatchUp_KeepsSessionTextOutOfTheLogAndTheIndex(t *testing.T) {
	const secret = "MARKER-7f3a"
	var logOutput bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logOutput, &slog.HandlerOptions{Level: slog.LevelDebug}))
	store, recordsDir := startStore(t, records.Options{Logger: logger})
	transcripts := t.TempDir()
	dir := sessionDir(t)
	spoken := codexHistory("spoken", dir, sessionStart)
	spoken.Title = secret
	spoken.Prompts = []provider.Turn{{At: sessionStart, Text: secret}}
	spoken.LastReply = provider.Turn{At: sessionStart, Text: secret}
	badID := codexHistory("../"+secret, dir, sessionStart)
	brokenPath := filepath.Join(transcripts, "broken.jsonl")
	if err := os.WriteFile(brokenPath, []byte(secret), 0o600); err != nil {
		t.Fatal(err)
	}
	badIDPath := filepath.Join(transcripts, "bad-id.jsonl")
	writeTranscriptAt(t, badIDPath, badID)
	reader := &transcriptReader{}

	reader.catchUp(context.Background(), store, writeTranscript(t, transcripts, spoken), badIDPath, brokenPath)

	if !strings.Contains(logOutput.String(), "catch-up done") {
		t.Errorf("log output has no line for the run:\n%s", logOutput.String())
	}
	if strings.Contains(logOutput.String(), secret) {
		t.Errorf("log output holds session text:\n%s", logOutput.String())
	}
	index, err := os.ReadFile(importIndexFile(recordsDir))
	if err != nil {
		t.Fatalf("read import index: %v", err)
	}
	if strings.Contains(string(index), secret) {
		t.Errorf("import index holds session text:\n%s", index)
	}
}
