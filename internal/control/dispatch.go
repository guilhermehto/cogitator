package control

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"time"

	"github.com/guilhermehto/cogitator/internal/agentfeed"
	"github.com/guilhermehto/cogitator/internal/config"
	"github.com/guilhermehto/cogitator/internal/git"
	"github.com/guilhermehto/cogitator/internal/harness"
	"github.com/guilhermehto/cogitator/internal/launch"
	"github.com/guilhermehto/cogitator/internal/mux"
	"github.com/guilhermehto/cogitator/internal/records"
	"github.com/guilhermehto/cogitator/internal/settings"
	"github.com/guilhermehto/cogitator/internal/workspace"
)

// OpDispatch starts a new session in a new worktree or a new workspace
// session, with a first prompt, and moves the focus of no client. Its
// arguments are a DispatchArgs and its result is a DispatchResult.
const OpDispatch = "dispatch"

// The outcomes of a dispatch.
const (
	OutcomeCreated = "created"
	// OutcomeExisting means that a session that exists answers the request:
	// nothing was created.
	OutcomeExisting = "existing"
	// OutcomeWouldCreate is the outcome of a dry run that found no such
	// session.
	OutcomeWouldCreate = "would_create"
)

// The codes of the errors of a dispatch.
const (
	CodePromptTooLarge = "prompt_too_large"
	CodeCreateFailed   = "create_failed"
	CodeNoMux          = "no_mux"
)

// MaxPromptBytes is the largest first prompt that a dispatch takes.
const MaxPromptBytes = 16 << 10

// launchCheckInterval is the time between two looks at the multiplexer or at
// the prompt file, after a launch.
const launchCheckInterval = 100 * time.Millisecond

// DispatchArgs tells what session the operation dispatch starts.
type DispatchArgs struct {
	// Name is the name of the session. The service never changes it.
	Name string `json:"name"`
	// Repos and Workspace name the place (see Place).
	Repos     []string `json:"repos"`
	Workspace string   `json:"workspace"`
	Branch    string   `json:"branch"`
	// Harness is a harness kind; empty gives the configured default.
	Harness string `json:"harness"`
	// Prompt is the first prompt; empty starts the session with none.
	Prompt  string       `json:"prompt"`
	Task    records.Task `json:"task"`
	Purpose string       `json:"purpose"`
	// Key tells this request from another one (see DuplicateKey).
	Key string `json:"key"`
	// DryRun plans the dispatch and changes nothing.
	DryRun bool `json:"dry_run"`
}

// DispatchResult is the receipt of a dispatch.
type DispatchResult struct {
	Receipt Receipt `json:"receipt"`
}

// Receipt tells what a dispatch did, and which session answers it.
type Receipt struct {
	Outcome string `json:"outcome"`
	// ExistingReason is ReasonSameKey or ReasonSameTask for OutcomeExisting.
	ExistingReason string `json:"existing_reason"`
	Key            string `json:"key"`
	// Handle is <harness>:<session-id>. It is Dir while the harness has not
	// told its session ID, and empty for a dry run.
	Handle           string            `json:"handle"`
	Harness          harness.Kind      `json:"harness"`
	SessionID        string            `json:"session_id"`
	Dir              string            `json:"dir"`
	Place            records.PlaceKind `json:"place"`
	Repos            []string          `json:"repos"`
	Branch           string            `json:"branch"`
	Workspace        string            `json:"workspace"`
	WorkspaceSession string            `json:"workspace_session"`
	Name             string            `json:"name"`
	Task             *records.Task     `json:"task"`
	// Window is true when the multiplexer has a window for Dir.
	Window     bool     `json:"window"`
	FocusMoved bool     `json:"focus_moved"`
	Delivery   Delivery `json:"delivery"`
}

// Delivery tells whether the first prompt reached the session.
type Delivery struct {
	State records.Delivery `json:"state"`
	// Reason is UnconfirmedTimeout or UnconfirmedHooksNotInstalled for the
	// state unconfirmed of a new session.
	Reason string `json:"reason"`
	// SessionStarted is true when the session reported in the delivery wait.
	SessionStarted bool `json:"session_started"`
	// WaitedMS is how long the dispatch waited for the prompt to arrive.
	WaitedMS int64 `json:"waited_ms"`
}

