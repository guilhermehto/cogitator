package harness_test

import (
	"slices"
	"testing"

	"github.com/guilhermehto/cogitator/internal/harness"
)

var overseerTools = []string{"Bash", "Read", "Glob", "Grep", "Skill"}

func TestDefaultRegistry_GetClaudeCode(t *testing.T) {
	h, err := harness.DefaultRegistry.Get(harness.KindClaudeCode)
	if err != nil {
		t.Fatalf("Get(%q) returned unexpected error: %v", harness.KindClaudeCode, err)
	}

	if got := h.Kind(); got != harness.KindClaudeCode {
		t.Errorf("Kind() = %q, want %q", got, harness.KindClaudeCode)
	}
}

func TestClaudeCode_Capabilities_LiveStatus(t *testing.T) {
	h, err := harness.DefaultRegistry.Get(harness.KindClaudeCode)
	if err != nil {
		t.Fatalf("Get(%q): %v", harness.KindClaudeCode, err)
	}

	caps := h.Capabilities()
	if !caps.LiveStatus {
		t.Error("Capabilities().LiveStatus = false, want true (mDNS discovery provides live status)")
	}
}

func TestClaudeCode_LaunchArgv(t *testing.T) {
	h, err := harness.DefaultRegistry.Get(harness.KindClaudeCode)
	if err != nil {
		t.Fatalf("Get(%q): %v", harness.KindClaudeCode, err)
	}

	tests := []struct {
		name  string
		wt    string
		token harness.ResumeToken
		want  []string
	}{
		{
			name:  "fresh launch with empty token",
			wt:    "/some/worktree",
			token: "",
			want:  []string{"claude"},
		},
		{
			name:  "resume with session UUID",
			wt:    "/some/worktree",
			token: "ses-abc123",
			want:  []string{"claude", "--resume", "ses-abc123"},
		},
		{
			name:  "worktree path is ignored in argv",
			wt:    "/different/path",
			token: "",
			want:  []string{"claude"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := h.LaunchArgv(tc.wt, tc.token)
			if !equalSlice(got, tc.want) {
				t.Errorf("LaunchArgv(%q, %q) = %v, want %v", tc.wt, tc.token, got, tc.want)
			}
		})
	}
}

