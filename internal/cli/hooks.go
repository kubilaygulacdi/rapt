package cli

import (
	"cmp"
	"context"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/kubilaygulacdi/rapt/internal/ccgate"
	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/safefs"
)

// passwdHome is my home directory in the user database, which $HOME can't
// move.
var passwdHome = func() string {
	u, err := user.Current()
	if err != nil {
		return ""
	}
	return u.HomeDir
}

// claudeHooks is where the Claude Code that runs this rapt reads hooks,
// for rapt_add_repo's form, which stays closed while one could answer it:
// ~/.claude, by $HOME and by the user database, and $CLAUDE_CONFIG_DIR;
// the managed settings; the working directory and its repo's top. A
// plugin's hook modules are read with hooksClaude's validate, the verdicts
// kept in rapt's data directory (modsCache).
func claudeHooks(ctx context.Context, env Env) ccgate.Settings {
	s := ccgate.Settings{Managed: managedDir(runtime.GOOS)}
	if p, err := config.Resolve(env.Getenv); err == nil {
		if c := hooksClaude(env, p); c != "" {
			s.Mods = &ccgate.Mods{Claude: c, Cache: filepath.Join(p.Data, modsCache)}
		}
	}
	if h := env.Getenv(config.HomeVar()); filepath.IsAbs(h) {
		s.Homes = append(s.Homes, filepath.Join(h, ".claude"))
	}
	if h := passwdHome(); filepath.IsAbs(h) {
		s.Homes = append(s.Homes, filepath.Join(h, ".claude"))
	}
	if d := env.Getenv("CLAUDE_CONFIG_DIR"); filepath.IsAbs(d) {
		s.Homes = append(s.Homes, d)
	}
	s.Homes = slices.Compact(s.Homes)
	for _, v := range ccgate.PluginVars {
		if env.Getenv(v) != "" {
			s.Moved = cmp.Or(s.Moved, v)
		}
	}
	if env.Getwd != nil {
		if wd, err := env.Getwd(); err == nil {
			top, _ := repoTop(ctx, env, wd)
			s.Roots = slices.Compact([]string{wd, cmp.Or(top, wd)})
		}
	}
	return s
}

// modsCache, in rapt's data directory, keeps what 'claude plugin validate'
// said of a plugin's hook modules (ccgate.Mods). The agent's rules deny
// the whole data directory.
const modsCache = "plugin-mods"

// shimClaude, in a workspace's shim directory, names the claude its shim
// runs, for hooksClaude.
const shimClaude = "claude.path"

// hooksClaude is the claude whose 'plugin validate' reads a plugin's hook
// modules: in a rapt ui pane (env's RAPT_SHIM names a workspace's private
// shim directory) the claude its shim runs, else the first claude on PATH
// outside rapt's data directory (no shim); "" for none.
func hooksClaude(env Env, p config.Paths) string {
	if token := env.Getenv("RAPT_SHIM"); tokenRe.MatchString(token) {
		shim := filepath.Join(p.Data, "shim", token)
		if safefs.CheckDir(shim, os.Getuid(), 0o077, false) != nil {
			return ""
		}
		b, err := os.ReadFile(filepath.Join(shim, shimClaude))
		if c := strings.TrimSuffix(string(b), "\n"); err == nil && filepath.IsAbs(c) {
			return c
		}
		return ""
	}
	names := []string{"claude"}
	if runtime.GOOS == "windows" {
		names = []string{"claude.exe"}
	}
	for _, d := range filepath.SplitList(env.Getenv("PATH")) {
		if rel, err := filepath.Rel(p.Data, d); !filepath.IsAbs(d) || err == nil && (rel == "." || filepath.IsLocal(rel)) {
			continue
		}
		for _, n := range names {
			c := filepath.Join(d, n)
			if st, err := os.Stat(c); err == nil && st.Mode().IsRegular() && (runtime.GOOS == "windows" || st.Mode()&0o111 != 0) {
				return c
			}
		}
	}
	return ""
}
