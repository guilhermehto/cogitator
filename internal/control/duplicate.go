package control

import (
	"slices"

	"github.com/guilhermehto/cogitator/internal/agentfeed"
	"github.com/guilhermehto/cogitator/internal/harness"
	"github.com/guilhermehto/cogitator/internal/pathnorm"
	"github.com/guilhermehto/cogitator/internal/records"
)

// CodePlaceTaken is the code of a place that holds something that the
// request does not name.
const CodePlaceTaken = "place_taken"

// The reasons why a session that exists answers a request.
const (
	ReasonSameKey  = "same_key"
	ReasonSameTask = "same_task"
)

// Existing is the session that answers a request in place of a new one.
type Existing struct {
	Reason string
	// Handle is <harness>:<session-id>. For a launch that no session claimed
	// yet it is Dir, and SessionID is empty.
	Handle    string
	Harness   harness.Kind
	SessionID string
	Dir       string
	Place     records.Place
	Name      string
	Task      records.Task
	Launch    records.Launch
}

// Occupant is the short row of what holds a place. It has no live state:
// FindExisting reads the records only.
type Occupant struct {
	// Handle is the handle of the session in the place, or the directory
	// when no record tells what is there.
	Handle string `json:"handle"`
	Dir    string `json:"dir"`
	Name   string `json:"name"`
}

// DuplicateKey returns the key that tells one request from another: the key
// of the request, else its task, else the directory of its plan.
func DuplicateKey(requestKey string, task records.Task, plan Plan) string {
	switch {
	case requestKey != "":
		return requestKey
	case isIdentified(task):
		return "task:" + task.Tracker + ":" + task.ID
	}
	return "dir:" + plan.Dir
}

func isIdentified(task records.Task) bool {
	return task.Tracker != "" && task.ID != ""
}

// FindExisting tells whether a request with key and task must return a
// session that exists, and refuses a plan whose place is taken. It checks in
// this order: a session that a request with the same key started
// (ReasonSameKey), a session that holds the same task (ReasonSameTask), a
// directory or a branch of plan that is in use (place_taken, with what holds
// it). A session whose directory is gone answers nothing. No match and no
// error means that the caller can create the plan.
//
// A branch is in use when a session with a directory holds it in a
// repository of plan. Git knows more branches than the records; the create
// step refuses those.
func FindExisting(reader records.Reader, dirExists func(dir string) bool, key string, task records.Task, plan Plan) (Existing, bool, *agentfeed.OpError) {
	sessions, err := sessionsWithDir(reader, dirExists)
	if err != nil {
		return Existing{}, false, agentfeed.NewOpError(CodeInternal, agentfeed.ClassFailed, "cannot read the session records: "+err.Error())
	}

	hasKey := func(session Existing) bool {
		return key != "" && session.Launch.Key == key
	}
	if at := slices.IndexFunc(sessions, hasKey); at >= 0 {
		return withReason(sessions[at], ReasonSameKey), true, nil
	}

	hasTask := func(session Existing) bool {
		return isIdentified(task) && session.Task.Tracker == task.Tracker && session.Task.ID == task.ID
	}
	if at := slices.IndexFunc(sessions, hasTask); at >= 0 {
		return withReason(sessions[at], ReasonSameTask), true, nil
	}

	if occupant, taken := occupantOf(sessions, dirExists, plan); taken {
		return Existing{}, false, placeTaken(occupant)
	}
	return Existing{}, false, nil
}

func withReason(session Existing, reason string) Existing {
	session.Reason = reason
	return session
}

// sessionsWithDir returns the records, newest first, and then the launches
// that no session claimed, oldest first. It leaves out each one whose
// directory is gone.
func sessionsWithDir(reader records.Reader, dirExists func(dir string) bool) ([]Existing, error) {
	recs, err := reader.All()
	if err != nil {
		return nil, err
	}
	launches, err := reader.Pending()
	if err != nil {
		return nil, err
	}

	sessions := make([]Existing, 0, len(recs)+len(launches))
	for _, rec := range recs {
		sessions = append(sessions, Existing{
			Handle:    rec.Key().String(),
			Harness:   rec.Harness,
			SessionID: rec.SessionID,
			Dir:       rec.Dir,
			Place:     rec.Place,
			Name:      rec.Name,
			Task:      rec.Task,
			Launch:    rec.Launch,
		})
	}
	for _, launch := range launches {
		sessions = append(sessions, Existing{
			Handle:  launch.Dir,
			Harness: launch.Harness,
			Dir:     launch.Dir,
			Place:   launch.Place,
			Name:    launch.Name,
			Task:    launch.Task,
			Launch:  launch.Launch,
		})
	}

	return slices.DeleteFunc(sessions, func(session Existing) bool {
		return !dirExists(session.Dir)
	}), nil
}

// occupantOf returns what holds the directory of plan, else the session that
// holds the branch of plan in one of its repositories.
func occupantOf(sessions []Existing, dirExists func(dir string) bool, plan Plan) (Occupant, bool) {
	inDir := func(session Existing) bool {
		return samePath(session.Dir, plan.Dir)
	}
	if at := slices.IndexFunc(sessions, inDir); at >= 0 {
		return occupantSession(sessions[at]), true
	}
	if dirExists(plan.Dir) {
		return Occupant{Handle: plan.Dir, Dir: plan.Dir}, true
	}

	planRepos := canonicalPaths(plan.Place.Repos)
	onBranch := func(session Existing) bool {
		if plan.Place.Branch == "" || session.Place.Branch != plan.Place.Branch {
			return false
		}
		return slices.ContainsFunc(canonicalPaths(session.Place.Repos), func(repo string) bool {
			return slices.Contains(planRepos, repo)
		})
	}
	if at := slices.IndexFunc(sessions, onBranch); at >= 0 {
		return occupantSession(sessions[at]), true
	}
	return Occupant{}, false
}

func occupantSession(session Existing) Occupant {
	return Occupant{Handle: session.Handle, Dir: session.Dir, Name: session.Name}
}

func samePath(a, b string) bool {
	canonicalA, errA := pathnorm.Canonical(a)
	canonicalB, errB := pathnorm.Canonical(b)
	return errA == nil && errB == nil && canonicalA == canonicalB
}

func placeTaken(occupant Occupant) *agentfeed.OpError {
	refused := agentfeed.NewOpError(CodePlaceTaken, agentfeed.ClassRefused, "the directory or the branch of this request is in use")
	refused.Hint = "continue in the candidate, or use another name"
	refused.Candidates = encodeCandidates([]Occupant{occupant})
	return refused
}