func TestLimitTools_ClaudeCodeLimitsALaunchAndAResume(t *testing.T) {
	claude := registered(t, harness.KindClaudeCode)

	tests := []struct {
		name  string
		token harness.ResumeToken
		tools []string
		want  []string
	}{
		{
			name:  "new session",
			tools: overseerTools,
			want:  []string{"claude", "--tools", "Bash,Read,Glob,Grep,Skill"},
		},
		{
			name:  "resume",
			token: "ses-abc123",
			tools: overseerTools,
			want:  []string{"claude", "--resume", "ses-abc123", "--tools", "Bash,Read,Glob,Grep,Skill"},
		},
		{
			name: "new session with no tool list",
			want: []string{"claude"},
		},
		{
			name:  "resume with no tool list",
			token: "ses-abc123",
			want:  []string{"claude", "--resume", "ses-abc123"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := harness.LimitTools(claude, claude.LaunchArgv("/wt", tt.token), tt.tools)

			if !slices.Equal(got, tt.want) {
				t.Errorf("argv = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestLimitTools_OtherHarnessesIgnoreTheToolList(t *testing.T) {
	for _, kind := range []harness.Kind{harness.KindCodex, harness.KindOmp, harness.KindOpenCode} {
		for _, token := range []harness.ResumeToken{"", "ses-abc123"} {
			t.Run(string(kind)+" "+token, func(t *testing.T) {
				h := registered(t, kind)

				got := harness.LimitTools(h, h.LaunchArgv("/wt", token), overseerTools)

				if want := h.LaunchArgv("/wt", token); !slices.Equal(got, want) {
					t.Errorf("argv = %q, want the argv with no tool list %q", got, want)
				}
			})
		}
	}
}

func TestNewSessionArgv_ClaudeCodePutsTheToolListBeforeThePrompt(t *testing.T) {
	const sessionID = "5261db18-8eb8-4f3e-8bbf-f8605bc47f0c"

	tests := []struct {
		name string
		spec harness.LaunchSpec
		want []string
	}{
		{
			name: "tools only",
			spec: harness.LaunchSpec{SessionID: sessionID, Tools: overseerTools},
			want: []string{"claude", "--session-id", sessionID, "--tools", "Bash,Read,Glob,Grep,Skill"},
		},
		{
			name: "tools with a name and a prompt",
			spec: harness.LaunchSpec{SessionID: sessionID, Name: "n", Prompt: "do X", Tools: overseerTools},
			want: []string{"claude", "--session-id", sessionID, "--name", "n", "--tools", "Bash,Read,Glob,Grep,Skill", "--", "do X"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			argv, _, err := harness.NewSessionArgv(registered(t, harness.KindClaudeCode), "/wt", tt.spec)
			if err != nil {
				t.Fatalf("NewSessionArgv: %v", err)
			}

			if !slices.Equal(argv, tt.want) {
				t.Errorf("argv = %q, want %q", argv, tt.want)
			}
		})
	}
}

func TestNewSessionArgv_OtherHarnessesIgnoreTheToolList(t *testing.T) {
	tests := []struct {
		kind harness.Kind
		spec harness.LaunchSpec
	}{
		{harness.KindCodex, harness.LaunchSpec{Prompt: "do X"}},
		{harness.KindCodex, harness.LaunchSpec{}},
		{harness.KindOmp, harness.LaunchSpec{}},
		{harness.KindOpenCode, harness.LaunchSpec{}},
	}

	for _, tt := range tests {
		t.Run(string(tt.kind), func(t *testing.T) {
			h := registered(t, tt.kind)
			want, _, err := harness.NewSessionArgv(h, "/wt", tt.spec)
			if err != nil {
				t.Fatalf("NewSessionArgv with no tool list: %v", err)
			}
			limited := tt.spec
			limited.Tools = overseerTools

			got, _, err := harness.NewSessionArgv(h, "/wt", limited)
			if err != nil {
				t.Fatalf("NewSessionArgv: %v", err)
			}

			if !slices.Equal(got, want) {
				t.Errorf("argv = %q, want the argv with no tool list %q", got, want)
			}
		})
	}
}

func TestResumeArgv_KeepsTheToolListOfAClaudeCodeLaunch(t *testing.T) {
	const sessionID = "5261db18-8eb8-4f3e-8bbf-f8605bc47f0c"
	want := []string{"claude", "--resume", sessionID, "--tools", "Bash,Read,Glob,Grep,Skill"}

	specs := []harness.LaunchSpec{
		{SessionID: sessionID, Tools: overseerTools},
		{SessionID: sessionID, Name: "n", Prompt: "do X", Tools: overseerTools},
		{SessionID: sessionID, Name: "--tools", Tools: overseerTools},
	}

	for _, spec := range specs {
		launchArgv, _, err := harness.NewSessionArgv(registered(t, harness.KindClaudeCode), "/wt", spec)
		if err != nil {
			t.Fatalf("NewSessionArgv: %v", err)
		}

		got, ok := harness.DefaultRegistry.ResumeArgv(launchArgv)

		if !ok || !slices.Equal(got, want) {
			t.Errorf("ResumeArgv(%q) = %q, %v, want %q", launchArgv, got, ok, want)
		}
	}
}

func TestResumeArgv_AddsNoToolListToAClaudeCodeLaunchWithoutOne(t *testing.T) {
	const sessionID = "5261db18-8eb8-4f3e-8bbf-f8605bc47f0c"
	spec := harness.LaunchSpec{SessionID: sessionID, Name: "--tools", Prompt: "do X"}
	launchArgv, _, err := harness.NewSessionArgv(registered(t, harness.KindClaudeCode), "/wt", spec)
	if err != nil {
		t.Fatalf("NewSessionArgv: %v", err)
	}

	got, ok := harness.DefaultRegistry.ResumeArgv(launchArgv)

	if want := []string{"claude", "--resume", sessionID}; !ok || !slices.Equal(got, want) {
		t.Errorf("ResumeArgv(%q) = %q, %v, want %q", launchArgv, got, ok, want)
	}
}
