package settings

import (
	"fmt"
	"os"
	"path/filepath"
)

// StateDir returns the directory that holds cogitator's durable state. It
// honours $XDG_STATE_HOME and falls back to ~/.local/state/cogitator.
func StateDir() (string, error) {
	base := os.Getenv("XDG_STATE_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve home directory: %w", err)
		}
		base = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(base, "cogitator"), nil
}

// OverseerDir returns the folder of the pinned overseer session. It honours
// $XDG_DATA_HOME and falls back to ~/.local/share/cogitator/overseer.
func OverseerDir() (string, error) {
	return dataRootDefault("overseer")
}
