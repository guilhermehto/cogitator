package claudecode_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/guilhermehto/cogitator/internal/claudecode"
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
	first := claudecode.HookSocketPath()
	second := claudecode.HookSocketPath()
	if first != second {
		t.Errorf("HookSocketPath() not stable: %q != %q", first, second)
	}
	if !strings.HasSuffix(first, "cogitator-claude-hook.sock") {
		t.Errorf("HookSocketPath() = %q, want suffix cogitator-claude-hook.sock", first)
	}
}

// TestHookSocketPath_XDGRuntimeDir verifies that $XDG_RUNTIME_DIR is preferred
// over os.TempDir() when set.
func TestHookSocketPath_XDGRuntimeDir(t *testing.T) {
	dir := shortXDGDir(t)
	t.Setenv("XDG_RUNTIME_DIR", dir)

	got := claudecode.HookSocketPath()
	want := filepath.Join(dir, "cogitator-claude-hook.sock")
	if got != want {
		t.Errorf("HookSocketPath() = %q, want %q", got, want)
	}
}

// TestHookSocketPath_TempDirFallback verifies that os.TempDir() is used when
// $XDG_RUNTIME_DIR is unset.
func TestHookSocketPath_TempDirFallback(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "")

	got := claudecode.HookSocketPath()
	want := filepath.Join(os.TempDir(), "cogitator-claude-hook.sock")
	if got != want {
		t.Errorf("HookSocketPath() = %q, want %q", got, want)
	}
}

// TestHookSocketPath_DifferentFromCodex verifies that the Claude Code socket
// path is distinct from the Codex socket path so both agents can run side-by-side.
func TestHookSocketPath_DifferentFromCodex(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "")

	got := claudecode.HookSocketPath()
	if strings.Contains(got, "codex") {
		t.Errorf("HookSocketPath() = %q, must not contain 'codex'", got)
	}
	if !strings.Contains(got, "claude") {
		t.Errorf("HookSocketPath() = %q, want 'claude' in path", got)
	}
}

