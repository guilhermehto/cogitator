package codex_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/guilhermehto/cogitator/internal/codex"
	"github.com/guilhermehto/cogitator/internal/provider"
)

const cliMetaLine = `{"timestamp":"2026-12-04T11:00:00.000Z","type":"session_meta","payload":{"id":"00000000-0000-4000-8000-000000000019","timestamp":"2026-12-04T10:59:30.000Z","cwd":"/tmp/history/project","source":"cli"}}`

func turnAt(t *testing.T, timestamp, text string) provider.Turn {
	t.Helper()
	return provider.Turn{At: mustParseTime(t, timestamp), Text: text}
}

func eventLine(t *testing.T, payload map[string]any) string {
	t.Helper()

	line, err := json.Marshal(map[string]any{
		"timestamp": "2026-12-04T11:00:01.000Z",
		"type":      "event_msg",
		"payload":   payload,
	})
	if err != nil {
		t.Fatalf("marshal rollout line: %v", err)
	}
	return string(line)
}

func userMessageLine(t *testing.T, text string) string {
	t.Helper()
	return eventLine(t, map[string]any{"type": "user_message", "message": text})
}

func agentMessageLine(t *testing.T, text string) string {
	t.Helper()
	return eventLine(t, map[string]any{"type": "agent_message", "message": text})
}

func writeRollout(t *testing.T, lines ...string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "rollout-2026-12-04T11-00-00-00000000-0000-4000-8000-000000000019.jsonl")
	content := strings.Join(lines, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write rollout: %v", err)
	}
	return path
}

func promptTexts(history provider.History) []string {
	texts := make([]string, 0, len(history.Prompts))
	for _, prompt := range history.Prompts {
		texts = append(texts, prompt.Text)
	}
	return texts
}

// The two fixtures hold the same conversation. Their field names and field
// order come from real rollouts of codex-cli 0.135.0 (user_message.jsonl) and
// 0.172.0 (item_completed.jsonl). All values are neutral.
func TestReadHistory_BothRolloutFormatsGiveTheSameHistory(t *testing.T) {
	cases := []struct {
		name      string
		file      string
		sessionID string
	}{
		{name: "user_message events", file: "user_message.jsonl", sessionID: "00000000-0000-4000-8000-000000000011"},
		{name: "item_completed events", file: "item_completed.jsonl", sessionID: "00000000-0000-4000-8000-000000000012"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join("testdata", "history", tc.file)

			got, err := codex.ReadHistory(path)
			if err != nil {
				t.Fatalf("ReadHistory: unexpected error: %v", err)
			}

			want := provider.History{
				Harness:        "codex",
				SessionID:      tc.sessionID,
				Dir:            canonicalDir(t, "/tmp/history/project"),
				TranscriptPath: path,
				Class:          "interactive",
				Title:          "First prompt: list the files.",
				Prompts: []provider.Turn{
					turnAt(t, "2026-12-04T11:00:01.000Z", "First prompt: list the files."),
					turnAt(t, "2026-12-04T11:02:01.000Z", "$neutral-skill third prompt"),
					turnAt(t, "2026-12-04T11:03:01.000Z", "Fourth prompt."),
					turnAt(t, "2026-12-04T11:04:01.000Z", "Fifth prompt."),
					turnAt(t, "2026-12-04T11:05:01.000Z", "Sixth prompt."),
					turnAt(t, "2026-12-04T11:06:01.000Z", "Seventh prompt: write the summary."),
				},
				PromptCount: 7,
				LastReply:   turnAt(t, "2026-12-04T11:06:21.000Z", "Final answer: the summary is ready."),
				StartedAt:   mustParseTime(t, "2026-12-04T10:59:30.000Z"),
				UpdatedAt:   mustParseTime(t, "2026-12-04T11:06:21.000Z"),
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("ReadHistory:\n got %+v\nwant %+v", got, want)
			}
		})
	}
}

