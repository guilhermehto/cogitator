// Package agents projects the Repos rows, workspace statuses, live sessions
// and tmux panes into one attention-ordered list of agents. It consumes the
// outputs of settings.Merge and workspace.MergeStatus rather than re-joining
// the snapshot, and must not import bubbletea or internal/ui.
package agents

import (
	"cmp"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/guilhermehto/cogitator/internal/harness"
	"github.com/guilhermehto/cogitator/internal/mux"
	"github.com/guilhermehto/cogitator/internal/pathnorm"
	"github.com/guilhermehto/cogitator/internal/settings"
	"github.com/guilhermehto/cogitator/internal/state"
	"github.com/guilhermehto/cogitator/internal/workspace"
)

type Kind string

const (
	KindWorktree  Kind = "worktree"
	KindWorkspace Kind = "workspace"
	KindStray     Kind = "stray"
)

// RoleOverseer marks the one pinned agent that oversees the others.
const RoleOverseer = "overseer"

// Group buckets agents by urgency; lower values sort first.
type Group int

const (
	GroupNeedsYou Group = iota
	GroupDone
	GroupWorking
	GroupIdle
	GroupStopped
)

// Agent is one session the user may want to look at or jump to. ID identifies
// the agent everywhere: the canonical session directory, suffixed with the
// session id when several live sessions share that directory.
type Agent struct {
	ID   string
	Dir  string
	Kind Kind
	// Role is RoleOverseer for the overseer agent and empty for every other.
	Role string

	Repo   string
	Branch string

	Workspace   string
	SessionName string
	// Members are the repo roots a workspace session checks out, in order.
	Members []string

	Harness   string
	Provider  string
	SessionID string
	Title     string
	// Tab tells the agent apart from its neighbours: the name the user gave
	// its tab, else, for siblings, the session title or the tab number.
	Tab string

	State        settings.RowState
	Attention    state.Attention
	LastActivity time.Time
	// OrderedAt places the agent in oldest-first lists. It is LastActivity,
	// but a working agent keeps the value it had before it started to work:
	// its activity moves with every tool call, so it moves only when it stops.
	OrderedAt time.Time
	Group     Group

	WindowID     string
	PaneID       string
	MuxSessionID string
	// SessionOwned is true when the agent's tmux session holds no other
	// @cog_dir window, so a client sitting in that session counts as being at
	// this agent even when its active window is a sibling.
	SessionOwned bool
}

// Sibling reports whether a shares its directory with other live sessions, so
// only its own pane, not the directory's window, leads to it.
func (a Agent) Sibling() bool { return a.ID != a.Dir }

type Input struct {
	Rows          []settings.Row
	Workspaces    []workspace.WorkspaceStatus
	Live          []state.SessionView
	Panes         []mux.Pane
	WorkspaceRoot string
	Now           time.Time
	RecentWindow  time.Duration
	// Dismissed maps agent ID to when the user dismissed it. A dismissed agent
	// stays hidden until it has activity after that time or a window opened
	// since.
	Dismissed map[string]Dismissal
	// Previous is the list the last Build returned. Working agents keep their
	// OrderedAt from it.
	Previous []Agent
	// Overseer is the pinned overseer session. Build lists it whenever its
	// Dir is set.
	Overseer Overseer
}

// Overseer describes the pinned overseer session: the folder it runs in, the
// harness that runs it, and the session a launch resumes.
type Overseer struct {
	Dir             string
	Harness         string
	ResumeSessionID string
}

// OverseerID is the ID of the overseer agent whose folder is dir.
func OverseerID(dir string) string {
	return canonical(dir)
}

// Dismissal records when the user dismissed an agent and the windows listed
// then. An agent that lost its own window can still join one of those, such
// as another tab in its directory, without running again; only a window
// opened since counts as it running again.
type Dismissal struct {
	At      time.Time
	Windows map[string]bool
}

// NewDismissal dismisses an agent at at, while panes are listed.
func NewDismissal(at time.Time, panes []mux.Pane) Dismissal {
	windows := make(map[string]bool, len(panes))
	for _, p := range panes {
		windows[p.WindowID] = true
	}

	return Dismissal{At: at, Windows: windows}
}

