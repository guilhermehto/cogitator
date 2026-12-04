package codex_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/guilhermehto/cogitator/internal/codex"
	"github.com/guilhermehto/cogitator/internal/harness"
	"github.com/guilhermehto/cogitator/internal/hookipc"
	"github.com/guilhermehto/cogitator/internal/provider"
	"github.com/guilhermehto/cogitator/internal/records"
)

// shortXDGDir creates a short directory path suitable for use as XDG_RUNTIME_DIR
// so that the resulting socket path stays within macOS's 104-char sun_path limit.
func shortXDGDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "cog-xdg")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// TestHookSocketPath_Consistency verifies that repeated calls return the same
// path and that the path contains the expected filename.
func TestHookSocketPath_Consistency(t *testing.T) {
	first := codex.HookSocketPath()
	second := codex.HookSocketPath()
	if first != second {
		t.Errorf("HookSocketPath() not stable: %q != %q", first, second)
	}
	if !strings.HasSuffix(first, "cogitator-codex-hook.sock") {
		t.Errorf("HookSocketPath() = %q, want suffix cogitator-codex-hook.sock", first)
	}
}

// TestHookSocketPath_XDGRuntimeDir verifies that $XDG_RUNTIME_DIR is preferred
// over os.TempDir() when set.
func TestHookSocketPath_XDGRuntimeDir(t *testing.T) {
	dir := shortXDGDir(t)
	t.Setenv("XDG_RUNTIME_DIR", dir)

	got := codex.HookSocketPath()
	want := filepath.Join(dir, "cogitator-codex-hook.sock")
	if got != want {
		t.Errorf("HookSocketPath() = %q, want %q", got, want)
	}
}

// TestHookSocketPath_TempDirFallback verifies that os.TempDir() is used when
// $XDG_RUNTIME_DIR is unset.
func TestHookSocketPath_TempDirFallback(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "")

	got := codex.HookSocketPath()
	want := filepath.Join(os.TempDir(), "cogitator-codex-hook.sock")
	if got != want {
		t.Errorf("HookSocketPath() = %q, want %q", got, want)
	}
}

