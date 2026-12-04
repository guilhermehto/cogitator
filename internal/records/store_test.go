package records_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/guilhermehto/cogitator/internal/harness"
	"github.com/guilhermehto/cogitator/internal/pathnorm"
	"github.com/guilhermehto/cogitator/internal/provider"
	"github.com/guilhermehto/cogitator/internal/records"
)

const claudeEntrypointInteractive = "cli"

var sessionStart = time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)

// startStore runs a Store on opts until the test ends. An empty opts.Dir
// becomes a new temp records directory. A nil opts.Now becomes a clock that
// stays one hour after sessionStart.
func startStore(t *testing.T, opts records.Options) (*records.Store, string) {
	t.Helper()

	if opts.Dir == "" {
		opts.Dir = records.Dir(t.TempDir())
	}
	if opts.Now == nil {
		opts.Now = newClock(sessionStart.Add(time.Hour)).now
	}
	store, err := records.NewStore(opts)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		store.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-stopped
	})
	return store, opts.Dir
}

// clock is a clock that a test moves by hand.
type clock struct {
	mu      sync.Mutex
	current time.Time
}

func newClock(start time.Time) *clock {
	return &clock{current: start}
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.current
}

func (c *clock) advance(by time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.current = c.current.Add(by)
}

func flush(t *testing.T, store *records.Store) {
	t.Helper()

	if err := store.Flush(context.Background()); err != nil {
		t.Fatalf("Flush: %v", err)
	}
}

func sessionDir(t *testing.T) string {
	t.Helper()

	dir, err := pathnorm.Canonical(t.TempDir())
	if err != nil {
		t.Fatalf("Canonical: %v", err)
	}
	return dir
}

func claudeTurn(sessionID, dir string, kind provider.TurnKind, text string, at time.Time) provider.TurnEvent {
	return provider.TurnEvent{
		Harness:        harness.KindClaudeCode,
		SessionID:      sessionID,
		Dir:            dir,
		TranscriptPath: "/transcripts/" + sessionID + ".jsonl",
		Source:         claudeEntrypointInteractive,
		Text:           text,
		Kind:           kind,
		At:             at,
	}
}

func codexTurn(sessionID, dir string, kind provider.TurnKind, text string, at time.Time) provider.TurnEvent {
	return provider.TurnEvent{
		Harness:        harness.KindCodex,
		SessionID:      sessionID,
		Dir:            dir,
		TranscriptPath: "/rollouts/" + sessionID + ".jsonl",
		Source:         "cli",
		Text:           text,
		Kind:           kind,
		At:             at,
	}
}

func mustGet(t *testing.T, reader records.Reader, kind harness.Kind, sessionID string) records.Record {
	t.Helper()

	rec, found, err := reader.Get(kind, sessionID)
	if err != nil {
		t.Fatalf("Get(%s, %s): %v", kind, sessionID, err)
	}
	if !found {
		t.Fatalf("Get(%s, %s): no record", kind, sessionID)
	}
	return rec
}

func assertNoRecords(t *testing.T, reader records.Reader) {
	t.Helper()

	all, err := reader.All()
	if err != nil {
		t.Fatalf("All: %v", err)
	}
	if len(all) != 0 {
		t.Errorf("got %d records, want none", len(all))
	}
}

func codexLaunch(launchID, dir string, at time.Time) records.Pending {
	return records.Pending{
		LaunchID: launchID,
		Harness:  harness.KindCodex,
		Dir:      dir,
		Name:     "store",
		Task:     records.Task{Tracker: "beads", ID: "lzu.32"},
		Launch:   records.Launch{Key: "task:beads:lzu.32", At: at, PromptBytes: 20},
	}
}

func mustPutPending(t *testing.T, store *records.Store, launch records.Pending) {
	t.Helper()

	if err := store.PutPending(context.Background(), launch); err != nil {
		t.Fatalf("PutPending(%s): %v", launch.LaunchID, err)
	}
}

func pendingFile(recordsDir, launchID string) string {
	return filepath.Join(recordsDir, "pending", launchID+".json")
}

// assertPendingLaunches checks the launches that wait, oldest first, in the
// store and on the disk.
func assertPendingLaunches(t *testing.T, store *records.Store, recordsDir string, wantIDs ...string) {
	t.Helper()

	for name, reader := range map[string]records.Reader{"store": store, "disk": records.Open(recordsDir)} {
		waiting, err := reader.Pending()
		if err != nil {
			t.Fatalf("Pending (%s): %v", name, err)
		}

		gotIDs := make([]string, 0, len(waiting))
		for _, launch := range waiting {
			gotIDs = append(gotIDs, launch.LaunchID)
		}
		if strings.Join(gotIDs, "|") != strings.Join(wantIDs, "|") {
			t.Errorf("pending launches (%s) = %v, want %v", name, gotIDs, wantIDs)
		}
	}
}

func codexHistory(sessionID, dir string, startedAt time.Time) provider.History {
	return provider.History{
		Harness:        "codex",
		SessionID:      sessionID,
		Dir:            dir,
		TranscriptPath: "/rollouts/" + sessionID + ".jsonl",
		Class:          string(records.ClassInteractive),
		Prompts:        []provider.Turn{{At: startedAt, Text: "the first prompt"}},
		PromptCount:    1,
		StartedAt:      startedAt,
		UpdatedAt:      startedAt,
	}
}

func turnTexts(turns []provider.Turn) []string {
	texts := make([]string, 0, len(turns))
	for _, turn := range turns {
		texts = append(texts, turn.Text)
	}
	return texts
}

func assertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Errorf("mode of %s = %o, want %o", path, got, want)
	}
}

