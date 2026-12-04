package claudecode

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/guilhermehto/cogitator/internal/harness"
	"github.com/guilhermehto/cogitator/internal/pathnorm"
	"github.com/guilhermehto/cogitator/internal/provider"
	"github.com/guilhermehto/cogitator/internal/records"
)

const (
	maxHistoryTextRunes = 2000
	recentPromptCount   = 5
)

// Reasons why a transcript has the class "excluded".
const (
	ExcludedSubagent = "subagent"
	ExcludedHeadless = "headless"
)

// The client writes this text as a user line when the user stops a turn.
const interruptedPrefix = "[Request interrupted by user"

// HistoryReport is a History with the facts of the read that
// provider.History has no field for.
type HistoryReport struct {
	History provider.History

	// ExcludedReason is ExcludedSubagent or ExcludedHeadless when
	// History.Class is "excluded". It is empty for the other classes.
	ExcludedReason string

	// BadLines counts the lines that are not a JSON object: malformed, empty,
	// or above the 1 MiB line cap.
	BadLines int

	// UnknownLines counts the JSON lines of a type that the reader does not
	// use.
	UnknownLines int
}

// ReadHistory reads what a session transcript says about its session: the
// same data that the hooks give while the session runs.
//
// It returns an error only when the file cannot be read. A bad line is
// skipped and the read continues.
func ReadHistory(path string) (provider.History, error) {
	report, err := ReadHistoryReport(path)
	return report.History, err
}

// ReadHistoryReport is ReadHistory plus the exclusion reason and the counts
// of the lines that the read skipped.
func ReadHistoryReport(path string) (HistoryReport, error) {
	file, err := os.Open(path)
	if err != nil {
		return HistoryReport{}, fmt.Errorf("claude code: read transcript: %w", err)
	}
	defer file.Close()

	var scan historyScan
	lines := newLineReader(file)

	for {
		line, err := lines.readLine()
		if err == io.EOF {
			break
		}
		if err != nil {
			return HistoryReport{}, fmt.Errorf("claude code: read transcript: %w", err)
		}
		scan.readLine(line)
	}

	return scan.report(path), nil
}

// historyLine holds the fields of a transcript line that the history needs.
type historyLine struct {
	Type              string          `json:"type"`
	Timestamp         string          `json:"timestamp"`
	CWD               string          `json:"cwd"`
	Entrypoint        string          `json:"entrypoint"`
	AgentID           string          `json:"agentId"`
	AITitle           string          `json:"aiTitle"`
	CustomTitle       string          `json:"customTitle"`
	IsSidechain       bool            `json:"isSidechain"`
	IsMeta            bool            `json:"isMeta"`
	IsCompactSummary  bool            `json:"isCompactSummary"`
	IsAPIErrorMessage bool            `json:"isApiErrorMessage"`
	Message           json.RawMessage `json:"message"`
}

type historyScan struct {
	dir        string
	entrypoint string

	sawTurnLine bool
	isSubagent  bool

	aiTitle     string
	customTitle string
	prompts     promptWindow
	lastReply   provider.Turn

	startedAt time.Time
	updatedAt time.Time

	badLines     int
	unknownLines int
}

func (s *historyScan) readLine(raw []byte) {
	var line historyLine
	if err := json.Unmarshal(raw, &line); err != nil {
		s.badLines++
		return
	}

	at := s.noteTime(line.Timestamp)
	s.noteDir(line.CWD)
	if s.entrypoint == "" {
		s.entrypoint = line.Entrypoint
	}

	switch line.Type {
	case "ai-title":
		if line.AITitle != "" {
			s.aiTitle = line.AITitle
		}
	case "custom-title":
		if line.CustomTitle != "" {
			s.customTitle = line.CustomTitle
		}
	case "user":
		s.noteSubagent(line)
		s.readUserLine(line, at)
	case "assistant":
		s.noteSubagent(line)
		s.readAssistantLine(line, at)
	default:
		s.unknownLines++
	}
}

func (s *historyScan) noteTime(timestamp string) time.Time {
	at, ok := parseTimestamp(timestamp)
	if !ok {
		return time.Time{}
	}

	if s.startedAt.IsZero() {
		s.startedAt = at
	}
	s.updatedAt = at
	return at
}

func (s *historyScan) noteDir(cwd string) {
	if s.dir != "" || cwd == "" {
		return
	}

	dir, err := pathnorm.Canonical(cwd)
	if err == nil {
		s.dir = dir
	}
}

// noteSubagent reads the subagent markers from the first turn line only: an
// old transcript of a parent session can hold sidechain lines after it.
func (s *historyScan) noteSubagent(line historyLine) {
	if s.sawTurnLine {
		return
	}

	s.sawTurnLine = true
	s.isSubagent = line.IsSidechain || line.AgentID != ""
}

