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
zsh and fish put it first again after your startup files. The sandbox is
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
			if c, err := claudeAt(ctx, env, "project", cwd); err != nil {
				warn = fmt.Sprintf("rapt's rules for Claude could not be set (%v): reduced protection", err)
			} else {
				settings, warn = c.Session(), uiWarning(c)
			}
			p, err := config.Resolve(env.Getenv)
			if err != nil {
				return fmt.Errorf("resolve paths: %w", err)
			}
			flags := claudeFlags(exe, settings)
			sh, err := newShim(p.Data, env.Getenv("PATH"), flags)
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
				Sidebar: box, Warn: warn,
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