// TestParseHookEvent_EventMapping verifies that the defensive parser maps
// known event names (both PascalCase and snake_case) to their canonical form
// and extracts session_id and cwd from multiple candidate field names.
func TestParseHookEvent_EventMapping(t *testing.T) {
	tests := []struct {
		name          string
		json          string
		wantEvent     string
		wantSessionID string
		wantCWD       string
		wantIsError   bool
	}{
		{
			name:          "SessionStart PascalCase",
			json:          `{"hook_event_name":"SessionStart","session_id":"s1","cwd":"/tmp/a"}`,
			wantEvent:     "session_start",
			wantSessionID: "s1",
			wantCWD:       "/tmp/a",
		},
		{
			name:          "session_start snake_case",
			json:          `{"hook_event_name":"session_start","session_id":"s2","cwd":"/tmp/b"}`,
			wantEvent:     "session_start",
			wantSessionID: "s2",
			wantCWD:       "/tmp/b",
		},
		{
			name:          "Stop → stopped",
			json:          `{"hook_event_name":"Stop","session_id":"s3"}`,
			wantEvent:     "stopped",
			wantSessionID: "s3",
		},
		{
			name:          "stopped snake_case",
			json:          `{"hook_event_name":"stopped","session_id":"s4"}`,
			wantEvent:     "stopped",
			wantSessionID: "s4",
		},
		{
			name:          "SessionEnd PascalCase",
			json:          `{"hook_event_name":"SessionEnd","session_id":"s14","cwd":"/tmp/e","reason":"other"}`,
			wantEvent:     "session_end",
			wantSessionID: "s14",
			wantCWD:       "/tmp/e",
		},
		{
			name:          "session_end snake_case",
			json:          `{"hook_event_name":"session_end","session_id":"s15"}`,
			wantEvent:     "session_end",
			wantSessionID: "s15",
		},
		{
			name:          "PermissionRequest PascalCase",
			json:          `{"hook_event_name":"PermissionRequest","session_id":"s5","cwd":"/tmp/c"}`,
			wantEvent:     "permission_request",
			wantSessionID: "s5",
			wantCWD:       "/tmp/c",
		},
		{
			name:          "permission_request snake_case",
			json:          `{"hook_event_name":"permission_request","session_id":"s6"}`,
			wantEvent:     "permission_request",
			wantSessionID: "s6",
		},
		{
			name:          "event field fallback",
			json:          `{"event":"UserPromptSubmit","session_id":"s7"}`,
			wantEvent:     "user_prompt_submit",
			wantSessionID: "s7",
		},
		{
			name:          "type field fallback",
			json:          `{"type":"PreToolUse","session_id":"s8"}`,
			wantEvent:     "pre_tool_use",
			wantSessionID: "s8",
		},
		{
			name:          "sessionId camelCase fallback",
			json:          `{"hook_event_name":"PostToolUse","sessionId":"s9"}`,
			wantEvent:     "post_tool_use",
			wantSessionID: "s9",
		},
		{
			name:          "id fallback for session id",
			json:          `{"hook_event_name":"Notification","id":"s10"}`,
			wantEvent:     "notification",
			wantSessionID: "s10",
		},
		{
			name:          "directory fallback for cwd",
			json:          `{"hook_event_name":"SessionStart","session_id":"s11","directory":"/tmp/d"}`,
			wantEvent:     "session_start",
			wantSessionID: "s11",
			wantCWD:       "/tmp/d",
		},
		{
			name:          "error indicator",
			json:          `{"hook_event_name":"SessionStart","session_id":"s12","error":"something went wrong"}`,
			wantEvent:     "session_start",
			wantSessionID: "s12",
			wantIsError:   true,
		},
		{
			name:          "unknown event name passes through",
			json:          `{"hook_event_name":"SomeFutureEvent","session_id":"s13"}`,
			wantEvent:     "SomeFutureEvent",
			wantSessionID: "s13",
		},
		{
			name:      "empty JSON is graceful",
			json:      `{}`,
			wantEvent: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ev, err := codex.ParseHookEvent([]byte(tc.json))
			if err != nil {
				t.Fatalf("ParseHookEvent: %v", err)
			}
			if ev.EventName != tc.wantEvent {
				t.Errorf("EventName = %q, want %q", ev.EventName, tc.wantEvent)
			}
			if ev.SessionID != tc.wantSessionID {
				t.Errorf("SessionID = %q, want %q", ev.SessionID, tc.wantSessionID)
			}
			if ev.CWD != tc.wantCWD {
				t.Errorf("CWD = %q, want %q", ev.CWD, tc.wantCWD)
			}
			if ev.IsError != tc.wantIsError {
				t.Errorf("IsError = %v, want %v", ev.IsError, tc.wantIsError)
			}
		})
	}
}

// TestParseHookEvent_MalformedJSON verifies that malformed JSON returns an error.
func TestParseHookEvent_MalformedJSON(t *testing.T) {
	_, err := codex.ParseHookEvent([]byte(`not json`))
	if err == nil {
		t.Error("ParseHookEvent(malformed): expected error, got nil")
	}
}

// TestSendHook_ProviderAcceptsInteractiveSessionEnd sends the SessionEnd
// payload of a real interactive Codex session down the hook path: the sender,
// the socket, and the provider's frame handler.
func TestSendHook_ProviderAcceptsInteractiveSessionEnd(t *testing.T) {
	sink := &fakeSink{}
	startHookProvider(t, sink)

	sendHookFixture(t, "interactive", "SessionEnd")
	update := awaitHookUpdate(t, sink, interactiveSessionID, 1)

	if update.Directory != "/tmp/spike/cx" {
		t.Errorf("Directory = %q, want /tmp/spike/cx", update.Directory)
	}
}