func TestStore_WritesTheTurnsOfASessionToItsRecordFile(t *testing.T) {
	store, recordsDir := startStore(t, records.Options{})
	dir := sessionDir(t)

	store.Turn(claudeTurn("abc", dir, provider.TurnStart, "", sessionStart))
	for n := 1; n <= 7; n++ {
		at := sessionStart.Add(time.Duration(n) * time.Minute)
		store.Turn(claudeTurn("abc", dir, provider.TurnPrompt, fmt.Sprintf("prompt %d", n), at))
	}
	replyAt := sessionStart.Add(8 * time.Minute)
	store.Turn(claudeTurn("abc", dir, provider.TurnReply, "the reply", replyAt))
	flush(t, store)

	recordFile := filepath.Join(recordsDir, "claude-code", "abc.json")
	data, err := os.ReadFile(recordFile)
	if err != nil {
		t.Fatalf("read record file: %v", err)
	}
	var stored struct {
		Schema    int    `json:"schema"`
		Harness   string `json:"harness"`
		SessionID string `json:"session_id"`
		Dir       string `json:"dir"`
		Origin    string `json:"origin"`
		Prompts   struct {
			Count  int             `json:"count"`
			First  provider.Turn   `json:"first"`
			Recent []provider.Turn `json:"recent"`
		} `json:"prompts"`
		LastReply provider.Turn `json:"last_reply"`
		StartedAt string        `json:"started_at"`
		UpdatedAt string        `json:"updated_at"`
	}
	if err := json.Unmarshal(data, &stored); err != nil {
		t.Fatalf("parse record file: %v", err)
	}

	if stored.Schema != 1 || stored.Harness != "claude-code" || stored.SessionID != "abc" || stored.Dir != dir {
		t.Errorf("identity = %d %s:%s in %s", stored.Schema, stored.Harness, stored.SessionID, stored.Dir)
	}
	if stored.Origin != "live" {
		t.Errorf("origin = %q, want live", stored.Origin)
	}
	if stored.Prompts.Count != 7 {
		t.Errorf("prompts.count = %d, want 7", stored.Prompts.Count)
	}
	if stored.Prompts.First.Text != "prompt 1" {
		t.Errorf("prompts.first = %q, want prompt 1", stored.Prompts.First.Text)
	}
	wantRecent := []string{"prompt 3", "prompt 4", "prompt 5", "prompt 6", "prompt 7"}
	if got := turnTexts(stored.Prompts.Recent); strings.Join(got, "|") != strings.Join(wantRecent, "|") {
		t.Errorf("prompts.recent = %v, want %v", got, wantRecent)
	}
	if stored.LastReply.Text != "the reply" || !stored.LastReply.At.Equal(replyAt) {
		t.Errorf("last_reply = %+v", stored.LastReply)
	}
	if stored.StartedAt != "2026-12-04T09:00:00Z" || stored.UpdatedAt != "2026-12-04T09:08:00Z" {
		t.Errorf("started_at = %q, updated_at = %q", stored.StartedAt, stored.UpdatedAt)
	}

	var keys map[string]json.RawMessage
	if err := json.Unmarshal(data, &keys); err != nil {
		t.Fatalf("parse record file: %v", err)
	}
	for _, empty := range []string{"place", "repos", "name", "title", "purpose", "task", "launch", "ended_at"} {
		if _, present := keys[empty]; present {
			t.Errorf("record file has the empty optional key %q", empty)
		}
	}

	assertMode(t, recordFile, 0o600)
	assertMode(t, filepath.Dir(recordFile), 0o700)
	assertMode(t, recordsDir, 0o700)
}

func TestStore_CutsALongPromptAtARuneBoundary(t *testing.T) {
	store, _ := startStore(t, records.Options{})
	longPrompt := strings.Repeat("é", 3000)

	store.Turn(claudeTurn("abc", sessionDir(t), provider.TurnPrompt, longPrompt, sessionStart))
	flush(t, store)

	first := mustGet(t, store, harness.KindClaudeCode, "abc").Prompts.First
	if got := utf8.RuneCountInString(first.Text); got != 2000 {
		t.Errorf("stored prompt has %d runes, want 2000", got)
	}
	if !utf8.ValidString(first.Text) {
		t.Error("stored prompt is not valid UTF-8")
	}
	if !first.Truncated {
		t.Error("truncated = false, want true")
	}
}

func TestStore_WritesNoFileForASessionIDThatCannotBeAFileName(t *testing.T) {
	stateDir := t.TempDir()
	store, recordsDir := startStore(t, records.Options{Dir: records.Dir(stateDir)})

	for _, sessionID := range []string{"../x", "", ".hidden", "a/b", strings.Repeat("a", 129)} {
		store.Turn(claudeTurn(sessionID, sessionDir(t), provider.TurnPrompt, "a prompt", sessionStart))
	}
	flush(t, store)

	assertNoRecords(t, store)
	if _, err := os.Stat(recordsDir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("records dir exists (stat error %v), want nothing written", err)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "x.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a file outside the records dir exists (stat error %v)", err)
	}
}

func TestStore_KeepsHarnessMadePromptsOutOfThePrompts(t *testing.T) {
	store, _ := startStore(t, records.Options{})
	dir := sessionDir(t)

	prompts := []string{
		"fix the bug",
		`<agent-message from="a1">report</agent-message>`,
		"Human: echo",
		"",
		"/compact",
	}
	for n, prompt := range prompts {
		at := sessionStart.Add(time.Duration(n) * time.Minute)
		store.Turn(claudeTurn("abc", dir, provider.TurnPrompt, prompt, at))
	}
	flush(t, store)

	stored := mustGet(t, store, harness.KindClaudeCode, "abc").Prompts
	if stored.Count != 2 {
		t.Errorf("prompts.count = %d, want 2", stored.Count)
	}
	if got := turnTexts(stored.Recent); strings.Join(got, "|") != "fix the bug|/compact" {
		t.Errorf("prompts.recent = %v", got)
	}
}

