package control_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/guilhermehto/cogitator/internal/agentfeed"
	"github.com/guilhermehto/cogitator/internal/control"
	"github.com/guilhermehto/cogitator/internal/harness"
	"github.com/guilhermehto/cogitator/internal/records"
)

func writePendingLaunch(t *testing.T, recordsDir string, launch records.Pending) {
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

// recordFiles returns a reader of record files that hold recs and launches.
func recordFiles(t *testing.T, recs []records.Record, launches []records.Pending) records.Reader {
	t.Helper()

	recordsDir := records.Dir(t.TempDir())
	for _, rec := range recs {
		writeRecord(t, recordsDir, rec)
	}
	for _, launch := range launches {
		writePendingLaunch(t, recordsDir, launch)
	}
	return records.Open(recordsDir)
}

func assertPlaceTaken(t *testing.T, failed *agentfeed.OpError, wantOccupant string) {
	t.Helper()

	assertError(t, failed, control.CodePlaceTaken, agentfeed.ClassRefused)
	if got := candidateHandles(t, failed); !slices.Equal(got, []string{wantOccupant}) {
		t.Errorf("candidates = %v, want the handle %s", got, wantOccupant)
	}
}

func withLaunchKey(rec records.Record, key string) records.Record {
	rec.Origin = records.OriginDispatch
	rec.Launch.Key = key
	return rec
}

func onBranch(rec records.Record, repo, branch string) records.Record {
	rec.Place = records.Place{Kind: records.PlaceWorktree, Repos: []string{repo}, Branch: branch}
	return rec
}

func TestFindExisting_ReturnsTheSessionOfTheRequestOrRefusesATakenPlace(t *testing.T) {
	base := sessionDir(t)
	web := filepath.Join(base, "src", "web")
	docs := filepath.Join(base, "src", "docs")
	oldDir := filepath.Join(base, "worktrees", "web-old")
	otherDir := filepath.Join(base, "worktrees", "web-other")

	plan := control.Plan{
		Name:    "PAY-12",
		Dir:     filepath.Join(base, "worktrees", "web-PAY-12"),
		Place:   records.Place{Kind: records.PlaceWorktree, Repos: []string{web}, Branch: "PAY-12"},
		Harness: harness.KindClaudeCode,
	}
	sameTaskOtherTitle := records.Task{Tracker: tokenTask.Tracker, ID: tokenTask.ID, Title: "Tokens"}
	otherTask := records.Task{Tracker: tokenTask.Tracker, ID: "beads-xyz"}

	tests := []struct {
		name    string
		records []records.Record
		pending []records.Pending
		// present lists the directories that exist.
		present []string
		key     string
		task    records.Task

		wantReason string
		wantHandle string
		wantDir    string
		// wantOccupant is the handle of what takes the place of the plan.
		wantOccupant string
	}{
		{
			name:       "a session that the same key started answers",
			records:    []records.Record{withLaunchKey(claudeRecord("s-old", oldDir, time.Hour), "retry-1")},
			present:    []string{oldDir},
			key:        "retry-1",
			wantReason: control.ReasonSameKey,
			wantHandle: "claude-code:s-old",
			wantDir:    oldDir,
		},
		{
			name: "a launch of the same key that no session claimed answers with its directory",
			pending: []records.Pending{{
				LaunchID: "launch-1",
				Harness:  harness.KindCodex,
				Dir:      oldDir,
				Launch:   records.Launch{Key: "retry-1"},
			}},
			present:    []string{oldDir},
			key:        "retry-1",
			wantReason: control.ReasonSameKey,
			wantHandle: oldDir,
			wantDir:    oldDir,
		},
		{
			name:       "a session that holds the same task answers",
			records:    []records.Record{withTask(claudeRecord("s-old", oldDir, time.Hour), tokenTask)},
			present:    []string{oldDir},
			key:        "task:beads:beads-abc",
			task:       sameTaskOtherTitle,
			wantReason: control.ReasonSameTask,
			wantHandle: "claude-code:s-old",
			wantDir:    oldDir,
		},
		{
			name: "a launch with the same task that no session claimed answers",
			pending: []records.Pending{{
				LaunchID: "launch-1",
				Harness:  harness.KindCodex,
				Dir:      oldDir,
				Task:     tokenTask,
				Launch:   records.Launch{Key: "retry-0"},
			}},
			present:    []string{oldDir},
			key:        "retry-1",
			task:       tokenTask,
			wantReason: control.ReasonSameTask,
			wantHandle: oldDir,
			wantDir:    oldDir,
		},
		{
			name: "the session of the key answers before the session of the task",
			records: []records.Record{
				withTask(claudeRecord("s-task", otherDir, time.Minute), tokenTask),
				withLaunchKey(claudeRecord("s-key", oldDir, time.Hour), "retry-1"),
			},
			present:    []string{oldDir, otherDir},
			key:        "retry-1",
			task:       tokenTask,
			wantReason: control.ReasonSameKey,
			wantHandle: "claude-code:s-key",
			wantDir:    oldDir,
		},
		{
			name:    "a session of the same task whose directory is gone answers nothing",
			records: []records.Record{withTask(claudeRecord("s-old", oldDir, time.Hour), tokenTask)},
			key:     "task:beads:beads-abc",
			task:    tokenTask,
		},
		{
			name:    "a session of the same key whose directory is gone answers nothing",
			records: []records.Record{withLaunchKey(claudeRecord("s-old", oldDir, time.Hour), "retry-1")},
			key:     "retry-1",
		},
		{
			name: "a session with another key and another task answers nothing",
			records: []records.Record{
				withTask(withLaunchKey(claudeRecord("s-old", oldDir, time.Hour), "retry-0"), otherTask),
				claudeRecord("s-plain", otherDir, time.Minute),
			},
			present: []string{oldDir, otherDir},
			key:     "retry-1",
			task:    tokenTask,
		},
		{
			name:         "a session of another request in the directory of the plan takes the place",
			records:      []records.Record{withLaunchKey(claudeRecord("s-there", plan.Dir, time.Hour), "retry-0")},
			present:      []string{plan.Dir},
			key:          "retry-1",
			wantOccupant: "claude-code:s-there",
		},
		{
			name:         "a directory of the plan that no record knows takes the place",
			present:      []string{plan.Dir},
			key:          "retry-1",
			wantOccupant: plan.Dir,
		},
		{
			name:         "a session on the branch of the plan in its repository takes the place",
			records:      []records.Record{onBranch(claudeRecord("s-branch", oldDir, time.Hour), web+"/", "PAY-12")},
			present:      []string{oldDir},
			key:          "retry-1",
			wantOccupant: "claude-code:s-branch",
		},
		{
			name:    "the branch of the plan in another repository leaves the place free",
			records: []records.Record{onBranch(claudeRecord("s-branch", oldDir, time.Hour), docs, "PAY-12")},
			present: []string{oldDir},
			key:     "retry-1",
		},
		{
			name:    "another branch in the repository of the plan leaves the place free",
			records: []records.Record{onBranch(claudeRecord("s-branch", oldDir, time.Hour), web, "PAY-13")},
			present: []string{oldDir},
			key:     "retry-1",
		},
		{
			name: "no record and a free place answer nothing",
			key:  "retry-1",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reader := recordFiles(t, tt.records, tt.pending)
			dirExists := func(dir string) bool { return slices.Contains(tt.present, dir) }

			existing, found, failed := control.FindExisting(reader, dirExists, tt.key, tt.task, plan)

			if tt.wantOccupant != "" {
				assertPlaceTaken(t, failed, tt.wantOccupant)
				return
			}

			if failed != nil {
				t.Fatalf("FindExisting gave the error %+v", failed)
			}
			if found != (tt.wantReason != "") {
				t.Fatalf("found = %v with the session %+v, want reason %q", found, existing, tt.wantReason)
			}
			if existing.Reason != tt.wantReason || existing.Handle != tt.wantHandle || existing.Dir != tt.wantDir {
				t.Errorf("session = %+v, want reason %q, handle %q, dir %q", existing, tt.wantReason, tt.wantHandle, tt.wantDir)
			}
		})
	}
}

