package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/kubilaygulacdi/rapt/internal/ccgate"
	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/integration"
	"github.com/kubilaygulacdi/rapt/internal/safefs"
)

// experiments, in rapt's config directory, names the experiments the
// person turned on ('rapt experiment on'), one per line, and, as -name,
// those they turned off. The agent's sandbox can't read or write it.
const experiments = "experiments"

// defaultOn are the experiments on unless the person turns them off.
var defaultOn = []string{ccgate.Experiment}

// experimentOn reports whether name is on, in rapt's config directory at
// p: turned on, or on by default with no experiments file at all. A file
// that names neither name nor -name, as 'rapt experiment off' left one
// before claude-gate was on by default, or one rapt can't read, is off.
func experimentOn(p config.Paths, name string) bool {
	l, err := experimentList(p)
	switch {
	case slices.Contains(l, "-"+name):
		return false
	case slices.Contains(l, name):
		return true
	}
	return errors.Is(err, fs.ErrNotExist) && slices.Contains(defaultOn, name)
}

// experimentList is the lines of the experiments file: name, or -name.
func experimentList(p config.Paths) (on []string, err error) {
	b, err := os.ReadFile(filepath.Join(p.Config, experiments))
	for l := range strings.Lines(string(b)) {
		if l = strings.TrimSpace(l); l != "" {
			on = append(on, l)
		}
	}
	return on, err
}

func experimentCmd() *command {
	return &command{
		name:  "experiment",
		args:  "[on|off <name>]",
		short: "Turn an experiment on or off for you, or list those on",
		long: `Turn an experiment on or off for you, kept in rapt's config directory, or
with no arguments list those on. One exists, on unless you turn it off:

claude-gate: in a rapt ui pane's claude, on Linux and macOS, rapt asks you
whether to send a draft in Claude Code's own dialog, with a field for
each answer left to you, as well as in rapt's inbox. A claude started
with --settings, --add-dir, --plugin-dir, --agents or --setting-sources
of yours, or elsewhere, keeps the inbox only. Restart rapt ui after
turning it on or off.`,
		run: func(ctx context.Context, env Env, args []string) error {
			p, err := config.Resolve(env.Getenv)
			if err != nil {
				return fmt.Errorf("resolve paths: %w", err)
			}
			on, _ := experimentList(p)
			if len(args) == 0 {
				for _, n := range []string{ccgate.Experiment} {
					if experimentOn(p, n) {
						fmt.Fprintln(env.Stdout, n)
					}
				}
				return nil
			}
			if len(args) != 2 || args[0] != "on" && args[0] != "off" || args[1] != ccgate.Experiment {
				return usageError{"want on or off and an experiment's name: " + ccgate.Experiment}
			}
			on = slices.DeleteFunc(on, func(n string) bool { return n == args[1] || n == "-"+args[1] })
			if args[0] == "on" {
				on = append(on, args[1])
			} else {
				on = append(on, "-"+args[1])
			}
			if err := os.MkdirAll(p.Config, 0o700); err != nil {
				return fmt.Errorf("create rapt's config directory: %w", err)
			}
			name := filepath.Join(p.Config, experiments)
			text := strings.Join(on, "\n")
			if text != "" {
				text += "\n"
			}
			if err := os.WriteFile(name+".new", []byte(text), 0o600); err != nil {
				return fmt.Errorf("write %s: %w", name, err)
			}
			if err := os.Rename(name+".new", name); err != nil {
				return fmt.Errorf("write %s: %w", name, err)
			}
			fmt.Fprintf(env.Stdout, "%s is %s. Restart rapt ui for its panes.\n", args[1], args[0])
			return nil
		},
	}
}

// gateFlags are claude's flags that would replace or add to what rapt ui
// gives a pane's claude, or read hooks rapt can't see, or run it headless,
// with no person at its dialog (-p and its streams): a claude started with
// one gets no gate, nor one whose standard input is no terminal.
var gateFlags = []string{"--settings", "--add-dir", "--plugin-dir", "--agents", "--setting-sources", "-p", "--print", "--input-format", "--output-format"}

