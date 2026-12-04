package control_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/guilhermehto/cogitator/internal/agentfeed"
	"github.com/guilhermehto/cogitator/internal/config"
	"github.com/guilhermehto/cogitator/internal/control"
	"github.com/guilhermehto/cogitator/internal/harness"
	"github.com/guilhermehto/cogitator/internal/launch"
	"github.com/guilhermehto/cogitator/internal/mux"
	"github.com/guilhermehto/cogitator/internal/provider"
	"github.com/guilhermehto/cogitator/internal/records"
	"github.com/guilhermehto/cogitator/internal/settings"
	"github.com/guilhermehto/cogitator/internal/workspace"
)

// markerPrompt is a first prompt that no other text of a test holds.
const markerPrompt = "do X with the zebra-quartz tokens"

// eventLog keeps the order of what the seams of a dispatch did.
type eventLog struct {
	mu     sync.Mutex
	events []string
}

func (l *eventLog) add(event string) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.events = append(l.events, event)
}

func (l *eventLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()

	return slices.Clone(l.events)
}

// lockedBuffer is a log output that a job and a test can use at one time.
type lockedBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (b *lockedBuffer) Write(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buffer.Write(data)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buffer.String()
}

// openedWindow is one window that the multiplexer opened.
type openedWindow struct {
	dir, name  string
	argv       []string
	background bool
}

// fakeMux is a multiplexer that opens each window in the background and
// runs the launch wrapper of its command: it takes the prompt file.
type fakeMux struct {
	events *eventLog

	mu          sync.Mutex
	unavailable bool
	openErr     error
	// hidesWindows makes FindWindowByDir find no window.
	hidesWindows bool
	// ignoresCommands leaves the command of each window unrun.
	ignoresCommands bool
	// onOpen runs after a window opened: the session of the window can report
	// from then on.
	onOpen  func(window openedWindow)
	windows []openedWindow
	// prompts holds the first prompt that each launch wrapper took.
	prompts []string
	selects int
}

var _ mux.BackgroundLauncher = (*fakeMux)(nil)

func (m *fakeMux) Name() string    { return "fake" }
func (m *fakeMux) Available() bool { return !m.unavailable }

func (m *fakeMux) EnsureWindow(dir, name string, argv []string, _ mux.LaunchMode) (mux.Target, error) {
	return m.open(openedWindow{dir: dir, name: name, argv: argv})
}

func (m *fakeMux) EnsureWindowBackground(dir, name string, argv []string, _ mux.LaunchMode) (mux.Target, error) {
	return m.open(openedWindow{dir: dir, name: name, argv: argv, background: true})
}

func (m *fakeMux) open(window openedWindow) (mux.Target, error) {
	m.events.add("window")

	target, err := m.addWindow(window)
	if err == nil && m.onOpen != nil {
		m.onOpen(window)
	}
	return target, err
}

func (m *fakeMux) addWindow(window openedWindow) (mux.Target, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.openErr != nil {
		return "", m.openErr
	}

	m.windows = append(m.windows, window)
	if !m.ignoresCommands {
		m.runLaunchWrapper(window.argv)
	}
	return mux.Target(window.dir), nil
}

// runLaunchWrapper does what `cogitator harness-exec` does with the prompt
// file of argv. The caller holds the lock.
func (m *fakeMux) runLaunchWrapper(argv []string) {
	flag := slices.Index(argv, "--input-file")
	if flag < 0 {
		return
	}

	promptFile := argv[flag+1]
	prompt, err := os.ReadFile(promptFile)
	if err != nil {
		return
	}
	os.Remove(promptFile)
	m.prompts = append(m.prompts, string(prompt))
}

func (m *fakeMux) FindWindowByDir(dir string) (mux.Target, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	opened := slices.ContainsFunc(m.windows, func(window openedWindow) bool { return window.dir == dir })
	if m.hidesWindows || !opened {
		return "", mux.ErrWindowNotFound
	}
	return mux.Target(dir), nil
}

func (m *fakeMux) Select(mux.Target, mux.LaunchMode, string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.selects++
	return nil
}

func (m *fakeMux) WindowProcessAlive(mux.Target) (bool, error) { return true, nil }
func (m *fakeMux) RelaunchInWindow(mux.Target, []string) error { return nil }
func (m *fakeMux) SelectPane(string, string) error             { return nil }
func (m *fakeMux) Kill(mux.Target, mux.LaunchMode) error       { return nil }
func (m *fakeMux) ListDirs() (map[string]bool, error)          { return nil, nil }
func (m *fakeMux) ListPanes() ([]mux.Pane, error)              { return nil, nil }
func (m *fakeMux) Capture(string, int) (string, error)         { return "", nil }
func (m *fakeMux) Message(string, string) error                { return nil }
func (m *fakeMux) SelfPaneID() string                          { return "" }
func (m *fakeMux) CurrentLocation() (mux.Location, error)      { return mux.Location{}, nil }

func (m *fakeMux) opened() []openedWindow {
	m.mu.Lock()
	defer m.mu.Unlock()

	return slices.Clone(m.windows)
}

func (m *fakeMux) takenPrompts() []string {
	m.mu.Lock()
	defer m.mu.Unlock()

	return slices.Clone(m.prompts)
}

func (m *fakeMux) selectCalls() int {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.selects
}

// fakeGit makes the directory of each worktree and creates no git state.
type fakeGit struct {
	mu sync.Mutex
	// gate holds each worktree add until it closes; nil holds none.
	gate   chan struct{}
	addErr error
	adds   []string
}

