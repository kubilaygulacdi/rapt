// Package testhome keeps tests out of the real home. Every test package's
// TestMain runs its tests through Run, which first points each variable a
// command could find the home or a config directory by (HOME, USERPROFILE,
// the XDG directories, APPDATA, CLAUDE_CONFIG_DIR, RAPT_HOME) at a fresh
// temp directory, so a test, or a fake claude, git or shim it runs with
// the process's environment, never writes to the real one. The Go
// toolchain's own caches stay where they are, for tests that build rapt.
package testhome

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// Run runs m's tests in a fresh temp home and returns their exit code; the
// home is gone afterwards.
func Run(m *testing.M) int {
	dir, err := os.MkdirTemp("", "rapt-test-home-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "testhome:", err)
		return 1
	}
	defer os.RemoveAll(dir)
	if err := Isolate(dir); err != nil {
		fmt.Fprintln(os.Stderr, "testhome:", err)
		return 1
	}
	return m.Run()
}

// Isolate points the home and config variables at dir, keeping the Go
// toolchain's caches and settings where they were.
func Isolate(dir string) error {
	// Go finds these through the home; pin them first, as go would.
	keep := func(name string, def func() (string, error), elem ...string) {
		if os.Getenv(name) != "" {
			return
		}
		if d, err := def(); err == nil && d != "" {
			os.Setenv(name, filepath.Join(append([]string{d}, elem...)...))
		}
	}
	keep("GOCACHE", os.UserCacheDir, "go-build")
	keep("GOENV", os.UserConfigDir, "go", "env")
	keep("GOPATH", os.UserHomeDir, "go")

	for name, sub := range map[string]string{
		"HOME":              "",
		"USERPROFILE":       "",
		"XDG_CONFIG_HOME":   ".config",
		"XDG_DATA_HOME":     filepath.Join(".local", "share"),
		"XDG_STATE_HOME":    filepath.Join(".local", "state"),
		"XDG_CACHE_HOME":    ".cache",
		"APPDATA":           filepath.Join("AppData", "Roaming"),
		"LOCALAPPDATA":      filepath.Join("AppData", "Local"),
		"CLAUDE_CONFIG_DIR": ".claude",
		"RAPT_HOME":         "rapt",
	} {
		if err := os.Setenv(name, filepath.Join(dir, sub)); err != nil {
			return fmt.Errorf("set %s: %w", name, err)
		}
	}
	return nil
}