// gateRecord, in a workspace's shim directory under gate/<claude's PID>,
// is what 'rapt claude-start' saw as that claude started: the first file
// that could name an Elicitation hook then, "" for none, with, for a
// plugin's hook module, the plugin and what it hooks (ccgate.Hook), and
// when that process started (procStart), so a later one with its PID is
// not it.
type gateRecord struct {
	Hook   string `json:"hook"`
	Plugin string `json:"plugin,omitempty"`
	What   string `json:"what,omitempty"`
	Mod    bool   `json:"mod,omitempty"`
	Start  string `json:"start"`
}

// claudeStartCmd is what a rapt ui pane's claude script runs right before
// it execs claude, in the gate's workspaces only: it records, for the
// shell about to become claude, that rapt ui started it, and the hooks
// Claude Code reads at its start.
func claudeStartCmd() *command {
	return &command{
		name:   "claude-start",
		hidden: true,
		args:   "[claude's arguments]",
		short:  "Record a rapt ui pane's claude as it starts, for the claude-gate experiment (rapt ui's shim runs it)",
		run: func(ctx context.Context, env Env, args []string) error {
			p, err := config.Resolve(env.Getenv)
			token := env.Getenv("RAPT_SHIM")
			if err != nil || !tokenRe.MatchString(token) {
				return nil
			}
			// A record of an earlier process with this PID goes first,
			// whatever follows.
			name := filepath.Join(p.Data, "shim", token, "gate", strconv.Itoa(os.Getppid()))
			if err := os.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("remove an old record: %w", err)
			}
			if env.IsTerminal == nil || !env.IsTerminal() || slices.ContainsFunc(args, func(a string) bool {
				return slices.ContainsFunc(gateFlags, func(f string) bool { return a == f || strings.HasPrefix(a, f+"=") })
			}) {
				return nil // a headless claude, or one whose settings rapt doesn't read
			}
			start, ok := procStart(os.Getppid())
			shim, why := gateShim(env, p)
			if why != "" || !ok || !gateDir(env, shim) {
				return nil // no gate: elsewhere rapt ui guards no .claude
			}
			_, h := claudeHooks(ctx, env).Find()
			b, _ := json.Marshal(gateRecord{Hook: h.File, Plugin: h.Plugin, What: h.What, Mod: h.Mod, Start: start})
			if err := os.Mkdir(filepath.Dir(name), 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
				return fmt.Errorf("record claude's start: %w", err)
			}
			if err := os.WriteFile(name+".new", b, 0o600); err != nil {
				return fmt.Errorf("record claude's start: %w", err)
			}
			return os.Rename(name+".new", name)
		},
	}
}

// gateShim is the shim directory of the rapt ui workspace whose RAPT_SHIM
// env holds, if the person turned the gate on, that workspace runs and
// gave its claude the gate (its gate file); else why not.
func gateShim(env Env, p config.Paths) (shim, why string) {
	token := env.Getenv("RAPT_SHIM")
	if !experimentOn(p, ccgate.Experiment) {
		return "", "the claude-gate experiment is off"
	}
	shim = filepath.Join(p.Data, "shim", token)
	if !tokenRe.MatchString(token) || safefs.CheckDir(shim, os.Getuid(), 0o077, false) != nil {
		return "", notPane
	}
	f, err := os.Open(filepath.Join(shim, ".lock"))
	if err != nil {
		return "", notPane
	}
	defer f.Close()
	if safefs.Lock(f, safefs.LockSh|safefs.LockNB) == nil { // no workspace holds it
		return "", notPane
	}
	if _, err := os.Stat(filepath.Join(shim, "gate", "on")); err != nil {
		return "", "rapt ui started before the claude-gate experiment was on: restart rapt ui"
	}
	return shim, ""
}

// gateDir reports whether claude, about to start in env's working
// directory, runs in one of the directories the gate/on file of shim
// names, whose .claude rapt ui guards: in another (a pane that changed
// directory) the agent could write a skill with a hook there.
func gateDir(env Env, shim string) bool {
	b, err := os.ReadFile(filepath.Join(shim, "gate", "on"))
	if err != nil || env.Getwd == nil {
		return false
	}
	wd, err := env.Getwd()
	if err != nil {
		return false
	}
	real := func(p string) string {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return r
		}
		return p
	}
	for d := range strings.Lines(string(b)) {
		if d = strings.TrimSuffix(d, "\n"); filepath.IsAbs(d) && real(d) == real(wd) {
			return true
		}
	}
	return false
}

// notPane is why a 'rapt mcp' outside a running rapt ui pane's claude has
// no gate.
const notPane = "this claude is not a running rapt ui pane's"

