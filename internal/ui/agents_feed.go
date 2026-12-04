package ui

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/guilhermehto/cogitator/internal/agentfeed"
	"github.com/guilhermehto/cogitator/internal/agents"
	"github.com/guilhermehto/cogitator/internal/harness"
	"github.com/guilhermehto/cogitator/internal/mux"
	"github.com/guilhermehto/cogitator/internal/pathnorm"
	"github.com/guilhermehto/cogitator/internal/settings"
	"github.com/guilhermehto/cogitator/internal/state"
)

const feedActionQueueSize = 16

// feedActionMsg carries a focus/seen/jump request received over the feed
// socket.
type feedActionMsg agentfeed.Action

// panesMsg carries the latest tmux pane listing; ok is false when it failed.
type panesMsg struct {
	panes []mux.Pane
	ok    bool
}

// feedOpsBuilder returns the write operations of a feed. They read the
// sessions that run now from holder and send their actions to actions.
type feedOpsBuilder func(holder *agentfeed.Holder, actions chan<- agentfeed.Action) agentfeed.Ops

// startAgentFeed binds the feed socket. A nil buildOps gives a feed with the
// read operations only. A bind failure is non-fatal: the TUI runs without the
// feed and holder is nil.
func startAgentFeed(ctx context.Context, sockPath string, buildOps feedOpsBuilder, logger *slog.Logger) (holder *agentfeed.Holder, actions <-chan agentfeed.Action, cleanup func()) {
	queue := make(chan agentfeed.Action, feedActionQueueSize)
	feedHolder := &agentfeed.Holder{}

	var ops agentfeed.Ops
	if buildOps != nil {
		ops = buildOps(feedHolder, queue)
	}

	stop, err := agentfeed.ServeWith(ctx, sockPath, feedHolder, queue, ops, logger)
	if err != nil {
		logger.Warn("agent feed unavailable; pick/next/status will not work", "err", err)

		return nil, nil, func() {}
	}

	return feedHolder, queue, stop
}

// attachFeed wires the model to a running feed. listPanes is the backend seam
// for the pane refresh the agent projection joins against.
func (m *model) attachFeed(holder *agentfeed.Holder, actions <-chan agentfeed.Action, listPanes func() ([]mux.Pane, error)) {
	m.feed = holder
	m.feedActions = actions
	m.listPanes = listPanes
	m.panesLoading = true
}

func waitFeedAction(ch <-chan agentfeed.Action) tea.Cmd {
	if ch == nil {
		return nil
	}

	return func() tea.Msg {
		action, ok := <-ch
		if !ok {
			return nil
		}

		return feedActionMsg(action)
	}
}

func listPanesCmd(listPanes func() ([]mux.Pane, error)) tea.Cmd {
	if listPanes == nil {
		return nil
	}

	return func() tea.Msg {
		panes, err := listPanes()
		if err != nil {
			return panesMsg{}
		}

		return panesMsg{panes: panes, ok: true}
	}
}

// requestPanes starts a pane refresh, coalescing with one already in flight
// the same way rowsBuilding/wsBuilding do.
func (m *model) requestPanes() tea.Cmd {
	if m.listPanes == nil {
		return nil
	}

	if m.panesLoading {
		m.panesDirty = true

		return nil
	}

	m.panesLoading = true

	return listPanesCmd(m.listPanes)
}

func (m *model) applyPanes(msg panesMsg) tea.Cmd {
	m.panesLoading = false
	if msg.ok {
		m.panes = msg.panes
		m.refreshAgents()
	}

	if !m.panesDirty {
		return nil
	}

	m.panesDirty = false

	return m.requestPanes()
}

// refreshAgents recomputes the unified agent list and publishes it to the
// feed. It is pure and cheap, so it runs inline whenever an input changes.
func (m *model) refreshAgents() {
	if m.feed == nil {
		return
	}

	var live []state.SessionView
	for _, sv := range m.snap.Sessions {
		if !shouldHideSubagent(sv) && sv.ParentID == "" {
			live = append(live, sv)
		}
	}

	m.agents = agents.Build(agents.Input{
		Rows:          m.workspaceRows,
		Workspaces:    m.wsStatuses,
		Live:          live,
		Panes:         m.panes,
		WorkspaceRoot: m.workspaceRoot,
		Now:           time.Now(),
		RecentWindow:  m.cfg.RecentWindow,
		Dismissed:     m.dismissedAgents,
		Previous:      m.agents,
		Overseer:      m.overseer,
	})
	m.feed.Set(m.agents)
}

