package control_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/guilhermehto/cogitator/internal/agentfeed"
	"github.com/guilhermehto/cogitator/internal/claudecode"
	"github.com/guilhermehto/cogitator/internal/config"
	"github.com/guilhermehto/cogitator/internal/control"
	"github.com/guilhermehto/cogitator/internal/harness"
	"github.com/guilhermehto/cogitator/internal/provider"
	"github.com/guilhermehto/cogitator/internal/records"
)

// answerWait is how long a test waits for a job on another goroutine.
const answerWait = 10 * time.Second

var deliveryWait = config.Default().DispatchDeliveryWait

// fakeClock is a clock that only a test moves. A timer fires when the test
// moves the clock to the time of the timer.
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []fakeTimer
	waits  []time.Duration
	// armed gets a value for each timer that After made.
	armed chan struct{}
}

type fakeTimer struct {
	at   time.Time
	fire chan time.Time
}

func newFakeClock(start time.Time) *fakeClock {
	return &fakeClock{now: start, armed: make(chan struct{}, 16)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.now
}

func (c *fakeClock) After(wait time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	timer := fakeTimer{at: c.now.Add(wait), fire: make(chan time.Time, 1)}
	c.timers = append(c.timers, timer)
	c.waits = append(c.waits, wait)
	c.armed <- struct{}{}
	return timer.fire
}

func (c *fakeClock) advance(step time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.now = c.now.Add(step)

	var later []fakeTimer
	for _, timer := range c.timers {
		if timer.at.After(c.now) {
			later = append(later, timer)
			continue
		}
		timer.fire <- c.now
	}
	c.timers = later
}

// awaitDeliveryWait returns when a dispatch started to wait for its first
// prompt: the delivery wait is the only timer of a dispatch on this clock.
func (c *fakeClock) awaitDeliveryWait(t *testing.T) {
	t.Helper()

	select {
	case <-c.armed:
	case <-time.After(answerWait):
		t.Fatal("no dispatch started to wait for its first prompt")
	}
}

// requestedWaits returns the time of each timer that the clock made.
func (c *fakeClock) requestedWaits() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()

	return slices.Clone(c.waits)
}

// countingSink counts the turn events that it gets and passes each one on to
// next, if there is one.
type countingSink struct {
	next provider.TurnSink

	mu    sync.Mutex
	turns int
}

func (s *countingSink) Turn(event provider.TurnEvent) {
	s.mu.Lock()
	s.turns++
	s.mu.Unlock()

	if s.next != nil {
		s.next.Turn(event)
	}
}

func (s *countingSink) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.turns
}

func withHooks() dispatchSetup {
	return func(app *dispatchTUI, _ *control.DispatchOptions) {
		app.hooksInstalled = true
	}
}

// withHookFilesIn makes the service read the hook file of Claude Code in
// claudeHome, as the TUI does, in place of the fake check.
func withHookFilesIn(claudeHome string) dispatchSetup {
	return func(_ *dispatchTUI, opts *control.DispatchOptions) {
		opts.HooksMissing = nil
		opts.Limits.ClaudeCodeHome = claudeHome
	}
}

// startDispatch runs a dispatch on its own goroutine, so the test can play
// the session of the dispatch. The function that it returns waits for the
// receipt.
func (app *dispatchTUI) startDispatch(t *testing.T, args control.DispatchArgs) (awaitReceipt func() control.Receipt) {
	t.Helper()

	type answer struct {
		result any
		failed *agentfeed.OpError
	}
	encoded := encodeArgs(t, args)
	answers := make(chan answer, 1)
	go func() {
		result, failed := app.service.Call(t.Context(), control.OpDispatch, encoded, "")
		answers <- answer{result: result, failed: failed}
	}()

	return func() control.Receipt {
		t.Helper()

		select {
		case got := <-answers:
			receipt, failed := receiptOf(t, got.result, got.failed)
			if failed != nil {
				t.Fatalf("dispatch: %+v", failed)
			}
			return receipt
		case <-time.After(answerWait):
			t.Fatal("the dispatch gave no receipt")
			return control.Receipt{}
		}
	}
}

// launchedSessionID returns the session ID that the launch of the one window
// fixed.
func (app *dispatchTUI) launchedSessionID(t *testing.T) string {
	t.Helper()

	windows := app.mux.opened()
	if len(windows) != 1 {
		t.Fatalf("windows = %+v, want one", windows)
	}

	sessionID := sessionIDOf(windows[0])
	if sessionID == "" {
		t.Fatalf("window command = %q, want a session ID", windows[0].argv)
	}
	return sessionID
}