func TestReadHistory_ClassComesFromTheSourceOfTheFirstMetaLine(t *testing.T) {
	metaLine := func(payloadFields string) string {
		return `{"timestamp":"2026-12-04T11:00:00.000Z","type":"session_meta","payload":{"id":"00000000-0000-4000-8000-000000000019","cwd":"/tmp/history/project"` + payloadFields + `}}`
	}
	subagentSource := `,"source":{"subagent":{"thread_spawn":{"parent_thread_id":"00000000-0000-4000-8000-000000000018","depth":1}}}`

	cases := []struct {
		name       string
		lines      []string
		wantClass  string
		wantReason string
	}{
		{name: "cli is interactive", lines: []string{metaLine(`,"source":"cli"`)}, wantClass: "interactive"},
		{name: "vscode is interactive", lines: []string{metaLine(`,"source":"vscode"`)}, wantClass: "interactive"},
		{
			name:       "exec is a headless run",
			lines:      []string{metaLine(`,"source":"exec"`)},
			wantClass:  "excluded",
			wantReason: provider.ExcludedHeadless,
		},
		{
			name:       "an object is a subagent, also with the meta line of its parent after it",
			lines:      []string{metaLine(subagentSource), metaLine(`,"source":"cli"`)},
			wantClass:  "excluded",
			wantReason: provider.ExcludedSubagent,
		},
		{name: "no source is unknown", lines: []string{metaLine("")}, wantClass: "unknown"},
		{name: "no meta line is unknown", lines: []string{userMessageLine(t, "Neutral prompt.")}, wantClass: "unknown"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			report, err := codex.ReadHistoryReport(writeRollout(t, tc.lines...))
			if err != nil {
				t.Fatalf("ReadHistoryReport: unexpected error: %v", err)
			}

			if report.History.Class != tc.wantClass {
				t.Errorf("Class = %q, want %q", report.History.Class, tc.wantClass)
			}
			if report.ExcludedReason != tc.wantReason {
				t.Errorf("ExcludedReason = %q, want %q", report.ExcludedReason, tc.wantReason)
			}
		})
	}
}

func TestReadHistory_RolloutOfAnotherFormatGivesNoPrompts(t *testing.T) {
	path := writeRollout(t,
		cliMetaLine,
		`{"timestamp":"2026-12-04T11:00:01.000Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Neutral prompt."}]}}`,
		eventLine(t, map[string]any{"type": "turn_item", "item": map[string]any{"kind": "user", "text": "Neutral prompt."}}),
		eventLine(t, map[string]any{"type": "item_completed", "item": map[string]any{"type": "UserTurn", "content": "Neutral prompt."}}),
	)

	report, err := codex.ReadHistoryReport(path)
	if err != nil {
		t.Fatalf("ReadHistoryReport: unexpected error: %v", err)
	}

	history := report.History
	if history.PromptCount != 0 || len(history.Prompts) != 0 {
		t.Errorf("got %d prompts with count %d, want none", len(history.Prompts), history.PromptCount)
	}
	if history.SessionID != "00000000-0000-4000-8000-000000000019" {
		t.Errorf("SessionID = %q, want the ID of the meta line", history.SessionID)
	}
	if history.Class != "interactive" {
		t.Errorf("Class = %q, want %q", history.Class, "interactive")
	}
	if report.UnknownLines != 3 {
		t.Errorf("UnknownLines = %d, want 3", report.UnknownLines)
	}
}

func TestReadHistory_SkipsBadLinesAndContinues(t *testing.T) {
	const lineCapBytes = 1024 * 1024
	oversizedLine := userMessageLine(t, strings.Repeat("a", lineCapBytes+512*1024))

	path := writeRollout(t,
		cliMetaLine,
		userMessageLine(t, "Prompt before the bad lines."),
		"this line is not JSON",
		oversizedLine,
		agentMessageLine(t, "Reply after the bad lines."),
		userMessageLine(t, "Prompt after the bad lines."),
	)

	report, err := codex.ReadHistoryReport(path)
	if err != nil {
		t.Fatalf("ReadHistoryReport: unexpected error: %v", err)
	}

	wantPrompts := []string{"Prompt before the bad lines.", "Prompt after the bad lines."}
	if got := promptTexts(report.History); !reflect.DeepEqual(got, wantPrompts) {
		t.Errorf("prompts = %q, want %q", got, wantPrompts)
	}
	if report.History.PromptCount != 2 {
		t.Errorf("PromptCount = %d, want 2", report.History.PromptCount)
	}
	if report.History.LastReply.Text != "Reply after the bad lines." {
		t.Errorf("LastReply.Text = %q, want the reply after the bad lines", report.History.LastReply.Text)
	}
	if report.BadLines != 2 {
		t.Errorf("BadLines = %d, want 2", report.BadLines)
	}
}