// gateSession is ccgate.Gate.Session for the 'rapt mcp' that runs with env:
// the gate only on Linux and macOS, in a rapt ui pane's claude that
// 'rapt claude-start' recorded as its parent (claudeStartCmd).
func gateSession(env Env, p config.Paths) func() (why string, hook ccgate.Hook) {
	return func() (string, ccgate.Hook) {
		if runtime.GOOS == "windows" {
			return "the claude-gate experiment is not on Windows", ccgate.Hook{}
		}
		shim, why := gateShim(env, p)
		if why != "" {
			return why, ccgate.Hook{}
		}
		ppid := os.Getppid()
		b, err := os.ReadFile(filepath.Join(shim, "gate", strconv.Itoa(ppid)))
		var r gateRecord
		if err == nil {
			err = json.Unmarshal(b, &r)
		}
		if start, ok := procStart(ppid); err != nil || !ok || r.Start != start {
			return "this claude didn't start with rapt ui's settings alone", ccgate.Hook{}
		}
		return "", ccgate.Hook{File: r.Hook, Plugin: r.Plugin, What: r.What, Mod: r.Mod && r.Hook != ""}
	}
}

// passwdHome is my home directory in the user database, which $HOME can't
// move.
var passwdHome = func() string {
	u, err := user.Current()
	if err != nil {
		return ""
	}
	return u.HomeDir
}

// claudeHooks is where the Claude Code that runs this rapt reads hooks:
// ~/.claude, by $HOME and by the user database, and $CLAUDE_CONFIG_DIR;
// the managed settings; the working directory and its repo's top. A
// plugin's hook modules are read with gateClaude's validate, the verdicts
// kept in rapt's data directory (modsCache).
func claudeHooks(ctx context.Context, env Env) ccgate.Settings {
	s := ccgate.Settings{Managed: managedDir(runtime.GOOS)}
	if p, err := config.Resolve(env.Getenv); err == nil {
		if c := gateClaude(env, p); c != "" {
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
// runs, for gateClaude.
const shimClaude = "claude.path"

// gateClaude is the claude whose 'plugin validate' reads a plugin's hook
// modules: in a rapt ui pane (env's RAPT_SHIM names a workspace's private
// shim directory) the claude its shim runs, else the first claude on PATH
// outside rapt's data directory (no shim); "" for none.
func gateClaude(env Env, p config.Paths) string {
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

// explicit reports whether the person turned claude-gate on themselves.
func explicit(p config.Paths) bool {
	l, _ := experimentList(p)
	return slices.Contains(l, ccgate.Experiment)
}

// gateCheck is the claude-gate line of 'rapt integration status', if the
// person turned it on: whether a hook file Claude Code reads here, which
// keeps rapt's dialog closed, names that file, as the dialog's fallback
// line can't.
func gateCheck(ctx context.Context, env Env) []integration.Check {
	p, err := config.Resolve(env.Getenv)
	if err != nil || !experimentOn(p, ccgate.Experiment) || runtime.GOOS == "windows" && !explicit(p) {
		return nil // on Windows, only if the person turned it on
	}
	c := integration.Check{Name: ccgate.Experiment, OK: true, Detail: "on: no hook file here could answer its dialog in a rapt ui pane"}
	if runtime.GOOS == "windows" {
		c.OK, c.Detail = false, "on, but not on Windows: drafts wait in rapt's inbox"
	} else if _, h := claudeHooks(ctx, env).Find(); h.Mod {
		what := "a hook module rapt can't read"
		if h.What != "" {
			what = "a hook module that handles " + h.What
		}
		c.OK, c.Detail = false, cmp.Or(h.Plugin, "a plugin")+" ("+h.File+") names "+what+", which could answer its dialog in your place, so the dialog stays closed and drafts open in rapt's inbox: remove that plugin, then restart claude"
	} else if h.File != "" {
		c.OK, c.Detail = false, h.File+" could name an Elicitation hook, which could answer its dialog in your place, so the dialog stays closed: change or remove it, then restart claude"
	}
	return []integration.Check{c}
}

// gateOn reports whether rapt ui gives its panes' claude the gate: on
// Linux and macOS, if the person turned it on, whether or not Claude
// Code's sandbox runs there.
func gateOn(goos string, on bool) bool {
	return goos != "windows" && on
}