// sessionIDOf returns the session ID in the command of window, or "".
func sessionIDOf(window openedWindow) string {
	flag := slices.Index(window.argv, "--session-id")
	if flag < 0 || flag+1 >= len(window.argv) {
		return ""
	}
	return window.argv[flag+1]
}

// turnOf is a turn event of an interactive session, at the time of the
// clock, as a hook provider sends it.
func (app *dispatchTUI) turnOf(kind harness.Kind, sessionID, dir string, turn provider.TurnKind) provider.TurnEvent {
	event := provider.TurnEvent{
		Harness:        kind,
		SessionID:      sessionID,
		Dir:            dir,
		TranscriptPath: "/transcripts/" + sessionID + ".jsonl",
		Source:         "cli",
		Kind:           turn,
		At:             app.clock.Now(),
	}
	if turn == provider.TurnPrompt {
		event.Text = markerPrompt
	}
	return event
}

func (app *dispatchTUI) launchOfRecord(t *testing.T, kind harness.Kind, sessionID string) records.Launch {
	t.Helper()

	rec, exists, err := app.files.Get(kind, sessionID)
	if err != nil || !exists {
		t.Fatalf("record file of the session: exists = %v, err = %v", exists, err)
	}
	return rec.Launch
}

func (app *dispatchTUI) assertOneLaunchAndNoInput(t *testing.T) {
	t.Helper()

	if windows, prompts := app.mux.opened(), app.mux.takenPrompts(); len(windows) != 1 || len(prompts) != 1 || app.mux.selectCalls() != 0 {
		t.Errorf("windows = %d, prompts taken = %d, select calls = %d, want one launch and no second try",
			len(windows), len(prompts), app.mux.selectCalls())
	}
}

func TestDispatch_ReportsTheFirstPromptAsDeliveredWhenTheSessionTakesIt(t *testing.T) {
	app := startDispatchTUI(t, newPlaceSite(t), withHooks())
	dir := filepath.Join(app.site.worktreeRoot, "web-PAY-12")

	awaitReceipt := app.startDispatch(t, tokenDispatch(app.site))
	app.clock.awaitDeliveryWait(t)
	sessionID := app.launchedSessionID(t)
	app.turns.Turn(app.turnOf(harness.KindClaudeCode, sessionID, dir, provider.TurnStart))
	app.clock.advance(2 * time.Second)
	app.turns.Turn(app.turnOf(harness.KindClaudeCode, sessionID, dir, provider.TurnPrompt))
	receipt := awaitReceipt()

	wantDelivery := control.Delivery{State: records.DeliveryDelivered, SessionStarted: true, WaitedMS: 2000}
	if receipt.Delivery != wantDelivery || receipt.SessionID != sessionID || receipt.Handle != "claude-code:"+sessionID {
		t.Errorf("receipt = %s, want the session %s with the delivery %+v", encodeReceipt(t, receipt), sessionID, wantDelivery)
	}

	wantLaunch := records.Launch{
		Key:         "task:beads:beads-abc",
		At:          now,
		PromptBytes: len(markerPrompt),
		Delivery:    records.DeliveryDelivered,
		DeliveryAt:  now.Add(2 * time.Second),
	}
	if launch := app.launchOfRecord(t, harness.KindClaudeCode, sessionID); launch != wantLaunch {
		t.Errorf("launch of the record = %+v, want %+v", launch, wantLaunch)
	}
	app.assertOneLaunchAndNoInput(t)
}

func TestDispatch_CountsAPromptThatTheSessionTakesBeforeTheLaunchChecksEnd(t *testing.T) {
	app := startDispatchTUI(t, newPlaceSite(t), withHooks())
	dir := filepath.Join(app.site.worktreeRoot, "web-PAY-12")
	app.mux.onOpen = func(window openedWindow) {
		app.turns.Turn(app.turnOf(harness.KindClaudeCode, sessionIDOf(window), dir, provider.TurnPrompt))
	}

	receipt := app.startDispatch(t, tokenDispatch(app.site))()

	wantDelivery := control.Delivery{State: records.DeliveryDelivered, SessionStarted: true}
	if receipt.Delivery != wantDelivery {
		t.Errorf("delivery = %+v, want %+v", receipt.Delivery, wantDelivery)
	}
	if launch := app.launchOfRecord(t, harness.KindClaudeCode, receipt.SessionID); launch.Delivery != records.DeliveryDelivered || launch.Key != receipt.Key {
		t.Errorf("launch of the record = %+v, want the launch of the dispatch with the prompt delivered", launch)
	}
}

