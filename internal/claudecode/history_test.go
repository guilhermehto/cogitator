package claudecode_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/guilhermehto/cogitator/internal/claudecode"
	"github.com/guilhermehto/cogitator/internal/provider"
)

// The fixtures under testdata/history have the field names and the field
// order of real transcripts of Claude Code 2.1.336. All values are neutral.
func historyFixture(parts ...string) string {
	return filepath.Join(append([]string{"testdata", "history"}, parts...)...)
}

func turnAt(t *testing.T, timestamp, text string) provider.Turn {
	t.Helper()
	return provider.Turn{At: mustParseTime(t, timestamp), Text: text}
}

func transcriptLine(t *testing.T, lineType, text string) string {
	t.Helper()

	line, err := json.Marshal(map[string]any{
		"type":       lineType,
		"timestamp":  "2026-12-04T10:00:00.000Z",
		"entrypoint": "cli",
		"cwd":        "/tmp/history/project",
		"message":    map[string]any{"content": text},
	})
	if err != nil {
		t.Fatalf("marshal transcript line: %v", err)
	}
	return string(line)
}

func writeTranscript(t *testing.T, lines ...string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "00000000-0000-4000-8000-000000000009.jsonl")
	content := strings.Join(lines, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write transcript: %v", err)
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

func TestReadHistory_InteractiveTranscript(t *testing.T) {
	path := historyFixture("interactive", "00000000-0000-4000-8000-000000000001.jsonl")

	got, err := claudecode.ReadHistory(path)
	if err != nil {
		t.Fatalf("ReadHistory: unexpected error: %v", err)
	}

	want := provider.History{
		Harness:        "claude-code",
		SessionID:      "00000000-0000-4000-8000-000000000001",
		Dir:            canonicalDir(t, "/tmp/history/project"),
		TranscriptPath: path,
		Class:          "interactive",
		Title:          "Second neutral title",
		Prompts: []provider.Turn{
			turnAt(t, "2026-12-04T10:00:02.000Z", "Prompt one: list the files."),
			turnAt(t, "2026-12-04T10:00:20.000Z", "Prompt four: continue."),
			turnAt(t, "2026-12-04T10:00:27.000Z", "Prompt five."),
			turnAt(t, "2026-12-04T10:00:29.000Z", "Prompt six."),
			turnAt(t, "2026-12-04T10:00:33.000Z", "Prompt seven."),
			turnAt(t, "2026-12-04T10:00:35.000Z", "Prompt eight: write the summary."),
		},
		PromptCount: 8,
		LastReply:   turnAt(t, "2026-12-04T10:00:39.000Z", "Final reply: the summary is ready."),
		StartedAt:   mustParseTime(t, "2026-12-04T10:00:01.000Z"),
		UpdatedAt:   mustParseTime(t, "2026-12-04T10:00:40.000Z"),
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ReadHistory:\n got %+v\nwant %+v", got, want)
	}
}

func TestReadHistory_KeepsSlashCommandThatPromptsTheModel(t *testing.T) {
	path := writeTranscript(t,
		transcriptLine(t, "user", "<command-name>/clear</command-name>\n<command-message>clear</command-message>\n<command-args></command-args>"),
		transcriptLine(t, "user", "<command-message>review</command-message>\n<command-name>/review</command-name>\n<command-args>the last change</command-args>"),
		transcriptLine(t, "user", "/tmp/history/notes.txt has the plan"),
	)

	history, err := claudecode.ReadHistory(path)
	if err != nil {
		t.Fatalf("ReadHistory: unexpected error: %v", err)
	}

	want := []string{"/review the last change", "/tmp/history/notes.txt has the plan"}
	if got := promptTexts(history); !reflect.DeepEqual(got, want) {
		t.Errorf("prompts = %q, want %q", got, want)
	}
}

func TestReadHistory_ExcludesSessionsThatNoUserDrives(t *testing.T) {
	cases := []struct {
		name       string
		path       string
		wantReason string
	}{
		{
			name:       "headless run",
			path:       historyFixture("headless", "00000000-0000-4000-8000-000000000002.jsonl"),
			wantReason: provider.ExcludedHeadless,
		},
		{
			name:       "subagent",
			path:       historyFixture("subagent", "agent-a000000000000001.jsonl"),
			wantReason: provider.ExcludedSubagent,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			report, err := claudecode.ReadHistoryReport(tc.path)
			if err != nil {
				t.Fatalf("ReadHistoryReport: unexpected error: %v", err)
			}

			if report.History.Class != "excluded" {
				t.Errorf("Class = %q, want %q", report.History.Class, "excluded")
			}
			if report.ExcludedReason != tc.wantReason {
				t.Errorf("ExcludedReason = %q, want %q", report.ExcludedReason, tc.wantReason)
			}
		})
	}
}

