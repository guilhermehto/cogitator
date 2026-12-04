package codex

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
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

	historyReadBuffer   = 64 * 1024
	maxHistoryLineBytes = 1024 * 1024
)

// Reasons why a rollout has the class "excluded".
const (
	ExcludedSubagent = "subagent"
	ExcludedHeadless = "headless"
)

// HistoryReport is a History with the facts of the read that
// provider.History has no field for.
type HistoryReport struct {
	History provider.History

	// ExcludedReason is ExcludedSubagent or ExcludedHeadless when
	// History.Class is "excluded". It is empty for the other classes.
	ExcludedReason string

	// BadLines counts the lines that are not a JSON object of the expected
	// shape: malformed, empty, or above the 1 MiB line cap.
	BadLines int

	// UnknownLines counts the JSON lines of a type that the reader does not
	// use.
	UnknownLines int
}

// ReadHistory reads what a rollout file says about its session: the same
// data that the hooks give while the session runs.
//
// It accepts the two rollout formats. The older one has "event_msg" lines
// with payload.type "user_message" and "agent_message". The newer one has
// "event_msg" lines with payload.type "item_completed" and an item of type
// "UserMessage" or "AgentMessage". Both have "task_complete" with
// last_agent_message. A rollout of another format gives a History with no
// prompts.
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
		return HistoryReport{}, fmt.Errorf("codex: read rollout: %w", err)
	}
	defer file.Close()

	var scan historyScan
	reader := bufio.NewReaderSize(file, historyReadBuffer)

	for {
		line, err := readHistoryLine(reader)
		if err == io.EOF {
			break
		}
		if err != nil {
			return HistoryReport{}, fmt.Errorf("codex: read rollout: %w", err)
		}
		scan.readLine(line)
	}

	return scan.report(path), nil
}

// readHistoryLine returns the next line of a rollout. A line above
// maxHistoryLineBytes comes back empty: the caller counts it as a bad line
// and the read continues. bufio.Scanner stops at such a line.
func readHistoryLine(reader *bufio.Reader) ([]byte, error) {
	var line []byte
	oversized := false

	for {
		fragment, isPrefix, err := reader.ReadLine()
		if err != nil {
			return nil, err
		}

		oversized = oversized || len(line)+len(fragment) > maxHistoryLineBytes
		if oversized {
			line = nil
		} else {
			line = append(line, fragment...)
		}

		if !isPrefix {
			return line, nil
		}
	}
}

// historyMeta is the payload of a session_meta line.
type historyMeta struct {
	ID        string          `json:"id"`
	Timestamp string          `json:"timestamp"`
	CWD       string          `json:"cwd"`
	Source    json.RawMessage `json:"source"`
}

// historyEvent is the payload of an event_msg line.
type historyEvent struct {
	Type             string          `json:"type"`
	Message          string          `json:"message"`
	LastAgentMessage string          `json:"last_agent_message"`
	Item             json.RawMessage `json:"item"`
}

// historyItem is the item of an item_completed event.
type historyItem struct {
	Type    string          `json:"type"`
	Content json.RawMessage `json:"content"`
}

type historyItemPart struct {
	Text string `json:"text"`
}

type historyScan struct {
	hasMeta   bool
	sessionID string
	dir       string
	source    string

	prompts   promptWindow
	lastReply provider.Turn

	startedAt time.Time
	updatedAt time.Time

	badLines     int
	unknownLines int
}

func (s *historyScan) readLine(raw []byte) {
	var line rawLine
	if err := json.Unmarshal(raw, &line); err != nil {
		s.badLines++
		return
	}

	at := s.noteTime(line.Timestamp)

	switch line.Type {
	case "session_meta":
		s.readMeta(line.Payload)
	case "event_msg":
		s.readEvent(line.Payload, at)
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

// readMeta reads the first session_meta line only. The rollout of a subagent
// has a second one, a copy of the line of its parent session.
func (s *historyScan) readMeta(payload json.RawMessage) {
	if s.hasMeta {
		return
	}

	var meta historyMeta
	if err := json.Unmarshal(payload, &meta); err != nil {
		s.badLines++
		return
	}

	s.hasMeta = true
	s.sessionID = meta.ID
	s.source = metaSource(meta.Source)

	if meta.CWD != "" {
		s.dir, _ = pathnorm.Canonical(meta.CWD)
	}
	if created, ok := parseTimestamp(meta.Timestamp); ok {
		s.startedAt = created
	}
}

// metaSource returns the class marker of a session_meta source: the string
// value, or records.SourceSubagent when the value is an object.
func metaSource(raw json.RawMessage) string {
	var name string
	if err := json.Unmarshal(raw, &name); err == nil {
		return name
	}

	if bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) {
		return records.SourceSubagent
	}
	return ""
}

func (s *historyScan) readEvent(payload json.RawMessage, at time.Time) {
	var event historyEvent
	if err := json.Unmarshal(payload, &event); err != nil {
		s.badLines++
		return
	}

	switch event.Type {
	case "user_message":
		s.addPrompt(event.Message, at)
	case "agent_message":
		s.setReply(event.Message, at)
	case "task_complete":
		s.setReply(event.LastAgentMessage, at)
	case "item_completed":
		s.readItem(event.Item, at)
	default:
		s.unknownLines++
	}
}

func (s *historyScan) readItem(raw json.RawMessage, at time.Time) {
	var item historyItem
	if err := json.Unmarshal(raw, &item); err != nil {
		s.badLines++
		return
	}

	switch item.Type {
	case "UserMessage":
		s.addPrompt(itemText(item.Content), at)
	case "AgentMessage":
		s.setReply(itemText(item.Content), at)
	default:
		s.unknownLines++
	}
}

// itemText joins the text parts of an item with no separator, as Codex does
// when it writes the same message in the older format.
func itemText(content json.RawMessage) string {
	var parts []historyItemPart
	if err := json.Unmarshal(content, &parts); err != nil {
		return ""
	}

	var text strings.Builder
	for _, part := range parts {
		text.WriteString(part.Text)
	}
	return text.String()
}

func (s *historyScan) addPrompt(text string, at time.Time) {
	prompt := strings.TrimSpace(text)
	if prompt == "" || isHarnessText(prompt) {
		return
	}
	s.prompts.add(historyTurn(prompt, at))
}

func (s *historyScan) setReply(text string, at time.Time) {
	reply := strings.TrimSpace(text)
	if reply == "" {
		return
	}
	s.lastReply = historyTurn(reply, at)
}

func (s *historyScan) report(path string) HistoryReport {
	class := records.Classify(harness.KindCodex, s.source, path)

	return HistoryReport{
		History: provider.History{
			Harness:        string(harness.KindCodex),
			SessionID:      s.sessionID,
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
		ExcludedReason: excludedReason(class, s.source),
		BadLines:       s.badLines,
		UnknownLines:   s.unknownLines,
	}
}

// title is the first prompt, as in the session list.
func (s *historyScan) title() string {
	if s.prompts.count == 0 {
		return ""
	}
	return truncateTitle(s.prompts.turns[0].Text)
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

// isHarnessText is the rule of the record store for hook prompts: the user
// did not type a prompt that starts with "<" or "Human: ".
func isHarnessText(text string) bool {
	return strings.HasPrefix(text, "<") || strings.HasPrefix(text, "Human: ")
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