func TestReadHistory_SkipsPromptsThatTheHarnessMade(t *testing.T) {
	path := writeRollout(t,
		cliMetaLine,
		userMessageLine(t, "<environment_context>neutral</environment_context>"),
		userMessageLine(t, "   "),
		userMessageLine(t, "/review the last change"),
	)

	history, err := codex.ReadHistory(path)
	if err != nil {
		t.Fatalf("ReadHistory: unexpected error: %v", err)
	}

	want := []string{"/review the last change"}
	if got := promptTexts(history); !reflect.DeepEqual(got, want) {
		t.Errorf("prompts = %q, want %q", got, want)
	}
}

func TestReadHistory_CutsLongTextTo2000Runes(t *testing.T) {
	longText := strings.Repeat("é", 3000)
	path := writeRollout(t,
		cliMetaLine,
		userMessageLine(t, longText),
		agentMessageLine(t, longText),
		userMessageLine(t, "Short prompt."),
	)

	history, err := codex.ReadHistory(path)
	if err != nil {
		t.Fatalf("ReadHistory: unexpected error: %v", err)
	}
	if len(history.Prompts) != 2 {
		t.Fatalf("got %d prompts, want 2", len(history.Prompts))
	}

	wantText := strings.Repeat("é", 2000)
	for name, turn := range map[string]provider.Turn{"first prompt": history.Prompts[0], "last reply": history.LastReply} {
		if turn.Text != wantText {
			t.Errorf("%s: got %d runes, want 2000 runes", name, len([]rune(turn.Text)))
		}
		if !turn.Truncated {
			t.Errorf("%s: Truncated = false, want true", name)
		}
	}

	if history.Prompts[1].Truncated {
		t.Error("short prompt: Truncated = true, want false")
	}
}

func TestReadHistory_MissingFileIsAnError(t *testing.T) {
	_, err := codex.ReadHistory(filepath.Join(t.TempDir(), "absent.jsonl"))
	if err == nil {
		t.Fatal("ReadHistory: got nil error for a missing file")
	}
}

// emptyFile makes an empty file at the path that parts give, with its
// directories, and returns the path.
func emptyFile(t *testing.T, parts ...string) string {
	t.Helper()

	path := filepath.Join(parts...)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("make directory: %v", err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	return path
}

func TestRolloutPaths_ListsTheRolloutsAtEachDepthOfTheSessionsDir(t *testing.T) {
	home := t.TempDir()
	olderRollout := emptyFile(t, home, "sessions", "2026", "12", "03", "rollout-2026-12-03T09-00-00-00000000-0000-4000-8000-000000000021.jsonl")
	newerRollout := emptyFile(t, home, "sessions", "2026", "12", "04", "rollout-2026-12-04T11-00-00-00000000-0000-4000-8000-000000000022.jsonl")
	emptyFile(t, home, "sessions", "2026", "12", "04", "notes.jsonl")
	emptyFile(t, home, "sessions", "2026", "12", "04", "rollout-notes.txt")
	emptyFile(t, home, "rollout-outside-the-sessions-dir.jsonl")

	got := codex.RolloutPaths(home)

	want := []string{olderRollout, newerRollout}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("RolloutPaths = %v, want %v", got, want)
	}
}

func TestRolloutPaths_AnAbsentHomeGivesNoPath(t *testing.T) {
	got := codex.RolloutPaths(filepath.Join(t.TempDir(), "absent"))

	if len(got) != 0 {
		t.Errorf("RolloutPaths = %v, want no path", got)
	}
}