func TestDispatch_ReportsAFirstPromptThatDidNotArriveInTheDeliveryWaitAsUnconfirmed(t *testing.T) {
	cases := []struct {
		name           string
		sessionReports []provider.TurnKind
		wantStarted    bool
	}{
		{name: "the session reports nothing"},
		{name: "the session starts and takes no prompt", sessionReports: []provider.TurnKind{provider.TurnStart}, wantStarted: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app := startDispatchTUI(t, newPlaceSite(t), withHooks())
			dir := filepath.Join(app.site.worktreeRoot, "web-PAY-12")

			awaitReceipt := app.startDispatch(t, tokenDispatch(app.site))
			app.clock.awaitDeliveryWait(t)
			sessionID := app.launchedSessionID(t)
			for _, turn := range tc.sessionReports {
				app.turns.Turn(app.turnOf(harness.KindClaudeCode, sessionID, dir, turn))
			}
			app.clock.advance(deliveryWait)
			receipt := awaitReceipt()

			wantDelivery := control.Delivery{
				State:          records.DeliveryUnconfirmed,
				Reason:         control.UnconfirmedTimeout,
				SessionStarted: tc.wantStarted,
				WaitedMS:       45000,
			}
			if receipt.Outcome != control.OutcomeCreated || receipt.Delivery != wantDelivery {
				t.Errorf("receipt = %s, want a created session with the delivery %+v", encodeReceipt(t, receipt), wantDelivery)
			}
			if waits := app.clock.requestedWaits(); !slices.Equal(waits, []time.Duration{45 * time.Second}) {
				t.Errorf("waits of the dispatch = %v, want one of 45 seconds", waits)
			}

			launch := app.launchOfRecord(t, harness.KindClaudeCode, sessionID)
			if launch.Delivery != records.DeliveryUnconfirmed || !launch.DeliveryAt.IsZero() {
				t.Errorf("launch of the record = %+v, want unconfirmed with no delivery time", launch)
			}
			app.assertOneLaunchAndNoInput(t)
		})
	}
}

func TestDispatch_DoesNotWaitForTheFirstPromptWhenTheHarnessHasNoHooks(t *testing.T) {
	app := startDispatchTUI(t, newPlaceSite(t))

	receipt := app.mustDispatch(t, tokenDispatch(app.site))

	wantDelivery := control.Delivery{State: records.DeliveryUnconfirmed, Reason: control.UnconfirmedHooksNotInstalled}
	if receipt.Delivery != wantDelivery {
		t.Errorf("delivery = %+v, want %+v", receipt.Delivery, wantDelivery)
	}
	if waits := app.clock.requestedWaits(); len(waits) != 0 {
		t.Errorf("waits of the dispatch = %v, want none", waits)
	}
	if launch := app.launchOfRecord(t, harness.KindClaudeCode, receipt.SessionID); launch.Delivery != records.DeliveryUnconfirmed {
		t.Errorf("launch of the record = %+v, want unconfirmed", launch)
	}
}

func TestDispatch_ReadsTheHookFileOfTheHarnessHome(t *testing.T) {
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	wiredHome := t.TempDir()
	if _, err := claudecode.InstallHooks(wiredHome, binary, false); err != nil {
		t.Fatal(err)
	}

	t.Run("a home with no hooks gives no wait", func(t *testing.T) {
		app := startDispatchTUI(t, newPlaceSite(t), withHookFilesIn(t.TempDir()))

		receipt := app.mustDispatch(t, tokenDispatch(app.site))

		if receipt.Delivery.Reason != control.UnconfirmedHooksNotInstalled || len(app.clock.requestedWaits()) != 0 {
			t.Errorf("delivery = %+v, waits = %v, want hooks_not_installed and no wait", receipt.Delivery, app.clock.requestedWaits())
		}
	})

	t.Run("a home with the hooks gives a wait", func(t *testing.T) {
		app := startDispatchTUI(t, newPlaceSite(t), withHookFilesIn(wiredHome))

		awaitReceipt := app.startDispatch(t, tokenDispatch(app.site))
		app.clock.awaitDeliveryWait(t)
		app.clock.advance(deliveryWait)

		if receipt := awaitReceipt(); receipt.Delivery.Reason != control.UnconfirmedTimeout {
			t.Errorf("delivery = %+v, want the reason timeout", receipt.Delivery)
		}
	})
}

func TestDispatch_FailsInATUIWithNoTurnTee(t *testing.T) {
	withoutTee := func(_ *dispatchTUI, opts *control.DispatchOptions) { opts.Turns = nil }
	app := startDispatchTUI(t, newPlaceSite(t), withHooks(), withoutTee)

	_, failed := app.dispatch(t, context.Background(), tokenDispatch(app.site))

	assertError(t, failed, control.CodeInternal, agentfeed.ClassFailed)
	app.assertNothingCreated(t)
}

