// Package records keeps one durable JSON record for each interactive agent
// session: where it runs, what it is for, and its first and latest turns.
//
// The TUI process owns one Store, the only writer. Any process reads the
// files with Open. The package must not import bubbletea or internal/ui.
package records

import (
	"encoding/json"
	"maps"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/guilhermehto/cogitator/internal/harness"
	"github.com/guilhermehto/cogitator/internal/provider"
)

const (
	schemaVersion = 1

	maxTurnRunes    = 2000
	maxTitleRunes   = 80
	maxPurposeRunes = 300
	recentPrompts   = 5

	dirName        = "records"
	pendingDirName = "pending"
)

// Dir returns the records directory inside the cogitator state directory.
func Dir(stateDir string) string {
	return filepath.Join(stateDir, dirName)
}

// Origin tells how a record came to exist.
type Origin string

const (
	OriginLive     Origin = "live"
	OriginImport   Origin = "import"
	OriginDispatch Origin = "dispatch"
)

// PlaceKind tells what kind of directory a session runs in.
type PlaceKind string

const (
	PlaceWorktree  PlaceKind = "worktree"
	PlaceWorkspace PlaceKind = "workspace"
	PlaceOther     PlaceKind = "other"
)

// Delivery is the state of the first prompt of a dispatch.
type Delivery string

const (
	DeliveryDelivered   Delivery = "delivered"
	DeliveryUnconfirmed Delivery = "unconfirmed"
	DeliveryNone        Delivery = "none"
)

// Place is what cogitator knows about the directory of a session.
type Place struct {
	Kind             PlaceKind `json:"place,omitempty"`
	Repos            []string  `json:"repos,omitempty"`
	Branch           string    `json:"branch,omitempty"`
	Workspace        string    `json:"workspace,omitempty"`
	WorkspaceSession string    `json:"workspace_session,omitempty"`
}

// PlaceResolver gives the place of a canonical directory. It reports false
// while it does not know the directory; the store then asks again on the next
// event of that session.
type PlaceResolver interface {
	Resolve(canonicalDir string) (Place, bool)
}

// Task is a generic link to an item of a tracker. The core does not interpret
// it.
type Task struct {
	Tracker string `json:"tracker,omitempty"`
	ID      string `json:"id,omitempty"`
	Title   string `json:"title,omitempty"`
	URL     string `json:"url,omitempty"`
}

var taskTrackerPattern = regexp.MustCompile(`^[a-z0-9_-]{1,32}$`)

func (t Task) valid() bool {
	idLength := len(t.ID)
	return taskTrackerPattern.MatchString(t.Tracker) &&
		idLength >= 1 && idLength <= 128 &&
		!strings.ContainsAny(t.ID, " \t\r\n")
}

// Launch describes the dispatch that started a session.
type Launch struct {
	Key         string    `json:"key,omitempty"`
	At          time.Time `json:"at,omitzero"`
	PromptBytes int       `json:"prompt_bytes,omitempty"`
	Delivery    Delivery  `json:"delivery,omitempty"`
	DeliveryAt  time.Time `json:"delivery_at,omitzero"`
}

// Prompts holds the bounded prompt history of a session.
type Prompts struct {
	Count int           `json:"count"`
	First provider.Turn `json:"first,omitzero"`
	// Recent holds the last 5 prompts, oldest first.
	Recent []provider.Turn `json:"recent,omitempty"`
}

// Record is the durable description of one session (schema 1).
type Record struct {
	Schema    int          `json:"schema"`
	Harness   harness.Kind `json:"harness"`
	SessionID string       `json:"session_id"`
	// Dir is canonical (pathnorm.Canonical).
	Dir string `json:"dir"`
	Place
	Name           string        `json:"name,omitempty"`
	Title          string        `json:"title,omitempty"`
	Purpose        string        `json:"purpose,omitempty"`
	Task           Task          `json:"task,omitzero"`
	Origin         Origin        `json:"origin"`
	Launch         Launch        `json:"launch,omitzero"`
	Prompts        Prompts       `json:"prompts,omitzero"`
	LastReply      provider.Turn `json:"last_reply,omitzero"`
	TranscriptPath string        `json:"transcript_path,omitempty"`
	StartedAt      time.Time     `json:"started_at,omitzero"`
	UpdatedAt      time.Time     `json:"updated_at,omitzero"`
	EndedAt        time.Time     `json:"ended_at,omitzero"`

	// unknown holds the top-level keys that this build does not know, so a
	// rewrite keeps what a newer build wrote.
	unknown map[string]json.RawMessage
}