// Build returns every agent worth surfacing, ordered by urgency.
func Build(in Input) []Agent {
	panes := indexPanes(in.Panes)
	managed := managedDirs(in)
	live, elsewhere := liveByDir(in.Live, panes, managed)
	out := managedAgents(in, panes, live, elsewhere)
	if in.Overseer.Dir != "" {
		out = append(out, overseerAgent(in.Overseer, panes, live))
	}

	for _, base := range strayAgents(in, live, managed) {
		for _, a := range panes.sessionAgents(base, live[base.Dir], panes.byCwd[base.Dir]) {
			if a.WindowID == "" {
				continue
			}
			a.Group = groupOf(a)
			out = append(out, a)
		}
	}

	holdWorkingOrder(out, in.Previous)
	sortAgents(out)
	return out
}

// AgentAt returns the agent the tmux client is looking at: the agent on that
// window, else the session-owned agent of that tmux session.
func AgentAt(list []Agent, windowID, sessionID string) (string, bool) {
	if windowID != "" {
		for _, a := range list {
			if a.WindowID == windowID {
				return a.ID, true
			}
		}
	}
	if sessionID == "" {
		return "", false
	}
	for _, a := range list {
		if a.SessionOwned && a.MuxSessionID == sessionID {
			return a.ID, true
		}
	}
	return "", false
}

// Next returns the first agent needing attention after currentID, wrapping
// around the list. It never returns currentID itself.
func Next(list []Agent, currentID string) (Agent, bool) {
	current := indexOf(list, currentID)
	if current < 0 || !actionable(list[current]) {
		for _, a := range list {
			if actionable(a) {
				return a, true
			}
		}
		return Agent{}, false
	}

	for offset := 1; offset < len(list); offset++ {
		candidate := list[(current+offset)%len(list)]
		if actionable(candidate) {
			return candidate, true
		}
	}
	return Agent{}, false
}

type GroupCounts struct {
	ByGroup  map[Group]int
	NeedsYou map[state.Attention]int
}

func Counts(list []Agent) GroupCounts {
	counts := GroupCounts{
		ByGroup:  map[Group]int{},
		NeedsYou: map[state.Attention]int{},
	}
	for _, a := range list {
		counts.ByGroup[a.Group]++
		if a.Group == GroupNeedsYou {
			counts.NeedsYou[a.Attention]++
		}
	}
	return counts
}

func actionable(a Agent) bool {
	return a.Group == GroupNeedsYou || a.Group == GroupDone
}

func indexOf(list []Agent, id string) int {
	if id == "" {
		return -1
	}
	for i, a := range list {
		if a.ID == id {
			return i
		}
	}
	return -1
}

// managedDirs holds the canonical directory of every Repos row and workspace
// session, and the overseer folder.
func managedDirs(in Input) map[string]bool {
	dirs := map[string]bool{}
	if in.Overseer.Dir != "" {
		dirs[OverseerID(in.Overseer.Dir)] = true
	}

	for _, row := range in.Rows {
		dirs[canonical(row.Worktree)] = true
	}

	for _, ws := range in.Workspaces {
		for _, sess := range ws.Sessions {
			if sess.Session.Dir != "" {
				dirs[canonical(sess.Session.Dir)] = true
			}
		}
	}
	return dirs
}