func TestDispatch_ReportsNoDeliveryForASessionWithNoPrompt(t *testing.T) {
	app := startDispatchTUI(t, newPlaceSite(t), withHooks())

	receipt := app.mustDispatch(t, control.DispatchArgs{Name: "PAY-12", Repos: []string{app.site.web}})

	if want := (control.Delivery{State: records.DeliveryNone}); receipt.Delivery != want {
		t.Errorf("delivery = %+v, want %+v", receipt.Delivery, want)
	}
	if waits := app.clock.requestedWaits(); len(waits) != 0 {
		t.Errorf("waits of the dispatch = %v, want none", waits)
	}
}

func TestDispatch_GivesTheCodexSessionThatTakesTheFirstPromptItsPendingLaunch(t *testing.T) {
	const sessionID = "0199a213-codex-session"
	app := startDispatchTUI(t, newPlaceSite(t), withHooks())
	dir := filepath.Join(app.site.worktreeRoot, "web-PAY-12")
	request := tokenDispatch(app.site)
	request.Harness = string(harness.KindCodex)

	awaitReceipt := app.startDispatch(t, request)
	app.clock.awaitDeliveryWait(t)
	app.clock.advance(3 * time.Second)
	app.turns.Turn(app.turnOf(harness.KindCodex, sessionID, dir, provider.TurnStart))
	app.clock.advance(2 * time.Second)
	app.turns.Turn(app.turnOf(harness.KindCodex, sessionID, dir, provider.TurnPrompt))
	receipt := awaitReceipt()

	wantDelivery := control.Delivery{State: records.DeliveryDelivered, SessionStarted: true, WaitedMS: 5000}
	if receipt.SessionID != sessionID || receipt.Handle != "codex:"+sessionID || receipt.Delivery != wantDelivery {
		t.Errorf("receipt = %s, want the session %s with the delivery %+v", encodeReceipt(t, receipt), sessionID, wantDelivery)
	}

	rec, exists, err := app.files.Get(harness.KindCodex, sessionID)
	if err != nil || !exists {
		t.Fatalf("record file of the session: exists = %v, err = %v", exists, err)
	}
	wantLaunch := records.Launch{
		Key:         "task:beads:beads-abc",
		At:          now,
		PromptBytes: len(markerPrompt),
		Delivery:    records.DeliveryDelivered,
		DeliveryAt:  now.Add(5 * time.Second),
	}
	if rec.Name != "PAY-12" || rec.Task != tokenTask || rec.Purpose != "Move the tokens to the new store" ||
		rec.Origin != records.OriginDispatch || rec.Dir != dir || rec.Branch != "PAY-12" || rec.Launch != wantLaunch {
		t.Errorf("record = %+v, want the name, the task, the purpose and the place of the launch, and the launch %+v", rec, wantLaunch)
	}
	if launches, _ := app.files.Pending(); len(launches) != 0 {
		t.Errorf("pending launches = %+v, want none: the session claimed the launch", launches)
	}
}

