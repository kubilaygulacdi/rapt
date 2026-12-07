package testhome

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMain(m *testing.M) { os.Exit(Run(m)) }

// TestIsolate: the home and the config directories a command finds are in
// the temp home; Go's cache is not moved.
func TestIsolate(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "APPDATA", "LOCALAPPDATA", "CLAUDE_CONFIG_DIR", "RAPT_HOME", "GOCACHE", "GOENV", "GOPATH"} {
		t.Setenv(name, os.Getenv(name)) // restored afterwards
	}
	cache, _ := os.UserCacheDir()
	if err := Isolate(dir); err != nil {
		t.Fatal(err)
	}
	under := func(p string) bool { return strings.HasPrefix(p, dir+string(filepath.Separator)) }
	home, _ := os.UserHomeDir()
	cfg, _ := os.UserConfigDir()
	if home != dir || !under(cfg) {
		t.Errorf("home %q, config %q, want in %s", home, cfg, dir)
	}
	for _, name := range []string{"CLAUDE_CONFIG_DIR", "RAPT_HOME", "XDG_DATA_HOME", "LOCALAPPDATA"} {
		if !under(os.Getenv(name)) {
			t.Errorf("%s = %q, not in %s", name, os.Getenv(name), dir)
		}
	}
	if c := os.Getenv("GOCACHE"); cache != "" && under(c) {
		t.Errorf("GOCACHE moved into the temp home: %q", c)
	}
}