func TestParseHookEvent_TranscriptPath(t *testing.T) {
	tests := []struct {
		name             string
		json             string
		wantPath         string
		wantTitleSession bool
	}{
		{
			name:     "a path is a real session",
			json:     `{"hook_event_name":"Stop","session_id":"s1","transcript_path":"/tmp/rollout.jsonl"}`,
			wantPath: "/tmp/rollout.jsonl",
		},
		{
			name:             "null is the title session",
			json:             `{"hook_event_name":"Stop","session_id":"s2","transcript_path":null}`,
			wantTitleSession: true,
		},
		{
			name: "an absent key is not the title session",
			json: `{"hook_event_name":"Stop","session_id":"s3"}`,
		},
		{
			name: "a value that is not a string is not the title session",
			json: `{"hook_event_name":"Stop","session_id":"s4","transcript_path":7}`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ev, err := codex.ParseHookEvent([]byte(tc.json))
			if err != nil {
				t.Fatalf("ParseHookEvent: %v", err)
			}

			if ev.TranscriptPath != tc.wantPath {
				t.Errorf("TranscriptPath = %q, want %q", ev.TranscriptPath, tc.wantPath)
			}
			if ev.IsTitleSession != tc.wantTitleSession {
				t.Errorf("IsTitleSession = %v, want %v", ev.IsTitleSession, tc.wantTitleSession)
			}
		})
	}
}

// TestParseHookEvent_OnlyTitleFixturesAreTitleSessions checks the mark of the
// title session against every captured payload.
func TestParseHookEvent_OnlyTitleFixturesAreTitleSessions(t *testing.T) {
	fixtures, err := filepath.Glob(filepath.Join("testdata", "hooks", "*", "*.json"))
	if err != nil {
		t.Fatal(err)
	}

	hookPayloads := 0
	for _, fixture := range fixtures {
		run := filepath.Base(filepath.Dir(fixture))
		if run == "rollout" {
			continue
		}
		hookPayloads++

		payload, err := os.ReadFile(fixture)
		if err != nil {
			t.Fatal(err)
		}
		ev, err := codex.ParseHookEvent(payload)
		if err != nil {
			t.Fatalf("%s: ParseHookEvent: %v", fixture, err)
		}

		wantTitleSession := run == "interactive-title"
		if ev.IsTitleSession != wantTitleSession {
			t.Errorf("%s: IsTitleSession = %v, want %v", fixture, ev.IsTitleSession, wantTitleSession)
		}
		if hasPath := ev.TranscriptPath != ""; hasPath == wantTitleSession {
			t.Errorf("%s: TranscriptPath = %q, want a path only outside the title session", fixture, ev.TranscriptPath)
		}
	}

	if hookPayloads == 0 {
		t.Fatal("found no hook payload fixtures")
	}
}

const (
	interactiveDir     = "/tmp/spike/cx"
	interactiveRollout = "/Users/user/.codex/sessions/2026/12/04/rollout-2026-12-04T15-01-34-00000000-0000-4000-8000-000000000001.jsonl"
)

func TestParseHookEvent_InteractiveFixturesCarryTurnFields(t *testing.T) {
	tests := []struct {
		event      string
		wantPrompt string
		wantReply  string
		wantSource string
	}{
		{event: "SessionStart", wantSource: "startup"},
		{event: "UserPromptSubmit", wantPrompt: "Reply with the word ok"},
		{event: "Stop", wantReply: "ok"},
		{event: "SessionEnd"},
	}

	for _, tc := range tests {
		t.Run(tc.event, func(t *testing.T) {
			payload, err := os.ReadFile(filepath.Join("testdata", "hooks", "interactive", tc.event+".json"))
			if err != nil {
				t.Fatal(err)
			}
			ev, err := codex.ParseHookEvent(payload)
			if err != nil {
				t.Fatalf("ParseHookEvent: %v", err)
			}

			if ev.Prompt != tc.wantPrompt {
				t.Errorf("Prompt = %q, want %q", ev.Prompt, tc.wantPrompt)
			}
			if ev.LastAssistantMessage != tc.wantReply {
				t.Errorf("LastAssistantMessage = %q, want %q", ev.LastAssistantMessage, tc.wantReply)
			}
			if ev.Source != tc.wantSource {
				t.Errorf("Source = %q, want %q", ev.Source, tc.wantSource)
			}
			if ev.TranscriptPath != interactiveRollout {
				t.Errorf("TranscriptPath = %q, want %q", ev.TranscriptPath, interactiveRollout)
			}
		})
	}
}

