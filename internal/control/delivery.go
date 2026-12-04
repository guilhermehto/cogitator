package control

import (
	"os"
	"sync"
	"time"

	"github.com/guilhermehto/cogitator/internal/claudecode"
	"github.com/guilhermehto/cogitator/internal/codex"
	"github.com/guilhermehto/cogitator/internal/config"
	"github.com/guilhermehto/cogitator/internal/harness"
	"github.com/guilhermehto/cogitator/internal/installkit"
	"github.com/guilhermehto/cogitator/internal/provider"
	"github.com/guilhermehto/cogitator/internal/records"
)

// The reasons of a first prompt whose delivery is unconfirmed.
const (
	// UnconfirmedTimeout means that the session did not report the prompt in
	// the delivery wait. A trust dialog of the harness holds a prompt so.
	UnconfirmedTimeout = "timeout"
	// UnconfirmedHooksNotInstalled means that the harness has no cogitator
	// hooks, so its sessions report nothing.
	UnconfirmedHooksNotInstalled = "hooks_not_installed"
)

// TurnTee is the turn sink of the hook providers. It passes each turn event
// to the record store, and then to the dispatches that wait for the first
// prompt of their session.
type TurnTee struct {
	store provider.TurnSink

	mu      sync.Mutex
	watches map[*turnWatch]struct{}
}

var _ provider.TurnSink = (*TurnTee)(nil)

// NewTurnTee returns a tee in front of store.
func NewTurnTee(store provider.TurnSink) *TurnTee {
	return &TurnTee{store: store, watches: map[*turnWatch]struct{}{}}
}

// Turn never blocks: the store queues the event, and a watch keeps it until
// its dispatch reads it.
func (t *TurnTee) Turn(event provider.TurnEvent) {
	// The store gets the event first, so its write for the event is queued
	// before the write of a dispatch that the event wakes.
	t.store.Turn(event)

	t.mu.Lock()
	defer t.mu.Unlock()

	for watch := range t.watches {
		watch.add(event)
	}
}

// watch returns a watch that gets each turn event from now on, until stop.
func (t *TurnTee) watch() (watch *turnWatch, stop func()) {
	watch = &turnWatch{arrived: make(chan struct{}, 1)}

	t.mu.Lock()
	defer t.mu.Unlock()

	t.watches[watch] = struct{}{}
	return watch, func() {
		t.mu.Lock()
		defer t.mu.Unlock()

		delete(t.watches, watch)
	}
}

// turnWatch keeps the turn events for one dispatch, which reads them on its
// own goroutine.
type turnWatch struct {
	mu     sync.Mutex
	events []provider.TurnEvent
	// arrived holds a value while events has an event that the dispatch did
	// not take.
	arrived chan struct{}
}

func (w *turnWatch) add(event provider.TurnEvent) {
	w.mu.Lock()
	w.events = append(w.events, event)
	w.mu.Unlock()

	select {
	case w.arrived <- struct{}{}:
	default:
	}
}

func (w *turnWatch) take() []provider.TurnEvent {
	w.mu.Lock()
	defer w.mu.Unlock()

	events := w.events
	w.events = nil
	return events
}

// launchedSession is what the turn events tell about the session of one
// launch.
type launchedSession struct {
	harness    harness.Kind
	dir        string
	launchedAt time.Time
	// sessionID is the ID that the launch fixed. For a harness that chooses
	// its own ID, it is empty until the first interactive session in dir
	// reports after launchedAt: that session is the one of the launch, as for
	// the record store, which gives it the pending launch.
	sessionID string
	started   bool
	// promptAt is when the session took its first prompt, or zero.
	promptAt time.Time
}

func (s launchedSession) tookPrompt() bool {
	return !s.promptAt.IsZero()
}

// observe reads one turn event. seenAt is the time of an event that has none.
func (s *launchedSession) observe(event provider.TurnEvent, seenAt time.Time) {
	at := event.At
	if at.IsZero() {
		at = seenAt
	}
	if !s.sent(event, at) {
		return
	}

	// Each event of the session tells that it runs, also when its start
	// event is lost.
	s.sessionID = event.SessionID
	s.started = true
	if event.Kind == provider.TurnPrompt && !s.tookPrompt() {
		s.promptAt = at
	}
}

