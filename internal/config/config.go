package config

import (
	"os"
	"path/filepath"
	"time"
)

// Config centralizes runtime tunables. Values are currently static defaults;
// no env or file-based overrides are wired yet.
type Config struct {
	RecentWindow            time.Duration
	PollEvery               time.Duration
	RecencyPollEvery        time.Duration
	FocusPollEvery          time.Duration
	StatusDeadline          time.Duration
	MessageActivityDebounce time.Duration
	DiscoveryBrowseTimeout  time.Duration
	DiscoverySleep          time.Duration
	HTTPTimeout             time.Duration
	EventBackoffMax         time.Duration
	PermissionSyncTimeout   time.Duration
	RecentSyncTimeout       time.Duration
	SessionLookupTimeout    time.Duration
	UnreachableThreshold    int
	// InactiveHideAfter hides idle sessions from the sessions pane once
	// their last activity is older than this threshold. Sessions needing
	// attention (permission, question, error) are never hidden regardless
	// of age. A non-positive value disables the rule.
	InactiveHideAfter time.Duration

	// AttentionSettle is how long a session's new attention must hold before
	// it shows, damping flicker from bursty status relays. Becoming active
	// shows at once. A non-positive value shows every change immediately.
	AttentionSettle time.Duration

	// CodexEnabled enables the polled Codex session monitor. Default false.
	// When false, no Codex provider is started and cogitator behaves exactly
	// as before Codex support was added.
	CodexEnabled bool

	// CodexHome is the path to the Codex home directory (CODEX_HOME). When
	// empty the provider defaults to ~/.codex (resolved by the reader).
	// Populated from the CODEX_HOME environment variable in Default().
	CodexHome string

	// CodexPollInterval is how often the Codex provider polls CODEX_HOME.
	CodexPollInterval time.Duration

	// CodexRecencyWindow is the duration within which a session's last
	// activity is considered "live" (SourceLive). Sessions older than this
	// window are labelled SourceRecent.
	CodexRecencyWindow time.Duration

	// ClaudeCodeEnabled enables the polled Claude Code session monitor.
	// When false, no Claude Code provider is started and cogitator behaves
	// exactly as before Claude Code support was added.
	ClaudeCodeEnabled bool

	// ClaudeCodeHome is the path to the Claude home directory (CLAUDE_HOME).
	// When empty the provider defaults to ~/.claude (resolved by the reader).
	// Populated from the CLAUDE_HOME environment variable in Default().
	ClaudeCodeHome string

	// ClaudeCodePollInterval is how often the Claude Code provider polls
	// ClaudeCodeHome.
	ClaudeCodePollInterval time.Duration

	// ClaudeCodeRecencyWindow is the duration within which a session's last
	// activity is considered "live" (SourceLive). Sessions older than this
	// window are labelled SourceRecent.
	ClaudeCodeRecencyWindow time.Duration

	// OmpEnabled enables the polled Oh My Pi (omp) session monitor. When
	// false, no omp provider is started and cogitator behaves exactly as
	// before omp support was added.
	OmpEnabled bool

	// OmpHome is the omp agent directory (the parent of sessions/). When empty
	// the reader resolves $PI_CODING_AGENT_DIR, then $PI_CONFIG_DIR/agent, then
	// ~/.omp/agent. Populated from PI_CODING_AGENT_DIR in Default().
	OmpHome string

	// OmpPollInterval is how often the omp provider polls OmpHome.
	OmpPollInterval time.Duration

	// OmpRecencyWindow is the duration within which a session's last activity
	// is considered "live" (SourceLive). Sessions older than this window are
	// labelled SourceRecent.
	OmpRecencyWindow time.Duration

	// DispatchMaxJobs is how many dispatches can run at the same time. One
	// more gets the error busy.
	DispatchMaxJobs int

	// DispatchJobRetention is how long the result of a dispatch waits for a
	// caller, after each caller of the dispatch got the error pending.
	DispatchJobRetention time.Duration

	// DispatchLaunchCheck is how long a dispatch waits for the window of its
	// launch, and then for the pane to take the first prompt.
	DispatchLaunchCheck time.Duration

	// DispatchRecordTimeout is how long a dispatch waits for the writer of
	// the session records.
	DispatchRecordTimeout time.Duration

	// DispatchDeliveryWait is how long a dispatch waits for the session to
	// report that it took the first prompt.
	DispatchDeliveryWait time.Duration
}

