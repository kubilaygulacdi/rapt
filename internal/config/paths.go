// Package config resolves where rapt keeps its files.
package config

import (
	"fmt"
	"path/filepath"
)

// Paths are the directories rapt keeps its files in.
type Paths struct {
	Config string // identity, project mappings, settings
	Data   string // drafts, transcripts, audit log, hub checkout
}

// Resolve works out rapt's directories from the environment, the same way on
// Linux and macOS:
//
//   - RAPT_HOME set: $RAPT_HOME/config and $RAPT_HOME/data. Tests and a
//     two-person setup on one machine use this.
//   - otherwise: $XDG_CONFIG_HOME/rapt and $XDG_DATA_HOME/rapt, falling back
//     to ~/.config/rapt and ~/.local/share/rapt.
//
// Empty variables count as unset. Relative XDG values are ignored, as the XDG
// Base Directory spec requires; a relative RAPT_HOME is an error.
//
// Resolve creates nothing. Whoever writes first creates the directory, 0700.
// getenv is os.Getenv in production; tests pass a fake.
func Resolve(getenv func(string) string) (Paths, error) {
	if home := getenv("RAPT_HOME"); home != "" {
		if !filepath.IsAbs(home) {
			return Paths{}, fmt.Errorf("RAPT_HOME must be an absolute path, got %q", home)
		}
		return Paths{
			Config: filepath.Join(home, "config"),
			Data:   filepath.Join(home, "data"),
		}, nil
	}

	configBase, err := xdgDir(getenv, "XDG_CONFIG_HOME", ".config")
	if err != nil {
		return Paths{}, err
	}
	dataBase, err := xdgDir(getenv, "XDG_DATA_HOME", filepath.Join(".local", "share"))
	if err != nil {
		return Paths{}, err
	}
	return Paths{
		Config: filepath.Join(configBase, "rapt"),
		Data:   filepath.Join(dataBase, "rapt"),
	}, nil
}

// xdgDir returns $key if it is an absolute path, else $HOME/fallback.
func xdgDir(getenv func(string) string, key, fallback string) (string, error) {
	if dir := getenv(key); filepath.IsAbs(dir) {
		return filepath.Clean(dir), nil
	}
	home := getenv("HOME")
	if !filepath.IsAbs(home) {
		return "", fmt.Errorf("cannot find the home directory: HOME is not set or not absolute (set %s or RAPT_HOME instead)", key)
	}
	return filepath.Join(home, fallback), nil
}
