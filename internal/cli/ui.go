package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/creack/pty"

	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/integration"
	"github.com/kubilaygulacdi/rapt/internal/responder"
	"github.com/kubilaygulacdi/rapt/internal/tui/app"
	"github.com/kubilaygulacdi/rapt/internal/tui/inbox"
)

func uiCmd() *command {
	var cwd string
	return &command{
		name:  "ui",
		args:  "[-- <cmd> [args...]]",
		short: "Open the workspace: tabs of split panes running your shell",
		long: `Open rapt's full-screen workspace: a sidebar with your inbox, then tabs of
split panes, one tab per project. 'rapt' alone, in a terminal, does the
same. A new pane runs your $SHELL (else /bin/sh); rapt ui -- <cmd> runs
<cmd> instead. Use it as any terminal, and run your agent there.

'claude' typed in a pane gets rapt's MCP tools and rapt's deny rules and
sandbox for that process only (--mcp-config and --settings): nothing to
install, and your Claude settings, shell files and PATH elsewhere are not
touched. A directory of rapt's goes first on the panes' PATH, and bash,
zsh and fish (also as rapt ui -- <shell>) put it first again after your
startup files. A claude inside the repo or a temp directory, which the
agent could replace, is not used, and the status bar says so. A pane whose
claude runs without rapt's rules anyway (an alias, exec <shell>, a PATH
hook) says so in its title. The sandbox is
used where it works; where it can't run, a line in the status bar says so
once, and 'rapt integration status' explains. Each pane's RAPT_PANE is
<tab>:<pane>, two numbers unique in this workspace.

` + app.Help,
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&cwd, "cwd", "", "open the first tab in `dir` (default: the current directory)")
		},
		run: func(ctx context.Context, env Env, args []string) error {
			in, ok := env.Stdin.(*os.File)
			if !ok || !interactive(env) {
				return errors.New("needs an interactive terminal")
			}
			if cwd == "" {
				var err error
				if cwd, err = env.Getwd(); err != nil {
					return fmt.Errorf("get working directory: %w", err)
				}
			}
			exe, err := os.Executable()
			if err != nil {
				return fmt.Errorf("find the rapt binary: %w", err)
			}
			rows, cols, err := pty.Getsize(in)
			if err != nil {
				cols, rows = 80, 24
			}
			// The inbox in the sidebar is the one 'rapt inbox --tui' runs,
			// with its gate on the terminal this process is the foreground
			// job of.
			term, err := terminal(env, "ui", "the inbox", "", "Nothing was sent")
			if err != nil {
				return err
			}
			defer term.Close()
			settings, warn := "", ""
			c, err := claudeAt(ctx, env, "project", cwd)
			if err != nil {
				warn = fmt.Sprintf("rapt's rules for Claude could not be set (%v): reduced protection", err)
			} else {
				settings, warn = c.Session(), uiWarning(c)
			}
			real, why := paneClaude(c, cwd, env.Getenv("PATH"), env.Getenv)
			warn = strings.Join(slices.DeleteFunc([]string{warn, why}, func(s string) bool { return s == "" }), " · ")
			p, err := config.Resolve(env.Getenv)
			if err != nil {
				return fmt.Errorf("resolve paths: %w", err)
			}
			flags := claudeFlags(exe, settings)
			sh, err := newShim(p.Data, os.Getuid(), real, flags)
			if err != nil {
				return err
			}
			defer sh.remove() // after the panes stop
			argv, penv := sh.start(paneArgv(args, flags), cmp.Or(env.Getenv("SHELL"), "/bin/sh"), env.Environ())
			box := inbox.New(ctx, tuiDeps(env, term))
			defer box.Close()
			a, err := app.New(app.Config{
				Argv: argv, Dir: cwd, Env: penv, Cols: cols, Rows: rows,
				Name:    func(dir string) string { return projectName(ctx, env, dir) },
				Sidebar: box, Warn: warn, NoRules: bareClaude(flags, filepath.Join(sh.dir, "claude")),
			})
			if err != nil {
				return err
			}
			defer a.Close()
			if _, err := tea.NewProgram(a, tea.WithContext(ctx), tea.WithInput(in), tea.WithOutput(env.Stdout)).Run(); err != nil {
				return fmt.Errorf("run the workspace: %w", err)
			}
			return nil
		},
	}
}