// turnRecorder is a provider.TurnSink that keeps each event it gets.
type turnRecorder struct {
	mu    sync.Mutex
	turns []provider.TurnEvent
}

func (r *turnRecorder) Turn(turn provider.TurnEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.turns = append(r.turns, turn)
}

func (r *turnRecorder) snapshot() []provider.TurnEvent {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]provider.TurnEvent(nil), r.turns...)
}

// await returns the events once the recorder has count of them. The listener
// handles frames in order, so the events are in the order of their frames.
func (r *turnRecorder) await(t *testing.T, count int) []provider.TurnEvent {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)

	for time.Now().Before(deadline) {
		if turns := r.snapshot(); len(turns) >= count {
			return turns
		}
		time.Sleep(20 * time.Millisecond)
	}

	t.Fatalf("timed out waiting for %d turn events, got %d", count, len(r.snapshot()))
	return nil
}

// startTurnProvider runs a provider on a private hook socket that sends its
// turn events to the returned recorder.
func startTurnProvider(t *testing.T) *turnRecorder {
	t.Helper()

	turns := &turnRecorder{}
	startHookProvider(t, &fakeSink{}).SetTurnSink(turns)
	return turns
}

func TestProvider_InteractiveFixturesSendTurnEvents(t *testing.T) {
	turns := startTurnProvider(t)
	before := time.Now()

	for _, event := range []string{"SessionStart", "UserPromptSubmit", "Stop", "SessionEnd"} {
		sendHookFixture(t, "interactive", event)
	}

	want := []struct {
		kind provider.TurnKind
		text string
	}{
		{provider.TurnStart, ""},
		{provider.TurnPrompt, "Reply with the word ok"},
		{provider.TurnReply, "ok"},
		{provider.TurnEnd, ""},
	}
	got := turns.await(t, len(want))
	if len(got) != len(want) {
		t.Fatalf("got %d turn events, want %d", len(got), len(want))
	}

	for i, turn := range got {
		if turn.Kind != want[i].kind {
			t.Errorf("event %d: Kind = %q, want %q", i, turn.Kind, want[i].kind)
		}
		if turn.Text != want[i].text {
			t.Errorf("event %d: Text = %q, want %q", i, turn.Text, want[i].text)
		}
		if turn.Harness != harness.KindCodex {
			t.Errorf("event %d: Harness = %q, want %q", i, turn.Harness, harness.KindCodex)
		}
		if turn.SessionID != interactiveSessionID {
			t.Errorf("event %d: SessionID = %q, want %q", i, turn.SessionID, interactiveSessionID)
		}
		if turn.Dir != interactiveDir {
			t.Errorf("event %d: Dir = %q, want %q", i, turn.Dir, interactiveDir)
		}
		if turn.TranscriptPath != interactiveRollout {
			t.Errorf("event %d: TranscriptPath = %q, want %q", i, turn.TranscriptPath, interactiveRollout)
		}
		if turn.At.Before(before) {
			t.Errorf("event %d: At = %v, want the time of the frame", i, turn.At)
		}
	}
}