// codexHomeDirExists reports whether the resolved Codex home directory exists
// and is a directory. It mirrors the resolution logic used by the Codex
// provider: $CODEX_HOME when set, otherwise ~/.codex.
func codexHomeDirExists() bool {
	dir := os.Getenv("CODEX_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return false
		}
		dir = filepath.Join(home, ".codex")
	}
	info, err := os.Stat(dir)
	return err == nil && info.IsDir()
}

// claudeProjectsDirExists reports whether the resolved Claude home projects
// directory exists and is a directory. It mirrors the resolution logic used by
// the Claude Code provider: $CLAUDE_HOME when set, otherwise ~/.claude.
// Detection checks the projects subdirectory to avoid false positives from an
// empty ~/.claude directory.
func claudeProjectsDirExists() bool {
	dir := os.Getenv("CLAUDE_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return false
		}
		dir = filepath.Join(home, ".claude")
	}
	info, err := os.Stat(filepath.Join(dir, "projects"))
	return err == nil && info.IsDir()
}

// ompAgentDirExists reports whether the resolved omp agent directory exists
// and is a directory. It mirrors the resolution logic used by the omp provider:
// $PI_CODING_AGENT_DIR when set, otherwise $PI_CONFIG_DIR/agent, otherwise
// ~/.omp/agent.
func ompAgentDirExists() bool {
	dir := os.Getenv("PI_CODING_AGENT_DIR")
	if dir == "" {
		if cfg := os.Getenv("PI_CONFIG_DIR"); cfg != "" {
			dir = filepath.Join(cfg, "agent")
		} else {
			home, err := os.UserHomeDir()
			if err != nil {
				return false
			}
			dir = filepath.Join(home, ".omp", "agent")
		}
	}
	info, err := os.Stat(dir)
	return err == nil && info.IsDir()
}

func Default() *Config {
	return &Config{
		RecentWindow:            30 * time.Minute,
		PollEvery:               5 * time.Second,
		RecencyPollEvery:        30 * time.Second,
		FocusPollEvery:          2 * time.Second,
		StatusDeadline:          3 * time.Second,
		MessageActivityDebounce: 250 * time.Millisecond,
		DiscoveryBrowseTimeout:  4 * time.Second,
		DiscoverySleep:          3 * time.Second,
		HTTPTimeout:             10 * time.Second,
		EventBackoffMax:         5 * time.Second,
		PermissionSyncTimeout:   5 * time.Second,
		RecentSyncTimeout:       8 * time.Second,
		SessionLookupTimeout:    5 * time.Second,
		UnreachableThreshold:    3,
		InactiveHideAfter:       5 * time.Minute,
		AttentionSettle:         5 * time.Second,

		CodexEnabled:       codexHomeDirExists(),
		CodexHome:          os.Getenv("CODEX_HOME"),
		CodexPollInterval:  5 * time.Second,
		CodexRecencyWindow: 30 * time.Minute,

		ClaudeCodeEnabled:       claudeProjectsDirExists(),
		ClaudeCodeHome:          os.Getenv("CLAUDE_HOME"),
		ClaudeCodePollInterval:  5 * time.Second,
		ClaudeCodeRecencyWindow: 30 * time.Minute,

		OmpEnabled:       ompAgentDirExists(),
		OmpHome:          os.Getenv("PI_CODING_AGENT_DIR"),
		OmpPollInterval:  5 * time.Second,
		OmpRecencyWindow: 30 * time.Minute,

		DispatchMaxJobs:       4,
		DispatchJobRetention:  10 * time.Minute,
		DispatchLaunchCheck:   5 * time.Second,
		DispatchRecordTimeout: 10 * time.Second,
		DispatchDeliveryWait:  45 * time.Second,
	}
}