// Key returns the key of the record.
func (r Record) Key() Key {
	return Key{Harness: r.Harness, SessionID: r.SessionID}
}

type recordFields Record

func (r Record) MarshalJSON() ([]byte, error) {
	known, err := json.Marshal(recordFields(r))
	if err != nil || len(r.unknown) == 0 {
		return known, err
	}

	merged := maps.Clone(r.unknown)
	if err := json.Unmarshal(known, &merged); err != nil {
		return nil, err
	}
	return json.Marshal(merged)
}

func (r *Record) UnmarshalJSON(data []byte) error {
	var fields recordFields
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}

	var unknown map[string]json.RawMessage
	if err := json.Unmarshal(data, &unknown); err != nil {
		return err
	}
	knownKeys, err := writtenKeys(fields)
	if err != nil {
		return err
	}
	for key := range knownKeys {
		delete(unknown, key)
	}

	*r = Record(fields)
	r.unknown = unknown
	return nil
}

func writtenKeys(fields recordFields) (map[string]json.RawMessage, error) {
	data, err := json.Marshal(fields)
	if err != nil {
		return nil, err
	}

	var keys map[string]json.RawMessage
	err = json.Unmarshal(data, &keys)
	return keys, err
}

// Pending is a dispatch whose harness gives no session ID at launch. The
// first interactive session of that harness in Dir claims it. The store
// removes a launch that no session claimed in 24 hours.
type Pending struct {
	Schema   int          `json:"schema"`
	LaunchID string       `json:"launch_id"`
	Harness  harness.Kind `json:"harness"`
	// Dir is canonical (pathnorm.Canonical).
	Dir string `json:"dir"`
	Place
	Name    string `json:"name,omitempty"`
	Purpose string `json:"purpose,omitempty"`
	Task    Task   `json:"task,omitzero"`
	Launch  Launch `json:"launch,omitzero"`
}

// Key identifies a record. Its text form is the session handle.
type Key struct {
	Harness   harness.Kind
	SessionID string
}

func (k Key) String() string {
	return string(k.Harness) + ":" + k.SessionID
}

// fileNamePattern is the only shape of a session ID, a launch ID or a harness
// name that can become a file name. It keeps path separators and ".." out.
var fileNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

func (k Key) valid() bool {
	return validHarnessName(k.Harness) && fileNamePattern.MatchString(k.SessionID)
}

// validHarnessName reports whether kind can name a directory of records.
func validHarnessName(kind harness.Kind) bool {
	return fileNamePattern.MatchString(string(kind)) && kind != pendingDirName
}

// cutRunes returns text cut to limit runes at most, and whether it cut.
func cutRunes(text string, limit int) (string, bool) {
	runes := 0
	for offset := range text {
		if runes == limit {
			return text[:offset], true
		}
		runes++
	}
	return text, false
}

func boundedTurn(turn provider.Turn) provider.Turn {
	text, cut := cutRunes(turn.Text, maxTurnRunes)
	return provider.Turn{
		At:        turn.At.UTC(),
		Text:      text,
		Truncated: turn.Truncated || cut,
	}
}

// isUserPrompt reports whether text is a prompt that the user submitted.
// Harness-made prompts (a subagent report, a command echo) start with "<" or
// "Human: ". A "/" command is a prompt of the user.
func isUserPrompt(text string) bool {
	return text != "" &&
		!strings.HasPrefix(text, "<") &&
		!strings.HasPrefix(text, "Human: ")
}

// withPrompt returns prompts with one more prompt at the end.
func (p Prompts) withPrompt(turn provider.Turn) Prompts {
	next := Prompts{Count: p.Count + 1, First: p.First}
	if p.Count == 0 {
		next.First = turn
	}

	recent := append(append([]provider.Turn(nil), p.Recent...), turn)
	next.Recent = lastTurns(recent)
	return next
}

func lastTurns(turns []provider.Turn) []provider.Turn {
	if len(turns) <= recentPrompts {
		return turns
	}
	return turns[len(turns)-recentPrompts:]
}