func (g *fakeGit) AddWorktree(repo, branch, dest string) (string, error) {
	if g.gate != nil {
		<-g.gate
	}

	g.mu.Lock()
	defer g.mu.Unlock()

	g.adds = append(g.adds, repo+" "+branch+" "+dest)
	if g.addErr != nil {
		return "", g.addErr
	}
	return dest, os.MkdirAll(dest, 0o700)
}

func (g *fakeGit) FetchAndAddWorktree(string, string, string) (string, error) {
	return "", errors.New("a dispatch fetches no branch")
}

func (g *fakeGit) added() []string {
	g.mu.Lock()
	defer g.mu.Unlock()

	return slices.Clone(g.adds)
}

// fakeWorkspaces is a workspace store that only lists its workspaces.
type fakeWorkspaces struct {
	workspaces []workspace.Workspace
}

func (w fakeWorkspaces) LoadWorkspaces() ([]workspace.Workspace, error) {
	return w.workspaces, nil
}

func (fakeWorkspaces) AddWorkspace(string) (workspace.Workspace, error) {
	return workspace.Workspace{}, errors.New("a dispatch adds no workspace")
}

func (fakeWorkspaces) AddSession(string, workspace.Session) error {
	return errors.New("the fake assemble step adds the session")
}

func (fakeWorkspaces) AttachRepo(string, string) error {
	return errors.New("a dispatch attaches no repository")
}

// dispatchTUI is a control service with fake seams for the multiplexer, git,
// the workspaces, the harness hooks and the clock, on the record store of a
// TUI.
type dispatchTUI struct {
	service *control.Service
	files   records.Reader
	site    placeSite

	mux    *fakeMux
	git    *fakeGit
	events *eventLog
	clock  *fakeClock
	// turns is the tee that a hook provider sends its turn events to, and
	// sink counts the events that the tee passes on to the record store.
	turns   *control.TurnTee
	sink    *countingSink
	upserts chan settings.RosterEntry
	log     *lockedBuffer
	// hooksInstalled is false unless a test installs the hooks, so a dispatch
	// with a prompt waits for no turn event.
	hooksInstalled bool
	gitBranch      map[string]bool

	mu          sync.Mutex
	republishes int
}

// dispatchSetup changes the seams of a dispatchTUI before its service
// starts.
type dispatchSetup func(app *dispatchTUI, opts *control.DispatchOptions)

func withWorkspaces(workspaces ...workspace.Workspace) dispatchSetup {
	return func(_ *dispatchTUI, opts *control.DispatchOptions) {
		opts.Workspaces = fakeWorkspaces{workspaces: workspaces}
	}
}

func withLaunchCheck(timeout time.Duration) dispatchSetup {
	return func(_ *dispatchTUI, opts *control.DispatchOptions) {
		opts.Limits.DispatchLaunchCheck = timeout
	}
}