// TestParseHookEvent_EventMapping verifies that the defensive parser maps
// known event names (both PascalCase and snake_case) to their canonical form
// and extracts session_id, cwd, and notification_type correctly.
func TestParseHookEvent_EventMapping(t *testing.T) {
	tests := []struct {
		name              string
		json              string
		wantEvent         string
		wantSessionID     string
		wantCWD           string
		wantNotifType     string
		wantHasPermission bool
	}{
		{
			name:          "SessionStart PascalCase",
			json:          `{"hook_event_name":"SessionStart","session_id":"s1","cwd":"/tmp/a"}`,
			wantEvent:     "SessionStart",
			wantSessionID: "s1",
			wantCWD:       "/tmp/a",
		},
		{
			name:          "session_start snake_case",
			json:          `{"hook_event_name":"session_start","session_id":"s2","cwd":"/tmp/b"}`,
			wantEvent:     "SessionStart",
			wantSessionID: "s2",
			wantCWD:       "/tmp/b",
		},
		{
			name:          "UserPromptSubmit",
			json:          `{"hook_event_name":"UserPromptSubmit","session_id":"s3","cwd":"/tmp/c"}`,
			wantEvent:     "UserPromptSubmit",
			wantSessionID: "s3",
			wantCWD:       "/tmp/c",
		},
		{
			name:          "PreToolUse",
			json:          `{"hook_event_name":"PreToolUse","session_id":"s4"}`,
			wantEvent:     "PreToolUse",
			wantSessionID: "s4",
		},
		{
			name:          "PostToolUse",
			json:          `{"hook_event_name":"PostToolUse","session_id":"s5"}`,
			wantEvent:     "PostToolUse",
			wantSessionID: "s5",
		},
		{
			name:          "Stop (teardown, not row removal)",
			json:          `{"hook_event_name":"Stop","session_id":"s6"}`,
			wantEvent:     "Stop",
			wantSessionID: "s6",
		},
		{
			name:          "stopped snake_case",
			json:          `{"hook_event_name":"stopped","session_id":"s7"}`,
			wantEvent:     "Stop",
			wantSessionID: "s7",
		},
		{
			name:          "SessionEnd (teardown, transcript persists)",
			json:          `{"hook_event_name":"SessionEnd","session_id":"s8","cwd":"/tmp/d"}`,
			wantEvent:     "SessionEnd",
			wantSessionID: "s8",
			wantCWD:       "/tmp/d",
		},
		{
			name:              "Notification permission_prompt → permission",
			json:              `{"hook_event_name":"Notification","session_id":"s9","notification_type":"permission_prompt"}`,
			wantEvent:         "Notification",
			wantSessionID:     "s9",
			wantNotifType:     "permission_prompt",
			wantHasPermission: true,
		},
		{
			name:          "Notification other type → no permission",
			json:          `{"hook_event_name":"Notification","session_id":"s10","notification_type":"info"}`,
			wantEvent:     "Notification",
			wantSessionID: "s10",
			wantNotifType: "info",
		},
		{
			name:              "PermissionRequest → permission",
			json:              `{"hook_event_name":"PermissionRequest","session_id":"s11","cwd":"/tmp/e"}`,
			wantEvent:         "PermissionRequest",
			wantSessionID:     "s11",
			wantCWD:           "/tmp/e",
			wantHasPermission: true,
		},
		{
			name:              "permission_request snake_case → permission",
			json:              `{"hook_event_name":"permission_request","session_id":"s12"}`,
			wantEvent:         "PermissionRequest",
			wantSessionID:     "s12",
			wantHasPermission: true,
		},
		{
			name:          "event field fallback",
			json:          `{"event":"UserPromptSubmit","session_id":"s13"}`,
			wantEvent:     "UserPromptSubmit",
			wantSessionID: "s13",
		},
		{
			name:          "type field fallback",
			json:          `{"type":"PreToolUse","session_id":"s14"}`,
			wantEvent:     "PreToolUse",
			wantSessionID: "s14",
		},
		{
			name:          "sessionId camelCase fallback",
			json:          `{"hook_event_name":"PostToolUse","sessionId":"s15"}`,
			wantEvent:     "PostToolUse",
			wantSessionID: "s15",
		},
		{
			name:          "id fallback for session id",
			json:          `{"hook_event_name":"Notification","id":"s16","notification_type":"info"}`,
			wantEvent:     "Notification",
			wantSessionID: "s16",
			wantNotifType: "info",
		},
		{
			name:          "directory fallback for cwd",
			json:          `{"hook_event_name":"SessionStart","session_id":"s17","directory":"/tmp/f"}`,
			wantEvent:     "SessionStart",
			wantSessionID: "s17",
			wantCWD:       "/tmp/f",
		},
		{
			name:      "unknown event name passes through",
			json:      `{"hook_event_name":"SomeFutureEvent","session_id":"s18"}`,
			wantEvent: "SomeFutureEvent",
			wantSessionID: "s18",
		},
		{
			name:      "empty JSON is graceful",
			json:      `{}`,
			wantEvent: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ev, err := claudecode.ParseHookEvent([]byte(tc.json))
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
			if ev.NotificationType != tc.wantNotifType {
				t.Errorf("NotificationType = %q, want %q", ev.NotificationType, tc.wantNotifType)
			}
			if got := ev.HasPermission(); got != tc.wantHasPermission {
				t.Errorf("HasPermission() = %v, want %v", got, tc.wantHasPermission)
			}
		})
	}
}

// TestParseHookEvent_MalformedJSON verifies that malformed JSON returns an error.
func TestParseHookEvent_MalformedJSON(t *testing.T) {
	_, err := claudecode.ParseHookEvent([]byte(`not json`))
	if err == nil {
		t.Error("ParseHookEvent(malformed): expected error, got nil")
	}
}

// TestHookEvent_SessionEnd_NoPermission verifies that SessionEnd does not
// signal a permission request.
func TestHookEvent_SessionEnd_NoPermission(t *testing.T) {
	ev, err := claudecode.ParseHookEvent([]byte(`{"hook_event_name":"SessionEnd","session_id":"ses-end","cwd":"/tmp/proj"}`))
	if err != nil {
		t.Fatalf("ParseHookEvent: %v", err)
	}
	if ev.HasPermission() {
		t.Error("SessionEnd HasPermission() = true, want false")
	}
}