func (m model) agentByID(id string) (agents.Agent, bool) {
	for _, a := range m.agents {
		if a.ID == id {
			return a, true
		}
	}

	return agents.Agent{}, false
}

func (m *model) handleFeedAction(action agentfeed.Action) tea.Cmd {
	if action.Kind == agentfeed.ActionJump {
		return m.resumeSession(action)
	}

	agent, ok := m.agentByID(action.AgentID)
	if !ok {
		return nil
	}

	switch action.Kind {
	case agentfeed.ActionSeen:
		m.markAgentSeen(agent)

		return nil
	case agentfeed.ActionFocus:
		return m.focusAgent(agent, action.Client)
	default:
		return nil
	}
}

func (m model) markAgentSeen(agent agents.Agent) {
	if m.viewMarker == nil || agent.SessionID == "" {
		return
	}

	provider := fallbackProvider(agent.Provider, agent.Harness)
	m.viewMarker.MarkViewed(harness.Kind(provider), "", agent.SessionID)
}

func (m *model) focusAgent(agent agents.Agent, client string) tea.Cmd {
	if focusesPane(agent) {
		m.recordSessionSwitch(agent.ID)

		return focusPaneCmd(m.mux, agent, client)
	}

	target, ok := m.managedLaunchTarget(agent)
	if !ok {
		m.tmuxHint = "focus: agent is no longer tracked"

		return nil
	}

	m.recordSessionSwitch(target.dir)

	start := launchForClientCmd(m.mux, target, m.harnOp, m.launchMode, resolvedDefaultHarness(m.harnOp), client)
	if agent.Role == agents.RoleOverseer {
		return inNewFolderCmd(target.dir, client, start)
	}

	return start
}

// inNewFolderCmd creates dir before start launches in it. The overseer folder
// is no worktree, so nothing else makes it.
func inNewFolderCmd(dir, client string, start tea.Cmd) tea.Cmd {
	return func() tea.Msg {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return launchResultMsg{dir: dir, client: client, err: err}
		}

		return start()
	}
}

// focusesPane reports whether focusing a selects its own pane rather than
// launching its directory: strays have no launch target, and a sibling shares
// its directory's window with other sessions.
func focusesPane(a agents.Agent) bool {
	return a.Kind == agents.KindStray || (a.Sibling() && a.PaneID != "")
}

func (m model) managedLaunchTarget(agent agents.Agent) (launchTarget, bool) {
	if agent.Role == agents.RoleOverseer {
		return overseerLaunchTarget(m.overseer, agent), true
	}

	for _, place := range m.placeLaunchTargets() {
		if sameDir(place.dir, agent.Dir) {
			return place, true
		}
	}

	return launchTarget{}, false
}

// placeLaunchTargets lists the launch target of each managed place: the
// worktree rows, then the workspace sessions.
func (m model) placeLaunchTargets() []launchTarget {
	places := make([]launchTarget, 0, len(m.workspaceRows))
	for _, row := range m.workspaceRows {
		places = append(places, rowLaunchTarget(row))
	}

	for _, ws := range m.wsStatuses {
		for _, sess := range ws.Sessions {
			places = append(places, wsSessionLaunchTarget(ws.Workspace.Name, sess))
		}
	}

	return places
}

// enclosingPlaceTarget returns the launch target of the deepest managed place
// that is canonicalDir or one of its parents.
func (m model) enclosingPlaceTarget(canonicalDir string) (launchTarget, bool) {
	var deepest launchTarget
	deepestDir := ""

	for _, place := range m.placeLaunchTargets() {
		if place.dir == "" {
			continue
		}

		placeDir := canonicalOrGiven(place.dir)
		if dirHolds(placeDir, canonicalDir) && len(placeDir) > len(deepestDir) {
			deepest, deepestDir = place, placeDir
		}
	}

	return deepest, deepestDir != ""
}

