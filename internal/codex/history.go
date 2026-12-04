package codex

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/guilhermehto/cogitator/internal/harness"
	"github.com/guilhermehto/cogitator/internal/pathnorm"
	"github.com/guilhermehto/cogitator/internal/provider"
	"github.com/guilhermehto/cogitator/internal/records"
)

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
func ReadHistoryReport(path string) (provider.HistoryReport, error) {
	var scan historyScan
	if err := provider.ReadHistoryLines(path, scan.readLine); err != nil {
		return provider.HistoryReport{}, fmt.Errorf("codex: read rollout: %w", err)
	}

	return scan.report(path), nil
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

	prompts   provider.PromptWindow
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
	s.prompts.Add(provider.CutTurn(prompt, at))
}

func (s *historyScan) setReply(text string, at time.Time) {
	reply := strings.TrimSpace(text)
	if reply == "" {
		return
	}
	s.lastReply = provider.CutTurn(reply, at)
}

func (s *historyScan) report(path string) provider.HistoryReport {
	class := records.Classify(harness.KindCodex, s.source, path)

	return provider.HistoryReport{
		History: provider.History{
			Harness:        string(harness.KindCodex),
			SessionID:      s.sessionID,
			Dir:            s.dir,
			TranscriptPath: path,
			Class:          string(class),
			Title:          s.title(),
			Prompts:        s.prompts.Turns(),
			PromptCount:    s.prompts.Count(),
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
	if s.prompts.Count() == 0 {
		return ""
	}
	return truncateTitle(s.prompts.Turns()[0].Text)
}

func excludedReason(class records.Class, source string) string {
	if class != records.ClassExcluded {
		return ""
	}
	if source == records.SourceSubagent {
		return provider.ExcludedSubagent
	}
	return provider.ExcludedHeadless
}

// isHarnessText is the rule of the record store for hook prompts: the user
// did not type a prompt that starts with "<" or "Human: ".
func isHarnessText(text string) bool {
	return strings.HasPrefix(text, "<") || strings.HasPrefix(text, "Human: ")
}
