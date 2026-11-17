package harness

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/kubilaygulacdi/rapt/internal/envvar"
)

// envKeep and envKeepPrefixes are the variables claude gets from rapt's own
// environment: what it needs to run, to reach the network through a proxy,
// and to authenticate to the model, as Claude Code documents them. Anything
// else could change how it behaves (NODE_OPTIONS, GIT_*, CLAUDE_CONFIG_DIR,
// the other CLAUDE_CODE_* switches, a parent session's CLAUDECODE), so it is
// dropped.
var (
	envKeep = []string{
		"HOME", "PATH", "USER", "LOGNAME", "SHELL", "LANG", "TMPDIR", "TZ", "TERM",
		"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "all_proxy", "no_proxy",
		"NODE_EXTRA_CA_CERTS", "SSL_CERT_FILE", // a proxy's CA
		"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY", "CLOUD_ML_REGION",
	}
	envKeepPrefixes = []string{"LC_", "ANTHROPIC_", "AWS_", "GOOGLE_", "CLOUDSDK_", "VERTEX_REGION_"}
	// envKeepWindows is what claude needs on top on Windows, where names
	// are case-insensitive: its home and login (USERPROFILE, APPDATA,
	// LOCALAPPDATA), its temp directory (TEMP, TMP), and the system to
	// find and start programs in (SYSTEMROOT, PATHEXT, COMSPEC).
	envKeepWindows = []string{"USERPROFILE", "APPDATA", "LOCALAPPDATA", "TEMP", "TMP", "SYSTEMROOT", "PATHEXT", "COMSPEC"}
)

// raptEnv are the variables rapt sets for claude; env adds two more. No
// kept variable can clash with them.
//
//   - Git must ignore a bare repository it was not pointed at, so committed
//     HEAD, objects/ and refs/ files with a hostile config cannot turn the
//     snapshot into one, and must not look above the snapshot. Claude Code
//     2.1.322 scrubs GIT_* from the git it runs, so these GIT_* variables
//     reach only other git processes; what reaches Claude Code's own git is
//     safe.bareRepository in the global git config that env points
//     XDG_CONFIG_HOME at (see gitConfig).
//   - Claude Code runs no git status or git log for its system prompt, and
//     attaches no file a prompt @-mentions.
var raptEnv = []string{
	"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=safe.bareRepository", "GIT_CONFIG_VALUE_0=explicit",
	"CLAUDE_CODE_DISABLE_GIT_INSTRUCTIONS=1", "CLAUDE_CODE_DISABLE_FILE_MENTIONS=1",
}

// gitConfig is the global git config claude's git reads, through
// XDG_CONFIG_HOME. Git reads ~/.gitconfig after it, so a user who sets
// safe.bareRepository there overrides it.
const gitConfig = "[safe]\n\tbareRepository = explicit\n"

// env returns claude's environment for a run in dir with gitConfig in
// xdg/git/config (both "" for Detect): the kept variables of c.Env, or of
// os.Environ() if c.Env is nil, one entry each, then raptEnv,
// GIT_CEILING_DIRECTORIES and XDG_CONFIG_HOME.
func (c *Claude) env(dir, xdg string) []string { return c.envOn(runtime.GOOS, dir, xdg) }

// envOn is env on goos.
func (c *Claude) envOn(goos, dir, xdg string) []string {
	src := c.Env
	if src == nil {
		src = os.Environ()
	}
	names, keep := envvar.Of(goos), envKeep
	if goos == "windows" {
		keep = slices.Concat(envKeep, envKeepWindows)
	}
	var out []string
	for _, kv := range src {
		k, v, ok := strings.Cut(kv, "=")
		if ok && (slices.ContainsFunc(keep, func(n string) bool { return names.Same(k, n) }) ||
			slices.ContainsFunc(envKeepPrefixes, func(p string) bool { return names.HasPrefix(k, p) })) {
			out = names.Set(out, k, v)
		}
	}
	out = append(out, raptEnv...)
	if dir != "" {
		out = append(out, "GIT_CEILING_DIRECTORIES="+filepath.Dir(dir))
	}
	if xdg != "" {
		out = append(out, "XDG_CONFIG_HOME="+xdg)
	}
	return out
}

// writeGitConfig creates a private temp directory holding gitConfig as
// git/config, for XDG_CONFIG_HOME, and returns it. The caller removes it.
func writeGitConfig() (string, error) {
	dir, err := os.MkdirTemp("", "rapt-git-")
	if err != nil {
		return "", fmt.Errorf("create git config: %w", err)
	}
	if err = os.Mkdir(filepath.Join(dir, "git"), 0o700); err == nil {
		err = os.WriteFile(filepath.Join(dir, "git", "config"), []byte(gitConfig), 0o600)
	}
	if err != nil {
		os.RemoveAll(dir)
		return "", fmt.Errorf("create git config: %w", err)
	}
	return dir, nil
}