// FailedState is the state of the error of a dispatch that failed part way:
// what exists now. Nothing is rolled back.
type FailedState struct {
	Dir     string `json:"dir"`
	Created bool   `json:"created"`
}

// LaunchRecorder is the part of the record store that keeps the launch data
// of a dispatch.
type LaunchRecorder interface {
	PutLaunch(ctx context.Context, update records.LaunchUpdate) (records.Record, error)
	PutPending(ctx context.Context, launch records.Pending) error
	DropPending(ctx context.Context, launchID string) error
}

// DispatchOptions holds the seams of the operation dispatch.
type DispatchOptions struct {
	// Launches is the record store of the TUI. With no store, each dispatch
	// fails.
	Launches LaunchRecorder
	// Backend is the multiplexer of the TUI. With none, each dispatch is
	// refused.
	Backend mux.Backend
	// Git nil runs git itself. Harnesses nil is the registry of cogitator.
	Git        launch.Git
	Harnesses  launch.Harnesses
	Workspaces launch.Workspaces
	// LoadConfig defaults to settings.LoadConfig.
	LoadConfig func() (settings.Config, error)
	// AssembleSession defaults to launch.AssembleSession.
	AssembleSession func(store launch.Workspaces, workspaceName, sessionName, harnessKind string) (workspace.Session, error)
	// LockWorkspaces defaults to launch.LockWorkspaces.
	LockWorkspaces func() (unlock func())
	// BranchExists defaults to git.BranchExists.
	BranchExists func(repo, branch string) bool
	// Upserts takes the roster entry of a new session directory.
	Upserts chan<- settings.RosterEntry
	// Republish makes the TUI build its rows again.
	Republish func()
	// Turns is the tee that the hook providers send their turn events to. A
	// dispatch learns from it that its first prompt arrived. With no tee,
	// each dispatch fails.
	Turns *TurnTee
	// HooksMissing reports that a harness has no cogitator hooks, so its
	// sessions send no turn event. It defaults to a check of the hook files
	// in the harness homes of Limits.
	HooksMissing func(kind harness.Kind) bool
	// Limits holds the Dispatch values. Nil gives config.Default().
	Limits *config.Config
	// Now defaults to time.Now, and After to time.After.
	Now    func() time.Time
	After  func(wait time.Duration) <-chan time.Time
	Logger *slog.Logger
}