func managedAgents(in Input, panes paneIndex, live map[string][]state.SessionView, elsewhere map[string]bool) []Agent {
	var agents []Agent
	admit := func(base Agent) {
		views := live[base.Dir]
		if len(views) == 0 && elsewhere[base.SessionID] {
			return
		}
		// Merge describes a row by its newest session in any multiplexer, but
		// only in the row's own directory. When that session runs elsewhere,
		// or the lone session here runs under the row's directory, the row
		// stands for the session here.
		if len(views) == 1 && (elsewhere[base.SessionID] || canonical(views[0].Directory) != base.Dir) {
			base = sessionAgent(base, views[0])
		}
		for _, a := range panes.sessionAgents(base, views, panes.byCogDir[base.Dir]) {
			stopUnlessInFlight(&a, live)
			if keep(&a, in) {
				agents = append(agents, a)
			}
		}
	}

	for _, row := range in.Rows {
		dir := canonical(row.Worktree)
		if row.SessionID == "" && row.LastActivity.IsZero() {
			continue
		}
		admit(Agent{
			ID:           dir,
			Dir:          dir,
			Kind:         KindWorktree,
			Repo:         row.Repo,
			Branch:       row.Branch,
			Harness:      row.Harness,
			Provider:     row.Provider,
			SessionID:    row.SessionID,
			Title:        row.Title,
			State:        row.State,
			Attention:    row.Attention,
			LastActivity: row.LastActivity,
		})
	}

	for _, ws := range in.Workspaces {
		for _, sess := range ws.Sessions {
			if sess.Session.Dir == "" {
				continue
			}
			dir := canonical(sess.Session.Dir)
			admit(Agent{
				ID:           dir,
				Dir:          dir,
				Kind:         KindWorkspace,
				Branch:       sess.Session.Branch,
				Workspace:    ws.Workspace.Name,
				SessionName:  sess.Session.Name,
				Members:      memberRepos(sess.Session),
				Harness:      sess.Session.Harness,
				Provider:     sess.Provider,
				SessionID:    sess.SessionID,
				Title:        sess.Title,
				State:        sess.State,
				Attention:    sess.Attention,
				LastActivity: sess.LastActivity,
			})
		}
	}
	return agents
}

// overseerAgent is the agent of the overseer folder. It exists with or
// without a session and skips keep, so it neither ages out nor can be
// dismissed. Sessions that share the folder make one agent, the newest.
func overseerAgent(overseer Overseer, panes paneIndex, live map[string][]state.SessionView) Agent {
	dir := OverseerID(overseer.Dir)
	a := Agent{
		ID:        dir,
		Dir:       dir,
		Kind:      KindWorktree,
		Role:      RoleOverseer,
		Harness:   overseer.Harness,
		SessionID: overseer.ResumeSessionID,
		State:     settings.StateStopped,
	}

	onReportedPane := false
	if sessions := live[dir]; len(sessions) > 0 {
		newest := newestSession(sessions)
		a = sessionAgent(a, newest)
		onReportedPane = panes.joinReported(&a, newest.PaneID)
	}
	if !onReportedPane {
		panes.attach(&a, panes.byCogDir[dir])
	}

	a.Group = groupOf(a)
	return a
}

func memberRepos(sess workspace.Session) []string {
	repos := make([]string, 0, len(sess.Members))
	for _, m := range sess.Members {
		repos = append(repos, m.RepoPath)
	}
	return repos
}

// liveByDir groups the live sessions of this multiplexer by canonical
// directory, oldest first so sessions sharing a directory keep a stable order.
// A session whose hook reported a pane this multiplexer does not list runs in
// another multiplexer, or its pane closed; it is left out, and elsewhere holds
// its id. A session on a listed pane joins the managed directory it runs
// under, as a fork opened where its parent had cd'd to does; the others are
// placed by the panes of their own directory, so they keep it.
func liveByDir(views []state.SessionView, panes paneIndex, managed map[string]bool) (dirs map[string][]state.SessionView, elsewhere map[string]bool) {
	dirs = map[string][]state.SessionView{}
	elsewhere = map[string]bool{}
	for _, sv := range views {
		if sv.Source != state.SourceLive || sv.Directory == "" {
			continue
		}

		_, listed := panes.byID[sv.PaneID]
		reported := sv.PaneID != ""
		if reported && !listed {
			elsewhere[sv.SessionID] = true
			continue
		}

		dir := canonical(sv.Directory)
		if reported {
			dir = managedDirHolding(dir, managed)
		}
		dirs[dir] = append(dirs[dir], sv)
	}

	for _, list := range dirs {
		sort.Slice(list, func(i, j int) bool {
			if !list[i].Created.Equal(list[j].Created) {
				return list[i].Created.Before(list[j].Created)
			}
			return list[i].SessionID < list[j].SessionID
		})
	}
	return dirs, elsewhere
}

// managedDirHolding returns the deepest managed directory at or above dir, or
// dir when none holds it.
func managedDirHolding(dir string, managed map[string]bool) string {
	holder := ""
	for m := range managed {
		if len(m) > len(holder) && settings.PathUnderRoot(m, dir) {
			holder = m
		}
	}
	return cmp.Or(holder, dir)
}