func TestStore_KeepsNoRecordForSessionsThatAreNotInteractive(t *testing.T) {
	cases := []struct {
		name  string
		event provider.TurnEvent
	}{
		{"claude code headless run", provider.TurnEvent{Harness: harness.KindClaudeCode, Source: "sdk-cli", TranscriptPath: "/t.jsonl"}},
		{"claude code with no class marker", provider.TurnEvent{Harness: harness.KindClaudeCode, TranscriptPath: "/t.jsonl"}},
		{"codex exec run", provider.TurnEvent{Harness: harness.KindCodex, Source: "exec", TranscriptPath: "/r.jsonl"}},
		{"codex subagent", provider.TurnEvent{Harness: harness.KindCodex, Source: records.SourceSubagent, TranscriptPath: "/r.jsonl"}},
		{"codex title session", provider.TurnEvent{Harness: harness.KindCodex, Source: "cli"}},
		{"harness with no records", provider.TurnEvent{Harness: harness.Kind("opencode"), Source: "cli", TranscriptPath: "/t.jsonl"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store, _ := startStore(t, records.Options{})

			event := tc.event
			event.SessionID = "abc"
			event.Dir = sessionDir(t)
			event.Kind = provider.TurnPrompt
			event.Text = "a prompt"
			event.At = sessionStart
			store.Turn(event)
			flush(t, store)

			assertNoRecords(t, store)
		})
	}
}

func TestStore_KeepsNoRecordForASessionInTheOverseerDir(t *testing.T) {
	overseerDir := t.TempDir()
	nested := filepath.Join(overseerDir, "notes")
	if err := os.Mkdir(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	store, _ := startStore(t, records.Options{OverseerDir: overseerDir})

	store.Turn(claudeTurn("root", overseerDir, provider.TurnPrompt, "a prompt", sessionStart))
	store.Turn(claudeTurn("nested", nested, provider.TurnPrompt, "a prompt", sessionStart))
	err := store.Merge(context.Background(), provider.History{
		Harness:   "claude-code",
		SessionID: "imported",
		Dir:       overseerDir,
		Class:     string(records.ClassInteractive),
	})
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	_, launchErr := store.PutLaunch(context.Background(), records.LaunchUpdate{
		Harness:   harness.KindClaudeCode,
		SessionID: "launched",
		Dir:       overseerDir,
		Name:      "a-name",
	})
	flush(t, store)

	if !errors.Is(launchErr, records.ErrNotRecordable) {
		t.Errorf("PutLaunch error = %v, want ErrNotRecordable", launchErr)
	}
	assertNoRecords(t, store)
}

func TestStore_MergeChangesOnlyTheFieldsThatATranscriptOwns(t *testing.T) {
	ctx := context.Background()
	store, _ := startStore(t, records.Options{})
	dir := sessionDir(t)
	key := records.Key{Harness: harness.KindClaudeCode, SessionID: "abc"}
	launch := records.Launch{Key: "task:beads:lzu.4", At: sessionStart, PromptBytes: 12, Delivery: records.DeliveryDelivered}
	task := records.Task{Tracker: "beads", ID: "lzu.4", Title: "Add the store", URL: "https://tracker.example/lzu.4"}
	purpose := "build the record store"

	if _, err := store.PutLaunch(ctx, records.LaunchUpdate{Harness: key.Harness, SessionID: key.SessionID, Dir: dir, Name: "store", Launch: launch}); err != nil {
		t.Fatalf("PutLaunch: %v", err)
	}
	if _, err := store.Link(ctx, key, records.LinkUpdate{Task: &task, Purpose: &purpose}); err != nil {
		t.Fatalf("Link: %v", err)
	}
	for n := 1; n <= 3; n++ {
		at := sessionStart.Add(time.Duration(n) * time.Minute)
		store.Turn(claudeTurn("abc", dir, provider.TurnPrompt, fmt.Sprintf("live %d", n), at))
	}

	staleTranscript := provider.History{
		Harness:        "claude-code",
		SessionID:      "abc",
		Dir:            dir,
		TranscriptPath: "/transcripts/abc.jsonl",
		Class:          string(records.ClassInteractive),
		Title:          strings.Repeat("t", 100),
		Prompts:        []provider.Turn{{At: sessionStart, Text: "from transcript"}},
		PromptCount:    1,
		StartedAt:      sessionStart.Add(-time.Hour),
		UpdatedAt:      sessionStart.Add(time.Hour),
	}
	if err := store.Merge(ctx, staleTranscript); err != nil {
		t.Fatalf("Merge: %v", err)
	}

	merged := mustGet(t, store, key.Harness, key.SessionID)
	if merged.Task != task || merged.Purpose != purpose {
		t.Errorf("task = %+v, purpose = %q; Merge must not change them", merged.Task, merged.Purpose)
	}
	if merged.Name != "store" || merged.Origin != records.OriginDispatch || merged.Launch != launch {
		t.Errorf("name = %q, origin = %q, launch = %+v; Merge must not change them", merged.Name, merged.Origin, merged.Launch)
	}
	if merged.Prompts.Count != 3 || merged.Prompts.First.Text != "live 1" {
		t.Errorf("prompts = %+v; a transcript with fewer prompts must not replace them", merged.Prompts)
	}
	if got := utf8.RuneCountInString(merged.Title); got != 80 {
		t.Errorf("title has %d runes, want 80", got)
	}
	if !merged.StartedAt.Equal(staleTranscript.StartedAt) || !merged.UpdatedAt.Equal(staleTranscript.UpdatedAt) {
		t.Errorf("started_at = %s, updated_at = %s", merged.StartedAt, merged.UpdatedAt)
	}
}

func TestStore_MergeImportsASessionFromItsTranscript(t *testing.T) {
	store, _ := startStore(t, records.Options{})
	dir := sessionDir(t)

	transcriptPrompts := make([]provider.Turn, 0, 6)
	for _, n := range []int{1, 5, 6, 7, 8, 9} {
		transcriptPrompts = append(transcriptPrompts, provider.Turn{At: sessionStart, Text: fmt.Sprintf("prompt %d", n)})
	}
	err := store.Merge(context.Background(), provider.History{
		Harness:     "codex",
		SessionID:   "old",
		Dir:         dir,
		Class:       string(records.ClassInteractive),
		Prompts:     transcriptPrompts,
		PromptCount: 9,
		LastReply:   provider.Turn{At: sessionStart, Text: strings.Repeat("r", 2500)},
	})
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}

	imported := mustGet(t, store, harness.KindCodex, "old")
	if imported.Origin != records.OriginImport || imported.Dir != dir {
		t.Errorf("origin = %q, dir = %q", imported.Origin, imported.Dir)
	}
	if imported.Prompts.Count != 9 || imported.Prompts.First.Text != "prompt 1" {
		t.Errorf("prompts = %+v", imported.Prompts)
	}
	if got := turnTexts(imported.Prompts.Recent); strings.Join(got, "|") != "prompt 5|prompt 6|prompt 7|prompt 8|prompt 9" {
		t.Errorf("prompts.recent = %v", got)
	}
	if len(imported.LastReply.Text) != 2000 || !imported.LastReply.Truncated {
		t.Errorf("last reply has %d bytes, truncated = %v", len(imported.LastReply.Text), imported.LastReply.Truncated)
	}
}