func (o DispatchOptions) withDefaults() DispatchOptions {
	if o.Harnesses == nil {
		o.Harnesses = harness.DefaultRegistry
	}
	if o.LoadConfig == nil {
		o.LoadConfig = settings.LoadConfig
	}
	if o.AssembleSession == nil {
		o.AssembleSession = launch.AssembleSession
	}
	if o.LockWorkspaces == nil {
		o.LockWorkspaces = launch.LockWorkspaces
	}
	if o.BranchExists == nil {
		o.BranchExists = git.BranchExists
	}
	if o.Republish == nil {
		o.Republish = func() {}
	}
	if o.Limits == nil {
		o.Limits = config.Default()
	}
	if o.HooksMissing == nil {
		o.HooksMissing = hooksMissingIn(o.Limits)
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.After == nil {
		o.After = time.After
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	return o
}

// Validate reports why the arguments cannot be a dispatch. Place checks the
// words that name the place.
func (a DispatchArgs) Validate() *agentfeed.OpError {
	switch {
	case a.Name == "":
		return badArgs("a dispatch needs a name")
	case len(a.Prompt) > MaxPromptBytes:
		return agentfeed.NewOpError(CodePromptTooLarge, agentfeed.ClassUsage, "the first prompt is larger than "+strconv.Itoa(MaxPromptBytes)+" bytes")
	case a.Task == (records.Task{}):
		return nil
	}

	if _, err := records.ParseTaskRef(a.Task.Tracker + ":" + a.Task.ID); err != nil {
		return badArgs("the task of a dispatch needs a tracker and an ID, as for `sessions link`")
	}
	return nil
}

func (a DispatchArgs) placeRequest() PlaceRequest {
	return PlaceRequest{
		Name:      a.Name,
		Repos:     a.Repos,
		Workspace: a.Workspace,
		Branch:    a.Branch,
		Harness:   a.Harness,
		HasPrompt: a.Prompt != "",
	}
}

// linkUpdate returns the task and the purpose of the new session, for its
// record.
func (a DispatchArgs) linkUpdate() records.LinkUpdate {
	var update records.LinkUpdate
	if a.Task != (records.Task{}) {
		update.Task = &a.Task
	}
	if a.Purpose != "" {
		update.Purpose = &a.Purpose
	}
	return update
}

// dispatchRequest is a dispatch with the one place that its arguments name.
type dispatchRequest struct {
	args DispatchArgs
	plan Plan
	key  string
	mode mux.LaunchMode
}

// claims names the place and the task of the request, for the rule that two
// jobs never make a session for the same one.
func (r dispatchRequest) claims() []string {
	place := DuplicateKey("", records.Task{}, r.plan)
	task := DuplicateKey("", r.args.Task, r.plan)
	if task == place {
		return []string{place}
	}
	return []string{place, task}
}

func (r dispatchRequest) spec() harness.LaunchSpec {
	return harness.LaunchSpec{Prompt: r.args.Prompt, Name: r.plan.Name}
}

func (r dispatchRequest) launchData(at time.Time) records.Launch {
	delivery := records.DeliveryNone
	if r.args.Prompt != "" {
		delivery = records.DeliveryUnconfirmed
	}
	return records.Launch{Key: r.key, At: at, PromptBytes: len(r.args.Prompt), Delivery: delivery}
}

// receipt returns the receipt of the request for a session that the request
// creates, or can create.
func (r dispatchRequest) receipt(outcome string) Receipt {
	receipt := Receipt{
		Outcome:  outcome,
		Key:      r.key,
		Harness:  r.plan.Harness,
		Dir:      r.plan.Dir,
		Name:     r.plan.Name,
		Task:     taskOrNil(r.args.Task),
		Delivery: Delivery{State: records.DeliveryNone},
	}
	return receipt.withPlace(r.plan.Place)
}

func (r Receipt) withPlace(place records.Place) Receipt {
	r.Place = place.Kind
	// A receipt has a list of repositories also when it is empty.
	r.Repos = append([]string{}, place.Repos...)
	r.Branch = place.Branch
	r.Workspace = place.Workspace
	r.WorkspaceSession = place.WorkspaceSession
	return r
}

func taskOrNil(task records.Task) *records.Task {
	if task == (records.Task{}) {
		return nil
	}
	return &task
}

// dispatcher runs the operation dispatch. A dispatch is a job on its own
// goroutine: it can take longer than the call that started it.
type dispatcher struct {
	seams   DispatchOptions
	records records.Reader
	writer  RecordWriter
	jobs    *jobs
}

func newDispatcher(opts Options) *dispatcher {
	seams := opts.Dispatch.withDefaults()

	return &dispatcher{
		seams:   seams,
		records: opts.Records,
		writer:  opts.Writer,
		jobs:    newJobs(seams.Limits.DispatchMaxJobs, seams.Limits.DispatchJobRetention, seams.Now),
	}
}

// call runs on the goroutine of a feed connection, never in Update, so it can
// read the config and ask git about the names of the request.
func (d *dispatcher) call(ctx context.Context, raw json.RawMessage) (any, *agentfeed.OpError) {
	var args DispatchArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, badArgs("the arguments of dispatch are not a JSON object of its fields")
	}
	if failed := args.Validate(); failed != nil {
		return nil, failed
	}
	if failed := d.refuseWithoutSeams(); failed != nil {
		return nil, failed
	}

	request, failed := d.place(args)
	if failed != nil {
		return nil, failed
	}

	receipt, failed := d.receiptOf(ctx, request)
	if failed != nil {
		return nil, failed
	}
	return DispatchResult{Receipt: receipt}, nil
}

// receiptOf returns the result of the job of request. It starts that job
// when none has the key of the request; a dry run starts none.
func (d *dispatcher) receiptOf(ctx context.Context, request dispatchRequest) (Receipt, *agentfeed.OpError) {
	running, runs := d.jobs.find(request.key)
	if !runs && request.args.DryRun {
		return d.answer(request, func() (Receipt, *agentfeed.OpError) {
			return request.receipt(OutcomeWouldCreate), nil
		})
	}

	if !runs {
		var failed *agentfeed.OpError
		running, failed = d.jobs.start(request.key, request.claims(), func() (Receipt, *agentfeed.OpError) {
			return d.run(request)
		})
		if failed != nil {
			return Receipt{}, failed
		}
	}
	return d.jobs.wait(ctx, running)
}

func (d *dispatcher) refuseWithoutSeams() *agentfeed.OpError {
	// A TUI with no record store has no tee either.
	if d.records == nil || d.writer == nil || d.seams.Launches == nil || d.seams.Turns == nil {
		return noRecords()
	}
	if d.seams.Backend == nil || !d.seams.Backend.Available() {
		refused := agentfeed.NewOpError(CodeNoMux, agentfeed.ClassRefused, "cogitator runs in no terminal multiplexer")
		refused.Hint = "start cogitator inside tmux or zellij"
		return refused
	}
	return nil
}

// place decides the place of args from the config and the workspaces as they
// are now.
func (d *dispatcher) place(args DispatchArgs) (dispatchRequest, *agentfeed.OpError) {
	cfg, err := d.seams.LoadConfig()
	if err != nil {
		return dispatchRequest{}, agentfeed.NewOpError(CodeInternal, agentfeed.ClassFailed, "cannot read the cogitator config: "+err.Error())
	}
	workspaces, err := d.loadWorkspaces()
	if err != nil {
		return dispatchRequest{}, agentfeed.NewOpError(CodeInternal, agentfeed.ClassFailed, "cannot read the workspaces: "+err.Error())
	}

	plan, failed := Place(cfg, workspaces, args.placeRequest())
	if failed != nil {
		return dispatchRequest{}, failed
	}
	if failed := refuseMissingRepo(cfg, plan); failed != nil {
		return dispatchRequest{}, failed
	}

	request := dispatchRequest{
		args: args,
		plan: plan,
		key:  DuplicateKey(args.Key, args.Task, plan),
		mode: launch.ModeFor(cfg.LaunchMode),
	}
	return request, nil
}

func (d *dispatcher) loadWorkspaces() ([]workspace.Workspace, error) {
	if d.seams.Workspaces == nil {
		return nil, nil
	}
	return d.seams.Workspaces.LoadWorkspaces()
}

// refuseMissingRepo refuses a plan with a configured repository whose
// directory was gone when the config was read: Place knows the repository,
// but nothing can be created in it.
func refuseMissingRepo(cfg settings.Config, plan Plan) *agentfeed.OpError {
	var missing []string
	for _, repo := range cfg.Repos {
		if repo.Missing {
			missing = append(missing, repo.Path)
		}
	}

	for _, repo := range canonicalPaths(missing) {
		if !slices.Contains(plan.Place.Repos, repo) {
			continue
		}

		refused := agentfeed.NewOpError(CodeUnknownRepo, agentfeed.ClassRefused, "the directory of the repository "+strconv.Quote(repo)+" is gone")
		refused.Hint = "restore the repository, or remove it from the cogitator config"
		return refused
	}
	return nil
}

// run is the job of request.
func (d *dispatcher) run(request dispatchRequest) (Receipt, *agentfeed.OpError) {
	receipt, failed := d.answer(request, func() (Receipt, *agentfeed.OpError) {
		return d.create(request)
	})

	// The log gets the place, the codes and the size of the prompt: never
	// the prompt, the purpose or the task.
	logged := []any{"dir", request.plan.Dir, "harness", string(request.plan.Harness), "prompt_bytes", len(request.args.Prompt)}
	if failed != nil {
		d.seams.Logger.Warn("dispatch failed", append(logged, "code", failed.Code)...)
		return Receipt{}, failed
	}

	d.seams.Logger.Info("dispatch finished", append(logged, "outcome", receipt.Outcome)...)
	return receipt, nil
}

// answer returns the receipt of the session that answers request in place of
// a new one. When there is none and the place is free, create gives the
// receipt.
func (d *dispatcher) answer(request dispatchRequest, create func() (Receipt, *agentfeed.OpError)) (Receipt, *agentfeed.OpError) {
	existing, found, failed := FindExisting(d.records, dirExists, request.key, request.args.Task, request.plan)
	switch {
	case failed != nil:
		return Receipt{}, failed
	case found:
		return d.existingReceipt(request, existing), nil
	}
	return create()
}

// existingReason tells why existing answers request. A request with no key
// of its own gets its task as the key, so a match of that key is a match of
// the task.
func existingReason(request dispatchRequest, existing Existing) string {
	if existing.Reason == ReasonSameKey && request.args.Key == "" && isIdentified(request.args.Task) {
		return ReasonSameTask
	}
	return existing.Reason
}

func (d *dispatcher) existingReceipt(request dispatchRequest, existing Existing) Receipt {
	delivery := existing.Launch.Delivery
	if delivery == "" {
		delivery = records.DeliveryNone
	}

	receipt := Receipt{
		Outcome:        OutcomeExisting,
		ExistingReason: existingReason(request, existing),
		Key:            request.key,
		Handle:         existing.Handle,
		Harness:        existing.Harness,
		SessionID:      existing.SessionID,
		Dir:            existing.Dir,
		Name:           existing.Name,
		Task:           taskOrNil(existing.Task),
		Window:         d.hasWindow(existing.Dir),
		Delivery:       Delivery{State: delivery},
	}
	return receipt.withPlace(existing.Place)
}

// create makes the directory of request, launches the harness in it, stores
// the launch data and waits for the first prompt to arrive. It rolls nothing
// back: the error of a failure after the directory exists tells so in its
// state.
func (d *dispatcher) create(request dispatchRequest) (Receipt, *agentfeed.OpError) {
	if failed := d.refuseTakenBranch(request.plan); failed != nil {
		return Receipt{}, failed
	}

	launchData := request.launchData(d.seams.Now())
	pendingID, failed := d.expectSession(request, launchData)
	if failed != nil {
		return Receipt{}, failed
	}

	watch := d.watchDelivery(request)
	defer watch.stop()

	launched, failed := d.createAndLaunch(request)
	if failed == nil && pendingID == "" {
		failed = d.recordSession(request, launched, launchData)
	}
	if failed != nil {
		d.dropPending(pendingID)
		return Receipt{}, failed
	}

	session := launchedSession{
		harness:    request.plan.Harness,
		dir:        launched.Dir,
		launchedAt: launchData.At,
		sessionID:  launched.SessionID,
	}
	delivery, session := d.confirmDelivery(watch, session)
	if delivery.State == records.DeliveryDelivered {
		d.recordDelivery(request, session, launchData)
	}

	receipt := request.receipt(OutcomeCreated)
	receipt.Dir = launched.Dir
	receipt.SessionID = session.sessionID
	receipt.Handle = handleOf(session)
	receipt.Window = true
	receipt.FocusMoved = launched.FocusMoved
	receipt.Delivery = delivery
	return receipt, nil
}

// handleOf returns the handle of the launched session. A session with no ID
// yet has its directory as the handle.
func handleOf(session launchedSession) string {
	if session.sessionID == "" {
		return session.dir
	}
	return records.Key{Harness: session.harness, SessionID: session.sessionID}.String()
}

// refuseTakenBranch refuses a branch that git has in a repository of plan.
// FindExisting knows only the branches of the session records.
func (d *dispatcher) refuseTakenBranch(plan Plan) *agentfeed.OpError {
	for _, repo := range plan.Place.Repos {
		if !d.seams.BranchExists(repo, plan.Place.Branch) {
			continue
		}

		refused := agentfeed.NewOpError(CodePlaceTaken, agentfeed.ClassRefused, "the repository "+strconv.Quote(repo)+" has the branch of this request already")
		refused.Hint = "use another name or another branch"
		return refused
	}
	return nil
}

// expectSession stores the launch of a harness that tells its session ID
// only after it starts, so the first session in the directory can claim the
// launch. The launch must be stored before the harness starts: a session that
// reports first claims nothing. It returns the ID of the stored launch; the
// ID is empty when the launch fixes the session ID.
func (d *dispatcher) expectSession(request dispatchRequest, launchData records.Launch) (launchID string, failed *agentfeed.OpError) {
	if d.fixesSessionID(request.plan.Harness) {
		return "", nil
	}

	pending := records.Pending{
		LaunchID: rand.Text(),
		Harness:  request.plan.Harness,
		Dir:      request.plan.Dir,
		Place:    request.plan.Place,
		Name:     request.plan.Name,
		Purpose:  request.args.Purpose,
		Task:     request.args.Task,
		Launch:   launchData,
	}

	ctx, cancel := d.recordContext()
	defer cancel()

	if err := d.seams.Launches.PutPending(ctx, pending); err != nil {
		return "", writeFailed(err, FailedState{Dir: request.plan.Dir})
	}
	return pending.LaunchID, nil
}

func (d *dispatcher) fixesSessionID(kind harness.Kind) bool {
	launched, err := d.seams.Harnesses.Get(kind)
	return err == nil && launched.Capabilities().SessionIDAtLaunch
}

func (d *dispatcher) dropPending(launchID string) {
	if launchID == "" {
		return
	}

	ctx, cancel := d.recordContext()
	defer cancel()

	if err := d.seams.Launches.DropPending(ctx, launchID); err != nil {
		d.seams.Logger.Warn("launch of a failed dispatch not removed", "launch_id", launchID, "err", err)
	}
}

// recordSession writes the record of a session whose ID the launch fixed.
func (d *dispatcher) recordSession(request dispatchRequest, launched launch.Result, launchData records.Launch) *agentfeed.OpError {
	ctx, cancel := d.recordContext()
	defer cancel()

	state := FailedState{Dir: launched.Dir, Created: true}
	update := records.LaunchUpdate{
		Harness:   request.plan.Harness,
		SessionID: launched.SessionID,
		Dir:       launched.Dir,
		Place:     request.plan.Place,
		Name:      request.plan.Name,
		Launch:    launchData,
	}
	recorded, err := d.seams.Launches.PutLaunch(ctx, update)
	if err != nil {
		return writeFailed(err, state)
	}

	link := request.args.linkUpdate()
	if link == (records.LinkUpdate{}) {
		return nil
	}
	if _, err := d.writer.Link(ctx, recorded.Key(), link); err != nil {
		return writeFailed(err, state)
	}
	return nil
}

// recordContext bounds one wait for the record writer. A job has no caller
// whose time it can use.
func (d *dispatcher) recordContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), d.seams.Limits.DispatchRecordTimeout)
}

