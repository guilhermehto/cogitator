// Package codex provides a reader for Codex CLI rollout transcript files.
//
// Rollout files live at:
//
//	$CODEX_HOME/sessions/YYYY/MM/DD/rollout-<ISO8601>-<session-uuid>.jsonl
//
// CODEX_HOME defaults to ~/.codex when empty. Each line is a JSON object:
//
//	{"timestamp":"<ISO8601>","type":"<t>","payload":{...}}
//
// Line 1 is always type "session_meta"; its payload carries the session id,
// cwd, and created timestamp. The title is derived from the first
// "event_msg" line whose payload.type == "user_message". Last-activity is
// the timestamp of the final parseable line.
//
// The package is intentionally free of internal/ui, bubbletea, internal/oc,
// and internal/state — it is a pure filesystem-in / structs-out parser.
package codex

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/guilhermehto/cogitator/internal/pathnorm"
	"github.com/guilhermehto/cogitator/internal/records"
	"github.com/guilhermehto/cogitator/internal/sessioncache"
)

// Session holds the parsed summary of a single Codex rollout transcript.
type Session struct {
	subagent bool

	// ID is the session UUID from the session_meta payload.
	ID string

	// Dir is the working directory from the session_meta payload,
	// normalized via pathnorm.Canonical so it reconciles with worktree
	// and roster paths.
	Dir string

	// Title is derived from the first user_message in the transcript.
	// Empty when no user_message line exists.
	Title string

	// Created is the session initiation time from the session_meta payload.
	Created time.Time

	// LastActivity is the timestamp of the last parseable line in the file.
	LastActivity time.Time
}

// maxTitleRunes is the maximum number of Unicode code points kept in a
// derived title. Long prompts are truncated with an ellipsis.
const maxTitleRunes = 80

// ReadSessions walks $codexHome/sessions/**/rollout-*.jsonl, parses each
// file, and returns the resulting sessions. The returned slice is ordered
// by LastActivity descending (most-recent first).
//
// Tolerances:
//   - codexHome empty or pointing at a non-existent directory → empty slice,
//     nil error.
//   - A rollout file that disappears between directory listing and open →
//     silently skipped.
//   - Malformed or partial JSON lines → skipped; the session is still
//     returned if the meta line was already parsed.
//   - A file with no parseable session_meta line → skipped entirely.
func ReadSessions(codexHome string) ([]Session, error) {
	sessions, err := readSessions(codexHome, nil)
	return slices.DeleteFunc(sessions, func(session Session) bool { return session.subagent }), err
}

func readSessions(codexHome string, cache *sessioncache.Cache[Session]) ([]Session, error) {
	cache.BeginScan()
	defer cache.EndScan()

	var sessions []Session
	for _, path := range RolloutPaths(codexHome) {
		s, ok := cache.Read(path, parseRolloutFile)
		if ok {
			sessions = append(sessions, s)
		}
	}

	sortByLastActivityDesc(sessions)
	return sessions, nil
}

// RolloutPaths lists the rollout files of codexHome, which defaults to
// ~/.codex: the files sessions/**/rollout-*.jsonl. A home that is absent or
// cannot be read gives no path.
func RolloutPaths(codexHome string) []string {
	root, err := resolveCodexHome(codexHome)
	if err != nil || root == "" {
		return nil
	}

	var paths []string
	// The walk function returns no error, so WalkDir returns none. A directory
	// or a file that cannot be read, or that went away during the walk, is
	// left out.
	_ = filepath.WalkDir(filepath.Join(root, "sessions"), func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() {
			return nil
		}

		if isRolloutFile(entry.Name()) {
			paths = append(paths, path)
		}
		return nil
	})
	return paths
}

// resolveCodexHome returns the absolute path to CODEX_HOME. When codexHome is
// empty it defaults to ~/.codex. Returns ("", nil) when the home directory
// cannot be determined.
func resolveCodexHome(codexHome string) (string, error) {
	if codexHome != "" {
		return codexHome, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", nil //nolint:nilerr // no home dir → treat as absent
	}
	return filepath.Join(home, ".codex"), nil
}

// isRolloutFile reports whether name matches the rollout-*.jsonl pattern.
func isRolloutFile(name string) bool {
	return strings.HasPrefix(name, "rollout-") && strings.HasSuffix(name, ".jsonl")
}

// parseRolloutFile reads a single rollout JSONL file and returns the parsed
// Session. ok is false when the file cannot be opened or contains no valid
// session_meta line.
func parseRolloutFile(path string) (Session, bool) {
	f, err := os.Open(path)
	if err != nil {
		// File removed between WalkDir listing and open — tolerated.
		return Session{}, false
	}
	defer f.Close()

	var (
		s            Session
		hasMeta      bool
		lastActivity time.Time
	)

	scanner := bufio.NewScanner(f)
	// Increase the buffer for long lines (e.g. large agent messages).
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)

	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}

		var raw rawLine
		if err := json.Unmarshal(line, &raw); err != nil {
			// Malformed or partial line — skip without error.
			continue
		}

		ts, ok := parseTimestamp(raw.Timestamp)
		if !ok {
			continue
		}
		lastActivity = ts

		switch raw.Type {
		case "session_meta":
			if hasMeta {
				continue
			}
			var p historyMeta
			if err := json.Unmarshal(raw.Payload, &p); err != nil {
				continue
			}
			if metaSource(p.Source) == records.SourceSubagent {
				return Session{ID: p.ID, subagent: true}, true
			}
			created, _ := parseTimestamp(p.Timestamp)
			dir, _ := pathnorm.Canonical(p.CWD)
			s = Session{
				ID:      p.ID,
				Dir:     dir,
				Created: created,
			}
			hasMeta = true

		case "event_msg":
			if s.Title != "" {
				break
			}
			var p eventMsgPayload
			if err := json.Unmarshal(raw.Payload, &p); err != nil {
				continue
			}
			if p.Type == "user_message" && p.Message != "" {
				s.Title = truncateTitle(strings.TrimSpace(p.Message))
			}
		}
	}
	// scanner.Err() is intentionally ignored: a truncated/partial final line
	// is already handled by the json.Unmarshal skip above; a read error after
	// a valid meta line still yields a usable session.

	if !hasMeta {
		return Session{}, false
	}

	s.LastActivity = lastActivity
	return s, true
}

// truncateTitle trims s to at most maxTitleRunes runes, appending "…" when
// truncated.
func truncateTitle(s string) string {
	if utf8.RuneCountInString(s) <= maxTitleRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxTitleRunes]) + "…"
}

// parseTimestamp parses an ISO 8601 / RFC 3339 timestamp string.
func parseTimestamp(s string) (time.Time, bool) {
	if s == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		// Try without sub-second precision.
		t, err = time.Parse(time.RFC3339, s)
		if err != nil {
			return time.Time{}, false
		}
	}
	return t, true
}

// sortByLastActivityDesc sorts sessions in-place, most-recent first.
func sortByLastActivityDesc(sessions []Session) {
	sort.SliceStable(sessions, func(i, j int) bool {
		return sessions[i].LastActivity.After(sessions[j].LastActivity)
	})
}

// rawLine is the top-level shape of every rollout JSONL line.
type rawLine struct {
	Timestamp string          `json:"timestamp"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}

// eventMsgPayload is the payload of an event_msg line.
type eventMsgPayload struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}