func TestStore_MergeLeavesOutATranscriptThatIsNotInteractive(t *testing.T) {
	store, _ := startStore(t, records.Options{})

	for _, class := range []records.Class{records.ClassExcluded, records.ClassUnknown, ""} {
		err := store.Merge(context.Background(), provider.History{
			Harness:   "claude-code",
			SessionID: "abc",
			Dir:       sessionDir(t),
			Class:     string(class),
		})
		if err != nil {
			t.Fatalf("Merge(class %q): %v", class, err)
		}
	}

	assertNoRecords(t, store)
}

func TestStore_LinkRefusesAnUnknownRecordAndABadTask(t *testing.T) {
	ctx := context.Background()
	store, _ := startStore(t, records.Options{})
	key := records.Key{Harness: harness.KindClaudeCode, SessionID: "abc"}
	task := records.Task{Tracker: "beads", ID: "lzu.4"}

	if _, err := store.Link(ctx, key, records.LinkUpdate{Task: &task}); !errors.Is(err, records.ErrNotFound) {
		t.Errorf("Link on a session with no record: error = %v, want ErrNotFound", err)
	}

	store.Turn(claudeTurn("abc", sessionDir(t), provider.TurnStart, "", sessionStart))
	badTasks := []records.Task{
		{Tracker: "Beads", ID: "lzu.4"},
		{Tracker: "beads", ID: "lzu 4"},
		{Tracker: "beads"},
		{ID: "lzu.4"},
	}
	for _, bad := range badTasks {
		if _, err := store.Link(ctx, key, records.LinkUpdate{Task: &bad}); !errors.Is(err, records.ErrInvalidTask) {
			t.Errorf("Link(%+v): error = %v, want ErrInvalidTask", bad, err)
		}
	}
}

func TestStore_LinkSetsAndClearsTaskAndPurpose(t *testing.T) {
	ctx := context.Background()
	store, _ := startStore(t, records.Options{})
	key := records.Key{Harness: harness.KindClaudeCode, SessionID: "abc"}
	task := records.Task{Tracker: "beads", ID: "lzu.4"}
	longPurpose := strings.Repeat("p", 400)
	store.Turn(claudeTurn("abc", sessionDir(t), provider.TurnStart, "", sessionStart))

	linked, err := store.Link(ctx, key, records.LinkUpdate{Task: &task, Purpose: &longPurpose})
	if err != nil {
		t.Fatalf("Link: %v", err)
	}
	if linked.Task != task || len(linked.Purpose) != 300 {
		t.Errorf("task = %+v, purpose has %d bytes, want 300", linked.Task, len(linked.Purpose))
	}
	byTask, _ := store.ByTask("beads", "lzu.4")
	if len(byTask) != 1 {
		t.Errorf("ByTask found %d records, want 1", len(byTask))
	}

	cleared, err := store.Link(ctx, key, records.LinkUpdate{Task: &records.Task{}})
	if err != nil {
		t.Fatalf("Link: %v", err)
	}
	if cleared.Task != (records.Task{}) || cleared.Purpose != linked.Purpose {
		t.Errorf("task = %+v, purpose kept = %v", cleared.Task, cleared.Purpose == linked.Purpose)
	}
	byTask, _ = store.ByTask("beads", "lzu.4")
	if len(byTask) != 0 {
		t.Errorf("ByTask found %d records after the clear, want 0", len(byTask))
	}
}

