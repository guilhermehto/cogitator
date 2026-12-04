package agentcli

import (
	"context"
	"time"

	"github.com/guilhermehto/cogitator/internal/agentfeed"
	"github.com/guilhermehto/cogitator/internal/agents"
	"github.com/guilhermehto/cogitator/internal/harness"
	"github.com/guilhermehto/cogitator/internal/records"
)

const (
	standupUsage = "usage: cogitator standup [--all]"

	// recentWindow is how far back a standup reads the sessions that do not
	// run now.
	recentWindow = 24 * time.Hour
)

// standupCounts is the number of agents that run now in each attention group
// of the feed.
type standupCounts struct {
	NeedsYou int `json:"needs_you"`
	Working  int `json:"working"`
	Done     int `json:"done"`
	Idle     int `json:"idle"`
}

type standupReply struct {
	okHeader
	Sessions []records.Row `json:"sessions"`
	Counts   standupCounts `json:"counts"`
}

// Standup runs `cogitator standup` and returns the exit code.
func (c CLI) Standup(ctx context.Context, args []string) int {
	reply, failed := c.standup(ctx, args)
	return respond(c.Stdout, c.Stderr, reply, failed)
}

func (c CLI) standup(ctx context.Context, args []string) (any, *failure) {
	flags := newFlagSet()
	withRecent := flags.Bool("all", false, "also the sessions that changed in the last 24 hours")

	words, err := parseArgs(flags, args)
	if err != nil {
		return nil, badArgs(err.Error(), standupUsage)
	}
	if len(words) > 0 {
		return nil, badArgs("standup takes no word", standupUsage)
	}

	source, failed := c.loadStandup(ctx)
	if failed != nil {
		return nil, failed
	}

	reply := standupReply{
		okHeader: ok(source.tui),
		Sessions: source.rows(*withRecent, c.Now().Add(-recentWindow)),
		Counts:   source.counts(),
	}
	return reply, nil
}

// runningAgent is an agent of the feed that runs now, with its state in the
// words of a row.
type runningAgent struct {
	agent agents.Agent
	live  records.Live
}

// standupSource is what a standup reads: the records joined with the agents
// that run now, and the launches that no session claimed yet.
type standupSource struct {
	tui      agentfeed.DialState
	sessions records.Sessions
	// running is in the order of the feed: the most urgent agent first.
	running  []runningAgent
	launches []records.Pending
}

// loadStandup adds the pending launches to what each read command reads.
func (c CLI) loadStandup(ctx context.Context) (standupSource, *failure) {
	source, failed := c.loadSource(ctx)
	if failed != nil {
		return standupSource{}, failed
	}

	launches, err := source.reader.Pending()
	if err != nil {
		return standupSource{}, fail(codeInternal, "cannot read the pending launches: "+err.Error())
	}

	standup := standupSource{
		tui:      source.tui,
		sessions: source.sessions,
		running:  runningAgents(source.list, source.live),
		launches: launches,
	}
	return standup, nil
}

// runningAgents pairs each live session with the agent of list that it comes
// from.
func runningAgents(list []agents.Agent, live []records.LiveSession) []runningAgent {
	byID := make(map[string]agents.Agent, len(list))
	for _, agent := range list {
		byID[agent.ID] = agent
	}

	running := make([]runningAgent, 0, len(live))
	for _, session := range live {
		running = append(running, runningAgent{agent: byID[session.AgentID], live: session.Live})
	}
	return running
}

// rows returns the rows of a standup: the agents that run now, then the
// launches that wait for their session, then, on request, the other sessions
// that changed at or after since. With no list from the TUI, those other
// sessions are all that the files can tell.
func (source standupSource) rows(withRecent bool, since time.Time) []records.Row {
	recent := records.ListQuery{Since: since}
	if source.tui != agentfeed.Running {
		return source.sessions.List(recent)
	}

	rows := append(source.agentRows(), source.launchRows()...)
	if withRecent {
		rows = appendUnlisted(rows, source.sessions.List(recent))
	}
	return rows[:min(len(rows), records.MaxRows)]
}

func (source standupSource) agentRows() []records.Row {
	recorded := map[string]records.Row{}
	for _, row := range source.sessions.List(records.ListQuery{LiveOnly: true}) {
		recorded[row.Live.AgentID] = row
	}

	rows := make([]records.Row, 0, len(source.running))
	for _, running := range source.running {
		row, hasRecord := recorded[running.live.AgentID]
		if !hasRecord {
			row = source.unrecordedRow(running)
		}
		rows = append(rows, row)
	}
	return rows
}

// unrecordedRow is the row of an agent that no record describes: its harness
// keeps no records, or its session sent no event yet.
func (source standupSource) unrecordedRow(running runningAgent) records.Row {
	agent := running.agent
	row := source.rowAtDir(records.Record{
		Harness:   harness.Kind(agent.Provider),
		SessionID: agent.SessionID,
		Dir:       agent.Dir,
		Place:     placeOfAgent(agent),
		Title:     agent.Title,
	})
	row.Live = &running.live
	return row
}

func (source standupSource) launchRows() []records.Row {
	rows := make([]records.Row, 0, len(source.launches))
	for _, launch := range source.launches {
		rows = append(rows, source.rowAtDir(records.Record{
			Harness:   launch.Harness,
			Dir:       launch.Dir,
			Place:     launch.Place,
			Name:      launch.Name,
			Purpose:   launch.Purpose,
			Task:      launch.Task,
			UpdatedAt: launch.Launch.At,
		}))
	}
	return rows
}

// rowAtDir returns the row of facts that are in no record file. No session
// handle leads to them, so the handle is the directory.
func (source standupSource) rowAtDir(facts records.Record) records.Row {
	row := source.sessions.Row(facts)
	row.Handle = facts.Dir
	return row
}

// placeOfAgent returns the place that the TUI gives to a record in the
// directory of agent.
func placeOfAgent(agent agents.Agent) records.Place {
	switch {
	case agent.Kind == agents.KindWorkspace:
		return records.Place{
			Kind:             records.PlaceWorkspace,
			Repos:            agent.Members,
			Branch:           agent.Branch,
			Workspace:        agent.Workspace,
			WorkspaceSession: agent.SessionName,
		}
	case agent.Kind == agents.KindWorktree && agent.Repo != "":
		return records.Place{Kind: records.PlaceWorktree, Repos: []string{agent.Repo}, Branch: agent.Branch}
	}
	return records.Place{Kind: records.PlaceOther, Branch: agent.Branch}
}

// appendUnlisted adds to rows the rows of more that it does not hold yet.
func appendUnlisted(rows, more []records.Row) []records.Row {
	listed := make(map[string]bool, len(rows))
	for _, row := range rows {
		listed[row.Handle] = true
	}

	for _, row := range more {
		if !listed[row.Handle] {
			rows = append(rows, row)
		}
	}
	return rows
}

func (source standupSource) counts() standupCounts {
	var counts standupCounts
	for _, running := range source.running {
		switch running.agent.Group {
		case agents.GroupNeedsYou:
			counts.NeedsYou++
		case agents.GroupWorking:
			counts.Working++
		case agents.GroupDone:
			counts.Done++
		case agents.GroupIdle:
			counts.Idle++
		}
	}
	return counts
}
