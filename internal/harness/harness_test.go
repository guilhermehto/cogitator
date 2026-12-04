package harness_test

import (
	"errors"
	"regexp"
	"slices"
	"testing"

	"github.com/guilhermehto/cogitator/internal/harness"
)

var uuidV4 = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

var allKinds = []harness.Kind{harness.KindOpenCode, harness.KindClaudeCode, harness.KindCodex, harness.KindOmp}

// awkwardPrompt holds what a shell or an option parser can mangle.
const awkwardPrompt = "--help -x \"double\" 'single' `tick` $HOME\n\tline two"

func registered(t *testing.T, kind harness.Kind) harness.Harness {
	t.Helper()

	h, err := harness.DefaultRegistry.Get(kind)
	if err != nil {
		t.Fatalf("Get(%q): %v", kind, err)
	}

	return h
}

func TestCapabilities_LaunchSpecSupport(t *testing.T) {
	tests := []struct {
		kind harness.Kind
		want harness.Capabilities
	}{
		{harness.KindClaudeCode, harness.Capabilities{LiveStatus: true, FirstPrompt: true, SessionIDAtLaunch: true, NameAtLaunch: true}},
		{harness.KindCodex, harness.Capabilities{LiveStatus: true, FirstPrompt: true}},
		{harness.KindOmp, harness.Capabilities{LiveStatus: true}},
		{harness.KindOpenCode, harness.Capabilities{LiveStatus: true}},
	}

	for _, tt := range tests {
		t.Run(string(tt.kind), func(t *testing.T) {
			if got := registered(t, tt.kind).Capabilities(); got != tt.want {
				t.Errorf("Capabilities() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestNewSessionArgv_ClaudeCodeSetsSessionIDNameAndPrompt(t *testing.T) {
	spec := harness.LaunchSpec{Prompt: "do X", Name: "n"}

	argv, sessionID, err := harness.NewSessionArgv(registered(t, harness.KindClaudeCode), "/wt", spec)
	if err != nil {
		t.Fatalf("NewSessionArgv: %v", err)
	}

	if !uuidV4.MatchString(sessionID) {
		t.Errorf("session ID = %q, want a UUID v4", sessionID)
	}
	if want := []string{"claude", "--session-id", sessionID, "--name", "n", "--", "do X"}; !slices.Equal(argv, want) {
		t.Errorf("argv = %q, want %q", argv, want)
	}
}

func TestNewSessionArgv_ClaudeCodeGivesEachSessionItsOwnID(t *testing.T) {
	claude := registered(t, harness.KindClaudeCode)
	spec := harness.LaunchSpec{Prompt: "do X"}

	_, first, _ := harness.NewSessionArgv(claude, "/wt", spec)
	_, second, _ := harness.NewSessionArgv(claude, "/wt", spec)

	if first == second {
		t.Errorf("two launches got the same session ID %q", first)
	}
}

func TestNewSessionArgv_ClaudeCodeLeavesOutWhatTheSpecLacks(t *testing.T) {
	const sessionID = "5261db18-8eb8-4f3e-8bbf-f8605bc47f0c"

	tests := []struct {
		name string
		spec harness.LaunchSpec
		want []string
	}{
		{
			name: "session ID only",
			spec: harness.LaunchSpec{SessionID: sessionID},
			want: []string{"claude", "--session-id", sessionID},
		},
		{
			name: "name without a prompt",
			spec: harness.LaunchSpec{SessionID: sessionID, Name: "n"},
			want: []string{"claude", "--session-id", sessionID, "--name", "n"},
		},
		{
			name: "prompt without a name",
			spec: harness.LaunchSpec{SessionID: sessionID, Prompt: "do X"},
			want: []string{"claude", "--session-id", sessionID, "--", "do X"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			argv, gotID, err := harness.NewSessionArgv(registered(t, harness.KindClaudeCode), "/wt", tt.spec)
			if err != nil {
				t.Fatalf("NewSessionArgv: %v", err)
			}

			if gotID != sessionID {
				t.Errorf("session ID = %q, want the ID of the spec %q", gotID, sessionID)
			}
			if !slices.Equal(argv, tt.want) {
				t.Errorf("argv = %q, want %q", argv, tt.want)
			}
		})
	}
}

func TestNewSessionArgv_CodexTakesOnlyThePrompt(t *testing.T) {
	spec := harness.LaunchSpec{Prompt: "do X", Name: "n", SessionID: "5261db18-8eb8-4f3e-8bbf-f8605bc47f0c"}

	argv, sessionID, err := harness.NewSessionArgv(registered(t, harness.KindCodex), "/wt", spec)
	if err != nil {
		t.Fatalf("NewSessionArgv: %v", err)
	}

	if sessionID != "" {
		t.Errorf("session ID = %q, want empty: Codex chooses its own", sessionID)
	}
	if want := []string{"codex", "--", "do X"}; !slices.Equal(argv, want) {
		t.Errorf("argv = %q, want %q", argv, want)
	}
}

func TestNewSessionArgv_PromptStaysVerbatimBehindDoubleDash(t *testing.T) {
	for _, kind := range []harness.Kind{harness.KindClaudeCode, harness.KindCodex} {
		t.Run(string(kind), func(t *testing.T) {
			argv, _, err := harness.NewSessionArgv(registered(t, kind), "/wt", harness.LaunchSpec{Prompt: awkwardPrompt})
			if err != nil {
				t.Fatalf("NewSessionArgv: %v", err)
			}

			if len(argv) < 2 || argv[len(argv)-2] != "--" || argv[len(argv)-1] != awkwardPrompt {
				t.Errorf("argv = %q, want it to end with \"--\" and the exact prompt", argv)
			}
		})
	}
}

func TestNewSessionArgv_EmptySpecIsThePlainLaunch(t *testing.T) {
	for _, kind := range allKinds {
		t.Run(string(kind), func(t *testing.T) {
			h := registered(t, kind)

			argv, sessionID, err := harness.NewSessionArgv(h, "/wt", harness.LaunchSpec{})
			if err != nil {
				t.Fatalf("NewSessionArgv: %v", err)
			}

			if want := h.LaunchArgv("/wt", ""); !slices.Equal(argv, want) {
				t.Errorf("argv = %q, want the plain launch %q", argv, want)
			}
			if sessionID != "" {
				t.Errorf("session ID = %q, want empty", sessionID)
			}
		})
	}
}

func TestNewSessionArgv_RefusesPromptForHarnessWithoutFirstPrompt(t *testing.T) {
	for _, kind := range []harness.Kind{harness.KindOmp, harness.KindOpenCode} {
		t.Run(string(kind), func(t *testing.T) {
			argv, _, err := harness.NewSessionArgv(registered(t, kind), "/wt", harness.LaunchSpec{Prompt: "do X", Name: "n"})

			if !errors.Is(err, harness.ErrFirstPromptUnsupported) {
				t.Errorf("err = %v, want %v", err, harness.ErrFirstPromptUnsupported)
			}
			if argv != nil {
				t.Errorf("argv = %q, want none", argv)
			}
		})
	}
}

func TestNewSessionArgv_IgnoresNameForHarnessThatCannotSetIt(t *testing.T) {
	omp := registered(t, harness.KindOmp)

	argv, sessionID, err := harness.NewSessionArgv(omp, "/wt", harness.LaunchSpec{Name: "n"})
	if err != nil {
		t.Fatalf("NewSessionArgv: %v", err)
	}

	if want := omp.LaunchArgv("/wt", ""); !slices.Equal(argv, want) {
		t.Errorf("argv = %q, want the plain launch %q", argv, want)
	}
	if sessionID != "" {
		t.Errorf("session ID = %q, want empty", sessionID)
	}
}

func TestResumeArgv_ResumesTheSessionAClaudeCodeLaunchStarted(t *testing.T) {
	spec := harness.LaunchSpec{Prompt: "do X", Name: "n"}
	launchArgv, sessionID, err := harness.NewSessionArgv(registered(t, harness.KindClaudeCode), "/wt", spec)
	if err != nil {
		t.Fatalf("NewSessionArgv: %v", err)
	}
	withoutPrompt := launchArgv[:len(launchArgv)-1]

	for _, argv := range [][]string{launchArgv, withoutPrompt} {
		got, ok := harness.DefaultRegistry.ResumeArgv(argv)

		if want := []string{"claude", "--resume", sessionID}; !ok || !slices.Equal(got, want) {
			t.Errorf("ResumeArgv(%q) = %q, %v, want %q", argv, got, ok, want)
		}
	}
}

func TestResumeArgv_HasNoSessionToResume(t *testing.T) {
	tests := []struct {
		name string
		argv []string
	}{
		{name: "codex launch", argv: []string{"codex", "--"}},
		{name: "plain claude launch", argv: []string{"claude"}},
		{name: "claude resume", argv: []string{"claude", "--resume", "5261db18-8eb8-4f3e-8bbf-f8605bc47f0c"}},
		{name: "session ID flag with no value", argv: []string{"claude", "--session-id"}},
		{name: "another program", argv: []string{"vim", "--session-id", "5261db18-8eb8-4f3e-8bbf-f8605bc47f0c"}},
		{name: "empty argv", argv: nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got, ok := harness.DefaultRegistry.ResumeArgv(tt.argv); ok {
				t.Errorf("ResumeArgv(%q) = %q, want no resume argv", tt.argv, got)
			}
		})
	}
}

func TestDefaultRegistry_GetOpenCode(t *testing.T) {
	h, err := harness.DefaultRegistry.Get(harness.KindOpenCode)
	if err != nil {
		t.Fatalf("Get(%q) returned unexpected error: %v", harness.KindOpenCode, err)
	}

	if got := h.Kind(); got != harness.KindOpenCode {
		t.Errorf("Kind() = %q, want %q", got, harness.KindOpenCode)
	}
}

func TestOpenCode_Capabilities_LiveStatus(t *testing.T) {
	h, err := harness.DefaultRegistry.Get(harness.KindOpenCode)
	if err != nil {
		t.Fatalf("Get(%q): %v", harness.KindOpenCode, err)
	}

	caps := h.Capabilities()
	if !caps.LiveStatus {
		t.Error("Capabilities().LiveStatus = false, want true")
	}
}

func TestOpenCode_LaunchArgv_noToken(t *testing.T) {
	h, err := harness.DefaultRegistry.Get(harness.KindOpenCode)
	if err != nil {
		t.Fatalf("Get(%q): %v", harness.KindOpenCode, err)
	}

	const wt = "/wt"
	got := h.LaunchArgv(wt, "")
	want := []string{"opencode", "--mdns", wt}

	if !equalSlice(got, want) {
		t.Errorf("LaunchArgv(%q, %q) = %v, want %v", wt, "", got, want)
	}
}

func TestOpenCode_LaunchArgv_withToken(t *testing.T) {
	h, err := harness.DefaultRegistry.Get(harness.KindOpenCode)
	if err != nil {
		t.Fatalf("Get(%q): %v", harness.KindOpenCode, err)
	}

	const wt = "/wt"
	const token = "sess-abc123"
	got := h.LaunchArgv(wt, token)
	want := []string{"opencode", "--mdns", "--session", token, wt}

	if !equalSlice(got, want) {
		t.Errorf("LaunchArgv(%q, %q) = %v, want %v", wt, token, got, want)
	}
}

func TestDefaultRegistry_Get_unknownKind(t *testing.T) {
	_, err := harness.DefaultRegistry.Get("nope")
	if err == nil {
		t.Error("Get(\"nope\") returned nil error, want non-nil")
	}
}

// equalSlice reports whether a and b contain the same elements in the same order.
func equalSlice(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
