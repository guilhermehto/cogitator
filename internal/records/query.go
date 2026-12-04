package records

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/guilhermehto/cogitator/internal/harness"
	"github.com/guilhermehto/cogitator/internal/provider"
)

const (
	// MaxRows is the most rows that one query returns.
	MaxRows = 200

	maxRowTextRunes = 240
)

// PurposeSource tells where the purpose of a row comes from.
type PurposeSource string

const (
	PurposeExplicit PurposeSource = "explicit"
	PurposeTask     PurposeSource = "task"
	PurposeTitle    PurposeSource = "title"
	PurposePrompt   PurposeSource = "prompt"
)

// Live is what the running TUI reports about a session. It is never stored.
type Live struct {
	AgentID      string `json:"agent_id"`
	State        string `json:"state"`
	Attention    string `json:"attention"`
	Group        string `json:"group"`
	LastActivity string `json:"last_activity"`
}

// LiveSession is one session that runs now, as the TUI lists it.
type LiveSession struct {
	Harness   harness.Kind
	SessionID string
	Dir       string
	Live
}

// Row is the description of one session for a caller of the CLI: the saved
// facts of its record, and its live state when it runs now. Text is cut to
// 240 runes; the record holds the full stored text.
type Row struct {
	Handle           string        `json:"handle"`
	Harness          harness.Kind  `json:"harness"`
	SessionID        string        `json:"session_id"`
	Dir              string        `json:"dir"`
	DirExists        bool          `json:"dir_exists"`
	Place            PlaceKind     `json:"place"`
	Repos            []string      `json:"repos"`
	Branch           string        `json:"branch"`
	Workspace        string        `json:"workspace"`
	WorkspaceSession string        `json:"workspace_session"`
	Name             string        `json:"name"`
	Title            string        `json:"title"`
	Purpose          string        `json:"purpose"`
	PurposeSource    PurposeSource `json:"purpose_source"`
	Task             *Task         `json:"task"`
	// TaskInherited is true when Task and Purpose come from another record
	// of the same directory.
	TaskInherited bool   `json:"task_inherited"`
	PromptCount   int    `json:"prompt_count"`
	FirstPrompt   string `json:"first_prompt"`
	LastPrompt    string `json:"last_prompt"`
	LastPromptAt  string `json:"last_prompt_at"`
	LastReply     string `json:"last_reply"`
	UpdatedAt     string `json:"updated_at"`
	Live          *Live  `json:"live"`
}

// ListQuery selects the rows of a list. The zero value of a field selects
// all records.
type ListQuery struct {
	// Limit is the most rows to return. Zero, and each value above MaxRows,
	// gives MaxRows.
	Limit int
	// Since leaves out the records that did not change at or after it.
	Since time.Time
	// Repo is an absolute repository path, or the exact base name of one.
	Repo string
	// Task selects by tracker and ID.
	Task Task
	// LiveOnly leaves out the sessions that do not run now.
	LiveOnly bool
}

// Sessions is the join, at read time, of the records with the sessions that
// run now.
type Sessions struct {
	// records is newest first.
	records []Record
	live    map[Key]Live
}

// LoadSessions reads all records and joins them with live. An empty live
// gives sessions that are all not live.
func LoadSessions(reader Reader, live []LiveSession) (Sessions, error) {
	all, err := reader.All()
	if err != nil {
		return Sessions{}, err
	}
	return Sessions{records: all, live: joinLive(all, live)}, nil
}

// joinLive gives each live session to the record with its harness and session
// ID. A session with no such record goes to the newest record in its
// directory that has no live session yet. A session with an ID goes only to a
// record of its harness, so a harness that has no records marks none live.
func joinLive(recs []Record, live []LiveSession) map[Key]Live {
	stored := make(map[Key]bool, len(recs))
	for _, rec := range recs {
		stored[rec.Key()] = true
	}

	joined := map[Key]Live{}
	var withoutRecord []LiveSession
	for _, session := range live {
		key := Key{Harness: session.Harness, SessionID: session.SessionID}
		if stored[key] {
			joined[key] = session.Live
		} else {
			withoutRecord = append(withoutRecord, session)
		}
	}

	for _, session := range withoutRecord {
		if rec, found := newestFreeRecord(recs, joined, session); found {
			joined[rec.Key()] = session.Live
		}
	}
	return joined
}

// newestFreeRecord returns the newest record in the directory of session that
// has no live session in joined.
func newestFreeRecord(recs []Record, joined map[Key]Live, session LiveSession) (Record, bool) {
	dir, err := canonicalDir(session.Dir)
	if err != nil {
		return Record{}, false
	}

	for _, rec := range recs {
		_, taken := joined[rec.Key()]
		sameHarness := session.SessionID == "" || session.Harness == rec.Harness
		if !taken && sameHarness && rec.Dir == dir {
			return rec, true
		}
	}
	return Record{}, false
}

// List returns the rows that query selects, newest first.
func (s Sessions) List(query ListQuery) []Row {
	limit := rowLimit(query.Limit)
	matchesRepo := repoMatcher(query.Repo)

	rows := []Row{}
	for _, rec := range s.records {
		if len(rows) >= limit {
			break
		}
		if s.selects(query, rec) && matchesRepo(rec) {
			rows = append(rows, s.Row(rec))
		}
	}
	return rows
}