// startDispatchTUI starts a service whose config is that of site. The clock
// of the service and of its record store starts at now, and only a test
// moves it.
func startDispatchTUI(t *testing.T, site placeSite, setups ...dispatchSetup) *dispatchTUI {
	t.Helper()

	app := &dispatchTUI{
		site:      site,
		git:       &fakeGit{},
		events:    &eventLog{},
		clock:     newFakeClock(now),
		upserts:   make(chan settings.RosterEntry, 16),
		log:       &lockedBuffer{},
		gitBranch: map[string]bool{},
	}
	clock := app.clock.Now
	app.mux = &fakeMux{events: app.events}
	logger := slog.New(slog.NewTextHandler(app.log, &slog.HandlerOptions{Level: slog.LevelDebug}))

	recordsDir := records.Dir(t.TempDir())
	store, err := records.NewStore(records.Options{Dir: recordsDir, Now: clock, Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go store.Run(ctx)
	if err := store.Flush(ctx); err != nil {
		t.Fatal(err)
	}

	app.sink = &countingSink{next: store}
	app.turns = control.NewTurnTee(app.sink)

	limits := *config.Default()
	opts := control.DispatchOptions{
		Launches:   store,
		Backend:    app.mux,
		Git:        app.git,
		LoadConfig: func() (settings.Config, error) { return app.site.cfg, nil },
		AssembleSession: func(_ launch.Workspaces, workspaceName, sessionName, harnessKind string) (workspace.Session, error) {
			return app.assemble(workspaceName, sessionName, harnessKind)
		},
		LockWorkspaces: func() func() {
			app.events.add("lock")
			return func() { app.events.add("unlock") }
		},
		BranchExists: func(repo, branch string) bool { return app.gitBranch[repo+" "+branch] },
		Upserts:      app.upserts,
		Republish: func() {
			app.mu.Lock()
			defer app.mu.Unlock()

			app.republishes++
		},
		Turns:        app.turns,
		HooksMissing: func(harness.Kind) bool { return !app.hooksInstalled },
		Limits:       &limits,
		Now:          clock,
		After:        app.clock.After,
		Logger:       logger,
	}
	for _, setup := range setups {
		setup(app, &opts)
	}

	app.service = control.New(control.Options{Writer: store, Records: store, Dispatch: opts})
	app.files = records.Open(recordsDir)
	return app
}

func (app *dispatchTUI) republishCalls() int {
	app.mu.Lock()
	defer app.mu.Unlock()

	return app.republishes
}

// assemble stands in for the worktree bundle of a workspace session: it
// makes the session directory.
func (app *dispatchTUI) assemble(workspaceName, sessionName, harnessKind string) (workspace.Session, error) {
	app.events.add("assemble")

	dir, err := workspace.SessionDir(app.site.workspaceRoot, workspaceName, sessionName)
	if err != nil {
		return workspace.Session{}, err
	}
	return workspace.Session{Name: sessionName, Dir: dir, Branch: sessionName, Harness: harnessKind}, os.MkdirAll(dir, 0o700)
}

// dispatch runs the operation dispatch and returns its receipt, or its
// error.
func (app *dispatchTUI) dispatch(t *testing.T, ctx context.Context, args control.DispatchArgs) (control.Receipt, *agentfeed.OpError) {
	t.Helper()

	result, failed := app.service.Call(ctx, control.OpDispatch, encodeArgs(t, args), "")
	return receiptOf(t, result, failed)
}

func encodeArgs(t *testing.T, args control.DispatchArgs) json.RawMessage {
	t.Helper()

	encoded, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

// receiptOf returns the receipt in the answer of the operation dispatch, or
// its error.
func receiptOf(t *testing.T, result any, failed *agentfeed.OpError) (control.Receipt, *agentfeed.OpError) {
	t.Helper()

	if failed != nil {
		return control.Receipt{}, failed
	}

	dispatched, isDispatchResult := result.(control.DispatchResult)
	if !isDispatchResult {
		t.Fatalf("result = %#v, want a DispatchResult", result)
	}
	return dispatched.Receipt, nil
}

// mustDispatch is dispatch for a request that must give a receipt.
func (app *dispatchTUI) mustDispatch(t *testing.T, args control.DispatchArgs) control.Receipt {
	t.Helper()

	receipt, failed := app.dispatch(t, context.Background(), args)
	if failed != nil {
		t.Fatalf("dispatch: %+v", failed)
	}
	return receipt
}

// tooShort is the time of a caller that does not wait for a job.
func tooShort(t *testing.T) context.Context {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	t.Cleanup(cancel)
	return ctx
}

func (app *dispatchTUI) nextUpsert(t *testing.T) settings.RosterEntry {
	t.Helper()

	select {
	case entry := <-app.upserts:
		return entry
	default:
		t.Fatal("the dispatch sent no roster entry")
		return settings.RosterEntry{}
	}
}

func (app *dispatchTUI) assertNothingCreated(t *testing.T) {
	t.Helper()

	if adds, windows := app.git.added(), app.mux.opened(); len(adds) != 0 || len(windows) != 0 {
		t.Errorf("worktree adds = %v, windows = %v, want none", adds, windows)
	}
	if recs, _ := app.files.All(); len(recs) != 0 {
		t.Errorf("records = %+v, want none", recs)
	}
	if launches, _ := app.files.Pending(); len(launches) != 0 {
		t.Errorf("pending launches = %+v, want none", launches)
	}
	if len(app.upserts) != 0 || app.republishCalls() != 0 {
		t.Errorf("roster entries = %d, republish calls = %d, want none", len(app.upserts), app.republishCalls())
	}
}

func failedState(t *testing.T, failed *agentfeed.OpError) control.FailedState {
	t.Helper()

	var state control.FailedState
	if err := json.Unmarshal(failed.State, &state); err != nil {
		t.Fatalf("state %q of the error is not a FailedState: %v", failed.State, err)
	}
	return state
}

func tokenDispatch(site placeSite) control.DispatchArgs {
	return control.DispatchArgs{
		Name:    "PAY-12",
		Repos:   []string{site.web},
		Prompt:  markerPrompt,
		Task:    tokenTask,
		Purpose: "Move the tokens to the new store",
	}
}

func TestDispatch_CreatesAWorktreeSessionInTheBackgroundWithItsRecord(t *testing.T) {
	app := startDispatchTUI(t, newPlaceSite(t))
	wantDir := filepath.Join(app.site.worktreeRoot, "web-PAY-12")

	receipt := app.mustDispatch(t, tokenDispatch(app.site))

	if adds := app.git.added(); !slices.Equal(adds, []string{app.site.web + " PAY-12 " + wantDir}) {
		t.Errorf("worktree adds = %v, want one of branch PAY-12 of web at %s", adds, wantDir)
	}

	windows := app.mux.opened()
	if len(windows) != 1 || !windows[0].background || app.mux.selectCalls() != 0 {
		t.Fatalf("windows = %+v, select calls = %d, want one background window and no select", windows, app.mux.selectCalls())
	}
	command := strings.Join(windows[0].argv, " ")
	if !strings.Contains(command, "claude --session-id "+receipt.SessionID+" --name PAY-12") {
		t.Errorf("window command = %q, want a new Claude Code session named PAY-12 with the ID of the receipt", command)
	}
	if prompts := app.mux.takenPrompts(); !slices.Equal(prompts, []string{markerPrompt}) {
		t.Errorf("prompts of the launch wrapper = %q, want the first prompt", prompts)
	}

	want := control.Receipt{
		Outcome:   control.OutcomeCreated,
		Key:       "task:beads:beads-abc",
		Handle:    "claude-code:" + receipt.SessionID,
		Harness:   harness.KindClaudeCode,
		SessionID: receipt.SessionID,
		Dir:       wantDir,
		Place:     records.PlaceWorktree,
		Repos:     []string{app.site.web},
		Branch:    "PAY-12",
		Name:      "PAY-12",
		Task:      &tokenTask,
		Window:    true,
		Delivery:  control.Delivery{State: records.DeliveryUnconfirmed, Reason: control.UnconfirmedHooksNotInstalled},
	}
	if receipt.SessionID == "" || !reflect.DeepEqual(receipt, want) {
		t.Errorf("receipt = %s\nwant      %s", encodeReceipt(t, receipt), encodeReceipt(t, want))
	}

	rec, exists, err := app.files.Get(harness.KindClaudeCode, receipt.SessionID)
	if err != nil || !exists {
		t.Fatalf("record file of the session: exists = %v, err = %v", exists, err)
	}
	wantLaunch := records.Launch{Key: "task:beads:beads-abc", At: now, PromptBytes: len(markerPrompt), Delivery: records.DeliveryUnconfirmed}
	if rec.Name != "PAY-12" || rec.Task != tokenTask || rec.Purpose != "Move the tokens to the new store" ||
		rec.Origin != records.OriginDispatch || rec.Dir != wantDir || rec.Launch != wantLaunch {
		t.Errorf("record = %+v, want the name, the task, the purpose, origin dispatch and the launch %+v", rec, wantLaunch)
	}

	entry := app.nextUpsert(t)
	if entry.Dir != wantDir || entry.Harness != "claude-code" || entry.Provider != "claude-code" || app.republishCalls() == 0 {
		t.Errorf("roster entry = %+v, republish calls = %d, want the new directory with claude-code and a republish", entry, app.republishCalls())
	}
}

func encodeReceipt(t *testing.T, receipt control.Receipt) string {
	t.Helper()

	encoded, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func TestDispatch_ReturnsTheSessionOfTheTaskAndCreatesNoSecondOne(t *testing.T) {
	app := startDispatchTUI(t, newPlaceSite(t))
	first := app.mustDispatch(t, tokenDispatch(app.site))

	second := tokenDispatch(app.site)
	second.Name = "PAY-12-again"
	again := app.mustDispatch(t, second)

	if again.Outcome != control.OutcomeExisting || again.ExistingReason != control.ReasonSameTask ||
		again.Handle != first.Handle || again.Dir != first.Dir || again.Name != "PAY-12" || !again.Window {
		t.Errorf("receipt = %s, want the existing session %s for the same task", encodeReceipt(t, again), first.Handle)
	}
	if adds, windows := app.git.added(), app.mux.opened(); len(adds) != 1 || len(windows) != 1 {
		t.Errorf("worktree adds = %v, windows = %d, want those of the first dispatch only", adds, len(windows))
	}
}

func TestDispatch_ReturnsTheSessionOfTheSameRequestWithNoTask(t *testing.T) {
	app := startDispatchTUI(t, newPlaceSite(t))
	request := control.DispatchArgs{Name: "PAY-12", Repos: []string{"web"}}
	first := app.mustDispatch(t, request)

	again := app.mustDispatch(t, request)

	wantKey := "dir:" + filepath.Join(app.site.worktreeRoot, "web-PAY-12")
	if first.Key != wantKey || first.Delivery.State != records.DeliveryNone || first.Task != nil {
		t.Errorf("first receipt = %s, want the key %s, no task and delivery none", encodeReceipt(t, first), wantKey)
	}
	if again.Outcome != control.OutcomeExisting || again.ExistingReason != control.ReasonSameKey || again.Handle != first.Handle {
		t.Errorf("receipt = %s, want the existing session %s for the same key", encodeReceipt(t, again), first.Handle)
	}
	if adds := app.git.added(); len(adds) != 1 {
		t.Errorf("worktree adds = %v, want one", adds)
	}
}

func TestDispatch_DryRunTellsThePlanAndChangesNothing(t *testing.T) {
	app := startDispatchTUI(t, newPlaceSite(t))
	request := tokenDispatch(app.site)
	request.DryRun = true

	receipt := app.mustDispatch(t, request)

	wantDir := filepath.Join(app.site.worktreeRoot, "web-PAY-12")
	if receipt.Outcome != control.OutcomeWouldCreate || receipt.Dir != wantDir || receipt.Branch != "PAY-12" ||
		receipt.Place != records.PlaceWorktree || receipt.Handle != "" || receipt.Window {
		t.Errorf("receipt = %s, want would_create with the plan of the worktree %s", encodeReceipt(t, receipt), wantDir)
	}
	app.assertNothingCreated(t)
}

func TestDispatch_DryRunFindsTheSessionThatAnswersTheRequest(t *testing.T) {
	app := startDispatchTUI(t, newPlaceSite(t))
	first := app.mustDispatch(t, tokenDispatch(app.site))
	request := tokenDispatch(app.site)
	request.DryRun = true

	receipt := app.mustDispatch(t, request)

	if receipt.Outcome != control.OutcomeExisting || receipt.Handle != first.Handle {
		t.Errorf("receipt = %s, want the existing session %s", encodeReceipt(t, receipt), first.Handle)
	}
}

func TestDispatch_CreatesAWorkspaceSessionUnderTheWorkspaceLock(t *testing.T) {
	site := newPlaceSite(t)
	app := startDispatchTUI(t, site, withWorkspaces(workspaceOf("shop", site.web, site.docs)))

	receipt := app.mustDispatch(t, control.DispatchArgs{Name: "PAY-12", Repos: []string{site.web, site.docs}, Prompt: markerPrompt})

	if events := app.events.all(); !slices.Equal(events, []string{"lock", "assemble", "window", "unlock"}) {
		t.Errorf("events = %v, want the assemble and the launch between lock and unlock", events)
	}

	wantDir := filepath.Join(site.workspaceRoot, "shop", "pay-12")
	if receipt.Outcome != control.OutcomeCreated || receipt.Place != records.PlaceWorkspace || receipt.Workspace != "shop" ||
		receipt.WorkspaceSession != "PAY-12" || receipt.Dir != wantDir || !slices.Equal(receipt.Repos, []string{site.web, site.docs}) {
		t.Errorf("receipt = %s, want a new session PAY-12 of the workspace shop at %s", encodeReceipt(t, receipt), wantDir)
	}

	windows := app.mux.opened()
	if len(windows) != 1 || windows[0].dir != wantDir || windows[0].name != "shop/PAY-12" || !windows[0].background || app.mux.selectCalls() != 0 {
		t.Errorf("windows = %+v, select calls = %d, want one background window shop/PAY-12 and no select", windows, app.mux.selectCalls())
	}
	if adds := app.git.added(); len(adds) != 0 {
		t.Errorf("worktree adds = %v, want none: the assemble step makes the worktrees", adds)
	}
}

func TestDispatch_KeepsAPendingLaunchForAHarnessThatTellsItsSessionIDLater(t *testing.T) {
	app := startDispatchTUI(t, newPlaceSite(t))
	request := tokenDispatch(app.site)
	request.Harness = string(harness.KindCodex)

	receipt := app.mustDispatch(t, request)

	wantDir := filepath.Join(app.site.worktreeRoot, "web-PAY-12")
	if receipt.Outcome != control.OutcomeCreated || receipt.SessionID != "" || receipt.Handle != wantDir || receipt.Harness != harness.KindCodex {
		t.Errorf("receipt = %s, want a created Codex session with no ID and the directory as its handle", encodeReceipt(t, receipt))
	}

	launches, err := app.files.Pending()
	if err != nil || len(launches) != 1 {
		t.Fatalf("pending launches = %+v, err = %v, want one", launches, err)
	}
	launch := launches[0]
	wantLaunch := records.Launch{Key: "task:beads:beads-abc", At: now, PromptBytes: len(markerPrompt), Delivery: records.DeliveryUnconfirmed}
	if launch.Harness != harness.KindCodex || launch.Dir != wantDir || launch.Name != "PAY-12" || launch.Task != tokenTask ||
		launch.Purpose != "Move the tokens to the new store" || launch.Branch != "PAY-12" || launch.Launch != wantLaunch {
		t.Errorf("pending launch = %+v, want the name, the task, the purpose, the place and the launch %+v", launch, wantLaunch)
	}
	if recs, _ := app.files.All(); len(recs) != 0 {
		t.Errorf("records = %+v, want none before the session reports", recs)
	}
}

func TestDispatch_CutsThePurposeOfAPendingLaunchAt300Runes(t *testing.T) {
	app := startDispatchTUI(t, newPlaceSite(t))
	request := tokenDispatch(app.site)
	request.Harness = string(harness.KindCodex)
	request.Purpose = strings.Repeat("é", 400)

	app.mustDispatch(t, request)

	launches, err := app.files.Pending()
	if err != nil || len(launches) != 1 {
		t.Fatalf("pending launches = %+v, err = %v, want one", launches, err)
	}
	if purpose := launches[0].Purpose; purpose != strings.Repeat("é", 300) {
		t.Errorf("purpose of the pending launch has %d runes, want the first 300 of the 400", utf8.RuneCountInString(purpose))
	}
}

func TestDispatch_StoresThePlaceOfThePlanInTheRecordOfTheSession(t *testing.T) {
	site := newPlaceSite(t)

	cases := []struct {
		name    string
		request control.DispatchArgs
		want    records.Place
	}{
		{
			name:    "a worktree",
			request: control.DispatchArgs{Name: "PAY-12", Repos: []string{site.web}, Branch: "feat/pay-12"},
			want:    records.Place{Kind: records.PlaceWorktree, Repos: []string{site.web}, Branch: "feat/pay-12"},
		},
		{
			name:    "a workspace session",
			request: control.DispatchArgs{Name: "PAY-12", Workspace: "shop"},
			want: records.Place{
				Kind:             records.PlaceWorkspace,
				Repos:            []string{site.web, site.docs},
				Branch:           "pay-12",
				Workspace:        "shop",
				WorkspaceSession: "PAY-12",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// The record store of this TUI has no place resolver.
			app := startDispatchTUI(t, site, withWorkspaces(workspaceOf("shop", site.web, site.docs)))

			receipt := app.mustDispatch(t, tc.request)

			rec, exists, err := app.files.Get(harness.KindClaudeCode, receipt.SessionID)
			if err != nil || !exists {
				t.Fatalf("record file of the session: exists = %v, err = %v", exists, err)
			}
			if !reflect.DeepEqual(rec.Place, tc.want) {
				t.Errorf("place of the record = %+v, want that of the plan %+v", rec.Place, tc.want)
			}
		})
	}
}

func TestDispatch_KeepsThePlaceOfTheRecordWhenTheFirstPromptIsDelivered(t *testing.T) {
	app := startDispatchTUI(t, newPlaceSite(t), withHooks())
	dir := filepath.Join(app.site.worktreeRoot, "web-PAY-12")
	app.mux.onOpen = func(window openedWindow) {
		app.turns.Turn(app.turnOf(harness.KindClaudeCode, sessionIDOf(window), dir, provider.TurnPrompt))
	}

	receipt := app.startDispatch(t, tokenDispatch(app.site))()

	rec, exists, err := app.files.Get(harness.KindClaudeCode, receipt.SessionID)
	if err != nil || !exists {
		t.Fatalf("record file of the session: exists = %v, err = %v", exists, err)
	}
	wantPlace := records.Place{Kind: records.PlaceWorktree, Repos: []string{app.site.web}, Branch: "PAY-12"}
	if rec.Launch.Delivery != records.DeliveryDelivered || !reflect.DeepEqual(rec.Place, wantPlace) {
		t.Errorf("delivery = %q, place = %+v; want a delivered prompt and the place %+v", rec.Launch.Delivery, rec.Place, wantPlace)
	}
}

func TestDispatch_ReturnsTheSessionOfAPendingLaunchThatNoSessionCanClaim(t *testing.T) {
	app := startDispatchTUI(t, newPlaceSite(t))
	wantDir := filepath.Join(app.site.worktreeRoot, "web-PAY-12")
	request := control.DispatchArgs{Name: "PAY-12", Repos: []string{app.site.web}, Harness: string(harness.KindOmp), Task: tokenTask}

	first := app.mustDispatch(t, request)

	if first.Outcome != control.OutcomeCreated || first.Harness != harness.KindOmp || first.Handle != wantDir {
		t.Errorf("first receipt = %s, want a created omp session with the directory as its handle", encodeReceipt(t, first))
	}
	launches, err := app.files.Pending()
	if err != nil || len(launches) != 1 || launches[0].Harness != harness.KindOmp || launches[0].Dir != wantDir || launches[0].Task != tokenTask {
		t.Fatalf("pending launches = %+v, err = %v, want one of omp in %s with the task", launches, err, wantDir)
	}

	again := app.mustDispatch(t, request)

	if again.Outcome != control.OutcomeExisting || again.ExistingReason != control.ReasonSameTask || again.Handle != wantDir {
		t.Errorf("receipt = %s, want the existing session in %s for the same task", encodeReceipt(t, again), wantDir)
	}
	if adds, windows := app.git.added(), app.mux.opened(); len(adds) != 1 || len(windows) != 1 {
		t.Errorf("worktree adds = %v, windows = %d, want those of the first dispatch only", adds, len(windows))
	}
}

func TestDispatch_ReportsALaunchThatFailedAfterTheDirectoryExists(t *testing.T) {
	noServer := func(app *dispatchTUI) { app.mux.openErr = errors.New("no server running") }

	cases := []struct {
		name    string
		harness harness.Kind
		breakIt func(app *dispatchTUI)
	}{
		{name: "the multiplexer opens no window", harness: harness.KindClaudeCode, breakIt: noServer},
		{
			name:    "the multiplexer ran no command in a session that it reused",
			harness: harness.KindClaudeCode,
			breakIt: func(app *dispatchTUI) { app.mux.hidesWindows = true },
		},
		{
			name:    "the multiplexer shows no window for the directory",
			harness: harness.KindClaudeCode,
			breakIt: func(app *dispatchTUI) {
				app.site.cfg.LaunchMode = settings.LaunchWindow
				app.mux.hidesWindows = true
			},
		},
		{
			name:    "the window does not take the first prompt",
			harness: harness.KindClaudeCode,
			breakIt: func(app *dispatchTUI) { app.mux.ignoresCommands = true },
		},
		{name: "a harness with a pending launch", harness: harness.KindCodex, breakIt: noServer},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app := startDispatchTUI(t, newPlaceSite(t), withLaunchCheck(150*time.Millisecond))
			tc.breakIt(app)
			t.Cleanup(func() { removePromptFiles(app.mux.opened()) })
			request := tokenDispatch(app.site)
			request.Harness = string(tc.harness)

			_, failed := app.dispatch(t, context.Background(), request)

			assertError(t, failed, control.CodeLaunchFailed, agentfeed.ClassFailed)
			wantState := control.FailedState{Dir: filepath.Join(app.site.worktreeRoot, "web-PAY-12"), Created: true}
			if state := failedState(t, failed); state != wantState || failed.Retry != agentfeed.RetryNone {
				t.Errorf("state = %+v, retry = %q, want %+v and no retry", state, failed.Retry, wantState)
			}

			if recs, _ := app.files.All(); len(recs) != 0 {
				t.Errorf("records = %+v, want none", recs)
			}
			if launches, _ := app.files.Pending(); len(launches) != 0 {
				t.Errorf("pending launches = %+v, want none after the failure", launches)
			}
			if entry := app.nextUpsert(t); entry.Dir != wantState.Dir {
				t.Errorf("roster entry = %+v, want the directory that exists", entry)
			}
		})
	}
}

// removePromptFiles removes the prompt files that no launch wrapper took.
func removePromptFiles(windows []openedWindow) {
	for _, window := range windows {
		if flag := slices.Index(window.argv, "--input-file"); flag >= 0 {
			os.Remove(window.argv[flag+1])
		}
	}
}

func TestDispatch_ReportsACreateThatFailedWithNothingCreated(t *testing.T) {
	app := startDispatchTUI(t, newPlaceSite(t))
	app.git.addErr = errors.New("fatal: not a git repository")

	_, failed := app.dispatch(t, context.Background(), tokenDispatch(app.site))

	assertError(t, failed, control.CodeCreateFailed, agentfeed.ClassFailed)
	wantState := control.FailedState{Dir: filepath.Join(app.site.worktreeRoot, "web-PAY-12")}
	if state := failedState(t, failed); state != wantState {
		t.Errorf("state = %+v, want %+v", state, wantState)
	}
	if windows := app.mux.opened(); len(windows) != 0 || len(app.upserts) != 0 {
		t.Errorf("windows = %+v, roster entries = %d, want none", windows, len(app.upserts))
	}
}

func TestDispatch_RefusesAPlaceThatIsTakenOutsideTheRecords(t *testing.T) {
	site := newPlaceSite(t)
	goneSession := workspace.Session{Name: "PAY-12", Dir: filepath.Join(site.workspaceRoot, "shop", "pay-12")}
	shop := workspaceOf("shop", site.web, site.docs)
	shop.Sessions = []workspace.Session{goneSession}

	cases := []struct {
		name         string
		request      control.DispatchArgs
		setup        func(app *dispatchTUI)
		wantOccupant []string
	}{
		{
			name:    "git has the branch",
			request: control.DispatchArgs{Name: "PAY-12", Repos: []string{site.web}},
			setup:   func(app *dispatchTUI) { app.gitBranch[site.web+" PAY-12"] = true },
		},
		{
			name:         "the workspace has a session with the name and its directory is gone",
			request:      control.DispatchArgs{Name: "PAY-12", Workspace: "shop"},
			setup:        func(*dispatchTUI) {},
			wantOccupant: []string{goneSession.Dir},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app := startDispatchTUI(t, site, withWorkspaces(shop))
			tc.setup(app)

			_, failed := app.dispatch(t, context.Background(), tc.request)

			assertError(t, failed, control.CodePlaceTaken, agentfeed.ClassRefused)
			if got := candidateHandles(t, failed); !slices.Equal(got, tc.wantOccupant) {
				t.Errorf("candidates = %v, want %v", got, tc.wantOccupant)
			}
			if events := app.events.all(); slices.Contains(events, "assemble") || slices.Contains(events, "window") {
				t.Errorf("events = %v, want no assemble and no window", events)
			}
			app.assertNothingCreated(t)
		})
	}
}

func TestDispatch_RefusesARequestBeforeAnyChange(t *testing.T) {
	cases := []struct {
		name      string
		request   func(site placeSite) control.DispatchArgs
		setup     func(app *dispatchTUI)
		wantCode  string
		wantClass string
	}{
		{
			name:      "no name",
			request:   func(site placeSite) control.DispatchArgs { return control.DispatchArgs{Repos: []string{site.web}} },
			wantCode:  control.CodeBadArgs,
			wantClass: agentfeed.ClassUsage,
		},
		{
			name: "a prompt above 16 KiB",
			request: func(site placeSite) control.DispatchArgs {
				return control.DispatchArgs{Name: "PAY-12", Repos: []string{site.web}, Prompt: strings.Repeat("x", control.MaxPromptBytes+1)}
			},
			wantCode:  control.CodePromptTooLarge,
			wantClass: agentfeed.ClassUsage,
		},
		{
			name: "a task with no ID",
			request: func(site placeSite) control.DispatchArgs {
				return control.DispatchArgs{Name: "PAY-12", Repos: []string{site.web}, Task: records.Task{Tracker: "beads"}}
			},
			wantCode:  control.CodeBadArgs,
			wantClass: agentfeed.ClassUsage,
		},
		{
			name: "a repository that the config does not have",
			request: func(placeSite) control.DispatchArgs {
				return control.DispatchArgs{Name: "PAY-12", Repos: []string{"billing"}}
			},
			wantCode:  control.CodeUnknownRepo,
			wantClass: agentfeed.ClassRefused,
		},
		{
			name: "a configured repository whose directory is gone",
			request: func(site placeSite) control.DispatchArgs {
				return control.DispatchArgs{Name: "PAY-12", Repos: []string{site.web}}
			},
			setup: func(app *dispatchTUI) {
				for i := range app.site.cfg.Repos {
					app.site.cfg.Repos[i].Missing = app.site.cfg.Repos[i].Path == app.site.web
				}
			},
			wantCode:  control.CodeUnknownRepo,
			wantClass: agentfeed.ClassRefused,
		},
		{
			name: "no multiplexer",
			request: func(site placeSite) control.DispatchArgs {
				return control.DispatchArgs{Name: "PAY-12", Repos: []string{site.web}}
			},
			setup:     func(app *dispatchTUI) { app.mux.unavailable = true },
			wantCode:  control.CodeNoMux,
			wantClass: agentfeed.ClassRefused,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app := startDispatchTUI(t, newPlaceSite(t))
			if tc.setup != nil {
				tc.setup(app)
			}

			_, failed := app.dispatch(t, context.Background(), tc.request(app.site))

			assertError(t, failed, tc.wantCode, tc.wantClass)
			app.assertNothingCreated(t)
		})
	}
}

