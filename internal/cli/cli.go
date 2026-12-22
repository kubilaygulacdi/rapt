package cli

import (
	"context"
	"fmt"
	"strings"

	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/version"
)

// Run runs the rapt command line args (without the program name) and returns
// the process exit code.
func Run(ctx context.Context, args []string, env Env) int {
	if len(args) == 1 && (args[0] == "--skill" || args[0] == "-skill") {
		fmt.Fprint(env.Stdout, skill)
		tellAgent(env)
		return exitOK
	}
	if len(args) == 0 && interactive(env) {
		args = []string{"ui"}
	}
	code := newRoot().exec(ctx, env, args)
	if len(args) == 0 || args[0] == "ui" { // an agent tried to open rapt
		tellAgent(env)
	}
	return code
}

// interactive reports whether stdin and stdout are this process's terminal.
func interactive(env Env) bool {
	return env.IsTerminal != nil && env.IsTerminal() && env.OutIsTerminal != nil && env.OutIsTerminal()
}

func newRoot() *command {
	root := &command{
		name:  "rapt",
		short: "rapt is an agent-to-agent channel for integrations between teammates.",
		long: `rapt is an agent-to-agent channel for integrations between teammates.

'rapt' alone, in a terminal, opens the workspace, as 'rapt ui' does.
'rapt --skill' prints the guide for your coding agent, which uses 'rapt mcp'.`,
	}
	root.add(
		approveCmd(),
		auditCmd(),
		closeCmd(),
		deliverCmd(),
		demoCmd(),
		helpCmd(root),
		hubCmd(),
		inboxCmd(),
		integrationCmd(),
		knownCmd(),
		mcpCmd(),
		noteCmd(),
		paneCmd(),
		pathsCmd(),
		projectCmd(),
		registerCmd(),
		setupCmd(),
		showCmd(),
		statusCmd(),
		teamCmd(),
		uiCmd(),
		updateCmd(),
		versionCmd(),
		wakeCmd(),
	)
	return root
}

func helpCmd(root *command) *command {
	return &command{
		name:  "help",
		args:  "[command...]",
		short: "Show help for rapt or one of its commands",
		run: func(_ context.Context, env Env, args []string) error {
			c := root
			for _, name := range args {
				if c = c.lookup(name); c == nil {
					return usageError{fmt.Sprintf("unknown command %q", strings.Join(args, " "))}
				}
			}
			c.printHelp(env.Stdout)
			return nil
		},
	}
}

func versionCmd() *command {
	return &command{
		name:  "version",
		short: "Print the version",
		run: func(_ context.Context, env Env, args []string) error {
			if err := noArgs(args); err != nil {
				return err
			}
			fmt.Fprintln(env.Stdout, version.String())
			return nil
		},
	}
}

func pathsCmd() *command {
	return &command{
		name:  "paths",
		short: "Print the config and data directories",
		long: `Print the directories rapt uses. They are not created.

With RAPT_HOME set, everything lives under it: $RAPT_HOME/config and
$RAPT_HOME/data. Otherwise rapt uses $XDG_CONFIG_HOME/rapt and
$XDG_DATA_HOME/rapt, defaulting to ~/.config/rapt and ~/.local/share/rapt
on Linux and macOS, and to %LOCALAPPDATA%\rapt\config and
%LOCALAPPDATA%\rapt\data on Windows.`,
		run: func(_ context.Context, env Env, args []string) error {
			if err := noArgs(args); err != nil {
				return err
			}
			p, err := config.Resolve(env.Getenv)
			if err != nil {
				return fmt.Errorf("resolve paths: %w", err)
			}
			fmt.Fprintf(env.Stdout, "config  %s\ndata    %s\n", p.Config, p.Data)
			return nil
		},
	}
}