// createAndLaunch makes the directory of request and launches the harness
// there. After the directory exists, the TUI learns about it, also when the
// launch fails.
func (d *dispatcher) createAndLaunch(request dispatchRequest) (launch.Result, *agentfeed.OpError) {
	launchInPlace := d.launchInWorktree
	if request.plan.Place.Kind == records.PlaceWorkspace {
		launchInPlace = d.launchInWorkspaceSession
	}

	launched, failed := launchInPlace(request)
	if launched.Dir == "" {
		return launched, failed
	}

	d.announce(launched.Dir, request.plan.Harness)
	if failed != nil {
		return launched, failed
	}
	return launched, d.checkLaunch(launched)
}

func (d *dispatcher) launchInWorktree(request dispatchRequest) (launch.Result, *agentfeed.OpError) {
	plan := request.plan

	launched, err := launch.CreateWorktree(d.seams.Backend, d.seams.Git, d.seams.Harnesses, launch.WorktreeRequest{
		Repo:       plan.Place.Repos[0],
		Branch:     plan.Place.Branch,
		Dest:       plan.Dir,
		Harness:    string(plan.Harness),
		Mode:       request.mode,
		Background: true,
		Spec:       request.spec(),
	})
	switch {
	case err == nil:
		return launched, nil
	case launched.Dir == "":
		return launched, createFailed(plan.Dir, err)
	}
	return launched, launchFailed(launched.Dir, err.Error())
}