func TestStore_FirstInteractiveSessionInTheDirClaimsAPendingLaunch(t *testing.T) {
	ctx := context.Background()
	store, recordsDir := startStore(t, records.Options{})
	dir := sessionDir(t)
	launchAt := sessionStart
	pending := records.Pending{
		LaunchID: "launch-1",
		Harness:  harness.KindCodex,
		Dir:      dir,
		Place:    records.Place{Kind: records.PlaceWorktree, Repos: []string{"/repos/cogitator"}, Branch: "feat/store"},
		Name:     "store",
		Purpose:  "build the record store",
		Task:     records.Task{Tracker: "beads", ID: "lzu.4"},
		Launch:   records.Launch{Key: "task:beads:lzu.4", At: launchAt, PromptBytes: 20},
	}
	if err := store.PutPending(ctx, pending); err != nil {
		t.Fatalf("PutPending: %v", err)
	}
	pendingFile := filepath.Join(recordsDir, "pending", "launch-1.json")
	assertMode(t, pendingFile, 0o600)

	titleSession := codexTurn("title", dir, provider.TurnPrompt, "Generate a concise, single-line task title", launchAt.Add(time.Minute))
	titleSession.TranscriptPath = ""
	store.Turn(titleSession)
	store.Turn(codexTurn("before-launch", dir, provider.TurnPrompt, "an older session", launchAt.Add(-time.Minute)))
	store.Turn(claudeTurn("other-harness", dir, provider.TurnPrompt, "a prompt", launchAt.Add(time.Minute)))
	store.Turn(codexTurn("elsewhere", sessionDir(t), provider.TurnPrompt, "a prompt", launchAt.Add(time.Minute)))
	flush(t, store)

	if waiting, _ := store.Pending(); len(waiting) != 1 {
		t.Fatalf("pending launches = %d, want 1: no session so far can claim it", len(waiting))
	}

	store.Turn(codexTurn("dispatched", dir, provider.TurnPrompt, "the first prompt", launchAt.Add(2*time.Minute)))
	store.Turn(codexTurn("second", dir, provider.TurnPrompt, "a later session", launchAt.Add(3*time.Minute)))
	flush(t, store)

	claimed := mustGet(t, store, harness.KindCodex, "dispatched")
	if claimed.Origin != records.OriginDispatch {
		t.Errorf("origin = %q, want dispatch", claimed.Origin)
	}
	if claimed.Name != "store" || claimed.Purpose != pending.Purpose || claimed.Task != pending.Task || claimed.Launch != pending.Launch {
		t.Errorf("claimed record lost launch data: %+v", claimed)
	}
	if claimed.Place.Kind != records.PlaceWorktree || claimed.Branch != "feat/store" {
		t.Errorf("place = %+v", claimed.Place)
	}
	if claimed.Prompts.First.Text != "the first prompt" {
		t.Errorf("first prompt = %q", claimed.Prompts.First.Text)
	}

	if _, err := os.Stat(pendingFile); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("pending file still exists (stat error %v)", err)
	}
	if waiting, _ := store.Pending(); len(waiting) != 0 {
		t.Errorf("pending launches = %d, want 0", len(waiting))
	}
	if later := mustGet(t, store, harness.KindCodex, "second"); later.Origin != records.OriginLive {
		t.Errorf("origin of the later session = %q, want live", later.Origin)
	}
}

func TestStore_DropPendingRemovesTheLaunchSoNoLaterSessionClaimsIt(t *testing.T) {
	store, recordsDir := startStore(t, records.Options{})
	dir := sessionDir(t)
	mustPutPending(t, store, codexLaunch("launch-1", dir, sessionStart))

	if err := store.DropPending(context.Background(), "launch-1"); err != nil {
		t.Fatalf("DropPending: %v", err)
	}
	assertPendingLaunches(t, store, recordsDir)

	store.Turn(codexTurn("unrelated", dir, provider.TurnPrompt, "a prompt", sessionStart.Add(time.Minute)))
	flush(t, store)

	later := mustGet(t, store, harness.KindCodex, "unrelated")
	if later.Origin != records.OriginLive || later.Task != (records.Task{}) || later.Launch != (records.Launch{}) {
		t.Errorf("origin = %q, task = %+v, launch = %+v; want a live record with no launch data", later.Origin, later.Task, later.Launch)
	}
}

