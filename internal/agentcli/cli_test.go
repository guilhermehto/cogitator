package agentcli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/guilhermehto/cogitator/internal/agentcli"
	"github.com/guilhermehto/cogitator/internal/agentfeed"
	"github.com/guilhermehto/cogitator/internal/agents"
	"github.com/guilhermehto/cogitator/internal/harness"
	"github.com/guilhermehto/cogitator/internal/pathnorm"
	"github.com/guilhermehto/cogitator/internal/records"
)

var now = time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)

// fakeFeed is a feed that lists agents, or one that gives no list and probes
// as state.
type fakeFeed struct {
	agents []agents.Agent
	state  agentfeed.DialState
}

func runningFeed(list ...agents.Agent) fakeFeed {
	return fakeFeed{agents: list, state: agentfeed.Running}
}

func (f fakeFeed) List(context.Context) ([]agents.Agent, error) {
	if f.state != agentfeed.Running {
		return nil, agentfeed.ErrNotRunning
	}
	return f.agents, nil
}

func (f fakeFeed) Probe(context.Context) agentfeed.DialState {
	return f.state
}

const fakeSocketPath = "/run/user/501/cogitator-feed.sock"

func (f fakeFeed) SocketPath() string {
	return fakeSocketPath
}

// Do runs no operation: a write command against a TUI uses a feed that a
// control service answers (see runLink).
func (f fakeFeed) Do(context.Context, string, json.RawMessage, time.Duration) (json.RawMessage, error) {
	switch f.state {
	case agentfeed.NotRunning:
		return nil, agentfeed.ErrNotRunning
	case agentfeed.Unreachable:
		return nil, agentfeed.ErrUnreachable
	}
	return nil, errors.New("fakeFeed runs no operation")
}

func (f fakeFeed) DoFor(ctx context.Context, _, op string, args json.RawMessage, wait time.Duration) (json.RawMessage, error) {
	return f.Do(ctx, op, args, wait)
}

// outcome is what one command line gave back.
type outcome struct {
	exitCode int
	stdout   string
	stderr   string
}

// saved is what the record files hold when a command runs.
type saved struct {
	records  []records.Record
	launches []records.Pending
}

// command is one command word of the CLI, for example agentcli.CLI.Sessions.
type command func(cli agentcli.CLI, ctx context.Context, args []string) int

// run runs `cogitator sessions <args>` on record files that hold recs.
func run(t *testing.T, feed agentcli.Feed, recs []records.Record, args ...string) outcome {
	t.Helper()

	return runCommand(t, agentcli.CLI.Sessions, feed, saved{records: recs}, args...)
}

// runCommand runs command with args on record files that hold files.
func runCommand(t *testing.T, command command, feed agentcli.Feed, files saved, args ...string) outcome {
	t.Helper()

	recordsDir := records.Dir(t.TempDir())
	for _, rec := range files.records {
		writeRecord(t, recordsDir, rec)
	}
	for _, launch := range files.launches {
		writeLaunch(t, recordsDir, launch)
	}

	var stdout, stderr bytes.Buffer
	cli := agentcli.CLI{
		Feed:        feed,
		OpenRecords: func() (records.Reader, error) { return records.Open(recordsDir), nil },
		Stdout:      &stdout,
		Stderr:      &stderr,
		Now:         func() time.Time { return now },
	}

	exitCode := command(cli, context.Background(), args)
	return outcome{exitCode: exitCode, stdout: stdout.String(), stderr: stderr.String()}
}