func TestDispatch_FailsInATUIWithNoSessionRecords(t *testing.T) {
	service := control.New(control.Options{Dispatch: control.DispatchOptions{Backend: &fakeMux{events: &eventLog{}}}})
	encoded, err := json.Marshal(control.DispatchArgs{Name: "PAY-12", Repos: []string{"web"}})
	if err != nil {
		t.Fatal(err)
	}

	_, failed := service.Call(context.Background(), control.OpDispatch, encoded, "")

	assertError(t, failed, control.CodeInternal, agentfeed.ClassFailed)
}

func TestDispatch_ASlowJobGivesPendingAndTheSameRequestGetsItsReceiptLater(t *testing.T) {
	app := startDispatchTUI(t, newPlaceSite(t))
	app.git.gate = make(chan struct{})
	request := tokenDispatch(app.site)

	_, failed := app.dispatch(t, tooShort(t), request)

	assertError(t, failed, control.CodePending, agentfeed.ClassRetry)
	if failed.Retry != agentfeed.RetrySameCommand {
		t.Errorf("retry = %q, want %q", failed.Retry, agentfeed.RetrySameCommand)
	}

	close(app.git.gate)
	receipt := app.mustDispatch(t, request)

	if receipt.Outcome != control.OutcomeCreated || receipt.SessionID == "" {
		t.Errorf("receipt = %s, want the receipt of the session that the first call created", encodeReceipt(t, receipt))
	}
	if adds, windows := app.git.added(), app.mux.opened(); len(adds) != 1 || len(windows) != 1 {
		t.Errorf("worktree adds = %v, windows = %d, want one create for the two calls", adds, len(windows))
	}
}

