// Package overseer owns the folder of the overseer session: the files that
// give the session its role, its permissions and its snapshot at start, and
// the guide that `cogitator guide` prints. It must not import bubbletea or
// internal/ui.
package overseer

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/guilhermehto/cogitator/internal/installkit"
	"github.com/guilhermehto/cogitator/internal/pathnorm"
)

const (
	// primeSubcommand is the command line, after the binary, that prints the
	// snapshot of the sessions.
	primeSubcommand = "overseer prime"

	// claudeFile sends Claude Code, which reads CLAUDE.md and not AGENTS.md,
	// to the role file.
	claudeFile = "@AGENTS.md\n"

	// primeEvents are the session starts that lose the older snapshot or
	// make it old: a new session, a resume, /clear and a compaction.
	primeEvents = "startup|resume|clear|compact"
)

//go:embed templates/overseer-role.md
var roleFile string

type folderFile struct {
	// path is relative to the overseer folder.
	path    string
	content []byte
}

// Ensure writes the files of the overseer folder dir, each only when its
// content differs. binary is the absolute path of the cogitator binary that
// the session start hook runs, and feedSocket is the socket of the running
// TUI, which the sandbox of the session must allow. A folder inside a git
// work tree is refused and nothing is written: the session must not get the
// instructions and the edit rights of a repository.
func Ensure(dir, binary, feedSocket string) error {
	if !filepath.IsAbs(dir) || !filepath.IsAbs(binary) || !filepath.IsAbs(feedSocket) {
		return fmt.Errorf("overseer: the folder %q, the binary %q and the feed socket %q must be absolute paths", dir, binary, feedSocket)
	}

	gitEntry, inWorkTree, err := enclosingGitEntry(dir)
	if err != nil {
		return fmt.Errorf("overseer: resolve the folder %s: %w", dir, err)
	}
	if inWorkTree {
		return fmt.Errorf("overseer: the folder %s is inside a git work tree (%s)", dir, gitEntry)
	}

	settingsFile, err := profile(binary, feedSocket)
	if err != nil {
		return fmt.Errorf("overseer: encode the settings: %w", err)
	}

	files := []folderFile{
		{"AGENTS.md", []byte(roleFile)},
		{"CLAUDE.md", []byte(claudeFile)},
		{filepath.Join(".claude", "settings.json"), settingsFile},
		{filepath.Join(".claude", "skills", "cogitator", "SKILL.md"), []byte(SkillStub())},
	}
	for _, file := range files {
		if err := writeIfChanged(filepath.Join(dir, file.path), file.content); err != nil {
			return fmt.Errorf("overseer: write %s: %w", file.path, err)
		}
	}
	return nil
}

// enclosingGitEntry returns the .git entry of the work tree that holds dir.
// It follows the rule of git: a directory is in a work tree when it or one of
// its parents has a .git entry. dir does not have to exist.
func enclosingGitEntry(dir string) (gitEntry string, found bool, err error) {
	// A symbolic link can lead into a work tree that the written path does
	// not show.
	current, err := pathnorm.Canonical(dir)
	if err != nil {
		return "", false, err
	}

	for {
		candidate := filepath.Join(current, ".git")
		if _, err := os.Lstat(candidate); err == nil {
			return candidate, true, nil
		}

		parent := filepath.Dir(current)
		if parent == current {
			return "", false, nil
		}
		current = parent
	}
}

func writeIfChanged(path string, content []byte) error {
	current, err := os.ReadFile(path)
	if err == nil && bytes.Equal(current, content) {
		return nil
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return installkit.WriteFileAtomic(path, content, 0o644)
}

type claudeSettings struct {
	Permissions permissions            `json:"permissions"`
	Sandbox     sandbox                `json:"sandbox"`
	Hooks       map[string][]hookGroup `json:"hooks"`
}

type permissions struct {
	Allow []string `json:"allow"`
	Deny  []string `json:"deny"`
}

type sandbox struct {
	Network network `json:"network"`
}

type network struct {
	AllowUnixSockets []string `json:"allowUnixSockets"`
}

type hookGroup struct {
	Matcher string        `json:"matcher"`
	Hooks   []hookCommand `json:"hooks"`
}

type hookCommand struct {
	Type    string `json:"type"`
	Command string `json:"command"`
}

// profile returns the Claude Code settings of the overseer folder. They set
// no permission mode and no bypass, so the mode of the user applies. The
// lists name subcommands only: `cogitator` with no subcommand starts the TUI,
// and `harness-exec` runs any command line.
//
// Claude Code ignores the two lists, with no error, on a machine whose
// managed settings permit managed permission rules only (see
// testdata/profile/README.md). The role file therefore also forbids edits.
func profile(binary, feedSocket string) ([]byte, error) {
	document := claudeSettings{
		Permissions: permissions{
			Allow: []string{
				"Bash(cogitator sessions:*)",
				"Bash(cogitator standup:*)",
				"Bash(cogitator jump:*)",
				"Bash(cogitator dispatch:*)",
				"Bash(cogitator workspaces:*)",
				"Bash(cogitator guide:*)",
				"Bash(cogitator " + primeSubcommand + ":*)",
				"Bash(bd:*)",
				"Read",
				"Glob",
				"Grep",
				"Skill",
			},
			Deny: []string{"Edit", "Write", "NotebookEdit", "WebFetch", "WebSearch"},
		},
		Sandbox: sandbox{Network: network{AllowUnixSockets: []string{feedSocket}}},
		Hooks: map[string][]hookGroup{
			"SessionStart": {{
				Matcher: primeEvents,
				Hooks:   []hookCommand{{Type: "command", Command: installkit.HookCommand(binary, primeSubcommand)}},
			}},
		},
	}

	encoded, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(encoded, '\n'), nil
}