func TestStore_DropPendingOfAnUnknownLaunchChangesNothing(t *testing.T) {
	store, recordsDir := startStore(t, records.Options{})
	mustPutPending(t, store, codexLaunch("launch-1", sessionDir(t), sessionStart))
	fileOutsidePendingDir := filepath.Join(recordsDir, "outside.json")
	if err := os.WriteFile(fileOutsidePendingDir, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, launchID := range []string{"never-put", "../outside", ""} {
		if err := store.DropPending(context.Background(), launchID); err != nil {
			t.Errorf("DropPending(%q): %v, want no error", launchID, err)
		}
	}

	assertPendingLaunches(t, store, recordsDir, "launch-1")
	if _, err := os.Stat(fileOutsidePendingDir); err != nil {
		t.Errorf("a file outside the pending dir is gone: %v", err)
	}
}

func TestStore_RemovesAPendingLaunchOlderThanADayWhenItLoads(t *testing.T) {
	recordsDir := records.Dir(t.TempDir())
	dir := sessionDir(t)
	t.Run("an earlier run stores the launches", func(t *testing.T) {
		earlierRun, _ := startStore(t, records.Options{Dir: recordsDir})
		mustPutPending(t, earlierRun, codexLaunch("old", dir, sessionStart))
		mustPutPending(t, earlierRun, codexLaunch("recent", dir, sessionStart.Add(2*time.Hour)))
	})

	loadedAt := sessionStart.Add(25 * time.Hour)
	store, _ := startStore(t, records.Options{Dir: recordsDir, Now: newClock(loadedAt).now})
	flush(t, store)

	assertPendingLaunches(t, store, recordsDir, "recent")
	if _, err := os.Stat(pendingFile(recordsDir, "old")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("pending file of the old launch still exists (stat error %v)", err)
	}
}

func TestStore_PutPendingRemovesThePendingLaunchesOlderThanADay(t *testing.T) {
	wallClock := newClock(sessionStart)
	store, recordsDir := startStore(t, records.Options{Now: wallClock.now})
	dir := sessionDir(t)
	mustPutPending(t, store, codexLaunch("old", dir, sessionStart))
	mustPutPending(t, store, codexLaunch("recent", dir, sessionStart.Add(2*time.Hour)))

	wallClock.advance(25 * time.Hour)
	mustPutPending(t, store, codexLaunch("new", sessionDir(t), wallClock.now()))

	assertPendingLaunches(t, store, recordsDir, "recent", "new")
}

func TestStore_PutPendingGivesALaunchWithNoTimeTheTimeOfTheCall(t *testing.T) {
	wallClock := newClock(sessionStart)
	store, recordsDir := startStore(t, records.Options{Now: wallClock.now})
	untimed := codexLaunch("untimed", sessionDir(t), time.Time{})

	mustPutPending(t, store, untimed)
	wallClock.advance(time.Hour)
	mustPutPending(t, store, codexLaunch("next", sessionDir(t), wallClock.now()))

	assertPendingLaunches(t, store, recordsDir, "untimed", "next")
	waiting, _ := store.Pending()
	if len(waiting) > 0 && !waiting[0].Launch.At.Equal(sessionStart) {
		t.Errorf("launch.at = %s, want the time of the call %s", waiting[0].Launch.At, sessionStart)
	}
}

func TestStore_MergeClaimsAPendingLaunchForASessionThatStartedAfterIt(t *testing.T) {
	ctx := context.Background()
	store, recordsDir := startStore(t, records.Options{})
	dir := sessionDir(t)
	pending := codexLaunch("launch-1", dir, sessionStart)
	mustPutPending(t, store, pending)

	if err := store.Merge(ctx, codexHistory("dispatched", dir, sessionStart.Add(time.Minute))); err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if err := store.Merge(ctx, codexHistory("second", dir, sessionStart.Add(2*time.Minute))); err != nil {
		t.Fatalf("Merge: %v", err)
	}

	claimed := mustGet(t, store, harness.KindCodex, "dispatched")
	if claimed.Origin != records.OriginDispatch {
		t.Errorf("origin = %q, want dispatch", claimed.Origin)
	}
	if claimed.Name != pending.Name || claimed.Task != pending.Task || claimed.Launch != pending.Launch {
		t.Errorf("claimed record lost launch data: %+v", claimed)
	}
	if claimed.Prompts.First.Text != "the first prompt" || !claimed.StartedAt.Equal(sessionStart.Add(time.Minute)) {
		t.Errorf("claimed record lost transcript data: %+v", claimed)
	}

	assertPendingLaunches(t, store, recordsDir)
	if _, err := os.Stat(pendingFile(recordsDir, "launch-1")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("pending file still exists (stat error %v)", err)
	}
	if later := mustGet(t, store, harness.KindCodex, "second"); later.Origin != records.OriginImport {
		t.Errorf("origin of the later session = %q, want import", later.Origin)
	}
}

func TestStore_MergeClaimsNoPendingLaunchForASessionThatIsNotTheDispatchedOne(t *testing.T) {
	launchAt := sessionStart
	startedAfterLaunch := launchAt.Add(time.Minute)

	cases := []struct {
		name       string
		history    func(launchDir, otherDir string) provider.History
		wantRecord bool
	}{
		{
			name: "started before the launch",
			history: func(launchDir, _ string) provider.History {
				return codexHistory("abc", launchDir, launchAt.Add(-time.Minute))
			},
			wantRecord: true,
		},
		{
			name: "no start time",
			history: func(launchDir, _ string) provider.History {
				return codexHistory("abc", launchDir, time.Time{})
			},
			wantRecord: true,
		},
		{
			name: "other harness",
			history: func(launchDir, _ string) provider.History {
				history := codexHistory("abc", launchDir, startedAfterLaunch)
				history.Harness = "claude-code"
				return history
			},
			wantRecord: true,
		},
		{
			name: "other directory",
			history: func(_, otherDir string) provider.History {
				return codexHistory("abc", otherDir, startedAfterLaunch)
			},
			wantRecord: true,
		},
		{
			name: "not interactive",
			history: func(launchDir, _ string) provider.History {
				history := codexHistory("abc", launchDir, startedAfterLaunch)
				history.Class = string(records.ClassExcluded)
				return history
			},
			wantRecord: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store, recordsDir := startStore(t, records.Options{})
			launchDir := sessionDir(t)
			mustPutPending(t, store, codexLaunch("launch-1", launchDir, launchAt))

			if err := store.Merge(context.Background(), tc.history(launchDir, sessionDir(t))); err != nil {
				t.Fatalf("Merge: %v", err)
			}

			assertPendingLaunches(t, store, recordsDir, "launch-1")
			all, _ := store.All()
			if !tc.wantRecord {
				if len(all) != 0 {
					t.Errorf("got %d records, want none", len(all))
				}
				return
			}
			if len(all) != 1 || all[0].Origin != records.OriginImport || all[0].Launch != (records.Launch{}) {
				t.Errorf("records = %+v, want one import record with no launch data", all)
			}
		})
	}
}