// rowLimit returns the most rows of a query that asks for requested rows.
// Zero, and each value above MaxRows, gives MaxRows.
func rowLimit(requested int) int {
	if requested > 0 {
		return min(requested, MaxRows)
	}
	return MaxRows
}

func (s Sessions) selects(query ListQuery, rec Record) bool {
	if rec.UpdatedAt.Before(query.Since) {
		return false
	}
	if _, runsNow := s.live[rec.Key()]; query.LiveOnly && !runsNow {
		return false
	}
	if query.Task == (Task{}) {
		return true
	}

	shown, _ := s.intentOf(rec)
	return taskRefOf(shown.task) == taskRefOf(query.Task)
}

// repoMatcher reports whether a record is in repo: an absolute path is
// compared in canonical form, any other text with the base name of each
// repository of the record.
func repoMatcher(repo string) func(Record) bool {
	if repo == "" {
		return func(Record) bool { return true }
	}

	if !filepath.IsAbs(repo) {
		return func(rec Record) bool {
			return slices.ContainsFunc(rec.Repos, func(recordRepo string) bool {
				return filepath.Base(recordRepo) == repo
			})
		}
	}

	wanted, err := canonicalDir(repo)
	if err != nil {
		return func(Record) bool { return false }
	}
	return func(rec Record) bool {
		return slices.ContainsFunc(rec.Repos, func(recordRepo string) bool {
			canonical, err := canonicalDir(recordRepo)
			return err == nil && canonical == wanted
		})
	}
}

// intent is what a session is for: its task and its explicit purpose.
type intent struct {
	task    Task
	purpose string
}

func (in intent) known() bool {
	return in.task != (Task{}) || in.purpose != ""
}

// intentOf returns the intent of rec. A record with none, in a directory that
// cogitator manages, shows the intent of the newest record of that directory
// that has one: a later session in a worktree continues the work of the
// session that the worktree was made for.
func (s Sessions) intentOf(rec Record) (shown intent, inherited bool) {
	own := intent{task: rec.Task, purpose: rec.Purpose}
	managed := rec.Kind == PlaceWorktree || rec.Kind == PlaceWorkspace
	if own.known() || !managed {
		return own, false
	}

	for _, other := range s.records {
		theirs := intent{task: other.Task, purpose: other.Purpose}
		if other.Dir == rec.Dir && theirs.known() {
			return theirs, true
		}
	}
	return own, false
}

// Row returns the row of rec.
func (s Sessions) Row(rec Record) Row {
	shown, inherited := s.intentOf(rec)
	purpose, purposeSource := purposeOf(shown, rec)
	lastPrompt := lastPromptOf(rec.Prompts)

	row := Row{
		Handle:           rec.Key().String(),
		Harness:          rec.Harness,
		SessionID:        rec.SessionID,
		Dir:              rec.Dir,
		DirExists:        dirExists(rec.Dir),
		Place:            rec.Kind,
		Repos:            append([]string{}, rec.Repos...),
		Branch:           rec.Branch,
		Workspace:        rec.Workspace,
		WorkspaceSession: rec.WorkspaceSession,
		Name:             rowText(rec.Name),
		Title:            rowText(rec.Title),
		Purpose:          rowText(purpose),
		PurposeSource:    purposeSource,
		TaskInherited:    inherited,
		PromptCount:      rec.Prompts.Count,
		FirstPrompt:      rowText(rec.Prompts.First.Text),
		LastPrompt:       rowText(lastPrompt.Text),
		LastPromptAt:     rowTime(lastPrompt.At),
		LastReply:        rowText(rec.LastReply.Text),
		UpdatedAt:        rowTime(rec.UpdatedAt),
	}

	if shown.task != (Task{}) {
		task := shown.task
		task.Title = rowText(task.Title)
		row.Task = &task
	}
	if live, runsNow := s.live[rec.Key()]; runsNow {
		row.Live = &live
	}
	return row
}

func purposeOf(shown intent, rec Record) (string, PurposeSource) {
	switch {
	case shown.purpose != "":
		return shown.purpose, PurposeExplicit
	case shown.task.Title != "":
		return shown.task.Title, PurposeTask
	case rec.Title != "":
		return rec.Title, PurposeTitle
	case rec.Prompts.First.Text != "":
		return rec.Prompts.First.Text, PurposePrompt
	}
	return "", ""
}

func lastPromptOf(prompts Prompts) provider.Turn {
	if len(prompts.Recent) > 0 {
		return prompts.Recent[len(prompts.Recent)-1]
	}
	return prompts.First
}

func dirExists(dir string) bool {
	info, err := os.Stat(dir)
	return err == nil && info.IsDir()
}

func rowText(text string) string {
	cut, _ := CutRunes(text, maxRowTextRunes)
	return cut
}

// rowTime formats at for a row. A zero time gives an empty text.
func rowTime(at time.Time) string {
	if at.IsZero() {
		return ""
	}
	return at.UTC().Format(time.RFC3339)
}

// ParseTaskRef reads a task reference of the form TRACKER:ID.
func ParseTaskRef(ref string) (Task, error) {
	tracker, id, _ := strings.Cut(ref, ":")
	task := Task{Tracker: tracker, ID: id}
	if !task.valid() {
		return Task{}, ErrInvalidTask
	}
	return task, nil
}