func (s *historyScan) readUserLine(line historyLine, at time.Time) {
	if s.isOutsideConversation(line) || line.IsMeta || line.IsCompactSummary {
		return
	}

	prompt := submittedPrompt(extractUserText(line.Message))
	if prompt == "" {
		return
	}
	s.prompts.add(historyTurn(prompt, at))
}

func (s *historyScan) readAssistantLine(line historyLine, at time.Time) {
	if s.isOutsideConversation(line) || line.IsAPIErrorMessage {
		return
	}

	reply := extractUserText(line.Message)
	if reply == "" {
		return
	}
	s.lastReply = historyTurn(reply, at)
}

// isOutsideConversation reports whether line is a sidechain line in the
// transcript of a parent session. In the transcript of a subagent each line
// is a sidechain line, and they are its conversation.
func (s *historyScan) isOutsideConversation(line historyLine) bool {
	return line.IsSidechain && !s.isSubagent
}

func (s *historyScan) report(path string) HistoryReport {
	source := s.entrypoint
	if s.isSubagent {
		source = records.SourceSubagent
	}
	class := records.Classify(harness.KindClaudeCode, source, path)

	return HistoryReport{
		History: provider.History{
			Harness:        string(harness.KindClaudeCode),
			SessionID:      strings.TrimSuffix(filepath.Base(path), ".jsonl"),
			Dir:            s.dir,
			TranscriptPath: path,
			Class:          string(class),
			Title:          s.title(),
			Prompts:        s.prompts.turns,
			PromptCount:    s.prompts.count,
			LastReply:      s.lastReply,
			StartedAt:      s.startedAt,
			UpdatedAt:      s.updatedAt,
		},
		ExcludedReason: excludedReason(class, source),
		BadLines:       s.badLines,
		UnknownLines:   s.unknownLines,
	}
}

// title prefers the name that the user gave, then the latest generated
// title, then the first prompt.
func (s *historyScan) title() string {
	switch {
	case s.customTitle != "":
		return truncateTitle(s.customTitle)
	case s.aiTitle != "":
		return truncateTitle(s.aiTitle)
	case s.prompts.count > 0:
		return truncateTitle(s.prompts.turns[0].Text)
	default:
		return ""
	}
}

func excludedReason(class records.Class, source string) string {
	if class != records.ClassExcluded {
		return ""
	}
	if source == records.SourceSubagent {
		return ExcludedSubagent
	}
	return ExcludedHeadless
}

// submittedPrompt returns the prompt that the user submitted with a user
// line, or "" when the harness made the text of the line.
func submittedPrompt(text string) string {
	if command, ok := promptCommand(text); ok {
		return command
	}
	if isHarnessText(text) {
		return ""
	}
	return text
}

// promptCommand returns the "/" command of a user line as the user typed it.
//
// A command that sends a prompt to the model (a skill, a custom command) is
// stored as <command-message>, <command-name>, <command-args>. A command that
// the client runs itself (/clear, /model) starts with <command-name>: it is
// not a prompt.
func promptCommand(text string) (string, bool) {
	if !strings.HasPrefix(text, "<command-message>") {
		return "", false
	}

	name := tagContent(text, "command-name")
	if !strings.HasPrefix(name, "/") {
		return "", false
	}

	args := tagContent(text, "command-args")
	return strings.TrimSpace(name + " " + args), true
}

func tagContent(text, tag string) string {
	_, afterOpen, found := strings.Cut(text, "<"+tag+">")
	if !found {
		return ""
	}

	content, _, found := strings.Cut(afterOpen, "</"+tag+">")
	if !found {
		return ""
	}
	return strings.TrimSpace(content)
}

// isHarnessText reports whether the harness, not the user, made text. The
// first two prefixes are the rule of the record store for hook prompts.
func isHarnessText(text string) bool {
	return strings.HasPrefix(text, "<") ||
		strings.HasPrefix(text, "Human: ") ||
		strings.HasPrefix(text, interruptedPrefix)
}

// promptWindow keeps the first prompt and the last recentPromptCount
// prompts, oldest first, each prompt one time.
type promptWindow struct {
	turns []provider.Turn
	count int
}

func (w *promptWindow) add(turn provider.Turn) {
	w.count++

	if len(w.turns) > recentPromptCount {
		oldestRecent := 1
		w.turns = append(w.turns[:oldestRecent], w.turns[oldestRecent+1:]...)
	}
	w.turns = append(w.turns, turn)
}

// historyTurn returns a turn with text cut to maxHistoryTextRunes runes.
func historyTurn(text string, at time.Time) provider.Turn {
	turn := provider.Turn{At: at, Text: text}

	runes := 0
	for offset := range text {
		if runes == maxHistoryTextRunes {
			turn.Text = text[:offset]
			turn.Truncated = true
			break
		}
		runes++
	}
	return turn
}