// sent tells whether the session of the launch sent event.
func (s launchedSession) sent(event provider.TurnEvent, at time.Time) bool {
	isInteractive := records.Classify(event.Harness, event.Source, event.TranscriptPath) == records.ClassInteractive
	if event.Harness != s.harness || !isInteractive {
		return false
	}

	if s.sessionID != "" {
		return event.SessionID == s.sessionID
	}
	return !at.Before(s.launchedAt) && samePath(event.Dir, s.dir)
}

// deliveryWatch is the wait of one dispatch for its first prompt.
type deliveryWatch struct {
	// settled is the delivery of a dispatch that waits for no event. It is
	// nil for a dispatch that waits: turns then keeps the events for it.
	settled *Delivery
	turns   *turnWatch
	stop    func()
}

func settledDelivery(delivery Delivery) deliveryWatch {
	return deliveryWatch{settled: &delivery, stop: func() {}}
}

// watchDelivery starts to keep the turn events for request. It runs before
// the launch, because the session can report while the launch checks run.
func (d *dispatcher) watchDelivery(request dispatchRequest) deliveryWatch {
	switch {
	case request.args.Prompt == "":
		return settledDelivery(Delivery{State: records.DeliveryNone})
	case d.seams.HooksMissing(request.plan.Harness):
		return settledDelivery(Delivery{State: records.DeliveryUnconfirmed, Reason: UnconfirmedHooksNotInstalled})
	}

	turns, stop := d.seams.Turns.watch()
	return deliveryWatch{turns: turns, stop: stop}
}

// confirmDelivery waits until session reports its first prompt, for the
// delivery wait at most. It returns session with what its events told. It
// sends nothing to the session and starts nothing again.
func (d *dispatcher) confirmDelivery(watch deliveryWatch, session launchedSession) (Delivery, launchedSession) {
	if watch.settled != nil {
		return *watch.settled, session
	}

	waitStart := d.seams.Now()
	waitEnd := d.seams.After(d.seams.Limits.DispatchDeliveryWait)

	waitEnded := false
	for !session.tookPrompt() && !waitEnded {
		select {
		case <-watch.turns.arrived:
			for _, event := range watch.turns.take() {
				session.observe(event, d.seams.Now())
			}
		case <-waitEnd:
			waitEnded = true
		}
	}

	delivery := Delivery{
		State:          records.DeliveryDelivered,
		SessionStarted: session.started,
		WaitedMS:       d.seams.Now().Sub(waitStart).Milliseconds(),
	}
	if !session.tookPrompt() {
		delivery.State = records.DeliveryUnconfirmed
		delivery.Reason = UnconfirmedTimeout
	}
	return delivery, session
}

// recordDelivery writes into the record of session that it took the first
// prompt. A failure goes to the log only: the session runs with the prompt,
// and the receipt tells so.
func (d *dispatcher) recordDelivery(request dispatchRequest, session launchedSession, launchData records.Launch) {
	ctx, cancel := d.recordContext()
	defer cancel()

	launchData.Delivery = records.DeliveryDelivered
	launchData.DeliveryAt = session.promptAt
	update := records.LaunchUpdate{
		Harness:   session.harness,
		SessionID: session.sessionID,
		Dir:       session.dir,
		Name:      request.plan.Name,
		Launch:    launchData,
	}

	if _, err := d.seams.Launches.PutLaunch(ctx, update); err != nil {
		d.seams.Logger.Warn("delivery of a first prompt not recorded", "dir", session.dir, "harness", string(session.harness), "err", err)
	}
}

// hooksMissingIn returns the check that the hooks of a harness are absent
// from the harness homes of cfg.
func hooksMissingIn(cfg *config.Config) func(kind harness.Kind) bool {
	return func(kind harness.Kind) bool {
		binary, err := os.Executable()
		if err != nil {
			return false
		}

		var status installkit.Status
		switch kind {
		case harness.KindClaudeCode:
			status, err = claudecode.CheckHooks(cfg.ClaudeCodeHome, binary)
		case harness.KindCodex:
			status, err = codex.CheckHooks(cfg.CodexHome, binary)
		default:
			// A harness with no hook provider reports no turn.
			return true
		}

		// A hook file that cannot be read tells nothing, so the dispatch waits.
		return err == nil && status.State == installkit.Missing
	}
}