// launchInWorkspaceSession holds the workspace lock for the create and the
// launch, as a create from a key of the TUI does.
func (d *dispatcher) launchInWorkspaceSession(request dispatchRequest) (launch.Result, *agentfeed.OpError) {
	plan := request.plan

	unlock := d.seams.LockWorkspaces()
	defer unlock()

	if failed := d.refuseTakenSession(plan); failed != nil {
		return launch.Result{}, failed
	}

	session, err := d.seams.AssembleSession(d.seams.Workspaces, plan.Place.Workspace, plan.Place.WorkspaceSession, string(plan.Harness))
	if err != nil {
		return launch.Result{}, createFailed(plan.Dir, err)
	}

	target := launch.Target{
		Dir:                  session.Dir,
		Name:                 plan.Place.Workspace + "/" + session.Name,
		Harness:              string(plan.Harness),
		HarnessAuthoritative: true,
	}
	launched, err := launch.Start(d.seams.Backend, d.seams.Harnesses, target, launch.Options{Mode: request.mode, Spec: request.spec()})
	if err != nil {
		return launched, launchFailed(session.Dir, err.Error())
	}
	return launched, nil
}

// refuseTakenSession refuses a session name that the workspace has already.
// Its directory can be gone, so FindExisting does not see it. The caller
// holds the workspace lock.
func (d *dispatcher) refuseTakenSession(plan Plan) *agentfeed.OpError {
	workspaces, err := d.loadWorkspaces()
	if err != nil {
		return createFailed(plan.Dir, err)
	}

	named, _ := workspace.FindByName(workspaces, plan.Place.Workspace)
	for _, session := range named.Sessions {
		if session.Name == plan.Place.WorkspaceSession {
			return placeTaken(Occupant{Handle: session.Dir, Dir: session.Dir, Name: session.Name})
		}
	}
	return nil
}