// stopUnlessInFlight stops a "running" agent that has neither a live session
// nor a tmux window: merge reports running for recent-history views too.
// Agents blocked on the user keep their badge until seen, as the Repos and
// Workspaces tabs show them; a finished agent with nothing left running is
// over, so it stops and ages out like any other.
func stopUnlessInFlight(a *Agent, live map[string][]state.SessionView) {
	if a.State != settings.StateRunning || len(live[a.Dir]) > 0 || a.WindowID != "" || blockedOnUser(a.Attention) {
		return
	}
	a.State = settings.StateStopped
}

func blockedOnUser(attn state.Attention) bool {
	switch attn {
	case state.AttnPermissionPending, state.AttnQuestionPending, state.AttnErrored:
		return true
	}

	return false
}

func dismissed(a Agent, in Input) bool {
	d, ok := in.Dismissed[a.ID]
	if !ok || a.LastActivity.After(d.At) {
		return false
	}

	return a.WindowID == "" || d.Windows[a.WindowID]
}

// strayAgents returns one agent per directory with live sessions that no
// Repos row or workspace session manages, carrying its newest session.
func strayAgents(in Input, live map[string][]state.SessionView, managedDirs map[string]bool) []Agent {
	root := ""
	if in.WorkspaceRoot != "" {
		root = canonical(in.WorkspaceRoot)
	}

	var out []Agent
	for dir, views := range live {
		if managedDirs[dir] || settings.PathUnderRoot(root, dir) {
			continue
		}

		out = append(out, sessionAgent(Agent{ID: dir, Dir: dir, Kind: KindStray}, newestSession(views)))
	}
	return out
}

// newestSession returns the session of views with the latest activity.
func newestSession(views []state.SessionView) state.SessionView {
	newest := views[0]
	for _, sv := range views[1:] {
		if sv.LastActivity.After(newest.LastActivity) {
			newest = sv
		}
	}
	return newest
}

// sessionAgent is base carrying sv's own identity and status.
func sessionAgent(base Agent, sv state.SessionView) Agent {
	a := base
	a.Harness = harnessOf(sv)
	a.Provider = string(sv.Provider)
	a.SessionID = sv.SessionID
	a.Title = sv.Title
	a.State = settings.StateRunning
	a.Attention = sv.Attention
	a.LastActivity = sv.LastActivity
	return a
}

func harnessOf(sv state.SessionView) string {
	if sv.Provider == "" {
		return "opencode"
	}
	return string(sv.Provider)
}

// keep assigns the agent's group and reports whether it should be surfaced.
func keep(a *Agent, in Input) bool {
	if dismissed(*a, in) {
		return false
	}

	switch a.State {
	case settings.StateRunning, settings.StateUnknown:
	case settings.StateStopped:
		if in.Now.Sub(a.LastActivity) > in.RecentWindow {
			return false
		}
	default:
		return false
	}
	a.Group = groupOf(*a)
	return true
}

func groupOf(a Agent) Group {
	if a.State == settings.StateStopped {
		return GroupStopped
	}
	if a.State != settings.StateRunning {
		return GroupIdle
	}
	switch a.Attention {
	case state.AttnPermissionPending, state.AttnQuestionPending, state.AttnErrored:
		return GroupNeedsYou
	case state.AttnFinished:
		return GroupDone
	case state.AttnActive:
		return GroupWorking
	default:
		return GroupIdle
	}
}

func sortAgents(list []Agent) {
	sort.SliceStable(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if a.Group != b.Group {
			return a.Group < b.Group
		}
		if a.Group == GroupNeedsYou && a.Attention.Rank() != b.Attention.Rank() {
			return a.Attention.Rank() < b.Attention.Rank()
		}
		if !a.OrderedAt.Equal(b.OrderedAt) {
			return a.OrderedAt.Before(b.OrderedAt)
		}
		return a.ID < b.ID
	})
}

// holdWorkingOrder sets each agent's OrderedAt. A working agent keeps the
// OrderedAt it had in previous, so it does not change place while it works.
func holdWorkingOrder(list, previous []Agent) {
	held := make(map[string]time.Time, len(previous))
	for _, a := range previous {
		held[a.ID] = a.OrderedAt
	}

	for i := range list {
		a := &list[i]
		a.OrderedAt = a.LastActivity
		if at := held[a.ID]; a.Group == GroupWorking && !at.IsZero() {
			a.OrderedAt = at
		}
	}
}