func TestDispatch_RefusesAFifthJobWhileFourRun(t *testing.T) {
	app := startDispatchTUI(t, newPlaceSite(t))
	app.git.gate = make(chan struct{})
	names := []string{"PAY-1", "PAY-2", "PAY-3", "PAY-4"}
	for _, name := range names {
		_, failed := app.dispatch(t, tooShort(t), control.DispatchArgs{Name: name, Repos: []string{"web"}})
		assertError(t, failed, control.CodePending, agentfeed.ClassRetry)
	}

	_, failed := app.dispatch(t, tooShort(t), control.DispatchArgs{Name: "PAY-5", Repos: []string{"web"}})

	assertError(t, failed, control.CodeBusy, agentfeed.ClassRetry)

	close(app.git.gate)
	for _, name := range names {
		if receipt := app.mustDispatch(t, control.DispatchArgs{Name: name, Repos: []string{"web"}}); receipt.Outcome != control.OutcomeCreated {
			t.Errorf("receipt of %s = %s, want created", name, encodeReceipt(t, receipt))
		}
	}
	if adds := app.git.added(); len(adds) != 4 {
		t.Errorf("worktree adds = %v, want four: the fifth request created nothing", adds)
	}
}

func TestDispatch_RefusesASecondJobForTheTaskOfAJobThatRuns(t *testing.T) {
	app := startDispatchTUI(t, newPlaceSite(t))
	app.git.gate = make(chan struct{})
	first := tokenDispatch(app.site)
	first.Key = "attempt-1"
	if _, failed := app.dispatch(t, tooShort(t), first); failed == nil || failed.Code != control.CodePending {
		t.Fatalf("first call: error = %+v, want pending", failed)
	}

	second := tokenDispatch(app.site)
	second.Name, second.Key = "PAY-12-other", "attempt-2"
	_, failed := app.dispatch(t, tooShort(t), second)

	assertError(t, failed, control.CodeBusy, agentfeed.ClassRetry)

	close(app.git.gate)
	app.mustDispatch(t, first)
	if again := app.mustDispatch(t, second); again.Outcome != control.OutcomeExisting || again.ExistingReason != control.ReasonSameTask {
		t.Errorf("receipt = %s, want the session of the first request for the same task", encodeReceipt(t, again))
	}
}