// uiWarning is the one line 'rapt ui' shows once, at start, when its Claude
// panes get less than rapt's rules and sandbox (status's rapt ui check);
// "" when they get all of it. Claude starts either way.
func uiWarning(c integration.Claude) string {
	switch why, _, ready := c.Sandbox(true); {
	case ready != nil:
		return integration.Unavailable
	case len(why) > 0:
		return integration.Weakened
	}
	return ""
}

// paneClaude is the claude the panes' shim runs: the first on path, unless
// the agent could replace it there (in the repo, the working directory, a
// temp directory, /dev/shm or $XDG_RUNTIME_DIR); then none, and why is the
// line that says so. c is rapt ui's Claude; zero when claudeAt failed, the
// check then takes cwd as the repo.
func paneClaude(c integration.Claude, cwd, path string, getenv func(string) string) (real, why string) {
	if c.Cwd == "" {
		c.Root, c.Cwd, c.Temp = cwd, cwd, tempDirs()
	}
	c.Temp = append(slices.Clone(c.Temp), "/dev/shm")
	if d := getenv("XDG_RUNTIME_DIR"); filepath.IsAbs(d) {
		c.Temp = append(c.Temp, d)
	}
	real = realClaude(path)
	if w := c.Writable(real); real != "" && w != "" {
		return "", fmt.Sprintf("claude at %s is %s, where the agent could replace it: rapt's panes don't run it with rapt's tools", real, w)
	}
	return real, ""
}

// interpreters run a script named claude: Claude Code from npm, or an
// agent's own planted where a PATH hook finds it.
var interpreters = []string{"node", "bun", "deno", "sh", "bash", "dash", "zsh"}

// bareClaude reports whether fg, the argv of a pane's foreground processes,
// runs claude without rapt's flags: some process is claude and none has
// them all (the one with them runs the rest in its sandbox). shim, the
// workspace's own claude script about to exec the real one, has them.
func bareClaude(flags []string, shim string) func(fg [][]string) bool {
	return func(fg [][]string) bool {
		bare := false
		for _, argv := range fg {
			named := len(argv) > 0 && filepath.Base(argv[0]) == "claude"
			script := len(argv) > 1 && slices.Contains(interpreters, filepath.Base(argv[0])) &&
				(filepath.Base(argv[1]) == "claude" || strings.HasSuffix(argv[1], "/claude-code/cli.js"))
			switch {
			case script && argv[1] == shim, (named || script) && !slices.ContainsFunc(flags, func(f string) bool { return !slices.Contains(argv, f) }):
				return false
			case named || script:
				bare = true
			}
		}
		return bare
	}
}

// claudeFlags give a claude this rapt binary's MCP server and settings,
// rapt's rules (integration.Claude.Session), inline, for that process only.
// The --flag=value form keeps the variadic flag from taking claude's later
// arguments as more configs.
func claudeFlags(exe, settings string) []string {
	type server struct {
		Command string   `json:"command"`
		Args    []string `json:"args"`
	}
	cfg, _ := json.Marshal(map[string]map[string]server{"mcpServers": {"rapt": {exe, []string{"mcp"}}}})
	flags := []string{"--mcp-config=" + string(cfg)}
	if settings != "" {
		flags = append(flags, "--settings="+settings)
	}
	return flags
}

// paneArgv is args, with flags after its name if it runs claude. Empty
// args stay empty: the pane runs the shell (shim.start).
func paneArgv(args, flags []string) []string {
	argv := slices.Clone(args)
	if len(argv) > 0 && filepath.Base(argv[0]) == "claude" {
		argv = slices.Insert(argv, 1, flags...)
	}
	return argv
}

// projectName is the slug of the registered project dir is in, else the
// dir's name.
func projectName(ctx context.Context, env Env, dir string) string {
	if p, err := config.Resolve(env.Getenv); err == nil {
		projects, _ := responder.LoadProjects(p)
		top, _ := repoGit(ctx, env, dir, "rev-parse", "--show-toplevel")
		for _, s := range slices.Sorted(maps.Keys(projects)) {
			if top != "" && projects[s].Path == top {
				return s
			}
		}
	}
	return filepath.Base(dir)
}