type paneIndex struct {
	byID     map[string]mux.Pane
	byCogDir map[string][]mux.Pane
	byCwd    map[string][]mux.Pane
	// taggedWindows maps tmux session id to the set of its @cog_dir windows.
	taggedWindows map[string]map[string]bool
}

func indexPanes(panes []mux.Pane) paneIndex {
	ix := paneIndex{
		byID:          map[string]mux.Pane{},
		byCogDir:      map[string][]mux.Pane{},
		byCwd:         map[string][]mux.Pane{},
		taggedWindows: map[string]map[string]bool{},
	}
	for _, p := range panes {
		ix.byID[p.PaneID] = p
		if p.CogDir != "" {
			dir := canonical(p.CogDir)
			ix.byCogDir[dir] = append(ix.byCogDir[dir], p)
			if ix.taggedWindows[p.SessionID] == nil {
				ix.taggedWindows[p.SessionID] = map[string]bool{}
			}
			ix.taggedWindows[p.SessionID][p.WindowID] = true
		}
		if p.Cwd != "" {
			cwd := canonical(p.Cwd)
			ix.byCwd[cwd] = append(ix.byCwd[cwd], p)
		}
	}
	return ix
}

// sessionAgents returns base joined onto the pane its session's hook
// reported, else the best of candidates; when several live sessions share
// its directory, one agent per tab. Each session takes its reported pane,
// else the best candidate no other session holds yet, so every pane stays
// reachable even before a hook lands. A pane runs one agent, so a session
// left without a free pane runs outside this multiplexer and is dropped. The
// reported pane wins because a pane's cwd is its shell's, which need not be
// where the agent runs.
func (ix paneIndex) sessionAgents(base Agent, views []state.SessionView, candidates []mux.Pane) []Agent {
	if len(views) < 2 {
		if len(views) == 0 || !ix.joinReported(&base, views[0].PaneID) {
			ix.attach(&base, candidates)
		}
		return []Agent{base}
	}

	out := make([]Agent, len(views))
	taken := map[string]bool{}
	for i, sv := range views {
		out[i] = sessionAgent(base, sv)
		if ix.joinReported(&out[i], sv.PaneID) {
			taken[sv.PaneID] = true
		}
	}

	var placed []Agent
	for _, a := range out {
		if a.PaneID == "" && !ix.attach(&a, untaken(candidates, taken)) {
			continue
		}
		taken[a.PaneID] = true
		placed = append(placed, a)
	}

	leads := leadPerTab(placed)
	if len(leads) < 2 {
		return leads
	}
	for i := range leads {
		leads[i].ID = base.Dir + "#" + leads[i].SessionID
		leads[i].Tab = cmp.Or(leads[i].Tab, leads[i].Title, ix.tabNumber(leads[i].PaneID))
	}
	return leads
}

// leadPerTab keeps one agent per tab, as a tab mostly runs one agent at a
// time: a fork works beside the parent it left idle. The lead is a session
// that needs the user, else one that works, else the most recently active.
// A done session that does not lead stays hidden once the lead is seen.
func leadPerTab(placed []Agent) []Agent {
	var leads []Agent
	leadAt := map[string]int{}
	for _, a := range placed {
		i, seen := leadAt[a.WindowID]
		if !seen {
			leadAt[a.WindowID] = len(leads)
			leads = append(leads, a)
			continue
		}
		if leadsTab(a, leads[i]) {
			leads[i] = a
		}
	}
	return leads
}

func leadsTab(a, b Agent) bool {
	if tabRank(a) != tabRank(b) {
		return tabRank(a) < tabRank(b)
	}
	return a.LastActivity.After(b.LastActivity)
}

func tabRank(a Agent) int {
	switch groupOf(a) {
	case GroupNeedsYou:
		return 0
	case GroupWorking:
		return 1
	default:
		return 2
	}
}

// joinReported joins a onto the pane a hook reported, if it still exists.
func (ix paneIndex) joinReported(a *Agent, paneID string) bool {
	p, ok := ix.byID[paneID]
	if !ok || paneID == "" {
		return false
	}
	ix.join(a, p)
	return true
}

// tabNumber names the tab holding paneID the way the multiplexer's tab bar
// numbers it, or "" when the agent has no pane.
func (ix paneIndex) tabNumber(paneID string) string {
	p, ok := ix.byID[paneID]
	if !ok {
		return ""
	}
	return "tab " + strconv.Itoa(p.TabNumber)
}

