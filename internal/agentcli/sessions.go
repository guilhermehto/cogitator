package agentcli

import (
	"context"
	"errors"
	"flag"
	"time"

	"github.com/guilhermehto/cogitator/internal/agentfeed"
	"github.com/guilhermehto/cogitator/internal/agents"
	"github.com/guilhermehto/cogitator/internal/records"
)

const (
	sessionsUsage = "usage: cogitator sessions list [--limit N] [--since DUR] [--repo R] [--task TRACKER:ID] [--live]" +
		" | cogitator sessions search <words...> [--limit N]" +
		" | cogitator sessions show <handle>" +
		" | cogitator sessions link <handle> [--task TRACKER:ID] [--task-title T] [--task-url U] [--purpose TEXT] [--clear-task]"

	handleHint = "a handle is <harness>:<session-id> or an absolute directory; `cogitator sessions list` gives the handle of each session"

	defaultListLimit = 20
)

type listReply struct {
	okHeader
	Sessions []records.Row `json:"sessions"`
}

type showReply struct {
	okHeader
	Session records.Row    `json:"session"`
	Record  records.Record `json:"record"`
}

// Sessions runs `cogitator sessions <verb>` and returns the exit code.
func (c CLI) Sessions(ctx context.Context, args []string) int {
	verbs := []verb{
		{name: "list", bind: c.bindList},
		{name: "search", bind: c.bindSearch},
		{name: "show", bind: c.bindShow},
		{name: "link", bind: c.bindLink},
	}

	reply, failed := runVerb(ctx, verbs, sessionsUsage, args)
	return respond(c.Stdout, c.Stderr, reply, failed)
}

type listFlags struct {
	limit    *int
	since    *time.Duration
	repo     *string
	task     *string
	liveOnly *bool
}

func (c CLI) bindList(flags *flag.FlagSet) runFunc {
	given := listFlags{
		limit:    flags.Int("limit", defaultListLimit, "most rows to return"),
		since:    flags.Duration("since", 0, "only sessions that changed in this time, for example 36h"),
		repo:     flags.String("repo", "", "only sessions in this repository: an absolute path or a base name"),
		task:     flags.String("task", "", "only sessions for this task, as TRACKER:ID"),
		liveOnly: flags.Bool("live", false, "only sessions that run now"),
	}

	return func(ctx context.Context, operands []string) (any, *failure) {
		if len(operands) > 0 {
			return nil, badArgs("sessions list takes no word after the verb", sessionsUsage)
		}

		query, failed := given.query(c.Now())
		if failed != nil {
			return nil, failed
		}

		sessions, tui, failed := c.loadSessions(ctx)
		if failed != nil {
			return nil, failed
		}
		return listReply{okHeader: ok(tui), Sessions: sessions.List(query)}, nil
	}
}

func (given listFlags) query(now time.Time) (records.ListQuery, *failure) {
	query := records.ListQuery{Limit: *given.limit, Repo: *given.repo, LiveOnly: *given.liveOnly}
	if query.Limit < 1 {
		return query, badArgs("--limit must be 1 or more", sessionsUsage)
	}

	if *given.since < 0 {
		return query, badArgs("--since must not be negative", sessionsUsage)
	}
	if *given.since > 0 {
		query.Since = now.Add(-*given.since)
	}

	if *given.task != "" {
		task, err := records.ParseTaskRef(*given.task)
		if err != nil {
			return query, badArgs("--task must be TRACKER:ID", sessionsUsage)
		}
		query.Task = task
	}
	return query, nil
}

func (c CLI) bindShow(*flag.FlagSet) runFunc {
	return func(ctx context.Context, operands []string) (any, *failure) {
		if len(operands) != 1 {
			return nil, badArgs("sessions show takes one handle", sessionsUsage)
		}

		sessions, tui, failed := c.loadSessions(ctx)
		if failed != nil {
			return nil, failed
		}

		rec, err := sessions.Resolve(operands[0])
		if err != nil {
			return nil, handleFailure(err)
		}
		return showReply{okHeader: ok(tui), Session: sessions.Row(rec), Record: rec}, nil
	}
}

func handleFailure(err error) *failure {
	var ambiguous *records.AmbiguousError
	if !errors.As(err, &ambiguous) {
		return fail(codeUnknownHandle, "no session has this handle").withHint(handleHint)
	}

	failed := fail(codeAmbiguousHandle, "the directory has more than one live session").
		withHint("use the handle of one candidate")
	for _, candidate := range ambiguous.Candidates {
		failed.candidates = append(failed.candidates, candidate)
	}
	return failed
}

// recordSource is what a read command reads: the record files, joined with
// the agents of the running TUI.
type recordSource struct {
	tui      agentfeed.DialState
	reader   records.Reader
	sessions records.Sessions
	// list holds the agents of the feed, the most urgent first. It is empty
	// when the feed gave no list.
	list []agents.Agent
	// live holds the agents of list that run now, in the same order.
	live []records.LiveSession
}

// loadSource reads the record files in this process and joins them with the
// agents of the running TUI. A feed that gives no list is no error: the
// sessions are then all not live, and the state of the TUI tells why.
func (c CLI) loadSource(ctx context.Context) (recordSource, *failure) {
	reader, err := c.OpenRecords()
	if err != nil {
		return recordSource{}, fail(codeInternal, "cannot find the session records: "+err.Error())
	}

	source := recordSource{tui: agentfeed.Running, reader: reader}
	if source.list, err = c.Feed.List(ctx); err != nil {
		source.tui = c.stateOfSilentFeed(ctx)
		source.list = nil
	}

	source.live = agentfeed.LiveSessions(source.list)
	if source.sessions, err = records.LoadSessions(reader, source.live); err != nil {
		return recordSource{}, fail(codeInternal, "cannot read the session records: "+err.Error())
	}
	return source, nil
}

// loadSessions returns the sessions of loadSource and the state of the TUI.
func (c CLI) loadSessions(ctx context.Context) (records.Sessions, agentfeed.DialState, *failure) {
	source, failed := c.loadSource(ctx)
	return source.sessions, source.tui, failed
}

// stateOfSilentFeed tells why the feed gave no list. A socket that accepts a
// connection and gives no list is as far away as one that this process must
// not dial.
func (c CLI) stateOfSilentFeed(ctx context.Context) agentfeed.DialState {
	if c.Feed.Probe(ctx) == agentfeed.NotRunning {
		return agentfeed.NotRunning
	}
	return agentfeed.Unreachable
}
