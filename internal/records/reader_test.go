package records_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/guilhermehto/cogitator/internal/harness"
	"github.com/guilhermehto/cogitator/internal/provider"
	"github.com/guilhermehto/cogitator/internal/records"
)

func recordKeys(recs []records.Record) string {
	keys := make([]string, 0, len(recs))
	for _, rec := range recs {
		keys = append(keys, rec.Key().String())
	}
	return strings.Join(keys, " ")
}

func TestOpen_ReadsTheRecordsOfAStoreFromItsFiles(t *testing.T) {
	ctx := context.Background()
	store, recordsDir := startStore(t, records.Options{})
	sharedDir, otherDir := sessionDir(t), sessionDir(t)
	task := records.Task{Tracker: "beads", ID: "lzu.4", Title: "Add the store"}

	store.Turn(claudeTurn("older", sharedDir, provider.TurnPrompt, "first session", sessionStart))
	store.Turn(codexTurn("newer", sharedDir, provider.TurnPrompt, "second session", sessionStart.Add(time.Hour)))
	store.Turn(claudeTurn("elsewhere", otherDir, provider.TurnPrompt, "third session", sessionStart.Add(2*time.Hour)))
	if _, err := store.Link(ctx, records.Key{Harness: harness.KindCodex, SessionID: "newer"}, records.LinkUpdate{Task: &task}); err != nil {
		t.Fatalf("Link: %v", err)
	}
	launchDir := sessionDir(t)
	if err := store.PutPending(ctx, records.Pending{LaunchID: "launch-1", Harness: harness.KindCodex, Dir: launchDir, Name: "waiting"}); err != nil {
		t.Fatalf("PutPending: %v", err)
	}

	readers := map[string]records.Reader{
		"reader with no store": records.Open(recordsDir),
		"store":                store,
	}
	for name, reader := range readers {
		t.Run(name, func(t *testing.T) {
			all, err := reader.All()
			if err != nil {
				t.Fatalf("All: %v", err)
			}
			if got := recordKeys(all); got != "claude-code:elsewhere codex:newer claude-code:older" {
				t.Errorf("All = %q, want all records, newest first", got)
			}

			one := mustGet(t, reader, harness.KindClaudeCode, "older")
			if one.Prompts.First.Text != "first session" || one.Dir != sharedDir {
				t.Errorf("Get = %+v", one)
			}
			if _, found, err := reader.Get(harness.KindClaudeCode, "absent"); found || err != nil {
				t.Errorf("Get of an absent record: found = %v, err = %v", found, err)
			}
			if _, found, err := reader.Get(harness.KindClaudeCode, "../codex/newer"); found || err != nil {
				t.Errorf("Get with an ID that is not a file name: found = %v, err = %v", found, err)
			}

			inDir, err := reader.ByDir(sharedDir + string(filepath.Separator))
			if err != nil {
				t.Fatalf("ByDir: %v", err)
			}
			if got := recordKeys(inDir); got != "codex:newer claude-code:older" {
				t.Errorf("ByDir = %q", got)
			}

			withTask, err := reader.ByTask("beads", "lzu.4")
			if err != nil {
				t.Fatalf("ByTask: %v", err)
			}
			if got := recordKeys(withTask); got != "codex:newer" {
				t.Errorf("ByTask = %q", got)
			}
			if len(withTask) == 1 && withTask[0].Task != task {
				t.Errorf("task = %+v, want %+v", withTask[0].Task, task)
			}

			waiting, err := reader.Pending()
			if err != nil {
				t.Fatalf("Pending: %v", err)
			}
			if len(waiting) != 1 || waiting[0].LaunchID != "launch-1" || waiting[0].Dir != launchDir || waiting[0].Name != "waiting" {
				t.Errorf("Pending = %+v", waiting)
			}
		})
	}
}

func TestOpen_GivesNoRecordsWhenTheDirDoesNotExist(t *testing.T) {
	reader := records.Open(records.Dir(t.TempDir()))

	assertNoRecords(t, reader)
	if _, found, err := reader.Get(harness.KindCodex, "abc"); found || err != nil {
		t.Errorf("Get: found = %v, err = %v", found, err)
	}
	if waiting, err := reader.Pending(); len(waiting) != 0 || err != nil {
		t.Errorf("Pending = %v, err = %v", waiting, err)
	}
}

func TestOpen_LeavesOutFilesThatAreNotValidRecords(t *testing.T) {
	store, recordsDir := startStore(t, records.Options{})
	store.Turn(claudeTurn("good", sessionDir(t), provider.TurnPrompt, "a prompt", sessionStart))
	flush(t, store)

	harnessDir := filepath.Join(recordsDir, "claude-code")
	notRecords := map[string]string{
		"broken.json":       `{"schema": 1,`,
		"renamed.json":      `{"schema": 1, "harness": "claude-code", "session_id": "good", "dir": "/x", "origin": "live"}`,
		"record-123.tmp":    `{"schema": 1, "harness": "claude-code", "session_id": "record-123", "dir": "/x", "origin": "live"}`,
		"../import.json":    `{"schema": 1, "files": {}}`,
		"../pending/x.json": `not json`,
	}
	for name, content := range notRecords {
		path := filepath.Join(harnessDir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	reader := records.Open(recordsDir)
	all, err := reader.All()
	if err != nil {
		t.Fatalf("All: %v", err)
	}
	if got := recordKeys(all); got != "claude-code:good" {
		t.Errorf("All = %q, want only the valid record", got)
	}
	if waiting, err := reader.Pending(); len(waiting) != 0 || err != nil {
		t.Errorf("Pending = %v, err = %v", waiting, err)
	}
}

func TestClassify_TellsTheClassFromTheCapturedMarkers(t *testing.T) {
	const rollout = "/rollouts/r.jsonl"
	cases := []struct {
		name           string
		kind           harness.Kind
		source         string
		transcriptPath string
		want           records.Class
	}{
		{"claude code in a terminal", harness.KindClaudeCode, "cli", "/t.jsonl", records.ClassInteractive},
		{"claude code in a terminal before the transcript exists", harness.KindClaudeCode, "cli", "", records.ClassInteractive},
		{"claude -p", harness.KindClaudeCode, "sdk-cli", "/t.jsonl", records.ClassExcluded},
		{"claude code subagent payload", harness.KindClaudeCode, records.SourceSubagent, "/t.jsonl", records.ClassExcluded},
		{"claude code with no entrypoint", harness.KindClaudeCode, "", "/t.jsonl", records.ClassUnknown},
		{"claude code entrypoint that no capture shows", harness.KindClaudeCode, "claude-desktop", "/t.jsonl", records.ClassUnknown},
		{"codex in a terminal", harness.KindCodex, "cli", rollout, records.ClassInteractive},
		{"codex in vs code", harness.KindCodex, "vscode", rollout, records.ClassInteractive},
		{"codex exec", harness.KindCodex, "exec", rollout, records.ClassExcluded},
		{"codex subagent thread", harness.KindCodex, records.SourceSubagent, rollout, records.ClassExcluded},
		{"codex title session", harness.KindCodex, "cli", "", records.ClassExcluded},
		{"codex with no rollout source", harness.KindCodex, "", rollout, records.ClassUnknown},
		{"harness with no records", harness.Kind("opencode"), "cli", "/t.jsonl", records.ClassUnknown},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := records.Classify(tc.kind, tc.source, tc.transcriptPath); got != tc.want {
				t.Errorf("Classify = %q, want %q", got, tc.want)
			}
		})
	}
}