// TestParseHookEvent_ToolName verifies that ParseHookEvent extracts the tool
// name from the tool_name, tool, and toolName fields (first non-empty wins).
func TestParseHookEvent_ToolName(t *testing.T) {
	tests := []struct {
		name         string
		json         string
		wantToolName string
	}{
		{
			name:         "tool_name canonical key",
			json:         `{"hook_event_name":"PreToolUse","session_id":"s1","tool_name":"AskUserQuestion"}`,
			wantToolName: "AskUserQuestion",
		},
		{
			name:         "tool fallback key",
			json:         `{"hook_event_name":"PreToolUse","session_id":"s2","tool":"Bash"}`,
			wantToolName: "Bash",
		},
		{
			name:         "toolName camelCase fallback",
			json:         `{"hook_event_name":"PreToolUse","session_id":"s3","toolName":"Read"}`,
			wantToolName: "Read",
		},
		{
			name:         "tool_name wins over tool when both present",
			json:         `{"hook_event_name":"PreToolUse","session_id":"s4","tool_name":"AskUserQuestion","tool":"Bash"}`,
			wantToolName: "AskUserQuestion",
		},
		{
			name:         "no tool field → empty",
			json:         `{"hook_event_name":"PreToolUse","session_id":"s5"}`,
			wantToolName: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ev, err := claudecode.ParseHookEvent([]byte(tc.json))
			if err != nil {
				t.Fatalf("ParseHookEvent: %v", err)
			}
			if ev.ToolName != tc.wantToolName {
				t.Errorf("ToolName = %q, want %q", ev.ToolName, tc.wantToolName)
			}
		})
	}
}