func writeLaunch(t *testing.T, recordsDir string, launch records.Pending) {
	t.Helper()

	launch.Schema = 1
	data, err := json.Marshal(launch)
	if err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(recordsDir, "pending", launch.LaunchID+".json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeRecord(t *testing.T, recordsDir string, rec records.Record) {
	t.Helper()

	rec.Schema = 1
	data, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(recordsDir, string(rec.Harness), rec.SessionID+".json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// claudeRecord is a Claude Code record that changed age before now.
func claudeRecord(sessionID, dir string, age time.Duration) records.Record {
	return records.Record{
		Harness:   harness.KindClaudeCode,
		SessionID: sessionID,
		Dir:       dir,
		Origin:    records.OriginLive,
		UpdatedAt: now.Add(-age),
	}
}

func sessionDir(t *testing.T) string {
	t.Helper()

	dir, err := pathnorm.Canonical(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// document is the JSON document of a command, with the keys of each payload.
type document struct {
	OK       *bool           `json:"ok"`
	Schema   int             `json:"schema"`
	TUI      string          `json:"tui"`
	Sessions []records.Row   `json:"sessions"`
	Session  *records.Row    `json:"session"`
	Record   json.RawMessage `json:"record"`
	Error    *struct {
		Code       string              `json:"code"`
		Class      string              `json:"class"`
		Message    string              `json:"message"`
		Hint       string              `json:"hint"`
		Retry      string              `json:"retry"`
		Candidates []records.Candidate `json:"candidates"`
		State      map[string]any      `json:"state"`
	} `json:"error"`
}

// decode reads stdout, which must hold one JSON document and no other text.
func decode(t *testing.T, got outcome) document {
	t.Helper()

	decoder := json.NewDecoder(strings.NewReader(got.stdout))
	var doc document
	if err := decoder.Decode(&doc); err != nil {
		t.Fatalf("stdout is not a JSON document: %v\n%s", err, got.stdout)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		t.Fatalf("stdout holds more than one JSON document:\n%s", got.stdout)
	}
	if doc.OK == nil || doc.Schema != 1 {
		t.Fatalf("document has ok = %v and schema = %d, want ok and schema 1:\n%s", doc.OK, doc.Schema, got.stdout)
	}
	return doc
}

// assertFailure checks the error document, the exit code and the line on
// stderr of a command that failed.
func assertFailure(t *testing.T, got outcome, wantCode, wantClass string, wantExit int) document {
	t.Helper()

	doc := decode(t, got)
	if *doc.OK || doc.Error == nil {
		t.Fatalf("document = %s, want ok false and an error", got.stdout)
	}
	if doc.Error.Code != wantCode || doc.Error.Class != wantClass || got.exitCode != wantExit {
		t.Errorf("code = %q, class = %q, exit = %d, want %q, %q, %d", doc.Error.Code, doc.Error.Class, got.exitCode, wantCode, wantClass, wantExit)
	}
	if doc.Error.Message == "" || doc.Error.Retry != "none" {
		t.Errorf("message = %q, retry = %q, want a message and retry none", doc.Error.Message, doc.Error.Retry)
	}

	stderrLines := strings.Count(got.stderr, "\n")
	if stderrLines != 1 || !strings.Contains(got.stderr, doc.Error.Message) {
		t.Errorf("stderr = %q, want one line with the message", got.stderr)
	}
	return doc
}

func TestSessions_RefusesBadArgumentsAsAUsageError(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"limit that is not a number", []string{"list", "--limit", "x"}},
		{"limit of zero", []string{"list", "--limit", "0"}},
		{"since that is not a duration", []string{"list", "--since", "2d"}},
		{"negative since", []string{"list", "--since", "-1h"}},
		{"task with no ID", []string{"list", "--task", "beads"}},
		{"flag that does not exist", []string{"list", "--json"}},
		{"flag with no value", []string{"list", "--limit"}},
		{"word after list", []string{"list", "extra"}},
		{"flag of another verb", []string{"show", "claude-code:abc", "--limit", "2"}},
		{"show with no handle", []string{"show"}},
		{"show with two handles", []string{"show", "claude-code:abc", "claude-code:def"}},
		{"unknown verb", []string{"serch"}},
		{"no verb", nil},
		{"help flag", []string{"--help"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := run(t, runningFeed(), nil, tc.args...)

			doc := assertFailure(t, got, "bad_args", "usage", 2)
			if !strings.Contains(doc.Error.Hint, "cogitator sessions list") {
				t.Errorf("hint = %q, want the usage", doc.Error.Hint)
			}
		})
	}
}

func TestSessions_ErrorDocumentHasEachKeyOfTheEnvelope(t *testing.T) {
	got := run(t, runningFeed(), nil, "list", "--limit", "x")

	var raw struct {
		Error map[string]json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal([]byte(got.stdout), &raw); err != nil {
		t.Fatal(err)
	}

	for _, key := range []string{"code", "class", "message", "hint", "retry"} {
		if _, present := raw.Error[key]; !present {
			t.Errorf("error has no key %q: %s", key, got.stdout)
		}
	}
	if string(raw.Error["candidates"]) != "[]" || string(raw.Error["state"]) != "{}" {
		t.Errorf("candidates = %s, state = %s, want [] and {}", raw.Error["candidates"], raw.Error["state"])
	}
}

func TestSessions_ReadsFlagsBeforeBetweenAndAfterTheWords(t *testing.T) {
	dir := sessionDir(t)
	recs := []records.Record{
		claudeRecord("newest", dir, time.Hour),
		claudeRecord("middle", dir, 2*time.Hour),
		claudeRecord("oldest", dir, 3*time.Hour),
	}
	verbFirst := run(t, runningFeed(), recs, "list", "--limit", "2")

	orders := [][]string{
		{"--limit", "2", "list"},
		{"--limit=2", "list"},
		{"--live=false", "list", "--limit", "2"},
		{"--limit", "2", "--", "list"},
	}
	for _, args := range orders {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			got := run(t, runningFeed(), recs, args...)

			if got.exitCode != 0 || got.stdout != verbFirst.stdout {
				t.Errorf("exit = %d, stdout = %s\nwant the result of `list --limit 2`: %s", got.exitCode, got.stdout, verbFirst.stdout)
			}
		})
	}

	if rows := decode(t, verbFirst).Sessions; len(rows) != 2 {
		t.Errorf("`list --limit 2` gave %d rows, want 2", len(rows))
	}
}

func TestSessions_ReportsRecordsThatItCannotOpenAsAFailure(t *testing.T) {
	var stdout, stderr bytes.Buffer
	cli := agentcli.CLI{
		Feed:        runningFeed(),
		OpenRecords: func() (records.Reader, error) { return nil, errors.New("resolve home directory: $HOME is not defined") },
		Stdout:      &stdout,
		Stderr:      &stderr,
		Now:         func() time.Time { return now },
	}

	exitCode := cli.Sessions(context.Background(), []string{"list"})

	assertFailure(t, outcome{exitCode: exitCode, stdout: stdout.String(), stderr: stderr.String()}, "internal", "failed", 1)
}