// announce tells the TUI about the new directory: the roster entry that a
// create from a key writes, and a new snapshot, so the model builds its rows
// again.
func (d *dispatcher) announce(dir string, kind harness.Kind) {
	entry := settings.RosterEntry{
		Dir:          dir,
		Harness:      string(kind),
		Provider:     string(kind),
		LastActivity: d.seams.Now(),
	}

	// As in the TUI, a full queue skips the entry: the next snapshot of a
	// live session writes it.
	select {
	case d.seams.Upserts <- entry:
	default:
	}

	d.seams.Republish()
}

// checkLaunch tells why a launch that the multiplexer accepted did not start
// the session. A multiplexer can show a new window only after a delay, and
// the pane takes the prompt file only when its command runs.
func (d *dispatcher) checkLaunch(launched launch.Result) *agentfeed.OpError {
	timeout := d.seams.Limits.DispatchLaunchCheck
	hasWindow := func() bool { return d.hasWindow(launched.Dir) }
	promptTaken := func() bool { return !fileExists(launched.PromptFile) }

	switch {
	case !launched.Launched:
		return launchFailed(launched.Dir, "the multiplexer started no command for the directory")
	case !eventually(timeout, hasWindow):
		return launchFailed(launched.Dir, "the multiplexer shows no window for the directory")
	case launched.PromptFile != "" && !eventually(timeout, promptTaken):
		return launchFailed(launched.Dir, "the window did not take the first prompt in time")
	}
	return nil
}