func TestDispatch_KeepsTheFirstPromptOutOfTheLogTheErrorsAndTheWindows(t *testing.T) {
	app := startDispatchTUI(t, newPlaceSite(t), withLaunchCheck(150*time.Millisecond))
	app.mustDispatch(t, tokenDispatch(app.site))

	app.mux.ignoresCommands = true
	t.Cleanup(func() { removePromptFiles(app.mux.opened()) })
	unconfirmed := control.DispatchArgs{Name: "PAY-13", Repos: []string{app.site.web}, Prompt: markerPrompt}
	_, failed := app.dispatch(t, context.Background(), unconfirmed)
	assertError(t, failed, control.CodeLaunchFailed, agentfeed.ClassFailed)

	logged := app.log.String()
	if !strings.Contains(logged, "dispatch finished") || !strings.Contains(logged, "dispatch failed") {
		t.Fatalf("log = %q, want a line for the dispatch that finished and one for the failure", logged)
	}

	windows := app.mux.opened()
	holders := map[string]string{
		"the log":          logged,
		"the error":        failed.Message + failed.Hint + string(failed.State),
		"a window name":    windows[0].name + windows[1].name,
		"a window command": strings.Join(append(slices.Clone(windows[0].argv), windows[1].argv...), " "),
		"the roster":       encodeRosterEntries(t, app.upserts),
	}
	for holder, text := range holders {
		if strings.Contains(text, "zebra-quartz") {
			t.Errorf("%s holds the first prompt: %q", holder, text)
		}
	}
}

func encodeRosterEntries(t *testing.T, upserts chan settings.RosterEntry) string {
	t.Helper()

	var entries []settings.RosterEntry
	for len(upserts) > 0 {
		entries = append(entries, <-upserts)
	}

	encoded, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}