func TestStore_KeepsAnUnknownKeyOnARewrite(t *testing.T) {
	recordsDir := records.Dir(t.TempDir())
	dir := sessionDir(t)
	recordFile := filepath.Join(recordsDir, "claude-code", "abc.json")
	fromNewerBuild := fmt.Sprintf(`{
		"schema": 1, "harness": "claude-code", "session_id": "abc", "dir": %q, "origin": "live",
		"prompts": {"count": 1, "first": {"at": "2026-12-04T09:00:00Z", "text": "one", "truncated": false}},
		"future_key": {"nested": [1, 2]}
	}`, dir)
	if err := os.MkdirAll(filepath.Dir(recordFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(recordFile, []byte(fromNewerBuild), 0o600); err != nil {
		t.Fatal(err)
	}
	store, _ := startStore(t, records.Options{Dir: recordsDir})

	store.Turn(claudeTurn("abc", dir, provider.TurnPrompt, "two", sessionStart.Add(time.Minute)))
	flush(t, store)

	data, err := os.ReadFile(recordFile)
	if err != nil {
		t.Fatal(err)
	}
	var rewritten struct {
		Prompts struct {
			Count int `json:"count"`
		} `json:"prompts"`
		FutureKey json.RawMessage `json:"future_key"`
	}
	if err := json.Unmarshal(data, &rewritten); err != nil {
		t.Fatalf("parse rewritten file: %v", err)
	}
	if rewritten.Prompts.Count != 2 {
		t.Fatalf("prompts.count = %d, want 2: the store did not rewrite the file", rewritten.Prompts.Count)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, rewritten.FutureKey); err != nil || compact.String() != `{"nested":[1,2]}` {
		t.Errorf("future_key = %s (compact error %v), want it unchanged", rewritten.FutureKey, err)
	}
}

type placeHolder struct {
	mu     sync.Mutex
	places map[string]records.Place
}

func (h *placeHolder) set(dir string, place records.Place) {
	h.mu.Lock()
	defer h.mu.Unlock()

	h.places[dir] = place
}

func (h *placeHolder) Resolve(canonicalDir string) (records.Place, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()

	place, known := h.places[canonicalDir]
	return place, known
}

func TestStore_AsksForThePlaceAgainUntilItIsKnown(t *testing.T) {
	holder := &placeHolder{places: map[string]records.Place{}}
	store, _ := startStore(t, records.Options{Places: holder})
	dir := sessionDir(t)

	store.Turn(claudeTurn("abc", dir, provider.TurnStart, "", sessionStart))
	flush(t, store)
	if place := mustGet(t, store, harness.KindClaudeCode, "abc").Place; place.Kind != "" {
		t.Fatalf("place = %+v, want none before the resolver knows the dir", place)
	}

	workspacePlace := records.Place{
		Kind:             records.PlaceWorkspace,
		Repos:            []string{"/repos/a", "/repos/b"},
		Branch:           "feat/x",
		Workspace:        "platform",
		WorkspaceSession: "x",
	}
	holder.set(dir, workspacePlace)
	store.Turn(claudeTurn("abc", dir, provider.TurnPrompt, "a prompt", sessionStart.Add(time.Minute)))
	flush(t, store)

	place := mustGet(t, store, harness.KindClaudeCode, "abc").Place
	if place.Kind != records.PlaceWorkspace || place.Workspace != "platform" || place.WorkspaceSession != "x" || len(place.Repos) != 2 {
		t.Errorf("place = %+v, want %+v", place, workspacePlace)
	}
}

var worktreePlace = records.Place{Kind: records.PlaceWorktree, Repos: []string{"/repos/a"}, Branch: "feat/x"}

func mustMerge(t *testing.T, store *records.Store, history provider.History) {
	t.Helper()

	if err := store.Merge(context.Background(), history); err != nil {
		t.Fatalf("Merge: %v", err)
	}
}

func mustFillPlaces(t *testing.T, store *records.Store) {
	t.Helper()

	if err := store.FillPlaces(context.Background()); err != nil {
		t.Fatalf("FillPlaces: %v", err)
	}
}

func mustStat(t *testing.T, path string) os.FileInfo {
	t.Helper()

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	return info
}

func TestStore_FillPlacesGivesAnImportedRecordThePlaceThatTheResolverLearnsLater(t *testing.T) {
	holder := &placeHolder{places: map[string]records.Place{}}
	store, recordsDir := startStore(t, records.Options{Places: holder})
	dir := sessionDir(t)
	mustMerge(t, store, codexHistory("old", dir, sessionStart))
	if place := mustGet(t, store, harness.KindCodex, "old").Place; place.Kind != "" {
		t.Fatalf("place = %+v, want none before the resolver knows the dir", place)
	}

	holder.set(dir, worktreePlace)
	mustFillPlaces(t, store)

	for name, reader := range map[string]records.Reader{"store": store, "disk": records.Open(recordsDir)} {
		filled := mustGet(t, reader, harness.KindCodex, "old")
		if !reflect.DeepEqual(filled.Place, worktreePlace) {
			t.Errorf("%s: place = %+v, want %+v", name, filled.Place, worktreePlace)
		}
		if filled.Origin != records.OriginImport || filled.Prompts.Count != 1 {
			t.Errorf("%s: origin = %q, prompts = %d; want the imported record unchanged", name, filled.Origin, filled.Prompts.Count)
		}
	}
}

func TestStore_FillPlacesDoesNotWriteARecordThatGetsNoNewPlace(t *testing.T) {
	otherPlace := records.Place{Kind: records.PlaceWorkspace, Repos: []string{"/repos/b"}, Workspace: "platform"}
	tests := []struct {
		name string
		// placeAtImport is what the resolver knows when the record is made.
		placeAtImport *records.Place
		// placeAtFill is what the resolver knows when the repair runs.
		placeAtFill *records.Place
		want        records.Place
	}{
		{name: "a record that has a place", placeAtImport: &worktreePlace, placeAtFill: &otherPlace, want: worktreePlace},
		{name: "a record in a directory that the resolver does not know"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			holder := &placeHolder{places: map[string]records.Place{}}
			store, recordsDir := startStore(t, records.Options{Places: holder})
			dir := sessionDir(t)
			if tc.placeAtImport != nil {
				holder.set(dir, *tc.placeAtImport)
			}
			mustMerge(t, store, codexHistory("old", dir, sessionStart))
			recordFile := filepath.Join(recordsDir, "codex", "old.json")
			beforeFill := mustStat(t, recordFile)

			if tc.placeAtFill != nil {
				holder.set(dir, *tc.placeAtFill)
			}
			mustFillPlaces(t, store)

			// A write replaces the file by a rename, so a written record is another file.
			if !os.SameFile(beforeFill, mustStat(t, recordFile)) {
				t.Error("the record file was written again")
			}
			if place := mustGet(t, records.Open(recordsDir), harness.KindCodex, "old").Place; !reflect.DeepEqual(place, tc.want) {
				t.Errorf("place = %+v, want %+v", place, tc.want)
			}
		})
	}
}

func mustPutLaunch(t *testing.T, store *records.Store, update records.LaunchUpdate) {
	t.Helper()

	if _, err := store.PutLaunch(context.Background(), update); err != nil {
		t.Fatalf("PutLaunch(%s): %v", update.SessionID, err)
	}
}

func TestStore_PutLaunchStoresThePlaceOfTheDispatch(t *testing.T) {
	placeOfResolver := records.Place{Kind: records.PlaceOther}
	tests := []struct {
		name string
		// reportsFirst is true when the session sends a turn event before the
		// dispatch stores its launch.
		reportsFirst bool
	}{
		{name: "a session with no record"},
		{name: "a session whose record has the place of the resolver", reportsFirst: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := sessionDir(t)
			holder := &placeHolder{places: map[string]records.Place{dir: placeOfResolver}}
			store, recordsDir := startStore(t, records.Options{Places: holder})
			if tc.reportsFirst {
				store.Turn(claudeTurn("abc", dir, provider.TurnStart, "", sessionStart))
			}

			mustPutLaunch(t, store, records.LaunchUpdate{Harness: harness.KindClaudeCode, SessionID: "abc", Dir: dir, Place: worktreePlace})

			for name, reader := range map[string]records.Reader{"store": store, "disk": records.Open(recordsDir)} {
				if place := mustGet(t, reader, harness.KindClaudeCode, "abc").Place; !reflect.DeepEqual(place, worktreePlace) {
					t.Errorf("%s: place = %+v, want that of the launch %+v", name, place, worktreePlace)
				}
			}
		})
	}
}

