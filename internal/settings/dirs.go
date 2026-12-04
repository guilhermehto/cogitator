package settings

// StateDir returns the directory that holds cogitator's durable state. It
// honours $XDG_STATE_HOME and falls back to ~/.local/state/cogitator.
func StateDir() (string, error) {
	return rosterDir()
}