func TestFindExisting_DescribesTheSessionThatAnswers(t *testing.T) {
	dir := sessionDir(t)
	rec := withTask(withLaunchKey(claudeRecord("s-old", dir, time.Hour), "retry-1"), tokenTask)
	rec = onBranch(rec, filepath.Join(dir, "repo"), "PAY-12")
	rec.Name = "PAY-12"

	reader := recordFiles(t, []records.Record{rec}, nil)
	everyDirExists := func(string) bool { return true }

	existing, found, failed := control.FindExisting(reader, everyDirExists, "retry-1", records.Task{}, control.Plan{})

	if failed != nil || !found {
		t.Fatalf("found = %v, err = %+v, want the session of the key", found, failed)
	}
	if existing.Harness != harness.KindClaudeCode || existing.SessionID != "s-old" || existing.Name != "PAY-12" {
		t.Errorf("session = %+v, want claude-code, s-old and the name PAY-12", existing)
	}
	if existing.Task != tokenTask || existing.Launch.Key != "retry-1" || existing.Place.Branch != "PAY-12" {
		t.Errorf("session = %+v, want the task, the launch key and the branch of the record", existing)
	}
}

func TestDuplicateKey_IsTheKeyOfTheRequestElseItsTaskElseItsDir(t *testing.T) {
	plan := control.Plan{Dir: "/worktrees/web-PAY-12"}

	tests := []struct {
		name       string
		requestKey string
		task       records.Task
		want       string
	}{
		{name: "the key of the request", requestKey: "retry-1", task: tokenTask, want: "retry-1"},
		{name: "the task when the request has no key", task: tokenTask, want: "task:beads:beads-abc"},
		{name: "the directory of the plan when the request has no key and no task", want: "dir:/worktrees/web-PAY-12"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := control.DuplicateKey(tt.requestKey, tt.task, plan); got != tt.want {
				t.Errorf("key = %q, want %q", got, tt.want)
			}
		})
	}
}