func TestStore_PutLaunchWithNoPlaceKeepsTheStoredPlace(t *testing.T) {
	store, recordsDir := startStore(t, records.Options{})
	dir := sessionDir(t)
	launch := records.Launch{Key: "task:beads:lzu.44", At: sessionStart, PromptBytes: 12, Delivery: records.DeliveryUnconfirmed}
	mustPutLaunch(t, store, records.LaunchUpdate{Harness: harness.KindClaudeCode, SessionID: "abc", Dir: dir, Place: worktreePlace, Launch: launch})

	delivered := launch
	delivered.Delivery = records.DeliveryDelivered
	delivered.DeliveryAt = sessionStart.Add(time.Minute)
	mustPutLaunch(t, store, records.LaunchUpdate{Harness: harness.KindClaudeCode, SessionID: "abc", Dir: dir, Launch: delivered})

	updated := mustGet(t, records.Open(recordsDir), harness.KindClaudeCode, "abc")
	if !reflect.DeepEqual(updated.Place, worktreePlace) || updated.Launch != delivered {
		t.Errorf("place = %+v, launch = %+v; want the place %+v kept and the launch %+v", updated.Place, updated.Launch, worktreePlace, delivered)
	}
}

func TestStore_PutPendingCutsThePurposeAt300Runes(t *testing.T) {
	store, recordsDir := startStore(t, records.Options{})
	launch := codexLaunch("launch-1", sessionDir(t), sessionStart)
	launch.Purpose = strings.Repeat("é", 400)

	mustPutPending(t, store, launch)

	for name, reader := range map[string]records.Reader{"store": store, "disk": records.Open(recordsDir)} {
		waiting, err := reader.Pending()
		if err != nil || len(waiting) != 1 {
			t.Fatalf("%s: pending launches = %d, err = %v, want one", name, len(waiting), err)
		}
		if purpose := waiting[0].Purpose; purpose != strings.Repeat("é", 300) {
			t.Errorf("%s: purpose has %d runes, want the first 300 of the 400", name, utf8.RuneCountInString(purpose))
		}
	}
}

func TestStore_ContinuesARecordAfterARestart(t *testing.T) {
	recordsDir := records.Dir(t.TempDir())
	dir := sessionDir(t)
	firstRun, err := records.NewStore(records.Options{Dir: recordsDir})
	if err != nil {
		t.Fatal(err)
	}
	ctx, stopFirstRun := context.WithCancel(context.Background())
	go firstRun.Run(ctx)
	firstRun.Turn(claudeTurn("abc", dir, provider.TurnPrompt, "one", sessionStart))
	firstRun.Turn(claudeTurn("abc", dir, provider.TurnEnd, "", sessionStart.Add(time.Minute)))
	flush(t, firstRun)
	stopFirstRun()

	secondRun, _ := startStore(t, records.Options{Dir: recordsDir})
	flush(t, secondRun)
	if ended := mustGet(t, secondRun, harness.KindClaudeCode, "abc"); !ended.EndedAt.Equal(sessionStart.Add(time.Minute)) {
		t.Errorf("ended_at = %s after the reload", ended.EndedAt)
	}

	secondRun.Turn(claudeTurn("abc", dir, provider.TurnPrompt, "two", sessionStart.Add(time.Hour)))
	flush(t, secondRun)

	resumed := mustGet(t, secondRun, harness.KindClaudeCode, "abc")
	if resumed.Prompts.Count != 2 || resumed.Prompts.First.Text != "one" {
		t.Errorf("prompts = %+v, want the count to continue from the stored record", resumed.Prompts)
	}
	if !resumed.EndedAt.IsZero() {
		t.Errorf("ended_at = %s, want it cleared when the session runs again", resumed.EndedAt)
	}
}

func TestStore_TurnDoesNotBlockWhenTheWriterDoesNotRun(t *testing.T) {
	store, err := records.NewStore(records.Options{
		Dir:    records.Dir(t.TempDir()),
		Logger: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	dir := sessionDir(t)

	sent := make(chan struct{})
	go func() {
		defer close(sent)
		for n := range 1000 {
			store.Turn(claudeTurn(fmt.Sprintf("s%d", n), dir, provider.TurnPrompt, "a prompt", sessionStart))
		}
	}()

	select {
	case <-sent:
	case <-time.After(5 * time.Second):
		t.Fatal("Turn blocked with no writer")
	}
}

func TestStore_KeepsPromptAndReplyTextOutOfTheLog(t *testing.T) {
	const secret = "MARKER-7f3a"
	var logOutput bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logOutput, &slog.HandlerOptions{Level: slog.LevelDebug}))
	unwritable := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(unwritable, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	store, _ := startStore(t, records.Options{Dir: filepath.Join(unwritable, "records"), Logger: logger})

	store.Turn(claudeTurn("abc", sessionDir(t), provider.TurnPrompt, secret, sessionStart))
	store.Turn(claudeTurn("../"+secret, sessionDir(t), provider.TurnReply, secret, sessionStart))
	store.Turn(claudeTurn("abc", "relative/"+secret, provider.TurnReply, secret, sessionStart))
	flush(t, store)

	if logOutput.Len() == 0 {
		t.Fatal("no log output: the failed write and the dropped events must be logged")
	}
	if strings.Contains(logOutput.String(), secret) {
		t.Errorf("log output holds prompt or reply text:\n%s", logOutput.String())
	}
}