func TestDispatch_DoesNotCountTheTurnsOfAnotherSession(t *testing.T) {
	cases := []struct {
		name    string
		harness harness.Kind
		// strayTurn returns the prompt of a session that the dispatch did not
		// launch.
		strayTurn func(app *dispatchTUI, dir string) provider.TurnEvent
	}{
		{
			name:    "a Codex session that reported in the directory before the launch",
			harness: harness.KindCodex,
			strayTurn: func(app *dispatchTUI, dir string) provider.TurnEvent {
				event := app.turnOf(harness.KindCodex, "0188-older-session", dir, provider.TurnPrompt)
				event.At = now.Add(-time.Minute)
				return event
			},
		},
		{
			name:    "a Codex session in another directory",
			harness: harness.KindCodex,
			strayTurn: func(app *dispatchTUI, _ string) provider.TurnEvent {
				return app.turnOf(harness.KindCodex, "0199-other-dir", app.site.web, provider.TurnPrompt)
			},
		},
		{
			name:    "the hidden title session of Codex in the directory",
			harness: harness.KindCodex,
			strayTurn: func(app *dispatchTUI, dir string) provider.TurnEvent {
				event := app.turnOf(harness.KindCodex, "0199-title-session", dir, provider.TurnPrompt)
				event.TranscriptPath = ""
				return event
			},
		},
		{
			name:    "a Claude Code session in the directory of a Codex launch",
			harness: harness.KindCodex,
			strayTurn: func(app *dispatchTUI, dir string) provider.TurnEvent {
				return app.turnOf(harness.KindClaudeCode, "claude-in-codex-dir", dir, provider.TurnPrompt)
			},
		},
		{
			name:    "a Claude Code session with another ID in the directory",
			harness: harness.KindClaudeCode,
			strayTurn: func(app *dispatchTUI, dir string) provider.TurnEvent {
				return app.turnOf(harness.KindClaudeCode, "another-session", dir, provider.TurnPrompt)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app := startDispatchTUI(t, newPlaceSite(t), withHooks())
			dir := filepath.Join(app.site.worktreeRoot, "web-PAY-12")
			request := control.DispatchArgs{Name: "PAY-12", Repos: []string{app.site.web}, Harness: string(tc.harness), Prompt: markerPrompt}

			awaitReceipt := app.startDispatch(t, request)
			app.clock.awaitDeliveryWait(t)
			app.turns.Turn(tc.strayTurn(app, dir))
			app.clock.advance(deliveryWait)
			receipt := awaitReceipt()

			wantDelivery := control.Delivery{State: records.DeliveryUnconfirmed, Reason: control.UnconfirmedTimeout, WaitedMS: 45000}
			if receipt.Delivery != wantDelivery {
				t.Errorf("delivery = %+v, want %+v", receipt.Delivery, wantDelivery)
			}
			if tc.harness == harness.KindCodex && (receipt.SessionID != "" || receipt.Handle != dir) {
				t.Errorf("receipt = %s, want no session ID and the directory as the handle", encodeReceipt(t, receipt))
			}
		})
	}
}

func TestDispatch_GivesPendingWhileItWaitsForTheFirstPromptAndTheReceiptLater(t *testing.T) {
	app := startDispatchTUI(t, newPlaceSite(t), withHooks())
	dir := filepath.Join(app.site.worktreeRoot, "web-PAY-12")
	request := tokenDispatch(app.site)

	_, failed := app.dispatch(t, tooShort(t), request)
	assertError(t, failed, control.CodePending, agentfeed.ClassRetry)

	app.clock.awaitDeliveryWait(t)
	sessionID := app.launchedSessionID(t)
	app.turns.Turn(app.turnOf(harness.KindClaudeCode, sessionID, dir, provider.TurnPrompt))
	receipt := app.mustDispatch(t, request)

	if receipt.Outcome != control.OutcomeCreated || receipt.SessionID != sessionID || receipt.Delivery.State != records.DeliveryDelivered {
		t.Errorf("receipt = %s, want the created session %s with the prompt delivered", encodeReceipt(t, receipt), sessionID)
	}
	app.assertOneLaunchAndNoInput(t)
}

// sendTurns sends count turn events of a session that no dispatch launched,
// and fails when the tee does not take them at once.
func sendTurns(t *testing.T, tee *control.TurnTee, count int) {
	t.Helper()

	sent := make(chan struct{})
	go func() {
		defer close(sent)

		for range count {
			tee.Turn(provider.TurnEvent{Harness: harness.KindClaudeCode, SessionID: "unrelated", Source: "sdk-cli", Kind: provider.TurnReply})
		}
	}()

	select {
	case <-sent:
	case <-time.After(answerWait):
		t.Fatal("the tee blocked its sender")
	}
}

func TestTurnTee_PassesEachTurnToTheStoreWhenNoDispatchWaits(t *testing.T) {
	store := &countingSink{}
	tee := control.NewTurnTee(store)

	sendTurns(t, tee, 1000)

	if got := store.count(); got != 1000 {
		t.Errorf("turns that reached the store = %d, want 1000", got)
	}
}

func TestTurnTee_PassesEachTurnToTheStoreAndWakesTheDispatchThatWaits(t *testing.T) {
	app := startDispatchTUI(t, newPlaceSite(t), withHooks())
	dir := filepath.Join(app.site.worktreeRoot, "web-PAY-12")

	awaitReceipt := app.startDispatch(t, tokenDispatch(app.site))
	app.clock.awaitDeliveryWait(t)
	sendTurns(t, app.turns, 1000)
	app.turns.Turn(app.turnOf(harness.KindClaudeCode, app.launchedSessionID(t), dir, provider.TurnPrompt))
	receipt := awaitReceipt()

	if got := app.sink.count(); got != 1001 {
		t.Errorf("turns that reached the store = %d, want 1001", got)
	}
	if receipt.Delivery.State != records.DeliveryDelivered {
		t.Errorf("delivery = %+v, want delivered", receipt.Delivery)
	}
}