func TestReadHistory_TranscriptWithNoEntrypointHasClassUnknown(t *testing.T) {
	path := writeTranscript(t, `{"type":"user","timestamp":"2026-12-04T10:00:00.000Z","message":{"content":"Neutral prompt."}}`)

	report, err := claudecode.ReadHistoryReport(path)
	if err != nil {
		t.Fatalf("ReadHistoryReport: unexpected error: %v", err)
	}

	if report.History.Class != "unknown" {
		t.Errorf("Class = %q, want %q", report.History.Class, "unknown")
	}
	if report.ExcludedReason != "" {
		t.Errorf("ExcludedReason = %q, want empty", report.ExcludedReason)
	}
}

func TestReadHistory_TitlePrefersTheNameOfTheUser(t *testing.T) {
	prompt := transcriptLine(t, "user", "Neutral prompt.")
	aiTitle := `{"type":"ai-title","aiTitle":"Generated title"}`
	customTitle := `{"type":"custom-title","customTitle":"Name of the user"}`

	cases := []struct {
		name  string
		lines []string
		want  string
	}{
		{name: "first prompt when there is no title line", lines: []string{prompt}, want: "Neutral prompt."},
		{name: "generated title over the first prompt", lines: []string{prompt, aiTitle}, want: "Generated title"},
		{name: "name of the user over the generated title", lines: []string{prompt, customTitle, aiTitle}, want: "Name of the user"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			history, err := claudecode.ReadHistory(writeTranscript(t, tc.lines...))
			if err != nil {
				t.Fatalf("ReadHistory: unexpected error: %v", err)
			}

			if history.Title != tc.want {
				t.Errorf("Title = %q, want %q", history.Title, tc.want)
			}
		})
	}
}

func TestReadHistory_SkipsBadLinesAndContinues(t *testing.T) {
	const lineCapBytes = 1024 * 1024
	oversizedLine := transcriptLine(t, "user", strings.Repeat("a", lineCapBytes+512*1024))

	path := writeTranscript(t,
		transcriptLine(t, "user", "Prompt before the bad lines."),
		"this line is not JSON",
		oversizedLine,
		transcriptLine(t, "assistant", "Reply after the bad lines."),
		transcriptLine(t, "user", "Prompt after the bad lines."),
	)

	report, err := claudecode.ReadHistoryReport(path)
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

func TestReadHistory_CountsLinesOfUnknownTypes(t *testing.T) {
	path := writeTranscript(t,
		`{"type":"mode","mode":"normal"}`,
		transcriptLine(t, "user", "Neutral prompt."),
		`{"type":"a-type-of-a-later-version","timestamp":"2026-12-04T10:00:05.000Z"}`,
	)

	report, err := claudecode.ReadHistoryReport(path)
	if err != nil {
		t.Fatalf("ReadHistoryReport: unexpected error: %v", err)
	}

	if report.UnknownLines != 2 {
		t.Errorf("UnknownLines = %d, want 2", report.UnknownLines)
	}
	if report.History.PromptCount != 1 {
		t.Errorf("PromptCount = %d, want 1", report.History.PromptCount)
	}
}

func TestReadHistory_CutsLongTextTo2000Runes(t *testing.T) {
	longText := strings.Repeat("é", 3000)
	path := writeTranscript(t,
		transcriptLine(t, "user", longText),
		transcriptLine(t, "assistant", longText),
		transcriptLine(t, "user", "Short prompt."),
	)

	history, err := claudecode.ReadHistory(path)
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
	_, err := claudecode.ReadHistory(filepath.Join(t.TempDir(), "absent.jsonl"))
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

func TestTranscriptPaths_ListsTheSessionTranscriptsOfEachProject(t *testing.T) {
	home := t.TempDir()
	firstProject := filepath.Join(home, "projects", "-work-first")
	firstSession := emptyFile(t, firstProject, "00000000-0000-4000-8000-000000000001.jsonl")
	secondSession := emptyFile(t, home, "projects", "-work-second", "00000000-0000-4000-8000-000000000002.jsonl")
	emptyFile(t, firstProject, "00000000-0000-4000-8000-000000000001", "subagents", "agent-a000000000000001.jsonl")
	emptyFile(t, firstProject, "notes.txt")
	emptyFile(t, home, "projects", "outside-a-project.jsonl")

	got := claudecode.TranscriptPaths(home)

	want := []string{firstSession, secondSession}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("TranscriptPaths = %v, want %v", got, want)
	}
}

func TestTranscriptPaths_AnAbsentHomeGivesNoPath(t *testing.T) {
	got := claudecode.TranscriptPaths(filepath.Join(t.TempDir(), "absent"))

	if len(got) != 0 {
		t.Errorf("TranscriptPaths = %v, want no path", got)
	}
}
