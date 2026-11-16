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
	"os/exec"
	"path/filepath"
	"slices"

	tea "charm.land/bubbletea/v2"
	"github.com/creack/pty"

	"github.com/kubilaygulacdi/poke/internal/config"
	"github.com/kubilaygulacdi/poke/internal/responder"
	"github.com/kubilaygulacdi/poke/internal/tui/app"
	"github.com/kubilaygulacdi/poke/internal/tui/inbox"
)

func uiCmd() *command {
	var cwd string
	return &command{
		name:  "ui",
		args:  "[-- <cmd> [args...]]",
		short: "Open the workspace: tabs of split panes running Claude",
		long: `Open poke's full-screen workspace: a sidebar with your inbox, then tabs of
split panes, one tab per project. A new pane runs claude, or $SHELL when
claude is not on PATH; poke ui -- <cmd> runs <cmd> instead. Claude gets
poke's MCP tools for that process only (--mcp-config); your Claude settings
are not touched.

` + app.Help,
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&cwd, "cwd", "", "open the first tab in `dir` (default: the current directory)")
		},
		run: func(ctx context.Context, env Env, args []string) error {
			in, ok := env.Stdin.(*os.File)
			if !ok || env.IsTerminal == nil || !env.IsTerminal() {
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
				return fmt.Errorf("find the poke binary: %w", err)
			}
			rows, cols, err := pty.Getsize(in)
			if err != nil {
				cols, rows = 80, 24
			}
			// The inbox in the sidebar is the one 'poke inbox --tui' runs,
			// with its gate on the terminal this process is the foreground
			// job of.
			term, err := terminal(env, "ui", "the inbox", "", "Nothing was sent")
			if err != nil {
				return err
			}
			defer term.Close()
			warn := ""
			if c, err := claudeAt(ctx, env, "user", cwd); err == nil {
				if _, ok := c.Status(); !ok {
					warn = "Claude Code's sandbox is off: your agent could read poke's key. See 'poke integration status'."
				}
			}
			box := inbox.New(ctx, tuiDeps(env, term))
			defer box.Close()
			a, err := app.New(app.Config{
				Argv: paneArgv(args, env.Getenv, exec.LookPath, exe),
				Dir:  cwd, Env: env.Environ(), Cols: cols, Rows: rows,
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

// paneArgv is what a new pane runs: args, or claude, or $SHELL when claude
// is not on PATH. claude gets this poke binary's MCP server inline, for
// that process only. The --flag=value form keeps the variadic flag from
// taking claude's later arguments as more configs.
func paneArgv(args []string, getenv func(string) string, lookPath func(string) (string, error), exe string) []string {
	argv := slices.Clone(args)
	if len(argv) == 0 {
		argv = []string{"claude"}
		if _, err := lookPath("claude"); err != nil {
			argv = []string{cmp.Or(getenv("SHELL"), "/bin/sh")}
		}
	}
	if filepath.Base(argv[0]) != "claude" {
		return argv
	}
	type server struct {
		Command string   `json:"command"`
		Args    []string `json:"args"`
	}
	cfg, _ := json.Marshal(map[string]map[string]server{"mcpServers": {"poke": {exe, []string{"mcp"}}}})
	return slices.Insert(argv, 1, "--mcp-config="+string(cfg))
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