func (d *dispatcher) hasWindow(dir string) bool {
	_, err := d.seams.Backend.FindWindowByDir(dir)
	return err == nil
}

// eventually reports whether holds became true before timeout ended.
func eventually(timeout time.Duration, holds func() bool) bool {
	deadline := time.Now().Add(timeout)
	for {
		if holds() {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(launchCheckInterval)
	}
}

func dirExists(dir string) bool {
	info, err := os.Stat(dir)
	return err == nil && info.IsDir()
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return !errors.Is(err, os.ErrNotExist)
}

const dispatchFailedHint = "nothing is rolled back; error.state tells whether the directory exists"

func createFailed(dir string, err error) *agentfeed.OpError {
	return failedWithState(CodeCreateFailed, "cannot create the directory of the session: "+err.Error(), dispatchFailedHint, FailedState{Dir: dir})
}

// launchFailed is the error of a launch in a directory that exists.
func launchFailed(dir, reason string) *agentfeed.OpError {
	return failedWithState(CodeLaunchFailed, "cannot launch the session: "+reason, dispatchFailedHint, FailedState{Dir: dir, Created: true})
}

func writeFailed(err error, state FailedState) *agentfeed.OpError {
	return failedWithState(CodeWriteFailed, "cannot write the record of the session: "+err.Error(), dispatchFailedHint, state)
}

// failedWithState is the error of an operation that failed part way. state
// tells what exists after it, and hint tells how to read state.
func failedWithState(code, message, hint string, state any) *agentfeed.OpError {
	failed := agentfeed.NewOpError(code, agentfeed.ClassFailed, message)
	failed.Hint = hint

	// Each state of this package holds strings and bools, so the encoding
	// cannot fail.
	if encoded, err := json.Marshal(state); err == nil {
		failed.State = encoded
	}
	return failed
}