// TestHookEvent_IsQuestionTool verifies that IsQuestionTool returns true only
// for PreToolUse events with ToolName=="AskUserQuestion".
func TestHookEvent_IsQuestionTool(t *testing.T) {
	tests := []struct {
		name string
		json string
		want bool
	}{
		{
			name: "PreToolUse + AskUserQuestion → true",
			json: `{"hook_event_name":"PreToolUse","session_id":"s1","tool_name":"AskUserQuestion"}`,
			want: true,
		},
		{
			name: "PreToolUse + other tool → false",
			json: `{"hook_event_name":"PreToolUse","session_id":"s2","tool_name":"Bash"}`,
			want: false,
		},
		{
			name: "PreToolUse + no tool → false",
			json: `{"hook_event_name":"PreToolUse","session_id":"s3"}`,
			want: false,
		},
		{
			name: "PostToolUse + AskUserQuestion → false (wrong event)",
			json: `{"hook_event_name":"PostToolUse","session_id":"s4","tool_name":"AskUserQuestion"}`,
			want: false,
		},
		{
			name: "Notification + AskUserQuestion → false (wrong event)",
			json: `{"hook_event_name":"Notification","session_id":"s5","tool_name":"AskUserQuestion"}`,
			want: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ev, err := claudecode.ParseHookEvent([]byte(tc.json))
			if err != nil {
				t.Fatalf("ParseHookEvent: %v", err)
			}
			if got := ev.IsQuestionTool(); got != tc.want {
				t.Errorf("IsQuestionTool() = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestHookEvent_Notification_PermissionPrompt verifies the permission_prompt
// notification type is correctly classified as a permission event.
func TestHookEvent_Notification_PermissionPrompt(t *testing.T) {
	ev, err := claudecode.ParseHookEvent([]byte(`{"hook_event_name":"Notification","session_id":"ses-perm","notification_type":"permission_prompt"}`))
	if err != nil {
		t.Fatalf("ParseHookEvent: %v", err)
	}
	if !ev.HasPermission() {
		t.Error("Notification/permission_prompt HasPermission() = false, want true")
	}
}

const (
	fixtureSessionID  = "00000000-0000-4000-8000-000000000001"
	fixtureDir        = "/tmp/spike/cc"
	fixtureTranscript = "/Users/user/.claude/projects/-tmp-spike-cc/00000000-0000-4000-8000-000000000001.jsonl"
)

// hookFixture returns the captured payload of event from testdata/hooks/<run>.
func hookFixture(t *testing.T, run, event string) []byte {
	t.Helper()

	payload, err := os.ReadFile(filepath.Join("testdata", "hooks", run, event+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return payload
}

func parseHookFixture(t *testing.T, run, event string) claudecode.HookEvent {
	t.Helper()

	ev, err := claudecode.ParseHookEvent(hookFixture(t, run, event))
	if err != nil {
		t.Fatalf("ParseHookEvent(%s/%s): %v", run, event, err)
	}
	return ev
}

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
			ev := parseHookFixture(t, "interactive", tc.event)

			if ev.Prompt != tc.wantPrompt {
				t.Errorf("Prompt = %q, want %q", ev.Prompt, tc.wantPrompt)
			}
			if ev.LastAssistantMessage != tc.wantReply {
				t.Errorf("LastAssistantMessage = %q, want %q", ev.LastAssistantMessage, tc.wantReply)
			}
			if ev.Source != tc.wantSource {
				t.Errorf("Source = %q, want %q", ev.Source, tc.wantSource)
			}
			if ev.TranscriptPath != fixtureTranscript {
				t.Errorf("TranscriptPath = %q, want %q", ev.TranscriptPath, fixtureTranscript)
			}
			if ev.Child {
				t.Error("Child = true, want false for an event of the session itself")
			}
		})
	}
}

func TestParseHookEvent_SubagentEventsAreChildren(t *testing.T) {
	for _, event := range []string{"03-SubagentStart", "07-PreToolUse-Read", "10-SubagentStop"} {
		if ev := parseHookFixture(t, "subagent", event); !ev.Child {
			t.Errorf("%s: Child = false, want true for a payload with agent_id", event)
		}
	}
}

func TestParseHookEvent_EntrypointIsTheStamp(t *testing.T) {
	unstamped := parseHookFixture(t, "interactive", "Stop")
	if unstamped.Entrypoint != "" {
		t.Errorf("Entrypoint = %q, want empty for a payload with no stamp", unstamped.Entrypoint)
	}

	stamped, err := claudecode.ParseHookEvent(hookipc.StampTurnFields(hookFixture(t, "interactive", "Stop"), "sdk-cli"))
	if err != nil {
		t.Fatalf("ParseHookEvent: %v", err)
	}
	if stamped.Entrypoint != "sdk-cli" {
		t.Errorf("Entrypoint = %q, want sdk-cli", stamped.Entrypoint)
	}
}

// TestSendHook_StampsEntrypointOfHookProcess sends a real payload down the
// hook path with the environment that Claude Code gives a hook process.
func TestSendHook_StampsEntrypointOfHookProcess(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", shortXDGDir(t))
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "cli")

	frames := make(chan []byte, 1)
	cleanup, err := claudecode.ListenHooks(context.Background(), func(raw []byte) { frames <- raw }, nil)
	if err != nil {
		t.Fatalf("ListenHooks: %v", err)
	}
	defer cleanup()

	if err := claudecode.SendHook(context.Background(), bytes.NewReader(hookFixture(t, "interactive", "UserPromptSubmit"))); err != nil {
		t.Fatalf("SendHook: %v", err)
	}

	select {
	case frame := <-frames:
		ev, err := claudecode.ParseHookEvent(frame)
		if err != nil {
			t.Fatalf("ParseHookEvent: %v", err)
		}
		if ev.Entrypoint != "cli" {
			t.Errorf("Entrypoint = %q, want cli", ev.Entrypoint)
		}
		if ev.Prompt != "Reply with the word ok" {
			t.Errorf("Prompt = %q, want the prompt of the payload", ev.Prompt)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for the frame")
	}
}

// turnRecorder is a provider.TurnSink that keeps each event it gets.
type turnRecorder struct {
	turns []provider.TurnEvent
}

func (r *turnRecorder) Turn(turn provider.TurnEvent) {
	r.turns = append(r.turns, turn)
}

// newTurnProvider returns a provider with no transcripts that sends its turn
// events to the returned recorder.
func newTurnProvider(t *testing.T) (*claudecode.Provider, *turnRecorder) {
	t.Helper()

	p := claudecode.NewProvider(t.TempDir(), 10*time.Second, 30*time.Minute, nil)
	turns := &turnRecorder{}
	p.SetTurnSink(turns)
	return p, turns
}

func TestProvider_InteractiveFixturesSendTurnEvents(t *testing.T) {
	p, turns := newTurnProvider(t)
	before := time.Now()

	for _, event := range []string{"SessionStart", "UserPromptSubmit", "Stop", "SessionEnd"} {
		p.HandleHookFrameForTest(hookipc.StampTurnFields(hookFixture(t, "interactive", event), "cli"), &hookSink{})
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
	if len(turns.turns) != len(want) {
		t.Fatalf("got %d turn events, want %d", len(turns.turns), len(want))
	}

	for i, turn := range turns.turns {
		if turn.Kind != want[i].kind {
			t.Errorf("event %d: Kind = %q, want %q", i, turn.Kind, want[i].kind)
		}
		if turn.Text != want[i].text {
			t.Errorf("event %d: Text = %q, want %q", i, turn.Text, want[i].text)
		}
		if turn.Harness != harness.KindClaudeCode {
			t.Errorf("event %d: Harness = %q, want %q", i, turn.Harness, harness.KindClaudeCode)
		}
		if turn.SessionID != fixtureSessionID {
			t.Errorf("event %d: SessionID = %q, want %q", i, turn.SessionID, fixtureSessionID)
		}
		if turn.Dir != fixtureDir {
			t.Errorf("event %d: Dir = %q, want %q", i, turn.Dir, fixtureDir)
		}
		if turn.TranscriptPath != fixtureTranscript {
			t.Errorf("event %d: TranscriptPath = %q, want %q", i, turn.TranscriptPath, fixtureTranscript)
		}
		if turn.Source != "cli" {
			t.Errorf("event %d: Source = %q, want the stamped entrypoint cli", i, turn.Source)
		}
		if turn.At.Before(before) {
			t.Errorf("event %d: At = %v, want the time of the frame", i, turn.At)
		}
	}
}

func TestProvider_OtherEventsSendNoTurnEvent(t *testing.T) {
	p, turns := newTurnProvider(t)

	for _, event := range []string{
		"02-PreToolUse-Agent",
		"03-SubagentStart",
		"04-PostToolUse-Agent",
		"06-SubagentStop",
		"07-PreToolUse-Read",
		"08-PostToolUse-Read",
	} {
		p.HandleHookFrameForTest(hookFixture(t, "subagent", event), &hookSink{})
	}
	for _, event := range []string{"Notification", "PermissionRequest"} {
		p.HandleHookFrameForTest(
			[]byte(`{"hook_event_name":"`+event+`","session_id":"`+fixtureSessionID+`","cwd":"`+fixtureDir+`","notification_type":"permission_prompt"}`),
			&hookSink{},
		)
	}

	if len(turns.turns) != 0 {
		t.Errorf("got %d turn events, want none: %+v", len(turns.turns), turns.turns)
	}
}

func TestProvider_TurnEventSourceIsTheSessionClass(t *testing.T) {
	stop := `{"hook_event_name":"Stop","session_id":"` + fixtureSessionID + `","cwd":"` + fixtureDir + `"`

	tests := []struct {
		name       string
		frame      string
		wantSource string
	}{
		{"an interactive session", stop + `,"cogitator_entrypoint":"cli"}`, "cli"},
		{"a headless run", stop + `,"cogitator_entrypoint":"sdk-cli"}`, "sdk-cli"},
		{"a subagent", stop + `,"cogitator_entrypoint":"cli","agent_id":"a0000000000000006"}`, records.SourceSubagent},
		{"a frame with no stamp", stop + `}`, ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p, turns := newTurnProvider(t)

			p.HandleHookFrameForTest([]byte(tc.frame), &hookSink{})

			if len(turns.turns) != 1 {
				t.Fatalf("got %d turn events, want 1", len(turns.turns))
			}
			if got := turns.turns[0].Source; got != tc.wantSource {
				t.Errorf("Source = %q, want %q", got, tc.wantSource)
			}
		})
	}
}

// TestProvider_TurnEventNeedsSessionIDOfPayload covers a frame whose session
// the provider finds by directory: the status update still goes out, but a
// record must not hold a guessed session.
func TestProvider_TurnEventNeedsSessionIDOfPayload(t *testing.T) {
	p, turns := newTurnProvider(t)
	sink := &hookSink{}
	p.HandleHookFrameForTest(hookFixture(t, "interactive", "SessionStart"), sink)
	startTurns := len(turns.turns)

	p.HandleHookFrameForTest([]byte(`{"hook_event_name":"Stop","cwd":"`+fixtureDir+`","last_assistant_message":"ok"}`), sink)

	if len(sink.updates) != 2 {
		t.Fatalf("got %d status updates, want 2: the directory lookup must still find the session", len(sink.updates))
	}
	if len(turns.turns) != startTurns {
		t.Errorf("got %d turn events after the frame with no session_id, want %d", len(turns.turns), startTurns)
	}
}
