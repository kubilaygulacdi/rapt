// Package config resolves where rapt keeps its files.
package config

import (
	"fmt"
	"path/filepath"
	"runtime"
)

// Paths are the directories rapt keeps its files in.
type Paths struct {
	Config string // identity, project mappings, settings
	Data   string // drafts, transcripts, audit log, hub checkout
}

// Resolve works out rapt's directories from the environment:
//
//   - RAPT_HOME set: $RAPT_HOME/config and $RAPT_HOME/data. Tests and a
//     two-person setup on one machine use this.
//   - otherwise: $XDG_CONFIG_HOME/rapt and $XDG_DATA_HOME/rapt, falling back
//     on Linux and macOS to ~/.config/rapt and ~/.local/share/rapt, and on
//     Windows to %LOCALAPPDATA%\rapt\config and %LOCALAPPDATA%\rapt\data
//     (%USERPROFILE%\AppData\Local without LOCALAPPDATA). Not %APPDATA%: it
//     roams to a server on domain machines, and would carry key.pem there.
//
// Empty variables count as unset. Relative XDG and LOCALAPPDATA values are
// ignored, as the XDG Base Directory spec requires; a relative RAPT_HOME is
// an error.
//
// Resolve creates nothing. Whoever writes first creates the directory, 0700.
// getenv is os.Getenv in production; tests pass a fake.
func Resolve(getenv func(string) string) (Paths, error) { return resolve(runtime.GOOS, getenv) }

// resolve is Resolve on goos.
func resolve(goos string, getenv func(string) string) (Paths, error) {
	if home := getenv("RAPT_HOME"); home != "" {
		if !filepath.IsAbs(home) {
			return Paths{}, fmt.Errorf("RAPT_HOME must be an absolute path, got %q", home)
		}
		return Paths{
			Config: filepath.Join(home, "config"),
			Data:   filepath.Join(home, "data"),
		}, nil
	}

	configDir, err := dir(goos, getenv, "XDG_CONFIG_HOME", ".config", "config")
	if err != nil {
		return Paths{}, err
	}
	dataDir, err := dir(goos, getenv, "XDG_DATA_HOME", filepath.Join(".local", "share"), "data")
	if err != nil {
		return Paths{}, err
	}
	return Paths{Config: configDir, Data: dataDir}, nil
}

// dir is $key/rapt if $key is an absolute path, else $HOME/fallback/rapt, or
// on Windows rapt\sub in the local app data directory.
func dir(goos string, getenv func(string) string, key, fallback, sub string) (string, error) {
	if d := getenv(key); filepath.IsAbs(d) {
		return filepath.Join(d, "rapt"), nil
	}
	if goos == "windows" {
		local := getenv("LOCALAPPDATA")
		if p := getenv("USERPROFILE"); !filepath.IsAbs(local) && filepath.IsAbs(p) {
			local = filepath.Join(p, "AppData", "Local")
		}
		if !filepath.IsAbs(local) {
			return "", fmt.Errorf("cannot find the local app data directory: LOCALAPPDATA and USERPROFILE are not set or not absolute (set LOCALAPPDATA, %s or RAPT_HOME instead)", key)
		}
		return filepath.Join(local, "rapt", sub), nil
	}
	home := getenv("HOME")
	if !filepath.IsAbs(home) {
		return "", fmt.Errorf("cannot find the home directory: HOME is not set or not absolute (set %s or RAPT_HOME instead)", key)
	}
	return filepath.Join(home, fallback, "rapt"), nil
}

// HomeVar is the variable that names the home directory: USERPROFILE on
// Windows, as os.UserHomeDir reads it, else HOME.
func HomeVar() string { return homeVar(runtime.GOOS) }

func homeVar(goos string) string {
	if goos == "windows" {
		return "USERPROFILE"
	}
	return "HOME"
}
