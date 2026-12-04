package provider_test

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/guilhermehto/cogitator/internal/provider"
)

const (
	lineCapBytes    = 1024 * 1024
	readBufferBytes = 64 * 1024
)

func writeHistoryFile(t *testing.T, content string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "history.jsonl")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write history file: %v", err)
	}
	return path
}

func readLines(t *testing.T, path string) []string {
	t.Helper()

	var lines []string
	err := provider.ReadHistoryLines(path, func(line []byte) {
		lines = append(lines, string(line))
	})
	if err != nil {
		t.Fatalf("ReadHistoryLines: unexpected error: %v", err)
	}
	return lines
}

func windowTexts(window *provider.PromptWindow) []string {
	var texts []string
	for _, turn := range window.Turns() {
		texts = append(texts, turn.Text)
	}
	return texts
}

func TestPromptWindow_KeepsTheFirstPromptAndTheLastFive(t *testing.T) {
	tests := []struct {
		name        string
		promptCount int
		want        []string
	}{
		{name: "no prompt", promptCount: 0, want: nil},
		{name: "one prompt", promptCount: 1, want: []string{"prompt 1"}},
		{
			name:        "six prompts are all kept",
			promptCount: 6,
			want:        []string{"prompt 1", "prompt 2", "prompt 3", "prompt 4", "prompt 5", "prompt 6"},
		},
		{
			name:        "the seventh prompt drops the second",
			promptCount: 7,
			want:        []string{"prompt 1", "prompt 3", "prompt 4", "prompt 5", "prompt 6", "prompt 7"},
		},
		{
			name:        "many prompts",
			promptCount: 20,
			want:        []string{"prompt 1", "prompt 16", "prompt 17", "prompt 18", "prompt 19", "prompt 20"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var window provider.PromptWindow
			for number := 1; number <= tc.promptCount; number++ {
				window.Add(provider.Turn{Text: fmt.Sprintf("prompt %d", number)})
			}

			if got := windowTexts(&window); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Turns = %q, want %q", got, tc.want)
			}
			if window.Count() != tc.promptCount {
				t.Errorf("Count = %d, want %d", window.Count(), tc.promptCount)
			}
		})
	}
}

func TestCutTurn_CutsTextAbove2000Runes(t *testing.T) {
	at := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

	tests := []struct {
		name          string
		text          string
		wantText      string
		wantTruncated bool
	}{
		{name: "empty text", text: "", wantText: ""},
		{name: "short text", text: "Short prompt.", wantText: "Short prompt."},
		{
			name:     "2000 runes of more than one byte each",
			text:     strings.Repeat("é", 2000),
			wantText: strings.Repeat("é", 2000),
		},
		{
			name:          "2001 runes",
			text:          strings.Repeat("é", 2001),
			wantText:      strings.Repeat("é", 2000),
			wantTruncated: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			want := provider.Turn{At: at, Text: tc.wantText, Truncated: tc.wantTruncated}

			if got := provider.CutTurn(tc.text, at); got != want {
				t.Errorf("got %d runes with Truncated = %t, want %d runes with Truncated = %t",
					len([]rune(got.Text)), got.Truncated, len([]rune(want.Text)), want.Truncated)
			}
		})
	}
}

func TestReadHistoryLines_GivesEachLineInFileOrder(t *testing.T) {
	longLine := strings.Repeat("a", 3*readBufferBytes+17)

	tests := []struct {
		name    string
		content string
		want    []string
	}{
		{name: "empty file", content: "", want: nil},
		{name: "lines with a line end", content: "first\nsecond\n", want: []string{"first", "second"}},
		{name: "last line with no line end", content: "first\nsecond", want: []string{"first", "second"}},
		{name: "empty line", content: "first\n\nthird\n", want: []string{"first", "", "third"}},
		{name: "line above the read buffer", content: longLine + "\nlast\n", want: []string{longLine, "last"}},
		{
			name:    "last line that fills the read buffer, with no line end",
			content: "first\n" + strings.Repeat("a", readBufferBytes),
			want:    []string{"first", strings.Repeat("a", readBufferBytes)},
		},
		{
			name:    "line at the cap is kept",
			content: strings.Repeat("a", lineCapBytes) + "\nlast\n",
			want:    []string{strings.Repeat("a", lineCapBytes), "last"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := readLines(t, writeHistoryFile(t, tc.content))

			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %d lines, want %d lines with the same text", len(got), len(tc.want))
			}
		})
	}
}

func TestReadHistoryLines_LineAboveTheCapComesEmptyAndTheReadContinues(t *testing.T) {
	oversizedLine := strings.Repeat("a", lineCapBytes+512*1024)
	path := writeHistoryFile(t, "before\n"+oversizedLine+"\nafter\n")

	want := []string{"before", "", "after"}
	if got := readLines(t, path); !reflect.DeepEqual(got, want) {
		t.Errorf("got %d lines, want %q", len(got), want)
	}
}

func TestReadHistoryLines_MissingFileIsAnError(t *testing.T) {
	err := provider.ReadHistoryLines(filepath.Join(t.TempDir(), "absent.jsonl"), func([]byte) {
		t.Error("visit ran for a missing file")
	})
	if err == nil {
		t.Fatal("ReadHistoryLines: got nil error for a missing file")
	}
}
