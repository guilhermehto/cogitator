package settings

import (
	"path/filepath"
	"testing"
)

func TestDirs_HonourXDGThenFallBackToHome(t *testing.T) {
	cases := []struct {
		name     string
		resolve  func() (string, error)
		xdgEnv   string
		fallback []string
		leaf     []string
	}{
		{"state dir", StateDir, "XDG_STATE_HOME", []string{".local", "state"}, []string{"cogitator"}},
		{"overseer dir", OverseerDir, "XDG_DATA_HOME", []string{".local", "share"}, []string{"cogitator", "overseer"}},
	}

	for _, tc := range cases {
		t.Run(tc.name+" with XDG set", func(t *testing.T) {
			xdg := t.TempDir()
			t.Setenv(tc.xdgEnv, xdg)

			assertDir(t, tc.resolve, filepath.Join(append([]string{xdg}, tc.leaf...)...))
		})

		t.Run(tc.name+" with XDG unset", func(t *testing.T) {
			home := t.TempDir()
			t.Setenv(tc.xdgEnv, "")
			t.Setenv("HOME", home)

			base := filepath.Join(append([]string{home}, tc.fallback...)...)
			assertDir(t, tc.resolve, filepath.Join(append([]string{base}, tc.leaf...)...))
		})
	}
}

func assertDir(t *testing.T, resolve func() (string, error), want string) {
	t.Helper()

	got, err := resolve()
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