func untaken(candidates []mux.Pane, taken map[string]bool) []mux.Pane {
	var free []mux.Pane
	for _, p := range candidates {
		if !taken[p.PaneID] {
			free = append(free, p)
		}
	}
	return free
}

// attach joins the best of candidates onto a and reports whether one existed.
func (ix paneIndex) attach(a *Agent, candidates []mux.Pane) bool {
	p, ok := pickPane(candidates, a.Harness)
	if !ok {
		return false
	}
	ix.join(a, p)
	return true
}

func (ix paneIndex) join(a *Agent, p mux.Pane) {
	a.WindowID = p.WindowID
	a.PaneID = p.PaneID
	a.MuxSessionID = p.SessionID
	a.SessionOwned = ix.ownsSession(p)
	if !launchedTabName(*a, p.TabName) {
		a.Tab = p.TabName
	}
}

// launchedTabName reports whether name is the one cogitator gives a tab it
// opens for a, which the row already shows as repo and branch, workspace and
// session, or directory.
func launchedTabName(a Agent, name string) bool {
	switch name {
	case filepath.Base(a.Dir), filepath.Base(a.Repo) + "/" + a.Branch, a.Workspace + "/" + a.SessionName:
		return true
	}
	return false
}

func (ix paneIndex) ownsSession(p mux.Pane) bool {
	for windowID := range ix.taggedWindows[p.SessionID] {
		if windowID != p.WindowID {
			return false
		}
	}
	return true
}

// pickPane prefers a pane running the harness, then the lowest pane id.
func pickPane(candidates []mux.Pane, harnessName string) (mux.Pane, bool) {
	names := harnessNames(harnessName)

	var best mux.Pane
	found := false
	for _, p := range candidates {
		if !found || betterPane(p, best, names) {
			best, found = p, true
		}
	}
	return best, found
}

func betterPane(p, best mux.Pane, names []string) bool {
	pRuns, bestRuns := CommandRunsHarness(p.Command, names), CommandRunsHarness(best.Command, names)
	if pRuns != bestRuns {
		return pRuns
	}
	return paneNumber(p.PaneID) < paneNumber(best.PaneID)
}

// CommandRunsHarness reports whether the command line of a pane runs a
// program that names holds. An argument can hold the name of a harness inside
// a path (`codex resume <id> -C /home/u/company/app` holds "omp"), so a match
// on any part of the line is wrong.
func CommandRunsHarness(command string, names []string) bool {
	words := strings.Fields(strings.ToLower(command))
	for i, word := range words {
		if canNameProgram(words, i) && slices.Contains(names, filepath.Base(word)) {
			return true
		}
	}
	return false
}

// canNameProgram reports whether words[i] can be the program of a command:
// the first word, the word after a "--" (the wrapper `cogitator harness-exec
// ... -- <argv>` runs that argv), or a word that is not a path. The zellij
// backend appends the command that started a pane to the command that the
// pane runs now, so a program can be at any word; a directory argument is a
// path.
func canNameProgram(words []string, i int) bool {
	if i == 0 || words[i-1] == "--" {
		return true
	}
	return !strings.ContainsRune(words[i], filepath.Separator)
}

// harnessNames are the lowercased kind and launch binary of harnessName: a
// claude-code pane runs "claude".
func harnessNames(harnessName string) []string {
	if harnessName == "" {
		return nil
	}

	names := []string{strings.ToLower(harnessName)}
	h, err := harness.DefaultRegistry.Get(harness.Kind(harnessName))
	if err != nil {
		return names
	}
	if argv := h.LaunchArgv("", ""); len(argv) > 0 {
		names = append(names, strings.ToLower(filepath.Base(argv[0])))
	}
	return names
}

// paneNumber orders tmux ids like "%12" numerically; unparseable ids sort last.
func paneNumber(paneID string) int {
	n, err := strconv.Atoi(strings.TrimPrefix(paneID, "%"))
	if err != nil {
		return int(^uint(0) >> 1)
	}
	return n
}

func canonical(path string) string {
	c, err := pathnorm.Canonical(path)
	if err != nil {
		return path
	}
	return c
}