// resumeSession launches the stopped session of a jump action through the
// launch path of a key press, and sends what the launch did to the reply of
// the action. The send is in the command, so Update never waits for it.
func (m *model) resumeSession(action agentfeed.Action) tea.Cmd {
	target := m.sessionLaunchTarget(action.Target)
	m.recordSessionSwitch(target.dir)

	// The harness of the session is authoritative, so no default harness
	// applies.
	launchSession := launchForClient(m.mux, target, m.harnOp, m.launchMode, "", action.Client)

	return func() tea.Msg {
		launched := launchSession()
		if action.Reply != nil {
			action.Reply <- agentfeed.ActionResult{Launched: launched.launched, Err: launched.err}
		}

		return launched
	}
}

// sessionLaunchTarget resumes session with its own harness and session ID. A
// session below a managed place resumes from that place, in the window that
// the place has, instead of a second window for the subdirectory. The target
// then names the directory of the session, for a harness that needs it.
func (m model) sessionLaunchTarget(session agentfeed.Target) launchTarget {
	target, managed := m.enclosingPlaceTarget(session.Dir)
	if !managed {
		target = launchTarget{dir: session.Dir, name: session.Name}
	} else if !sameDir(target.dir, session.Dir) {
		target.sessionDir = session.Dir
	}

	target.harness = session.Harness
	target.harnessAuthoritative = true
	target.resumeToken = session.SessionID
	target.provider = session.Harness
	target.sessionID = session.SessionID

	return target
}

// overseerTools are the built-in tools of the overseer session; none of them
// is an edit tool. The launch option holds on a machine with managed
// permission rules, where Claude Code ignores the deny list of the overseer
// folder.
const overseerTools = "Bash Read Glob Grep Skill"

// overseerLaunchTarget starts the overseer in its folder, or resumes the
// session the roster last saw there. Its harness is fixed, so a configured
// default harness never replaces it.
func overseerLaunchTarget(overseer agents.Overseer, agent agents.Agent) launchTarget {
	return launchTarget{
		dir:                  agent.Dir,
		name:                 overseerName,
		harness:              overseer.Harness,
		harnessAuthoritative: true,
		resumeToken:          overseer.ResumeSessionID,
		tools:                overseerTools,
		provider:             fallbackProvider(agent.Provider, agent.Harness),
		sessionID:            agent.SessionID,
	}
}

// overseerIn describes the overseer session of dir. It resumes the session
// the roster holds for dir when the overseer's own harness ran it.
func overseerIn(dir string, roster map[string]settings.RosterEntry) agents.Overseer {
	overseer := agents.Overseer{Dir: dir, Harness: string(harness.KindClaudeCode)}

	entry, ok := roster[agents.OverseerID(dir)]
	if ok && fallbackProvider(entry.Provider, entry.Harness) == overseer.Harness {
		overseer.ResumeSessionID = entry.SessionID
	}

	return overseer
}

// loadOverseer reads the overseer folder and its roster entry. It runs off
// the UI goroutine.
func loadOverseer() agents.Overseer {
	dir, err := settings.OverseerDir()
	if err != nil {
		return agents.Overseer{}
	}

	// A roster that does not load costs only the resume: the overseer starts
	// a new session.
	roster, _ := settings.Load()

	return overseerIn(dir, roster)
}

func sameDir(dir, canonicalDir string) bool {
	return dir != "" && canonicalOrGiven(dir) == canonicalDir
}

// canonicalOrGiven returns the canonical form of dir, or dir as it is when it
// has none.
func canonicalOrGiven(dir string) string {
	canonical, err := pathnorm.Canonical(dir)
	if err != nil {
		return dir
	}

	return canonical
}

// dirHolds reports whether canonicalDir is dir or a directory below it.
func dirHolds(dir, canonicalDir string) bool {
	return canonicalDir == dir || strings.HasPrefix(canonicalDir, dir+string(filepath.Separator))
}

// focusPaneCmd selects the agent's own pane.
func focusPaneCmd(ops mux.Backend, agent agents.Agent, client string) tea.Cmd {
	return func() tea.Msg {
		res := launchResultMsg{
			dir:       agent.Dir,
			client:    client,
			provider:  fallbackProvider(agent.Provider, agent.Harness),
			sessionID: agent.SessionID,
		}
		if ops == nil || !ops.Available() {
			res.err = mux.ErrNotAvailable

			return res
		}

		res.err = ops.SelectPane(agent.PaneID, client)

		return res
	}
}

func displayMessageCmd(ops mux.Backend, client, text string) tea.Cmd {
	if ops == nil {
		return nil
	}

	return func() tea.Msg {
		_ = ops.Message(client, text)

		return nil
	}
}