// requireOnlyReplyOfInteractiveSession sends the Stop of the interactive
// session and fails t unless its reply is the only turn event. The listener
// handles frames in order, so each earlier frame is done when the reply
// arrives.
func requireOnlyReplyOfInteractiveSession(t *testing.T, turns *turnRecorder) {
	t.Helper()

	sendHookFixture(t, "interactive", "Stop")
	got := turns.await(t, 1)

	if len(got) != 1 {
		t.Fatalf("got %d turn events, want only the reply: %+v", len(got), got)
	}
	if got[0].Kind != provider.TurnReply || got[0].SessionID != interactiveSessionID {
		t.Errorf("got a %q event of session %q, want the reply of %q", got[0].Kind, got[0].SessionID, interactiveSessionID)
	}
}

func TestProvider_OtherEventsSendNoTurnEvent(t *testing.T) {
	turns := startTurnProvider(t)

	for _, event := range []string{
		"02-PreToolUse-collaborationspawn_agent",
		"03-PostToolUse-collaborationspawn_agent",
	} {
		sendHookFixture(t, "subagent", event)
	}
	for _, event := range []string{"Notification", "PermissionRequest"} {
		sendHook(t, []byte(`{"hook_event_name":"`+event+`","session_id":"`+interactiveSessionID+`","cwd":"`+interactiveDir+`"}`))
	}

	requireOnlyReplyOfInteractiveSession(t, turns)
}

func TestProvider_TitleSessionSendsNoTurnEvent(t *testing.T) {
	turns := startTurnProvider(t)

	for _, event := range []string{"SessionStart", "UserPromptSubmit", "Stop", "SessionEnd"} {
		sendHookFixture(t, "interactive-title", event)
	}

	requireOnlyReplyOfInteractiveSession(t, turns)
}

// TestProvider_TurnEventSourceIsTheRolloutSource uses line 1 of real rollouts
// as the file at transcript_path.
func TestProvider_TurnEventSourceIsTheRolloutSource(t *testing.T) {
	rolloutDir, err := filepath.Abs(filepath.Join("testdata", "hooks", "rollout"))
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name       string
		rollout    string
		wantSource string
	}{
		{"an interactive session", filepath.Join(rolloutDir, "session_meta.cli.json"), "cli"},
		{"a headless run", filepath.Join(rolloutDir, "session_meta.exec.json"), "exec"},
		{"a subagent thread", filepath.Join(rolloutDir, "session_meta.subagent.json"), records.SourceSubagent},
		{"a rollout that is absent", filepath.Join(rolloutDir, "absent.jsonl"), ""},
		{"a file that is not a rollout", filepath.Join(rolloutDir, "..", "interactive", "Stop.json"), ""},
	}

	turns := startTurnProvider(t)
	for _, tc := range tests {
		frame, err := json.Marshal(map[string]string{
			"hook_event_name": "SessionStart",
			"session_id":      interactiveSessionID,
			"cwd":             interactiveDir,
			"transcript_path": tc.rollout,
		})
		if err != nil {
			t.Fatal(err)
		}
		sendHook(t, frame)
	}

	got := turns.await(t, len(tests))
	for i, tc := range tests {
		if got[i].Source != tc.wantSource {
			t.Errorf("%s: Source = %q, want %q", tc.name, got[i].Source, tc.wantSource)
		}
	}
}

// TestSendHook_CutsLongPrompt sends a prompt that is above the frame limit of
// the listener: it arrives only if the sender cuts it.
func TestSendHook_CutsLongPrompt(t *testing.T) {
	turns := startTurnProvider(t)
	frame, err := json.Marshal(map[string]string{
		"hook_event_name": "UserPromptSubmit",
		"session_id":      interactiveSessionID,
		"cwd":             interactiveDir,
		"prompt":          strings.Repeat("é", 1<<20),
	})
	if err != nil {
		t.Fatal(err)
	}

	sendHook(t, frame)

	prompt := turns.await(t, 1)[0].Text
	if len(prompt) != hookipc.MaxTurnTextBytes {
		t.Errorf("prompt has %d bytes, want %d", len(prompt), hookipc.MaxTurnTextBytes)
	}
	if !utf8.ValidString(prompt) {
		t.Error("cut prompt is not valid UTF-8")
	}
}
